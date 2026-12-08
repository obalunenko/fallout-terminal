package agent

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"

	"google.golang.org/protobuf/proto"

	"github.com/obalunenko/Fallout-Terminal/v2/internal/domain"
	agentv1 "github.com/obalunenko/Fallout-Terminal/v2/internal/gen/fallout/terminal/agent/v1"
	privatev1 "github.com/obalunenko/Fallout-Terminal/v2/internal/gen/fallout/terminal/private/v1"
)

// playersFailure is the Overseer's message for a refused roster change
// (OVERSEER_ERROR_MESSAGES.players.general).
const playersFailure = "Не удалось изменить список игроков. Повторите попытку. Если ошибка повторится, сохраните журнал."

// The Overseer character editor's wording for an invalid profile.
const (
	nameMissing         = "Укажите имя персонажа; при изменении передайте и текущее имя, если оно не меняется."
	intelligenceInvalid = "Интеллект должен быть целым числом от 1 до 10."
)

// ListCharacters serves list_characters (contracts/agent-tools.md #9): the
// roster of the loaded player configuration and the logical sessions, as the
// Overseer's coordination state shows them, with the player configuration's
// path. Its revisions carry the roster digest that change_character takes.
// An empty path means no player configuration is loaded. It never changes
// state.
func ListCharacters(_ context.Context, call *Call) (Reply, error) {
	snapshot := call.Snapshot
	if snapshot.Session == nil {
		return Reply{}, errNoSession()
	}
	list := &agentv1.CharacterList{Revisions: snapshot.Revisions()}
	if coordination := snapshot.Coordination; coordination != nil {
		if config := coordination.PlayerConfig; config != nil {
			list.PlayerConfigPath = config.FilePath
		}
		list.Roster = characterStates(coordination.Roster)
		for _, session := range coordination.Sessions {
			list.LogicalSessions = append(list.LogicalSessions, logicalSessionState(session))
		}
	}
	return Immediate(list), nil
}

// ChangeCharacter returns the change_character handler
// (contracts/agent-tools.md #20). It adds, updates, or deletes one character
// through the port's App calls under a ROSTER guard, which binds the change
// to the player configuration it was decided on and that configuration's
// roster. The App call takes the current coordination revision and is
// retried when only that revision moved on (research R7). A
// based_on_roster_digest other than the current digest is refused as STALE,
// and a profile the Overseer's validation would refuse is refused with its
// wording, both before anything reaches App.
//
// A deletion always waits for the GM (rule D). Every other change goes to
// App at once, and App's rules decide. App refuses every roster change while
// a broadcast runs, and the Overseer disables its character editor then, so
// during a broadcast the call is refused before it asks (FR-054), and the GM
// is never asked to confirm a change App would refuse.
func ChangeCharacter(overseer Overseer) Handler {
	return func(ctx context.Context, call *Call) (Reply, error) {
		request := call.Request.(*agentv1.ChangeCharacterRequest)
		change, err := prepareCharacterChange(overseer, call, request)
		if err != nil {
			return Reply{}, err
		}
		call.Action = change.action
		if change.id != "" {
			call.TargetIDs = []string{string(change.id)}
		}
		based := request.GetBasedOnRosterDigest()
		// prepareCharacterChange checked that based is call.Snapshot's digest.
		guard := RosterGuard(call.Snapshot)
		stale := func(current Snapshot) error { return staleRoster(call, based, current) }
		apply := characterChangeApply(overseer, call, change, guard, stale)
		if change.confirm {
			return NeedConfirmation(Confirmation{
				Headline: change.headline,
				Effects:  change.effects,
				Guard:    guard,
				Apply:    apply,
				Stale:    stale,
				// A withdrawn or stale change returns the roster as it is now
				// (US4/AC4).
				Unapplied: unappliedCharacterRoster,
			}), nil
		}
		result, err := apply(ctx, call.Snapshot)
		if err != nil {
			return Reply{}, err
		}
		return Immediate(result), nil
	}
}

// characterChangeApply returns the App call of change, the change_character
// call call prepared, under guard. When App's call fails after guard stopped
// holding, it refuses with stale on the state that broke the guard; an added
// character's ID is read from the roster App answers with.
func characterChangeApply(
	overseer Overseer, call *Call, change characterChange, guard DependencyGuard, stale func(Snapshot) error,
) func(context.Context, Snapshot) (proto.Message, error) {
	return func(ctx context.Context, _ Snapshot) (proto.Message, error) {
		answer, err := RetryCoordination(guard, overseer.Snapshot, func(coordinationRevision uint64) (CharacterChange, error) {
			return change.run(ctx, coordinationRevision)
		})
		if err != nil {
			if latest := overseer.Snapshot(); !guard.Holds(latest) {
				return nil, stale(latest)
			}
			return nil, err
		}
		if !answer.OK {
			return nil, characterRefusal(overseer, answer.Error)
		}
		id := change.id
		if id == "" {
			id = addedCharacter(call.Snapshot, answer.Roster)
		}
		return &agentv1.ChangeCharacterResult{
			Outcome:     &agentv1.ActionOutcome{Effects: change.effects},
			CharacterId: string(id),
			Roster:      characterStates(answer.Roster),
		}, nil
	}
}

// unappliedCharacterRoster is the result of a change_character call that
// applied nothing: the roster as current holds it, or nil without a
// coordination state.
func unappliedCharacterRoster(current Snapshot) proto.Message {
	if current.Coordination == nil {
		return nil
	}
	return &agentv1.ChangeCharacterResult{Roster: characterStates(current.Coordination.Roster)}
}

// characterChange is one prepared change_character call.
type characterChange struct {
	// action is the agent.request record's action.
	action string
	// id is the character the change names; it is empty for an addition.
	id domain.CharacterID
	// headline and effects are the Russian confirmation text and the
	// outcome's effects.
	headline string
	effects  []string
	// confirm is set when rule D applies.
	confirm bool
	// run makes the App call with the call's context and a coordination
	// revision.
	run func(ctx context.Context, coordinationRevision uint64) (CharacterChange, error)
}

func prepareCharacterChange(overseer Overseer, call *Call, request *agentv1.ChangeCharacterRequest) (characterChange, error) {
	snapshot := call.Snapshot
	if snapshot.Session == nil {
		return characterChange{}, errNoSession()
	}
	if request.GetChange() == nil {
		return characterChange{}, Errorf(agentv1.AgentErrorCode_AGENT_ERROR_CODE_INVALID_ARGUMENT,
			"Укажите ровно одно изменение: add, update или delete.")
	}
	if coordination := snapshot.Coordination; coordination == nil || coordination.PlayerConfig == nil ||
		coordination.PlayerConfig.Status != playerConfigLoaded {
		return characterChange{}, Errorf(agentv1.AgentErrorCode_AGENT_ERROR_CODE_NO_PLAYER_CONFIG,
			"player-config не загружен, а персонажи хранятся в нём; ничего не изменено. Откройте или создайте его "+
				"(open_player_config, create_player_config или Смотритель).")
	}
	if snapshot.Broadcasting() {
		return characterChange{}, Errorf(agentv1.AgentErrorCode_AGENT_ERROR_CODE_BROADCAST_RUNNING,
			"Во время трансляции состав персонажей не меняется, как и в Смотрителе. Ничего не изменено. "+
				"Повторите после окончания трансляции.")
	}
	based := request.GetBasedOnRosterDigest()
	if based == "" {
		return characterChange{}, errMissingArgument("basedOnRosterDigest: rosterDigest из ревизий list_characters")
	}
	if based != snapshot.RosterDigest() {
		return characterChange{}, staleRoster(call, based, snapshot)
	}
	switch change := request.GetChange().(type) {
	case *agentv1.ChangeCharacterRequest_Add:
		return addCharacterChange(overseer, change.Add)
	case *agentv1.ChangeCharacterRequest_Update:
		return updateCharacterChange(overseer, snapshot, change.Update)
	case *agentv1.ChangeCharacterRequest_Delete:
		return deleteCharacterChange(overseer, snapshot, change.Delete)
	default:
		return characterChange{}, Errorf(agentv1.AgentErrorCode_AGENT_ERROR_CODE_INVALID_ARGUMENT, "Неизвестное изменение.")
	}
}

func addCharacterChange(overseer Overseer, add *agentv1.AddCharacter) (characterChange, error) {
	profile, err := characterProfile("", add.GetDisplayName(), add.GetIntelligence(), add.GetHackerPerkAvailable())
	if err != nil {
		return characterChange{}, err
	}
	return characterChange{
		action:   "add_character",
		headline: "Добавить персонажа " + Quote(profile.Name),
		effects: []string{fmt.Sprintf("Новый персонаж %s: интеллект %d, перк «Хакер» %s",
			Quote(profile.Name), profile.Intelligence, perkLabel(profile.HackerPerkAvailable))},
		run: func(ctx context.Context, coordinationRevision uint64) (CharacterChange, error) {
			return overseer.AddCharacter(ctx, profile, coordinationRevision)
		},
	}, nil
}

func updateCharacterChange(overseer Overseer, snapshot Snapshot, update *agentv1.UpdateCharacter) (characterChange, error) {
	current, err := rosterCharacter(snapshot, update.GetCharacterId())
	if err != nil {
		return characterChange{}, err
	}
	profile, err := characterProfile(current.ID, update.GetDisplayName(), update.GetIntelligence(), update.GetHackerPerkAvailable())
	if err != nil {
		return characterChange{}, err
	}
	name := Quote(current.Name)
	var effects []string
	if profile.Name != current.Name {
		effects = append(effects, EffectLine("Имя персонажа", name, Quote(profile.Name)))
	}
	if profile.Intelligence != current.Intelligence {
		effects = append(effects, EffectLine("Интеллект персонажа "+name,
			strconv.Itoa(current.Intelligence), strconv.Itoa(profile.Intelligence)))
	}
	if profile.HackerPerkAvailable != current.HackerPerkAvailable {
		effects = append(effects, EffectLine("Перк «Хакер» персонажа "+name,
			perkLabel(current.HackerPerkAvailable), perkLabel(profile.HackerPerkAvailable)))
	}
	if len(effects) == 0 {
		effects = append(effects, "Персонаж "+name+" без изменений")
	}
	return characterChange{
		action:   "update_character",
		id:       current.ID,
		headline: "Изменить персонажа " + name,
		effects:  effects,
		run: func(ctx context.Context, coordinationRevision uint64) (CharacterChange, error) {
			return overseer.UpdateCharacter(ctx, current.ID, profile, coordinationRevision)
		},
	}, nil
}

func deleteCharacterChange(overseer Overseer, snapshot Snapshot, remove *agentv1.DeleteCharacter) (characterChange, error) {
	current, err := rosterCharacter(snapshot, remove.GetCharacterId())
	if err != nil {
		return characterChange{}, err
	}
	effects := []string{fmt.Sprintf("Удалить персонажа %s (интеллект %d, перк «Хакер» %s) из player-config",
		Quote(current.Name), current.Intelligence, perkLabel(current.HackerPerkAvailable))}
	if holder := current.ClaimedBySessionID; holder != nil {
		label := string(*holder)
		if session := logicalSessionByID(snapshot, *holder); session != nil {
			label = sessionLabel(*session)
		}
		effects = append(effects, "Персонаж назначен игроку "+Quote(label))
	}
	return characterChange{
		action:   "delete_character",
		id:       current.ID,
		headline: "Удалить персонажа " + Quote(current.Name),
		effects:  effects,
		confirm:  true, // rule D
		run: func(ctx context.Context, coordinationRevision uint64) (CharacterChange, error) {
			return overseer.DeleteCharacter(ctx, current.ID, coordinationRevision)
		},
	}, nil
}

// characterProfile validates a profile as App does, with the trimmed name
// App saves. A refusal keeps the Overseer editor's wording and names the
// character id when it has one.
func characterProfile(id domain.CharacterID, name string, intelligence int32, perk bool) (CharacterProfile, error) {
	normalized, err := domain.ValidateCharacterName(name)
	if err != nil {
		message := nameMissing
		if strings.TrimSpace(name) != "" {
			message = fmt.Sprintf("Имя персонажа должно быть не длиннее %d символов.", domain.MaxCharacterNameRunes)
		}
		return CharacterProfile{}, invalidProfile(id, "character-name", message)
	}
	if domain.ValidateCharacterIntelligence(int(intelligence)) != nil {
		return CharacterProfile{}, invalidProfile(id, "character-intelligence", intelligenceInvalid)
	}
	return CharacterProfile{Name: normalized, Intelligence: int(intelligence), HackerPerkAvailable: perk}, nil
}

func invalidProfile(id domain.CharacterID, code, message string) error {
	issue := &agentv1.ValidationIssue{Code: code, Message: message}
	if id != "" {
		issue.EntityKind, issue.EntityId = "character", string(id)
	}
	return Refuse(&agentv1.AgentError{
		Code:    agentv1.AgentErrorCode_AGENT_ERROR_CODE_REJECTED,
		Message: "Проверка Смотрителя отклонила персонажа; ничего не изменено. Причина: " + message,
		Issues:  []*agentv1.ValidationIssue{issue},
	})
}

// rosterCharacter returns the roster entry rawID names.
func rosterCharacter(snapshot Snapshot, rawID string) (domain.MasterRosterEntry, error) {
	id := domain.CharacterID(strings.TrimSpace(rawID))
	if id == "" {
		return domain.MasterRosterEntry{}, errMissingArgument("characterId")
	}
	index := slices.IndexFunc(snapshot.Coordination.Roster, func(entry domain.MasterRosterEntry) bool { return entry.ID == id })
	if index < 0 {
		return domain.MasterRosterEntry{}, Errorf(agentv1.AgentErrorCode_AGENT_ERROR_CODE_NOT_FOUND,
			"Персонажа %q нет в player-config. Персонажи — в list_characters.", id)
	}
	return snapshot.Coordination.Roster[index], nil
}

func logicalSessionByID(snapshot Snapshot, id domain.LogicalSessionID) *domain.MasterSessionEntry {
	index := slices.IndexFunc(snapshot.Coordination.Sessions, func(session domain.MasterSessionEntry) bool { return session.ID == id })
	if index < 0 {
		return nil
	}
	return &snapshot.Coordination.Sessions[index]
}

// sessionLabel names a player by the name they chose, or by ID.
func sessionLabel(session domain.MasterSessionEntry) string {
	return cmp.Or(session.FallbackName, string(session.ID))
}

func perkLabel(available bool) string {
	if available {
		return "есть"
	}
	return "нет"
}

// addedCharacter returns the ID App gave the character an addition created:
// the one in roster that before did not hold. The ROSTER guard held when App
// was called, so before has the IDs the addition started from.
func addedCharacter(before Snapshot, roster []domain.MasterRosterEntry) domain.CharacterID {
	for _, entry := range roster {
		if !slices.ContainsFunc(before.Coordination.Roster, func(old domain.MasterRosterEntry) bool { return old.ID == entry.ID }) {
			return entry.ID
		}
	}
	return ""
}

// characterRefusal reports App's refusal of a character change: during a
// broadcast as BROADCAST_RUNNING, because App changes the roster only between
// broadcasts, and otherwise with the Overseer's message.
func characterRefusal(overseer Overseer, reason string) error {
	if overseer.Snapshot().Broadcasting() {
		return Errorf(agentv1.AgentErrorCode_AGENT_ERROR_CODE_BROADCAST_RUNNING,
			"Идёт трансляция: во время неё состав персонажей не меняют, как и в Смотрителе. Ничего не изменено. "+
				"Закончите трансляцию и повторите. Ответ Смотрителя: %s", reason)
	}
	return Errorf(agentv1.AgentErrorCode_AGENT_ERROR_CODE_REJECTED, "%s Причина: %s", playersFailure, reason)
}

// staleRoster refuses a change based on another roster than current's, or
// on the roster of a player configuration other than current's. The
// result's revisions carry the current digest; the refusal of a changed
// roster lists the characters that changed since the roster Claude read,
// while the agent still remembers it (FR-019).
func staleRoster(call *Call, based string, current Snapshot) error {
	if decided, now := call.Snapshot.PlayerConfigPath(), current.PlayerConfigPath(); decided != now {
		open := "сейчас player-config не загружен"
		if now != "" {
			open = "сейчас открыт " + Quote(now)
		}
		return Errorf(agentv1.AgentErrorCode_AGENT_ERROR_CODE_STALE,
			"Открыт другой player-config: изменение относилось к %s, а %s. Ничего не изменено. "+
				"Перечитайте list_characters и повторите.", Quote(decided), open)
	}
	before, known := call.rosterAt(based)
	summary := "Состав, на который опирается изменение, уже неизвестен, поэтому изменившиеся персонажи не перечислены."
	var changed []*agentv1.ValidationIssue
	if known {
		changed = changedCharacters(before, current.rosterEntries())
		summary = fmt.Sprintf("Изменилось персонажей: %d, они перечислены в issues.", len(changed))
	}
	return Refuse(&agentv1.AgentError{
		Code: agentv1.AgentErrorCode_AGENT_ERROR_CODE_STALE,
		Message: "Состав персонажей изменился после чтения: based_on_roster_digest не совпадает с текущим " +
			"(он в revisions.rosterDigest). Ничего не изменено. " + summary + " Перечитайте list_characters и повторите.",
		Issues: changed,
	})
}

// characterKind is the entity kind of a changed character.
const characterKind = "character"

// changedCharacters lists the characters added, changed, or removed between
// two rosters, as changedItems lists session items.
func changedCharacters(before, after []rosterDigestEntry) []*agentv1.ValidationIssue {
	var items []*agentv1.ValidationIssue
	add := func(code, message string, issue *agentv1.ValidationIssue) {
		issue.Code, issue.Message = code, message
		items = append(items, issue)
	}
	diffEntities(before, after,
		func(entry rosterDigestEntry) string { return string(entry.ID) },
		func(entry rosterDigestEntry) string { return "Персонаж " + Quote(entry.Name) },
		characterKind, add)
	return items
}

// rosterHistoryLimit bounds how many rosters the agent remembers for stale
// change_character refusals.
const rosterHistoryLimit = 16

// rosterHistory remembers the latest rosters the agent saw, in calls and
// published states, by their digest, so a stale change_character names the
// characters that changed since the roster Claude read (FR-019).
type rosterHistory struct {
	mu sync.Mutex
	// digests are the remembered digests, least recently seen first.
	digests []string
	rosters map[string][]rosterDigestEntry
}

// record remembers snapshot's roster as the most recently seen one.
func (h *rosterHistory) record(snapshot Snapshot) {
	entries := snapshot.rosterEntries()
	digest := rosterDigest(entries)
	h.mu.Lock()
	defer h.mu.Unlock()
	if index := slices.Index(h.digests, digest); index >= 0 {
		h.digests = append(slices.Delete(h.digests, index, index+1), digest)
		return
	}
	if h.rosters == nil {
		h.rosters = make(map[string][]rosterDigestEntry, rosterHistoryLimit)
	}
	h.rosters[digest] = entries
	h.digests = append(h.digests, digest)
	if len(h.digests) > rosterHistoryLimit {
		delete(h.rosters, h.digests[0])
		h.digests = slices.Delete(h.digests, 0, 1)
	}
}

// at returns the roster of digest while the history holds it.
func (h *rosterHistory) at(digest string) ([]rosterDigestEntry, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	entries, ok := h.rosters[digest]
	return entries, ok
}

// characterStates maps roster entries to their private contract form, as the
// Overseer's coordination state carries them.
func characterStates(roster []domain.MasterRosterEntry) []*privatev1.CharacterState {
	states := make([]*privatev1.CharacterState, 0, len(roster))
	for _, entry := range roster {
		state := &privatev1.CharacterState{
			CharacterId: string(entry.ID), DisplayName: entry.Name,
			Intelligence: int32(entry.Intelligence), HackerPerkAvailable: entry.HackerPerkAvailable,
		}
		if entry.ClaimedBySessionID != nil {
			state.LogicalSessionId = new(string(*entry.ClaimedBySessionID))
		}
		states = append(states, state)
	}
	return states
}
