#!/usr/bin/env bash
# Runs the pinned MCP conformance suite (tests/agent-conformance) against the
# agent MCP adapter fixture, for revision 2026-07-28 with the reviewed
# baseline (research R15). Prints the report directory.
set -euo pipefail

repository_root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "${repository_root}"

if [[ "$(uname -s)" == Darwin ]]; then
  export MACOSX_DEPLOYMENT_TARGET=13.0 CGO_CFLAGS=-mmacosx-version-min=13.0 \
    CGO_LDFLAGS="-mmacosx-version-min=13.0 -Wl,-no_warn_duplicate_libraries"
fi

work_dir="$(mktemp -d "${TMPDIR:-/tmp}/fallout-agent-conformance.XXXXXX")"
fixture_pid=''
cleanup() {
  if [[ -n "${fixture_pid}" ]]; then
    kill "${fixture_pid}" 2>/dev/null || true
    wait "${fixture_pid}" 2>/dev/null || true
  fi
}
trap cleanup EXIT

npm ci --prefix tests/agent-conformance --ignore-scripts --no-audit --no-fund >/dev/null
go build -o "${work_dir}/fixture" ./tests/agent-conformance/fixture

"${work_dir}/fixture" >"${work_dir}/fixture.out" 2>"${work_dir}/fixture.err" &
fixture_pid=$!
url=''
for _ in $(seq 1 50); do
  url="$(head -n 1 "${work_dir}/fixture.out" 2>/dev/null || true)"
  [[ -n "${url}" ]] && break
  if ! kill -0 "${fixture_pid}" 2>/dev/null; then
    cat "${work_dir}/fixture.err" >&2
    printf 'agent conformance: fixture exited before serving\n' >&2
    exit 1
  fi
  sleep 0.1
done
[[ -n "${url}" ]] || { printf 'agent conformance: fixture printed no URL\n' >&2; exit 1; }

report_dir="${work_dir}/results"
status=0
(cd tests/agent-conformance && npx --no-install conformance server \
  --url "${url}" \
  --requirements 2026-07-28 \
  --expected-failures baseline.yml \
  --output-dir "${report_dir}") || status=$?
printf 'agent conformance report: %s\n' "${report_dir}"
exit "${status}"
