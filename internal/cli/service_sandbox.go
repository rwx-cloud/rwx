package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"al.essio.dev/pkg/shellescape"
	"github.com/rwx-cloud/rwx/internal/api"
	"github.com/rwx-cloud/rwx/internal/errors"
	rwxssh "github.com/rwx-cloud/rwx/internal/ssh"
	"github.com/rwx-cloud/rwx/internal/vcs"
	"github.com/rwx-cloud/rwx/internal/vcs/vcstypes"
)

const (
	sandboxDirectiveLockRequested  = "__rwx_sandbox_lock_requested__"
	sandboxDirectiveLockReleased   = "__rwx_sandbox_lock_released__"
	sandboxDirectiveProcessStart   = "__rwx_sandbox_process_start__"
	sandboxDirectiveProcessRestart = "__rwx_sandbox_process_restart__"
	sandboxDirectiveProcessStop    = "__rwx_sandbox_process_stop__"
	sandboxDirectiveProcessStatus  = "__rwx_sandbox_process_status__"
	sandboxDirectiveProcessLogs    = "__rwx_sandbox_process_logs__"
	sandboxDirectivePortReady      = "__rwx_sandbox_port_ready__"
	sandboxBackgroundNameSizeLimit = 255
	// Reuse one fixed ref (force-pushed) rather than a unique ref per push so the
	// sandbox's ref namespace doesn't accumulate dangling refs.
	sandboxPushRef = "refs/rwx/sync-push"
)

// Config types

type StartSandboxConfig struct {
	ConfigFile     string
	RunID          string
	RwxDirectory   string
	Json           bool
	Wait           bool
	InitParameters map[string]string
	// storageLock is an already-held storage lock passed by the caller
	// (e.g. ExecSandbox) to keep the "check-then-create" atomic.
	// StartSandbox will release it after persisting the initial session.
	storageLock *SandboxStorageLock
	resolution  *sandboxResolutionMetrics
}

// StartSandboxConfigWithLock returns a copy of cfg with the storage lock set.
// This is exported for testing; production callers set storageLock directly.
func StartSandboxConfigWithLock(cfg StartSandboxConfig, lock *SandboxStorageLock) StartSandboxConfig {
	cfg.storageLock = lock
	return cfg
}

type ExecSandboxConfig struct {
	ConfigFile     string
	Command        []string
	RunID          string
	RwxDirectory   string
	Json           bool
	InitParameters map[string]string
	Reset          bool
}

type SyncSandboxConfig struct {
	ConfigFile string
	RunID      string
	Json       bool
}

type BackgroundSandboxConfig struct {
	ConfigFile string
	Command    []string
	Name       string
	TargetPort int
	LocalPort  int
	Scheme     string
	RunID      string
	Json       bool
}

type SandboxBackgroundConfig struct {
	ConfigFile string
	Name       string
	RunID      string
	Json       bool
}

type TunnelSandboxConfig struct {
	ConfigFile string
	Key        string
	TargetPort int
	LocalPort  int
	Scheme     string
	RunID      string
	Json       bool
}

type SandboxBackgroundLogsConfig struct {
	ConfigFile string
	Context    context.Context
	Name       string
	RunID      string
	Json       bool
	Follow     bool
}

type ListSandboxesConfig struct {
	Json bool
}

type StopSandboxConfig struct {
	RunID string
	All   bool
	Json  bool
}

type ResetSandboxConfig struct {
	ConfigFile     string
	RwxDirectory   string
	Json           bool
	Wait           bool
	InitParameters map[string]string
}

// Result types

type StartSandboxResult struct {
	RunID      string
	RunURL     string
	ConfigFile string
}

type ExecSandboxResult struct {
	RunID       string
	ExitCode    int
	RunURL      string
	PulledFiles []string
}

type SyncSandboxResult struct {
	RunID  string
	RunURL string
}

type SandboxBackgroundResult struct {
	RunID       string
	Name        string
	Status      string
	TargetPort  int
	LocalPort   int
	Scheme      string
	URL         string
	PID         int
	PGID        int
	StartedAt   string
	CompletedAt string
	ExitCode    *int
	Signal      string
	StdoutPath  string
	StderrPath  string
	LogPath     string `json:"logPath,omitempty"`
	LogsID      string `json:"-"`
}

type SandboxTunnelResult struct {
	RunID      string
	Key        string
	TargetPort int
	LocalPort  int
	Scheme     string
	URL        string
}

type sandboxOperationConfig struct {
	ConfigFile           string
	RunID                string
	RwxDirectory         string
	Json                 bool
	InitParameters       map[string]string
	Reset                bool
	RequireExisting      bool
	SkipSync             bool
	ShowReconnectionHint bool
	LockWaitMessage      string
}

type syncedSandbox struct {
	*sandboxConnection
	cwd                string
	branch             string
	runID              string
	configFile         string
	runURL             string
	syncPushMs         int64
	syncPushPatchBytes int
	release            func()
}

type sandboxResolutionMetrics struct {
	start                     time.Time
	selectionCompletedAt      time.Time
	durationMs                int64
	selectionDurationMs       int64
	resolutionToSSHMs         int64
	storageLockWaitMs         int64
	storageLoadMs             int64
	storageSaveCount          int
	storageSaveSkipped        bool
	connectionInfoDurationsMs []int64
}

func (m *sandboxResolutionMetrics) getConnectionInfo(client APIClient, runID, scopedToken string) (api.SandboxConnectionInfo, error) {
	start := time.Now()
	result, err := client.GetSandboxConnectionInfo(runID, scopedToken)
	m.connectionInfoDurationsMs = append(m.connectionInfoDurationsMs, time.Since(start).Milliseconds())
	return result, err
}

func (m *sandboxResolutionMetrics) connectionInfoDurationMs() int64 {
	var total int64
	for _, duration := range m.connectionInfoDurationsMs {
		total += duration
	}
	return total
}

func (sandbox *syncedSandbox) close() {
	if sandbox.release != nil {
		sandbox.release()
		sandbox.release = nil
	}
}

type ListSandboxesResult struct {
	Sandboxes []SandboxInfo
}

type SandboxInfo struct {
	RunID      string
	Status     string
	ConfigFile string
	Branch     string
}

type StopSandboxResult struct {
	Stopped []StoppedSandbox
}

type StoppedSandbox struct {
	RunID      string
	WasRunning bool
}

type ResetSandboxResult struct {
	OldRunID string
	NewRunID string
	RunURL   string
}

type GetSandboxInitTemplateConfig struct {
	Json bool
}

type GetSandboxInitTemplateResult struct {
	Template string
}

// Service methods

func (s Service) GetSandboxInitTemplate(cfg GetSandboxInitTemplateConfig) (*GetSandboxInitTemplateResult, error) {
	result, err := s.APIClient.GetSandboxInitTemplate()
	if err != nil {
		return nil, errors.Wrap(err, "unable to fetch sandbox init template")
	}

	return &GetSandboxInitTemplateResult{
		Template: result.Template,
	}, nil
}

type CheckExistingSandboxResult struct {
	Exists     bool
	Active     bool
	RunID      string
	RunURL     string
	ConfigFile string
}

func (s Service) CheckExistingSandbox(configFile string) (*CheckExistingSandboxResult, error) {
	branch := GetCurrentBranch(s.VCSClient)

	lockFile, lockErr := s.lockSandboxStorageWithInfo(false)
	if lockErr != nil {
		return nil, errors.Wrap(lockErr, "unable to lock sandbox storage")
	}

	storage, err := LoadSandboxStorage()
	if err != nil {
		UnlockSandboxStorage(lockFile)
		return &CheckExistingSandboxResult{Exists: false}, nil
	}

	session, found := storage.GetSession(branch, configFile)
	if !found && IsDetachedBranch(branch) {
		session, found = storage.GetSessionByAncestry(branch, configFile, s.VCSClient)
		if found {
			_ = storage.Save()
		}
	}
	UnlockSandboxStorage(lockFile)

	if !found {
		return &CheckExistingSandboxResult{Exists: false}, nil
	}

	// Check if the run is still active (use scoped token if available)
	connInfo, err := s.APIClient.GetSandboxConnectionInfo(session.RunID, session.ScopedToken)
	if err != nil {
		// Can't check status, treat as not active
		return &CheckExistingSandboxResult{
			Exists:     true,
			Active:     false,
			RunID:      session.RunID,
			ConfigFile: session.ConfigFile,
		}, nil
	}

	if connInfo.Polling.Completed && !connInfo.Sandboxable {
		// Run finished without becoming sandboxable — not active
		return &CheckExistingSandboxResult{
			Exists:     true,
			Active:     false,
			RunID:      session.RunID,
			ConfigFile: session.ConfigFile,
		}, nil
	}

	runURL := s.sandboxRunURL(session)
	return &CheckExistingSandboxResult{
		Exists:     true,
		Active:     true,
		RunID:      session.RunID,
		RunURL:     runURL,
		ConfigFile: session.ConfigFile,
	}, nil
}

func (s Service) StartSandbox(cfg StartSandboxConfig) (*StartSandboxResult, error) {
	cwd, err := os.Getwd()
	if err != nil {
		return nil, errors.Wrap(err, "unable to get current directory")
	}
	branch := GetCurrentBranch(s.VCSClient)

	// If --id is provided, check if run is still active and reattach
	if cfg.RunID != "" {
		// Release caller-provided lock since the --id path manages its own locking
		if cfg.storageLock != nil {
			UnlockSandboxStorage(cfg.storageLock)
		}
		// Check if we have an existing session with a scoped token
		var existingScopedToken string
		storage, err := LoadSandboxStorage()
		if err == nil {
			if existingSession, _, found := storage.FindByRunID(cfg.RunID); found {
				existingScopedToken = existingSession.ScopedToken
			}
		}

		connInfo, err := s.APIClient.GetSandboxConnectionInfo(cfg.RunID, existingScopedToken)
		if err != nil {
			return nil, errors.Wrapf(err, "unable to get sandbox info for %s", cfg.RunID)
		}

		if connInfo.Polling.Completed && !connInfo.Sandboxable {
			return nil, fmt.Errorf("Run '%s' is no longer active (timed out or cancelled).\nRun 'rwx sandbox start %s' to create a new sandbox.", cfg.RunID, cfg.ConfigFile)
		}

		// Only wait for sandbox to be ready if --wait flag is set
		if cfg.Wait && !connInfo.Sandboxable {
			if _, err := s.waitForSandboxReadyWithToken(cfg.RunID, existingScopedToken, cfg.Json, nil); err != nil {
				return nil, err
			}
		}

		// Store session if not already stored, creating a scoped token if needed
		if storage != nil {
			if _, _, found := storage.FindByRunID(cfg.RunID); !found {
				// Create a scoped token for this reattached session
				var scopedToken string
				tokenResult, err := s.APIClient.CreateSandboxToken(api.CreateSandboxTokenConfig{
					RunID: cfg.RunID,
				})
				if err != nil {
					fmt.Fprintf(s.Stderr, "Warning: Unable to create scoped token: %v\n", err)
				} else {
					scopedToken = tokenResult.Token
				}

				storageLockStart := time.Now()
				lockFile, lockErr := s.lockSandboxStorageWithInfo(cfg.Json)
				storageLockWaitMs := time.Since(storageLockStart).Milliseconds()
				if lockErr != nil {
					fmt.Fprintf(s.Stderr, "Warning: Unable to lock sandbox storage: %v\n", lockErr)
				} else {
					// Reload under lock to avoid overwriting concurrent writes
					storageLoadStart := time.Now()
					storage, err = LoadSandboxStorage()
					storageLoadMs := time.Since(storageLoadStart).Milliseconds()
					if err != nil {
						fmt.Fprintf(s.Stderr, "Warning: Unable to load sandbox sessions: %v\n", err)
					} else {
						storage.SetSession(branch, cfg.ConfigFile, SandboxSession{
							RunID:       cfg.RunID,
							ConfigFile:  cfg.ConfigFile,
							ScopedToken: scopedToken,
							ConfigHash:  HashConfigFile(cfg.ConfigFile),
						})
						if err := s.saveSandboxStorageWithTelemetry(storage, "reattach", storageLockWaitMs, storageLoadMs, nil, false); err != nil {
							fmt.Fprintf(s.Stderr, "Warning: Unable to save sandbox session: %v\n", err)
						}
					}
					UnlockSandboxStorage(lockFile)
				}
			}
		}

		runURL := s.sandboxRunURL(nil)
		if !cfg.Json {
			if runURL != "" {
				fmt.Fprintf(s.Stdout, "Attached to sandbox: %s\n%s\n", cfg.RunID, runURL)
			} else {
				fmt.Fprintf(s.Stdout, "Attached to sandbox: %s\n", cfg.RunID)
			}
		}

		s.recordTelemetry("sandbox.start", map[string]any{
			"reuse": true,
		})

		return &StartSandboxResult{
			RunID:      cfg.RunID,
			RunURL:     runURL,
			ConfigFile: cfg.ConfigFile,
		}, nil
	}

	// Start a new sandbox run
	var finishSpinner func(string)
	if !cfg.Json {
		finishSpinner = SpinUntilDone("Starting sandbox...", s.StdoutIsTTY, s.Stdout)
	}

	// Construct a descriptive title for the sandbox run
	title := SandboxTitle(cwd, branch, cfg.ConfigFile)

	runResult, err := s.InitiateRun(InitiateRunConfig{
		MintFilePath:   cfg.ConfigFile,
		RwxDirectory:   cfg.RwxDirectory,
		Json:           cfg.Json,
		Title:          title,
		InitParameters: cfg.InitParameters,
		Patchable:      true,
		CliState:       EncodeCliState(branch, cfg.ConfigFile),
	})

	if err != nil {
		if finishSpinner != nil {
			finishSpinner("Failed to start sandbox")
		}
		if cfg.storageLock != nil {
			UnlockSandboxStorage(cfg.storageLock)
		}
		return nil, err
	}

	if finishSpinner != nil {
		finishSpinner(fmt.Sprintf("Started sandbox: %s\n%s", runResult.RunID, runResult.RunURL))
	}

	// Persist session immediately so sandbox list can find this run even if the
	// process crashes before we finish setup (e.g. during scoped token creation).
	// Use the caller-provided lock if available to keep check-then-create atomic.
	lockFile := cfg.storageLock
	if lockFile == nil {
		var lockErr error
		lockFile, lockErr = s.lockSandboxStorageWithInfo(cfg.Json)
		if lockErr != nil {
			fmt.Fprintf(s.Stderr, "Warning: Unable to lock sandbox storage: %v\n", lockErr)
		}
	}

	now := time.Now().UTC()
	storageLoadStart := time.Now()
	storage, err := LoadSandboxStorage()
	storageLoadMs := time.Since(storageLoadStart).Milliseconds()
	if cfg.resolution != nil {
		cfg.resolution.storageLoadMs += storageLoadMs
	}
	if err != nil {
		fmt.Fprintf(s.Stderr, "Warning: Unable to load sandbox sessions: %v\n", err)
	} else {
		storage.SetSession(branch, cfg.ConfigFile, SandboxSession{
			RunID:      runResult.RunID,
			ConfigFile: cfg.ConfigFile,
			RunURL:     runResult.RunURL,
			ConfigHash: HashConfigFile(cfg.ConfigFile),
			CreatedAt:  &now,
		})
		lockWaitMs := int64(0)
		if cfg.resolution != nil {
			lockWaitMs = cfg.resolution.storageLockWaitMs
		}
		if err := s.saveSandboxStorageWithTelemetry(storage, "start_session", lockWaitMs, storageLoadMs, cfg.resolution, false); err != nil {
			fmt.Fprintf(s.Stderr, "Warning: Unable to save sandbox session: %v\n", err)
		}
	}

	UnlockSandboxStorage(lockFile)

	// Request a scoped token for this run
	var scopedToken string
	tokenResult, err := s.APIClient.CreateSandboxToken(api.CreateSandboxTokenConfig{
		RunID: runResult.RunID,
	})
	if err != nil {
		fmt.Fprintf(s.Stderr, "Warning: Unable to create scoped token: %v\n", err)
	} else {
		scopedToken = tokenResult.Token
	}

	// Update session with scoped token now that we have it
	if storage != nil {
		var lockErr error
		storageLockStart := time.Now()
		lockFile, lockErr = s.lockSandboxStorageWithInfo(cfg.Json)
		storageLockWaitMs := time.Since(storageLockStart).Milliseconds()
		if cfg.resolution != nil {
			cfg.resolution.storageLockWaitMs += storageLockWaitMs
		}
		if lockErr != nil {
			fmt.Fprintf(s.Stderr, "Warning: Unable to lock sandbox storage: %v\n", lockErr)
		}

		// Reload under lock to avoid overwriting concurrent writes
		storageLoadStart := time.Now()
		storage, err = LoadSandboxStorage()
		storageLoadMs := time.Since(storageLoadStart).Milliseconds()
		if cfg.resolution != nil {
			cfg.resolution.storageLoadMs += storageLoadMs
		}
		if err != nil {
			fmt.Fprintf(s.Stderr, "Warning: Unable to load sandbox sessions: %v\n", err)
		} else {
			storage.SetSession(branch, cfg.ConfigFile, SandboxSession{
				RunID:       runResult.RunID,
				ConfigFile:  cfg.ConfigFile,
				ScopedToken: scopedToken,
				RunURL:      runResult.RunURL,
				ConfigHash:  HashConfigFile(cfg.ConfigFile),
				CreatedAt:   &now,
			})
			if err := s.saveSandboxStorageWithTelemetry(storage, "scoped_token", storageLockWaitMs, storageLoadMs, cfg.resolution, false); err != nil {
				fmt.Fprintf(s.Stderr, "Warning: Unable to save sandbox session: %v\n", err)
			}
		}

		UnlockSandboxStorage(lockFile)
	}

	s.recordTelemetry("sandbox.start", map[string]any{
		"reuse": false,
	})

	// Build result now so we can return it even if waiting fails
	result := &StartSandboxResult{
		RunID:      runResult.RunID,
		RunURL:     runResult.RunURL,
		ConfigFile: cfg.ConfigFile,
	}

	// Only wait for sandbox to be ready if --wait flag is set
	if cfg.Wait {
		_, err = s.waitForSandboxReadyWithToken(runResult.RunID, scopedToken, cfg.Json, nil)
		if err != nil {
			// Return result WITH error so caller can still use the URL
			return result, err
		}
	}

	return result, nil
}

func (s Service) SyncSandbox(cfg SyncSandboxConfig) (*SyncSandboxResult, error) {
	sandbox, err := s.prepareSandboxOperation(sandboxOperationConfig{
		ConfigFile:      cfg.ConfigFile,
		RunID:           cfg.RunID,
		Json:            cfg.Json,
		RequireExisting: true,
		LockWaitMessage: "Waiting for another sandbox operation to complete...",
	})
	if err != nil {
		return nil, err
	}
	defer sandbox.close()

	if !cfg.Json {
		fmt.Fprintln(s.Stdout, "Pushed local changes to sandbox.")
	}

	return &SyncSandboxResult{RunID: sandbox.runID, RunURL: sandbox.runURL}, nil
}

func (s Service) BackgroundSandbox(cfg BackgroundSandboxConfig) (*SandboxBackgroundResult, error) {
	if err := validateSandboxBackgroundName(cfg.Name); err != nil {
		return nil, err
	}
	var err error
	cfg.Scheme, err = validateSandboxTunnelOptions(
		cfg.TargetPort, cfg.LocalPort, cfg.Scheme, "background process", "local background process", false,
	)
	if err != nil {
		return nil, err
	}
	if len(cfg.Command) == 0 {
		return nil, fmt.Errorf("background process command is required")
	}

	sandbox, err := s.prepareSandboxOperation(sandboxOperationConfig{
		ConfigFile:      cfg.ConfigFile,
		RunID:           cfg.RunID,
		Json:            cfg.Json,
		RequireExisting: true,
		LockWaitMessage: "Waiting for another sandbox operation to complete...",
	})
	if err != nil {
		return nil, err
	}
	defer sandbox.close()

	process, err := sandbox.executeSandboxProcessDirective(sandboxDirectiveProcessStart, struct {
		Key        string `json:"key"`
		Command    string `json:"command"`
		TargetPort int    `json:"targetPort,omitempty"`
	}{
		Key:        cfg.Name,
		Command:    shellescape.QuoteCommand(cfg.Command),
		TargetPort: cfg.TargetPort,
	}, "start")
	if err != nil {
		return nil, err
	}
	process.Key = cfg.Name
	process.TargetPort = cfg.TargetPort
	return s.finishSandboxBackground(sandbox, process, cfg.LocalPort, cfg.Scheme, cfg.Json, sandboxSelectionHint(cfg.ConfigFile, cfg.RunID), "Started")
}

func (s Service) TunnelSandbox(cfg TunnelSandboxConfig) (*SandboxTunnelResult, error) {
	if err := validateSandboxKey(cfg.Key, "tunnel key"); err != nil {
		return nil, err
	}
	var err error
	cfg.Scheme, err = validateSandboxTunnelOptions(
		cfg.TargetPort, cfg.LocalPort, cfg.Scheme, "sandbox", "local tunnel", true,
	)
	if err != nil {
		return nil, err
	}

	sandbox, err := s.prepareSandboxOperation(sandboxOperationConfig{
		ConfigFile:      cfg.ConfigFile,
		RunID:           cfg.RunID,
		Json:            cfg.Json,
		RequireExisting: true,
		SkipSync:        true,
		LockWaitMessage: "Waiting for another sandbox operation to complete...",
	})
	if err != nil {
		return nil, err
	}
	defer sandbox.close()

	selection := sandboxSelectionHint(cfg.ConfigFile, cfg.RunID)
	startCommand := fmt.Sprintf("rwx sandbox background%s --key %s -- <command>", selection, shellescape.Quote(cfg.Key))
	process, err := sandbox.executeSandboxProcessDirective(sandboxDirectiveProcessStatus, struct {
		Key string `json:"key"`
	}{Key: cfg.Key}, "get status for")
	if err != nil {
		return nil, fmt.Errorf("unable to use background process %q: %w\n\nStart it with:\n  %s", cfg.Key, err, startCommand)
	}
	if process.Status != "running" {
		logsCommand := fmt.Sprintf("rwx sandbox background logs%s --key %s", selection, shellescape.Quote(cfg.Key))
		return nil, fmt.Errorf(
			"background process %q is not running (status: %s)\n\nView logs with:\n  %s\n\nStart it with:\n  %s",
			cfg.Key, process.Status, logsCommand, startCommand,
		)
	}

	stateDirectory, err := sandboxTunnelStateDirectory()
	if err != nil {
		return nil, err
	}

	tunnel, err := s.SSHTunnelManager.Open(rwxssh.TunnelConfig{
		Key:            cfg.Key,
		RunID:          sandbox.runID,
		Address:        sandbox.connectionInfo.Address,
		Transport:      sandbox.transport,
		PrivateUserKey: sandbox.connectionInfo.PrivateUserKey,
		PublicHostKey:  sandbox.connectionInfo.PublicHostKey,
		LocalPort:      cfg.LocalPort,
		TargetPort:     cfg.TargetPort,
		Scheme:         cfg.Scheme,
		StateDirectory: stateDirectory,
	})
	if err != nil {
		return nil, err
	}
	result := &SandboxTunnelResult{
		RunID:      sandbox.runID,
		Key:        cfg.Key,
		TargetPort: cfg.TargetPort,
		LocalPort:  tunnel.LocalPort,
		Scheme:     tunnel.Scheme,
		URL:        fmt.Sprintf("%s://127.0.0.1:%d", tunnel.Scheme, tunnel.LocalPort),
	}

	deadline := time.Now().Add(30 * time.Second)
	portReadyDirectiveSupported := process.SupportsPortReadyCheck
	for {
		ready, directiveSupported, readyErr := s.sandboxPortReady(sandbox.sandboxConnection, cfg.TargetPort, tunnel.LocalPort, portReadyDirectiveSupported)
		if readyErr != nil {
			return nil, readyErr
		}
		portReadyDirectiveSupported = directiveSupported
		if ready {
			break
		}
		if time.Now().After(deadline) {
			return nil, fmt.Errorf("timed out waiting for sandbox port %d on %s; the tunnel is still running", cfg.TargetPort, result.URL)
		}
		time.Sleep(200 * time.Millisecond)
	}

	if !cfg.Json {
		fmt.Fprintf(s.Stdout, "Tunnel %q: %s\n", cfg.Key, result.URL)
	}
	return result, nil
}

func (s Service) RestartSandboxBackground(cfg SandboxBackgroundConfig) (*SandboxBackgroundResult, error) {
	if err := validateSandboxBackgroundName(cfg.Name); err != nil {
		return nil, err
	}
	sandbox, err := s.prepareSandboxOperation(sandboxOperationConfig{
		ConfigFile:      cfg.ConfigFile,
		RunID:           cfg.RunID,
		Json:            cfg.Json,
		RequireExisting: true,
		LockWaitMessage: "Waiting for another sandbox operation to complete...",
	})
	if err != nil {
		return nil, err
	}
	defer sandbox.close()

	process, err := sandbox.executeSandboxProcessDirective(sandboxDirectiveProcessRestart, struct {
		Key string `json:"key"`
	}{Key: cfg.Name}, "restart")
	if err != nil {
		return nil, err
	}
	process.Key = cfg.Name
	return s.finishSandboxBackground(sandbox, process, 0, "", cfg.Json, sandboxSelectionHint(cfg.ConfigFile, cfg.RunID), "Restarted")
}

func (s Service) StopSandboxBackground(cfg SandboxBackgroundConfig) (*SandboxBackgroundResult, error) {
	if err := validateSandboxBackgroundName(cfg.Name); err != nil {
		return nil, err
	}
	sandbox, err := s.prepareSandboxOperation(sandboxOperationConfig{
		ConfigFile:      cfg.ConfigFile,
		RunID:           cfg.RunID,
		Json:            cfg.Json,
		RequireExisting: true,
		SkipSync:        true,
		LockWaitMessage: "Waiting for another sandbox operation to complete...",
	})
	if err != nil {
		return nil, err
	}
	defer sandbox.close()

	stateDirectory, stateErr := sandboxTunnelStateDirectory()
	if stateErr == nil {
		stateErr = s.SSHTunnelManager.Close(rwxssh.TunnelCloseConfig{
			Key: cfg.Name, RunID: sandbox.runID, StateDirectory: stateDirectory,
		})
	}
	process, processErr := sandbox.executeSandboxProcessDirective(sandboxDirectiveProcessStop, struct {
		Key string `json:"key"`
	}{Key: cfg.Name}, "stop")
	if processErr != nil && stateErr != nil {
		return nil, fmt.Errorf("%v; also failed to close local tunnel: %v", processErr, stateErr)
	}
	if processErr != nil {
		return nil, processErr
	}
	if stateErr != nil {
		return nil, errors.Wrap(stateErr, "failed to close local tunnel")
	}

	result := sandboxBackgroundResult(sandbox.runID, process)
	if !cfg.Json {
		fmt.Fprintf(s.Stdout, "Stopped background process %q.\n", cfg.Name)
	}
	return result, nil
}

func (s Service) LogsSandboxBackground(cfg SandboxBackgroundLogsConfig) (*SandboxBackgroundResult, error) {
	if err := validateSandboxBackgroundName(cfg.Name); err != nil {
		return nil, err
	}
	sandbox, err := s.prepareSandboxOperation(sandboxOperationConfig{
		ConfigFile:      cfg.ConfigFile,
		RunID:           cfg.RunID,
		Json:            cfg.Json,
		RequireExisting: true,
		SkipSync:        true,
		LockWaitMessage: "Waiting for another sandbox operation to complete...",
	})
	if err != nil {
		return nil, err
	}
	defer sandbox.close()

	process, err := sandbox.executeSandboxProcessDirective(sandboxDirectiveProcessLogs, struct {
		Key string `json:"key"`
	}{Key: cfg.Name}, "get logs for")
	if err != nil {
		return nil, err
	}
	result := sandboxBackgroundResult(sandbox.runID, process)
	if process.LogsID == "" && process.LogPath == "" && process.StdoutPath == "" && process.StderrPath == "" {
		return nil, fmt.Errorf("logs for background process %q are unavailable", cfg.Name)
	}
	if cfg.Json {
		return result, nil
	}
	if process.LogsID != "" {
		sandbox.close()
		logDownloadRequest, err := s.APIClient.GetLogDownloadRequest(sandbox.runID)
		if err != nil {
			return nil, errors.Wrap(err, "unable to authorize configured sandbox process logs")
		}

		archiveEndpoint, err := url.Parse(logDownloadRequest.URL)
		if err != nil {
			return nil, errors.Wrap(err, "unable to parse configured sandbox process logs endpoint")
		}
		logsEndpoint := *archiveEndpoint
		logsEndpoint.Path = ""
		logsEndpoint.RawPath = ""
		logsEndpoint.RawQuery = ""
		logsEndpoint.Fragment = ""
		pathElements := []string{"api", "logs", url.PathEscape(process.LogsID)}
		if !cfg.Follow {
			pathElements = append(pathElements, "download")
		}
		individualEndpoint := logsEndpoint.JoinPath(pathElements...)

		if cfg.Context == nil {
			cfg.Context = context.Background()
		}
		req, err := http.NewRequestWithContext(cfg.Context, http.MethodGet, individualEndpoint.String(), nil)
		if err != nil {
			return nil, errors.Wrap(err, "unable to create configured sandbox process logs request")
		}
		req.Header.Set("Authorization", "Bearer "+logDownloadRequest.Token)

		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			if cfg.Context.Err() != nil {
				return result, nil
			}
			return nil, errors.Wrap(err, "unable to read configured sandbox process logs")
		}
		defer resp.Body.Close()
		if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
			return nil, fmt.Errorf("unable to read configured sandbox process logs: logs server returned %s", resp.Status)
		}
		if _, err := io.Copy(s.Stdout, resp.Body); err != nil {
			if cfg.Context.Err() != nil {
				return result, nil
			}
			return nil, errors.Wrap(err, "unable to stream configured sandbox process logs")
		}
		return result, nil
	}

	sandbox.close()
	connection, err := s.reconnectSSH(sandbox.sandboxConnection)
	if err != nil {
		return nil, errors.Wrap(err, "failed to reconnect for sandbox process logs")
	}
	defer connection.client.Close()
	if cfg.Follow {
		var command string
		if process.LogPath != "" {
			command = fmt.Sprintf("tail -n +1 -F -- %s", quoteShellArg(process.LogPath))
		} else {
			command = fmt.Sprintf("tail -n +1 -F -- %s %s", quoteShellArg(process.StdoutPath), quoteShellArg(process.StderrPath))
		}
		exitCode, err := connection.client.ExecuteCommand(command)
		if err != nil {
			return nil, errors.Wrap(err, "failed to follow sandbox process logs")
		}
		if exitCode != 0 {
			return nil, fmt.Errorf("failed to follow sandbox process logs (exit code %d)", exitCode)
		}
		return result, nil
	}
	var command string
	if process.LogPath != "" {
		command = fmt.Sprintf("tail -n +1 -- %s", quoteShellArg(process.LogPath))
	} else {
		command = fmt.Sprintf(
			"printf '%%s\\n' '--- stdout ---'; tail -n +1 -- %s; printf '%%s\\n' '--- stderr ---'; tail -n +1 -- %s",
			quoteShellArg(process.StdoutPath), quoteShellArg(process.StderrPath),
		)
	}
	exitCode, err := connection.client.ExecuteCommand(command)
	if err != nil {
		return nil, errors.Wrap(err, "failed to read sandbox process logs")
	}
	if exitCode != 0 {
		return nil, fmt.Errorf("failed to read sandbox process logs (exit code %d)", exitCode)
	}
	return result, nil
}

type sandboxProcessResponse struct {
	Key                    string `json:"key"`
	Status                 string `json:"status"`
	SupportsPortReadyCheck bool   `json:"supportsPortReadyCheck"`
	TargetPort             int    `json:"targetPort"`
	PID                    int    `json:"pid"`
	PGID                   int    `json:"pgid"`
	StartedAt              string `json:"startedAt"`
	CompletedAt            string `json:"completedAt"`
	ExitCode               *int   `json:"exitCode"`
	Signal                 string `json:"signal"`
	StdoutPath             string `json:"stdoutPath"`
	StderrPath             string `json:"stderrPath"`
	LogPath                string `json:"logPath"`
	LogsID                 string `json:"logsId,omitempty"`
}

func (connection *sandboxConnection) executeSandboxProcessDirective(directive string, request any, action string) (sandboxProcessResponse, error) {
	payload, err := json.Marshal(request)
	if err != nil {
		return sandboxProcessResponse{}, errors.Wrap(err, "unable to encode sandbox process request")
	}
	exitCode, output, stderr, err := connection.client.ExecuteCommandWithSeparateOutput(directive + " " + string(payload))
	if err != nil {
		return sandboxProcessResponse{}, errors.Wrapf(err, "failed to %s sandbox background process", action)
	}
	if exitCode == 127 {
		return sandboxProcessResponse{}, fmt.Errorf("background processes are not supported by this sandbox")
	}
	if exitCode != 0 {
		stderr = strings.TrimSpace(stderr)
		if stderr != "" && !strings.Contains(stderr, "__rwx_sandbox_") {
			return sandboxProcessResponse{}, fmt.Errorf("sandbox agent failed to %s background process: %s", action, stderr)
		}
		return sandboxProcessResponse{}, fmt.Errorf("sandbox agent failed to %s background process (exit code %d)", action, exitCode)
	}
	var process sandboxProcessResponse
	if err := json.Unmarshal([]byte(strings.TrimSpace(output)), &process); err != nil {
		return sandboxProcessResponse{}, errors.Wrap(err, "unable to decode sandbox process response")
	}
	return process, nil
}

func sandboxSelectionHint(configFile, runID string) string {
	if runID != "" {
		return " --id " + shellescape.Quote(runID)
	}
	if configFile != "" {
		return " " + shellescape.Quote(relativePathFromWd(configFile))
	}
	return ""
}

func (s Service) finishSandboxBackground(sandbox *syncedSandbox, process sandboxProcessResponse, localPort int, scheme string, jsonMode bool, selection, action string) (*SandboxBackgroundResult, error) {
	result := sandboxBackgroundResult(sandbox.runID, process)
	stateDirectory, err := sandboxTunnelStateDirectory()
	if err != nil {
		return nil, err
	}
	if process.TargetPort == 0 {
		if err := s.SSHTunnelManager.Close(rwxssh.TunnelCloseConfig{
			Key: process.Key, RunID: sandbox.runID, StateDirectory: stateDirectory,
		}); err != nil {
			return nil, errors.Wrap(err, "failed to close local tunnel")
		}
	} else {
		tunnel, err := s.SSHTunnelManager.Open(rwxssh.TunnelConfig{
			Key:            process.Key,
			RunID:          sandbox.runID,
			Address:        sandbox.connectionInfo.Address,
			Transport:      sandbox.transport,
			PrivateUserKey: sandbox.connectionInfo.PrivateUserKey,
			PublicHostKey:  sandbox.connectionInfo.PublicHostKey,
			LocalPort:      localPort,
			TargetPort:     process.TargetPort,
			Scheme:         scheme,
			StateDirectory: stateDirectory,
		})
		if err != nil {
			return nil, err
		}
		result.LocalPort = tunnel.LocalPort
		result.Scheme = tunnel.Scheme
		result.URL = fmt.Sprintf("%s://127.0.0.1:%d", tunnel.Scheme, tunnel.LocalPort)

		deadline := time.Now().Add(30 * time.Second)
		portReadyDirectiveSupported := process.SupportsPortReadyCheck
		for {
			ready, directiveSupported, readyErr := s.sandboxPortReady(sandbox.sandboxConnection, process.TargetPort, tunnel.LocalPort, portReadyDirectiveSupported)
			if readyErr != nil {
				return nil, readyErr
			}
			portReadyDirectiveSupported = directiveSupported
			if ready {
				break
			}

			status, statusErr := sandbox.executeSandboxProcessDirective(sandboxDirectiveProcessStatus, struct {
				Key string `json:"key"`
			}{Key: process.Key}, "get status for")
			if statusErr != nil {
				return nil, statusErr
			}
			if status.Status != "running" {
				var processErr error
				if status.LogPath != "" {
					processErr = fmt.Errorf("background process %q stopped before port %d became ready (status: %s; log: %s)", process.Key, process.TargetPort, status.Status, status.LogPath)
				} else {
					processErr = fmt.Errorf("background process %q stopped before port %d became ready (status: %s; stdout: %s; stderr: %s)", process.Key, process.TargetPort, status.Status, status.StdoutPath, status.StderrPath)
				}
				closeErr := s.SSHTunnelManager.Close(rwxssh.TunnelCloseConfig{
					Key: process.Key, RunID: sandbox.runID, StateDirectory: stateDirectory,
				})
				if closeErr != nil {
					return nil, fmt.Errorf("%w; additionally failed to close local tunnel: %v", processErr, closeErr)
				}
				return nil, processErr
			}
			if time.Now().After(deadline) {
				return nil, fmt.Errorf("timed out waiting for background process %q on %s; the process and tunnel are still running", process.Key, result.URL)
			}
			time.Sleep(200 * time.Millisecond)
		}
	}

	if !jsonMode {
		if result.URL != "" {
			fmt.Fprintf(s.Stdout, "Preview %q: %s\n\n", process.Key, result.URL)
			fmt.Fprintln(s.Stdout, "After local edits:")
			fmt.Fprintf(s.Stdout, "  Hot reload:    rwx sandbox push%s\n", selection)
			fmt.Fprintf(s.Stdout, "  Hard restart:  rwx sandbox background restart%s --key %s\n\n", selection, shellescape.Quote(process.Key))
			fmt.Fprintf(s.Stdout, "rwx sandbox exec%s -- <command> syncs local changes before it runs.\n", selection)
		} else {
			fmt.Fprintf(s.Stdout, "%s background process %q.\n", action, process.Key)
		}
	}
	return result, nil
}

func (s Service) sandboxPortReady(connection *sandboxConnection, targetPort, localPort int, directiveSupported bool) (bool, bool, error) {
	if directiveSupported {
		exitCode, _, _, err := connection.client.ExecuteCommandWithSeparateOutput(fmt.Sprintf("%s %d", sandboxDirectivePortReady, targetPort))
		if err != nil {
			return false, directiveSupported, errors.Wrap(err, "failed to check sandbox port readiness")
		}
		switch exitCode {
		case 0:
			return true, true, nil
		case 1:
			return false, true, nil
		case 127:
			directiveSupported = false
		default:
			return false, directiveSupported, fmt.Errorf("sandbox agent failed to check port %d readiness (exit code %d)", targetPort, exitCode)
		}
	}
	return s.SSHTunnelManager.IsReady(localPort), directiveSupported, nil
}

func sandboxBackgroundResult(runID string, process sandboxProcessResponse) *SandboxBackgroundResult {
	return &SandboxBackgroundResult{
		RunID: runID, Name: process.Key, Status: process.Status, TargetPort: process.TargetPort,
		PID: process.PID, PGID: process.PGID, StartedAt: process.StartedAt, CompletedAt: process.CompletedAt,
		ExitCode: process.ExitCode, Signal: process.Signal, StdoutPath: process.StdoutPath, StderrPath: process.StderrPath,
		LogPath: process.LogPath, LogsID: process.LogsID,
	}
}

func validateSandboxBackgroundName(name string) error {
	return validateSandboxKey(name, "background process name")
}

func validateSandboxKey(key, description string) error {
	if key == "" {
		return fmt.Errorf("%s is required", description)
	}
	if len(key) > sandboxBackgroundNameSizeLimit {
		return fmt.Errorf("%s must be at most %d bytes", description, sandboxBackgroundNameSizeLimit)
	}
	for _, char := range key {
		if (char >= 'a' && char <= 'z') || (char >= 'A' && char <= 'Z') ||
			(char >= '0' && char <= '9') || char == '-' || char == '_' {
			continue
		}
		return fmt.Errorf("%s may contain only letters, numbers, underscores, and hyphens", description)
	}
	return nil
}

func validateSandboxTunnelOptions(
	targetPort, localPort int,
	scheme, targetDescription, localDescription string,
	requireTargetPort bool,
) (string, error) {
	if targetPort < 0 || targetPort > 65535 || (requireTargetPort && targetPort == 0) {
		return "", fmt.Errorf("%s port must be between 1 and 65535", targetDescription)
	}
	if localPort < 0 || localPort > 65535 {
		return "", fmt.Errorf("%s port must be between 1 and 65535", localDescription)
	}
	if localPort != 0 && targetPort == 0 {
		return "", fmt.Errorf("--local-port requires --port")
	}
	if scheme != "" && targetPort == 0 {
		return "", fmt.Errorf("--scheme requires --port")
	}
	if targetPort != 0 && scheme == "" {
		scheme = "http"
	}
	if scheme != "" && scheme != "http" && scheme != "https" {
		return "", fmt.Errorf("--scheme must be http or https")
	}
	return scheme, nil
}

func sandboxTunnelStateDirectory() (string, error) {
	storagePath, err := sandboxStoragePath()
	if err != nil {
		return "", errors.Wrap(err, "unable to determine background tunnel state directory")
	}
	return filepath.Join(filepath.Dir(storagePath), "previews"), nil
}

func (s Service) prepareSandboxOperation(cfg sandboxOperationConfig) (result *syncedSandbox, resultErr error) {
	resolution := &sandboxResolutionMetrics{start: time.Now()}
	defer func() {
		if resolution.durationMs == 0 {
			resolution.durationMs = time.Since(resolution.start).Milliseconds()
		}
		status := "succeeded"
		if resultErr != nil {
			status = "failed"
		}
		s.recordTelemetry("sandbox.resolve", map[string]any{
			"status":                       status,
			"duration_ms":                  resolution.durationMs,
			"selection_duration_ms":        resolution.selectionDurationMs,
			"resolution_to_ssh_ms":         resolution.resolutionToSSHMs,
			"storage_lock_wait_ms":         resolution.storageLockWaitMs,
			"storage_load_ms":              resolution.storageLoadMs,
			"storage_save_count":           resolution.storageSaveCount,
			"storage_save_skipped":         resolution.storageSaveSkipped,
			"connection_info_count":        len(resolution.connectionInfoDurationsMs),
			"connection_info_duration_ms":  resolution.connectionInfoDurationMs(),
			"connection_info_durations_ms": resolution.connectionInfoDurationsMs,
		})
	}()

	cwd, err := os.Getwd()
	if err != nil {
		return nil, errors.Wrap(err, "unable to get current directory")
	}
	branch := GetCurrentBranch(s.VCSClient)

	// Fail before a sandbox is selected or created when there is nothing to
	// push. The head itself is resolved again at sync time.
	if !cfg.SkipSync {
		if missing := s.VCSClient.MissingDependency(); missing != nil {
			hint := ""
			if missing.Hint != "" {
				hint = "\n" + missing.Hint
			}
			return nil, errors.WrapSentinel(
				fmt.Errorf("sandbox push requires a repository with a resolvable working copy: %w%s", missing, hint),
				errors.ErrMissingDependency,
			)
		}
		if _, err := s.VCSClient.GetHeadCommit(); err != nil {
			return nil, errors.Wrap(err, "sandbox push requires a repository with a resolvable working copy")
		}
	}

	var runID string
	var configFile string
	var scopedToken string
	var sessionRunURL string
	var storedConfigHash string
	var execCount int
	var resetNagShown bool
	isNewSandbox := false

	// Sandbox selection priority:
	// 1. --id flag
	// 2. Find by CWD + git branch in storage
	// 3. Auto-create new sandbox

	if cfg.RunID != "" {
		// Use specified run ID directly - waitForSandboxReadyWithToken will check if it's valid
		runID = cfg.RunID
		configFile = cfg.ConfigFile

		// Look up scoped token from storage if session exists
		loadStart := time.Now()
		storage, err := LoadSandboxStorage()
		resolution.storageLoadMs += time.Since(loadStart).Milliseconds()
		if err == nil {
			if existingSession, _, found := storage.FindByRunID(cfg.RunID); found {
				scopedToken = existingSession.ScopedToken
				sessionRunURL = existingSession.RunURL
				storedConfigHash = existingSession.ConfigHash
				execCount = existingSession.ExecCount
				resetNagShown = existingSession.ResetNagShown
			}
		}
	} else {
		// Serialize sandbox resolution across concurrent CLI processes.
		// The lock is released as soon as a run ID is determined so that
		// the actual SSH operation can proceed concurrently (serialized by the
		// agent-side lock instead).
		lockStart := time.Now()
		lockFile, lockErr := s.lockSandboxStorageWithInfo(cfg.Json)
		resolution.storageLockWaitMs += time.Since(lockStart).Milliseconds()
		if lockErr != nil {
			return nil, errors.Wrap(lockErr, "unable to lock sandbox storage")
		}

		// Try to find existing session
		loadStart := time.Now()
		storage, err := LoadSandboxStorage()
		resolution.storageLoadMs += time.Since(loadStart).Milliseconds()
		if err != nil {
			fmt.Fprintf(s.Stderr, "Warning: Unable to load sandbox sessions: %v\n", err)
			storage = &SandboxStorage{Sandboxes: make(map[string]SandboxSession)}
		}

		var session *SandboxSession
		var activeSessions []SandboxSession
		found := false

		if cfg.ConfigFile != "" {
			// Config file provided - look up specific session
			session, found = storage.GetSession(branch, cfg.ConfigFile)
			if !found && IsDetachedBranch(branch) {
				session, found = storage.GetSessionByAncestry(branch, cfg.ConfigFile, s.VCSClient)
				if found {
					_ = s.saveSandboxStorageWithTelemetry(storage, "ancestry_recovery", resolution.storageLockWaitMs, resolution.storageLoadMs, resolution, false)
				}
			}
			if found {
				// Check if session is still valid (use scoped token if available).
				// Polling.Completed=true with Sandboxable=true is a ready sandbox,
				// not an expired one; only prune when the run finished without becoming sandboxable.
				connInfo, err := resolution.getConnectionInfo(s.APIClient, session.RunID, session.ScopedToken)
				if err != nil || (connInfo.Polling.Completed && !connInfo.Sandboxable) {
					s.closeSandboxTunnels(session.RunID)
					storage.DeleteSession(branch, cfg.ConfigFile)
					_ = s.saveSandboxStorageWithTelemetry(storage, "expired_session_cleanup", resolution.storageLockWaitMs, resolution.storageLoadMs, resolution, false)
					found = false
				} else {
					runID = session.RunID
					configFile = session.ConfigFile
					scopedToken = session.ScopedToken
					sessionRunURL = session.RunURL
					storedConfigHash = session.ConfigHash
					execCount = session.ExecCount
					resetNagShown = session.ResetNagShown
				}
			}
			if storage.HasChanges() {
				_ = s.saveSandboxStorageWithTelemetry(storage, "migration", resolution.storageLockWaitMs, resolution.storageLoadMs, resolution, false)
			}
		} else {
			// No config file - find any session for this branch
			sessions := storage.GetSessionsForBranch(branch)
			if len(sessions) == 0 && IsDetachedBranch(branch) {
				sessions = storage.GetSessionsForBranchByAncestry(branch, s.VCSClient)
				if len(sessions) > 0 {
					_ = s.saveSandboxStorageWithTelemetry(storage, "ancestry_recovery", resolution.storageLockWaitMs, resolution.storageLoadMs, resolution, false)
				}
			}

			// Filter to only active sessions. A ready sandbox reports
			// Polling.Completed=true with Sandboxable=true; only prune when
			// the run finished without becoming sandboxable.
			expiredSessionDeleted := false
			for _, sess := range sessions {
				connInfo, err := resolution.getConnectionInfo(s.APIClient, sess.RunID, sess.ScopedToken)
				if err == nil && (connInfo.Sandboxable || !connInfo.Polling.Completed) {
					activeSessions = append(activeSessions, sess)
				} else {
					// Clean up expired session
					s.closeSandboxTunnels(sess.RunID)
					storage.DeleteSession(branch, sess.ConfigFile)
					expiredSessionDeleted = true
				}
			}
			saveReason := "unchanged"
			if storage.HasMigration() {
				saveReason = "migration"
			}
			if expiredSessionDeleted {
				saveReason = "expired_session_cleanup"
			}
			_ = s.saveSandboxStorageWithTelemetry(storage, saveReason, resolution.storageLockWaitMs, resolution.storageLoadMs, resolution, true)
		}

		cfgFile := cfg.ConfigFile
		if cfgFile == "" {
			cfgFile = FindDefaultSandboxConfigFile()
		}
		if !found {
			for _, activeSession := range activeSessions {
				if activeSession.ConfigFile == cfgFile {
					runID = activeSession.RunID
					configFile = activeSession.ConfigFile
					scopedToken = activeSession.ScopedToken
					sessionRunURL = activeSession.RunURL
					storedConfigHash = activeSession.ConfigHash
					execCount = activeSession.ExecCount
					resetNagShown = activeSession.ResetNagShown
					found = true
					break
				}
			}
		}

		nonDefaultDefinitionUsed := false
		if cfg.ConfigFile == "" {
			for _, activeSession := range activeSessions {
				if activeSession.ConfigFile != cfgFile {
					nonDefaultDefinitionUsed = true
				}
			}
		}

		if !found && cfg.RequireExisting {
			UnlockSandboxStorage(lockFile)
			if nonDefaultDefinitionUsed {
				s.recordTelemetry("sandbox.ambiguous_selection", map[string]any{
					"resolution": "definition_required",
				})
				return nil, errors.WrapSentinel(fmt.Errorf("No active sandbox is using the default definition for branch %s.\nSpecify a config file to select a non-default sandbox, or use --id to specify a run ID.", branch), errors.ErrSandboxDefinitionRequired)
			}
			return nil, fmt.Errorf("No active sandbox found for branch %s.\nRun 'rwx sandbox list' to recover an active sandbox, start one with 'rwx sandbox start', or use --id to select a run.", branch)
		}

		if found && cfg.Reset {
			connInfo, connErr := resolution.getConnectionInfo(s.APIClient, runID, scopedToken)
			if connErr == nil && connInfo.Sandboxable {
				if connection, sshErr := s.connectSSH(&connInfo); sshErr == nil {
					_, _ = connection.client.ExecuteCommand("__rwx_sandbox_end__")
					connection.client.Close()
				} else {
					if cancelErr := s.APIClient.CancelRun(runID, scopedToken); cancelErr != nil {
						fmt.Fprintf(s.Stderr, "Warning: failed to cancel run %s: %v\n", runID, cancelErr)
					}
				}
			} else if connErr == nil && !connInfo.Polling.Completed {
				if cancelErr := s.APIClient.CancelRun(runID, scopedToken); cancelErr != nil {
					fmt.Fprintf(s.Stderr, "Warning: failed to cancel run %s: %v\n", runID, cancelErr)
				}
			}
			s.waitForSandboxCompletion(runID, scopedToken)
			s.closeSandboxTunnels(runID)
			storage.DeleteSession(branch, configFile)
			if saveErr := s.saveSandboxStorageWithTelemetry(storage, "reset", resolution.storageLockWaitMs, resolution.storageLoadMs, resolution, false); saveErr != nil {
				fmt.Fprintf(s.Stderr, "Warning: unable to save sandbox sessions: %v\n", saveErr)
			}
			found = false
			runID = ""
			configFile = ""
			scopedToken = ""
			sessionRunURL = ""
			storedConfigHash = ""
		}

		if !found {
			if nonDefaultDefinitionUsed {
				fmt.Fprintf(s.Stderr, "Warning: A non-default sandbox definition has been used for branch %s. Starting a new sandbox with the default definition at %s.\n", branch, cfgFile)
				s.recordTelemetry("sandbox.ambiguous_selection", map[string]any{
					"resolution": "start_default",
				})
			}
			// Pass the lock to StartSandbox so the "no session found → create
			// new sandbox → persist session" sequence is atomic. StartSandbox
			// will release it after the initial session is saved.
			isNewSandbox = true
			startResult, err := s.StartSandbox(StartSandboxConfig{
				ConfigFile:     cfgFile,
				RwxDirectory:   cfg.RwxDirectory,
				Json:           cfg.Json,
				InitParameters: cfg.InitParameters,
				storageLock:    lockFile,
				resolution:     resolution,
			})
			if err != nil {
				return nil, err
			}
			runID = startResult.RunID
			configFile = startResult.ConfigFile

			// Load the newly created session to get the scoped token
			storage, err = LoadSandboxStorage()
			if err == nil {
				if newSession, ok := storage.GetSession(branch, cfgFile); ok {
					scopedToken = newSession.ScopedToken
				}
			}
		} else {
			// Resolution complete — release the file lock so concurrent operations
			// can proceed. The agent-side lock serializes from here.
			UnlockSandboxStorage(lockFile)
		}
	}

	if cfg.ShowReconnectionHint && !isNewSandbox && execCount >= 1 && !resetNagShown {
		fmt.Fprintf(s.Stderr, "Reconnecting to existing sandbox. To re-run setup tasks, use: rwx sandbox exec --reset -- <command>\n")
		nagLockStart := time.Now()
		if nagLock, nagLockErr := s.lockSandboxStorageWithInfo(cfg.Json); nagLockErr == nil {
			nagLockWaitMs := time.Since(nagLockStart).Milliseconds()
			resolution.storageLockWaitMs += nagLockWaitMs
			nagLoadStart := time.Now()
			if nagStorage, nagLoadErr := LoadSandboxStorage(); nagLoadErr == nil {
				nagLoadMs := time.Since(nagLoadStart).Milliseconds()
				resolution.storageLoadMs += nagLoadMs
				if nagSession, ok := nagStorage.GetSession(branch, configFile); ok {
					nagSession.ResetNagShown = true
					nagStorage.SetSession(branch, configFile, *nagSession)
					_ = s.saveSandboxStorageWithTelemetry(nagStorage, "reconnection_hint", nagLockWaitMs, nagLoadMs, resolution, false)
				}
			}
			UnlockSandboxStorage(nagLock)
		}
	}

	// Warn if the sandbox definition has changed since this sandbox was started
	if storedConfigHash != "" && configFile != "" {
		currentHash := HashConfigFile(configFile)
		if currentHash != "" && currentHash != storedConfigHash {
			fmt.Fprintf(s.Stderr, "Warning: %s has changed since this sandbox was started.\nThe running sandbox does not reflect these changes.\nRun 'rwx sandbox reset' to apply the new definition.\n\n", configFile)
		}
	}

	// Get connection info (use scoped token if available)
	resolution.selectionCompletedAt = time.Now()
	resolution.selectionDurationMs = time.Since(resolution.start).Milliseconds()
	connInfo, err := s.waitForSandboxReadyWithToken(runID, scopedToken, cfg.Json, resolution)
	if err != nil {
		return nil, err
	}

	// Connect via SSH
	resolution.resolutionToSSHMs = time.Since(resolution.selectionCompletedAt).Milliseconds()
	resolution.durationMs = time.Since(resolution.start).Milliseconds()
	connection, err := s.connectSSH(connInfo)
	if err != nil {
		var netErr net.Error
		if errors.As(err, &netErr) && netErr.Timeout() {
			port := "43215"
			if _, p, splitErr := net.SplitHostPort(connInfo.Address); splitErr == nil {
				port = p
			}
			return nil, fmt.Errorf("Failed to connect to sandbox '%s': %v\nThis is likely caused by a firewall or network configuration blocking outbound connections on port %s.", runID, err, port)
		}
		return nil, fmt.Errorf("Failed to connect to sandbox '%s': %v\nThe sandbox may have timed out. Run 'rwx sandbox reset %s' to restart.", runID, err, configFile)
	}

	// Acquire the distributed lock so concurrent operations on the same
	// sandbox are serialized by the agent. Blocks until the lock is granted.
	// Show a spinner if another operation is holding the lock.
	lockDone := make(chan struct{})
	if !cfg.Json {
		go func() {
			t := time.NewTimer(500 * time.Millisecond)
			defer t.Stop()
			select {
			case <-lockDone:
				return
			case <-t.C:
				stopSpinner := Spin(cfg.LockWaitMessage, s.StderrIsTTY, s.Stderr)
				<-lockDone
				stopSpinner()
			}
		}()
	}
	_, lockErr := connection.client.ExecuteCommand(sandboxDirectiveLockRequested)
	close(lockDone)
	if lockErr != nil {
		connection.client.Close()
		return nil, errors.Wrap(lockErr, "failed to acquire sandbox lock")
	}

	result = &syncedSandbox{
		sandboxConnection: connection,
		cwd:               cwd,
		branch:            branch,
		runID:             runID,
		configFile:        configFile,
		runURL:            s.sandboxRunURL(&SandboxSession{RunURL: sessionRunURL}),
		release: func() {
			_, _ = connection.client.ExecuteCommand(sandboxDirectiveLockReleased)
			connection.client.Close()
		},
	}

	if cfg.SkipSync {
		return result, nil
	}

	// Sync local changes to sandbox.
	syncPushStart := time.Now()
	patchBytes, err := s.syncLocalChangesToSandbox(connection, cfg.Json, isNewSandbox)
	result.syncPushMs = time.Since(syncPushStart).Milliseconds()
	result.syncPushPatchBytes = patchBytes
	if err != nil {
		if errors.Is(err, errors.ErrSandboxNoGitDir) {
			// Stop the sandbox so the user gets a fresh one on retry
			if _, endErr := connection.client.ExecuteCommand("__rwx_sandbox_end__"); endErr != nil {
				fmt.Fprintf(s.Stderr, "Warning: failed to stop sandbox: %v\n", endErr)
			}
			storageLockStart := time.Now()
			if lockFile, lockErr := s.lockSandboxStorageWithInfo(cfg.Json); lockErr == nil {
				storageLockWaitMs := time.Since(storageLockStart).Milliseconds()
				resolution.storageLockWaitMs += storageLockWaitMs
				storageLoadStart := time.Now()
				if storage, loadErr := LoadSandboxStorage(); loadErr == nil {
					storageLoadMs := time.Since(storageLoadStart).Milliseconds()
					resolution.storageLoadMs += storageLoadMs
					storage.DeleteSessionByRunID(runID)
					if saveErr := s.saveSandboxStorageWithTelemetry(storage, "invalid_sandbox_cleanup", storageLockWaitMs, storageLoadMs, resolution, false); saveErr != nil {
						fmt.Fprintf(s.Stderr, "Warning: failed to remove sandbox session: %v\n", saveErr)
					}
				} else {
					fmt.Fprintf(s.Stderr, "Warning: failed to remove sandbox session: %v\n", loadErr)
				}
				UnlockSandboxStorage(lockFile)
			} else {
				fmt.Fprintf(s.Stderr, "Warning: failed to lock sandbox storage: %v\n", lockErr)
			}
		}
		result.close()
		return nil, errors.Wrap(err, "failed to sync changes to sandbox")
	}

	return result, nil
}

func (s Service) ExecSandbox(cfg ExecSandboxConfig) (*ExecSandboxResult, error) {
	execStart := time.Now()
	sandbox, err := s.prepareSandboxOperation(sandboxOperationConfig{
		ConfigFile:           cfg.ConfigFile,
		RunID:                cfg.RunID,
		RwxDirectory:         cfg.RwxDirectory,
		Json:                 cfg.Json,
		InitParameters:       cfg.InitParameters,
		Reset:                cfg.Reset,
		ShowReconnectionHint: true,
		LockWaitMessage:      "Waiting for another sandbox exec to complete...",
	})
	if err != nil {
		return nil, err
	}
	defer sandbox.close()

	// Execute command — shell-quote each argument so the remote shell
	// preserves the original grouping (e.g. bash -c "cat README.md").
	command := shellescape.QuoteCommand(cfg.Command)
	cmdStart := time.Now()
	exitCode, err := sandbox.client.ExecuteCommand(command)
	cmdDuration := time.Since(cmdStart).Milliseconds()
	s.recordTelemetry("ssh.command", map[string]any{
		"duration_ms": cmdDuration,
		"exit_code":   exitCode,
		"interactive": false,
	})
	if err != nil {
		return nil, errors.Wrap(err, "failed to execute command in sandbox")
	}

	// Pull changes from sandbox back to local
	var pulledFiles []string
	var syncPullMs int64
	var syncPullPatchBytes int
	var syncPullSuccess bool
	var syncPullRejCount int
	pullStart := time.Now()
	pulled, pullPatchBytes, pullErr := s.pullChangesFromSandbox(sandbox.sandboxConnection, sandbox.cwd, cfg.Json)
	syncPullMs = time.Since(pullStart).Milliseconds()
	syncPullPatchBytes = pullPatchBytes
	if pullErr != nil {
		syncPullRejCount = len(findRejFiles(sandbox.cwd, pulled))
		s.recordTelemetry("sandbox.sync_pull", map[string]any{
			"patch_bytes":    pullPatchBytes,
			"duration_ms":    syncPullMs,
			"success":        false,
			"rej_file_count": syncPullRejCount,
		})
		return nil, errors.Wrap(pullErr, "failed to pull changes from sandbox")
	} else {
		syncPullSuccess = true
	}
	if pulled != nil {
		pulledFiles = pulled
	}

	s.recordTelemetry("sandbox.sync_pull", map[string]any{
		"patch_bytes":    pullPatchBytes,
		"duration_ms":    syncPullMs,
		"success":        syncPullSuccess,
		"rej_file_count": syncPullRejCount,
	})

	// Update session exec count and last exec time
	execNow := time.Now().UTC()
	storageLockStart := time.Now()
	if lockFile, lockErr := s.lockSandboxStorageWithInfo(cfg.Json); lockErr == nil {
		storageLockWaitMs := time.Since(storageLockStart).Milliseconds()
		storageLoadStart := time.Now()
		if storage, loadErr := LoadSandboxStorage(); loadErr == nil {
			storageLoadMs := time.Since(storageLoadStart).Milliseconds()
			if session, ok := storage.GetSession(sandbox.branch, sandbox.configFile); ok {
				session.LastExecAt = &execNow
				session.ExecCount++
				storage.SetSession(sandbox.branch, sandbox.configFile, *session)
				_ = s.saveSandboxStorageWithTelemetry(storage, "post_exec_update", storageLockWaitMs, storageLoadMs, nil, false)
			}
		}
		UnlockSandboxStorage(lockFile)
	}

	s.recordTelemetry("sandbox.exec", map[string]any{
		"duration_ms":      time.Since(execStart).Milliseconds(),
		"exit_code":        exitCode,
		"sync_push_ms":     sandbox.syncPushMs,
		"sync_pull_ms":     syncPullMs,
		"push_patch_bytes": sandbox.syncPushPatchBytes,
		"pull_patch_bytes": syncPullPatchBytes,
	})

	return &ExecSandboxResult{RunID: sandbox.runID, ExitCode: exitCode, RunURL: sandbox.runURL, PulledFiles: pulledFiles}, nil
}

func (s Service) ListSandboxes(cfg ListSandboxesConfig) (*ListSandboxesResult, error) {
	lockFile, lockErr := s.lockSandboxStorageWithInfo(cfg.Json)
	if lockErr != nil {
		return nil, errors.Wrap(lockErr, "unable to lock sandbox storage")
	}
	defer UnlockSandboxStorage(lockFile)

	storage, err := LoadSandboxStorage()
	if err != nil {
		return nil, errors.Wrap(err, "unable to load sandbox sessions")
	}

	listResult, err := s.APIClient.ListSandboxRuns(s.Stderr)
	if err != nil {
		return nil, errors.Wrap(err, "unable to list sandbox runs")
	}

	// Build set of active run IDs from API response
	activeRuns := make(map[string]api.RunSummary, len(listResult.Runs))
	for _, run := range listResult.Runs {
		activeRuns[run.ID] = run
	}

	// Merge remotely-discovered runs into local storage
	storageChanged := false
	for _, run := range listResult.Runs {
		if run.CliState == nil || *run.CliState == "" {
			continue
		}
		state, err := DecodeCliState(*run.CliState)
		if err != nil {
			continue
		}
		// Only create a local session if none exists for this key
		if _, exists := storage.GetSession(state.Branch, state.ConfigFile); exists {
			continue
		}
		storage.SetSession(state.Branch, state.ConfigFile, SandboxSession{
			RunID:      run.ID,
			ConfigFile: state.ConfigFile,
			RunURL:     run.RunURL,
		})
		storageChanged = true
	}

	// Walk local sessions: keep active, prune expired
	sandboxes := make([]SandboxInfo, 0, len(storage.Sandboxes))
	var expiredKeys []string

	for key, session := range storage.AllSessions() {
		branch, _ := ParseSessionKey(key)

		if _, active := activeRuns[session.RunID]; active {
			sandboxes = append(sandboxes, SandboxInfo{
				RunID:      session.RunID,
				Status:     "active",
				ConfigFile: session.ConfigFile,
				Branch:     branch,
			})
		} else {
			// Not in the bulk list — could be initializing or genuinely expired.
			// Verify individually: only keep as active if the API positively
			// confirms the run is still alive. A ready sandbox reports
			// Polling.Completed=true with Sandboxable=true.
			status := "expired"
			connInfo, connErr := s.APIClient.GetSandboxConnectionInfo(session.RunID, session.ScopedToken)
			if connErr == nil && (connInfo.Sandboxable || !connInfo.Polling.Completed) {
				status = "active"
			}

			if status == "expired" {
				expiredKeys = append(expiredKeys, key)
			} else {
				sandboxes = append(sandboxes, SandboxInfo{
					RunID:      session.RunID,
					Status:     status,
					ConfigFile: session.ConfigFile,
					Branch:     branch,
				})
			}
		}
	}

	if len(expiredKeys) > 0 {
		for _, key := range expiredKeys {
			s.closeSandboxTunnels(storage.Sandboxes[key].RunID)
			delete(storage.Sandboxes, key)
		}
		storageChanged = true
	}

	if storageChanged {
		if err := storage.Save(); err != nil {
			fmt.Fprintf(s.Stderr, "Warning: failed to save sandbox storage: %v\n", err)
		}
	}

	if !cfg.Json {
		s.printSandboxList(sandboxes)
	}

	activeCount := 0
	for _, sb := range sandboxes {
		if sb.Status == "active" {
			activeCount++
		}
	}
	s.recordTelemetry("sandbox.list", map[string]any{
		"total_count":  len(sandboxes),
		"active_count": activeCount,
		"pruned_count": len(expiredKeys),
	})

	return &ListSandboxesResult{Sandboxes: sandboxes}, nil
}

func (s Service) printSandboxList(sandboxes []SandboxInfo) {
	if len(sandboxes) == 0 {
		fmt.Fprintln(s.Stdout, "No sandbox sessions found.")
	} else {
		fmt.Fprintf(s.Stdout, "%-40s %-10s %-25s %s\n", "RUN", "STATUS", "CONFIG", "BRANCH")
		for _, sb := range sandboxes {
			fmt.Fprintf(s.Stdout, "%-40s %-10s %-25s %s\n", sb.RunID, sb.Status, sb.ConfigFile, sb.Branch)
		}
	}
}

func (s Service) StopSandbox(cfg StopSandboxConfig) (*StopSandboxResult, error) {
	lockFile, lockErr := s.lockSandboxStorageWithInfo(cfg.Json)
	if lockErr != nil {
		return nil, errors.Wrap(lockErr, "unable to lock sandbox storage")
	}
	defer UnlockSandboxStorage(lockFile)

	storage, err := LoadSandboxStorage()
	if err != nil {
		return nil, errors.Wrap(err, "unable to load sandbox sessions")
	}

	var toStop []SandboxSession
	var keys []string

	if cfg.All {
		for key, session := range storage.AllSessions() {
			toStop = append(toStop, session)
			keys = append(keys, key)
		}
	} else if cfg.RunID != "" {
		session, key, found := storage.FindByRunID(cfg.RunID)
		if !found {
			return nil, fmt.Errorf("Sandbox with run ID '%s' not found in local storage.\nUse 'rwx sandbox list' to see available sandboxes.", cfg.RunID)
		}
		toStop = append(toStop, *session)
		keys = append(keys, key)
	} else {
		// Stop sandbox(es) for current CWD + branch
		branch := GetCurrentBranch(s.VCSClient)

		sessions := storage.GetSessionsForBranch(branch)
		if len(sessions) == 0 && IsDetachedBranch(branch) {
			sessions = storage.GetSessionsForBranchByAncestry(branch, s.VCSClient)
			if len(sessions) > 0 {
				_ = storage.Save()
			}
		}
		if len(sessions) == 0 {
			return nil, fmt.Errorf("No sandbox found for branch %s.\nUse 'rwx sandbox list' to see available sandboxes, or use --id to specify a run ID.", branch)
		}
		for _, session := range sessions {
			toStop = append(toStop, session)
			keys = append(keys, SessionKey(branch, session.ConfigFile))
		}
	}

	stopped := make([]StoppedSandbox, 0, len(toStop))

	now := time.Now().UTC()
	for i, session := range toStop {
		wasRunning := false
		cancelMethod := ""

		// Check if sandbox is still active and send stop command (use scoped token if available)
		connInfo, err := s.APIClient.GetSandboxConnectionInfo(session.RunID, session.ScopedToken)
		if err == nil && connInfo.Sandboxable {
			if connection, err := s.connectSSH(&connInfo); err == nil {
				_, _ = connection.client.ExecuteCommand("__rwx_sandbox_end__")
				connection.client.Close()
				wasRunning = true
				cancelMethod = "ssh"
			} else {
				// SSH connection failed — cancel via API to avoid orphaned runs
				if cancelErr := s.APIClient.CancelRun(session.RunID, session.ScopedToken); cancelErr != nil {
					fmt.Fprintf(s.Stderr, "Warning: failed to cancel run %s: %v\n", session.RunID, cancelErr)
				}
				wasRunning = true
				cancelMethod = "api"
			}
		} else if err == nil && !connInfo.Polling.Completed {
			// Run is still active but not yet sandboxable — cancel it server-side
			if cancelErr := s.APIClient.CancelRun(session.RunID, session.ScopedToken); cancelErr != nil {
				fmt.Fprintf(s.Stderr, "Warning: failed to cancel run %s: %v\n", session.RunID, cancelErr)
			}
			wasRunning = true
			cancelMethod = "api"
		}

		// Wait for the server to confirm the run has completed so that
		// immediately-following commands (exec, list, etc.) see consistent state.
		if wasRunning {
			s.waitForSandboxCompletion(session.RunID, session.ScopedToken)
		}
		s.closeSandboxTunnels(session.RunID)

		// Remove from storage
		delete(storage.Sandboxes, keys[i])

		if !cfg.Json {
			if wasRunning {
				fmt.Fprintf(s.Stdout, "Stopped sandbox: %s\n", session.RunID)
			} else {
				fmt.Fprintf(s.Stdout, "Sandbox already stopped: %s\n", session.RunID)
			}
		}

		var lifetimeS int64
		if session.CreatedAt != nil {
			lifetimeS = int64(now.Sub(*session.CreatedAt).Seconds())
		}
		s.recordTelemetry("sandbox.stop", map[string]any{
			"lifetime_s":    lifetimeS,
			"exec_count":    session.ExecCount,
			"cancel_method": cancelMethod,
		})

		stopped = append(stopped, StoppedSandbox{
			RunID:      session.RunID,
			WasRunning: wasRunning,
		})
	}

	if err := storage.Save(); err != nil {
		fmt.Fprintf(s.Stderr, "Warning: Unable to save sandbox sessions: %v\n", err)
	}

	return &StopSandboxResult{Stopped: stopped}, nil
}

// waitForSandboxCompletion polls the server until the run is confirmed
// completed. This prevents immediately-following commands from finding
// a stale in-progress run during the window between stop signal and
// server-side teardown.
func (s Service) waitForSandboxCompletion(runID, scopedToken string) {
	const (
		timeout         = 30 * time.Second
		defaultInterval = 500 * time.Millisecond
	)

	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		connInfo, err := s.APIClient.GetSandboxConnectionInfo(runID, scopedToken)
		if err != nil {
			// Error (404, 410, etc.) means the run is no longer active
			return
		}
		// Polling.Completed=true with Sandboxable=true means the sandbox is
		// ready, not ended; keep waiting until it transitions to Sandboxable=false.
		if connInfo.Polling.Completed && !connInfo.Sandboxable {
			return
		}

		interval := defaultInterval
		if connInfo.Polling.BackoffMs != nil && *connInfo.Polling.BackoffMs > 0 {
			interval = time.Duration(*connInfo.Polling.BackoffMs) * time.Millisecond
		}
		time.Sleep(interval)
	}

	fmt.Fprintf(s.Stderr, "Warning: timed out waiting for sandbox %s to fully stop\n", runID)
}

func (s Service) closeSandboxTunnels(runID string) {
	stateDirectory, err := sandboxTunnelStateDirectory()
	if err == nil {
		err = s.SSHTunnelManager.CloseAll(runID, stateDirectory)
	}
	if err != nil {
		fmt.Fprintf(s.Stderr, "Warning: failed to close local tunnels for sandbox %s: %v\n", runID, err)
	}
}

func (s Service) ResetSandbox(cfg ResetSandboxConfig) (*ResetSandboxResult, error) {
	branch := GetCurrentBranch(s.VCSClient)

	var oldRunID string
	cancelMethod := ""

	// Check for existing sandbox with same config file.
	// Lock around the load+delete+save to cooperate with concurrent writers.
	lockFile, lockErr := s.lockSandboxStorageWithInfo(cfg.Json)
	if lockErr != nil {
		fmt.Fprintf(s.Stderr, "Warning: Unable to lock sandbox storage: %v\n", lockErr)
	}

	storage, err := LoadSandboxStorage()
	if err != nil {
		fmt.Fprintf(s.Stderr, "Warning: Unable to load sandbox sessions: %v\n", err)
	} else {
		session, found := storage.GetSession(branch, cfg.ConfigFile)
		if !found && IsDetachedBranch(branch) {
			session, found = storage.GetSessionByAncestry(branch, cfg.ConfigFile, s.VCSClient)
		}
		if found {
			oldRunID = session.RunID

			// Check if still running and stop it (use scoped token if available)
			connInfo, err := s.APIClient.GetSandboxConnectionInfo(session.RunID, session.ScopedToken)
			if err == nil && connInfo.Sandboxable {
				if connection, err := s.connectSSH(&connInfo); err == nil {
					_, _ = connection.client.ExecuteCommand("__rwx_sandbox_end__")
					connection.client.Close()
					cancelMethod = "ssh"
				} else {
					// SSH connection failed — cancel via API to avoid orphaned runs
					if cancelErr := s.APIClient.CancelRun(session.RunID, session.ScopedToken); cancelErr != nil {
						fmt.Fprintf(s.Stderr, "Warning: failed to cancel run %s: %v\n", session.RunID, cancelErr)
					}
					cancelMethod = "api"
				}
			} else if err == nil && !connInfo.Polling.Completed {
				// Run is still active but not yet sandboxable — cancel it server-side
				if cancelErr := s.APIClient.CancelRun(session.RunID, session.ScopedToken); cancelErr != nil {
					fmt.Fprintf(s.Stderr, "Warning: failed to cancel run %s: %v\n", session.RunID, cancelErr)
				}
				cancelMethod = "api"
			}

			// Wait for the server to confirm the old run has completed before
			// starting a new sandbox, avoiding a window where the old run is
			// still in-progress and could conflict with the new one.
			if cancelMethod != "" {
				s.waitForSandboxCompletion(session.RunID, session.ScopedToken)
			}
			s.closeSandboxTunnels(session.RunID)

			// Remove old session
			storage.DeleteSession(branch, cfg.ConfigFile)
			if err := storage.Save(); err != nil {
				fmt.Fprintf(s.Stderr, "Warning: Unable to save sandbox sessions: %v\n", err)
			}

			if !cfg.Json {
				fmt.Fprintf(s.Stdout, "Stopped old sandbox: %s\n", oldRunID)
			}
		}
	}

	// Pass the lock to StartSandbox so no concurrent process can slip in
	// between the old session removal and the new session creation.
	startResult, err := s.StartSandbox(StartSandboxConfig{
		ConfigFile:     cfg.ConfigFile,
		RwxDirectory:   cfg.RwxDirectory,
		Json:           cfg.Json,
		Wait:           cfg.Wait,
		InitParameters: cfg.InitParameters,
		storageLock:    lockFile,
	})
	if err != nil {
		return nil, err
	}

	s.recordTelemetry("sandbox.reset", map[string]any{
		"cancel_method": cancelMethod,
	})

	return &ResetSandboxResult{
		OldRunID: oldRunID,
		NewRunID: startResult.RunID,
		RunURL:   startResult.RunURL,
	}, nil
}

// pullChangesFromSandbox pulls changes from the sandbox back to the local working directory.
// It assumes the SSH connection is already established.
func (s Service) pullChangesFromSandbox(connection *sandboxConnection, cwd string, jsonMode bool) ([]string, int, error) {
	// Mark start of sync operations (Mint filters these from logs)
	_, _ = connection.client.ExecuteCommand("__rwx_sandbox_sync_start__")

	// Include untracked files in the diff by adding them with intent-to-add
	// Get untracked files, add with -N, get diff, then reset
	lsExitCode, untrackedOutput, lsErr := connection.client.ExecuteCommandWithOutput(sandboxWorktreeRootCommand("git ls-files -z --others --exclude-standard"))
	if lsErr != nil {
		_, _ = connection.client.ExecuteCommand("__rwx_sandbox_sync_end__")
		return nil, 0, errors.Wrap(lsErr, "failed to list untracked files in sandbox")
	}
	if lsExitCode != 0 {
		_, _ = connection.client.ExecuteCommand("__rwx_sandbox_sync_end__")
		return nil, 0, fmt.Errorf("failed to list untracked files in sandbox: git ls-files failed with exit code %d", lsExitCode)
	}

	untrackedFiles := splitNULStrings(untrackedOutput)

	// Add untracked files with intent-to-add
	if len(untrackedFiles) > 0 {
		quotedFiles := make([]string, len(untrackedFiles))
		for i, f := range untrackedFiles {
			quotedFiles[i] = quoteShellArg(f)
		}
		addCmd := sandboxWorktreeRootCommand(fmt.Sprintf("git add -N -- %s", strings.Join(quotedFiles, " ")))
		addExitCode, _, addErr := connection.client.ExecuteCommandWithOutput(addCmd)
		if addErr != nil {
			_, _ = connection.client.ExecuteCommand("__rwx_sandbox_sync_end__")
			return nil, 0, errors.Wrap(addErr, "failed to stage untracked files in sandbox")
		}
		if addExitCode != 0 {
			_, _ = connection.client.ExecuteCommand("__rwx_sandbox_sync_end__")
			return nil, 0, fmt.Errorf("failed to stage untracked files in sandbox: git add failed with exit code %d", addExitCode)
		}
	}

	// Get patch from sandbox (stdout only to avoid output capture issues after sync markers).
	// Binary diffs need full indexes so local git apply can recreate new binary files.
	exitCode, patch, err := connection.client.ExecuteCommandWithOutput(sandboxWorktreeRootCommand(vcstypes.PatchDiffCommand("git", "--binary", "--full-index", "--no-renames", "refs/rwx-sync")))
	patchBytes := len(patch)

	// Reset the intent-to-add for untracked files
	if len(untrackedFiles) > 0 {
		quotedFiles := make([]string, len(untrackedFiles))
		for i, f := range untrackedFiles {
			quotedFiles[i] = quoteShellArg(f)
		}
		resetCmd := sandboxWorktreeRootCommand(fmt.Sprintf("git reset HEAD -- %s", strings.Join(quotedFiles, " ")))
		resetExitCode, _, resetErr := connection.client.ExecuteCommandWithOutput(resetCmd)
		if resetErr != nil {
			fmt.Fprintf(s.Stderr, "Warning: failed to reset staged files in sandbox: %v\n", resetErr)
		} else if resetExitCode != 0 {
			fmt.Fprintf(s.Stderr, "Warning: failed to reset staged files in sandbox (exit code %d)\n", resetExitCode)
		}
	}

	// Mark end of sync operations
	_, _ = connection.client.ExecuteCommand("__rwx_sandbox_sync_end__")
	if err != nil {
		return nil, patchBytes, errors.Wrap(err, "failed to get diff from sandbox")
	}
	if exitCode != 0 {
		return nil, patchBytes, fmt.Errorf("failed to get changes from sandbox: git diff failed with exit code %d", exitCode)
	}

	sandboxPatchFiles := parsePatchFiles(patch)

	if len(sandboxPatchFiles) == 0 {
		if !jsonMode {
			fmt.Fprintln(s.Stdout, "No changes to pull from sandbox.")
		}
		return []string{}, 0, nil
	}

	// Apply sandbox patch locally (git apply is atomic — on failure nothing is modified)
	if len(strings.TrimSpace(patch)) > 0 {
		cmd := s.VCSClient.ApplyPatch([]byte(patch))
		if err := cmd.Run(); err != nil {
			// Save the full patch so it can be inspected or applied manually
			patchSavePath := saveRejectedPatch([]byte(patch))

			// Retry with --reject: applies hunks that succeed, writes .rej files for the rest
			rejectCmd := s.VCSClient.ApplyPatchReject([]byte(patch))
			rejectOutput, rejectErr := rejectCmd.CombinedOutput()

			if rejectErr != nil {
				// Find which files got .rej files by checking the patch file list
				rejFiles := findRejFiles(cwd, sandboxPatchFiles)

				msg := "failed to apply patch locally"
				if len(rejFiles) > 0 {
					msg = fmt.Sprintf("patch partially applied. %d file(s) have conflicts:\n", len(rejFiles))
					for _, f := range rejFiles {
						msg += fmt.Sprintf("  %s (see %s.rej)\n", f, f)
					}
					msg += "Resolve the conflicts in each .rej file, then delete the .rej files."
				} else if len(rejectOutput) > 0 {
					msg = fmt.Sprintf("failed to apply patch locally: %s", strings.TrimSpace(string(rejectOutput)))
				}
				if patchSavePath != "" {
					msg += fmt.Sprintf("\nFull patch saved to %s", patchSavePath)
				}
				return sandboxPatchFiles, patchBytes, errors.WrapSentinel(fmt.Errorf("%s", msg), errors.ErrPatch)
			}

			// --reject succeeded fully (all hunks applied despite initial failure)
			if patchSavePath != "" {
				_ = os.Remove(patchSavePath)
			}
		}
	}

	files := sandboxPatchFiles

	if !jsonMode {
		fmt.Fprintf(s.Stdout, "Pulled %d file(s) from sandbox:\n", len(files))
		for _, f := range files {
			fmt.Fprintf(s.Stdout, "  %s\n", f)
		}
	}

	return files, patchBytes, nil
}

func (s Service) syncLocalChangesToSandbox(connection *sandboxConnection, jsonMode bool, isNewSandbox bool) (int, error) {
	// Booting a sandbox or waiting on its lock can take minutes, and under jj
	// every edit in that window rewrites @, so resolve the head now rather than
	// pinning the sandbox to a working copy the user has moved past.
	localHead, err := s.VCSClient.GetHeadCommit()
	if err != nil {
		return 0, errors.Wrap(err, "sandbox push requires a repository with a resolvable working copy")
	}
	if localHead == "" {
		return 0, fmt.Errorf("sandbox push requires a repository with a resolvable working copy")
	}

	s.warnUnresolvedRejectFiles()

	syncStart := time.Now()
	patchBytes := 0
	lfsSkippedCount := 0
	var syncPushErr error
	defer func() {
		props := map[string]any{
			"patch_bytes":       patchBytes,
			"duration_ms":       time.Since(syncStart).Milliseconds(),
			"lfs_skipped_count": lfsSkippedCount,
			"success":           syncPushErr == nil,
		}
		if syncPushErr != nil {
			props["failure_reason"] = sandboxSyncFailureReason(syncPushErr)
		}
		s.recordTelemetry("sandbox.sync_push", props)
	}()

	if err := s.ensureSandboxHasCommit(connection, localHead); err != nil {
		syncPushErr = err
		return patchBytes, syncPushErr
	}

	_, _ = connection.client.ExecuteCommand("__rwx_sandbox_sync_start__")
	head := quoteShellArg(localHead)
	branch := s.VCSClient.GetBranch()
	gitCommand := "GIT_TERMINAL_PROMPT=0 GIT_ASKPASS=/bin/false SSH_ASKPASS=/bin/false git"
	var checkoutCommand string
	if branch == "" {
		checkoutCommand = fmt.Sprintf("%s checkout -f --detach %s >/dev/null 2>&1 && %s reset --hard %s >/dev/null 2>&1", gitCommand, head, gitCommand, head)
	} else {
		checkoutCommand = fmt.Sprintf("%s checkout -f -B %s %s >/dev/null 2>&1 && %s reset --hard %s >/dev/null 2>&1", gitCommand, quoteShellArg(branch), head, gitCommand, head)
	}
	// A forced checkout rewrites every file whose index stat data is stale, even
	// when the content already matches, and file watchers in the sandbox see the
	// new mtimes as a full-tree change. Refresh first; its exit status only
	// reports whether the tree is dirty.
	checkoutCommand = gitCommand + " update-index -q --refresh >/dev/null 2>&1; " + checkoutCommand
	checkoutExitCode, checkoutErr := connection.client.ExecuteCommand(sandboxWorktreeRootCommand(checkoutCommand))
	if checkoutErr != nil {
		checkoutErr = errors.Wrap(checkoutErr, "failed to reset sandbox to local git state")
	} else if checkoutExitCode != 0 {
		checkoutErr = fmt.Errorf("failed to reset sandbox to local git state (exit code %d)", checkoutExitCode)
	}
	if checkoutErr != nil {
		// Prefer the more actionable "missing LFS objects" error, but ignore a
		// failure of the check itself so it can't mask the checkout error.
		lfsMissing, _ := connection.checkSandboxLFSObjects(localHead)
		_, _ = connection.client.ExecuteCommand("__rwx_sandbox_sync_end__")
		if lfsMissing != nil {
			syncPushErr = lfsMissing
			return patchBytes, syncPushErr
		}
		syncPushErr = checkoutErr
		return patchBytes, syncPushErr
	}
	if err := connection.verifySandboxLFSObjects(localHead); err != nil {
		_, _ = connection.client.ExecuteCommand("__rwx_sandbox_sync_end__")
		syncPushErr = err
		return patchBytes, syncPushErr
	}
	// A reused sandbox may still contain untracked files from the previous exec.
	// Remove them before applying local dirty state so every operation starts from
	// the same known baseline. A new sandbox may contain setup-created files, so
	// preserve those on its first operation.
	if !isNewSandbox {
		exitCode, cleanErr := connection.client.ExecuteCommand(sandboxWorktreeRootCommand("git clean -fd >/dev/null 2>&1"))
		if cleanErr != nil {
			_, _ = connection.client.ExecuteCommand("__rwx_sandbox_sync_end__")
			syncPushErr = errors.Wrap(cleanErr, "failed to clean sandbox before sync")
			return patchBytes, syncPushErr
		}
		if exitCode != 0 {
			_, _ = connection.client.ExecuteCommand("__rwx_sandbox_sync_end__")
			syncPushErr = fmt.Errorf("failed to clean sandbox before sync (exit code %d)", exitCode)
			return patchBytes, syncPushErr
		}
	}
	_, _ = connection.client.ExecuteCommand("__rwx_sandbox_sync_end__")

	patches, err := s.VCSClient.GenerateDirtyPatches()
	if err != nil {
		syncPushErr = errors.Wrap(err, "failed to generate dirty patch")
		return patchBytes, syncPushErr
	}

	patchBytes = patches.Size()
	if patches.LFSChangedFiles != nil && patches.LFSChangedFiles.Count > 0 {
		lfsSkippedCount = patches.LFSChangedFiles.Count
		syncPushErr = sandboxLFSChangesError(*patches.LFSChangedFiles)
		return patchBytes, syncPushErr
	}

	if err := connection.removePreAppliedNewFilesFromSandbox(patches); err != nil {
		syncPushErr = err
		return patchBytes, syncPushErr
	}

	if err := connection.applyDirtyPatchesToSandbox(patches); err != nil {
		syncPushErr = err
		return patchBytes, syncPushErr
	}

	if err := connection.snapshotSandboxSyncRef(isNewSandbox, patches.Files); err != nil {
		syncPushErr = err
		return patchBytes, syncPushErr
	}

	return patchBytes, nil
}

func (s Service) warnUnresolvedRejectFiles() {
	cwd, err := os.Getwd()
	if err != nil {
		return
	}
	rejFiles := findAllRejFiles(cwd)
	if len(rejFiles) == 0 {
		return
	}

	fmt.Fprintf(s.Stderr, "Warning: %d unresolved .rej file(s) from a previous pull:\n", len(rejFiles))
	for _, f := range rejFiles {
		rel, _ := filepath.Rel(cwd, f)
		if rel == "" {
			rel = f
		}
		fmt.Fprintf(s.Stderr, "  %s\n", rel)
	}
	fmt.Fprintln(s.Stderr, "These will be synced to the sandbox and may cause issues. Resolve and delete them when possible.")
}

func (s Service) ensureSandboxHasCommit(connection *sandboxConnection, localHead string) error {
	_, _ = connection.client.ExecuteCommand("__rwx_sandbox_sync_start__")
	gitDirExitCode, gitDirErr := connection.client.ExecuteCommand(sandboxWorktreeRootCommand("test -d .git || test -f .git"))
	if gitDirErr != nil {
		_, _ = connection.client.ExecuteCommand("__rwx_sandbox_sync_end__")
		return errors.Wrap(gitDirErr, "failed to check sandbox git directory")
	}
	if gitDirExitCode != 0 {
		_, _ = connection.client.ExecuteCommand("__rwx_sandbox_sync_end__")
		return errors.ErrSandboxNoGitDir
	}

	hasCommit := connection.sandboxHasCommit(localHead)
	if !hasCommit {
		_, _ = connection.client.ExecuteCommand(sandboxWorktreeRootCommand("git fetch --prune origin '+refs/heads/*:refs/remotes/origin/*' >/dev/null 2>&1"))
		hasCommit = connection.sandboxHasCommit(localHead)
	}
	_, _ = connection.client.ExecuteCommand("__rwx_sandbox_sync_end__")

	if hasCommit {
		return nil
	}

	return s.pushLocalHeadToSandbox(connection, localHead)
}

func (s Service) pushLocalHeadToSandbox(connection *sandboxConnection, localHead string) error {
	opts, cleanup, err := sandboxGitPushOptions(localHead, &connection.connectionInfo, connection.transport)
	defer cleanup()
	if err != nil {
		return err
	}

	_, _ = connection.client.ExecuteCommand("__rwx_sandbox_sync_start__")
	pushErr := s.VCSClient.PushRef(opts)
	hasCommit := pushErr == nil && connection.sandboxHasCommit(localHead)
	localShallow := isShallowUpdateRejection(pushErr)
	sandboxMissingHistory := isSandboxMissingHistoryRejection(pushErr)
	sandboxFullDepth := (localShallow || sandboxMissingHistory) && connection.sandboxIsFullDepth()
	_, _ = connection.client.ExecuteCommand("__rwx_sandbox_sync_end__")
	if pushErr != nil {
		if localShallow {
			message := sandboxShallowSyncMessage
			if sandboxFullDepth {
				message = sandboxShallowSyncUnshallowMessage
			}
			return errors.WrapSentinel(errors.New(message), errors.ErrShallowClone)
		}
		// A full-depth sandbox has every object behind its refs, so its
		// shallow clone is not the cause; show git's own error instead.
		if sandboxMissingHistory && !sandboxFullDepth {
			return errors.WrapSentinel(errors.New(sandboxMissingHistoryMessage), errors.ErrShallowClone)
		}
		return errors.Wrap(pushErr, "failed to push git commits to sandbox")
	}
	if !hasCommit {
		return fmt.Errorf("sandbox still does not contain local commit %s after git push", localHead)
	}

	return nil
}

// sandboxShallowSyncMessage coaches the recovery path when a shallow local
// clone causes the sandbox sync push to be rejected. Agents are the primary
// consumer, so it spells out both fixes explicitly.
const sandboxShallowSyncMessage = `your local clone is shallow and its history has diverged from the sandbox, so git refused the sync push (shallow update not allowed).

To recover, either:
  - Unshallow your local clone, then re-run your command:
      git fetch --unshallow
  - Set 'fetch-full-depth: true' on the git/clone task in your sandbox config, then re-provision the sandbox:
      rwx sandbox exec --reset`

// sandboxShallowSyncUnshallowMessage replaces sandboxShallowSyncMessage when
// the sandbox already has full history, so fetch-full-depth would not help.
const sandboxShallowSyncUnshallowMessage = `your local clone is shallow and its history has diverged from the sandbox, so git refused the sync push (shallow update not allowed).

To recover, unshallow your local clone, then re-run your command:
    git fetch --unshallow`

// sandboxIsFullDepth reports whether the sandbox's clone is confirmed to have
// full history, as git/clone leaves it with fetch-full-depth: true. It returns
// false when the check fails, so callers keep suggesting fetch-full-depth.
func (connection *sandboxConnection) sandboxIsFullDepth() bool {
	exitCode, output, err := connection.client.ExecuteCommandWithOutput(sandboxWorktreeRootCommand("git rev-parse --is-shallow-repository"))
	return err == nil && exitCode == 0 && strings.TrimSpace(output) == "false"
}

func isShallowUpdateRejection(err error) bool {
	if err == nil {
		return false
	}
	return strings.Contains(strings.ToLower(err.Error()), "shallow update not allowed")
}

// sandboxMissingHistoryMessage coaches the recovery path when the sandbox's
// own shallow clone lacks history the pushed commit builds on, such as the
// merge base of a local merge with a newer main. git push assumes the receiver
// has everything behind its refs, so it sends deltas against objects the
// sandbox never fetched.
const sandboxMissingHistoryMessage = `the sandbox's git clone is shallow and is missing history your local commits build on, so git could not unpack the sync push. This usually happens after merging or rebasing onto a newer branch.

To recover, set 'fetch-full-depth: true' on the git/clone task in your sandbox config, then re-provision the sandbox:
    rwx sandbox exec --reset`

func isSandboxMissingHistoryRejection(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "unpacker error") ||
		strings.Contains(msg, "unresolved deltas") ||
		strings.Contains(msg, "missing necessary objects")
}

// sandboxSyncFailureReason buckets a sync/patch failure into a stable telemetry
// category (shallow clone, missing git dir, patch apply) so we can see why syncs
// fail without leaking raw repo data.
func sandboxSyncFailureReason(err error) string {
	switch {
	case err == nil:
		return ""
	case errors.Is(err, errors.ErrShallowClone):
		return "shallow_clone"
	case errors.Is(err, errors.ErrSandboxNoGitDir):
		return "no_git_dir"
	case errors.Is(err, errors.ErrPatch):
		return "patch"
	default:
		return "other"
	}
}

func (connection *sandboxConnection) verifySandboxLFSObjects(localHead string) error {
	missing, checkErr := connection.checkSandboxLFSObjects(localHead)
	if checkErr != nil {
		return checkErr
	}
	return missing
}

// checkSandboxLFSObjects separates a detected missing-object problem (missing)
// from a failure to run the check (checkErr), so callers can ignore the latter
// when they already have a more specific error.
func (connection *sandboxConnection) checkSandboxLFSObjects(localHead string) (missing error, checkErr error) {
	exitCode, output, err := connection.client.ExecuteCommandWithOutput(sandboxLFSFsckCommand(localHead))
	if err != nil {
		return nil, errors.Wrap(err, "failed to check sandbox Git LFS objects")
	}
	if exitCode == 0 {
		return nil, nil
	}

	return sandboxLFSFsckError(localHead, output, exitCode), nil
}

func sandboxLFSFsckError(localHead, output string, exitCode int) error {
	output = strings.TrimSpace(output)
	files := sandboxLFSFilesFromFsckOutput(output)
	if len(files) > 0 {
		return fmt.Errorf("%d LFS file(s) changed locally and cannot be synced to the sandbox:\n%s\n\n%s", len(files), indentLines(files), sandboxLFSRecovery)
	}
	if output == "" {
		return fmt.Errorf("LFS file(s) changed locally and cannot be synced to the sandbox for commit %s (git lfs fsck exit code %d).\n\n%s", localHead, exitCode, sandboxLFSRecovery)
	}
	return fmt.Errorf("LFS file(s) changed locally and cannot be synced to the sandbox for commit %s.\n\n%s\n\nGit LFS check output:\n%s", localHead, sandboxLFSRecovery, output)
}

// lfsFsckObjectLineRe matches a per-object `git lfs fsck` line (group 1 is the
// path). Requiring the trailing ` (<oid>)` skips status lines like
// `objects: repair: ...` and keeps paths that contain " (" intact.
var lfsFsckObjectLineRe = regexp.MustCompile(`^objects: [^:]+: (.+?) \([0-9a-fA-F]{40,64}\)`)

func sandboxLFSFilesFromFsckOutput(output string) []string {
	seen := map[string]bool{}
	files := []string{}

	for _, line := range strings.Split(output, "\n") {
		line = strings.TrimSpace(line)
		match := lfsFsckObjectLineRe.FindStringSubmatch(line)
		if match == nil {
			continue
		}

		file := strings.TrimSpace(match[1])
		if file == "" || seen[file] {
			continue
		}

		seen[file] = true
		files = append(files, file)
	}

	return files
}

func indentLines(lines []string) string {
	indented := make([]string, len(lines))
	for i, line := range lines {
		indented[i] = "  " + line
	}
	return strings.Join(indented, "\n")
}

func sandboxLFSFsckCommand(localHead string) string {
	script := fmt.Sprintf("if git lfs version >/dev/null 2>&1; then git lfs fsck --objects %s 2>&1; fi", quoteShellArg(localHead))
	return sandboxWorktreeRootCommand(script)
}

// Resolve git from the task's PATH, which the agent passes through. A login shell
// would let /etc/profile reset PATH, hiding git in images that keep it elsewhere.
func sandboxWorktreeRootCommand(script string) string {
	return "/bin/sh -c " + quoteShellArg("repo_root=$(git rev-parse --show-toplevel) || exit 1; cd \"$repo_root\" || exit 1; "+script)
}

func sandboxGitPushOptions(localHead string, connInfo *api.SandboxConnectionInfo, transport rwxssh.Transport) (vcs.PushRefOptions, func(), error) {
	paths := []string{}
	cleanup := func() {
		for _, path := range paths {
			_ = os.Remove(path)
		}
	}

	host, port, err := net.SplitHostPort(connInfo.Address)
	if err != nil {
		return vcs.PushRefOptions{}, cleanup, errors.Wrap(err, "unable to parse sandbox SSH address")
	}

	alias := fmt.Sprintf("rwx-sandbox-%d-%d", os.Getpid(), time.Now().UnixNano())

	keyFile, err := os.CreateTemp("", "rwx-sandbox-key-*")
	if err != nil {
		return vcs.PushRefOptions{}, cleanup, err
	}
	keyPath := keyFile.Name()
	paths = append(paths, keyPath)
	if err := keyFile.Close(); err != nil {
		return vcs.PushRefOptions{}, cleanup, err
	}
	if err := os.WriteFile(keyPath, []byte(connInfo.PrivateUserKey), 0o600); err != nil {
		return vcs.PushRefOptions{}, cleanup, err
	}

	knownHostsFile, err := os.CreateTemp("", "rwx-sandbox-known-hosts-*")
	if err != nil {
		return vcs.PushRefOptions{}, cleanup, err
	}
	knownHostsPath := knownHostsFile.Name()
	paths = append(paths, knownHostsPath)
	if err := knownHostsFile.Close(); err != nil {
		return vcs.PushRefOptions{}, cleanup, err
	}
	knownHosts := fmt.Sprintf("%s %s\n", alias, strings.TrimSpace(connInfo.PublicHostKey))
	if err := os.WriteFile(knownHostsPath, []byte(knownHosts), 0o600); err != nil {
		return vcs.PushRefOptions{}, cleanup, err
	}

	sshArgs := []string{
		"ssh",
		"-F", "/dev/null",
		"-i", keyPath,
		"-o", "BatchMode=yes",
		"-o", "IdentitiesOnly=yes",
		"-o", "StrictHostKeyChecking=yes",
		"-o", "UserKnownHostsFile=" + knownHostsPath,
		"-o", "HostKeyAlias=" + alias,
		"-o", "HostName=" + host,
		"-p", port,
	}
	transportArgs, transportEnv, err := transport.OpenSSHOptions()
	if err != nil {
		return vcs.PushRefOptions{}, cleanup, err
	}

	sshArgs = append(sshArgs, transportArgs...)
	sshCommand := shellescape.QuoteCommand(sshArgs)

	return vcs.PushRefOptions{
		Remote:  fmt.Sprintf("%s@%s:.", rwxCLISSHUser, alias),
		Refspec: fmt.Sprintf("+%s:%s", localHead, sandboxPushRef),
		Env:     append([]string{"GIT_SSH_COMMAND=" + sshCommand, "GIT_LFS_SKIP_PUSH=1"}, transportEnv...),
	}, cleanup, nil
}

func (connection *sandboxConnection) sandboxHasCommit(sha string) bool {
	exitCode, err := connection.client.ExecuteCommand(sandboxWorktreeRootCommand(fmt.Sprintf("git cat-file -e %s^{commit} >/dev/null 2>&1", quoteShellArg(sha))))
	return err == nil && exitCode == 0
}

func (connection *sandboxConnection) applyDirtyPatchesToSandbox(patches vcs.DirtyPatches) error {
	if len(patches.Staged) > 0 {
		if err := connection.applyPatchToSandbox("git apply --index --allow-empty -", patches.Staged); err != nil {
			return err
		}
	}

	if len(patches.Unstaged) > 0 {
		if err := connection.applyPatchToSandbox("git apply --allow-empty -", patches.Unstaged); err != nil {
			return err
		}
	}

	return nil
}

func (connection *sandboxConnection) removePreAppliedNewFilesFromSandbox(patches vcs.DirtyPatches) error {
	paths := newFilePathsForDirtyPatches(patches)
	if len(paths) == 0 {
		return nil
	}

	quoted := make([]string, len(paths))
	for i, path := range paths {
		quoted[i] = quoteShellArg(path)
	}
	// -x: the pre-applied file the patch re-creates may be gitignored, which a plain git clean skips.
	script := fmt.Sprintf("git clean -fdx -- %s >/dev/null 2>&1", strings.Join(quoted, " "))

	_, _ = connection.client.ExecuteCommand("__rwx_sandbox_sync_start__")
	exitCode, err := connection.client.ExecuteCommand(sandboxWorktreeRootCommand(script))
	_, _ = connection.client.ExecuteCommand("__rwx_sandbox_sync_end__")
	if err != nil {
		return errors.Wrap(err, "failed to prepare new sandbox files for sync")
	}
	if exitCode != 0 {
		return fmt.Errorf("failed to prepare new sandbox files for sync (exit code %d)", exitCode)
	}
	return nil
}

func (connection *sandboxConnection) applyPatchToSandbox(command string, patch []byte) error {
	_, _ = connection.client.ExecuteCommand("__rwx_sandbox_sync_start__")
	exitCode, output, err := connection.client.ExecuteCommandWithStdinAndCombinedOutput(sandboxWorktreeRootCommand(command), bytes.NewReader(patch))
	_, _ = connection.client.ExecuteCommand("__rwx_sandbox_sync_end__")
	if err != nil {
		return errors.WrapSentinel(errors.Wrap(err, "failed to apply patch on sandbox"), errors.ErrPatch)
	}
	if exitCode == 127 {
		return fmt.Errorf("git is not installed in the sandbox. Add a task that installs git before the sandbox task")
	}
	if exitCode != 0 {
		errMsg := strings.TrimSpace(output)
		if errMsg != "" {
			return errors.WrapSentinel(fmt.Errorf("failed to sync changes to sandbox: git apply failed: %s", errMsg), errors.ErrPatch)
		}
		return errors.WrapSentinel(fmt.Errorf("failed to sync changes to sandbox: git apply failed with exit code %d", exitCode), errors.ErrPatch)
	}
	return nil
}

// snapshotSandboxSyncRef records the baseline a later pull diffs against. A
// reused sandbox already matches local state. A new sandbox may hold files its
// setup tasks created, so only the local dirty paths are staged; with none,
// which is always the case under jj, the baseline is the checked-out tree.
func (connection *sandboxConnection) snapshotSandboxSyncRef(isNewSandbox bool, localPaths []string) error {
	stage := "git add -A && "
	if isNewSandbox {
		stage = ""
		if len(localPaths) > 0 {
			quoted := make([]string, len(localPaths))
			for i, path := range localPaths {
				quoted[i] = quoteShellArg(path)
			}
			stage = "git update-index --add --remove -- " + strings.Join(quoted, " ") + " && "
		}
	}

	script := `index_tree=$(git write-tree) || exit 1; git update-ref -d refs/rwx-sync 2>/dev/null || true; `
	script += stage
	script += `git -c user.name=rwx -c user.email=rwx -c core.hooksPath=/dev/null commit --allow-empty --no-verify -m rwx-sync >/dev/null 2>&1 && git update-ref refs/rwx-sync HEAD && git reset --mixed HEAD~1 >/dev/null 2>&1 && git read-tree -m "$index_tree"`

	_, _ = connection.client.ExecuteCommand("__rwx_sandbox_sync_start__")
	exitCode, err := connection.client.ExecuteCommand(sandboxWorktreeRootCommand(script))
	_, _ = connection.client.ExecuteCommand("__rwx_sandbox_sync_end__")
	if err != nil {
		return errors.Wrap(err, "failed to create sync snapshot ref")
	}
	if exitCode != 0 {
		return fmt.Errorf("failed to create sync snapshot ref (exit code %d)", exitCode)
	}
	return nil
}

func newFilePathsForDirtyPatches(patches vcs.DirtyPatches) []string {
	if len(patches.NewFiles) > 0 {
		return patches.NewFiles
	}

	seen := map[string]bool{}
	var paths []string
	for _, path := range append(parseNewFilePaths(patches.Staged), parseNewFilePaths(patches.Unstaged)...) {
		if path == "" || seen[path] {
			continue
		}
		seen[path] = true
		paths = append(paths, path)
	}
	return paths
}

func quoteShellArg(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "'\\''") + "'"
}

func splitNULStrings(output string) []string {
	if output == "" {
		return []string{}
	}

	parts := strings.Split(output, "\x00")
	values := make([]string, 0, len(parts))
	for _, part := range parts {
		if part == "" {
			continue
		}
		values = append(values, part)
	}
	return values
}

// parsePatchFiles extracts file paths from a git patch
func parsePatchFiles(patch string) []string {
	var files []string
	for _, line := range strings.Split(patch, "\n") {
		if strings.HasPrefix(line, "diff --git") {
			// Format: diff --git a/path b/path
			parts := strings.Split(line, " ")
			if len(parts) >= 4 {
				file := strings.TrimPrefix(parts[3], "b/")
				files = append(files, file)
			}
		}
	}
	return files
}

// parseNewFilePaths returns the b/ paths from each diff block that has a
// `new file mode` header — i.e. additions only, not modifications or deletions.
func parseNewFilePaths(patch []byte) []string {
	var paths []string
	var current string
	for _, line := range strings.Split(string(patch), "\n") {
		if strings.HasPrefix(line, "diff --git") {
			current = ""
			parts := strings.Split(line, " ")
			if len(parts) >= 4 {
				current = strings.TrimPrefix(parts[3], "b/")
			}
		} else if strings.HasPrefix(line, "new file mode") && current != "" {
			paths = append(paths, current)
			current = ""
		}
	}
	return paths
}

// saveRejectedPatch writes the patch to .rwx/sandboxes/patch-rejected.diff for manual inspection.
func saveRejectedPatch(patch []byte) string {
	rwxDir, err := findRwxDirectoryPath("")
	if err != nil || rwxDir == "" {
		return ""
	}

	dir := filepath.Join(rwxDir, "sandboxes")
	if err := os.MkdirAll(dir, 0755); err != nil {
		return ""
	}

	path := filepath.Join(dir, "patch-rejected.diff")
	if err := os.WriteFile(path, patch, 0644); err != nil {
		return ""
	}

	return path
}

// findRejFiles checks which files from the patch have corresponding .rej files.
func findRejFiles(cwd string, patchFiles []string) []string {
	var rejFiles []string
	for _, f := range patchFiles {
		rejPath := filepath.Join(cwd, f+".rej")
		if _, err := os.Stat(rejPath); err == nil {
			rejFiles = append(rejFiles, f)
		}
	}
	return rejFiles
}

// findAllRejFiles walks the working directory looking for .rej files.
func findAllRejFiles(cwd string) []string {
	var rejFiles []string
	_ = filepath.WalkDir(cwd, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() && (d.Name() == ".git" || d.Name() == "node_modules" || d.Name() == "vendor") {
			return filepath.SkipDir
		}
		if !d.IsDir() && strings.HasSuffix(d.Name(), ".rej") {
			rejFiles = append(rejFiles, path)
		}
		return nil
	})
	return rejFiles
}

// sandboxRunURL returns the run URL from the session if available.
// Returns empty string when no server-provided URL is stored, since
// client-constructed URLs lack the org slug and would 404.
func (s Service) sandboxRunURL(session *SandboxSession) string {
	if session != nil && session.RunURL != "" {
		return session.RunURL
	}
	return ""
}

// lockSandboxStorageWithInfo acquires the sandbox storage file lock, showing
// a spinner to the user when another process already holds it.
func (s Service) lockSandboxStorageWithInfo(jsonMode bool) (*SandboxStorageLock, error) {
	lock, err := TryLockSandboxStorage()
	if err == nil {
		return lock, nil
	}

	// Lock is contended — show info while we wait for it
	var stopSpinner func()
	if !jsonMode {
		stopSpinner = Spin("Waiting for another sandbox operation to complete...", s.StderrIsTTY, s.Stderr)
	}

	lock, err = LockSandboxStorage()

	if stopSpinner != nil {
		stopSpinner()
	}

	if err != nil {
		return nil, err
	}

	return lock, nil
}

func (s Service) saveSandboxStorageWithTelemetry(storage *SandboxStorage, reason string, lockWaitMs, loadMs int64, resolution *sandboxResolutionMetrics, skipUnchanged bool) error {
	if skipUnchanged && !storage.HasChanges() {
		if resolution != nil {
			resolution.storageSaveSkipped = true
		}
		s.recordTelemetry("sandbox.storage", map[string]any{
			"status":       "skipped",
			"reason":       "unchanged",
			"saved":        false,
			"lock_wait_ms": lockWaitMs,
			"load_ms":      loadMs,
		})
		return nil
	}

	if storage.HasMigration() && reason == "unchanged" {
		reason = "migration"
	}
	if resolution != nil {
		resolution.storageSaveCount++
	}
	metrics, err := storage.SaveWithMetrics()
	status := "succeeded"
	if err != nil {
		status = "failed"
	}
	s.recordTelemetry("sandbox.storage", map[string]any{
		"status":          status,
		"reason":          reason,
		"saved":           true,
		"lock_wait_ms":    lockWaitMs,
		"load_ms":         loadMs,
		"duration_ms":     metrics.DurationMs,
		"setup_ms":        metrics.SetupMs,
		"encode_write_ms": metrics.EncodeWriteMs,
		"sync_ms":         metrics.SyncMs,
		"close_ms":        metrics.CloseMs,
		"rename_ms":       metrics.RenameMs,
	})
	return err
}

// Helper methods

func (s Service) waitForSandboxReadyWithToken(runID, scopedToken string, jsonMode bool, resolution *sandboxResolutionMetrics) (*api.SandboxConnectionInfo, error) {
	// Check once before showing spinner - sandbox may already be ready
	var connInfo api.SandboxConnectionInfo
	var err error
	if resolution == nil {
		connInfo, err = s.APIClient.GetSandboxConnectionInfo(runID, scopedToken)
	} else {
		connInfo, err = resolution.getConnectionInfo(s.APIClient, runID, scopedToken)
	}
	if err != nil {
		return nil, errors.Wrap(err, "unable to get sandbox connection info")
	}

	if connInfo.Sandboxable {
		return &connInfo, nil
	}

	if connInfo.Polling.Completed || connInfo.FailureReason != "" {
		return nil, s.sandboxCompletedError(runID, connInfo)
	}

	// Sandbox not ready yet - start spinner and poll
	var stopSpinner func()
	if !jsonMode {
		stopSpinner = Spin("Waiting for sandbox to be ready...", s.StdoutIsTTY, s.Stdout)
		defer stopSpinner()
	}

	for {
		// Use backoff from server, or default to 2 seconds
		backoffMs := 2000
		if connInfo.Polling.BackoffMs != nil {
			backoffMs = *connInfo.Polling.BackoffMs
		}
		time.Sleep(time.Duration(backoffMs) * time.Millisecond)

		if resolution == nil {
			connInfo, err = s.APIClient.GetSandboxConnectionInfo(runID, scopedToken)
		} else {
			connInfo, err = resolution.getConnectionInfo(s.APIClient, runID, scopedToken)
		}
		if err != nil {
			return nil, errors.Wrap(err, "unable to get sandbox connection info")
		}

		if connInfo.Sandboxable {
			return &connInfo, nil
		}

		if connInfo.Polling.Completed || connInfo.FailureReason != "" {
			return nil, s.sandboxCompletedError(runID, connInfo)
		}
	}
}

// sandboxCompletedError prints the error header to stderr, then the failing
// run's prompt to stdout (so they appear in a sensible order under combined
// output), and returns a handled error so main.go doesn't re-print the header.
// The returned error still carries ErrSandboxSetupFailure for telemetry
// classification.
func (s Service) sandboxCompletedError(runID string, connInfo api.SandboxConnectionInfo) error {
	var msg error
	switch connInfo.FailureReason {
	case "timed_out":
		msg = fmt.Errorf("Sandbox run '%s' timed out before becoming ready", runID)
	case "cancelled":
		msg = fmt.Errorf("Sandbox run '%s' was cancelled before becoming ready", runID)
	case "failed":
		msg = fmt.Errorf("Sandbox run '%s' failed before becoming ready", runID)
	default:
		msg = fmt.Errorf("Sandbox run '%s' completed before becoming ready", runID)
	}

	fmt.Fprintf(s.Stderr, "Error: %s\n", msg)
	s.printSandboxRunPrompt(runID)

	return errors.WrapSentinel(errors.WrapSentinel(msg, HandledError), errors.ErrSandboxSetupFailure)
}

// printSandboxRunPrompt fetches and prints the run prompt to stdout.
// Polls /status first to ensure results are indexed before fetching the prompt.
// Best-effort: silently skipped if unavailable.
func (s Service) printSandboxRunPrompt(runID string) {
	_, _ = s.GetRunStatus(GetRunStatusConfig{
		RunID: runID,
		Wait:  true,
		Json:  true,
	})
	if prompt, err := s.APIClient.GetRunPrompt(runID); err == nil && prompt != "" {
		fmt.Fprintf(s.Stdout, "\n%s", prompt)
	}
}

// SandboxTitle constructs a descriptive title for sandbox runs using the
// project directory name, branch, and config file (if non-default).
func SandboxTitle(cwd, branch, configFile string) string {
	project := filepath.Base(cwd)

	displayBranch := branch
	if sha := DetachedShortSHA(branch); sha != "" {
		displayBranch = fmt.Sprintf("detached %s", sha)
	} else if branch == "" || branch == "detached" {
		displayBranch = "detached"
	}

	title := fmt.Sprintf("Sandbox: %s (%s)", project, displayBranch)

	// Include config file if it's not the default
	if configFile != "" && configFile != ".rwx/sandbox.yml" {
		title = fmt.Sprintf("%s [%s]", title, configFile)
	}

	return title
}
