package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"
	"github.com/obalunenko/Fallout-Terminal/v2/internal/agent"
	controlservice "github.com/obalunenko/Fallout-Terminal/v2/internal/control"
	"github.com/obalunenko/Fallout-Terminal/v2/internal/diagnostics"
	"github.com/obalunenko/Fallout-Terminal/v2/internal/domain"
	privatev1 "github.com/obalunenko/Fallout-Terminal/v2/internal/gen/fallout/terminal/private/v1"
	liveservice "github.com/obalunenko/Fallout-Terminal/v2/internal/live"
	playerconfigservice "github.com/obalunenko/Fallout-Terminal/v2/internal/playerconfig"
	sessionservice "github.com/obalunenko/Fallout-Terminal/v2/internal/session"
	"github.com/obalunenko/Fallout-Terminal/v2/internal/testutil"
	tunnelservice "github.com/obalunenko/Fallout-Terminal/v2/internal/tunnel"
	updateservice "github.com/obalunenko/Fallout-Terminal/v2/internal/update"
	"github.com/obalunenko/logger"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type maskedCommandExecutionError struct {
	cause error
}

func TestRuntimeAuditLoggingUsesStableAllowlistedFieldsAndSeverity(t *testing.T) {
	t.Parallel()
	recorder := testutil.NewRecordingLogger()
	app := NewAppWithDependencies(t.Context(), AppDependencies{Logger: recorder.WithField("run_id", "run-123")})
	app.recordAuditEvents([]controlservice.AuditEvent{{
		Name: "command.decision", Decision: "decline", Outcome: "declined", SessionID: "session-1", Role: domain.PlayerRoleActive,
		RequestID: "request-1", BroadcastID: "broadcast-1", TerminalID: "terminal-1", CommandID: "command-1",
	}}, 42)
	records := recorder.Records()
	require.Len(t, records, 1)
	assert.Equal(t, "warn", records[0].Level)
	assert.Equal(t, "runtime audit event", records[0].Message)
	assert.Equal(t, "run-123", records[0].Fields["run_id"])
	assert.Equal(t, uint64(42), records[0].Fields["revision"])
	assert.Equal(t, "decline", records[0].Fields["decision"])
	assert.NotContains(t, fmt.Sprintf("%#v", records[0]), "name")
	assert.NotContains(t, fmt.Sprintf("%#v", records[0]), "content")
}

func TestRuntimeAuditLoggingRecordsFaultBlockedRequestFacts(t *testing.T) {
	t.Parallel()
	recorder := testutil.NewRecordingLogger()
	app := NewAppWithDependencies(t.Context(), AppDependencies{Logger: recorder})
	app.recordAuditEvents([]controlservice.AuditEvent{{
		Name: "player.action.outcome", Outcome: "fault-blocked", SessionID: "session-1", RequestID: "request-1",
		BroadcastID: "broadcast-1", TerminalID: "t_demo1", Mode: "navigation-entry",
		Facility: &controlservice.FacilityAuditFacts{
			CorrelationID: "request-1", TerminalID: "t_demo1", EntryID: "n_entry_vault_shutdown",
			Action: controlservice.FacilityAuditActionCapabilityBlock, Outcome: "fault-blocked",
			Capability: domain.FacilityCapabilityViewEntry, ConditionIDs: []string{"air-spore-bloom", "air-spore-bloom"},
		},
	}}, 7)
	records := recorder.Records()
	require.Len(t, records, 1)
	assert.Equal(t, "warn", records[0].Level)
	assert.Equal(t, "fault-blocked", records[0].Fields["outcome"])
	assert.Equal(t, "capability-block", records[0].Fields["facility_action"])
	assert.Equal(t, "view-entry", records[0].Fields["capability"])
	assert.Equal(t, []string{"air-spore-bloom"}, records[0].Fields["condition_ids"])
	assert.Equal(t, "n_entry_vault_shutdown", records[0].Fields["entry_id"])
	assert.Equal(t, "request-1", records[0].Fields["request_id"])
	assert.NotContains(t, records[0].Fields, "command_id")
}

func TestRuntimeAuditSeverityWarnsForEveryRejectedOrFailedOutcome(t *testing.T) {
	t.Parallel()
	tests := []struct {
		outcome string
		want    string
	}{
		{outcome: "failed", want: "warn"},
		{outcome: "declined", want: "warn"},
		{outcome: "rejected", want: "warn"},
		{outcome: "stale", want: "warn"},
		{outcome: "superseded", want: "warn"},
		{outcome: "duplicate", want: "warn"},
		{outcome: "invalid", want: "warn"},
		{outcome: "conflict", want: "warn"},
		{outcome: "interrupted", want: "warn"},
		{outcome: "unassigned", want: "warn"},
		{outcome: "not-controller", want: "warn"},
		{outcome: "controller-disconnected", want: "warn"},
		{outcome: "stale-broadcast", want: "warn"},
		{outcome: "stale-terminal", want: "warn"},
		{outcome: "fault-blocked", want: "warn"},
		{outcome: "accepted", want: "info"},
		{outcome: "replayed", want: "info"},
		{outcome: "succeeded", want: "info"},
		{outcome: "mismatch", want: "info"},
		{outcome: "connected", want: "info"},
	}
	for _, test := range tests {
		t.Run(test.outcome, func(t *testing.T) {
			t.Parallel()
			recorder := testutil.NewRecordingLogger()
			app := NewAppWithDependencies(t.Context(), AppDependencies{Logger: recorder})
			app.recordAuditEvents([]controlservice.AuditEvent{{Name: "command.request_outcome", Outcome: test.outcome, RequestID: "request-1"}}, 1)
			records := recorder.Records()
			require.Len(t, records, 1)
			assert.Equal(t, test.want, records[0].Level)
		})
	}
}

func TestRuntimeAuditLoggingMapsSafeHackContextAndInterruptionReason(t *testing.T) {
	t.Parallel()
	recorder := testutil.NewRecordingLogger()
	app := NewAppWithDependencies(t.Context(), AppDependencies{Logger: recorder.WithField("run_id", "run-123")})
	app.recordAuditEvents([]controlservice.AuditEvent{
		{
			Name: "hack.started", Outcome: "started", SessionID: "session-1", Role: domain.PlayerRoleActive,
			BroadcastID: "broadcast-1", TerminalID: "terminal-1", PuzzleID: "puzzle-1",
			HackLevel: 3, AttemptsMax: 4, AttemptsLeft: 4,
		},
		{
			Name: "hack.interrupted", Outcome: "interrupted", Reason: "terminal-suspended",
			TerminalID: "terminal-1", PuzzleID: "puzzle-1", AttemptsLeft: 2,
		},
	}, 43)
	records := recorder.Records()
	require.Len(t, records, 2)
	assert.Equal(t, 3, records[0].Fields["hack_level"])
	assert.Equal(t, 4, records[0].Fields["attempts_max"])
	assert.Equal(t, 4, records[0].Fields["attempts_left"])
	assert.Equal(t, "terminal-suspended", records[1].Fields["reason"])
	assert.Equal(t, 2, records[1].Fields["attempts_left"])
	assert.NotContains(t, records[1].Fields, "attempts_before")
	assert.NotContains(t, records[1].Fields, "attempts_after")
}

func TestRuntimeFacilityAuditMapsCorrelatedTransitionEvidence(t *testing.T) {
	t.Parallel()

	recorder := testutil.NewRecordingLogger()
	app := NewAppWithDependencies(t.Context(), AppDependencies{
		Logger: recorder.WithField("run_id", "facility-audit-run"),
	})
	events := []controlservice.AuditEvent{
		{
			Name: "facility.request_received", Outcome: "pending", RequestID: "world-action-1",
			BroadcastID: "broadcast-1", TerminalID: "terminal-security", CommandID: "open-door",
			Facility: &controlservice.FacilityAuditFacts{
				CorrelationID: "world-action-1", Action: controlservice.FacilityAuditActionCommand,
				Outcome: "pending", DeviceIDs: []string{"alarm", "security-door"},
				ConditionIDs: []string{"grid-offline"}, PreviousFacilityRevision: 7,
				ResultingFacilityRevision: 7,
			},
		},
		{
			Name: "facility.decision", Decision: "approve", Outcome: "succeeded", RequestID: "world-action-1",
			BroadcastID: "broadcast-1", TerminalID: "terminal-security", CommandID: "open-door",
			Facility: &controlservice.FacilityAuditFacts{
				CorrelationID: "world-action-1", Action: controlservice.FacilityAuditActionCommand,
				Outcome: "succeeded", DeviceIDs: []string{"alarm", "security-door"},
				ConditionIDs: []string{"grid-offline"}, PreviousFacilityRevision: 7,
				ResultingFacilityRevision: 8,
			},
		},
		{
			Name: "facility.reset", Outcome: "succeeded", RequestID: "facility-reset-1",
			Facility: &controlservice.FacilityAuditFacts{
				CorrelationID: "facility-reset-1", Action: controlservice.FacilityAuditActionReset,
				Outcome: "succeeded", DeviceIDs: []string{"alarm", "security-door"},
				ConditionIDs: []string{"grid-offline"}, ResetScope: "facility",
				PreviousFacilityRevision: 8, ResultingFacilityRevision: 9,
			},
		},
		{
			Name: "facility.fault", Outcome: "failed", RequestID: "fault-1",
			Facility: &controlservice.FacilityAuditFacts{
				CorrelationID: "fault-1", Action: controlservice.FacilityAuditActionFault,
				Outcome: "failed", ConditionIDs: []string{"grid-offline"},
				Failure:                  domain.FacilityFailureStaleRevision,
				PreviousFacilityRevision: 9, ResultingFacilityRevision: 9,
			},
		},
	}

	app.recordAuditEvents(events, 61)

	records := recorder.Records()
	require.Len(t, records, len(events))
	for index, event := range events {
		record := records[index]
		require.Equal(t, "runtime audit event", record.Message)
		require.Equal(t, "facility-audit-run", record.Fields["run_id"])
		require.Equal(t, uint64(61), record.Fields["revision"])
		require.Equal(t, event.Name, record.Fields["event"])
		require.Equal(t, event.RequestID, record.Fields["request_id"])
		require.Equal(t, event.Facility.CorrelationID, record.Fields["correlation_id"])
		require.Equal(t, string(event.Facility.Action), record.Fields["facility_action"])
		require.Equal(t, event.Facility.PreviousFacilityRevision, record.Fields["previous_facility_revision"])
		require.Equal(t, event.Facility.ResultingFacilityRevision, record.Fields["resulting_facility_revision"])
		require.Equal(t, event.Facility.DeviceIDs, record.Fields["device_ids"])
		require.Equal(t, event.Facility.ConditionIDs, record.Fields["condition_ids"])
	}
	require.Equal(t, "facility", records[2].Fields["reset_scope"])
	require.Equal(t, string(domain.FacilityFailureStaleRevision), records[3].Fields["facility_failure"])
	require.Equal(t, "warn", records[3].Level)
	require.Equal(t, 2, countAuditCorrelation(records, "world-action-1"),
		"request and authoritative outcome must retain one shared correlation")
}

func TestRetainedFacilityAuditRedactsAuthoredValuesSecretsAndRawErrors(t *testing.T) {
	const (
		authoredLabel   = "AUTHORED REACTOR CONTROL LABEL"
		authoredContent = "PRIVATE ENTRY CONTENT: CORE TEMPERATURE"
		secretValue     = "PLAYER-PASSWORD-CANARY-94"
		rawFailure      = "dial tcp provider.internal: raw persistence error /private/campaign.json"
	)
	directory := t.TempDir()
	retained, err := diagnostics.Open(diagnostics.Options{
		Directory: directory,
		Fallback:  io.Discard,
		RunID:     "facility-redaction-run",
	})
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, retained.Close()) })
	applicationLogger := logger.Init(t.Context(), logger.Params{
		Level: "info", Format: "text", Writer: retained,
	}).WithField("run_id", retained.RunID())
	app := NewAppWithDependencies(t.Context(), AppDependencies{Logger: applicationLogger})

	app.recordAuditEvents([]controlservice.AuditEvent{{
		Name: "facility.decision", Decision: "approve", Outcome: "failed", Reason: rawFailure,
		RequestID: "redacted-action-1", BroadcastID: "broadcast-1",
		TerminalID: "terminal-reactor", CommandID: "scram-reactor",
		Mode: authoredContent, PuzzleID: secretValue, PreviousPuzzleID: authoredLabel,
		Facility: &controlservice.FacilityAuditFacts{
			CorrelationID: "redacted-action-1", Action: controlservice.FacilityAuditActionCommand,
			Outcome: authoredLabel, DeviceIDs: []string{"reactor-core"},
			ConditionIDs: []string{"coolant-fault"}, ResetScope: authoredContent,
			Failure:                  domain.FacilityFailurePersistenceFailed,
			PreviousFacilityRevision: 14, ResultingFacilityRevision: 14,
		},
	}}, 72)
	path := retained.CurrentPath()
	require.NoError(t, retained.Close())

	contents, err := os.ReadFile(path)
	require.NoError(t, err)
	record := string(contents)
	require.Contains(t, record, "event=facility.decision")
	require.Contains(t, record, "correlation_id=redacted-action-1")
	require.Contains(t, record, "facility_action=command")
	require.Contains(t, record, "facility_failure=persistence-failed")
	require.Contains(t, record, "previous_facility_revision=14")
	require.Contains(t, record, "resulting_facility_revision=14")
	for _, forbidden := range []string{authoredLabel, authoredContent, secretValue, rawFailure,
		"provider.internal", "/private/campaign.json"} {
		require.NotContains(t, record, forbidden)
	}
}

func countAuditCorrelation(records []testutil.LogRecord, correlationID string) int {
	count := 0
	for _, record := range records {
		if record.Fields["correlation_id"] == correlationID {
			count++
		}
	}
	return count
}

func (err maskedCommandExecutionError) Error() string {
	return "opaque control failure"
}

func (err maskedCommandExecutionError) Unwrap() error {
	return err.cause
}

func TestCommandExecutionMasterErrorUsesStructuredIdentity(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		err  error
		want string
	}{
		{name: "stale", err: maskedCommandExecutionError{cause: controlservice.ErrCommandExecutionStale}, want: "command execution request is no longer pending"},
		{name: "persistence", err: maskedCommandExecutionError{cause: controlservice.ErrCommandExecutionPersistence}, want: "command execution could not be persisted"},
		{name: "other", err: errors.New("stale wording without identity"), want: "command execution could not be resolved"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, test.want, commandExecutionMasterError(test.err))
		})
	}
}

func TestAppFacilityApprovalReturnsTypedOutcomeAfterCanonicalSessionPublication(t *testing.T) {
	recorder := &callRecorder{}
	canonical := facilityApprovalSessionForAppTest(8, "open")
	initial := &domain.MasterCoordinationState{
		Revision: 12,
		PendingCommandExecution: &domain.MasterPendingCommandExecution{
			RequestID: "facility-request-success",
		},
	}
	resolved := &domain.MasterCoordinationState{Revision: 13}
	coordination := &recordingFacilityCommandExecutionCoordination{
		state:         initial,
		recorder:      recorder,
		resolvedState: resolved,
		facilityResult: &domain.FacilityOperationResult{
			OK: true, Changed: true, CorrelationID: "facility-request-success",
			SessionRevision: 27, PreviousFacilityRevision: 7, ResultingFacilityRevision: 8,
			AffectedDeviceIDs: []string{"security-door"}, Session: &canonical,
		},
	}
	events := &recordingEventSink{recorder: recorder}
	app := NewAppWithDependencies(t.Context(), AppDependencies{Coordination: coordination, Events: events})

	result := app.ResolveCommandExecution(CommandExecutionDecisionPayload{
		RequestID: "facility-request-success",
		Decision:  domain.CommandExecutionApprove,
	})

	require.True(t, result.OK, "ResolveCommandExecution() = %#v", result)
	require.Empty(t, result.Error)
	require.Equal(t, resolved, result.State)
	require.NotNil(t, result.FacilityResult)
	require.Equal(t, domain.FacilityOperationResult{
		OK: true, Changed: true, CorrelationID: "facility-request-success",
		SessionRevision: 27, PreviousFacilityRevision: 7, ResultingFacilityRevision: 8,
		AffectedDeviceIDs: []string{"security-door"}, Session: &canonical,
	}, *result.FacilityResult)
	require.Equal(t, []string{
		"coordinator:resolve-facility-command:facility-request-success:approve",
		"event:coordination-state",
		"event:session-state",
	}, recorder.Calls())

	records := events.Records()
	require.Len(t, records, 2)
	sessionEvent, ok := records[1].Payload.(SessionStateEvent)
	require.True(t, ok, "session-state payload = %#v", records[1].Payload)
	require.Equal(t, uint64(27), sessionEvent.Revision)
	require.Equal(t, &canonical, sessionEvent.Session)
	canonical.Facility.Devices[0].CurrentStateID = "locked"
	require.Equal(t, "open", sessionEvent.Session.Facility.Devices[0].CurrentStateID, "published session must be detached from the coordinator result")
}

func TestAppFacilityApprovalPreservesTypedFailureOutcomes(t *testing.T) {
	tests := []struct {
		name    string
		native  domain.FacilityFailureCode
		private privatev1.FacilityFailureCode
	}{
		{name: "missing reference", native: domain.FacilityFailureMissingReference, private: privatev1.FacilityFailureCode_FACILITY_FAILURE_CODE_MISSING_REFERENCE},
		{name: "invalid transition", native: domain.FacilityFailureInvalidTransition, private: privatev1.FacilityFailureCode_FACILITY_FAILURE_CODE_INVALID_TRANSITION},
		{name: "precondition", native: domain.FacilityFailurePreconditionFailed, private: privatev1.FacilityFailureCode_FACILITY_FAILURE_CODE_PRECONDITION_FAILED},
		{name: "stale", native: domain.FacilityFailureStaleRevision, private: privatev1.FacilityFailureCode_FACILITY_FAILURE_CODE_STALE_REVISION},
		{name: "conflict", native: domain.FacilityFailureConflict, private: privatev1.FacilityFailureCode_FACILITY_FAILURE_CODE_CONFLICT},
		{name: "duplicate", native: domain.FacilityFailureDuplicate, private: privatev1.FacilityFailureCode_FACILITY_FAILURE_CODE_DUPLICATE},
		{name: "invalid configuration", native: domain.FacilityFailureInvalidConfiguration, private: privatev1.FacilityFailureCode_FACILITY_FAILURE_CODE_INVALID_CONFIGURATION},
		{name: "persistence", native: domain.FacilityFailurePersistenceFailed, private: privatev1.FacilityFailureCode_FACILITY_FAILURE_CODE_PERSISTENCE_FAILED},
		{name: "runtime ended", native: domain.FacilityFailureRuntimeContextEnded, private: privatev1.FacilityFailureCode_FACILITY_FAILURE_CODE_RUNTIME_CONTEXT_ENDED},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			recorder := &callRecorder{}
			state := &domain.MasterCoordinationState{Revision: 31}
			coordination := &recordingFacilityCommandExecutionCoordination{
				state:         &domain.MasterCoordinationState{Revision: 30},
				recorder:      recorder,
				resolvedState: state,
				facilityResult: &domain.FacilityOperationResult{
					CorrelationID: "facility-failure", Failure: test.native,
					PreviousFacilityRevision: 5, ResultingFacilityRevision: 5,
					Issues: []domain.FacilityIssue{{Code: test.native, EntityKind: "device"}},
				},
			}
			app := NewAppWithDependencies(t.Context(), AppDependencies{
				Coordination: coordination,
				Events:       &recordingEventSink{recorder: recorder},
			})

			result := app.ResolveCommandExecution(CommandExecutionDecisionPayload{
				RequestID: "facility-failure",
				Decision:  domain.CommandExecutionApprove,
			})

			require.NotNil(t, result.FacilityResult)
			require.False(t, result.FacilityResult.OK)
			require.False(t, result.FacilityResult.Changed)
			require.Equal(t, test.native, result.FacilityResult.Failure)
			semantic, err := facilityOperationResultToPrivate(*result.FacilityResult)
			require.NoError(t, err)
			require.Equal(t, test.private, semantic.GetFailure())
			require.Equal(t, []string{
				"coordinator:resolve-facility-command:facility-failure:approve",
				"event:coordination-state",
			}, recorder.Calls())
		})
	}
}

func TestAppFacilityRejectionUsesExistingRejectedLifecycleWithoutSessionMutation(t *testing.T) {
	recorder := &callRecorder{}
	initial := &domain.MasterCoordinationState{
		Revision: 44,
		PendingCommandExecution: &domain.MasterPendingCommandExecution{
			RequestID: "facility-request-rejected",
		},
	}
	resolved := &domain.MasterCoordinationState{Revision: 45}
	coordination := &recordingFacilityCommandExecutionCoordination{
		state:         initial,
		recorder:      recorder,
		resolvedState: resolved,
		facilityResult: &domain.FacilityOperationResult{
			CorrelationID: "facility-request-rejected",
			Failure:       domain.FacilityFailureRejected,
		},
	}
	events := &recordingEventSink{recorder: recorder}
	app := NewAppWithDependencies(t.Context(), AppDependencies{Coordination: coordination, Events: events})

	result := app.ResolveCommandExecution(CommandExecutionDecisionPayload{
		RequestID: "facility-request-rejected",
		Decision:  domain.CommandExecutionReject,
	})

	require.True(t, result.OK, "a valid rejection decision must retain the existing successful decision lifecycle")
	require.Empty(t, result.Error)
	require.NotNil(t, result.FacilityResult)
	require.Equal(t, domain.FacilityFailureRejected, result.FacilityResult.Failure)
	require.False(t, result.FacilityResult.Changed)
	require.Nil(t, result.State.PendingCommandExecution)
	require.Equal(t, []string{
		"coordinator:resolve-facility-command:facility-request-rejected:reject",
		"event:coordination-state",
	}, recorder.Calls())
	require.Len(t, events.Records(), 1, "rejection must not publish a durable session mutation or a second error event")
}

func facilityApprovalSessionForAppTest(revision uint64, doorState string) domain.Session {
	return domain.Session{
		Version: 1,
		Name:    "Facility approval",
		Terminals: []domain.Terminal{{
			ID: "terminal-security", Name: "Security",
			Root: domain.ContentNode{ID: "root", Type: domain.NodeFolder, Name: "ROOT", Children: []domain.ContentNode{}},
		}},
		Facility: &domain.Facility{
			Revision: revision,
			Devices: []domain.FacilityDevice{{
				ID: "security-door", Name: "Security door", Kind: domain.FacilityDeviceKindDoor,
				InitialStateID: "locked", CurrentStateID: doorState,
				States: []domain.FacilityDeviceState{{ID: "locked", Name: "Locked"}, {ID: "open", Name: "Open"}},
				Transitions: []domain.FacilityDeviceTransition{{
					ID: "open", Name: "Open", SourceStateID: "locked", DestinationStateID: "open",
				}},
			}},
			Conditions:       []domain.DiagnosticCondition{},
			RecoveryPrograms: []domain.RecoveryProgram{},
		},
	}
}

func TestAppSessionCommandsReplaceFacilityBeforeCoordinationPublication(t *testing.T) {
	tests := []struct {
		name      string
		operation string
		run       func(*App) sessionservice.SessionResult
	}{
		{name: "new", operation: "session:create", run: (*App).NewSession},
		{name: "open", operation: "session:open", run: (*App).OpenSession},
		{name: "copy demo", operation: "session:copy-demo", run: (*App).CopyDemo},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			recorder := &callRecorder{}
			loaded := facilityApprovalSessionForAppTest(12, "open")
			sessions := newRecordingFacilityLifecycleSessions(recorder, map[string]sessionservice.SessionResult{
				test.operation: {OK: true, FilePath: "/Campaigns/replacement.json", Session: &loaded},
			})
			coordination := newRecordingFacilityLifecycleCoordination(recorder)
			app := NewAppWithDependencies(t.Context(), AppDependencies{
				Sessions: sessions, Coordination: coordination,
				Events: &recordingEventSink{recorder: recorder},
			})

			result := test.run(app)

			require.True(t, result.OK, "%s() = %#v", test.name, result)
			require.Len(t, coordination.facilities, 1)
			require.Equal(t, uint64(12), coordination.facilities[0].Revision)
			require.Equal(t, "open", coordination.facilities[0].Devices[0].CurrentStateID)
			requireCallsInOrder(t, recorder.Calls(),
				test.operation,
				"session:snapshot",
				"coordinator:replace-facility:12",
				"event:coordination-state",
			)

			result.Session.Facility.Devices[0].CurrentStateID = "locked"
			require.Equal(t, "open", coordination.facilities[0].Devices[0].CurrentStateID,
				"the coordinator must retain a detached facility replacement")
		})
	}
}

func TestAppSessionEpochReplacementDoesNotReuseFacilityOrPublicationOrdering(t *testing.T) {
	recorder := &callRecorder{}
	first := facilityApprovalSessionForAppTest(7, "open")
	second := facilityApprovalSessionForAppTest(7, "locked")
	legacy := domain.Session{Version: 1, Name: "Legacy", Terminals: []domain.Terminal{}}
	sessions := newRecordingFacilityLifecycleSessions(recorder, map[string]sessionservice.SessionResult{
		"session:create":    {OK: true, FilePath: "/Campaigns/first.json", Session: &first},
		"session:open":      {OK: true, FilePath: "/Campaigns/second.json", Session: &second},
		"session:copy-demo": {OK: true, FilePath: "/Campaigns/legacy.json", Session: &legacy},
	})
	coordination := newRecordingFacilityLifecycleCoordination(recorder)
	app := NewAppWithDependencies(t.Context(), AppDependencies{
		Sessions: sessions, Coordination: coordination,
		Events: &recordingEventSink{recorder: recorder},
	})
	app.publishSessionState(SessionStateEvent{Revision: 20, Session: &first})
	recorder.Reset()

	require.True(t, app.NewSession().OK)
	require.True(t, app.OpenSession().OK)
	require.True(t, app.CopyDemo().OK)
	app.publishSessionState(SessionStateEvent{Revision: 1, Session: &legacy})

	require.Len(t, coordination.facilities, 3)
	require.Equal(t, "open", coordination.facilities[0].Devices[0].CurrentStateID)
	require.Equal(t, "locked", coordination.facilities[1].Devices[0].CurrentStateID)
	require.Nil(t, coordination.facilities[2], "a legacy document must explicitly clear the prior facility")
	require.Equal(t, 3, countRecordedCall(recorder.Calls(), "event:coordination-state"))
	require.Equal(t, 1, countRecordedCall(recorder.Calls(), "event:session-state"),
		"a new document epoch must accept its lower durable revision")
	requireCallsInOrder(t, recorder.Calls(),
		"coordinator:replace-facility:7",
		"event:coordination-state",
		"coordinator:replace-facility:7",
		"event:coordination-state",
		"coordinator:replace-facility:none",
		"event:coordination-state",
		"event:session-state",
	)
}

func TestAppReloadRestoresFacilityBeforePlayerPublication(t *testing.T) {
	tests := []struct {
		name   string
		update *recordingFacilityLifecycleUpdates
	}{
		{name: "application reload"},
		{name: "self update restart", update: &recordingFacilityLifecycleUpdates{snapshot: updateservice.UpdateSnapshot{
			Revision: 9, AttemptID: "update-handoff", State: updateservice.UpdateStateApplying,
		}}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			recorder := &callRecorder{}
			loaded := facilityApprovalSessionForAppTest(15, "open")
			sessions := newRecordingFacilityLifecycleSessions(recorder, nil)
			sessions.active = sessionservice.ActiveSession{
				Path: "/Campaigns/restored.json", Session: &loaded,
				SaveState: sessionservice.SaveStateSaved, SavedRevision: 28, RequestedRevision: 28,
			}
			coordination := newRecordingFacilityLifecycleCoordination(recorder)
			player := &recordingPlayerServer{recorder: recorder, info: domain.ServerInfo{
				IP: "127.0.0.1", Port: 3690, URL: "http://127.0.0.1:3690",
			}}
			if test.update != nil {
				test.update.recorder = recorder
			}
			app := NewAppWithDependencies(t.Context(), AppDependencies{
				Sessions: sessions, Coordination: coordination, Player: player,
				Events:  &recordingEventSink{recorder: recorder},
				Desktop: &recordingDesktop{recorder: recorder}, Updates: test.update,
			})

			require.NoError(t, app.Start(t.Context()))
			t.Cleanup(func() {
				cleanupContext, cancel := context.WithTimeout(context.WithoutCancel(t.Context()), time.Second)
				defer cancel()
				require.NoError(t, app.Shutdown(cleanupContext))
			})

			require.Len(t, coordination.facilities, 1)
			require.Equal(t, uint64(15), coordination.facilities[0].Revision)
			requireCallsInOrder(t, recorder.Calls(),
				"session:snapshot",
				"coordinator:replace-facility:15",
				"event:coordination-state",
				"player:start",
				"event:server-info",
			)
			if test.update != nil {
				require.Equal(t, string(updateservice.UpdateStateApplying), app.GetApplicationUpdateStatus().State)
				requireCallsInOrder(t, recorder.Calls(),
					"coordinator:replace-facility:15",
					"event:server-info",
					"update:status",
				)
			}
		})
	}
}

func TestMasterEventDeferralDiscardPreservesConcurrentUnrelatedSnapshot(t *testing.T) {
	t.Parallel()

	events := &recordingEventSink{recorder: &callRecorder{}}
	app := NewAppWithDependencies(t.Context(), AppDependencies{Events: events})
	router := &coordinationEffectRouter{}
	router.Bind(nil, app)
	deferral := router.DeferMasterEvents()
	facilityState := &domain.MasterCoordinationState{Revision: 41, FacilityRevision: new(uint64(8))}
	unrelatedState := &domain.MasterCoordinationState{Revision: 42, FacilityRevision: new(uint64(7))}

	var enqueued sync.WaitGroup
	enqueued.Go(func() {
		router.Enqueue(controlservice.Effect{Master: facilityState})
	})
	enqueued.Go(func() {
		router.Enqueue(controlservice.Effect{Master: unrelatedState})
	})
	enqueued.Wait()
	deferral.Discard(facilityState)

	records := events.Records()
	require.Len(t, records, 1)
	published, ok := records[0].Payload.(*domain.MasterCoordinationState)
	require.True(t, ok)
	require.Equal(t, unrelatedState.Revision, published.Revision)
}

func TestInspectFacilityDependenciesIsRevisionGuardedDetachedAndReadOnly(t *testing.T) {
	recorder := &callRecorder{}
	canonical := facilityApprovalSessionForAppTest(8, "locked")
	canonical.Terminals[0].Root.Children = []domain.ContentNode{{
		ID: "open-door", Type: domain.NodeCommand, Name: "OPEN DOOR", Text: "Door opened.",
		StateChange: &domain.StateChangeConfig{
			CompletedName: "DOOR OPEN", ConfirmationText: "Open the door?",
			FacilityAction: &domain.FacilityActionConfig{Transitions: &domain.FacilityTransitionList{
				Transitions: []domain.FacilityTransitionRequest{{DeviceID: "security-door", TransitionID: "open"}},
			}},
		},
	}}
	sessions := &loggingSessionCommands{active: sessionservice.ActiveSession{
		Session: &canonical, RequestedRevision: 18, SavedRevision: 18, SaveState: sessionservice.SaveStateSaved,
	}}
	report, issues := domain.BuildFacilityDependencyReport(canonical, domain.FacilityEntityReference{
		Kind: domain.FacilityEntityKindDevice, EntityID: "security-door",
	})
	require.Empty(t, issues)
	coordination := &recordingFacilityOperationsCoordination{
		inspectionResult: controlservice.FacilityDependencyInspectionResult{
			OK: true, FacilityRevision: 8, Report: &report,
		},
	}
	events := &recordingEventSink{recorder: recorder}
	app := NewAppWithDependencies(t.Context(), AppDependencies{
		Sessions: sessions, Coordination: coordination, Events: events,
	})

	result := app.InspectFacilityDependencies(FacilityDependencyInspectionPayload{
		Target: &domain.FacilityEntityReference{
			Kind: domain.FacilityEntityKindDevice, EntityID: "security-door",
		},
		ExpectedSessionRevision: 18, ExpectedFacilityRevision: 8,
	})

	require.True(t, result.OK, "InspectFacilityDependencies() = %#v", result)
	require.Empty(t, result.Failure)
	require.NotNil(t, result.Report)
	require.NotEmpty(t, result.Report.Dependencies)
	require.Empty(t, recorder.Calls(), "inspection must not publish runtime events")
	require.Empty(t, events.Records())
	result.Report.Dependencies[0].SourceID = "mutated"
	repeated := app.InspectFacilityDependencies(FacilityDependencyInspectionPayload{
		Target: &domain.FacilityEntityReference{
			Kind: domain.FacilityEntityKindDevice, EntityID: "security-door",
		},
		ExpectedSessionRevision: 18, ExpectedFacilityRevision: 8,
	})
	require.NotEqual(t, "mutated", repeated.Report.Dependencies[0].SourceID)

	stale := app.InspectFacilityDependencies(FacilityDependencyInspectionPayload{
		Target: &domain.FacilityEntityReference{
			Kind: domain.FacilityEntityKindDevice, EntityID: "security-door",
		},
		ExpectedSessionRevision: 17, ExpectedFacilityRevision: 8,
	})
	require.False(t, stale.OK)
	require.Equal(t, domain.FacilityFailureStaleRevision, stale.Failure)
	require.Equal(t, uint64(18), stale.SessionRevision)
	require.Equal(t, uint64(8), stale.FacilityRevision)
	require.Empty(t, events.Records())

	sessions.active.RequestedRevision = 19
	pending := app.InspectFacilityDependencies(FacilityDependencyInspectionPayload{
		Target: &domain.FacilityEntityReference{
			Kind: domain.FacilityEntityKindDevice, EntityID: "security-door",
		},
		ExpectedSessionRevision: 18, ExpectedFacilityRevision: 8,
	})
	require.False(t, pending.OK)
	require.Equal(t, domain.FacilityFailureStaleRevision, pending.Failure)
	require.Equal(t, uint64(18), pending.SessionRevision)
	require.Equal(t, uint64(8), pending.FacilityRevision)
	require.Empty(t, events.Records())
}

func TestInspectFacilityDependenciesRequiresCoordinatorCapability(t *testing.T) {
	t.Parallel()

	canonical := facilityApprovalSessionForAppTest(8, "locked")
	sessions := &loggingSessionCommands{active: sessionservice.ActiveSession{
		Session: &canonical, RequestedRevision: 18, SavedRevision: 18, SaveState: sessionservice.SaveStateSaved,
	}}
	app := NewAppWithDependencies(t.Context(), AppDependencies{Sessions: sessions})

	result := app.InspectFacilityDependencies(FacilityDependencyInspectionPayload{
		Target: &domain.FacilityEntityReference{
			Kind: domain.FacilityEntityKindDevice, EntityID: "security-door",
		},
		ExpectedSessionRevision: 18, ExpectedFacilityRevision: 8,
	})

	require.False(t, result.OK)
	require.Equal(t, domain.FacilityFailureRuntimeContextEnded, result.Failure)
	require.Nil(t, result.Report)
}

func TestPrivateFacilityInspectionPreviewAndResetRequestsPreserveTypedFields(t *testing.T) {
	t.Parallel()

	inspection := &privatev1.InspectFacilityDependenciesRequest{
		Target: &privatev1.FacilityEntityReference{
			Kind: privatev1.FacilityEntityKind_FACILITY_ENTITY_KIND_DEVICE, EntityId: "security-door",
		},
		ExpectedSessionRevision: 18, ExpectedFacilityRevision: 7,
	}
	require.Equal(t, privatev1.FacilityEntityKind_FACILITY_ENTITY_KIND_DEVICE, inspection.GetTarget().GetKind())
	require.Equal(t, "security-door", inspection.GetTarget().GetEntityId())
	require.Equal(t, uint64(18), inspection.GetExpectedSessionRevision())
	require.Equal(t, uint64(7), inspection.GetExpectedFacilityRevision())

	devicePreview := &privatev1.PreviewFacilityRequest{
		ExpectedFacilityRevision: 0,
		TerminalId:               "terminal-security",
		Preview: &privatev1.PreviewFacilityRequest_DeviceState{DeviceState: &privatev1.PreviewFacilityDeviceState{
			DeviceId: "security-door",
			StateId:  "open",
		}},
	}
	require.Zero(t, devicePreview.GetExpectedFacilityRevision())
	require.Equal(t, "terminal-security", devicePreview.GetTerminalId())
	require.Equal(t, "security-door", devicePreview.GetDeviceState().GetDeviceId())
	require.Equal(t, "open", devicePreview.GetDeviceState().GetStateId())
	require.Nil(t, devicePreview.GetCondition())

	conditionPreview := &privatev1.PreviewFacilityRequest{
		ExpectedFacilityRevision: 7,
		TerminalId:               "terminal-security",
		Preview: &privatev1.PreviewFacilityRequest_Condition{Condition: &privatev1.PreviewFacilityCondition{
			ConditionId: "door-offline",
			Active:      false,
		}},
	}
	require.Equal(t, uint64(7), conditionPreview.GetExpectedFacilityRevision())
	require.NotNil(t, conditionPreview.GetCondition(), "inactive remains an explicit condition preview variant")
	require.False(t, conditionPreview.GetCondition().GetActive())
	require.Nil(t, conditionPreview.GetDeviceState())

	deviceReset := &privatev1.ResetFacilityDeviceRequest{
		DeviceId: "security-door", ExpectedFacilityRevision: 7, CorrelationId: "reset-device-7",
	}
	require.Equal(t, "security-door", deviceReset.GetDeviceId())
	require.Equal(t, uint64(7), deviceReset.GetExpectedFacilityRevision())
	require.Equal(t, "reset-device-7", deviceReset.GetCorrelationId())

	sceneReset := &privatev1.ResetSceneRequest{
		ExpectedSessionRevision: 18, ExpectedFacilityRevision: 7, CorrelationId: "reset-scene-7",
	}
	require.Equal(t, uint64(18), sceneReset.GetExpectedSessionRevision())
	require.Equal(t, uint64(7), sceneReset.GetExpectedFacilityRevision())
	require.Equal(t, "reset-scene-7", sceneReset.GetCorrelationId())

	typedFailure := &privatev1.PreviewFacilityResult{
		Failure: privatev1.FacilityFailureCode_FACILITY_FAILURE_CODE_MISSING_REFERENCE,
		Issues: []*privatev1.FacilityIssue{{
			Code:       privatev1.FacilityFailureCode_FACILITY_FAILURE_CODE_MISSING_REFERENCE,
			EntityKind: "condition",
			EntityId:   new("door-offline"),
		}},
		FacilityRevision: 7,
	}
	require.False(t, typedFailure.GetOk())
	require.Equal(t, privatev1.FacilityFailureCode_FACILITY_FAILURE_CODE_MISSING_REFERENCE, typedFailure.GetFailure())
	require.Equal(t, "door-offline", typedFailure.GetIssues()[0].GetEntityId())
}

func TestAppPreviewFacilityReturnsDetachedProjectionWithoutPublishing(t *testing.T) {
	t.Parallel()

	preview := &domain.PublicLiveState{
		TerminalID: "terminal-security", TerminalName: "Security",
		Tree:         domain.ContentNode{ID: "root", Type: domain.NodeFolder, Name: "SECURITY [OPEN]", Children: []domain.ContentNode{}},
		Nav:          domain.NavState{Mode: "list"},
		Presentation: domain.ControllerTerminalPresentation{Kind: domain.ControllerTerminalPresentationNone},
		Effects:      []domain.TerminalPresentationEffect{domain.TerminalPresentationEffectDisplayUnstable},
	}
	coordination := &recordingFacilityOperationsCoordination{
		previewResult: controlservice.FacilityPreviewResult{
			OK: true, FacilityRevision: 7, Terminal: preview,
		},
	}
	events := &recordingEventSink{}
	app := NewAppWithDependencies(t.Context(), AppDependencies{Coordination: coordination, Events: events})

	result := app.PreviewFacility(FacilityPreviewPayload{
		ExpectedFacilityRevision: 7,
		TerminalID:               "terminal-security",
		DeviceState: &domain.FacilityDeviceStatePreview{
			DeviceID: "security-door", StateID: "open",
		},
	})

	require.True(t, result.OK, "PreviewFacility() = %#v", result)
	require.Empty(t, result.Failure)
	require.Equal(t, uint64(7), result.FacilityRevision)
	require.Equal(t, preview, result.Terminal)
	require.Len(t, coordination.previewRequests, 1)
	require.Equal(t, domain.FacilityPreview{
		ExpectedFacilityRevision: 7,
		TerminalID:               "terminal-security",
		DeviceState: &domain.FacilityDeviceStatePreview{
			DeviceID: "security-door", StateID: "open",
		},
	}, coordination.previewRequests[0])
	require.Empty(t, events.Records(), "preview must not publish session, coordination, or player state")

	result.Terminal.Tree.Name = "mutated result"
	result.Terminal.Effects[0] = domain.TerminalPresentationEffectUnspecified
	require.Equal(t, "SECURITY [OPEN]", preview.Tree.Name)
	require.Equal(t, domain.TerminalPresentationEffectDisplayUnstable, preview.Effects[0])
}

func TestAppFacilityResetsAcceptCanonicalNewerRevisionAndPublishOnce(t *testing.T) {
	t.Parallel()

	for _, test := range []struct {
		name        string
		correlation string
		invoke      func(*App) domain.FacilityOperationResult
		wantCall    string
		wantDevices []string
		wantRequest func(*testing.T, *recordingFacilityOperationsCoordination)
	}{
		{
			name: "single device", correlation: "reset-device-7",
			invoke: func(app *App) domain.FacilityOperationResult {
				return app.ResetFacilityDevice(FacilityDeviceResetPayload{
					DeviceID: "security-door", ExpectedFacilityRevision: 7, CorrelationID: "reset-device-7",
				})
			},
			wantCall:    "coordinator:reset-facility-device",
			wantDevices: []string{"security-door"},
			wantRequest: func(t *testing.T, coordination *recordingFacilityOperationsCoordination) {
				t.Helper()
				require.Equal(t, []controlservice.FacilityDeviceResetRequest{{
					DeviceID: "security-door", ExpectedFacilityRevision: 7, CorrelationID: "reset-device-7",
					Actor: domain.FacilityChangeActorOverseer,
				}}, coordination.deviceResetRequests)
			},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			recorder := &callRecorder{}
			canonical := facilityApprovalSessionForAppTest(8, "locked")
			canonical.Facility.Devices = append(canonical.Facility.Devices, domain.FacilityDevice{
				ID: "reactor", Name: "Reactor", Kind: domain.FacilityDeviceKindReactor,
				InitialStateID: "online", CurrentStateID: "online",
				States: []domain.FacilityDeviceState{{ID: "online", Name: "Online"}},
			})
			state := &domain.MasterCoordinationState{Revision: 44, FacilityRevision: new(uint64(8))}
			operation := &domain.FacilityOperationResult{
				OK: true, Changed: true, CorrelationID: test.correlation,
				SessionRevision: 19, PreviousFacilityRevision: 7, ResultingFacilityRevision: 8,
				AffectedDeviceIDs: slices.Clone(test.wantDevices), Session: &canonical,
			}
			coordination := &recordingFacilityOperationsCoordination{
				recordingCoordinationService: recordingCoordinationService{
					state: &domain.MasterCoordinationState{Revision: 40, FacilityRevision: new(uint64(7))},
				},
				recorder: recorder, state: state, resetResult: operation,
			}
			events := &recordingEventSink{recorder: recorder}
			router := &coordinationEffectRouter{}
			coordination.enqueue = router.Enqueue
			app := NewAppWithDependencies(t.Context(), AppDependencies{
				Coordination: coordination, CoordinationEvents: router, Events: events,
			})
			router.Bind(nil, app)

			result := test.invoke(app)

			require.True(t, result.OK, "reset() = %#v", result)
			require.True(t, result.Changed)
			require.Equal(t, uint64(8), result.ResultingFacilityRevision)
			require.Equal(t, []string{
				test.wantCall,
				"event:session-state",
				"event:coordination-state",
			}, recorder.Calls())
			require.Len(t, events.Records(), 2)
			test.wantRequest(t, coordination)

			result.Session.Facility.Devices[0].Name = "mutated result"
			require.Equal(t, "Security door", canonical.Facility.Devices[0].Name)
		})
	}
}

func TestAppFacilityPreviewPreservesTypedFailuresWithoutEvents(t *testing.T) {
	t.Parallel()

	issues := []domain.FacilityIssue{{
		Code: domain.FacilityFailureStaleRevision, EntityKind: "facility", EntityID: new("security-door"),
	}}
	coordination := &recordingFacilityOperationsCoordination{
		previewResult: controlservice.FacilityPreviewResult{
			Failure: domain.FacilityFailureStaleRevision, Issues: slices.Clone(issues), FacilityRevision: 8,
		},
	}
	events := &recordingEventSink{}
	app := NewAppWithDependencies(t.Context(), AppDependencies{Coordination: coordination, Events: events})

	result := app.PreviewFacility(FacilityPreviewPayload{
		ExpectedFacilityRevision: 7, TerminalID: "terminal-security",
		Condition: &domain.FacilityConditionPreview{ConditionID: "door-offline", Active: true},
	})

	require.False(t, result.OK)
	require.Equal(t, domain.FacilityFailureStaleRevision, result.Failure)
	require.Equal(t, uint64(8), result.FacilityRevision)
	require.Equal(t, issues, result.Issues)
	require.Nil(t, result.Terminal)
	require.Empty(t, events.Records())
}

func TestAppFacilityPlayChangesPublishTheCanonicalSessionThenCoordinationOnce(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		call       appFacilityPlayCall
		devices    []string
		conditions []string
	}{
		{
			name:    "card transition with a fault effect",
			call:    appFacilityPlayTransition("security-door", "open", 7, "play-transition"),
			devices: []string{"security-door"}, conditions: []string{"door-offline"},
		},
		{
			name:    "card transition without fault effects",
			call:    appFacilityPlayTransition("security-door", "open", 7, "play-transition-plain"),
			devices: []string{"security-door"},
		},
		{
			name:    "forced change",
			call:    appFacilityPlayForce("security-door", "open", 7, "play-force"),
			devices: []string{"security-door"},
		},
		{
			name:       "fault switch",
			call:       appFacilityPlayFault("door-offline", true, 7, "play-fault"),
			conditions: []string{"door-offline"},
		},
		{
			name:       "terminal-scoped fault switch",
			call:       appFacilityPlayFault("terminal-glitch", false, 7, "play-fault-terminal"),
			conditions: []string{"terminal-glitch"},
		},
		{
			name:    "device reset",
			call:    appFacilityPlayReset("security-door", 7, "play-reset"),
			devices: []string{"security-door"}, conditions: []string{"door-offline"},
		},
		{
			name:       "device reset of faults only",
			call:       appFacilityPlayReset("security-door", 7, "play-reset-faults"),
			conditions: []string{"door-offline"},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			canonical := appFacilityPlaySession(8)
			operation := &domain.FacilityOperationResult{
				OK: true, Changed: true, CorrelationID: test.call.correlationID,
				SessionRevision: 19, PreviousFacilityRevision: 7, ResultingFacilityRevision: 8,
				AffectedDeviceIDs: test.devices, AffectedConditionIDs: test.conditions, Session: &canonical,
			}
			app, coordination, events, recorder := newFacilityPlayAppForTest(t, operation, nil)

			result := test.call.invoke(app)

			require.True(t, result.OK, "play change = %#v", result)
			require.True(t, result.Changed)
			require.Empty(t, cmp.Diff(*operation, result, cmpopts.EquateEmpty()))
			require.Equal(t, []any{test.call.request}, coordination.requests)
			require.Equal(t, []string{test.call.coordinatorCall, "event:session-state", "event:coordination-state"},
				recorder.Calls(), "the canonical session must be published before the coordination state that carries the feed")
			records := events.Records()
			require.Len(t, records, 2)
			published, ok := records[0].Payload.(SessionStateEvent)
			require.True(t, ok, "session-state payload = %#v", records[0].Payload)
			require.Equal(t, uint64(19), published.Revision)
			require.Empty(t, cmp.Diff(&canonical, published.Session))

			result.Session.Facility.Devices[0].Name = "mutated result"
			require.Equal(t, "Security door", canonical.Facility.Devices[0].Name, "the result must be detached")
		})
	}
}

// TestAppFacilityPlayHelpersPassTheirActor covers FR-058 and research R12:
// the helpers behind the four play methods hand their actor to the
// coordinator with an otherwise identical request, so an agent change differs
// from the Overseer's only in its attribution.
func TestAppFacilityPlayHelpersPassTheirActor(t *testing.T) {
	t.Parallel()

	const agent = domain.FacilityChangeActorAgent
	tests := []struct {
		name         string
		overseer     appFacilityPlayCall
		agent        func(*App) domain.FacilityOperationResult
		agentRequest any
		devices      []string
		conditions   []string
	}{
		{
			name:     "card transition",
			overseer: appFacilityPlayTransition("security-door", "open", 7, "actor-transition"),
			agent: func(app *App) domain.FacilityOperationResult {
				return app.applyFacilityDeviceTransition(t.Context(), FacilityDeviceTransitionPayload{
					DeviceID: "security-door", TransitionID: "open", ExpectedFacilityRevision: 7, CorrelationID: "actor-transition",
				}, agent, anyDocument, nil)
			},
			agentRequest: controlservice.FacilityDeviceTransitionRequest{
				DeviceID: "security-door", TransitionID: "open", ExpectedFacilityRevision: 7,
				CorrelationID: "actor-transition", Actor: agent,
			},
			devices: []string{"security-door"},
		},
		{
			name:     "forced change",
			overseer: appFacilityPlayForce("security-door", "open", 7, "actor-force"),
			agent: func(app *App) domain.FacilityOperationResult {
				return app.forceFacilityDeviceState(t.Context(), FacilityDeviceForcePayload{
					DeviceID: "security-door", StateID: "open", ExpectedFacilityRevision: 7, CorrelationID: "actor-force",
				}, agent, anyDocument, nil)
			},
			agentRequest: controlservice.FacilityDeviceForceRequest{
				DeviceID: "security-door", StateID: "open", ExpectedFacilityRevision: 7,
				CorrelationID: "actor-force", Actor: agent,
			},
			devices: []string{"security-door"},
		},
		{
			name:     "fault switch",
			overseer: appFacilityPlayFault("door-offline", true, 7, "actor-fault"),
			agent: func(app *App) domain.FacilityOperationResult {
				return app.setFacilityConditionActive(t.Context(), FacilityConditionActivePayload{
					ConditionID: "door-offline", Active: true, ExpectedFacilityRevision: 7, CorrelationID: "actor-fault",
				}, agent, anyDocument, nil)
			},
			agentRequest: controlservice.FacilityConditionActiveRequest{
				ConditionID: "door-offline", Active: true, ExpectedFacilityRevision: 7,
				CorrelationID: "actor-fault", Actor: agent,
			},
			conditions: []string{"door-offline"},
		},
		{
			name:     "device reset",
			overseer: appFacilityPlayReset("security-door", 7, "actor-reset"),
			agent: func(app *App) domain.FacilityOperationResult {
				return app.resetFacilityDevice(t.Context(), FacilityDeviceResetPayload{
					DeviceID: "security-door", ExpectedFacilityRevision: 7, CorrelationID: "actor-reset",
				}, agent, anyDocument)
			},
			agentRequest: controlservice.FacilityDeviceResetRequest{
				DeviceID: "security-door", ExpectedFacilityRevision: 7, CorrelationID: "actor-reset", Actor: agent,
			},
			devices: []string{"security-door"},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			canonical := appFacilityPlaySession(8)
			operation := &domain.FacilityOperationResult{
				OK: true, Changed: true, CorrelationID: test.overseer.correlationID,
				SessionRevision: 19, PreviousFacilityRevision: 7, ResultingFacilityRevision: 8,
				AffectedDeviceIDs: test.devices, AffectedConditionIDs: test.conditions, Session: &canonical,
			}
			overseerApp, overseerCoordination, _, overseerCalls := newFacilityPlayAppForTest(t, operation, nil)
			agentApp, agentCoordination, _, agentCalls := newFacilityPlayAppForTest(t, operation, nil)

			overseerResult := test.overseer.invoke(overseerApp)
			agentResult := test.agent(agentApp)

			require.True(t, agentResult.OK, "agent play change = %#v", agentResult)
			require.Empty(t, cmp.Diff(overseerResult, agentResult, cmpopts.EquateEmpty()),
				"the agent gets the Overseer's result")
			require.Equal(t, overseerCalls.Calls(), agentCalls.Calls(), "the same calls and events, in the same order")
			require.Equal(t, []any{test.overseer.request}, overseerCoordination.requests,
				"the Overseer's play method keeps the Overseer actor")
			require.Equal(t, []any{test.agentRequest}, agentCoordination.requests,
				"the helper sends the same request with its own actor")
		})
	}
}

func TestAppFacilityPlayChangesReturnUnchangedResultsWithoutEvents(t *testing.T) {
	t.Parallel()

	for _, call := range []appFacilityPlayCall{
		appFacilityPlayForce("security-door", "open", 7, "unchanged-force"),
		appFacilityPlayFault("door-offline", false, 7, "unchanged-fault"),
		appFacilityPlayReset("security-door", 7, "unchanged-reset"),
	} {
		t.Run(call.coordinatorCall, func(t *testing.T) {
			t.Parallel()
			canonical := appFacilityPlaySession(7)
			app, _, events, recorder := newFacilityPlayAppForTest(t, &domain.FacilityOperationResult{
				OK: true, CorrelationID: call.correlationID, SessionRevision: 18,
				PreviousFacilityRevision: 7, ResultingFacilityRevision: 7, Session: &canonical,
			}, nil)

			result := call.invoke(app)

			require.True(t, result.OK, "play change = %#v", result)
			require.False(t, result.Changed)
			require.Equal(t, uint64(7), result.ResultingFacilityRevision)
			require.Equal(t, []string{call.coordinatorCall}, recorder.Calls())
			require.Empty(t, events.Records(), "an unchanged play change publishes nothing")
		})
	}
}

func TestAppFacilityPlayChangesRejectBlankOrPaddedIDsBeforeTheCoordinator(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		call appFacilityPlayCall
	}{
		{name: "transition with a blank device", call: appFacilityPlayTransition("", "open", 7, "blank-device")},
		{name: "transition with a padded device", call: appFacilityPlayTransition(" security-door", "open", 7, "padded-device")},
		{name: "transition with a blank transition", call: appFacilityPlayTransition("security-door", " ", 7, "blank-transition")},
		{name: "transition with a padded transition", call: appFacilityPlayTransition("security-door", "open\n", 7, "padded-transition")},
		{name: "transition with a blank correlation", call: appFacilityPlayTransition("security-door", "open", 7, "")},
		{name: "transition with a padded correlation", call: appFacilityPlayTransition("security-door", "open", 7, " padded")},
		{name: "forced change with a blank device", call: appFacilityPlayForce(" ", "open", 7, "force-blank-device")},
		{name: "forced change with a blank state", call: appFacilityPlayForce("security-door", "", 7, "force-blank-state")},
		{name: "forced change with a padded state", call: appFacilityPlayForce("security-door", "open ", 7, "force-padded-state")},
		{name: "forced change with a padded correlation", call: appFacilityPlayForce("security-door", "open", 7, "force\t")},
		{name: "fault switch with a blank fault", call: appFacilityPlayFault("", true, 7, "fault-blank")},
		{name: "fault switch with a padded fault", call: appFacilityPlayFault(" door-offline ", true, 7, "fault-padded")},
		{name: "fault switch with a blank correlation", call: appFacilityPlayFault("door-offline", true, 7, " ")},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			canonical := appFacilityPlaySession(8)
			app, coordination, events, recorder := newFacilityPlayAppForTest(t, &domain.FacilityOperationResult{
				OK: true, Changed: true, SessionRevision: 19,
				PreviousFacilityRevision: 7, ResultingFacilityRevision: 8, Session: &canonical,
			}, nil)

			result := test.call.invoke(app)

			require.False(t, result.OK)
			require.False(t, result.Changed)
			require.Equal(t, domain.FacilityFailureInvalidConfiguration, result.Failure)
			require.Equal(t, []domain.FacilityIssue{{
				Code: domain.FacilityFailureInvalidConfiguration, EntityKind: "request",
			}}, result.Issues)
			require.Equal(t, uint64(7), result.PreviousFacilityRevision)
			require.Equal(t, uint64(7), result.ResultingFacilityRevision)
			require.Nil(t, result.Session)
			require.Empty(t, coordination.requests, "an invalid request must never reach the coordinator")
			require.Empty(t, recorder.Calls())
			require.Empty(t, events.Records())
		})
	}
}

func TestAppFacilityPlayChangesWithoutACoordinatorEndTheRuntimeContext(t *testing.T) {
	t.Parallel()

	for _, call := range []appFacilityPlayCall{
		appFacilityPlayTransition("security-door", "open", 7, "no-coordinator-transition"),
		appFacilityPlayForce("security-door", "open", 7, "no-coordinator-force"),
		appFacilityPlayFault("door-offline", true, 7, "no-coordinator-fault"),
	} {
		t.Run(call.coordinatorCall, func(t *testing.T) {
			t.Parallel()
			recorder := &callRecorder{}
			events := &recordingEventSink{recorder: recorder}
			app := NewAppWithDependencies(t.Context(), AppDependencies{
				Coordination: &recordingCoordinationService{}, Events: events,
			})

			result := call.invoke(app)

			require.False(t, result.OK)
			require.Equal(t, domain.FacilityFailureRuntimeContextEnded, result.Failure)
			require.Equal(t, call.correlationID, result.CorrelationID)
			require.Nil(t, result.Session)
			require.Empty(t, events.Records())
		})
	}
}

func TestAppFacilityPlayChangesRejectResultsThatDoNotVerify(t *testing.T) {
	t.Parallel()

	changed := func(correlationID string, devices, conditions []string) domain.FacilityOperationResult {
		session := appFacilityPlaySession(8)
		return domain.FacilityOperationResult{
			OK: true, Changed: true, CorrelationID: correlationID, SessionRevision: 19,
			PreviousFacilityRevision: 7, ResultingFacilityRevision: 8,
			AffectedDeviceIDs: devices, AffectedConditionIDs: conditions, Session: &session,
		}
	}
	unchanged := func(correlationID string, devices, conditions []string) domain.FacilityOperationResult {
		session := appFacilityPlaySession(7)
		return domain.FacilityOperationResult{
			OK: true, CorrelationID: correlationID, SessionRevision: 18,
			PreviousFacilityRevision: 7, ResultingFacilityRevision: 7,
			AffectedDeviceIDs: devices, AffectedConditionIDs: conditions, Session: &session,
		}
	}
	failed := func(correlationID string, failure domain.FacilityFailureCode) domain.FacilityOperationResult {
		return domain.FacilityOperationResult{
			CorrelationID: correlationID, Failure: failure,
			PreviousFacilityRevision: 7, ResultingFacilityRevision: 7,
			Issues: []domain.FacilityIssue{{Code: failure, EntityKind: "device"}},
		}
	}
	transition := appFacilityPlayTransition("security-door", "open", 7, "verify-transition")
	force := appFacilityPlayForce("security-door", "open", 7, "verify-force")
	fault := appFacilityPlayFault("door-offline", true, 7, "verify-fault")
	reset := appFacilityPlayReset("security-door", 7, "verify-reset")
	tests := []struct {
		name   string
		call   appFacilityPlayCall
		result func() domain.FacilityOperationResult
	}{
		{name: "transition reported as unchanged", call: transition, result: func() domain.FacilityOperationResult {
			return unchanged(transition.correlationID, nil, nil)
		}},
		{name: "transition names no device", call: transition, result: func() domain.FacilityOperationResult {
			return changed(transition.correlationID, nil, []string{"door-offline"})
		}},
		{name: "transition names another device", call: transition, result: func() domain.FacilityOperationResult {
			return changed(transition.correlationID, []string{"reactor"}, nil)
		}},
		{name: "transition names two devices", call: transition, result: func() domain.FacilityOperationResult {
			return changed(transition.correlationID, []string{"reactor", "security-door"}, nil)
		}},
		{name: "transition lists a fault twice", call: transition, result: func() domain.FacilityOperationResult {
			return changed(transition.correlationID, []string{"security-door"}, []string{"door-offline", "door-offline"})
		}},
		{name: "transition lists faults out of order", call: transition, result: func() domain.FacilityOperationResult {
			return changed(transition.correlationID, []string{"security-door"}, []string{"terminal-glitch", "door-offline"})
		}},
		{name: "transition skips a revision", call: transition, result: func() domain.FacilityOperationResult {
			result := changed(transition.correlationID, []string{"security-door"}, nil)
			result.ResultingFacilityRevision = 9
			result.Session.Facility.Revision = 9
			return result
		}},
		{name: "transition session at another revision", call: transition, result: func() domain.FacilityOperationResult {
			result := changed(transition.correlationID, []string{"security-door"}, nil)
			result.Session.Facility.Revision = 9
			return result
		}},
		{name: "transition without a session revision", call: transition, result: func() domain.FacilityOperationResult {
			result := changed(transition.correlationID, []string{"security-door"}, nil)
			result.SessionRevision = 0
			return result
		}},
		{name: "transition from another revision", call: transition, result: func() domain.FacilityOperationResult {
			result := changed(transition.correlationID, []string{"security-door"}, nil)
			result.PreviousFacilityRevision = 6
			result.ResultingFacilityRevision = 7
			result.Session.Facility.Revision = 7
			return result
		}},
		{name: "transition for another correlation", call: transition, result: func() domain.FacilityOperationResult {
			return changed("another-request", []string{"security-door"}, nil)
		}},
		{name: "transition without a session", call: transition, result: func() domain.FacilityOperationResult {
			result := changed(transition.correlationID, []string{"security-door"}, nil)
			result.Session = nil
			return result
		}},
		{name: "forced change names a fault", call: force, result: func() domain.FacilityOperationResult {
			return changed(force.correlationID, []string{"security-door"}, []string{"door-offline"})
		}},
		{name: "forced change names no device", call: force, result: func() domain.FacilityOperationResult {
			return changed(force.correlationID, nil, nil)
		}},
		{name: "forced change names another device", call: force, result: func() domain.FacilityOperationResult {
			return changed(force.correlationID, []string{"reactor"}, nil)
		}},
		{name: "unchanged forced change names a device", call: force, result: func() domain.FacilityOperationResult {
			return unchanged(force.correlationID, []string{"security-door"}, nil)
		}},
		{name: "fault switch names a device", call: fault, result: func() domain.FacilityOperationResult {
			return changed(fault.correlationID, []string{"security-door"}, []string{"door-offline"})
		}},
		{name: "fault switch names another fault", call: fault, result: func() domain.FacilityOperationResult {
			return changed(fault.correlationID, nil, []string{"terminal-glitch"})
		}},
		{name: "fault switch names no fault", call: fault, result: func() domain.FacilityOperationResult {
			return changed(fault.correlationID, nil, nil)
		}},
		{name: "unchanged fault switch names the fault", call: fault, result: func() domain.FacilityOperationResult {
			return unchanged(fault.correlationID, nil, []string{"door-offline"})
		}},
		{name: "device reset names nothing", call: reset, result: func() domain.FacilityOperationResult {
			return changed(reset.correlationID, nil, nil)
		}},
		{name: "device reset names another device", call: reset, result: func() domain.FacilityOperationResult {
			return changed(reset.correlationID, []string{"reactor"}, nil)
		}},
		{name: "device reset names a fault of another scope", call: reset, result: func() domain.FacilityOperationResult {
			return changed(reset.correlationID, nil, []string{"terminal-glitch"})
		}},
		{name: "failure without a code", call: transition, result: func() domain.FacilityOperationResult {
			return failed(transition.correlationID, domain.FacilityFailureUnspecified)
		}},
		{name: "failure marked changed", call: force, result: func() domain.FacilityOperationResult {
			result := failed(force.correlationID, domain.FacilityFailureMissingReference)
			result.Changed = true
			return result
		}},
		{name: "failure names a device", call: transition, result: func() domain.FacilityOperationResult {
			result := failed(transition.correlationID, domain.FacilityFailurePreconditionFailed)
			result.AffectedDeviceIDs = []string{"security-door"}
			return result
		}},
		{name: "failure names a fault", call: fault, result: func() domain.FacilityOperationResult {
			result := failed(fault.correlationID, domain.FacilityFailureMissingReference)
			result.AffectedConditionIDs = []string{"door-offline"}
			return result
		}},
		{name: "failure moves the revision", call: fault, result: func() domain.FacilityOperationResult {
			result := failed(fault.correlationID, domain.FacilityFailureConflict)
			result.ResultingFacilityRevision = 8
			return result
		}},
		{name: "failure other than stale carries a session", call: transition, result: func() domain.FacilityOperationResult {
			result := failed(transition.correlationID, domain.FacilityFailureInvalidTransition)
			session := appFacilityPlaySession(7)
			result.Session = &session
			return result
		}},
		{name: "stale failure carries a session at another revision", call: reset, result: func() domain.FacilityOperationResult {
			result := failed(reset.correlationID, domain.FacilityFailureStaleRevision)
			result.PreviousFacilityRevision, result.ResultingFacilityRevision = 8, 8
			session := appFacilityPlaySession(9)
			result.Session = &session
			return result
		}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			operation := test.result()
			app, _, events, recorder := newFacilityPlayAppForTest(t, &operation, nil)

			result := test.call.invoke(app)

			require.False(t, result.OK, "a result that does not verify was accepted: %#v", result)
			require.False(t, result.Changed)
			require.Equal(t, domain.FacilityFailurePersistenceFailed, result.Failure)
			require.Equal(t, test.call.correlationID, result.CorrelationID)
			require.Equal(t, uint64(7), result.PreviousFacilityRevision)
			require.Equal(t, uint64(7), result.ResultingFacilityRevision)
			require.Nil(t, result.Session)
			require.Empty(t, result.AffectedDeviceIDs)
			require.Empty(t, result.AffectedConditionIDs)
			require.Equal(t, []string{test.call.coordinatorCall}, recorder.Calls())
			require.Empty(t, events.Records(), "a result that does not verify must not publish")
		})
	}
}

func TestAppFacilityPlayChangesKeepEveryKnownFailure(t *testing.T) {
	t.Parallel()

	failures := []domain.FacilityFailureCode{
		domain.FacilityFailureRejected,
		domain.FacilityFailureMissingReference,
		domain.FacilityFailureInvalidTransition,
		domain.FacilityFailurePreconditionFailed,
		domain.FacilityFailureConflict,
		domain.FacilityFailureDuplicate,
		domain.FacilityFailureInvalidConfiguration,
		domain.FacilityFailurePersistenceFailed,
		domain.FacilityFailureRuntimeContextEnded,
	}
	for _, call := range []appFacilityPlayCall{
		appFacilityPlayTransition("security-door", "open", 7, "known-transition"),
		appFacilityPlayForce("security-door", "open", 7, "known-force"),
		appFacilityPlayFault("door-offline", true, 7, "known-fault"),
	} {
		for _, failure := range failures {
			t.Run(call.coordinatorCall+"/"+string(failure), func(t *testing.T) {
				t.Parallel()
				issues := []domain.FacilityIssue{{Code: failure, EntityKind: "device", EntityID: new("security-door")}}
				app, _, events, _ := newFacilityPlayAppForTest(t, &domain.FacilityOperationResult{
					CorrelationID: call.correlationID, Failure: failure, Issues: issues,
					PreviousFacilityRevision: 7, ResultingFacilityRevision: 7,
				}, nil)

				result := call.invoke(app)

				require.False(t, result.OK)
				require.False(t, result.Changed)
				require.Equal(t, failure, result.Failure)
				require.Equal(t, issues, result.Issues)
				require.Equal(t, uint64(7), result.PreviousFacilityRevision)
				require.Equal(t, uint64(7), result.ResultingFacilityRevision)
				require.Nil(t, result.Session)
				require.Empty(t, events.Records())
			})
		}
	}
}

func TestAppFacilityPlayStaleResultsCarryTheCanonicalSession(t *testing.T) {
	t.Parallel()

	calls := []appFacilityPlayCall{
		appFacilityPlayTransition("security-door", "open", 7, "stale-transition"),
		appFacilityPlayForce("security-door", "open", 7, "stale-force"),
		appFacilityPlayFault("door-offline", true, 7, "stale-fault"),
		appFacilityPlayReset("security-door", 7, "stale-reset"),
	}
	for _, call := range calls {
		t.Run(call.coordinatorCall+"/rejected by the coordinator", func(t *testing.T) {
			t.Parallel()
			sessions := openAuthoringSessionForAppTest(t, appFacilityPlaySession(8))
			active := sessions.Snapshot()
			require.NotNil(t, active.Session)
			app, _, events, _ := newFacilityPlayAppForTest(t, appFacilityPlayStale(call.correlationID, nil), sessions)

			result := call.invoke(app)

			require.False(t, result.OK)
			require.Equal(t, domain.FacilityFailureStaleRevision, result.Failure)
			require.Equal(t, uint64(8), result.PreviousFacilityRevision)
			require.Equal(t, uint64(8), result.ResultingFacilityRevision)
			require.NotNil(t, result.Session, "a stale play change must return the canonical session")
			require.Empty(t, cmp.Diff(active.Session, result.Session),
				"the App fills the session from the active snapshot when the coordinator rejected first")
			require.Empty(t, events.Records(), "a stale play change publishes nothing")

			result.Session.Facility.Devices[0].Name = "mutated result"
			require.Equal(t, "Security door", sessions.Snapshot().Session.Facility.Devices[0].Name,
				"the returned session must be detached from the active session")
		})
		t.Run(call.coordinatorCall+"/rejected by the store", func(t *testing.T) {
			t.Parallel()
			canonical := appFacilityPlaySession(8)
			canonical.Facility.Devices[0].CurrentStateID = "open"
			app, _, events, _ := newFacilityPlayAppForTest(t, appFacilityPlayStale(call.correlationID, &canonical), nil)

			result := call.invoke(app)

			require.False(t, result.OK)
			require.Equal(t, domain.FacilityFailureStaleRevision, result.Failure)
			require.NotNil(t, result.Session, "a stale play change must return the canonical session")
			require.Empty(t, cmp.Diff(&canonical, result.Session))
			require.Empty(t, events.Records())
		})
	}
}

func TestRuntimeFacilityAuditLogsEveryPlayChange(t *testing.T) {
	t.Parallel()

	recorder := testutil.NewRecordingLogger()
	app := NewAppWithDependencies(t.Context(), AppDependencies{Logger: recorder.WithField("run_id", "play-audit-run")})
	events := []controlservice.AuditEvent{
		{
			Name: "facility.overseer_transition", Outcome: "succeeded", RequestID: "play-transition",
			Facility: &controlservice.FacilityAuditFacts{
				CorrelationID: "play-transition", Action: controlservice.FacilityAuditActionTransition,
				Outcome: "succeeded", DeviceIDs: []string{"security-door"}, ConditionIDs: []string{"door-offline"},
				DeviceTransitions: []controlservice.FacilityDeviceAuditTransition{{
					DeviceID: "security-door", PreviousStateID: "locked", ResultingStateID: "open",
				}},
				ConditionTransitions: []controlservice.FacilityConditionAuditTransition{{
					ConditionID: "door-offline", PreviousActive: false, ResultingActive: true,
				}},
				TransitionID: "open", PreviousFacilityRevision: 7, ResultingFacilityRevision: 8,
			},
		},
		{
			Name: "facility.overseer_transition", Outcome: "failed", RequestID: "play-transition-blocked",
			Facility: &controlservice.FacilityAuditFacts{
				CorrelationID: "play-transition-blocked", Action: controlservice.FacilityAuditActionTransition,
				Outcome: "failed", DeviceIDs: []string{"security-door"}, TransitionID: "open",
				Failure:                  domain.FacilityFailurePreconditionFailed,
				PreviousFacilityRevision: 8, ResultingFacilityRevision: 8,
			},
		},
		{
			Name: "facility.force", Outcome: "unchanged", RequestID: "play-force",
			Facility: &controlservice.FacilityAuditFacts{
				CorrelationID: "play-force", Action: controlservice.FacilityAuditActionForce,
				Outcome: "unchanged", DeviceIDs: []string{"security-door"}, TargetStateID: "open",
				PreviousFacilityRevision: 8, ResultingFacilityRevision: 8,
			},
		},
		{
			Name: "facility.force", Outcome: "invalid", RequestID: "play-force-invalid",
			Facility: &controlservice.FacilityAuditFacts{
				CorrelationID: "play-force-invalid", Action: controlservice.FacilityAuditActionForce,
				Outcome: "invalid", DeviceIDs: []string{"security-door"}, TargetStateID: "melted",
				Failure:                  domain.FacilityFailureInvalidConfiguration,
				PreviousFacilityRevision: 8, ResultingFacilityRevision: 8,
			},
		},
		{
			Name: "facility.fault", Outcome: "stale", RequestID: "play-fault",
			Facility: &controlservice.FacilityAuditFacts{
				CorrelationID: "play-fault", Action: controlservice.FacilityAuditActionFault,
				Outcome: "stale", DeviceIDs: []string{"security-door"}, ConditionIDs: []string{"door-offline"},
				TargetActive: new(false), Failure: domain.FacilityFailureStaleRevision,
				PreviousFacilityRevision: 8, ResultingFacilityRevision: 8,
			},
		},
	}

	app.recordAuditEvents(events, 62)

	records := recorder.Records()
	require.Len(t, records, len(events))
	for index, event := range events {
		record := records[index]
		require.Equal(t, "runtime audit event", record.Message)
		require.Equal(t, "play-audit-run", record.Fields["run_id"])
		require.Equal(t, event.Name, record.Fields["event"])
		require.Equal(t, event.Outcome, record.Fields["outcome"], "a known play outcome must not be logged as invalid")
		require.Equal(t, event.Facility.CorrelationID, record.Fields["correlation_id"])
		require.Equal(t, string(event.Facility.Action), record.Fields["facility_action"],
			"a play action must not be dropped from the log")
		require.Equal(t, event.Facility.PreviousFacilityRevision, record.Fields["previous_facility_revision"])
		require.Equal(t, event.Facility.ResultingFacilityRevision, record.Fields["resulting_facility_revision"])
		require.Equal(t, event.Facility.DeviceIDs, record.Fields["device_ids"])
		require.Equal(t, sortedUniqueAuditIDs(event.Facility.ConditionIDs), record.Fields["condition_ids"])
		if event.Facility.Failure != "" {
			require.Equal(t, string(event.Facility.Failure), record.Fields["facility_failure"])
		}
	}
	require.Equal(t, "info", records[0].Level)
	require.NotEmpty(t, records[0].Fields["device_transitions"])
	require.NotEmpty(t, records[0].Fields["condition_transitions"])
	require.Equal(t, "open", records[0].Fields["transition_id"])
	require.NotContains(t, records[0].Fields, "target_state_id")
	require.NotContains(t, records[0].Fields, "target_active")
	require.Equal(t, "warn", records[1].Level)
	require.Equal(t, "open", records[1].Fields["transition_id"], "a rejected transition still names its target")
	require.Equal(t, "info", records[2].Level)
	require.Equal(t, "open", records[2].Fields["target_state_id"])
	require.NotContains(t, records[2].Fields, "transition_id")
	require.NotContains(t, records[2].Fields, "target_active")
	require.Equal(t, "warn", records[3].Level)
	require.Equal(t, "melted", records[3].Fields["target_state_id"])
	require.Equal(t, "warn", records[4].Level)
	require.Equal(t, false, records[4].Fields["target_active"], "switching a fault off must still log its target")
	require.NotContains(t, records[4].Fields, "transition_id")
	require.NotContains(t, records[4].Fields, "target_state_id")
}

// appFacilityPlayCall is one play change sent through the App, with the
// coordinator call and the control request it must produce.
type appFacilityPlayCall struct {
	coordinatorCall string
	correlationID   string
	request         any
	invoke          func(*App) domain.FacilityOperationResult
}

func appFacilityPlayTransition(deviceID, transitionID string, revision uint64, correlationID string) appFacilityPlayCall {
	return appFacilityPlayCall{
		coordinatorCall: "coordinator:apply-facility-device-transition", correlationID: correlationID,
		request: controlservice.FacilityDeviceTransitionRequest{
			DeviceID: deviceID, TransitionID: transitionID,
			ExpectedFacilityRevision: revision, CorrelationID: correlationID,
			Actor: domain.FacilityChangeActorOverseer,
		},
		invoke: func(app *App) domain.FacilityOperationResult {
			return app.ApplyFacilityDeviceTransition(FacilityDeviceTransitionPayload{
				DeviceID: deviceID, TransitionID: transitionID,
				ExpectedFacilityRevision: revision, CorrelationID: correlationID,
			})
		},
	}
}

func appFacilityPlayForce(deviceID, stateID string, revision uint64, correlationID string) appFacilityPlayCall {
	return appFacilityPlayCall{
		coordinatorCall: "coordinator:force-facility-device-state", correlationID: correlationID,
		request: controlservice.FacilityDeviceForceRequest{
			DeviceID: deviceID, StateID: stateID,
			ExpectedFacilityRevision: revision, CorrelationID: correlationID,
			Actor: domain.FacilityChangeActorOverseer,
		},
		invoke: func(app *App) domain.FacilityOperationResult {
			return app.ForceFacilityDeviceState(FacilityDeviceForcePayload{
				DeviceID: deviceID, StateID: stateID,
				ExpectedFacilityRevision: revision, CorrelationID: correlationID,
			})
		},
	}
}

func appFacilityPlayFault(conditionID string, active bool, revision uint64, correlationID string) appFacilityPlayCall {
	return appFacilityPlayCall{
		coordinatorCall: "coordinator:set-facility-condition-active", correlationID: correlationID,
		request: controlservice.FacilityConditionActiveRequest{
			ConditionID: conditionID, Active: active,
			ExpectedFacilityRevision: revision, CorrelationID: correlationID,
			Actor: domain.FacilityChangeActorOverseer,
		},
		invoke: func(app *App) domain.FacilityOperationResult {
			return app.SetFacilityConditionActive(FacilityConditionActivePayload{
				ConditionID: conditionID, Active: active,
				ExpectedFacilityRevision: revision, CorrelationID: correlationID,
			})
		},
	}
}

func appFacilityPlayReset(deviceID string, revision uint64, correlationID string) appFacilityPlayCall {
	return appFacilityPlayCall{
		coordinatorCall: "coordinator:reset-facility-device", correlationID: correlationID,
		request: controlservice.FacilityDeviceResetRequest{
			DeviceID: deviceID, ExpectedFacilityRevision: revision, CorrelationID: correlationID,
			Actor: domain.FacilityChangeActorOverseer,
		},
		invoke: func(app *App) domain.FacilityOperationResult {
			return app.ResetFacilityDevice(FacilityDeviceResetPayload{
				DeviceID: deviceID, ExpectedFacilityRevision: revision, CorrelationID: correlationID,
			})
		},
	}
}

// appFacilityPlaySession is the canonical session behind the App play tests:
// the security door with a fault scoped to it, a one-state reactor, and a
// fault scoped to the security terminal.
func appFacilityPlaySession(facilityRevision uint64) domain.Session {
	session := facilityApprovalSessionForAppTest(facilityRevision, "locked")
	session.Facility.Devices = append(session.Facility.Devices, domain.FacilityDevice{
		ID: "reactor", Name: "Reactor", Kind: domain.FacilityDeviceKindReactor,
		InitialStateID: "online", CurrentStateID: "online",
		States: []domain.FacilityDeviceState{{ID: "online", Name: "Online"}},
	})
	session.Facility.Conditions = []domain.DiagnosticCondition{
		{
			ID: "door-offline", Name: "Door controller offline", Category: domain.DiagnosticConditionCategoryOffline,
			Device:  &domain.DiagnosticDeviceScope{DeviceID: "security-door"},
			Effects: []domain.DiagnosticEffect{{DisplayInstability: &domain.DisplayInstabilityEffect{}}},
		},
		{
			ID: "terminal-glitch", Name: "Terminal glitch", Category: domain.DiagnosticConditionCategoryOffline,
			Terminal: &domain.DiagnosticTerminalScope{TerminalID: "terminal-security"},
			Effects:  []domain.DiagnosticEffect{{DisplayInstability: &domain.DisplayInstabilityEffect{}}},
		},
	}
	return session
}

// appFacilityPlayStale is a stale rejection at facility revision 8, with the
// canonical session when the store rejected the change.
func appFacilityPlayStale(correlationID string, session *domain.Session) *domain.FacilityOperationResult {
	return &domain.FacilityOperationResult{
		CorrelationID: correlationID, Failure: domain.FacilityFailureStaleRevision,
		Issues:                   []domain.FacilityIssue{{Code: domain.FacilityFailureStaleRevision, EntityKind: "facility"}},
		SessionRevision:          18,
		PreviousFacilityRevision: 8, ResultingFacilityRevision: 8, Session: session,
	}
}

// newFacilityPlayAppForTest wires an App to a play coordinator that returns
// result for every play change and publishes its master state on a change.
func newFacilityPlayAppForTest(
	t *testing.T,
	result *domain.FacilityOperationResult,
	sessions SessionService,
) (*App, *recordingFacilityPlayCoordination, *recordingEventSink, *callRecorder) {
	t.Helper()
	recorder := &callRecorder{}
	coordination := &recordingFacilityPlayCoordination{
		recordingCoordinationService: recordingCoordinationService{
			state: &domain.MasterCoordinationState{Revision: 40, FacilityRevision: new(uint64(7))},
		},
		recorder: recorder, result: result,
		state: &domain.MasterCoordinationState{Revision: 44, FacilityRevision: new(result.ResultingFacilityRevision)},
	}
	events := &recordingEventSink{recorder: recorder}
	router := &coordinationEffectRouter{}
	coordination.enqueue = router.Enqueue
	app := NewAppWithDependencies(t.Context(), AppDependencies{
		Sessions: sessions, Coordination: coordination, CoordinationEvents: router, Events: events,
	})
	router.Bind(nil, app)
	return app, coordination, events, recorder
}

// recordingFacilityPlayCoordination answers every play change, device reset
// included, with one result and records each request in order.
type recordingFacilityPlayCoordination struct {
	recordingCoordinationService
	recorder *callRecorder
	state    *domain.MasterCoordinationState
	result   *domain.FacilityOperationResult
	requests []any
	enqueue  func(controlservice.Effect)
}

func (service *recordingFacilityPlayCoordination) ApplyFacilityDeviceTransition(
	_ context.Context,
	request controlservice.FacilityDeviceTransitionRequest,
) (*domain.MasterCoordinationState, *domain.FacilityOperationResult, error) {
	return service.play("coordinator:apply-facility-device-transition", request)
}

func (service *recordingFacilityPlayCoordination) ForceFacilityDeviceState(
	_ context.Context,
	request controlservice.FacilityDeviceForceRequest,
) (*domain.MasterCoordinationState, *domain.FacilityOperationResult, error) {
	return service.play("coordinator:force-facility-device-state", request)
}

func (service *recordingFacilityPlayCoordination) SetFacilityConditionActive(
	_ context.Context,
	request controlservice.FacilityConditionActiveRequest,
) (*domain.MasterCoordinationState, *domain.FacilityOperationResult, error) {
	return service.play("coordinator:set-facility-condition-active", request)
}

func (service *recordingFacilityPlayCoordination) ResetFacilityDevice(
	_ context.Context,
	request controlservice.FacilityDeviceResetRequest,
) (*domain.MasterCoordinationState, *domain.FacilityOperationResult, error) {
	return service.play("coordinator:reset-facility-device", request)
}

func (service *recordingFacilityPlayCoordination) play(
	call string,
	request any,
) (*domain.MasterCoordinationState, *domain.FacilityOperationResult, error) {
	service.requests = append(service.requests, request)
	service.recorder.Add(call)
	if service.enqueue != nil && service.result != nil && service.result.OK && service.result.Changed {
		service.enqueue(controlservice.Effect{Master: domain.CloneMasterCoordinationState(service.state)})
	}
	return domain.CloneMasterCoordinationState(service.state), service.result, nil
}

func TestApplicationStartsPlayerBeforePublishingReady(t *testing.T) {
	recorder := &callRecorder{}
	player := &recordingPlayerServer{
		recorder: recorder,
		info: domain.ServerInfo{
			IP: "192.0.2.10", Port: 3690, URL: "http://192.0.2.10:3690",
		},
	}
	events := &recordingEventSink{recorder: recorder}
	desktop := &recordingDesktop{recorder: recorder}
	app := NewAppWithDependencies(t.Context(), AppDependencies{
		Player:  player,
		Events:  events,
		Desktop: desktop,
	})
	{

		err := app.Start(t.Context())
		require.Falsef(t, err != nil,
			"Start() error = %v", err)
	}
	{

		got, want := recorder.Calls(), []string{"player:start", "event:server-info", "desktop:ready"}
		require.Falsef(t, !cmp.Equal(got, want),
			"startup calls = %v, want %v", got, want)
	}

	status := app.GetRuntimeStatus()
	require.Falsef(t, status.ServerInfo == nil || status.ServerInfo.Port != 3690 || status.StartupError != "",
		"runtime status = %#v", status)

}

func TestApplicationUpdateEventFirstGetterArmsOneBoundedCheckAfterReadiness(t *testing.T) {
	recorder := &callRecorder{}
	events := &recordingEventSink{recorder: recorder}
	checker := newApplicationUpdateCheckProbe(t, recorder, errors.New("provider unavailable"))
	manager, err := updateservice.NewManager(updateservice.ManagerConfig{
		InstalledVersion: "2.4.0",
		Packaged:         true,
		Check:            checker.Check,
		Publish: func(snapshot updateservice.UpdateSnapshot) {
			_ = events.Emit(applicationUpdateStatusEvent, nativeApplicationUpdateSnapshot(snapshot))
		},
		IDs: func() string { return "startup-check" },
	})
	require.NoError(t, err)
	app := NewAppWithDependencies(t.Context(), AppDependencies{
		Player: &recordingPlayerServer{recorder: recorder, info: domain.ServerInfo{
			IP: "127.0.0.1", Port: 3690, URL: "http://127.0.0.1:3690",
		}},
		Events:  events,
		Desktop: &recordingDesktop{recorder: recorder},
		Updates: manager,
	})

	beforeReady := app.GetApplicationUpdateStatus()
	assert.Contains(t, []string{
		string(updateservice.UpdateStateIdle), string(updateservice.UpdateStateDisabled),
	}, beforeReady.State)
	assert.Never(t, checker.Started, 25*time.Millisecond, time.Millisecond,
		"the native getter armed discovery before the local runtime was ready")
	assert.NotContains(t, recorder.Calls(), "event:"+applicationUpdateStatusEvent)

	require.NoError(t, app.Start(t.Context()))
	t.Cleanup(func() {
		cleanupContext, cancel := context.WithTimeout(context.WithoutCancel(t.Context()), time.Second)
		defer cancel()
		require.NoError(t, app.Shutdown(cleanupContext))
	})
	require.Equal(t, "ready-local", app.lifecyclePhase())
	require.Empty(t, app.GetRuntimeStatus().StartupError)

	getterStarted := time.Now()
	first := app.GetApplicationUpdateStatus()
	assert.Less(t, time.Since(getterStarted), 100*time.Millisecond,
		"the status getter waited for release discovery")
	assert.Contains(t, []string{
		string(updateservice.UpdateStateIdle), string(updateservice.UpdateStateChecking),
	}, first.State)

	checkContext := checker.WaitForStart(t)
	deadline, bounded := checkContext.Deadline()
	require.True(t, bounded, "the background release check must have a deadline")
	assert.WithinRange(t, deadline, time.Now(), time.Now().Add(5*time.Minute))

	for range 8 {
		app.GetApplicationUpdateStatus()
	}
	assert.Equal(t, 1, countRecordedCall(recorder.Calls(), "update:check"))
	calls := recorder.Calls()
	readyIndex := slices.Index(calls, "desktop:ready")
	checkIndex := slices.Index(calls, "update:check")
	require.NotEqual(t, -1, readyIndex, calls)
	require.NotEqual(t, -1, checkIndex, calls)
	assert.Greater(t, checkIndex, readyIndex, calls)

	checker.Release()
	require.Eventually(t, func() bool {
		return manager.Snapshot().State == updateservice.UpdateStateFailed
	}, time.Second, time.Millisecond)
	status := app.GetRuntimeStatus()
	assert.Empty(t, status.StartupError)
	assert.NotNil(t, status.ServerInfo)
	assert.Equal(t, "ready-local", app.lifecyclePhase())
	assert.Equal(t, 1, countRecordedCall(recorder.Calls(), "update:check"))
	assert.Equal(t, 0, countRecordedCall(recorder.Calls(), "player:stop"))
}

func TestApplicationDevelopmentUpdateHandshakeNeverStartsProductionDiscovery(t *testing.T) {
	recorder := &callRecorder{}
	checker := newApplicationUpdateCheckProbe(t, recorder, errors.New("must not run"))
	manager, err := updateservice.NewManager(updateservice.ManagerConfig{
		InstalledVersion: "development",
		Packaged:         true,
		Check:            checker.Check,
		IDs:              func() string { return "development-check" },
	})
	require.NoError(t, err)
	app := NewAppWithDependencies(t.Context(), AppDependencies{
		Player: &recordingPlayerServer{recorder: recorder, info: domain.ServerInfo{
			IP: "127.0.0.1", Port: 3690, URL: "http://127.0.0.1:3690",
		}},
		Events:  &recordingEventSink{recorder: recorder},
		Desktop: &recordingDesktop{recorder: recorder},
		Updates: manager,
	})

	require.NoError(t, app.Start(t.Context()))
	t.Cleanup(func() {
		cleanupContext, cancel := context.WithTimeout(context.WithoutCancel(t.Context()), time.Second)
		defer cancel()
		require.NoError(t, app.Shutdown(cleanupContext))
	})
	for range 8 {
		assert.Equal(t, string(updateservice.UpdateStateDisabled), app.GetApplicationUpdateStatus().State)
	}
	assert.Never(t, checker.Started, 25*time.Millisecond, time.Millisecond)
	assert.Equal(t, 0, countRecordedCall(recorder.Calls(), "update:check"))
	assert.Empty(t, app.GetRuntimeStatus().StartupError)
	assert.Equal(t, "ready-local", app.lifecyclePhase())
}

func TestApplicationLifecycleEmitsStructuredOperationalLogs(t *testing.T) {
	t.Parallel()

	logs := testutil.NewRecordingLogger()
	recorder := &callRecorder{}
	app := NewAppWithDependencies(t.Context(), AppDependencies{
		Logger: logs,
		Player: &recordingPlayerServer{recorder: recorder, info: domain.ServerInfo{
			IP: "127.0.0.1", Port: 3690, URL: "http://127.0.0.1:3690",
		}},
		Events:  &recordingEventSink{recorder: recorder},
		Desktop: &recordingDesktop{recorder: recorder},
	})

	require.NoError(t, app.Start(t.Context()))
	require.NoError(t, app.Shutdown(t.Context()))

	records := logs.Records()
	for _, message := range []string{
		"application startup started",
		"player server ready",
		"desktop runtime ready",
		"application ready",
		"application shutdown started",
		"application shutdown completed",
	} {
		requireLogRecord(t, records, message)
	}
	ready := requireLogRecord(t, records, "application ready")
	require.Equal(t, "ready-local", ready.Fields["phase"])
	player := requireLogRecord(t, records, "player server ready")
	require.Equal(t, 3690, player.Fields["port"])
	require.Equal(t, []string{
		"player:start", "event:server-info", "desktop:ready", "player:stop", "desktop:close",
	}, recorder.Calls())
}

func TestProductionLoggingUsesRequiredLoggerInitializedOnce(t *testing.T) {
	t.Parallel()

	mainSource, err := os.ReadFile("main.go")
	require.NoError(t, err)
	approvalNotificationSource, err := os.ReadFile("approval_notifications.go")
	require.NoError(t, err)
	appSource, err := os.ReadFile("app.go")
	require.NoError(t, err)
	playerServerSource, err := os.ReadFile("internal/player/server.go")
	require.NoError(t, err)
	moduleSource, err := os.ReadFile("go.mod")
	require.NoError(t, err)

	require.Equal(t, 1, strings.Count(string(mainSource), "logger.Init("))
	require.Contains(t, string(mainSource), `"github.com/obalunenko/logger"`)
	require.NotContains(t, string(mainSource), `"log"`)
	require.NotContains(t, string(mainSource), "WithError")
	require.NotContains(t, string(approvalNotificationSource), "WithError")
	require.NotContains(t, string(appSource), "WithError")
	require.NotContains(t, string(playerServerSource), "WithError")
	require.Contains(t, string(moduleSource), "github.com/obalunenko/logger v1.2.0")
}

func TestApplicationLoggerCompositionEmitsOneSafeRetentionWarning(t *testing.T) {
	var fallback bytes.Buffer
	retained, applicationLogger := newApplicationLogger(
		t.Context(), "TOKEN-CANARY /private/provider/path raw dependency failure", &fallback,
	)
	t.Cleanup(func() { require.NoError(t, retained.Close()) })

	applicationLogger.Info("application ready")
	output := fallback.String()
	assert.Equal(t, 1, strings.Count(output, "operation=diagnostics.retention"))
	assert.Contains(t, output, "error_category=storage_unavailable")
	assert.Contains(t, output, "application ready")
	for _, forbidden := range []string{"TOKEN-CANARY", "/private/provider/path", "raw dependency failure"} {
		assert.NotContains(t, output, forbidden)
	}
}

func requireLogRecord(t *testing.T, records []testutil.LogRecord, message string) testutil.LogRecord {
	t.Helper()
	return requireMatchingLogRecord(t, records, "message "+message, func(record testutil.LogRecord) bool {
		return record.Message == message
	})
}

func TestApplicationCommandLogsRecordSafeOutcomesAndSwallowedEventErrors(t *testing.T) {
	t.Parallel()

	const (
		providerCanary  = "PROVIDER-SECRET-CANARY-0123456789"
		passwordCanary  = "PLAYER-PASSWORD-CANARY"
		contentCanary   = "SESSION-CONTENT-CANARY"
		characterCanary = "CHARACTER-NAME-CANARY"
	)

	t.Run("session outcomes", func(t *testing.T) {
		t.Parallel()
		logs := testutil.NewRecordingLogger()
		sessions := &loggingSessionCommands{
			createResult: sessionservice.SessionResult{OK: true, Session: &domain.Session{Version: 1, Name: contentCanary}},
			openResult:   sessionservice.SessionResult{Canceled: true},
			copyResult:   sessionservice.SessionResult{Error: contentCanary},
			saveResult:   sessionservice.SaveResult{Error: contentCanary, RequestedRevision: 1},
		}
		app := NewAppWithDependencies(t.Context(), AppDependencies{Logger: logs, Sessions: sessions})

		require.True(t, app.NewSession().OK)
		require.True(t, app.OpenSession().Canceled)
		require.False(t, app.CopyDemo().OK)
		require.False(t, app.SaveAuthoring(AuthoringSavePayload{
			Session: &domain.Session{Version: 1, Name: contentCanary}, ExpectedAuthoringRevision: 1, CorrelationID: "log-save",
		}).OK)

		records := logs.Records()
		requireOperationRecord(t, records, "session.create", "succeeded")
		requireOperationRecord(t, records, "session.open", "cancelled")
		requireOperationRecord(t, records, "session.copy-demo", "failed")
		save := requireOperationRecord(t, records, "authoring.save", "failed")
		require.Equal(t, uint64(0), save.Fields["authoring_revision"])
		require.NotContains(t, fmt.Sprintf("%#v", records), contentCanary)
	})

	t.Run("player config and broadcast outcomes", func(t *testing.T) {
		t.Parallel()
		logs := testutil.NewRecordingLogger()
		sessions := &recordingPlayerConfigSession{snapshot: sessionservice.ActiveSession{
			Path: "/Campaigns/game.json",
			Session: &domain.Session{
				Version: 1, Name: contentCanary, Terminals: []domain.Terminal{},
			},
		}}
		configs := &recordingPlayerConfigService{next: playerconfigservice.Result{
			OK: true, FilePath: "/Campaigns/players/private.json", ContentDigest: "digest",
			Config: &domain.PlayerConfig{Version: 1, Name: contentCanary, Roster: []domain.CharacterRosterEntry{{
				ID: "private-character", Name: characterCanary,
			}}},
		}}
		coordination := &loggingPlayerConfigBroadcastCoordination{
			state:      &domain.MasterCoordinationState{Roster: []domain.MasterRosterEntry{}, Sessions: []domain.MasterSessionEntry{}},
			startState: &domain.MasterCoordinationState{Revision: 1, Roster: []domain.MasterRosterEntry{}, Sessions: []domain.MasterSessionEntry{}, Broadcast: &domain.MasterBroadcastState{}},
			endState:   &domain.MasterCoordinationState{Revision: 2, Roster: []domain.MasterRosterEntry{}, Sessions: []domain.MasterSessionEntry{}},
		}
		app := NewAppWithDependencies(t.Context(), AppDependencies{
			Logger: logs, Sessions: sessions, PlayerConfigs: configs, Coordination: coordination,
		})

		require.True(t, app.OpenPlayerConfig().OK)
		require.True(t, app.StartBroadcast().OK)
		require.True(t, app.EndBroadcast().OK)

		records := logs.Records()
		requireOperationRecord(t, records, "player-config.open", "succeeded")
		requireOperationRecord(t, records, "broadcast.start", "succeeded")
		requireOperationRecord(t, records, "broadcast.end", "succeeded")
		captured := fmt.Sprintf("%#v", records)
		require.NotContains(t, captured, contentCanary)
		require.NotContains(t, captured, characterCanary)
		require.NotContains(t, captured, "/Campaigns")
	})

	t.Run("public access and event delivery", func(t *testing.T) {
		t.Parallel()
		logs := testutil.NewRecordingLogger()
		recorder := &callRecorder{}
		preferences := tunnelservice.DefaultPublicAccessPreferences()
		preferences.Revision = 7
		disabled := tunnelservice.PublicAccessSnapshot{
			Preferences: preferences,
			Status:      tunnelservice.PublicAccessStatus{State: tunnelservice.LifecycleDisabled, SettingsRevision: 7},
		}
		preferences8 := preferences
		preferences8.Revision = 8
		failed := tunnelservice.PublicAccessSnapshot{
			Preferences: preferences8,
			Status: tunnelservice.PublicAccessStatus{
				State: tunnelservice.LifecycleFailed, Generation: 2, SettingsRevision: 8,
				ErrorCategory: tunnelservice.ErrorNetworkUnavailable,
				ErrorMessage:  tunnelservice.ErrorNetworkUnavailable.SafeMessage(),
			},
		}
		core := &recordingPublicAccessCore{
			recorder: recorder, snapshot: disabled,
			reconfigureResults: []tunnelservice.PublicAccessResult{{
				OK: true, Snapshot: tunnelservice.PublicAccessSnapshot{
					Preferences: preferences8,
					Status:      tunnelservice.PublicAccessStatus{State: tunnelservice.LifecycleDisabled, SettingsRevision: 8},
				},
			}},
			start: tunnelservice.PublicAccessResult{
				Error: tunnelservice.ErrorNetworkUnavailable.SafeMessage(), DiagnosticCode: tunnelservice.DiagnosticPublicIngressListenFailed,
				Snapshot: failed,
			},
			stop: tunnelservice.PublicAccessResult{OK: true, Snapshot: tunnelservice.PublicAccessSnapshot{
				Preferences: preferences8,
				Status:      tunnelservice.PublicAccessStatus{State: tunnelservice.LifecycleDisabled, Generation: 3, SettingsRevision: 8},
			}},
		}
		eventErr := errors.New("event transport unavailable")
		app := NewAppWithDependencies(t.Context(), AppDependencies{
			Logger: logs, PublicAccess: core,
			Events: &recordingEventSink{recorder: recorder, err: eventErr},
		})

		saved := app.SavePublicAccessSettings(SavePublicAccessSettingsPayload{
			ExpectedRevision: 7, EnabledPreference: true, ReservedDomain: "private.example", Username: "private-user",
			ReplacementProviderToken: providerCanary, ReplacementPlayerPassword: passwordCanary,
		})
		require.True(t, saved.OK)
		require.False(t, app.StartPublicAccess(PublicAccessCommandPayload{ExpectedRevision: 8}).OK)
		require.True(t, app.StopPublicAccess(PublicAccessCommandPayload{ExpectedRevision: 8}).OK)
		app.updateClientCount(3)

		records := logs.Records()
		requireOperationRecord(t, records, "public-access.settings", "succeeded")
		started := requireOperationRecord(t, records, "public-access.start", "failed")
		require.Equal(t, "error", started.Fields["state"])
		require.Equal(t, "network_unavailable", started.Fields["error_category"])
		require.Equal(t, "public_ingress_listen_failed", started.Fields["diagnostic_code"])
		requireOperationRecord(t, records, "public-access.stop", "succeeded")
		eventRecord := requireEventLogRecord(t, records, clientCountEvent)
		require.Equal(t, "delivery_failed", eventRecord.Fields["error_category"])
		require.NotContains(t, eventRecord.Fields, "error")

		captured := fmt.Sprintf("%#v", records)
		for _, forbidden := range []string{providerCanary, passwordCanary, "private.example", "private-user"} {
			require.NotContains(t, captured, forbidden)
		}
	})
}

func TestRetainedRuntimeLogsExcludeRawDependencyErrors(t *testing.T) {
	const dependencyCanary = "TOKEN-CANARY /private/provider/path provider.example: raw dependency failure"
	directory := t.TempDir()
	retained, err := diagnostics.Open(diagnostics.Options{
		Directory: directory,
		Fallback:  io.Discard,
		RunID:     "redaction-run",
	})
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, retained.Close()) })

	applicationLogger := logger.Init(t.Context(), logger.Params{
		Level:  "info",
		Format: "text",
		Writer: retained,
	}).WithField("run_id", retained.RunID())
	app := NewAppWithDependencies(t.Context(), AppDependencies{
		Logger: applicationLogger,
		Events: &recordingEventSink{
			recorder: &callRecorder{},
			err:      errors.New(dependencyCanary),
		},
	})
	app.emitEvent(clientCountEvent, 1)
	path := retained.CurrentPath()
	require.NoError(t, retained.Close())

	contents, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Contains(t, string(contents), "error_category=delivery_failed")
	for _, forbidden := range []string{"TOKEN-CANARY", "/private/provider/path", "provider.example", "raw dependency failure"} {
		assert.NotContains(t, string(contents), forbidden)
	}
}

func TestRetainedRuntimeAuditJourneyIsExactAndCorrelated(t *testing.T) {
	directory := t.TempDir()
	retained, err := diagnostics.Open(diagnostics.Options{
		Directory: directory,
		Fallback:  io.Discard,
		RunID:     "journey-run",
	})
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, retained.Close()) })
	applicationLogger := logger.Init(t.Context(), logger.Params{
		Level: "info", Format: "text", Writer: retained,
	}).WithField("run_id", retained.RunID())
	app := NewAppWithDependencies(t.Context(), AppDependencies{Logger: applicationLogger})

	events := []controlservice.AuditEvent{
		{Name: "player.connected", Outcome: "connected", SessionID: "session-1", Role: domain.PlayerRoleUnassigned},
		{Name: "player.role_changed", Outcome: "selected", SessionID: "session-1", PreviousRole: domain.PlayerRoleUnassigned, Role: domain.PlayerRoleActive},
		{Name: "command.request_received", Outcome: "accepted", RequestID: "request-1", SessionID: "session-1", Role: domain.PlayerRoleActive, TerminalID: "terminal-1", CommandID: "command-1"},
		{Name: "command.decision", Decision: "approve", Outcome: "succeeded", RequestID: "request-1", SessionID: "session-1", Role: domain.PlayerRoleActive, TerminalID: "terminal-1", CommandID: "command-1"},
		{Name: "player.role_changed", Outcome: "selected", SessionID: "session-1", PreviousRole: domain.PlayerRoleActive, Role: domain.PlayerRoleObserver},
		{Name: "command.request_received", Outcome: "accepted", RequestID: "request-2", SessionID: "session-1", Role: domain.PlayerRoleObserver, TerminalID: "terminal-1", CommandID: "command-2"},
		{Name: "command.decision", Decision: "decline", Outcome: "declined", RequestID: "request-2", SessionID: "session-1", Role: domain.PlayerRoleObserver, TerminalID: "terminal-1", CommandID: "command-2"},
		{Name: "hack.started", Outcome: "started", SessionID: "session-1", Role: domain.PlayerRoleActive, TerminalID: "terminal-1", PuzzleID: "puzzle-1", HackLevel: 3, AttemptsMax: 4, AttemptsLeft: 4},
		{Name: "hack.guess", Outcome: "rejected", SessionID: "session-1", Role: domain.PlayerRoleActive, TerminalID: "terminal-1", PuzzleID: "puzzle-1", AttemptsLeft: 4},
		{Name: "hack.guess", Outcome: "mismatch", SessionID: "session-1", Role: domain.PlayerRoleActive, TerminalID: "terminal-1", PuzzleID: "puzzle-1", AttemptsLeft: 3},
		{Name: "hack.pattern", Outcome: "dud-removed", SessionID: "session-1", Role: domain.PlayerRoleActive, TerminalID: "terminal-1", PuzzleID: "puzzle-1", AttemptsLeft: 3},
		{Name: "hack.pattern", Outcome: "attempts-replenished", SessionID: "session-1", Role: domain.PlayerRoleActive, TerminalID: "terminal-1", PuzzleID: "puzzle-1", AttemptsLeft: 4},
		{Name: "hack.failed", Outcome: "failed", SessionID: "session-1", Role: domain.PlayerRoleActive, TerminalID: "terminal-1", PuzzleID: "puzzle-1", AttemptsLeft: 0},
		{Name: "hack.reset", Outcome: "reset", TerminalID: "terminal-1", PreviousPuzzleID: "puzzle-1", PuzzleID: "puzzle-2", AttemptsLeft: 4},
		{Name: "hack.started", Outcome: "started", SessionID: "session-1", Role: domain.PlayerRoleActive, TerminalID: "terminal-1", PuzzleID: "puzzle-2", HackLevel: 3, AttemptsMax: 4, AttemptsLeft: 4},
		{Name: "hack.succeeded", Outcome: "succeeded", SessionID: "session-1", Role: domain.PlayerRoleActive, TerminalID: "terminal-1", PuzzleID: "puzzle-2", AttemptsLeft: 2},
		{Name: "hack.started", Outcome: "started", SessionID: "session-1", Role: domain.PlayerRoleActive, TerminalID: "terminal-1", PuzzleID: "puzzle-3", HackLevel: 2, AttemptsMax: 3, AttemptsLeft: 3},
		{Name: "hack.interrupted", Outcome: "interrupted", Reason: "broadcast-ended", SessionID: "session-1", Role: domain.PlayerRoleActive, TerminalID: "terminal-1", PuzzleID: "puzzle-3", AttemptsLeft: 3},
		{Name: "player.disconnected", Outcome: "disconnected", SessionID: "session-1", Role: domain.PlayerRoleObserver},
	}
	app.recordAuditEvents(events, 99)
	path := retained.CurrentPath()
	require.NoError(t, retained.Close())
	contents, err := os.ReadFile(path)
	require.NoError(t, err)
	records := string(contents)
	lines := strings.Split(strings.TrimSpace(records), "\n")
	require.Len(t, lines, len(events), "retained records = %s", records)
	for index, event := range events {
		assert.Contains(t, lines[index], "event="+event.Name)
		assert.Contains(t, lines[index], "outcome="+event.Outcome)
		if event.RequestID != "" {
			assert.Contains(t, lines[index], "request_id="+event.RequestID)
		}
		if event.PuzzleID != "" {
			assert.Contains(t, lines[index], "puzzle_id="+event.PuzzleID)
		}
	}
	assert.Equal(t, 2, strings.Count(records, "request_id=request-1"))
	assert.Equal(t, 2, strings.Count(records, "request_id=request-2"))
	assert.Equal(t, 6, strings.Count(records, " puzzle_id=puzzle-1"))
	assert.Equal(t, 3, strings.Count(records, " puzzle_id=puzzle-2"))
	assert.Equal(t, 2, strings.Count(records, " puzzle_id=puzzle-3"))
	assert.Contains(t, records, "run_id=journey-run")
	assert.Contains(t, records, "revision=99")
}

func TestRetainedRuntimeAuditCorrelatesForwardTerminalTransition(t *testing.T) {
	directory := t.TempDir()
	retained, err := diagnostics.Open(diagnostics.Options{
		Directory: directory,
		Fallback:  io.Discard,
		RunID:     "transition-run",
	})
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, retained.Close()) })
	applicationLogger := logger.Init(t.Context(), logger.Params{
		Level: "info", Format: "text", Writer: retained,
	}).WithField("run_id", retained.RunID())
	app := NewAppWithDependencies(t.Context(), AppDependencies{Logger: applicationLogger})

	events := []controlservice.AuditEvent{
		{
			Name: "command.request_received", Outcome: "accepted", RequestID: "transition-request",
			SessionID: "session-1", Role: domain.PlayerRoleActive, BroadcastID: "broadcast-1",
			TerminalID: "terminal-a", CommandID: "command-to-b", Mode: string(domain.CommandBehaviorTerminalTransition),
		},
		{
			Name: "command.decision", Decision: "approve", Outcome: "succeeded", RequestID: "transition-request",
			SessionID: "session-1", Role: domain.PlayerRoleActive, BroadcastID: "broadcast-1",
			TerminalID: "terminal-a", CommandID: "command-to-b", Mode: string(domain.CommandBehaviorTerminalTransition),
		},
	}
	app.recordAuditEvents(events, 100)
	path := retained.CurrentPath()
	require.NoError(t, retained.Close())

	contents, err := os.ReadFile(path)
	require.NoError(t, err)
	records := string(contents)
	assert.Equal(t, 2, strings.Count(records, "request_id=transition-request"))
	assert.Equal(t, 2, strings.Count(records, "mode=terminal-transition"))
	assert.Contains(t, records, "event=command.request_received")
	assert.Contains(t, records, "event=command.decision")
	assert.Contains(t, records, "run_id=transition-run")
	assert.Contains(t, records, "revision=100")
	assert.NotContains(t, records, "PRIVATE COMMAND NAME")
	assert.NotContains(t, records, "PRIVATE TARGET NAME")
}

func TestApplicationLifecycleContinuesWhenRetainedStorageIsUnavailable(t *testing.T) {
	var fallback bytes.Buffer
	retained, retainedErr := diagnostics.Open(diagnostics.Options{
		Directory: "relative/unavailable", Fallback: &fallback, RunID: "fallback-run",
	})
	require.Error(t, retainedErr)
	t.Cleanup(func() { require.NoError(t, retained.Close()) })
	applicationLogger := logger.Init(t.Context(), logger.Params{
		Level: "info", Format: "text", Writer: retained,
	}).WithField("run_id", retained.RunID())
	recorder := &callRecorder{}
	app := NewAppWithDependencies(t.Context(), AppDependencies{
		Logger: applicationLogger,
		Player: &recordingPlayerServer{recorder: recorder, info: domain.ServerInfo{
			IP: "127.0.0.1", Port: 3690, URL: "http://127.0.0.1:3690",
		}},
		Events: &recordingEventSink{recorder: recorder}, Desktop: &recordingDesktop{recorder: recorder},
	})
	require.NoError(t, app.Start(t.Context()))
	require.NoError(t, app.Shutdown(t.Context()))
	assert.Contains(t, fallback.String(), "application ready")
	assert.Contains(t, fallback.String(), "application shutdown completed")
	assert.Equal(t, []string{
		"player:start", "event:server-info", "desktop:ready", "player:stop", "desktop:close",
	}, recorder.Calls())
}

func TestCoordinatedPlayerJourneyIsUnchangedWhenRetainedStorageIsUnavailable(t *testing.T) {
	type journeyOutcome struct {
		SelectionAccepted bool
		RosterSize        int
		BroadcastActive   bool
		Sessions          int
		Revision          uint64
	}
	runJourney := func(t *testing.T, directory string) (journeyOutcome, string) {
		t.Helper()
		var fallback bytes.Buffer
		retained, _ := diagnostics.Open(diagnostics.Options{Directory: directory, Fallback: &fallback, RunID: "journey-run"})
		t.Cleanup(func() { require.NoError(t, retained.Close()) })
		applicationLogger := logger.Init(t.Context(), logger.Params{
			Level: "info", Format: "text", Writer: retained,
		}).WithField("run_id", retained.RunID())
		router := &coordinationEffectRouter{}
		coordination := controlservice.New(controlservice.Config{Enqueue: router.Enqueue})
		router.Bind(nil, NewAppWithDependencies(t.Context(), AppDependencies{Logger: applicationLogger, Coordination: coordination}))

		_, err := coordination.AddCharacter(domain.CharacterCreatePayload{
			Name: "PRIVATE-CHARACTER-CANARY", Intelligence: 1, ExpectedRevision: coordination.Revision(),
		})
		require.NoError(t, err)
		state, err := coordination.StartBroadcast()
		require.NoError(t, err)
		connectionID := domain.ConnectionID("journey-connection")
		session := coordination.CreateSession(connectionID)
		selection := coordination.SelectCharacter(controlservice.CharacterSelection{
			ConnectionID: connectionID, SessionID: session.SessionID, RequestID: "journey-select",
			BroadcastID: state.Broadcast.ID, CharacterID: state.Roster[0].ID,
		})
		coordination.DetachConnection(connectionID)

		final := coordination.Snapshot()
		return journeyOutcome{
			SelectionAccepted: selection.Accepted, RosterSize: len(final.Roster),
			BroadcastActive: final.Broadcast != nil, Sessions: len(final.Sessions), Revision: final.Revision,
		}, fallback.String()
	}

	available, availableRecords := runJourney(t, t.TempDir())
	unavailable, fallbackRecords := runJourney(t, "relative/unavailable")

	assert.Equal(t, available, unavailable)
	assert.True(t, unavailable.SelectionAccepted)
	assert.NotContains(t, availableRecords, "diagnostics.retention")
	assert.Equal(t, 1, strings.Count(fallbackRecords, "operation=diagnostics.retention outcome=degraded"))
	for _, event := range []string{"player.connected", "player.role_changed", "player.disconnected"} {
		assert.Equal(t, 1, strings.Count(fallbackRecords, "event="+event), "fallback records = %s", fallbackRecords)
	}
	assert.NotContains(t, fallbackRecords, "PRIVATE-CHARACTER-CANARY")
}

func requireOperationRecord(t *testing.T, records []testutil.LogRecord, operation, outcome string) testutil.LogRecord {
	t.Helper()
	return requireMatchingLogRecord(t, records, "operation "+operation+" with outcome "+outcome, func(record testutil.LogRecord) bool {
		return record.Fields["operation"] == operation && record.Fields["outcome"] == outcome
	})
}

func requireEventLogRecord(t *testing.T, records []testutil.LogRecord, event string) testutil.LogRecord {
	t.Helper()
	return requireMatchingLogRecord(t, records, "failed event delivery for "+event, func(record testutil.LogRecord) bool {
		return record.Message == "desktop event delivery failed" && record.Fields["event"] == event
	})
}

func requireMatchingLogRecord(
	t *testing.T,
	records []testutil.LogRecord,
	description string,
	matches func(testutil.LogRecord) bool,
) testutil.LogRecord {
	t.Helper()
	var match *testutil.LogRecord
	for index := range records {
		if matches(records[index]) {
			match = &records[index]
			break
		}
	}
	require.NotNilf(t, match, "matching log record: %s; records=%#v", description, records)
	return *match
}

func TestApplicationLifetimeContextIsRetainedWhileAcquisitionUsesBoundedChild(t *testing.T) {
	t.Parallel()

	composition := context.WithValue(t.Context(), lifecycleContextKey{}, "composition")
	lifetime := context.WithValue(t.Context(), lifecycleContextKey{}, "lifetime")
	player := &contextCapturingPlayer{info: domain.ServerInfo{IP: "127.0.0.1", Port: 3690, URL: "http://127.0.0.1:3690"}}
	desktop := &contextCapturingDesktop{}
	events := &contextCapturingEvents{}
	app := NewAppWithDependencies(composition, AppDependencies{
		Player: player, Desktop: desktop, Events: events, StartupTimeout: time.Minute,
	})
	require.Equal(t, "composition", app.contextSnapshot().Value(lifecycleContextKey{}))

	require.NoError(t, app.Start(lifetime))
	require.Equal(t, "lifetime", app.contextSnapshot().Value(lifecycleContextKey{}))
	require.Equal(t, "lifetime", desktop.readyContext.Value(lifecycleContextKey{}))
	require.Equal(t, "lifetime", events.context.Value(lifecycleContextKey{}))
	require.Equal(t, "lifetime", player.startContext.Value(lifecycleContextKey{}))
	require.NoError(t, player.contextErrAtStart)
	_, bounded := player.startContext.Deadline()
	require.True(t, bounded, "player acquisition must receive the startup-timeout child")
	require.ErrorIs(t, context.Cause(player.startContext), errApplicationStartupComplete)
	require.NoError(t, app.contextSnapshot().Err(), "successful acquisition completion must not cancel the application lifetime")
	require.NoError(t, app.Shutdown(t.Context()))
	require.ErrorIs(t, context.Cause(app.contextSnapshot()), errApplicationShutdown)
}

func TestLifecyclePhaseStaysGoOnlyWhileStatusProjectsActionableState(t *testing.T) {
	t.Parallel()

	t.Run("local ready", func(t *testing.T) {
		t.Parallel()
		app := NewAppWithDependencies(t.Context(), AppDependencies{
			Player: &recordingPlayerServer{recorder: &callRecorder{}, info: domain.ServerInfo{
				IP: "127.0.0.1", Port: 3690, URL: "http://127.0.0.1:3690",
			}},
			Events:  &recordingEventSink{recorder: &callRecorder{}},
			Desktop: &recordingDesktop{recorder: &callRecorder{}},
		})
		require.Equal(t, "constructed", app.lifecyclePhase())
		require.NoError(t, app.Start(t.Context()))
		require.Equal(t, "ready-local", app.lifecyclePhase())

		status := app.GetRuntimeStatus()
		require.NotNil(t, status.ServerInfo)
		require.Equal(t, "http://127.0.0.1:3690", status.ServerInfo.URL)
		require.Empty(t, status.StartupError)
		raw, err := json.Marshal(status)
		require.NoError(t, err)
		require.NotContains(t, string(raw), `"phase"`)
	})

	t.Run("failed startup", func(t *testing.T) {
		t.Parallel()
		app := NewAppWithDependencies(t.Context(), AppDependencies{
			Player: &recordingPlayerServer{recorder: &callRecorder{}, startErr: errors.New("listener occupied")},
		})
		require.Error(t, app.Start(t.Context()))
		require.Equal(t, "failed", app.lifecyclePhase())

		status := app.GetRuntimeStatus()
		require.Nil(t, status.ServerInfo)
		require.Contains(t, status.StartupError, "listener occupied")
		routed := routeRuntimeStatus(status)
		require.Equal(t, status.StartupError, routed.StartupError)
		require.Nil(t, routed.ServerInfo)
	})
}

func TestPlayerConfigCommandsAssociateBeforeInstallingRoster(t *testing.T) {
	t.Parallel()

	coordination := &recordingPlayerConfigCoordination{state: &domain.MasterCoordinationState{Roster: []domain.MasterRosterEntry{}, Sessions: []domain.MasterSessionEntry{}}}
	sessions := &recordingPlayerConfigSession{snapshot: sessionservice.ActiveSession{Path: "/Campaigns/game.json", Session: &domain.Session{Version: 1, Name: "Game", Terminals: []domain.Terminal{}}}}
	configs := &recordingPlayerConfigService{next: playerconfigservice.Result{
		OK: true, FilePath: "/Campaigns/players/shared.json",
		Config: &domain.PlayerConfig{Version: 1, Name: "Shared", Roster: []domain.CharacterRosterEntry{{ID: "mara", Name: "Mara"}}},
	}}
	app := NewAppWithDependencies(t.Context(), AppDependencies{Sessions: sessions, PlayerConfigs: configs, Coordination: coordination})

	result := app.OpenPlayerConfig()
	require.Falsef(t, !result.OK || result.Config == nil || result.State == nil || len(result.State.Roster) != 1,
		"OpenPlayerConfig() = %#v", result)
	{

		got, want := sessions.associations, []string{"/Campaigns/players/shared.json"}
		require.Falsef(t, !cmp.Equal(got, want),
			"session associations = %#v, want %#v", got, want)
	}
	{

		got, want := coordination.installs, []string{"Shared:mara"}
		require.Falsef(t, !cmp.Equal(got, want),
			"coordinator installs = %#v, want %#v", got, want)
	}

}

func TestNewPlayerConfigInstallsEmptyRosterAndPersistsFirstCharacter(t *testing.T) {
	t.Parallel()

	fileSystem := testutil.NewFakeFileSystem()
	target := "/Campaigns/players/empty.json"
	configs := playerconfigservice.NewService(
		playerconfigservice.NewStorage(fileSystem),
		&testutil.FakeDialog{SaveResult: target},
		"/Campaigns",
	)
	coordination := controlservice.New(controlservice.Config{RosterStore: configs})
	sessions := &recordingPlayerConfigSession{snapshot: sessionservice.ActiveSession{
		Path: "/Campaigns/game.json",
		Session: &domain.Session{
			Version:   1,
			Name:      "Game",
			Terminals: []domain.Terminal{},
		},
	}}
	app := NewAppWithDependencies(t.Context(), AppDependencies{
		Sessions:      sessions,
		PlayerConfigs: configs,
		Coordination:  coordination,
	})

	created := app.NewPlayerConfig()
	require.Falsef(t, !created.OK || created.Error != "" || created.Config == nil || created.Session == nil || created.State == nil,
		"NewPlayerConfig() = %#v", created)
	require.Falsef(t, created.Config.FilePath != target || created.Session.PlayerConfig == "" || created.State.PlayerConfig == nil || len(created.State.Roster) != 0,
		"new empty player config was not associated and installed: %#v", created)

	hackerUnavailable := false
	added := app.AddCharacter(CharacterCreatePayload{
		Name: "Mara", Intelligence: 10, HackerPerkAvailable: &hackerUnavailable,
		ExpectedRevision: created.State.Revision,
	})
	require.Falsef(t, !added.OK || added.State == nil || len(added.State.Roster) != 1 || added.State.Roster[0].Name != "Mara" || added.State.Roster[0].Intelligence != 10 || added.State.Roster[0].HackerPerkAvailable,
		"AddCharacter() after empty config = %#v", added)

	stored, ok := fileSystem.File(target)
	require.Falsef(t, !ok,
		"player config was not written to %q", target)

	persisted, err := domain.DecodePlayerConfig(stored)
	require.Falsef(t, err != nil,
		"DecodePlayerConfig() after first add: %v", err)
	require.Falsef(t, len(persisted.Roster) != 1 || persisted.Roster[0].Name != "Mara" || persisted.Roster[0].Intelligence != 10 || persisted.Roster[0].HackerPerkAvailable,
		"persisted roster after first add = %#v", persisted.Roster)

	reopened := playerconfigservice.NewService(
		playerconfigservice.NewStorage(fileSystem),
		&testutil.FakeDialog{OpenResult: target},
		"/Campaigns",
	).Open(t.Context())
	require.True(t, reopened.OK, "Open() after add = %#v", reopened)
	require.NotNil(t, reopened.Config)
	require.Equal(t, persisted, *reopened.Config)
	require.NotEmpty(t, reopened.ContentDigest)

}

func TestRosterMutationConflictReturnsAuthoritativeReselectionGuidance(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		mutate func(t *testing.T, fileSystem *testutil.FakeFileSystem, target string, replacement []byte)
		check  func(t *testing.T, fileSystem *testutil.FakeFileSystem, target string, original, replacement []byte)
	}{
		{
			name: "missing",
			mutate: func(t *testing.T, fileSystem *testutil.FakeFileSystem, target string, _ []byte) {
				t.Helper()
				require.NoError(t, fileSystem.Remove(target))
			},
			check: func(t *testing.T, fileSystem *testutil.FakeFileSystem, target string, _, _ []byte) {
				t.Helper()
				_, exists := fileSystem.File(target)
				require.False(t, exists)
			},
		},
		{
			name: "unreadable",
			mutate: func(_ *testing.T, fileSystem *testutil.FakeFileSystem, target string, _ []byte) {
				fileSystem.ReadErrors[target] = errors.New("permission denied: private path detail")
			},
			check: func(t *testing.T, fileSystem *testutil.FakeFileSystem, target string, original, _ []byte) {
				t.Helper()
				stored, exists := fileSystem.File(target)
				require.True(t, exists)
				require.Equal(t, original, stored)
			},
		},
		{
			name: "replaced",
			mutate: func(_ *testing.T, fileSystem *testutil.FakeFileSystem, target string, replacement []byte) {
				fileSystem.SeedFile(target, replacement)
			},
			check: func(t *testing.T, fileSystem *testutil.FakeFileSystem, target string, _, replacement []byte) {
				t.Helper()
				stored, exists := fileSystem.File(target)
				require.True(t, exists)
				require.Equal(t, replacement, stored)
			},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			fileSystem := testutil.NewFakeFileSystem()
			target := "/Campaigns/players/conflict-" + test.name + ".json"
			configs := playerconfigservice.NewService(
				playerconfigservice.NewStorage(fileSystem),
				&testutil.FakeDialog{SaveResult: target},
				"/Campaigns",
			)
			coordination := controlservice.New(controlservice.Config{RosterStore: configs})
			app := NewAppWithDependencies(t.Context(), AppDependencies{
				Sessions: &recordingPlayerConfigSession{snapshot: sessionservice.ActiveSession{
					Path: "/Campaigns/game.json",
					Session: &domain.Session{
						Version: 1, Name: "Game", Terminals: []domain.Terminal{},
					},
				}},
				PlayerConfigs: configs,
				Coordination:  coordination,
			})

			created := app.NewPlayerConfig()
			require.True(t, created.OK, "NewPlayerConfig() = %#v", created)
			hackerUnavailable := false
			added := app.AddCharacter(CharacterCreatePayload{
				Name: "Mara", Intelligence: 8, HackerPerkAvailable: &hackerUnavailable,
				ExpectedRevision: created.State.Revision,
			})
			require.True(t, added.OK, "AddCharacter() = %#v", added)
			require.Len(t, added.State.Roster, 1)
			original, exists := fileSystem.File(target)
			require.True(t, exists)
			replacement := []byte("{\n  \"version\": 1,\n  \"name\": \"External\",\n  \"roster\": []\n}\n")
			beforeWrites := len(fileSystem.WriteCalls())
			beforeRenames := len(fileSystem.RenameCalls())
			test.mutate(t, fileSystem, target, replacement)

			hackerAvailable := true
			failed := app.UpdateCharacter(CharacterUpdatePayload{
				CharacterID: added.State.Roster[0].ID,
				Name:        "Changed Draft", Intelligence: 10, HackerPerkAvailable: &hackerAvailable,
				ExpectedRevision: added.State.Revision,
			})
			require.False(t, failed.OK)
			require.Contains(t, failed.Error, "reopen or reselect it")
			require.NotContains(t, failed.Error, "private path detail")
			require.Equal(t, added.State, failed.State, "failure must return the last authoritative roster")
			require.Equal(t, beforeWrites, len(fileSystem.WriteCalls()))
			require.Equal(t, beforeRenames, len(fileSystem.RenameCalls()))
			test.check(t, fileSystem, target, original, replacement)
		})
	}
}

func TestDesktopSessionFacadePreservesExplicitPathUnknownFieldsAndNewestRevision(t *testing.T) {
	t.Parallel()

	fileSystem := testutil.NewFakeFileSystem()
	target := "/Campaigns/vault-13/session.json"
	fileSystem.SeedFile(target, []byte(`{
  "version": 1,
  "name": "before",
  "campaignNote": {"keep": true},
  "terminals": [{
    "id": "terminal-1",
    "name": "Overseer",
    "hackLevel": 0,
    "introText": "",
    "terminalNote": 13,
    "root": {"id":"root","type":"folder","name":"ROOT","children":[]}
  }]
}`))
	sessions := sessionservice.NewService(
		sessionservice.NewStorage(fileSystem),
		&testutil.FakeDialog{OpenResult: target},
		sessionservice.Locations{
			DocumentsDefault: "/Users/test/Documents/Fallout Terminal/Sessions",
			BundledDemo:      "/Applications/Fallout Terminal.app/Contents/Resources/sessions/demo.json",
		},
	)
	t.Cleanup(func() { require.NoError(t, sessions.Shutdown(context.WithoutCancel(t.Context()))) })
	app := NewAppWithDependencies(t.Context(), AppDependencies{Sessions: sessions})

	opened := app.OpenSession()
	require.True(t, opened.OK)
	require.Equal(t, target, opened.FilePath)
	require.NotNil(t, opened.Session)

	store := &sessionCommandStateStore{service: sessions}
	for revision := uint64(1); revision <= 3; revision++ {
		edited := *opened.Session
		edited.Name = fmt.Sprintf("revision-%d", revision)
		result := store.SaveAuthoring(t.Context(), controlservice.AuthoringSaveRequest{
			Candidate: edited, ExpectedAuthoringRevision: revision, CorrelationID: fmt.Sprintf("facade-%d", revision),
		})
		require.True(t, result.OK, "revision %d: %#v", revision, result)
		require.Equal(t, revision, result.SessionRevision)
		require.Equal(t, revision+1, result.AuthoringRevision)
	}

	written, ok := fileSystem.File(target)
	require.True(t, ok)
	require.Contains(t, string(written), `"campaignNote"`)
	require.Contains(t, string(written), `"terminalNote"`)
	decoded, err := domain.DecodeSession(written)
	require.NoError(t, err)
	require.Equal(t, "revision-3", decoded.Name)
}

func TestDesktopSessionFacadeSavesRealDemoCrossTerminalLinkAndReopensIt(t *testing.T) {
	t.Parallel()

	raw, err := os.ReadFile("sessions/demo.json")
	require.NoError(t, err)
	target := "/Campaigns/demo-boundary.json"
	fileSystem := testutil.NewFakeFileSystem()
	fileSystem.SeedFile(target, raw)
	sessions := sessionservice.NewService(
		sessionservice.NewStorage(fileSystem),
		&testutil.FakeDialog{OpenResult: target},
		sessionservice.Locations{
			DocumentsDefault: "/Campaigns",
			BundledDemo:      "/Applications/Fallout Terminal.app/Contents/Resources/sessions/demo.json",
		},
	)
	t.Cleanup(func() { require.NoError(t, sessions.Shutdown(context.WithoutCancel(t.Context()))) })
	app := NewAppWithDependencies(t.Context(), AppDependencies{Sessions: sessions})

	opened := app.OpenSession()
	require.True(t, opened.OK, "OpenSession() = %#v", opened)
	require.NotNil(t, opened.Session)
	require.Len(t, opened.Session.Terminals, 6)
	require.Equal(t, []string{"t_demo1", "t_demo2"}, []string{
		opened.Session.Terminals[0].ID,
		opened.Session.Terminals[1].ID,
	})
	transition := findNodeByID(&opened.Session.Terminals[0].Root, "n_cmd_state_change_1")
	require.NotNil(t, transition)
	require.Equal(t, "t_demo2", transition.TerminalTransition.TargetTerminalID)

	edited := domain.CloneSession(*opened.Session)
	edited.Name += " (saved)"
	saved := (&sessionCommandStateStore{service: sessions}).SaveAuthoring(t.Context(), controlservice.AuthoringSaveRequest{
		Candidate: edited, ExpectedAuthoringRevision: 1, CorrelationID: "facade-demo",
	})
	require.True(t, saved.OK, "SaveAuthoring() = %#v", saved)
	require.Equal(t, uint64(1), saved.SessionRevision)
	reopened := app.OpenSession()
	require.True(t, reopened.OK, "reopen = %#v", reopened)
	require.Len(t, reopened.Session.Terminals, 6)
	transition = findNodeByID(&reopened.Session.Terminals[0].Root, "n_cmd_state_change_1")
	require.NotNil(t, transition)
	require.Equal(t, "t_demo2", transition.TerminalTransition.TargetTerminalID)
}

func TestTerminalGroupReplacementPublishesCanonicalSessionBeforeCoordinationAndReturnsDetachedState(t *testing.T) {
	recorder := &callRecorder{}
	canonicalSession := terminalGroupApplicationSession([]domain.TerminalGroup{
		{ID: "operations", Name: "Operations", TerminalIDs: []string{"terminal-b", "terminal-a"}},
	})
	canonicalState := &domain.MasterCoordinationState{
		Revision: 22,
		Broadcast: &domain.MasterBroadcastState{
			ID: "broadcast-group-replacement",
		},
	}
	coordination := &recordingTerminalGroupCoordinationService{
		state:            &domain.MasterCoordinationState{Revision: 21},
		recorder:         recorder,
		replacementState: canonicalState,
		mutation: &controlservice.TerminalGroupMutation{
			Changed: true, Revision: 12, Session: canonicalSession,
		},
	}
	sessions := &loggingSessionCommands{active: sessionservice.ActiveSession{
		Path: "/Campaigns/grouped.json", Session: &canonicalSession,
		RequestedRevision: 12, SavedRevision: 12, SaveState: sessionservice.SaveStateSaved,
	}}
	events := &recordingEventSink{recorder: recorder}
	app := NewAppWithDependencies(t.Context(), AppDependencies{
		Sessions: sessions, Coordination: coordination, Events: events,
	})
	payload := TerminalGroupReplacementPayload{
		TerminalGroups: []domain.TerminalGroup{
			{ID: "operations", Name: "Operations", TerminalIDs: []string{"terminal-b", "terminal-a"}},
		},
		ExpectedSessionRevision: 11, ExpectedCoordinationRevision: 21,
	}

	result := app.ReplaceTerminalGroups(payload)
	require.True(t, result.OK, "ReplaceTerminalGroups() = %#v", result)
	require.Empty(t, result.Error)
	require.Equal(t, uint64(12), result.SessionRevision)
	require.Equal(t, &canonicalSession, result.Session)
	require.Equal(t, canonicalState, result.CoordinationState)
	require.Len(t, coordination.calls, 1)
	require.Equal(t, domain.TerminalGroupCandidate{
		TerminalGroups:               payload.TerminalGroups,
		ExpectedSessionRevision:      11,
		ExpectedCoordinationRevision: 21,
	}, coordination.calls[0].candidate)
	require.Same(t, t.Context(), coordination.calls[0].ctx)
	require.Equal(t, []string{
		"coordinator:replace-terminal-groups",
		"event:session-state",
		"event:coordination-state",
	}, recorder.Calls())

	records := events.Records()
	require.Len(t, records, 2)
	require.Equal(t, sessionStateEvent, records[0].Name)
	sessionEvent, ok := records[0].Payload.(SessionStateEvent)
	require.True(t, ok, "session event = %#v", records[0].Payload)
	require.Equal(t, uint64(12), sessionEvent.Revision)
	require.Equal(t, &canonicalSession, sessionEvent.Session)
	require.Equal(t, coordinationStateEvent, records[1].Name)
	coordinationEvent, ok := records[1].Payload.(*domain.MasterCoordinationState)
	require.True(t, ok, "coordination event = %#v", records[1].Payload)
	require.Equal(t, canonicalState, coordinationEvent)

	result.Session.TerminalGroups[0].TerminalIDs[0] = "mutated-result"
	result.CoordinationState.Revision = 999
	require.Equal(t, []string{"terminal-b", "terminal-a"}, sessionEvent.Session.TerminalGroups[0].TerminalIDs)
	require.Equal(t, uint64(22), coordinationEvent.Revision)
	status := app.GetRuntimeStatus()
	require.Equal(t, uint64(12), status.RequestedRevision)
	require.Equal(t, uint64(12), status.SavedRevision)
	require.Equal(t, uint64(22), status.CoordinationState.Revision)
	sessionEvent.Session.TerminalGroups[0].TerminalIDs[0] = "mutated-event"
	coordinationEvent.Revision = 1000
	require.Equal(t, []string{"terminal-b", "terminal-a"}, sessions.Snapshot().Session.TerminalGroups[0].TerminalIDs)
	require.Equal(t, uint64(22), app.GetRuntimeStatus().CoordinationState.Revision)
}

func TestTerminalGroupReplacementForwardsExactLegacyRepairCandidate(t *testing.T) {
	t.Parallel()

	candidate := []domain.TerminalGroup{{
		ID: "singleton-source", Name: "Source", TerminalIDs: []string{"terminal-a", "terminal-b"},
	}}
	canonicalSession := terminalGroupApplicationSession(candidate)
	coordination := &recordingTerminalGroupCoordinationService{
		replacementState: &domain.MasterCoordinationState{Revision: 9},
		mutation: &controlservice.TerminalGroupMutation{
			Changed: true, Revision: 6, Session: canonicalSession,
		},
	}
	app := NewAppWithDependencies(t.Context(), AppDependencies{Coordination: coordination})

	result := app.ReplaceTerminalGroups(TerminalGroupReplacementPayload{
		TerminalGroups: candidate, ExpectedSessionRevision: 5, ExpectedCoordinationRevision: 8,
	})

	require.True(t, result.OK, "ReplaceTerminalGroups() = %#v", result)
	require.Len(t, coordination.calls, 1)
	require.Equal(t, domain.TerminalGroupCandidate{
		TerminalGroups: candidate, ExpectedSessionRevision: 5, ExpectedCoordinationRevision: 8,
	}, coordination.calls[0].candidate)
	require.Equal(t, candidate, result.Session.TerminalGroups)
}

func TestTerminalGroupReplacementRepairsLegacyDocumentThroughProductionServices(t *testing.T) {
	t.Parallel()

	target := "/Campaigns/legacy-group-repair.json"
	legacy := domain.Session{
		Version: 1, Name: "Legacy group repair",
		Terminals: []domain.Terminal{
			{
				ID: "terminal-a", Name: "A",
				Root: domain.ContentNode{
					ID: "root", Type: domain.NodeFolder, Name: "ROOT",
					Children: []domain.ContentNode{{
						ID: "open-b", Type: domain.NodeCommand, Name: "OPEN B",
						TerminalTransition: &domain.TerminalTransitionConfig{TargetTerminalID: "terminal-b"},
					}},
				},
			},
			{ID: "terminal-b", Name: "B", Root: domain.ContentNode{ID: "root", Type: domain.NodeFolder, Name: "ROOT", Children: []domain.ContentNode{}}},
		},
	}
	raw, err := domain.EncodeSession(legacy)
	require.NoError(t, err)
	fileSystem := testutil.NewFakeFileSystem()
	fileSystem.SeedFile(target, raw)
	locations := sessionservice.Locations{DocumentsDefault: "/Campaigns"}

	newProductionBoundary := func() (*sessionservice.Service, *App) {
		sessions := sessionservice.NewService(
			sessionservice.NewStorage(fileSystem), &testutil.FakeDialog{OpenResult: target}, locations,
		)
		coordination := controlservice.New(controlservice.Config{
			TerminalCatalog:    sessions,
			TerminalGroupStore: &sessionCommandStateStore{service: sessions},
		})
		return sessions, NewAppWithDependencies(t.Context(), AppDependencies{
			Sessions: sessions, Coordination: coordination,
		})
	}

	sessions, app := newProductionBoundary()
	t.Cleanup(func() { _ = sessions.Shutdown(context.WithoutCancel(t.Context())) })
	opened := app.OpenSession()
	require.True(t, opened.OK, "OpenSession() = %#v", opened)
	require.NotNil(t, opened.Session)
	require.Len(t, opened.Session.TerminalGroups, 2)
	var sourceGroup domain.TerminalGroup
	for _, group := range opened.Session.TerminalGroups {
		if slices.Contains(group.TerminalIDs, "terminal-a") {
			sourceGroup = group
		}
	}
	require.NotEmpty(t, sourceGroup.ID)
	candidate := []domain.TerminalGroup{{
		ID: sourceGroup.ID, Name: sourceGroup.Name, TerminalIDs: []string{"terminal-a", "terminal-b"},
	}}
	status := app.GetRuntimeStatus()
	require.NotNil(t, status.CoordinationState)
	result := app.ReplaceTerminalGroups(TerminalGroupReplacementPayload{
		TerminalGroups:               candidate,
		ExpectedSessionRevision:      status.SavedRevision,
		ExpectedCoordinationRevision: status.CoordinationState.Revision,
	})
	require.True(t, result.OK, "ReplaceTerminalGroups() = %#v", result)
	require.Equal(t, candidate, result.Session.TerminalGroups)
	require.NoError(t, sessions.Shutdown(context.WithoutCancel(t.Context())))

	restartedSessions, restartedApp := newProductionBoundary()
	t.Cleanup(func() { _ = restartedSessions.Shutdown(context.WithoutCancel(t.Context())) })
	reopened := restartedApp.OpenSession()
	require.True(t, reopened.OK, "reopen = %#v", reopened)
	require.NotNil(t, reopened.Session)
	require.Equal(t, candidate, reopened.Session.TerminalGroups)
	require.Equal(t, legacy.Terminals, reopened.Session.Terminals)
	transition, ok := restartedSessions.LookupTerminalTransition("terminal-a", "open-b")
	require.True(t, ok)
	require.Equal(t, "terminal-b", transition.Target.TerminalID)
}

func TestTerminalGroupReplacementRepairsMultiLinkLegacyFixtureThroughProductionServices(t *testing.T) {
	t.Parallel()

	raw, err := os.ReadFile("tests/fixtures/session-05-cold-storage.json")
	require.NoError(t, err)
	testTerminalGroupReplacementRepairsMultiLinkLegacyDocumentThroughProductionServices(t, raw)
}

func TestTerminalGroupReplacementRepairsExactAuthoredMultiLinkLegacyDocumentThroughProductionServices(t *testing.T) {
	t.Parallel()

	exactPath := os.Getenv("FALLOUT_BUG004_SOURCE")
	if exactPath == "" {
		t.Skip("set FALLOUT_BUG004_SOURCE to run the exact authored-file regression")
	}
	raw, err := os.ReadFile(exactPath)
	if os.IsNotExist(err) {
		t.Skipf("exact BUG-004 source unavailable at %q", exactPath)
	}
	require.NoError(t, err)
	require.Equal(t,
		"b4ca8b89b7d7af32e05a9b598a007e36a747ef59ce3e2bd15a60d0b3f0ec9438",
		fmt.Sprintf("%x", sha256.Sum256(raw)),
	)
	testTerminalGroupReplacementRepairsMultiLinkLegacyDocumentThroughProductionServices(t, raw)
}

func testTerminalGroupReplacementRepairsMultiLinkLegacyDocumentThroughProductionServices(t *testing.T, raw []byte) {
	t.Helper()

	target := "/Campaigns/session-05-cold-storage.json"
	fileSystem := testutil.NewFakeFileSystem()
	fileSystem.SeedFile(target, raw)
	locations := sessionservice.Locations{DocumentsDefault: "/Campaigns"}

	newProductionBoundary := func() (*sessionservice.Service, *App) {
		sessions := sessionservice.NewService(
			sessionservice.NewStorage(fileSystem), &testutil.FakeDialog{OpenResult: target}, locations,
		)
		coordination := controlservice.New(controlservice.Config{
			TerminalCatalog:    sessions,
			TerminalGroupStore: &sessionCommandStateStore{service: sessions},
		})
		return sessions, NewAppWithDependencies(t.Context(), AppDependencies{
			Sessions: sessions, Coordination: coordination,
		})
	}
	groupByMember := func(groups []domain.TerminalGroup, terminalID string) domain.TerminalGroup {
		t.Helper()
		var found domain.TerminalGroup
		for _, group := range groups {
			if slices.Contains(group.TerminalIDs, terminalID) {
				found = group
				break
			}
		}
		require.NotEmpty(t, found.ID, "terminal %q has no group", terminalID)
		return found
	}

	sessions, app := newProductionBoundary()
	t.Cleanup(func() { _ = sessions.Shutdown(context.WithoutCancel(t.Context())) })
	opened := app.OpenSession()
	require.True(t, opened.OK, "OpenSession() = %#v", opened)
	require.NotNil(t, opened.Session)
	require.Len(t, opened.Session.TerminalGroups, 3)
	serviceGroup := groupByMember(opened.Session.TerminalGroups, "t-krel-service")
	emergencyGroup := groupByMember(opened.Session.TerminalGroups, "t-krel-emergency")
	status := app.GetRuntimeStatus()
	require.NotNil(t, status.CoordinationState)
	beforeSessionRevision := status.SavedRevision
	beforeCoordinationRevision := status.CoordinationState.Revision

	partial := app.ReplaceTerminalGroups(TerminalGroupReplacementPayload{
		TerminalGroups: []domain.TerminalGroup{
			{
				ID: serviceGroup.ID, Name: serviceGroup.Name,
				TerminalIDs: []string{"t-krel-service", "t-krel-admin"},
			},
			emergencyGroup,
		},
		ExpectedSessionRevision:      status.SavedRevision,
		ExpectedCoordinationRevision: status.CoordinationState.Revision,
	})
	require.False(t, partial.OK)
	assert.NotContains(t, partial.Error, `command "svc-access-admin"`)
	assert.Contains(t, partial.Error, `command "adm-emergency"`)
	assert.Equal(t, beforeSessionRevision, partial.SessionRevision)
	require.NotNil(t, partial.Session)
	assert.Equal(t, opened.Session.TerminalGroups, partial.Session.TerminalGroups)
	require.NotNil(t, partial.CoordinationState)
	assert.Equal(t, beforeCoordinationRevision, partial.CoordinationState.Revision)

	status = app.GetRuntimeStatus()
	require.NotNil(t, status.CoordinationState)
	assert.Equal(t, beforeSessionRevision, status.SavedRevision)
	assert.Equal(t, beforeCoordinationRevision, status.CoordinationState.Revision)
	complete := []domain.TerminalGroup{{
		ID: serviceGroup.ID, Name: serviceGroup.Name,
		TerminalIDs: []string{"t-krel-service", "t-krel-admin", "t-krel-emergency"},
	}}
	replaced := app.ReplaceTerminalGroups(TerminalGroupReplacementPayload{
		TerminalGroups:               complete,
		ExpectedSessionRevision:      status.SavedRevision,
		ExpectedCoordinationRevision: status.CoordinationState.Revision,
	})
	require.True(t, replaced.OK, "ReplaceTerminalGroups() = %#v", replaced)
	require.NotNil(t, replaced.Session)
	assert.Equal(t, beforeSessionRevision+1, replaced.SessionRevision)
	require.NotNil(t, replaced.CoordinationState)
	assert.Equal(t, beforeCoordinationRevision+1, replaced.CoordinationState.Revision)
	assert.Equal(t, complete, replaced.Session.TerminalGroups)
	assert.Equal(t, opened.Session.Terminals, replaced.Session.Terminals)
	assert.Equal(t, opened.Session.PlayerConfig, replaced.Session.PlayerConfig)
	require.NoError(t, sessions.Shutdown(context.WithoutCancel(t.Context())))

	restartedSessions, restartedApp := newProductionBoundary()
	t.Cleanup(func() { _ = restartedSessions.Shutdown(context.WithoutCancel(t.Context())) })
	reopened := restartedApp.OpenSession()
	require.True(t, reopened.OK, "reopen = %#v", reopened)
	require.NotNil(t, reopened.Session)
	assert.Equal(t, complete, reopened.Session.TerminalGroups)
	assert.Equal(t, opened.Session.Terminals, reopened.Session.Terminals)
	assert.Equal(t, opened.Session.PlayerConfig, reopened.Session.PlayerConfig)
	_, serviceToAdmin := restartedSessions.LookupTerminalTransition("t-krel-service", "svc-access-admin")
	assert.True(t, serviceToAdmin)
	_, adminToEmergency := restartedSessions.LookupTerminalTransition("t-krel-admin", "adm-emergency")
	assert.True(t, adminToEmergency)
}

// Claude's terminal-group replacement attributes its session-state event to
// Claude, as Claude's authoring save does, so the Overseer installs the new
// groups and adopts the authoring revision the replacement advanced instead
// of keeping its old groups at the new session revision (FR-020). The
// Overseer's own replacement publishes no attribution. Both results report
// the advanced authoring revision.
func TestTerminalGroupReplacementByClaudeIsAttributedToClaude(t *testing.T) {
	t.Parallel()
	fixture := newAgentOverseerFixture(t)
	before := fixture.overseer.Snapshot()
	groups := domain.EnsureTerminalGroups(*before.Session).TerminalGroups
	groups[0].Name = "Пульт Смотрителя"

	replaced, err := fixture.overseer.ReplaceTerminalGroups(t.Context(), groups, before.Document, before.SessionRevision, before.CoordinationRevision(), agent.Basis{})

	require.NoError(t, err)
	require.True(t, replaced.OK, "ReplaceTerminalGroups() = %#v", replaced)
	afterClaude := fixture.overseer.Snapshot()
	require.Equal(t, before.AuthoringRevision+1, afterClaude.AuthoringRevision)
	published := sessionStateEventsOf(t, fixture.events)
	require.NotEmpty(t, published)
	claudeEvent := published[len(published)-1]
	require.Equal(t, afterClaude.SessionRevision, claudeEvent.Revision)
	require.Equal(t, groups, claudeEvent.Session.TerminalGroups)
	require.Equal(t, &AuthoringChangeAttribution{
		Actor: domain.FacilityChangeActorAgent, Label: "Группы терминалов",
		PreviousAuthoringRevision: before.AuthoringRevision, AuthoringRevision: afterClaude.AuthoringRevision,
	}, claudeEvent.AuthoringChange)

	groups[0].Name = "Пульт"
	result := fixture.app.ReplaceTerminalGroups(TerminalGroupReplacementPayload{
		TerminalGroups: groups, ExpectedSessionRevision: afterClaude.SessionRevision,
		ExpectedCoordinationRevision: fixture.overseer.Snapshot().CoordinationRevision(),
	})

	require.True(t, result.OK, "ReplaceTerminalGroups() = %#v", result)
	afterOverseer := fixture.overseer.Snapshot()
	require.Equal(t, afterClaude.AuthoringRevision+1, afterOverseer.AuthoringRevision)
	require.Equal(t, afterOverseer.AuthoringRevision, result.AuthoringRevision,
		"the result must report the authoring revision the replacement advanced")
	published = sessionStateEventsOf(t, fixture.events)
	overseerEvent := published[len(published)-1]
	require.Equal(t, afterOverseer.SessionRevision, overseerEvent.Revision)
	require.Nil(t, overseerEvent.AuthoringChange, "the Overseer's replacement carries no attribution")
}

// TestTerminalGroupReplacementRefusalsReportTheAuthoringRevision covers
// FR-018 on the real App: every refused terminal-group replacement reports
// the current authoring revision with the canonical session, so the
// Overseer can tell whether the session it is handed carries a step it has
// not installed yet.
func TestTerminalGroupReplacementRefusalsReportTheAuthoringRevision(t *testing.T) {
	t.Parallel()
	fixture := newAgentOverseerFixture(t)
	// A Claude step first, so the authoring revision is not the opening one.
	before := fixture.overseer.Snapshot()
	renamed := domain.EnsureTerminalGroups(*before.Session).TerminalGroups
	renamed[0].Name = "Пульт Смотрителя"
	replaced, err := fixture.overseer.ReplaceTerminalGroups(t.Context(), renamed, before.Document, before.SessionRevision, before.CoordinationRevision(), agent.Basis{})
	require.NoError(t, err)
	require.True(t, replaced.OK, "ReplaceTerminalGroups() = %#v", replaced)
	current := fixture.overseer.Snapshot()
	require.Positive(t, current.AuthoringRevision)
	groups := domain.EnsureTerminalGroups(*current.Session).TerminalGroups
	// n_cmd_state_change_1 leads from t_demo1 to t_demo2, so splitting
	// their group invalidates it.
	split := append([]domain.TerminalGroup{
		{ID: groups[0].ID, Name: groups[0].Name, TerminalIDs: []string{"t_demo1"}},
		{ID: "split-console", Name: "Аварийный доступ", TerminalIDs: []string{"t_demo2"}},
	}, groups[1:]...)
	tests := map[string]struct {
		payload  TerminalGroupReplacementPayload
		document uint64
	}{
		"stale session revision": {payload: TerminalGroupReplacementPayload{
			TerminalGroups: groups, ExpectedSessionRevision: current.SessionRevision - 1,
			ExpectedCoordinationRevision: current.CoordinationRevision(),
		}},
		"stale coordination revision": {payload: TerminalGroupReplacementPayload{
			TerminalGroups: groups, ExpectedSessionRevision: current.SessionRevision,
			ExpectedCoordinationRevision: current.CoordinationRevision() - 1,
		}},
		"a transition left between groups": {payload: TerminalGroupReplacementPayload{
			TerminalGroups: split, ExpectedSessionRevision: current.SessionRevision,
			ExpectedCoordinationRevision: current.CoordinationRevision(),
		}},
		"another document": {
			payload: TerminalGroupReplacementPayload{
				TerminalGroups: groups, ExpectedSessionRevision: current.SessionRevision,
				ExpectedCoordinationRevision: current.CoordinationRevision(),
			},
			document: current.Document + 1,
		},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			result := fixture.app.replaceTerminalGroups(t.Context(), tt.payload, domain.FacilityChangeActorOverseer, "", tt.document, nil)

			require.False(t, result.OK, "the replacement is refused")
			assert.NotEmpty(t, result.Error)
			assert.Equal(t, current.AuthoringRevision, result.AuthoringRevision,
				"a refusal reports the current authoring revision")
			require.NotNil(t, result.Session)
			assert.Equal(t, current.SessionRevision, result.SessionRevision)
		})
	}
	assert.Equal(t, current.AuthoringRevision, fixture.overseer.Snapshot().AuthoringRevision, "nothing was replaced")
}

func TestTerminalGroupReplacementStaleFailureReturnsLatestProjectionsWithoutPublishing(t *testing.T) {
	recorder := &callRecorder{}
	canonicalSession := terminalGroupApplicationSession([]domain.TerminalGroup{
		{ID: "left", Name: "Left", TerminalIDs: []string{"terminal-a"}},
		{ID: "right", Name: "Right", TerminalIDs: []string{"terminal-b"}},
	})
	canonicalState := &domain.MasterCoordinationState{Revision: 32}
	coordination := &recordingTerminalGroupCoordinationService{
		state:            canonicalState,
		recorder:         recorder,
		replacementState: canonicalState,
		err:              errors.New("coordination revision changed; review the latest group state"),
	}
	sessions := &loggingSessionCommands{active: sessionservice.ActiveSession{
		Path: "/Campaigns/latest-grouped.json", Session: &canonicalSession,
		RequestedRevision: 17, SavedRevision: 17, SaveState: sessionservice.SaveStateSaved,
	}}
	events := &recordingEventSink{recorder: recorder}
	app := NewAppWithDependencies(t.Context(), AppDependencies{
		Sessions: sessions, Coordination: coordination, Events: events,
	})

	result := app.ReplaceTerminalGroups(TerminalGroupReplacementPayload{
		TerminalGroups: []domain.TerminalGroup{
			{ID: "combined", Name: "Combined", TerminalIDs: []string{"terminal-a", "terminal-b"}},
		},
		ExpectedSessionRevision: 16, ExpectedCoordinationRevision: 31,
	})
	require.False(t, result.OK)
	require.Contains(t, result.Error, "coordination revision")
	require.Equal(t, uint64(17), result.SessionRevision)
	require.Equal(t, &canonicalSession, result.Session)
	require.Equal(t, canonicalState, result.CoordinationState)
	require.Len(t, coordination.calls, 1)
	require.Equal(t, []string{"coordinator:replace-terminal-groups"}, recorder.Calls())
	require.Empty(t, events.Records(), "stale rejection must not publish canonical-change events")
	status := app.GetRuntimeStatus()
	require.Equal(t, uint64(17), status.RequestedRevision)
	require.Equal(t, uint64(17), status.SavedRevision)
	require.Equal(t, canonicalState, status.CoordinationState)

	result.Session.TerminalGroups[0].TerminalIDs[0] = "mutated-failure"
	result.CoordinationState.Revision = 999
	require.Equal(t, []string{"terminal-a"}, sessions.Snapshot().Session.TerminalGroups[0].TerminalIDs)
	require.Equal(t, uint64(32), app.GetRuntimeStatus().CoordinationState.Revision)
}

func TestTerminalGroupReplacementUsesCanonicalStoreRejectionProjection(t *testing.T) {
	t.Parallel()

	canonicalSession := terminalGroupApplicationSession([]domain.TerminalGroup{
		{ID: "left", Name: "Left", TerminalIDs: []string{"terminal-a"}},
		{ID: "right", Name: "Right", TerminalIDs: []string{"terminal-b"}},
	})
	canonicalState := &domain.MasterCoordinationState{Revision: 44}
	coordination := &recordingTerminalGroupCoordinationService{
		state:            canonicalState,
		replacementState: canonicalState,
		mutation: &controlservice.TerminalGroupMutation{
			Revision: 19,
			Session:  canonicalSession,
		},
		err: errors.New(`terminal group candidate invalidates authored transitions: ` +
			`terminal transition command "open-b" in terminal "terminal-a" targets terminal "terminal-b" and crosses groups "left" and "right"; ` +
			`terminal transition command "open-b-backup" in terminal "terminal-a" targets terminal "terminal-b" and crosses groups "left" and "right"`),
	}
	app := NewAppWithDependencies(t.Context(), AppDependencies{Coordination: coordination})

	result := app.ReplaceTerminalGroups(TerminalGroupReplacementPayload{
		TerminalGroups: []domain.TerminalGroup{
			{ID: "combined", Name: "Combined", TerminalIDs: []string{"terminal-a", "terminal-b"}},
		},
		ExpectedSessionRevision: 18, ExpectedCoordinationRevision: 43,
	})

	require.False(t, result.OK)
	require.Contains(t, result.Error, `command "open-b"`)
	require.Contains(t, result.Error, `command "open-b-backup"`)
	require.Contains(t, result.Error, "terminal-a")
	require.Contains(t, result.Error, "terminal-b")
	require.Equal(t, uint64(19), result.SessionRevision)
	require.Equal(t, &canonicalSession, result.Session)
	require.Equal(t, canonicalState, result.CoordinationState)
}

func terminalGroupApplicationSession(groups []domain.TerminalGroup) domain.Session {
	return domain.Session{
		Version: 1,
		Name:    "Terminal group application fixture",
		Terminals: []domain.Terminal{
			{ID: "terminal-a", Name: "A", Root: domain.ContentNode{ID: "root", Type: domain.NodeFolder, Name: "ROOT", Children: []domain.ContentNode{}}},
			{ID: "terminal-b", Name: "B", Root: domain.ContentNode{ID: "root", Type: domain.NodeFolder, Name: "ROOT", Children: []domain.ContentNode{}}},
		},
		TerminalGroups: groups,
	}
}

func TestTerminalActivationValidatesRealDemoLinkAgainstCompleteActiveSession(t *testing.T) {
	t.Parallel()

	raw, err := os.ReadFile("sessions/demo.json")
	require.NoError(t, err)
	target := "/Campaigns/demo-activation.json"
	fileSystem := testutil.NewFakeFileSystem()
	fileSystem.SeedFile(target, raw)
	sessions := sessionservice.NewService(
		sessionservice.NewStorage(fileSystem),
		&testutil.FakeDialog{OpenResult: target},
		sessionservice.Locations{DocumentsDefault: "/Campaigns"},
	)
	t.Cleanup(func() { require.NoError(t, sessions.Shutdown(context.WithoutCancel(t.Context()))) })
	coordination := &recordingTerminalCoordinationService{
		state: &domain.MasterCoordinationState{
			Revision:  1,
			Broadcast: &domain.MasterBroadcastState{ID: "broadcast-demo-activation"},
		},
	}
	app := NewAppWithDependencies(t.Context(), AppDependencies{Sessions: sessions, Coordination: coordination})

	opened := app.OpenSession()
	require.True(t, opened.OK, "OpenSession() = %#v", opened)
	require.Len(t, opened.Session.Terminals, 6)
	source := opened.Session.Terminals[0]
	result := app.RequestTerminalActivation(LiveTerminalPayload{
		TerminalID: source.ID, TerminalName: source.Name, Tree: source.Root,
		HackLevel: source.HackLevel, IntroText: source.IntroText,
	})
	require.True(t, result.OK, "RequestTerminalActivation() = %#v", result)
	require.Len(t, coordination.targets, 1)
	transition := findNodeByID(&coordination.targets[0].Tree, "n_cmd_state_change_1")
	require.NotNil(t, transition)
	require.Equal(t, "t_demo2", transition.TerminalTransition.TargetTerminalID)
}

func TestApplicationUnwindsPartialStartup(t *testing.T) {
	recorder := &callRecorder{}
	player := &recordingPlayerServer{
		recorder: recorder,
		info:     domain.ServerInfo{IP: "127.0.0.1", Port: 3690, URL: "http://127.0.0.1:3690"},
	}
	app := NewAppWithDependencies(t.Context(), AppDependencies{
		Player: player,
		Events: &recordingEventSink{recorder: recorder, err: errors.New("bridge unavailable")},
		Desktop: &recordingDesktop{
			recorder: recorder,
		},
	})

	err := app.Start(t.Context())
	require.Falsef(t, err == nil || !strings.Contains(err.Error(), "bridge"),
		"Start() error = %v, want actionable bridge error", err)
	{

		got, want := recorder.Calls(), []string{"player:start", "event:server-info", "player:stop"}
		require.Falsef(t, !cmp.Equal(got, want),
			"partial-start calls = %v, want %v", got, want)
	}

	status := app.GetRuntimeStatus()
	require.Falsef(t, status.ServerInfo != nil || !strings.Contains(status.StartupError, "bridge"),
		"failure status = %#v", status)

}

func TestApplicationShutdownIsReverseOrderedAndIdempotent(t *testing.T) {
	recorder := &callRecorder{}
	app := NewAppWithDependencies(t.Context(), AppDependencies{
		Sessions: &recordingSessionService{recorder: recorder},
		Player: &recordingPlayerServer{
			recorder: recorder,
			info:     domain.ServerInfo{IP: "127.0.0.1", Port: 3690, URL: "http://127.0.0.1:3690"},
		},
		Events:  &recordingEventSink{recorder: recorder},
		Desktop: &recordingDesktop{recorder: recorder},
	})
	{
		err := app.Start(t.Context())
		require.Falsef(t, err != nil,
			"Start() error = %v", err)
	}

	recorder.Reset()
	{
		err := app.Shutdown(t.Context())
		require.Falsef(t, err != nil,
			"Shutdown() error = %v", err)
	}
	{

		err := app.Shutdown(t.Context())
		require.Falsef(t, err != nil,
			"second Shutdown() error = %v", err)
	}
	{

		got, want := recorder.Calls(), []string{"player:stop", "session:shutdown", "desktop:close"}
		require.Falsef(t, !cmp.Equal(got, want),
			"shutdown calls = %v, want %v", got, want)
	}

}

func TestApplicationStartupFailureCleansBoundedResourcesExactlyOnce(t *testing.T) {
	recorder := &callRecorder{}
	player := &recordingPlayerServer{
		recorder: recorder,
		info:     domain.ServerInfo{IP: "127.0.0.1", Port: 3690, URL: "http://127.0.0.1:3690"},
	}
	sessions := &recordingSessionService{recorder: recorder}
	publicAccess := &recordingPublicAccessCore{
		recorder: recorder,
		snapshot: tunnelservice.PublicAccessSnapshot{
			Preferences: tunnelservice.DefaultPublicAccessPreferences(),
			Status: tunnelservice.PublicAccessStatus{
				State: tunnelservice.LifecycleReady, PublicURL: "https://public.example",
			},
		},
	}
	live := &recordingLiveService{}
	coordination := &recordingBroadcastLifecycleService{}
	const cleanupTimeout = 50 * time.Millisecond
	app := NewAppWithDependencies(t.Context(), AppDependencies{
		Sessions: sessions, Live: live, Coordination: coordination,
		Player: player, PublicAccess: publicAccess,
		Events:          &recordingEventSink{recorder: recorder, err: errors.New("bridge unavailable")},
		ShutdownTimeout: cleanupTimeout,
	})

	startedAt := time.Now()
	err := app.Start(t.Context())
	require.ErrorContains(t, err, "bridge unavailable")
	require.NoError(t, app.Shutdown(t.Context()))

	assert.Equal(t, []string{
		"player:start", "public:initialize", "event:server-info",
		"public:shutdown", "player:stop", "session:shutdown",
	}, recorder.Calls())
	assert.Equal(t, 1, publicAccess.shutdowns)
	assert.Equal(t, 1, live.clearCalls)
	assert.Equal(t, 1, coordination.shutdownCalls)
	require.Len(t, publicAccess.shutdownContexts, 1)
	require.Len(t, player.stopContexts, 1)
	require.Len(t, sessions.shutdownContexts, 1)
	requireCleanupContextBounded(t, publicAccess.shutdownContexts[0], startedAt, cleanupTimeout)
	requireCleanupContextBounded(t, player.stopContexts[0], startedAt, cleanupTimeout)
	requireCleanupContextBounded(t, sessions.shutdownContexts[0], startedAt, cleanupTimeout)
}

func TestApplicationNormalCloseCleansConnectedPlayersPublicAccessAndProcessesExactlyOnce(t *testing.T) {
	recorder := &callRecorder{}
	player := &recordingPlayerServer{
		recorder: recorder,
		info: domain.ServerInfo{
			IP: "127.0.0.1", Port: 3690,
			URL: "http://127.0.0.1:3690", LocalURL: "http://127.0.0.1:3690",
		},
	}
	sessions := &recordingSessionService{recorder: recorder}
	publicAccess := &recordingPublicAccessCore{
		recorder: recorder,
		snapshot: tunnelservice.PublicAccessSnapshot{
			Preferences: tunnelservice.DefaultPublicAccessPreferences(),
			Status: tunnelservice.PublicAccessStatus{
				State: tunnelservice.LifecycleReady, PublicURL: "https://public.example",
			},
		},
	}
	live := &recordingLiveService{}
	coordination := &recordingBroadcastLifecycleService{}
	const cleanupTimeout = 50 * time.Millisecond
	app := NewAppWithDependencies(t.Context(), AppDependencies{
		Sessions: sessions, Live: live, Coordination: coordination,
		Player: player, PublicAccess: publicAccess,
		Events: &recordingEventSink{recorder: recorder}, Desktop: &recordingDesktop{recorder: recorder},
		ShutdownTimeout: cleanupTimeout,
	})
	require.NoError(t, app.Start(t.Context()))
	t.Cleanup(func() {
		cleanupContext, cancel := context.WithTimeout(context.WithoutCancel(t.Context()), time.Second)
		defer cancel()
		require.NoError(t, app.Shutdown(cleanupContext))
	})
	app.updateClientCount(2)
	require.Equal(t, 2, app.GetRuntimeStatus().ClientCount)
	recorder.Reset()

	startedAt := time.Now()
	require.NoError(t, app.Shutdown(t.Context()))
	require.NoError(t, app.Shutdown(t.Context()))

	assert.Equal(t, []string{
		"public:shutdown", "player:stop", "session:shutdown", "desktop:close",
	}, recorder.Calls())
	assert.Equal(t, 1, publicAccess.shutdowns)
	assert.Equal(t, 1, live.clearCalls)
	assert.Equal(t, 1, coordination.shutdownCalls)
	require.Len(t, publicAccess.shutdownContexts, 1)
	require.Len(t, player.stopContexts, 1)
	require.Len(t, sessions.shutdownContexts, 1)
	requireCleanupContextBounded(t, publicAccess.shutdownContexts[0], startedAt, cleanupTimeout)
	requireCleanupContextBounded(t, player.stopContexts[0], startedAt, cleanupTimeout)
	requireCleanupContextBounded(t, sessions.shutdownContexts[0], startedAt, cleanupTimeout)
}

func requireCleanupContextBounded(t *testing.T, ctx context.Context, startedAt time.Time, timeout time.Duration) {
	t.Helper()
	require.NotNil(t, ctx)
	deadline, ok := ctx.Deadline()
	require.True(t, ok, "cleanup context must have a deadline")
	assert.LessOrEqual(t, deadline.Sub(startedAt), timeout+250*time.Millisecond,
		"cleanup context must be bounded by the configured shutdown timeout")
}

func TestApplicationPlayerStartFailureNeverReportsReady(t *testing.T) {
	recorder := &callRecorder{}
	app := NewAppWithDependencies(t.Context(), AppDependencies{
		Player:  &recordingPlayerServer{recorder: recorder, startErr: errors.New("port 3690 is already in use")},
		Events:  &recordingEventSink{recorder: recorder},
		Desktop: &recordingDesktop{recorder: recorder},
	})

	err := app.Start(t.Context())
	require.Falsef(t, err == nil || !strings.Contains(err.Error(), "3690"),
		"Start() error = %v, want port detail", err)
	{

		got, want := recorder.Calls(), []string{"player:start"}
		require.Falsef(t, !cmp.Equal(got, want),
			"failed startup calls = %v, want %v", got, want)
	}
	{

		status := app.GetRuntimeStatus()
		require.Falsef(t, status.ServerInfo != nil || !strings.Contains(status.StartupError, "3690"),
			"failure status = %#v", status)
	}

}

func TestBridgeRejectsInvalidLivePayloadsBeforeMutation(t *testing.T) {
	coordination := &recordingTerminalCoordinationService{
		state: &domain.MasterCoordinationState{
			Revision: 1, Broadcast: &domain.MasterBroadcastState{ID: "broadcast-1"},
		},
	}
	app := NewAppWithDependencies(t.Context(), AppDependencies{Coordination: coordination})

	activationResult := app.RequestTerminalActivation(LiveTerminalPayload{
		TerminalID:   "terminal-1",
		TerminalName: "Overseer",
		Tree: domain.ContentNode{
			ID: "root", Type: domain.NodeCommand, Name: "not a folder", Text: "invalid root",
		},
		HackLevel: 1,
	})
	require.Falsef(t, activationResult.OK || activationResult.Error == "",
		"RequestTerminalActivation(invalid) = %#v, want structured validation error", activationResult)
	require.Emptyf(t, coordination.targets, "invalid live payloads reached coordinator")

}

func TestRuntimeStatusReturnsCompleteDetachedSnapshot(t *testing.T) {
	app := NewAppWithDependencies(t.Context(), AppDependencies{})
	app.serverInfo = &domain.ServerInfo{
		IP: "192.0.2.10", Port: 3690, URL: "http://192.0.2.10:3690",
	}
	app.clientCount = 4
	app.hackState = &domain.PublicHackState{
		Level: 2, AttemptsMax: 4, AttemptsLeft: 3, Log: []string{"ENTRY DENIED"},
		Columns: []domain.HackColumn{{Addresses: []string{"0xF000"}, Text: "...."}},
	}
	app.saveState = "saving"
	app.requestedRevision = 8
	app.savedRevision = 7

	status := app.GetRuntimeStatus()
	require.Falsef(t, status.ServerInfo == nil || status.ServerInfo.URL != "http://192.0.2.10:3690",
		"RuntimeStatus.ServerInfo = %#v", status.ServerInfo)
	require.Falsef(t, status.ClientCount != 4 || status.HackState == nil || status.HackState.AttemptsLeft != 3,
		"RuntimeStatus bridge state = %#v", status)
	require.Falsef(t, status.SaveState != "saving" || status.RequestedRevision != 8 || status.SavedRevision != 7,
		"RuntimeStatus save state = %#v", status)

	status.ServerInfo.URL = "mutated"
	status.HackState.Log[0] = "mutated"
	status.HackState.Columns[0].Addresses[0] = "mutated"
	again := app.GetRuntimeStatus()
	require.Falsef(t, again.ServerInfo.URL == "mutated" || again.HackState.Log[0] == "mutated" || again.HackState.Columns[0].Addresses[0] == "mutated",
		"GetRuntimeStatus returned aliases into canonical state: %#v", again)

}

func TestCoordinationBridgeAddsCharacterStartsBroadcastAndReplaysDetachedState(t *testing.T) {
	recorder := &callRecorder{}
	events := &recordingEventSink{recorder: recorder}
	service := &recordingCoordinationService{
		state: &domain.MasterCoordinationState{Revision: 4},
		addState: &domain.MasterCoordinationState{
			Revision: 5,
			Roster: []domain.MasterRosterEntry{{
				ID: "character-1", Name: "Mara", Intelligence: 8, HackerPerkAvailable: false,
			}},
		},
		startState: &domain.MasterCoordinationState{
			Revision: 6,
			Roster:   []domain.MasterRosterEntry{{ID: "character-1", Name: "Mara"}},
			Broadcast: &domain.MasterBroadcastState{
				ID: "broadcast-1",
			},
		},
	}
	app := NewAppWithDependencies(t.Context(), AppDependencies{Coordination: service, Events: events})

	initial := app.GetRuntimeStatus()
	require.Falsef(t, initial.CoordinationState == nil || initial.CoordinationState.Revision != 4,
		"initial coordination status = %#v, want replayable revision 4", initial.CoordinationState)

	hackerUnavailable := false
	added := app.AddCharacter(CharacterCreatePayload{
		Name: "  Mara  ", Intelligence: 8, HackerPerkAvailable: &hackerUnavailable, ExpectedRevision: 4,
	})
	require.Falsef(t, !added.OK || added.Error != "" || added.State == nil || added.State.Revision != 5 || added.State.Roster[0].Intelligence != 8 || added.State.Roster[0].HackerPerkAvailable,
		"AddCharacter() = %#v, want accepted revision 5", added)
	{

		got, want := service.addPayloads, []domain.CharacterCreatePayload{{
			Name: "Mara", Intelligence: 8, HackerPerkAvailable: false, ExpectedRevision: 4,
		}}
		require.Falsef(t, !cmp.Equal(got, want),
			"coordinator AddCharacter calls = %v, want %v", got, want)
	}

	added.State.Roster[0].Name = "mutated result"

	started := app.StartBroadcast()
	require.Falsef(t, !started.OK || started.Error != "" || started.State == nil || started.State.Broadcast == nil || started.State.Broadcast.ID != "broadcast-1",
		"StartBroadcast() = %#v, want accepted broadcast", started)

	started.State.Roster[0].Name = "mutated start result"

	status := app.GetRuntimeStatus()
	require.Falsef(t, status.CoordinationState == nil || status.CoordinationState.Revision != 6 || status.CoordinationState.Roster[0].Name != "Mara",
		"detached coordination status = %#v", status.CoordinationState)

	records := events.Records()
	require.Falsef(t, len(records) != 2 || records[0].Name != "coordination-state" || records[1].Name != "coordination-state",
		"coordination events = %#v, want add then start snapshots", records)

	last, ok := records[1].Payload.(*domain.MasterCoordinationState)
	require.Falsef(t, !ok || last == nil || last.Broadcast == nil || last.Broadcast.ID != "broadcast-1",
		"last coordination event = %#v", records[1])

	last.Roster[0].Name = "mutated event"
	{
		replay := app.GetRuntimeStatus().CoordinationState
		require.Falsef(t, replay == nil || replay.Roster[0].Name != "Mara",
			"event payload aliased runtime status: %#v", replay)
	}

}

func TestCoordinationBridgeRejectsInvalidOrFailedCommandsWithoutPartialState(t *testing.T) {
	recorder := &callRecorder{}
	service := &recordingCoordinationService{
		state:    &domain.MasterCoordinationState{Revision: 9, Roster: []domain.MasterRosterEntry{{ID: "character-1", Name: "Mara"}}},
		addErr:   errors.New("roster unavailable"),
		startErr: errors.New("broadcast already active"),
	}
	app := NewAppWithDependencies(t.Context(), AppDependencies{
		Coordination: service,
		Events:       &recordingEventSink{recorder: recorder},
	})

	hackerAvailable := true
	invalidPayloads := []CharacterCreatePayload{
		{Name: "   ", Intelligence: 5, HackerPerkAvailable: &hackerAvailable, ExpectedRevision: 9},
		{Name: strings.Repeat("x", 81), Intelligence: 5, HackerPerkAvailable: &hackerAvailable, ExpectedRevision: 9},
		{Name: strings.Repeat("é", 81), Intelligence: 5, HackerPerkAvailable: &hackerAvailable, ExpectedRevision: 9},
		{Name: "Boone", Intelligence: 0, HackerPerkAvailable: &hackerAvailable, ExpectedRevision: 9},
		{Name: "Boone", Intelligence: 11, HackerPerkAvailable: &hackerAvailable, ExpectedRevision: 9},
		{Name: "Boone", Intelligence: 5, HackerPerkAvailable: nil, ExpectedRevision: 9},
	}
	for index, payload := range invalidPayloads {
		invalid := app.AddCharacter(payload)
		require.Falsef(t, invalid.OK || invalid.Error == "" || len(service.addPayloads) != 0,
			"AddCharacter(invalid %d) = %#v, calls = %v", index, invalid, service.addPayloads)
	}

	failedAdd := app.AddCharacter(CharacterCreatePayload{
		Name: "Boone", Intelligence: 5, HackerPerkAvailable: &hackerAvailable, ExpectedRevision: 9,
	})
	require.Falsef(t, failedAdd.OK || !strings.Contains(failedAdd.Error, "roster"),
		"AddCharacter(failed) = %#v", failedAdd)

	failedStart := app.StartBroadcast()
	require.Falsef(t, failedStart.OK || !strings.Contains(failedStart.Error, "already"),
		"StartBroadcast(failed) = %#v", failedStart)

	status := app.GetRuntimeStatus()
	require.Falsef(t, status.CoordinationState == nil || status.CoordinationState.Revision != 9 || len(status.CoordinationState.Roster) != 1,
		"failed commands partially changed status: %#v", status.CoordinationState)
	{

		records := recorder.Calls()
		require.Falsef(t, len(records) != 0,
			"failed commands emitted coordination events: %v", records)
	}

}

func TestBroadcastLifecycleBridgeEndsRestartsReplaysAndDisposesWithoutDurableMutation(t *testing.T) {
	recorder := &callRecorder{}
	activeID := "terminal-1"
	coordination := &recordingBroadcastLifecycleService{
		state: &domain.MasterCoordinationState{
			Revision: 80, Roster: []domain.MasterRosterEntry{{ID: "character-1", Name: "Mara"}},
			Broadcast: &domain.MasterBroadcastState{ID: "broadcast-1", ActiveTerminalID: &activeID},
		},
		endState: &domain.MasterCoordinationState{Revision: 81, Roster: []domain.MasterRosterEntry{{ID: "character-1", Name: "Mara"}}},
	}
	coordination.startState = &domain.MasterCoordinationState{
		Revision: 82, Roster: []domain.MasterRosterEntry{{ID: "character-1", Name: "Mara"}},
		Broadcast: &domain.MasterBroadcastState{ID: "broadcast-2"},
	}
	durable := &recordingSessionService{recorder: recorder}
	app := NewAppWithDependencies(t.Context(), AppDependencies{
		Coordination: coordination, Sessions: durable, Events: &recordingEventSink{recorder: recorder},
	})

	ended := app.EndBroadcast()
	require.Falsef(t, !ended.OK || ended.Error != "" || ended.State == nil || ended.State.Broadcast != nil || ended.State.Revision != 81,
		"EndBroadcast() = %#v", ended)

	restarted := app.StartBroadcast()
	require.Falsef(t, !restarted.OK || restarted.State == nil || restarted.State.Broadcast == nil || restarted.State.Broadcast.ID != "broadcast-2",
		"second StartBroadcast() = %#v", restarted)
	{

		status := app.GetRuntimeStatus()
		require.Falsef(t, status.CoordinationState == nil || status.CoordinationState.Broadcast == nil || status.CoordinationState.Broadcast.ID != "broadcast-2",
			"broadcast lifecycle replay status = %#v", status)
	}
	require.Falsef(t, coordination.endCalls != 1 || coordination.startCalls != 1,
		"lifecycle calls end/start = %d/%d", coordination.endCalls, coordination.startCalls)
	{

		err := app.Shutdown(t.Context())
		require.False(t, err != nil,
			err)
	}
	require.Falsef(t, coordination.shutdownCalls != 1,
		"coordination shutdown calls = %d, want 1", coordination.shutdownCalls)
	require.Falsef(t, durable.shutdownCalls != 1,
		"durable session shutdown calls = %d, want 1 without mutation commands", durable.shutdownCalls)

}

func TestCoordinationBridgeValidatesSessionAndAssignmentCorrections(t *testing.T) {
	recorder := &callRecorder{}
	initial := &domain.MasterCoordinationState{
		Revision: 20,
		Roster: []domain.MasterRosterEntry{
			{ID: "character-1", Name: "Mara"},
			{ID: "character-2", Name: "Boone"},
		},
		Sessions: []domain.MasterSessionEntry{
			{ID: "session-1", FallbackName: "DEVICE 1", Connected: true},
			{ID: "session-2", FallbackName: "DEVICE 2", Connected: true},
		},
		Broadcast: &domain.MasterBroadcastState{ID: "broadcast-1"},
	}
	service := &recordingCorrectionCoordinationService{
		state: initial,
	}
	events := &recordingEventSink{recorder: recorder}
	app := NewAppWithDependencies(t.Context(), AppDependencies{
		Coordination: service,
		Sessions:     &recordingSessionService{recorder: recorder},
		Events:       events,
	})

	commands := []struct {
		name string
		run  func() CoordinationCommandResult
	}{
		{"rename-session", func() CoordinationCommandResult {
			return app.RenameLogicalSession(LogicalSessionRenamePayload{SessionID: "session-1", FallbackName: "  TABLET LEFT  "})
		}},
		{"assign-character", func() CoordinationCommandResult {
			return app.AssignCharacter(AssignmentPayload{SessionID: "session-1", CharacterID: "character-1"})
		}},
		{"release-character", func() CoordinationCommandResult { return app.ReleaseCharacter("session-1") }},
		{"move-character", func() CoordinationCommandResult {
			return app.MoveCharacter(MoveCharacterPayload{CharacterID: "character-1", ToSessionID: "session-2"})
		}},
	}
	for _, command := range commands {
		service.nextRevision++
		result := command.run()
		require.Falsef(t, !result.OK || result.Error != "" || result.State == nil || result.State.Revision != uint64(20+service.nextRevision),
			"%s result = %#v", command.name, result)

		result.State.Roster[0].Name = "mutated result"
		{
			got := app.GetRuntimeStatus().CoordinationState.Roster[0].Name
			require.Falsef(t, got == "mutated result",
				"%s returned an aliased coordination state", command.name)
		}

	}

	wantCalls := []string{
		"rename-session:session-1:TABLET LEFT",
		"assign-character:session-1:character-1",
		"release-character:session-1",
		"move-character:character-1:session-2",
	}
	require.Falsef(t, !cmp.Equal(service.calls, wantCalls),
		"coordination correction calls = %v, want %v", service.calls, wantCalls)
	{

		got := recorder.Calls()
		require.Falsef(t, len(got) != len(commands),
			"coordination event/save calls = %v, want only %d coordination events", got, len(commands))
	}

	for _, call := range recorder.Calls() {
		require.Falsef(t, call != "event:coordination-state",
			"coordination correction touched durable session path: %v", recorder.Calls())

	}

	eventState, ok := events.Records()[0].Payload.(*domain.MasterCoordinationState)
	require.Falsef(t, !ok || eventState == nil,
		"first correction event payload = %#v", events.Records()[0].Payload)

	eventState.Roster[0].Name = "mutated event"
	{
		got := app.GetRuntimeStatus().CoordinationState.Roster[0].Name
		require.False(t, got == "mutated event",
			"coordination event payload aliases replayable runtime status")
	}

	before := app.GetRuntimeStatus().CoordinationState
	service.failCommand = "move-character"
	service.commandErr = errors.New("destination session already has a character")
	rejected := app.MoveCharacter(MoveCharacterPayload{CharacterID: "character-1", ToSessionID: "session-2"})
	require.Falsef(t, rejected.OK || !strings.Contains(rejected.Error, "already") || !cmp.Equal(rejected.State, before),
		"conflicting MoveCharacter() = %#v, want unchanged authoritative snapshot", rejected)
	require.False(t, !cmp.Equal(app.GetRuntimeStatus().CoordinationState, before),
		"conflicting correction changed replayable coordination state")

	invalidCalls := len(service.calls)
	invalid := []CoordinationCommandResult{
		app.RenameLogicalSession(LogicalSessionRenamePayload{SessionID: "session-1", FallbackName: "  "}),
		app.AssignCharacter(AssignmentPayload{SessionID: "", CharacterID: "character-1"}),
		app.ReleaseCharacter("   "),
		app.MoveCharacter(MoveCharacterPayload{CharacterID: "character-1", ToSessionID: ""}),
	}
	for index, result := range invalid {
		require.Falsef(t, result.OK || result.Error == "",
			"invalid correction %d = %#v, want validation refusal", index, result)

	}
	require.Falsef(t, len(service.calls) != invalidCalls,
		"invalid payloads reached coordinator: %v", service.calls[invalidCalls:])

}

func TestCoordinationBridgeRoutesCompleteUpdateAndDeletePayloads(t *testing.T) {
	recorder := &callRecorder{}
	service := &recordingCorrectionCoordinationService{
		state: &domain.MasterCoordinationState{
			Revision: 20,
			Roster: []domain.MasterRosterEntry{
				{ID: "character-1", Name: "Mara", Intelligence: 8, HackerPerkAvailable: true},
				{ID: "character-2", Name: "Boone", Intelligence: 3},
			},
		},
	}
	app := NewAppWithDependencies(t.Context(), AppDependencies{
		Coordination: service,
		Events:       &recordingEventSink{recorder: recorder},
	})

	hackerUnavailable := false
	service.nextRevision = 1
	updated := app.UpdateCharacter(CharacterUpdatePayload{
		CharacterID: "character-1", Name: "  Mara Voss  ", Intelligence: 10,
		HackerPerkAvailable: &hackerUnavailable, ExpectedRevision: 20,
	})
	require.True(t, updated.OK)
	require.Empty(t, updated.Error)
	require.NotNil(t, updated.State)
	require.Equal(t, uint64(21), updated.State.Revision)
	require.Equal(t, []domain.CharacterUpdatePayload{{
		CharacterID: "character-1", Name: "Mara Voss", Intelligence: 10,
		HackerPerkAvailable: false, ExpectedRevision: 20,
	}}, service.updatePayloads)

	service.nextRevision = 2
	deleted := app.DeleteCharacter(CharacterDeletePayload{
		CharacterID: "character-2", ExpectedRevision: 21,
	})
	require.True(t, deleted.OK)
	require.Empty(t, deleted.Error)
	require.NotNil(t, deleted.State)
	require.Equal(t, uint64(22), deleted.State.Revision)
	require.Equal(t, []domain.CharacterDeletePayload{{
		CharacterID: "character-2", ExpectedRevision: 21,
	}}, service.deletePayloads)
	require.Equal(t, []string{
		"update-character:character-1:Mara Voss:10:false:20",
		"delete-character:character-2:21",
	}, service.calls)
	require.Equal(t, []string{"event:coordination-state", "event:coordination-state"}, recorder.Calls())
}

func TestCoordinationBridgeRejectsInvalidCompleteRosterMutationsBeforeCoordinator(t *testing.T) {
	service := &recordingCorrectionCoordinationService{
		state: &domain.MasterCoordinationState{
			Revision: 20,
			Roster:   []domain.MasterRosterEntry{{ID: "character-1", Name: "Mara", Intelligence: 8, HackerPerkAvailable: true}},
		},
	}
	app := NewAppWithDependencies(t.Context(), AppDependencies{Coordination: service})
	hackerAvailable := true

	invalid := []CoordinationCommandResult{
		app.UpdateCharacter(CharacterUpdatePayload{Name: "Mara", Intelligence: 8, HackerPerkAvailable: &hackerAvailable, ExpectedRevision: 20}),
		app.UpdateCharacter(CharacterUpdatePayload{CharacterID: "character-1", Name: "   ", Intelligence: 8, HackerPerkAvailable: &hackerAvailable, ExpectedRevision: 20}),
		app.UpdateCharacter(CharacterUpdatePayload{CharacterID: "character-1", Name: strings.Repeat("x", 81), Intelligence: 8, HackerPerkAvailable: &hackerAvailable, ExpectedRevision: 20}),
		app.UpdateCharacter(CharacterUpdatePayload{CharacterID: "character-1", Name: strings.Repeat("é", 81), Intelligence: 8, HackerPerkAvailable: &hackerAvailable, ExpectedRevision: 20}),
		app.UpdateCharacter(CharacterUpdatePayload{CharacterID: "character-1", Name: "Mara", Intelligence: 0, HackerPerkAvailable: &hackerAvailable, ExpectedRevision: 20}),
		app.UpdateCharacter(CharacterUpdatePayload{CharacterID: "character-1", Name: "Mara", Intelligence: 11, HackerPerkAvailable: &hackerAvailable, ExpectedRevision: 20}),
		app.UpdateCharacter(CharacterUpdatePayload{CharacterID: "character-1", Name: "Mara", Intelligence: 8, ExpectedRevision: 20}),
		app.DeleteCharacter(CharacterDeletePayload{ExpectedRevision: 20}),
	}
	for index, result := range invalid {
		require.Falsef(t, result.OK || result.Error == "", "invalid roster mutation %d = %#v", index, result)
		require.NotNil(t, result.State, "validation failure must return authoritative state")
		require.Equal(t, uint64(20), result.State.Revision)
	}
	require.Empty(t, service.updatePayloads)
	require.Empty(t, service.deletePayloads)
	require.Empty(t, service.calls)
}

func TestCoordinationBridgeRosterMutationFailureReturnsAuthoritativeState(t *testing.T) {
	recorder := &callRecorder{}
	canonical := &domain.MasterCoordinationState{
		Revision: 32,
		Roster:   []domain.MasterRosterEntry{{ID: "character-1", Name: "Mara", Intelligence: 8, HackerPerkAvailable: true}},
	}
	service := &recordingCorrectionCoordinationService{
		state:       canonical,
		failCommand: "update-character",
		commandErr:  errors.New("player config changed on disk"),
	}
	app := NewAppWithDependencies(t.Context(), AppDependencies{
		Coordination: service,
		Events:       &recordingEventSink{recorder: recorder},
	})
	hackerUnavailable := false

	result := app.UpdateCharacter(CharacterUpdatePayload{
		CharacterID: "character-1", Name: "Mara Voss", Intelligence: 10,
		HackerPerkAvailable: &hackerUnavailable, ExpectedRevision: 32,
	})
	require.False(t, result.OK)
	require.ErrorContains(t, errors.New(result.Error), "changed on disk")
	require.Equal(t, canonical, result.State)
	require.Equal(t, canonical, app.GetRuntimeStatus().CoordinationState)
	require.Empty(t, recorder.Calls(), "failed mutation must not publish")
}

func TestCoordinationBridgeValidatesAndPublishesActiveControllerReassignment(t *testing.T) {
	order := &callRecorder{}
	firstID := domain.LogicalSessionID("session-1")
	secondID := domain.LogicalSessionID("session-2")
	service := &recordingCorrectionCoordinationService{
		state: &domain.MasterCoordinationState{
			Revision: 30,
			Sessions: []domain.MasterSessionEntry{
				{ID: firstID, FallbackName: "DEVICE 1", Connected: true, Character: &domain.PlayerCharacter{ID: "character-1", Name: "Mara"}, Role: domain.PlayerRoleActive},
				{ID: secondID, FallbackName: "DEVICE 2", Connected: true, Character: &domain.PlayerCharacter{ID: "character-2", Name: "Boone"}, Role: domain.PlayerRoleObserver},
			},
			Broadcast: &domain.MasterBroadcastState{ID: "broadcast-1", ControllerSessionID: &firstID},
		},
		order: order,
	}
	events := &recordingEventSink{recorder: order}
	app := NewAppWithDependencies(t.Context(), AppDependencies{Coordination: service, Events: events})

	result := app.SetActiveController(string(secondID))
	require.Falsef(t, !result.OK || result.Error != "" || result.State == nil || result.State.Revision != 31,
		"SetActiveController(second) = %#v", result)
	require.Falsef(t, result.State.Broadcast == nil || result.State.Broadcast.ControllerSessionID == nil || *result.State.Broadcast.ControllerSessionID != secondID,
		"reassigned broadcast = %#v, want controller %q", result.State.Broadcast, secondID)
	{

		got := masterSessionEntryForAppTest(t, result.State, firstID).Role
		require.Falsef(t, got != domain.PlayerRoleObserver,
			"former controller role = %q, want observer", got)
	}
	{

		got := masterSessionEntryForAppTest(t, result.State, secondID).Role
		require.Falsef(t, got != domain.PlayerRoleActive,
			"new controller role = %q, want active", got)
	}
	{

		got, want := order.Calls(), []string{"coordinator:set-controller:session-2", "event:coordination-state"}
		require.Falsef(t, !cmp.Equal(got, want),
			"reassignment order = %v, want %v", got, want)
	}

	result.State.Sessions[0].FallbackName = "mutated result"
	eventState, ok := events.Records()[0].Payload.(*domain.MasterCoordinationState)
	require.Falsef(t, !ok || eventState == nil,
		"controller event = %#v", events.Records())

	eventState.Sessions[1].FallbackName = "mutated event"
	status := app.GetRuntimeStatus().CoordinationState
	require.Falsef(t, status.Sessions[0].FallbackName == "mutated result" || status.Sessions[1].FallbackName == "mutated event",
		"controller result/event alias replay status: %#v", status)

	before := app.GetRuntimeStatus().CoordinationState
	service.failCommand = "set-active-controller"
	service.commandErr = errors.New("controller must be connected and assigned")
	rejected := app.SetActiveController(string(firstID))
	require.Falsef(t, rejected.OK || !strings.Contains(rejected.Error, "connected") || !cmp.Equal(rejected.State, before),
		"ineligible SetActiveController() = %#v", rejected)
	require.False(t, len(events.Records()) != 1 || !cmp.Equal(app.GetRuntimeStatus().CoordinationState, before),
		"ineligible reassignment published or changed the authoritative snapshot")

	callsBeforeBlank := len(service.calls)
	blank := app.SetActiveController("   ")
	require.Falsef(t, blank.OK || blank.Error == "" || len(service.calls) != callsBeforeBlank,
		"blank SetActiveController() = %#v calls=%v", blank, service.calls)

}

func TestCoordinationStatusReplaysDisconnectedControllerWithoutChangingClaimOrRole(t *testing.T) {
	controllerID := domain.LogicalSessionID("session-controller")
	characterID := domain.CharacterID("character-mara")
	state := &domain.MasterCoordinationState{
		Revision: 41,
		Roster:   []domain.MasterRosterEntry{{ID: characterID, Name: "Mara", ClaimedBySessionID: &controllerID}},
		Sessions: []domain.MasterSessionEntry{{
			ID: controllerID, FallbackName: "TABLET LEFT", Connected: false,
			Character: &domain.PlayerCharacter{ID: characterID, Name: "Mara"}, Role: domain.PlayerRoleActive,
		}},
		Broadcast: &domain.MasterBroadcastState{ID: "broadcast-1", ControllerSessionID: &controllerID},
	}
	events := &recordingEventSink{recorder: &callRecorder{}}
	service := &recordingCoordinationService{state: state}
	app := NewAppWithDependencies(t.Context(), AppDependencies{Coordination: service, Events: events})

	initial := app.GetRuntimeStatus().CoordinationState
	assertDisconnectedControllerSnapshot(t, initial, controllerID, characterID)
	app.publishCoordinationState(state)
	replay := app.GetRuntimeStatus().CoordinationState
	assertDisconnectedControllerSnapshot(t, replay, controllerID, characterID)
	records := events.Records()
	require.Falsef(t, len(records) != 1,
		"presence events = %#v, want one coordination snapshot", records)

	published, ok := records[0].Payload.(*domain.MasterCoordinationState)
	require.Falsef(t, !ok,
		"presence payload = %#v", records[0].Payload)

	assertDisconnectedControllerSnapshot(t, published, controllerID, characterID)
	published.Sessions[0].Connected = true
	published.Roster[0].Name = "mutated"
	assertDisconnectedControllerSnapshot(t, app.GetRuntimeStatus().CoordinationState, controllerID, characterID)
}

func TestCoordinationPublicationObservesAcceptedDetachedStateAfterFrontendEvent(t *testing.T) {
	t.Parallel()
	recorder := &callRecorder{}
	observer := &mutatingCoordinationObserver{recorder: recorder}
	events := &recordingEventSink{recorder: recorder}
	app := NewAppWithDependencies(t.Context(), AppDependencies{
		Events: events, CoordinationObserver: observer,
	})
	state := commandApprovalState(5, "request-current", domain.CommandApprovalModeOrdinary)

	app.publishCoordinationState(state)
	app.publishCoordinationState(commandApprovalState(4, "request-regressing", domain.CommandApprovalModeOrdinary))

	require.Equal(t, []string{"event:coordination-state", "observer:coordination-state"}, recorder.Calls())
	require.Len(t, observer.states, 1)
	require.Equal(t, uint64(999), observer.states[0].Revision, "the observer owns its detached mutable copy")
	require.Equal(t, uint64(5), app.GetRuntimeStatus().CoordinationState.Revision)
	records := events.Records()
	require.Len(t, records, 1)
	published, ok := records[0].Payload.(*domain.MasterCoordinationState)
	require.True(t, ok)
	require.Equal(t, uint64(5), published.Revision)
}

type mutatingCoordinationObserver struct {
	recorder *callRecorder
	states   []*domain.MasterCoordinationState
}

func (observer *mutatingCoordinationObserver) observeCoordinationState(state *domain.MasterCoordinationState) {
	observer.recorder.Add("observer:coordination-state")
	state.Revision = 999
	if state.PendingCommandExecution != nil {
		state.PendingCommandExecution.CommandName = "mutated observer"
	}
	observer.states = append(observer.states, state)
}

func TestAgentStateObserverFollowsEachAcceptedPublicationInOrder(t *testing.T) {
	t.Parallel()
	recorder := &callRecorder{}
	observer := &recordingAgentStateObserver{recorder: recorder}
	app := NewAppWithDependencies(t.Context(), AppDependencies{
		Events:               &recordingEventSink{recorder: recorder},
		CoordinationObserver: &mutatingCoordinationObserver{recorder: recorder},
		AgentStateObserver:   observer,
	})
	observer.app = app

	publishAgentStateScript(app)

	want := []string{
		"event:session-state", "agent:session=3,coordination=none",
		"event:coordination-state", "observer:coordination-state", "agent:session=3,coordination=5",
		"event:coordination-state", "agent:session=3,coordination=6",
		"event:session-state", "agent:session=4,coordination=6",
	}
	require.Equal(t, want, recorder.Calls(),
		"the observer must follow each accepted publication, after its frontend event, outside App locks, and never a rejected one")
}

func TestAgentStateObserverAbsenceLeavesPublicationUnchanged(t *testing.T) {
	t.Parallel()
	observed := &callRecorder{}
	observer := &recordingAgentStateObserver{recorder: observed}
	withObserver := NewAppWithDependencies(t.Context(), AppDependencies{
		Events: &recordingEventSink{recorder: observed}, AgentStateObserver: observer,
	})
	observer.app = withObserver
	unobserved := &callRecorder{}
	withoutObserver := NewAppWithDependencies(t.Context(), AppDependencies{
		Events: &recordingEventSink{recorder: unobserved},
	})

	publishAgentStateScript(withObserver)
	publishAgentStateScript(withoutObserver)

	events := slices.DeleteFunc(observed.Calls(), func(call string) bool { return strings.HasPrefix(call, "agent:") })
	require.Equal(t, events, unobserved.Calls(), "an absent observer must not change what is published")
	require.Equal(t, withObserver.GetRuntimeStatus(), withoutObserver.GetRuntimeStatus())
}

// TestAgentStateObserverFollowsHackStageChanges covers FR-037: a player's
// hacking move publishes no coordination state, so the hack projection tells
// the agent when the puzzle's stage changes, and only then. A guess that only
// spends an attempt, and every other repeat of the stage, is not delivered.
func TestAgentStateObserverFollowsHackStageChanges(t *testing.T) {
	t.Parallel()
	recorder := &callRecorder{}
	observer := &recordingAgentStateObserver{recorder: recorder}
	app := NewAppWithDependencies(t.Context(), AppDependencies{AgentStateObserver: observer})
	observer.app = app
	running := func(attemptsLeft int) *domain.PublicHackState {
		return &domain.PublicHackState{Level: 1, AttemptsMax: 4, AttemptsLeft: attemptsLeft}
	}

	steps := []struct {
		name   string
		state  *domain.PublicHackState
		notify bool
	}{
		{name: "a puzzle starts", state: running(4), notify: true},
		{name: "a guess spends an attempt", state: running(3)},
		{name: "a menu move repeats the puzzle", state: running(3)},
		{name: "the players lock it out", state: &domain.PublicHackState{Level: 1, AttemptsMax: 4, Failed: true}, notify: true},
		{name: "the lock-out repeats", state: &domain.PublicHackState{Level: 1, AttemptsMax: 4, Failed: true}},
		{name: "a new puzzle", state: running(4), notify: true},
		{name: "the players solve it", state: &domain.PublicHackState{Level: 1, AttemptsMax: 4, AttemptsLeft: 2, Solved: true}, notify: true},
		{name: "the terminal has no puzzle", notify: true},
	}
	for _, step := range steps {
		before := len(recorder.Calls())
		app.updateHackState(step.state)
		notified := len(recorder.Calls()) > before
		require.Equal(t, step.notify, notified, step.name)
	}
}

// publishAgentStateScript publishes accepted and rejected session and
// coordination states in a fixed order.
func publishAgentStateScript(app *App) {
	session := domain.Session{Version: 1, Name: "Agent state", Terminals: []domain.Terminal{}}
	app.publishSessionState(SessionStateEvent{Revision: 3, Session: &session})
	app.publishCoordinationState(&domain.MasterCoordinationState{Revision: 5})
	app.publishCoordinationState(&domain.MasterCoordinationState{Revision: 4})
	app.publishSessionState(SessionStateEvent{Revision: 3, Session: &session})
	app.publishCoordinationStateIfNewer(&domain.MasterCoordinationState{Revision: 6})
	app.publishCoordinationStateIfNewer(&domain.MasterCoordinationState{Revision: 6})
	app.publishSessionState(SessionStateEvent{Revision: 4, Session: &session})
}

// recordingAgentStateObserver records, for each observation, the session and
// coordination revisions the App had accepted. It records
// "agent:under-app-lock" instead when the App still holds its state lock.
type recordingAgentStateObserver struct {
	recorder *callRecorder
	app      *App
}

func (observer *recordingAgentStateObserver) observeAgentState() {
	if !observer.app.mu.TryLock() {
		observer.recorder.Add("agent:under-app-lock")
		return
	}
	session := observer.app.publishedSessionRevision
	coordination := "none"
	if observer.app.coordinationState != nil {
		coordination = fmt.Sprint(observer.app.coordinationState.Revision)
	}
	observer.app.mu.Unlock()
	observer.recorder.Add(fmt.Sprintf("agent:session=%d,coordination=%s", session, coordination))
}

func assertDisconnectedControllerSnapshot(t *testing.T, state *domain.MasterCoordinationState, sessionID domain.LogicalSessionID, characterID domain.CharacterID) {
	t.Helper()
	require.Falsef(t, state == nil || state.Broadcast == nil || state.Broadcast.ControllerSessionID == nil || *state.Broadcast.ControllerSessionID != sessionID,
		"disconnected controller broadcast = %#v", state)

	session := masterSessionEntryForAppTest(t, state, sessionID)
	require.Falsef(t, session.Connected || session.Role != domain.PlayerRoleActive || session.Character == nil || session.Character.ID != characterID,
		"disconnected controller session = %#v", session)
	require.Falsef(t, len(state.Roster) != 1 || state.Roster[0].ClaimedBySessionID == nil || *state.Roster[0].ClaimedBySessionID != sessionID,
		"disconnected controller claim = %#v", state.Roster)

}

func masterSessionEntryForAppTest(t *testing.T, state *domain.MasterCoordinationState, sessionID domain.LogicalSessionID) domain.MasterSessionEntry {
	t.Helper()
	for _, session := range state.Sessions {
		if session.ID == sessionID {
			return session
		}
	}
	assert.Fail(t, "assertion failed", "coordination state has no session %q", sessionID)
	return domain.MasterSessionEntry{}
}

func TestCoordinationBridgeOrdersTerminalActivationClearAndUpdateWithoutLegacyMutation(t *testing.T) {
	recorder := &callRecorder{}
	initial := &domain.MasterCoordinationState{Revision: 40, Broadcast: &domain.MasterBroadcastState{ID: "broadcast-terminal-bridge"}}
	coordination := &recordingTerminalCoordinationService{
		state: initial,
		order: recorder,
	}
	legacy := &recordingLiveService{
		setState: &domain.PublicLiveState{TerminalID: "legacy-terminal"}, updateState: &domain.PublicLiveState{TerminalID: "legacy-terminal"},
	}
	app := NewAppWithDependencies(t.Context(), AppDependencies{
		Coordination: coordination, Live: legacy,
		Player: &recordingPlayerServer{recorder: recorder}, Events: &recordingEventSink{recorder: recorder},
	})
	app.hackState = &domain.PublicHackState{Level: 1, AttemptsMax: 4, AttemptsLeft: 2}
	tree := domain.ContentNode{
		ID: "root", Type: domain.NodeFolder, Name: "ROOT",
		Children: []domain.ContentNode{{ID: "docs", Type: domain.NodeFolder, Name: "DOCS"}},
	}

	activated := app.RequestTerminalActivation(LiveTerminalPayload{
		TerminalID: "  terminal-1  ", TerminalName: "  Overseer  ", Tree: tree, HackLevel: 2, IntroText: "WELCOME",
	})
	require.Falsef(t, !activated.OK || activated.Error != "" || activated.Status != "activated" || activated.SwitchID != "" || activated.State == nil || activated.State.Revision != 41,
		"RequestTerminalActivation() = %#v", activated)
	require.Falsef(t, activated.State.Broadcast == nil || activated.State.Broadcast.ActiveTerminalID == nil || *activated.State.Broadcast.ActiveTerminalID != "terminal-1",
		"activation authoritative state = %#v", activated.State)
	require.Falsef(t, len(coordination.targets) != 1 || coordination.targets[0].TerminalID != "terminal-1" || coordination.targets[0].TerminalName != "Overseer",
		"activation payload was not trimmed before coordinator: %#v", coordination.targets)

	cleared := app.RequestTerminalClear()
	require.Falsef(t, !cleared.OK || cleared.Error != "" || cleared.Status != "cleared" || cleared.SwitchID != "" || cleared.State == nil || cleared.State.Revision != 42,
		"RequestTerminalClear() = %#v", cleared)
	require.Falsef(t, cleared.State.Broadcast == nil || cleared.State.Broadcast.ActiveTerminalID != nil,
		"clear authoritative state = %#v", cleared.State)

	wantOrder := []string{
		"coordinator:request-terminal-activation:terminal-1", "event:coordination-state",
		"coordinator:request-terminal-clear", "event:coordination-state",
	}
	{
		got := recorder.Calls()
		require.Falsef(t, !cmp.Equal(got, wantOrder),
			"terminal coordination order = %v, want %v", got, wantOrder)
	}
	require.Falsef(t, legacy.setCalls != 0 || legacy.updateCalls != 0 || legacy.clearCalls != 0,
		"coordinated commands mutated legacy live state: set/update/clear=%d/%d/%d", legacy.setCalls, legacy.updateCalls, legacy.clearCalls)

	status := app.GetRuntimeStatus()
	require.Falsef(t, status.CoordinationState == nil || status.CoordinationState.Revision != 42 || status.HackState == nil || status.HackState.AttemptsLeft != 2,
		"terminal runtime status = %#v, want revision 42 and unchanged hack mirror", status)

	cleared.State.Revision = 999
	require.False(t, app.GetRuntimeStatus().CoordinationState.Revision != 42,
		"terminal command result aliases replayable coordination state")

}

func TestCoordinationBridgeRejectsInvalidOrFailedTerminalRequestsWithoutOptimisticState(t *testing.T) {
	recorder := &callRecorder{}
	initial := &domain.MasterCoordinationState{Revision: 50, Broadcast: &domain.MasterBroadcastState{ID: "broadcast-terminal-refusal"}}
	coordination := &recordingTerminalCoordinationService{
		state: initial, order: recorder,
	}
	legacy := &recordingLiveService{}
	app := NewAppWithDependencies(t.Context(), AppDependencies{
		Coordination: coordination, Live: legacy,
		Player: &recordingPlayerServer{recorder: recorder}, Events: &recordingEventSink{recorder: recorder},
	})

	invalidTree := domain.ContentNode{ID: "root", Type: domain.NodeCommand, Name: "not a folder"}
	invalid := []TerminalSwitchCommandResult{
		app.RequestTerminalActivation(LiveTerminalPayload{TerminalID: " ", TerminalName: "Overseer", Tree: invalidTree}),
		app.RequestTerminalActivation(LiveTerminalPayload{TerminalID: "terminal-1", TerminalName: " ", Tree: invalidTree}),
		app.RequestTerminalActivation(LiveTerminalPayload{TerminalID: "terminal-1", TerminalName: "Overseer", Tree: invalidTree}),
	}
	for index, result := range invalid {
		require.Falsef(t, result.OK || result.Error == "" || result.State == nil || result.State.Revision != 50,
			"invalid terminal activation %d = %#v", index, result)

	}
	require.Falsef(t, len(coordination.targets) != 0 || len(recorder.Calls()) != 0,
		"invalid payload reached coordinator/publication: targets=%#v calls=%v", coordination.targets, recorder.Calls())

	coordination.commandErr = errors.New("active terminal has an unfinished puzzle")
	validTree := domain.ContentNode{ID: "root", Type: domain.NodeFolder, Name: "ROOT", Children: []domain.ContentNode{}}
	rejected := app.RequestTerminalActivation(LiveTerminalPayload{
		TerminalID: "terminal-2", TerminalName: "Overseer 2", Tree: validTree, HackLevel: 1,
	})
	require.Falsef(t, rejected.OK || !strings.Contains(rejected.Error, "unfinished") || rejected.Status != "" || rejected.State == nil || rejected.State.Revision != 50,
		"failed terminal activation = %#v", rejected)
	{

		status := app.GetRuntimeStatus().CoordinationState
		require.Falsef(t, !cmp.Equal(status, initial),
			"failed activation changed replay state: %#v", status)
	}
	{

		got := recorder.Calls()
		require.Falsef(t, !cmp.Equal(got, []string{"coordinator:request-terminal-activation:terminal-2"}),
			"failed activation publications = %v", got)
	}
	require.Falsef(t, legacy.setCalls != 0 || legacy.updateCalls != 0 || legacy.clearCalls != 0,
		"failed request touched legacy live: set/update/clear=%d/%d/%d", legacy.setCalls, legacy.updateCalls, legacy.clearCalls)

}

func TestResetFailedHackValidatesPrivatePayloadAndReturnsAuthoritativeState(t *testing.T) {
	recorder := &callRecorder{}
	initial := &domain.MasterCoordinationState{
		Revision:  70,
		Broadcast: &domain.MasterBroadcastState{ID: "broadcast-reset", ActiveTerminalID: new("terminal-1")},
	}
	coordination := &recordingTerminalCoordinationService{
		state: initial, order: recorder,
	}
	legacy := &recordingLiveService{}
	app := NewAppWithDependencies(t.Context(), AppDependencies{
		Coordination: coordination, Live: legacy, Events: &recordingEventSink{recorder: recorder},
	})
	tree := domain.ContentNode{ID: "root", Type: domain.NodeFolder, Name: "ROOT", Children: []domain.ContentNode{}}

	invalid := app.ResetFailedHack(LiveTerminalPayload{TerminalID: " ", TerminalName: "Overseer", Tree: tree, HackLevel: 2})
	require.Falsef(t, invalid.OK || invalid.Error == "" || invalid.State == nil || invalid.State.Revision != 70 || len(coordination.resetTargets) != 0,
		"invalid ResetFailedHack() = %#v targets=%#v", invalid, coordination.resetTargets)

	result := app.ResetFailedHack(LiveTerminalPayload{
		TerminalID: "  terminal-1 ", TerminalName: " Overseer Latest ", Tree: tree, HackLevel: 2, IntroText: "LATEST",
	})
	require.Falsef(t, !result.OK || result.Error != "" || result.State == nil || result.State.Revision != 71,
		"ResetFailedHack() = %#v", result)
	require.Falsef(t, len(coordination.resetTargets) != 1 || coordination.resetTargets[0].TerminalID != "terminal-1" || coordination.resetTargets[0].TerminalName != "Overseer Latest" || coordination.resetTargets[0].HackLevel != 2,
		"validated reset payloads = %#v", coordination.resetTargets)
	{

		got := recorder.Calls()
		require.Falsef(t, !cmp.Equal(got, []string{"coordinator:reset-failed-hack:terminal-1", "event:coordination-state"}),
			"reset order = %v", got)
	}
	require.Falsef(t, legacy.setCalls != 0 || legacy.updateCalls != 0 || legacy.clearCalls != 0 || legacy.forceCalls != 0,
		"reset bypassed coordinator through legacy live service: %#v", legacy)

	coordination.commandErr = errors.New("active hacking puzzle is not failed")
	rejected := app.ResetFailedHack(LiveTerminalPayload{
		TerminalID: "terminal-1", TerminalName: "Overseer Latest", Tree: tree, HackLevel: 2, IntroText: "LATEST",
	})
	require.Falsef(t, rejected.OK || !strings.Contains(rejected.Error, "not failed") || rejected.State == nil || rejected.State.Revision != 71 || app.GetRuntimeStatus().CoordinationState.Revision != 71,
		"ineligible ResetFailedHack() = %#v", rejected)

}

func TestCommandStateResetRejectsBlankStableIDsBeforeMutation(t *testing.T) {
	recorder := &callRecorder{}
	sessions := &recordingCommandStateSession{recorder: recorder}
	app := NewAppWithDependencies(t.Context(), AppDependencies{
		Sessions: sessions,
		Events:   &recordingEventSink{recorder: recorder},
		Player:   &recordingPlayerServer{recorder: recorder},
	})

	for _, payload := range []ResetCommandStatePayload{
		{TerminalID: " ", CommandID: "command-stable-1"},
		{TerminalID: "terminal-stable-1", CommandID: "\t"},
	} {
		result := app.ResetCommandState(payload)
		require.False(t, result.OK)
		require.NotEmpty(t, result.Error)
		require.Zero(t, result.Revision)
		require.Nil(t, result.Session)
	}

	require.Empty(t, sessions.resetOneCalls)
	require.Empty(t, recorder.Calls())
}

func TestResetCommandStatePublishesCanonicalSessionAfterDurabilityAndRefreshesActiveTerminalOnce(t *testing.T) {
	recorder := &callRecorder{}
	session := commandStateResetSessionFixture()
	delete(session.Terminals[0].CommandStates, "command-stable-1")
	sessions := &recordingCommandStateSession{
		recorder: recorder,
		resetOneResult: sessionservice.CommandStateResult{
			OK: true, Changed: true, Revision: 41, Session: &session,
		},
	}
	activeTerminalID := "terminal-stable-1"
	coordination := &recordingTerminalCoordinationService{
		state: &domain.MasterCoordinationState{
			Revision: 9,
			Broadcast: &domain.MasterBroadcastState{
				ID: "broadcast-1", ActiveTerminalID: &activeTerminalID,
			},
		},
		order: recorder,
	}
	events := &recordingEventSink{recorder: recorder}
	app := NewAppWithDependencies(t.Context(), AppDependencies{
		Sessions: sessions, Coordination: coordination, Events: events,
		Player: &recordingPlayerServer{recorder: recorder},
	})

	result := app.ResetCommandState(ResetCommandStatePayload{
		TerminalID: " terminal-stable-1 ", CommandID: " command-stable-1 ",
	})
	require.True(t, result.OK)
	require.Empty(t, result.Error)
	require.Equal(t, uint64(41), result.Revision)
	require.Equal(t, &session, result.Session)
	require.Equal(t, [][2]string{{"terminal-stable-1", "command-stable-1"}}, sessions.resetOneCalls)
	require.Equal(t, 1, coordination.updateCalls)
	require.Equal(t, session.Terminals[0].Root, coordination.updateTree)
	calls := recorder.Calls()
	require.NotEmpty(t, calls)
	require.Equal(t, "session:reset-command-state:terminal-stable-1:command-stable-1", calls[0])
	require.Equal(t, "coordinator:refresh-active-terminal:terminal-stable-1", calls[1])
	require.ElementsMatch(t, []string{"event:coordination-state", "event:session-state"}, calls[2:])

	records := events.Records()
	require.Len(t, records, 2)
	require.Equal(t, coordinationStateEvent, records[0].Name)
	require.Equal(t, sessionStateEvent, records[1].Name)
	event, ok := records[1].Payload.(SessionStateEvent)
	require.True(t, ok, "session-state payload = %#v", records[1].Payload)
	require.Equal(t, uint64(41), event.Revision)
	require.Equal(t, &session, event.Session)
}

func TestResetCommandStateNoOpReturnsCanonicalRevisionWithoutPublication(t *testing.T) {
	recorder := &callRecorder{}
	session := commandStateResetSessionFixture()
	delete(session.Terminals[0].CommandStates, "command-stable-1")
	sessions := &recordingCommandStateSession{
		recorder: recorder,
		resetOneResult: sessionservice.CommandStateResult{
			OK: true, Changed: false, Revision: 19, Session: &session,
		},
	}
	activeTerminalID := "terminal-stable-1"
	app := NewAppWithDependencies(t.Context(), AppDependencies{
		Sessions: sessions,
		Coordination: &recordingCoordinationService{state: &domain.MasterCoordinationState{
			Broadcast: &domain.MasterBroadcastState{ID: "broadcast-1", ActiveTerminalID: &activeTerminalID},
		}},
		Events: &recordingEventSink{recorder: recorder}, Player: &recordingPlayerServer{recorder: recorder},
	})

	result := app.ResetCommandState(ResetCommandStatePayload{TerminalID: "terminal-stable-1", CommandID: "command-stable-1"})
	require.True(t, result.OK)
	require.Equal(t, uint64(19), result.Revision)
	require.Equal(t, &session, result.Session)
	require.Equal(t, []string{"session:reset-command-state:terminal-stable-1:command-stable-1"}, recorder.Calls())
}

func TestCommandStateResetFailureDoesNotPublishSessionOrPlayerState(t *testing.T) {
	recorder := &callRecorder{}
	sessions := &recordingCommandStateSession{
		recorder:       recorder,
		resetOneResult: sessionservice.CommandStateResult{Error: "could not persist command state"},
	}
	activeTerminalID := "terminal-stable-1"
	app := NewAppWithDependencies(t.Context(), AppDependencies{
		Sessions: sessions,
		Coordination: &recordingCoordinationService{state: &domain.MasterCoordinationState{
			Broadcast: &domain.MasterBroadcastState{ID: "broadcast-1", ActiveTerminalID: &activeTerminalID},
		}},
		Events: &recordingEventSink{recorder: recorder}, Player: &recordingPlayerServer{recorder: recorder},
	})

	result := app.ResetCommandState(ResetCommandStatePayload{TerminalID: "terminal-stable-1", CommandID: "command-stable-1"})
	require.False(t, result.OK)
	require.NotEmpty(t, result.Error)
	require.Zero(t, result.Revision)
	require.Nil(t, result.Session)
	require.Equal(t, []string{"session:reset-command-state:terminal-stable-1:command-stable-1"}, recorder.Calls())
}

func TestEntryContentCommandStateResetsRouteThroughCoordinatorBeforePublication(t *testing.T) {
	for _, test := range []struct {
		name     string
		call     func(*App) SessionStateResult
		wantCall string
	}{
		{
			name: "individual",
			call: func(app *App) SessionStateResult {
				return app.ResetCommandState(ResetCommandStatePayload{
					TerminalID: "terminal-stable-1", CommandID: "command-stable-1",
				})
			},
			wantCall: "coordinator:reset-command-state:terminal-stable-1:command-stable-1",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			recorder := &callRecorder{}
			canonical := entryContentCommandStateResetSessionFixture()
			canonical.Terminals[0].CommandStates = nil
			activeTerminalID := "terminal-stable-1"
			coordination := &recordingCommandStateResetCoordination{
				state: &domain.MasterCoordinationState{
					Revision:  18,
					Broadcast: &domain.MasterBroadcastState{ID: "broadcast-1", ActiveTerminalID: &activeTerminalID},
				},
				recorder: recorder,
				mutation: &controlservice.CommandStateMutation{
					Changed: true, Revision: 61, Session: canonical,
				},
			}
			sessions := &recordingCommandStateSession{
				recorder: recorder,
				resetOneResult: sessionservice.CommandStateResult{
					Error: "app bypassed coordinator for individual reset",
				},
				resetTerminalResult: sessionservice.CommandStateResult{
					Error: "app bypassed coordinator for terminal reset",
				},
			}
			events := &recordingEventSink{recorder: recorder}
			app := NewAppWithDependencies(t.Context(), AppDependencies{
				Sessions: sessions, Coordination: coordination, Events: events,
				Player: &recordingPlayerServer{recorder: recorder},
			})

			result := test.call(app)
			require.True(t, result.OK, "reset result = %#v", result)
			assert.Equal(t, uint64(61), result.Revision)
			require.NotNil(t, result.Session)
			assert.Empty(t, result.Session.Terminals[0].CommandStates)
			entry := result.Session.Terminals[0].Root.Children[1]
			assert.Equal(t, "POWER: OFFLINE", entry.Blocks[0].InitialText)
			assert.Empty(t, sessions.resetOneCalls)
			calls := recorder.Calls()
			require.NotEmpty(t, calls)
			assert.Equal(t, test.wantCall, calls[0])
			assert.GreaterOrEqual(t, len(events.Records()), 1)
		})
	}
}

func TestTerminalSwitchBridgeReturnsDecisionShapeAndResolvesValidatedChoices(t *testing.T) {
	recorder := &callRecorder{}
	initial := &domain.MasterCoordinationState{
		Revision:  60,
		Broadcast: &domain.MasterBroadcastState{ID: "broadcast-decision", ActiveTerminalID: new("terminal-1")},
	}
	coordination := &recordingTerminalCoordinationService{
		state: initial,
		order: recorder, decisionRequired: true, nextSwitchID: "opaque-switch-1",
	}
	app := NewAppWithDependencies(t.Context(), AppDependencies{
		Coordination: coordination, Events: &recordingEventSink{recorder: recorder},
	})
	tree := domain.ContentNode{ID: "root", Type: domain.NodeFolder, Name: "ROOT", Children: []domain.ContentNode{}}

	pending := app.RequestTerminalActivation(LiveTerminalPayload{
		TerminalID: "terminal-2", TerminalName: "Archive", Tree: tree, HackLevel: 2,
	})
	require.Falsef(t, !pending.OK || pending.Error != "" || pending.Status != "decision-required" || pending.SwitchID != "opaque-switch-1" || pending.State == nil,
		"decision-required activation = %#v", pending)
	require.Falsef(t, pending.State.PendingSwitch == nil || pending.State.PendingSwitch.SwitchID != pending.SwitchID || pending.State.Broadcast.ActiveTerminalID == nil || *pending.State.Broadcast.ActiveTerminalID != "terminal-1",
		"pending activation changed source or omitted switch metadata: %#v", pending.State)

	resolved := app.ResolveTerminalSwitch(TerminalSwitchDecisionPayload{
		SwitchID: pending.SwitchID, Decision: domain.TerminalSwitchPreserve,
	})
	require.Falsef(t, !resolved.OK || resolved.Error != "" || resolved.Status != "activated" || resolved.SwitchID != "" || resolved.State == nil || resolved.State.PendingSwitch != nil,
		"preserve resolution = %#v", resolved)
	{

		got := coordination.decisions
		require.Falsef(t, !cmp.Equal(got, []recordedTerminalDecision{{SwitchID: "opaque-switch-1", Decision: domain.TerminalSwitchPreserve}}),
			"coordinator decisions = %#v", got)
	}
	{

		got := recorder.Calls()
		require.Falsef(t, !cmp.Equal(got, []string{
			"coordinator:request-terminal-activation:terminal-2", "event:coordination-state",
			"coordinator:resolve-terminal-switch:opaque-switch-1:preserve", "event:coordination-state",
		}),
			"decision bridge ordering = %v", got)
	}

	for _, decision := range []domain.TerminalSwitchChoice{domain.TerminalSwitchDiscard, domain.TerminalSwitchCancel} {
		coordination.decisionRequired = true
		coordination.nextSwitchID = domain.SwitchID("opaque-" + string(decision))
		request := app.RequestTerminalClear()
		require.Falsef(t, request.Status != "decision-required" || request.SwitchID == "",
			"clear %s decision request = %#v", decision, request)

		result := app.ResolveTerminalSwitch(TerminalSwitchDecisionPayload{SwitchID: request.SwitchID, Decision: decision})
		wantStatus := "cleared"
		if decision == domain.TerminalSwitchCancel {
			wantStatus = "cancelled"
		}
		require.Falsef(t, !result.OK || result.Status != wantStatus || result.SwitchID != "",
			"resolve %s = %#v, want status %q", decision, result, wantStatus)

		if decision != domain.TerminalSwitchCancel {
			active := "terminal-1"
			coordination.state.Broadcast.ActiveTerminalID = &active
		}
	}
}

func TestTerminalSwitchBridgeRejectsInvalidAndStaleDecisionButKeepsTrustedForceSuccessEligible(t *testing.T) {
	initial := &domain.MasterCoordinationState{
		Revision:  70,
		Broadcast: &domain.MasterBroadcastState{ID: "broadcast-decision", ActiveTerminalID: new("terminal-1")},
		PendingSwitch: &domain.MasterPendingSwitch{
			SwitchID: "switch-current", BroadcastID: "broadcast-decision", SourceTerminalID: "terminal-1",
		},
	}
	coordination := &recordingTerminalCoordinationService{
		state:      initial,
		commandErr: errors.New("terminal switch decision is stale"),
		forceState: &domain.PublicHackState{Level: 2, AttemptsMax: 4, AttemptsLeft: 3},
	}
	app := NewAppWithDependencies(t.Context(), AppDependencies{Coordination: coordination})

	invalid := []TerminalSwitchDecisionPayload{
		{SwitchID: "", Decision: domain.TerminalSwitchPreserve},
		{SwitchID: "switch-current", Decision: ""},
		{SwitchID: "switch-current", Decision: "restart"},
	}
	for index, payload := range invalid {
		result := app.ResolveTerminalSwitch(payload)
		require.Falsef(t, result.OK || result.Error == "" || result.State == nil || result.State.Revision != 70,
			"invalid decision %d = %#v", index, result)

	}
	require.Falsef(t, len(coordination.decisions) != 0,
		"invalid decisions reached coordinator: %#v", coordination.decisions)

	stale := app.ResolveTerminalSwitch(TerminalSwitchDecisionPayload{SwitchID: "switch-old", Decision: domain.TerminalSwitchDiscard})
	require.Falsef(t, stale.OK || !strings.Contains(stale.Error, "stale") || stale.Status != "" || stale.SwitchID != "" || stale.State == nil || !cmp.Equal(stale.State, initial),
		"stale decision = %#v", stale)

	stale.State.Revision = 999
	require.False(t, app.GetRuntimeStatus().CoordinationState.Revision != 70,
		"stale switch result aliases replay state")

	forced := app.ForceHackSuccess()
	require.Falsef(t, !forced.OK || coordination.forceCalls != 1,
		"ForceHackSuccess() while decision pending = %#v, calls %d", forced, coordination.forceCalls)

}

func TestOpenURLAllowsOnlyHTTPAndHTTPS(t *testing.T) {
	browser := &testutil.FakeBrowser{}
	app := NewAppWithDependencies(t.Context(), AppDependencies{Browser: browser})

	for _, rawURL := range []string{
		"file:///tmp/session.json",
		"javascript:alert(1)",
		"mailto:overseer@example.test",
		"not a URL",
		"http://[::1",
	} {
		result := app.OpenURL(rawURL)
		assert.Falsef(t, result.OK || result.Error == "",
			"OpenURL(%q) = %#v, want structured rejection", rawURL, result)

	}

	for _, rawURL := range []string{
		"http://127.0.0.1:3690/",
		"https://players.example.test/session",
	} {
		{
			result := app.OpenURL(rawURL)
			assert.Falsef(t, !result.OK || result.Error != "",
				"OpenURL(%q) = %#v, want success", rawURL, result)
		}

	}
	{
		got, want := browser.URLs(), []string{
			"http://127.0.0.1:3690/",
			"https://players.example.test/session",
		}
		require.Falsef(t, !cmp.Equal(got, want),
			"browser URLs = %v, want %v", got, want)
	}

}

func TestBridgeCoordinatorActivationAndLifecycleCleanup(t *testing.T) {
	recorder := &callRecorder{}
	live := &recordingLiveService{}
	coordination := &recordingTerminalCoordinationService{
		state: &domain.MasterCoordinationState{
			Revision: 1, Broadcast: &domain.MasterBroadcastState{ID: "broadcast-1"},
		},
		order: recorder,
	}
	events := &recordingEventSink{recorder: recorder}
	app := NewAppWithDependencies(t.Context(), AppDependencies{
		Sessions: &recordingSessionService{recorder: recorder},
		Player: &recordingPlayerServer{
			recorder: recorder,
			info:     domain.ServerInfo{IP: "127.0.0.1", Port: 3690, URL: "http://127.0.0.1:3690"},
		},
		Desktop:      &recordingDesktop{recorder: recorder},
		Events:       events,
		Live:         live,
		Coordination: coordination,
	})
	{
		err := app.Start(t.Context())
		require.Falsef(t, err != nil,
			"Start() error = %v", err)
	}

	result := app.RequestTerminalActivation(LiveTerminalPayload{
		TerminalID:   "terminal-1",
		TerminalName: "Overseer",
		Tree: domain.ContentNode{
			ID: "root", Type: domain.NodeFolder, Name: "ROOT", Children: []domain.ContentNode{},
		},
		HackLevel: 1,
		IntroText: "ROBCO INDUSTRIES UNIFIED OPERATING SYSTEM",
	})
	require.Falsef(t, !result.OK || result.Error != "",
		"RequestTerminalActivation(valid) = %#v", result)

	records := events.Records()
	last := records[len(records)-1]
	require.Falsef(t, last.Name != coordinationStateEvent,
		"last bridge event = %#v, want coordination-state", last)

	coordinationState, ok := last.Payload.(*domain.MasterCoordinationState)
	require.Falsef(t, !ok || coordinationState == nil || coordinationState.Broadcast == nil || coordinationState.Broadcast.ActiveTerminalID == nil || *coordinationState.Broadcast.ActiveTerminalID != "terminal-1",
		"coordination-state payload = %#v", last.Payload)
	{

		err := app.Shutdown(t.Context())
		require.Falsef(t, err != nil,
			"Shutdown() error = %v", err)
	}
	require.Falsef(t, live.clearCalls != 1,
		"live Clear calls after shutdown = %d, want 1", live.clearCalls)

}

func TestResolveTerminalNavigationUsesOnlyExactPrivateDecisionAndPublishesOneNewRevision(t *testing.T) {
	controller := domain.LogicalSessionID("controller-1")
	coordination := &recordingCoordinationService{state: &domain.MasterCoordinationState{
		Revision:  8,
		Broadcast: &domain.MasterBroadcastState{ID: "broadcast-1", ControllerSessionID: &controller, ActiveTerminalID: new("terminal-a")},
		PendingTerminalNavigation: &domain.MasterPendingTerminalNavigation{
			RequestID: "navigation-1", BroadcastID: "broadcast-1", Direction: domain.TerminalNavigationForward,
			SourceTerminalID: "terminal-a", TargetTerminalID: "terminal-b",
		},
	}}
	events := &recordingEventSink{recorder: &callRecorder{}}
	app := NewAppWithDependencies(t.Context(), AppDependencies{Coordination: coordination, Events: events})

	result := app.ResolveTerminalNavigation(TerminalNavigationDecisionPayload{RequestID: " navigation-1 ", Decision: domain.TerminalNavigationApprove})
	require.True(t, result.OK)
	require.Empty(t, result.Error)
	require.Equal(t, uint64(9), result.State.Revision)
	require.Nil(t, result.State.PendingTerminalNavigation)
	require.Equal(t, []recordedTerminalNavigationDecision{{RequestID: "navigation-1", Decision: domain.TerminalNavigationApprove}}, coordination.navigationDecisions)
	require.Len(t, events.Records(), 1)
	require.Equal(t, coordinationStateEvent, events.Records()[0].Name)

	invalid := app.ResolveTerminalNavigation(TerminalNavigationDecisionPayload{RequestID: "navigation-2", Decision: "discard"})
	require.False(t, invalid.OK)
	require.Len(t, coordination.navigationDecisions, 1, "invalid private enums must not reach the coordinator")
}

func TestForceHackSuccessPublishesSolvedStateWithoutSpendingAttempt(t *testing.T) {
	recorder := &callRecorder{}
	events := &recordingEventSink{recorder: recorder}
	live := &recordingLiveService{
		forceState: &domain.PublicHackState{
			Level: 2, AttemptsMax: 4, AttemptsLeft: 2, Solved: true,
			Patterns: []domain.PublicHackPattern{{ID: "opaque-generation-pattern", Row: 0, Start: 0, End: 1, Used: false}},
		},
	}
	app := NewAppWithDependencies(t.Context(), AppDependencies{
		Live: live, Player: &recordingPlayerServer{recorder: recorder}, Events: events,
	})
	{

		result := app.ForceHackSuccess()
		require.Falsef(t, !result.OK,
			"ForceHackSuccess() = %#v", result)
	}
	require.Falsef(t, live.forceCalls != 1,
		"ForceHackSuccess calls = %d, want 1", live.forceCalls)

	records := events.Records()
	require.Falsef(t, len(records) != 1,
		"hack-state event count = %d, want 1", len(records))

	state, ok := records[0].Payload.(*domain.PublicHackState)
	require.Falsef(t, !ok || state == nil || !state.Solved || state.AttemptsLeft != 2 || len(state.Patterns) != 1,
		"forced public state = %#v", records[0].Payload)

}

func TestForceHackSuccessRejectsIneligiblePuzzleWithoutPublication(t *testing.T) {
	recorder := &callRecorder{}
	live := &recordingLiveService{}
	app := NewAppWithDependencies(t.Context(), AppDependencies{
		Live: live, Player: &recordingPlayerServer{recorder: recorder}, Events: &recordingEventSink{recorder: recorder},
	})

	result := app.ForceHackSuccess()
	require.Falsef(t, result.OK || result.Error == "",
		"ForceHackSuccess() = %#v, want structured ineligible rejection", result)
	require.Falsef(t, live.forceCalls != 1 || len(recorder.Calls()) != 0,
		"ineligible force calls=%d publications=%v, want one validation and no publication", live.forceCalls, recorder.Calls())

}

func TestForceHackSuccessPrefersOrderedCoordinatorAndPublishesHackStatus(t *testing.T) {
	recorder := &callRecorder{}
	coordination := &recordingCoordinatedHackService{
		state: &domain.MasterCoordinationState{Revision: 8},
		forceState: &domain.PublicHackState{
			Level: 2, AttemptsMax: 4, AttemptsLeft: 2, Solved: true,
			Log: []string{"Exact private completion"},
		},
	}
	legacy := &recordingLiveService{forceState: &domain.PublicHackState{Solved: true}}
	app := NewAppWithDependencies(t.Context(), AppDependencies{
		Coordination: coordination,
		Live:         legacy,
		Events:       &recordingEventSink{recorder: recorder},
	})
	{

		result := app.ForceHackSuccess()
		require.Falsef(t, !result.OK || result.Error != "",
			"ForceHackSuccess() = %#v, want ordered success", result)
	}
	require.Falsef(t, coordination.forceCalls != 1 || legacy.forceCalls != 0,
		"force calls coordinator=%d legacy=%d, want 1/0", coordination.forceCalls, legacy.forceCalls)

	status := app.GetRuntimeStatus()
	require.Falsef(t, status.HackState == nil || !status.HackState.Solved || status.HackState.AttemptsLeft != 2,
		"ordered force status = %#v", status.HackState)

	records := recorder.Calls()
	require.Falsef(t, !cmp.Equal(records, []string{"event:hack-state"}),
		"ordered force publications = %v, want one hack-state event", records)

}

func TestForceHackSuccessDoesNotBypassCoordinatorRejection(t *testing.T) {
	recorder := &callRecorder{}
	coordination := &recordingCoordinatedHackService{
		state: &domain.MasterCoordinationState{Revision: 8},
	}
	legacy := &recordingLiveService{forceState: &domain.PublicHackState{Solved: true}}
	app := NewAppWithDependencies(t.Context(), AppDependencies{
		Coordination: coordination,
		Live:         legacy,
		Events:       &recordingEventSink{recorder: recorder},
	})

	result := app.ForceHackSuccess()
	require.Falsef(t, result.OK || result.Error == "",
		"ForceHackSuccess() = %#v, want coordinator rejection", result)
	require.Falsef(t, coordination.forceCalls != 1 || legacy.forceCalls != 0 || len(recorder.Calls()) != 0,
		"rejected ordered force calls coordinator=%d legacy=%d events=%v", coordination.forceCalls, legacy.forceCalls, recorder.Calls())

}

func TestForceHackSuccessUsesProductionCoordinatorOwnedRuntime(t *testing.T) {
	liveService := liveservice.New(nil, nil)
	var effects []controlservice.Effect
	coordination := controlservice.New(controlservice.Config{
		Runtime: liveService, Terminals: liveService, TrustedHack: liveService,
		Enqueue: func(effect controlservice.Effect) { effects = append(effects, effect) },
	})
	{
		_, err := coordination.StartBroadcast()
		require.False(t, err != nil,
			err)
	}
	{

		_, err := coordination.RequestTerminalActivation(domain.TerminalTarget{
			TerminalID: "terminal-force-app", TerminalName: "Force App", HackLevel: 1, IntroText: "WELCOME",
			Tree: domain.ContentNode{ID: "root", Type: domain.NodeFolder, Name: "ROOT"},
		})
		require.False(t, err != nil,
			err)
	}
	{

		legacy := liveService.Snapshot()
		require.Falsef(t, legacy != nil,
			"legacy live slot unexpectedly owns production runtime: %#v", legacy)
	}

	beforeRevision := coordination.Revision()
	app := NewAppWithDependencies(t.Context(), AppDependencies{
		Coordination: coordination,
		Live:         liveService,
		Events:       &recordingEventSink{recorder: &callRecorder{}},
	})
	{

		result := app.ForceHackSuccess()
		require.Falsef(t, !result.OK || result.Error != "",
			"ForceHackSuccess() = %#v", result)
	}
	require.Falsef(t, coordination.Revision() != beforeRevision+1,
		"force revision = %d, want %d", coordination.Revision(), beforeRevision+1)

	status := app.GetRuntimeStatus()
	require.Falsef(t, status.HackState == nil || !status.HackState.Solved || status.HackState.Failed,
		"app hack status = %#v", status.HackState)

	var published *domain.PublicLiveState
	for _, effect := range effects {
		if effect.Revision == coordination.Revision() && effect.Live != nil {
			published = effect.Live
		}
	}
	require.Falsef(t, published == nil || published.TerminalID != "terminal-force-app" || published.Hack == nil || !published.Hack.Solved,
		"coordinator publication = %#v", published)
	{

		legacy := liveService.Snapshot()
		require.Falsef(t, legacy != nil,
			"trusted app force populated legacy live slot: %#v", legacy)
	}
	{

		result := app.ForceHackSuccess()
		require.Falsef(t, result.OK || result.Error == "" || coordination.Revision() != beforeRevision+1,
			"repeated ForceHackSuccess() = %#v revision=%d", result, coordination.Revision())
	}

}

func TestPlayerCallbacksEmitAndRetainDetachedPublicStatus(t *testing.T) {
	recorder := &callRecorder{}
	events := &recordingEventSink{recorder: recorder}
	app := NewAppWithDependencies(t.Context(), AppDependencies{Events: events})
	hackState := &domain.PublicHackState{
		Level: 3, AttemptsMax: 4, AttemptsLeft: 2,
		Log:      []string{"ENTRY DENIED"},
		Patterns: []domain.PublicHackPattern{{ID: "opaque-generation-pattern", Row: 0, Start: 0, End: 1}},
	}

	app.updateClientCount(6)
	app.updateHackState(hackState)
	hackState.AttemptsLeft = 0
	hackState.Log[0] = "MUTATED"
	hackState.Patterns[0].ID = "mutated"
	hackState.Patterns[0].Row = 99
	hackState.Patterns[0].Used = true
	{

		got, want := recorder.Calls(), []string{"event:client-count", "event:hack-state"}
		require.Falsef(t, !cmp.Equal(got, want),
			"player callback events = %v, want %v", got, want)
	}

	status := app.GetRuntimeStatus()
	require.Falsef(t, status.ClientCount != 6 || status.HackState == nil || status.HackState.AttemptsLeft != 2 || status.HackState.Log[0] != "ENTRY DENIED" || status.HackState.Patterns[0].ID != "opaque-generation-pattern" || status.HackState.Patterns[0].Row != 0 || status.HackState.Patterns[0].Used,
		"detached player callback status = %#v", status)

}

type callRecorder struct {
	mu    sync.Mutex
	calls []string
}

type applicationUpdateCheckProbe struct {
	recorder    *callRecorder
	started     chan context.Context
	release     chan struct{}
	releaseOnce sync.Once
	err         error
}

func newApplicationUpdateCheckProbe(
	t *testing.T,
	recorder *callRecorder,
	err error,
) *applicationUpdateCheckProbe {
	t.Helper()
	probe := &applicationUpdateCheckProbe{
		recorder: recorder,
		started:  make(chan context.Context, 1),
		release:  make(chan struct{}),
		err:      err,
	}
	t.Cleanup(probe.Release)
	return probe
}

func (probe *applicationUpdateCheckProbe) Check(ctx context.Context) (*updateservice.UpdateCandidate, error) {
	probe.recorder.Add("update:check")
	probe.started <- ctx
	select {
	case <-probe.release:
		return nil, probe.err
	case <-ctx.Done():
		return nil, context.Cause(ctx)
	}
}

func (probe *applicationUpdateCheckProbe) Started() bool {
	return countRecordedCall(probe.recorder.Calls(), "update:check") > 0
}

func (probe *applicationUpdateCheckProbe) WaitForStart(t *testing.T) context.Context {
	t.Helper()
	var started context.Context
	require.Eventually(t, func() bool {
		select {
		case started = <-probe.started:
			return true
		default:
			return false
		}
	}, time.Second, time.Millisecond, "application update check did not start")
	return started
}

func (probe *applicationUpdateCheckProbe) Release() {
	probe.releaseOnce.Do(func() { close(probe.release) })
}

func countRecordedCall(calls []string, want string) int {
	count := 0
	for _, call := range calls {
		if call == want {
			count++
		}
	}
	return count
}

func requireCallsInOrder(t *testing.T, calls []string, wants ...string) {
	t.Helper()
	next := 0
	for _, call := range calls {
		if next < len(wants) && call == wants[next] {
			next++
		}
	}
	require.Equal(t, len(wants), next, "calls = %v, want ordered subsequence %v", calls, wants)
}

type contextCapturingPlayer struct {
	info              domain.ServerInfo
	startContext      context.Context
	contextErrAtStart error
}

func (player *contextCapturingPlayer) Start(ctx context.Context) (domain.ServerInfo, error) {
	player.startContext = ctx
	player.contextErrAtStart = ctx.Err()
	return player.info, nil
}

func (*contextCapturingPlayer) Stop(context.Context) error { return nil }

type contextCapturingDesktop struct {
	readyContext context.Context
}

func (desktop *contextCapturingDesktop) Ready(ctx context.Context) error {
	desktop.readyContext = ctx
	return nil
}

func (*contextCapturingDesktop) Close(context.Context) error { return nil }

type contextCapturingEvents struct {
	context context.Context
}

func (events *contextCapturingEvents) SetContext(ctx context.Context) { events.context = ctx }
func (*contextCapturingEvents) Emit(string, any) error                { return nil }

func (r *callRecorder) Add(call string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, call)
}

func (r *callRecorder) Calls() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.calls...)
}

func (r *callRecorder) Reset() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = nil
}

type recordingPlayerServer struct {
	recorder     *callRecorder
	info         domain.ServerInfo
	startErr     error
	stopContexts []context.Context
}

type recordingSessionService struct {
	recorder         *callRecorder
	shutdownCalls    int
	shutdownContexts []context.Context
}

type loggingSessionCommands struct {
	recordingSessionService
	createResult sessionservice.SessionResult
	openResult   sessionservice.SessionResult
	copyResult   sessionservice.SessionResult
	saveResult   sessionservice.SaveResult
	active       sessionservice.ActiveSession
}

type recordingFacilityLifecycleSessions struct {
	recordingSessionService
	recorder *callRecorder
	results  map[string]sessionservice.SessionResult
	active   sessionservice.ActiveSession
}

func newRecordingFacilityLifecycleSessions(
	recorder *callRecorder,
	results map[string]sessionservice.SessionResult,
) *recordingFacilityLifecycleSessions {
	return &recordingFacilityLifecycleSessions{
		recordingSessionService: recordingSessionService{recorder: recorder},
		recorder:                recorder,
		results:                 results,
	}
}

func (service *recordingFacilityLifecycleSessions) Create(context.Context) sessionservice.SessionResult {
	return service.activate("session:create")
}

func (service *recordingFacilityLifecycleSessions) Open(context.Context) sessionservice.SessionResult {
	return service.activate("session:open")
}

func (service *recordingFacilityLifecycleSessions) CopyDemo(context.Context) sessionservice.SessionResult {
	return service.activate("session:copy-demo")
}

func (*recordingFacilityLifecycleSessions) Reinstate(uint64) bool { return false }

func (service *recordingFacilityLifecycleSessions) Save(
	context.Context,
	domain.Session,
	uint64,
) sessionservice.SaveResult {
	return sessionservice.SaveResult{}
}

func (service *recordingFacilityLifecycleSessions) Snapshot() sessionservice.ActiveSession {
	service.recorder.Add("session:snapshot")
	return cloneActiveSessionForAppTest(service.active)
}

func (service *recordingFacilityLifecycleSessions) activate(operation string) sessionservice.SessionResult {
	service.recorder.Add(operation)
	result := service.results[operation]
	result.Session = sessionPointerForAppTest(result.Session)
	if result.OK {
		service.active = sessionservice.ActiveSession{
			Path: result.FilePath, Session: sessionPointerForAppTest(result.Session),
			SaveState: sessionservice.SaveStateSaved,
		}
	}
	return result
}

func cloneActiveSessionForAppTest(active sessionservice.ActiveSession) sessionservice.ActiveSession {
	active.Session = sessionPointerForAppTest(active.Session)
	return active
}

func sessionPointerForAppTest(session *domain.Session) *domain.Session {
	if session == nil {
		return nil
	}
	clone := domain.CloneSession(*session)
	return &clone
}

type recordingFacilityLifecycleCoordination struct {
	recordingCoordinationService
	recorder   *callRecorder
	facilities []*domain.Facility
}

func newRecordingFacilityLifecycleCoordination(recorder *callRecorder) *recordingFacilityLifecycleCoordination {
	return &recordingFacilityLifecycleCoordination{
		state:    &domain.MasterCoordinationState{Revision: 40},
		recorder: recorder,
	}
}

func (service *recordingFacilityLifecycleCoordination) ReplaceFacility(
	facility *domain.Facility,
) (*domain.MasterCoordinationState, error) {
	clone := domain.CloneFacility(facility)
	service.facilities = append(service.facilities, clone)
	label := "none"
	if clone != nil {
		label = fmt.Sprintf("%d", clone.Revision)
	}
	service.recorder.Add("coordinator:replace-facility:" + label)
	state := domain.CloneMasterCoordinationState(service.state)
	state.Revision++
	state.PendingCommandExecution = nil
	state.PendingTerminalNavigation = nil
	if clone == nil {
		state.FacilityRevision = nil
	} else {
		state.FacilityRevision = new(clone.Revision)
	}
	service.state = state
	return domain.CloneMasterCoordinationState(state), nil
}

type recordingFacilityLifecycleUpdates struct {
	recorder *callRecorder
	snapshot updateservice.UpdateSnapshot
}

func (service *recordingFacilityLifecycleUpdates) Snapshot() updateservice.UpdateSnapshot {
	return service.snapshot
}

func (service *recordingFacilityLifecycleUpdates) Status(context.Context) updateservice.UpdateSnapshot {
	service.recorder.Add("update:status")
	return service.snapshot
}

func (service *recordingFacilityLifecycleUpdates) ResolveOffer(
	context.Context,
	string,
	updateservice.OfferDecision,
) updateservice.CommandResult {
	return updateservice.CommandResult{Snapshot: service.snapshot}
}

func (service *recordingFacilityLifecycleUpdates) ResolveRestart(
	context.Context,
	string,
	updateservice.RestartDecision,
) updateservice.CommandResult {
	return updateservice.CommandResult{Snapshot: service.snapshot}
}

func (service *loggingSessionCommands) Create(context.Context) sessionservice.SessionResult {
	service.active.Session = service.createResult.Session
	return service.createResult
}

func (service *loggingSessionCommands) Open(context.Context) sessionservice.SessionResult {
	return service.openResult
}

func (service *loggingSessionCommands) CopyDemo(context.Context) sessionservice.SessionResult {
	return service.copyResult
}

func (*loggingSessionCommands) Reinstate(uint64) bool { return false }

func (service *loggingSessionCommands) Save(context.Context, domain.Session, uint64) sessionservice.SaveResult {
	return service.saveResult
}

func (service *loggingSessionCommands) Snapshot() sessionservice.ActiveSession {
	return service.active
}

type recordingCommandStateSession struct {
	recordingSessionService
	resetOneResult      sessionservice.CommandStateResult
	resetTerminalResult sessionservice.CommandStateResult
	resetOneCalls       [][2]string
}

type recordingCommandStateResetCoordination struct {
	recordingCoordinationService
	recorder *callRecorder
	mutation *controlservice.CommandStateMutation
}

func (service *recordingCommandStateResetCoordination) ResetCommandState(
	_ context.Context,
	terminalID, commandID string,
) (*domain.MasterCoordinationState, *controlservice.CommandStateMutation, error) {
	service.recorder.Add("coordinator:reset-command-state:" + terminalID + ":" + commandID)
	return service.commandStateResetResult()
}

func (service *recordingCommandStateResetCoordination) commandStateResetResult() (*domain.MasterCoordinationState, *controlservice.CommandStateMutation, error) {
	state := domain.CloneMasterCoordinationState(service.state)
	state.Revision++
	service.state = domain.CloneMasterCoordinationState(state)
	if service.mutation == nil {
		return state, nil, nil
	}
	mutation := *service.mutation
	mutation.Session = domain.CloneSession(service.mutation.Session)
	return state, &mutation, nil
}

func (service *recordingCommandStateSession) ResetCommandState(_ context.Context, terminalID, commandID string) sessionservice.CommandStateResult {
	service.resetOneCalls = append(service.resetOneCalls, [2]string{terminalID, commandID})
	if service.recorder != nil {
		service.recorder.Add("session:reset-command-state:" + terminalID + ":" + commandID)
	}
	return service.resetOneResult
}

func commandStateResetSessionFixture() domain.Session {
	return domain.Session{
		Version: 1,
		Name:    "Stable ID reset fixture",
		Terminals: []domain.Terminal{{
			ID:        "terminal-stable-1",
			Name:      "Overseer terminal",
			HackLevel: 0,
			Root: domain.ContentNode{
				ID: "root", Type: domain.NodeFolder, Name: "ROOT",
				Children: []domain.ContentNode{{
					ID: "command-stable-1", Type: domain.NodeCommand, Name: "Open doors", Text: "Doors opened",
					StateChange: &domain.StateChangeConfig{CompletedName: "Doors open", ConfirmationText: "Open the doors?"},
				}},
			},
			CommandStates: map[string]domain.CommandExecutionState{
				"command-stable-1": {CompletedName: "Doors open", ResultText: "Doors opened"},
			},
		}},
	}
}

func entryContentCommandStateResetSessionFixture() domain.Session {
	session := commandStateResetSessionFixture()
	terminal := &session.Terminals[0]
	command := &terminal.Root.Children[0]
	command.StateChange.EntryContentChange = &domain.EntryContentChange{
		BlockID: "power-status", CompletedText: "POWER: ONLINE",
	}
	terminal.Root.Children = append(terminal.Root.Children, domain.ContentNode{
		ID: "reactor-status", Type: domain.NodeEntry, Name: "REACTOR STATUS",
		Blocks: []domain.EntryContentBlock{{ID: "power-status", InitialText: "POWER: OFFLINE"}},
	})
	state := terminal.CommandStates[command.ID]
	state.EntryContentChange = &domain.EntryContentChange{
		BlockID: "power-status", CompletedText: "POWER: ONLINE",
	}
	terminal.CommandStates[command.ID] = state
	return session
}

type recordingPlayerConfigSession struct {
	recordingSessionService
	snapshot     sessionservice.ActiveSession
	associations []string
}

func (service *recordingPlayerConfigSession) Snapshot() sessionservice.ActiveSession {
	return service.snapshot
}

func (service *recordingPlayerConfigSession) AssociatePlayerConfig(_ context.Context, path string) sessionservice.SessionResult {
	service.associations = append(service.associations, path)
	if service.snapshot.Session == nil {
		return sessionservice.SessionResult{Error: "no active session"}
	}
	copy := *service.snapshot.Session
	copy.PlayerConfig = "players/shared.json"
	service.snapshot.Session = &copy
	return sessionservice.SessionResult{OK: true, FilePath: service.snapshot.Path, Session: &copy}
}

type recordingPlayerConfigService struct {
	next playerconfigservice.Result
}

func (service *recordingPlayerConfigService) Create(context.Context) playerconfigservice.Result {
	return service.next
}
func (service *recordingPlayerConfigService) Open(context.Context) playerconfigservice.Result {
	return service.next
}
func (service *recordingPlayerConfigService) LoadReferenced(string, string) playerconfigservice.Result {
	return service.next
}

type recordingPlayerConfigCoordination struct {
	recordingCoordinationService
	installs []string
}

type loggingPlayerConfigBroadcastCoordination struct {
	recordingPlayerConfigCoordination
	endState *domain.MasterCoordinationState
}

func (service *loggingPlayerConfigBroadcastCoordination) EndBroadcast() (*domain.MasterCoordinationState, error) {
	service.state = domain.CloneMasterCoordinationState(service.endState)
	return domain.CloneMasterCoordinationState(service.state), nil
}

func (service *recordingPlayerConfigCoordination) InstallPlayerConfig(handle domain.PlayerConfigHandle, roster []domain.CharacterRosterEntry) (*domain.MasterCoordinationState, error) {
	entry := handle.Name + ":"
	if len(roster) > 0 {
		entry += string(roster[0].ID)
	}
	service.installs = append(service.installs, entry)
	state := domain.CloneMasterCoordinationState(service.state)
	state.PlayerConfig = &domain.PlayerConfigMetadata{Status: "loaded", Name: handle.Name, FilePath: handle.Path, Version: handle.Version}
	state.Roster = make([]domain.MasterRosterEntry, len(roster))
	for index, character := range roster {
		state.Roster[index] = domain.MasterRosterEntry{ID: character.ID, Name: character.Name}
	}
	service.state = state
	return domain.CloneMasterCoordinationState(state), nil
}

func (service *recordingPlayerConfigCoordination) ClearPlayerConfig() (*domain.MasterCoordinationState, error) {
	state := domain.CloneMasterCoordinationState(service.state)
	state.PlayerConfig = nil
	state.Roster = []domain.MasterRosterEntry{}
	service.state = state
	return domain.CloneMasterCoordinationState(state), nil
}

func (service *recordingSessionService) Shutdown(ctx context.Context) error {
	service.shutdownCalls++
	service.shutdownContexts = append(service.shutdownContexts, ctx)
	if service.recorder != nil {
		service.recorder.Add("session:shutdown")
	}
	return nil
}

type recordingLiveService struct {
	setState    *domain.PublicLiveState
	updateState *domain.PublicLiveState
	forceState  *domain.PublicHackState
	setCalls    int
	updateCalls int
	clearCalls  int
	forceCalls  int
}

type recordingCoordinationService struct {
	state               *domain.MasterCoordinationState
	addState            *domain.MasterCoordinationState
	startState          *domain.MasterCoordinationState
	addErr              error
	startErr            error
	addPayloads         []domain.CharacterCreatePayload
	startCalls          int
	navigationDecisions []recordedTerminalNavigationDecision
}

type recordingFacilityCommandExecutionCoordination struct {
	recordingCoordinationService
	recorder       *callRecorder
	resolvedState  *domain.MasterCoordinationState
	legacyMutation *controlservice.CommandStateMutation
	facilityResult *domain.FacilityOperationResult
	resolveErr     error
}

type recordingFacilityOperationsCoordination struct {
	recordingCoordinationService
	recorder            *callRecorder
	state               *domain.MasterCoordinationState
	previewResult       controlservice.FacilityPreviewResult
	inspectionResult    controlservice.FacilityDependencyInspectionResult
	resetResult         *domain.FacilityOperationResult
	previewRequests     []domain.FacilityPreview
	inspectionRequests  []controlservice.FacilityDependencyInspectionRequest
	deviceResetRequests []controlservice.FacilityDeviceResetRequest
	enqueue             func(controlservice.Effect)
}

func (service *recordingFacilityOperationsCoordination) InspectFacilityDependencies(
	_ context.Context,
	request controlservice.FacilityDependencyInspectionRequest,
) controlservice.FacilityDependencyInspectionResult {
	request.Session = domain.CloneSession(request.Session)
	if request.Target.OwnerID != nil {
		request.Target.OwnerID = new(*request.Target.OwnerID)
	}
	service.inspectionRequests = append(service.inspectionRequests, request)
	return service.inspectionResult
}

func (service *recordingFacilityOperationsCoordination) PreviewFacility(
	_ context.Context,
	request domain.FacilityPreview,
) controlservice.FacilityPreviewResult {
	if request.DeviceState != nil {
		deviceState := *request.DeviceState
		request.DeviceState = &deviceState
	}
	if request.Condition != nil {
		condition := *request.Condition
		request.Condition = &condition
	}
	service.previewRequests = append(service.previewRequests, request)
	return service.previewResult
}

func (service *recordingFacilityOperationsCoordination) ResetFacilityDevice(
	_ context.Context,
	request controlservice.FacilityDeviceResetRequest,
) (*domain.MasterCoordinationState, *domain.FacilityOperationResult, error) {
	service.deviceResetRequests = append(service.deviceResetRequests, request)
	if service.recorder != nil {
		service.recorder.Add("coordinator:reset-facility-device")
	}
	if service.enqueue != nil && service.state != nil {
		service.enqueue(controlservice.Effect{Master: domain.CloneMasterCoordinationState(service.state)})
	}
	return domain.CloneMasterCoordinationState(service.state), service.resetResult, nil
}

func (service *recordingFacilityCommandExecutionCoordination) ResolveCommandExecution(
	_ context.Context,
	requestID string,
	decision domain.CommandExecutionDecision,
) (*domain.MasterCoordinationState, *controlservice.CommandStateMutation, *domain.FacilityOperationResult, error) {
	service.recorder.Add("coordinator:resolve-facility-command:" + requestID + ":" + string(decision))
	return domain.CloneMasterCoordinationState(service.resolvedState), service.legacyMutation, service.facilityResult, service.resolveErr
}

type recordedTerminalGroupReplacement struct {
	ctx       context.Context
	candidate domain.TerminalGroupCandidate
}

type recordingTerminalGroupCoordinationService struct {
	recordingCoordinationService
	recorder         *callRecorder
	replacementState *domain.MasterCoordinationState
	mutation         *controlservice.TerminalGroupMutation
	err              error
	calls            []recordedTerminalGroupReplacement
}

func (service *recordingTerminalGroupCoordinationService) ReplaceTerminalGroups(
	ctx context.Context,
	candidate domain.TerminalGroupCandidate,
) (*domain.MasterCoordinationState, *controlservice.TerminalGroupMutation, error) {
	clonedCandidate := candidate
	clonedCandidate.TerminalGroups = make([]domain.TerminalGroup, len(candidate.TerminalGroups))
	for index, group := range candidate.TerminalGroups {
		clonedCandidate.TerminalGroups[index] = group
		clonedCandidate.TerminalGroups[index].TerminalIDs = append([]string(nil), group.TerminalIDs...)
	}
	service.calls = append(service.calls, recordedTerminalGroupReplacement{ctx: ctx, candidate: clonedCandidate})
	if service.recorder != nil {
		service.recorder.Add("coordinator:replace-terminal-groups")
	}
	if service.err != nil {
		return domain.CloneMasterCoordinationState(service.replacementState), service.mutation, service.err
	}
	service.state = domain.CloneMasterCoordinationState(service.replacementState)
	return domain.CloneMasterCoordinationState(service.replacementState), service.mutation, nil
}

type recordedTerminalNavigationDecision struct {
	RequestID string
	Decision  domain.TerminalNavigationDecision
}

type recordingCoordinatedHackService struct {
	recordingCoordinationService
	forceState *domain.PublicHackState
	forceCalls int
}

type recordingTerminalCoordinationService struct {
	recordingCoordinationService
	order            *callRecorder
	targets          []domain.TerminalTarget
	clearCalls       int
	updateCalls      int
	updateTree       domain.ContentNode
	commandErr       error
	decisionRequired bool
	nextSwitchID     domain.SwitchID
	decisions        []recordedTerminalDecision
	forceState       *domain.PublicHackState
	forceCalls       int
	resetTargets     []domain.TerminalTarget
}

type recordingBroadcastLifecycleService struct {
	recordingCoordinationService
	endState      *domain.MasterCoordinationState
	endErr        error
	endCalls      int
	shutdownCalls int
}

func (service *recordingBroadcastLifecycleService) EndBroadcast() (*domain.MasterCoordinationState, error) {
	service.endCalls++
	if service.endErr != nil {
		return domain.CloneMasterCoordinationState(service.state), service.endErr
	}
	service.state = domain.CloneMasterCoordinationState(service.endState)
	return domain.CloneMasterCoordinationState(service.state), nil
}

func (service *recordingBroadcastLifecycleService) Shutdown() { service.shutdownCalls++ }

type recordedTerminalDecision struct {
	SwitchID domain.SwitchID
	Decision domain.TerminalSwitchChoice
}

func (service *recordingTerminalCoordinationService) RequestTerminalActivation(target domain.TerminalTarget) (*domain.MasterCoordinationState, error) {
	service.targets = append(service.targets, target)
	if service.order != nil {
		service.order.Add("coordinator:request-terminal-activation:" + target.TerminalID)
	}
	if service.commandErr != nil {
		return domain.CloneMasterCoordinationState(service.state), service.commandErr
	}
	state := domain.CloneMasterCoordinationState(service.state)
	state.Revision++
	if service.decisionRequired {
		state.PendingSwitch = &domain.MasterPendingSwitch{
			SwitchID: service.nextSwitchID, BroadcastID: state.Broadcast.ID,
			SourceTerminalID: *state.Broadcast.ActiveTerminalID, TargetTerminalID: new(target.TerminalID),
		}
		service.state = state
		return domain.CloneMasterCoordinationState(state), nil
	}
	activeTerminalID := target.TerminalID
	state.Broadcast.ActiveTerminalID = &activeTerminalID
	service.state = state
	return domain.CloneMasterCoordinationState(state), nil
}

func (service *recordingTerminalCoordinationService) RefreshActiveTerminal(target domain.TerminalTarget) (*domain.MasterCoordinationState, error) {
	service.updateCalls++
	service.updateTree = domain.CloneContentNode(target.Tree)
	if service.order != nil {
		service.order.Add("coordinator:refresh-active-terminal:" + target.TerminalID)
	}
	if service.commandErr != nil {
		return domain.CloneMasterCoordinationState(service.state), service.commandErr
	}
	state := domain.CloneMasterCoordinationState(service.state)
	state.Revision++
	service.state = state
	return domain.CloneMasterCoordinationState(state), nil
}

func (service *recordingTerminalCoordinationService) RequestTerminalClear() (*domain.MasterCoordinationState, error) {
	service.clearCalls++
	if service.order != nil {
		service.order.Add("coordinator:request-terminal-clear")
	}
	if service.commandErr != nil {
		return domain.CloneMasterCoordinationState(service.state), service.commandErr
	}
	state := domain.CloneMasterCoordinationState(service.state)
	state.Revision++
	if service.decisionRequired {
		state.PendingSwitch = &domain.MasterPendingSwitch{
			SwitchID: service.nextSwitchID, BroadcastID: state.Broadcast.ID,
			SourceTerminalID: *state.Broadcast.ActiveTerminalID,
		}
		service.state = state
		return domain.CloneMasterCoordinationState(state), nil
	}
	state.Broadcast.ActiveTerminalID = nil
	service.state = state
	return domain.CloneMasterCoordinationState(state), nil
}

func (service *recordingTerminalCoordinationService) ResetFailedHack(target domain.TerminalTarget) (*domain.MasterCoordinationState, error) {
	service.resetTargets = append(service.resetTargets, target)
	if service.order != nil {
		service.order.Add("coordinator:reset-failed-hack:" + target.TerminalID)
	}
	if service.commandErr != nil {
		return domain.CloneMasterCoordinationState(service.state), service.commandErr
	}
	state := domain.CloneMasterCoordinationState(service.state)
	state.Revision++
	service.state = state
	return domain.CloneMasterCoordinationState(state), nil
}

func (service *recordingTerminalCoordinationService) ResolveTerminalSwitch(switchID domain.SwitchID, decision domain.TerminalSwitchChoice) (*domain.MasterCoordinationState, error) {
	if service.order != nil {
		service.order.Add("coordinator:resolve-terminal-switch:" + string(switchID) + ":" + string(decision))
	}
	if service.commandErr != nil {
		return domain.CloneMasterCoordinationState(service.state), service.commandErr
	}
	service.decisions = append(service.decisions, recordedTerminalDecision{SwitchID: switchID, Decision: decision})
	state := domain.CloneMasterCoordinationState(service.state)
	state.Revision++
	pending := state.PendingSwitch
	state.PendingSwitch = nil
	if decision != domain.TerminalSwitchCancel && pending != nil {
		state.Broadcast.ActiveTerminalID = pending.TargetTerminalID
	}
	service.state = state
	service.decisionRequired = false
	return domain.CloneMasterCoordinationState(state), nil
}

func (service *recordingTerminalCoordinationService) ForceHackSuccess() (*domain.PublicHackState, bool) {
	service.forceCalls++
	if service.forceState == nil {
		return nil, false
	}
	return clonePublicHackState(service.forceState), true
}

type recordingCorrectionCoordinationService struct {
	recordingCoordinationService
	calls          []string
	updatePayloads []domain.CharacterUpdatePayload
	deletePayloads []domain.CharacterDeletePayload
	nextRevision   int
	failCommand    string
	commandErr     error
	order          *callRecorder
}

func (service *recordingCorrectionCoordinationService) correction(command string) (*domain.MasterCoordinationState, error) {
	if service.failCommand == command {
		return domain.CloneMasterCoordinationState(service.state), service.commandErr
	}
	state := domain.CloneMasterCoordinationState(service.state)
	state.Revision = uint64(20 + service.nextRevision)
	service.state = state
	return domain.CloneMasterCoordinationState(state), nil
}

func (service *recordingCorrectionCoordinationService) UpdateCharacter(payload domain.CharacterUpdatePayload) (*domain.MasterCoordinationState, error) {
	service.updatePayloads = append(service.updatePayloads, payload)
	service.calls = append(service.calls, fmt.Sprintf("update-character:%s:%s:%d:%t:%d", payload.CharacterID, payload.Name, payload.Intelligence, payload.HackerPerkAvailable, payload.ExpectedRevision))
	return service.correction("update-character")
}

func (service *recordingCorrectionCoordinationService) DeleteCharacter(payload domain.CharacterDeletePayload) (*domain.MasterCoordinationState, error) {
	service.deletePayloads = append(service.deletePayloads, payload)
	service.calls = append(service.calls, fmt.Sprintf("delete-character:%s:%d", payload.CharacterID, payload.ExpectedRevision))
	return service.correction("delete-character")
}

func (service *recordingCorrectionCoordinationService) RenameLogicalSession(sessionID domain.LogicalSessionID, fallbackName string) (*domain.MasterCoordinationState, error) {
	service.calls = append(service.calls, fmt.Sprintf("rename-session:%s:%s", sessionID, fallbackName))
	return service.correction("rename-session")
}

func (service *recordingCorrectionCoordinationService) AssignCharacter(sessionID domain.LogicalSessionID, characterID domain.CharacterID) (*domain.MasterCoordinationState, error) {
	service.calls = append(service.calls, fmt.Sprintf("assign-character:%s:%s", sessionID, characterID))
	return service.correction("assign-character")
}

func (service *recordingCorrectionCoordinationService) ReleaseCharacter(sessionID domain.LogicalSessionID) (*domain.MasterCoordinationState, error) {
	service.calls = append(service.calls, "release-character:"+string(sessionID))
	return service.correction("release-character")
}

func (service *recordingCorrectionCoordinationService) MoveCharacter(characterID domain.CharacterID, toSessionID domain.LogicalSessionID) (*domain.MasterCoordinationState, error) {
	service.calls = append(service.calls, fmt.Sprintf("move-character:%s:%s", characterID, toSessionID))
	return service.correction("move-character")
}

func (service *recordingCorrectionCoordinationService) SetActiveController(sessionID domain.LogicalSessionID) (*domain.MasterCoordinationState, error) {
	service.calls = append(service.calls, "set-controller:"+string(sessionID))
	if service.order != nil {
		service.order.Add("coordinator:set-controller:" + string(sessionID))
	}
	if service.failCommand == "set-active-controller" {
		return domain.CloneMasterCoordinationState(service.state), service.commandErr
	}
	state := domain.CloneMasterCoordinationState(service.state)
	state.Revision++
	controller := sessionID
	state.Broadcast.ControllerSessionID = &controller
	for index := range state.Sessions {
		if state.Sessions[index].Character == nil {
			state.Sessions[index].Role = domain.PlayerRoleUnassigned
		} else if state.Sessions[index].ID == sessionID {
			state.Sessions[index].Role = domain.PlayerRoleActive
		} else {
			state.Sessions[index].Role = domain.PlayerRoleObserver
		}
	}
	service.state = state
	return domain.CloneMasterCoordinationState(state), nil
}

func (service *recordingCoordinatedHackService) ForceHackSuccess() (*domain.PublicHackState, bool) {
	service.forceCalls++
	if service.forceState == nil {
		return nil, false
	}
	clone := *service.forceState
	clone.Log = append([]string(nil), service.forceState.Log...)
	clone.Columns = append([]domain.HackColumn(nil), service.forceState.Columns...)
	clone.Patterns = append([]domain.PublicHackPattern(nil), service.forceState.Patterns...)
	return &clone, true
}

func (service *recordingCoordinationService) Snapshot() *domain.MasterCoordinationState {
	return domain.CloneMasterCoordinationState(service.state)
}

func (service *recordingCoordinationService) AddCharacter(payload domain.CharacterCreatePayload) (*domain.MasterCoordinationState, error) {
	service.addPayloads = append(service.addPayloads, payload)
	if service.addErr != nil {
		return domain.CloneMasterCoordinationState(service.state), service.addErr
	}
	service.state = domain.CloneMasterCoordinationState(service.addState)
	return domain.CloneMasterCoordinationState(service.state), nil
}

func (service *recordingCoordinationService) StartBroadcast() (*domain.MasterCoordinationState, error) {
	service.startCalls++
	if service.startErr != nil {
		return domain.CloneMasterCoordinationState(service.state), service.startErr
	}
	service.state = domain.CloneMasterCoordinationState(service.startState)
	return domain.CloneMasterCoordinationState(service.state), nil
}

func (service *recordingCoordinationService) ResolveTerminalNavigation(requestID string, decision domain.TerminalNavigationDecision) (*domain.MasterCoordinationState, error) {
	service.navigationDecisions = append(service.navigationDecisions, recordedTerminalNavigationDecision{RequestID: requestID, Decision: decision})
	state := domain.CloneMasterCoordinationState(service.state)
	state.Revision++
	state.PendingTerminalNavigation = nil
	service.state = state
	return domain.CloneMasterCoordinationState(state), nil
}

func (service *recordingLiveService) Set(string, string, domain.ContentNode, int, string) *domain.PublicLiveState {
	service.setCalls++
	return clonePublicLiveStateForTest(service.setState)
}

func (service *recordingLiveService) Update(domain.ContentNode, *string) (*domain.PublicLiveState, bool) {
	service.updateCalls++
	return clonePublicLiveStateForTest(service.updateState), service.updateState != nil
}

func (service *recordingLiveService) Clear() {
	service.clearCalls++
}

func (service *recordingLiveService) Snapshot() *domain.PublicLiveState {
	return clonePublicLiveStateForTest(service.setState)
}

func (service *recordingLiveService) ForceHackSuccess() (*domain.PublicHackState, bool) {
	service.forceCalls++
	if service.forceState == nil {
		return nil, false
	}
	clone := *service.forceState
	return &clone, true
}

func clonePublicLiveStateForTest(state *domain.PublicLiveState) *domain.PublicLiveState {
	if state == nil {
		return nil
	}
	clone := *state
	if state.Hack != nil {
		hackClone := *state.Hack
		clone.Hack = &hackClone
	}
	return &clone
}

func (server *recordingPlayerServer) Start(context.Context) (domain.ServerInfo, error) {
	server.recorder.Add("player:start")
	return server.info, server.startErr
}

func (server *recordingPlayerServer) Stop(ctx context.Context) error {
	server.stopContexts = append(server.stopContexts, ctx)
	server.recorder.Add("player:stop")
	return nil
}

func (server *recordingPlayerServer) PublishLive() {
	server.recorder.Add("player:publish-live")
}

func (server *recordingPlayerServer) PublishUpdate() {
	server.recorder.Add("player:publish-update")
}

func (server *recordingPlayerServer) PublishClear() {
	server.recorder.Add("player:publish-clear")
}

func (server *recordingPlayerServer) PublishHack() {
	server.recorder.Add("player:publish-hack")
}

type recordingEventSink struct {
	recorder *callRecorder
	err      error
	mu       sync.Mutex
	records  []eventRecord
}

type eventRecord struct {
	Name    string
	Payload any
}

func (sink *recordingEventSink) Emit(name string, payload any) error {
	sink.recorder.Add("event:" + name)
	sink.mu.Lock()
	sink.records = append(sink.records, eventRecord{Name: name, Payload: payload})
	sink.mu.Unlock()
	return sink.err
}

func (sink *recordingEventSink) Records() []eventRecord {
	sink.mu.Lock()
	defer sink.mu.Unlock()
	return append([]eventRecord(nil), sink.records...)
}

type recordingDesktop struct {
	recorder *callRecorder
}

func (desktop *recordingDesktop) Ready(context.Context) error {
	desktop.recorder.Add("desktop:ready")
	return nil
}

func (desktop *recordingDesktop) Close(context.Context) error {
	desktop.recorder.Add("desktop:close")
	return nil
}

type recordingPublicAccessCore struct {
	recorder           *callRecorder
	snapshot           tunnelservice.PublicAccessSnapshot
	start              tunnelservice.PublicAccessResult
	stop               tunnelservice.PublicAccessResult
	reconfigureResults []tunnelservice.PublicAccessResult
	reconfigures       []recordedPublicAccessMutation
	starts             int
	stops              int
	shutdowns          int
	shutdownErrors     []error
	shutdownContexts   []context.Context
}

type recordedPublicAccessMutation struct {
	ExpectedRevision         uint64
	PersistVisibleOverrides  bool
	Preferences              tunnelservice.PublicAccessPreferences
	ProviderReplacementBytes int
	DeleteProviderToken      bool
	PasswordReplacementBytes int
	DeletePlayerPassword     bool
}

func (core *recordingPublicAccessCore) Initialize(context.Context) tunnelservice.PublicAccessSnapshot {
	core.recorder.Add("public:initialize")
	return core.snapshot
}

func (core *recordingPublicAccessCore) Snapshot() tunnelservice.PublicAccessSnapshot {
	return core.snapshot
}

func (core *recordingPublicAccessCore) Start(_ context.Context, _ uint64) tunnelservice.PublicAccessResult {
	core.recorder.Add("public:start")
	core.starts++
	core.snapshot = core.start.Snapshot
	return core.start
}

func (core *recordingPublicAccessCore) Stop(_ context.Context, _ uint64) tunnelservice.PublicAccessResult {
	core.recorder.Add("public:stop")
	core.stops++
	core.snapshot = core.stop.Snapshot
	return core.stop
}

func (core *recordingPublicAccessCore) Reconfigure(_ context.Context, mutation tunnelservice.PublicAccessMutation) tunnelservice.PublicAccessResult {
	core.recorder.Add("public:reconfigure")
	core.reconfigures = append(core.reconfigures, recordedPublicAccessMutation{
		ExpectedRevision: mutation.ExpectedRevision, PersistVisibleOverrides: mutation.PersistVisibleOverrides,
		Preferences:              mutation.Preferences,
		ProviderReplacementBytes: len(mutation.ProviderToken.Replacement), DeleteProviderToken: mutation.ProviderToken.Delete,
		PasswordReplacementBytes: len(mutation.PlayerPassword.Replacement), DeletePlayerPassword: mutation.PlayerPassword.Delete,
	})
	if len(core.reconfigureResults) == 0 {
		return tunnelservice.PublicAccessResult{Error: tunnelservice.ErrorProviderFailure.SafeMessage(), Snapshot: core.snapshot}
	}
	result := core.reconfigureResults[0]
	core.reconfigureResults = core.reconfigureResults[1:]
	core.snapshot = result.Snapshot
	return result
}

func (core *recordingPublicAccessCore) Shutdown(ctx context.Context) error {
	core.recorder.Add("public:shutdown")
	core.shutdowns++
	core.shutdownContexts = append(core.shutdownContexts, ctx)
	if len(core.shutdownErrors) > 0 {
		err := core.shutdownErrors[0]
		core.shutdownErrors = core.shutdownErrors[1:]
		return err
	}
	return nil
}

func TestEmbeddedPublicAccessIsExplicitAfterLocalReadinessAndPublishesOnlyReadyResult(t *testing.T) {
	recorder := &callRecorder{}
	preferences := tunnelservice.DefaultPublicAccessPreferences()
	preferences.Revision = 4
	disabled := tunnelservice.PublicAccessSnapshot{Preferences: preferences, Status: tunnelservice.PublicAccessStatus{State: tunnelservice.LifecycleDisabled, SettingsRevision: 4}}
	ready := disabled
	ready.Status = tunnelservice.PublicAccessStatus{State: tunnelservice.LifecycleReady, Generation: 1, SettingsRevision: 4, PublicURL: "https://public.example"}
	core := &recordingPublicAccessCore{
		recorder: recorder, snapshot: disabled,
		start: tunnelservice.PublicAccessResult{OK: true, Snapshot: ready},
		stop:  tunnelservice.PublicAccessResult{OK: true, Snapshot: disabled},
	}
	player := &recordingPlayerServer{recorder: recorder, info: domain.ServerInfo{URL: "http://127.0.0.1:3690", LocalURL: "http://127.0.0.1:3690", Port: 3690}}
	events := &recordingEventSink{recorder: recorder}
	app := NewAppWithDependencies(t.Context(), AppDependencies{Player: player, Events: events, PublicAccess: core})
	require.NoError(t, app.Start(t.Context()))
	assert.Equal(t, 0, core.starts)
	calls := recorder.Calls()
	assert.Less(t, slices.Index(calls, "player:start"), slices.Index(calls, "public:initialize"))

	result := app.StartPublicAccess(PublicAccessCommandPayload{ExpectedRevision: 4})
	require.True(t, result.OK, result.Error)
	assert.Equal(t, "https://public.example", result.Snapshot.Status.PublicURL)
	assert.Equal(t, 1, core.starts)
	records := events.Records()
	require.NotEmpty(t, records)
	assert.Equal(t, publicAccessStatusEvent, records[len(records)-1].Name)
	assert.Equal(t, "https://public.example", records[len(records)-1].Payload.(PublicAccessSnapshot).Status.PublicURL)

	stopped := app.StopPublicAccess(PublicAccessCommandPayload{ExpectedRevision: 4})
	require.True(t, stopped.OK, stopped.Error)
	assert.Empty(t, stopped.Snapshot.Status.PublicURL)
	assert.Equal(t, 1, core.stops)
}

func TestEmbeddedPublicAccessFailurePreservesAuthoritativeLocalServerInfo(t *testing.T) {
	recorder := &callRecorder{}
	preferences := tunnelservice.DefaultPublicAccessPreferences()
	failed := tunnelservice.PublicAccessSnapshot{
		Preferences: preferences,
		Status:      tunnelservice.PublicAccessStatus{State: tunnelservice.LifecycleFailed, Generation: 1, ErrorCategory: tunnelservice.ErrorNetworkUnavailable, ErrorMessage: tunnelservice.ErrorNetworkUnavailable.SafeMessage()},
	}
	core := &recordingPublicAccessCore{
		recorder: recorder,
		snapshot: tunnelservice.PublicAccessSnapshot{Preferences: preferences, Status: tunnelservice.PublicAccessStatus{State: tunnelservice.LifecycleDisabled}},
		start:    tunnelservice.PublicAccessResult{Error: tunnelservice.ErrorNetworkUnavailable.SafeMessage(), Snapshot: failed},
	}
	local := domain.ServerInfo{URL: "http://127.0.0.1:3690", LocalURL: "http://127.0.0.1:3690", Port: 3690}
	app := NewAppWithDependencies(t.Context(), AppDependencies{Player: &recordingPlayerServer{recorder: recorder, info: local}, Events: &recordingEventSink{recorder: recorder}, PublicAccess: core})
	require.NoError(t, app.Start(t.Context()))
	result := app.StartPublicAccess(PublicAccessCommandPayload{})
	require.False(t, result.OK)
	assert.Equal(t, "error", result.Snapshot.Status.State)
	assert.Empty(t, app.GetRuntimeStatus().StartupError)
	require.Eventually(t, func() bool {
		info := app.GetRuntimeStatus().ServerInfo
		return info != nil && *info == local
	}, time.Second, time.Millisecond)
}

func TestEmbeddedPublicAccessFailureMatrixKeepsLocalServerAuthoritative(t *testing.T) {
	categories := []tunnelservice.ErrorCategory{
		tunnelservice.ErrorProviderAuthentication,
		tunnelservice.ErrorNetworkUnavailable,
		tunnelservice.ErrorTimeout,
		tunnelservice.ErrorDomainUnavailable,
		tunnelservice.ErrorSecretStoreLocked,
		tunnelservice.ErrorSecretStoreDenied,
		tunnelservice.ErrorSecretStoreUnavailable,
		tunnelservice.ErrorProviderFailure,
	}
	for index, category := range categories {
		t.Run(fmt.Sprintf("category-%d", index+1), func(t *testing.T) {
			recorder := &callRecorder{}
			preferences := tunnelservice.DefaultPublicAccessPreferences()
			disabled := tunnelservice.PublicAccessSnapshot{
				Preferences: preferences,
				Status:      tunnelservice.PublicAccessStatus{State: tunnelservice.LifecycleDisabled},
			}
			failed := disabled
			failed.Status = tunnelservice.PublicAccessStatus{
				State: tunnelservice.LifecycleFailed, Generation: 1,
				ErrorCategory: category, ErrorMessage: category.SafeMessage(),
			}
			ready := disabled
			ready.Status = tunnelservice.PublicAccessStatus{
				State: tunnelservice.LifecycleReady, Generation: 2,
				PublicURL: "https://recovered.example",
			}
			core := &recordingPublicAccessCore{
				recorder: recorder, snapshot: disabled,
				start: tunnelservice.PublicAccessResult{Error: category.SafeMessage(), Snapshot: failed},
			}
			local := domain.ServerInfo{
				URL: "http://127.0.0.1:3690", LocalURL: "http://127.0.0.1:3690", Port: 3690,
			}
			app := NewAppWithDependencies(t.Context(), AppDependencies{
				Player: &recordingPlayerServer{recorder: recorder, info: local},
				Events: &recordingEventSink{recorder: recorder}, PublicAccess: core,
			})
			require.NoError(t, app.Start(t.Context()))
			failedResult := app.StartPublicAccess(PublicAccessCommandPayload{})
			require.False(t, failedResult.OK)
			assert.Equal(t, local, *app.GetRuntimeStatus().ServerInfo)

			core.start = tunnelservice.PublicAccessResult{OK: true, Snapshot: ready}
			recovered := app.StartPublicAccess(PublicAccessCommandPayload{})
			require.True(t, recovered.OK, recovered.Error)
			assert.Equal(t, "https://recovered.example", recovered.Snapshot.Status.PublicURL)
			runtimeInfo := app.GetRuntimeStatus().ServerInfo
			require.NotNil(t, runtimeInfo)
			assert.Equal(t, "https://recovered.example", runtimeInfo.URL)
			assert.Equal(t, local.URL, runtimeInfo.LocalURL)
			assert.True(t, runtimeInfo.Tunnel)
			assert.Equal(t, 1, countRecordedCall(recorder.Calls(), "player:start"))
		})
	}
}

type fallbackMatrixSettings struct {
	preferences tunnelservice.PublicAccessPreferences
}

func (settings *fallbackMatrixSettings) Load() (tunnelservice.PublicAccessPreferences, error) {
	return settings.preferences, nil
}

func (settings *fallbackMatrixSettings) Save(preferences tunnelservice.PublicAccessPreferences) error {
	settings.preferences = preferences
	return nil
}

type recordingClipboard struct {
	accept bool
	text   string
}

func (clipboard *recordingClipboard) SetText(text string) bool {
	if !clipboard.accept {
		return false
	}
	clipboard.text = text
	return true
}

type fallbackMatrixEndpoint struct {
	mu         sync.Mutex
	url        *url.URL
	done       chan struct{}
	doneOnce   sync.Once
	closeErrs  []error
	closeCalls int
	closed     bool
	service    *fallbackMatrixTunnel
}

func (endpoint *fallbackMatrixEndpoint) URL() *url.URL {
	endpoint.mu.Lock()
	defer endpoint.mu.Unlock()
	if endpoint.url == nil {
		return nil
	}
	copyURL := *endpoint.url
	return &copyURL
}

func (endpoint *fallbackMatrixEndpoint) Done() <-chan struct{} { return endpoint.done }

func (endpoint *fallbackMatrixEndpoint) Complete() {
	endpoint.doneOnce.Do(func() { close(endpoint.done) })
}

func (endpoint *fallbackMatrixEndpoint) Close(context.Context) error {
	endpoint.mu.Lock()
	index := endpoint.closeCalls
	endpoint.closeCalls++
	if index < len(endpoint.closeErrs) && endpoint.closeErrs[index] != nil {
		err := endpoint.closeErrs[index]
		endpoint.mu.Unlock()
		return err
	}
	if endpoint.closed {
		endpoint.mu.Unlock()
		return nil
	}
	endpoint.closed = true
	endpoint.url = nil
	endpoint.mu.Unlock()
	endpoint.Complete()
	endpoint.service.closed()
	return nil
}

type fallbackMatrixTunnel struct {
	mu        sync.Mutex
	endpoints []*fallbackMatrixEndpoint
	starts    int
	active    int
	maxActive int
}

func newFallbackMatrixTunnel(closeErrors ...error) *fallbackMatrixTunnel {
	service := &fallbackMatrixTunnel{}
	for index := range 2 {
		endpointURL, err := url.Parse(fmt.Sprintf("https://recovery-%d.example", index+1))
		if err != nil {
			panic(err)
		}
		endpoint := &fallbackMatrixEndpoint{url: endpointURL, done: make(chan struct{}), service: service}
		if index == 0 {
			endpoint.closeErrs = append([]error(nil), closeErrors...)
		}
		service.endpoints = append(service.endpoints, endpoint)
	}
	return service
}

func (service *fallbackMatrixTunnel) Start(_ context.Context, request tunnelservice.TunnelStartRequest) (tunnelservice.TunnelEndpoint, error) {
	defer request.Clear()
	service.mu.Lock()
	defer service.mu.Unlock()
	if service.starts >= len(service.endpoints) {
		return nil, errors.New("synthetic exhausted schedule")
	}
	endpoint := service.endpoints[service.starts]
	service.starts++
	service.active++
	service.maxActive = max(service.maxActive, service.active)
	return endpoint, nil
}

func (service *fallbackMatrixTunnel) closed() {
	service.mu.Lock()
	defer service.mu.Unlock()
	service.active--
}

func TestUnexpectedPublicEndpointFailureRetainsCleanupOwnershipBeforeRetryWithoutAppRestart(t *testing.T) {
	recorder := &callRecorder{}
	local := domain.ServerInfo{URL: "http://127.0.0.1:3690", LocalURL: "http://127.0.0.1:3690", Port: 3690}
	settings := &fallbackMatrixSettings{preferences: tunnelservice.DefaultPublicAccessPreferences()}
	secrets := testutil.NewFakeSecretStore()
	require.NoError(t, secrets.Replace(t.Context(), tunnelservice.ProviderAccountToken, []byte("synthetic-account-input")))
	require.NoError(t, secrets.Replace(t.Context(), tunnelservice.PlayerBasicAuthPassword, []byte("synthetic-player-input")))
	service := newFallbackMatrixTunnel(errors.New("synthetic first close failure"), nil)
	ingresses := testutil.NewFakePublicIngressFactory()
	var app *App
	manager, err := tunnelservice.NewPublicAccessManager(tunnelservice.ManagerConfig{
		Settings: settings, Secrets: secrets, Tunnel: service,
		Ingress:     ingresses,
		UpstreamURL: "http://127.0.0.1:3690",
		Publish: func(snapshot tunnelservice.PublicAccessSnapshot) {
			if app != nil {
				app.acceptPublicAccessSnapshot(snapshot, true)
			}
		},
	})
	require.NoError(t, err)
	app = NewAppWithDependencies(t.Context(), AppDependencies{
		Player: &recordingPlayerServer{recorder: recorder, info: local},
		Events: &recordingEventSink{recorder: recorder}, PublicAccess: manager,
	})
	require.NoError(t, app.Start(t.Context()))
	t.Cleanup(func() { assert.Zero(t, ingresses.ActiveIngresses()) })
	t.Cleanup(func() { require.NoError(t, app.Shutdown(context.WithoutCancel(t.Context()))) })
	require.True(t, app.StartPublicAccess(PublicAccessCommandPayload{}).OK)
	service.endpoints[0].Complete()
	require.Eventually(t, func() bool {
		return manager.Snapshot().Status.State == tunnelservice.LifecycleFailed
	}, time.Second, time.Millisecond)
	require.Eventually(t, func() bool {
		info := app.GetRuntimeStatus().ServerInfo
		return info != nil && info.URL == local.URL && info.LocalURL == local.LocalURL && !info.Tunnel && info.TunnelError != ""
	}, time.Second, time.Millisecond)

	recovered := app.StartPublicAccess(PublicAccessCommandPayload{})
	require.True(t, recovered.OK, recovered.Error)
	service.mu.Lock()
	active, maximum := service.active, service.maxActive
	service.mu.Unlock()
	assert.Equal(t, 1, active)
	assert.Equal(t, 1, maximum, "replacement must not overlap an endpoint whose Close needs retry")
	assert.Equal(t, 1, countRecordedCall(recorder.Calls(), "player:start"))
}

func TestApplicationShutdownRetriesOnlyFailedPublicCleanupAfterReleasingLaterResources(t *testing.T) {
	recorder := &callRecorder{}
	preferences := tunnelservice.DefaultPublicAccessPreferences()
	core := &recordingPublicAccessCore{
		recorder: recorder,
		snapshot: tunnelservice.PublicAccessSnapshot{
			Preferences: preferences,
			Status: tunnelservice.PublicAccessStatus{
				State: tunnelservice.LifecycleReady, Generation: 1, PublicURL: "https://public.example",
			},
		},
		shutdownErrors: []error{errors.New("synthetic endpoint cleanup failure"), nil},
	}
	app := NewAppWithDependencies(t.Context(), AppDependencies{
		PublicAccess: core,
		Player: &recordingPlayerServer{recorder: recorder, info: domain.ServerInfo{
			URL: "http://127.0.0.1:3690", LocalURL: "http://127.0.0.1:3690", Port: 3690,
		}},
		Sessions: &recordingSessionService{recorder: recorder},
		Desktop:  &recordingDesktop{recorder: recorder},
		Events:   &recordingEventSink{recorder: recorder},
	})
	require.NoError(t, app.Start(t.Context()))
	recorder.Reset()

	first := app.Shutdown(t.Context())
	require.Error(t, first)
	assert.NotContains(t, first.Error(), "https://public.example")
	assert.Equal(t, []string{
		"public:shutdown", "player:stop", "session:shutdown", "desktop:close",
	}, recorder.Calls())

	require.NoError(t, app.Shutdown(t.Context()))
	assert.Equal(t, []string{
		"public:shutdown", "player:stop", "session:shutdown", "desktop:close", "public:shutdown",
	}, recorder.Calls())
	assert.Equal(t, 2, core.shutdowns)
	assert.Equal(t, "stopped", app.lifecyclePhase())
}

func TestActivePublicAccessMutationsDelegateAsProtectedReconfigureWithoutMixedRevision(t *testing.T) {
	recorder := &callRecorder{}
	events := &recordingEventSink{recorder: recorder}
	preferences := tunnelservice.DefaultPublicAccessPreferences()
	preferences.EnabledPreference = true
	preferences.Revision = 7
	ready7 := tunnelservice.PublicAccessSnapshot{
		Preferences: preferences, ProviderTokenPresence: tunnelservice.SecretPresent, PlayerPasswordPresence: tunnelservice.SecretPresent,
		Status: tunnelservice.PublicAccessStatus{State: tunnelservice.LifecycleReady, Generation: 3, SettingsRevision: 7, PublicURL: "https://before.example"},
	}
	preferences8 := preferences
	preferences8.ReservedDomain = "after.example"
	preferences8.Username = "friends"
	preferences8.Revision = 8
	ready8 := tunnelservice.PublicAccessSnapshot{
		Preferences: preferences8, ProviderTokenPresence: tunnelservice.SecretPresent, PlayerPasswordPresence: tunnelservice.SecretPresent,
		Status: tunnelservice.PublicAccessStatus{State: tunnelservice.LifecycleReady, Generation: 5, SettingsRevision: 8, PublicURL: "https://after.example"},
	}
	preferences9 := preferences8
	preferences9.Revision = 9
	ready9 := ready8
	ready9.Preferences = preferences9
	ready9.Status = tunnelservice.PublicAccessStatus{State: tunnelservice.LifecycleReady, Generation: 7, SettingsRevision: 9, PublicURL: "https://after.example"}
	preferences10 := preferences9
	preferences10.Revision = 10
	preferences10.ProviderTokenPresentHint = false
	disabled10 := tunnelservice.PublicAccessSnapshot{
		Preferences: preferences10, ProviderTokenPresence: tunnelservice.SecretAbsent, PlayerPasswordPresence: tunnelservice.SecretPresent,
		Status: tunnelservice.PublicAccessStatus{State: tunnelservice.LifecycleDisabled, Generation: 9, SettingsRevision: 10},
	}
	core := &recordingPublicAccessCore{
		recorder: recorder, snapshot: ready7,
		reconfigureResults: []tunnelservice.PublicAccessResult{
			{OK: true, Snapshot: ready8}, {OK: true, Snapshot: ready9}, {OK: true, Snapshot: disabled10},
		},
		start: tunnelservice.PublicAccessResult{
			Error: tunnelservice.ErrorCredentialMissing.SafeMessage(),
			Snapshot: tunnelservice.PublicAccessSnapshot{
				Preferences: preferences10, ProviderTokenPresence: tunnelservice.SecretAbsent, PlayerPasswordPresence: tunnelservice.SecretPresent,
				Status: tunnelservice.PublicAccessStatus{State: tunnelservice.LifecycleFailed, Generation: 10, SettingsRevision: 10, ErrorCategory: tunnelservice.ErrorCredentialMissing, ErrorMessage: tunnelservice.ErrorCredentialMissing.SafeMessage()},
			},
		},
	}
	app := NewAppWithDependencies(t.Context(), AppDependencies{PublicAccess: core, Events: events, PasswordEntropy: strings.NewReader(strings.Repeat("g", 32))})

	saved := app.SavePublicAccessSettings(SavePublicAccessSettingsPayload{
		ExpectedRevision: 7, EnabledPreference: true, ReservedDomain: "after.example", Username: "friends",
		ReplacementProviderToken: "synthetic-provider-rotation", ReplacementPlayerPassword: "synthetic-player-rotation",
	})
	require.True(t, saved.OK, saved.Error)
	assert.Equal(t, uint64(8), saved.Snapshot.Preferences.Revision)
	assert.Equal(t, uint64(8), saved.Snapshot.Status.SettingsRevision)
	assert.Equal(t, "https://after.example", saved.Snapshot.Status.PublicURL)
	require.Len(t, core.reconfigures, 1)
	assert.Equal(t, uint64(7), core.reconfigures[0].ExpectedRevision)
	assert.Equal(t, "after.example", core.reconfigures[0].Preferences.ReservedDomain)
	assert.Equal(t, "friends", core.reconfigures[0].Preferences.Username)
	assert.Positive(t, core.reconfigures[0].ProviderReplacementBytes)
	assert.Positive(t, core.reconfigures[0].PasswordReplacementBytes)
	assert.True(t, core.reconfigures[0].PersistVisibleOverrides)

	generated := app.GeneratePlayerPassword(PublicAccessCommandPayload{ExpectedRevision: 8})
	require.True(t, generated.OK, generated.Error)
	assert.NotEmpty(t, generated.GeneratedPassword)
	assert.Equal(t, uint64(9), generated.SettingsRevision)
	require.Len(t, core.reconfigures, 2)
	assert.Zero(t, core.reconfigures[1].ProviderReplacementBytes)
	assert.GreaterOrEqual(t, core.reconfigures[1].PasswordReplacementBytes, 16)
	assert.False(t, core.reconfigures[1].PersistVisibleOverrides)

	deleted := app.SavePublicAccessSettings(SavePublicAccessSettingsPayload{
		ExpectedRevision: 9, EnabledPreference: true, ReservedDomain: "after.example", Username: "friends", DeleteProviderToken: true,
	})
	require.True(t, deleted.OK, deleted.Error)
	assert.Equal(t, "absent", deleted.Snapshot.ProviderTokenPresence)
	assert.Equal(t, "stopped", deleted.Snapshot.Status.State)
	require.Len(t, core.reconfigures, 3)
	assert.True(t, core.reconfigures[2].DeleteProviderToken)
	assert.True(t, core.reconfigures[2].PersistVisibleOverrides)

	blocked := app.StartPublicAccess(PublicAccessCommandPayload{ExpectedRevision: 10})
	require.False(t, blocked.OK)
	assert.Equal(t, "credential_missing", blocked.Snapshot.Status.ErrorCategory)
	assert.Empty(t, blocked.Snapshot.Status.PublicURL)

	calls := recorder.Calls()
	assert.Less(t, slices.Index(calls, "public:reconfigure"), slices.Index(calls, "event:"+publicAccessStatusEvent))
}

func TestCopyPublicAccessCredentialsWritesNativeClipboardWithoutSecretResult(t *testing.T) {
	t.Parallel()

	preferences := tunnelservice.DefaultPublicAccessPreferences()
	preferences.Username = "wastelanders"
	settings := &fallbackMatrixSettings{preferences: preferences}
	secrets := testutil.NewFakeSecretStore()
	password := "synthetic-player-share-value"
	require.NoError(t, secrets.Replace(t.Context(), tunnelservice.PlayerBasicAuthPassword, []byte(password)))
	clipboard := &recordingClipboard{accept: true}
	app := NewAppWithDependencies(t.Context(), AppDependencies{
		PublicSettings: settings,
		PublicSecrets:  secrets,
		Clipboard:      clipboard,
	})

	result := app.CopyPublicAccessCredentials()
	require.True(t, result.OK, result.Error)
	assert.Equal(t, "Логин: wastelanders\nПароль: "+password, clipboard.text)
	assert.True(t, secrets.LastUseCleared())
	raw, err := json.Marshal(result)
	require.NoError(t, err)
	assert.NotContains(t, string(raw), password)
}

func TestCopyPublicAccessCredentialsReturnsSafeFailures(t *testing.T) {
	t.Parallel()

	password := "synthetic-player-share-value"
	for _, test := range []struct {
		name            string
		storeError      error
		clipboardAccept bool
	}{
		{name: "secure store locked", storeError: tunnelservice.ErrSecretStoreLocked, clipboardAccept: true},
		{name: "clipboard unavailable"},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			preferences := tunnelservice.DefaultPublicAccessPreferences()
			settings := &fallbackMatrixSettings{preferences: preferences}
			secrets := testutil.NewFakeSecretStore()
			require.NoError(t, secrets.Replace(t.Context(), tunnelservice.PlayerBasicAuthPassword, []byte(password)))
			secrets.UseError = test.storeError
			clipboard := &recordingClipboard{accept: test.clipboardAccept}
			app := NewAppWithDependencies(t.Context(), AppDependencies{
				PublicSettings: settings,
				PublicSecrets:  secrets,
				Clipboard:      clipboard,
			})

			result := app.CopyPublicAccessCredentials()
			require.False(t, result.OK)
			assert.NotEmpty(t, result.Error)
			assert.NotContains(t, result.Error, password)
			assert.Empty(t, clipboard.text)
		})
	}
}

func TestPartialPublicAccessMutationFailureUsesReconciledPresenceAndNeverRestartsMixedRevision(t *testing.T) {
	for _, test := range []struct {
		name             string
		providerPresence tunnelservice.SecretPresence
		passwordPresence tunnelservice.SecretPresence
		providerState    string
		passwordState    string
		category         tunnelservice.ErrorCategory
	}{
		{name: "second Keychain mutation fails", providerPresence: tunnelservice.SecretPresent, passwordPresence: tunnelservice.SecretAbsent, providerState: "present", passwordState: "absent", category: tunnelservice.ErrorSecretStoreDenied},
		{name: "settings commit fails after Keychain mutations", providerPresence: tunnelservice.SecretPresent, passwordPresence: tunnelservice.SecretPresent, providerState: "present", passwordState: "present", category: tunnelservice.ErrorSettingsCorrupt},
	} {
		t.Run(test.name, func(t *testing.T) {
			recorder := &callRecorder{}
			events := &recordingEventSink{recorder: recorder}
			preferences := tunnelservice.DefaultPublicAccessPreferences()
			preferences.Revision = 7
			failed := tunnelservice.PublicAccessSnapshot{
				Preferences: preferences, ProviderTokenPresence: test.providerPresence, PlayerPasswordPresence: test.passwordPresence,
				Status: tunnelservice.PublicAccessStatus{State: tunnelservice.LifecycleFailed, Generation: 5, SettingsRevision: 7, ErrorCategory: test.category, ErrorMessage: test.category.SafeMessage()},
			}
			core := &recordingPublicAccessCore{
				recorder: recorder,
				snapshot: tunnelservice.PublicAccessSnapshot{
					Preferences: preferences, ProviderTokenPresence: tunnelservice.SecretPresent, PlayerPasswordPresence: tunnelservice.SecretPresent,
					Status: tunnelservice.PublicAccessStatus{State: tunnelservice.LifecycleReady, Generation: 3, SettingsRevision: 7, PublicURL: "https://before.example"},
				},
				reconfigureResults: []tunnelservice.PublicAccessResult{{Error: test.category.SafeMessage(), Snapshot: failed}},
			}
			app := NewAppWithDependencies(t.Context(), AppDependencies{PublicAccess: core, Events: events})
			result := app.SavePublicAccessSettings(SavePublicAccessSettingsPayload{
				ExpectedRevision: 7, EnabledPreference: true, Username: "friends",
				ReplacementProviderToken: "synthetic-provider-rotation", ReplacementPlayerPassword: "synthetic-player-rotation",
			})
			require.False(t, result.OK)
			assert.Equal(t, test.category.SafeMessage(), result.Error)
			assert.Equal(t, uint64(7), result.Snapshot.Preferences.Revision)
			assert.Equal(t, uint64(7), result.Snapshot.Status.SettingsRevision)
			assert.Empty(t, result.Snapshot.Status.PublicURL)
			assert.Equal(t, test.providerState, result.Snapshot.ProviderTokenPresence)
			assert.Equal(t, test.passwordState, result.Snapshot.PlayerPasswordPresence)
			assert.Zero(t, core.starts)
			require.NotEmpty(t, events.Records())
			assert.Equal(t, result.Snapshot, events.Records()[len(events.Records())-1].Payload)
		})
	}
}

func TestPublicAccessCompositionUsesDirectExistingPlayerTarget(t *testing.T) {
	route := publicAccessCompositionRoute()
	assert.Equal(t, tunnelservice.PlayerUpstreamAddress, route.PlayerTarget)
	assert.Equal(t, "http://127.0.0.1:3690", route.UpstreamURL)
}

func TestPublicAccessEnvironmentOverrideCompositionIsDevelopmentOnlyAndNeverAutoStarts(t *testing.T) {
	settings := &fallbackMatrixSettings{preferences: tunnelservice.DefaultPublicAccessPreferences()}
	secrets := testutil.NewFakeSecretStore()
	lookupCalls := 0
	providerCanary := "generated-" + strings.Repeat("t", 32)
	passwordCanary := "generated-" + strings.Repeat("w", 16)
	lookup := func(name string) (string, bool) {
		lookupCalls++
		values := map[string]string{
			tunnelservice.DevelopmentNgrokAuthtokenEnvironment: providerCanary,
			tunnelservice.DevelopmentNgrokDomainEnvironment:    "override.example",
			tunnelservice.DevelopmentPlayerUsernameEnvironment: "override-players",
			tunnelservice.DevelopmentPlayerPasswordEnvironment: passwordCanary,
		}
		value, ok := values[name]
		return value, ok
	}

	developmentSettings, developmentSecrets := publicAccessStoresForProfile(settings, secrets, false, lookup)
	service := testutil.NewFakeTunnelService(testutil.NewFakeTunnelEndpoint("https://override.example"))
	ingresses := testutil.NewFakePublicIngressFactory()
	manager, err := tunnelservice.NewPublicAccessManager(tunnelservice.ManagerConfig{
		Settings: developmentSettings, Secrets: developmentSecrets, Tunnel: service,
		Ingress: ingresses, UpstreamURL: publicAccessCompositionRoute().UpstreamURL,
	})
	require.NoError(t, err)
	t.Cleanup(func() { assert.Zero(t, ingresses.ActiveIngresses()) })
	t.Cleanup(func() { require.NoError(t, manager.Shutdown(context.WithoutCancel(t.Context()))) })
	snapshot := manager.Initialize(t.Context())
	assert.Equal(t, "override.example", snapshot.Preferences.ReservedDomain)
	assert.Equal(t, "override-players", snapshot.Preferences.Username)
	assert.Equal(t, tunnelservice.SecretPresent, snapshot.ProviderTokenPresence)
	assert.Equal(t, tunnelservice.SecretPresent, snapshot.PlayerPasswordPresence)
	assert.Equal(t, tunnelservice.LifecycleDisabled, snapshot.Status.State)
	assert.Zero(t, service.StartCalls(), "environment loading must not auto-start public access")
	assert.Positive(t, lookupCalls)
	rawSnapshot, err := json.Marshal(snapshot)
	require.NoError(t, err)
	assert.NotContains(t, string(rawSnapshot), providerCanary)
	assert.NotContains(t, string(rawSnapshot), passwordCanary)
	underlyingProvider, err := secrets.Presence(t.Context(), tunnelservice.ProviderAccountToken)
	require.NoError(t, err)
	underlyingPassword, err := secrets.Presence(t.Context(), tunnelservice.PlayerBasicAuthPassword)
	require.NoError(t, err)
	assert.Equal(t, tunnelservice.SecretAbsent, underlyingProvider)
	assert.Equal(t, tunnelservice.SecretAbsent, underlyingPassword)

	app := NewAppWithDependencies(t.Context(), AppDependencies{
		PublicAccess: manager, PasswordEntropy: strings.NewReader(strings.Repeat("g", 32)),
	})
	generated := app.GeneratePlayerPassword(PublicAccessCommandPayload{ExpectedRevision: snapshot.Preferences.Revision})
	require.True(t, generated.OK, generated.Error)
	assert.NotEmpty(t, generated.GeneratedPassword)
	assert.Equal(t, "", settings.preferences.ReservedDomain, "Generate must not persist the environment domain")
	assert.Equal(t, "players", settings.preferences.Username, "Generate must not persist the environment username")
	assert.Equal(t, generated.SettingsRevision, settings.preferences.Revision)

	saved := app.SavePublicAccessSettings(SavePublicAccessSettingsPayload{
		ExpectedRevision: generated.SettingsRevision, ReservedDomain: "override.example", Username: "override-players",
	})
	require.True(t, saved.OK, saved.Error)
	assert.Equal(t, "override.example", settings.preferences.ReservedDomain)
	assert.Equal(t, "override-players", settings.preferences.Username)

	started := manager.Start(t.Context(), saved.Snapshot.Preferences.Revision)
	require.True(t, started.OK, started.Error)
	assert.Equal(t, tunnelservice.LifecycleReady, started.Snapshot.Status.State)
	assert.Equal(t, 1, service.StartCalls(), "only explicit Start may consume the override")
	underlyingProvider, err = secrets.Presence(t.Context(), tunnelservice.ProviderAccountToken)
	require.NoError(t, err)
	underlyingPassword, err = secrets.Presence(t.Context(), tunnelservice.PlayerBasicAuthPassword)
	require.NoError(t, err)
	assert.Equal(t, tunnelservice.SecretAbsent, underlyingProvider)
	assert.Equal(t, tunnelservice.SecretPresent, underlyingPassword)

	lookupCalls = 0
	productionSettings, productionSecrets := publicAccessStoresForProfile(settings, secrets, true, lookup)
	assert.Same(t, settings, productionSettings)
	assert.Same(t, secrets, productionSecrets)
	assert.Zero(t, lookupCalls, "packaged production must not consult the development environment")
}

type recordingAuthoringCoordination struct {
	recordingCoordinationService
	recorder      *callRecorder
	state         *domain.MasterCoordinationState
	result        *domain.FacilityOperationResult
	saves         []controlservice.AuthoringSaveRequest
	sceneRequests []controlservice.SceneResetRequest
	enqueue       func(controlservice.Effect)
}

func (service *recordingAuthoringCoordination) SaveAuthoring(
	_ context.Context,
	request controlservice.AuthoringSaveRequest,
) (*domain.MasterCoordinationState, *domain.FacilityOperationResult, error) {
	request.Candidate = domain.CloneSession(request.Candidate)
	service.saves = append(service.saves, request)
	service.recorder.Add("coordinator:save-authoring")
	if service.enqueue != nil && service.state != nil && service.result != nil && service.result.Changed {
		service.enqueue(controlservice.Effect{Master: domain.CloneMasterCoordinationState(service.state)})
	}
	return domain.CloneMasterCoordinationState(service.state), service.result, nil
}

func (service *recordingAuthoringCoordination) ResetScene(
	_ context.Context,
	request controlservice.SceneResetRequest,
) (*domain.MasterCoordinationState, *domain.FacilityOperationResult, error) {
	service.sceneRequests = append(service.sceneRequests, request)
	service.recorder.Add("coordinator:reset-scene")
	if service.enqueue != nil && service.state != nil && service.result != nil && service.result.Changed {
		service.enqueue(controlservice.Effect{Master: domain.CloneMasterCoordinationState(service.state)})
	}
	return domain.CloneMasterCoordinationState(service.state), service.result, nil
}

func newAuthoringAppForTest(t *testing.T, result *domain.FacilityOperationResult, state *domain.MasterCoordinationState) (*App, *recordingAuthoringCoordination, *recordingEventSink, *callRecorder) {
	t.Helper()
	recorder := &callRecorder{}
	coordination := &recordingAuthoringCoordination{
		recordingCoordinationService: recordingCoordinationService{state: &domain.MasterCoordinationState{Revision: 41}},
		recorder:                     recorder, state: state, result: result,
	}
	events := &recordingEventSink{recorder: recorder}
	router := &coordinationEffectRouter{}
	coordination.enqueue = router.Enqueue
	app := NewAppWithDependencies(t.Context(), AppDependencies{
		Coordination: coordination, CoordinationEvents: router, Events: events,
	})
	router.Bind(nil, app)
	return app, coordination, events, recorder
}

func TestSaveAuthoringPublishesCanonicalSessionBeforeCoordinationOnce(t *testing.T) {
	draft := facilityApprovalSessionForAppTest(7, "locked")
	draft.Terminals[0].Name = "Security MK II"
	canonical := domain.CloneSession(draft)
	app, coordination, events, recorder := newAuthoringAppForTest(t, &domain.FacilityOperationResult{
		OK: true, Changed: true, CorrelationID: "authoring-3", SessionRevision: 18,
		PreviousFacilityRevision: 7, ResultingFacilityRevision: 7, AuthoringRevision: 3, Session: &canonical,
	}, &domain.MasterCoordinationState{Revision: 42, FacilityRevision: new(uint64(7))})

	result := app.SaveAuthoring(AuthoringSavePayload{Session: &draft, ExpectedAuthoringRevision: 2, CorrelationID: "authoring-3"})

	require.True(t, result.OK, "SaveAuthoring() = %#v", result)
	require.True(t, result.Changed)
	require.Equal(t, uint64(3), result.AuthoringRevision)
	require.Equal(t, []string{"coordinator:save-authoring", "event:session-state", "event:coordination-state"}, recorder.Calls())
	require.Len(t, events.Records(), 2)
	require.Equal(t, []controlservice.AuthoringSaveRequest{{
		Candidate: draft, ExpectedAuthoringRevision: 2, CorrelationID: "authoring-3",
	}}, coordination.saves)
	require.Equal(t, string(sessionservice.SaveStateSaved), app.GetRuntimeStatus().SaveState)

	result.Session.Terminals[0].Name = "mutated"
	require.Equal(t, "Security MK II", canonical.Terminals[0].Name)
}

func TestSaveAuthoringReturnsStaleCanonicalSessionWithoutEvents(t *testing.T) {
	draft := facilityApprovalSessionForAppTest(7, "locked")
	canonical := facilityApprovalSessionForAppTest(7, "open")
	app, _, events, _ := newAuthoringAppForTest(t, &domain.FacilityOperationResult{
		CorrelationID: "authoring-stale", Failure: domain.FacilityFailureStaleRevision, SessionRevision: 18,
		PreviousFacilityRevision: 7, ResultingFacilityRevision: 7, AuthoringRevision: 4, Session: &canonical,
	}, &domain.MasterCoordinationState{Revision: 41, FacilityRevision: new(uint64(7))})

	result := app.SaveAuthoring(AuthoringSavePayload{Session: &draft, ExpectedAuthoringRevision: 2, CorrelationID: "authoring-stale"})

	require.False(t, result.OK)
	require.Equal(t, domain.FacilityFailureStaleRevision, result.Failure)
	require.Equal(t, uint64(4), result.AuthoringRevision, "a stale save must report the current authoring revision")
	require.NotNil(t, result.Session)
	require.Equal(t, "open", result.Session.Facility.Devices[0].CurrentStateID)
	require.Empty(t, events.Records())
	require.Equal(t, string(sessionservice.SaveStateFailed), app.GetRuntimeStatus().SaveState)

	missing := app.SaveAuthoring(AuthoringSavePayload{CorrelationID: "authoring-missing"})
	require.Equal(t, domain.FacilityFailureInvalidConfiguration, missing.Failure)
}

func TestSaveAuthoringPublishesASessionWithoutFacility(t *testing.T) {
	draft := facilityApprovalSessionForAppTest(0, "locked")
	draft.Facility = nil
	canonical := domain.CloneSession(draft)
	app, _, events, _ := newAuthoringAppForTest(t, &domain.FacilityOperationResult{
		OK: true, Changed: true, CorrelationID: "authoring-terminal", SessionRevision: 5, AuthoringRevision: 2,
		Session: &canonical,
	}, &domain.MasterCoordinationState{Revision: 42})

	result := app.SaveAuthoring(AuthoringSavePayload{Session: &draft, ExpectedAuthoringRevision: 1, CorrelationID: "authoring-terminal"})

	require.True(t, result.OK, "a terminal-only session must save: %#v", result)
	require.Len(t, events.Records(), 2)
}

// sessionStateEventsOf returns the session-state events a sink received.
func sessionStateEventsOf(t *testing.T, events *recordingEventSink) []SessionStateEvent {
	t.Helper()
	var published []SessionStateEvent
	for _, record := range events.Records() {
		if record.Name != sessionStateEvent {
			continue
		}
		event, ok := record.Payload.(SessionStateEvent)
		require.True(t, ok, "session-state payload %T", record.Payload)
		published = append(published, event)
	}
	return published
}

func TestSaveAuthoringFromTheOverseerPublishesNoAttribution(t *testing.T) {
	draft := facilityApprovalSessionForAppTest(7, "locked")
	draft.Terminals[0].Name = "Security MK II"
	canonical := domain.CloneSession(draft)
	app, _, events, _ := newAuthoringAppForTest(t, &domain.FacilityOperationResult{
		OK: true, Changed: true, CorrelationID: "authoring-3", SessionRevision: 18,
		PreviousFacilityRevision: 7, ResultingFacilityRevision: 7, AuthoringRevision: 3, Session: &canonical,
	}, &domain.MasterCoordinationState{Revision: 42, FacilityRevision: new(uint64(7))})

	result := app.SaveAuthoring(AuthoringSavePayload{Session: &draft, ExpectedAuthoringRevision: 2, CorrelationID: "authoring-3"})

	require.True(t, result.OK, "SaveAuthoring() = %#v", result)
	published := sessionStateEventsOf(t, events)
	require.Len(t, published, 1)
	require.Nil(t, published[0].AuthoringChange, "an Overseer save carries no attribution")
	encoded, err := json.Marshal(published[0])
	require.NoError(t, err)
	require.NotContains(t, string(encoded), "authoringChange", "the Overseer's event JSON is unchanged")
}

// An agent save is the Overseer's save: the same coordinator request, result,
// events in the same order, and save state. Only its session-state event
// names Claude as the actor, with the step label and both revisions.
func TestAgentAuthoringSaveIsTheOverseerSaveWithAnAttributedEvent(t *testing.T) {
	draft := facilityApprovalSessionForAppTest(7, "locked")
	draft.Terminals[0].Name = "Security MK II"
	canonical := domain.CloneSession(draft)
	saved := func() *domain.FacilityOperationResult {
		session := domain.CloneSession(canonical)
		return &domain.FacilityOperationResult{
			OK: true, Changed: true, CorrelationID: "authoring-3", SessionRevision: 18,
			PreviousFacilityRevision: 7, ResultingFacilityRevision: 7, AuthoringRevision: 3, Session: &session,
		}
	}
	state := &domain.MasterCoordinationState{Revision: 42, FacilityRevision: new(uint64(7))}
	overseerApp, overseerCoordination, overseerEvents, overseerRecorder := newAuthoringAppForTest(t, saved(), state)
	agentApp, agentCoordination, agentEvents, agentRecorder := newAuthoringAppForTest(t, saved(), state)
	payload := func() AuthoringSavePayload {
		session := domain.CloneSession(draft)
		return AuthoringSavePayload{Session: &session, ExpectedAuthoringRevision: 2, CorrelationID: "authoring-3"}
	}

	overseerResult := overseerApp.SaveAuthoring(payload())
	agentResult := agentApp.saveAuthoring(t.Context(), payload(), domain.FacilityChangeActorAgent, "Медотсек", nil)

	require.Equal(t, overseerResult, agentResult)
	require.Equal(t, overseerCoordination.saves, agentCoordination.saves)
	require.Equal(t, overseerRecorder.Calls(), agentRecorder.Calls())
	require.Equal(t, overseerApp.GetRuntimeStatus().SaveState, agentApp.GetRuntimeStatus().SaveState)
	overseerPublished, agentPublished := sessionStateEventsOf(t, overseerEvents), sessionStateEventsOf(t, agentEvents)
	require.Len(t, agentPublished, 1)
	require.Equal(t, &AuthoringChangeAttribution{
		Actor: domain.FacilityChangeActorAgent, Label: "Медотсек", PreviousAuthoringRevision: 2, AuthoringRevision: 3,
	}, agentPublished[0].AuthoringChange)
	agentPublished[0].AuthoringChange = nil
	require.Equal(t, overseerPublished, agentPublished, "apart from the attribution the events are identical")
}

func TestRefusedAgentAuthoringSavePublishesNothing(t *testing.T) {
	draft := facilityApprovalSessionForAppTest(7, "locked")
	canonical := facilityApprovalSessionForAppTest(7, "open")
	app, _, events, _ := newAuthoringAppForTest(t, &domain.FacilityOperationResult{
		CorrelationID: "authoring-stale", Failure: domain.FacilityFailureStaleRevision, SessionRevision: 18,
		PreviousFacilityRevision: 7, ResultingFacilityRevision: 7, AuthoringRevision: 4, Session: &canonical,
	}, &domain.MasterCoordinationState{Revision: 41, FacilityRevision: new(uint64(7))})

	result := app.saveAuthoring(t.Context(), AuthoringSavePayload{
		Session: &draft, ExpectedAuthoringRevision: 2, CorrelationID: "authoring-stale",
	}, domain.FacilityChangeActorAgent, "Шаг", nil)

	require.False(t, result.OK)
	require.Equal(t, domain.FacilityFailureStaleRevision, result.Failure)
	require.Empty(t, events.Records())
}

func TestResetScenePublishesOnceAndRejectsABlankCorrelation(t *testing.T) {
	canonical := facilityApprovalSessionForAppTest(8, "locked")
	app, coordination, events, recorder := newAuthoringAppForTest(t, &domain.FacilityOperationResult{
		OK: true, Changed: true, CorrelationID: "scene-1", SessionRevision: 19,
		PreviousFacilityRevision: 7, ResultingFacilityRevision: 8, AuthoringRevision: 3,
		ResetCommands: []domain.CommandReference{{TerminalID: "terminal-security", CommandID: "open-door"}},
		Session:       &canonical,
	}, &domain.MasterCoordinationState{Revision: 42, FacilityRevision: new(uint64(8))})

	result := app.ResetScene(SceneResetPayload{ExpectedSessionRevision: 18, ExpectedFacilityRevision: 7, CorrelationID: "scene-1"})

	require.True(t, result.OK, "ResetScene() = %#v", result)
	require.Equal(t, []domain.CommandReference{{TerminalID: "terminal-security", CommandID: "open-door"}}, result.ResetCommands)
	require.Equal(t, []string{"coordinator:reset-scene", "event:session-state", "event:coordination-state"}, recorder.Calls())
	require.Len(t, events.Records(), 2)
	require.Equal(t, []controlservice.SceneResetRequest{{
		ExpectedSessionRevision: 18, ExpectedFacilityRevision: 7, CorrelationID: "scene-1",
		Actor: domain.FacilityChangeActorOverseer,
	}}, coordination.sceneRequests)

	blank := app.ResetScene(SceneResetPayload{ExpectedSessionRevision: 18, CorrelationID: " "})
	require.Equal(t, domain.FacilityFailureInvalidConfiguration, blank.Failure)
	require.Len(t, coordination.sceneRequests, 1, "a blank correlation must never reach the coordinator")
}

// TestResetSceneHelperPassesItsActor covers FR-058 for scene resets: the
// helper behind ResetScene hands its actor to the coordinator, which records
// it on every feed entry.
func TestResetSceneHelperPassesItsActor(t *testing.T) {
	canonical := facilityApprovalSessionForAppTest(8, "locked")
	app, coordination, _, _ := newAuthoringAppForTest(t, &domain.FacilityOperationResult{
		OK: true, Changed: true, CorrelationID: "scene-agent", SessionRevision: 19,
		PreviousFacilityRevision: 7, ResultingFacilityRevision: 8, AuthoringRevision: 3, Session: &canonical,
	}, &domain.MasterCoordinationState{Revision: 42, FacilityRevision: new(uint64(8))})

	result := app.resetScene(t.Context(), SceneResetPayload{
		ExpectedSessionRevision: 18, ExpectedFacilityRevision: 7, CorrelationID: "scene-agent",
	}, domain.FacilityChangeActorAgent, anyDocument)

	require.True(t, result.OK, "resetScene() = %#v", result)
	require.Equal(t, []controlservice.SceneResetRequest{{
		ExpectedSessionRevision: 18, ExpectedFacilityRevision: 7, CorrelationID: "scene-agent",
		Actor: domain.FacilityChangeActorAgent,
	}}, coordination.sceneRequests)
}

// openAuthoringSessionForAppTest opens one real session service over a fake
// file system seeded with the session.
func openAuthoringSessionForAppTest(t *testing.T, session domain.Session) *sessionservice.Service {
	t.Helper()
	const target = "/Campaigns/authoring-adapter.json"
	raw, err := domain.EncodeSession(session)
	require.NoError(t, err)
	fileSystem := testutil.NewFakeFileSystem()
	fileSystem.SeedFile(target, raw)
	sessions := sessionservice.NewService(
		sessionservice.NewStorage(fileSystem),
		&testutil.FakeDialog{OpenResult: target},
		sessionservice.Locations{DocumentsDefault: "/Campaigns"},
	)
	t.Cleanup(func() { _ = sessions.Shutdown(context.WithoutCancel(t.Context())) })
	require.True(t, sessions.Open(t.Context()).OK)
	return sessions
}

func TestDescribePresentationExplainsTheActiveSessionAndRejectsOlderEdits(t *testing.T) {
	t.Parallel()

	session := facilityApprovalSessionForAppTest(7, "locked")
	sessions := openAuthoringSessionForAppTest(t, session)
	app := NewAppWithDependencies(t.Context(), AppDependencies{Sessions: sessions})
	active := sessions.Snapshot()

	result := app.DescribePresentation(PresentationPayload{ExpectedAuthoringRevision: active.AuthoringRevision})

	require.True(t, result.OK, "DescribePresentation() = %#v", result)
	require.Equal(t, active.AuthoringRevision, result.AuthoringRevision)
	require.Equal(t, uint64(7), result.FacilityRevision)
	require.Empty(t, cmp.Diff(liveservice.ExplainSession(*active.Session), result.Terminals, cmpopts.EquateEmpty()))

	stale := app.DescribePresentation(PresentationPayload{ExpectedAuthoringRevision: active.AuthoringRevision + 1})
	require.False(t, stale.OK)
	require.Equal(t, domain.FacilityFailureStaleRevision, stale.Failure)
	require.Equal(t, active.AuthoringRevision, stale.AuthoringRevision)
	require.Empty(t, stale.Terminals)
}

func TestAppPreviewFacilityRejectsAnOlderAuthoringRevisionWithoutTheCoordinator(t *testing.T) {
	t.Parallel()

	sessions := openAuthoringSessionForAppTest(t, facilityApprovalSessionForAppTest(7, "locked"))
	coordination := &recordingFacilityOperationsCoordination{}
	app := NewAppWithDependencies(t.Context(), AppDependencies{Sessions: sessions, Coordination: coordination})

	result := app.PreviewFacility(FacilityPreviewPayload{
		ExpectedFacilityRevision: 7, ExpectedAuthoringRevision: sessions.Snapshot().AuthoringRevision + 1,
		TerminalID:  "terminal-security",
		DeviceState: &domain.FacilityDeviceStatePreview{DeviceID: "security-door", StateID: "open"},
	})

	require.False(t, result.OK)
	require.Equal(t, domain.FacilityFailureStaleRevision, result.Failure)
	require.Empty(t, coordination.previewRequests, "a preview of older edits must not reach the coordinator")
}

func TestSessionCommandStateStoreForwardsAuthoringSaveAndSceneReset(t *testing.T) {
	t.Parallel()

	initial := facilityApprovalSessionForAppTest(7, "open")
	sessions := openAuthoringSessionForAppTest(t, initial)
	store := &sessionCommandStateStore{service: sessions}
	candidate := domain.CloneSession(initial)
	candidate.Facility.Devices[0].Name = "Security door MK II"

	saved := store.SaveAuthoring(t.Context(), controlservice.AuthoringSaveRequest{
		Candidate: candidate, ExpectedAuthoringRevision: 1, CorrelationID: "adapter-authoring",
	})
	require.True(t, saved.OK, "SaveAuthoring() = %#v", saved)
	require.Equal(t, uint64(2), saved.AuthoringRevision)
	require.Equal(t, "Security door MK II", saved.Session.Facility.Devices[0].Name)

	reset := store.ResetScene(t.Context(), controlservice.SceneResetRequest{
		ExpectedSessionRevision: saved.SessionRevision, ExpectedFacilityRevision: saved.ResultingFacilityRevision,
		CorrelationID: "adapter-scene",
	})
	require.True(t, reset.OK, "ResetScene() = %#v", reset)
	require.True(t, reset.Changed)
	require.Equal(t, "locked", reset.Session.Facility.Devices[0].CurrentStateID)
	require.Equal(t, uint64(2), reset.AuthoringRevision, "a scene reset never advances the authoring revision")
}

func TestAppCheckSessionWithoutAnOpenSession(t *testing.T) {
	t.Parallel()

	t.Run("no session service", func(t *testing.T) {
		t.Parallel()

		app := NewAppWithDependencies(t.Context(), AppDependencies{})

		require.Equal(t, SessionCheckResult{}, app.CheckSession())
	})

	t.Run("nothing opened", func(t *testing.T) {
		t.Parallel()

		sessions := sessionservice.NewService(
			sessionservice.NewStorage(testutil.NewFakeFileSystem()),
			&testutil.FakeDialog{},
			sessionservice.Locations{DocumentsDefault: "/Campaigns"},
		)
		t.Cleanup(func() { shutdownSessionsForAppTest(t, sessions) })
		app := NewAppWithDependencies(t.Context(), AppDependencies{Sessions: sessions})

		require.Equal(t, SessionCheckResult{}, app.CheckSession())
	})
}

func TestAppCheckSessionReportsNoProblemsForTheDemo(t *testing.T) {
	t.Parallel()

	app, sessions := openCheckedSessionForAppTest(t, demoSessionForAppTest(t), true)
	active := sessions.Snapshot()
	rawPlayers, err := os.ReadFile("sessions/demo-players.json")
	require.NoError(t, err)
	players, err := domain.DecodePlayerConfig(rawPlayers)
	require.NoError(t, err)

	result := app.CheckSession()

	require.True(t, result.OK, "CheckSession() = %#v", result)
	require.Equal(t, active.SavedRevision, result.SessionRevision)
	require.Equal(t, active.AuthoringRevision, result.AuthoringRevision)
	require.Empty(t, result.Problems, "the demo must have no problems (SC-010)")
	for _, note := range result.Notes {
		require.Equal(t, domain.FindingSeverityNote, note.Severity)
	}
	want := domain.CheckSession(*active.Session, &players, true)
	require.Empty(t, cmp.Diff(want, slices.Concat(result.Problems, result.Notes), cmpopts.EquateEmpty()),
		"CheckSession() must check the canonical session and loaded roster (-want +got)")
}

func TestAppCheckSessionReportsASeededProblem(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name        string
		seed        func(*domain.Session)
		loadPlayers bool
		want        domain.SessionFinding
	}{
		{
			name: "blocking condition without recovery",
			seed: func(session *domain.Session) {
				session.Facility.Conditions = append(session.Facility.Conditions, domain.DiagnosticCondition{
					ID: "console-locked", Name: "Пульт заблокирован",
					Category: domain.DiagnosticConditionCategoryAuthorizationCorrupted,
					Terminal: &domain.DiagnosticTerminalScope{TerminalID: "t_demo1"},
					Effects: []domain.DiagnosticEffect{{
						CapabilityBlock: &domain.CapabilityBlockEffect{Capability: domain.FacilityCapabilityExecuteCommand},
					}},
				})
			},
			loadPlayers: true,
			want: domain.SessionFinding{
				Kind: domain.FindingKindUnrecoverableBlock, Severity: domain.FindingSeverityProblem,
				TerminalID: "t_demo1", ConditionID: "console-locked",
			},
		},
		{
			name:        "player config not loaded",
			loadPlayers: false,
			want: domain.SessionFinding{
				Kind: domain.FindingKindPlayerConfigMissing, Severity: domain.FindingSeverityProblem,
			},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			session := demoSessionForAppTest(t)
			if test.seed != nil {
				test.seed(&session)
			}
			app, _ := openCheckedSessionForAppTest(t, session, test.loadPlayers)

			result := app.CheckSession()

			require.True(t, result.OK, "CheckSession() = %#v", result)
			require.Empty(t, cmp.Diff([]domain.SessionFinding{test.want}, result.Problems,
				cmpopts.IgnoreFields(domain.SessionFinding{}, "Message")), "CheckSession() problems (-want +got)")
			require.NotEmpty(t, result.Problems[0].Message)
		})
	}
}

// FR-047, US7/AC2: a player configuration that does not load because of its
// characters is reported as not loaded, and each invalid character is named.
func TestAppCheckSessionNamesTheCharactersThatKeepThePlayerConfigFromLoading(t *testing.T) {
	t.Parallel()
	rawPlayers := []byte(`{"version":1,"name":"Группа 1","roster":[` +
		`{"id":"c-spock","name":"Спок","intelligence":11,"hackerPerkAvailable":true},` +
		`{"id":"c-ok","name":"Пайпер","intelligence":6,"hackerPerkAvailable":false},` +
		`{"id":"c-blank","name":"  ","intelligence":5,"hackerPerkAvailable":false}]}`)
	app, _ := openCheckedSessionWithPlayersForAppTest(t, demoSessionForAppTest(t), rawPlayers, false)

	result := app.CheckSession()

	require.True(t, result.OK, "CheckSession() = %#v", result)
	require.Empty(t, cmp.Diff([]domain.SessionFinding{
		{Kind: domain.FindingKindPlayerConfigMissing, Severity: domain.FindingSeverityProblem},
		{Kind: domain.FindingKindCharacterField, Severity: domain.FindingSeverityProblem, CharacterID: "c-blank"},
		{Kind: domain.FindingKindCharacterField, Severity: domain.FindingSeverityProblem, CharacterID: "c-spock"},
	}, result.Problems, cmpopts.IgnoreFields(domain.SessionFinding{}, "Message")), "CheckSession() problems (-want +got)")
	require.Contains(t, result.Problems[2].Message, "интеллект 11 вне диапазона 1–10")
}

// The Overseer's session and player-configuration commands hold
// coordinationCommandMu while their native file dialog is open. A session
// check, the agent's get_session_overview and check_session among its
// callers, answers meanwhile with the current report instead of waiting for
// the GM to close the dialog (research R10, plan: Performance Goals).
func TestAppCheckSessionAnswersWhileAFileDialogIsOpen(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		command func(*App) bool
	}{
		{name: "open session", command: func(app *App) bool { return app.OpenSession().Canceled }},
		{name: "new session", command: func(app *App) bool { return app.NewSession().Canceled }},
		{name: "open player config", command: func(app *App) bool { return app.OpenPlayerConfig().Canceled }},
		{name: "new player config", command: func(app *App) bool { return app.NewPlayerConfig().Canceled }},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			dialog := newHeldDialogForAppTest()
			app, _ := newDialogCheckAppForTest(t, dialog, dialog, nil)
			// Registered last, so the dialog closes before the services
			// shut down.
			t.Cleanup(dialog.close)
			want := app.CheckSession()
			require.True(t, want.OK, "CheckSession() = %#v", want)

			canceled := make(chan bool, 1)
			go func() { canceled <- test.command(app) }()
			dialog.awaitOpen(t)

			require.Equal(t, want, checkSessionWithinForAppTest(t, app),
				"the check must report the open session while the dialog is open")
			dialog.close()
			require.True(t, <-canceled, "the closed dialog cancels the command")
		})
	}
}

// The Overseer's «Предпросмотр» and the agent's preview_terminal and
// inspect_dependencies read through App.DescribePresentation,
// App.PreviewFacility, and App.InspectFacilityDependencies. Like the session
// check, they answer while an Overseer file dialog holds
// coordinationCommandMu, with the answer they give without it (plan:
// Performance Goals, T139).
func TestAppFacilityReadsAnswerWhileAFileDialogIsOpen(t *testing.T) {
	t.Parallel()
	dialog := newHeldDialogForAppTest()
	app, sessions := newDialogCheckAppForTest(t, dialog, dialog, nil)
	// Registered last, so the dialog closes before the services shut down.
	t.Cleanup(dialog.close)
	active := sessions.Snapshot()
	facilityRevision := active.Session.Facility.Revision
	reads := []struct {
		name string
		read func() any
	}{
		{name: "DescribePresentation", read: func() any {
			return app.DescribePresentation(PresentationPayload{ExpectedAuthoringRevision: active.AuthoringRevision})
		}},
		{name: "PreviewFacility", read: func() any {
			return app.PreviewFacility(FacilityPreviewPayload{
				ExpectedFacilityRevision: facilityRevision, ExpectedAuthoringRevision: active.AuthoringRevision,
				TerminalID: "t_demo1", DeviceState: &domain.FacilityDeviceStatePreview{DeviceID: "vault-door-main", StateID: "open"},
			})
		}},
		{name: "InspectFacilityDependencies", read: func() any {
			return app.InspectFacilityDependencies(FacilityDependencyInspectionPayload{
				Target:                  &domain.FacilityEntityReference{Kind: domain.FacilityEntityKindDevice, EntityID: "vault-door-main"},
				ExpectedSessionRevision: active.SavedRevision, ExpectedFacilityRevision: facilityRevision,
			})
		}},
	}
	want := make([]any, len(reads))
	for index, read := range reads {
		want[index] = read.read()
	}
	require.True(t, want[0].(PresentationResult).OK, "DescribePresentation() = %#v", want[0])
	require.True(t, want[2].(FacilityDependencyInspectionResult).OK, "InspectFacilityDependencies() = %#v", want[2])

	canceled := make(chan bool, 1)
	go func() { canceled <- app.OpenSession().Canceled }()
	dialog.awaitOpen(t)

	for index, read := range reads {
		answered := make(chan any, 1)
		go func() { answered <- read.read() }()
		var got any
		select {
		case got = <-answered:
		case <-time.After(5 * time.Second):
		}
		require.NotNil(t, got, "%s waited for the command holding the file dialog", read.name)
		require.Empty(t, cmp.Diff(want[index], got, cmpopts.EquateEmpty()),
			"%s must read the open session while the dialog is open (-want +got)", read.name)
	}
	dialog.close()
	require.True(t, <-canceled, "the closed dialog cancels the command")
}

// A session check never pairs a session with the player configuration of
// another: when a session command has opened its session but not yet
// cleared the coordinator's player configuration, the check waits for the
// command to end, which takes no dialog any more.
func TestAppCheckSessionWaitsForACommandBetweenItsSessionAndCoordinatorSteps(t *testing.T) {
	t.Parallel()
	coordination := &heldPlayerConfigClearForAppTest{
		clearing: make(chan struct{}, 1), release: make(chan struct{}),
	}
	app, sessions := newDialogCheckAppForTest(t,
		&testutil.FakeDialog{OpenResult: dialogCheckSecondSessionPath}, &testutil.FakeDialog{}, coordination)
	release := sync.OnceFunc(func() { close(coordination.release) })
	t.Cleanup(release)
	coordination.held.Store(true)

	opened := make(chan sessionservice.SessionResult, 1)
	go func() { opened <- app.OpenSession() }()
	cleared := false
	select {
	case <-coordination.clearing:
		cleared = true
	case <-time.After(5 * time.Second):
	}
	require.True(t, cleared, "OpenSession() never cleared the player configuration")
	checked := make(chan SessionCheckResult, 1)
	go func() { checked <- app.CheckSession() }()
	var early *SessionCheckResult
	select {
	case got := <-checked:
		early = &got
	case <-time.After(50 * time.Millisecond):
	}
	require.Nil(t, early, "CheckSession() answered before the command cleared the old player configuration")
	release()

	require.True(t, (<-opened).OK)
	active := sessions.Snapshot()
	require.Equal(t, dialogCheckSecondSessionPath, active.Path)
	got := <-checked
	require.True(t, got.OK, "CheckSession() = %#v", got)
	require.Equal(t, active.SavedRevision, got.SessionRevision)
	require.Equal(t, active.AuthoringRevision, got.AuthoringRevision)
	require.Empty(t, cmp.Diff(domain.CheckSession(*active.Session, nil, false), slices.Concat(got.Problems, got.Notes),
		cmpopts.EquateEmpty()), "the check must read the new session without the old roster (-want +got)")
}

// heldFacilityPreviewForAppTest is the coordinator whose next PreviewFacility,
// once previewHeld is set, and every ReplaceFacility, once replaceHeld is
// set, report that they started and wait for their release. The held
// preview also reports when its read is done.
type heldFacilityPreviewForAppTest struct {
	*controlservice.Service
	previewHeld    atomic.Bool
	previewing     chan struct{}
	releasePreview chan struct{}
	previewed      chan struct{}
	replaceHeld    atomic.Bool
	replacing      chan struct{}
	releaseReplace chan struct{}
}

func newHeldFacilityPreviewForAppTest(coordinator *controlservice.Service) *heldFacilityPreviewForAppTest {
	return &heldFacilityPreviewForAppTest{
		Service:    coordinator,
		previewing: make(chan struct{}, 1), releasePreview: make(chan struct{}), previewed: make(chan struct{}, 1),
		replacing: make(chan struct{}, 1), releaseReplace: make(chan struct{}),
	}
}

func (coordination *heldFacilityPreviewForAppTest) PreviewFacility(
	ctx context.Context, preview domain.FacilityPreview,
) controlservice.FacilityPreviewResult {
	if !coordination.previewHeld.CompareAndSwap(true, false) {
		return coordination.Service.PreviewFacility(ctx, preview)
	}
	coordination.previewing <- struct{}{}
	<-coordination.releasePreview
	result := coordination.Service.PreviewFacility(ctx, preview)
	coordination.previewed <- struct{}{}
	return result
}

func (coordination *heldFacilityPreviewForAppTest) ReplaceFacility(facility *domain.Facility) (*domain.MasterCoordinationState, error) {
	if coordination.replaceHeld.Load() {
		coordination.replacing <- struct{}{}
		<-coordination.releaseReplace
	}
	return coordination.Service.ReplaceFacility(facility)
}

// awaitSignalForAppTest waits a few seconds for signal and fails the test
// when it does not arrive.
func awaitSignalForAppTest(t *testing.T, signal <-chan struct{}, what string) {
	t.Helper()
	arrived := false
	select {
	case <-signal:
		arrived = true
	case <-time.After(5 * time.Second):
	}
	require.True(t, arrived, "%s never happened", what)
}

// TestAppPreviewFacilityWaitsForACommandBetweenItsSessionAndCoordinatorSteps
// covers the read App.PreviewFacility makes while a session command opens a
// copy of the session: the copy shares the facility revision, and the
// command opens the copy before it installs the copy's facility. A preview
// whose session step read the first session and whose coordinator step ran
// in between must not pair the copy's terminal with the first session's
// facility: it waits for the command and refuses the expected authoring
// revision of the first session as stale.
func TestAppPreviewFacilityWaitsForACommandBetweenItsSessionAndCoordinatorSteps(t *testing.T) {
	t.Parallel()
	rawSession, err := os.ReadFile("sessions/demo.json")
	require.NoError(t, err)
	fileSystem := testutil.NewFakeFileSystem()
	fileSystem.SeedFile(dialogCheckSessionPath, rawSession)
	fileSystem.SeedFile(dialogCheckSecondSessionPath, rawSession)
	sessions := sessionservice.NewService(
		sessionservice.NewStorage(fileSystem), &testutil.FakeDialog{}, sessionservice.Locations{DocumentsDefault: "/Campaigns"},
	)
	t.Cleanup(func() { shutdownSessionsForAppTest(t, sessions) })
	configs := playerconfigservice.NewService(playerconfigservice.NewStorage(fileSystem), &testutil.FakeDialog{}, "/Campaigns")
	live := liveservice.New(nil, nil)
	store := &sessionCommandStateStore{service: sessions}
	coordinator := controlservice.New(controlservice.Config{
		Runtime: live, Terminals: live, TrustedHack: live, RosterStore: configs,
		CommandStateStore: store, FacilityStore: store, AuthoringStore: store, TerminalGroupStore: store,
		TerminalCatalog: sessions,
	})
	t.Cleanup(coordinator.Shutdown)
	coordination := newHeldFacilityPreviewForAppTest(coordinator)
	app := NewAppWithDependencies(t.Context(), AppDependencies{
		Sessions: sessions, PlayerConfigs: configs, Coordination: coordination,
	})
	opened := app.OpenSessionAt(dialogCheckSessionPath, 0)
	require.True(t, opened.OK, "OpenSessionAt() = %#v", opened)
	first := sessions.Snapshot()
	payload := FacilityPreviewPayload{
		ExpectedFacilityRevision: first.Session.Facility.Revision, ExpectedAuthoringRevision: first.AuthoringRevision,
		TerminalID:  "t_demo1",
		DeviceState: &domain.FacilityDeviceStatePreview{DeviceID: "vault-door-main", StateID: "open"},
	}
	releasePreview := sync.OnceFunc(func() { close(coordination.releasePreview) })
	t.Cleanup(releasePreview)
	releaseReplace := sync.OnceFunc(func() { close(coordination.releaseReplace) })
	t.Cleanup(releaseReplace)

	coordination.previewHeld.Store(true)
	previewed := make(chan FacilityPreviewResult, 1)
	go func() { previewed <- app.PreviewFacility(payload) }()
	awaitSignalForAppTest(t, coordination.previewing, "the preview's coordinator step")
	coordination.replaceHeld.Store(true)
	copied := make(chan sessionservice.SessionResult, 1)
	go func() { copied <- app.OpenSessionAt(dialogCheckSecondSessionPath, first.AuthoringRevision) }()
	awaitSignalForAppTest(t, coordination.replacing, "the copy's facility installation")
	releasePreview()
	awaitSignalForAppTest(t, coordination.previewed, "the preview's read of the copy's terminal")
	releaseReplace()

	require.True(t, (<-copied).OK)
	got := <-previewed
	assert.False(t, got.OK, "PreviewFacility() = %#v", got)
	assert.Equal(t, domain.FacilityFailureStaleRevision, got.Failure, "the first session's revision is stale once the copy is open")
}

const (
	dialogCheckSessionPath       = "/Campaigns/demo.json"
	dialogCheckSecondSessionPath = "/Campaigns/second.json"
)

// newDialogCheckAppForTest opens the demo session through an App wired to
// real session, player-configuration, and coordination services with the
// given file dialogs, over a fake file system that also holds a second copy
// of the demo and the demo roster, and loads that roster. A non-nil
// coordination wraps the coordinator.
func newDialogCheckAppForTest(
	t *testing.T,
	sessionDialog sessionservice.Dialog,
	configDialog playerconfigservice.Dialog,
	coordination *heldPlayerConfigClearForAppTest,
) (*App, *sessionservice.Service) {
	t.Helper()
	rawSession, err := os.ReadFile("sessions/demo.json")
	require.NoError(t, err)
	rawPlayers, err := os.ReadFile("sessions/demo-players.json")
	require.NoError(t, err)
	fileSystem := testutil.NewFakeFileSystem()
	fileSystem.SeedFile(dialogCheckSessionPath, rawSession)
	fileSystem.SeedFile(dialogCheckSecondSessionPath, rawSession)
	fileSystem.SeedFile("/Campaigns/demo-players.json", rawPlayers)

	sessions := sessionservice.NewService(
		sessionservice.NewStorage(fileSystem), sessionDialog, sessionservice.Locations{DocumentsDefault: "/Campaigns"},
	)
	t.Cleanup(func() { shutdownSessionsForAppTest(t, sessions) })
	configs := playerconfigservice.NewService(playerconfigservice.NewStorage(fileSystem), configDialog, "/Campaigns")
	coordinator := controlservice.New(controlservice.Config{RosterStore: configs})
	t.Cleanup(coordinator.Shutdown)
	var service CoordinationService = coordinator
	if coordination != nil {
		coordination.Service = coordinator
		service = coordination
	}
	app := NewAppWithDependencies(t.Context(), AppDependencies{
		Sessions: sessions, PlayerConfigs: configs, Coordination: service,
	})

	opened := app.OpenSessionAt(dialogCheckSessionPath, 0)
	require.True(t, opened.OK, "OpenSessionAt() = %#v", opened)
	loaded := app.LoadReferencedPlayerConfig()
	require.True(t, loaded.OK, "LoadReferencedPlayerConfig() = %#v", loaded)
	return app, sessions
}

// checkSessionWithinForAppTest runs App.CheckSession and fails the test
// when it does not answer within a few seconds.
func checkSessionWithinForAppTest(t *testing.T, app *App) SessionCheckResult {
	t.Helper()
	checked := make(chan SessionCheckResult, 1)
	go func() { checked <- app.CheckSession() }()
	var result SessionCheckResult
	answered := false
	select {
	case result = <-checked:
		answered = true
	case <-time.After(5 * time.Second):
	}
	require.True(t, answered, "CheckSession() waited for the command holding the file dialog")
	return result
}

// heldDialogForAppTest is a native file dialog the GM keeps open: each
// dialog reports that it opened and stays open until close, which cancels
// it.
type heldDialogForAppTest struct {
	opened chan struct{}
	closed chan struct{}
	close  func()
}

func newHeldDialogForAppTest() *heldDialogForAppTest {
	dialog := &heldDialogForAppTest{opened: make(chan struct{}, 1), closed: make(chan struct{})}
	dialog.close = sync.OnceFunc(func() { close(dialog.closed) })
	return dialog
}

func (dialog *heldDialogForAppTest) OpenFile(string) (string, error) {
	dialog.opened <- struct{}{}
	<-dialog.closed
	return "", nil
}

func (dialog *heldDialogForAppTest) SaveFile(path string) (string, error) {
	return dialog.OpenFile(path)
}

// awaitOpen waits until a dialog is open.
func (dialog *heldDialogForAppTest) awaitOpen(t *testing.T) {
	t.Helper()
	opened := false
	select {
	case <-dialog.opened:
		opened = true
	case <-time.After(5 * time.Second):
	}
	require.True(t, opened, "the command opened no dialog")
}

// heldPlayerConfigClearForAppTest is the coordinator whose ClearPlayerConfig,
// once held is set, waits for release: a session command that opened its
// session then waits there before it clears the previous session's player
// configuration.
type heldPlayerConfigClearForAppTest struct {
	*controlservice.Service
	held     atomic.Bool
	clearing chan struct{}
	release  chan struct{}
}

func (coordination *heldPlayerConfigClearForAppTest) ClearPlayerConfig() (*domain.MasterCoordinationState, error) {
	if coordination.held.Load() {
		coordination.clearing <- struct{}{}
		<-coordination.release
	}
	return coordination.Service.ClearPlayerConfig()
}

func demoSessionForAppTest(t *testing.T) domain.Session {
	t.Helper()
	raw, err := os.ReadFile("sessions/demo.json")
	require.NoError(t, err)
	session, err := domain.DecodeSession(raw)
	require.NoError(t, err)
	return session
}

// openCheckedSessionForAppTest opens session through an App wired to real
// session, player configuration, and coordination services over a fake file
// system that holds the demo roster at the session's reference. It loads that
// roster when loadPlayers is set.
func openCheckedSessionForAppTest(t *testing.T, session domain.Session, loadPlayers bool) (*App, *sessionservice.Service) {
	t.Helper()
	rawPlayers, err := os.ReadFile("sessions/demo-players.json")
	require.NoError(t, err)
	return openCheckedSessionWithPlayersForAppTest(t, session, rawPlayers, loadPlayers)
}

// openCheckedSessionWithPlayersForAppTest is openCheckedSessionForAppTest
// with rawPlayers as the linked player configuration file.
func openCheckedSessionWithPlayersForAppTest(
	t *testing.T, session domain.Session, rawPlayers []byte, loadPlayers bool,
) (*App, *sessionservice.Service) {
	t.Helper()
	const target = "/Campaigns/demo.json"
	rawSession, err := domain.EncodeSession(session)
	require.NoError(t, err)
	fileSystem := testutil.NewFakeFileSystem()
	fileSystem.SeedFile(target, rawSession)
	fileSystem.SeedFile("/Campaigns/demo-players.json", rawPlayers)

	sessions := sessionservice.NewService(
		sessionservice.NewStorage(fileSystem),
		&testutil.FakeDialog{OpenResult: target},
		sessionservice.Locations{DocumentsDefault: "/Campaigns"},
	)
	t.Cleanup(func() { shutdownSessionsForAppTest(t, sessions) })
	configs := playerconfigservice.NewService(playerconfigservice.NewStorage(fileSystem), &testutil.FakeDialog{}, "/Campaigns")
	coordination := controlservice.New(controlservice.Config{RosterStore: configs})
	t.Cleanup(coordination.Shutdown)
	app := NewAppWithDependencies(t.Context(), AppDependencies{
		Sessions: sessions, PlayerConfigs: configs, Coordination: coordination,
	})

	opened := app.OpenSession()
	require.True(t, opened.OK, "OpenSession() = %#v", opened)
	if loadPlayers {
		loaded := app.LoadReferencedPlayerConfig()
		require.True(t, loaded.OK, "LoadReferencedPlayerConfig() = %#v", loaded)
	}
	return app, sessions
}

func shutdownSessionsForAppTest(t *testing.T, sessions *sessionservice.Service) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.WithoutCancel(t.Context()), 5*time.Second)
	defer cancel()
	require.NoError(t, sessions.Shutdown(ctx))
}

// recordingAgentAccessCore is a fake agentAccessCore that records its calls.
type recordingAgentAccessCore struct {
	recorder *callRecorder

	mu               sync.Mutex
	status           agentAccessStatus
	result           agentAccessResult
	commands         []string
	revisions        []uint64
	shutdownDeadline time.Duration
}

func (core *recordingAgentAccessCore) Restore(context.Context) {
	core.recorder.Add("agent:restore")
}

func (core *recordingAgentAccessCore) Snapshot() agentAccessStatus {
	core.mu.Lock()
	defer core.mu.Unlock()
	return core.status
}

func (core *recordingAgentAccessCore) command(name string, revision uint64) agentAccessResult {
	core.mu.Lock()
	defer core.mu.Unlock()
	core.commands = append(core.commands, name)
	core.revisions = append(core.revisions, revision)
	return core.result
}

func (core *recordingAgentAccessCore) Enable(_ context.Context, revision uint64) agentAccessResult {
	return core.command("enable", revision)
}

func (core *recordingAgentAccessCore) Disable(_ context.Context, revision uint64) agentAccessResult {
	return core.command("disable", revision)
}

func (core *recordingAgentAccessCore) ReplaceKey(_ context.Context, revision uint64) agentAccessResult {
	return core.command("replace", revision)
}

func (core *recordingAgentAccessCore) Shutdown(ctx context.Context) error {
	core.recorder.Add("agent:shutdown")
	if deadline, ok := ctx.Deadline(); ok {
		core.mu.Lock()
		core.shutdownDeadline = time.Until(deadline)
		core.mu.Unlock()
	}
	return nil
}

func TestAgentAccessRestoresAfterLocalReadinessAndStopsFirstAtShutdown(t *testing.T) {
	recorder := &callRecorder{}
	agentCore := &recordingAgentAccessCore{recorder: recorder}
	publicCore := &recordingPublicAccessCore{recorder: recorder}
	player := &recordingPlayerServer{recorder: recorder, info: domain.ServerInfo{URL: "http://127.0.0.1:3690", Port: 3690}}
	app := NewAppWithDependencies(t.Context(), AppDependencies{
		Player: player, Desktop: &recordingDesktop{recorder: recorder}, PublicAccess: publicCore, AgentAccess: agentCore,
	})
	require.NoError(t, app.Start(t.Context()))
	// The restore runs in the background, so a secure-store prompt never
	// holds startup (FR-060).
	require.Eventually(t, func() bool { return slices.Contains(recorder.Calls(), "agent:restore") },
		5*time.Second, 10*time.Millisecond, "access is restored after startup")
	calls := recorder.Calls()
	assert.Less(t, slices.Index(calls, "desktop:ready"), slices.Index(calls, "agent:restore"),
		"access is restored after the local player server and desktop are ready")

	recorder.Reset()
	require.NoError(t, app.Shutdown(t.Context()))
	calls = recorder.Calls()
	require.NotEmpty(t, calls)
	assert.Equal(t, "agent:shutdown", calls[0], "the agent stops first: %v", calls)
	agentCore.mu.Lock()
	deadline := agentCore.shutdownDeadline
	agentCore.mu.Unlock()
	assert.Positive(t, deadline)
	assert.LessOrEqual(t, deadline, agentStopBudget, "the agent has a 2 s share of the shutdown budget")

	recorder.Reset()
	require.NoError(t, app.Shutdown(t.Context()))
	assert.NotContains(t, recorder.Calls(), "agent:shutdown", "shutdown runs once")
}

func TestAgentAccessFailureNeverFailsStartupAndKeepsThePlayerServerServing(t *testing.T) {
	h := newAgentAccessHarness(t)
	h.listen.err = errors.New("bind: address already in use")
	h.keys.key = []byte("ftk_" + strings.Repeat("S", 43))
	h.settings.preferences = agentAccessPreferences{Version: 1, EnabledPreference: true, KeyPresentHint: true, Revision: 1}
	recorder := &callRecorder{}
	player := &recordingPlayerServer{recorder: recorder, info: domain.ServerInfo{URL: "http://127.0.0.1:3690", Port: 3690}}
	events := &recordingEventSink{recorder: recorder}
	app := NewAppWithDependencies(t.Context(), AppDependencies{Player: player, Events: events, AgentAccess: h.controller})

	require.NoError(t, app.Start(t.Context()), "a restore failure never fails startup (FR-060)")
	require.Eventually(t, func() bool { return app.GetAgentAccess().State == "failed" },
		5*time.Second, 10*time.Millisecond, "the background restore fails")
	snapshot := app.GetAgentAccess()
	assert.Equal(t, "failed", snapshot.State)
	assert.Equal(t, "address_in_use", snapshot.ErrorCategory)
	result := app.EnableAgentAccess(AgentAccessCommandPayload{ExpectedRevision: snapshot.Revision})
	assert.False(t, result.OK)
	assert.Equal(t, "address_in_use", result.ErrorCategory)
	assert.NotContains(t, recorder.Calls(), "player:stop", "local play keeps working (FR-009)")
	require.NotNil(t, app.GetRuntimeStatus().ServerInfo)
}

func TestAgentAccessMethodsRouteThroughTheBridgeContract(t *testing.T) {
	recorder := &callRecorder{}
	last := time.UnixMilli(1_790_000_000_123)
	agentCore := &recordingAgentAccessCore{
		recorder: recorder,
		status: agentAccessStatus{
			State: agentAccessConnected, Endpoint: agentTestEndpoint, KeyPresent: true, OpenConnections: 2,
			LastRequest: last, LastClient: "claude-code 2.1.400", Revision: 9, WaitingConfirmations: 1,
		},
	}
	events := &recordingEventSink{recorder: recorder}
	app := NewAppWithDependencies(t.Context(), AppDependencies{Events: events, AgentAccess: agentCore})

	wantSnapshot := AgentAccessSnapshot{
		State: "connected", Address: agentTestEndpoint, KeyPresent: true, OpenConnections: 2,
		LastRequestUnixMs: new(last.UnixMilli()), LastClient: "claude-code 2.1.400", Revision: 9, WaitingConfirmations: 1,
	}
	assert.Equal(t, wantSnapshot, app.GetAgentAccess())

	command := `claude mcp add --transport http --scope user fallout-terminal ` + agentTestEndpoint +
		` --header "Authorization: Bearer ftk_` + strings.Repeat("C", 43) + `"`
	agentCore.result = agentAccessResult{OK: true, Status: agentCore.status, ConnectionCommand: command}
	enabled := app.EnableAgentAccess(AgentAccessCommandPayload{ExpectedRevision: 9})
	assert.Equal(t, AgentAccessCommandResult{OK: true, Snapshot: wantSnapshot, ConnectionCommand: command}, enabled)

	agentCore.result = agentAccessResult{ErrorCategory: agentAccessConflict, Status: agentCore.status}
	disabled := app.DisableAgentAccess(AgentAccessCommandPayload{ExpectedRevision: 3})
	assert.Equal(t, AgentAccessCommandResult{ErrorCategory: "conflict", Snapshot: wantSnapshot}, disabled)
	agentCore.result = agentAccessResult{OK: true, Status: agentCore.status, ConnectionCommand: "claude mcp remove --scope user fallout-terminal\n" + command}
	replaced := app.ReplaceAgentAccessKey(AgentAccessCommandPayload{ExpectedRevision: 9})
	assert.True(t, strings.HasPrefix(replaced.ConnectionCommand, "claude mcp remove"))
	assert.Equal(t, []string{"enable", "disable", "replace"}, agentCore.commands)
	assert.Equal(t, []uint64{9, 3, 9}, agentCore.revisions)

	app.publishAgentAccessStatus(agentCore.status)
	records := events.Records()
	require.Len(t, records, 1)
	assert.Equal(t, agentAccessStatusEvent, records[0].Name)
	assert.Equal(t, wantSnapshot, records[0].Payload)
	raw, err := json.Marshal(records[0].Payload)
	require.NoError(t, err)
	assert.NotContains(t, string(raw), "ftk_", "the event never carries the key")
	assert.NotContains(t, string(raw), "connectionCommand")
}

func TestAgentAccessWithoutACoreStaysOff(t *testing.T) {
	app := NewAppWithDependencies(t.Context(), AppDependencies{})
	assert.Equal(t, AgentAccessSnapshot{State: "off"}, app.GetAgentAccess())
	result := app.EnableAgentAccess(AgentAccessCommandPayload{})
	assert.False(t, result.OK)
	assert.Equal(t, "internal", result.ErrorCategory)
	assert.Empty(t, result.ConnectionCommand)
}

// recordingActivityObserver records every observeActivity call. probe, when
// set, runs inside each call.
type recordingActivityObserver struct {
	mu        sync.Mutex
	events    []controlservice.AuditEvent
	revisions []uint64
	probe     func()
}

func (observer *recordingActivityObserver) observeActivity(events []controlservice.AuditEvent, revision uint64) {
	if observer.probe != nil {
		observer.probe()
	}
	observer.mu.Lock()
	defer observer.mu.Unlock()
	for _, event := range events {
		observer.events = append(observer.events, event)
		observer.revisions = append(observer.revisions, revision)
	}
}

func (observer *recordingActivityObserver) recorded() ([]controlservice.AuditEvent, []uint64) {
	observer.mu.Lock()
	defer observer.mu.Unlock()
	return slices.Clone(observer.events), slices.Clone(observer.revisions)
}

func TestRecordAuditEventsPassesEveryEventToTheActivityObserver(t *testing.T) {
	t.Parallel()
	events := []controlservice.AuditEvent{
		{Name: "player.connected", Outcome: "connected", SessionID: "ls-1", BroadcastID: "b-1"},
		{Name: "command.request_received", Outcome: "accepted", RequestID: "r-1", CommandID: "n-1", Mode: "state-change"},
	}
	for name, withLogger := range map[string]bool{"with a logger": true, "without a logger": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			observer := &recordingActivityObserver{}
			dependencies := AppDependencies{ActivityObserver: observer}
			if withLogger {
				dependencies.Logger = testutil.NewRecordingLogger()
			}
			app := NewAppWithDependencies(t.Context(), dependencies)

			app.recordAuditEvents(events, 7)
			app.recordAuditEvents(nil, 8)

			got, revisions := observer.recorded()
			assert.Equal(t, events, got, "every event, in order")
			assert.Equal(t, []uint64{7, 7}, revisions, "with its commit revision; an empty batch is not passed")
		})
	}
	t.Run("without an observer", func(t *testing.T) {
		t.Parallel()
		app := NewAppWithDependencies(t.Context(), AppDependencies{})
		assert.NotPanics(t, func() { app.recordAuditEvents(events, 7) })
	})
}

func TestActivityObserverSeesTheCoordinatorTrailInCommitOrder(t *testing.T) {
	t.Parallel()
	router := &coordinationEffectRouter{}
	coordination := controlservice.New(controlservice.Config{Enqueue: router.Enqueue})
	observer := &recordingActivityObserver{}
	app := NewAppWithDependencies(t.Context(), AppDependencies{Coordination: coordination, ActivityObserver: observer})
	router.Bind(nil, app)
	appLocked := make(chan bool, 64)
	observer.probe = func() {
		// app.mu is free: the observer may run on any App lock order.
		locked := !app.mu.TryLock()
		if !locked {
			app.mu.Unlock()
		}
		appLocked <- locked
	}

	_, err := coordination.AddCharacter(domain.CharacterCreatePayload{
		Name: "Нора", Intelligence: 5, ExpectedRevision: coordination.Revision(),
	})
	require.NoError(t, err)
	state, err := coordination.StartBroadcast()
	require.NoError(t, err)
	connectionID := domain.ConnectionID("activity-connection")
	session := coordination.CreateSession(connectionID)
	selected := coordination.SelectCharacter(controlservice.CharacterSelection{
		ConnectionID: connectionID, SessionID: session.SessionID, RequestID: "activity-select",
		BroadcastID: state.Broadcast.ID, CharacterID: state.Roster[0].ID,
	})
	require.True(t, selected.Accepted)
	coordination.DetachConnection(connectionID)

	events, revisions := observer.recorded()
	var names []string
	for _, event := range events {
		names = append(names, event.Name)
	}
	assert.Subset(t, names, []string{"player.connected", "player.action.request", "player.role_changed", "player.disconnected"})
	assert.Less(t, slices.Index(names, "player.connected"), slices.Index(names, "player.disconnected"))
	assert.True(t, slices.IsSorted(revisions), "events arrive in commit order: %v", revisions)
	close(appLocked)
	for locked := range appLocked {
		assert.False(t, locked, "the observer never runs under app.mu")
	}
}

// pathCommandApp is an App over production session, player-configuration,
// live, and coordination services on an in-memory file system, as main
// composes them. Its dialog answers both the session and the
// player-configuration commands.
type pathCommandApp struct {
	app          *App
	sessions     *sessionservice.Service
	coordination *controlservice.Service
	dialog       *testutil.FakeDialog
	fileSystem   *testutil.FakeFileSystem
	events       *recordingEventSink
}

const pathCommandDemo = "/Campaigns/demo.json"

// newPathCommandApp returns the App with the demo session open and its
// roster loaded, so a command's resets show.
func newPathCommandApp(t *testing.T) pathCommandApp {
	t.Helper()
	fixture := newPathCommandAppWithoutSession(t)
	require.True(t, fixture.app.OpenSession().OK)
	require.True(t, fixture.app.LoadReferencedPlayerConfig().OK)
	require.NotNil(t, fixture.coordination.Snapshot().PlayerConfig)
	fixture.events.recorder.Reset()
	return fixture
}

// newPathCommandAppWithoutSession returns the App of newPathCommandApp with
// no session open. Its dialog chooses the demo session.
func newPathCommandAppWithoutSession(t *testing.T) pathCommandApp {
	t.Helper()
	rawSession, err := os.ReadFile("sessions/demo.json")
	require.NoError(t, err)
	rawPlayers, err := os.ReadFile("sessions/demo-players.json")
	require.NoError(t, err)
	fileSystem := testutil.NewFakeFileSystem()
	fileSystem.SeedFile(pathCommandDemo, rawSession)
	fileSystem.SeedFile("/Campaigns/demo-players.json", rawPlayers)
	fileSystem.SeedFile("/Campaigns/other.json", rawSession)

	dialog := &testutil.FakeDialog{OpenResult: pathCommandDemo}
	sessions := sessionservice.NewService(sessionservice.NewStorage(fileSystem), dialog, sessionservice.Locations{
		DocumentsDefault: "/Campaigns", BundledDemo: "/Applications/Fallout Terminal.app/Contents/Resources/sessions/demo.json",
	})
	t.Cleanup(func() { shutdownSessionsForAppTest(t, sessions) })
	configs := playerconfigservice.NewService(playerconfigservice.NewStorage(fileSystem), dialog, "/Campaigns")
	live := liveservice.New(nil, nil)
	router := &coordinationEffectRouter{}
	store := &sessionCommandStateStore{service: sessions}
	coordination := controlservice.New(controlservice.Config{
		Enqueue: router.Enqueue, Runtime: live, Terminals: live, TrustedHack: live, RosterStore: configs,
		CommandStateStore: store, FacilityStore: store, AuthoringStore: store, TerminalGroupStore: store,
		TerminalCatalog: sessions,
	})
	t.Cleanup(coordination.Shutdown)
	events := &recordingEventSink{recorder: &callRecorder{}}
	app := NewAppWithDependencies(t.Context(), AppDependencies{
		Sessions: sessions, PlayerConfigs: configs, Coordination: coordination, CoordinationEvents: router, Events: events,
	})
	router.Bind(nil, app)
	return pathCommandApp{
		app: app, sessions: sessions, coordination: coordination, dialog: dialog, fileSystem: fileSystem, events: events,
	}
}

// TestAppPathCommandsMatchTheDialogCommands checks that each path command is
// its Overseer command without the dialog: the same result, the same active
// session and files, the same facility and player-configuration resets, and
// the same published events. No Overseer dialog waits for a path command, so
// a successful one also announces its document on session-state (FR-026).
func TestAppPathCommandsMatchTheDialogCommands(t *testing.T) {
	tests := []struct {
		name   string
		target string
		dialog func(*App) any
		// path runs the command decided on the open session's authoring
		// revision.
		path func(app *App, target string, revision uint64) any
	}{
		{
			name: "open session", target: "/Campaigns/other.json",
			dialog: func(app *App) any { return app.OpenSession() },
			path:   func(app *App, target string, revision uint64) any { return app.OpenSessionAt(target, revision) },
		},
		{
			name: "open an invalid session", target: "/Campaigns/demo-players.json",
			dialog: func(app *App) any { return app.OpenSession() },
			path:   func(app *App, target string, revision uint64) any { return app.OpenSessionAt(target, revision) },
		},
		{
			name: "open the bundled demo", target: "/Applications/Fallout Terminal.app/Contents/Resources/sessions/demo.json",
			dialog: func(app *App) any { return app.OpenSession() },
			path:   func(app *App, target string, revision uint64) any { return app.OpenSessionAt(target, revision) },
		},
		{
			name: "new session", target: "/Campaigns/session-07/terminal-medbay.json",
			dialog: func(app *App) any { return app.NewSession() },
			path:   func(app *App, target string, revision uint64) any { return app.CreateSessionAt(target, "", revision) },
		},
		{
			name: "open player config", target: "/Campaigns/demo-players.json",
			dialog: func(app *App) any { return app.OpenPlayerConfig() },
			path:   func(app *App, target string, revision uint64) any { return app.OpenPlayerConfigAt(target, revision) },
		},
		{
			name: "open an invalid player config", target: pathCommandDemo,
			dialog: func(app *App) any { return app.OpenPlayerConfig() },
			path:   func(app *App, target string, revision uint64) any { return app.OpenPlayerConfigAt(target, revision) },
		},
		{
			name: "new player config", target: "/Campaigns/characters/players.json",
			dialog: func(app *App) any { return app.NewPlayerConfig() },
			path: func(app *App, target string, revision uint64) any {
				return app.CreatePlayerConfigAt(target, "", revision)
			},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			dialogFlow := newPathCommandApp(t)
			pathFlow := newPathCommandApp(t)
			dialogFlow.dialog.OpenResult, dialogFlow.dialog.SaveResult = test.target, test.target

			want := test.dialog(dialogFlow.app)
			got := test.path(pathFlow.app, test.target, pathFlow.sessions.Snapshot().AuthoringRevision)

			require.Equal(t, want, got, "the path command answers as the dialog command")
			require.Equal(t, dialogFlow.sessions.Snapshot(), pathFlow.sessions.Snapshot())
			require.Equal(t, dialogFlow.coordination.Snapshot(), pathFlow.coordination.Snapshot(),
				"the facility and the player configuration end the same")
			wantEvents := dialogFlow.events.recorder.Calls()
			if pathCommandSucceeded(t, got) {
				wantEvents = append(wantEvents, "event:"+sessionStateEvent)
			}
			require.Equal(t, wantEvents, pathFlow.events.recorder.Calls(), "the same events are published")
			require.Equal(t, dialogFlow.fileSystem.Paths(), pathFlow.fileSystem.Paths())
			for _, path := range dialogFlow.fileSystem.Paths() {
				wantData, _ := dialogFlow.fileSystem.File(path)
				gotData, _ := pathFlow.fileSystem.File(path)
				require.Equal(t, string(wantData), string(gotData), "file %q", path)
			}
		})
	}
}

// pathCommandSucceeded reports whether a path command's result is OK.
func pathCommandSucceeded(t *testing.T, result any) bool {
	t.Helper()
	if session, ok := result.(sessionservice.SessionResult); ok {
		return session.OK
	}
	require.IsType(t, PlayerConfigCommandResult{}, result, "a path command result")
	return result.(PlayerConfigCommandResult).OK
}

// pathCommandError returns a path command result's error.
func pathCommandError(t *testing.T, result any) string {
	t.Helper()
	if session, ok := result.(sessionservice.SessionResult); ok {
		return session.Error
	}
	require.IsType(t, PlayerConfigCommandResult{}, result, "a path command result")
	return result.(PlayerConfigCommandResult).Error
}

// TestAppCreateSessionAtRefusesTheSessionTheGMOpenedMeanwhile covers FR-036
// and rule F: with no session open, Claude's create_session of a new file is
// based on authoring revision 0 and asks nothing. Its App call waits for
// coordinationCommandMu while the GM's «Открыть сессию» dialog holds it, and
// the GM's session opens first. App checks the revision under that lock, so
// it refuses Claude's call and the GM's session stays open.
func TestAppCreateSessionAtRefusesTheSessionTheGMOpenedMeanwhile(t *testing.T) {
	const target = "/Campaigns/session-07/terminal-medbay.json"
	fixture := newPathCommandAppWithoutSession(t)
	require.True(t, fixture.app.OpenSession().OK, "the GM's dialog completes first")
	opened := fixture.sessions.Snapshot()
	coordination := fixture.coordination.Snapshot()
	fixture.events.recorder.Reset()

	refused := fixture.app.CreateSessionAt(target, "", 0)

	require.Equal(t, sessionservice.SessionResult{Error: pathCommandStale}, refused)
	require.Equal(t, opened, fixture.sessions.Snapshot(), "the GM's session stays open")
	require.Equal(t, coordination, fixture.coordination.Snapshot(), "its facility and player configuration stay")
	require.Empty(t, fixture.events.recorder.Calls(), "nothing is announced")
	_, written := fixture.fileSystem.File(target)
	require.False(t, written, "the target file is not written")

	created := fixture.app.CreateSessionAt(target, "", opened.AuthoringRevision)

	require.True(t, created.OK, "CreateSessionAt() = %#v", created)
	require.Equal(t, target, fixture.sessions.Snapshot().Path)
}

// TestAppPathCommandsRefuseAnAuthoringRevisionThatMovedOn covers FR-036 for
// every path command: a call decided, or confirmed by the GM, on the demo
// session's authoring revision reaches App after the GM's dialog opened
// another session. App refuses it, so it neither replaces nor relinks the
// session the GM opened; at the current revision it runs.
func TestAppPathCommandsRefuseAnAuthoringRevisionThatMovedOn(t *testing.T) {
	tests := []struct {
		name   string
		target string
		run    func(app *App, target string, revision uint64) any
	}{
		{
			name: "open session", target: pathCommandDemo,
			run: func(app *App, target string, revision uint64) any { return app.OpenSessionAt(target, revision) },
		},
		{
			name: "new session", target: "/Campaigns/session-07/terminal-medbay.json",
			run: func(app *App, target string, revision uint64) any { return app.CreateSessionAt(target, "", revision) },
		},
		{
			name: "open player config", target: "/Campaigns/demo-players.json",
			run: func(app *App, target string, revision uint64) any { return app.OpenPlayerConfigAt(target, revision) },
		},
		{
			name: "new player config", target: "/Campaigns/characters/players.json",
			run: func(app *App, target string, revision uint64) any {
				return app.CreatePlayerConfigAt(target, "", revision)
			},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			fixture := newPathCommandApp(t)
			decided := fixture.sessions.Snapshot().AuthoringRevision
			fixture.dialog.OpenResult = "/Campaigns/other.json"
			require.True(t, fixture.app.OpenSession().OK, "the GM's dialog completes first")
			session := fixture.sessions.Snapshot()
			require.NotEqual(t, decided, session.AuthoringRevision)
			coordination := fixture.coordination.Snapshot()
			writes := fixture.fileSystem.WriteCalls()
			fixture.events.recorder.Reset()

			refused := test.run(fixture.app, test.target, decided)

			require.False(t, pathCommandSucceeded(t, refused))
			require.Equal(t, pathCommandStale, pathCommandError(t, refused))
			require.Equal(t, session, fixture.sessions.Snapshot(), "the GM's session stays as it is")
			require.Equal(t, coordination, fixture.coordination.Snapshot(), "its facility and player configuration stay")
			require.Equal(t, writes, fixture.fileSystem.WriteCalls(), "nothing is written")
			require.Empty(t, fixture.events.recorder.Calls(), "nothing is announced")

			current := test.run(fixture.app, test.target, session.AuthoringRevision)

			require.True(t, pathCommandSucceeded(t, current), "%#v", current)
		})
	}
}

func TestAppPathSessionCommandsResetTheFacilityAndPlayerConfig(t *testing.T) {
	fixture := newPathCommandApp(t)
	before := fixture.coordination.Snapshot()
	require.NotNil(t, before.PlayerConfig)

	created := fixture.app.CreateSessionAt("/Campaigns/session-07/terminal-medbay.json", "Медотсек", fixture.sessions.Snapshot().AuthoringRevision)

	require.True(t, created.OK, "CreateSessionAt() = %#v", created)
	require.Equal(t, "Медотсек", created.Session.Name)
	after := fixture.coordination.Snapshot()
	require.Nil(t, after.PlayerConfig, "a new session clears the player configuration, as «Новая сессия» does")
	require.Empty(t, after.Roster)
	require.Nil(t, after.FacilityRevision, "the starter session has no facility")
	require.Equal(t, "/Campaigns/session-07/terminal-medbay.json", fixture.sessions.Snapshot().Path)
	require.Contains(t, fixture.events.recorder.Calls(), "event:coordination-state")
}

// TestAppPathCommandsKeepTheBroadcastRefusal checks that no path command
// changes the session or the player configuration while a broadcast runs.
func TestAppPathCommandsKeepTheBroadcastRefusal(t *testing.T) {
	fixture := newPathCommandApp(t)
	require.True(t, fixture.app.StartBroadcast().OK)
	session := fixture.sessions.Snapshot()
	coordination := fixture.coordination.Snapshot()
	files := fixture.fileSystem.WriteCalls()
	fixture.dialog.OpenResult = "/Campaigns/demo-players.json"
	overseerRefusal := fixture.app.OpenPlayerConfig()
	require.False(t, overseerRefusal.OK)

	require.Equal(t, sessionservice.SessionResult{Error: sessionChangeDuringBroadcast},
		fixture.app.OpenSessionAt("/Campaigns/other.json", session.AuthoringRevision))
	require.Equal(t, sessionservice.SessionResult{Error: sessionChangeDuringBroadcast},
		fixture.app.CreateSessionAt("/Campaigns/new.json", "", session.AuthoringRevision))
	require.Equal(t, overseerRefusal, fixture.app.OpenPlayerConfigAt("/Campaigns/demo-players.json", session.AuthoringRevision))
	require.Equal(t, overseerRefusal, fixture.app.CreatePlayerConfigAt("/Campaigns/new-players.json", "", session.AuthoringRevision))
	require.Equal(t, playerConfigChangeDuringBroadcast, overseerRefusal.Error)

	require.Equal(t, session, fixture.sessions.Snapshot(), "the open session stays")
	require.Equal(t, coordination, fixture.coordination.Snapshot(), "the broadcast and its roster stay")
	require.Equal(t, files, fixture.fileSystem.WriteCalls(), "nothing is written")
}

func TestAppPathCommandsWithoutPathServicesAreUnavailable(t *testing.T) {
	sessions := newRecordingFacilityLifecycleSessions(&callRecorder{}, nil)
	app := NewAppWithDependencies(t.Context(), AppDependencies{Sessions: sessions})
	require.Equal(t, sessionservice.SessionResult{Error: "session service is unavailable"}, app.OpenSessionAt("/Campaigns/a.json", 0))
	require.Equal(t, sessionservice.SessionResult{Error: "session service is unavailable"}, app.CreateSessionAt("/Campaigns/a.json", "", 0))

	configs := &recordingPlayerConfigService{}
	withSession := &recordingPlayerConfigSession{snapshot: sessionservice.ActiveSession{
		Path: "/Campaigns/game.json", Session: &domain.Session{Version: 1, Name: "Game", Terminals: []domain.Terminal{}},
	}}
	app = NewAppWithDependencies(t.Context(), AppDependencies{Sessions: withSession, PlayerConfigs: configs})
	require.Equal(t, "player config service is unavailable", app.OpenPlayerConfigAt("/Campaigns/p.json", 0).Error)
	require.Equal(t, "player config service is unavailable", app.CreatePlayerConfigAt("/Campaigns/p.json", "", 0).Error)
	require.Empty(t, withSession.associations, "nothing is linked")
}
