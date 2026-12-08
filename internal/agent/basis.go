package agent

import (
	"encoding/json"
	"errors"
	"fmt"
	"sync/atomic"

	agentv1 "github.com/obalunenko/Fallout-Terminal/v2/internal/gen/fallout/terminal/agent/v1"
)

// Basis is the state on which a change Claude makes without asking the GM
// was decided (FR-033, constitution: Local Agent Access, Confirmation). The
// port passes it to App, which checks it under its command lock right
// before the change applies and refuses the change when it no longer holds.
// Nothing has applied then, so the handler returns errDecideAgain and the
// service decides again on the current state: the change now asks the GM
// when it needs the GM's confirmation. The zero Basis always holds; a change
// the GM confirmed is bound by its guard instead.
type Basis struct {
	expect      string
	fingerprint func(Snapshot) string
	moved       *atomic.Bool
}

// Holds reports whether current is still the state b was decided on. It
// remembers when it is not, for Moved.
func (b Basis) Holds(current Snapshot) bool {
	if b.fingerprint == nil || b.fingerprint(current) == b.expect {
		return true
	}
	b.moved.Store(true)
	return false
}

// Moved reports whether App found that b no longer held, so it refused the
// change.
func (b Basis) Moved() bool {
	return b.moved != nil && b.moved.Load()
}

func newBasis(decided Snapshot, fingerprint func(Snapshot) string) Basis {
	return Basis{expect: fingerprint(decided), fingerprint: fingerprint, moved: new(atomic.Bool)}
}

// ViewBasis is the basis of an authoring step that applies at once because
// it leaves the player view of the active terminal as it is (rule A,
// research R8): the terminal players see and, while they see one, the
// document, the facility state, and that terminal's executed commands, from
// which the view was computed. App's own AUTHORING check covers the
// authored content. So the GM showing another terminal, a device change,
// or an executed command before the step saves makes the step decide again.
func ViewBasis(decided Snapshot) Basis {
	return newBasis(decided, playerViewInputs)
}

func playerViewInputs(s Snapshot) string {
	active := s.ActiveTerminalID()
	if active == "" {
		return ""
	}
	var states []byte
	if terminal := terminalByID(s.Session, active); terminal != nil {
		// Marshal sorts the map keys, so equal states give equal bytes.
		states, _ = json.Marshal(terminal.CommandStates)
	}
	return fmt.Sprintf("%q/%d/%d/%s", active, s.Document, s.FacilityRevision(), states)
}

// NoBroadcastBasis is the basis of a live action that applies at once
// because no broadcast runs (rule C): a broadcast that starts before the
// action applies makes it decide again.
func NoBroadcastBasis(decided Snapshot) Basis {
	return newBasis(decided, func(s Snapshot) string { return string(s.BroadcastID()) })
}

// errDecideAgain is a handler's answer when App refused a change that was
// to apply without asking because its Basis moved. Nothing applied, so
// Service.dispatch runs the handler again on a fresh snapshot.
var errDecideAgain = errors.New("the state a change was decided on moved before it applied")

// maxDecisions bounds how often one call decides again (errDecideAgain).
const maxDecisions = 3

// errDecisionKeptMoving refuses a call whose basis moved maxDecisions times
// in a row.
func errDecisionKeptMoving() error {
	return Errorf(agentv1.AgentErrorCode_AGENT_ERROR_CODE_STALE,
		"Пока изменение ждало применения, игра менялась %d раза подряд: активный терминал, трансляция или "+
			"состояние объекта. Ничего не изменено. Перечитайте состояние и повторите.", maxDecisions)
}
