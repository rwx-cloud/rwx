package jj

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"

	"github.com/rwx-cloud/rwx/internal/vcs/vcstypes"
)

type Client struct {
	Binary    string
	GitBinary string
	Dir       string
	// Stderr receives warnings jj reports while still exiting successfully.
	// Nil discards them.
	Stderr io.Writer

	// jj repeats the refusal on every snapshot, so it is forwarded once.
	snapshotRefusalReported bool

	// Resolved once per invocation, failures included.
	rootResolved    bool
	root            string
	storeResolved   bool
	store           store
	storeErr        error
	remotesResolved bool
	remotes         map[string]string
}

const (
	workingCopy      = "@"
	commitIDTemplate = `commit_id ++ "\n"`
	// jj does not advance bookmarks, so @ usually sits above the bookmark it
	// belongs to.
	nearestBookmarks      = "heads(::@ & bookmarks())"
	bookmarkNamesTemplate = `local_bookmarks.map(|b| b.name()).join("\n") ++ "\n"`
	// One "<remote> <name>" line per remote bookmark; neither side contains a space.
	remoteBookmarksTemplate = `remote_bookmarks.map(|b| b.remote() ++ " " ++ b.name()).join("\n") ++ "\n"`
)

func (c *Client) exec(globals, args []string) (string, string, error) {
	full := append([]string{"--no-pager", "--color=never", "--quiet"}, globals...)
	cmd := exec.Command(c.Binary, append(full, args...)...)
	cmd.Dir = c.Dir

	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()

	trimmedStderr := strings.TrimSpace(stderr.String())
	c.reportSnapshotRefusals(trimmedStderr)

	return strings.TrimSpace(stdout.String()), trimmedStderr, err
}

// jj skips files over snapshot.max-new-file-size and still exits 0, so unless
// this is forwarded the file silently vanishes from every patch.
const snapshotRefusalPrefix = "Refused to snapshot some files"

func (c *Client) reportSnapshotRefusals(stderr string) {
	if c.Stderr == nil || c.snapshotRefusalReported || !strings.Contains(stderr, snapshotRefusalPrefix) {
		return
	}
	c.snapshotRefusalReported = true

	for _, line := range strings.Split(stderr, "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "Hint:") {
			break
		}
		fmt.Fprintln(c.Stderr, line)
	}
	fmt.Fprintln(c.Stderr, "These files are excluded from RWX patches and sandbox syncs. Raise jj's snapshot.max-new-file-size or add them to .gitignore.")
}

func (c *Client) run(args ...string) (string, string, error) {
	return c.exec(nil, args)
}

func (c *Client) runStale(args ...string) (string, string, error) {
	return c.exec([]string{"--ignore-working-copy"}, args)
}

func (c *Client) resolve(revset, template string) (string, string, error) {
	return c.run("log", "-r", revset, "--no-graph", "-T", template)
}

func (c *Client) resolveStale(revset, template string) (string, string, error) {
	return c.runStale("log", "-r", revset, "--no-graph", "-T", template)
}

func firstLine(s string) string {
	for _, line := range strings.Split(s, "\n") {
		if trimmed := strings.TrimSpace(line); trimmed != "" {
			return trimmed
		}
	}
	return ""
}

func nonEmptyLines(s string) []string {
	var lines []string
	for _, line := range strings.Split(s, "\n") {
		if trimmed := strings.TrimSpace(line); trimmed != "" {
			lines = append(lines, trimmed)
		}
	}
	return lines
}

func toRevset(ref string) string {
	if ref == "HEAD" {
		return workingCopy
	}
	return ref
}

func quoteRevsetString(s string) string {
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(s) + `"`
}

const missingJJHint = "This jj workspace has no .git, so rwx needs jj to read your local changes. Install jj, or with jj 0.46+ recreate the workspace with `jj workspace add --colocate`."

// The jj backend reaches the object store through git, so both are required.
func (c *Client) MissingDependency() *vcstypes.MissingDependencyError {
	if _, err := exec.LookPath(c.Binary); err != nil {
		// vcs.New only selects jj without jj on PATH when the workspace has no
		// .git for the git backend to use, so the user is in a repository whose
		// local changes would otherwise be silently left out.
		return &vcstypes.MissingDependencyError{Name: "jj", Hint: missingJJHint}
	}
	if _, err := exec.LookPath(c.GitBinary); err != nil {
		return &vcstypes.MissingDependencyError{Name: "git"}
	}
	return nil
}

func (c *Client) IsInsideWorkTree() bool {
	return c.GetTopLevel() != ""
}

func (c *Client) GetTopLevel() string {
	if !c.rootResolved {
		c.rootResolved = true
		if out, _, err := c.runStale("root"); err == nil {
			c.root = firstLine(out)
		}
	}
	return c.root
}

func (c *Client) applyDir() string {
	if root := c.GetTopLevel(); root != "" {
		return root
	}
	return c.Dir
}

// GetBranch reports the nearest bookmark at or below @, since `jj commit` leaves
// the bookmark behind as @ moves above it. When @ merges several bookmarked
// lines, one that exists on the configured remote wins, then the first by name.
func (c *Client) GetBranch() string {
	out, _, err := c.resolveStale(nearestBookmarks, bookmarkNamesTemplate)
	if err != nil {
		return ""
	}

	names := nonEmptyLines(out)
	if len(names) <= 1 {
		return firstLine(out)
	}

	sort.Strings(names)
	onRemote := c.remoteBookmarkNames(vcstypes.ConfiguredRemote())
	for _, name := range names {
		if onRemote[name] {
			return name
		}
	}
	return names[0]
}

func (c *Client) remoteBookmarkNames(remote string) map[string]bool {
	revset := fmt.Sprintf("remote_bookmarks(remote=exact:%s)", quoteRevsetString(remote))
	out, _, err := c.resolveStale(revset, remoteBookmarksTemplate)
	if err != nil {
		return nil
	}

	names := map[string]bool{}
	for _, line := range nonEmptyLines(out) {
		// A commit may carry the same bookmark from several remotes.
		if lineRemote, name, ok := strings.Cut(line, " "); ok && lineRemote == remote {
			names[name] = true
		}
	}
	return names
}

func (c *Client) GetHeadCommit() (string, error) {
	out, stderr, err := c.resolve(workingCopy, commitIDTemplate)
	if err != nil {
		msg := stderr
		if msg == "" {
			msg = err.Error()
		}
		return "", fmt.Errorf("unable to resolve HEAD: %s", msg)
	}

	head := firstLine(out)
	if head == "" {
		return "", fmt.Errorf("unable to resolve HEAD")
	}

	return head, nil
}

// GetShortHead reports a change id, not a commit id. It keys sandbox sessions,
// and jj rewrites @ on every snapshot, so a commit id would strand the sandbox
// on every edit. Change ids survive the rewrite and still resolve as revsets,
// though only under jj: a git-backed invocation on the same colocated checkout
// will not find the session.
func (c *Client) GetShortHead() string {
	out, _, err := c.resolve(workingCopy, `change_id.short(7) ++ "\n"`)
	if err != nil {
		return ""
	}
	return firstLine(out)
}

// GetLastCommit skips an empty @: a clean working copy is an empty commit above
// the last described change, and no run was made for it. This snapshots, since
// whether @ is empty depends on the working copy.
func (c *Client) GetLastCommit() (string, error) {
	out, stderr, err := c.resolve("latest(::@ ~ empty())", commitIDTemplate)
	if err != nil {
		msg := stderr
		if msg == "" {
			msg = err.Error()
		}
		return "", fmt.Errorf("unable to resolve the last commit: %s", msg)
	}

	last := firstLine(out)
	if last == "" {
		return "", fmt.Errorf("unable to resolve the last commit")
	}

	return last, nil
}

// GetCommit reads stale: snapshotting rewrites @ but not its ancestors, so the
// base resolves without mutating the repository. Only the fallbacks that answer
// with @ itself snapshot.
func (c *Client) GetCommit() (string, error) {
	if out, _, err := c.resolveStale(workingCopy, commitIDTemplate); err != nil || firstLine(out) == "" {
		return "", nil
	}

	remote := vcstypes.ConfiguredRemote()
	if c.GetRemoteUrl(remote) == "" {
		// No bookmark is jj's detached HEAD: answer with @, as the git backend does.
		if c.GetBranch() == "" {
			return c.GetHeadCommit()
		}
		return "", vcstypes.MissingRemoteError(remote)
	}

	// root() is an ancestor of everything, so without excluding it unrelated
	// histories would resolve to the virtual root instead of failing.
	revset := fmt.Sprintf("heads((::@ & ::remote_bookmarks(remote=exact:%s)) ~ root())", quoteRevsetString(remote))
	out, stderr, err := c.resolveStale(revset, commitIDTemplate)
	if err != nil {
		msg := stderr
		if msg == "" {
			msg = err.Error()
		}
		return "", fmt.Errorf("jj log failed: %s", msg)
	}

	base := firstLine(out)
	if base == "" {
		branch := c.GetBranch()
		if branch == "" {
			return c.GetHeadCommit()
		}
		return "", vcstypes.NoCommonAncestorError(fmt.Sprintf("bookmark '%s'", branch), remote)
	}

	return base, nil
}

func (c *Client) GetOriginUrl() string {
	return c.GetRemoteUrl(vcstypes.ConfiguredRemote())
}

func (c *Client) GetRemoteUrl(remote string) string {
	return c.remoteUrls()[remote]
}

func (c *Client) remoteUrls() map[string]string {
	if c.remotesResolved {
		return c.remotes
	}
	c.remotesResolved = true

	out, _, err := c.runStale("git", "remote", "list")
	if err != nil {
		return nil
	}

	remotes := map[string]string{}
	for _, line := range strings.Split(out, "\n") {
		name, url, ok := strings.Cut(strings.TrimSpace(line), " ")
		if ok {
			remotes[name] = strings.TrimSpace(url)
		}
	}

	c.remotes = remotes
	return remotes
}

// store is the git repository backing a jj repo and the work tree to run git in.
type store struct {
	gitDir   string
	workTree string
}

func (c *Client) resolveStore() (store, error) {
	if !c.storeResolved {
		c.storeResolved = true
		c.store, c.storeErr = c.locateStore()
	}
	return c.store, c.storeErr
}

func (c *Client) locateStore() (store, error) {
	root := c.GetTopLevel()
	if root == "" {
		return store{}, fmt.Errorf("not inside a jj repository")
	}

	gitDir, err := gitDirForRoot(root)
	if err != nil {
		return store{}, err
	}

	return store{gitDir: gitDir, workTree: root}, nil
}

func gitDirForRoot(root string) (string, error) {
	repoDir := filepath.Join(root, ".jj", "repo")
	if info, err := os.Stat(repoDir); err == nil && !info.IsDir() {
		data, err := os.ReadFile(repoDir)
		if err != nil {
			return "", fmt.Errorf("unable to read %s: %w", repoDir, err)
		}
		target := strings.TrimSpace(string(data))
		if target == "" {
			return "", fmt.Errorf("%s is empty", repoDir)
		}
		if !filepath.IsAbs(target) {
			target = filepath.Join(root, ".jj", target)
		}
		repoDir = target
	}

	storeDir := filepath.Join(repoDir, "store")
	data, err := os.ReadFile(filepath.Join(storeDir, "git_target"))
	if err != nil {
		return "", fmt.Errorf("unable to locate the git store for this jj repository: %w", err)
	}

	target := strings.TrimSpace(string(data))
	if target == "" {
		return "", fmt.Errorf("unable to locate the git store for this jj repository")
	}
	if !filepath.IsAbs(target) {
		target = filepath.Join(storeDir, target)
	}

	return filepath.Clean(target), nil
}

func (c *Client) storeCmdIn(st store, args ...string) *exec.Cmd {
	cmd := exec.Command(c.GitBinary, append([]string{"--git-dir", st.gitDir}, args...)...)
	cmd.Dir = st.workTree
	return cmd
}

// pushSource returns the source side of a refspec, or "" for a delete refspec.
func pushSource(refspec string) string {
	src, _, _ := strings.Cut(refspec, ":")
	return strings.TrimPrefix(src, "+")
}

func withPathspec(args []string, pathspec []string) []string {
	if len(pathspec) == 0 {
		return args
	}
	args = append(args, "--")
	return append(args, pathspec...)
}

func (c *Client) diffNames(st store, base, head string, pathspec []string, extra ...string) ([]string, *vcstypes.PatchError) {
	args := append(vcstypes.PatchDiffArgs("-z", "--name-only"), extra...)
	args = append(args, base, head)

	out, err := c.storeCmdIn(st, withPathspec(args, pathspec)...).Output()
	if err != nil {
		return nil, vcstypes.NewPatchError("diff_name_only", "git diff --name-only", err, "")
	}

	return vcstypes.SplitNULPaths(out), nil
}

func (c *Client) lfsFilesForPaths(st store, files []string) (vcstypes.LFSChangedFilesMetadata, *vcstypes.PatchError) {
	return vcstypes.LFSFilesForPaths(files, func(args ...string) (*exec.Cmd, error) {
		// A non-colocated store is bare, so check-attr needs a work tree to find
		// .gitattributes.
		return c.storeCmdIn(st, append([]string{"--work-tree", st.workTree}, args...)...), nil
	})
}

func (c *Client) PatchSource(base string, pathspec []string) vcstypes.PatchSource {
	// @ holds the working copy; its parent is the last committed tree. Don't
	// attribute a merge's combined changes to an arbitrary first parent.
	out, _, err := c.resolve(workingCopy, `commit_id ++ " " ++ parents.map(|p| p.commit_id()).join(" ")`)
	ids := strings.Fields(out)
	if err != nil || len(ids) != 2 {
		return vcstypes.LocalChanges
	}
	st, err := c.resolveStore()
	if err != nil {
		return vcstypes.LocalChanges
	}
	diff := func(from, to string) *exec.Cmd {
		return c.storeCmdIn(st, withPathspec(vcstypes.PatchDiffArgs("--name-only", from, to), pathspec)...)
	}
	head, parent := ids[0], ids[1]
	return vcstypes.ClassifyPatch(diff(base, parent), diff(parent, head))
}

func (c *Client) generatePatchData(pathspec []string) (vcstypes.PatchResult, *vcstypes.PatchError) {
	base, err := c.GetCommit()
	if base == "" || err != nil {
		return vcstypes.PatchResult{}, nil
	}

	head, err := c.GetHeadCommit()
	if err != nil || head == "" {
		return vcstypes.PatchResult{}, nil
	}

	// See conflictMessage: diffing would add the .jjconflict-* trees.
	if c.hasConflict(head) {
		return vcstypes.PatchResult{}, &vcstypes.PatchError{
			Command:  "jj_conflict",
			Display:  "jj working copy",
			Stderr:   conflictMessage,
			ExitCode: -1,
		}
	}

	st, err := c.resolveStore()
	if err != nil {
		return vcstypes.PatchResult{}, vcstypes.NewPatchError("diff_name_only", "git diff --name-only", err, "")
	}

	files, patchErr := c.diffNames(st, base, head, pathspec)
	if patchErr != nil {
		return vcstypes.PatchResult{}, patchErr
	}

	lfsChanged, patchErr := c.lfsFilesForPaths(st, files)
	if patchErr != nil {
		return vcstypes.PatchResult{}, patchErr
	}

	if lfsChanged.Count > 0 {
		return vcstypes.PatchResult{SHA: base, LFS: lfsChanged, OK: true}, nil
	}

	patchArgs := vcstypes.PatchDiffArgs(base, head, "-p", "--binary")
	patch, err := c.storeCmdIn(st, withPathspec(patchArgs, pathspec)...).Output()
	if err != nil {
		return vcstypes.PatchResult{}, vcstypes.NewPatchError("diff_patch", "git diff -p --binary", err, "")
	}

	return vcstypes.PatchResult{Patch: patch, SHA: base, OK: true}, nil
}

func (c *Client) GeneratePatchFile(destDir string, pathspec []string) (vcstypes.PatchFile, error) {
	data, patchErr := c.generatePatchData(pathspec)
	if patchErr != nil {
		return vcstypes.PatchFile{}, patchErr
	}

	return data.WriteFile(destDir)
}

func (c *Client) GeneratePatch(pathspec []string) ([]byte, *vcstypes.LFSChangedFilesMetadata, error) {
	data, patchErr := c.generatePatchData(pathspec)
	if patchErr != nil {
		return nil, nil, nil
	}

	patch, lfs := data.Bytes()
	return patch, lfs, nil
}

// GenerateDirtyPatches has nothing to report: every edit is snapshotted into @,
// so uncommitted work travels in the pushed commit. Snapshotting here would only
// rewrite @ past the commit just pushed.
func (c *Client) GenerateDirtyPatches() (vcstypes.DirtyPatches, error) {
	return vcstypes.DirtyPatches{}, nil
}

func (c *Client) HasCommit(sha string) bool {
	if sha == "" {
		return false
	}

	st, err := c.resolveStore()
	if err != nil {
		return false
	}

	return c.storeCmdIn(st, "cat-file", "-e", sha+"^{commit}").Run() == nil
}

// IsAncestor takes revsets, so a GetShortHead change id still matches after @
// has been rewritten.
func (c *Client) IsAncestor(candidateSHA, headRef string) bool {
	if candidateSHA == "" || headRef == "" {
		return false
	}

	revset := fmt.Sprintf("(%s) & ::(%s)", toRevset(candidateSHA), toRevset(headRef))
	out, _, err := c.resolveStale(revset, commitIDTemplate)
	if err != nil {
		return false
	}

	return firstLine(out) != ""
}

// jj writes a conflicted commit to the git store as .jjconflict-* trees plus a
// JJ-CONFLICT-README, not as the user's files, so it must not leave the machine.
const conflictMessage = "the jj working copy has unresolved conflicts, which git cannot represent; run `jj resolve` first"

func (c *Client) hasConflict(rev string) bool {
	out, _, err := c.resolveStale(toRevset(rev), `conflict ++ "\n"`)
	if err != nil {
		return false
	}
	return firstLine(out) == "true"
}

func (c *Client) PushRef(opts vcstypes.PushRefOptions) error {
	if err := opts.Validate(); err != nil {
		return err
	}

	st, err := c.resolveStore()
	if err != nil {
		return err
	}

	if src := pushSource(opts.Refspec); src != "" {
		if c.hasConflict(src) {
			return fmt.Errorf("cannot push %s: %s", src, conflictMessage)
		}

		if !c.HasCommit(src) {
			return fmt.Errorf("cannot push %s: the commit is not in the git store backing this jj repository", src)
		}
	}

	return vcstypes.RunPush(c.storeCmdIn(st, "push", opts.Remote, opts.Refspec), opts.Env)
}

func (c *Client) ApplyPatch(patch []byte) *exec.Cmd {
	return c.applyPatchCmd(patch, "apply", "--allow-empty", "-")
}

func (c *Client) ApplyPatchReject(patch []byte) *exec.Cmd {
	return c.applyPatchCmd(patch, "apply", "--reject", "--allow-empty", "-")
}

// A non-colocated workspace has no .git of its own, and without one git apply
// ignores .gitattributes, so git is pointed at the backing store.
func (c *Client) applyPatchCmd(patch []byte, args ...string) *exec.Cmd {
	var cmd *exec.Cmd
	if st, err := c.resolveStore(); err == nil {
		cmd = exec.Command(c.GitBinary, append([]string{"--git-dir", st.gitDir, "--work-tree", st.workTree}, args...)...)
		cmd.Dir = st.workTree
	} else {
		cmd = exec.Command(c.GitBinary, args...)
		cmd.Dir = c.applyDir()
	}

	cmd.Stdin = bytes.NewReader(patch)
	return cmd
}
