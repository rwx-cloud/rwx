#!/usr/bin/env bash
set -euo pipefail

# Under jj a sync must leave the modification time of every unchanged file
# alone. jj snapshots local edits into @, so an edit reaches the sandbox as a
# new commit and is rewritten once, not on every sync.

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
source "${SCRIPT_DIR}/sandbox-helpers.sh"

command -v jj > /dev/null 2>&1 || { echo "FAIL: jj is not installed" >&2; exit 1; }

export JJ_USER="Testing"
export JJ_EMAIL="git@example.com"

jj --no-pager --color=never --quiet git init --colocate > /dev/null

# The sandbox task records /tmp/mtimes-before-first-sync before any sync runs.
start_sandbox "${SCRIPT_DIR}/definitions/sandbox-mtime-sync.yml"
trap stop_sandbox EXIT

snapshot_sandbox_mtimes first-sync
assert_sandbox_rewrote before-first-sync first-sync \
  "the first sync rewrites nothing"

"${RWX_CLI}" sandbox push --id "$SANDBOX_RUN_ID" >/dev/null
snapshot_sandbox_mtimes after-push
assert_sandbox_rewrote first-sync after-push \
  "a push and the sync after it rewrite nothing"

echo "# Change from jj" >> go.mod
snapshot_sandbox_mtimes changed
assert_sandbox_rewrote after-push changed \
  "a sync with one changed file rewrites only that file" go.mod

"${RWX_CLI}" sandbox push --id "$SANDBOX_RUN_ID" >/dev/null
snapshot_sandbox_mtimes changed-after-push
assert_sandbox_rewrote changed changed-after-push \
  "a push with nothing new rewrites nothing"
