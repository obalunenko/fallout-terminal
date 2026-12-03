#!/usr/bin/env bash
set -euo pipefail

repository_root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "${repository_root}"

root_module_before="$(shasum -a 256 go.mod go.sum)"

# Each fixture is a checked-in generation output that proto-check must reject
# after a deliberate edit and then restore through regeneration.
fixtures=(
  internal/gen/fallout/terminal/player/v1/player.pb.go
  internal/agent/mcp/agent_descriptors.binpb
)
backup="$(mktemp "${TMPDIR:-/tmp}/fallout-proto-drift.XXXXXX")"
fixture=""
restore_fixture() {
  if [[ -n "${fixture}" ]]; then
    cp "${backup}" "${fixture}"
  fi
  rm -f "${backup}"
}
trap restore_fixture EXIT

for fixture in "${fixtures[@]}"; do
  cp "${fixture}" "${backup}"
  printf '\n// deliberate generated drift fixture\n' >> "${fixture}"
  if scripts/proto-check.sh; then
    printf 'proto-check accepted a deliberate edit to checked-in %s\n' "${fixture}" >&2
    exit 1
  fi
  if ! cmp -s "${fixture}" "${backup}"; then
    printf 'proto-check did not restore %s through regeneration\n' "${fixture}" >&2
    exit 1
  fi
done
fixture=""
if [[ "$(shasum -a 256 go.mod go.sum)" != "${root_module_before}" ]]; then
  printf 'proto drift verification modified root go.mod or go.sum\n' >&2
  exit 1
fi

printf 'Checked-in generated drift is rejected before deterministic verification.\n'
