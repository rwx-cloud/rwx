#!/usr/bin/env bash
# Shared helpers for sandbox integration tests.

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "${SCRIPT_DIR}/../.." && pwd)"
RWX_CLI="${REPO_ROOT}/rwx"

start_sandbox() {
  local sandbox_config="${1:-${SCRIPT_DIR}/definitions/sandbox.yml}"
  local sandbox_result
  local exit_code=0
  sandbox_result=$("${RWX_CLI}" sandbox start "${sandbox_config}" --json --init "ref=${COMMIT_SHA}" --init "cli=${COMMIT_SHA}" --wait) || exit_code=$?

  if [ "$exit_code" -ne 0 ]; then
    echo "sandbox start failed with exit code ${exit_code}"
    echo "${sandbox_result}"
    exit 1
  fi

  local sandbox_url
  sandbox_url=$(echo "${sandbox_result}" | jq -r ".RunURL // empty")

  SANDBOX_RUN_ID=$(echo "${sandbox_result}" | jq -r ".RunID // empty")
  export SANDBOX_RUN_ID

  if [ -n "$sandbox_url" ]; then
    echo "Sandbox URL: ${sandbox_url}"
    echo "$sandbox_url" > "$RWX_LINKS/Sandbox Run"
  fi

  if [ -z "$SANDBOX_RUN_ID" ]; then
    echo "sandbox start did not return a run ID"
    exit 1
  fi
}

stop_sandbox() {
  if [ -z "${SANDBOX_RUN_ID:-}" ]; then
    echo "No sandbox run ID available to stop" >&2
    return 1
  fi
  # Parallel tests can discover each other's sandboxes, so cleanup must target
  # only the run created by this test.
  "${RWX_CLI}" sandbox stop --id "$SANDBOX_RUN_ID"
}

# Record the modification time of every tracked file in the sandbox under a
# name. The exec syncs first, so the snapshot shows what that sync left behind.
snapshot_sandbox_mtimes() {
  "${RWX_CLI}" sandbox exec --id "$SANDBOX_RUN_ID" -- \
    sh -c "git ls-files -z | xargs -0 stat -c '%y %n' > /tmp/mtimes-$1"
}

# Fail unless the tracked files whose modification time differs between two
# snapshots are exactly the expected files.
#
# Usage: assert_sandbox_rewrote <from> <to> <description> [expected-file...]
assert_sandbox_rewrote() {
  local from="$1" to="$2" description="$3"
  shift 3

  local expected=""
  if [ "$#" -gt 0 ]; then
    expected=$(printf '%s\n' "$@" | sort)
  fi

  # The exec also prints sync messages, so each file is marked with a prefix.
  local actual
  actual=$("${RWX_CLI}" sandbox exec --id "$SANDBOX_RUN_ID" -- \
    sh -c "cat /tmp/mtimes-${from} /tmp/mtimes-${to} | sort | uniq -u | sed 's/^[^ ]* [^ ]* [^ ]* /rewritten: /' | sort -u" \
    | sed -n 's/^rewritten: //p' | sort)

  if [ "$actual" != "$expected" ]; then
    echo "FAIL: ${description}"
    echo "expected rewritten files: '${expected}'"
    echo "actual rewritten files (first 20 of $(echo "$actual" | grep -c .)):"
    echo "$actual" | head -20
    exit 1
  fi
  echo "ok: ${description}"
}
