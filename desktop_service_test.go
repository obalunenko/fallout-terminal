package main

import (
	"context"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"sync"
	"testing"

	"github.com/obalunenko/Fallout-Terminal/v2/internal/agent"
	"github.com/obalunenko/Fallout-Terminal/v2/internal/domain"
	agentv1 "github.com/obalunenko/Fallout-Terminal/v2/internal/gen/fallout/terminal/agent/v1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestDesktopServiceReplaceTerminalGroupsIsTransparentTrustedForward(t *testing.T) {
	t.Parallel()

	forward := (*desktopService).ReplaceTerminalGroups
	require.NotNil(t, forward)
	payload := TerminalGroupReplacementPayload{
		TerminalGroups: []domain.TerminalGroup{
			{ID: "group-a", Name: "Group A", TerminalIDs: []string{"terminal-a"}},
		},
		ExpectedSessionRevision:      17,
		ExpectedCoordinationRevision: 29,
	}
	require.Equal(t, "group-a", payload.TerminalGroups[0].ID)
	require.Equal(t, uint64(17), payload.ExpectedSessionRevision)
	require.Equal(t, uint64(29), payload.ExpectedCoordinationRevision)

	file, err := parser.ParseFile(token.NewFileSet(), "desktop_service.go", nil, 0)
	require.NoError(t, err)
	var method *ast.FuncDecl
	for _, declaration := range file.Decls {
		candidate, ok := declaration.(*ast.FuncDecl)
		if ok && candidate.Recv != nil && candidate.Name.Name == "ReplaceTerminalGroups" {
			method = candidate
			break
		}
	}
	require.NotNil(t, method, "desktop allowlist must expose ReplaceTerminalGroups")
	require.Len(t, method.Type.Params.List, 1)
	require.Len(t, method.Type.Params.List[0].Names, 1)
	require.Equal(t, "payload", method.Type.Params.List[0].Names[0].Name)
	payloadType, ok := method.Type.Params.List[0].Type.(*ast.Ident)
	require.True(t, ok)
	require.Equal(t, "TerminalGroupReplacementPayload", payloadType.Name)
	require.Len(t, method.Type.Results.List, 1)
	resultType, ok := method.Type.Results.List[0].Type.(*ast.Ident)
	require.True(t, ok)
	require.Equal(t, "TerminalGroupReplacementResult", resultType.Name)
	require.Len(t, method.Body.List, 1, "desktop method must remain a transparent core forward")
	returned, ok := method.Body.List[0].(*ast.ReturnStmt)
	require.True(t, ok)
	require.Len(t, returned.Results, 1)
	call, ok := returned.Results[0].(*ast.CallExpr)
	require.True(t, ok)
	require.Len(t, call.Args, 1)
	argument, ok := call.Args[0].(*ast.Ident)
	require.True(t, ok)
	require.Equal(t, "payload", argument.Name)
	coreCall, ok := call.Fun.(*ast.SelectorExpr)
	require.True(t, ok)
	require.Equal(t, "ReplaceTerminalGroups", coreCall.Sel.Name)
	core, ok := coreCall.X.(*ast.SelectorExpr)
	require.True(t, ok)
	require.Equal(t, "core", core.Sel.Name)
	receiver, ok := core.X.(*ast.Ident)
	require.True(t, ok)
	require.Equal(t, "service", receiver.Name)
}

func TestDesktopServiceApplicationUpdateMethodsAreTransparentCoreForwards(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		parameter string
		result    string
	}{
		{name: "GetApplicationUpdateStatus", result: "ApplicationUpdateSnapshot"},
		{name: "ResolveApplicationUpdateOffer", parameter: "ApplicationUpdateOfferDecisionPayload", result: "ApplicationUpdateCommandResult"},
		{name: "ResolveApplicationUpdateRestart", parameter: "ApplicationUpdateRestartDecisionPayload", result: "ApplicationUpdateCommandResult"},
	}

	file, err := parser.ParseFile(token.NewFileSet(), "desktop_service.go", nil, 0)
	require.NoError(t, err)
	methods := make(map[string]*ast.FuncDecl)
	for _, declaration := range file.Decls {
		method, ok := declaration.(*ast.FuncDecl)
		if ok && method.Recv != nil {
			methods[method.Name.Name] = method
		}
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			method := methods[test.name]
			require.NotNil(t, method, "desktop allowlist must expose %s", test.name)
			if test.parameter == "" {
				require.Empty(t, method.Type.Params.List)
			} else {
				require.Len(t, method.Type.Params.List, 1)
				require.Len(t, method.Type.Params.List[0].Names, 1)
				require.Equal(t, "payload", method.Type.Params.List[0].Names[0].Name)
				parameter, ok := method.Type.Params.List[0].Type.(*ast.Ident)
				require.True(t, ok)
				require.Equal(t, test.parameter, parameter.Name)
			}
			require.Len(t, method.Type.Results.List, 1)
			result, ok := method.Type.Results.List[0].Type.(*ast.Ident)
			require.True(t, ok)
			require.Equal(t, test.result, result.Name)
			require.Len(t, method.Body.List, 1, "%s must remain a transparent forward", test.name)
			returned, ok := method.Body.List[0].(*ast.ReturnStmt)
			require.True(t, ok)
			require.Len(t, returned.Results, 1)
			call, ok := returned.Results[0].(*ast.CallExpr)
			require.True(t, ok)
			selector, ok := call.Fun.(*ast.SelectorExpr)
			require.True(t, ok)
			require.Equal(t, test.name, selector.Sel.Name)
			core, ok := selector.X.(*ast.SelectorExpr)
			require.True(t, ok)
			service, ok := core.X.(*ast.Ident)
			require.True(t, ok)
			require.Equal(t, "service", service.Name)
			require.Equal(t, "core", core.Sel.Name)
			if test.parameter == "" {
				require.Empty(t, call.Args)
			} else {
				require.Len(t, call.Args, 1)
				argument, ok := call.Args[0].(*ast.Ident)
				require.True(t, ok)
				require.Equal(t, "payload", argument.Name)
			}
		})
	}
}

type recordingLogDirectoryOpener struct {
	paths []string
	err   error
}

func (opener *recordingLogDirectoryOpener) OpenDirectory(path string) error {
	opener.paths = append(opener.paths, path)
	return opener.err
}

func TestDesktopServiceOpensInjectedLogLocationWithoutFrontendPath(t *testing.T) {
	t.Parallel()
	opener := &recordingLogDirectoryOpener{}
	app := NewAppWithDependencies(t.Context(), AppDependencies{
		LogDirectoryOpener: opener,
		LogDirectory:       "/fixed/application/logs",
		ActiveLogPath:      func() string { return "/fixed/application/logs/application-current.log" },
	})
	result := newDesktopService(app).OpenLogLocation()
	require.True(t, result.OK)
	assert.Equal(t, []string{"/fixed/application/logs"}, opener.paths)
	assert.Equal(t, "/fixed/application/logs/application-current.log", result.ActiveLogPath)
}

func TestOpenLogLocationReturnsSafeManualFallback(t *testing.T) {
	t.Parallel()
	opener := &recordingLogDirectoryOpener{err: errors.New("raw native detail must not escape")}
	app := NewAppWithDependencies(t.Context(), AppDependencies{
		LogDirectoryOpener: opener,
		LogDirectory:       "/fixed/application/logs",
	})
	result := app.OpenLogLocation()
	require.False(t, result.OK)
	assert.Equal(t, "/fixed/application/logs", result.DirectoryPath)
	assert.Equal(t, "Could not open the application log directory.", result.Error)
	assert.NotContains(t, result.Error, "raw native detail")
}

func TestDesktopServiceAgentAccessMethodsForwardToTheCore(t *testing.T) {
	t.Parallel()

	core := &recordingAgentAccessCore{
		recorder: &callRecorder{},
		status:   agentAccessStatus{State: agentAccessWaiting, Endpoint: agentTestEndpoint, KeyPresent: true, Revision: 4},
	}
	core.result = agentAccessResult{OK: true, Status: core.status}
	service := newDesktopService(NewAppWithDependencies(t.Context(), AppDependencies{AgentAccess: core}))

	snapshot := service.GetAgentAccess()
	assert.Equal(t, "waiting", snapshot.State)
	assert.Equal(t, agentTestEndpoint, snapshot.Address)
	for _, run := range []func(AgentAccessCommandPayload) AgentAccessCommandResult{
		service.EnableAgentAccess, service.DisableAgentAccess, service.ReplaceAgentAccessKey,
	} {
		result := run(AgentAccessCommandPayload{ExpectedRevision: 4})
		require.True(t, result.OK)
		assert.Equal(t, snapshot, result.Snapshot)
	}
	assert.Equal(t, []string{"enable", "disable", "replace"}, core.commands)
	assert.Equal(t, []uint64{4, 4, 4}, core.revisions)
}

// recordingConfirmationDecider records the GM's card decisions.
type recordingConfirmationDecider struct {
	mu        sync.Mutex
	decisions []string
	outcome   agentv1.ConfirmationOutcome
	ok        bool
}

func (decider *recordingConfirmationDecider) DecideConfirmation(_ context.Context, id string, decision agent.Decision) (agentv1.ConfirmationOutcome, bool) {
	decider.mu.Lock()
	defer decider.mu.Unlock()
	name := "decline"
	if decision == agent.DecisionConfirm {
		name = "confirm"
	}
	decider.decisions = append(decider.decisions, id+":"+name)
	return decider.outcome, decider.ok
}

func TestDesktopServiceDecideAgentConfirmationForwardsToTheAgent(t *testing.T) {
	t.Parallel()

	decider := &recordingConfirmationDecider{outcome: agentv1.ConfirmationOutcome_CONFIRMATION_OUTCOME_CONFIRMED, ok: true}
	service := newDesktopService(NewAppWithDependencies(t.Context(), AppDependencies{AgentConfirmations: decider}))

	confirmed := service.DecideAgentConfirmation(AgentConfirmationDecisionPayload{ConfirmationID: "c_door", Decision: "confirm"})
	declined := service.DecideAgentConfirmation(AgentConfirmationDecisionPayload{ConfirmationID: "c_scene", Decision: "decline"})
	invalid := service.DecideAgentConfirmation(AgentConfirmationDecisionPayload{ConfirmationID: "c_door", Decision: "maybe"})

	assert.Equal(t, AgentConfirmationDecisionResult{OK: true, Outcome: "confirmed"}, confirmed)
	assert.True(t, declined.OK)
	assert.Equal(t, AgentConfirmationDecisionResult{}, invalid, "an unknown decision decides nothing")
	assert.Equal(t, []string{"c_door:confirm", "c_scene:decline"}, decider.decisions)

	unavailable := newDesktopService(NewAppWithDependencies(t.Context(), AppDependencies{}))
	assert.Equal(t, AgentConfirmationDecisionResult{},
		unavailable.DecideAgentConfirmation(AgentConfirmationDecisionPayload{ConfirmationID: "c_door", Decision: "confirm"}))
}

// TestDesktopServiceCheckSessionIsTheAppCheck covers «ПРОВЕРИТЬ СЕССИЮ»: the
// desktop method returns App.CheckSession, the check the agent's
// check_session runs, and nothing when no session is open.
func TestDesktopServiceCheckSessionIsTheAppCheck(t *testing.T) {
	t.Parallel()

	session := demoSessionForAppTest(t)
	session.Facility.Conditions = append(session.Facility.Conditions, domain.DiagnosticCondition{
		ID: "console-locked", Name: "Пульт заблокирован",
		Category: domain.DiagnosticConditionCategoryAuthorizationCorrupted,
		Terminal: &domain.DiagnosticTerminalScope{TerminalID: "t_demo1"},
		Effects: []domain.DiagnosticEffect{{
			CapabilityBlock: &domain.CapabilityBlockEffect{Capability: domain.FacilityCapabilityExecuteCommand},
		}},
	})
	app, sessions := openCheckedSessionForAppTest(t, session, true)
	service := newDesktopService(app)

	result := service.CheckSession()

	require.True(t, result.OK)
	active := sessions.Snapshot()
	assert.Equal(t, active.SavedRevision, result.SessionRevision)
	assert.Equal(t, active.AuthoringRevision, result.AuthoringRevision)
	require.Len(t, result.Problems, 1)
	assert.Equal(t, domain.FindingKindUnrecoverableBlock, result.Problems[0].Kind)
	assert.Equal(t, "console-locked", result.Problems[0].ConditionID)
	assert.Equal(t, app.CheckSession(), result)

	unavailable := newDesktopService(NewAppWithDependencies(t.Context(), AppDependencies{}))
	assert.Equal(t, SessionCheckResult{}, unavailable.CheckSession())
}
