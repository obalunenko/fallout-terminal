package agent

import (
	"context"

	"google.golang.org/protobuf/proto"

	"github.com/obalunenko/Fallout-Terminal/v2/internal/domain"
	agentv1 "github.com/obalunenko/Fallout-Terminal/v2/internal/gen/fallout/terminal/agent/v1"
)

// CheckSession returns the check_session handler (contracts/agent-tools.md
// #11). It runs the port's CheckSession, the check behind the Overseer's
// «ПРОВЕРИТЬ СЕССИЮ», as a SESSION_CHECK long operation: a task for clients
// with the tasks extension and a synchronous call otherwise. The report
// names the session and authoring revisions the check read, so a session
// that changes during the check does not change the report. It never
// changes state.
func CheckSession(overseer Overseer) Handler {
	return func(_ context.Context, call *Call) (Reply, error) {
		if call.Snapshot.Session == nil {
			return Reply{}, errNoSession()
		}
		return LongRunning(LongOperation{
			Kind: OperationSessionCheck,
			Run: func(ctx context.Context, _ <-chan struct{}) (proto.Message, error) {
				// The check can wait for a session or player-configuration
				// command between its steps, so it runs apart, and a cancel
				// ends the operation at once; the check still finishes and
				// its result is dropped.
				checked := make(chan SessionCheck, 1)
				go func() { checked <- overseer.CheckSession() }()
				select {
				case check := <-checked:
					if !check.OK {
						return nil, errNoSession()
					}
					return check.Report(), nil
				case <-ctx.Done():
					return nil, ctx.Err()
				}
			},
		}), nil
	}
}

// Report returns the check in its contract form, the report check_session
// returns and «ПРОВЕРИТЬ СЕССИЮ» shows: the checked session and authoring
// revisions, then the problems and the notes in report order.
func (c SessionCheck) Report() *agentv1.SessionCheckReport {
	report := &agentv1.SessionCheckReport{
		Revisions: &agentv1.Revisions{SessionRevision: c.SessionRevision, AuthoringRevision: c.AuthoringRevision},
	}
	for _, problem := range c.Problems {
		report.Problems = append(report.Problems, sessionFindingToProto(problem))
	}
	for _, note := range c.Notes {
		report.Notes = append(report.Notes, sessionFindingToProto(note))
	}
	return report
}

// SessionCheckFromReport returns the check that report describes, OK. It is
// the inverse of SessionCheck.Report.
func SessionCheckFromReport(report *agentv1.SessionCheckReport) SessionCheck {
	check := SessionCheck{
		OK:                true,
		SessionRevision:   report.GetRevisions().GetSessionRevision(),
		AuthoringRevision: report.GetRevisions().GetAuthoringRevision(),
	}
	for _, problem := range report.GetProblems() {
		check.Problems = append(check.Problems, sessionFindingFromProto(problem))
	}
	for _, note := range report.GetNotes() {
		check.Notes = append(check.Notes, sessionFindingFromProto(note))
	}
	return check
}

// sessionFindingFromProto is the inverse of sessionFindingToProto.
func sessionFindingFromProto(finding *agentv1.SessionFinding) domain.SessionFinding {
	severity := domain.FindingSeverityNote
	if finding.GetSeverity() == agentv1.FindingSeverity_FINDING_SEVERITY_PROBLEM {
		severity = domain.FindingSeverityProblem
	}
	var kind domain.FindingKind
	for domainKind, protoKind := range findingKinds {
		if protoKind == finding.GetKind() {
			kind = domainKind
			break
		}
	}
	return domain.SessionFinding{
		Kind: kind, Severity: severity, Message: finding.GetMessage(),
		TerminalID: finding.GetTerminalId(), NodeID: finding.GetNodeId(), GroupID: finding.GetGroupId(),
		DeviceID: finding.GetDeviceId(), StateID: finding.GetStateId(), TransitionID: finding.GetTransitionId(),
		ConditionID: finding.GetConditionId(), CharacterID: domain.CharacterID(finding.GetCharacterId()),
	}
}
