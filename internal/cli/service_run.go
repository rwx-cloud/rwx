package cli

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/rwx-cloud/rwx/internal/api"
	"github.com/rwx-cloud/rwx/internal/errors"
	"github.com/rwx-cloud/rwx/internal/vcs"
	"github.com/rwx-cloud/rwx/internal/vcs/vcstypes"
)

// runDefinitionOutsideRwxDir reports whether the resolved run definition file
// lives outside the resolved rwx directory. If rwxDirectoryPath is empty (no
// .rwx directory configured or discovered) the file is considered outside.
func runDefinitionOutsideRwxDir(runDefinitionPath, rwxDirectoryPath string) (bool, error) {
	if rwxDirectoryPath == "" {
		return true, nil
	}

	absRunDef, err := filepath.Abs(runDefinitionPath)
	if err != nil {
		return false, err
	}
	absRwxDir, err := filepath.Abs(rwxDirectoryPath)
	if err != nil {
		return false, err
	}

	rel, err := filepath.Rel(absRwxDir, absRunDef)
	if err != nil {
		return true, nil
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return true, nil
	}
	return false, nil
}

// appendWorkflowUploadEntry adds a synthetic .workflow directory entry and a
// .workflow/<basename> file entry (sourced from runDef) to entries so the run
// definition is included in the uploaded rwx directory when it lives outside
// the resolved rwx directory. If .workflow/<basename> already exists in
// entries, the file is placed at .workflow/<contentHash>/<basename> instead,
// where contentHash is a short sha256 of the file contents (deterministic so
// repeated runs of the same file land at the same path).
func appendWorkflowUploadEntry(entries []RwxDirectoryEntry, runDef RwxDirectoryEntry) []RwxDirectoryEntry {
	hasWorkflowDir := false
	existingPaths := make(map[string]bool, len(entries))
	for _, e := range entries {
		existingPaths[e.Path] = true
		if e.Path == ".workflow" && e.IsDir() {
			hasWorkflowDir = true
		}
	}

	if !hasWorkflowDir {
		entries = append(entries, RwxDirectoryEntry{
			Type:        "dir",
			Path:        ".workflow",
			Permissions: 0o755,
		})
	}

	basename := filepath.Base(runDef.OriginalPath)
	filePath := ".workflow/" + basename

	if existingPaths[filePath] {
		sum := sha256.Sum256([]byte(runDef.FileContents))
		nestedDir := ".workflow/" + hex.EncodeToString(sum[:8])
		entries = append(entries, RwxDirectoryEntry{
			Type:        "dir",
			Path:        nestedDir,
			Permissions: 0o755,
		})
		filePath = nestedDir + "/" + basename
	}

	entries = append(entries, RwxDirectoryEntry{
		Type:         "file",
		Path:         filePath,
		Permissions:  runDef.Permissions,
		FileContents: runDef.FileContents,
	})

	return entries
}

func runPatchPathspec(gitRoot, runDefinitionPath, fallbackRunDefinitionPath string) []string {
	pathspec := []string{":/"}
	if runDefinitionPathspec := runDefinitionGitPath(gitRoot, runDefinitionPath, fallbackRunDefinitionPath); runDefinitionPathspec != "" {
		pathspec = append(pathspec, ":(top,exclude)"+runDefinitionPathspec)
	}
	return pathspec
}

func runDefinitionGitPath(gitRoot, runDefinitionPath, fallbackRunDefinitionPath string) string {
	if gitRoot != "" {
		if absGitRoot, err := filepath.Abs(gitRoot); err == nil {
			if absRunDefinitionPath, err := filepath.Abs(runDefinitionPath); err == nil {
				if rel, err := filepath.Rel(absGitRoot, absRunDefinitionPath); err == nil && isRepoRelativePath(rel) {
					return filepath.ToSlash(rel)
				}
			}
		}
	}

	if isRepoRelativePath(fallbackRunDefinitionPath) {
		return filepath.ToSlash(fallbackRunDefinitionPath)
	}
	return ""
}

func isRepoRelativePath(path string) bool {
	if path == "" || path == "." || path == ".." || filepath.IsAbs(path) {
		return false
	}
	return !strings.HasPrefix(path, ".."+string(filepath.Separator))
}

type InitiateRunConfig struct {
	InitParameters map[string]string
	Json           bool
	RwxDirectory   string
	MintFilePath   string
	NoCache        bool
	TargetedTasks  []string
	Title          string
	GitBranch      string
	GitSha         string
	Patchable      bool
	CliState       string
}

func (c InitiateRunConfig) Validate() error {
	if c.MintFilePath == "" {
		return errors.New("the path to a run definition must be provided using the --file flag.")
	}

	return nil
}

// InitiateRun will connect to the Cloud API and start a new run in Mint.
func (s Service) InitiateRun(cfg InitiateRunConfig) (*api.InitiateRunResult, error) {
	err := cfg.Validate()
	if err != nil {
		return nil, errors.Wrap(err, "validation failed")
	}

	var rwxDirectory []RwxDirectoryEntry

	rwxDirectoryPath, err := findAndValidateRwxDirectoryPath(cfg.RwxDirectory)
	if err != nil {
		return nil, errors.Wrap(err, "unable to find .rwx directory")
	}

	runDefinitionPath, err := FindRunDefinitionFile(cfg.MintFilePath, rwxDirectoryPath)
	if err != nil {
		return nil, err
	}

	runDefinitionBytes, err := os.ReadFile(runDefinitionPath)
	if err != nil {
		return nil, errors.Wrapf(err, "unable to read run definition %q", runDefinitionPath)
	}
	if !utf8.Valid(runDefinitionBytes) {
		return nil, fmt.Errorf("run definition %q is not valid UTF-8", runDefinitionPath)
	}

	missingDependency := s.VCSClient.MissingDependency()
	vcsInstalled := missingDependency == nil
	insideRepository := s.VCSClient.IsInsideWorkTree()
	var errorMessage string
	var sha, branch, originUrl string

	// Track whether we can generate patches (requires a working VCS)
	vcsAvailable := vcsInstalled && insideRepository

	if vcsAvailable {
		var err error
		sha, err = s.VCSClient.GetCommit()
		if err != nil {
			errorMessage = err.Error()
			vcsAvailable = false
		} else {
			branch = s.VCSClient.GetBranch()
			originUrl = s.VCSClient.GetOriginUrl()
		}
	} else if !vcsInstalled {
		// Name the executable that's actually missing: the jj backend shells out
		// to git for the object store, so either one can be the culprit.
		errorMessage = missingDependency.Error()
		if missingDependency.Hint != "" {
			fmt.Fprintf(s.Stderr, "Warning: %s, so the run will not include your local changes and will use the remote default branch.\n%s\n\n", missingDependency.Error(), missingDependency.Hint)
		}
	} else if !insideRepository {
		errorMessage = "You are not in a source code repository"
	}

	patchFile := vcs.PatchFile{}

	// When there's no .rwx directory, create a temporary one for patches and to set run.dir
	var tempRwxDir string
	if rwxDirectoryPath == "" {
		tempRwxDir, err = os.MkdirTemp("", ".rwx-*")
		if err != nil {
			return nil, errors.Wrap(err, "unable to create temporary .rwx directory")
		}
		defer os.RemoveAll(tempRwxDir)
		rwxDirectoryPath = tempRwxDir
	}

	patchDir := filepath.Join(rwxDirectoryPath, ".patches")
	defer os.RemoveAll(patchDir)

	// Go's default SIGINT/SIGTERM handling terminates the process without
	// unwinding deferred functions, so the os.RemoveAll cleanup above never runs
	// on Ctrl+C. The deferred-run poll (awaitDeferredRun, reached from this
	// function) is explicitly designed for the user to Ctrl+C mid-wait, which
	// would otherwise strand the patch file written into patchDir. Mirror the
	// deferred cleanup on signal so the patch (and any temp .rwx dir) is removed
	// before the process exits.
	stopSignalCleanup := removePathsOnSignal(tempRwxDir, patchDir)
	defer stopSignalCleanup()

	// Generate patches if enabled and a VCS is available
	patchable := cfg.Patchable && vcsAvailable
	if os.Getenv("RWX_DISABLE_GIT_PATCH") != "" {
		patchable = false
	}

	// Convert to relative path for display purposes (e.g., run title)
	relativeRunDefinitionPath := relativePathFromWd(runDefinitionPath)

	resolveResult, err := ResolveCliParamsForFile(relativeRunDefinitionPath, originUrl)
	if err != nil {
		return nil, errors.Wrap(err, "unable to resolve CLI init params")
	}

	if resolveResult.Rewritten {
		fmt.Fprintf(s.Stderr, "Configured CLI trigger with git init params in %q\n\n", relativeRunDefinitionPath)
	}

	var pathspec []string
	patchSource := vcstypes.LocalChanges
	if patchable {
		pathspec = runPatchPathspec(s.VCSClient.GetTopLevel(), runDefinitionPath, relativeRunDefinitionPath)
		// Inspect before writing .patches so the patch itself isn't a local edit.
		patchSource = s.VCSClient.PatchSource(sha, pathspec)
	}
	for _, gitParam := range resolveResult.GitParams {
		if _, exists := cfg.InitParameters[gitParam]; exists {
			if patchable {
				patch, _, patchErr := s.VCSClient.GeneratePatch(pathspec)
				if patchErr == nil && len(patch) > 0 {
					fmt.Fprintf(s.Stderr, "Skipping the git patch for %s because %q was explicitly specified\n\n", patchSource, gitParam)
				}
			}
			patchable = false
			break
		}
	}

	if patchable {
		var patchErr error
		patchFile, patchErr = s.VCSClient.GeneratePatchFile(patchDir, pathspec)
		if patchErr != nil {
			errorMessage = patchErr.Error()
			fmt.Fprintf(s.Stderr, "Warning: %s\n\n", errorMessage)

			// Telemetry gets a stable, PII-free classification — never raw git
			// stderr, which embeds customer file paths, branch names, and layout.
			telemetryProps := map[string]any{
				"failed_command": "unknown",
				"exit_code":      -1,
				"reason":         "unknown",
			}
			var pe *vcs.PatchError
			if errors.As(patchErr, &pe) {
				telemetryProps["failed_command"] = pe.Command
				telemetryProps["exit_code"] = pe.ExitCode
				telemetryProps["reason"] = pe.Reason()
			}
			s.recordTelemetry("run.patch_error", telemetryProps)
		}
		if patchFile.LFSChangedFiles.Count > 0 {
			return nil, runPatchLFSChangesError(patchFile.LFSChangedFiles, patchSource)
		}
	}

	// Filter before size accounting, and warn only once if files are reloaded.
	warnedPaths := make(map[string]bool)
	includeUploadEntry := func(entry RwxDirectoryEntry) bool {
		if utf8.ValidString(entry.FileContents) {
			return true
		}
		if !warnedPaths[entry.Path] {
			fmt.Fprintf(s.Stderr, "Warning: skipping %q because it is not valid UTF-8\n\n", filepath.Join(rwxDirectoryPath, entry.Path))
			warnedPaths[entry.Path] = true
		}
		return false
	}
	entries, err := readRwxDirectoryEntriesMatching([]string{rwxDirectoryPath}, rwxDirectoryPath, includeUploadEntry, patchSource)
	if err != nil {
		if errors.Is(err, errors.ErrFileNotExists) && tempRwxDir == "" {
			// User explicitly specified a directory that doesn't exist
			return nil, fmt.Errorf("You specified --dir %q, but %q could not be found", cfg.RwxDirectory, cfg.RwxDirectory)
		}

		return nil, errors.Wrapf(err, "unable to load directory %q", rwxDirectoryPath)
	}

	rwxDirectory = entries

	runDefinition, err := rwxDirectoryEntriesFromPaths([]string{relativeRunDefinitionPath})
	if err != nil {
		return nil, errors.Wrap(err, "unable to read provided files")
	}
	runDefinition = filterFiles(runDefinition)
	if len(runDefinition) != 1 {
		return nil, fmt.Errorf("expected exactly 1 run definition, got %d", len(runDefinition))
	}

	// reloadRunDefinitions reloads run definitions after modifying the file.
	reloadRunDefinitions := func() error {
		runDefinition, err = rwxDirectoryEntriesFromPaths([]string{relativeRunDefinitionPath})
		if err != nil {
			return errors.Wrapf(err, "unable to reload %q", relativeRunDefinitionPath)
		}
		rwxDirectoryEntries, err := readRwxDirectoryEntriesMatching([]string{rwxDirectoryPath}, rwxDirectoryPath, includeUploadEntry, patchSource)
		if err != nil && !errors.Is(err, errors.ErrFileNotExists) {
			return errors.Wrapf(err, "unable to reload rwx directory %q", rwxDirectoryPath)
		}

		rwxDirectory = rwxDirectoryEntries
		return nil
	}

	if patchFile.Written {
		fmt.Fprintf(s.Stderr, "Included a git patch for %s\n\n", patchSource)
	}

	addBaseIfNeeded, err := s.insertDefaultBaseIfMissing(runDefinition)
	if err != nil {
		return nil, errors.Wrap(err, "unable to resolve base")
	}

	if len(addBaseIfNeeded.UpdatedRunFiles) > 0 {
		update := addBaseIfNeeded.UpdatedRunFiles[0]
		fmt.Fprintf(s.Stderr, "Configured %q to run on %s\n\n", update.OriginalPath, update.ResolvedBase.Image)

		if err = reloadRunDefinitions(); err != nil {
			return nil, err
		}
	}

	if len(addBaseIfNeeded.ErroredRunFiles) > 0 {
		for _, erroredFile := range addBaseIfNeeded.ErroredRunFiles {
			fmt.Fprintf(s.Stderr, "Failed to configure base for %q: %v\n", erroredFile.OriginalPath, erroredFile.Error)
		}
	}

	mintFiles := filterYAMLFilesForModification(runDefinition, func(doc *YAMLDoc) bool {
		return true
	})
	resolvedPackages, err := s.resolveOrUpdatePackagesForFiles(mintFiles, false, PickLatestMajorVersion)
	if err != nil {
		return nil, err
	}
	if len(resolvedPackages) > 0 {
		for rwxPackage, version := range resolvedPackages {
			fmt.Fprintf(s.Stderr, "Configured package %s to use version %s\n", rwxPackage, version)
		}
		fmt.Fprintln(s.Stderr, "")

		if err = reloadRunDefinitions(); err != nil {
			return nil, err
		}
	}

	if outside, err := runDefinitionOutsideRwxDir(runDefinitionPath, rwxDirectoryPath); err == nil && outside {
		rwxDirectory = appendWorkflowUploadEntry(rwxDirectory, runDefinition[0])
	}

	i := 0
	initializationParameters := make([]api.InitializationParameter, len(cfg.InitParameters))
	for key, value := range cfg.InitParameters {
		initializationParameters[i] = api.InitializationParameter{
			Key:   key,
			Value: value,
		}
		i++
	}

	initiateStart := time.Now()
	runResult, err := s.APIClient.InitiateRun(api.InitiateRunConfig{
		InitializationParameters: initializationParameters,
		TaskDefinitions:          runDefinition,
		RwxDirectory:             rwxDirectory,
		TargetedTaskKeys:         cfg.TargetedTasks,
		Title:                    cfg.Title,
		UseCache:                 !cfg.NoCache,
		CliState:                 cfg.CliState,
		Git: api.GitMetadata{
			Branch:    branch,
			Sha:       sha,
			OriginUrl: originUrl,
		},
		Patch: api.PatchMetadata{
			Sent:           patchFile.Written,
			UntrackedFiles: []string{},
			UntrackedCount: 0,
			LFSFiles:       patchFile.LFSChangedFiles.Files,
			LFSCount:       patchFile.LFSChangedFiles.Count,
			ErrorMessage:   errorMessage,
			GitDirectory:   insideRepository,
			GitInstalled:   vcsInstalled,
		},
	})

	s.recordTelemetry("run.initiate", map[string]any{
		"has_targets":     len(cfg.TargetedTasks) > 0,
		"has_init_params": len(cfg.InitParameters) > 0,
		"duration_ms":     time.Since(initiateStart).Milliseconds(),
		"success":         err == nil,
	})

	if err != nil {
		return nil, errors.Wrap(err, "Failed to initiate run")
	}

	if runResult.Deferred {
		return s.awaitDeferredRun(runResult, cfg)
	}

	return runResult, nil
}

// removePathsOnSignal removes the given paths if the process receives SIGINT or
// SIGTERM, then restores default signal handling and re-raises the signal so the
// process still exits with its conventional status. It returns a stop function
// that must be called (deferred) to tear down the handler on the normal,
// non-signal return path.
func removePathsOnSignal(paths ...string) func() {
	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
	done := make(chan struct{})

	go func() {
		select {
		case sig := <-sigCh:
			for _, p := range paths {
				if p != "" {
					_ = os.RemoveAll(p)
				}
			}
			// Restore default handling and re-send the signal to self so the
			// process exits as it normally would (e.g. status 130 on SIGINT).
			signal.Stop(sigCh)
			if proc, err := os.FindProcess(os.Getpid()); err == nil {
				_ = proc.Signal(sig)
			}
		case <-done:
			signal.Stop(sigCh)
		}
	}()

	return func() { close(done) }
}
