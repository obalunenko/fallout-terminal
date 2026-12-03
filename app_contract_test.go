package main

import (
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/obalunenko/Fallout-Terminal/v2/internal/agent"
	controlservice "github.com/obalunenko/Fallout-Terminal/v2/internal/control"
	"github.com/obalunenko/Fallout-Terminal/v2/internal/domain"
	agentv1 "github.com/obalunenko/Fallout-Terminal/v2/internal/gen/fallout/terminal/agent/v1"
	agentaccessv1 "github.com/obalunenko/Fallout-Terminal/v2/internal/gen/fallout/terminal/agentaccess/v1"
	configv1 "github.com/obalunenko/Fallout-Terminal/v2/internal/gen/fallout/terminal/config/v1"
	persistencev1 "github.com/obalunenko/Fallout-Terminal/v2/internal/gen/fallout/terminal/persistence/v1"
	playerv1 "github.com/obalunenko/Fallout-Terminal/v2/internal/gen/fallout/terminal/player/v1"
	privatev1 "github.com/obalunenko/Fallout-Terminal/v2/internal/gen/fallout/terminal/private/v1"
	"github.com/obalunenko/Fallout-Terminal/v2/internal/live"
	sessionservice "github.com/obalunenko/Fallout-Terminal/v2/internal/session"
	updateservice "github.com/obalunenko/Fallout-Terminal/v2/internal/update"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"
	"google.golang.org/protobuf/testing/protocmp"
	"google.golang.org/protobuf/testing/prototest"
)

func TestEntryContentPersistenceDescriptorsAreAdditiveAndExplicit(t *testing.T) {
	t.Parallel()

	file := persistencev1.File_fallout_terminal_persistence_v1_session_proto
	entry := file.Messages().ByName("EntryContent")
	require.NotNil(t, entry)
	require.Equal(t, protoreflect.Name("EntryContent"), entry.Name())
	require.Equal(t, protoreflect.FullName("fallout.terminal.persistence.v1.EntryContent"), entry.FullName())
	require.Nil(t, file.Messages().ByName("EntryContents"))

	description := entry.Fields().ByName("description")
	require.NotNil(t, description)
	require.Equal(t, protoreflect.FieldNumber(1), description.Number())
	require.Equal(t, protoreflect.StringKind, description.Kind())

	blocks := entry.Fields().ByName("blocks")
	require.NotNil(t, blocks)
	require.Equal(t, protoreflect.FieldNumber(2), blocks.Number())
	require.True(t, blocks.IsList())
	require.Equal(t, protoreflect.FullName("fallout.terminal.persistence.v1.EntryContentBlock"), blocks.Message().FullName())

	block := file.Messages().ByName("EntryContentBlock")
	require.NotNil(t, block)
	require.Equal(t, protoreflect.FieldNumber(1), block.Fields().ByName("id").Number())
	require.Equal(t, protoreflect.FieldNumber(2), block.Fields().ByName("initial_text").Number())

	change := file.Messages().ByName("EntryContentChange")
	require.NotNil(t, change)
	require.Equal(t, protoreflect.FieldNumber(1), change.Fields().ByName("block_id").Number())
	require.Equal(t, protoreflect.FieldNumber(2), change.Fields().ByName("completed_text").Number())

	owners := []struct {
		message     proto.Message
		secondField protoreflect.Name
	}{
		{message: &persistencev1.StateChangeConfig{}, secondField: "confirmation_text"},
		{message: &persistencev1.CommandExecutionState{}, secondField: "result_text"},
	}
	for _, owner := range owners {
		descriptor := owner.message.ProtoReflect().Descriptor()
		require.Equal(t, protoreflect.FieldNumber(1), descriptor.Fields().ByName("completed_name").Number())
		require.Equal(t, protoreflect.FieldNumber(2), descriptor.Fields().ByName(owner.secondField).Number())
		entryChange := descriptor.Fields().ByName("entry_content_change")
		require.NotNil(t, entryChange)
		require.Equal(t, protoreflect.FieldNumber(3), entryChange.Number())
		require.True(t, entryChange.HasPresence())
		require.Nil(t, entryChange.ContainingOneof())
		require.Equal(t, change.FullName(), entryChange.Message().FullName())
		require.False(t, owner.message.ProtoReflect().Has(entryChange))
	}

	configured := &persistencev1.StateChangeConfig{
		CompletedName:    "POWER RESTORED",
		ConfirmationText: "Restore power?",
		EntryContentChange: &persistencev1.EntryContentChange{
			BlockId: "reactor-power",
		},
	}
	configuredField := configured.ProtoReflect().Descriptor().Fields().ByName("entry_content_change")
	require.True(t, configured.ProtoReflect().Has(configuredField))
	require.Empty(t, configured.GetEntryContentChange().GetCompletedText())
	require.Empty(t, cmp.Diff(configured, proto.Clone(configured), protocmp.Transform()))

	frozen := &persistencev1.CommandExecutionState{
		CompletedName: "POWER RESTORED",
		ResultText:    "Primary power restored.",
		EntryContentChange: &persistencev1.EntryContentChange{
			BlockId: "reactor-power",
		},
	}
	frozenField := frozen.ProtoReflect().Descriptor().Fields().ByName("entry_content_change")
	require.True(t, frozen.ProtoReflect().Has(frozenField))
	require.Empty(t, frozen.GetEntryContentChange().GetCompletedText())
	require.Empty(t, cmp.Diff(frozen, proto.Clone(frozen), protocmp.Transform()))
}

func TestFacilityPersistenceDescriptorsAreAdditive(t *testing.T) {
	t.Parallel()

	file := persistencev1.File_fallout_terminal_persistence_v1_session_proto
	assertDescriptorFields(t, file, "FacilityStateEquality", map[protoreflect.Name]protoreflect.FieldNumber{
		"device_id": 1,
		"state_id":  2,
	})
	assertDescriptorFields(t, file, "FacilityTransitionRequest", map[protoreflect.Name]protoreflect.FieldNumber{
		"device_id":     1,
		"transition_id": 2,
	})
	assertDescriptorFields(t, file, "FacilityConditionEffect", map[protoreflect.Name]protoreflect.FieldNumber{
		"condition_id": 1,
		"active":       2,
	})
	assertDescriptorFields(t, file, "FacilityDeviceState", map[protoreflect.Name]protoreflect.FieldNumber{
		"id":   1,
		"name": 2,
	})
	assertDescriptorFields(t, file, "FacilityDeviceTransition", map[protoreflect.Name]protoreflect.FieldNumber{
		"id":                   1,
		"name":                 2,
		"source_state_id":      3,
		"destination_state_id": 4,
		"preconditions":        5,
		"condition_effects":    6,
		"recovery":             7,
	})
	assertDescriptorFields(t, file, "FacilityDevice", map[protoreflect.Name]protoreflect.FieldNumber{
		"id":               1,
		"name":             2,
		"kind":             3,
		"custom_kind":      4,
		"initial_state_id": 5,
		"current_state_id": 6,
		"states":           7,
		"transitions":      8,
	})
	assertDescriptorFields(t, file, "DiagnosticDeviceScope", map[protoreflect.Name]protoreflect.FieldNumber{
		"device_id": 1,
	})
	assertDescriptorFields(t, file, "DiagnosticTerminalScope", map[protoreflect.Name]protoreflect.FieldNumber{
		"terminal_id": 1,
	})
	assertDescriptorFields(t, file, "CapabilityBlockEffect", map[protoreflect.Name]protoreflect.FieldNumber{
		"capability": 1,
	})
	assertDescriptorFields(t, file, "DiagnosticPathEffect", map[protoreflect.Name]protoreflect.FieldNumber{
		"terminal_id": 1,
		"node_id":     2,
	})
	assertDescriptorFields(t, file, "RecordSubstitutionEffect", map[protoreflect.Name]protoreflect.FieldNumber{
		"terminal_id":      1,
		"block_id":         2,
		"replacement_text": 3,
	})
	assertDescriptorFields(t, file, "DisplayInstabilityEffect", map[protoreflect.Name]protoreflect.FieldNumber{})
	assertDescriptorFields(t, file, "DiagnosticEffect", map[protoreflect.Name]protoreflect.FieldNumber{
		"capability_block":    1,
		"diagnostic_path":     2,
		"record_substitution": 3,
		"display_instability": 4,
	})
	assertDescriptorFields(t, file, "DiagnosticRecoveryReference", map[protoreflect.Name]protoreflect.FieldNumber{
		"transition":              1,
		"recovery_program_id":     2,
		"private_overseer_action": 3,
	})
	assertDescriptorFields(t, file, "DiagnosticCondition", map[protoreflect.Name]protoreflect.FieldNumber{
		"id":              1,
		"name":            2,
		"category":        3,
		"custom_category": 4,
		"device":          5,
		"terminal":        6,
		"initial_active":  7,
		"current_active":  8,
		"effects":         9,
		"recovery":        10,
	})
	assertDescriptorFields(t, file, "RecoveryProgram", map[protoreflect.Name]protoreflect.FieldNumber{
		"id":          1,
		"name":        2,
		"transitions": 3,
	})
	assertDescriptorFields(t, file, "FacilityActionConfig", map[protoreflect.Name]protoreflect.FieldNumber{
		"transitions":         1,
		"recovery_program_id": 2,
	})
	assertDescriptorFields(t, file, "FacilityTransitionList", map[protoreflect.Name]protoreflect.FieldNumber{
		"transitions": 1,
	})
	assertDescriptorFields(t, file, "FacilityTextVariant", map[protoreflect.Name]protoreflect.FieldNumber{
		"when": 1,
		"text": 2,
	})
	assertDescriptorFields(t, file, "Facility", map[protoreflect.Name]protoreflect.FieldNumber{
		"revision":          1,
		"devices":           2,
		"conditions":        3,
		"recovery_programs": 4,
	})

	assertAdditiveDescriptorField(t, file.Messages().ByName("StateChangeConfig"), "facility_action", 4, protoreflect.MessageKind, false, true)
	assertAdditiveDescriptorField(t, file.Messages().ByName("EntryContentBlock"), "facility_text_variants", 3, protoreflect.MessageKind, true, false)
	contentNode := file.Messages().ByName("ContentNode")
	assertAdditiveDescriptorField(t, contentNode, "facility_name_variants", 6, protoreflect.MessageKind, true, false)
	assertAdditiveDescriptorField(t, contentNode, "visible_when", 7, protoreflect.MessageKind, false, true)
	assertAdditiveDescriptorField(t, contentNode, "available_when", 8, protoreflect.MessageKind, false, true)
	assertAdditiveDescriptorField(t, file.Messages().ByName("Session"), "facility", 6, protoreflect.MessageKind, false, true)

	for messageName, oneofName := range map[protoreflect.Name]protoreflect.Name{
		"DiagnosticEffect":            "effect",
		"DiagnosticRecoveryReference": "recovery",
		"DiagnosticCondition":         "scope",
		"FacilityActionConfig":        "action",
	} {
		message := file.Messages().ByName(messageName)
		require.NotNil(t, message)
		require.NotNil(t, message.Oneofs().ByName(oneofName), "%s must retain the %s oneof", messageName, oneofName)
	}

	assertDescriptorEnum(t, file, "FacilityDeviceKind", []string{
		"FACILITY_DEVICE_KIND_UNSPECIFIED", "FACILITY_DEVICE_KIND_DOOR", "FACILITY_DEVICE_KIND_TURRET",
		"FACILITY_DEVICE_KIND_POWER_GRID", "FACILITY_DEVICE_KIND_REACTOR", "FACILITY_DEVICE_KIND_VENTILATION",
		"FACILITY_DEVICE_KIND_ALARM", "FACILITY_DEVICE_KIND_ROBOT_POD", "FACILITY_DEVICE_KIND_ELEVATOR",
		"FACILITY_DEVICE_KIND_NETWORK_SEGMENT", "FACILITY_DEVICE_KIND_CUSTOM",
	})
	assertDescriptorEnum(t, file, "DiagnosticConditionCategory", []string{
		"DIAGNOSTIC_CONDITION_CATEGORY_UNSPECIFIED", "DIAGNOSTIC_CONDITION_CATEGORY_OFFLINE",
		"DIAGNOSTIC_CONDITION_CATEGORY_UNPOWERED", "DIAGNOSTIC_CONDITION_CATEGORY_NETWORK_ISOLATED",
		"DIAGNOSTIC_CONDITION_CATEGORY_STORAGE_DAMAGED", "DIAGNOSTIC_CONDITION_CATEGORY_AUTHORIZATION_CORRUPTED",
		"DIAGNOSTIC_CONDITION_CATEGORY_DISPLAY_UNSTABLE", "DIAGNOSTIC_CONDITION_CATEGORY_CUSTOM",
	})
	assertDescriptorEnum(t, file, "FacilityCapability", []string{
		"FACILITY_CAPABILITY_UNSPECIFIED", "FACILITY_CAPABILITY_EXECUTE_COMMAND", "FACILITY_CAPABILITY_VIEW_ENTRY",
		"FACILITY_CAPABILITY_HACK", "FACILITY_CAPABILITY_TERMINAL_TRANSITION", "FACILITY_CAPABILITY_RUN_RECOVERY_PROGRAM",
	})
}

func TestPrivateFacilityOperationDescriptorsAreTypedAndAdditive(t *testing.T) {
	t.Parallel()

	desktop := privatev1.File_fallout_terminal_private_v1_desktop_proto
	assertDescriptorFields(t, desktop, "FacilityIssue", map[protoreflect.Name]protoreflect.FieldNumber{
		"code":           1,
		"entity_kind":    2,
		"entity_id":      3,
		"reference_kind": 4,
		"reference_id":   5,
	})
	assertDescriptorFields(t, desktop, "FacilityOperationResult", map[protoreflect.Name]protoreflect.FieldNumber{
		"ok":                          1,
		"changed":                     2,
		"correlation_id":              3,
		"failure":                     4,
		"issues":                      5,
		"session_revision":            6,
		"previous_facility_revision":  7,
		"resulting_facility_revision": 8,
		"affected_device_ids":         9,
		"affected_condition_ids":      10,
		"session":                     11,
		"authoring_revision":          12,
		"reset_commands":              13,
	})
	assertDescriptorEnum(t, desktop, "FacilityFailureCode", []string{
		"FACILITY_FAILURE_CODE_UNSPECIFIED", "FACILITY_FAILURE_CODE_REJECTED", "FACILITY_FAILURE_CODE_MISSING_REFERENCE",
		"FACILITY_FAILURE_CODE_INVALID_TRANSITION", "FACILITY_FAILURE_CODE_PRECONDITION_FAILED",
		"FACILITY_FAILURE_CODE_STALE_REVISION", "FACILITY_FAILURE_CODE_CONFLICT", "FACILITY_FAILURE_CODE_DUPLICATE",
		"FACILITY_FAILURE_CODE_INVALID_CONFIGURATION", "FACILITY_FAILURE_CODE_PERSISTENCE_FAILED",
		"FACILITY_FAILURE_CODE_RUNTIME_CONTEXT_ENDED",
	})
	assertAdditiveDescriptorField(t, desktop.Messages().ByName("ResolveCommandExecutionResult"), "facility_result", 4, protoreflect.MessageKind, false, true)

	coordination := privatev1.File_fallout_terminal_private_v1_coordination_proto
	assertDescriptorFields(t, coordination, "PendingFacilityActionSummary", map[protoreflect.Name]protoreflect.FieldNumber{
		"expected_facility_revision": 1,
		"device_ids":                 2,
		"condition_ids":              3,
		"recovery_program_id":        4,
	})
	assertAdditiveDescriptorField(t, coordination.Messages().ByName("PendingCommandExecution"), "facility_action", 8, protoreflect.MessageKind, false, true)
	require.Nil(t, playerv1.File_fallout_terminal_player_v1_terminal_proto.Messages().ByName("FacilityOperationResult"))
}

func TestPrivateFacilityPlayDescriptorsAreTypedAndAdditive(t *testing.T) {
	t.Parallel()

	desktop := privatev1.File_fallout_terminal_private_v1_desktop_proto
	assertDescriptorFields(t, desktop, "ResetFacilityDeviceRequest", map[protoreflect.Name]protoreflect.FieldNumber{
		"device_id":                  1,
		"expected_facility_revision": 2,
		"correlation_id":             3,
	})
	assertDescriptorFields(t, desktop, "ApplyFacilityDeviceTransitionRequest", map[protoreflect.Name]protoreflect.FieldNumber{
		"device_id":                  1,
		"transition_id":              2,
		"expected_facility_revision": 3,
		"correlation_id":             4,
	})
	assertDescriptorFields(t, desktop, "ForceFacilityDeviceStateRequest", map[protoreflect.Name]protoreflect.FieldNumber{
		"device_id":                  1,
		"state_id":                   2,
		"expected_facility_revision": 3,
		"correlation_id":             4,
	})
	assertDescriptorFields(t, desktop, "SetFacilityConditionActiveRequest", map[protoreflect.Name]protoreflect.FieldNumber{
		"condition_id":               1,
		"active":                     2,
		"expected_facility_revision": 3,
		"correlation_id":             4,
	})
	assertAdditiveDescriptorField(t, desktop.Messages().ByName("SetFacilityConditionActiveRequest"), "active", 2, protoreflect.BoolKind, false, false)

	coordination := privatev1.File_fallout_terminal_private_v1_coordination_proto
	assertAdditiveDescriptorField(t, coordination.Messages().ByName("CoordinationState"), "facility_changes", 11, protoreflect.MessageKind, true, false)
	assertDescriptorFields(t, coordination, "FacilityChange", map[protoreflect.Name]protoreflect.FieldNumber{
		"sequence":            1,
		"device_id":           2,
		"occurred_at_unix_ms": 3,
		"transition":          4,
		"forced":              5,
		"fault":               6,
		"reset":               7,
		"scene_reset":         8,
		"player_command":      9,
		"player_refusal":      10,
		"actor":               12,
	})
	change := coordination.Messages().ByName("FacilityChange")
	assertAdditiveDescriptorField(t, change, "sequence", 1, protoreflect.Uint64Kind, false, false)
	assertAdditiveDescriptorField(t, change, "occurred_at_unix_ms", 3, protoreflect.Int64Kind, false, false)
	assertAdditiveDescriptorField(t, change, "actor", 12, protoreflect.EnumKind, false, false)
	require.Equal(t, protoreflect.FullName("fallout.terminal.private.v1.FacilityChangeActor"), change.Fields().ByName("actor").Enum().FullName())
	assertDescriptorEnum(t, coordination, "FacilityChangeActor", []string{
		"FACILITY_CHANGE_ACTOR_UNSPECIFIED",
		"FACILITY_CHANGE_ACTOR_OVERSEER",
		"FACILITY_CHANGE_ACTOR_AGENT",
	})
	variants := change.Oneofs().ByName("change")
	require.NotNil(t, variants, "FacilityChange must keep its variants in one oneof")
	variantNames := make([]string, 0, variants.Fields().Len())
	for index := range variants.Fields().Len() {
		variantNames = append(variantNames, string(variants.Fields().Get(index).Name()))
	}
	require.Equal(t, []string{
		"transition", "forced", "fault", "reset", "scene_reset", "player_command", "player_refusal",
	}, variantNames)

	assertDescriptorFields(t, coordination, "FacilityChangeTransition", map[protoreflect.Name]protoreflect.FieldNumber{
		"transition_id": 1,
		"from_state_id": 2,
		"to_state_id":   3,
	})
	assertDescriptorFields(t, coordination, "FacilityChangeForced", map[protoreflect.Name]protoreflect.FieldNumber{
		"from_state_id": 1,
		"to_state_id":   2,
	})
	assertDescriptorFields(t, coordination, "FacilityChangeFault", map[protoreflect.Name]protoreflect.FieldNumber{
		"condition_id": 1,
		"active":       2,
	})
	for _, name := range []protoreflect.Name{"FacilityChangeReset", "FacilityChangeSceneReset"} {
		assertDescriptorFields(t, coordination, name, map[protoreflect.Name]protoreflect.FieldNumber{
			"from_state_id": 1,
			"to_state_id":   2,
			"condition_ids": 3,
		})
		assertAdditiveDescriptorField(t, coordination.Messages().ByName(name), "condition_ids", 3, protoreflect.StringKind, true, false)
	}
	assertDescriptorFields(t, coordination, "FacilityChangePlayerCommand", map[protoreflect.Name]protoreflect.FieldNumber{
		"terminal_id":   1,
		"command_id":    2,
		"transition_id": 3,
		"from_state_id": 4,
		"to_state_id":   5,
	})
	assertDescriptorFields(t, coordination, "FacilityChangePlayerRefusal", map[protoreflect.Name]protoreflect.FieldNumber{
		"terminal_id":   1,
		"command_id":    2,
		"reason":        3,
		"entry_id":      4,
		"capability":    5,
		"condition_ids": 6,
		"attempts":      7,
	})
	refusal := coordination.Messages().ByName("FacilityChangePlayerRefusal")
	assertAdditiveDescriptorField(t, refusal, "reason", 3, protoreflect.EnumKind, false, false)
	assertAdditiveDescriptorField(t, refusal, "entry_id", 4, protoreflect.StringKind, false, false)
	assertAdditiveDescriptorField(t, refusal, "capability", 5, protoreflect.EnumKind, false, false)
	assertAdditiveDescriptorField(t, refusal, "condition_ids", 6, protoreflect.StringKind, true, false)
	assertAdditiveDescriptorField(t, refusal, "attempts", 7, protoreflect.Uint32Kind, false, false)
	require.Equal(t, protoreflect.FullName("fallout.terminal.persistence.v1.FacilityCapability"),
		refusal.Fields().ByName("capability").Enum().FullName())
	assertDescriptorEnum(t, coordination, "FacilityChangeRefusalReason", []string{
		"FACILITY_CHANGE_REFUSAL_REASON_UNSPECIFIED",
		"FACILITY_CHANGE_REFUSAL_REASON_DECLINED",
		"FACILITY_CHANGE_REFUSAL_REASON_PRECONDITION_FAILED",
		"FACILITY_CHANGE_REFUSAL_REASON_TRANSITION_UNAVAILABLE",
		"FACILITY_CHANGE_REFUSAL_REASON_FAULT_BLOCKED",
		"FACILITY_CHANGE_REFUSAL_REASON_STALE",
		"FACILITY_CHANGE_REFUSAL_REASON_WITHDRAWN",
		"FACILITY_CHANGE_REFUSAL_REASON_FAILED",
	})

	public := playerv1.File_fallout_terminal_player_v1_terminal_proto
	for _, name := range []protoreflect.Name{
		"FacilityChange", "ApplyFacilityDeviceTransitionRequest", "ForceFacilityDeviceStateRequest",
		"SetFacilityConditionActiveRequest",
	} {
		require.Nil(t, public.Messages().ByName(name), "%s must stay private", name)
	}
	require.Nil(t, public.Enums().ByName("FacilityChangeRefusalReason"))
	require.Nil(t, public.Enums().ByName("FacilityChangeActor"))
}

func TestPrivateFacilityAuthoringAndDependencyDescriptorsAreTyped(t *testing.T) {
	t.Parallel()

	desktop := privatev1.File_fallout_terminal_private_v1_desktop_proto
	assertDescriptorFields(t, desktop, "FacilityEntityReference", map[protoreflect.Name]protoreflect.FieldNumber{
		"kind":      1,
		"entity_id": 2,
		"owner_id":  3,
	})
	assertDescriptorFields(t, desktop, "FacilityDependency", map[protoreflect.Name]protoreflect.FieldNumber{
		"kind":        1,
		"source_id":   2,
		"target_id":   3,
		"property":    4,
		"terminal_id": 5,
	})
	assertDescriptorFields(t, desktop, "FacilityDependencyReport", map[protoreflect.Name]protoreflect.FieldNumber{
		"target":       1,
		"dependencies": 2,
	})
	assertDescriptorFields(t, desktop, "InspectFacilityDependenciesRequest", map[protoreflect.Name]protoreflect.FieldNumber{
		"target":                     1,
		"expected_session_revision":  2,
		"expected_facility_revision": 3,
	})
	assertDescriptorFields(t, desktop, "InspectFacilityDependenciesResult", map[protoreflect.Name]protoreflect.FieldNumber{
		"ok":                1,
		"failure":           2,
		"issues":            3,
		"session_revision":  4,
		"facility_revision": 5,
		"report":            6,
	})
	assertDescriptorFields(t, desktop, "SaveAuthoringRequest", map[protoreflect.Name]protoreflect.FieldNumber{
		"session":                     1,
		"expected_authoring_revision": 2,
		"correlation_id":              3,
	})

	entityReference := desktop.Messages().ByName("FacilityEntityReference")
	require.True(t, entityReference.Fields().ByName("owner_id").HasPresence())
	require.False(t, entityReference.Fields().ByName("entity_id").HasPresence())
	dependency := desktop.Messages().ByName("FacilityDependency")
	require.True(t, dependency.Fields().ByName("terminal_id").HasPresence())
	request := desktop.Messages().ByName("SaveAuthoringRequest")
	require.True(t, request.Fields().ByName("session").HasPresence())
	require.False(t, request.Fields().ByName("expected_authoring_revision").HasPresence())
	for _, removed := range []protoreflect.Name{
		"SaveSessionResult", "SaveFacilityAuthoringRequest", "ResetFacilityRequest",
		"ResetTerminalCommandStatesRequest", "LiveTerminalUpdateRequest",
	} {
		require.Nil(t, desktop.Messages().ByName(removed), "%s was superseded and must stay removed", removed)
	}
}

func TestSaveAuthoringRequestAndResultRoundTripCanonicalSession(t *testing.T) {
	t.Parallel()

	candidate := facilityApprovalSessionForAppTest(0, "locked")
	semanticSession, err := sessionservice.SessionToProto(candidate)
	require.NoError(t, err)
	request := &privatev1.SaveAuthoringRequest{
		Session: semanticSession, ExpectedAuthoringRevision: 17, CorrelationId: "authoring-17",
	}

	cloned := proto.Clone(request).(*privatev1.SaveAuthoringRequest)
	require.True(t, proto.Equal(request, cloned))
	require.NotNil(t, cloned.GetSession().GetFacility(), "configured facility revision zero must remain distinguishable from no facility")
	require.Equal(t, uint64(17), cloned.GetExpectedAuthoringRevision())
	require.Equal(t, "authoring-17", cloned.GetCorrelationId())

	restored, err := sessionservice.SessionFromProto(request.GetSession(), candidate)
	require.NoError(t, err)
	require.NotNil(t, restored.Facility)
	require.Zero(t, restored.Facility.Revision)
	require.Equal(t, "locked", restored.Facility.Devices[0].CurrentStateID)

	result := domain.FacilityOperationResult{
		OK: false, CorrelationID: "authoring-17", Failure: domain.FacilityFailureMissingReference,
		Issues: []domain.FacilityIssue{{
			Code: domain.FacilityFailureMissingReference, EntityKind: "device-transition",
			EntityID: new("security-door"), ReferenceKind: new("device-state"), ReferenceID: new("sealed"),
		}},
		SessionRevision: 17, PreviousFacilityRevision: 0, ResultingFacilityRevision: 0, Session: &candidate,
	}
	semanticResult, err := facilityOperationResultToPrivate(result)
	require.NoError(t, err)
	routed, err := facilityOperationResultFromPrivate(semanticResult, result)
	require.NoError(t, err)
	require.Equal(t, result, *routed)
	require.NotNil(t, routed.Session)
	require.NotNil(t, routed.Session.Facility)
	require.Zero(t, routed.Session.Facility.Revision)
	require.NotNil(t, semanticResult.GetIssues()[0].EntityId)
	require.NotNil(t, semanticResult.GetIssues()[0].ReferenceKind)
	require.NotNil(t, semanticResult.GetIssues()[0].ReferenceId)

	absent := facilityApprovalSessionForAppTest(0, "locked")
	absent.Facility = nil
	absentProto, err := sessionservice.SessionToProto(absent)
	require.NoError(t, err)
	require.Nil(t, absentProto.GetFacility())
}

func TestAuthoringSaveAdaptersRoundTripCandidateRevisionsAndResetCommands(t *testing.T) {
	t.Parallel()

	candidate := facilityApprovalSessionForAppTest(3, "locked")
	request := controlservice.AuthoringSaveRequest{
		Candidate: candidate, ExpectedAuthoringRevision: 4, CorrelationID: "authoring-4",
	}
	semantic, err := authoringSaveRequestToPrivate(request)
	require.NoError(t, err)
	routed, err := authoringSaveRequestFromPrivate(semantic, candidate)
	require.NoError(t, err)
	require.Empty(t, cmp.Diff(request, routed))
	_, err = authoringSaveRequestFromPrivate(&privatev1.SaveAuthoringRequest{}, candidate)
	require.Error(t, err, "a request without a session must be rejected")

	result := domain.FacilityOperationResult{
		OK: true, Changed: true, CorrelationID: "scene-1", SessionRevision: 9,
		PreviousFacilityRevision: 3, ResultingFacilityRevision: 4, AuthoringRevision: 5,
		AffectedDeviceIDs: []string{"security-door"},
		ResetCommands: []domain.CommandReference{
			{TerminalID: "t-1", CommandID: "c-1"}, {TerminalID: "t-2", CommandID: "c-0"},
		},
		Session: &candidate,
	}
	semanticResult, err := facilityOperationResultToPrivate(result)
	require.NoError(t, err)
	routedResult, err := facilityOperationResultFromPrivate(semanticResult, result)
	require.NoError(t, err)
	require.Empty(t, cmp.Diff(result, *routedResult))

	scene := routeSceneResetRequest(SceneResetPayload{
		ExpectedSessionRevision: 9, ExpectedFacilityRevision: 4, CorrelationID: "scene-2",
	})
	require.Equal(t, controlservice.SceneResetRequest{
		ExpectedSessionRevision: 9, ExpectedFacilityRevision: 4, CorrelationID: "scene-2",
	}, scene)
	require.Equal(t, PresentationPayload{ExpectedAuthoringRevision: 7},
		routePresentationRequest(PresentationPayload{ExpectedAuthoringRevision: 7}))
}

func TestFacilityPlayRequestAdaptersRoundTripEveryField(t *testing.T) {
	t.Parallel()

	t.Run("transition", func(t *testing.T) {
		t.Parallel()
		request := controlservice.FacilityDeviceTransitionRequest{
			DeviceID: "vault-door-main", TransitionID: "open", ExpectedFacilityRevision: 9, CorrelationID: "play-transition-9",
		}
		semantic := facilityDeviceTransitionRequestToPrivate(request)
		require.Empty(t, cmp.Diff(&privatev1.ApplyFacilityDeviceTransitionRequest{
			DeviceId: "vault-door-main", TransitionId: "open", ExpectedFacilityRevision: 9, CorrelationId: "play-transition-9",
		}, semantic, protocmp.Transform()))
		require.Equal(t, request, facilityDeviceTransitionRequestFromPrivate(privateWireCopy(t, semantic)))
		require.Zero(t, facilityDeviceTransitionRequestFromPrivate(nil))
	})

	t.Run("force", func(t *testing.T) {
		t.Parallel()
		request := controlservice.FacilityDeviceForceRequest{
			DeviceID: "reactor-main", StateID: "critical-overheat", ExpectedFacilityRevision: 10, CorrelationID: "play-force-10",
		}
		semantic := facilityDeviceForceRequestToPrivate(request)
		require.Empty(t, cmp.Diff(&privatev1.ForceFacilityDeviceStateRequest{
			DeviceId: "reactor-main", StateId: "critical-overheat", ExpectedFacilityRevision: 10, CorrelationId: "play-force-10",
		}, semantic, protocmp.Transform()))
		require.Equal(t, request, facilityDeviceForceRequestFromPrivate(privateWireCopy(t, semantic)))
		require.Zero(t, facilityDeviceForceRequestFromPrivate(nil))
	})

	for _, test := range []struct {
		name   string
		active bool
	}{{name: "fault on", active: true}, {name: "fault off", active: false}} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			request := controlservice.FacilityConditionActiveRequest{
				ConditionID: "door-controller-fault", Active: test.active, ExpectedFacilityRevision: 11, CorrelationID: "play-fault-11",
			}
			semantic := facilityConditionActiveRequestToPrivate(request)
			require.Empty(t, cmp.Diff(&privatev1.SetFacilityConditionActiveRequest{
				ConditionId: "door-controller-fault", Active: test.active, ExpectedFacilityRevision: 11, CorrelationId: "play-fault-11",
			}, semantic, protocmp.Transform()))
			require.Equal(t, request, facilityConditionActiveRequestFromPrivate(privateWireCopy(t, semantic)))
		})
	}
	require.Zero(t, facilityConditionActiveRequestFromPrivate(nil))
}

func TestCoordinationStateRoundTripKeepsEveryFacilityChangeVariantAndReason(t *testing.T) {
	t.Parallel()

	const at = int64(1793390820000)
	changes := []domain.FacilityChange{
		{Sequence: 40, DeviceID: "vault-door-main", OccurredAtUnixMs: at, Actor: domain.FacilityChangeActorAgent, Transition: &domain.FacilityChangeTransition{
			TransitionID: "open", FromStateID: "sealed", ToStateID: "open",
		}},
		{Sequence: 39, DeviceID: "reactor-main", OccurredAtUnixMs: at - 1, Actor: domain.FacilityChangeActorOverseer, Forced: &domain.FacilityChangeForced{
			FromStateID: "standby", ToStateID: "critical-overheat",
		}},
		{Sequence: 38, DeviceID: "vault-door-main", OccurredAtUnixMs: at - 2, Fault: &domain.FacilityChangeFault{
			ConditionID: "door-controller-fault", Active: true,
		}},
		{Sequence: 37, DeviceID: "vault-door-main", OccurredAtUnixMs: at - 3, Fault: &domain.FacilityChangeFault{
			ConditionID: "door-controller-fault", Active: false,
		}},
		{Sequence: 36, DeviceID: "vault-door-main", OccurredAtUnixMs: at - 4, Reset: &domain.FacilityChangeReset{
			FromStateID: "open", ToStateID: "sealed", ConditionIDs: []string{"door-alarm", "door-controller-fault"},
		}},
		{Sequence: 35, DeviceID: "ventilation", OccurredAtUnixMs: at - 5, Reset: &domain.FacilityChangeReset{
			FromStateID: "contaminated", ToStateID: "contaminated", ConditionIDs: []string{"vent-filter"},
		}},
		{Sequence: 34, DeviceID: "vault-door-main", OccurredAtUnixMs: at - 6, SceneReset: &domain.FacilityChangeReset{
			FromStateID: "open", ToStateID: "sealed", ConditionIDs: []string{"door-alarm"},
		}},
		{Sequence: 33, DeviceID: "power-grid", OccurredAtUnixMs: at - 7, SceneReset: &domain.FacilityChangeReset{
			FromStateID: "offline", ToStateID: "online",
		}},
		{Sequence: 32, DeviceID: "vault-door-main", OccurredAtUnixMs: at - 8, PlayerCommand: &domain.FacilityChangePlayerCommand{
			TerminalID: "t_demo", CommandID: "open-exit", TransitionID: "open", FromStateID: "sealed", ToStateID: "open",
		}},
	}
	reasons := []struct {
		native   domain.FacilityChangeRefusalReason
		semantic privatev1.FacilityChangeRefusalReason
	}{
		{domain.FacilityChangeRefusalDeclined, privatev1.FacilityChangeRefusalReason_FACILITY_CHANGE_REFUSAL_REASON_DECLINED},
		{domain.FacilityChangeRefusalPreconditionFailed, privatev1.FacilityChangeRefusalReason_FACILITY_CHANGE_REFUSAL_REASON_PRECONDITION_FAILED},
		{domain.FacilityChangeRefusalTransitionUnavailable, privatev1.FacilityChangeRefusalReason_FACILITY_CHANGE_REFUSAL_REASON_TRANSITION_UNAVAILABLE},
		{domain.FacilityChangeRefusalFaultBlocked, privatev1.FacilityChangeRefusalReason_FACILITY_CHANGE_REFUSAL_REASON_FAULT_BLOCKED},
		{domain.FacilityChangeRefusalStale, privatev1.FacilityChangeRefusalReason_FACILITY_CHANGE_REFUSAL_REASON_STALE},
		{domain.FacilityChangeRefusalWithdrawn, privatev1.FacilityChangeRefusalReason_FACILITY_CHANGE_REFUSAL_REASON_WITHDRAWN},
		{domain.FacilityChangeRefusalFailed, privatev1.FacilityChangeRefusalReason_FACILITY_CHANGE_REFUSAL_REASON_FAILED},
		{domain.FacilityChangeRefusalUnspecified, privatev1.FacilityChangeRefusalReason_FACILITY_CHANGE_REFUSAL_REASON_UNSPECIFIED},
	}
	refusalStart := len(changes)
	for index, reason := range reasons {
		changes = append(changes, domain.FacilityChange{
			Sequence: uint64(31 - index), DeviceID: "vault-door-main", OccurredAtUnixMs: at - int64(9+index),
			PlayerRefusal: &domain.FacilityChangePlayerRefusal{
				TerminalID: "t_demo", CommandID: "open-exit", Reason: reason.native,
			},
		})
	}
	capabilities := []struct {
		native   domain.FacilityCapability
		semantic persistencev1.FacilityCapability
		entryID  string
		command  string
	}{
		{domain.FacilityCapabilityViewEntry, persistencev1.FacilityCapability_FACILITY_CAPABILITY_VIEW_ENTRY, "evacuation-summary", ""},
		{domain.FacilityCapabilityExecuteCommand, persistencev1.FacilityCapability_FACILITY_CAPABILITY_EXECUTE_COMMAND, "", "open-exit"},
		{domain.FacilityCapabilityTerminalTransition, persistencev1.FacilityCapability_FACILITY_CAPABILITY_TERMINAL_TRANSITION, "", "remote-channel"},
		{domain.FacilityCapabilityRunRecoveryProgram, persistencev1.FacilityCapability_FACILITY_CAPABILITY_RUN_RECOVERY_PROGRAM, "", "run-air-76"},
		{domain.FacilityCapabilityHack, persistencev1.FacilityCapability_FACILITY_CAPABILITY_HACK, "", ""},
	}
	blockStart := len(changes)
	for index, capability := range capabilities {
		changes = append(changes, domain.FacilityChange{
			Sequence: uint64(23 - index), DeviceID: "ventilation-main", OccurredAtUnixMs: at - int64(17+index),
			PlayerRefusal: &domain.FacilityChangePlayerRefusal{
				TerminalID: "t_demo", CommandID: capability.command, Reason: domain.FacilityChangeRefusalFaultBlocked,
				EntryID: capability.entryID, Capability: capability.native,
				ConditionIDs: []string{"air-spore-bloom", "grid-unpowered"}, Attempts: uint32(index + 1),
			},
		})
	}
	state := &domain.MasterCoordinationState{Revision: 51, FacilityRevision: new(uint64(9)), FacilityChanges: changes}

	semantic := coordinationStateToPrivate(state)
	require.Len(t, semantic.GetFacilityChanges(), len(changes))
	wantVariants := []any{
		&privatev1.FacilityChange_Transition{}, &privatev1.FacilityChange_Forced{},
		&privatev1.FacilityChange_Fault{}, &privatev1.FacilityChange_Fault{},
		&privatev1.FacilityChange_Reset_{}, &privatev1.FacilityChange_Reset_{},
		&privatev1.FacilityChange_SceneReset{}, &privatev1.FacilityChange_SceneReset{},
		&privatev1.FacilityChange_PlayerCommand{},
	}
	for index, want := range wantVariants {
		require.IsType(t, want, semantic.GetFacilityChanges()[index].GetChange(), "entry %d variant", index)
	}
	require.Equal(t, privatev1.FacilityChangeActor_FACILITY_CHANGE_ACTOR_AGENT, semantic.GetFacilityChanges()[0].GetActor())
	require.Equal(t, privatev1.FacilityChangeActor_FACILITY_CHANGE_ACTOR_OVERSEER, semantic.GetFacilityChanges()[1].GetActor())
	require.Equal(t, privatev1.FacilityChangeActor_FACILITY_CHANGE_ACTOR_UNSPECIFIED, semantic.GetFacilityChanges()[2].GetActor(),
		"an entry without an actor stays unspecified")
	require.Empty(t, cmp.Diff(&privatev1.FacilityChange{
		Sequence: 32, DeviceId: "vault-door-main", OccurredAtUnixMs: at - 8,
		Change: &privatev1.FacilityChange_PlayerCommand{PlayerCommand: &privatev1.FacilityChangePlayerCommand{
			TerminalId: "t_demo", CommandId: "open-exit", TransitionId: "open", FromStateId: "sealed", ToStateId: "open",
		}},
	}, semantic.GetFacilityChanges()[refusalStart-1], protocmp.Transform()))
	for index, reason := range reasons {
		entry := semantic.GetFacilityChanges()[refusalStart+index]
		require.IsType(t, &privatev1.FacilityChange_PlayerRefusal{}, entry.GetChange())
		require.Equal(t, reason.semantic, entry.GetPlayerRefusal().GetReason(), "reason %q", reason.native)
	}

	for index, capability := range capabilities {
		refusal := semantic.GetFacilityChanges()[blockStart+index].GetPlayerRefusal()
		require.Equal(t, capability.semantic, refusal.GetCapability(), "capability %q", capability.native)
		require.Equal(t, capability.entryID, refusal.GetEntryId())
		require.Equal(t, []string{"air-spore-bloom", "grid-unpowered"}, refusal.GetConditionIds())
		require.Equal(t, uint32(index+1), refusal.GetAttempts())
	}

	require.Empty(t, cmp.Diff(state, coordinationStateFromPrivate(privateWireCopy(t, semantic))))
	require.Empty(t, cmp.Diff(state, routeCoordinationEvent(state)))
	semantic.GetFacilityChanges()[blockStart].GetPlayerRefusal().ConditionIds[0] = "mutated"
	require.Equal(t, "air-spore-bloom", state.FacilityChanges[blockStart].PlayerRefusal.ConditionIDs[0], "projection must detach refusal faults")

	routed := coordinationStateFromPrivate(semantic)
	semantic.GetFacilityChanges()[4].GetReset_().ConditionIds[0] = "mutated"
	require.Equal(t, "door-alarm", state.FacilityChanges[4].Reset.ConditionIDs[0], "projection must detach the source")
	require.Equal(t, "door-alarm", routed.FacilityChanges[4].Reset.ConditionIDs[0], "routing must detach the projection")

	unknown := routeCoordinationEvent(&domain.MasterCoordinationState{Revision: 52, FacilityChanges: []domain.FacilityChange{{
		Sequence: 41, DeviceID: "vault-door-main", OccurredAtUnixMs: at,
		PlayerRefusal: &domain.FacilityChangePlayerRefusal{TerminalID: "t_demo", CommandID: "open-exit", Reason: "bogus"},
	}}})
	require.Len(t, unknown.FacilityChanges, 1)
	require.Equal(t, domain.FacilityChangeRefusalUnspecified, unknown.FacilityChanges[0].PlayerRefusal.Reason)

	empty := routeCoordinationEvent(&domain.MasterCoordinationState{Revision: 53})
	require.Nil(t, empty.FacilityChanges, "an empty feed must stay omitted")
}

// privateWireCopy marshals message and decodes it into a new message of the
// same type, so a round trip exercises the wire field numbers.
func privateWireCopy[M proto.Message](t *testing.T, message M) M {
	t.Helper()
	wire, err := proto.Marshal(message)
	require.NoError(t, err)
	decoded := message.ProtoReflect().New().Interface().(M)
	require.NoError(t, proto.Unmarshal(wire, decoded))
	return decoded
}

func TestPresentationResultAdaptersRoundTripEveryRuleKindConditionAndValue(t *testing.T) {
	t.Parallel()

	rule := func(kind live.PresentationRuleKind, precedence uint32) live.PresentationRule {
		return live.PresentationRule{Kind: kind, Precedence: precedence}
	}
	authored := rule(live.PresentationRuleKindAuthoredName, 1)
	authored.Text, authored.ConditionHolds = "Open door", true
	afterExecution := rule(live.PresentationRuleKindNameAfterExecution, 2)
	afterExecution.Text = "Door open"
	afterExecution.Condition.CommandExecuted = &live.CommandExecutedCondition{TerminalID: "t-1", CommandID: "c-1"}
	stateName := rule(live.PresentationRuleKindStateName, 3)
	stateName.Text, stateName.ConditionHolds, stateName.PlayersSee = "Door already open", true, true
	stateName.Condition.DeviceState = &domain.FacilityStateEquality{DeviceID: "door", StateID: "open"}
	visibility := rule(live.PresentationRuleKindStateVisibility, 1)
	visibility.Effect = live.PresentationRuleEffectVisible
	visibility.Condition.DeviceState = &domain.FacilityStateEquality{DeviceID: "door", StateID: "open"}
	forced := rule(live.PresentationRuleKindDiagnosticForcedVisibility, 2)
	forced.Effect, forced.PlayersSee = live.PresentationRuleEffectVisible, true
	forced.Condition.DiagnosticActive = &live.DiagnosticActiveCondition{ConditionID: "fault"}
	availability := rule(live.PresentationRuleKindStateAvailability, 1)
	availability.Effect = live.PresentationRuleEffectAvailable
	block := rule(live.PresentationRuleKindDiagnosticCapabilityBlock, 2)
	block.Effect, block.ConditionHolds, block.PlayersSee = live.PresentationRuleEffectUnavailable, true, true
	block.Condition.DiagnosticActive = &live.DiagnosticActiveCondition{ConditionID: "fault"}
	texts := []live.PresentationRule{
		rule(live.PresentationRuleKindInitialText, 1), rule(live.PresentationRuleKindTextAfterExecution, 2),
		rule(live.PresentationRuleKindStateText, 3), rule(live.PresentationRuleKindDiagnosticSubstitution, 4),
	}
	texts[0].Text = ""
	texts[3].Text, texts[3].PlayersSee = "SIGNAL LOST", true
	result := PresentationResult{
		OK: true, SessionRevision: 3, FacilityRevision: 2, AuthoringRevision: 5,
		Terminals: []live.TerminalExplanation{{TerminalID: "t-1", Nodes: []live.NodeExplanation{
			{
				NodeID: "c-1", PlayerName: "Door already open", Visible: true, Available: new(false),
				NameRules:         []live.PresentationRule{authored, afterExecution, stateName},
				VisibilityRules:   []live.PresentationRule{visibility, forced},
				AvailabilityRules: []live.PresentationRule{availability, block},
			},
			{NodeID: "e-1", PlayerName: "Log", Visible: true, NameRules: []live.PresentationRule{},
				VisibilityRules: []live.PresentationRule{}, AvailabilityRules: []live.PresentationRule{},
				Blocks: []live.BlockExplanation{{BlockID: "b-1", PlayerText: "SIGNAL LOST", TextRules: texts}}},
		}}},
	}

	semantic := presentationResultToPrivate(result)
	prototest.Message{}.Test(t, semantic.ProtoReflect().Type())
	require.Empty(t, cmp.Diff(semantic, proto.Clone(semantic), protocmp.Transform()))
	require.Empty(t, cmp.Diff(result, presentationResultFromPrivate(semantic)))
	require.IsType(t, &privatev1.PresentationRule_Text{}, semantic.GetTerminals()[0].GetNodes()[1].GetBlocks()[0].GetTextRules()[0].GetValue(),
		"an empty text is still a text value, never an effect")

	failed := presentationResultFromPrivate(presentationResultToPrivate(PresentationResult{
		Failure: domain.FacilityFailureStaleRevision, AuthoringRevision: 6, Terminals: []live.TerminalExplanation{},
	}))
	require.Equal(t, domain.FacilityFailureStaleRevision, failed.Failure)
	require.Equal(t, uint64(6), failed.AuthoringRevision)
}

func TestFacilityPreviewAdaptersRoundTripCurrentViewAndDifferences(t *testing.T) {
	t.Parallel()

	preview := domain.FacilityPreview{
		ExpectedFacilityRevision: 2, ExpectedAuthoringRevision: 5, TerminalID: "t-1",
		DeviceState: &domain.FacilityDeviceStatePreview{DeviceID: "door", StateID: "open"},
	}
	semanticRequest, err := facilityPreviewRequestToPrivate(preview)
	require.NoError(t, err)
	routedRequest, err := facilityPreviewRequestFromPrivate(semanticRequest)
	require.NoError(t, err)
	require.Equal(t, preview, routedRequest)

	differences := []live.PreviewDifference{
		{Kind: live.PreviewDifferenceNameChanged, NodeID: "c-1", Before: new("Open"), After: new("Opened")},
		{Kind: live.PreviewDifferenceTextChanged, NodeID: "e-1", BlockID: new("b-1"), Before: new(""), After: new("OPEN")},
		{Kind: live.PreviewDifferenceAppears, NodeID: "e-2", After: new("ROUTE")},
		{Kind: live.PreviewDifferenceDisappears, NodeID: "e-3", Before: new("SEALED")},
		{Kind: live.PreviewDifferenceBecomesAvailable, NodeID: "c-2"},
		{Kind: live.PreviewDifferenceBecomesUnavailable, NodeID: "c-3"},
	}
	semanticResult := facilityPreviewResultToPrivate(controlservice.FacilityPreviewResult{
		OK: true, FacilityRevision: 2, Differences: differences,
	})
	routedResult, err := facilityPreviewResultFromPrivate(semanticResult)
	require.NoError(t, err)
	require.Empty(t, cmp.Diff(differences, routedResult.Differences))
	require.NotNil(t, semanticResult.GetDifferences()[1].Before, "an empty before text must keep its presence")
}

func TestFacilityOperationResultFromPrivateRejectsMalformedCanonicalSession(t *testing.T) {
	t.Parallel()

	result, err := facilityOperationResultFromPrivate(&privatev1.FacilityOperationResult{
		Ok: true, Changed: true, CorrelationId: "authoring-malformed",
		SessionRevision: 18, PreviousFacilityRevision: 7, ResultingFacilityRevision: 8,
		Session: &persistencev1.Session{Version: -1},
	}, domain.FacilityOperationResult{})

	require.Error(t, err)
	require.Nil(t, result)
}

func TestFacilityDependencyReportAdaptersRoundTripTypedStableReferences(t *testing.T) {
	t.Parallel()

	report := domain.FacilityDependencyReport{
		Target: domain.FacilityEntityReference{
			Kind: domain.FacilityEntityKindDeviceTransition, EntityID: "open", OwnerID: new("security-door"),
		},
		Dependencies: []domain.FacilityDependency{{
			Kind: domain.FacilityDependencyKindCommandAction, SourceID: "unlock-command", TargetID: "open",
			Property: "stateChange.facilityAction.transitions", TerminalID: new("terminal-security"),
		}},
	}

	semantic := facilityDependencyReportToPrivate(report)
	require.Equal(t, privatev1.FacilityEntityKind_FACILITY_ENTITY_KIND_DEVICE_TRANSITION, semantic.GetTarget().GetKind())
	require.NotNil(t, semantic.GetTarget().OwnerId)
	require.Equal(t, privatev1.FacilityDependencyKind_FACILITY_DEPENDENCY_KIND_COMMAND_ACTION, semantic.GetDependencies()[0].GetKind())
	require.NotNil(t, semantic.GetDependencies()[0].TerminalId)
	request := &privatev1.InspectFacilityDependenciesRequest{
		Target: semantic.GetTarget(), ExpectedSessionRevision: 23, ExpectedFacilityRevision: 11,
	}
	clonedRequest := proto.Clone(request).(*privatev1.InspectFacilityDependenciesRequest)
	require.True(t, proto.Equal(request, clonedRequest))
	require.Equal(t, uint64(23), clonedRequest.GetExpectedSessionRevision())
	require.Equal(t, uint64(11), clonedRequest.GetExpectedFacilityRevision())
	require.NotNil(t, clonedRequest.GetTarget().OwnerId)

	result := &privatev1.InspectFacilityDependenciesResult{
		Ok: false, Failure: privatev1.FacilityFailureCode_FACILITY_FAILURE_CODE_MISSING_REFERENCE,
		Issues: []*privatev1.FacilityIssue{{
			Code: privatev1.FacilityFailureCode_FACILITY_FAILURE_CODE_MISSING_REFERENCE, EntityKind: "command",
			EntityId: new("open"), ReferenceKind: new("device-transition"), ReferenceId: new("open"),
		}},
		SessionRevision: 23, FacilityRevision: 11, Report: semantic,
	}
	clonedResult := proto.Clone(result).(*privatev1.InspectFacilityDependenciesResult)
	require.True(t, proto.Equal(result, clonedResult))
	require.Equal(t, privatev1.FacilityFailureCode_FACILITY_FAILURE_CODE_MISSING_REFERENCE, clonedResult.GetIssues()[0].GetCode())
	require.NotNil(t, clonedResult.GetIssues()[0].EntityId)
	require.NotNil(t, clonedResult.GetIssues()[0].ReferenceKind)
	require.NotNil(t, clonedResult.GetIssues()[0].ReferenceId)

	routed := facilityDependencyReportFromPrivate(semantic)
	require.Equal(t, report, routed)
	semantic.Target.EntityId = "mutated"
	semantic.Dependencies[0].SourceId = "mutated"
	require.Equal(t, "open", report.Target.EntityID)
	require.Equal(t, "unlock-command", report.Dependencies[0].SourceID)

	withoutOwner := facilityEntityReferenceToPrivate(domain.FacilityEntityReference{
		Kind: domain.FacilityEntityKindDevice, EntityID: "security-door",
	})
	require.Nil(t, withoutOwner.OwnerId)
	require.Nil(t, facilityEntityReferenceFromPrivate(withoutOwner).OwnerID)
}

func TestFacilityPrivateJSONIsLowerCamelAndRedactsPendingActionInternals(t *testing.T) {
	t.Parallel()

	operationJSON, err := json.Marshal(domain.FacilityOperationResult{
		OK: true, Changed: true, CorrelationID: "operation-1",
		Issues:          []domain.FacilityIssue{{Code: domain.FacilityFailureConflict, EntityKind: "device"}},
		SessionRevision: 4, PreviousFacilityRevision: 2, ResultingFacilityRevision: 3,
		AffectedDeviceIDs: []string{"door"}, AffectedConditionIDs: []string{"alarm"},
	})
	require.NoError(t, err)
	var operationFields map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(operationJSON, &operationFields))
	require.Contains(t, operationFields, "ok")
	require.Contains(t, operationFields, "correlationId")
	require.Contains(t, operationFields, "affectedDeviceIds")
	require.NotContains(t, operationFields, "OK")
	require.NotContains(t, operationFields, "CorrelationID")

	pendingJSON, err := json.Marshal(domain.PendingFacilityAction{
		ExpectedFacilityRevision: 3,
		ActionFingerprint:        "must-not-cross-desktop",
		TransitionRequests: []domain.FacilityTransitionRequest{{
			DeviceID: "door", TransitionID: "secret-transition",
		}},
		ExpectedSourceStates: []domain.FacilityStateEquality{{DeviceID: "door", StateID: "sealed"}},
		AffectedConditionIDs: []string{"alarm"},
		RecoveryProgramID:    new("restore-door"),
	})
	require.NoError(t, err)
	var pendingFields map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(pendingJSON, &pendingFields))
	require.Len(t, pendingFields, 4)
	require.Contains(t, pendingFields, "expectedFacilityRevision")
	require.Contains(t, pendingFields, "deviceIds")
	require.Contains(t, pendingFields, "conditionIds")
	require.Contains(t, pendingFields, "recoveryProgramId")
	require.NotContains(t, string(pendingJSON), "must-not-cross-desktop")
	require.NotContains(t, string(pendingJSON), "secret-transition")
	require.NotContains(t, string(pendingJSON), "sealed")
}

func TestFacilityOperationResultConversionRejectsInvalidCanonicalSession(t *testing.T) {
	t.Parallel()

	semantic, err := facilityOperationResultToPrivate(domain.FacilityOperationResult{
		OK: true, Changed: true, Session: &domain.Session{},
	})
	require.Error(t, err)
	require.Nil(t, semantic)

	success := facilityDependencyInspectionResultFromPrivate(&privatev1.InspectFacilityDependenciesResult{Ok: true})
	require.Empty(t, success.Failure)
}
func TestPublicFacilityPresentationDescriptorsAreSafeAndAdditive(t *testing.T) {
	t.Parallel()

	file := playerv1.File_fallout_terminal_player_v1_terminal_proto
	assertAdditiveDescriptorField(t, file.Messages().ByName("ContentCommand"), "available", 2, protoreflect.BoolKind, false, true)
	assertAdditiveDescriptorField(t, file.Messages().ByName("LiveTerminal"), "effects", 11, protoreflect.EnumKind, true, false)
	assertDescriptorEnum(t, file, "TerminalPresentationEffect", []string{
		"TERMINAL_PRESENTATION_EFFECT_UNSPECIFIED",
		"TERMINAL_PRESENTATION_EFFECT_DISPLAY_UNSTABLE",
	})
	require.Nil(t, file.Messages().ByName("Facility"))
	require.Nil(t, file.Messages().ByName("FacilityIssue"))
}

func assertDescriptorFields(t *testing.T, file protoreflect.FileDescriptor, messageName protoreflect.Name, expected map[protoreflect.Name]protoreflect.FieldNumber) {
	t.Helper()

	message := file.Messages().ByName(messageName)
	require.NotNil(t, message, "%s must be declared in %s", messageName, file.Path())
	require.Equal(t, len(expected), message.Fields().Len(), "%s field count drifted", message.FullName())
	for name, number := range expected {
		field := message.Fields().ByName(name)
		require.NotNil(t, field, "%s must expose %s", message.FullName(), name)
		require.Equal(t, number, field.Number(), "%s.%s field number drifted", message.FullName(), name)
	}
}

func assertAdditiveDescriptorField(t *testing.T, message protoreflect.MessageDescriptor, name protoreflect.Name, number protoreflect.FieldNumber, kind protoreflect.Kind, list, presence bool) {
	t.Helper()

	require.NotNil(t, message)
	field := message.Fields().ByName(name)
	require.NotNil(t, field, "%s must expose additive field %s", message.FullName(), name)
	require.Equal(t, number, field.Number(), "%s.%s field number drifted", message.FullName(), name)
	require.Equal(t, kind, field.Kind(), "%s.%s kind drifted", message.FullName(), name)
	require.Equal(t, list, field.IsList(), "%s.%s list cardinality drifted", message.FullName(), name)
	require.Equal(t, presence, field.HasPresence(), "%s.%s presence drifted", message.FullName(), name)
}

func assertDescriptorEnum(t *testing.T, file protoreflect.FileDescriptor, enumName protoreflect.Name, expected []string) {
	t.Helper()

	descriptor := file.Enums().ByName(enumName)
	require.NotNil(t, descriptor, "%s must be declared in %s", enumName, file.Path())
	require.Equal(t, expected, descriptorEnumNames(descriptor))
}

func TestLogAccessResultIsPrivateAndAdditive(t *testing.T) {
	t.Parallel()
	descriptor := (&privatev1.LogAccessResult{}).ProtoReflect().Descriptor()
	require.Equal(t, "fallout.terminal.private.v1.LogAccessResult", string(descriptor.FullName()))
	fields := descriptor.Fields()
	require.Equal(t, 4, fields.Len())
	require.Equal(t, "ok", string(fields.Get(0).Name()))
	require.Equal(t, "error", string(fields.Get(1).Name()))
	require.Equal(t, "directory_path", string(fields.Get(2).Name()))
	require.Equal(t, "active_log_path", string(fields.Get(3).Name()))
	require.Nil(t, (&playerv1.PlayerState{}).ProtoReflect().Descriptor().ParentFile().Messages().ByName("LogAccessResult"))
}

func TestApplicationUpdateSnapshotProtoNativeRoundTripEveryState(t *testing.T) {
	t.Parallel()

	states := []struct {
		model    updateservice.UpdateState
		semantic privatev1.ApplicationUpdateState
		native   string
	}{
		{updateservice.UpdateStateDisabled, privatev1.ApplicationUpdateState_APPLICATION_UPDATE_STATE_DISABLED, "disabled"},
		{updateservice.UpdateStateIdle, privatev1.ApplicationUpdateState_APPLICATION_UPDATE_STATE_IDLE, "idle"},
		{updateservice.UpdateStateChecking, privatev1.ApplicationUpdateState_APPLICATION_UPDATE_STATE_CHECKING, "checking"},
		{updateservice.UpdateStateCurrent, privatev1.ApplicationUpdateState_APPLICATION_UPDATE_STATE_CURRENT, "current"},
		{updateservice.UpdateStateAvailable, privatev1.ApplicationUpdateState_APPLICATION_UPDATE_STATE_AVAILABLE, "available"},
		{updateservice.UpdateStateDeferred, privatev1.ApplicationUpdateState_APPLICATION_UPDATE_STATE_DEFERRED, "deferred"},
		{updateservice.UpdateStateDownloading, privatev1.ApplicationUpdateState_APPLICATION_UPDATE_STATE_DOWNLOADING, "downloading"},
		{updateservice.UpdateStateVerifying, privatev1.ApplicationUpdateState_APPLICATION_UPDATE_STATE_VERIFYING, "verifying"},
		{updateservice.UpdateStateStaging, privatev1.ApplicationUpdateState_APPLICATION_UPDATE_STATE_STAGING, "staging"},
		{updateservice.UpdateStateReadyToRestart, privatev1.ApplicationUpdateState_APPLICATION_UPDATE_STATE_READY_TO_RESTART, "ready-to-restart"},
		{updateservice.UpdateStateApplying, privatev1.ApplicationUpdateState_APPLICATION_UPDATE_STATE_APPLYING, "applying"},
		{updateservice.UpdateStateFailed, privatev1.ApplicationUpdateState_APPLICATION_UPDATE_STATE_FAILED, "failed"},
	}

	for _, test := range states {
		t.Run(test.native, func(t *testing.T) {
			t.Parallel()

			snapshot := updateservice.UpdateSnapshot{
				Revision:         19,
				AttemptID:        "attempt-19",
				State:            test.model,
				InstalledVersion: "2.18.0",
				AvailableVersion: "2.19.0",
				ReleaseNotes:     "Safe release notes",
				Progress: updateservice.UpdateProgress{
					BytesDownloaded:   1024,
					DownloadSize:      2048,
					DownloadSizeKnown: true,
				},
			}

			semantic := applicationUpdateSnapshotToPrivate(snapshot)
			require.Equal(t, test.semantic, semantic.GetState())
			require.Equal(t, privatev1.ApplicationUpdateState_APPLICATION_UPDATE_STATE_UNSPECIFIED, applicationUpdateStateToPrivate("unknown"))
			require.Empty(t, applicationUpdateStateFromPrivate(privatev1.ApplicationUpdateState_APPLICATION_UPDATE_STATE_UNSPECIFIED))

			native := applicationUpdateSnapshotFromPrivate(semantic)
			require.Equal(t, ApplicationUpdateSnapshot{
				Revision:         19,
				AttemptID:        "attempt-19",
				State:            test.native,
				InstalledVersion: "2.18.0",
				AvailableVersion: "2.19.0",
				ReleaseNotes:     "Safe release notes",
				BytesDownloaded:  1024,
				DownloadSize:     new(uint64(2048)),
			}, native)
		})
	}
}

func TestApplicationUpdateSnapshotRoundTripPreservesOptionalPresenceAndSafeFailure(t *testing.T) {
	t.Parallel()

	snapshot := updateservice.UpdateSnapshot{
		Revision:         27,
		AttemptID:        "attempt-27",
		State:            updateservice.UpdateStateFailed,
		InstalledVersion: "2.18.0",
		AvailableVersion: "2.19.0",
		ReleaseNotes:     "Security and reliability fixes.",
		Progress: updateservice.UpdateProgress{
			BytesDownloaded:   4096,
			DownloadSize:      8192,
			DownloadSizeKnown: true,
		},
		Failure: updateservice.UpdateFailure{
			Stage:          updateservice.FailureStageVerify,
			Message:        "The downloaded update could not be verified.",
			RecoveryAction: "Keep working and try the update again.",
		},
	}

	semantic := applicationUpdateSnapshotToPrivate(snapshot)
	fields := semantic.ProtoReflect().Descriptor().Fields()
	for _, field := range []protoreflect.Name{"attempt_id", "available_version", "release_notes", "download_size", "error_message", "recovery_action"} {
		require.True(t, semantic.ProtoReflect().Has(fields.ByName(field)), "%s must retain protobuf presence", field)
	}
	require.Equal(t, privatev1.ApplicationUpdateFailureStage_APPLICATION_UPDATE_FAILURE_STAGE_VERIFY, semantic.GetFailedStage())

	native := applicationUpdateSnapshotFromPrivate(semantic)
	require.Equal(t, "verify", native.FailedStage)
	require.Equal(t, "The downloaded update could not be verified.", native.ErrorMessage)
	require.Equal(t, "Keep working and try the update again.", native.RecoveryAction)
	require.NotNil(t, native.DownloadSize)
	require.Equal(t, uint64(8192), *native.DownloadSize)

	raw, err := json.Marshal(native)
	require.NoError(t, err)
	var exposed map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(raw, &exposed))
	require.ElementsMatch(t, []string{
		"revision", "attemptId", "state", "installedVersion", "availableVersion", "releaseNotes",
		"bytesDownloaded", "downloadSize", "failedStage", "errorMessage", "recoveryAction",
	}, applicationUpdateMapKeys(exposed))
	for _, forbidden := range []string{"providerUrl", "assetId", "digest", "path", "helper", "credential", "authorization", "rawResponse", "userContent"} {
		require.NotContains(t, exposed, forbidden)
	}
}

func TestApplicationUpdateSnapshotRoundTripOmitsEveryAbsentOptionalField(t *testing.T) {
	t.Parallel()

	semantic := applicationUpdateSnapshotToPrivate(updateservice.UpdateSnapshot{
		Revision:         1,
		State:            updateservice.UpdateStateIdle,
		InstalledVersion: "2.18.0",
	})
	fields := semantic.ProtoReflect().Descriptor().Fields()
	for _, field := range []protoreflect.Name{"attempt_id", "available_version", "release_notes", "download_size", "error_message", "recovery_action"} {
		require.False(t, semantic.ProtoReflect().Has(fields.ByName(field)), "%s must remain absent", field)
	}

	native := applicationUpdateSnapshotFromPrivate(semantic)
	require.Nil(t, native.DownloadSize)
	raw, err := json.Marshal(native)
	require.NoError(t, err)
	var exposed map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(raw, &exposed))
	for _, absent := range []string{"attemptId", "availableVersion", "releaseNotes", "downloadSize", "failedStage", "errorMessage", "recoveryAction"} {
		require.NotContains(t, exposed, absent)
	}
}

func TestApplicationUpdateFailureStagesRoundTripExactly(t *testing.T) {
	t.Parallel()

	tests := []struct {
		model    updateservice.FailureStage
		semantic privatev1.ApplicationUpdateFailureStage
		native   string
	}{
		{updateservice.FailureStageCheck, privatev1.ApplicationUpdateFailureStage_APPLICATION_UPDATE_FAILURE_STAGE_CHECK, "check"},
		{updateservice.FailureStageDownload, privatev1.ApplicationUpdateFailureStage_APPLICATION_UPDATE_FAILURE_STAGE_DOWNLOAD, "download"},
		{updateservice.FailureStageVerify, privatev1.ApplicationUpdateFailureStage_APPLICATION_UPDATE_FAILURE_STAGE_VERIFY, "verify"},
		{updateservice.FailureStageStage, privatev1.ApplicationUpdateFailureStage_APPLICATION_UPDATE_FAILURE_STAGE_STAGE, "stage"},
		{updateservice.FailureStageApply, privatev1.ApplicationUpdateFailureStage_APPLICATION_UPDATE_FAILURE_STAGE_APPLY, "apply"},
		{updateservice.FailureStageRelaunch, privatev1.ApplicationUpdateFailureStage_APPLICATION_UPDATE_FAILURE_STAGE_RELAUNCH, "relaunch"},
		{updateservice.FailureStageRecovery, privatev1.ApplicationUpdateFailureStage_APPLICATION_UPDATE_FAILURE_STAGE_RECOVERY, "recovery"},
	}
	for _, test := range tests {
		t.Run(test.native, func(t *testing.T) {
			t.Parallel()
			require.Equal(t, test.semantic, applicationUpdateFailureStageToPrivate(test.model))
			require.Equal(t, test.native, applicationUpdateFailureStageFromPrivate(test.semantic))
		})
	}
	require.Equal(t, privatev1.ApplicationUpdateFailureStage_APPLICATION_UPDATE_FAILURE_STAGE_UNSPECIFIED, applicationUpdateFailureStageToPrivate("unknown"))
	require.Empty(t, applicationUpdateFailureStageFromPrivate(privatev1.ApplicationUpdateFailureStage_APPLICATION_UPDATE_FAILURE_STAGE_UNSPECIFIED))
}

func TestApplicationUpdateDecisionRequestsRoundTripEveryAllowedDecision(t *testing.T) {
	t.Parallel()

	for _, decision := range []string{"accept", "defer"} {
		t.Run("offer "+decision, func(t *testing.T) {
			t.Parallel()
			payload := ApplicationUpdateOfferDecisionPayload{AttemptID: "attempt-offer", Decision: decision}
			routed, err := routeApplicationUpdateOfferDecisionRequest(payload)
			require.NoError(t, err)
			require.Equal(t, payload, routed)
		})
	}
	for _, decision := range []string{"restart", "postpone"} {
		t.Run("restart "+decision, func(t *testing.T) {
			t.Parallel()
			payload := ApplicationUpdateRestartDecisionPayload{AttemptID: "attempt-restart", Decision: decision}
			routed, err := routeApplicationUpdateRestartDecisionRequest(payload)
			require.NoError(t, err)
			require.Equal(t, payload, routed)
		})
	}

	_, err := routeApplicationUpdateOfferDecisionRequest(ApplicationUpdateOfferDecisionPayload{AttemptID: "attempt", Decision: "download"})
	require.ErrorContains(t, err, "unsupported application update offer decision")
	_, err = routeApplicationUpdateRestartDecisionRequest(ApplicationUpdateRestartDecisionPayload{AttemptID: "attempt", Decision: "apply"})
	require.ErrorContains(t, err, "unsupported application update restart decision")
}

func TestApplicationUpdateCommandResultProtoNativeRoundTripPreservesOptionalError(t *testing.T) {
	t.Parallel()

	snapshot := ApplicationUpdateSnapshot{Revision: 31, State: "failed", InstalledVersion: "2.18.0", FailedStage: "check", ErrorMessage: "Update service is unavailable."}
	result := ApplicationUpdateCommandResult{OK: false, Error: "The update request could not be completed.", Snapshot: snapshot}
	semantic := applicationUpdateCommandResultToPrivate(result)
	require.True(t, semantic.ProtoReflect().Has(semantic.ProtoReflect().Descriptor().Fields().ByName("error")))
	require.Equal(t, result, applicationUpdateCommandResultFromPrivate(semantic))

	withoutError := ApplicationUpdateCommandResult{OK: true, Snapshot: ApplicationUpdateSnapshot{Revision: 32, State: "deferred", InstalledVersion: "2.18.0"}}
	semantic = applicationUpdateCommandResultToPrivate(withoutError)
	require.False(t, semantic.ProtoReflect().Has(semantic.ProtoReflect().Descriptor().Fields().ByName("error")))
	require.Equal(t, withoutError, applicationUpdateCommandResultFromPrivate(semantic))
}

func applicationUpdateMapKeys[V any](values map[string]V) []string {
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	return keys
}

func TestPublicAccessDescriptorsAreExactAndSecretSurfacesStayNarrow(t *testing.T) {
	t.Parallel()

	messages := []struct {
		message proto.Message
		fields  []string
	}{
		{&configv1.PublicAccessPreferences{}, []string{"version", "enabled_preference", "reserved_domain", "username", "provider_token_present_hint", "player_password_present_hint", "revision"}},
		{&privatev1.PublicAccessStatus{}, []string{"state", "generation", "settings_revision", "public_url", "error_category", "error_message"}},
		{&privatev1.PublicAccessSnapshot{}, []string{"preferences", "provider_token_presence", "player_password_presence", "status"}},
		{&privatev1.GetPublicAccessRequest{}, []string{}},
		{&privatev1.PublicAccessStatusEvent{}, []string{"snapshot"}},
		{&privatev1.PublicAccessCommandResult{}, []string{"ok", "error", "snapshot"}},
		{&privatev1.SavePublicAccessSettingsRequest{}, []string{"expected_revision", "enabled_preference", "reserved_domain", "username", "replacement_provider_token", "delete_provider_token", "replacement_player_password", "delete_player_password"}},
		{&privatev1.GeneratePlayerPasswordRequest{}, []string{"expected_revision"}},
		{&privatev1.GeneratedPlayerPasswordResult{}, []string{"ok", "error", "generated_password", "settings_revision"}},
		{&privatev1.PublicAccessCommandRequest{}, []string{"expected_revision"}},
	}
	for _, test := range messages {
		descriptor := test.message.ProtoReflect().Descriptor()
		prototest.Message{}.Test(t, test.message.ProtoReflect().Type())
		actual := make([]string, 0, descriptor.Fields().Len())
		for index := range descriptor.Fields().Len() {
			actual = append(actual, string(descriptor.Fields().Get(index).Name()))
		}
		require.Equal(t, test.fields, actual, "descriptor drifted for %s", descriptor.FullName())
	}

	save := (&privatev1.SavePublicAccessSettingsRequest{}).ProtoReflect().Descriptor()
	require.NotNil(t, save.Oneofs().ByName("provider_token_change"))
	require.NotNil(t, save.Oneofs().ByName("player_password_change"))
	nonsyntheticOneofs := 0
	for index := range save.Oneofs().Len() {
		if !save.Oneofs().Get(index).IsSynthetic() {
			nonsyntheticOneofs++
		}
	}
	require.Equal(t, 2, nonsyntheticOneofs)

	assertEnum := func(message proto.Message, field string, names []string) {
		t.Helper()
		descriptor := message.ProtoReflect().Descriptor().Fields().ByName(protoreflect.Name(field)).Enum()
		actual := make([]string, 0, descriptor.Values().Len())
		for index := range descriptor.Values().Len() {
			value := descriptor.Values().Get(index)
			require.Equal(t, protoreflect.EnumNumber(index), value.Number())
			actual = append(actual, string(value.Name()))
		}
		require.Equal(t, names, actual)
	}
	assertEnum(&privatev1.PublicAccessStatus{}, "state", []string{
		"PUBLIC_ACCESS_LIFECYCLE_STATE_UNSPECIFIED", "PUBLIC_ACCESS_LIFECYCLE_STATE_DISABLED",
		"PUBLIC_ACCESS_LIFECYCLE_STATE_STARTING", "PUBLIC_ACCESS_LIFECYCLE_STATE_READY",
		"PUBLIC_ACCESS_LIFECYCLE_STATE_STOPPING", "PUBLIC_ACCESS_LIFECYCLE_STATE_FAILED",
	})
	assertEnum(&privatev1.PublicAccessSnapshot{}, "provider_token_presence", []string{
		"SECRET_PRESENCE_UNSPECIFIED", "SECRET_PRESENCE_ABSENT", "SECRET_PRESENCE_PRESENT", "SECRET_PRESENCE_UNKNOWN",
	})
	assertEnum(&privatev1.PublicAccessStatus{}, "error_category", []string{
		"PUBLIC_ACCESS_ERROR_CATEGORY_UNSPECIFIED", "PUBLIC_ACCESS_ERROR_CATEGORY_VALIDATION",
		"PUBLIC_ACCESS_ERROR_CATEGORY_SETTINGS_CORRUPT", "PUBLIC_ACCESS_ERROR_CATEGORY_SECRET_STORE_LOCKED",
		"PUBLIC_ACCESS_ERROR_CATEGORY_SECRET_STORE_DENIED", "PUBLIC_ACCESS_ERROR_CATEGORY_SECRET_STORE_UNAVAILABLE",
		"PUBLIC_ACCESS_ERROR_CATEGORY_CREDENTIAL_MISSING", "PUBLIC_ACCESS_ERROR_CATEGORY_PROVIDER_AUTHENTICATION",
		"PUBLIC_ACCESS_ERROR_CATEGORY_DOMAIN_UNAVAILABLE", "PUBLIC_ACCESS_ERROR_CATEGORY_NETWORK_UNAVAILABLE",
		"PUBLIC_ACCESS_ERROR_CATEGORY_TIMEOUT", "PUBLIC_ACCESS_ERROR_CATEGORY_PROVIDER_FAILURE",
		"PUBLIC_ACCESS_ERROR_CATEGORY_SHUTDOWN_TIMEOUT", "PUBLIC_ACCESS_ERROR_CATEGORY_CONFLICT",
	})

	for _, message := range []proto.Message{
		&configv1.PublicAccessPreferences{}, &privatev1.PublicAccessStatus{},
		&privatev1.PublicAccessSnapshot{}, &privatev1.PublicAccessStatusEvent{},
		&privatev1.PublicAccessCommandResult{}, &privatev1.PublicAccessCommandRequest{},
	} {
		descriptor := message.ProtoReflect().Descriptor()
		for index := range descriptor.Fields().Len() {
			name := strings.ToLower(string(descriptor.Fields().Get(index).Name()))
			isOpaquePresence := strings.HasSuffix(name, "_presence") || strings.HasSuffix(name, "_present_hint")
			if !isOpaquePresence {
				require.NotContains(t, name, "password", "%s must be reusable and secret-free", descriptor.FullName())
				require.NotContains(t, name, "token", "%s must be reusable and secret-free", descriptor.FullName())
			}
		}
	}

	protoregistry.GlobalFiles.RangeFiles(func(file protoreflect.FileDescriptor) bool {
		if !strings.HasPrefix(file.Path(), "fallout/terminal/player/v1/") {
			return true
		}
		for index := range file.Imports().Len() {
			path := file.Imports().Get(index).Path()
			require.False(t, strings.Contains(path, "/private/"), "public player schema imports private contract: %s", path)
			require.False(t, strings.Contains(path, "public_access.proto"), "public player schema imports public-access config: %s", path)
		}
		return true
	})
}

func TestLegacyTunnelConfigurationFieldsAreReserved(t *testing.T) {
	t.Parallel()

	file := configv1.File_fallout_terminal_config_v1_config_proto
	assertReserved := func(messageName string, numbers []protoreflect.FieldNumber, names []protoreflect.Name) {
		t.Helper()
		message := file.Messages().ByName(protoreflect.Name(messageName))
		require.NotNil(t, message)
		for _, number := range numbers {
			require.True(t, message.ReservedRanges().Has(number), "%s field %d must be reserved", messageName, number)
			require.Nil(t, message.Fields().ByNumber(number))
		}
		for _, name := range names {
			require.True(t, message.ReservedNames().Has(name), "%s field %s must be reserved", messageName, name)
			require.Nil(t, message.Fields().ByName(name))
		}
	}
	assertReserved("TunnelCredentials", []protoreflect.FieldNumber{1, 2}, []protoreflect.Name{"username", "password"})
	assertReserved("TunnelConfig", []protoreflect.FieldNumber{1, 2, 3, 4, 5, 6, 7, 8}, []protoreflect.Name{
		"enabled", "binary", "domain", "port", "local_url", "startup_timeout_milliseconds", "policy_parent", "credentials",
	})
	assertReserved("ApplicationConfig", []protoreflect.FieldNumber{1, 6}, []protoreflect.Name{"tunnel_enabled", "tunnel"})
}

func TestPrivateDescriptorFieldsAndEnumsHaveExplicitAdapterCoverage(t *testing.T) {
	coverage := []struct {
		message proto.Message
		fields  []string
	}{
		{&privatev1.CommandResult{}, []string{"ok", "error"}},
		{&privatev1.SessionOperationResult{}, []string{"ok", "canceled", "error", "file_path", "session", "authoring_revision"}},
		{&privatev1.PlayerConfigOperationResult{}, []string{"ok", "canceled", "error", "player_config", "session", "state", "player_config_metadata", "authoring_revision"}},
		{&privatev1.CoordinationResult{}, []string{"ok", "error", "state"}},
		{&privatev1.TerminalSwitchResult{}, []string{"ok", "error", "status", "switch_id", "state"}},
		{&privatev1.TerminalActivationRequest{}, []string{"terminal_id", "terminal_name", "tree", "hack_level", "intro_text"}},
		{&privatev1.TerminalSwitchDecisionRequest{}, []string{"switch_id", "choice"}},
		{&privatev1.ResolveCommandExecutionRequest{}, []string{"request_id", "decision"}},
		{&privatev1.ResolveCommandExecutionResult{}, []string{"ok", "error", "state", "facility_result"}},
		{&privatev1.ResolveTerminalNavigationRequest{}, []string{"request_id", "decision"}},
		{&privatev1.ResolveTerminalNavigationResult{}, []string{"ok", "error", "state"}},
		{&privatev1.ResetCommandStateRequest{}, []string{"terminal_id", "command_id"}},
		{&privatev1.SessionStateResult{}, []string{"ok", "error", "revision", "session"}},
		{&privatev1.ReplaceTerminalGroupsRequest{}, []string{"terminal_groups", "expected_session_revision", "expected_coordination_revision"}},
		{&privatev1.ReplaceTerminalGroupsResult{}, []string{"ok", "error", "session_revision", "session", "coordination_state", "authoring_revision"}},
		{&privatev1.SaveAuthoringRequest{}, []string{"session", "expected_authoring_revision", "correlation_id"}},
		{&privatev1.ResetSceneRequest{}, []string{"expected_session_revision", "expected_facility_revision", "correlation_id"}},
		{&privatev1.CommandReference{}, []string{"terminal_id", "command_id"}},
		{&privatev1.DescribePresentationRequest{}, []string{"expected_authoring_revision"}},
		{&privatev1.DescribePresentationResult{}, []string{"ok", "failure", "session_revision", "facility_revision", "authoring_revision", "terminals"}},
		{&privatev1.TerminalPresentation{}, []string{"terminal_id", "nodes"}},
		{&privatev1.NodePresentation{}, []string{"node_id", "player_name", "visible", "available", "name_rules", "visibility_rules", "availability_rules", "blocks"}},
		{&privatev1.BlockPresentation{}, []string{"block_id", "player_text", "text_rules"}},
		{&privatev1.PresentationRule{}, []string{"kind", "precedence", "device_state", "command_executed", "diagnostic_active", "text", "effect", "condition_holds", "players_see"}},
		{&privatev1.CommandExecutedCondition{}, []string{"terminal_id", "command_id"}},
		{&privatev1.DiagnosticActiveCondition{}, []string{"condition_id"}},
		{&privatev1.PreviewDifference{}, []string{"kind", "node_id", "block_id", "before", "after"}},
		{&privatev1.ResetFailedHackRequest{}, []string{"terminal_id", "terminal_name", "tree", "hack_level", "intro_text"}},
		{&privatev1.AddCharacterRequest{}, []string{"display_name", "intelligence", "hacker_perk_available", "expected_revision"}},
		{&privatev1.RenameCharacterRequest{}, []string{"character_id", "display_name", "intelligence", "hacker_perk_available", "expected_revision"}},
		{&privatev1.DeleteCharacterRequest{}, []string{"character_id", "expected_revision"}},
		{&privatev1.RenameLogicalSessionRequest{}, []string{"logical_session_id", "fallback_name"}},
		{&privatev1.AssignCharacterRequest{}, []string{"logical_session_id", "character_id"}},
		{&privatev1.ReleaseCharacterRequest{}, []string{"logical_session_id"}},
		{&privatev1.MoveCharacterRequest{}, []string{"character_id", "destination_session_id"}},
		{&privatev1.SetActiveControllerRequest{}, []string{"logical_session_id"}},
		{&privatev1.OpenUrlRequest{}, []string{"url"}},
		{&privatev1.ServerInformation{}, []string{"local_url", "public_url", "tunnel_enabled", "ip", "port", "tunnel_error", "url"}},
		{&privatev1.RuntimeStatus{}, []string{"server_info", "client_count", "hack_state", "startup_error", "save_state", "requested_revision", "saved_revision", "coordination_state"}},
		{&privatev1.ServerInformationEvent{}, []string{"server_info"}},
		{&privatev1.ClientCountEvent{}, []string{"client_count"}},
		{&privatev1.HackStateEvent{}, []string{"hack_state"}},
		{&privatev1.CoordinationStateEvent{}, []string{"coordination_state"}},
		{&privatev1.SessionStateEvent{}, []string{"revision", "session", "authoring_change", "document_change"}},
		{&privatev1.SessionDocumentChange{}, []string{"opened", "file_path", "authoring_revision"}},
		{&privatev1.CharacterState{}, []string{"character_id", "display_name", "logical_session_id", "intelligence", "hacker_perk_available"}},
		{&privatev1.LogicalSessionState{}, []string{"logical_session_id", "fallback_name", "connected", "active_streams", "character_id", "role"}},
		{&privatev1.BroadcastState{}, []string{"broadcast_id", "active_controller_session_id", "active_terminal_id", "revision"}},
		{&privatev1.PendingTerminalSwitch{}, []string{"switch_id", "terminal_id", "terminal_name", "requested_terminal", "broadcast_id", "source_terminal_id", "target_terminal_id"}},
		{&privatev1.PendingCommandExecution{}, []string{"request_id", "broadcast_id", "terminal_id", "command_id", "command_name", "confirmation_text", "command_mode", "facility_action"}},
		{&privatev1.PendingTerminalNavigation{}, []string{"request_id", "broadcast_id", "direction", "source_terminal_id", "source_terminal_name", "command_id", "command_name", "target_terminal_id", "target_terminal_name", "route_depth"}},
		{&privatev1.TerminalNavigationNotice{}, []string{"reason", "source_terminal_id", "command_id", "target_terminal_id"}},
		{&privatev1.PlayerConfigMetadata{}, []string{"status", "file_path", "version", "name"}},
		{&privatev1.CoordinationState{}, []string{"roster", "logical_sessions", "broadcast", "pending_terminal_switch", "revision", "player_config", "pending_command_execution", "pending_terminal_navigation", "terminal_navigation_notice", "facility_revision", "facility_changes"}},
		{&privatev1.ApplyFacilityDeviceTransitionRequest{}, []string{"device_id", "transition_id", "expected_facility_revision", "correlation_id"}},
		{&privatev1.ForceFacilityDeviceStateRequest{}, []string{"device_id", "state_id", "expected_facility_revision", "correlation_id"}},
		{&privatev1.SetFacilityConditionActiveRequest{}, []string{"condition_id", "active", "expected_facility_revision", "correlation_id"}},
		{&privatev1.FacilityChange{}, []string{"sequence", "device_id", "occurred_at_unix_ms", "transition", "forced", "fault", "reset", "scene_reset", "player_command", "player_refusal", "actor"}},
		{&privatev1.FacilityChangeTransition{}, []string{"transition_id", "from_state_id", "to_state_id"}},
		{&privatev1.FacilityChangeForced{}, []string{"from_state_id", "to_state_id"}},
		{&privatev1.FacilityChangeFault{}, []string{"condition_id", "active"}},
		{&privatev1.FacilityChangeReset{}, []string{"from_state_id", "to_state_id", "condition_ids"}},
		{&privatev1.FacilityChangeSceneReset{}, []string{"from_state_id", "to_state_id", "condition_ids"}},
		{&privatev1.FacilityChangePlayerCommand{}, []string{"terminal_id", "command_id", "transition_id", "from_state_id", "to_state_id"}},
		{&privatev1.FacilityChangePlayerRefusal{}, []string{"terminal_id", "command_id", "reason", "entry_id", "capability", "condition_ids", "attempts"}},
	}
	for _, test := range coverage {
		descriptor := test.message.ProtoReflect().Descriptor()
		prototest.Message{}.Test(t, test.message.ProtoReflect().Type())
		actual := make([]string, 0, descriptor.Fields().Len())
		for index := 0; index < descriptor.Fields().Len(); index++ {
			actual = append(actual, string(descriptor.Fields().Get(index).Name()))
		}
		require.ElementsMatch(t, test.fields, actual, "adapter coverage drifted for %s", descriptor.FullName())
	}
	require.Equal(t, privatev1.TerminalSwitchStatus_TERMINAL_SWITCH_STATUS_UNSPECIFIED, terminalSwitchStatusToPrivate("unknown"))
	require.Empty(t, terminalSwitchStatusFromPrivate(privatev1.TerminalSwitchStatus_TERMINAL_SWITCH_STATUS_UNSPECIFIED))
	require.Empty(t, terminalSwitchChoiceFromPrivate(privatev1.TerminalSwitchChoice_TERMINAL_SWITCH_CHOICE_UNSPECIFIED))

	decision := (&privatev1.ResolveCommandExecutionRequest{}).ProtoReflect().Descriptor().Fields().ByName("decision").Enum()
	require.Equal(t, []string{
		"COMMAND_EXECUTION_DECISION_UNSPECIFIED",
		"COMMAND_EXECUTION_DECISION_APPROVE",
		"COMMAND_EXECUTION_DECISION_REJECT",
	}, descriptorEnumNames(decision))
	navigationDecision := (&privatev1.ResolveTerminalNavigationRequest{}).ProtoReflect().Descriptor().Fields().ByName("decision").Enum()
	require.Equal(t, []string{
		"TERMINAL_NAVIGATION_DECISION_UNSPECIFIED",
		"TERMINAL_NAVIGATION_DECISION_APPROVE",
		"TERMINAL_NAVIGATION_DECISION_REJECT",
	}, descriptorEnumNames(navigationDecision))
}

func TestTerminalGroupMutationContractIsPrivateAndRoundTripsCompleteCandidate(t *testing.T) {
	t.Parallel()

	request := &privatev1.ReplaceTerminalGroupsRequest{
		TerminalGroups: []*persistencev1.TerminalGroup{
			{Id: "group-alpha", Name: "Alpha", TerminalIds: []string{"terminal-a", "terminal-b"}},
			{Id: "group-charlie", Name: "Charlie", TerminalIds: []string{"terminal-c"}},
		},
		ExpectedSessionRevision:      17,
		ExpectedCoordinationRevision: 29,
	}
	cloned := proto.Clone(request).(*privatev1.ReplaceTerminalGroupsRequest)
	require.True(t, proto.Equal(request, cloned))
	require.Equal(t, []string{"terminal-a", "terminal-b"}, cloned.GetTerminalGroups()[0].GetTerminalIds())
	require.Equal(t, uint64(17), cloned.GetExpectedSessionRevision())
	require.Equal(t, uint64(29), cloned.GetExpectedCoordinationRevision())

	protoregistry.GlobalFiles.RangeFiles(func(file protoreflect.FileDescriptor) bool {
		if !strings.HasPrefix(file.Path(), "fallout/terminal/player/v1/") {
			return true
		}
		for index := range file.Messages().Len() {
			name := strings.ToLower(string(file.Messages().Get(index).Name()))
			require.NotContains(t, name, "terminalgroup")
			require.NotContains(t, name, "replacegroup")
		}
		return true
	})
}

func TestPrivatePlayerProfileDescriptorsPreserveFieldNumbersAndHackerPresence(t *testing.T) {
	t.Parallel()

	assertFields := func(message proto.Message, expected map[protoreflect.Name]protoreflect.FieldNumber) {
		t.Helper()
		descriptor := message.ProtoReflect().Descriptor()
		require.Equal(t, len(expected), descriptor.Fields().Len())
		for name, number := range expected {
			field := descriptor.Fields().ByName(name)
			require.NotNil(t, field, "%s must expose %s", descriptor.FullName(), name)
			require.Equal(t, number, field.Number(), "%s.%s field number drifted", descriptor.FullName(), name)
		}
	}

	assertFields(&privatev1.CharacterState{}, map[protoreflect.Name]protoreflect.FieldNumber{
		"character_id": 1, "display_name": 2, "logical_session_id": 3,
		"intelligence": 4, "hacker_perk_available": 5,
	})
	assertFields(&privatev1.AddCharacterRequest{}, map[protoreflect.Name]protoreflect.FieldNumber{
		"display_name": 1, "intelligence": 2, "hacker_perk_available": 3, "expected_revision": 4,
	})
	assertFields(&privatev1.RenameCharacterRequest{}, map[protoreflect.Name]protoreflect.FieldNumber{
		"character_id": 1, "display_name": 2, "intelligence": 3,
		"hacker_perk_available": 4, "expected_revision": 5,
	})
	assertFields(&privatev1.DeleteCharacterRequest{}, map[protoreflect.Name]protoreflect.FieldNumber{
		"character_id": 1, "expected_revision": 2,
	})

	hackerUnavailable := false
	add := &privatev1.AddCharacterRequest{
		DisplayName: "Mara", Intelligence: 8,
		HackerPerkAvailable: &hackerUnavailable, ExpectedRevision: 42,
	}
	cloned := proto.Clone(add).(*privatev1.AddCharacterRequest)
	require.NotNil(t, cloned.HackerPerkAvailable, "explicit false must retain presence")
	require.False(t, cloned.GetHackerPerkAvailable())
	require.Equal(t, int32(8), cloned.GetIntelligence())
	require.Equal(t, uint64(42), cloned.GetExpectedRevision())
}

func TestAddCharacterRequestAdapterPreservesCompletePayloadAndExplicitFalsePresence(t *testing.T) {
	t.Parallel()

	hackerUnavailable := false
	input := CharacterCreatePayload{
		Name:                "  Mara  ",
		Intelligence:        8,
		HackerPerkAvailable: &hackerUnavailable,
		ExpectedRevision:    42,
	}
	routed := routeAddCharacterRequest(input)
	require.Equal(t, input.Name, routed.Name)
	require.Equal(t, input.Intelligence, routed.Intelligence)
	require.Equal(t, input.ExpectedRevision, routed.ExpectedRevision)
	require.NotNil(t, routed.HackerPerkAvailable, "explicit false must retain protobuf presence")
	require.False(t, *routed.HackerPerkAvailable)
	require.NotSame(t, input.HackerPerkAvailable, routed.HackerPerkAvailable, "adapter result must detach optional scalar storage")

	missing := routeAddCharacterRequest(CharacterCreatePayload{
		Name: "Boone", Intelligence: 4, ExpectedRevision: 42,
	})
	require.Nil(t, missing.HackerPerkAvailable, "omission must remain distinguishable from explicit false")
}

func TestUpdateAndDeleteCharacterRequestAdaptersPreserveCompletePayloads(t *testing.T) {
	t.Parallel()

	hackerUnavailable := false
	updateInput := CharacterUpdatePayload{
		CharacterID:         "character-1",
		Name:                "  Mara Voss  ",
		Intelligence:        10,
		HackerPerkAvailable: &hackerUnavailable,
		ExpectedRevision:    42,
	}
	updated := routeUpdateCharacterRequest(updateInput)
	require.Equal(t, updateInput.CharacterID, updated.CharacterID)
	require.Equal(t, updateInput.Name, updated.Name)
	require.Equal(t, updateInput.Intelligence, updated.Intelligence)
	require.Equal(t, updateInput.ExpectedRevision, updated.ExpectedRevision)
	require.NotNil(t, updated.HackerPerkAvailable, "explicit false must retain protobuf presence")
	require.False(t, *updated.HackerPerkAvailable)
	require.NotSame(t, updateInput.HackerPerkAvailable, updated.HackerPerkAvailable)

	missing := routeUpdateCharacterRequest(CharacterUpdatePayload{
		CharacterID: "character-2", Name: "Boone", Intelligence: 4, ExpectedRevision: 42,
	})
	require.Nil(t, missing.HackerPerkAvailable, "omitted Hacker availability must remain distinguishable from explicit false")

	deleteInput := CharacterDeletePayload{CharacterID: "character-2", ExpectedRevision: 43}
	require.Equal(t, deleteInput, routeDeleteCharacterRequest(deleteInput))
}

func TestPrivatePlayerProfileProjectionPreservesValuesAndDetachesBothDirections(t *testing.T) {
	t.Parallel()

	controller := domain.LogicalSessionID("session-1")
	state := &domain.MasterCoordinationState{Revision: 17, Roster: []domain.MasterRosterEntry{
		{ID: "character-mara", Name: "Mara", ClaimedBySessionID: &controller},
		{ID: "character-boone", Name: "Boone"},
	}}
	setMasterRosterProfile(t, &state.Roster[0], 8, true)
	setMasterRosterProfile(t, &state.Roster[1], 4, false)

	semantic := coordinationStateToPrivate(state)
	require.Len(t, semantic.GetRoster(), 2)
	require.Equal(t, int32(8), semantic.GetRoster()[0].GetIntelligence())
	require.True(t, semantic.GetRoster()[0].GetHackerPerkAvailable())
	require.Equal(t, int32(4), semantic.GetRoster()[1].GetIntelligence())
	require.False(t, semantic.GetRoster()[1].GetHackerPerkAvailable(), "canonical false must survive private projection")

	state.Roster[0].Name = "mutated source"
	setMasterRosterProfile(t, &state.Roster[0], 1, false)
	require.Equal(t, "Mara", semantic.GetRoster()[0].GetDisplayName())
	require.Equal(t, int32(8), semantic.GetRoster()[0].GetIntelligence())
	require.True(t, semantic.GetRoster()[0].GetHackerPerkAvailable())

	routed := coordinationStateFromPrivate(semantic)
	require.Len(t, routed.Roster, 2)
	require.Equal(t, 8, masterRosterIntelligence(t, routed.Roster[0]))
	require.True(t, masterRosterHackerAvailable(t, routed.Roster[0]))
	require.Equal(t, 4, masterRosterIntelligence(t, routed.Roster[1]))
	require.False(t, masterRosterHackerAvailable(t, routed.Roster[1]))

	semantic.Roster[0].Intelligence = 2
	semantic.Roster[0].HackerPerkAvailable = false
	require.Equal(t, 8, masterRosterIntelligence(t, routed.Roster[0]))
	require.True(t, masterRosterHackerAvailable(t, routed.Roster[0]))
}

func TestPublicPlayerDescriptorsExcludePrivatePlayerProfileCapabilities(t *testing.T) {
	t.Parallel()

	protoregistry.GlobalFiles.RangeFiles(func(file protoreflect.FileDescriptor) bool {
		if !strings.HasPrefix(file.Path(), "fallout/terminal/player/v1/") {
			return true
		}
		for messageIndex := range file.Messages().Len() {
			message := file.Messages().Get(messageIndex)
			for fieldIndex := range message.Fields().Len() {
				name := strings.ToLower(string(message.Fields().Get(fieldIndex).Name()))
				for _, forbidden := range []string{"intelligence", "hacker", "player_config", "digest"} {
					require.NotContains(t, name, forbidden, "%s must remain player-safe", message.FullName())
				}
			}
		}
		return true
	})

	for _, fullName := range []protoreflect.FullName{
		"fallout.terminal.player.v1.AddCharacterRequest",
		"fallout.terminal.player.v1.RenameCharacterRequest",
		"fallout.terminal.player.v1.DeleteCharacterRequest",
	} {
		_, err := protoregistry.GlobalTypes.FindMessageByName(fullName)
		require.Error(t, err, "%s must remain private", fullName)
	}
}

func setMasterRosterProfile(t *testing.T, entry *domain.MasterRosterEntry, intelligence int, hackerAvailable bool) {
	t.Helper()
	value := reflect.ValueOf(entry).Elem()
	intelligenceField := value.FieldByName("Intelligence")
	require.True(t, intelligenceField.IsValid(), "MasterRosterEntry must expose Intelligence")
	require.True(t, intelligenceField.CanSet())
	require.Equal(t, reflect.Int, intelligenceField.Kind())
	intelligenceField.SetInt(int64(intelligence))
	hackerField := value.FieldByName("HackerPerkAvailable")
	require.True(t, hackerField.IsValid(), "MasterRosterEntry must expose HackerPerkAvailable")
	require.True(t, hackerField.CanSet())
	require.Equal(t, reflect.Bool, hackerField.Kind())
	hackerField.SetBool(hackerAvailable)
}

func masterRosterIntelligence(t *testing.T, entry domain.MasterRosterEntry) int {
	t.Helper()
	field := reflect.ValueOf(entry).FieldByName("Intelligence")
	require.True(t, field.IsValid(), "MasterRosterEntry must expose Intelligence")
	require.Equal(t, reflect.Int, field.Kind())
	return int(field.Int())
}

func masterRosterHackerAvailable(t *testing.T, entry domain.MasterRosterEntry) bool {
	t.Helper()
	field := reflect.ValueOf(entry).FieldByName("HackerPerkAvailable")
	require.True(t, field.IsValid(), "MasterRosterEntry must expose HackerPerkAvailable")
	require.Equal(t, reflect.Bool, field.Kind())
	return field.Bool()
}

func TestPublicPlayerDescriptorsExcludePrivateTerminalNavigationCapabilities(t *testing.T) {
	t.Parallel()
	for _, fullName := range []protoreflect.FullName{
		"fallout.terminal.player.v1.PendingTerminalNavigation",
		"fallout.terminal.player.v1.TerminalNavigationDecision",
		"fallout.terminal.player.v1.ResolveTerminalNavigationRequest",
		"fallout.terminal.player.v1.TerminalNavigationNotice",
	} {
		_, err := protoregistry.GlobalTypes.FindMessageByName(fullName)
		require.Error(t, err, "%s must remain private", fullName)
	}
}

func descriptorEnumNames(descriptor protoreflect.EnumDescriptor) []string {
	result := make([]string, 0, descriptor.Values().Len())
	for index := range descriptor.Values().Len() {
		value := descriptor.Values().Get(index)
		if value.Number() != protoreflect.EnumNumber(index) {
			return nil
		}
		result = append(result, string(value.Name()))
	}
	return result
}

func TestCommandStateResetPrivateAdaptersPreserveStableIDsDocumentAndRevision(t *testing.T) {
	t.Parallel()
	decision := CommandExecutionDecisionPayload{RequestID: "request-stable-1", Decision: domain.CommandExecutionApprove}
	routedDecision, err := routeCommandExecutionDecisionRequest(decision)
	require.NoError(t, err)
	require.Equal(t, decision, routedDecision)

	one := ResetCommandStatePayload{TerminalID: "terminal-stable-1", CommandID: "command-stable-1"}
	require.Equal(t, one, routeResetCommandStateRequest(one))

	session := commandStateResetSessionFixture()
	result := SessionStateResult{OK: true, Revision: 41, Session: &session}
	require.Equal(t, result, routeSessionStateResult(result))

	event := SessionStateEvent{Revision: 41, Session: &session}
	require.Equal(t, event, routeSessionStateEvent(event))
}

func TestSessionStateEventRoutesTheAuthoringAttribution(t *testing.T) {
	t.Parallel()
	session := commandStateResetSessionFixture()
	attributed := SessionStateEvent{Revision: 42, Session: &session, AuthoringChange: &AuthoringChangeAttribution{
		Actor: domain.FacilityChangeActorAgent, Label: "Медотсек", PreviousAuthoringRevision: 6, AuthoringRevision: 7,
	}}
	require.Equal(t, attributed, routeSessionStateEvent(attributed))

	overseer := attributed
	overseer.AuthoringChange = &AuthoringChangeAttribution{Actor: domain.FacilityChangeActorOverseer, Label: "Правка"}
	require.Equal(t, overseer, routeSessionStateEvent(overseer))

	unknown := attributed
	unknown.AuthoringChange = &AuthoringChangeAttribution{Actor: "robot", Label: "Шаг"}
	routed := routeSessionStateEvent(unknown)
	require.Equal(t, domain.FacilityChangeActorOverseer, routed.AuthoringChange.Actor, "an unspecified actor reads as the Overseer")

	plain := SessionStateEvent{Revision: 43, Session: &session}
	require.Nil(t, routeSessionStateEvent(plain).AuthoringChange, "an event without attribution stays without")
	require.Nil(t, routeSessionStateEvent(plain).DocumentChange, "an event without a document change stays without")
}

func TestSessionStateEventRoutesTheDocumentChange(t *testing.T) {
	t.Parallel()
	session := commandStateResetSessionFixture()
	opened := SessionStateEvent{Session: &session, DocumentChange: &SessionDocumentChange{
		Opened: true, FilePath: "/Campaigns/other.json", AuthoringRevision: 9,
	}}
	require.Equal(t, opened, routeSessionStateEvent(opened))

	linked := SessionStateEvent{Revision: 3, Session: &session, DocumentChange: &SessionDocumentChange{AuthoringRevision: 10}}
	require.Equal(t, linked, routeSessionStateEvent(linked))
}

func TestRuntimeStatusDescriptorRemainsFeature005Compatible(t *testing.T) {
	t.Parallel()

	descriptor := (&privatev1.RuntimeStatus{}).ProtoReflect().Descriptor()
	require.Equal(t, "fallout.terminal.private.v1.RuntimeStatus", string(descriptor.FullName()))

	wantFields := []string{
		"server_info", "client_count", "hack_state", "startup_error",
		"save_state", "requested_revision", "saved_revision", "coordination_state",
	}
	gotFields := make([]string, 0, descriptor.Fields().Len())
	for index := range descriptor.Fields().Len() {
		field := descriptor.Fields().Get(index)
		gotFields = append(gotFields, string(field.Name()))
		require.Equal(t, protoreflect.FieldNumber(index+1), field.Number())
	}
	require.Equal(t, wantFields, gotFields)
	require.Nil(t, descriptor.Fields().ByName("phase"))
	require.Nil(t, descriptor.Fields().ByJSONName("phase"))
	require.Zero(t, descriptor.ParentFile().Enums().Len())
}

func TestPrivateStatusResultAndEventAdaptersRoundTripEveryNativeSemantic(t *testing.T) {
	controller := domain.LogicalSessionID("session-1")
	terminal := "terminal-1"
	target := "terminal-2"
	state := &domain.MasterCoordinationState{
		Revision:      17,
		PlayerConfig:  &domain.PlayerConfigMetadata{Status: "loaded", FilePath: "/private/players.json", Version: 1, Name: "Vault 33"},
		Roster:        []domain.MasterRosterEntry{{ID: "character-1", Name: "Lucy", ClaimedBySessionID: &controller}},
		Sessions:      []domain.MasterSessionEntry{{ID: controller, FallbackName: "PLAYER 1", Connected: true, Character: &domain.PlayerCharacter{ID: "character-1", Name: "Lucy"}, Role: domain.PlayerRoleActive}},
		Broadcast:     &domain.MasterBroadcastState{ID: "broadcast-1", ControllerSessionID: &controller, ActiveTerminalID: &terminal},
		PendingSwitch: &domain.MasterPendingSwitch{SwitchID: "switch-1", BroadcastID: "broadcast-1", SourceTerminalID: terminal, TargetTerminalID: &target},
		PendingCommandExecution: &domain.MasterPendingCommandExecution{
			RequestID: "request-1", BroadcastID: "broadcast-1", TerminalID: terminal,
			CommandID: "command-1", CommandName: "Open doors", Mode: domain.CommandApprovalModeStateChange,
			ConfirmationText: "Open the doors?",
		},
	}
	status := RuntimeStatus{
		ServerInfo:  &domain.ServerInfo{URL: "https://fallout.example", LocalURL: "http://127.0.0.1:3690", Tunnel: true},
		ClientCount: 2, StartupError: "startup", SaveState: "saved", RequestedRevision: 19, SavedRevision: 18,
		CoordinationState: state,
	}
	routed := routeRuntimeStatus(status)
	require.Equal(t, status, routed)
	require.Equal(t, state, routeCoordinationEvent(state))
	require.Equal(t, domain.ServerInfo{URL: "https://fallout.example", LocalURL: "http://127.0.0.1:3690", Tunnel: true}, routeServerInfoEvent(*status.ServerInfo))
	require.Equal(t, 2, routeClientCountEvent(2))
	require.Equal(t, CommandResult{OK: true}, routeCommandResult(CommandResult{OK: true}))
	require.Equal(t, LogAccessResult{OK: true, DirectoryPath: "/logs", ActiveLogPath: "/logs/current.log"}, routeLogAccessResult(LogAccessResult{OK: true, DirectoryPath: "/logs", ActiveLogPath: "/logs/current.log"}))
	require.Equal(t, CoordinationCommandResult{OK: true, State: state}, routeCoordinationResult(CoordinationCommandResult{OK: true, State: state}))
	require.Equal(t, ResolveCommandExecutionResult{OK: true, State: state}, routeResolveCommandExecutionResult(ResolveCommandExecutionResult{OK: true, State: state}))
}

func TestDesktopServiceInventoryAndNativeEventsAreExactlyAllowlisted(t *testing.T) {
	requiredMethods := []string{
		"GetRuntimeStatus", "GetApplicationUpdateStatus", "ResolveApplicationUpdateOffer", "ResolveApplicationUpdateRestart", "NewSession", "OpenSession", "CopyDemo", "ReplaceTerminalGroups", "LoadReferencedPlayerConfig", "NewPlayerConfig", "OpenPlayerConfig",
		"InspectFacilityDependencies", "PreviewFacility", "ResetFacilityDevice",
		"ApplyFacilityDeviceTransition", "ForceFacilityDeviceState", "SetFacilityConditionActive",
		"SaveAuthoring", "ResetScene", "DescribePresentation",
		"RequestTerminalActivation", "RequestTerminalClear", "ResolveTerminalSwitch", "ResolveCommandExecution", "ResolveTerminalNavigation", "ForceHackSuccess", "ResetFailedHack", "ResetCommandState",
		"AddCharacter", "UpdateCharacter", "DeleteCharacter", "RenameLogicalSession", "AssignCharacter", "ReleaseCharacter", "MoveCharacter", "SetActiveController",
		"StartBroadcast", "EndBroadcast", "OpenURL", "OpenLogLocation", "GetPublicAccess", "CopyPublicAccessCredentials", "SavePublicAccessSettings", "GeneratePlayerPassword", "StartPublicAccess", "StopPublicAccess",
		"GetAgentAccess", "EnableAgentAccess", "DisableAgentAccess", "ReplaceAgentAccessKey", "DecideAgentConfirmation",
		"CheckSession",
	}
	serviceType := reflect.TypeFor[*desktopService]()
	actualMethods := make([]string, 0, serviceType.NumMethod())
	for method := range serviceType.Methods() {
		actualMethods = append(actualMethods, method.Name)
	}
	require.Len(t, actualMethods, 52)
	require.ElementsMatch(t, requiredMethods, actualMethods)

	for _, forbidden := range []string{
		"Start", "Shutdown", "ServiceStartup", "ServiceShutdown",
		"Dispatch", "Call", "Capabilities", "Reflect",
		"ReadFile", "WriteFile", "Exec", "Environment", "OpenDialog", "Browser",
		"PlayerService", "Subscribe", "SelectCharacter", "Navigate", "Guess", "ActivatePattern", "SoundManifest",
	} {
		require.NotContains(t, actualMethods, forbidden)
	}

	require.Equal(t, []string{"server-info", "client-count", "hack-state", "coordination-state", "session-state", "public-access-status", "application-update-status", "agent-access-status", "agent-confirmations"}, []string{serverInfoEvent, clientCountEvent, hackStateEvent, coordinationStateEvent, sessionStateEvent, publicAccessStatusEvent, applicationUpdateStatusEvent, agentAccessStatusEvent, agentConfirmationsEvent})
}

func TestDesktopServiceMethodsAreTransparentCoreForwards(t *testing.T) {
	t.Parallel()

	file, err := parser.ParseFile(token.NewFileSet(), "desktop_service.go", nil, 0)
	require.NoError(t, err)

	forwarded := make(map[string]string)
	for _, declaration := range file.Decls {
		method, ok := declaration.(*ast.FuncDecl)
		if !ok || method.Recv == nil || method.Name.Name == "newDesktopService" {
			continue
		}
		require.Len(t, method.Body.List, 1, "%s must remain a transparent forward", method.Name.Name)
		returned, ok := method.Body.List[0].(*ast.ReturnStmt)
		require.True(t, ok, "%s must return the core result directly", method.Name.Name)
		require.Len(t, returned.Results, 1, "%s must return exactly one core call", method.Name.Name)
		call, ok := returned.Results[0].(*ast.CallExpr)
		require.True(t, ok, "%s must return a core call", method.Name.Name)
		selector, ok := call.Fun.(*ast.SelectorExpr)
		require.True(t, ok, "%s must call an explicit core method", method.Name.Name)
		core, ok := selector.X.(*ast.SelectorExpr)
		require.True(t, ok, "%s must call through service.core", method.Name.Name)
		service, ok := core.X.(*ast.Ident)
		require.True(t, ok)
		require.Equal(t, "service", service.Name)
		require.Equal(t, "core", core.Sel.Name)
		forwarded[method.Name.Name] = selector.Sel.Name
	}

	require.Len(t, forwarded, 52)
	for exposed, core := range forwarded {
		require.Equal(t, exposed, core, "%s must not translate into an authored capability", exposed)
	}
}

func TestDetachedDesktopResultShapesPreserveCancellationErrorsAndStatusFields(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		value any
		keys  []string
	}{
		{"runtime status", RuntimeStatus{}, []string{"serverInfo", "clientCount", "hackState", "saveState", "requestedRevision", "savedRevision", "coordinationState"}},
		{"command", CommandResult{Error: "safe"}, []string{"ok", "error"}},
		{"session cancellation", sessionservice.SessionResult{Canceled: true}, []string{"ok", "canceled"}},
		{"save", sessionservice.SaveResult{Error: "safe"}, []string{"ok", "error", "requestedRevision"}},
		{"player config cancellation", PlayerConfigCommandResult{Canceled: true}, []string{"ok", "canceled", "state"}},
		{"coordination", CoordinationCommandResult{Error: "safe"}, []string{"ok", "error", "state"}},
		{"command execution", ResolveCommandExecutionResult{Error: "safe"}, []string{"ok", "error", "state"}},
		{"terminal switch", TerminalSwitchCommandResult{Error: "safe"}, []string{"ok", "error", "state"}},
		{"session state", SessionStateResult{Error: "safe", Revision: 7}, []string{"ok", "error", "revision"}},
		{"terminal group replacement", TerminalGroupReplacementResult{Error: "safe", SessionRevision: 7}, []string{"ok", "error", "sessionRevision", "coordinationState"}},
		{"session check", SessionCheckResult{}, []string{"ok", "sessionRevision", "authoringRevision", "problems", "notes"}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			raw, err := json.Marshal(test.value)
			require.NoError(t, err)
			var fields map[string]json.RawMessage
			require.NoError(t, json.Unmarshal(raw, &fields))
			actual := make([]string, 0, len(fields))
			for key := range fields {
				actual = append(actual, key)
			}
			require.ElementsMatch(t, test.keys, actual)
			require.NotContains(t, fields, "phase")
		})
	}
}

func TestTerminalGroupReplacementRequestPreservesLegacyRepairCandidate(t *testing.T) {
	t.Parallel()

	payload := TerminalGroupReplacementPayload{
		TerminalGroups: []domain.TerminalGroup{{
			ID: "singleton-source", Name: "Source", TerminalIDs: []string{"terminal-a", "terminal-b"},
		}},
		ExpectedSessionRevision: 7, ExpectedCoordinationRevision: 11,
	}

	routed := routeTerminalGroupReplacementRequest(payload)

	require.Equal(t, payload, routed)
	routed.TerminalGroups[0].TerminalIDs[0] = "mutated"
	require.Equal(t, "terminal-a", payload.TerminalGroups[0].TerminalIDs[0])
}

func TestTerminalGroupReplacementRequestPreservesMultiLinkLegacyCandidates(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		groups []domain.TerminalGroup
	}{
		{
			name: "partial",
			groups: []domain.TerminalGroup{
				{ID: "singleton-service", Name: "Service", TerminalIDs: []string{"t-krel-service", "t-krel-admin"}},
				{ID: "singleton-emergency", Name: "Emergency", TerminalIDs: []string{"t-krel-emergency"}},
			},
		},
		{
			name: "complete",
			groups: []domain.TerminalGroup{{
				ID: "singleton-service", Name: "Service",
				TerminalIDs: []string{"t-krel-service", "t-krel-admin", "t-krel-emergency"},
			}},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			payload := TerminalGroupReplacementPayload{
				TerminalGroups: test.groups, ExpectedSessionRevision: 7, ExpectedCoordinationRevision: 11,
			}

			routed := routeTerminalGroupReplacementRequest(payload)

			require.Equal(t, payload, routed)
			routed.TerminalGroups[0].TerminalIDs[0] = "mutated"
			require.Equal(t, "t-krel-service", payload.TerminalGroups[0].TerminalIDs[0])
		})
	}
}

func TestAgentAccessAdaptersRoundTripEveryStateAndCategory(t *testing.T) {
	t.Parallel()

	states := map[agentaccessv1.AgentAccessState]string{
		agentaccessv1.AgentAccessState_AGENT_ACCESS_STATE_UNSPECIFIED: "off",
		agentAccessOff:       "off",
		agentAccessWaiting:   "waiting",
		agentAccessConnected: "connected",
		agentAccessFailed:    "failed",
	}
	require.Len(t, states, len(agentaccessv1.AgentAccessState_name))
	for state, want := range states {
		assert.Equal(t, want, routeAgentAccessSnapshot(agentAccessStatus{State: state}).State)
	}
	categories := map[agentaccessv1.AgentAccessErrorCategory]string{
		agentAccessNoError:          "",
		agentAccessAddressInUse:     "address_in_use",
		agentAccessStoreLocked:      "secret_store_locked",
		agentAccessStoreDenied:      "secret_store_denied",
		agentAccessStoreUnavailable: "secret_store_unavailable",
		agentAccessConflict:         "conflict",
		agentAccessInternal:         "internal",
		agentAccessKeyMissing:       "key_missing",
	}
	require.Len(t, categories, len(agentaccessv1.AgentAccessErrorCategory_name))
	for category, want := range categories {
		assert.Equal(t, want, routeAgentAccessSnapshot(agentAccessStatus{State: agentAccessFailed, ErrorCategory: category}).ErrorCategory)
		assert.Equal(t, want, routeAgentAccessCommandResult(agentAccessResult{ErrorCategory: category}).ErrorCategory)
	}

	last := time.UnixMilli(1_790_000_000_456)
	status := agentAccessStatus{
		State: agentAccessConnected, Endpoint: "http://127.0.0.1:3691/mcp", KeyPresent: true, OpenConnections: 3,
		LastRequest: last, LastClient: "claude-code 2.1.400", Revision: 21, WaitingConfirmations: 2,
	}
	want := &agentaccessv1.AgentAccessSnapshot{
		State: agentAccessConnected, Address: "http://127.0.0.1:3691/mcp", KeyPresent: true, OpenConnections: 3,
		LastRequestUnixMs: new(last.UnixMilli()), LastClient: new("claude-code 2.1.400"), Revision: 21, WaitingConfirmations: 2,
	}
	require.Empty(t, cmp.Diff(want, agentAccessSnapshotToPrivate(status), protocmp.Transform()))
	empty := routeAgentAccessSnapshot(agentAccessStatus{State: agentAccessWaiting})
	assert.Nil(t, empty.LastRequestUnixMs, "no request yet means no last-request time")
	assert.Empty(t, empty.LastClient)
	assert.Equal(t, uint64(7), routeAgentAccessCommandRequest(AgentAccessCommandPayload{ExpectedRevision: 7}))
}

// The connection command crosses the bridge only in a command result; the
// snapshot, and so every agent-access-status event, has no field for it.
func TestAgentAccessConnectionCommandIsOnlyInTheCommandResult(t *testing.T) {
	t.Parallel()

	command := "claude mcp add --transport http --scope user fallout-terminal http://127.0.0.1:3691/mcp --header \"Authorization: Bearer ftk_" + strings.Repeat("Q", 43) + "\""
	result := routeAgentAccessCommandResult(agentAccessResult{OK: true, Status: agentAccessStatus{State: agentAccessWaiting}, ConnectionCommand: command})
	assert.Equal(t, command, result.ConnectionCommand)
	raw, err := json.Marshal(result.Snapshot)
	require.NoError(t, err)
	assert.NotContains(t, string(raw), "ftk_")
	snapshotFields := (&agentaccessv1.AgentAccessSnapshot{}).ProtoReflect().Descriptor().Fields()
	for i := range snapshotFields.Len() {
		name := string(snapshotFields.Get(i).Name())
		assert.NotContains(t, name, "command")
		assert.NotContains(t, name, "key_value")
	}
	for field := range reflect.TypeFor[AgentAccessSnapshot]().Fields() {
		assert.NotContains(t, strings.ToLower(field.Name), "command")
	}
	noCommand := routeAgentAccessCommandResult(agentAccessResult{OK: true})
	raw, err = json.Marshal(noCommand)
	require.NoError(t, err)
	assert.NotContains(t, string(raw), "connectionCommand", "an absent command is omitted")
}

// TestSessionCheckResultRoutesThroughTheBridgeProto covers
// contracts/desktop-bridge.md § CheckSession: the report crosses Wails as the
// native result routed through fallout.terminal.agentaccess.v1, carrying the
// agent's report of the same check.
func TestSessionCheckResultRoutesThroughTheBridgeProto(t *testing.T) {
	t.Parallel()

	result := SessionCheckResult{
		OK: true, SessionRevision: 12, AuthoringRevision: 5,
		Problems: []domain.SessionFinding{
			{
				Kind: domain.FindingKindUnrecoverableBlock, Severity: domain.FindingSeverityProblem,
				Message:    "Неисправность «Пульт заблокирован» блокирует игроков, но путь восстановления не задан — тупик.",
				TerminalID: "t_demo1", ConditionID: "console-locked",
			},
			{
				Kind: domain.FindingKindCharacterField, Severity: domain.FindingSeverityProblem,
				Message: "У персонажа пустое имя.", CharacterID: "c-spock",
			},
		},
		Notes: []domain.SessionFinding{{
			Kind: domain.FindingKindUnusedTransition, Severity: domain.FindingSeverityNote,
			Message: "Переход «Закрыть» запускают только кнопки Смотрителя.", DeviceID: "door", TransitionID: "close",
		}},
	}
	semantic := sessionCheckResultToPrivate(result)

	require.True(t, semantic.GetOk())
	require.Empty(t, cmp.Diff(agent.SessionCheck{
		OK: true, SessionRevision: 12, AuthoringRevision: 5, Problems: result.Problems, Notes: result.Notes,
	}.Report(), semantic.GetReport(), protocmp.Transform()), "the desktop report is the agent's report of the same check")
	require.Equal(t, result, routeSessionCheckResult(result))
	require.Equal(t, SessionCheckResult{}, routeSessionCheckResult(SessionCheckResult{}), "no session reports nothing")
	require.Nil(t, sessionCheckResultToPrivate(SessionCheckResult{}).GetReport())
	fields := (&agentaccessv1.RunSessionCheckResult{}).ProtoReflect().Descriptor().Fields()
	require.Equal(t, 2, fields.Len())
	require.NotNil(t, fields.ByName("ok"))
	require.NotNil(t, fields.ByName("report"))
}

// TestAgentConfirmationContractsRouteThroughTheBridgeProtos covers
// contracts/desktop-bridge.md: the cards, the GM's decision, and its result
// cross Wails as native structs routed through
// fallout.terminal.agentaccess.v1.
func TestAgentConfirmationContractsRouteThroughTheBridgeProtos(t *testing.T) {
	t.Parallel()

	created := time.Date(2026, time.November, 30, 21, 32, 0, 0, time.UTC)
	description := &agentv1.ConfirmationDescription{
		Title:     "Claude просит подтвердить",
		Effects:   []string{"Одобрить запрос «Открыть гермодверь»", "Гермодверь Убежища 76: Заперта → Открыта"},
		ExpiresAt: "2026-11-30T21:42:00Z",
	}
	event := routeAgentConfirmationsEvent([]agent.Card{{ConfirmationID: "c_door", Description: description, CreatedAt: created}}, 7)

	require.Equal(t, AgentConfirmationsEvent{Revision: 7, Cards: []AgentConfirmationCard{{
		ConfirmationID: "c_door",
		Description: AgentConfirmationDescription{
			Title: "Claude просит подтвердить", Effects: slices.Clone(description.GetEffects()), ExpiresAt: "2026-11-30T21:42:00Z",
		},
		CreatedUnixMs: created.UnixMilli(),
	}}}, event)
	event.Cards[0].Description.Effects[0] = "mutated"
	require.Equal(t, "Одобрить запрос «Открыть гермодверь»", description.GetEffects()[0], "the event is detached")
	empty, err := json.Marshal(routeAgentConfirmationsEvent(nil, 8))
	require.NoError(t, err)
	require.JSONEq(t, `{"cards":[],"revision":8}`, string(empty), "no cards is an empty list")

	for _, test := range []struct {
		payload  AgentConfirmationDecisionPayload
		id       string
		decision agent.Decision
		valid    bool
	}{
		{payload: AgentConfirmationDecisionPayload{ConfirmationID: "c_door", Decision: "confirm"}, id: "c_door", decision: agent.DecisionConfirm, valid: true},
		{payload: AgentConfirmationDecisionPayload{ConfirmationID: "c_door", Decision: "decline"}, id: "c_door", decision: agent.DecisionDecline, valid: true},
		{payload: AgentConfirmationDecisionPayload{ConfirmationID: "c_door", Decision: "approve"}},
		{payload: AgentConfirmationDecisionPayload{ConfirmationID: "c_door"}},
		{payload: AgentConfirmationDecisionPayload{ConfirmationID: " ", Decision: "confirm"}},
	} {
		id, decision, valid := routeDecideAgentConfirmationRequest(test.payload)
		require.Equal(t, test.valid, valid, "%#v", test.payload)
		if valid {
			require.Equal(t, test.id, id)
			require.Equal(t, test.decision, decision)
		}
	}

	for outcome, name := range map[agentv1.ConfirmationOutcome]string{
		agentv1.ConfirmationOutcome_CONFIRMATION_OUTCOME_UNSPECIFIED: "",
		agentv1.ConfirmationOutcome_CONFIRMATION_OUTCOME_CONFIRMED:   "confirmed",
		agentv1.ConfirmationOutcome_CONFIRMATION_OUTCOME_STALE:       "stale",
		agentv1.ConfirmationOutcome_CONFIRMATION_OUTCOME_DECLINED:    "declined",
		agentv1.ConfirmationOutcome_CONFIRMATION_OUTCOME_EXPIRED:     "expired",
		agentv1.ConfirmationOutcome_CONFIRMATION_OUTCOME_WITHDRAWN:   "withdrawn",
	} {
		require.Equal(t, AgentConfirmationDecisionResult{OK: true, Outcome: name}, routeDecideAgentConfirmationResult(outcome, true))
	}
	require.Equal(t, AgentConfirmationDecisionResult{Outcome: "withdrawn"},
		routeDecideAgentConfirmationResult(agentv1.ConfirmationOutcome_CONFIRMATION_OUTCOME_WITHDRAWN, false))
}
