#!/bin/sh
set -eu

root=$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd)
cd "$root"

temporary=$(mktemp -d "${TMPDIR:-/tmp}/fallout-wails-bindings.XXXXXX")
trap 'rm -rf "$temporary"' EXIT HUP INT TERM
first="$temporary/first"
second="$temporary/second"

generate() {
    destination=$1
    GOCACHE=${GOCACHE:-${TMPDIR:-/tmp}/fallout-terminal-go-cache} \
        go tool -modfile=tools/wails/go.mod wails3 generate bindings \
        -clean -d "$destination" ./... >/dev/null
}

generate "$first"
generate "$second"
diff -ru "$first" "$second"
diff -ru frontend/overseer/bindings "$first"

service=$(find "$first" -type f -name desktopservice.js -print)
test "$(printf '%s\n' "$service" | sed '/^$/d' | wc -l | tr -d ' ')" = 1

actual="$temporary/actual-methods"
expected="$temporary/expected-methods"
sed -n 's/^export function \([A-Za-z0-9_]*\)(.*/\1/p' "$service" | LC_ALL=C sort >"$actual"
printf '%s\n' \
    AddCharacter ApplyFacilityDeviceTransition AssignCharacter CheckSession CopyDemo CopyPublicAccessCredentials DecideAgentConfirmation DeleteCharacter DescribePresentation DisableAgentAccess EnableAgentAccess EndBroadcast ForceFacilityDeviceState ForceHackSuccess \
	GeneratePlayerPassword GetAgentAccess GetApplicationUpdateStatus GetPublicAccess GetRuntimeStatus InspectFacilityDependencies LoadReferencedPlayerConfig MoveCharacter NewPlayerConfig NewSession \
	OpenLogLocation OpenPlayerConfig OpenSession OpenURL PreviewFacility ReleaseCharacter RenameLogicalSession ReplaceAgentAccessKey ReplaceTerminalGroups \
	RequestTerminalActivation RequestTerminalClear ResetCommandState ResetFacilityDevice ResetFailedHack ResetScene ResolveApplicationUpdateOffer ResolveApplicationUpdateRestart ResolveCommandExecution ResolveTerminalNavigation ResolveTerminalSwitch \
	SaveAuthoring SavePublicAccessSettings SetActiveController SetFacilityConditionActive StartBroadcast StartPublicAccess \
    StopPublicAccess UpdateCharacter | LC_ALL=C sort >"$expected"
diff -u "$expected" "$actual"
test "$(wc -l <"$actual" | tr -d ' ')" = 52

assert_method_signature() {
    method=$1
    parameter=$2
    result=$3
    awk -v declaration="export function $method(payload) {" -v parameter="$parameter" -v result="$result" '
        $0 == " * @param {" parameter "} payload" { saw_parameter = 1; next }
        saw_parameter && $0 == " * @returns {" result "}" { saw_result = 1; next }
        saw_parameter && saw_result && $0 == declaration { found = 1 }
        /^export function / { saw_parameter = 0; saw_result = 0 }
        END { if (!found) exit 1 }
    ' "$service"
}

assert_method_signature ApplyFacilityDeviceTransition '$models.FacilityDeviceTransitionPayload' '$CancellablePromise<domain$0.FacilityOperationResult>'
assert_method_signature DescribePresentation '$models.PresentationPayload' '$CancellablePromise<$models.PresentationResult>'
assert_method_signature ForceFacilityDeviceState '$models.FacilityDeviceForcePayload' '$CancellablePromise<domain$0.FacilityOperationResult>'
assert_method_signature InspectFacilityDependencies '$models.FacilityDependencyInspectionPayload' '$CancellablePromise<$models.FacilityDependencyInspectionResult>'
assert_method_signature PreviewFacility '$models.FacilityPreviewPayload' '$CancellablePromise<$models.FacilityPreviewResult>'
assert_method_signature ResetFacilityDevice '$models.FacilityDeviceResetPayload' '$CancellablePromise<domain$0.FacilityOperationResult>'
assert_method_signature ResetScene '$models.SceneResetPayload' '$CancellablePromise<domain$0.FacilityOperationResult>'
assert_method_signature SaveAuthoring '$models.AuthoringSavePayload' '$CancellablePromise<domain$0.FacilityOperationResult>'
assert_method_signature SetFacilityConditionActive '$models.FacilityConditionActivePayload' '$CancellablePromise<domain$0.FacilityOperationResult>'
assert_method_signature EnableAgentAccess '$models.AgentAccessCommandPayload' '$CancellablePromise<$models.AgentAccessCommandResult>'
assert_method_signature DisableAgentAccess '$models.AgentAccessCommandPayload' '$CancellablePromise<$models.AgentAccessCommandResult>'
assert_method_signature ReplaceAgentAccessKey '$models.AgentAccessCommandPayload' '$CancellablePromise<$models.AgentAccessCommandResult>'
assert_method_signature DecideAgentConfirmation '$models.AgentConfirmationDecisionPayload' '$CancellablePromise<$models.AgentConfirmationDecisionResult>'

for forbidden in Start Shutdown ServiceStartup ServiceShutdown Dispatch Call Capabilities \
    ReadFile WriteFile Exec Environment OpenDialog Browser PlayerService Subscribe; do
    ! grep -qx "$forbidden" "$actual"
done

! grep -ERn 'github\.com/wailsapp/wails/v2|frontend/wailsjs|window\.(go|runtime)|generic.?dispatch' "$first"
! grep -ERn 'ApplicationUpdate|fallout\.terminal\.private' frontend/client/gen
test -f "$first/github.com/obalunenko/Fallout-Terminal/v2/desktopservice.js"

event_types="$first/github.com/wailsapp/wails/v3/internal/eventdata.d.ts"
test -f "$event_types"
for event in server-info client-count hack-state coordination-state session-state public-access-status application-update-status agent-access-status agent-confirmations; do
    grep -q "\"$event\"" "$event_types"
done
test "$(grep -E '^[[:space:]]+"(server-info|client-count|hack-state|coordination-state|session-state|public-access-status|application-update-status|agent-access-status|agent-confirmations)"' "$event_types" | wc -l | tr -d ' ')" = 9
test "$(grep -cE '^[[:space:]]+"[a-z-]+":' "$event_types" | tr -d ' ')" = 9

echo "Wails bindings are deterministic and expose exactly 52 accepted desktop methods and nine named events."
