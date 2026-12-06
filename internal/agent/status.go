package agent

import (
	"context"
	"slices"

	agentv1 "github.com/obalunenko/Fallout-Terminal/v2/internal/gen/fallout/terminal/agent/v1"
)

// protocolRevision names the revision of the tool contract that get_status
// reports: the protobuf package the tool schemas derive from.
var protocolRevision = string(agentv1.File_fallout_terminal_agent_v1_agent_proto.Package())

// StatusInfo is what get_status reports that does not change during a run.
type StatusInfo struct {
	// ApplicationVersion is the running application's version.
	ApplicationVersion string
	// Playbooks are the playbook names, in the order skills/list lists them.
	Playbooks []string
}

// GetStatus returns the get_status handler (contracts/agent-tools.md #1). It
// reports the application version, the open session and player
// configuration with their paths (FR-023), the broadcast, public access in
// redacted form, the playbooks, and the revisions. It never changes state.
func GetStatus(overseer Overseer, info StatusInfo) Handler {
	playbooks := slices.Clone(info.Playbooks)
	return func(_ context.Context, call *Call) (Reply, error) {
		snapshot := call.Snapshot
		status := overseer.Status()
		result := &agentv1.StatusResult{
			ApplicationVersion: info.ApplicationVersion,
			ProtocolRevision:   protocolRevision,
			BroadcastRunning:   snapshot.Broadcasting(),
			ActiveTerminalId:   snapshot.ActiveTerminalID(),
			PublicAccessState:  string(status.PublicAccess),
			PlayerAddresses:    slices.Clone(status.PlayerAddresses),
			Playbooks:          slices.Clone(playbooks),
			Revisions:          snapshot.Revisions(),
		}
		if snapshot.Session != nil {
			result.SessionOpen = true
			result.SessionPath = status.SessionPath
			result.SessionName = snapshot.Session.Name
		}
		if snapshot.Coordination != nil && snapshot.Coordination.PlayerConfig != nil {
			result.PlayerConfigPath = snapshot.Coordination.PlayerConfig.FilePath
			result.PlayerConfigStatus = snapshot.Coordination.PlayerConfig.Status
		}
		return Immediate(result), nil
	}
}
