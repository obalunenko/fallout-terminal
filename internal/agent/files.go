package agent

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"google.golang.org/protobuf/proto"

	"github.com/obalunenko/Fallout-Terminal/v2/internal/agent/runcard"
	"github.com/obalunenko/Fallout-Terminal/v2/internal/domain"
	agentv1 "github.com/obalunenko/Fallout-Terminal/v2/internal/gen/fallout/terminal/agent/v1"
)

// maxPathBytes caps a path Claude names (research R10).
const maxPathBytes = 4096

// The extensions of the files Claude names: sessions and player
// configurations are JSON, run cards are Markdown.
const (
	jsonExtension    = ".json"
	runCardExtension = ".md"
)

// sessionSaveTimeout bounds the wait for the open session's autosave before
// a handout pack (research R13).
const sessionSaveTimeout = 2 * time.Second

// PathRules are the rules of research R10 for every path Claude names. They
// run before any App call: the path is absolute and clean, has the expected
// extension, is at most 4096 bytes without NUL, and names a file in an
// existing folder that, with symlinks resolved, lies outside Protected.
type PathRules struct {
	// Protected are the folders no path may reach: the application bundle
	// and the Application Support directory.
	Protected []string

	// volume identifies the volume that holds a path. Nil uses the file
	// system's device ID; tests fake it.
	volume func(path string) (string, error)
}

// allow refuses path with PATH_NOT_ALLOWED unless it names a file with
// extension that the rules permit.
func (rules PathRules) allow(path, extension string) error {
	switch {
	case len(path) > maxPathBytes:
		return errPathNotAllowed("Путь длиннее %d байт.", maxPathBytes)
	case strings.ContainsRune(path, 0):
		return errPathNotAllowed("Путь содержит нулевой байт.")
	case !filepath.IsAbs(path):
		return errPathNotAllowed("Нужен абсолютный путь, а %s — относительный.", Quote(path))
	case filepath.Clean(path) != path:
		return errPathNotAllowed("Путь %s не в канонической форме: укажите %s.", Quote(path), Quote(filepath.Clean(path)))
	case filepath.Ext(path) != extension || filepath.Base(path) == extension:
		return errPathNotAllowed("Нужен файл с расширением %s, а путь %s ведёт к другому.", extension, Quote(path))
	}
	parent := filepath.Dir(path)
	if info, err := os.Stat(parent); err != nil || !info.IsDir() {
		return errPathNotAllowed("Папка %s не существует.", Quote(parent))
	}
	if info, err := os.Stat(path); err == nil && info.IsDir() {
		return errPathNotAllowed("%s — папка, а нужен файл.", Quote(path))
	}
	resolved, err := filepath.EvalSymlinks(parent)
	if err != nil {
		return errPathNotAllowed("Папку %s не удалось проверить.", Quote(parent))
	}
	reached := []string{resolved}
	if target, err := filepath.EvalSymlinks(path); err == nil {
		// An existing file may be a link into a protected folder.
		reached = append(reached, target)
	}
	if slices.ContainsFunc(reached, rules.protects) {
		return errPathNotAllowed("Путь %s ведёт в папку приложения или его данных; выберите папку вне их.", Quote(path))
	}
	return nil
}

// protects reports whether path, which has no symlinks, is a protected
// folder or lies in one. It compares folders by identity, so a path that
// spells a protected folder in another letter case is caught on file
// systems that ignore case.
func (rules PathRules) protects(path string) bool {
	var roots []os.FileInfo
	for _, root := range rules.Protected {
		if info, err := os.Stat(root); err == nil {
			roots = append(roots, info)
		}
	}
	for current := path; ; current = filepath.Dir(current) {
		if info, err := os.Stat(current); err == nil {
			for _, root := range roots {
				if os.SameFile(info, root) {
					return true
				}
			}
		}
		if filepath.Dir(current) == current {
			return false
		}
	}
}

func (rules PathRules) volumeOf(path string) (string, error) {
	if rules.volume != nil {
		return rules.volume(path)
	}
	return volumeID(path)
}

// relativeLink refuses with NO_RELATIVE_LINK unless the player configuration
// at configPath can be linked from the session at sessionPath by a relative
// reference on the same volume (FR-042, Clarification Q4).
func (rules PathRules) relativeLink(sessionPath, configPath string) error {
	reference, err := filepath.Rel(filepath.Dir(sessionPath), configPath)
	if err != nil || filepath.IsAbs(reference) {
		return errNoRelativeLink("Player-config %s нельзя связать с сессией %s относительным путём.", Quote(configPath), Quote(sessionPath))
	}
	sessionVolume, sessionErr := rules.volumeOf(sessionPath)
	configVolume, configErr := rules.volumeOf(configPath)
	switch {
	case sessionErr != nil || configErr != nil:
		return errNoRelativeLink("Не удалось проверить, на одном ли диске лежат сессия %s и player-config %s.", Quote(sessionPath), Quote(configPath))
	case sessionVolume != configVolume:
		return errNoRelativeLink("Сессия %s и player-config %s лежат на разных дисках, поэтому относительной ссылки нет. "+
			"Положите player-config на диск сессии; копировать его пакет не будет.", Quote(sessionPath), Quote(configPath))
	}
	return nil
}

func errPathNotAllowed(format string, args ...any) error {
	return Errorf(agentv1.AgentErrorCode_AGENT_ERROR_CODE_PATH_NOT_ALLOWED, format, args...)
}

func errNoRelativeLink(format string, args ...any) error {
	return Errorf(agentv1.AgentErrorCode_AGENT_ERROR_CODE_NO_RELATIVE_LINK, format, args...)
}

func errBroadcastRunning() error {
	return Errorf(agentv1.AgentErrorCode_AGENT_ERROR_CODE_BROADCAST_RUNNING,
		"Идёт трансляция: во время неё сессию и player-config не меняют, как и в Смотрителе. Ничего не изменено. "+
			"Закончите трансляцию и повторите.")
}

func errPersistence(format string, args ...any) error {
	return Errorf(agentv1.AgentErrorCode_AGENT_ERROR_CODE_PERSISTENCE_FAILED, format, args...)
}

// statFile stamps the file at path for a FILE guard. A link is stamped
// itself, because an atomic write replaces the link, not its target.
func statFile(path string) (FileStamp, error) {
	info, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return FileStamp{}, nil
	}
	if err != nil {
		return FileStamp{}, err
	}
	return FileStamp{Exists: true, Size: info.Size(), ModTime: info.ModTime()}, nil
}

// fileGuard holds while the file at path is as it is now.
func fileGuard(path string) (DependencyGuard, FileStamp, error) {
	stamp, err := statFile(path)
	if err != nil {
		return DependencyGuard{}, FileStamp{}, errPathNotAllowed("Файл %s не удалось проверить.", Quote(path))
	}
	return FileGuard(stamp, func() (FileStamp, error) { return statFile(path) }), stamp, nil
}

func overwriteLine(path string) string {
	return "Файл " + path + " уже существует и будет перезаписан"
}

// replacementEffects describe rule F: the open session closes and the
// Overseer's undo history starts over.
func replacementEffects(snapshot Snapshot, replacement string) []string {
	return []string{
		EffectLine("Открытая сессия", Quote(snapshot.Session.Name), replacement),
		"История отмены Смотрителя очистится",
		"Player-config сменится на связанный с новой сессией",
	}
}

// staleFileCall refuses a file or player-configuration call whose
// based_on_authoring_revision is not the current authoring revision, 0 with
// no session open, with the current revision and, when the agent still
// knows the session it was based on, the items that changed since (FR-019,
// FR-029).
func staleFileCall(call *Call, based uint64, current Snapshot) error {
	changed := changedItems(call.SessionAt(based), current.Session)
	message := fmt.Sprintf("Сессия изменилась после чтения: вызов опирается на ревизию %d, а текущая ревизия авторского содержимого — %d. "+
		"Ничего не изменено.", based, current.AuthoringRevision)
	if len(changed) > 0 {
		message += fmt.Sprintf(" Изменилось элементов: %d, они перечислены в issues.", len(changed))
	}
	return Refuse(&agentv1.AgentError{
		Code:    agentv1.AgentErrorCode_AGENT_ERROR_CODE_STALE,
		Message: message + " Перечитайте состояние и повторите.",
		Issues:  changed,
	})
}

// staleAtApp refuses a file or player-configuration call that App refused
// because the authoring revision had moved on from based: the handler's
// check runs outside App's lock, so the GM may open or change a session
// before the App call takes it (FR-036). It reports the revision current
// now.
func staleAtApp(call *Call, overseer Overseer, based uint64) error {
	return staleFileCall(call, based, overseer.Snapshot())
}

// staleFileConfirmation refuses a waiting file action whose state changed:
// with the current revision and the changed items when the session moved
// on, otherwise naming what else it depends on (FR-019).
func staleFileConfirmation(call *Call, based uint64, path string) func(Snapshot) error {
	return func(current Snapshot) error {
		if current.AuthoringRevision != based {
			return staleFileCall(call, based, current)
		}
		return Errorf(agentv1.AgentErrorCode_AGENT_ERROR_CODE_STALE,
			"Пока действие ждало подтверждения, изменилась трансляция или файл %s (ревизия авторского содержимого — %d). "+
				"Ничего не изменено. Перечитайте состояние и повторите.", path, current.AuthoringRevision)
	}
}

// sessionGuard holds while the open session keeps its authoring revision
// and no broadcast starts, which would refuse the replacement.
func sessionGuard(snapshot Snapshot) DependencyGuard {
	return AuthoringGuard(snapshot.AuthoringRevision).And(BroadcastGuard(snapshot))
}

// checkFileCallRevision refuses a file or player-configuration call based
// on an authoring revision other than its snapshot's, or made while a
// broadcast runs.
func checkFileCallRevision(call *Call, based uint64) error {
	if based != call.Snapshot.AuthoringRevision {
		return staleFileCall(call, based, call.Snapshot)
	}
	if call.Snapshot.Broadcasting() {
		return errBroadcastRunning()
	}
	return nil
}

// fileCallDisplayName is the name a new session or player configuration is
// shown by: name, or the file's name without its extension when name is
// blank.
func fileCallDisplayName(name, path string) string {
	if name != "" {
		return name
	}
	return strings.TrimSuffix(filepath.Base(path), jsonExtension)
}

// openSessionApply returns open_session's App call: App.OpenSessionAt for
// the file at path, based on the authoring revision based.
func openSessionApply(overseer Overseer, call *Call, path string, based uint64) func(context.Context, Snapshot) (proto.Message, error) {
	return func(ctx context.Context, current Snapshot) (proto.Message, error) {
		if current.Broadcasting() {
			return nil, errBroadcastRunning()
		}
		opened := overseer.OpenSessionAt(ctx, path, based)
		if opened.Stale {
			return nil, staleAtApp(call, overseer, based)
		}
		return sessionFileResult(opened, "Открыта сессия")
	}
}

// createSessionApply returns create_session's App call:
// App.CreateSessionAt for a session named name in the file at path, based
// on the authoring revision based, while the FILE guard file holds.
func createSessionApply(
	overseer Overseer, call *Call, file DependencyGuard, path, name string, based uint64,
) func(context.Context, Snapshot) (proto.Message, error) {
	return func(ctx context.Context, current Snapshot) (proto.Message, error) {
		if current.Broadcasting() {
			return nil, errBroadcastRunning()
		}
		if !file.Holds(current) {
			return nil, errGuardStale()
		}
		created := overseer.CreateSessionAt(ctx, path, name, based)
		if created.Stale {
			return nil, staleAtApp(call, overseer, based)
		}
		return sessionFileResult(created, "Создана сессия")
	}
}

// createSessionEffects lists what creating the session display in the file
// at path replaces: the session open in snapshot (rule F) and the existing
// file (rule G). It is empty when nothing is replaced.
func createSessionEffects(snapshot Snapshot, display, path string, exists bool) []string {
	var effects []string
	if snapshot.Session != nil {
		effects = replacementEffects(snapshot, Quote(display))
	}
	if exists {
		effects = append(effects, overwriteLine(path))
	}
	return effects
}

// createPlayerConfigApply returns create_player_config's App call:
// App.CreatePlayerConfigAt for a configuration named name in the file at
// path, based on the authoring revision based, while the FILE guard file
// holds.
func createPlayerConfigApply(
	overseer Overseer, call *Call, file DependencyGuard, path, name string, based uint64,
) func(context.Context, Snapshot) (proto.Message, error) {
	return func(ctx context.Context, current Snapshot) (proto.Message, error) {
		if current.Broadcasting() {
			return nil, errBroadcastRunning()
		}
		if !file.Holds(current) {
			return nil, errGuardStale()
		}
		created := overseer.CreatePlayerConfigAt(ctx, path, name, based)
		if created.Stale {
			return nil, staleAtApp(call, overseer, based)
		}
		return playerConfigFileResult(created, "Создан player-config")
	}
}

// OpenSession serves open_session: App.OpenSessionAt for an allowed path.
// Replacing an open session needs the GM's confirmation (rule F); a running
// broadcast refuses the call, and so does a stale authoring revision. The
// file is read and verified first, as App's open does, so an invalid file
// is refused at once and never asked about (FR-026).
func OpenSession(overseer Overseer, rules PathRules) Handler {
	return func(ctx context.Context, call *Call) (Reply, error) {
		request := call.Request.(*agentv1.OpenSessionRequest)
		path := request.GetPath()
		call.Action = "open_session"
		if err := rules.allow(path, jsonExtension); err != nil {
			return Reply{}, err
		}
		snapshot := call.Snapshot
		based := request.GetBasedOnAuthoringRevision()
		if err := checkFileCallRevision(call, based); err != nil {
			return Reply{}, err
		}
		if read := overseer.ReadSessionAt(path); !read.OK {
			return Reply{}, errSessionFile(read)
		}
		open := openSessionApply(overseer, call, path, based)
		if snapshot.Session == nil {
			return immediate(ctx, snapshot, open)
		}
		return NeedConfirmation(Confirmation{
			Headline: "Открыть сессию из файла " + path,
			Effects:  replacementEffects(snapshot, path),
			Guard:    sessionGuard(snapshot),
			Apply:    open,
			Stale:    staleFileConfirmation(call, snapshot.AuthoringRevision, path),
		}), nil
	}
}

// CreateSession serves create_session: App.CreateSessionAt for an allowed
// path. Replacing an open session (rule F) or an existing file (rule G)
// needs the GM's confirmation; a running broadcast refuses the call, and so
// does a stale authoring revision.
func CreateSession(overseer Overseer, rules PathRules) Handler {
	return func(ctx context.Context, call *Call) (Reply, error) {
		request := call.Request.(*agentv1.CreateSessionRequest)
		call.Action = "create_session"
		path, name := request.GetPath(), strings.TrimSpace(request.GetName())
		if err := rules.allow(path, jsonExtension); err != nil {
			return Reply{}, err
		}
		if err := checkSessionName(name); err != nil {
			return Reply{}, err
		}
		snapshot := call.Snapshot
		based := request.GetBasedOnAuthoringRevision()
		if err := checkFileCallRevision(call, based); err != nil {
			return Reply{}, err
		}
		file, stamp, err := fileGuard(path)
		if err != nil {
			return Reply{}, err
		}
		display := fileCallDisplayName(name, path)
		create := createSessionApply(overseer, call, file, path, name, based)
		// The guard binds the session state even with none open: a session
		// the GM opens meanwhile would be replaced without the effects the
		// confirmation showed.
		guard := sessionGuard(snapshot).And(file)
		effects := createSessionEffects(snapshot, display, path, stamp.Exists)
		if len(effects) == 0 {
			return immediate(ctx, snapshot, create)
		}
		return NeedConfirmation(Confirmation{
			Headline: "Создать сессию " + Quote(display) + " в файле " + path,
			Effects:  effects,
			Guard:    guard,
			Apply:    create,
			Stale:    staleFileConfirmation(call, snapshot.AuthoringRevision, path),
		}), nil
	}
}

// OpenPlayerConfig serves open_player_config: App.OpenPlayerConfigAt for an
// allowed path, which loads the player configuration and links it to the
// open session. It never asks; a running broadcast refuses it, as the
// Overseer does, and so does a stale authoring revision.
func OpenPlayerConfig(overseer Overseer, rules PathRules) Handler {
	return func(ctx context.Context, call *Call) (Reply, error) {
		request := call.Request.(*agentv1.OpenPlayerConfigRequest)
		path := request.GetPath()
		call.Action = "open_player_config"
		if err := rules.allow(path, jsonExtension); err != nil {
			return Reply{}, err
		}
		if call.Snapshot.Session == nil {
			return Reply{}, errNoSession()
		}
		based := request.GetBasedOnAuthoringRevision()
		if err := checkFileCallRevision(call, based); err != nil {
			return Reply{}, err
		}
		opened := overseer.OpenPlayerConfigAt(ctx, path, based)
		if opened.Stale {
			return Reply{}, staleAtApp(call, overseer, based)
		}
		result, err := playerConfigFileResult(opened, "Открыт player-config")
		if err != nil {
			return Reply{}, err
		}
		return Immediate(result), nil
	}
}

// CreatePlayerConfig serves create_player_config: App.CreatePlayerConfigAt
// for an allowed path, linked to the open session as the Overseer's
// NewPlayerConfig links it, on any volume; only write_handout_pack needs
// the configuration on the session's volume (FR-042). Replacing an existing
// file needs the GM's confirmation (rule G); a stale authoring revision
// refuses the call.
func CreatePlayerConfig(overseer Overseer, rules PathRules) Handler {
	return func(ctx context.Context, call *Call) (Reply, error) {
		request := call.Request.(*agentv1.CreatePlayerConfigRequest)
		call.Action = "create_player_config"
		path, name := request.GetPath(), strings.TrimSpace(request.GetName())
		if err := rules.allow(path, jsonExtension); err != nil {
			return Reply{}, err
		}
		if err := checkPlayerConfigName(name); err != nil {
			return Reply{}, err
		}
		snapshot := call.Snapshot
		if snapshot.Session == nil {
			return Reply{}, errNoSession()
		}
		based := request.GetBasedOnAuthoringRevision()
		if err := checkFileCallRevision(call, based); err != nil {
			return Reply{}, err
		}
		file, stamp, err := fileGuard(path)
		if err != nil {
			return Reply{}, err
		}
		create := createPlayerConfigApply(overseer, call, file, path, name, based)
		if !stamp.Exists {
			return immediate(ctx, snapshot, create)
		}
		display := fileCallDisplayName(name, path)
		return NeedConfirmation(Confirmation{
			Headline: "Создать player-config " + Quote(display) + " в файле " + path,
			Effects:  []string{overwriteLine(path), "Player-config сессии " + Quote(snapshot.Session.Name) + " сменится на новый, пустой"},
			Guard:    file.And(AuthoringGuard(snapshot.AuthoringRevision)),
			Apply:    create,
			Stale:    staleFileConfirmation(call, snapshot.AuthoringRevision, path),
		}), nil
	}
}

// checkSessionName refuses, before anything is asked, a name longer than
// the domain lets a new session hold: App would refuse it only after the GM
// confirmed (FR-022). A blank name stands for the file's name.
func checkSessionName(name string) error {
	if name == "" {
		return nil
	}
	return nameLimit("сессии", domain.ValidateSession(domain.Session{Version: 1, Name: name, Terminals: []domain.Terminal{}}))
}

// checkPlayerConfigName is checkSessionName for a new player configuration.
func checkPlayerConfigName(name string) error {
	if name == "" {
		return nil
	}
	return nameLimit("player-config", domain.ValidatePlayerConfig(
		domain.PlayerConfig{Version: 1, Name: name, Roster: []domain.CharacterRosterEntry{}},
	))
}

// nameLimit turns the domain's validation of a new, empty file named by the
// call into the LIMIT_EXCEEDED refusal of the cap it exceeds, if any.
func nameLimit(of string, validationErr error) error {
	limit, ok := domainLimit(validationErr)
	if !ok {
		return nil
	}
	return limitExceeded(limit, "Название %s превышает предел: %s. Сократите name; ничего не создано.", of, limitMessages[limit])
}

// immediate runs apply at once, as a call that needs no confirmation.
func immediate(ctx context.Context, snapshot Snapshot, apply func(context.Context, Snapshot) (proto.Message, error)) (Reply, error) {
	result, err := apply(ctx, snapshot)
	if err != nil {
		return Reply{}, err
	}
	return Immediate(result), nil
}

// sessionFileResult reports App's answer to a session command: a refusal
// with the Overseer's wording, or the open session.
func sessionFileResult(file SessionFile, done string) (proto.Message, error) {
	if !file.OK {
		return nil, errSessionFile(file)
	}
	result := &agentv1.SessionFileResult{Path: file.Path, Outcome: &agentv1.ActionOutcome{}}
	if file.Session != nil {
		result.Outcome.Effects = []string{done + " " + Quote(file.Session.Name) + " из файла " + file.Path}
		if err := domain.ValidateSession(*file.Session); err != nil {
			result.Validation = []*agentv1.ValidationIssue{sessionValidationIssue(err, *file.Session)}
		}
	}
	return result, nil
}

// errSessionFile refuses a session command App refused, with the
// Overseer's wording.
func errSessionFile(file SessionFile) error {
	if file.BroadcastRunning {
		return errBroadcastRunning()
	}
	return Errorf(agentv1.AgentErrorCode_AGENT_ERROR_CODE_REJECTED, "%s", sessionFileMessages.message(file.Error))
}

// playerConfigFileResult reports App's answer to a player-configuration
// command: a refusal with the Overseer's wording, or the linked
// configuration and its roster.
func playerConfigFileResult(file PlayerConfigFile, done string) (proto.Message, error) {
	switch {
	case file.BroadcastRunning:
		return nil, errBroadcastRunning()
	case !file.OK:
		return nil, Errorf(agentv1.AgentErrorCode_AGENT_ERROR_CODE_REJECTED, "%s", playerConfigFileMessages.message(file.Error))
	}
	result := &agentv1.PlayerConfigFileResult{
		Outcome:   &agentv1.ActionOutcome{Effects: []string{done + " " + file.Path + ", ссылка сессии: " + file.Reference}},
		Path:      file.Path,
		Reference: file.Reference,
		Roster:    characterStates(file.Roster),
	}
	return result, nil
}

// WriteHandoutPack serves write_handout_pack in the order of research R13:
// the session check, where only problems block; the relative link on one
// volume; the run card's FILE guard with rule G; the check that the open
// session is saved at its own path; and the run card's atomic write. It
// never writes a session or a player configuration. The pack renders exactly
// the session revision its check covered and the GM confirmed an overwrite
// for: whenever the open session is no longer that one, another document or
// the same one edited since, it is refused as STALE, whether or not the
// request names the authoring revision or the document of the session
// Claude prepared (FR-029, FR-036, FR-041).
func WriteHandoutPack(overseer Overseer, rules PathRules) Handler {
	return func(ctx context.Context, call *Call) (Reply, error) {
		request := call.Request.(*agentv1.WriteHandoutPackRequest)
		call.Action = "write_handout_pack"
		card := request.GetRunCardPath()
		plan, refused, err := checkHandoutPack(overseer, rules, call, request)
		if err != nil {
			return Reply{}, err
		}
		if refused != nil {
			return Immediate(refused), nil
		}
		if request.RunCardPath == nil {
			return writeHandoutPackNow(ctx, overseer, call, plan, DependencyGuard{}, FileStamp{})
		}
		guard, stamp, err := fileGuard(card)
		if err != nil {
			return Reply{}, err
		}
		if !stamp.Exists {
			return writeHandoutPackNow(ctx, overseer, call, plan, guard, stamp)
		}
		return NeedConfirmation(Confirmation{
			Headline: "Перезаписать карточку ведущего " + card,
			Effects:  []string{overwriteLine(card), "Сессия и player-config не изменятся"},
			// An edit to the checked session, or another document, which
			// continues its authoring revisions, withdraws the overwrite.
			Guard: guard.And(checkedSessionGuard(plan.checked)),
			Stale: staleHandoutPackOverwrite(call, request, plan, card),
			Apply: overwriteHandoutPackApply(overseer, rules, call, request, plan, guard, stamp),
		}), nil
	}
}

// checkHandoutPack runs the checks of a write_handout_pack call before
// anything is written or asked: the run card's path, the request's basis
// on the call's snapshot, research R13 steps 1 and 2, and the basis again
// on the session revision the check covered. Like planHandoutPack, it
// returns the established plan, or the result that reports the problems the
// check found, or an error that refuses the pack for any other reason.
func checkHandoutPack(
	overseer Overseer, rules PathRules, call *Call, request *agentv1.WriteHandoutPackRequest,
) (handoutPlan, *agentv1.HandoutPackResult, error) {
	if request.RunCardPath != nil {
		if err := rules.allow(request.GetRunCardPath(), runCardExtension); err != nil {
			return handoutPlan{}, nil, err
		}
	}
	if err := packBasis(call, request, call.Snapshot); err != nil {
		return handoutPlan{}, nil, err
	}
	plan, refused, err := planHandoutPack(overseer, rules, call.Snapshot)
	if err != nil || refused != nil {
		return plan, refused, err
	}
	if err := packBasis(call, request, plan.checked); err != nil {
		// The session changed between the call and its check.
		return handoutPlan{}, nil, err
	}
	return plan, nil, nil
}

// writeHandoutPackNow writes the pack plan at once, as a call that needs no
// confirmation.
func writeHandoutPackNow(
	ctx context.Context, overseer Overseer, call *Call, plan handoutPlan, card DependencyGuard, stamp FileStamp,
) (Reply, error) {
	result, err := writeHandoutPack(ctx, overseer, call, plan, card, stamp)
	if err != nil {
		return Reply{}, err
	}
	return Immediate(result), nil
}

// staleHandoutPackOverwrite refuses a waiting overwrite of the run card at
// card whose state changed: as STALE for the session when it is no longer
// the one plan checked, otherwise for the changed file.
func staleHandoutPackOverwrite(
	call *Call, request *agentv1.WriteHandoutPackRequest, plan handoutPlan, card string,
) func(Snapshot) error {
	return func(current Snapshot) error {
		if err := packBasis(call, request, current); err != nil {
			return err
		}
		if err := plan.stillOpen(call, current); err != nil {
			return err
		}
		return Errorf(agentv1.AgentErrorCode_AGENT_ERROR_CODE_STALE,
			"Пока перезапись ждала подтверждения, файл %s изменился. Ничего не записано. Проверьте файл и повторите.", card)
	}
}

// overwriteHandoutPackApply returns the confirmed overwrite of the run card
// under the FILE guard card: it checks the session again, as plan's check
// did, and writes the pack only while that session is the one plan
// checked.
func overwriteHandoutPackApply(
	overseer Overseer, rules PathRules, call *Call, request *agentv1.WriteHandoutPackRequest,
	plan handoutPlan, card DependencyGuard, stamp FileStamp,
) func(context.Context, Snapshot) (proto.Message, error) {
	return func(ctx context.Context, current Snapshot) (proto.Message, error) {
		// The session may have changed while the GM decided: check it again.
		if err := packBasis(call, request, current); err != nil {
			return nil, err
		}
		replanned, refused, err := planHandoutPack(overseer, rules, current)
		if err != nil {
			return nil, err
		}
		if refused != nil {
			return refused, nil
		}
		if err := plan.stillOpen(call, replanned.checked); err != nil {
			// The session changed after the guard's last check.
			return nil, err
		}
		return writeHandoutPack(ctx, overseer, call, replanned, card, stamp)
	}
}

// packBasis refuses as STALE a pack whose request names the authoring
// revision or the document of the session Claude prepared when current
// holds another session: one edited since, or another document.
func packBasis(call *Call, request *agentv1.WriteHandoutPackRequest, current Snapshot) error {
	if err := checkBasedOnDocument(request.BasedOnDocument, current); err != nil {
		return err
	}
	if based := request.BasedOnAuthoringRevision; based != nil && *based != current.AuthoringRevision {
		return staleFileCall(call, *based, current)
	}
	return nil
}

// checkedSessionGuard holds while the open document and its authoring
// revision are those of checked, the session a pack checked.
func checkedSessionGuard(checked Snapshot) DependencyGuard {
	return DependencyGuard{
		kind:        GuardAuthoring,
		expect:      documentRevisions(checked.Document, checked.AuthoringRevision),
		fingerprint: func(s Snapshot) string { return documentRevisions(s.Document, s.AuthoringRevision) },
		captured:    AppRevisions{Document: checked.Document, Authoring: checked.AuthoringRevision},
	}
}

// handoutPlan is what the checks of a pack established: the session the
// check covered, the open session's path, its link to the player
// configuration, and the roster's size.
type handoutPlan struct {
	// checked is the snapshot of the session revision the check covered.
	checked     Snapshot
	sessionPath string
	reference   string
	characters  int
}

// stillOpen refuses as STALE a pack whose open session in current is no
// longer the one plan checked: another document, or the same one edited
// since.
func (plan handoutPlan) stillOpen(call *Call, current Snapshot) error {
	if err := checkBasedOnDocument(&plan.checked.Document, current); err != nil {
		return err
	}
	if current.AuthoringRevision != plan.checked.AuthoringRevision {
		return staleFileCall(call, plan.checked.AuthoringRevision, current)
	}
	return nil
}

// planHandoutPack runs research R13 steps 1 and 2 on snapshot, or on a later
// snapshot of the session revision App's check covered when the session
// changed before the check. refused is the result that reports the problems
// the check found; err refuses the pack for any other reason.
func planHandoutPack(overseer Overseer, rules PathRules, snapshot Snapshot) (plan handoutPlan, refused *agentv1.HandoutPackResult, err error) {
	if snapshot.Session == nil {
		return handoutPlan{}, nil, errNoSession()
	}
	check, snapshot := checkedSnapshot(overseer, snapshot)
	switch {
	case !check.OK || snapshot.Session == nil:
		return handoutPlan{}, nil, errNoSession()
	case check.SessionRevision != snapshot.SessionRevision || check.AuthoringRevision != snapshot.AuthoringRevision:
		return handoutPlan{}, nil, Errorf(agentv1.AgentErrorCode_AGENT_ERROR_CODE_STALE,
			"Сессия менялась во время проверки. Ничего не записано; повторите вызов.")
	}
	reference := snapshot.Session.PlayerConfig
	if len(check.Problems) > 0 {
		problems := make([]*agentv1.SessionFinding, 0, len(check.Problems))
		for _, problem := range check.Problems {
			problems = append(problems, sessionFindingToProto(problem))
		}
		return handoutPlan{}, &agentv1.HandoutPackResult{
			Outcome: &agentv1.ActionOutcome{Error: &agentv1.AgentError{
				Code: agentv1.AgentErrorCode_AGENT_ERROR_CODE_REJECTED,
				Message: fmt.Sprintf("Проверка сессии нашла проблемы: %d. Пакет не записан; исправьте их и повторите. "+
					"Заметки проверки пакет не останавливают.", len(problems)),
			}},
			PlayerConfigReference: reference,
			Problems:              problems,
		}, nil
	}

	sessionPath := overseer.Status().SessionPath
	var configPath string
	if snapshot.Coordination != nil && snapshot.Coordination.PlayerConfig != nil {
		configPath = snapshot.Coordination.PlayerConfig.FilePath
	}
	switch {
	case reference == "" || configPath == "":
		return handoutPlan{}, nil, errNoRelativeLink("Сессия не связана с открытым player-config.")
	case filepath.IsAbs(reference):
		return handoutPlan{}, nil, errNoRelativeLink("Сессия ссылается на player-config абсолютным путём %s; нужна ссылка относительно папки сессии. "+
			"Откройте player-config заново через open_player_config.", Quote(reference))
	case filepath.Join(filepath.Dir(sessionPath), reference) != filepath.Clean(configPath):
		return handoutPlan{}, nil, errNoRelativeLink("Ссылка сессии %s не ведёт к открытому player-config %s.", Quote(reference), Quote(configPath))
	}
	if err := rules.relativeLink(sessionPath, configPath); err != nil {
		return handoutPlan{}, nil, err
	}
	characters := 0
	if snapshot.Coordination != nil {
		characters = len(snapshot.Coordination.Roster)
	}
	return handoutPlan{checked: snapshot, sessionPath: sessionPath, reference: reference, characters: characters}, nil, nil
}

// writeHandoutPack runs research R13 steps 4 and 5: it confirms that the
// open session is saved at its own path and is still the revision plan
// checked and the one the request is based on, and then, when the request
// names one, writes the run card that card guards.
func writeHandoutPack(
	ctx context.Context, overseer Overseer, call *Call, plan handoutPlan, card DependencyGuard, stamp FileStamp,
) (proto.Message, error) {
	request := call.Request.(*agentv1.WriteHandoutPackRequest)
	wait, cancel := context.WithTimeout(ctx, sessionSaveTimeout)
	defer cancel()
	saved, err := overseer.SavedSession(wait)
	switch {
	case errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled):
		return nil, errPersistence("Автосохранение сессии не завершилось за 2 секунды. Ничего не записано; повторите позже.")
	case err != nil:
		return nil, errPersistence("Не удалось прочитать файл сессии по её пути. Ничего не записано; проверьте, что файл доступен.")
	case saved.Path != plan.sessionPath || saved.Session.PlayerConfig != plan.reference || saved.Document != plan.checked.Document:
		return nil, Errorf(agentv1.AgentErrorCode_AGENT_ERROR_CODE_STALE,
			"Открытая сессия сменилась во время сборки пакета. Ничего не записано; перечитайте состояние и повторите.")
	case saved.AuthoringRevision != plan.checked.AuthoringRevision:
		return nil, Errorf(agentv1.AgentErrorCode_AGENT_ERROR_CODE_STALE,
			"Сессия изменилась во время сборки пакета: проверена ревизия авторского содержимого %d, а сохранена — %d. "+
				"Ничего не записано; проверьте сессию и повторите.", plan.checked.AuthoringRevision, saved.AuthoringRevision)
	}
	if err := packBasis(call, request, overseer.Snapshot()); err != nil {
		// The session changed while its saves were written.
		return nil, err
	}
	if !holdsSession(saved.File, saved.Session) {
		return nil, errPersistence("Файл сессии %s не совпадает с открытой сессией: автосохранение не завершено или файл изменён "+
			"вне приложения. Ничего не записано. Внесите правку в Смотрителе, чтобы сессия сохранилась, и повторите.", saved.Path)
	}
	result := &agentv1.HandoutPackResult{
		Outcome: &agentv1.ActionOutcome{Effects: []string{"Сессия проверена и сохранена по своему пути: " + saved.Path}},
		Files: []*agentv1.WrittenFile{{
			Path: saved.Path, Kind: agentv1.WrittenFileKind_WRITTEN_FILE_KIND_SESSION, Bytes: uint64(len(saved.File)),
		}},
		PlayerConfigReference: plan.reference,
	}
	if request.RunCardPath == nil {
		return result, nil
	}

	path := request.GetRunCardPath()
	notes := make([]runcard.Note, 0, len(request.GetRunCardNotes()))
	for _, note := range request.GetRunCardNotes() {
		notes = append(notes, runcard.Note{Title: note.GetTitle(), Markdown: note.GetMarkdown()})
	}
	data := runcard.Render(runcard.Input{
		Session: saved.Session, Characters: plan.characters, Header: request.GetRunCardHeader(), Notes: notes,
	})
	if !card.Holds(Snapshot{}) {
		return nil, errGuardStale()
	}
	if err := overseer.WriteRunCard(ctx, path, data); err != nil {
		return nil, errPersistence("Не удалось записать карточку ведущего %s. Проверьте, что папка доступна для записи, и повторите.", path)
	}
	result.Outcome.Effects = append(result.Outcome.Effects, "Записана карточка ведущего: "+path)
	result.Files = append(result.Files, &agentv1.WrittenFile{
		Path: path, Kind: agentv1.WrittenFileKind_WRITTEN_FILE_KIND_RUN_CARD, Bytes: uint64(len(data)), Overwritten: stamp.Exists,
	})
	return result, nil
}

// holdsSession reports whether file holds session: it opens, as the session
// service opens a file, to a session whose encoding is session's. A file the
// application did not write, such as one saved before this feature, holds
// the open session in its own formatting until the first change is saved.
func holdsSession(file []byte, session domain.Session) bool {
	stored, err := domain.DecodeSession(file)
	if err != nil {
		return false
	}
	want, err := domain.EncodeSession(session)
	if err != nil {
		return false
	}
	got, err := domain.EncodeSession(domain.NormalizeTerminalGroups(stored))
	return err == nil && bytes.Equal(got, want)
}

// sessionFindingToProto maps one session-check finding to its agent
// contract form.
func sessionFindingToProto(finding domain.SessionFinding) *agentv1.SessionFinding {
	severity := agentv1.FindingSeverity_FINDING_SEVERITY_NOTE
	if finding.Severity == domain.FindingSeverityProblem {
		severity = agentv1.FindingSeverity_FINDING_SEVERITY_PROBLEM
	}
	return &agentv1.SessionFinding{
		Kind: findingKinds[finding.Kind], Severity: severity, Message: finding.Message,
		TerminalId: finding.TerminalID, NodeId: finding.NodeID, GroupId: finding.GroupID, DeviceId: finding.DeviceID,
		StateId: finding.StateID, TransitionId: finding.TransitionID, ConditionId: finding.ConditionID,
		CharacterId: string(finding.CharacterID),
	}
}

var findingKinds = map[domain.FindingKind]agentv1.FindingKind{
	domain.FindingKindValidation:          agentv1.FindingKind_FINDING_KIND_VALIDATION,
	domain.FindingKindUnrecoverableBlock:  agentv1.FindingKind_FINDING_KIND_UNRECOVERABLE_BLOCK,
	domain.FindingKindGroupMembership:     agentv1.FindingKind_FINDING_KIND_GROUP_MEMBERSHIP,
	domain.FindingKindPlayerConfigMissing: agentv1.FindingKind_FINDING_KIND_PLAYER_CONFIG_MISSING,
	domain.FindingKindCharacterField:      agentv1.FindingKind_FINDING_KIND_CHARACTER_FIELD,
	domain.FindingKindUnreachedState:      agentv1.FindingKind_FINDING_KIND_UNREACHED_STATE,
	domain.FindingKindUnusedTransition:    agentv1.FindingKind_FINDING_KIND_UNUSED_TRANSITION,
	domain.FindingKindEmptyContent:        agentv1.FindingKind_FINDING_KIND_EMPTY_CONTENT,
}

// fileMessages is one area of OVERSEER_ERROR_MESSAGES in overseer.js: the
// Overseer's Russian messages for the errors App reports.
// TestFileErrorMessagesMatchTheOverseer keeps them identical (FR-017).
type fileMessages struct {
	general string
	byText  map[string]string
}

// message returns the Overseer's message for App's error raw: the message
// for raw in any area, as overseerErrorMessage looks it up, or the area's
// general message with the reason.
func (m fileMessages) message(raw string) string {
	for _, area := range []fileMessages{playerConfigFileMessages, sessionFileMessages} {
		if text, ok := area.byText[raw]; ok {
			return text
		}
	}
	if raw == "" {
		return m.general
	}
	return m.general + " Причина: " + raw
}

var sessionFileMessages = fileMessages{
	general: "Не удалось выполнить действие с файлом сессии. Повторите попытку. Если ошибка повторится, сохраните журнал.",
	byText: map[string]string{
		"new session is unavailable":                                        "Создать сессию сейчас нельзя. Перезапустите приложение и повторите.",
		"new session dialog is unavailable":                                 "Окно выбора файла недоступно. Перезапустите приложение и создайте сессию снова.",
		"could not choose a new session destination":                        "Не удалось выбрать место для новой сессии. Нажмите «Новая сессия» и выберите другую папку.",
		"new session was canceled":                                          "Создание сессии прервано. Нажмите «Новая сессия» ещё раз.",
		"could not verify the new session contract":                         "Не удалось проверить новую сессию. Создайте её снова; если ошибка повторится, сохраните журнал.",
		"could not prepare the new session":                                 "Не удалось подготовить новую сессию. Создайте её снова; если ошибка повторится, сохраните журнал.",
		"session storage is unavailable":                                    "Хранилище сессий недоступно. Перезапустите приложение и повторите.",
		"could not write the new session":                                   "Не удалось записать файл сессии. Выберите папку, доступную для записи, и создайте сессию снова.",
		"open session is unavailable":                                       "Открыть сессию сейчас нельзя. Перезапустите приложение и повторите.",
		"open session dialog is unavailable":                                "Окно выбора файла недоступно. Перезапустите приложение и откройте сессию снова.",
		"could not choose a session to open":                                "Не удалось выбрать файл сессии. Нажмите «Открыть сессию» и повторите выбор.",
		"open session was canceled":                                         "Открытие сессии прервано. Нажмите «Открыть сессию» ещё раз.",
		"the bundled demo is read-only; copy it before editing":             "Встроенное демо открыто только для чтения. Создайте его копию и редактируйте её.",
		"could not read the selected session":                               "Не удалось прочитать файл сессии. Проверьте, что файл доступен, и откройте его снова.",
		"the selected file is not a valid version-1 session":                "Выбранный файл не является сессией версии 1. Выберите другой файл.",
		"the selected file does not satisfy the session contract":           "Файл сессии повреждён или заполнен неверно. Выберите другой файл или восстановите его из копии.",
		"demo copy is unavailable":                                          "Скопировать демо сейчас нельзя. Перезапустите приложение и повторите.",
		"demo copy dialog is unavailable":                                   "Окно выбора файла недоступно. Перезапустите приложение и скопируйте демо снова.",
		"could not choose a demo destination":                               "Не удалось выбрать место для копии демо. Повторите копирование и выберите другую папку.",
		"demo copy was canceled":                                            "Копирование демо прервано. Повторите копирование.",
		"could not read the bundled demo":                                   "Не удалось прочитать встроенное демо. Переустановите приложение.",
		"the bundled demo is not a valid version-1 session":                 "Встроенное демо повреждено. Переустановите приложение.",
		"the bundled demo does not satisfy the session contract":            "Встроенное демо заполнено неверно. Переустановите приложение.",
		"the bundled demo player config reference is invalid":               "Встроенное демо ссылается на файл игроков неверно. Переустановите приложение.",
		"could not read the bundled demo player config":                     "Не удалось прочитать файл игроков встроенного демо. Переустановите приложение.",
		"the bundled demo player config is not valid version 1":             "Файл игроков встроенного демо повреждён. Переустановите приложение.",
		"could not create a writable demo player config copy":               "Не удалось записать копию файла игроков демо. Выберите папку, доступную для записи, и повторите.",
		"could not create a writable demo copy":                             "Не удалось записать копию демо. Выберите папку, доступную для записи, и повторите.",
		"player config association was canceled":                            "Сохранение выбора файла игроков прервано. Выберите файл игроков ещё раз.",
		"there is no active session":                                        "Сессия не открыта. Откройте или создайте сессию.",
		"player config path must be absolute":                               "Путь к файлу игроков недействителен. Выберите файл игроков заново.",
		"could not create a relative player config reference":               "Не удалось сохранить путь к файлу игроков относительно сессии. Выберите файл игроков рядом с файлом сессии.",
		"could not verify the player config association":                    "Не удалось проверить выбор файла игроков. Выберите файл ещё раз; если ошибка повторится, сохраните журнал.",
		"could not prepare the player config association":                   "Не удалось подготовить сохранение выбора файла игроков. Выберите файл ещё раз; если ошибка повторится, сохраните журнал.",
		"could not save the player config association":                      "Не удалось записать выбор файла игроков в файл сессии. Проверьте, что файл сессии доступен для записи, и повторите.",
		"active session changed while saving the player config association": "Сессия изменилась во время сохранения выбора файла игроков. Выберите файл игроков ещё раз.",
		"could not save the session":                                        "Не удалось сохранить файл сессии. Проверьте, что файл доступен для записи, и повторите.",
		"session service is shut down":                                      "Приложение завершает работу. Перезапустите его и повторите.",
	},
}

var playerConfigFileMessages = fileMessages{
	general: "Не удалось выполнить действие с файлом игроков. Выберите файл заново или создайте новый.",
	byText: map[string]string{
		"new player config was canceled":                                "Создание файла игроков прервано. Нажмите «Создать файл» ещё раз.",
		"new player config dialog is unavailable":                       "Окно выбора файла недоступно. Перезапустите приложение и создайте файл игроков снова.",
		"could not choose a new player config destination":              "Не удалось выбрать место для файла игроков. Нажмите «Создать файл» и выберите другую папку.",
		"could not verify the new player config contract":               "Не удалось проверить новый файл игроков. Создайте его снова; если ошибка повторится, сохраните журнал.",
		"could not write the new player config":                         "Не удалось записать файл игроков. Выберите папку, доступную для записи, и создайте файл снова.",
		"open player config was canceled":                               "Выбор файла игроков прерван. Нажмите «Выбрать файл» ещё раз.",
		"open player config dialog is unavailable":                      "Окно выбора файла недоступно. Перезапустите приложение и выберите файл игроков снова.",
		"could not choose a player config":                              "Не удалось выбрать файл игроков. Нажмите «Выбрать файл» и повторите выбор.",
		"active session path is invalid":                                "Путь к файлу сессии недействителен. Откройте сессию заново, затем выберите файл игроков.",
		"player config reference must be a relative file path":          "Сессия ссылается на файл игроков по неверному пути. Выберите файл игроков заново.",
		"could not read the player config":                              "Не удалось прочитать файл игроков. Выберите его заново или создайте новый.",
		"the selected file is not a valid version-1 player config":      "Выбранный файл не является файлом игроков версии 1. Выберите другой файл или создайте новый.",
		"the selected file does not satisfy the player config contract": "Выбранный файл игроков повреждён или заполнен неверно. Выберите другой файл или создайте новый.",
		"player config storage is unavailable":                          "Хранилище файлов игроков недоступно. Перезапустите приложение и повторите.",
	},
}
