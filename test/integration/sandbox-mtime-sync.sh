#!/usr/bin/env bash
set -euo pipefail

# A sync must leave the modification time of every unchanged file alone. File
# watchers in the sandbox treat a new modification time as a change.

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
source "${SCRIPT_DIR}/sandbox-helpers.sh"

background_key="mtime-sync"
start_head=$(git rev-parse HEAD)
marker=$(mktemp)

cleanup() {
  set +e
  if [ -n "${SANDBOX_RUN_ID:-}" ]; then
    "${RWX_CLI}" sandbox background stop --id "$SANDBOX_RUN_ID" --key "$background_key" >/dev/null 2>&1
    "${RWX_CLI}" sandbox stop --id "$SANDBOX_RUN_ID" >/dev/null 2>&1
  fi
  rm -f "$marker"
  git reset -q --soft "$start_head"
  git restore --staged --worktree go.mod LICENSE
}
trap cleanup EXIT

# The sandbox task records /tmp/mtimes-before-first-sync before any sync runs.
start_sandbox "${SCRIPT_DIR}/definitions/sandbox-mtime-sync.yml"

snapshot_sandbox_mtimes first-sync
assert_sandbox_rewrote before-first-sync first-sync \
  "the first sync rewrites nothing"

snapshot_sandbox_mtimes after-exec
assert_sandbox_rewrote first-sync after-exec \
  "a sync after an exec rewrites nothing"

"${RWX_CLI}" sandbox push --id "$SANDBOX_RUN_ID" >/dev/null
snapshot_sandbox_mtimes after-push
assert_sandbox_rewrote after-exec after-push \
  "a push and the sync after it rewrite nothing"

"${RWX_CLI}" sandbox background --id "$SANDBOX_RUN_ID" --key "$background_key" --json \
  -- sh -c 'while :; do sleep 60; done' >/dev/null
snapshot_sandbox_mtimes after-background
assert_sandbox_rewrote after-push after-background \
  "a background start and the sync after it rewrite nothing"

"${RWX_CLI}" sandbox background restart --id "$SANDBOX_RUN_ID" --key "$background_key" --json >/dev/null
snapshot_sandbox_mtimes after-restart
assert_sandbox_rewrote after-background after-restart \
  "a background restart and the sync after it rewrite nothing"

# An uncommitted local change is reapplied on every sync.
echo "# Uncommitted change" >> go.mod
snapshot_sandbox_mtimes dirty
assert_sandbox_rewrote after-restart dirty \
  "a sync with one uncommitted change rewrites only that file" go.mod

"${RWX_CLI}" sandbox push --id "$SANDBOX_RUN_ID" >/dev/null
snapshot_sandbox_mtimes dirty-after-push
assert_sandbox_rewrote dirty dirty-after-push \
  "a push with one uncommitted change rewrites only that file" go.mod

git -c user.name=Testing -c user.email=git@example.com -c commit.gpgsign=false \
  commit --quiet --no-verify -m "Change go.mod" go.mod
snapshot_sandbox_mtimes committed
assert_sandbox_rewrote dirty-after-push committed \
  "a sync of a new commit rewrites only the files it changed" go.mod

"${RWX_CLI}" sandbox push --id "$SANDBOX_RUN_ID" >/dev/null
snapshot_sandbox_mtimes committed-after-push
assert_sandbox_rewrote committed committed-after-push \
  "a push with nothing new after a commit rewrites nothing"

# A change made in the sandbox is pulled back. Locally, only that file changes.
touch "$marker"
"${RWX_CLI}" sandbox exec --id "$SANDBOX_RUN_ID" -- sh -c 'echo "# Sandbox change" >> LICENSE' >/dev/null

# find compares below one second, which test's -nt does not in every bash.
locally_rewritten=$(git ls-files -z | xargs -0 sh -c 'find "$@" -newer "$0"' "$marker")
if [ "$locally_rewritten" != "LICENSE" ]; then
  echo "FAIL: pulling one changed file should rewrite only that file locally"
  echo "locally rewritten files (first 20 of $(echo "$locally_rewritten" | grep -c .)):"
  echo "$locally_rewritten" | head -20
  exit 1
fi
echo "ok: pulling one changed file rewrites only that file locally"

snapshot_sandbox_mtimes after-pull
assert_sandbox_rewrote committed-after-push after-pull \
  "a sync after a pulled change rewrites only that file" LICENSE
