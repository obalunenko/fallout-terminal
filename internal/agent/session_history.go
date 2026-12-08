package agent

import (
	"reflect"
	"slices"
	"sync"

	"github.com/obalunenko/Fallout-Terminal/v2/internal/domain"
	agentv1 "github.com/obalunenko/Fallout-Terminal/v2/internal/gen/fallout/terminal/agent/v1"
)

const (
	// sessionHistoryLimit bounds how many authoring revisions the agent
	// remembers for stale refusals.
	sessionHistoryLimit = 16
	// sessionRevisionLimit bounds how many session revisions the agent maps
	// to their authoring revision. Live changes advance the session revision
	// without the authoring one, so it holds more of them.
	sessionRevisionLimit = 256
)

// sessionHistory remembers the canonical session at the latest authoring
// revisions the agent saw, in calls and published states, and the authoring
// revision of the latest session revisions. A step or a group replacement
// refused as stale compares the session it was based on with the current one
// to name the changed items (FR-019). Snapshots are immutable, so it keeps
// their sessions without copying them.
type sessionHistory struct {
	mu        sync.Mutex
	revisions []uint64
	sessions  map[uint64]*domain.Session
	// sessionRevisions and authoringOf map a session revision to its
	// authoring revision: the authored content at a session revision is the
	// one at its authoring revision.
	sessionRevisions []uint64
	authoringOf      map[uint64]uint64
}

// record remembers snapshot's session at its authoring revision. The first
// session seen at a revision stays: authored content does not change within
// one authoring revision. The authoring revision of a session revision is
// the latest seen, because a newly opened document starts its session
// revisions again.
func (h *sessionHistory) record(snapshot Snapshot) {
	if snapshot.Session == nil || snapshot.AuthoringRevision == 0 {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.recordSessionRevisionLocked(snapshot.SessionRevision, snapshot.AuthoringRevision)
	if _, ok := h.sessions[snapshot.AuthoringRevision]; ok {
		return
	}
	if h.sessions == nil {
		h.sessions = make(map[uint64]*domain.Session, sessionHistoryLimit)
	}
	h.sessions[snapshot.AuthoringRevision] = snapshot.Session
	h.revisions = append(h.revisions, snapshot.AuthoringRevision)
	if len(h.revisions) > sessionHistoryLimit {
		delete(h.sessions, h.revisions[0])
		h.revisions = slices.Delete(h.revisions, 0, 1)
	}
}

func (h *sessionHistory) recordSessionRevisionLocked(sessionRevision, authoringRevision uint64) {
	if _, ok := h.authoringOf[sessionRevision]; !ok {
		h.sessionRevisions = append(h.sessionRevisions, sessionRevision)
	}
	if h.authoringOf == nil {
		h.authoringOf = make(map[uint64]uint64, sessionRevisionLimit)
	}
	h.authoringOf[sessionRevision] = authoringRevision
	if len(h.sessionRevisions) > sessionRevisionLimit {
		delete(h.authoringOf, h.sessionRevisions[0])
		h.sessionRevisions = slices.Delete(h.sessionRevisions, 0, 1)
	}
}

func (h *sessionHistory) at(authoringRevision uint64) *domain.Session {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.sessions[authoringRevision]
}

// atSessionRevision returns the session at sessionRevision when the history
// still holds it, or nil.
func (h *sessionHistory) atSessionRevision(sessionRevision uint64) *domain.Session {
	h.mu.Lock()
	defer h.mu.Unlock()
	authoringRevision, ok := h.authoringOf[sessionRevision]
	if !ok {
		return nil
	}
	return h.sessions[authoringRevision]
}

// changedItems lists what differs between the authored content of before
// and after, one validation issue per item: the session settings, each
// terminal and menu node, each terminal group, and each device, fault, and
// recovery program. Live values do not count. It returns nil when before is
// unknown.
func changedItems(before, after *domain.Session) []*agentv1.ValidationIssue {
	if before == nil || after == nil {
		return nil
	}
	var items []*agentv1.ValidationIssue
	add := func(code, message string, issue *agentv1.ValidationIssue) {
		issue.Code, issue.Message = code, message
		items = append(items, issue)
	}
	if before.Name != after.Name || before.PlayerConfig != after.PlayerConfig {
		add(itemChanged, "Изменены название сессии или ссылка на player-config.", &agentv1.ValidationIssue{})
	}
	for _, terminal := range after.Terminals {
		changedTerminalItems(terminalByID(before, terminal.ID), terminal, add)
	}
	for _, terminal := range before.Terminals {
		if terminalByID(after, terminal.ID) == nil {
			add(itemRemoved, "Терминал "+Quote(terminal.Name)+" удалён.", &agentv1.ValidationIssue{TerminalId: terminal.ID})
		}
	}
	diffEntities(before.TerminalGroups, after.TerminalGroups,
		func(group domain.TerminalGroup) string { return group.ID },
		func(group domain.TerminalGroup) string { return "Группа " + Quote(group.Name) }, terminalGroupKind, add)
	beforeFacility, afterFacility := authoredFacility(before.Facility), authoredFacility(after.Facility)
	diffEntities(beforeFacility.Devices, afterFacility.Devices,
		func(device domain.FacilityDevice) string { return device.ID },
		func(device domain.FacilityDevice) string { return "Устройство " + Quote(device.Name) },
		string(domain.FacilityEntityKindDevice), add)
	diffEntities(beforeFacility.Conditions, afterFacility.Conditions,
		func(condition domain.DiagnosticCondition) string { return condition.ID },
		func(condition domain.DiagnosticCondition) string {
			return "Неисправность " + Quote(condition.Name)
		},
		string(domain.FacilityEntityKindCondition), add)
	diffEntities(beforeFacility.RecoveryPrograms, afterFacility.RecoveryPrograms,
		func(program domain.RecoveryProgram) string { return program.ID },
		func(program domain.RecoveryProgram) string {
			return "Программа восстановления " + Quote(program.Name)
		},
		string(domain.FacilityEntityKindRecoveryProgram), add)
	return items
}

// changedTerminalItems reports to add, as changedItems lists them, what
// differs between terminal and previous, the terminal with its ID in the
// earlier session, or nil when the terminal is new there: the terminal's
// settings and each of its menu nodes.
func changedTerminalItems(
	previous *domain.Terminal, terminal domain.Terminal, add func(code, message string, issue *agentv1.ValidationIssue),
) {
	subject := "Терминал " + Quote(terminal.Name)
	switch {
	case previous == nil:
		add(itemAdded, subject+" добавлен.", &agentv1.ValidationIssue{TerminalId: terminal.ID})
		return
	case previous.Name != terminal.Name || previous.HackLevel != terminal.HackLevel || previous.IntroText != terminal.IntroText ||
		!reflect.DeepEqual(previous.Extra, terminal.Extra):
		add(itemChanged, subject+": изменены настройки.", &agentv1.ValidationIssue{TerminalId: terminal.ID})
	}
	beforeNodes, afterNodes := nodesByID(previous.Root), nodesByID(terminal.Root)
	walkContent(terminal.Root, func(node domain.ContentNode) {
		target := &agentv1.ValidationIssue{TerminalId: terminal.ID, NodeId: node.ID}
		old, found := beforeNodes[node.ID]
		switch {
		case !found:
			add(itemAdded, subject+": добавлен пункт "+Quote(node.Name)+".", target)
		case old.parentID != afterNodes[node.ID].parentID || !sameNode(old.node, node):
			add(itemChanged, subject+": изменён пункт "+Quote(node.Name)+".", target)
		}
	})
	walkContent(previous.Root, func(node domain.ContentNode) {
		if _, found := afterNodes[node.ID]; !found {
			add(itemRemoved, subject+": удалён пункт "+Quote(node.Name)+".",
				&agentv1.ValidationIssue{TerminalId: terminal.ID, NodeId: node.ID})
		}
	})
}

// The codes of changed items in a stale refusal.
const (
	itemAdded   = "added"
	itemChanged = "changed"
	itemRemoved = "removed"
)

// terminalGroupKind is the entity kind of a changed terminal group.
const terminalGroupKind = "terminal-group"

// changedGroups lists the terminal groups that differ between before and
// after, as changedItems lists them. It returns nil when before is unknown.
func changedGroups(before, after *domain.Session) []*agentv1.ValidationIssue {
	return slices.DeleteFunc(changedItems(before, after), func(item *agentv1.ValidationIssue) bool {
		return item.GetEntityKind() != terminalGroupKind
	})
}

type placedNode struct {
	parentID string
	node     domain.ContentNode
}

// nodesByID indexes a menu tree by node ID with each node's parent.
func nodesByID(root domain.ContentNode) map[string]placedNode {
	nodes := make(map[string]placedNode)
	var visit func(node domain.ContentNode, parentID string)
	visit = func(node domain.ContentNode, parentID string) {
		nodes[node.ID] = placedNode{parentID: parentID, node: node}
		for _, child := range node.Children {
			visit(child, node.ID)
		}
	}
	visit(root, "")
	return nodes
}

// authoredFacility returns facility without its live values: the current
// device states and fault activity.
func authoredFacility(facility *domain.Facility) domain.Facility {
	if facility == nil {
		return domain.Facility{}
	}
	authored := *domain.CloneFacility(facility)
	for index := range authored.Devices {
		authored.Devices[index].CurrentStateID = ""
	}
	for index := range authored.Conditions {
		authored.Conditions[index].CurrentActive = false
	}
	return authored
}

// diffEntities reports the entities of after that before lacks or holds
// differently, and those of before that after lacks.
func diffEntities[T any](
	before, after []T, id, subject func(T) string, kind string,
	add func(code, message string, issue *agentv1.ValidationIssue),
) {
	previous := make(map[string]T, len(before))
	for _, entity := range before {
		previous[id(entity)] = entity
	}
	current := make(map[string]bool, len(after))
	for _, entity := range after {
		current[id(entity)] = true
		target := &agentv1.ValidationIssue{EntityKind: kind, EntityId: id(entity)}
		old, found := previous[id(entity)]
		switch {
		case !found:
			add(itemAdded, subject(entity)+": добавлено.", target)
		case !reflect.DeepEqual(old, entity):
			add(itemChanged, subject(entity)+": изменено.", target)
		}
	}
	for _, entity := range before {
		if !current[id(entity)] {
			add(itemRemoved, subject(entity)+": удалено.", &agentv1.ValidationIssue{EntityKind: kind, EntityId: id(entity)})
		}
	}
}
