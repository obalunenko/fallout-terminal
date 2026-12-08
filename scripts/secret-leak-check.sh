#!/usr/bin/env bash

set -euo pipefail

repository_root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"

fail() {
  printf 'secret leak check: %s\n' "$1" >&2
  return 1
}

list_active_files() {
  if git -C "$repository_root" rev-parse --is-inside-work-tree >/dev/null 2>&1; then
    git -C "$repository_root" ls-files -co --exclude-standard -z
  else
    find "$repository_root" -type f -print0
  fi
}

scan_canary_file() {
  local canary_file="$1"
  local scan_root="${2:-$repository_root}"
  local file relative
  local leaked=0

  while IFS= read -r -d '' file; do
    [[ "$file" == "$canary_file" ]] && continue
    if [[ "$file" = /* ]]; then
      relative="${file#"$scan_root"/}"
    else
      relative="$file"
      file="$scan_root/$file"
    fi
    case "$relative" in
      .git/*|specs/*|node_modules/*|frontend/node_modules/*|frontend/client/node_modules/*|frontend/overseer/node_modules/*|tests/browser/node_modules/*|scripts/secret-leak-check.sh)
        continue
        ;;
    esac
    if grep -IlF -f "$canary_file" "$file" >/dev/null 2>&1; then
      printf 'secret leak check: canary detected in %s (value redacted)\n' "$relative" >&2
      leaked=1
    fi
  done < <(
    if [[ "$scan_root" == "$repository_root" ]]; then
      list_active_files
    else
      find "$scan_root" -type f -print0
    fi
  )
  [[ "$leaked" == 0 ]]
}

check_public_contracts() {
  local forbidden
  forbidden="$(grep -ERIl '(^|[[:space:]_])(authtoken|account_token|player_password|provider_token|credential|secret)[[:space:]]*=' \
    "$repository_root/proto/fallout/terminal/player" \
    "$repository_root/proto/fallout/terminal/persistence" 2>/dev/null || true)"
  [[ -z "$forbidden" ]] || fail 'public or persistent protobuf contract contains a secret field'

  grep -Fq 'optional string generated_password = 3;' \
    "$repository_root/proto/fallout/terminal/private/v1/public_access.proto" ||
    fail 'one-time generated-password result contract is missing'
  grep -Fq 'string replacement_provider_token = 5;' \
    "$repository_root/proto/fallout/terminal/private/v1/public_access.proto" ||
    fail 'narrow provider-token mutation input is missing'
  grep -Fq 'string replacement_player_password = 7;' \
    "$repository_root/proto/fallout/terminal/private/v1/public_access.proto" ||
    fail 'narrow player-password mutation input is missing'

  grep -Fq 'message LogAccessResult {' \
    "$repository_root/proto/fallout/terminal/private/v1/desktop.proto" ||
    fail 'private retained-log access result is missing'
  if grep -ERIl 'LogAccessResult|OpenLogLocation' \
    "$repository_root/proto/fallout/terminal/player" \
    "$repository_root/proto/fallout/terminal/persistence" \
    "$repository_root/frontend/client" >/dev/null 2>&1; then
    fail 'retained-log access escaped into a public or persistent surface'
  fi
}

check_active_sources() {
  local suspicious
  suspicious="$(git -C "$repository_root" grep -IlE \
    '(ngrok[_-]?authtoken|provider[_-]?token|player[_-]?password)[[:space:]]*[:=][[:space:]]*["'"'][^"'"']{8,}["'"']' \
    -- ':!specs/**' ':!**/*_test.go' ':!tests/browser/**' ':!scripts/secret-leak-check.sh' 2>/dev/null || true)"
  [[ -z "$suspicious" ]] || {
    while IFS= read -r file; do
      [[ -n "$file" ]] && printf 'secret leak check: suspicious literal in %s (value redacted)\n' "$file" >&2
    done <<<"$suspicious"
    return 1
  }

  if grep -E '(localStorage|sessionStorage).*(providerToken|playerPassword|generatedPassword)|(providerToken|playerPassword|generatedPassword).*(localStorage|sessionStorage)' \
    "$repository_root/frontend/overseer/src/"*.js >/dev/null 2>&1; then
    fail 'Overseer frontend persists a public-access secret in browser storage'
  fi

  grep -Fq 'replacementProviderToken' "$repository_root/frontend/overseer/src/overseer.js" ||
    fail 'Overseer secret mutation flow is not implemented yet'
  grep -Fq 'generatedPassword' "$repository_root/frontend/overseer/src/overseer.js" ||
    fail 'one-time generated-password presentation is not implemented yet'
}

check_generated_password_scope() {
  local file unexpected=''

  while IFS= read -r file; do
    [[ -n "$file" ]] || continue
    case "$file" in
      app.go|app_contract.go|internal/tunnel/secret.go|proto/fallout/terminal/private/v1/public_access.proto|internal/gen/fallout/terminal/private/v1/public_access.pb.go|frontend/overseer/src/desktop-api.js|frontend/overseer/src/overseer.js|frontend/overseer/src/index.html|frontend/overseer/src/overseer.css|frontend/overseer/bindings/github.com/obalunenko/Fallout-Terminal/v2/models.js)
        ;;
      *)
        unexpected="${unexpected}${file}"$'\n'
        ;;
    esac
  done < <(git -C "$repository_root" grep -IlE 'generated[_-]?password|generatedPassword|GeneratedPassword' \
    -- ':!specs/**' ':!*_test.go' ':!**/*_test.go' ':!tests/**' ':!scripts/secret-leak-check.sh' 2>/dev/null || true)

  if [[ -n "$unexpected" ]]; then
    while IFS= read -r file; do
      [[ -n "$file" ]] && printf 'secret leak check: generated-password surface outside one-time flow: %s\n' "$file" >&2
    done <<<"$unexpected"
    return 1
  fi

  if grep -ERIl 'generated[_-]?password|generatedPassword|GeneratedPassword' \
    "$repository_root/proto/fallout/terminal/player" \
    "$repository_root/proto/fallout/terminal/persistence" \
    "$repository_root/internal/session" \
    "$repository_root/internal/playerconfig" >/dev/null 2>&1; then
    fail 'generated password escaped into a public or persistent contract'
    return 1
  fi

  grep -Fq "generatedPasswordValue.textContent = '';" "$repository_root/frontend/overseer/src/overseer.js" ||
    fail 'one-time generated-password presentation is not cleared on completion'
  grep -Fq 'btnCopyGeneratedPassword.onclick = null;' "$repository_root/frontend/overseer/src/overseer.js" ||
    fail 'one-time generated-password callback retains its value after completion'
  grep -Fq 'afterGenerated.generatedPassword).toBeUndefined()' \
    "$repository_root/tests/browser/desktop-api.spec.mjs" ||
    fail 'browser contract does not prove generated-password non-readback'
  grep -Fq "locator('#generatedPasswordValue')).toHaveText('')" \
    "$repository_root/tests/browser/public-access-settings.spec.mjs" ||
    fail 'browser journey does not prove one-time presentation clearing'
}

check_development_override_scope() {
  local override="$repository_root/internal/tunnel/test_override.go"
  [[ -f "$override" ]] || { fail 'development/test public-access override is missing'; return 1; }

  local name
  for name in \
    FALLOUT_NGROK_AUTHTOKEN \
    FALLOUT_NGROK_RESERVED_DOMAIN \
    FALLOUT_PUBLIC_TEST_USERNAME \
    FALLOUT_PUBLIC_TEST_PASSWORD; do
    grep -Fq "$name" "$override" || { fail "approved development override name is missing: $name"; return 1; }
  done
  if grep -Fq 'os.Environ' "$override"; then
    fail 'development override enumerates the process environment'
    return 1
  fi
  grep -Fq 'publicAccessStoresForProfile(publicSettings, publicSecrets, packaged, os.LookupEnv)' \
    "$repository_root/main.go" || fail 'root composition does not explicitly gate the development override from packaged production'
}

check_native_secure_store_scope() {
  local provider
  for provider in keychain_windows.go keychain_linux.go; do
    provider="$repository_root/internal/platform/$provider"
    [[ -f "$provider" ]] || { fail "native secure credential provider is missing: ${provider##*/}"; return 1; }
    grep -Fq 'clear(' "$provider" || { fail "native credential provider does not clear temporary secret bytes: ${provider##*/}"; return 1; }
    if grep -Eq 'os\.(Create|OpenFile|WriteFile)|os\.(Getenv|LookupEnv)' "$provider"; then
      fail "native credential provider contains a file or environment fallback: ${provider##*/}"
      return 1
    fi
  done

  grep -Fq 'NewPlatformSecureCredentialStore(packaged)' "$repository_root/main.go" ||
    fail 'root composition does not select the platform-native secure credential store'

  local category
  for category in secret_store_locked secret_store_denied secret_store_unavailable; do
    grep -Fq "$category" "$repository_root/frontend/overseer/src/overseer.js" ||
      { fail "Overseer is missing platform-neutral secure-store wording for $category"; return 1; }
  done
  if grep -Fiq 'Keychain' "$repository_root/frontend/overseer/src/overseer.js"; then
    fail 'Overseer contains macOS-specific credential-store wording'
    return 1
  fi
}

# The agent access key is "ftk_" followed by 43 base64url characters
# (internal/agent/mcp/auth.go). It reaches the Overseer only inside the
# one-time connection command of an agent access command result.
agent_access_key_pattern='ftk_[A-Za-z0-9_-]{43}'

check_agent_access_key_scope() {
  local file leaked='' unexpected=''

  while IFS= read -r file; do
    [[ -n "$file" ]] && leaked="${leaked}${file}"$'\n'
  done < <(git -C "$repository_root" grep --untracked -IlE "$agent_access_key_pattern" \
    -- ':!specs/**' ':!scripts/secret-leak-check.sh' 2>/dev/null || true)
  if [[ -n "$leaked" ]]; then
    while IFS= read -r file; do
      [[ -n "$file" ]] && printf 'secret leak check: agent access key in %s (value redacted)\n' "$file" >&2
    done <<<"$leaked"
    return 1
  fi

  while IFS= read -r file; do
    [[ -n "$file" ]] || continue
    case "$file" in
      agent_access.go|app_contract.go|desktop_service.go|proto/fallout/terminal/agentaccess/v1/agent_access.proto|internal/gen/fallout/terminal/agentaccess/v1/agent_access.pb.go|frontend/overseer/src/desktop-api.js|frontend/overseer/src/overseer.js|frontend/overseer/bindings/github.com/obalunenko/Fallout-Terminal/v2/models.js)
        ;;
      *)
        unexpected="${unexpected}${file}"$'\n'
        ;;
    esac
  done < <(git -C "$repository_root" grep --untracked -IlE 'connection[_-]?command|connectionCommand|ConnectionCommand' \
    -- ':!specs/**' ':!*_test.go' ':!**/*_test.go' ':!tests/**' ':!scripts/secret-leak-check.sh' 2>/dev/null || true)
  if [[ -n "$unexpected" ]]; then
    while IFS= read -r file; do
      [[ -n "$file" ]] && printf 'secret leak check: agent connection command outside the one-time flow: %s\n' "$file" >&2
    done <<<"$unexpected"
    return 1
  fi

  if grep -E '(localStorage|sessionStorage).*(connectionCommand|oneTimeCommand|transientCommand)|(connectionCommand|oneTimeCommand|transientCommand).*(localStorage|sessionStorage)' \
    "$repository_root/frontend/overseer/src/"*.js >/dev/null 2>&1; then
    fail 'Overseer frontend persists the agent connection command in browser storage'
    return 1
  fi
  grep -Fq "agentAccessCommandValue.textContent = '';" "$repository_root/frontend/overseer/src/overseer.js" ||
    { fail 'one-time agent connection command is not cleared when its dialog closes'; return 1; }
  grep -Fq 'expect(await leakedCommand(page)).toEqual([]);' "$repository_root/tests/browser/agent-access.spec.mjs" ||
    { fail 'browser journey does not prove the agent connection command is cleared (SC-006)'; return 1; }
}

# check_agent_outputs runs the agent journey of TestAgentOutputsCarryNoAccessKey
# and scans every tool response, agent.* record, event, and access status it
# captured for an agent access key (SC-006). Run cards are scanned as the
# goldens the agent tests keep in the tree.
check_agent_outputs() {
  local output_dir status=0
  output_dir="$(mktemp -d)"
  if [[ "$(uname -s)" == Darwin ]]; then
    export MACOSX_DEPLOYMENT_TARGET=13.0 CGO_CFLAGS=-mmacosx-version-min=13.0 \
      CGO_LDFLAGS="-mmacosx-version-min=13.0 -Wl,-no_warn_duplicate_libraries"
  fi
  if ! (cd "$repository_root" && FALLOUT_AGENT_LEAK_OUTPUT="$output_dir" \
    go test -count=1 -run '^TestAgentOutputsCarryNoAccessKey$' . >/dev/null); then
    fail 'agent output journey failed; run go test -run TestAgentOutputsCarryNoAccessKey .'
    status=1
  elif ! find "$output_dir" -type f -name '*.json' | grep -q .; then
    fail 'agent output journey captured no outputs'
    status=1
  elif grep -rIlE "$agent_access_key_pattern" "$output_dir" >/dev/null 2>&1; then
    fail 'agent access key found in captured agent outputs (value redacted)'
    status=1
  fi
  rm -rf "$output_dir"
  return "$status"
}

check_tree() {
  local canary_file="${1:-}"
  local scan_root="${2:-$repository_root}"
  check_public_contracts
  check_active_sources
  check_generated_password_scope
  check_development_override_scope
  check_native_secure_store_scope
  check_agent_access_key_scope
  check_agent_outputs
  if [[ -n "$canary_file" ]]; then
    [[ -s "$canary_file" ]] || { fail 'canary file is missing or empty'; return 1; }
    [[ -d "$scan_root" ]] || { fail 'canary scan root is missing or not a directory'; return 1; }
    scan_canary_file "$canary_file" "$scan_root"
  fi
  printf 'Secret-bearing fields remain confined to narrow private inputs/results; no forbidden leak was detected.\n'
}

self_test() {
  local fixture_root canary_file surface
  local -a surfaces=(
    'errors/start-error.txt'
    'application-update/errors/check.txt'
    'application-update/errors/download.txt'
    'application-update/errors/verify.txt'
    'application-update/errors/stage.txt'
    'application-update/errors/apply.txt'
    'logs/application.log'
    'application-update/logs/helper.log'
    'events/public-access-status.json'
    'application-update/events/application-update-status.json'
    'protobuf/private-result.bin'
    'application-update/protobuf/update-command-result.bin'
    'config/public-access.json'
    'application-update/recovery/update-recovery.json'
    'application-update/environment/helper.env'
    'Application Support/Fallout Terminal/public-access.json'
    'Windows/Credentials/credential.bin'
    'Secret Service/login/item.bin'
    'sessions/session-v1.json'
    'player-config/player-config-v1.json'
    'args/process.args'
    'fixtures/public-access.json'
    'frontend/local-storage.json'
    'package/Fallout Terminal.app/Contents/Resources/diagnostic.json'
    'package/Fallout-Terminal-windows-amd64/resources/diagnostic.json'
    'package/Fallout-Terminal-linux-arm64/resources/diagnostic.json'
    'events/agent-access-status.json'
    'events/agent-confirmations.json'
    'logs/agent.log'
    'config/agent-access.json'
    'Application Support/Fallout Terminal/agent-access.json'
    'bindings/github.com/obalunenko/Fallout-Terminal/v2/models.js'
    'fixtures/agent-access.json'
    'frontend/session-storage.json'
    'agent/mcp-response.json'
  )
  fixture_root="$(mktemp -d)"
  trap 'rm -rf "$fixture_root"' RETURN
  canary_file="$fixture_root/.canaries"
  mkdir -p "$fixture_root/surfaces"
  {
    printf 'https://updates.example.invalid/archive.zip?token=github_pat_'
    LC_ALL=C tr -dc 'A-Za-z0-9' </dev/urandom | head -c 96 || true
    printf '\n'
    printf 'github_pat_'
    LC_ALL=C tr -dc 'A-Za-z0-9' </dev/urandom | head -c 112 || true
    printf '\n'
    printf '/Users/update-canary-account/Downloads/'
    LC_ALL=C tr -dc 'A-Za-z0-9' </dev/urandom | head -c 128 || true
    printf '/Fallout-Terminal.zip\n'
    printf 'ftk_'
    LC_ALL=C tr -dc 'A-Za-z0-9_-' </dev/urandom | head -c 43 || true
    printf '\n'
  } >"$canary_file"
  grep -Eq "^${agent_access_key_pattern}\$" "$canary_file" ||
    { fail 'self-test agent access key canary is malformed'; return 1; }

  for surface in "${surfaces[@]}"; do
    mkdir -p "$fixture_root/surfaces/$(dirname "$surface")"
    cp "$canary_file" "$fixture_root/surfaces/$surface"
    if scan_canary_file "$canary_file" "$fixture_root/surfaces" >/dev/null 2>&1; then
      fail "self-test accepted a canary on $surface"
      return 1
    fi
    : >"$fixture_root/surfaces/$surface"
  done

  scan_canary_file "$canary_file" "$fixture_root/surfaces"
  local key_canary
  key_canary="$(grep -E "^${agent_access_key_pattern}\$" "$canary_file")"
  mkdir -p "$fixture_root/agent-fixture"
  printf 'claude mcp add --transport http --scope user fallout-terminal http://127.0.0.1:3691/mcp --header "Authorization: Bearer %s"\n' \
    "$key_canary" >"$fixture_root/agent-fixture/connection-command.txt"
  if ! grep -rIlE "$agent_access_key_pattern" "$fixture_root/agent-fixture" >/dev/null 2>&1; then
    fail 'self-test did not recognize an agent access key in a connection command'
    return 1
  fi
  printf 'Secret leak detector self-test passed across update URLs, tokens, agent access keys, paths, errors, logs, events, bindings, protobuf, recovery, helper environment, config, native credential stores, session, player-config, args, fixtures, frontend, and packaged resources.\n'
}

case "${1:-}" in
  '')
    check_tree
    ;;
  --canary-file)
    if [[ "$#" == 2 ]]; then
      check_tree "$2"
    elif [[ "$#" == 4 && "$3" == --scan-root ]]; then
      check_tree "$2" "$4"
    else
      fail 'usage: secret-leak-check.sh --canary-file PATH [--scan-root DIRECTORY]'
      exit 2
    fi
    ;;
  --self-test)
    self_test
    ;;
  *)
    fail 'usage: secret-leak-check.sh [--canary-file PATH [--scan-root DIRECTORY]|--self-test]'
    ;;
esac
