#!/usr/bin/env bash
set -euo pipefail

# An exec without a prior start creates the sandbox and runs its first sync in
# one step. That sync must leave the modification time of every unchanged file
# alone.

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
source "${SCRIPT_DIR}/sandbox-helpers.sh"

cleanup() {
  set +e
  if [ -n "${SANDBOX_RUN_ID:-}" ]; then
    "${RWX_CLI}" sandbox stop --id "$SANDBOX_RUN_ID" >/dev/null 2>&1
  fi
  git restore --staged --worktree go.mod
}
trap cleanup EXIT

echo "# Uncommitted change" >> go.mod

# The sandbox task records /tmp/mtimes-before-first-sync before any sync runs.
exec_result=$("${RWX_CLI}" sandbox exec \
  --json \
  --init "ref=${COMMIT_SHA}" \
  --init "cli=${COMMIT_SHA}" \
  "${SCRIPT_DIR}/definitions/sandbox-mtime-sync.yml" \
  -- sh -c "git ls-files -z | xargs -0 stat -c '%y %n' > /tmp/mtimes-first-sync")
SANDBOX_RUN_ID=$(echo "$exec_result" | jq -r '.RunID // empty')
if [ -z "$SANDBOX_RUN_ID" ]; then
  echo "exec did not return a run ID"
  echo "$exec_result"
  exit 1
fi

assert_sandbox_rewrote before-first-sync first-sync \
  "the first sync of a new sandbox rewrites only the uncommitted change" go.mod

snapshot_sandbox_mtimes second-sync
assert_sandbox_rewrote first-sync second-sync \
  "the second sync of a new sandbox rewrites only the uncommitted change" go.mod

git restore --staged --worktree go.mod
snapshot_sandbox_mtimes reverted
assert_sandbox_rewrote second-sync reverted \
  "a sync after reverting the uncommitted change rewrites only that file" go.mod

"${RWX_CLI}" sandbox push --id "$SANDBOX_RUN_ID" >/dev/null
snapshot_sandbox_mtimes reverted-after-push
assert_sandbox_rewrote reverted reverted-after-push \
  "a push with a clean tree rewrites nothing"
