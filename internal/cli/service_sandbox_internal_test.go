package cli

import (
	"fmt"
	"testing"

	"github.com/rwx-cloud/rwx/internal/errors"
	"github.com/stretchr/testify/require"
)

func TestIsShallowUpdateRejection(t *testing.T) {
	t.Run("matches the receiver rejection regardless of case", func(t *testing.T) {
		err := fmt.Errorf("git push failed: To sandbox:.\n ! [remote rejected] abc -> refs/rwx/sync-push (shallow update not allowed)")
		require.True(t, isShallowUpdateRejection(err))
	})

	t.Run("does not match unrelated push failures", func(t *testing.T) {
		require.False(t, isShallowUpdateRejection(nil))
		require.False(t, isShallowUpdateRejection(fmt.Errorf("git push failed: permission denied")))
	})
}

func TestIsSandboxMissingHistoryRejection(t *testing.T) {
	t.Run("matches the unpack failure from a shallow sandbox", func(t *testing.T) {
		err := fmt.Errorf("git push failed: remote: fatal: unresolved deltas left after unpacking\nerror: remote unpack failed: unpack-objects abnormal exit\n ! [remote rejected] HEAD -> refs/rwx/sync-push (unpacker error)")
		require.True(t, isSandboxMissingHistoryRejection(err))
	})

	t.Run("matches the missing objects rejection from a shallow sandbox", func(t *testing.T) {
		err := fmt.Errorf("git push failed: remote: fatal: revision walk setup failed\n ! [remote rejected] HEAD -> refs/rwx/sync-push (missing necessary objects)")
		require.True(t, isSandboxMissingHistoryRejection(err))
	})

	t.Run("does not match unrelated push failures", func(t *testing.T) {
		require.False(t, isSandboxMissingHistoryRejection(nil))
		require.False(t, isSandboxMissingHistoryRejection(fmt.Errorf("git push failed: permission denied")))
		require.False(t, isSandboxMissingHistoryRejection(fmt.Errorf("git push failed: (shallow update not allowed)")))
	})
}

func TestSandboxSyncFailureReason(t *testing.T) {
	cases := []struct {
		name     string
		err      error
		expected string
	}{
		{"nil", nil, ""},
		{"shallow", errors.WrapSentinel(fmt.Errorf("x"), errors.ErrShallowClone), "shallow_clone"},
		{"no git dir", errors.WrapSentinel(fmt.Errorf("x"), errors.ErrSandboxNoGitDir), "no_git_dir"},
		{"patch", errors.WrapSentinel(fmt.Errorf("x"), errors.ErrPatch), "patch"},
		{"other", fmt.Errorf("something else"), "other"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.expected, sandboxSyncFailureReason(tc.err))
		})
	}
}

func TestSandboxLFSFilesFromFsckOutput(t *testing.T) {
	oid := "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

	t.Run("parses a single missing object and ignores the repair status line", func(t *testing.T) {
		output := "objects: openError: large.bin (" + oid + ") could not be checked: no such file or directory\n" +
			"objects: repair: moving corrupt objects to /sandbox/.git/lfs/bad"
		require.Equal(t, []string{"large.bin"}, sandboxLFSFilesFromFsckOutput(output))
	})

	t.Run("parses multiple objects across categories", func(t *testing.T) {
		output := "objects: openError: a/one.bin (" + oid + ") could not be checked: no such file or directory\n" +
			"objects: corruptObject: two.bin (" + oid + ") is corrupt\n" +
			"objects: repair: moving corrupt objects to /sandbox/.git/lfs/bad"
		require.Equal(t, []string{"a/one.bin", "two.bin"}, sandboxLFSFilesFromFsckOutput(output))
	})

	t.Run("preserves a file path that itself contains a parenthesis", func(t *testing.T) {
		output := "objects: openError: data (final).bin (" + oid + ") could not be checked: no such file or directory"
		require.Equal(t, []string{"data (final).bin"}, sandboxLFSFilesFromFsckOutput(output))
	})

	t.Run("dedupes repeated files", func(t *testing.T) {
		output := "objects: openError: dup.bin (" + oid + ") could not be checked: x\n" +
			"objects: corruptObject: dup.bin (" + oid + ") is corrupt"
		require.Equal(t, []string{"dup.bin"}, sandboxLFSFilesFromFsckOutput(output))
	})

	t.Run("returns nothing for status-only or unparseable output", func(t *testing.T) {
		require.Empty(t, sandboxLFSFilesFromFsckOutput(""))
		require.Empty(t, sandboxLFSFilesFromFsckOutput("objects: repair: moving corrupt objects to /sandbox/.git/lfs/bad"))
		require.Empty(t, sandboxLFSFilesFromFsckOutput("some unrelated git output\nnot an objects line"))
	})
}

func TestParseNewFilePaths(t *testing.T) {
	t.Run("returns paths only for new-file additions", func(t *testing.T) {
		patch := []byte(`diff --git a/tracked.txt b/tracked.txt
index abc..def 100644
--- a/tracked.txt
+++ b/tracked.txt
@@ -1 +1 @@
-old
+new
diff --git a/added.txt b/added.txt
new file mode 100644
index 0000000..abc1234
--- /dev/null
+++ b/added.txt
@@ -0,0 +1 @@
+content
diff --git a/removed.txt b/removed.txt
deleted file mode 100644
index abc1234..0000000
--- a/removed.txt
+++ /dev/null
@@ -1 +0,0 @@
-content
`)
		require.Equal(t, []string{"added.txt"}, parseNewFilePaths(patch))
	})

	t.Run("handles multiple new files", func(t *testing.T) {
		patch := []byte(`diff --git a/one.txt b/one.txt
new file mode 100644
index 0000000..abc1234
--- /dev/null
+++ b/one.txt
@@ -0,0 +1 @@
+one
diff --git a/two.txt b/two.txt
new file mode 100644
index 0000000..def5678
--- /dev/null
+++ b/two.txt
@@ -0,0 +1 @@
+two
`)
		require.Equal(t, []string{"one.txt", "two.txt"}, parseNewFilePaths(patch))
	})

	t.Run("handles nested paths", func(t *testing.T) {
		patch := []byte(`diff --git a/dir/sub/file.txt b/dir/sub/file.txt
new file mode 100644
index 0000000..abc1234
--- /dev/null
+++ b/dir/sub/file.txt
@@ -0,0 +1 @@
+content
`)
		require.Equal(t, []string{"dir/sub/file.txt"}, parseNewFilePaths(patch))
	})

	t.Run("returns nil for empty patch", func(t *testing.T) {
		require.Nil(t, parseNewFilePaths(nil))
		require.Nil(t, parseNewFilePaths([]byte("")))
	})

	t.Run("returns nil when no new files in patch", func(t *testing.T) {
		patch := []byte(`diff --git a/tracked.txt b/tracked.txt
index abc..def 100644
--- a/tracked.txt
+++ b/tracked.txt
@@ -1 +1 @@
-old
+new
`)
		require.Nil(t, parseNewFilePaths(patch))
	})
}

func TestSandboxWorktreeRootCommand(t *testing.T) {
	t.Run("finds git on the PATH rather than at a fixed location", func(t *testing.T) {
		cmd := sandboxWorktreeRootCommand("git status")

		require.Contains(t, cmd, "$(git rev-parse --show-toplevel)")
		require.NotContains(t, cmd, "/usr/bin/git")
	})
}
