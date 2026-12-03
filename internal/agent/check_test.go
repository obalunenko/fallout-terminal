package agent

import (
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/testing/protocmp"

	"github.com/obalunenko/Fallout-Terminal/v2/internal/domain"
	agentv1 "github.com/obalunenko/Fallout-Terminal/v2/internal/gen/fallout/terminal/agent/v1"
)

// seededCheck is the port's check of the live snapshot's revisions: one
// problem and two notes, in report order.
func seededCheck() SessionCheck {
	return SessionCheck{
		OK: true, SessionRevision: 12, AuthoringRevision: 5,
		Problems: []domain.SessionFinding{{
			Kind: domain.FindingKindUnrecoverableBlock, Severity: domain.FindingSeverityProblem,
			Message:    "Неисправность «Замок заклинило» блокирует команду «Открыть», и её ничто не снимает.",
			TerminalID: "t-gate", NodeID: "n-open", ConditionID: "jam",
		}},
		Notes: []domain.SessionFinding{
			{
				Kind: domain.FindingKindUnreachedState, Severity: domain.FindingSeverityNote,
				Message: "Состояние «Сломана» не достижимо переходами.", DeviceID: "door", StateID: "broken",
			},
			{
				Kind: domain.FindingKindEmptyContent, Severity: domain.FindingSeverityNote,
				Message: "Папка «Архив» пуста.", TerminalID: "t-gate", NodeID: "n-archive",
			},
		},
	}
}

// seededReport is seededCheck in its contract form, written out field by
// field.
func seededReport() *agentv1.SessionCheckReport {
	return &agentv1.SessionCheckReport{
		Revisions: &agentv1.Revisions{SessionRevision: 12, AuthoringRevision: 5},
		Problems: []*agentv1.SessionFinding{{
			Kind:       agentv1.FindingKind_FINDING_KIND_UNRECOVERABLE_BLOCK,
			Severity:   agentv1.FindingSeverity_FINDING_SEVERITY_PROBLEM,
			Message:    "Неисправность «Замок заклинило» блокирует команду «Открыть», и её ничто не снимает.",
			TerminalId: "t-gate", NodeId: "n-open", ConditionId: "jam",
		}},
		Notes: []*agentv1.SessionFinding{
			{
				Kind:     agentv1.FindingKind_FINDING_KIND_UNREACHED_STATE,
				Severity: agentv1.FindingSeverity_FINDING_SEVERITY_NOTE,
				Message:  "Состояние «Сломана» не достижимо переходами.", DeviceId: "door", StateId: "broken",
			},
			{
				Kind:     agentv1.FindingKind_FINDING_KIND_EMPTY_CONTENT,
				Severity: agentv1.FindingSeverity_FINDING_SEVERITY_NOTE,
				Message:  "Папка «Архив» пуста.", TerminalId: "t-gate", NodeId: "n-archive",
			},
		},
	}
}

// newCheckHarness serves check_session over a port whose check is
// seededCheck.
func newCheckHarness(t *testing.T) *serviceHarness {
	t.Helper()
	h := newServiceHarness(t)
	h.register(t, "check_session", CheckSession(h.overseer))
	h.overseer.check = seededCheck()
	return h
}

// startCheck starts check_session as a client with the tasks extension and
// returns the created task.
func startCheck(t *testing.T, h *serviceHarness) Task {
	t.Helper()
	result := h.call(t, "check_session", `{}`, Capabilities{Tasks: true})
	require.NotNil(t, result.Task, "the check runs as a task")
	return *result.Task
}

// reportOf returns the report of the completed check id.
func reportOf(t *testing.T, h *serviceHarness, id string) *agentv1.SessionCheckReport {
	t.Helper()
	task := taskOf(t, h, id)
	require.Equal(t, TaskCompleted, task.Status, "status message %q", task.StatusMessage)
	require.NotNil(t, task.Result)
	require.False(t, task.Result.IsError(), "%v", task.Result.Error)
	report, ok := task.Result.Result.(*agentv1.SessionCheckReport)
	require.True(t, ok)
	return report
}

func TestCheckSessionIsATaskForAClientWithTasks(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newCheckHarness(t)

		task := startCheck(t, h)

		assert.Equal(t, OperationSessionCheck, task.Kind)
		assert.Equal(t, TaskWorking, task.Status, "the handle comes at once")
		assert.Equal(t, 2*time.Second, task.PollInterval)
		assert.Equal(t, time.Hour, task.TTL)
		if diff := cmp.Diff(seededReport(), reportOf(t, h, task.ID), protocmp.Transform()); diff != "" {
			t.Errorf("report mismatch (-want +got):\n%s", diff)
		}
	})
}

func TestCheckSessionRunsSynchronouslyWithoutTasks(t *testing.T) {
	h := newCheckHarness(t)

	complete := h.complete(t, "check_session", `{}`)

	require.False(t, complete.IsError(), "%v", complete.Error)
	if diff := cmp.Diff(seededReport(), complete.Result, protocmp.Transform()); diff != "" {
		t.Errorf("report mismatch (-want +got):\n%s", diff)
	}
}

func TestCheckSessionReportsTheRevisionItChecked(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newCheckHarness(t)
		gate := make(chan struct{})
		h.overseer.checkGate = gate
		task := startCheck(t, h)

		// Edits land while the check runs: it reads the session at 13 and 6,
		// and the session moves on to 14 and 7 before the check ends.
		checked := seededCheck()
		checked.SessionRevision, checked.AuthoringRevision = 13, 6
		h.overseer.mu.Lock()
		h.overseer.check = checked
		h.overseer.mu.Unlock()
		later := liveSnapshot()
		later.SessionRevision, later.AuthoringRevision = 14, 7
		h.publish(later)
		close(gate)

		revisions := reportOf(t, h, task.ID).GetRevisions()
		assert.Equal(t, uint64(13), revisions.GetSessionRevision())
		assert.Equal(t, uint64(6), revisions.GetAuthoringRevision())
	})
}

func TestCheckSessionSeparatesProblemsFromNotes(t *testing.T) {
	h := newCheckHarness(t)

	complete := h.complete(t, "check_session", `{}`)

	report, ok := complete.Result.(*agentv1.SessionCheckReport)
	require.True(t, ok)
	require.Len(t, report.GetProblems(), 1)
	for _, problem := range report.GetProblems() {
		assert.Equal(t, agentv1.FindingSeverity_FINDING_SEVERITY_PROBLEM, problem.GetSeverity())
	}
	require.Len(t, report.GetNotes(), 2)
	for _, note := range report.GetNotes() {
		assert.Equal(t, agentv1.FindingSeverity_FINDING_SEVERITY_NOTE, note.GetSeverity())
	}
}

func TestCheckSessionEndsCancelledOnCancel(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newCheckHarness(t)
		gate := make(chan struct{})
		h.overseer.checkGate = gate
		task := startCheck(t, h)
		require.Equal(t, TaskWorking, taskOf(t, h, task.ID).Status, "the check is still running")

		require.NoError(t, h.svc.Operations().Cancel(task.ID))

		assert.Equal(t, TaskCancelled, taskOf(t, h, task.ID).Status)
		close(gate)
		cancelled := taskOf(t, h, task.ID)
		assert.Equal(t, TaskCancelled, cancelled.Status, "a check that ends after the cancel stays cancelled")
		assert.Nil(t, cancelled.Result)
	})
}

func TestCheckSessionReportIsThePortsCheck(t *testing.T) {
	h := newCheckHarness(t)

	complete := h.complete(t, "check_session", `{}`)

	report, ok := complete.Result.(*agentv1.SessionCheckReport)
	require.True(t, ok)
	assert.Equal(t, seededCheck(), SessionCheckFromReport(report), "the report carries the port's check unchanged")
	if diff := cmp.Diff(seededReport(), seededCheck().Report(), protocmp.Transform()); diff != "" {
		t.Errorf("Report() mismatch (-want +got):\n%s", diff)
	}
}

func TestCheckSessionWithoutASessionIsRefused(t *testing.T) {
	h := newCheckHarness(t)
	h.overseer.set(Snapshot{})
	h.overseer.check = SessionCheck{}

	complete := h.complete(t, "check_session", `{}`)

	require.True(t, complete.IsError())
	assert.Equal(t, agentv1.AgentErrorCode_AGENT_ERROR_CODE_NO_SESSION, complete.Error.GetCode())
}
