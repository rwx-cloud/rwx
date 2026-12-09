package cli_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rwx-cloud/rwx/internal/api"
	"github.com/rwx-cloud/rwx/internal/cli"
	"github.com/rwx-cloud/rwx/internal/errors"
	rwxssh "github.com/rwx-cloud/rwx/internal/ssh"
	"github.com/rwx-cloud/rwx/internal/vcs"
	"github.com/rwx-cloud/rwx/internal/vcs/vcstypes"
	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/ssh"
)

const (
	sandboxPrivateTestKey = `-----BEGIN OPENSSH PRIVATE KEY-----
b3BlbnNzaC1rZXktdjEAAAAABG5vbmUAAAAEbm9uZQAAAAAAAAABAAAAMwAAAAtzc2gtZW
QyNTUxOQAAACDiyT6ht8Z2XBEJpLR4/xmNouq5KDdn5G++cUcTH4EhzwAAAJhIWxlBSFsZ
QQAAAAtzc2gtZWQyNTUxOQAAACDiyT6ht8Z2XBEJpLR4/xmNouq5KDdn5G++cUcTH4Ehzw
AAAEC6442PQKevgYgeT0SIu9zwlnEMl6MF59ZgM+i0ByMv4eLJPqG3xnZcEQmktHj/GY2i
6rkoN2fkb75xRxMfgSHPAAAAEG1pbnQgQ0xJIHRlc3RpbmcBAgMEBQ==
-----END OPENSSH PRIVATE KEY-----`
	sandboxPublicTestKey = `ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIOLJPqG3xnZcEQmktHj/GY2i6rkoN2fkb75xRxMfgSHP rwx CLI testing`
)

// netTimeoutError implements net.Error with Timeout() returning true,
// simulating a dial timeout caused by a firewall blocking the port.
type netTimeoutError struct {
	msg string
}

func (e *netTimeoutError) Error() string   { return e.msg }
func (e *netTimeoutError) Timeout() bool   { return true }
func (e *netTimeoutError) Temporary() bool { return false }

func TestService_CheckExistingSandbox_DoesNotCloseInactiveTunnels(t *testing.T) {
	setup := setupTest(t)
	configFile := setup.absConfig(".rwx/sandbox.yml")
	seedSandboxStorageMulti(t, setup.tmp, map[string]cli.SandboxSession{
		"detached:" + configFile: {
			RunID:      "run-inactive",
			ConfigFile: configFile,
		},
	})
	setup.mockAPI.MockGetSandboxConnectionInfo = func(runID, scopedToken string) (api.SandboxConnectionInfo, error) {
		return api.SandboxConnectionInfo{Polling: api.PollingResult{Completed: true}}, nil
	}
	tunnelCleanupCalled := false
	setup.mockTunnel.MockCloseAll = func(runID, stateDirectory string) error {
		tunnelCleanupCalled = true
		return nil
	}

	result, err := setup.service.CheckExistingSandbox(configFile)

	require.NoError(t, err)
	require.True(t, result.Exists)
	require.False(t, result.Active)
	require.False(t, tunnelCleanupCalled, "read-only status checks must not close tunnels")
	storage, err := cli.LoadSandboxStorage()
	require.NoError(t, err)
	_, _, found := storage.FindByRunID("run-inactive")
	require.True(t, found, "read-only status checks must not prune sessions")
}

func TestService_ListSandboxes(t *testing.T) {
	t.Run("returns list without error", func(t *testing.T) {
		setup := setupTest(t)

		setup.mockAPI.MockListSandboxRuns = func() (*api.ListSandboxRunsResult, error) {
			return &api.ListSandboxRunsResult{Runs: []api.RunSummary{}}, nil
		}

		result, err := setup.service.ListSandboxes(cli.ListSandboxesConfig{
			Json: true,
		})

		require.NoError(t, err)
		require.NotNil(t, result)
		require.NotNil(t, result.Sandboxes)
	})
}

func requireCommandWrappedBySyncMarkers(t *testing.T, commands []string, commandIndex int) {
	t.Helper()

	startIndex := -1
	for i := commandIndex - 1; i >= 0; i-- {
		if commands[i] == "__rwx_sandbox_sync_start__" {
			startIndex = i
			break
		}
		if commands[i] == "__rwx_sandbox_sync_end__" {
			break
		}
	}
	require.NotEqual(t, -1, startIndex, "command %q should be preceded by a sync start marker", commands[commandIndex])

	endIndex := -1
	for i := commandIndex + 1; i < len(commands); i++ {
		if commands[i] == "__rwx_sandbox_sync_end__" {
			endIndex = i
			break
		}
		if commands[i] == "__rwx_sandbox_sync_start__" {
			break
		}
	}
	require.NotEqual(t, -1, endIndex, "command %q should be followed by a sync end marker", commands[commandIndex])
}

func isSandboxPullDiffCommand(cmd string) bool {
	return strings.Contains(cmd, " diff ") && strings.Contains(cmd, "refs/rwx-sync")
}

func requireSandboxWorktreeRootCommand(t *testing.T, cmd string, operation string) {
	t.Helper()
	require.True(t, strings.HasPrefix(cmd, "/bin/sh -c "), "command %q should not run in a login shell", cmd)
	require.Contains(t, cmd, "repo_root=$(git rev-parse --show-toplevel)")
	require.Contains(t, cmd, "cd \"$repo_root\"")
	require.Contains(t, cmd, operation)
}

func sandboxCommandIndex(commands []string, operation string) int {
	return slices.IndexFunc(commands, func(cmd string) bool {
		return strings.Contains(cmd, operation)
	})
}

func TestService_LockWaitOutput(t *testing.T) {
	t.Run("no output when lock is uncontended", func(t *testing.T) {
		setup := setupTest(t)

		setup.mockAPI.MockListSandboxRuns = func() (*api.ListSandboxRunsResult, error) {
			return &api.ListSandboxRunsResult{Runs: []api.RunSummary{}}, nil
		}

		_, err := setup.service.ListSandboxes(cli.ListSandboxesConfig{Json: false})
		require.NoError(t, err)
		require.Empty(t, setup.mockStderr.String(), "expected no stderr output when lock is uncontended")
	})

	t.Run("shows waiting message when lock is contended", func(t *testing.T) {
		setup := setupTest(t)

		setup.mockAPI.MockListSandboxRuns = func() (*api.ListSandboxRunsResult, error) {
			return &api.ListSandboxRunsResult{Runs: []api.RunSummary{}}, nil
		}

		// Hold the lock to force contention
		lock, err := cli.LockSandboxStorage()
		require.NoError(t, err)

		done := make(chan struct{})
		go func() {
			defer close(done)
			_, _ = setup.service.ListSandboxes(cli.ListSandboxesConfig{Json: false})
		}()

		// Wait for the spinner message to appear, with a timeout
		deadline := time.After(5 * time.Second)
		for {
			if strings.Contains(setup.mockStderr.String(), "Waiting for another sandbox operation") {
				break
			}
			select {
			case <-deadline:
				t.Fatal("timed out waiting for spinner message to appear on stderr")
			default:
				runtime.Gosched()
			}
		}

		cli.UnlockSandboxStorage(lock)
		<-done

		require.Contains(t, setup.mockStderr.String(), "Waiting for another sandbox operation to complete...")
	})

	t.Run("suppresses waiting message in json mode", func(t *testing.T) {
		setup := setupTest(t)

		setup.mockAPI.MockListSandboxRuns = func() (*api.ListSandboxRunsResult, error) {
			return &api.ListSandboxRunsResult{Runs: []api.RunSummary{}}, nil
		}

		// Hold the lock to force contention
		lock, err := cli.LockSandboxStorage()
		require.NoError(t, err)

		done := make(chan struct{})
		go func() {
			defer close(done)
			_, _ = setup.service.ListSandboxes(cli.ListSandboxesConfig{Json: true})
		}()

		// Let the goroutine reach the blocking Lock() call, then release
		time.Sleep(100 * time.Millisecond)
		cli.UnlockSandboxStorage(lock)
		<-done

		require.Empty(t, setup.mockStderr.String(), "expected no stderr output in json mode")
	})
}

func TestService_ListSandboxes_BulkAPI(t *testing.T) {
	t.Run("uses bulk API to determine active sandboxes", func(t *testing.T) {
		setup := setupTest(t)
		seedSandboxStorageMulti(t, setup.tmp, map[string]cli.SandboxSession{
			"main:" + setup.absConfig(".rwx/sandbox.yml"): {
				RunID:       "run-active",
				ConfigFile:  setup.absConfig(".rwx/sandbox.yml"),
				ScopedToken: "token-active",
			},
			"main:" + setup.absConfig(".rwx/other.yml"): {
				RunID:       "run-expired",
				ConfigFile:  setup.absConfig(".rwx/other.yml"),
				ScopedToken: "token-expired",
			},
		})

		setup.mockAPI.MockListSandboxRuns = func() (*api.ListSandboxRunsResult, error) {
			return &api.ListSandboxRunsResult{
				Runs: []api.RunSummary{
					{ID: "run-active", RunURL: "https://cloud.rwx.com/runs/run-active"},
				},
			}, nil
		}

		// Fallback check confirms the expired run is gone
		setup.mockAPI.MockGetSandboxConnectionInfo = func(runID, scopedToken string) (api.SandboxConnectionInfo, error) {
			if runID == "run-expired" {
				return api.SandboxConnectionInfo{}, errors.ErrGone
			}
			return api.SandboxConnectionInfo{}, nil
		}

		result, err := setup.service.ListSandboxes(cli.ListSandboxesConfig{Json: true})

		require.NoError(t, err)
		require.Len(t, result.Sandboxes, 1)
		require.Equal(t, "run-active", result.Sandboxes[0].RunID)
		require.Equal(t, "active", result.Sandboxes[0].Status)

		// Verify expired was pruned from storage
		storage, err := cli.LoadSandboxStorage()
		require.NoError(t, err)
		require.Len(t, storage.Sandboxes, 1)
		_, exists := storage.Sandboxes["main:"+setup.absConfig(".rwx/sandbox.yml")]
		require.True(t, exists)
	})

	t.Run("merges remote-only runs into local storage", func(t *testing.T) {
		setup := setupTest(t)
		seedSandboxStorageMulti(t, setup.tmp, map[string]cli.SandboxSession{
			"main:" + setup.absConfig(".rwx/sandbox.yml"): {
				RunID:       "run-local",
				ConfigFile:  setup.absConfig(".rwx/sandbox.yml"),
				ScopedToken: "token-local",
			},
		})

		remoteCliState := cli.EncodeCliState("develop", setup.absConfig(".rwx/sandbox.yml"))
		setup.mockAPI.MockListSandboxRuns = func() (*api.ListSandboxRunsResult, error) {
			return &api.ListSandboxRunsResult{
				Runs: []api.RunSummary{
					{ID: "run-local", RunURL: "https://cloud.rwx.com/runs/run-local"},
					{ID: "run-remote", RunURL: "https://cloud.rwx.com/runs/run-remote", CliState: &remoteCliState},
				},
			}, nil
		}

		result, err := setup.service.ListSandboxes(cli.ListSandboxesConfig{Json: true})

		require.NoError(t, err)
		require.Len(t, result.Sandboxes, 2)

		runIDs := make([]string, len(result.Sandboxes))
		for i, sb := range result.Sandboxes {
			runIDs[i] = sb.RunID
		}
		require.ElementsMatch(t, []string{"run-local", "run-remote"}, runIDs)

		// Verify remote run was saved to storage
		storage, err := cli.LoadSandboxStorage()
		require.NoError(t, err)
		require.Len(t, storage.Sandboxes, 2)
		session, found := storage.GetSession("develop", setup.absConfig(".rwx/sandbox.yml"))
		require.True(t, found)
		require.Equal(t, "run-remote", session.RunID)
		require.Equal(t, "https://cloud.rwx.com/runs/run-remote", session.RunURL)
	})

	t.Run("skips remote runs without cli_state", func(t *testing.T) {
		setup := setupTest(t)
		seedSandboxStorageMulti(t, setup.tmp, map[string]cli.SandboxSession{})

		setup.mockAPI.MockListSandboxRuns = func() (*api.ListSandboxRunsResult, error) {
			return &api.ListSandboxRunsResult{
				Runs: []api.RunSummary{
					{ID: "run-no-state", RunURL: "https://cloud.rwx.com/runs/run-no-state"},
				},
			}, nil
		}

		result, err := setup.service.ListSandboxes(cli.ListSandboxesConfig{Json: true})

		require.NoError(t, err)
		require.Empty(t, result.Sandboxes)
	})

	t.Run("does not overwrite existing local session with remote run", func(t *testing.T) {
		setup := setupTest(t)
		seedSandboxStorageMulti(t, setup.tmp, map[string]cli.SandboxSession{
			"main:" + setup.absConfig(".rwx/sandbox.yml"): {
				RunID:       "run-local",
				ConfigFile:  setup.absConfig(".rwx/sandbox.yml"),
				ScopedToken: "my-scoped-token",
			},
		})

		// Remote has a run with cli_state pointing to the same key but different run ID
		remoteCliState := cli.EncodeCliState("main", setup.absConfig(".rwx/sandbox.yml"))
		setup.mockAPI.MockListSandboxRuns = func() (*api.ListSandboxRunsResult, error) {
			return &api.ListSandboxRunsResult{
				Runs: []api.RunSummary{
					{ID: "run-local", RunURL: "https://cloud.rwx.com/runs/run-local"},
					{ID: "run-remote-new", RunURL: "https://cloud.rwx.com/runs/run-remote-new", CliState: &remoteCliState},
				},
			}, nil
		}

		result, err := setup.service.ListSandboxes(cli.ListSandboxesConfig{Json: true})
		require.NoError(t, err)

		// Local session key is occupied by run-local, so run-remote-new should NOT overwrite it
		require.Len(t, result.Sandboxes, 1)
		require.Equal(t, "run-local", result.Sandboxes[0].RunID)

		// Verify the scoped token was preserved
		storage, err := cli.LoadSandboxStorage()
		require.NoError(t, err)
		session, found := storage.GetSession("main", setup.absConfig(".rwx/sandbox.yml"))
		require.True(t, found)
		require.Equal(t, "run-local", session.RunID)
		require.Equal(t, "my-scoped-token", session.ScopedToken)
	})
}

func TestService_ListSandboxes_PrunesExpired(t *testing.T) {
	t.Run("removes expired sandboxes from storage and results", func(t *testing.T) {
		setup := setupTest(t)
		seedSandboxStorageMulti(t, setup.tmp, map[string]cli.SandboxSession{
			"main:" + setup.absConfig(".rwx/sandbox.yml"): {
				RunID:       "run-active",
				ConfigFile:  setup.absConfig(".rwx/sandbox.yml"),
				ScopedToken: "token-active",
			},
			"main:" + setup.absConfig(".rwx/other.yml"): {
				RunID:       "run-expired",
				ConfigFile:  setup.absConfig(".rwx/other.yml"),
				ScopedToken: "token-expired",
			},
		})

		// Bulk API only returns the active run
		setup.mockAPI.MockListSandboxRuns = func() (*api.ListSandboxRunsResult, error) {
			return &api.ListSandboxRunsResult{
				Runs: []api.RunSummary{
					{ID: "run-active", RunURL: "https://cloud.rwx.com/runs/run-active"},
				},
			}, nil
		}

		// Fallback check confirms expired run is gone
		setup.mockAPI.MockGetSandboxConnectionInfo = func(runID, scopedToken string) (api.SandboxConnectionInfo, error) {
			if runID == "run-expired" {
				return api.SandboxConnectionInfo{}, errors.ErrGone
			}
			return api.SandboxConnectionInfo{}, nil
		}
		var closedRunIDs []string
		setup.mockTunnel.MockCloseAll = func(runID, stateDirectory string) error {
			closedRunIDs = append(closedRunIDs, runID)
			storage, err := cli.LoadSandboxStorage()
			require.NoError(t, err)
			_, _, found := storage.FindByRunID(runID)
			require.True(t, found, "tunnels should close before the expired session is pruned")
			return nil
		}

		result, err := setup.service.ListSandboxes(cli.ListSandboxesConfig{
			Json: true,
		})

		require.NoError(t, err)
		require.Len(t, result.Sandboxes, 1)
		require.Equal(t, "run-active", result.Sandboxes[0].RunID)
		require.Equal(t, "active", result.Sandboxes[0].Status)
		require.Equal(t, []string{"run-expired"}, closedRunIDs)

		// Verify storage was pruned
		storage, err := cli.LoadSandboxStorage()
		require.NoError(t, err)
		require.Len(t, storage.Sandboxes, 1)
		_, exists := storage.Sandboxes["main:"+setup.absConfig(".rwx/sandbox.yml")]
		require.True(t, exists)
	})

	t.Run("removes all local sandboxes not in API response when confirmed expired", func(t *testing.T) {
		setup := setupTest(t)
		seedSandboxStorageMulti(t, setup.tmp, map[string]cli.SandboxSession{
			"main:" + setup.absConfig(".rwx/active.yml"): {
				RunID:       "run-active",
				ConfigFile:  setup.absConfig(".rwx/active.yml"),
				ScopedToken: "token-active",
			},
			"main:" + setup.absConfig(".rwx/notfound.yml"): {
				RunID:       "run-notfound",
				ConfigFile:  setup.absConfig(".rwx/notfound.yml"),
				ScopedToken: "token-notfound",
			},
			"main:" + setup.absConfig(".rwx/gone.yml"): {
				RunID:       "run-gone",
				ConfigFile:  setup.absConfig(".rwx/gone.yml"),
				ScopedToken: "token-gone",
			},
		})

		// Only run-active is returned by the API
		setup.mockAPI.MockListSandboxRuns = func() (*api.ListSandboxRunsResult, error) {
			return &api.ListSandboxRunsResult{
				Runs: []api.RunSummary{
					{ID: "run-active", RunURL: "https://cloud.rwx.com/runs/run-active"},
				},
			}, nil
		}

		// Fallback checks confirm both missing runs are gone
		setup.mockAPI.MockGetSandboxConnectionInfo = func(runID, scopedToken string) (api.SandboxConnectionInfo, error) {
			switch runID {
			case "run-notfound":
				return api.SandboxConnectionInfo{}, errors.ErrNotFound
			case "run-gone":
				return api.SandboxConnectionInfo{}, errors.ErrGone
			}
			return api.SandboxConnectionInfo{}, nil
		}

		result, err := setup.service.ListSandboxes(cli.ListSandboxesConfig{
			Json: true,
		})

		require.NoError(t, err)
		require.Len(t, result.Sandboxes, 1)
		require.Equal(t, "run-active", result.Sandboxes[0].RunID)

		storage, err := cli.LoadSandboxStorage()
		require.NoError(t, err)
		require.Len(t, storage.Sandboxes, 1)
	})

	t.Run("keeps initializing sandbox not yet in bulk API response", func(t *testing.T) {
		setup := setupTest(t)
		seedSandboxStorageMulti(t, setup.tmp, map[string]cli.SandboxSession{
			"main:" + setup.absConfig(".rwx/sandbox.yml"): {
				RunID:       "run-initializing",
				ConfigFile:  setup.absConfig(".rwx/sandbox.yml"),
				ScopedToken: "token-init",
			},
		})

		// Bulk API does not return the initializing run
		setup.mockAPI.MockListSandboxRuns = func() (*api.ListSandboxRunsResult, error) {
			return &api.ListSandboxRunsResult{Runs: []api.RunSummary{}}, nil
		}

		// Fallback check shows the run is still alive
		setup.mockAPI.MockGetSandboxConnectionInfo = func(runID, scopedToken string) (api.SandboxConnectionInfo, error) {
			return api.SandboxConnectionInfo{
				Polling: api.PollingResult{Completed: false},
			}, nil
		}

		result, err := setup.service.ListSandboxes(cli.ListSandboxesConfig{Json: true})

		require.NoError(t, err)
		require.Len(t, result.Sandboxes, 1)
		require.Equal(t, "run-initializing", result.Sandboxes[0].RunID)
		require.Equal(t, "active", result.Sandboxes[0].Status)

		// Verify it was NOT pruned from storage
		storage, err := cli.LoadSandboxStorage()
		require.NoError(t, err)
		require.Len(t, storage.Sandboxes, 1)
	})

	t.Run("prunes sandbox when fallback connection info returns an error", func(t *testing.T) {
		setup := setupTest(t)
		seedSandboxStorageMulti(t, setup.tmp, map[string]cli.SandboxSession{
			"main:" + setup.absConfig(".rwx/sandbox.yml"): {
				RunID:       "run-cancelled",
				ConfigFile:  setup.absConfig(".rwx/sandbox.yml"),
				ScopedToken: "token-cancel",
			},
		})

		setup.mockAPI.MockListSandboxRuns = func() (*api.ListSandboxRunsResult, error) {
			return &api.ListSandboxRunsResult{Runs: []api.RunSummary{}}, nil
		}

		// Fallback returns an error (e.g. 400 "run has been cancelled")
		setup.mockAPI.MockGetSandboxConnectionInfo = func(runID, scopedToken string) (api.SandboxConnectionInfo, error) {
			return api.SandboxConnectionInfo{}, fmt.Errorf("run has been cancelled")
		}

		result, err := setup.service.ListSandboxes(cli.ListSandboxesConfig{Json: true})

		require.NoError(t, err)
		require.Empty(t, result.Sandboxes)

		storage, err := cli.LoadSandboxStorage()
		require.NoError(t, err)
		require.Empty(t, storage.Sandboxes)
	})

	t.Run("keeps sandbox as active when fallback reports Sandboxable=true with Polling.Completed=true", func(t *testing.T) {
		setup := setupTest(t)
		seedSandboxStorageMulti(t, setup.tmp, map[string]cli.SandboxSession{
			"main:" + setup.absConfig(".rwx/sandbox.yml"): {
				RunID:       "run-ready",
				ConfigFile:  setup.absConfig(".rwx/sandbox.yml"),
				ScopedToken: "token-ready",
			},
		})

		// Bulk API hasn't picked up the run yet, forcing the fallback path
		setup.mockAPI.MockListSandboxRuns = func() (*api.ListSandboxRunsResult, error) {
			return &api.ListSandboxRunsResult{Runs: []api.RunSummary{}}, nil
		}

		// Ready sandbox: Sandboxable=true, Polling.Completed=true
		setup.mockAPI.MockGetSandboxConnectionInfo = func(runID, scopedToken string) (api.SandboxConnectionInfo, error) {
			return api.SandboxConnectionInfo{
				Sandboxable: true,
				Polling:     api.PollingResult{Completed: true},
			}, nil
		}

		result, err := setup.service.ListSandboxes(cli.ListSandboxesConfig{Json: true})

		require.NoError(t, err)
		require.Len(t, result.Sandboxes, 1)
		require.Equal(t, "run-ready", result.Sandboxes[0].RunID)
		require.Equal(t, "active", result.Sandboxes[0].Status)

		storage, err := cli.LoadSandboxStorage()
		require.NoError(t, err)
		require.Len(t, storage.Sandboxes, 1)
	})
}

func seedSandboxStorageMulti(t *testing.T, tmpHome string, sessions map[string]cli.SandboxSession) {
	t.Helper()

	storageDir := filepath.Join(tmpHome, ".rwx", "sandboxes")
	require.NoError(t, os.MkdirAll(storageDir, 0o755))

	storage := cli.SandboxStorage{
		Version:   1,
		Sandboxes: sessions,
	}

	data, err := json.Marshal(storage)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(storageDir, "sandboxes.json"), data, 0o644))
}

func TestService_ExecSandbox(t *testing.T) {
	t.Run("executes command in sandbox successfully", func(t *testing.T) {
		setup := setupTest(t)

		runID := "run-123"
		address := "192.168.1.1:22"
		connectedViaSSH := false
		var executedCommands []string

		// Mock run status to indicate run is active
		setup.mockAPI.MockRunStatus = func(cfg api.RunStatusConfig) (api.RunStatusResult, error) {
			return api.RunStatusResult{
				RunID:   runID,
				Polling: api.PollingResult{Completed: false},
			}, nil
		}

		// Mock sandbox connection info
		setup.mockAPI.MockGetSandboxConnectionInfo = func(id, token string) (api.SandboxConnectionInfo, error) {
			require.Equal(t, runID, id)
			return api.SandboxConnectionInfo{
				Sandboxable:    true,
				Address:        address,
				PrivateUserKey: sandboxPrivateTestKey,
				PublicHostKey:  sandboxPublicTestKey,
			}, nil
		}

		setup.mockSSH.MockConnect = func(addr string, _ ssh.ClientConfig) error {
			require.Equal(t, address, addr)
			connectedViaSSH = true
			return nil
		}

		setup.mockSSH.MockExecuteCommand = func(cmd string) (int, error) {
			executedCommands = append(executedCommands, cmd)
			return 0, nil
		}

		// Pull mocks (no changes on sandbox)

		setup.mockVCS.MockGeneratePatch = func(pathspec []string) ([]byte, *vcs.LFSChangedFilesMetadata, error) {
			return nil, nil, nil
		}

		result, err := setup.service.ExecSandbox(cli.ExecSandboxConfig{
			ConfigFile: setup.absConfig(".rwx/sandbox.yml"),
			Command:    []string{"echo", "hello"},
			RunID:      runID,
			Json:       true,
		})

		require.NoError(t, err)
		require.Equal(t, runID, result.RunID)
		require.Equal(t, 0, result.ExitCode)
		require.Equal(t, "", result.RunURL)
		require.True(t, connectedViaSSH)
		require.Contains(t, executedCommands, "echo hello")
	})

	t.Run("returns non-zero exit code from command", func(t *testing.T) {
		setup := setupTest(t)

		runID := "run-456"
		address := "192.168.1.1:22"
		userCommandRan := false

		setup.mockAPI.MockRunStatus = func(cfg api.RunStatusConfig) (api.RunStatusResult, error) {
			return api.RunStatusResult{
				RunID:   runID,
				Polling: api.PollingResult{Completed: false},
			}, nil
		}

		setup.mockAPI.MockGetSandboxConnectionInfo = func(id, token string) (api.SandboxConnectionInfo, error) {
			return api.SandboxConnectionInfo{
				Sandboxable:    true,
				Address:        address,
				PrivateUserKey: sandboxPrivateTestKey,
				PublicHostKey:  sandboxPublicTestKey,
			}, nil
		}

		setup.mockSSH.MockConnect = func(addr string, _ ssh.ClientConfig) error {
			return nil
		}

		setup.mockSSH.MockExecuteCommand = func(cmd string) (int, error) {
			if cmd == "false" {
				userCommandRan = true
				return 1, nil // Non-zero exit code
			}
			return 0, nil // sync markers
		}

		// Pull mocks (no changes on sandbox)

		setup.mockVCS.MockGeneratePatch = func(pathspec []string) ([]byte, *vcs.LFSChangedFilesMetadata, error) {
			return nil, nil, nil
		}

		result, err := setup.service.ExecSandbox(cli.ExecSandboxConfig{
			ConfigFile: setup.absConfig(".rwx/sandbox.yml"),
			Command:    []string{"false"},
			RunID:      runID,
			Json:       true,
		})

		require.NoError(t, err)
		require.Equal(t, runID, result.RunID)
		require.Equal(t, 1, result.ExitCode)
		require.True(t, userCommandRan)
	})

	t.Run("shell-quotes command arguments for remote execution", func(t *testing.T) {
		setup := setupTest(t)

		runID := "run-quote-123"
		address := "192.168.1.1:22"
		var executedCommands []string

		setup.mockAPI.MockGetSandboxConnectionInfo = func(id, token string) (api.SandboxConnectionInfo, error) {
			return api.SandboxConnectionInfo{
				Sandboxable:    true,
				Address:        address,
				PrivateUserKey: sandboxPrivateTestKey,
				PublicHostKey:  sandboxPublicTestKey,
			}, nil
		}

		setup.mockSSH.MockConnect = func(addr string, _ ssh.ClientConfig) error {
			return nil
		}

		setup.mockSSH.MockExecuteCommand = func(cmd string) (int, error) {
			executedCommands = append(executedCommands, cmd)
			return 0, nil
		}

		setup.mockVCS.MockGeneratePatch = func(pathspec []string) ([]byte, *vcs.LFSChangedFilesMetadata, error) {
			return nil, nil, nil
		}

		result, err := setup.service.ExecSandbox(cli.ExecSandboxConfig{
			ConfigFile: setup.absConfig(".rwx/sandbox.yml"),
			Command:    []string{"bash", "-c", "cat README.md"},
			RunID:      runID,
			Json:       true,
		})

		require.NoError(t, err)
		require.Equal(t, 0, result.ExitCode)
		require.Contains(t, executedCommands, "bash -c 'cat README.md'")
	})

	t.Run("returns error when run is no longer active", func(t *testing.T) {
		setup := setupTest(t)

		runID := "run-expired"

		setup.mockAPI.MockGetSandboxConnectionInfo = func(id, token string) (api.SandboxConnectionInfo, error) {
			return api.SandboxConnectionInfo{
				Sandboxable: false,
				Polling:     api.PollingResult{Completed: true}, // Run has ended
			}, nil
		}

		_, err := setup.service.ExecSandbox(cli.ExecSandboxConfig{
			ConfigFile: setup.absConfig(".rwx/sandbox.yml"),
			Command:    []string{"echo", "hello"},
			RunID:      runID,
			Json:       true,
		})

		require.Error(t, err)
		require.Contains(t, err.Error(), "completed before becoming ready")
	})

	t.Run("prints run failure output to stdout on polling completion", func(t *testing.T) {
		setup := setupTest(t)

		runID := "run-setup-failed"

		setup.mockAPI.MockGetSandboxConnectionInfo = func(id, token string) (api.SandboxConnectionInfo, error) {
			return api.SandboxConnectionInfo{
				Sandboxable: false,
				Polling:     api.PollingResult{Completed: true},
			}, nil
		}

		setup.mockAPI.MockGetRunPrompt = func(id string) (string, error) {
			require.Equal(t, runID, id)
			return "# Failed task:\n\n- setup\n", nil
		}

		_, err := setup.service.ExecSandbox(cli.ExecSandboxConfig{
			ConfigFile: setup.absConfig(".rwx/sandbox.yml"),
			Command:    []string{"echo", "hello"},
			RunID:      runID,
			Json:       true,
		})

		require.Error(t, err)
		require.Contains(t, err.Error(), "completed before becoming ready")
		require.Contains(t, setup.mockStdout.String(), "Failed task")
	})

	t.Run("prints run failure output to stdout when polling loop completes", func(t *testing.T) {
		setup := setupTest(t)

		runID := "run-polling-failed"
		calls := atomic.Int32{}
		backoff := 0

		setup.mockAPI.MockGetSandboxConnectionInfo = func(id, token string) (api.SandboxConnectionInfo, error) {
			if calls.Add(1) == 1 {
				return api.SandboxConnectionInfo{
					Sandboxable: false,
					Polling:     api.PollingResult{Completed: false, BackoffMs: &backoff},
				}, nil
			}
			return api.SandboxConnectionInfo{
				Sandboxable: false,
				Polling:     api.PollingResult{Completed: true},
			}, nil
		}

		setup.mockAPI.MockGetRunPrompt = func(id string) (string, error) {
			require.Equal(t, runID, id)
			return "# Failed task:\n\n- setup\n", nil
		}

		_, err := setup.service.ExecSandbox(cli.ExecSandboxConfig{
			ConfigFile: setup.absConfig(".rwx/sandbox.yml"),
			Command:    []string{"echo", "hello"},
			RunID:      runID,
			Json:       true,
		})

		require.Error(t, err)
		require.Contains(t, err.Error(), "completed before becoming ready")
		require.Contains(t, setup.mockStdout.String(), "Failed task")
	})

	t.Run("gracefully degrades when GetRunPrompt fails on polling completion", func(t *testing.T) {
		setup := setupTest(t)

		setup.mockAPI.MockGetSandboxConnectionInfo = func(id, token string) (api.SandboxConnectionInfo, error) {
			return api.SandboxConnectionInfo{
				Sandboxable: false,
				Polling:     api.PollingResult{Completed: true},
			}, nil
		}

		setup.mockAPI.MockGetRunPrompt = func(id string) (string, error) {
			return "", errors.New("server unavailable")
		}

		_, err := setup.service.ExecSandbox(cli.ExecSandboxConfig{
			ConfigFile: setup.absConfig(".rwx/sandbox.yml"),
			Command:    []string{"echo", "hello"},
			RunID:      "run-no-prompt",
			Json:       true,
		})

		require.Error(t, err)
		require.Contains(t, err.Error(), "completed before becoming ready")
	})

	t.Run("uses timed_out FailureReason for natural error message", func(t *testing.T) {
		setup := setupTest(t)

		setup.mockAPI.MockGetSandboxConnectionInfo = func(id, token string) (api.SandboxConnectionInfo, error) {
			return api.SandboxConnectionInfo{
				Sandboxable:   false,
				Polling:       api.PollingResult{Completed: true},
				FailureReason: "timed_out",
			}, nil
		}

		setup.mockAPI.MockGetRunPrompt = func(id string) (string, error) {
			return "", nil
		}

		_, err := setup.service.ExecSandbox(cli.ExecSandboxConfig{
			ConfigFile: setup.absConfig(".rwx/sandbox.yml"),
			Command:    []string{"echo", "hello"},
			RunID:      "run-timed-out",
			Json:       true,
		})

		require.Error(t, err)
		require.Contains(t, err.Error(), "timed out before becoming ready")
	})

	t.Run("uses cancelled FailureReason for natural error message", func(t *testing.T) {
		setup := setupTest(t)

		setup.mockAPI.MockGetSandboxConnectionInfo = func(id, token string) (api.SandboxConnectionInfo, error) {
			return api.SandboxConnectionInfo{
				Sandboxable:   false,
				Polling:       api.PollingResult{Completed: true},
				FailureReason: "cancelled",
			}, nil
		}

		setup.mockAPI.MockGetRunPrompt = func(id string) (string, error) {
			return "", nil
		}

		_, err := setup.service.ExecSandbox(cli.ExecSandboxConfig{
			ConfigFile: setup.absConfig(".rwx/sandbox.yml"),
			Command:    []string{"echo", "hello"},
			RunID:      "run-cancelled",
			Json:       true,
		})

		require.Error(t, err)
		require.Contains(t, err.Error(), "was cancelled before becoming ready")
	})

	t.Run("uses failed FailureReason for natural error message", func(t *testing.T) {
		setup := setupTest(t)

		setup.mockAPI.MockGetSandboxConnectionInfo = func(id, token string) (api.SandboxConnectionInfo, error) {
			return api.SandboxConnectionInfo{
				Sandboxable:   false,
				Polling:       api.PollingResult{Completed: true},
				FailureReason: "failed",
			}, nil
		}

		setup.mockAPI.MockGetRunPrompt = func(id string) (string, error) {
			return "", nil
		}

		_, err := setup.service.ExecSandbox(cli.ExecSandboxConfig{
			ConfigFile: setup.absConfig(".rwx/sandbox.yml"),
			Command:    []string{"echo", "hello"},
			RunID:      "run-failed",
			Json:       true,
		})

		require.Error(t, err)
		require.Contains(t, err.Error(), "failed before becoming ready")
	})

	t.Run("treats FailureReason presence as completion regardless of Polling.Completed", func(t *testing.T) {
		setup := setupTest(t)

		runID := "run-failure-reason-without-completed"
		address := "192.168.1.1:22"
		backoff := 0
		calls := atomic.Int32{}
		var executedCommands []string

		setup.mockAPI.MockGetSandboxConnectionInfo = func(id, token string) (api.SandboxConnectionInfo, error) {
			require.Equal(t, runID, id)
			if calls.Add(1) == 1 {
				return api.SandboxConnectionInfo{
					Sandboxable:   false,
					Polling:       api.PollingResult{Completed: false, BackoffMs: &backoff},
					FailureReason: "failed",
				}, nil
			}
			return api.SandboxConnectionInfo{
				Sandboxable:    true,
				Address:        address,
				PrivateUserKey: sandboxPrivateTestKey,
				PublicHostKey:  sandboxPublicTestKey,
			}, nil
		}

		setup.mockSSH.MockConnect = func(addr string, _ ssh.ClientConfig) error {
			require.Equal(t, address, addr)
			return nil
		}

		setup.mockSSH.MockExecuteCommand = func(cmd string) (int, error) {
			executedCommands = append(executedCommands, cmd)
			return 0, nil
		}

		setup.mockVCS.MockGeneratePatch = func(pathspec []string) ([]byte, *vcs.LFSChangedFilesMetadata, error) {
			return nil, nil, nil
		}

		_, err := setup.service.ExecSandbox(cli.ExecSandboxConfig{
			ConfigFile: setup.absConfig(".rwx/sandbox.yml"),
			Command:    []string{"echo", "hello"},
			RunID:      runID,
			Json:       true,
		})

		require.Error(t, err)
		require.Contains(t, err.Error(), "failed before becoming ready")
	})

	t.Run("shows firewall hint when SSH connection times out", func(t *testing.T) {
		setup := setupTest(t)

		runID := "run-timeout"
		address := "192.168.1.1:43215"

		setup.mockAPI.MockGetSandboxConnectionInfo = func(id, token string) (api.SandboxConnectionInfo, error) {
			return api.SandboxConnectionInfo{
				Sandboxable:    true,
				Address:        address,
				PrivateUserKey: sandboxPrivateTestKey,
				PublicHostKey:  sandboxPublicTestKey,
			}, nil
		}

		setup.mockSSH.MockConnect = func(addr string, _ ssh.ClientConfig) error {
			return &netTimeoutError{msg: "dial tcp 192.168.1.1:43215: connect: operation timed out"}
		}

		_, err := setup.service.ExecSandbox(cli.ExecSandboxConfig{
			ConfigFile: setup.absConfig(".rwx/sandbox.yml"),
			Command:    []string{"echo", "hello"},
			RunID:      runID,
			Json:       true,
		})

		require.Error(t, err)
		require.Contains(t, err.Error(), "firewall or network configuration blocking outbound connections on port 43215")
	})

	t.Run("shows generic sandbox timeout hint for non-timeout SSH errors", func(t *testing.T) {
		setup := setupTest(t)

		runID := "run-ssh-fail"
		address := "192.168.1.1:43215"

		setup.mockAPI.MockGetSandboxConnectionInfo = func(id, token string) (api.SandboxConnectionInfo, error) {
			return api.SandboxConnectionInfo{
				Sandboxable:    true,
				Address:        address,
				PrivateUserKey: sandboxPrivateTestKey,
				PublicHostKey:  sandboxPublicTestKey,
			}, nil
		}

		setup.mockSSH.MockConnect = func(addr string, _ ssh.ClientConfig) error {
			return fmt.Errorf("connection refused")
		}

		_, err := setup.service.ExecSandbox(cli.ExecSandboxConfig{
			ConfigFile: setup.absConfig(".rwx/sandbox.yml"),
			Command:    []string{"echo", "hello"},
			RunID:      runID,
			Json:       true,
		})

		require.Error(t, err)
		require.Contains(t, err.Error(), "The sandbox may have timed out")
		require.NotContains(t, err.Error(), "firewall")
	})
}

func TestService_ExecSandbox_ConnectionOwnership(t *testing.T) {
	setup := setupTest(t)
	setup.recordSSHClients()
	setup.mockAPI.MockGetSandboxConnectionInfo = func(id, token string) (api.SandboxConnectionInfo, error) {
		return api.SandboxConnectionInfo{
			Sandboxable: true, Address: id + ".example:22",
			PrivateUserKey: sandboxPrivateTestKey, PublicHostKey: sandboxPublicTestKey,
		}, nil
	}
	setup.mockSSH.MockConnect = func(string, ssh.ClientConfig) error { return nil }
	setup.mockVCS.MockGenerateDirtyPatches = func() (vcs.DirtyPatches, error) {
		return vcs.DirtyPatches{}, nil
	}
	setup.mockSSH.MockExecuteCommand = func(command string) (int, error) {
		if command == "outer" {
			_, err := setup.service.ExecSandbox(cli.ExecSandboxConfig{
				RunID: "inner-run", Command: []string{"inner"}, Json: true,
			})
			require.NoError(t, err)
			require.Len(t, setup.sshClients, 2)
			require.Zero(t, setup.sshClients[0].closeCount, "the outer operation must remain connected")
			require.Equal(t, 1, setup.sshClients[1].closeCount)
		}
		return 0, nil
	}

	_, err := setup.service.ExecSandbox(cli.ExecSandboxConfig{
		RunID: "outer-run", Command: []string{"outer"}, Json: true,
	})

	require.NoError(t, err)
	require.Len(t, setup.sshClients, 2)
	outer, inner := setup.sshClients[0], setup.sshClients[1]
	require.Equal(t, 1, outer.connectCount)
	require.Equal(t, 1, inner.connectCount)
	require.Equal(t, 1, outer.closeCount)
	require.Equal(t, 1, inner.closeCount)
	require.Contains(t, outer.commands, "outer")
	require.NotContains(t, outer.commands, "inner")
	require.Contains(t, inner.commands, "inner")
	require.NotContains(t, inner.commands, "outer")
	require.Equal(t, "__rwx_sandbox_lock_released__", outer.commands[len(outer.commands)-1])
	require.Equal(t, "__rwx_sandbox_lock_released__", inner.commands[len(inner.commands)-1])
}

func TestService_SyncSandbox(t *testing.T) {
	t.Run("explicit WSS does not fall back when discovery has no endpoint", func(t *testing.T) {
		setup := setupTest(t)
		setup.service.SandboxTransport = "wss"
		setup.mockAPI.MockGetSandboxConnectionInfo = func(string, string) (api.SandboxConnectionInfo, error) {
			return api.SandboxConnectionInfo{
				Sandboxable:    true,
				Address:        "192.168.1.1:43215",
				PrivateUserKey: sandboxPrivateTestKey,
				PublicHostKey:  sandboxPublicTestKey,
			}, nil
		}

		_, err := setup.service.SyncSandbox(cli.SyncSandboxConfig{RunID: "run-without-wss"})

		require.ErrorContains(t, err, "WSS transport is not available for this sandbox")
	})

	t.Run("requires an already-running sandbox", func(t *testing.T) {
		setup := setupTest(t)
		setup.mockAPI.MockListSandboxRuns = func() (*api.ListSandboxRunsResult, error) {
			return &api.ListSandboxRunsResult{}, nil
		}

		_, err := setup.service.SyncSandbox(cli.SyncSandboxConfig{Json: true})

		require.Error(t, err)
		require.Contains(t, err.Error(), "No active sandbox found")
		require.Contains(t, err.Error(), "rwx sandbox start")
	})

	t.Run("reuses exec preparation without running a command or pulling changes", func(t *testing.T) {
		setup := setupTest(t)

		runID := "run-sync"
		address := "192.168.1.1:22"
		localHead := "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
		localPatch := []byte("diff --git a/file.txt b/file.txt\n")
		setup.mockVCS.MockGetHead = localHead
		setup.mockVCS.MockGenerateDirtyPatches = func() (vcs.DirtyPatches, error) {
			return vcs.DirtyPatches{Unstaged: localPatch, Files: []string{"file.txt"}}, nil
		}

		setup.mockAPI.MockGetSandboxConnectionInfo = func(id, token string) (api.SandboxConnectionInfo, error) {
			require.Equal(t, runID, id)
			return api.SandboxConnectionInfo{
				Sandboxable:    true,
				Address:        address,
				PrivateUserKey: sandboxPrivateTestKey,
				PublicHostKey:  sandboxPublicTestKey,
			}, nil
		}
		setup.mockSSH.MockConnect = func(addr string, _ ssh.ClientConfig) error {
			require.Equal(t, address, addr)
			return nil
		}

		var commands []string
		setup.mockSSH.MockExecuteCommand = func(cmd string) (int, error) {
			commands = append(commands, cmd)
			return 0, nil
		}
		setup.mockSSH.MockExecuteCommandWithOutput = func(cmd string) (int, string, error) {
			commands = append(commands, cmd)
			return 0, "", nil
		}
		setup.mockSSH.MockExecuteCommandWithStdinAndCombinedOutput = func(command string, stdin io.Reader) (int, string, error) {
			commands = append(commands, command)
			patch, err := io.ReadAll(stdin)
			require.NoError(t, err)
			require.Equal(t, localPatch, patch)
			return 0, "", nil
		}

		result, err := setup.service.SyncSandbox(cli.SyncSandboxConfig{
			RunID: runID,
			Json:  true,
		})

		require.NoError(t, err)
		require.Equal(t, runID, result.RunID)
		require.Empty(t, setup.mockStdout.String())
		require.Equal(t, "__rwx_sandbox_lock_requested__", commands[0])
		require.Contains(t, commands, "__rwx_sandbox_lock_released__")

		checkoutIndex := sandboxCommandIndex(commands, "checkout -f")
		cleanIndex := sandboxCommandIndex(commands, "git clean -fd >/dev/null")
		applyIndex := sandboxCommandIndex(commands, "git apply --allow-empty -")
		require.NotEqual(t, -1, checkoutIndex)
		require.NotEqual(t, -1, cleanIndex)
		require.NotEqual(t, -1, applyIndex)
		require.Less(t, checkoutIndex, cleanIndex)
		require.Less(t, cleanIndex, applyIndex)

		for _, cmd := range commands {
			require.NotContains(t, cmd, vcstypes.PatchDiffCommand("git", "--binary", "--full-index"), "sync should not pull sandbox changes locally")
		}

		require.Nil(t, findEvent(setup.drainEvents(), "sandbox.exec"))
	})

	t.Run("prints success without running a foreground command", func(t *testing.T) {
		setup := setupTest(t)

		runID := "run-sync-output"
		setup.mockAPI.MockGetSandboxConnectionInfo = func(id, token string) (api.SandboxConnectionInfo, error) {
			return api.SandboxConnectionInfo{
				Sandboxable:    true,
				Address:        "192.168.1.1:22",
				PrivateUserKey: sandboxPrivateTestKey,
				PublicHostKey:  sandboxPublicTestKey,
			}, nil
		}
		setup.mockSSH.MockConnect = func(addr string, _ ssh.ClientConfig) error { return nil }
		setup.mockSSH.MockExecuteCommand = func(cmd string) (int, error) { return 0, nil }
		setup.mockSSH.MockExecuteCommandWithOutput = func(cmd string) (int, string, error) { return 0, "", nil }

		_, err := setup.service.SyncSandbox(cli.SyncSandboxConfig{RunID: runID})

		require.NoError(t, err)
		require.Equal(t, "Pushed local changes to sandbox.\n", setup.mockStdout.String())
	})
}

func TestService_ExecSandbox_RunsGitFromPath(t *testing.T) {
	// Images that don't follow the FHS, such as NixOS, have no /usr/bin/git.
	fullyQualifiedGit := regexp.MustCompile(`/[^\s'"]*/git\b`)

	setup := setupTest(t)

	runID := "run-git-from-path"
	setup.mockVCS.MockGetHead = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	setup.mockVCS.MockGenerateDirtyPatches = func() (vcs.DirtyPatches, error) {
		return vcs.DirtyPatches{Unstaged: []byte("diff --git a/file.txt b/file.txt\n"), Files: []string{"file.txt"}}, nil
	}
	setup.mockVCS.MockGeneratePatch = func(pathspec []string) ([]byte, *vcs.LFSChangedFilesMetadata, error) {
		return nil, nil, nil
	}
	setup.mockAPI.MockRunStatus = func(cfg api.RunStatusConfig) (api.RunStatusResult, error) {
		return api.RunStatusResult{RunID: runID, Polling: api.PollingResult{Completed: false}}, nil
	}
	setup.mockAPI.MockGetSandboxConnectionInfo = func(id, token string) (api.SandboxConnectionInfo, error) {
		return api.SandboxConnectionInfo{
			Sandboxable:    true,
			Address:        "192.168.1.1:22",
			PrivateUserKey: sandboxPrivateTestKey,
			PublicHostKey:  sandboxPublicTestKey,
		}, nil
	}
	setup.mockSSH.MockConnect = func(addr string, _ ssh.ClientConfig) error { return nil }

	var commands []string
	setup.mockSSH.MockExecuteCommand = func(cmd string) (int, error) {
		commands = append(commands, cmd)
		return 0, nil
	}
	setup.mockSSH.MockExecuteCommandWithStdin = func(cmd string, stdin io.Reader) (int, error) {
		commands = append(commands, cmd)
		return 0, nil
	}
	setup.mockSSH.MockExecuteCommandWithOutput = func(cmd string) (int, string, error) {
		commands = append(commands, cmd)
		return 0, "", nil
	}
	setup.mockSSH.MockExecuteCommandWithSeparateOutput = func(cmd string) (int, string, string, error) {
		commands = append(commands, cmd)
		return 0, "", "", nil
	}
	setup.mockSSH.MockExecuteCommandWithStdinAndCombinedOutput = func(cmd string, stdin io.Reader) (int, string, error) {
		commands = append(commands, cmd)
		return 0, "", nil
	}

	_, err := setup.service.ExecSandbox(cli.ExecSandboxConfig{
		ConfigFile: setup.absConfig(".rwx/sandbox.yml"),
		Command:    []string{"echo", "hello"},
		RunID:      runID,
		Json:       true,
	})
	require.NoError(t, err)

	gitCommands := 0
	for _, cmd := range commands {
		if strings.Contains(cmd, "git ") {
			gitCommands++
		}
		require.NotRegexp(t, fullyQualifiedGit, cmd)
	}
	require.NotZero(t, gitCommands, "expected sandbox sync to run git commands")
}

func TestSandboxBackgroundResultJSON(t *testing.T) {
	data, err := json.Marshal(cli.SandboxBackgroundResult{LogPath: "/tmp/web.log"})
	require.NoError(t, err)

	var output map[string]any
	require.NoError(t, json.Unmarshal(data, &output))
	require.Equal(t, "/tmp/web.log", output["logPath"])
	require.NotContains(t, output, "LogPath")

	data, err = json.Marshal(cli.SandboxBackgroundResult{})
	require.NoError(t, err)
	output = nil
	require.NoError(t, json.Unmarshal(data, &output))
	require.NotContains(t, output, "logPath")
}

func TestService_BackgroundSandbox(t *testing.T) {
	setupBackground := func(t *testing.T) (*testSetup, *[]string) {
		t.Helper()
		setup := setupTest(t)
		setup.mockAPI.MockGetSandboxConnectionInfo = func(id, token string) (api.SandboxConnectionInfo, error) {
			return api.SandboxConnectionInfo{
				Sandboxable:    true,
				Address:        "192.168.1.1:22",
				PrivateUserKey: sandboxPrivateTestKey,
				PublicHostKey:  sandboxPublicTestKey,
			}, nil
		}
		setup.mockSSH.MockConnect = func(string, ssh.ClientConfig) error { return nil }
		commands := []string{}
		setup.mockSSH.MockExecuteCommand = func(command string) (int, error) {
			commands = append(commands, command)
			return 0, nil
		}
		setup.mockSSH.MockExecuteCommandWithOutput = func(command string) (int, string, error) {
			commands = append(commands, command)
			if strings.HasPrefix(command, "__rwx_sandbox_process_start__ ") {
				return 0, `{"key":"web","status":"running","targetPort":3100,"pid":243,"pgid":243}`, nil
			}
			return 0, "", nil
		}
		return setup, &commands
	}

	t.Run("validates names before contacting the sandbox", func(t *testing.T) {
		setup := setupTest(t)
		invalidName := "../web"
		for action, run := range map[string]func() error{
			"start": func() error {
				_, err := setup.service.BackgroundSandbox(cli.BackgroundSandboxConfig{Name: invalidName, Command: []string{"bin/server"}})
				return err
			},
			"restart": func() error {
				_, err := setup.service.RestartSandboxBackground(cli.SandboxBackgroundConfig{Name: invalidName})
				return err
			},
			"stop": func() error {
				_, err := setup.service.StopSandboxBackground(cli.SandboxBackgroundConfig{Name: invalidName})
				return err
			},
			"logs": func() error {
				_, err := setup.service.LogsSandboxBackground(cli.SandboxBackgroundLogsConfig{Name: invalidName})
				return err
			},
		} {
			t.Run(action, func(t *testing.T) {
				require.EqualError(t, run(), "background process name may contain only letters, numbers, underscores, and hyphens")
			})
		}

		_, err := setup.service.BackgroundSandbox(cli.BackgroundSandboxConfig{Command: []string{"bin/server"}})
		require.EqualError(t, err, "background process name is required")

		_, err = setup.service.BackgroundSandbox(cli.BackgroundSandboxConfig{
			Name: strings.Repeat("a", 256), Command: []string{"bin/server"},
		})
		require.EqualError(t, err, "background process name must be at most 255 bytes")
	})

	t.Run("syncs, starts a background process, and opens a local tunnel", func(t *testing.T) {
		setup, commands := setupBackground(t)
		setup.recordSSHClients()
		setup.service.SandboxTransport = "wss"
		discover := setup.mockAPI.MockGetSandboxConnectionInfo
		setup.mockAPI.MockGetSandboxConnectionInfo = func(id, token string) (api.SandboxConnectionInfo, error) {
			info, err := discover(id, token)
			info.WebSocketURL = "wss://sandbox.example/ssh"
			info.WebSocketAdmissionToken = "rwx_sandbox_test-token"
			return info, err
		}
		pushed := false
		execute := setup.mockSSH.MockExecuteCommand
		setup.mockSSH.MockExecuteCommand = func(command string) (int, error) {
			if strings.Contains(command, "git cat-file") && !pushed {
				return 1, nil
			}
			return execute(command)
		}
		setup.mockVCS.MockPushRef = func(opts vcs.PushRefOptions) error {
			require.Contains(t, opts.Env, "RWX_SANDBOX_ADMISSION_TOKEN=rwx_sandbox_test-token")
			pushed = true
			return nil
		}
		var tunnelConfig rwxssh.TunnelConfig
		setup.mockTunnel.MockOpen = func(cfg rwxssh.TunnelConfig) (rwxssh.TunnelResult, error) {
			tunnelConfig = cfg
			return rwxssh.TunnelResult{LocalPort: 8310, Scheme: cfg.Scheme}, nil
		}
		setup.mockTunnel.MockClose = func(rwxssh.TunnelCloseConfig) error {
			t.Fatal("operation cleanup must not close the detached tunnel")
			return nil
		}

		result, err := setup.service.BackgroundSandbox(cli.BackgroundSandboxConfig{
			Command: []string{
				"/bin/sh",
				"-lc",
				`mkdir -p /tmp/rwx-preview && printf "ok\n" > /tmp/rwx-preview/index.html && python3 -m http.server 3100`,
			},
			Name:       "web",
			TargetPort: 3100,
			LocalPort:  8310,
			RunID:      "run-preview",
			Json:       true,
		})

		require.NoError(t, err)
		require.Equal(t, "run-preview", result.RunID)
		require.Equal(t, "web", result.Name)
		require.Equal(t, 8310, result.LocalPort)
		require.Equal(t, "http://127.0.0.1:8310", result.URL)
		require.Equal(t, "web", tunnelConfig.Key)
		require.Equal(t, "run-preview", tunnelConfig.RunID)
		require.Equal(t, "192.168.1.1:22", tunnelConfig.Address)
		require.Equal(t, 8310, tunnelConfig.LocalPort)
		require.Equal(t, 3100, tunnelConfig.TargetPort)
		require.Equal(t, "http", tunnelConfig.Scheme)
		require.Equal(t, "http", result.Scheme)
		require.True(t, pushed)
		require.Len(t, setup.sshClients, 1)
		require.Equal(t, rwxssh.WebSocketTransport{
			Endpoint: "wss://sandbox.example/ssh", AccessToken: "rwx_sandbox_test-token",
		}, setup.sshClients[0].transport)
		require.Equal(t, setup.sshClients[0].transport, tunnelConfig.Transport)
		require.Equal(t, 1, setup.sshClients[0].closeCount)

		processIndex := slices.IndexFunc(*commands, func(command string) bool {
			return strings.HasPrefix(command, "__rwx_sandbox_process_start__ ")
		})
		require.NotEqual(t, -1, processIndex)
		var processRequest struct {
			Key        string `json:"key"`
			Command    string `json:"command"`
			TargetPort int    `json:"targetPort"`
		}
		payload := strings.TrimPrefix((*commands)[processIndex], "__rwx_sandbox_process_start__ ")
		require.NoError(t, json.Unmarshal([]byte(payload), &processRequest))
		require.Equal(t, "web", processRequest.Key)
		require.Equal(t, 3100, processRequest.TargetPort)
		require.Contains(t, processRequest.Command, "python3 -m http.server 3100")
		checkoutIndex := sandboxCommandIndex(*commands, "checkout -f")
		require.NotEqual(t, -1, checkoutIndex)
		require.Less(t, checkoutIndex, processIndex)
		require.Equal(t, "__rwx_sandbox_lock_requested__", (*commands)[0])
		require.Equal(t, "__rwx_sandbox_lock_released__", (*commands)[len(*commands)-1])
		for _, command := range *commands {
			require.NotContains(t, command, "__rwx_sandbox_preview_")
			require.False(t, isSandboxPullDiffCommand(command), "preview must not pull changes back")
		}
	})

	t.Run("waits for authoritative sandbox-side port readiness", func(t *testing.T) {
		setup, commands := setupBackground(t)
		setup.mockTunnel.MockOpen = func(cfg rwxssh.TunnelConfig) (rwxssh.TunnelResult, error) {
			return rwxssh.TunnelResult{LocalPort: 8310, Scheme: cfg.Scheme}, nil
		}
		setup.mockTunnel.MockIsReady = func(int) bool {
			require.Fail(t, "local tunnel readiness must not be used when the agent supports port checks")

			return false
		}
		readyChecks := 0
		setup.mockSSH.MockExecuteCommandWithSeparateOutput = func(command string) (int, string, string, error) {
			switch {
			case strings.HasPrefix(command, "__rwx_sandbox_process_start__ "):
				return 0, `{"key":"web","status":"running","supportsPortReadyCheck":true,"targetPort":3100}`, "", nil
			case strings.HasPrefix(command, "__rwx_sandbox_process_status__ "):
				return 0, `{"key":"web","status":"running","targetPort":3100}`, "", nil
			case strings.HasPrefix(command, "__rwx_sandbox_port_ready__ "):
				*commands = append(*commands, command)
				readyChecks++
				if readyChecks == 1 {
					return 1, "", "", nil
				}
				return 0, "", "", nil
			default:
				return 0, "", "", nil
			}
		}

		_, err := setup.service.BackgroundSandbox(cli.BackgroundSandboxConfig{
			Command: []string{"bin/server"}, Name: "web", TargetPort: 3100, RunID: "run-background", Json: true,
		})

		require.NoError(t, err)
		require.Equal(t, 2, readyChecks)
	})

	t.Run("starts without a tunnel when no port is requested", func(t *testing.T) {
		setup, commands := setupBackground(t)
		var closeConfig rwxssh.TunnelCloseConfig
		setup.mockTunnel.MockOpen = func(rwxssh.TunnelConfig) (rwxssh.TunnelResult, error) {
			require.Fail(t, "a portless process must not open a tunnel")
			return rwxssh.TunnelResult{}, nil
		}
		setup.mockTunnel.MockClose = func(cfg rwxssh.TunnelCloseConfig) error {
			closeConfig = cfg
			return nil
		}

		result, err := setup.service.BackgroundSandbox(cli.BackgroundSandboxConfig{
			Command: []string{"bin/worker"},
			Name:    "worker",
			RunID:   "run-background",
		})

		require.NoError(t, err)
		require.Zero(t, result.TargetPort)
		require.Empty(t, result.URL)
		require.Equal(t, "worker", closeConfig.Key)
		require.Equal(t, "run-background", closeConfig.RunID)
		require.Equal(t, "Started background process \"worker\".\n", setup.mockStdout.String())
		processIndex := slices.IndexFunc(*commands, func(command string) bool {
			return strings.HasPrefix(command, "__rwx_sandbox_process_start__ ")
		})
		require.NotEqual(t, -1, processIndex)
		var request map[string]any
		require.NoError(t, json.Unmarshal([]byte(strings.TrimPrefix((*commands)[processIndex], "__rwx_sandbox_process_start__ ")), &request))
		require.Equal(t, "worker", request["key"])
		_, hasTargetPort := request["targetPort"]
		require.False(t, hasTargetPort)
	})

	for _, tc := range []struct {
		name       string
		configFile string
		runID      string
		selection  string
		workingDir string
	}{
		{name: "implicit default"},
		{name: "explicit default", configFile: ".rwx/sandbox.yml", selection: " .rwx/sandbox.yml"},
		{name: "explicit custom", configFile: ".rwx/custom.yml", selection: " .rwx/custom.yml"},
		{name: "quoted definition", configFile: ".rwx/custom sandbox.yml", selection: " '.rwx/custom sandbox.yml'"},
		{name: "inside rwx directory", configFile: ".rwx/custom.yml", selection: " custom.yml", workingDir: ".rwx"},
		{name: "sibling directory", configFile: ".rwx/custom.yml", selection: " ../.rwx/custom.yml", workingDir: "app"},
		{name: "explicit ID", runID: "run-preview", selection: " --id run-preview"},
		{name: "ID overrides definition", configFile: ".rwx/custom.yml", runID: "run-preview", selection: " --id run-preview"},
	} {
		for _, restart := range []bool{false, true} {
			t.Run(fmt.Sprintf("preview hints/%s/restart=%t", tc.name, restart), func(t *testing.T) {
				setup, _ := setupBackground(t)
				if tc.workingDir != "" {
					workingDir := filepath.Join(setup.tmp, tc.workingDir)
					require.NoError(t, os.MkdirAll(workingDir, 0o755))
					require.NoError(t, os.Chdir(workingDir))
				}
				setup.mockVCS.MockGetBranch = "main"
				configFile := setup.absConfig(".rwx/sandbox.yml")
				explicitConfig := ""
				if tc.configFile != "" {
					configFile = setup.absConfig(tc.configFile)
					explicitConfig = configFile
				}
				seedSandboxStorageMulti(t, setup.tmp, map[string]cli.SandboxSession{
					"main:" + configFile: {RunID: "run-preview", ConfigFile: configFile},
				})
				setup.mockSSH.MockExecuteCommandWithOutput = func(command string) (int, string, error) {
					if strings.HasPrefix(command, "__rwx_sandbox_process_start__ ") || strings.HasPrefix(command, "__rwx_sandbox_process_restart__ ") {
						return 0, `{"key":"web","status":"running","targetPort":3100}`, nil
					}
					return 0, "", nil
				}
				setup.mockTunnel.MockOpen = func(rwxssh.TunnelConfig) (rwxssh.TunnelResult, error) {
					return rwxssh.TunnelResult{LocalPort: 8310, Scheme: "https"}, nil
				}

				var result *cli.SandboxBackgroundResult
				var err error
				if restart {
					result, err = setup.service.RestartSandboxBackground(cli.SandboxBackgroundConfig{
						Name: "web", RunID: tc.runID, ConfigFile: explicitConfig,
					})
				} else {
					result, err = setup.service.BackgroundSandbox(cli.BackgroundSandboxConfig{
						Command: []string{"bin/server"}, Name: "web", TargetPort: 3100, Scheme: "https",
						RunID: tc.runID, ConfigFile: explicitConfig,
					})
				}

				require.NoError(t, err)
				require.Equal(t, "run-preview", result.RunID)
				require.Equal(t, fmt.Sprintf(`Preview "web": https://127.0.0.1:8310

After local edits:
  Hot reload:    rwx sandbox push%s
  Hard restart:  rwx sandbox background restart%s --key web

rwx sandbox exec%s -- <command> syncs local changes before it runs.
`, tc.selection, tc.selection, tc.selection), setup.mockStdout.String())
			})
		}
	}

	t.Run("rejects a local port without a sandbox port", func(t *testing.T) {
		setup := setupTest(t)
		_, err := setup.service.BackgroundSandbox(cli.BackgroundSandboxConfig{
			Command:   []string{"bin/worker"},
			Name:      "worker",
			LocalPort: 8310,
		})
		require.EqualError(t, err, "--local-port requires --port")
	})

	t.Run("rejects a scheme without a sandbox port", func(t *testing.T) {
		setup := setupTest(t)
		_, err := setup.service.BackgroundSandbox(cli.BackgroundSandboxConfig{
			Command: []string{"bin/worker"},
			Name:    "worker",
			Scheme:  "https",
		})
		require.EqualError(t, err, "--scheme requires --port")
	})

	t.Run("rejects an unsupported URL scheme", func(t *testing.T) {
		setup := setupTest(t)
		_, err := setup.service.BackgroundSandbox(cli.BackgroundSandboxConfig{
			Command:    []string{"bin/server"},
			Name:       "web",
			TargetPort: 3100,
			Scheme:     "ftp",
		})
		require.EqualError(t, err, "--scheme must be http or https")
	})

	t.Run("syncs before restarting and reopens its tunnel", func(t *testing.T) {
		setup, commands := setupBackground(t)
		setup.mockSSH.MockExecuteCommandWithOutput = func(command string) (int, string, error) {
			*commands = append(*commands, command)
			if strings.HasPrefix(command, "__rwx_sandbox_process_restart__ ") {
				return 0, `{"key":"web","status":"running","targetPort":3100}`, nil
			}
			return 0, "", nil
		}
		var tunnelConfig rwxssh.TunnelConfig
		setup.mockTunnel.MockOpen = func(cfg rwxssh.TunnelConfig) (rwxssh.TunnelResult, error) {
			tunnelConfig = cfg
			return rwxssh.TunnelResult{LocalPort: 8310, Scheme: "https"}, nil
		}

		result, err := setup.service.RestartSandboxBackground(cli.SandboxBackgroundConfig{
			Name: "web", RunID: "run-background", Json: true,
		})

		require.NoError(t, err)
		require.Equal(t, "https://127.0.0.1:8310", result.URL)
		require.Equal(t, "https", result.Scheme)
		require.Equal(t, 0, tunnelConfig.LocalPort, "restart should let the tunnel manager reuse its saved local port")
		checkoutIndex := sandboxCommandIndex(*commands, "checkout -f")
		restartIndex := slices.IndexFunc(*commands, func(command string) bool {
			return strings.HasPrefix(command, "__rwx_sandbox_process_restart__ ")
		})
		require.NotEqual(t, -1, checkoutIndex)
		require.NotEqual(t, -1, restartIndex)
		require.Less(t, checkoutIndex, restartIndex)
	})

	t.Run("reports the combined log when the process stops before becoming ready", func(t *testing.T) {
		setup, _ := setupBackground(t)
		setup.mockSSH.MockExecuteCommandWithSeparateOutput = func(command string) (int, string, string, error) {
			switch {
			case strings.HasPrefix(command, "__rwx_sandbox_process_start__ "):
				return 0, `{"key":"web","status":"running","targetPort":3100}`, "", nil
			case strings.HasPrefix(command, "__rwx_sandbox_process_status__ "):
				return 0, `{"key":"web","status":"stopped","targetPort":3100,"stdoutPath":"/tmp/web.stdout","stderrPath":"/tmp/web.stderr","logPath":"/tmp/web.log"}`, "", nil
			default:
				return 0, "", "", nil
			}
		}
		setup.mockTunnel.MockOpen = func(rwxssh.TunnelConfig) (rwxssh.TunnelResult, error) {
			return rwxssh.TunnelResult{LocalPort: 8310, Scheme: "http"}, nil
		}
		setup.mockTunnel.MockIsReady = func(int) bool { return false }

		_, err := setup.service.BackgroundSandbox(cli.BackgroundSandboxConfig{
			Command: []string{"bin/server"}, Name: "web", TargetPort: 3100, RunID: "run-background", Json: true,
		})

		require.ErrorContains(t, err, `background process "web" stopped before port 3100 became ready`)
		require.ErrorContains(t, err, "log: /tmp/web.log")
		require.NotContains(t, err.Error(), "/tmp/web.stdout")
		require.NotContains(t, err.Error(), "/tmp/web.stderr")
	})

	t.Run("reports legacy log paths when the process stops before becoming ready", func(t *testing.T) {
		setup, _ := setupBackground(t)
		setup.mockSSH.MockExecuteCommandWithSeparateOutput = func(command string) (int, string, string, error) {
			switch {
			case strings.HasPrefix(command, "__rwx_sandbox_process_start__ "):
				return 0, `{"key":"web","status":"running","targetPort":3100}`, "", nil
			case strings.HasPrefix(command, "__rwx_sandbox_process_status__ "):
				return 0, `{"key":"web","status":"stopped","targetPort":3100,"stdoutPath":"/tmp/web.stdout","stderrPath":"/tmp/web.stderr"}`, "", nil
			default:
				return 0, "", "", nil
			}
		}
		setup.mockTunnel.MockOpen = func(rwxssh.TunnelConfig) (rwxssh.TunnelResult, error) {
			return rwxssh.TunnelResult{LocalPort: 8310, Scheme: "http"}, nil
		}
		setup.mockTunnel.MockIsReady = func(int) bool { return false }
		var closeConfig rwxssh.TunnelCloseConfig
		setup.mockTunnel.MockClose = func(cfg rwxssh.TunnelCloseConfig) error {
			closeConfig = cfg
			return fmt.Errorf("control exit failed")
		}

		_, err := setup.service.BackgroundSandbox(cli.BackgroundSandboxConfig{
			Command: []string{"bin/server"}, Name: "web", TargetPort: 3100, RunID: "run-background", Json: true,
		})

		require.ErrorContains(t, err, `background process "web" stopped before port 3100 became ready`)
		require.ErrorContains(t, err, "stdout: /tmp/web.stdout; stderr: /tmp/web.stderr")
		require.ErrorContains(t, err, "additionally failed to close local tunnel: control exit failed")
		require.Equal(t, "web", closeConfig.Key)
		require.Equal(t, "run-background", closeConfig.RunID)
		require.NotEmpty(t, closeConfig.StateDirectory)
	})

	t.Run("stop closes the matching tunnel without syncing", func(t *testing.T) {
		setup, commands := setupBackground(t)
		setup.mockVCS.MockGetHeadError = fmt.Errorf("git should not be consulted")
		setup.mockSSH.MockExecuteCommandWithOutput = func(command string) (int, string, error) {
			*commands = append(*commands, command)
			return 0, `{"key":"web","status":"stopped"}`, nil
		}
		var closeConfig rwxssh.TunnelCloseConfig
		setup.mockTunnel.MockClose = func(cfg rwxssh.TunnelCloseConfig) error {
			closeConfig = cfg
			return nil
		}

		result, err := setup.service.StopSandboxBackground(cli.SandboxBackgroundConfig{
			Name: "web", RunID: "run-background", Json: true,
		})

		require.NoError(t, err)
		require.Equal(t, "stopped", result.Status)
		require.Equal(t, "web", closeConfig.Key)
		require.Equal(t, "run-background", closeConfig.RunID)
		require.True(t, slices.ContainsFunc(*commands, func(command string) bool {
			return strings.HasPrefix(command, "__rwx_sandbox_process_stop__ ")
		}))
		for _, command := range *commands {
			require.NotContains(t, command, "checkout -f")
		}
	})

	t.Run("does not open a tunnel when the agent lacks process directives", func(t *testing.T) {
		setup, _ := setupBackground(t)
		setup.mockSSH.MockExecuteCommandWithSeparateOutput = func(command string) (int, string, string, error) {
			if strings.HasPrefix(command, "__rwx_sandbox_process_start__ ") {
				return 127, "", "sh: " + command + ": command not found", nil
			}
			exitCode, err := setup.mockSSH.ExecuteCommand(command)
			return exitCode, "", "", err
		}
		setup.mockTunnel.MockOpen = func(rwxssh.TunnelConfig) (rwxssh.TunnelResult, error) {
			require.Fail(t, "tunnel must not open when process directives are unavailable")
			return rwxssh.TunnelResult{}, nil
		}

		_, err := setup.service.BackgroundSandbox(cli.BackgroundSandboxConfig{
			Command:    []string{"bin/server"},
			Name:       "web",
			TargetPort: 3000,
			RunID:      "run-preview-old-agent",
			Json:       true,
		})

		require.Error(t, err)
		require.EqualError(t, err, "background processes are not supported by this sandbox")
		require.NotContains(t, err.Error(), "__rwx_sandbox_")
		require.NotContains(t, setup.mockStderr.String(), "__rwx_sandbox_")
	})

	t.Run("returns background process diagnostics without exposing directives", func(t *testing.T) {
		setup, _ := setupBackground(t)
		setup.mockSSH.MockExecuteCommandWithSeparateOutput = func(command string) (int, string, string, error) {
			if strings.HasPrefix(command, "__rwx_sandbox_process_restart__ ") {
				return 1, "", `sandbox process "web" has no stored definition`, nil
			}
			exitCode, err := setup.mockSSH.ExecuteCommand(command)
			return exitCode, "", "", err
		}

		_, err := setup.service.RestartSandboxBackground(cli.SandboxBackgroundConfig{
			Name: "web", RunID: "run-background", Json: true,
		})

		require.EqualError(t, err, `sandbox agent failed to restart background process: sandbox process "web" has no stored definition`)
		require.NotContains(t, err.Error(), "__rwx_sandbox_")
	})

	t.Run("requires an already-running sandbox", func(t *testing.T) {
		setup := setupTest(t)
		setup.mockAPI.MockListSandboxRuns = func() (*api.ListSandboxRunsResult, error) {
			return &api.ListSandboxRunsResult{}, nil
		}

		_, err := setup.service.BackgroundSandbox(cli.BackgroundSandboxConfig{
			Command:    []string{"bin/server"},
			Name:       "web",
			TargetPort: 3000,
			Json:       true,
		})

		require.Error(t, err)
		require.Contains(t, err.Error(), "No active sandbox found")
		require.Contains(t, err.Error(), "rwx sandbox start")
	})
}

func TestService_TunnelSandbox(t *testing.T) {
	setupTunnel := func(t *testing.T) (*testSetup, *[]string) {
		t.Helper()
		setup := setupTest(t)
		setup.mockVCS.MockGetHeadError = fmt.Errorf("git should not be consulted")
		setup.mockAPI.MockGetSandboxConnectionInfo = func(id, token string) (api.SandboxConnectionInfo, error) {
			return api.SandboxConnectionInfo{
				Sandboxable:    true,
				Address:        "192.168.1.1:22",
				PrivateUserKey: sandboxPrivateTestKey,
				PublicHostKey:  sandboxPublicTestKey,
			}, nil
		}
		setup.mockSSH.MockConnect = func(string, ssh.ClientConfig) error { return nil }
		commands := []string{}
		setup.mockSSH.MockExecuteCommand = func(command string) (int, error) {
			commands = append(commands, command)
			return 0, nil
		}
		setup.mockSSH.MockExecuteCommandWithOutput = func(command string) (int, string, error) {
			commands = append(commands, command)
			if strings.HasPrefix(command, "__rwx_sandbox_process_status__ ") {
				return 0, `{"key":"web","status":"running","supportsPortReadyCheck":true}`, nil
			}
			return 0, "", nil
		}
		return setup, &commands
	}

	t.Run("opens a named tunnel for a running managed process without mutating it", func(t *testing.T) {
		setup, commands := setupTunnel(t)
		var tunnelConfig rwxssh.TunnelConfig
		setup.mockTunnel.MockOpen = func(cfg rwxssh.TunnelConfig) (rwxssh.TunnelResult, error) {
			tunnelConfig = cfg
			return rwxssh.TunnelResult{LocalPort: 8301, Scheme: cfg.Scheme}, nil
		}

		result, err := setup.service.TunnelSandbox(cli.TunnelSandboxConfig{
			Key:        "web",
			TargetPort: 3001,
			LocalPort:  8301,
			Scheme:     "https",
			RunID:      "run-sandbox",
			Json:       true,
		})

		require.NoError(t, err)
		require.Equal(t, "run-sandbox", result.RunID)
		require.Equal(t, "web", result.Key)
		require.Equal(t, 3001, result.TargetPort)
		require.Equal(t, 8301, result.LocalPort)
		require.Equal(t, "https", result.Scheme)
		require.Equal(t, "https://127.0.0.1:8301", result.URL)
		require.Equal(t, "web", tunnelConfig.Key)
		require.Equal(t, "run-sandbox", tunnelConfig.RunID)
		require.Equal(t, "192.168.1.1:22", tunnelConfig.Address)
		require.Equal(t, 3001, tunnelConfig.TargetPort)
		require.Equal(t, 8301, tunnelConfig.LocalPort)
		require.Equal(t, "https", tunnelConfig.Scheme)
		require.Contains(t, *commands, "__rwx_sandbox_port_ready__ 3001")
		require.True(t, slices.ContainsFunc(*commands, func(command string) bool {
			return strings.HasPrefix(command, "__rwx_sandbox_process_status__ ")
		}))
		for _, command := range *commands {
			require.NotContains(t, command, "checkout -f")
			require.NotContains(t, command, "__rwx_sandbox_process_start__")
			require.NotContains(t, command, "__rwx_sandbox_process_restart__")
			require.NotContains(t, command, "__rwx_sandbox_process_stop__")
		}
	})

	t.Run("falls back to local tunnel readiness when the process lacks sandbox-side support", func(t *testing.T) {
		setup, commands := setupTunnel(t)
		setup.mockSSH.MockExecuteCommandWithOutput = func(command string) (int, string, error) {
			*commands = append(*commands, command)
			if strings.HasPrefix(command, "__rwx_sandbox_process_status__ ") {
				return 0, `{"key":"web","status":"running"}`, nil
			}
			return 0, "", nil
		}
		setup.mockTunnel.MockOpen = func(cfg rwxssh.TunnelConfig) (rwxssh.TunnelResult, error) {
			return rwxssh.TunnelResult{LocalPort: 8301, Scheme: cfg.Scheme}, nil
		}
		localReadyChecks := 0
		setup.mockTunnel.MockIsReady = func(localPort int) bool {
			localReadyChecks++
			return true
		}

		_, err := setup.service.TunnelSandbox(cli.TunnelSandboxConfig{
			Key: "web", TargetPort: 3001, RunID: "run-sandbox", Json: true,
		})

		require.NoError(t, err)
		require.Equal(t, 1, localReadyChecks)
	})

	t.Run("explains how to start a missing managed process", func(t *testing.T) {
		setup, _ := setupTunnel(t)
		setup.mockSSH.MockExecuteCommandWithSeparateOutput = func(command string) (int, string, string, error) {
			if strings.HasPrefix(command, "__rwx_sandbox_process_status__ ") {
				return 1, "", `sandbox process "missing" was not found`, nil
			}
			return 0, "", "", nil
		}
		setup.mockTunnel.MockOpen = func(rwxssh.TunnelConfig) (rwxssh.TunnelResult, error) {
			require.Fail(t, "a missing process must not open a tunnel")
			return rwxssh.TunnelResult{}, nil
		}

		_, err := setup.service.TunnelSandbox(cli.TunnelSandboxConfig{
			Key: "missing", TargetPort: 3001, RunID: "run-sandbox", Json: true,
		})

		require.ErrorContains(t, err, `unable to use background process "missing"`)
		require.ErrorContains(t, err, `sandbox process "missing" was not found`)
		require.ErrorContains(t, err, "Start it with:\n  rwx sandbox background --id run-sandbox --key missing -- <command>")
	})

	for _, tc := range []struct {
		status     string
		runID      string
		configFile string
		selection  string
		workingDir string
	}{
		{status: "exited"},
		{status: "stopped", runID: "run-sandbox", selection: " --id run-sandbox"},
		{status: "exited", configFile: ".rwx/custom.yml", selection: " .rwx/custom.yml"},
		{status: "stopped", configFile: ".rwx/sandbox.yml", selection: " .rwx/sandbox.yml"},
		{status: "exited", configFile: ".rwx/custom sandbox.yml", selection: " '.rwx/custom sandbox.yml'"},
		{status: "stopped", configFile: ".rwx/custom.yml", selection: " custom.yml", workingDir: ".rwx"},
		{status: "exited", configFile: ".rwx/custom.yml", selection: " ../.rwx/custom.yml", workingDir: "app"},
		{status: "stopped", configFile: ".rwx/custom.yml", runID: "run-sandbox", selection: " --id run-sandbox"},
	} {
		t.Run("shows logs and start commands for managed process with status "+tc.status, func(t *testing.T) {
			setup, commands := setupTunnel(t)
			if tc.workingDir != "" {
				workingDir := filepath.Join(setup.tmp, tc.workingDir)
				require.NoError(t, os.MkdirAll(workingDir, 0o755))
				require.NoError(t, os.Chdir(workingDir))
			}
			setup.mockVCS.MockGetBranch = "main"
			configFile := setup.absConfig(".rwx/sandbox.yml")
			explicitConfig := ""
			if tc.configFile != "" {
				configFile = setup.absConfig(tc.configFile)
				explicitConfig = configFile
			}
			seedSandboxStorageMulti(t, setup.tmp, map[string]cli.SandboxSession{
				"main:" + configFile: {RunID: "run-sandbox", ConfigFile: configFile},
			})
			setup.mockSSH.MockExecuteCommandWithOutput = func(command string) (int, string, error) {
				*commands = append(*commands, command)
				if strings.HasPrefix(command, "__rwx_sandbox_process_status__ ") {
					return 0, fmt.Sprintf(`{"key":"rails-web","status":%q}`, tc.status), nil
				}
				return 0, "", nil
			}
			setup.mockTunnel.MockOpen = func(rwxssh.TunnelConfig) (rwxssh.TunnelResult, error) {
				require.Fail(t, "a non-running process must not open a tunnel")
				return rwxssh.TunnelResult{}, nil
			}

			_, err := setup.service.TunnelSandbox(cli.TunnelSandboxConfig{
				Key: "rails-web", TargetPort: 3001, RunID: tc.runID, ConfigFile: explicitConfig, Json: true,
			})

			require.EqualError(t, err, fmt.Sprintf(
				"background process \"rails-web\" is not running (status: %s)\n\nView logs with:\n  rwx sandbox background logs%s --key rails-web\n\nStart it with:\n  rwx sandbox background%s --key rails-web -- <command>",
				tc.status, tc.selection, tc.selection,
			))
		})
	}

	t.Run("validates the tunnel key and sandbox port", func(t *testing.T) {
		setup := setupTest(t)

		_, err := setup.service.TunnelSandbox(cli.TunnelSandboxConfig{Key: "../web", TargetPort: 3000})
		require.EqualError(t, err, "tunnel key may contain only letters, numbers, underscores, and hyphens")

		_, err = setup.service.TunnelSandbox(cli.TunnelSandboxConfig{Key: "web"})
		require.EqualError(t, err, "sandbox port must be between 1 and 65535")
	})
}

func TestService_LogsSandboxBackground(t *testing.T) {
	setupLogs := func(t *testing.T, processResponse string) (*testSetup, *[]string, *int) {
		t.Helper()
		setup := setupTest(t)
		setup.mockAPI.MockGetSandboxConnectionInfo = func(id, token string) (api.SandboxConnectionInfo, error) {
			return api.SandboxConnectionInfo{
				Sandboxable:    true,
				Address:        "192.168.1.1:22",
				PrivateUserKey: sandboxPrivateTestKey,
				PublicHostKey:  sandboxPublicTestKey,
			}, nil
		}
		connectCount := 0
		setup.mockSSH.MockConnect = func(string, ssh.ClientConfig) error {
			connectCount++
			return nil
		}
		commands := []string{}
		setup.mockSSH.MockExecuteCommand = func(command string) (int, error) {
			commands = append(commands, command)
			return 0, nil
		}
		setup.mockSSH.MockExecuteCommandWithSeparateOutput = func(command string) (int, string, string, error) {
			commands = append(commands, command)
			if strings.HasPrefix(command, "__rwx_sandbox_process_logs__ ") {
				return 0, processResponse, "", nil
			}
			return 0, "", "", nil
		}
		return setup, &commands, &connectCount
	}

	t.Run("returns the combined log path in JSON mode", func(t *testing.T) {
		setup, _, connectCount := setupLogs(t, `{
			"key":"web",
			"stdoutPath":"/tmp/web.stdout",
			"stderrPath":"/tmp/web.stderr",
			"logPath":"/tmp/web.log"
		}`)

		result, err := setup.service.LogsSandboxBackground(cli.SandboxBackgroundLogsConfig{
			Name: "web", RunID: "run-background", Json: true,
		})

		require.NoError(t, err)
		require.Equal(t, 1, *connectCount, "JSON logs should not reconnect to read the log file")
		require.Equal(t, "/tmp/web.log", result.LogPath)

		data, err := json.Marshal(result)
		require.NoError(t, err)
		var output map[string]any
		require.NoError(t, json.Unmarshal(data, &output))
		require.Equal(t, "/tmp/web.log", output["logPath"])
	})

	t.Run("decodes configured logs in JSON mode", func(t *testing.T) {
		setup, _, connectCount := setupLogs(t, `{
			"key":"api",
			"status":"available",
			"logsId":"configured-process-logs-id"
		}`)

		result, err := setup.service.LogsSandboxBackground(cli.SandboxBackgroundLogsConfig{
			Name: "api", RunID: "run-background", Json: true,
		})

		require.NoError(t, err)
		require.Equal(t, 1, *connectCount, "JSON logs should not reconnect or contact the logs server")
		require.Equal(t, "configured-process-logs-id", result.LogsID)
	})

	t.Run("returns a clear error when the response has no log source", func(t *testing.T) {
		setup, _, connectCount := setupLogs(t, `{
			"key":"api",
			"status":"not_found",
			"observedAt":"2026-08-27T19:00:00Z"
		}`)

		_, err := setup.service.LogsSandboxBackground(cli.SandboxBackgroundLogsConfig{
			Name: "api", RunID: "run-background",
		})

		require.EqualError(t, err, `logs for background process "api" are unavailable`)
		require.Equal(t, 1, *connectCount)
	})

	t.Run("streams a configured log snapshot with authorization and an escaped ID", func(t *testing.T) {
		logsID := "configured/process ?#"
		requestCount := 0
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			requestCount++
			require.Equal(t, http.MethodGet, r.Method)
			require.Equal(t, "/api/logs/configured%2Fprocess%20%3F%23/download", r.URL.EscapedPath())
			require.Empty(t, r.URL.RawQuery)
			require.Equal(t, "Bearer signed-logs-token", r.Header.Get("Authorization"))
			_, err := io.WriteString(w, "historical\ncurrent\n")
			require.NoError(t, err)
		}))
		defer server.Close()

		setup, commands, connectCount := setupLogs(t, fmt.Sprintf(`{
			"key":"api",
			"status":"available",
			"logsId":%q,
			"logPath":"/tmp/ad-hoc.log"
		}`, logsID))
		setup.mockAPI.MockGetLogDownloadRequest = func(runID string) (api.LogDownloadRequestResult, error) {
			require.Equal(t, "run-background", runID)
			return api.LogDownloadRequestResult{
				URL:   server.URL + "/archive/download?archive=true",
				Token: "signed-logs-token",
			}, nil
		}

		result, err := setup.service.LogsSandboxBackground(cli.SandboxBackgroundLogsConfig{
			Name: "api", RunID: "run-background",
		})

		require.NoError(t, err)
		require.Equal(t, logsID, result.LogsID)
		require.Equal(t, "historical\ncurrent\n", setup.mockStdout.String())
		require.Equal(t, 1, requestCount)
		require.Equal(t, 1, *connectCount, "configured logs should not reconnect over SSH")
		require.NotContains(t, strings.Join(*commands, "\n"), "tail -n +1")
	})

	t.Run("returns a Cloud authorization failure", func(t *testing.T) {
		setup, _, connectCount := setupLogs(t, `{
			"key":"api",
			"status":"available",
			"logsId":"configured-process-logs-id"
		}`)
		setup.mockAPI.MockGetLogDownloadRequest = func(runID string) (api.LogDownloadRequestResult, error) {
			require.Equal(t, "run-background", runID)
			return api.LogDownloadRequestResult{}, fmt.Errorf("authorization denied")
		}

		_, err := setup.service.LogsSandboxBackground(cli.SandboxBackgroundLogsConfig{
			Name: "api", RunID: "run-background",
		})

		require.EqualError(t, err, "unable to authorize configured sandbox process logs: authorization denied")
		require.Equal(t, 1, *connectCount)
	})

	t.Run("returns a logs-server failure", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusBadGateway)
		}))
		defer server.Close()

		setup, _, _ := setupLogs(t, `{
			"key":"api",
			"status":"available",
			"logsId":"configured-process-logs-id"
		}`)
		setup.mockAPI.MockGetLogDownloadRequest = func(string) (api.LogDownloadRequestResult, error) {
			return api.LogDownloadRequestResult{URL: server.URL + "/archive/download", Token: "signed-logs-token"}, nil
		}

		_, err := setup.service.LogsSandboxBackground(cli.SandboxBackgroundLogsConfig{
			Name: "api", RunID: "run-background",
		})

		require.EqualError(t, err, "unable to read configured sandbox process logs: logs server returned 502 Bad Gateway")
	})

	t.Run("follows configured logs until its context is canceled", func(t *testing.T) {
		requestStarted := make(chan struct{})
		requestCanceled := make(chan struct{})
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			require.Equal(t, "/api/logs/configured-process-logs-id", r.URL.EscapedPath())
			require.Equal(t, "Bearer signed-logs-token", r.Header.Get("Authorization"))
			flusher, ok := w.(http.Flusher)
			require.True(t, ok)
			_, err := io.WriteString(w, "historical\n")
			require.NoError(t, err)
			flusher.Flush()
			_, err = io.WriteString(w, "live\n")
			require.NoError(t, err)
			flusher.Flush()
			close(requestStarted)
			<-r.Context().Done()
			close(requestCanceled)
		}))
		defer server.Close()

		setup, _, connectCount := setupLogs(t, `{
			"key":"api",
			"status":"available",
			"logsId":"configured-process-logs-id"
		}`)
		setup.mockAPI.MockGetLogDownloadRequest = func(string) (api.LogDownloadRequestResult, error) {
			return api.LogDownloadRequestResult{URL: server.URL + "/archive/download", Token: "signed-logs-token"}, nil
		}
		stdoutReader, stdoutWriter := io.Pipe()
		defer stdoutReader.Close()
		defer stdoutWriter.Close()
		setup.service.Stdout = stdoutWriter
		streamedOutput := make(chan string, 1)
		go func() {
			output := make([]byte, len("historical\nlive\n"))
			_, err := io.ReadFull(stdoutReader, output)
			if err != nil {
				streamedOutput <- ""
				return
			}
			streamedOutput <- string(output)
		}()
		ctx, cancel := context.WithCancel(context.Background())
		resultCh := make(chan error, 1)
		go func() {
			_, err := setup.service.LogsSandboxBackground(cli.SandboxBackgroundLogsConfig{
				Context: ctx, Name: "api", RunID: "run-background", Follow: true,
			})
			resultCh <- err
		}()

		select {
		case <-requestStarted:
		case <-time.After(5 * time.Second):
			t.Fatal("timed out waiting for configured log stream")
		}
		select {
		case output := <-streamedOutput:
			require.Equal(t, "historical\nlive\n", output)
		case <-time.After(5 * time.Second):
			t.Fatal("timed out waiting for historical configured log output")
		}
		cancel()
		select {
		case err := <-resultCh:
			require.NoError(t, err)
		case <-time.After(5 * time.Second):
			t.Fatal("configured log follow did not stop after cancellation")
		}
		select {
		case <-requestCanceled:
		case <-time.After(5 * time.Second):
			t.Fatal("logs-server request context was not canceled")
		}
		require.Equal(t, 1, *connectCount, "configured follow should not reconnect over SSH")
	})

	t.Run("prefers the combined log for a one-shot read", func(t *testing.T) {
		setup, commands, connectCount := setupLogs(t, `{
			"key":"web",
			"stdoutPath":"/tmp/web.stdout",
			"stderrPath":"/tmp/web.stderr",
			"logPath":"/tmp/web.log"
		}`)

		_, err := setup.service.LogsSandboxBackground(cli.SandboxBackgroundLogsConfig{
			Name: "web", RunID: "run-background",
		})

		require.NoError(t, err)
		require.Equal(t, 2, *connectCount, "logs should reconnect after releasing the sandbox lock")
		require.Equal(t, "tail -n +1 -- '/tmp/web.log'", (*commands)[len(*commands)-1])
		require.NotContains(t, (*commands)[len(*commands)-1], "/tmp/web.stdout")
		require.NotContains(t, (*commands)[len(*commands)-1], "/tmp/web.stderr")
	})

	for _, testCase := range []struct {
		name            string
		processResponse string
	}{
		{
			name:            "uses legacy logs when logPath is absent",
			processResponse: `{"key":"web","stdoutPath":"/tmp/web.stdout","stderrPath":"/tmp/web.stderr"}`,
		},
		{
			name:            "uses legacy logs when logPath is empty",
			processResponse: `{"key":"web","stdoutPath":"/tmp/web.stdout","stderrPath":"/tmp/web.stderr","logPath":""}`,
		},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			setup, commands, _ := setupLogs(t, testCase.processResponse)

			_, err := setup.service.LogsSandboxBackground(cli.SandboxBackgroundLogsConfig{
				Name: "web", RunID: "run-background",
			})

			require.NoError(t, err)
			require.Equal(t,
				"printf '%s\\n' '--- stdout ---'; tail -n +1 -- '/tmp/web.stdout'; printf '%s\\n' '--- stderr ---'; tail -n +1 -- '/tmp/web.stderr'",
				(*commands)[len(*commands)-1],
			)
		})
	}

	t.Run("follows the combined log after reconnecting", func(t *testing.T) {
		setup, commands, connectCount := setupLogs(t, `{
			"key":"web",
			"stdoutPath":"/tmp/web.stdout",
			"stderrPath":"/tmp/web.stderr",
			"logPath":"/tmp/web.log"
		}`)
		setup.recordSSHClients()
		execute := setup.mockSSH.MockExecuteCommand
		setup.mockSSH.MockExecuteCommand = func(command string) (int, error) {
			if strings.HasPrefix(command, "tail ") {
				require.Len(t, setup.sshClients, 2)
				require.Equal(t, 1, setup.sshClients[0].closeCount, "release the locked connection before streaming")
				require.Zero(t, setup.sshClients[1].closeCount)
			}
			return execute(command)
		}

		_, err := setup.service.LogsSandboxBackground(cli.SandboxBackgroundLogsConfig{
			Name: "web", RunID: "run-background", Follow: true,
		})

		require.NoError(t, err)
		require.Equal(t, 2, *connectCount, "follow should resume on a fresh SSH connection")
		require.Len(t, setup.sshClients, 2)
		require.Equal(t, 1, setup.sshClients[0].connectCount)
		require.Equal(t, 1, setup.sshClients[1].connectCount)
		require.Equal(t, 1, setup.sshClients[0].closeCount)
		require.Equal(t, 1, setup.sshClients[1].closeCount)
		require.Equal(t, []string{"tail -n +1 -F -- '/tmp/web.log'"}, setup.sshClients[1].commands)
		require.Equal(t, "tail -n +1 -F -- '/tmp/web.log'", (*commands)[len(*commands)-1])
		require.NotContains(t, (*commands)[len(*commands)-1], "/tmp/web.stdout")
		require.NotContains(t, (*commands)[len(*commands)-1], "/tmp/web.stderr")
	})

	t.Run("returns a combined log read failure without falling back", func(t *testing.T) {
		setup, commands, _ := setupLogs(t, `{
			"key":"web",
			"stdoutPath":"/tmp/web.stdout",
			"stderrPath":"/tmp/web.stderr",
			"logPath":"/tmp/web.log"
		}`)
		setup.mockSSH.MockExecuteCommand = func(command string) (int, error) {
			*commands = append(*commands, command)
			if strings.HasPrefix(command, "tail -n +1 -- ") {
				return -1, fmt.Errorf("remote read failed: permission denied")
			}
			return 0, nil
		}

		_, err := setup.service.LogsSandboxBackground(cli.SandboxBackgroundLogsConfig{
			Name: "web", RunID: "run-background",
		})

		require.EqualError(t, err, "failed to read sandbox process logs: remote read failed: permission denied")
		logReadCommands := slices.DeleteFunc(slices.Clone(*commands), func(command string) bool {
			return !strings.HasPrefix(command, "tail -n +1 -- ")
		})
		require.Equal(t, []string{"tail -n +1 -- '/tmp/web.log'"}, logReadCommands)
		require.NotContains(t, strings.Join(*commands, "\n"), "/tmp/web.stdout")
		require.NotContains(t, strings.Join(*commands, "\n"), "/tmp/web.stderr")
	})
}

func TestService_ExecSandbox_Sync(t *testing.T) {
	t.Run("returns clear error when local HEAD is unavailable", func(t *testing.T) {
		setup := setupTest(t)

		runID := "run-no-local-head"
		address := "192.168.1.1:22"
		setup.mockVCS.MockGetHeadError = fmt.Errorf("not a git repository")

		setup.mockAPI.MockGetSandboxConnectionInfo = func(id, token string) (api.SandboxConnectionInfo, error) {
			return api.SandboxConnectionInfo{
				Sandboxable:    true,
				Address:        address,
				PrivateUserKey: sandboxPrivateTestKey,
				PublicHostKey:  sandboxPublicTestKey,
			}, nil
		}
		setup.mockSSH.MockConnect = func(addr string, _ ssh.ClientConfig) error {
			return nil
		}
		setup.mockSSH.MockExecuteCommand = func(cmd string) (int, error) {
			return 0, nil
		}

		_, err := setup.service.ExecSandbox(cli.ExecSandboxConfig{
			ConfigFile: setup.absConfig(".rwx/sandbox.yml"),
			Command:    []string{"echo", "hello"},
			RunID:      runID,
			Json:       true,
		})

		require.Error(t, err)
		require.Contains(t, err.Error(), "sandbox push requires a repository with a resolvable working copy")
		require.Contains(t, err.Error(), "not a git repository")
	})

	t.Run("fails with the backend's hint when a VCS dependency is missing", func(t *testing.T) {
		setup := setupTest(t)

		setup.mockVCS.MockMissingDependency = &vcs.MissingDependencyError{Name: "jj", Hint: "install jj"}
		setup.mockVCS.MockGetHeadCommit = func() (string, error) {
			require.FailNow(t, "the head should not be resolved without the backend's executable")
			return "", nil
		}

		_, err := setup.service.ExecSandbox(cli.ExecSandboxConfig{
			ConfigFile: setup.absConfig(".rwx/sandbox.yml"),
			Command:    []string{"echo", "hello"},
			RunID:      "run-missing-jj",
			Json:       true,
		})

		require.Error(t, err)
		require.Contains(t, err.Error(), "sandbox push requires a repository with a resolvable working copy: jj is not installed\ninstall jj")
		var missing *vcs.MissingDependencyError
		require.ErrorAs(t, err, &missing)
		require.ErrorIs(t, err, errors.ErrMissingDependency)
	})

	t.Run("syncs changes", func(t *testing.T) {
		setup := setupTest(t)

		runID := "run-sync-123"
		address := "192.168.1.1:22"
		patchApplied := false
		var appliedPatch []byte

		setup.mockAPI.MockGetSandboxConnectionInfo = func(id, token string) (api.SandboxConnectionInfo, error) {
			return api.SandboxConnectionInfo{
				Sandboxable:    true,
				Address:        address,
				PrivateUserKey: sandboxPrivateTestKey,
				PublicHostKey:  sandboxPublicTestKey,
			}, nil
		}

		setup.mockSSH.MockConnect = func(addr string, _ ssh.ClientConfig) error {
			return nil
		}

		setup.mockVCS.MockGenerateDirtyPatches = func() (vcs.DirtyPatches, error) {
			return vcs.DirtyPatches{Unstaged: []byte("diff --git a/file.txt b/file.txt\n")}, nil
		}

		setup.mockSSH.MockExecuteCommandWithOutput = func(command string) (int, string, error) {
			// Return empty for git diff --name-only and ls-files (no dirty files on sandbox)
			return 0, "", nil
		}

		setup.mockSSH.MockExecuteCommandWithStdinAndCombinedOutput = func(command string, stdin io.Reader) (int, string, error) {
			requireSandboxWorktreeRootCommand(t, command, "git apply --allow-empty -")
			appliedPatch, _ = io.ReadAll(stdin)
			patchApplied = true
			return 0, "", nil
		}

		setup.mockSSH.MockExecuteCommand = func(cmd string) (int, error) {
			return 0, nil
		}

		result, err := setup.service.ExecSandbox(cli.ExecSandboxConfig{
			ConfigFile: setup.absConfig(".rwx/sandbox.yml"),
			Command:    []string{"echo", "hello"},
			RunID:      runID,
			Json:       true,
		})

		require.NoError(t, err)
		require.Equal(t, runID, result.RunID)
		require.Equal(t, 0, result.ExitCode)
		require.True(t, patchApplied)
		require.Equal(t, "diff --git a/file.txt b/file.txt\n", string(appliedPatch))
	})

	t.Run("skips sync when no changes", func(t *testing.T) {
		setup := setupTest(t)

		runID := "run-no-changes-123"
		address := "192.168.1.1:22"
		syncPatchApplied := false

		setup.mockAPI.MockGetSandboxConnectionInfo = func(id, token string) (api.SandboxConnectionInfo, error) {
			return api.SandboxConnectionInfo{
				Sandboxable:    true,
				Address:        address,
				PrivateUserKey: sandboxPrivateTestKey,
				PublicHostKey:  sandboxPublicTestKey,
			}, nil
		}

		setup.mockSSH.MockConnect = func(addr string, _ ssh.ClientConfig) error {
			return nil
		}

		setup.mockVCS.MockGeneratePatch = func(pathspec []string) ([]byte, *vcs.LFSChangedFilesMetadata, error) {
			return nil, nil, nil // No changes
		}

		setup.mockSSH.MockExecuteCommandWithOutput = func(command string) (int, string, error) {
			return 0, "", nil
		}

		setup.mockSSH.MockExecuteCommandWithStdin = func(command string, stdin io.Reader) (int, error) {
			syncPatchApplied = true
			return 0, nil
		}

		setup.mockSSH.MockExecuteCommand = func(cmd string) (int, error) {
			return 0, nil
		}

		// Pull mocks (no changes on sandbox)
		setup.mockSSH.MockExecuteCommandWithOutput = func(cmd string) (int, string, error) {
			return 0, "", nil
		}

		result, err := setup.service.ExecSandbox(cli.ExecSandboxConfig{
			ConfigFile: setup.absConfig(".rwx/sandbox.yml"),
			Command:    []string{"echo", "hello"},
			RunID:      runID,
			Json:       true,
		})

		require.NoError(t, err)
		require.Equal(t, runID, result.RunID)
		require.Equal(t, 0, result.ExitCode)
		require.False(t, syncPatchApplied)
	})

	t.Run("creates sync ref even when no local changes", func(t *testing.T) {
		// When there are no local changes, sync returns early but must still
		// create refs/rwx-sync so pull has a valid baseline to diff against.
		setup := setupTest(t)

		runID := "run-no-changes-ref"
		address := "192.168.1.1:22"
		createdSyncRef := false

		setup.mockAPI.MockGetSandboxConnectionInfo = func(id, token string) (api.SandboxConnectionInfo, error) {
			return api.SandboxConnectionInfo{
				Sandboxable:    true,
				Address:        address,
				PrivateUserKey: sandboxPrivateTestKey,
				PublicHostKey:  sandboxPublicTestKey,
			}, nil
		}

		setup.mockSSH.MockConnect = func(addr string, _ ssh.ClientConfig) error {
			return nil
		}

		setup.mockVCS.MockGeneratePatch = func(pathspec []string) ([]byte, *vcs.LFSChangedFilesMetadata, error) {
			return nil, nil, nil // No changes
		}

		setup.mockSSH.MockExecuteCommandWithOutput = func(cmd string) (int, string, error) {
			return 0, "", nil
		}

		var commandOrder []string
		setup.mockSSH.MockExecuteCommand = func(cmd string) (int, error) {
			commandOrder = append(commandOrder, cmd)
			if strings.Contains(cmd, "update-ref refs/rwx-sync HEAD") {
				createdSyncRef = true
			}
			return 0, nil
		}

		result, err := setup.service.ExecSandbox(cli.ExecSandboxConfig{
			ConfigFile: setup.absConfig(".rwx/sandbox.yml"),
			Command:    []string{"echo", "hello"},
			RunID:      runID,
			Json:       true,
		})

		require.NoError(t, err)
		require.Equal(t, 0, result.ExitCode)
		require.True(t, createdSyncRef, "sync should create refs/rwx-sync even with no local changes")

		snapshotIdx := -1
		for i, cmd := range commandOrder {
			if strings.Contains(cmd, "update-ref refs/rwx-sync HEAD") && strings.Contains(cmd, "commit --allow-empty") {
				snapshotIdx = i
				break
			}
		}
		require.NotEqual(t, -1, snapshotIdx, "sync snapshot command should be present")
		require.Contains(t, commandOrder[snapshotIdx], "-c core.hooksPath=/dev/null")
		require.Contains(t, commandOrder[snapshotIdx], "commit --allow-empty --no-verify")
		require.Greater(t, snapshotIdx, 0, "sync snapshot should not be first command")
		require.Equal(t, "__rwx_sandbox_sync_start__", commandOrder[snapshotIdx-1])
		require.Less(t, snapshotIdx, len(commandOrder)-1, "sync snapshot should not be last command")
		require.Equal(t, "__rwx_sandbox_sync_end__", commandOrder[snapshotIdx+1])
	})

	t.Run("returns error for LFS files without syncing non-LFS changes", func(t *testing.T) {
		setup := setupTest(t)

		runID := "run-lfs-123"
		address := "192.168.1.1:22"
		syncPatchApplied := false
		commandExecuted := false

		setup.mockAPI.MockGetSandboxConnectionInfo = func(id, token string) (api.SandboxConnectionInfo, error) {
			return api.SandboxConnectionInfo{
				Sandboxable:    true,
				Address:        address,
				PrivateUserKey: sandboxPrivateTestKey,
				PublicHostKey:  sandboxPublicTestKey,
			}, nil
		}

		setup.mockSSH.MockConnect = func(addr string, _ ssh.ClientConfig) error {
			return nil
		}

		setup.mockVCS.MockGenerateDirtyPatches = func() (vcs.DirtyPatches, error) {
			return vcs.DirtyPatches{
				Staged:          []byte("diff --git a/non-lfs.txt b/non-lfs.txt\n"),
				LFSChangedFiles: &vcs.LFSChangedFilesMetadata{Files: []string{"large.bin"}, Count: 1},
			}, nil
		}

		setup.mockSSH.MockExecuteCommandWithStdinAndCombinedOutput = func(command string, stdin io.Reader) (int, string, error) {
			syncPatchApplied = true
			return 0, "", nil
		}

		var commands []string
		setup.mockSSH.MockExecuteCommand = func(cmd string) (int, error) {
			commands = append(commands, cmd)
			if cmd == "echo hello" {
				commandExecuted = true
			}
			return 0, nil
		}

		// Pull mocks (no changes on sandbox)
		setup.mockSSH.MockExecuteCommandWithOutput = func(cmd string) (int, string, error) {
			return 0, "", nil
		}

		result, err := setup.service.ExecSandbox(cli.ExecSandboxConfig{
			ConfigFile: setup.absConfig(".rwx/sandbox.yml"),
			Command:    []string{"echo", "hello"},
			RunID:      runID,
			Json:       false,
		})

		require.Nil(t, result)
		require.Error(t, err)
		require.True(t, errors.Is(err, errors.ErrPatch))
		require.False(t, syncPatchApplied)
		require.False(t, commandExecuted)
		require.Contains(t, err.Error(), "1 LFS file(s) changed locally and cannot be synced to the sandbox:")
		require.Contains(t, err.Error(), "  large.bin")
		require.Contains(t, err.Error(), "To recover, push your changes and reset the sandbox.")
		require.NotContains(t, setup.mockStderr.String(), "Warning:")
		snapshotTaken := false
		for _, cmd := range commands {
			if strings.Contains(cmd, "commit --allow-empty") && strings.Contains(cmd, "update-ref refs/rwx-sync HEAD") {
				snapshotTaken = true
				break
			}
		}
		require.False(t, snapshotTaken, "LFS error path should not snapshot refs/rwx-sync")
	})

	t.Run("returns error when git apply fails", func(t *testing.T) {
		setup := setupTest(t)

		runID := "run-apply-fail-123"
		address := "192.168.1.1:22"

		setup.mockAPI.MockGetSandboxConnectionInfo = func(id, token string) (api.SandboxConnectionInfo, error) {
			return api.SandboxConnectionInfo{
				Sandboxable:    true,
				Address:        address,
				PrivateUserKey: sandboxPrivateTestKey,
				PublicHostKey:  sandboxPublicTestKey,
			}, nil
		}

		setup.mockSSH.MockConnect = func(addr string, _ ssh.ClientConfig) error {
			return nil
		}

		setup.mockVCS.MockGenerateDirtyPatches = func() (vcs.DirtyPatches, error) {
			return vcs.DirtyPatches{Unstaged: []byte("invalid patch")}, nil
		}

		setup.mockSSH.MockExecuteCommand = func(cmd string) (int, error) {
			return 0, nil
		}

		setup.mockSSH.MockExecuteCommandWithOutput = func(cmd string) (int, string, error) {
			return 0, "", nil
		}

		setup.mockSSH.MockExecuteCommandWithStdinAndCombinedOutput = func(command string, stdin io.Reader) (int, string, error) {
			return 1, "error: patch failed", nil // git apply failed
		}

		_, err := setup.service.ExecSandbox(cli.ExecSandboxConfig{
			ConfigFile: setup.absConfig(".rwx/sandbox.yml"),
			Command:    []string{"echo", "hello"},
			RunID:      runID,
			Json:       true,
		})

		require.Error(t, err)
		require.Contains(t, err.Error(), "git apply failed")
	})

	t.Run("resets before command and leaves sandbox state after pull", func(t *testing.T) {
		setup := setupTest(t)

		runID := "run-sync-123"
		address := "192.168.1.1:22"
		sandboxPatch := "diff --git a/generated.txt b/generated.txt\nnew file mode 100644\nindex 0000000..3e75765\n--- /dev/null\n+++ b/generated.txt\n@@ -0,0 +1 @@\n+generated\n"
		var commandOrder []string
		var stdinCommandOrder []string
		pulledPatchApplied := false

		setup.mockAPI.MockGetSandboxConnectionInfo = func(id, token string) (api.SandboxConnectionInfo, error) {
			return api.SandboxConnectionInfo{
				Sandboxable:    true,
				Address:        address,
				PrivateUserKey: sandboxPrivateTestKey,
				PublicHostKey:  sandboxPublicTestKey,
			}, nil
		}

		setup.mockSSH.MockConnect = func(addr string, _ ssh.ClientConfig) error {
			return nil
		}

		setup.mockVCS.MockGenerateDirtyPatches = func() (vcs.DirtyPatches, error) {
			return vcs.DirtyPatches{Unstaged: []byte("diff --git a/file.txt b/file.txt\n")}, nil
		}

		setup.mockSSH.MockExecuteCommand = func(cmd string) (int, error) {
			commandOrder = append(commandOrder, cmd)
			return 0, nil
		}

		setup.mockSSH.MockExecuteCommandWithOutput = func(cmd string) (int, string, error) {
			commandOrder = append(commandOrder, cmd)
			if isSandboxPullDiffCommand(cmd) {
				return 0, sandboxPatch, nil
			}
			return 0, "", nil
		}

		setup.mockSSH.MockExecuteCommandWithStdinAndCombinedOutput = func(command string, stdin io.Reader) (int, string, error) {
			stdinCommandOrder = append(stdinCommandOrder, command)
			return 0, "", nil
		}
		setup.mockVCS.MockApplyPatch = func(patch []byte) *exec.Cmd {
			require.Equal(t, sandboxPatch, string(patch))
			pulledPatchApplied = true
			return exec.Command("true")
		}

		result, err := setup.service.ExecSandbox(cli.ExecSandboxConfig{
			ConfigFile: setup.absConfig(".rwx/sandbox.yml"),
			Command:    []string{"echo", "hello"},
			RunID:      runID,
			Json:       true,
		})

		require.NoError(t, err)
		require.Equal(t, runID, result.RunID)
		require.Equal(t, 0, result.ExitCode)
		require.Equal(t, []string{"generated.txt"}, result.PulledFiles)
		require.True(t, pulledPatchApplied, "command-created changes should be applied locally")
		require.Equal(t, "__rwx_sandbox_lock_requested__", commandOrder[0])
		require.Contains(t, commandOrder, "__rwx_sandbox_sync_start__")
		require.Contains(t, commandOrder, "echo hello")
		// git apply uses stdin method
		require.GreaterOrEqual(t, len(stdinCommandOrder), 1)
		requireSandboxWorktreeRootCommand(t, stdinCommandOrder[0], "git apply --allow-empty -")
		// A reused sandbox should be normalized before the user command, then left
		// untouched after its changes have been pulled back.
		cleanIndexes := []int{}
		execIdx := slices.Index(commandOrder, "echo hello")
		pullIdx := slices.IndexFunc(commandOrder, isSandboxPullDiffCommand)
		for i, cmd := range commandOrder {
			if strings.Contains(cmd, "git clean -fd >/dev/null 2>&1") {
				requireSandboxWorktreeRootCommand(t, cmd, "git clean -fd >/dev/null 2>&1")
				cleanIndexes = append(cleanIndexes, i)
			}
		}
		require.Len(t, cleanIndexes, 1, "sandbox should be cleaned exactly once")
		require.Less(t, cleanIndexes[0], execIdx, "sandbox should be cleaned before the user command")
		require.Less(t, execIdx, pullIdx, "sandbox changes should be pulled after the user command")
		for _, cmd := range commandOrder[pullIdx+1:] {
			require.NotContains(t, cmd, "git clean", "sandbox should not be cleaned after pull")
			require.NotContains(t, cmd, "git checkout", "sandbox should not be reset after pull")
		}

		// Snapshot and reset git commands must be wrapped in sync markers
		// so they don't appear in task logs. Find the sync block that contains them.
		snapshotIdx := -1
		resetIdx := -1
		for i, cmd := range commandOrder {
			if strings.Contains(cmd, "git update-ref -d refs/rwx-sync") {
				snapshotIdx = i
			}
			if strings.Contains(cmd, "git reset --mixed HEAD~1") {
				resetIdx = i
			}
		}
		require.NotEqual(t, -1, snapshotIdx, "snapshot command should be present")
		require.NotEqual(t, -1, resetIdx, "reset command should be present")

		// Walk backward from snapshot to find sync start
		foundStart := false
		for j := snapshotIdx - 1; j >= 0; j-- {
			if commandOrder[j] == "__rwx_sandbox_sync_start__" {
				foundStart = true
				break
			}
			if commandOrder[j] == "__rwx_sandbox_sync_end__" {
				break // Hit end of a different sync block
			}
		}
		require.True(t, foundStart, "snapshot/reset commands should be preceded by sync start marker")

		// Walk forward from reset to find sync end
		foundEnd := false
		for j := resetIdx + 1; j < len(commandOrder); j++ {
			if commandOrder[j] == "__rwx_sandbox_sync_end__" {
				foundEnd = true
				break
			}
			if commandOrder[j] == "__rwx_sandbox_sync_start__" {
				break // Hit start of a different sync block
			}
		}
		require.True(t, foundEnd, "snapshot/reset commands should be followed by sync end marker")
	})

	t.Run("prepares sandbox from local git head and pushes missing commits", func(t *testing.T) {
		setup := setupTest(t)

		runID := "run-git-state-sync"
		address := "192.168.1.1:22"
		localHead := "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

		setup.mockVCS.MockGetHead = localHead
		setup.mockVCS.MockGetBranch = "feature/sync"
		setup.mockVCS.MockGenerateDirtyPatches = func() (vcs.DirtyPatches, error) {
			return vcs.DirtyPatches{
				Staged:   []byte("staged-patch"),
				Unstaged: []byte("unstaged-patch"),
			}, nil
		}

		var commandOrder []string
		var pushOpts vcs.PushRefOptions
		setup.mockVCS.MockPushRef = func(opts vcs.PushRefOptions) error {
			pushOpts = opts
			commandOrder = append(commandOrder, "git push "+opts.Remote+" "+opts.Refspec)
			return nil
		}

		setup.mockAPI.MockGetSandboxConnectionInfo = func(id, token string) (api.SandboxConnectionInfo, error) {
			return api.SandboxConnectionInfo{
				Sandboxable:    true,
				Address:        address,
				PrivateUserKey: sandboxPrivateTestKey,
				PublicHostKey:  sandboxPublicTestKey,
			}, nil
		}

		setup.mockSSH.MockConnect = func(addr string, _ ssh.ClientConfig) error {
			return nil
		}

		catFileChecks := 0
		setup.mockSSH.MockExecuteCommand = func(cmd string) (int, error) {
			commandOrder = append(commandOrder, cmd)
			switch {
			case strings.Contains(cmd, "rev-parse --verify -q refs/rwx-sync"):
				return 1, nil
			case strings.Contains(cmd, "cat-file -e"):
				catFileChecks++
				if catFileChecks < 3 {
					return 1, nil
				}
				return 0, nil
			default:
				return 0, nil
			}
		}

		setup.mockSSH.MockExecuteCommandWithOutput = func(cmd string) (int, string, error) {
			commandOrder = append(commandOrder, cmd)
			switch {
			case strings.Contains(cmd, "git ls-files") && strings.Contains(cmd, "--others"):
				return 0, "", nil
			case isSandboxPullDiffCommand(cmd):
				return 0, "", nil
			default:
				return 0, "", nil
			}
		}

		var stdinCommands []string
		var stdinPayloads []string
		setup.mockSSH.MockExecuteCommandWithStdinAndCombinedOutput = func(command string, stdin io.Reader) (int, string, error) {
			commandOrder = append(commandOrder, command)
			data, _ := io.ReadAll(stdin)
			stdinCommands = append(stdinCommands, command)
			stdinPayloads = append(stdinPayloads, string(data))
			return 0, "", nil
		}

		result, err := setup.service.ExecSandbox(cli.ExecSandboxConfig{
			ConfigFile: setup.absConfig(".rwx/sandbox.yml"),
			Command:    []string{"echo", "hello"},
			RunID:      runID,
			Json:       true,
		})

		require.NoError(t, err)
		require.Equal(t, runID, result.RunID)
		require.Contains(t, pushOpts.Remote, "rwx-cli@rwx-sandbox-")
		require.True(t, strings.HasSuffix(pushOpts.Remote, ":."))
		require.Equal(t, "+"+localHead+":refs/rwx/sync-push", pushOpts.Refspec)
		require.Len(t, pushOpts.Env, 2)
		require.Contains(t, pushOpts.Env[0], "GIT_SSH_COMMAND=ssh")
		require.Contains(t, pushOpts.Env[0], "-F /dev/null")
		require.Contains(t, pushOpts.Env[0], "HostName=192.168.1.1")
		require.Contains(t, pushOpts.Env[0], "HostKeyAlias=rwx-sandbox-")
		require.Contains(t, pushOpts.Env[0], "StrictHostKeyChecking=yes")
		require.Contains(t, pushOpts.Env[0], "-p 22")
		require.Equal(t, "GIT_LFS_SKIP_PUSH=1", pushOpts.Env[1])
		commandText := strings.Join(commandOrder, "\n")
		require.Contains(t, commandText, "repo_root=$(git rev-parse --show-toplevel)")
		require.Contains(t, commandText, "git fetch --prune origin")
		require.Contains(t, commandText, "git checkout -f -B")
		require.Contains(t, commandText, "git update-index -q --refresh >/dev/null 2>&1; ")
		require.Less(t, strings.Index(commandText, "update-index -q --refresh"), strings.Index(commandText, "git checkout -f -B"), "the index must be refreshed before the forced checkout")
		require.Contains(t, commandText, `git read-tree -m "$index_tree"`)
		require.Contains(t, commandText, "feature/sync")
		require.Contains(t, commandText, localHead)
		require.Contains(t, commandText, "git write-tree")
		require.Contains(t, commandText, "git clean -fd")
		for i, cmd := range commandOrder {
			if strings.Contains(cmd, "cat-file -e") {
				requireCommandWrappedBySyncMarkers(t, commandOrder, i)
			}
		}
		firstProbeIndex := slices.IndexFunc(commandOrder, func(cmd string) bool {
			return strings.Contains(cmd, "cat-file -e")
		})
		require.NotEqual(t, -1, firstProbeIndex)
		gitDirIndex := slices.IndexFunc(commandOrder, func(cmd string) bool {
			return strings.Contains(cmd, "test -d .git")
		})
		fetchIndex := slices.IndexFunc(commandOrder, func(cmd string) bool {
			return strings.Contains(cmd, "git fetch --prune origin")
		})
		postFetchProbeIndex := -1
		for i := fetchIndex + 1; i < len(commandOrder); i++ {
			if strings.Contains(commandOrder[i], "cat-file -e") {
				postFetchProbeIndex = i
				break
			}
		}
		require.NotEqual(t, -1, gitDirIndex)
		require.NotEqual(t, -1, fetchIndex)
		require.NotEqual(t, -1, postFetchProbeIndex)
		require.Less(t, gitDirIndex, firstProbeIndex)
		require.Equal(t, "__rwx_sandbox_sync_start__", commandOrder[gitDirIndex-1])
		require.Equal(t, "__rwx_sandbox_sync_end__", commandOrder[postFetchProbeIndex+1])
		require.NotContains(t, commandOrder[gitDirIndex+1:postFetchProbeIndex], "__rwx_sandbox_sync_start__")
		require.NotContains(t, commandOrder[gitDirIndex+1:postFetchProbeIndex], "__rwx_sandbox_sync_end__")

		pushIndex := slices.IndexFunc(commandOrder, func(cmd string) bool {
			return strings.HasPrefix(cmd, "git push ")
		})
		require.NotEqual(t, -1, pushIndex)
		finalProbeIndex := -1
		for i := pushIndex + 1; i < len(commandOrder); i++ {
			if strings.Contains(commandOrder[i], "cat-file -e") {
				finalProbeIndex = i
				break
			}
		}
		require.NotEqual(t, -1, finalProbeIndex)
		require.Equal(t, "__rwx_sandbox_sync_start__", commandOrder[pushIndex-1])
		require.Equal(t, "__rwx_sandbox_sync_end__", commandOrder[finalProbeIndex+1])
		require.NotContains(t, commandOrder[pushIndex+1:finalProbeIndex], "__rwx_sandbox_sync_start__")
		require.NotContains(t, commandOrder[pushIndex+1:finalProbeIndex], "__rwx_sandbox_sync_end__")
		requireSandboxWorktreeRootCommand(t, stdinCommands[0], "git apply --index --allow-empty -")
		require.Equal(t, "staged-patch", stdinPayloads[0])
		requireSandboxWorktreeRootCommand(t, stdinCommands[1], "git apply --allow-empty -")
		require.Equal(t, "unstaged-patch", stdinPayloads[1])
	})

	t.Run("pushes missing commits before failing on broken sandbox LFS objects", func(t *testing.T) {
		setup := setupTest(t)

		runID := "run-lfs-push"
		address := "192.168.1.1:22"
		localHead := "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

		setup.mockVCS.MockGetHead = localHead
		setup.mockVCS.MockGetBranch = "feature/lfs-push"
		setup.mockVCS.MockGenerateDirtyPatches = func() (vcs.DirtyPatches, error) {
			t.Fatal("dirty patches should not be generated after broken LFS objects are detected")
			return vcs.DirtyPatches{}, nil
		}

		var commandOrder []string
		pushed := false
		setup.mockVCS.MockPushRef = func(opts vcs.PushRefOptions) error {
			pushed = true
			commandOrder = append(commandOrder, "git push "+opts.Remote+" "+opts.Refspec)
			return nil
		}

		setup.mockAPI.MockGetSandboxConnectionInfo = func(id, token string) (api.SandboxConnectionInfo, error) {
			return api.SandboxConnectionInfo{
				Sandboxable:    true,
				Address:        address,
				PrivateUserKey: sandboxPrivateTestKey,
				PublicHostKey:  sandboxPublicTestKey,
			}, nil
		}
		setup.mockSSH.MockConnect = func(addr string, _ ssh.ClientConfig) error {
			return nil
		}
		catFileChecks := 0
		setup.mockSSH.MockExecuteCommand = func(cmd string) (int, error) {
			commandOrder = append(commandOrder, cmd)
			switch {
			case strings.Contains(cmd, "rev-parse --verify -q refs/rwx-sync"):
				return 1, nil
			case strings.Contains(cmd, "cat-file -e"):
				catFileChecks++
				if catFileChecks < 3 {
					return 1, nil
				}
				return 0, nil
			default:
				return 0, nil
			}
		}
		setup.mockSSH.MockExecuteCommandWithOutput = func(cmd string) (int, string, error) {
			commandOrder = append(commandOrder, cmd)
			if strings.Contains(cmd, "git lfs fsck --objects") {
				// Mirror real `git lfs fsck` output: a per-object error line plus a
				// trailing `repair:` status line that must not be parsed as a file.
				return 1, "objects: openError: large.bin (aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa) could not be checked: no such file or directory\nobjects: repair: moving corrupt objects to /sandbox/.git/lfs/bad\n", nil
			}
			return 0, "", nil
		}

		result, err := setup.service.ExecSandbox(cli.ExecSandboxConfig{
			ConfigFile: setup.absConfig(".rwx/sandbox.yml"),
			Command:    []string{"echo", "hello"},
			RunID:      runID,
			Json:       true,
		})

		require.Nil(t, result)
		require.Error(t, err)
		require.True(t, pushed)
		require.Contains(t, err.Error(), "1 LFS file(s) changed locally and cannot be synced to the sandbox:")
		require.Contains(t, err.Error(), "  large.bin")
		require.Contains(t, err.Error(), "To recover, push your changes and reset the sandbox.")
		require.NotContains(t, err.Error(), "Git LFS check output:")
		require.NotContains(t, err.Error(), "objects: openError")
		require.NotContains(t, err.Error(), "2 LFS file(s)")
		require.NotContains(t, err.Error(), "moving corrupt objects")

		pushIndex := slices.IndexFunc(commandOrder, func(cmd string) bool {
			return strings.HasPrefix(cmd, "git push ")
		})
		fsckIndex := slices.IndexFunc(commandOrder, func(cmd string) bool {
			return strings.Contains(cmd, "git lfs fsck --objects")
		})
		require.NotEqual(t, -1, pushIndex)
		require.NotEqual(t, -1, fsckIndex)
		require.Less(t, pushIndex, fsckIndex)
	})

	t.Run("checkout failure surfaces the LFS error when fsck finds missing objects", func(t *testing.T) {
		setup := setupTest(t)

		runID := "run-checkout-fail-lfs"
		address := "192.168.1.1:22"
		localHead := "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
		oid := "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

		setup.mockVCS.MockGetHead = localHead
		setup.mockVCS.MockGetBranch = "feature/checkout-fail-lfs"

		setup.mockAPI.MockGetSandboxConnectionInfo = func(id, token string) (api.SandboxConnectionInfo, error) {
			return api.SandboxConnectionInfo{
				Sandboxable:    true,
				Address:        address,
				PrivateUserKey: sandboxPrivateTestKey,
				PublicHostKey:  sandboxPublicTestKey,
			}, nil
		}
		setup.mockSSH.MockConnect = func(addr string, _ ssh.ClientConfig) error { return nil }
		setup.mockSSH.MockExecuteCommand = func(cmd string) (int, error) {
			switch {
			case strings.Contains(cmd, "checkout -f"):
				return 1, nil
			case strings.Contains(cmd, "cat-file -e"):
				return 0, nil // commit already present -> no push
			case strings.Contains(cmd, "rev-parse --verify -q refs/rwx-sync"):
				return 1, nil
			default:
				return 0, nil
			}
		}
		setup.mockSSH.MockExecuteCommandWithOutput = func(cmd string) (int, string, error) {
			if strings.Contains(cmd, "git lfs fsck --objects") {
				return 1, "objects: openError: large.bin (" + oid + ") could not be checked: no such file or directory\nobjects: repair: moving corrupt objects to /sandbox/.git/lfs/bad\n", nil
			}
			return 0, "", nil
		}

		result, err := setup.service.ExecSandbox(cli.ExecSandboxConfig{
			ConfigFile: setup.absConfig(".rwx/sandbox.yml"),
			Command:    []string{"echo", "hello"},
			RunID:      runID,
			Json:       true,
		})

		require.Nil(t, result)
		require.Error(t, err)
		require.Contains(t, err.Error(), "1 LFS file(s) changed locally and cannot be synced to the sandbox:")
		require.Contains(t, err.Error(), "  large.bin")
		require.NotContains(t, err.Error(), "failed to reset sandbox to local git state")
	})

	t.Run("checkout failure surfaces the checkout error when the LFS check cannot run", func(t *testing.T) {
		setup := setupTest(t)

		runID := "run-checkout-fail-transport"
		address := "192.168.1.1:22"
		localHead := "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

		setup.mockVCS.MockGetHead = localHead
		setup.mockVCS.MockGetBranch = "feature/checkout-fail-transport"

		setup.mockAPI.MockGetSandboxConnectionInfo = func(id, token string) (api.SandboxConnectionInfo, error) {
			return api.SandboxConnectionInfo{
				Sandboxable:    true,
				Address:        address,
				PrivateUserKey: sandboxPrivateTestKey,
				PublicHostKey:  sandboxPublicTestKey,
			}, nil
		}
		setup.mockSSH.MockConnect = func(addr string, _ ssh.ClientConfig) error { return nil }
		setup.mockSSH.MockExecuteCommand = func(cmd string) (int, error) {
			switch {
			case strings.Contains(cmd, "checkout -f"):
				return 1, nil
			case strings.Contains(cmd, "cat-file -e"):
				return 0, nil // commit already present -> no push
			case strings.Contains(cmd, "rev-parse --verify -q refs/rwx-sync"):
				return 1, nil
			default:
				return 0, nil
			}
		}
		setup.mockSSH.MockExecuteCommandWithOutput = func(cmd string) (int, string, error) {
			if strings.Contains(cmd, "git lfs fsck --objects") {
				return 0, "", fmt.Errorf("ssh connection lost")
			}
			return 0, "", nil
		}

		result, err := setup.service.ExecSandbox(cli.ExecSandboxConfig{
			ConfigFile: setup.absConfig(".rwx/sandbox.yml"),
			Command:    []string{"echo", "hello"},
			RunID:      runID,
			Json:       true,
		})

		require.Nil(t, result)
		require.Error(t, err)
		require.Contains(t, err.Error(), "failed to reset sandbox to local git state")
		require.NotContains(t, err.Error(), "LFS file(s) changed locally")
		require.NotContains(t, err.Error(), "failed to check sandbox Git LFS objects")
	})

	t.Run("new sandbox sync removes pre-applied new files and snapshots only local dirty paths", func(t *testing.T) {
		setup := setupTest(t)

		configFile := setup.absConfig(".rwx/sandbox.yml")
		require.NoError(t, os.WriteFile(configFile, []byte("base:\n  image: ubuntu:24.04\ntasks:\n  - key: sandbox\n    run: rwx-sandbox\n"), 0o644))
		localHead := "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
		newFilePath := "dir with space/quote'file.txt"
		newFilePatch := []byte("diff --git a/" + newFilePath + " b/" + newFilePath + "\nnew file mode 100644\nindex 0000000..c42fa8d\n--- /dev/null\n+++ b/" + newFilePath + "\n@@ -0,0 +1 @@\n+local-change-content\n")

		setup.mockVCS.MockGetBranch = "feature/new-sandbox"
		setup.mockVCS.MockGetHead = localHead
		setup.mockVCS.MockGetCommit = "base"
		setup.mockVCS.MockGetOriginUrl = "git@github.com:example/repo.git"
		setup.mockVCS.MockGeneratePatchFile = vcs.PatchFile{}
		setup.mockVCS.MockGenerateDirtyPatches = func() (vcs.DirtyPatches, error) {
			return vcs.DirtyPatches{
				Staged:   newFilePatch,
				Files:    []string{newFilePath},
				NewFiles: []string{newFilePath},
			}, nil
		}

		setup.mockAPI.MockListSandboxRuns = func() (*api.ListSandboxRunsResult, error) {
			return &api.ListSandboxRunsResult{Runs: []api.RunSummary{}}, nil
		}
		setup.mockAPI.MockInitiateRun = func(cfg api.InitiateRunConfig) (*api.InitiateRunResult, error) {
			return &api.InitiateRunResult{
				RunID:  "run-new",
				RunURL: "https://cloud.rwx.com/runs/run-new",
			}, nil
		}
		setup.mockAPI.MockCreateSandboxToken = func(cfg api.CreateSandboxTokenConfig) (*api.CreateSandboxTokenResult, error) {
			return &api.CreateSandboxTokenResult{Token: "new-token"}, nil
		}
		setup.mockAPI.MockGetPackageVersions = func() (*api.PackageVersionsResult, error) {
			return &api.PackageVersionsResult{}, nil
		}
		setup.mockAPI.MockGetSandboxConnectionInfo = func(runID, token string) (api.SandboxConnectionInfo, error) {
			return api.SandboxConnectionInfo{
				Sandboxable:    true,
				Address:        "192.168.1.1:22",
				PrivateUserKey: sandboxPrivateTestKey,
				PublicHostKey:  sandboxPublicTestKey,
			}, nil
		}
		setup.mockSSH.MockConnect = func(addr string, _ ssh.ClientConfig) error { return nil }

		var order []string
		setup.mockSSH.MockExecuteCommand = func(cmd string) (int, error) {
			switch {
			case strings.Contains(cmd, "rev-parse --verify -q refs/rwx-sync"):
				return 1, nil
			case strings.Contains(cmd, "cat-file -e"):
				return 0, nil
			}
			order = append(order, cmd)
			return 0, nil
		}
		setup.mockSSH.MockExecuteCommandWithOutput = func(cmd string) (int, string, error) {
			return 0, "", nil
		}
		setup.mockSSH.MockExecuteCommandWithStdinAndCombinedOutput = func(command string, stdin io.Reader) (int, string, error) {
			order = append(order, command)
			data, _ := io.ReadAll(stdin)
			require.Equal(t, string(newFilePatch), string(data))
			return 0, "", nil
		}

		result, err := setup.service.ExecSandbox(cli.ExecSandboxConfig{
			ConfigFile: configFile,
			Command:    []string{"true"},
			Json:       true,
		})

		require.NoError(t, err)
		require.Equal(t, "run-new", result.RunID)

		cleanIndex := slices.IndexFunc(order, func(cmd string) bool {
			return strings.Contains(cmd, "git clean -fdx --") && strings.Contains(cmd, "dir with space/quote") && strings.Contains(cmd, "file.txt")
		})
		applyIndex := sandboxCommandIndex(order, "git apply --index --allow-empty -")
		snapshotIndex := slices.IndexFunc(order, func(cmd string) bool {
			return strings.Contains(cmd, "update-ref refs/rwx-sync HEAD")
		})
		require.NotEqual(t, -1, cleanIndex)
		require.NotEqual(t, -1, applyIndex)
		require.NotEqual(t, -1, snapshotIndex)
		require.Less(t, cleanIndex, applyIndex)
		require.Equal(t, -1, sandboxCommandIndex(order, "git clean -fd >/dev/null 2>&1"), "first exec should preserve setup-created files")
		require.Contains(t, order[snapshotIndex], "git update-index --add --remove --")
		require.Contains(t, order[snapshotIndex], "dir with space/quote")
		require.Contains(t, order[snapshotIndex], "file.txt")
		require.NotContains(t, order[snapshotIndex], "git add -A &&")
	})

	// The jj shape: the working copy is pushed as a commit with no dirty patch,
	// so the baseline is the checked-out tree and the pushed commit is the one
	// the working copy holds now.
	t.Run("new sandbox with no dirty paths syncs the head resolved at sync time and stages nothing", func(t *testing.T) {
		setup := setupTest(t)

		configFile := setup.absConfig(".rwx/sandbox.yml")
		require.NoError(t, os.WriteFile(configFile, []byte("base:\n  image: ubuntu:24.04\ntasks:\n  - key: sandbox\n    run: rwx-sandbox\n"), 0o644))
		staleHead := "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
		currentHead := "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"

		headCalls := 0
		setup.mockVCS.MockGetHeadCommit = func() (string, error) {
			headCalls++
			if headCalls == 1 {
				return staleHead, nil
			}
			return currentHead, nil
		}
		setup.mockVCS.MockGetBranch = "feature/new-sandbox"
		setup.mockVCS.MockGetCommit = "base"
		setup.mockVCS.MockGetOriginUrl = "git@github.com:example/repo.git"
		setup.mockVCS.MockGeneratePatchFile = vcs.PatchFile{}

		setup.mockAPI.MockListSandboxRuns = func() (*api.ListSandboxRunsResult, error) {
			return &api.ListSandboxRunsResult{Runs: []api.RunSummary{}}, nil
		}
		setup.mockAPI.MockInitiateRun = func(cfg api.InitiateRunConfig) (*api.InitiateRunResult, error) {
			return &api.InitiateRunResult{
				RunID:  "run-new",
				RunURL: "https://cloud.rwx.com/runs/run-new",
			}, nil
		}
		setup.mockAPI.MockCreateSandboxToken = func(cfg api.CreateSandboxTokenConfig) (*api.CreateSandboxTokenResult, error) {
			return &api.CreateSandboxTokenResult{Token: "new-token"}, nil
		}
		setup.mockAPI.MockGetPackageVersions = func() (*api.PackageVersionsResult, error) {
			return &api.PackageVersionsResult{}, nil
		}
		setup.mockAPI.MockGetSandboxConnectionInfo = func(runID, token string) (api.SandboxConnectionInfo, error) {
			return api.SandboxConnectionInfo{
				Sandboxable:    true,
				Address:        "192.168.1.1:22",
				PrivateUserKey: sandboxPrivateTestKey,
				PublicHostKey:  sandboxPublicTestKey,
			}, nil
		}
		setup.mockSSH.MockConnect = func(addr string, _ ssh.ClientConfig) error { return nil }

		var order []string
		setup.mockSSH.MockExecuteCommand = func(cmd string) (int, error) {
			switch {
			case strings.Contains(cmd, "rev-parse --verify -q refs/rwx-sync"):
				return 1, nil
			case strings.Contains(cmd, "cat-file -e"):
				return 0, nil
			}
			order = append(order, cmd)
			return 0, nil
		}
		setup.mockSSH.MockExecuteCommandWithOutput = func(cmd string) (int, string, error) {
			return 0, "", nil
		}
		setup.mockSSH.MockExecuteCommandWithStdinAndCombinedOutput = func(command string, stdin io.Reader) (int, string, error) {
			order = append(order, command)
			return 0, "", nil
		}

		result, err := setup.service.ExecSandbox(cli.ExecSandboxConfig{
			ConfigFile: configFile,
			Command:    []string{"true"},
			Json:       true,
		})

		require.NoError(t, err)
		require.Equal(t, "run-new", result.RunID)
		require.GreaterOrEqual(t, headCalls, 2, "the head must be resolved again once the sandbox is ready")

		checkoutIndex := sandboxCommandIndex(order, "checkout -f")
		require.NotEqual(t, -1, checkoutIndex)
		require.Contains(t, order[checkoutIndex], currentHead)
		require.NotContains(t, order[checkoutIndex], staleHead)

		require.Equal(t, -1, sandboxCommandIndex(order, "git apply"), "nothing to apply without dirty patches")

		snapshotIndex := sandboxCommandIndex(order, "update-ref refs/rwx-sync HEAD")
		require.NotEqual(t, -1, snapshotIndex)
		require.NotContains(t, order[snapshotIndex], "git add -A", "setup-created files must stay out of the baseline")
		require.NotContains(t, order[snapshotIndex], "git update-index")
	})

	t.Run("first exec after sandbox start removes pre-applied new files before sync", func(t *testing.T) {
		setup := setupTest(t)

		configFile := setup.absConfig(".rwx/sandbox.yml")
		require.NoError(t, os.WriteFile(configFile, []byte("base:\n  image: ubuntu:24.04\ntasks:\n  - key: sandbox\n    run: rwx-sandbox\n"), 0o644))
		localHead := "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
		newFilePath := "new-from-start.txt"
		newFilePatch := []byte("diff --git a/" + newFilePath + " b/" + newFilePath + "\nnew file mode 100644\nindex 0000000..c42fa8d\n--- /dev/null\n+++ b/" + newFilePath + "\n@@ -0,0 +1 @@\n+local-change-content\n")

		seedSandboxStorageMulti(t, setup.tmp, map[string]cli.SandboxSession{
			cli.SessionKey("feature/start-first-exec", configFile): {
				RunID:       "run-started",
				ConfigFile:  configFile,
				ScopedToken: "start-token",
			},
		})

		setup.mockVCS.MockGetBranch = "feature/start-first-exec"
		setup.mockVCS.MockGetHead = localHead
		setup.mockVCS.MockGenerateDirtyPatches = func() (vcs.DirtyPatches, error) {
			return vcs.DirtyPatches{
				Staged:   newFilePatch,
				Files:    []string{newFilePath},
				NewFiles: []string{newFilePath},
			}, nil
		}

		setup.mockAPI.MockGetSandboxConnectionInfo = func(runID, token string) (api.SandboxConnectionInfo, error) {
			require.Equal(t, "run-started", runID)
			require.Equal(t, "start-token", token)
			return api.SandboxConnectionInfo{
				Sandboxable:    true,
				Address:        "192.168.1.1:22",
				PrivateUserKey: sandboxPrivateTestKey,
				PublicHostKey:  sandboxPublicTestKey,
			}, nil
		}
		setup.mockSSH.MockConnect = func(addr string, _ ssh.ClientConfig) error { return nil }

		var order []string
		cleaned := false
		setup.mockSSH.MockExecuteCommand = func(cmd string) (int, error) {
			switch {
			case strings.Contains(cmd, "cat-file -e"):
				return 0, nil
			case strings.Contains(cmd, "git clean -fdx --"):
				cleaned = true
			}
			order = append(order, cmd)
			return 0, nil
		}
		setup.mockSSH.MockExecuteCommandWithOutput = func(cmd string) (int, string, error) {
			return 0, "", nil
		}
		setup.mockSSH.MockExecuteCommandWithStdinAndCombinedOutput = func(command string, stdin io.Reader) (int, string, error) {
			order = append(order, command)
			data, _ := io.ReadAll(stdin)
			require.Equal(t, string(newFilePatch), string(data))
			if !cleaned {
				return 1, "new-from-start.txt already exists", nil
			}
			return 0, "", nil
		}

		result, err := setup.service.ExecSandbox(cli.ExecSandboxConfig{
			ConfigFile: configFile,
			Command:    []string{"true"},
			Json:       true,
		})

		require.NoError(t, err)
		require.Equal(t, "run-started", result.RunID)

		cleanIndex := slices.IndexFunc(order, func(cmd string) bool {
			return strings.Contains(cmd, "git clean -fdx --") && strings.Contains(cmd, newFilePath)
		})
		applyIndex := sandboxCommandIndex(order, "git apply --index --allow-empty -")
		snapshotIndex := slices.IndexFunc(order, func(cmd string) bool {
			return strings.Contains(cmd, "update-ref refs/rwx-sync HEAD")
		})
		require.NotEqual(t, -1, cleanIndex)
		require.NotEqual(t, -1, applyIndex)
		require.NotEqual(t, -1, snapshotIndex)
		require.Less(t, cleanIndex, applyIndex)
		require.Contains(t, order[snapshotIndex], "git add -A &&")
		require.NotContains(t, order[snapshotIndex], "git update-index --add --remove --")
	})

	t.Run("reused sandbox on a later exec still removes pre-applied new files before sync", func(t *testing.T) {
		setup := setupTest(t)

		configFile := setup.absConfig(".rwx/sandbox.yml")
		require.NoError(t, os.WriteFile(configFile, []byte("base:\n  image: ubuntu:24.04\ntasks:\n  - key: sandbox\n    run: rwx-sandbox\n"), 0o644))
		localHead := "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
		newFilePath := "new-on-reuse.txt"
		newFilePatch := []byte("diff --git a/" + newFilePath + " b/" + newFilePath + "\nnew file mode 100644\nindex 0000000..c42fa8d\n--- /dev/null\n+++ b/" + newFilePath + "\n@@ -0,0 +1 @@\n+local-change-content\n")

		seedSandboxStorageMulti(t, setup.tmp, map[string]cli.SandboxSession{
			cli.SessionKey("feature/reused-exec", configFile): {
				RunID:         "run-reused",
				ConfigFile:    configFile,
				ScopedToken:   "reused-token",
				ExecCount:     3,
				ResetNagShown: true,
			},
		})

		setup.mockVCS.MockGetBranch = "feature/reused-exec"
		setup.mockVCS.MockGetHead = localHead
		setup.mockVCS.MockGenerateDirtyPatches = func() (vcs.DirtyPatches, error) {
			return vcs.DirtyPatches{
				Staged:   newFilePatch,
				Files:    []string{newFilePath},
				NewFiles: []string{newFilePath},
			}, nil
		}

		setup.mockAPI.MockGetSandboxConnectionInfo = func(runID, token string) (api.SandboxConnectionInfo, error) {
			require.Equal(t, "run-reused", runID)
			require.Equal(t, "reused-token", token)
			return api.SandboxConnectionInfo{
				Sandboxable:    true,
				Address:        "192.168.1.1:22",
				PrivateUserKey: sandboxPrivateTestKey,
				PublicHostKey:  sandboxPublicTestKey,
			}, nil
		}
		setup.mockSSH.MockConnect = func(addr string, _ ssh.ClientConfig) error { return nil }

		var order []string
		cleaned := false
		setup.mockSSH.MockExecuteCommand = func(cmd string) (int, error) {
			switch {
			case strings.Contains(cmd, "cat-file -e"):
				return 0, nil
			case strings.Contains(cmd, "git clean -fdx --"):
				cleaned = true
			}
			order = append(order, cmd)
			return 0, nil
		}
		setup.mockSSH.MockExecuteCommandWithOutput = func(cmd string) (int, string, error) {
			return 0, "", nil
		}
		setup.mockSSH.MockExecuteCommandWithStdinAndCombinedOutput = func(command string, stdin io.Reader) (int, string, error) {
			order = append(order, command)
			if !cleaned {
				return 1, newFilePath + " already exists", nil
			}
			return 0, "", nil
		}

		result, err := setup.service.ExecSandbox(cli.ExecSandboxConfig{
			ConfigFile: configFile,
			Command:    []string{"true"},
			Json:       true,
		})

		require.NoError(t, err)
		require.Equal(t, "run-reused", result.RunID)

		cleanIndex := slices.IndexFunc(order, func(cmd string) bool {
			return strings.Contains(cmd, "git clean -fdx --") && strings.Contains(cmd, newFilePath)
		})
		applyIndex := sandboxCommandIndex(order, "git apply --index --allow-empty -")
		require.NotEqual(t, -1, cleanIndex, "pre-apply cleanup must run on a reused sandbox (execCount >= 1)")
		require.NotEqual(t, -1, applyIndex)
		require.Less(t, cleanIndex, applyIndex)
	})

	t.Run("new sandbox sync snapshots staged deletions with unstaged edits", func(t *testing.T) {
		setup := setupTest(t)

		configFile := setup.absConfig(".rwx/sandbox.yml")
		require.NoError(t, os.WriteFile(configFile, []byte("base:\n  image: ubuntu:24.04\ntasks:\n  - key: sandbox\n    run: rwx-sandbox\n"), 0o644))
		localHead := "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
		deletedPath := "deleted.txt"
		editedPath := "edited.txt"
		stagedDeletePatch := []byte("diff --git a/" + deletedPath + " b/" + deletedPath + "\ndeleted file mode 100644\nindex c42fa8d..0000000\n--- a/" + deletedPath + "\n+++ /dev/null\n@@ -1 +0,0 @@\n-deleted-content\n")
		unstagedEditPatch := []byte("diff --git a/" + editedPath + " b/" + editedPath + "\nindex c42fa8d..5bd8a42 100644\n--- a/" + editedPath + "\n+++ b/" + editedPath + "\n@@ -1 +1 @@\n-old-content\n+new-content\n")

		setup.mockVCS.MockGetBranch = "feature/new-sandbox"
		setup.mockVCS.MockGetHead = localHead
		setup.mockVCS.MockGetCommit = "base"
		setup.mockVCS.MockGetOriginUrl = "git@github.com:example/repo.git"
		setup.mockVCS.MockGeneratePatchFile = vcs.PatchFile{}
		setup.mockVCS.MockGenerateDirtyPatches = func() (vcs.DirtyPatches, error) {
			return vcs.DirtyPatches{
				Staged:   stagedDeletePatch,
				Unstaged: unstagedEditPatch,
				Files:    []string{deletedPath, editedPath},
			}, nil
		}

		setup.mockAPI.MockListSandboxRuns = func() (*api.ListSandboxRunsResult, error) {
			return &api.ListSandboxRunsResult{Runs: []api.RunSummary{}}, nil
		}
		setup.mockAPI.MockInitiateRun = func(cfg api.InitiateRunConfig) (*api.InitiateRunResult, error) {
			return &api.InitiateRunResult{
				RunID:  "run-new",
				RunURL: "https://cloud.rwx.com/runs/run-new",
			}, nil
		}
		setup.mockAPI.MockCreateSandboxToken = func(cfg api.CreateSandboxTokenConfig) (*api.CreateSandboxTokenResult, error) {
			return &api.CreateSandboxTokenResult{Token: "new-token"}, nil
		}
		setup.mockAPI.MockGetPackageVersions = func() (*api.PackageVersionsResult, error) {
			return &api.PackageVersionsResult{}, nil
		}
		setup.mockAPI.MockGetSandboxConnectionInfo = func(runID, token string) (api.SandboxConnectionInfo, error) {
			return api.SandboxConnectionInfo{
				Sandboxable:    true,
				Address:        "192.168.1.1:22",
				PrivateUserKey: sandboxPrivateTestKey,
				PublicHostKey:  sandboxPublicTestKey,
			}, nil
		}
		setup.mockSSH.MockConnect = func(addr string, _ ssh.ClientConfig) error { return nil }

		var order []string
		setup.mockSSH.MockExecuteCommand = func(cmd string) (int, error) {
			switch {
			case strings.Contains(cmd, "rev-parse --verify -q refs/rwx-sync"):
				return 1, nil
			case strings.Contains(cmd, "cat-file -e"):
				return 0, nil
			case strings.Contains(cmd, "update-ref refs/rwx-sync HEAD") && strings.Contains(cmd, "git add -A --") && strings.Contains(cmd, deletedPath):
				return 128, nil
			}
			order = append(order, cmd)
			return 0, nil
		}
		setup.mockSSH.MockExecuteCommandWithOutput = func(cmd string) (int, string, error) {
			return 0, "", nil
		}
		var appliedPatches []string
		setup.mockSSH.MockExecuteCommandWithStdinAndCombinedOutput = func(command string, stdin io.Reader) (int, string, error) {
			order = append(order, command)
			data, _ := io.ReadAll(stdin)
			appliedPatches = append(appliedPatches, string(data))
			return 0, "", nil
		}

		result, err := setup.service.ExecSandbox(cli.ExecSandboxConfig{
			ConfigFile: configFile,
			Command:    []string{"true"},
			Json:       true,
		})

		require.NoError(t, err)
		require.Equal(t, "run-new", result.RunID)
		require.Equal(t, []string{string(stagedDeletePatch), string(unstagedEditPatch)}, appliedPatches)

		snapshotIndex := slices.IndexFunc(order, func(cmd string) bool {
			return strings.Contains(cmd, "update-ref refs/rwx-sync HEAD")
		})
		require.NotEqual(t, -1, snapshotIndex)
		require.Contains(t, order[snapshotIndex], "git update-index --add --remove --")
		require.Contains(t, order[snapshotIndex], deletedPath)
		require.Contains(t, order[snapshotIndex], editedPath)
		require.NotContains(t, order[snapshotIndex], "git add -A --")
	})

	t.Run("fetches remote refs without pushing when fetch provides local head", func(t *testing.T) {
		setup := setupTest(t)

		runID := "run-fetch-only"
		address := "192.168.1.1:22"
		localHead := "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

		setup.mockVCS.MockGetHead = localHead
		setup.mockVCS.MockGetBranch = "feature/fetch-only"
		setup.mockVCS.MockGenerateDirtyPatches = func() (vcs.DirtyPatches, error) {
			return vcs.DirtyPatches{}, nil
		}
		setup.mockVCS.MockPushRef = func(opts vcs.PushRefOptions) error {
			require.Fail(t, "push should not run when remote fetch provides local head")
			return nil
		}

		setup.mockAPI.MockGetSandboxConnectionInfo = func(id, token string) (api.SandboxConnectionInfo, error) {
			return api.SandboxConnectionInfo{
				Sandboxable:    true,
				Address:        address,
				PrivateUserKey: sandboxPrivateTestKey,
				PublicHostKey:  sandboxPublicTestKey,
			}, nil
		}
		setup.mockSSH.MockConnect = func(addr string, _ ssh.ClientConfig) error { return nil }

		var commands []string
		catFileChecks := 0
		setup.mockSSH.MockExecuteCommand = func(cmd string) (int, error) {
			commands = append(commands, cmd)
			switch {
			case strings.Contains(cmd, "rev-parse --verify -q refs/rwx-sync"):
				return 1, nil
			case strings.Contains(cmd, "cat-file -e"):
				catFileChecks++
				if catFileChecks == 1 {
					return 1, nil
				}
				return 0, nil
			default:
				return 0, nil
			}
		}
		setup.mockSSH.MockExecuteCommandWithOutput = func(cmd string) (int, string, error) {
			return 0, "", nil
		}

		result, err := setup.service.ExecSandbox(cli.ExecSandboxConfig{
			ConfigFile: setup.absConfig(".rwx/sandbox.yml"),
			Command:    []string{"echo", "hello"},
			RunID:      runID,
			Json:       true,
		})

		require.NoError(t, err)
		require.Equal(t, runID, result.RunID)
		require.Equal(t, 2, catFileChecks)
		require.Contains(t, strings.Join(commands, "\n"), "git fetch --prune origin")
	})

	t.Run("checks out detached local head when local checkout is detached", func(t *testing.T) {
		setup := setupTest(t)

		runID := "run-detached"
		address := "192.168.1.1:22"
		localHead := "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

		setup.mockVCS.MockGetHead = localHead
		setup.mockVCS.MockGetBranch = ""
		setup.mockVCS.MockGenerateDirtyPatches = func() (vcs.DirtyPatches, error) {
			return vcs.DirtyPatches{}, nil
		}

		setup.mockAPI.MockGetSandboxConnectionInfo = func(id, token string) (api.SandboxConnectionInfo, error) {
			return api.SandboxConnectionInfo{
				Sandboxable:    true,
				Address:        address,
				PrivateUserKey: sandboxPrivateTestKey,
				PublicHostKey:  sandboxPublicTestKey,
			}, nil
		}
		setup.mockSSH.MockConnect = func(addr string, _ ssh.ClientConfig) error { return nil }

		var commands []string
		setup.mockSSH.MockExecuteCommand = func(cmd string) (int, error) {
			commands = append(commands, cmd)
			switch {
			case strings.Contains(cmd, "rev-parse --verify -q refs/rwx-sync"):
				return 1, nil
			case strings.Contains(cmd, "cat-file -e"):
				return 0, nil
			default:
				return 0, nil
			}
		}
		setup.mockSSH.MockExecuteCommandWithOutput = func(cmd string) (int, string, error) {
			return 0, "", nil
		}

		result, err := setup.service.ExecSandbox(cli.ExecSandboxConfig{
			ConfigFile: setup.absConfig(".rwx/sandbox.yml"),
			Command:    []string{"echo", "hello"},
			RunID:      runID,
			Json:       true,
		})

		require.NoError(t, err)
		require.Equal(t, runID, result.RunID)
		commandText := strings.Join(commands, "\n")
		require.Contains(t, commandText, "repo_root=$(git rev-parse --show-toplevel)")
		require.Contains(t, commandText, "git checkout -f --detach")
		require.Less(t, strings.Index(commandText, "update-index -q --refresh"), strings.Index(commandText, "git checkout -f --detach"), "the index must be refreshed before the forced checkout")
		require.Contains(t, commandText, localHead)
	})

	t.Run("fails when pushing missing commits fails", func(t *testing.T) {
		setup := setupTest(t)

		runID := "run-push-fail"
		address := "192.168.1.1:22"
		localHead := "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

		setup.mockVCS.MockGetHead = localHead
		setup.mockVCS.MockGetBranch = "feature/push-fail"
		setup.mockVCS.MockPushRef = func(opts vcs.PushRefOptions) error {
			return fmt.Errorf("remote rejected push")
		}

		setup.mockAPI.MockGetSandboxConnectionInfo = func(id, token string) (api.SandboxConnectionInfo, error) {
			return api.SandboxConnectionInfo{
				Sandboxable:    true,
				Address:        address,
				PrivateUserKey: sandboxPrivateTestKey,
				PublicHostKey:  sandboxPublicTestKey,
			}, nil
		}
		setup.mockSSH.MockConnect = func(addr string, _ ssh.ClientConfig) error { return nil }
		setup.mockSSH.MockExecuteCommand = func(cmd string) (int, error) {
			switch {
			case strings.Contains(cmd, "rev-parse --verify -q refs/rwx-sync"):
				return 1, nil
			case strings.Contains(cmd, "cat-file -e"):
				return 1, nil
			default:
				return 0, nil
			}
		}
		setup.mockSSH.MockExecuteCommandWithOutput = func(cmd string) (int, string, error) {
			return 0, "", nil
		}

		result, err := setup.service.ExecSandbox(cli.ExecSandboxConfig{
			ConfigFile: setup.absConfig(".rwx/sandbox.yml"),
			Command:    []string{"echo", "hello"},
			RunID:      runID,
			Json:       true,
		})

		require.Nil(t, result)
		require.Error(t, err)
		require.Contains(t, err.Error(), "failed to push git commits to sandbox")
		require.Contains(t, err.Error(), "remote rejected push")
	})

	t.Run("suggests fetch-full-depth only when the sandbox clone is shallow", func(t *testing.T) {
		unpackErr := fmt.Errorf("git push failed: remote: fatal: unresolved deltas left after unpacking\n ! [remote rejected] HEAD -> refs/rwx/sync-push (unpacker error)")
		shallowUpdateErr := fmt.Errorf("git push failed: ! [remote rejected] HEAD -> refs/rwx/sync-push (shallow update not allowed)")

		cases := []struct {
			name           string
			pushErr        error
			sandboxShallow string
			contains       []string
			notContains    []string
		}{
			{"unpack error in shallow sandbox", unpackErr, "true", []string{"sandbox's git clone is shallow", "fetch-full-depth: true"}, nil},
			{"unpack error in full-depth sandbox", unpackErr, "false", []string{"failed to push git commits to sandbox", "unpacker error"}, []string{"fetch-full-depth"}},
			{"unpack error when depth check fails", unpackErr, "", []string{"fetch-full-depth: true"}, nil},
			{"shallow local clone, shallow sandbox", shallowUpdateErr, "true", []string{"git fetch --unshallow", "fetch-full-depth: true"}, nil},
			{"shallow local clone, full-depth sandbox", shallowUpdateErr, "false", []string{"git fetch --unshallow"}, []string{"fetch-full-depth"}},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				setup := setupTest(t)

				setup.mockVCS.MockGetHead = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
				setup.mockVCS.MockGetBranch = "feature/shallow-advice"
				setup.mockVCS.MockPushRef = func(opts vcs.PushRefOptions) error {
					return tc.pushErr
				}
				setup.mockAPI.MockGetSandboxConnectionInfo = func(id, token string) (api.SandboxConnectionInfo, error) {
					return api.SandboxConnectionInfo{
						Sandboxable:    true,
						Address:        "192.168.1.1:22",
						PrivateUserKey: sandboxPrivateTestKey,
						PublicHostKey:  sandboxPublicTestKey,
					}, nil
				}
				setup.mockSSH.MockConnect = func(addr string, _ ssh.ClientConfig) error { return nil }
				setup.mockSSH.MockExecuteCommand = func(cmd string) (int, error) {
					switch {
					case strings.Contains(cmd, "rev-parse --verify -q refs/rwx-sync"):
						return 1, nil
					case strings.Contains(cmd, "cat-file -e"):
						return 1, nil
					default:
						return 0, nil
					}
				}
				setup.mockSSH.MockExecuteCommandWithOutput = func(cmd string) (int, string, error) {
					if strings.Contains(cmd, "rev-parse --is-shallow-repository") {
						if tc.sandboxShallow == "" {
							return 128, "", nil
						}
						return 0, tc.sandboxShallow + "\n", nil
					}
					return 0, "", nil
				}

				_, err := setup.service.ExecSandbox(cli.ExecSandboxConfig{
					ConfigFile: setup.absConfig(".rwx/sandbox.yml"),
					Command:    []string{"echo", "hello"},
					RunID:      "run-shallow-advice",
					Json:       true,
				})

				require.Error(t, err)
				for _, s := range tc.contains {
					require.Contains(t, err.Error(), s)
				}
				for _, s := range tc.notContains {
					require.NotContains(t, err.Error(), s)
				}
			})
		}
	})

	t.Run("fails when sandbox lacks commit after push", func(t *testing.T) {
		setup := setupTest(t)

		runID := "run-push-missing"
		address := "192.168.1.1:22"
		localHead := "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

		setup.mockVCS.MockGetHead = localHead
		setup.mockVCS.MockGetBranch = "feature/push-missing"
		setup.mockVCS.MockPushRef = func(opts vcs.PushRefOptions) error {
			return nil
		}

		setup.mockAPI.MockGetSandboxConnectionInfo = func(id, token string) (api.SandboxConnectionInfo, error) {
			return api.SandboxConnectionInfo{
				Sandboxable:    true,
				Address:        address,
				PrivateUserKey: sandboxPrivateTestKey,
				PublicHostKey:  sandboxPublicTestKey,
			}, nil
		}
		setup.mockSSH.MockConnect = func(addr string, _ ssh.ClientConfig) error { return nil }
		setup.mockSSH.MockExecuteCommand = func(cmd string) (int, error) {
			switch {
			case strings.Contains(cmd, "rev-parse --verify -q refs/rwx-sync"):
				return 1, nil
			case strings.Contains(cmd, "cat-file -e"):
				return 1, nil
			default:
				return 0, nil
			}
		}
		setup.mockSSH.MockExecuteCommandWithOutput = func(cmd string) (int, string, error) {
			return 0, "", nil
		}

		result, err := setup.service.ExecSandbox(cli.ExecSandboxConfig{
			ConfigFile: setup.absConfig(".rwx/sandbox.yml"),
			Command:    []string{"echo", "hello"},
			RunID:      runID,
			Json:       true,
		})

		require.Nil(t, result)
		require.Error(t, err)
		require.Contains(t, err.Error(), "sandbox still does not contain local commit "+localHead+" after git push")
	})

	t.Run("returns helpful error when git is not installed", func(t *testing.T) {
		setup := setupTest(t)

		runID := "run-no-git-123"
		address := "192.168.1.1:22"

		setup.mockAPI.MockGetSandboxConnectionInfo = func(id, token string) (api.SandboxConnectionInfo, error) {
			return api.SandboxConnectionInfo{
				Sandboxable:    true,
				Address:        address,
				PrivateUserKey: sandboxPrivateTestKey,
				PublicHostKey:  sandboxPublicTestKey,
			}, nil
		}

		setup.mockSSH.MockConnect = func(addr string, _ ssh.ClientConfig) error {
			return nil
		}

		setup.mockVCS.MockGenerateDirtyPatches = func() (vcs.DirtyPatches, error) {
			return vcs.DirtyPatches{Unstaged: []byte("patch")}, nil
		}

		setup.mockSSH.MockExecuteCommand = func(cmd string) (int, error) {
			return 0, nil
		}

		setup.mockSSH.MockExecuteCommandWithOutput = func(cmd string) (int, string, error) {
			return 0, "", nil
		}

		setup.mockSSH.MockExecuteCommandWithStdinAndCombinedOutput = func(command string, stdin io.Reader) (int, string, error) {
			return 127, "", nil // command not found
		}

		_, err := setup.service.ExecSandbox(cli.ExecSandboxConfig{
			ConfigFile: setup.absConfig(".rwx/sandbox.yml"),
			Command:    []string{"echo", "hello"},
			RunID:      runID,
			Json:       true,
		})

		require.Error(t, err)
		require.Contains(t, err.Error(), "git is not installed")
	})

	t.Run("stops sandbox and removes session when .git directory is missing", func(t *testing.T) {
		setup := setupTest(t)

		runID := "run-no-git-dir-123"
		address := "192.168.1.1:22"

		seedSandboxStorage(t, setup.tmp, runID, "scoped-token-no-git")

		setup.mockAPI.MockGetSandboxConnectionInfo = func(id, token string) (api.SandboxConnectionInfo, error) {
			return api.SandboxConnectionInfo{
				Sandboxable:    true,
				Address:        address,
				PrivateUserKey: sandboxPrivateTestKey,
				PublicHostKey:  sandboxPublicTestKey,
			}, nil
		}

		setup.mockSSH.MockConnect = func(addr string, _ ssh.ClientConfig) error {
			return nil
		}

		setup.mockVCS.MockGeneratePatch = func(pathspec []string) ([]byte, *vcs.LFSChangedFilesMetadata, error) {
			return []byte("patch"), nil, nil
		}

		sandboxEndCalled := false
		setup.mockSSH.MockExecuteCommand = func(cmd string) (int, error) {
			if strings.Contains(cmd, "test -d .git") {
				return 1, nil // .git directory does not exist
			}
			if cmd == "__rwx_sandbox_end__" {
				sandboxEndCalled = true
			}
			return 0, nil
		}

		_, err := setup.service.ExecSandbox(cli.ExecSandboxConfig{
			ConfigFile: setup.absConfig(".rwx/sandbox.yml"),
			Command:    []string{"echo", "hello"},
			RunID:      runID,
			Json:       true,
		})

		require.Error(t, err)
		require.Contains(t, err.Error(), "no .git directory")
		require.Contains(t, err.Error(), "preserve-git-dir: true")
		require.True(t, sandboxEndCalled, "sandbox should be stopped when .git directory is missing")

		// Verify session was removed from storage
		storage, loadErr := cli.LoadSandboxStorage()
		require.NoError(t, loadErr)
		_, _, found := storage.FindByRunID(runID)
		require.False(t, found, "session should be removed from storage")
	})

}

func TestService_ExecSandbox_Pull(t *testing.T) {
	t.Run("pulls changes from sandbox after command execution", func(t *testing.T) {
		setup := setupTest(t)

		runID := "run-pull-123"
		address := "192.168.1.1:22"

		setup.mockAPI.MockGetSandboxConnectionInfo = func(id, token string) (api.SandboxConnectionInfo, error) {
			return api.SandboxConnectionInfo{
				Sandboxable:    true,
				Address:        address,
				PrivateUserKey: sandboxPrivateTestKey,
				PublicHostKey:  sandboxPublicTestKey,
			}, nil
		}

		setup.mockSSH.MockConnect = func(addr string, _ ssh.ClientConfig) error {
			return nil
		}

		// Sandbox has a change to file.txt
		sandboxPatch := "diff --git a/file.txt b/file.txt\nindex abc..def 100644\n--- a/file.txt\n+++ b/file.txt\n@@ -1 +1 @@\n-old\n+new\n"

		setup.mockSSH.MockExecuteCommandWithOutput = func(cmd string) (int, string, error) {
			if isSandboxPullDiffCommand(cmd) {
				return 0, sandboxPatch, nil
			}
			return 0, "", nil
		}

		setup.mockSSH.MockExecuteCommand = func(cmd string) (int, error) {
			return 0, nil
		}

		// No local changes
		setup.mockVCS.MockGeneratePatch = func(pathspec []string) ([]byte, *vcs.LFSChangedFilesMetadata, error) {
			return nil, nil, nil
		}

		result, err := setup.service.ExecSandbox(cli.ExecSandboxConfig{
			ConfigFile: setup.absConfig(".rwx/sandbox.yml"),
			Command:    []string{"echo", "hello"},
			RunID:      runID,
			Json:       true,
		})

		require.NoError(t, err)
		require.Equal(t, runID, result.RunID)
		require.Equal(t, 0, result.ExitCode)
		require.Contains(t, result.PulledFiles, "file.txt")
	})

	t.Run("pulls changes even when command exits non-zero", func(t *testing.T) {
		setup := setupTest(t)

		runID := "run-pull-nonzero-123"
		address := "192.168.1.1:22"

		setup.mockAPI.MockGetSandboxConnectionInfo = func(id, token string) (api.SandboxConnectionInfo, error) {
			return api.SandboxConnectionInfo{
				Sandboxable:    true,
				Address:        address,
				PrivateUserKey: sandboxPrivateTestKey,
				PublicHostKey:  sandboxPublicTestKey,
			}, nil
		}

		setup.mockSSH.MockConnect = func(addr string, _ ssh.ClientConfig) error {
			return nil
		}

		sandboxPatch := "diff --git a/file.txt b/file.txt\nindex abc..def 100644\n--- a/file.txt\n+++ b/file.txt\n@@ -1 +1 @@\n-old\n+new\n"

		setup.mockSSH.MockExecuteCommandWithOutput = func(cmd string) (int, string, error) {
			if isSandboxPullDiffCommand(cmd) {
				return 0, sandboxPatch, nil
			}
			return 0, "", nil
		}

		setup.mockSSH.MockExecuteCommand = func(cmd string) (int, error) {
			if cmd == "make test" {
				return 1, nil // Command fails
			}
			return 0, nil
		}

		setup.mockVCS.MockGeneratePatch = func(pathspec []string) ([]byte, *vcs.LFSChangedFilesMetadata, error) {
			return nil, nil, nil
		}

		result, err := setup.service.ExecSandbox(cli.ExecSandboxConfig{
			ConfigFile: setup.absConfig(".rwx/sandbox.yml"),
			Command:    []string{"make", "test"},
			RunID:      runID,
			Json:       true,
		})

		require.NoError(t, err)
		require.Equal(t, runID, result.RunID)
		require.Equal(t, 1, result.ExitCode)
		require.Contains(t, result.PulledFiles, "file.txt")
	})

	t.Run("pull uses stdout-only capture for git data commands", func(t *testing.T) {
		// Regression test for: "Fix sandbox pull erasing local uncommitted changes"
		//
		// Previously, pullChangesFromSandbox used ExecuteCommandWithCombinedOutput which
		// mixed stderr into stdout. When git commands produced warnings on stderr, the
		// patch data was corrupted. Since local files were already reset to HEAD before
		// applying the patch, corrupted patches caused local uncommitted changes to be erased.
		//
		// This test exercises the full pull path with untracked files on the sandbox,
		// verifying that git ls-files, git add -N, git diff refs/rwx-sync, and git reset HEAD
		// all go through ExecuteCommandWithOutput (stdout-only).
		setup := setupTest(t)

		runID := "run-pull-stdout-only"
		address := "192.168.1.1:22"
		var stdoutOnlyCommands []string
		var pullDiffCommand string

		setup.mockAPI.MockGetSandboxConnectionInfo = func(id, token string) (api.SandboxConnectionInfo, error) {
			return api.SandboxConnectionInfo{
				Sandboxable:    true,
				Address:        address,
				PrivateUserKey: sandboxPrivateTestKey,
				PublicHostKey:  sandboxPublicTestKey,
			}, nil
		}

		setup.mockSSH.MockConnect = func(addr string, _ ssh.ClientConfig) error {
			return nil
		}

		// The sandbox has a tracked change and an untracked file
		sandboxPatch := "diff --git a/tracked.txt b/tracked.txt\nindex abc..def 100644\n--- a/tracked.txt\n+++ b/tracked.txt\n@@ -1 +1 @@\n-old\n+new\ndiff --git a/untracked.txt b/untracked.txt\nnew file mode 100644\nindex 0000000..abc1234\n--- /dev/null\n+++ b/untracked.txt\n@@ -0,0 +1 @@\n+new file\n"

		setup.mockSSH.MockExecuteCommandWithOutput = func(cmd string) (int, string, error) {
			stdoutOnlyCommands = append(stdoutOnlyCommands, cmd)
			if strings.Contains(cmd, "git ls-files") && strings.Contains(cmd, "--others") {
				return 0, "untracked.txt\x00", nil
			}
			if isSandboxPullDiffCommand(cmd) {
				pullDiffCommand = cmd
				return 0, sandboxPatch, nil
			}
			return 0, "", nil
		}

		setup.mockSSH.MockExecuteCommand = func(cmd string) (int, error) {
			return 0, nil
		}

		setup.mockVCS.MockGeneratePatch = func(pathspec []string) ([]byte, *vcs.LFSChangedFilesMetadata, error) {
			return nil, nil, nil
		}

		result, err := setup.service.ExecSandbox(cli.ExecSandboxConfig{
			ConfigFile: setup.absConfig(".rwx/sandbox.yml"),
			Command:    []string{"echo", "hello"},
			RunID:      runID,
			Json:       true,
		})

		require.NoError(t, err)
		require.Equal(t, 0, result.ExitCode)
		require.Contains(t, result.PulledFiles, "tracked.txt")
		require.Contains(t, result.PulledFiles, "untracked.txt")

		// Verify that data-capturing git commands used stdout-only output
		// (these are called via ExecuteCommandWithOutput, not combined output)
		foundLsFiles := false
		foundAddN := false
		foundDiffRef := false
		foundReset := false
		for _, cmd := range stdoutOnlyCommands {
			if strings.Contains(cmd, "git ls-files") && strings.Contains(cmd, "--others") {
				foundLsFiles = true
				requireSandboxWorktreeRootCommand(t, cmd, "git ls-files -z --others --exclude-standard")
			}
			if strings.Contains(cmd, "git add -N") {
				foundAddN = true
				requireSandboxWorktreeRootCommand(t, cmd, "git add -N --")
			}
			if isSandboxPullDiffCommand(cmd) {
				foundDiffRef = true
				requireSandboxWorktreeRootCommand(t, cmd, vcstypes.PatchDiffCommand("git", "--binary", "--full-index", "--no-renames", "refs/rwx-sync"))
			}
			if strings.Contains(cmd, "git reset HEAD") {
				foundReset = true
				requireSandboxWorktreeRootCommand(t, cmd, "git reset HEAD --")
			}
		}
		require.True(t, foundLsFiles, "git ls-files should use stdout-only output")
		require.True(t, foundAddN, "git add -N should use stdout-only output")
		require.True(t, foundDiffRef, "git diff refs/rwx-sync should use stdout-only output")
		require.Contains(t, pullDiffCommand, "--binary")
		require.Contains(t, pullDiffCommand, "--full-index")
		require.True(t, foundReset, "git reset HEAD should use stdout-only output")
	})

	t.Run("pull stages untracked non-ASCII paths from NUL-delimited output", func(t *testing.T) {
		setup := setupTest(t)

		runID := "run-pull-nul-paths"
		address := "192.168.1.1:22"
		untrackedPath := "café.txt"
		var addCommand string
		var resetCommand string

		setup.mockAPI.MockGetSandboxConnectionInfo = func(id, token string) (api.SandboxConnectionInfo, error) {
			return api.SandboxConnectionInfo{
				Sandboxable:    true,
				Address:        address,
				PrivateUserKey: sandboxPrivateTestKey,
				PublicHostKey:  sandboxPublicTestKey,
			}, nil
		}

		setup.mockSSH.MockConnect = func(addr string, _ ssh.ClientConfig) error {
			return nil
		}

		sandboxPatch := "diff --git a/caf\\303\\251.txt b/caf\\303\\251.txt\nnew file mode 100644\nindex 0000000..abc1234\n--- /dev/null\n+++ b/caf\\303\\251.txt\n@@ -0,0 +1 @@\n+new file\n"

		setup.mockSSH.MockExecuteCommandWithOutput = func(cmd string) (int, string, error) {
			switch {
			case strings.Contains(cmd, "git ls-files"):
				require.Contains(t, cmd, "-z")
				return 0, untrackedPath + "\x00", nil
			case strings.Contains(cmd, "git add -N"):
				addCommand = cmd
				return 0, "", nil
			case isSandboxPullDiffCommand(cmd):
				return 0, sandboxPatch, nil
			case strings.Contains(cmd, "git reset HEAD"):
				resetCommand = cmd
				return 0, "", nil
			default:
				return 0, "", nil
			}
		}

		setup.mockSSH.MockExecuteCommand = func(cmd string) (int, error) {
			return 0, nil
		}

		setup.mockVCS.MockGeneratePatch = func(pathspec []string) ([]byte, *vcs.LFSChangedFilesMetadata, error) {
			return nil, nil, nil
		}

		result, err := setup.service.ExecSandbox(cli.ExecSandboxConfig{
			ConfigFile: setup.absConfig(".rwx/sandbox.yml"),
			Command:    []string{"echo", "hello"},
			RunID:      runID,
			Json:       true,
		})

		require.NoError(t, err)
		require.Equal(t, 0, result.ExitCode)
		require.Contains(t, addCommand, "'"+untrackedPath+"'")
		require.Contains(t, resetCommand, "'"+untrackedPath+"'")
	})

	t.Run("pull only includes sandbox exec-changed files", func(t *testing.T) {
		// With the sync snapshot commit, the sandbox diff only captures changes made
		// during exec (not local changes that were synced before exec). Local changes
		// are already present in the working tree and don't need to be pulled back.
		setup := setupTest(t)

		runID := "run-pull-local-changes"
		address := "192.168.1.1:22"

		setup.mockAPI.MockGetSandboxConnectionInfo = func(id, token string) (api.SandboxConnectionInfo, error) {
			return api.SandboxConnectionInfo{
				Sandboxable:    true,
				Address:        address,
				PrivateUserKey: sandboxPrivateTestKey,
				PublicHostKey:  sandboxPublicTestKey,
			}, nil
		}

		setup.mockSSH.MockConnect = func(addr string, _ ssh.ClientConfig) error {
			return nil
		}

		// Sandbox has changes to file-a.txt only (exec-only changes)
		sandboxPatch := "diff --git a/file-a.txt b/file-a.txt\nindex abc..def 100644\n--- a/file-a.txt\n+++ b/file-a.txt\n@@ -1 +1 @@\n-old\n+new\n"

		setup.mockSSH.MockExecuteCommandWithOutput = func(cmd string) (int, string, error) {
			if isSandboxPullDiffCommand(cmd) {
				return 0, sandboxPatch, nil
			}
			return 0, "", nil
		}

		setup.mockSSH.MockExecuteCommand = func(cmd string) (int, error) {
			return 0, nil
		}

		result, err := setup.service.ExecSandbox(cli.ExecSandboxConfig{
			ConfigFile: setup.absConfig(".rwx/sandbox.yml"),
			Command:    []string{"echo", "hello"},
			RunID:      runID,
			Json:       true,
		})

		require.NoError(t, err)
		require.Equal(t, 0, result.ExitCode)
		// Only sandbox exec-changed files should be in the pulled files list
		require.Contains(t, result.PulledFiles, "file-a.txt")
		require.Equal(t, 1, len(result.PulledFiles))
	})

	t.Run("pull errors leave sandbox changes intact", func(t *testing.T) {
		setup := setupTest(t)

		runID := "run-pull-err-123"
		address := "192.168.1.1:22"

		setup.mockAPI.MockGetSandboxConnectionInfo = func(id, token string) (api.SandboxConnectionInfo, error) {
			return api.SandboxConnectionInfo{
				Sandboxable:    true,
				Address:        address,
				PrivateUserKey: sandboxPrivateTestKey,
				PublicHostKey:  sandboxPublicTestKey,
			}, nil
		}

		setup.mockSSH.MockConnect = func(addr string, _ ssh.ClientConfig) error {
			return nil
		}

		var commandOrder []string
		setup.mockSSH.MockExecuteCommandWithOutput = func(cmd string) (int, string, error) {
			commandOrder = append(commandOrder, cmd)
			if strings.Contains(cmd, "git ls-files") {
				return 1, "fatal: not a git repository", nil // Pull fails
			}
			return 0, "", nil
		}

		setup.mockSSH.MockExecuteCommand = func(cmd string) (int, error) {
			commandOrder = append(commandOrder, cmd)
			if strings.Contains(cmd, "rev-parse --verify -q refs/rwx-sync") {
				return 1, nil
			}
			return 0, nil
		}

		result, err := setup.service.ExecSandbox(cli.ExecSandboxConfig{
			ConfigFile: setup.absConfig(".rwx/sandbox.yml"),
			Command:    []string{"echo", "hello"},
			RunID:      runID,
			Json:       true,
		})

		require.Error(t, err)
		require.Nil(t, result)
		require.Contains(t, err.Error(), "failed to pull changes from sandbox")

		cleanIdx := sandboxCommandIndex(commandOrder, "git clean -fd >/dev/null 2>&1")
		execIdx := slices.Index(commandOrder, "echo hello")
		pullIdx := slices.IndexFunc(commandOrder, func(cmd string) bool {
			return strings.Contains(cmd, "git ls-files") && strings.Contains(cmd, "--others")
		})
		require.NotEqual(t, -1, cleanIdx, "sandbox should still be cleaned before exec")
		require.Less(t, cleanIdx, execIdx)
		require.Less(t, execIdx, pullIdx)
		for _, cmd := range commandOrder[pullIdx+1:] {
			require.NotContains(t, cmd, "git clean", "pull failure must not trigger post-command cleanup")
			require.NotContains(t, cmd, "git checkout", "pull failure must not trigger post-command reset")
		}
	})

}

func TestService_ExecSandbox_PullPatchFailureRecovery(t *testing.T) {
	t.Run("retries with --reject on apply failure and reports .rej files", func(t *testing.T) {
		setup := setupTest(t)

		runID := "run-reject-123"
		address := "192.168.1.1:22"

		setup.mockAPI.MockGetSandboxConnectionInfo = func(id, token string) (api.SandboxConnectionInfo, error) {
			return api.SandboxConnectionInfo{
				Sandboxable:    true,
				Address:        address,
				PrivateUserKey: sandboxPrivateTestKey,
				PublicHostKey:  sandboxPublicTestKey,
			}, nil
		}

		setup.mockSSH.MockConnect = func(addr string, _ ssh.ClientConfig) error {
			return nil
		}

		sandboxPatch := "diff --git a/file.txt b/file.txt\nindex abc..def 100644\n--- a/file.txt\n+++ b/file.txt\n@@ -1 +1 @@\n-old\n+new\n"

		setup.mockSSH.MockExecuteCommandWithOutput = func(cmd string) (int, string, error) {
			if isSandboxPullDiffCommand(cmd) {
				return 0, sandboxPatch, nil
			}
			return 0, "", nil
		}

		setup.mockSSH.MockExecuteCommand = func(cmd string) (int, error) {
			return 0, nil
		}

		setup.mockVCS.MockGeneratePatch = func(pathspec []string) ([]byte, *vcs.LFSChangedFilesMetadata, error) {
			return nil, nil, nil
		}

		// First apply fails
		setup.mockVCS.MockApplyPatch = func(patch []byte) *exec.Cmd {
			return exec.Command("false")
		}

		// --reject also fails (partial apply), and create a .rej file to simulate
		setup.mockVCS.MockApplyPatchReject = func(patch []byte) *exec.Cmd {
			// Create a .rej file to simulate partial apply
			_ = os.WriteFile(filepath.Join(setup.tmp, "file.txt.rej"), []byte("rejected hunk"), 0644)
			return exec.Command("false")
		}

		result, err := setup.service.ExecSandbox(cli.ExecSandboxConfig{
			ConfigFile: setup.absConfig(".rwx/sandbox.yml"),
			Command:    []string{"echo", "hello"},
			RunID:      runID,
			Json:       true,
		})

		require.Error(t, err)
		require.Nil(t, result)
		require.Contains(t, err.Error(), "file.txt (see file.txt.rej)")
		require.Contains(t, err.Error(), "Resolve the conflicts")
	})

	t.Run("cleans up saved patch when --reject succeeds fully", func(t *testing.T) {
		setup := setupTest(t)

		runID := "run-reject-ok-123"
		address := "192.168.1.1:22"

		// Create .rwx directory so the patch can be saved
		rwxDir := filepath.Join(setup.tmp, ".rwx", "sandboxes")
		require.NoError(t, os.MkdirAll(rwxDir, 0755))

		setup.mockAPI.MockGetSandboxConnectionInfo = func(id, token string) (api.SandboxConnectionInfo, error) {
			return api.SandboxConnectionInfo{
				Sandboxable:    true,
				Address:        address,
				PrivateUserKey: sandboxPrivateTestKey,
				PublicHostKey:  sandboxPublicTestKey,
			}, nil
		}

		setup.mockSSH.MockConnect = func(addr string, _ ssh.ClientConfig) error {
			return nil
		}

		sandboxPatch := "diff --git a/file.txt b/file.txt\nindex abc..def 100644\n--- a/file.txt\n+++ b/file.txt\n@@ -1 +1 @@\n-old\n+new\n"

		setup.mockSSH.MockExecuteCommandWithOutput = func(cmd string) (int, string, error) {
			if isSandboxPullDiffCommand(cmd) {
				return 0, sandboxPatch, nil
			}
			return 0, "", nil
		}

		setup.mockSSH.MockExecuteCommand = func(cmd string) (int, error) {
			return 0, nil
		}

		setup.mockVCS.MockGeneratePatch = func(pathspec []string) ([]byte, *vcs.LFSChangedFilesMetadata, error) {
			return nil, nil, nil
		}

		// First apply fails
		setup.mockVCS.MockApplyPatch = func(patch []byte) *exec.Cmd {
			return exec.Command("false")
		}

		// --reject succeeds (all hunks applied on retry)
		setup.mockVCS.MockApplyPatchReject = func(patch []byte) *exec.Cmd {
			return exec.Command("true")
		}

		result, err := setup.service.ExecSandbox(cli.ExecSandboxConfig{
			ConfigFile: setup.absConfig(".rwx/sandbox.yml"),
			Command:    []string{"echo", "hello"},
			RunID:      runID,
			Json:       true,
		})

		require.NoError(t, err)
		require.Contains(t, result.PulledFiles, "file.txt")
		// Saved patch should be cleaned up since --reject succeeded
		_, statErr := os.Stat(filepath.Join(rwxDir, "patch-rejected.diff"))
		require.True(t, os.IsNotExist(statErr), "patch file should be cleaned up when --reject succeeds")
		// No warning should be printed
		require.NotContains(t, setup.mockStderr.String(), "conflicts")
	})

	t.Run("saves rejected patch to .rwx/sandboxes", func(t *testing.T) {
		setup := setupTest(t)

		runID := "run-save-patch-123"
		address := "192.168.1.1:22"

		// Create .rwx directory
		rwxDir := filepath.Join(setup.tmp, ".rwx", "sandboxes")
		require.NoError(t, os.MkdirAll(rwxDir, 0755))

		setup.mockAPI.MockGetSandboxConnectionInfo = func(id, token string) (api.SandboxConnectionInfo, error) {
			return api.SandboxConnectionInfo{
				Sandboxable:    true,
				Address:        address,
				PrivateUserKey: sandboxPrivateTestKey,
				PublicHostKey:  sandboxPublicTestKey,
			}, nil
		}

		setup.mockSSH.MockConnect = func(addr string, _ ssh.ClientConfig) error {
			return nil
		}

		sandboxPatch := "diff --git a/file.txt b/file.txt\nindex abc..def 100644\n--- a/file.txt\n+++ b/file.txt\n@@ -1 +1 @@\n-old\n+new\n"

		setup.mockSSH.MockExecuteCommandWithOutput = func(cmd string) (int, string, error) {
			if isSandboxPullDiffCommand(cmd) {
				return 0, sandboxPatch, nil
			}
			return 0, "", nil
		}

		setup.mockSSH.MockExecuteCommand = func(cmd string) (int, error) {
			return 0, nil
		}

		setup.mockVCS.MockGeneratePatch = func(pathspec []string) ([]byte, *vcs.LFSChangedFilesMetadata, error) {
			return nil, nil, nil
		}

		// Both apply attempts fail
		setup.mockVCS.MockApplyPatch = func(patch []byte) *exec.Cmd {
			return exec.Command("false")
		}
		setup.mockVCS.MockApplyPatchReject = func(patch []byte) *exec.Cmd {
			return exec.Command("false")
		}

		result, err := setup.service.ExecSandbox(cli.ExecSandboxConfig{
			ConfigFile: setup.absConfig(".rwx/sandbox.yml"),
			Command:    []string{"echo", "hello"},
			RunID:      runID,
			Json:       true,
		})

		require.Error(t, err)
		require.Nil(t, result)

		// Verify the patch was saved
		savedPatch, readErr := os.ReadFile(filepath.Join(rwxDir, "patch-rejected.diff"))
		require.NoError(t, readErr)
		require.Equal(t, sandboxPatch, string(savedPatch))

		require.Contains(t, err.Error(), "patch-rejected.diff")
	})

	t.Run("warns about .rej files during sync", func(t *testing.T) {
		setup := setupTest(t)

		runID := "run-rej-warn-123"
		address := "192.168.1.1:22"

		// Create a .rej file from a "previous" failed pull
		require.NoError(t, os.MkdirAll(filepath.Join(setup.tmp, "src"), 0755))
		require.NoError(t, os.WriteFile(filepath.Join(setup.tmp, "src", "main.go.rej"), []byte("old reject"), 0644))

		setup.mockAPI.MockGetSandboxConnectionInfo = func(id, token string) (api.SandboxConnectionInfo, error) {
			return api.SandboxConnectionInfo{
				Sandboxable:    true,
				Address:        address,
				PrivateUserKey: sandboxPrivateTestKey,
				PublicHostKey:  sandboxPublicTestKey,
			}, nil
		}

		setup.mockSSH.MockConnect = func(addr string, _ ssh.ClientConfig) error {
			return nil
		}

		setup.mockSSH.MockExecuteCommandWithOutput = func(cmd string) (int, string, error) {
			return 0, "", nil
		}

		setup.mockSSH.MockExecuteCommand = func(cmd string) (int, error) {
			return 0, nil
		}

		// No local changes (sync still runs the .rej check)
		setup.mockVCS.MockGeneratePatch = func(pathspec []string) ([]byte, *vcs.LFSChangedFilesMetadata, error) {
			return nil, nil, nil
		}

		_, err := setup.service.ExecSandbox(cli.ExecSandboxConfig{
			ConfigFile: setup.absConfig(".rwx/sandbox.yml"),
			Command:    []string{"echo", "hello"},
			RunID:      runID,
			Json:       true,
		})

		require.NoError(t, err)
		require.Contains(t, setup.mockStderr.String(), "unresolved .rej file(s)")
		require.Contains(t, setup.mockStderr.String(), "src/main.go.rej")
		require.Contains(t, setup.mockStderr.String(), "Resolve and delete them when possible")
	})
}

func TestService_StartSandbox(t *testing.T) {
	t.Run("sends a git patch", func(t *testing.T) {
		setup := setupTest(t)

		// Create .rwx directory and sandbox config file
		rwxDir := filepath.Join(setup.tmp, ".rwx")
		err := os.MkdirAll(rwxDir, 0o755)
		require.NoError(t, err)

		sandboxConfig := "tasks:\n  - key: sandbox\n    run: rwx-sandbox\n"
		err = os.WriteFile(filepath.Join(rwxDir, "sandbox.yml"), []byte(sandboxConfig), 0o644)
		require.NoError(t, err)

		setup.mockVCS.MockGetBranch = "main"
		setup.mockVCS.MockGetCommit = "abc123"
		setup.mockVCS.MockGetOriginUrl = "git@github.com:example/repo.git"
		setup.mockVCS.MockGeneratePatchFile = vcs.PatchFile{
			Written:        true,
			UntrackedFiles: vcs.UntrackedFilesMetadata{Files: []string{"foo.txt"}, Count: 1},
		}

		// Mock API
		setup.mockAPI.MockGetDefaultBase = func() (api.DefaultBaseResult, error) {
			return api.DefaultBaseResult{
				Image:  "ubuntu:24.04",
				Config: "rwx/base 1.0.0",
				Arch:   "x86_64",
			}, nil
		}
		setup.mockAPI.MockGetPackageVersions = func() (*api.PackageVersionsResult, error) {
			return &api.PackageVersionsResult{
				LatestMajor: make(map[string]string),
				LatestMinor: make(map[string]map[string]string),
			}, nil
		}

		var receivedPatch api.PatchMetadata
		setup.mockAPI.MockInitiateRun = func(cfg api.InitiateRunConfig) (*api.InitiateRunResult, error) {
			receivedPatch = cfg.Patch
			return &api.InitiateRunResult{
				RunID:  "run-123",
				RunURL: "https://cloud.rwx.com/mint/runs/run-123",
			}, nil
		}
		setup.mockAPI.MockCreateSandboxToken = func(cfg api.CreateSandboxTokenConfig) (*api.CreateSandboxTokenResult, error) {
			return &api.CreateSandboxTokenResult{Token: "test-token"}, nil
		}

		_, err = setup.service.StartSandbox(cli.StartSandboxConfig{
			ConfigFile: setup.absConfig(".rwx/sandbox.yml"),
			Json:       true,
		})

		require.NoError(t, err)
		require.True(t, receivedPatch.Sent, "sandbox start should send a git patch")
	})

	t.Run("passes init params to InitiateRun", func(t *testing.T) {
		setup := setupTest(t)

		// Create .rwx directory and sandbox config file
		rwxDir := filepath.Join(setup.tmp, ".rwx")
		err := os.MkdirAll(rwxDir, 0o755)
		require.NoError(t, err)

		sandboxConfig := "tasks:\n  - key: sandbox\n    run: rwx-sandbox\n"
		err = os.WriteFile(filepath.Join(rwxDir, "sandbox.yml"), []byte(sandboxConfig), 0o644)
		require.NoError(t, err)

		// Mock git
		setup.mockVCS.MockGetBranch = "main"
		setup.mockVCS.MockGetCommit = "abc123"
		setup.mockVCS.MockGetOriginUrl = "git@github.com:example/repo.git"

		// Mock API
		setup.mockAPI.MockGetDefaultBase = func() (api.DefaultBaseResult, error) {
			return api.DefaultBaseResult{
				Image:  "ubuntu:24.04",
				Config: "rwx/base 1.0.0",
				Arch:   "x86_64",
			}, nil
		}
		setup.mockAPI.MockGetPackageVersions = func() (*api.PackageVersionsResult, error) {
			return &api.PackageVersionsResult{
				LatestMajor: make(map[string]string),
				LatestMinor: make(map[string]map[string]string),
			}, nil
		}

		var receivedInitParams []api.InitializationParameter
		setup.mockAPI.MockInitiateRun = func(cfg api.InitiateRunConfig) (*api.InitiateRunResult, error) {
			receivedInitParams = cfg.InitializationParameters
			return &api.InitiateRunResult{
				RunID:  "run-init-123",
				RunURL: "https://cloud.rwx.com/mint/runs/run-init-123",
			}, nil
		}
		setup.mockAPI.MockCreateSandboxToken = func(cfg api.CreateSandboxTokenConfig) (*api.CreateSandboxTokenResult, error) {
			return &api.CreateSandboxTokenResult{Token: "test-token"}, nil
		}

		result, err := setup.service.StartSandbox(cli.StartSandboxConfig{
			ConfigFile:     setup.absConfig(".rwx/sandbox.yml"),
			Json:           true,
			InitParameters: map[string]string{"foo": "bar"},
		})

		require.NoError(t, err)
		require.Equal(t, "run-init-123", result.RunID)
		require.Equal(t, "https://cloud.rwx.com/mint/runs/run-init-123", result.RunURL)
		require.Len(t, receivedInitParams, 1)
		require.Equal(t, "foo", receivedInitParams[0].Key)
		require.Equal(t, "bar", receivedInitParams[0].Value)
	})
}

func TestService_StartSandbox_StorageLock(t *testing.T) {
	t.Run("uses caller-provided lock and persists session", func(t *testing.T) {
		setup := setupTest(t)

		rwxDir := filepath.Join(setup.tmp, ".rwx")
		require.NoError(t, os.MkdirAll(rwxDir, 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(rwxDir, "sandbox.yml"), []byte("tasks:\n  - key: sandbox\n    run: rwx-sandbox\n"), 0o644))

		setup.mockVCS.MockGetBranch = "main"
		setup.mockVCS.MockGetCommit = "abc123"
		setup.mockVCS.MockGetOriginUrl = "git@github.com:example/repo.git"

		setup.mockAPI.MockGetDefaultBase = func() (api.DefaultBaseResult, error) {
			return api.DefaultBaseResult{Image: "ubuntu:24.04", Config: "rwx/base 1.0.0", Arch: "x86_64"}, nil
		}
		setup.mockAPI.MockGetPackageVersions = func() (*api.PackageVersionsResult, error) {
			return &api.PackageVersionsResult{
				LatestMajor: make(map[string]string),
				LatestMinor: make(map[string]map[string]string),
			}, nil
		}

		setup.mockAPI.MockInitiateRun = func(cfg api.InitiateRunConfig) (*api.InitiateRunResult, error) {
			return &api.InitiateRunResult{
				RunID:  "run-lock-test",
				RunURL: "https://cloud.rwx.com/mint/runs/run-lock-test",
			}, nil
		}
		setup.mockAPI.MockCreateSandboxToken = func(cfg api.CreateSandboxTokenConfig) (*api.CreateSandboxTokenResult, error) {
			return &api.CreateSandboxTokenResult{Token: "test-token"}, nil
		}

		// Pre-acquire the lock and pass it to StartSandbox
		lock, err := cli.LockSandboxStorage()
		require.NoError(t, err)

		result, err := setup.service.StartSandbox(cli.StartSandboxConfigWithLock(cli.StartSandboxConfig{
			ConfigFile: setup.absConfig(".rwx/sandbox.yml"),
			Json:       true,
		}, lock))

		require.NoError(t, err)
		require.Equal(t, "run-lock-test", result.RunID)

		// Verify session was persisted
		storage, err := cli.LoadSandboxStorage()
		require.NoError(t, err)
		require.NotEmpty(t, storage.Sandboxes, "expected at least one session in storage")
		// Sessions are keyed by the branch the service's VCS client reports
		session, found := storage.GetSession("main", setup.absConfig(".rwx/sandbox.yml"))
		require.True(t, found)
		require.Equal(t, "run-lock-test", session.RunID)

		// Verify lock was released (we can acquire it again)
		newLock, err := cli.TryLockSandboxStorage()
		require.NoError(t, err)
		cli.UnlockSandboxStorage(newLock)
	})

	t.Run("releases caller-provided lock on InitiateRun failure", func(t *testing.T) {
		setup := setupTest(t)

		rwxDir := filepath.Join(setup.tmp, ".rwx")
		require.NoError(t, os.MkdirAll(rwxDir, 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(rwxDir, "sandbox.yml"), []byte("tasks:\n  - key: sandbox\n    run: rwx-sandbox\n"), 0o644))

		setup.mockVCS.MockGetBranch = "main"
		setup.mockVCS.MockGetCommit = "abc123"
		setup.mockVCS.MockGetOriginUrl = "git@github.com:example/repo.git"

		setup.mockAPI.MockGetDefaultBase = func() (api.DefaultBaseResult, error) {
			return api.DefaultBaseResult{Image: "ubuntu:24.04", Config: "rwx/base 1.0.0", Arch: "x86_64"}, nil
		}
		setup.mockAPI.MockGetPackageVersions = func() (*api.PackageVersionsResult, error) {
			return &api.PackageVersionsResult{
				LatestMajor: make(map[string]string),
				LatestMinor: make(map[string]map[string]string),
			}, nil
		}

		setup.mockAPI.MockInitiateRun = func(cfg api.InitiateRunConfig) (*api.InitiateRunResult, error) {
			return nil, fmt.Errorf("API error")
		}

		lock, err := cli.LockSandboxStorage()
		require.NoError(t, err)

		_, err = setup.service.StartSandbox(cli.StartSandboxConfigWithLock(cli.StartSandboxConfig{
			ConfigFile: setup.absConfig(".rwx/sandbox.yml"),
			Json:       true,
		}, lock))

		require.Error(t, err)

		// Verify lock was released despite the error
		newLock, err := cli.TryLockSandboxStorage()
		require.NoError(t, err)
		cli.UnlockSandboxStorage(newLock)
	})
}

func TestService_ExecSandbox_ConcurrentAutoCreate(t *testing.T) {
	t.Run("concurrent exec calls create only one sandbox", func(t *testing.T) {
		setup := setupTest(t)

		rwxDir := filepath.Join(setup.tmp, ".rwx")
		require.NoError(t, os.MkdirAll(rwxDir, 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(rwxDir, "sandbox.yml"), []byte("tasks:\n  - key: sandbox\n    run: rwx-sandbox\n"), 0o644))

		address := "192.168.1.1:22"

		setup.mockVCS.MockGetBranch = "main"
		setup.mockVCS.MockGetCommit = "abc123"
		setup.mockVCS.MockGetOriginUrl = "git@github.com:example/repo.git"

		setup.mockAPI.MockGetDefaultBase = func() (api.DefaultBaseResult, error) {
			return api.DefaultBaseResult{Image: "ubuntu:24.04", Config: "rwx/base 1.0.0", Arch: "x86_64"}, nil
		}
		setup.mockAPI.MockGetPackageVersions = func() (*api.PackageVersionsResult, error) {
			return &api.PackageVersionsResult{
				LatestMajor: make(map[string]string),
				LatestMinor: make(map[string]map[string]string),
			}, nil
		}

		var initiateRunCount int32
		setup.mockAPI.MockInitiateRun = func(cfg api.InitiateRunConfig) (*api.InitiateRunResult, error) {
			newCount := atomic.AddInt32(&initiateRunCount, 1)
			runID := fmt.Sprintf("run-%d", newCount)
			return &api.InitiateRunResult{
				RunID:  runID,
				RunURL: fmt.Sprintf("https://cloud.rwx.com/mint/runs/%s", runID),
			}, nil
		}
		setup.mockAPI.MockCreateSandboxToken = func(cfg api.CreateSandboxTokenConfig) (*api.CreateSandboxTokenResult, error) {
			return &api.CreateSandboxTokenResult{Token: "test-token"}, nil
		}
		setup.mockAPI.MockListSandboxRuns = func() (*api.ListSandboxRunsResult, error) {
			return &api.ListSandboxRunsResult{Runs: []api.RunSummary{}}, nil
		}
		setup.mockAPI.MockGetSandboxConnectionInfo = func(id, token string) (api.SandboxConnectionInfo, error) {
			return api.SandboxConnectionInfo{
				Sandboxable:    true,
				Address:        address,
				PrivateUserKey: sandboxPrivateTestKey,
				PublicHostKey:  sandboxPublicTestKey,
			}, nil
		}

		setup.mockSSH.MockConnect = func(addr string, _ ssh.ClientConfig) error {
			return nil
		}
		setup.mockSSH.MockExecuteCommand = func(cmd string) (int, error) {
			return 0, nil
		}
		setup.mockVCS.MockGeneratePatch = func(pathspec []string) ([]byte, *vcs.LFSChangedFilesMetadata, error) {
			return nil, nil, nil
		}

		// Create a second service that shares the same mock API and filesystem
		// but has its own stdout/stderr buffers.
		stdout2 := &strings.Builder{}
		stderr2 := &strings.Builder{}
		service2, err := cli.NewService(cli.Config{
			APIClient:        setup.mockAPI,
			NewSSHClient:     func() cli.SSHClient { return setup.mockSSH },
			SSHTunnelManager: setup.mockTunnel,
			VCSClient:        setup.mockVCS,
			DockerCLI:        setup.mockDocker,
			Stdin:            &bytes.Buffer{},
			Stdout:           stdout2,
			StdoutIsTTY:      false,
			Stderr:           stderr2,
			StderrIsTTY:      false,
		})
		require.NoError(t, err)

		var wg sync.WaitGroup
		wg.Add(2)

		var result1 *cli.ExecSandboxResult
		var err1 error
		go func() {
			defer wg.Done()
			result1, err1 = setup.service.ExecSandbox(cli.ExecSandboxConfig{
				Command: []string{"echo", "hello"},
				Json:    true,
			})
		}()

		var result2 *cli.ExecSandboxResult
		var err2 error
		go func() {
			defer wg.Done()
			result2, err2 = service2.ExecSandbox(cli.ExecSandboxConfig{
				Command: []string{"echo", "world"},
				Json:    true,
			})
		}()

		wg.Wait()

		require.NoError(t, err1)
		require.NoError(t, err2)

		// Both should use the same run — only one InitiateRun call should have happened.
		finalCount := atomic.LoadInt32(&initiateRunCount)
		require.Equal(t, int32(1), finalCount, "only one sandbox should have been created, but got %d", finalCount)
		require.Equal(t, result1.RunID, result2.RunID, "both exec calls should use the same sandbox")
	})
}

func TestService_ExecSandbox_DoesNotListRuns(t *testing.T) {
	setup := setupTest(t)

	rwxDir := filepath.Join(setup.tmp, ".rwx")
	require.NoError(t, os.MkdirAll(rwxDir, 0o755))
	configFile := filepath.Join(rwxDir, "sandbox.yml")
	require.NoError(t, os.WriteFile(configFile, []byte("tasks:\n  - key: sandbox\n    run: rwx-sandbox\n"), 0o644))

	setup.mockVCS.MockGetBranch = "main"
	setup.mockVCS.MockGetCommit = "abc123"
	setup.mockVCS.MockGetOriginUrl = "git@github.com:example/repo.git"

	state := cli.EncodeCliState("main", configFile)
	listRunsCalls := 0
	setup.mockAPI.MockListSandboxRuns = func() (*api.ListSandboxRunsResult, error) {
		listRunsCalls++
		return &api.ListSandboxRunsResult{Runs: []api.RunSummary{{ID: "run-remote", CliState: &state}}}, nil
	}
	setup.mockAPI.MockGetDefaultBase = func() (api.DefaultBaseResult, error) {
		return api.DefaultBaseResult{Image: "ubuntu:24.04", Config: "rwx/base 1.0.0", Arch: "x86_64"}, nil
	}
	setup.mockAPI.MockGetPackageVersions = func() (*api.PackageVersionsResult, error) {
		return &api.PackageVersionsResult{
			LatestMajor: make(map[string]string),
			LatestMinor: make(map[string]map[string]string),
		}, nil
	}
	setup.mockAPI.MockInitiateRun = func(cfg api.InitiateRunConfig) (*api.InitiateRunResult, error) {
		return &api.InitiateRunResult{RunID: "run-new", RunURL: "https://cloud.rwx.com/mint/runs/run-new"}, nil
	}
	setup.mockAPI.MockCreateSandboxToken = func(cfg api.CreateSandboxTokenConfig) (*api.CreateSandboxTokenResult, error) {
		return &api.CreateSandboxTokenResult{Token: "new-token"}, nil
	}
	setup.mockAPI.MockGetSandboxConnectionInfo = func(id, token string) (api.SandboxConnectionInfo, error) {
		return api.SandboxConnectionInfo{
			Sandboxable:    true,
			Address:        "192.168.1.1:22",
			PrivateUserKey: sandboxPrivateTestKey,
			PublicHostKey:  sandboxPublicTestKey,
		}, nil
	}
	setup.mockSSH.MockConnect = func(addr string, _ ssh.ClientConfig) error { return nil }
	setup.mockSSH.MockExecuteCommand = func(cmd string) (int, error) { return 0, nil }
	setup.mockVCS.MockGeneratePatch = func(pathspec []string) ([]byte, *vcs.LFSChangedFilesMetadata, error) {
		return nil, nil, nil
	}

	result, err := setup.service.ExecSandbox(cli.ExecSandboxConfig{
		Command: []string{"echo", "hello"},
		Json:    true,
	})

	require.NoError(t, err)
	require.Equal(t, "run-new", result.RunID)
	require.Zero(t, listRunsCalls)
}

func TestService_ExecSandbox_SessionReuse(t *testing.T) {
	// A ready sandbox reports Sandboxable=true with Polling.Completed=true.
	// The session must be reused, not pruned as expired.

	mockReadySandbox := func(setup *testSetup) {
		setup.mockAPI.MockGetSandboxConnectionInfo = func(id, token string) (api.SandboxConnectionInfo, error) {
			return api.SandboxConnectionInfo{
				Sandboxable:    true,
				Address:        "192.168.1.1:22",
				PrivateUserKey: sandboxPrivateTestKey,
				PublicHostKey:  sandboxPublicTestKey,
				Polling:        api.PollingResult{Completed: true},
			}, nil
		}
		setup.mockSSH.MockConnect = func(string, ssh.ClientConfig) error { return nil }
		setup.mockSSH.MockExecuteCommand = func(string) (int, error) { return 0, nil }
		setup.mockVCS.MockGeneratePatch = func([]string) ([]byte, *vcs.LFSChangedFilesMetadata, error) {
			return nil, nil, nil
		}
	}

	configureExpiredSandboxAutoCreate := func(t *testing.T, setup *testSetup, staleRunID string) string {
		t.Helper()

		rwxDir := filepath.Join(setup.tmp, ".rwx")
		require.NoError(t, os.MkdirAll(rwxDir, 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(rwxDir, "sandbox.yml"), []byte("tasks:\n  - key: sandbox\n    run: rwx-sandbox\n"), 0o644))

		configFile := setup.absConfig(".rwx/sandbox.yml")
		seedSandboxStorageMulti(t, setup.tmp, map[string]cli.SandboxSession{
			"main:" + configFile: {
				RunID:       staleRunID,
				ConfigFile:  configFile,
				ScopedToken: "token-stale",
			},
		})

		connCalls := atomic.Int32{}
		setup.mockAPI.MockGetSandboxConnectionInfo = func(id, token string) (api.SandboxConnectionInfo, error) {
			if connCalls.Add(1) == 1 {
				require.Equal(t, staleRunID, id)
				return api.SandboxConnectionInfo{
					Sandboxable:   false,
					Polling:       api.PollingResult{Completed: true},
					FailureReason: "failed",
				}, nil
			}
			return api.SandboxConnectionInfo{
				Sandboxable:    true,
				Address:        "192.168.1.1:22",
				PrivateUserKey: sandboxPrivateTestKey,
				PublicHostKey:  sandboxPublicTestKey,
			}, nil
		}

		setup.mockVCS.MockGetBranch = "main"
		setup.mockVCS.MockGetCommit = "abc123"
		setup.mockVCS.MockGetOriginUrl = "git@github.com:example/repo.git"
		setup.mockAPI.MockGetDefaultBase = func() (api.DefaultBaseResult, error) {
			return api.DefaultBaseResult{Image: "ubuntu:24.04", Config: "rwx/base 1.0.0", Arch: "x86_64"}, nil
		}
		setup.mockAPI.MockGetPackageVersions = func() (*api.PackageVersionsResult, error) {
			return &api.PackageVersionsResult{LatestMajor: map[string]string{}, LatestMinor: map[string]map[string]string{}}, nil
		}
		setup.mockAPI.MockListSandboxRuns = func() (*api.ListSandboxRunsResult, error) {
			return &api.ListSandboxRunsResult{Runs: []api.RunSummary{}}, nil
		}
		setup.mockAPI.MockInitiateRun = func(api.InitiateRunConfig) (*api.InitiateRunResult, error) {
			return &api.InitiateRunResult{RunID: "run-fresh", RunURL: "https://cloud.rwx.com/mint/runs/run-fresh"}, nil
		}
		setup.mockAPI.MockCreateSandboxToken = func(api.CreateSandboxTokenConfig) (*api.CreateSandboxTokenResult, error) {
			return &api.CreateSandboxTokenResult{Token: "token-fresh"}, nil
		}
		setup.mockSSH.MockConnect = func(string, ssh.ClientConfig) error { return nil }
		setup.mockSSH.MockExecuteCommand = func(string) (int, error) { return 0, nil }
		setup.mockVCS.MockGeneratePatch = func([]string) ([]byte, *vcs.LFSChangedFilesMetadata, error) {
			return nil, nil, nil
		}

		return configFile
	}

	t.Run("config-provided lookup reuses ready sandbox (Polling.Completed=true, Sandboxable=true)", func(t *testing.T) {
		setup := setupTest(t)

		configFile := setup.absConfig(".rwx/sandbox.yml")
		runID := "run-ready-config"
		seedSandboxStorageMulti(t, setup.tmp, map[string]cli.SandboxSession{
			"detached:" + configFile: {
				RunID:       runID,
				ConfigFile:  configFile,
				ScopedToken: "token-ready",
			},
		})

		mockReadySandbox(setup)

		result, err := setup.service.ExecSandbox(cli.ExecSandboxConfig{
			ConfigFile: configFile,
			Command:    []string{"echo", "hello"},
			Json:       true,
		})

		require.NoError(t, err)
		require.Equal(t, runID, result.RunID)

		// Session should still be in storage
		storage, err := cli.LoadSandboxStorage()
		require.NoError(t, err)
		_, found := storage.GetSession("detached", configFile)
		require.True(t, found, "session should not have been pruned")
	})

	t.Run("branch-only lookup reuses ready sandbox (Polling.Completed=true, Sandboxable=true)", func(t *testing.T) {
		setup := setupTest(t)

		configFile := setup.absConfig(".rwx/sandbox.yml")
		runID := "run-ready-branch"
		seedSandboxStorageMulti(t, setup.tmp, map[string]cli.SandboxSession{
			"detached:" + configFile: {
				RunID:       runID,
				ConfigFile:  configFile,
				ScopedToken: "token-ready",
			},
		})

		mockReadySandbox(setup)
		storagePath := filepath.Join(setup.tmp, ".rwx", "sandboxes", "sandboxes.json")
		originalModTime := time.Unix(123, 0)
		require.NoError(t, os.Chtimes(storagePath, originalModTime, originalModTime))
		connectionInfoCalls := 0
		setup.mockAPI.MockGetSandboxConnectionInfo = func(id, token string) (api.SandboxConnectionInfo, error) {
			connectionInfoCalls++
			if connectionInfoCalls == 2 {
				info, statErr := os.Stat(storagePath)
				require.NoError(t, statErr)
				require.True(t, originalModTime.Equal(info.ModTime()))
			}
			return api.SandboxConnectionInfo{
				Sandboxable:    true,
				Address:        "192.168.1.1:22",
				PrivateUserKey: sandboxPrivateTestKey,
				PublicHostKey:  sandboxPublicTestKey,
				Polling:        api.PollingResult{Completed: true},
			}, nil
		}
		activeRunLookupCalls := 0
		setup.mockAPI.MockListSandboxRuns = func() (*api.ListSandboxRunsResult, error) {
			activeRunLookupCalls++
			return &api.ListSandboxRunsResult{}, nil
		}

		// No ConfigFile — exercises the branch-only session lookup path
		// that the CI regression landed in.
		result, err := setup.service.ExecSandbox(cli.ExecSandboxConfig{
			Command: []string{"echo", "hello"},
			Json:    true,
		})

		require.NoError(t, err)
		require.Equal(t, runID, result.RunID)
		require.Equal(t, 2, connectionInfoCalls)
		require.Zero(t, activeRunLookupCalls)

		storageEvents := findEvents(setup.drainEvents(), "sandbox.storage")
		require.Len(t, storageEvents, 2)
		require.Equal(t, "skipped", storageEvents[0].Props["status"])
		require.Equal(t, "unchanged", storageEvents[0].Props["reason"])
		require.Equal(t, "post_exec_update", storageEvents[1].Props["reason"])

		storage, err := cli.LoadSandboxStorage()
		require.NoError(t, err)
		_, found := storage.GetSession("detached", configFile)
		require.True(t, found, "session should not have been pruned")
	})

	t.Run("branch-only lookup closes only the expired sandbox tunnels before pruning", func(t *testing.T) {
		setup := setupTest(t)

		expiredConfig := setup.absConfig(".rwx/expired.yml")
		activeConfig := setup.absConfig(".rwx/sandbox.yml")
		seedSandboxStorageMulti(t, setup.tmp, map[string]cli.SandboxSession{
			"detached:" + expiredConfig: {
				RunID:      "run-expired",
				ConfigFile: expiredConfig,
			},
			"detached:" + activeConfig: {
				RunID:      "run-active",
				ConfigFile: activeConfig,
			},
		})

		setup.mockAPI.MockGetSandboxConnectionInfo = func(id, token string) (api.SandboxConnectionInfo, error) {
			if id == "run-expired" {
				return api.SandboxConnectionInfo{Polling: api.PollingResult{Completed: true}}, nil
			}
			require.Equal(t, "run-active", id)
			return api.SandboxConnectionInfo{
				Sandboxable:    true,
				Address:        "192.168.1.1:22",
				PrivateUserKey: sandboxPrivateTestKey,
				PublicHostKey:  sandboxPublicTestKey,
			}, nil
		}
		var closedRunIDs []string
		setup.mockTunnel.MockCloseAll = func(runID, stateDirectory string) error {
			closedRunIDs = append(closedRunIDs, runID)
			storage, err := cli.LoadSandboxStorage()
			require.NoError(t, err)
			_, _, found := storage.FindByRunID(runID)
			require.True(t, found, "tunnels should close before the expired session is pruned")
			return nil
		}
		setup.mockSSH.MockConnect = func(string, ssh.ClientConfig) error { return nil }
		setup.mockSSH.MockExecuteCommand = func(string) (int, error) { return 0, nil }
		setup.mockVCS.MockGeneratePatch = func([]string) ([]byte, *vcs.LFSChangedFilesMetadata, error) {
			return nil, nil, nil
		}

		result, err := setup.service.ExecSandbox(cli.ExecSandboxConfig{
			Command: []string{"echo", "hello"},
			Json:    true,
		})

		require.NoError(t, err)
		require.Equal(t, "run-active", result.RunID)
		require.Equal(t, []string{"run-expired"}, closedRunIDs)

		storage, err := cli.LoadSandboxStorage()
		require.NoError(t, err)
		_, _, foundExpired := storage.FindByRunID("run-expired")
		require.False(t, foundExpired)
		_, _, foundActive := storage.FindByRunID("run-active")
		require.True(t, foundActive)
	})

	t.Run("config-provided lookup prunes session when run finished without becoming sandboxable", func(t *testing.T) {
		setup := setupTest(t)
		staleRunID := "run-finished"
		configFile := configureExpiredSandboxAutoCreate(t, setup, staleRunID)
		var closedRunIDs []string
		setup.mockTunnel.MockCloseAll = func(runID, stateDirectory string) error {
			closedRunIDs = append(closedRunIDs, runID)
			storage, err := cli.LoadSandboxStorage()
			require.NoError(t, err)
			_, _, found := storage.FindByRunID(runID)
			require.True(t, found, "tunnels should close before the expired session is pruned")
			return nil
		}

		result, err := setup.service.ExecSandbox(cli.ExecSandboxConfig{
			ConfigFile: configFile,
			Command:    []string{"echo", "hello"},
			Json:       true,
		})

		require.NoError(t, err)
		require.Equal(t, "run-fresh", result.RunID, "stale session should be pruned and a new run created")
		require.Equal(t, []string{staleRunID}, closedRunIDs)

		storage, err := cli.LoadSandboxStorage()
		require.NoError(t, err)
		_, _, foundOld := storage.FindByRunID(staleRunID)
		require.False(t, foundOld, "fresh sandbox should not retain the expired session")
		_, _, foundFresh := storage.FindByRunID("run-fresh")
		require.True(t, foundFresh)
	})

	t.Run("tunnel cleanup failure warns without blocking prune or fresh sandbox creation", func(t *testing.T) {
		setup := setupTest(t)
		staleRunID := "run-close-fails"
		configFile := configureExpiredSandboxAutoCreate(t, setup, staleRunID)
		setup.mockTunnel.MockCloseAll = func(runID, stateDirectory string) error {
			require.Equal(t, staleRunID, runID)
			return fmt.Errorf("control socket unavailable")
		}

		result, err := setup.service.ExecSandbox(cli.ExecSandboxConfig{
			ConfigFile: configFile,
			Command:    []string{"echo", "hello"},
			Json:       true,
		})

		require.NoError(t, err)
		require.Equal(t, "run-fresh", result.RunID)
		require.Contains(t, setup.mockStderr.String(), "Warning: failed to close local tunnels for sandbox run-close-fails: control socket unavailable")

		storage, err := cli.LoadSandboxStorage()
		require.NoError(t, err)
		_, _, foundOld := storage.FindByRunID(staleRunID)
		require.False(t, foundOld)
		_, _, foundFresh := storage.FindByRunID("run-fresh")
		require.True(t, foundFresh)
	})
}

func TestService_ExecSandbox_InitParams(t *testing.T) {
	t.Run("lazy-create passes init params through to InitiateRun", func(t *testing.T) {
		setup := setupTest(t)

		// Create .rwx directory and sandbox config file
		rwxDir := filepath.Join(setup.tmp, ".rwx")
		err := os.MkdirAll(rwxDir, 0o755)
		require.NoError(t, err)

		sandboxConfig := "tasks:\n  - key: sandbox\n    run: rwx-sandbox\n"
		err = os.WriteFile(filepath.Join(rwxDir, "sandbox.yml"), []byte(sandboxConfig), 0o644)
		require.NoError(t, err)

		// Mock git
		setup.mockVCS.MockGetBranch = "main"
		setup.mockVCS.MockGetCommit = "abc123"
		setup.mockVCS.MockGetOriginUrl = "git@github.com:example/repo.git"

		// Mock API
		setup.mockAPI.MockGetDefaultBase = func() (api.DefaultBaseResult, error) {
			return api.DefaultBaseResult{
				Image:  "ubuntu:24.04",
				Config: "rwx/base 1.0.0",
				Arch:   "x86_64",
			}, nil
		}
		setup.mockAPI.MockGetPackageVersions = func() (*api.PackageVersionsResult, error) {
			return &api.PackageVersionsResult{
				LatestMajor: make(map[string]string),
				LatestMinor: make(map[string]map[string]string),
			}, nil
		}

		var receivedInitParams []api.InitializationParameter
		setup.mockAPI.MockInitiateRun = func(cfg api.InitiateRunConfig) (*api.InitiateRunResult, error) {
			receivedInitParams = cfg.InitializationParameters
			return &api.InitiateRunResult{
				RunID:  "run-lazy-123",
				RunURL: "https://cloud.rwx.com/mint/runs/run-lazy-123",
			}, nil
		}
		setup.mockAPI.MockCreateSandboxToken = func(cfg api.CreateSandboxTokenConfig) (*api.CreateSandboxTokenResult, error) {
			return &api.CreateSandboxTokenResult{Token: "test-token"}, nil
		}

		address := "192.168.1.1:22"
		setup.mockAPI.MockGetSandboxConnectionInfo = func(id, token string) (api.SandboxConnectionInfo, error) {
			return api.SandboxConnectionInfo{
				Sandboxable:    true,
				Address:        address,
				PrivateUserKey: sandboxPrivateTestKey,
				PublicHostKey:  sandboxPublicTestKey,
			}, nil
		}

		setup.mockSSH.MockConnect = func(addr string, _ ssh.ClientConfig) error {
			return nil
		}
		setup.mockSSH.MockExecuteCommand = func(cmd string) (int, error) {
			return 0, nil
		}
		setup.mockVCS.MockGeneratePatch = func(pathspec []string) ([]byte, *vcs.LFSChangedFilesMetadata, error) {
			return nil, nil, nil
		}

		// No RunID provided - forces lazy-create path
		result, err := setup.service.ExecSandbox(cli.ExecSandboxConfig{
			Command:        []string{"echo", "hello"},
			Json:           true,
			InitParameters: map[string]string{"foo": "bar"},
		})

		require.NoError(t, err)
		require.Equal(t, "run-lazy-123", result.RunID)
		require.Len(t, receivedInitParams, 1)
		require.Equal(t, "foo", receivedInitParams[0].Key)
		require.Equal(t, "bar", receivedInitParams[0].Value)
	})
}

func TestService_StopSandbox(t *testing.T) {
	t.Run("returns error when no sandbox exists for current directory", func(t *testing.T) {
		setup := setupTest(t)

		_, err := setup.service.StopSandbox(cli.StopSandboxConfig{
			Json: true,
		})

		require.Error(t, err)
		require.Contains(t, err.Error(), "No sandbox found")
	})

	t.Run("returns error when sandbox ID not found in storage", func(t *testing.T) {
		setup := setupTest(t)

		_, err := setup.service.StopSandbox(cli.StopSandboxConfig{
			RunID: "nonexistent-run",
			Json:  true,
		})

		require.Error(t, err)
		require.Contains(t, err.Error(), "not found in local storage")
	})

	t.Run("calls CancelRun for active but not yet sandboxable run", func(t *testing.T) {
		setup := setupTest(t)
		seedSandboxStorage(t, setup.tmp, "run-initializing", "scoped-token-123")

		cancelCalled := false
		connInfoCalls := atomic.Int32{}
		setup.mockAPI.MockGetSandboxConnectionInfo = func(runID, token string) (api.SandboxConnectionInfo, error) {
			if connInfoCalls.Add(1) == 1 {
				return api.SandboxConnectionInfo{
					Sandboxable: false,
					Polling:     api.PollingResult{Completed: false},
				}, nil
			}
			return api.SandboxConnectionInfo{Polling: api.PollingResult{Completed: true}}, nil
		}
		setup.mockAPI.MockCancelRun = func(runID, scopedToken string) error {
			require.Equal(t, "run-initializing", runID)
			require.Equal(t, "scoped-token-123", scopedToken)
			cancelCalled = true
			return nil
		}

		result, err := setup.service.StopSandbox(cli.StopSandboxConfig{
			RunID: "run-initializing",
			Json:  true,
		})

		require.NoError(t, err)
		require.True(t, cancelCalled, "CancelRun should have been called")
		require.Len(t, result.Stopped, 1)
		require.True(t, result.Stopped[0].WasRunning)

		stopEvent := findEvent(setup.drainEvents(), "sandbox.stop")
		require.NotNil(t, stopEvent)
		require.Equal(t, "api", stopEvent.Props["cancel_method"])
	})

	t.Run("logs warning when CancelRun fails but still succeeds", func(t *testing.T) {
		setup := setupTest(t)
		seedSandboxStorage(t, setup.tmp, "run-cancel-fail", "token-456")

		connInfoCalls := atomic.Int32{}
		setup.mockAPI.MockGetSandboxConnectionInfo = func(runID, token string) (api.SandboxConnectionInfo, error) {
			if connInfoCalls.Add(1) == 1 {
				return api.SandboxConnectionInfo{
					Sandboxable: false,
					Polling:     api.PollingResult{Completed: false},
				}, nil
			}
			return api.SandboxConnectionInfo{Polling: api.PollingResult{Completed: true}}, nil
		}
		setup.mockAPI.MockCancelRun = func(runID, scopedToken string) error {
			return errors.New("server error")
		}

		result, err := setup.service.StopSandbox(cli.StopSandboxConfig{
			RunID: "run-cancel-fail",
			Json:  true,
		})

		require.NoError(t, err)
		require.Len(t, result.Stopped, 1)
		require.True(t, result.Stopped[0].WasRunning)
		require.Contains(t, setup.mockStderr.String(), "Warning: failed to cancel run")
	})

	t.Run("does not call CancelRun for sandboxable run", func(t *testing.T) {
		setup := setupTest(t)
		seedSandboxStorage(t, setup.tmp, "run-sandboxable", "token-789")

		connInfoCalls := atomic.Int32{}
		setup.mockAPI.MockGetSandboxConnectionInfo = func(runID, token string) (api.SandboxConnectionInfo, error) {
			if connInfoCalls.Add(1) == 1 {
				return api.SandboxConnectionInfo{
					Sandboxable:    true,
					Address:        "192.168.1.1:22",
					PrivateUserKey: sandboxPrivateTestKey,
					PublicHostKey:  sandboxPublicTestKey,
				}, nil
			}
			return api.SandboxConnectionInfo{Polling: api.PollingResult{Completed: true}}, nil
		}
		setup.mockSSH.MockConnect = func(addr string, _ ssh.ClientConfig) error {
			return nil
		}
		setup.mockSSH.MockExecuteCommand = func(cmd string) (int, error) {
			return 0, nil
		}
		setup.mockAPI.MockCancelRun = func(runID, scopedToken string) error {
			t.Fatal("CancelRun should not be called for sandboxable runs")
			return nil
		}

		result, err := setup.service.StopSandbox(cli.StopSandboxConfig{
			RunID: "run-sandboxable",
			Json:  true,
		})

		require.NoError(t, err)
		require.Len(t, result.Stopped, 1)
		require.True(t, result.Stopped[0].WasRunning)
	})

	t.Run("calls CancelRun when SSH connection fails for sandboxable run", func(t *testing.T) {
		setup := setupTest(t)
		seedSandboxStorage(t, setup.tmp, "run-ssh-fail", "token-ssh")

		connInfoCalls := atomic.Int32{}
		setup.mockAPI.MockGetSandboxConnectionInfo = func(runID, token string) (api.SandboxConnectionInfo, error) {
			if connInfoCalls.Add(1) == 1 {
				return api.SandboxConnectionInfo{
					Sandboxable:    true,
					Address:        "192.168.1.1:22",
					PrivateUserKey: sandboxPrivateTestKey,
					PublicHostKey:  sandboxPublicTestKey,
				}, nil
			}
			return api.SandboxConnectionInfo{Polling: api.PollingResult{Completed: true}}, nil
		}
		setup.mockSSH.MockConnect = func(addr string, _ ssh.ClientConfig) error {
			return errors.New("connection timed out")
		}
		cancelCalled := false
		setup.mockAPI.MockCancelRun = func(runID, scopedToken string) error {
			require.Equal(t, "run-ssh-fail", runID)
			require.Equal(t, "token-ssh", scopedToken)
			cancelCalled = true
			return nil
		}

		result, err := setup.service.StopSandbox(cli.StopSandboxConfig{
			RunID: "run-ssh-fail",
			Json:  true,
		})

		require.NoError(t, err)
		require.True(t, cancelCalled, "CancelRun should have been called when SSH fails")
		require.Len(t, result.Stopped, 1)
		require.True(t, result.Stopped[0].WasRunning)

		stopEvent := findEvent(setup.drainEvents(), "sandbox.stop")
		require.NotNil(t, stopEvent)
		require.Equal(t, "api", stopEvent.Props["cancel_method"])
	})

	t.Run("does not call CancelRun for completed run", func(t *testing.T) {
		setup := setupTest(t)
		seedSandboxStorage(t, setup.tmp, "run-completed", "token-done")

		setup.mockAPI.MockGetSandboxConnectionInfo = func(runID, token string) (api.SandboxConnectionInfo, error) {
			return api.SandboxConnectionInfo{
				Sandboxable: false,
				Polling:     api.PollingResult{Completed: true},
			}, nil
		}
		setup.mockAPI.MockCancelRun = func(runID, scopedToken string) error {
			t.Fatal("CancelRun should not be called for completed runs")
			return nil
		}

		result, err := setup.service.StopSandbox(cli.StopSandboxConfig{
			RunID: "run-completed",
			Json:  true,
		})

		require.NoError(t, err)
		require.Len(t, result.Stopped, 1)
		require.False(t, result.Stopped[0].WasRunning)
	})
}

func TestService_StopSandbox_WaitsForCompletion(t *testing.T) {
	t.Run("polls until server confirms completion", func(t *testing.T) {
		setup := setupTest(t)
		seedSandboxStorage(t, setup.tmp, "run-poll", "token-poll")

		callCount := atomic.Int32{}
		setup.mockAPI.MockGetSandboxConnectionInfo = func(runID, token string) (api.SandboxConnectionInfo, error) {
			n := callCount.Add(1)
			if n == 1 {
				// First call: stop check — sandbox is still active
				return api.SandboxConnectionInfo{
					Sandboxable: false,
					Polling:     api.PollingResult{Completed: false},
				}, nil
			}
			if n == 2 {
				// Second call: first poll — still in progress
				return api.SandboxConnectionInfo{
					Polling: api.PollingResult{Completed: false},
				}, nil
			}
			// Third call: completed
			return api.SandboxConnectionInfo{
				Polling: api.PollingResult{Completed: true},
			}, nil
		}
		setup.mockAPI.MockCancelRun = func(runID, scopedToken string) error {
			return nil
		}

		result, err := setup.service.StopSandbox(cli.StopSandboxConfig{
			RunID: "run-poll",
			Json:  true,
		})

		require.NoError(t, err)
		require.Len(t, result.Stopped, 1)
		require.True(t, result.Stopped[0].WasRunning)
		require.Equal(t, int32(3), callCount.Load(), "should have polled until completion")
	})

	t.Run("stops polling when server returns an error", func(t *testing.T) {
		setup := setupTest(t)
		seedSandboxStorage(t, setup.tmp, "run-err", "token-err")

		callCount := atomic.Int32{}
		setup.mockAPI.MockGetSandboxConnectionInfo = func(runID, token string) (api.SandboxConnectionInfo, error) {
			n := callCount.Add(1)
			if n == 1 {
				// First call: stop check
				return api.SandboxConnectionInfo{
					Sandboxable: false,
					Polling:     api.PollingResult{Completed: false},
				}, nil
			}
			// Second call: run is gone
			return api.SandboxConnectionInfo{}, errors.New("not found")
		}
		setup.mockAPI.MockCancelRun = func(runID, scopedToken string) error {
			return nil
		}

		result, err := setup.service.StopSandbox(cli.StopSandboxConfig{
			RunID: "run-err",
			Json:  true,
		})

		require.NoError(t, err)
		require.Len(t, result.Stopped, 1)
		require.Equal(t, int32(2), callCount.Load(), "should stop polling on error")
	})

	t.Run("respects server-provided backoff", func(t *testing.T) {
		setup := setupTest(t)
		seedSandboxStorage(t, setup.tmp, "run-backoff", "token-backoff")

		var pollTimes []time.Time
		callCount := atomic.Int32{}
		setup.mockAPI.MockGetSandboxConnectionInfo = func(runID, token string) (api.SandboxConnectionInfo, error) {
			n := callCount.Add(1)
			if n == 1 {
				// First call: stop check
				return api.SandboxConnectionInfo{
					Sandboxable: false,
					Polling:     api.PollingResult{Completed: false},
				}, nil
			}
			pollTimes = append(pollTimes, time.Now())
			if n == 2 {
				backoff := 100
				return api.SandboxConnectionInfo{
					Polling: api.PollingResult{Completed: false, BackoffMs: &backoff},
				}, nil
			}
			return api.SandboxConnectionInfo{
				Polling: api.PollingResult{Completed: true},
			}, nil
		}
		setup.mockAPI.MockCancelRun = func(runID, scopedToken string) error {
			return nil
		}

		_, err := setup.service.StopSandbox(cli.StopSandboxConfig{
			RunID: "run-backoff",
			Json:  true,
		})

		require.NoError(t, err)
		require.Len(t, pollTimes, 2)
		// The interval between polls should be at least the backoff (100ms)
		gap := pollTimes[1].Sub(pollTimes[0])
		require.GreaterOrEqual(t, gap.Milliseconds(), int64(90), "should respect server backoff")
	})

	t.Run("does not poll for already-completed sandbox", func(t *testing.T) {
		setup := setupTest(t)
		seedSandboxStorage(t, setup.tmp, "run-done", "token-done")

		callCount := atomic.Int32{}
		setup.mockAPI.MockGetSandboxConnectionInfo = func(runID, token string) (api.SandboxConnectionInfo, error) {
			callCount.Add(1)
			return api.SandboxConnectionInfo{
				Sandboxable: false,
				Polling:     api.PollingResult{Completed: true},
			}, nil
		}

		result, err := setup.service.StopSandbox(cli.StopSandboxConfig{
			RunID: "run-done",
			Json:  true,
		})

		require.NoError(t, err)
		require.Len(t, result.Stopped, 1)
		require.False(t, result.Stopped[0].WasRunning)
		// Only the initial check call, no polling
		require.Equal(t, int32(1), callCount.Load())
	})
}

func TestService_ResetSandbox(t *testing.T) {
	// setupResetMocks configures the mocks needed for StartSandbox to succeed after the old sandbox is stopped.
	setupResetMocks := func(setup *testSetup) {
		configPath := filepath.Join(setup.tmp, ".rwx", "sandbox.yml")
		_ = os.WriteFile(configPath, []byte("tasks:\n  - key: test\n"), 0o644)

		setup.mockVCS.MockGetBranch = "main"
		setup.mockVCS.MockGetCommit = "abc123"
		setup.mockVCS.MockGetOriginUrl = "https://github.com/test/repo"
		setup.mockVCS.MockGeneratePatchFile = vcs.PatchFile{}

		setup.mockAPI.MockInitiateRun = func(cfg api.InitiateRunConfig) (*api.InitiateRunResult, error) {
			return &api.InitiateRunResult{
				RunID:  "run-new",
				RunURL: "https://cloud.rwx.com/runs/run-new",
			}, nil
		}
		setup.mockAPI.MockCreateSandboxToken = func(cfg api.CreateSandboxTokenConfig) (*api.CreateSandboxTokenResult, error) {
			return &api.CreateSandboxTokenResult{Token: "token"}, nil
		}
		setup.mockAPI.MockGetDefaultBase = func() (api.DefaultBaseResult, error) {
			return api.DefaultBaseResult{}, nil
		}
		setup.mockAPI.MockGetPackageVersions = func() (*api.PackageVersionsResult, error) {
			return &api.PackageVersionsResult{}, nil
		}
	}

	// seedResetStorage initializes a git repo on "main" and writes a sandbox session
	// keyed by branch+configFile so ResetSandbox can find it via GetCurrentBranch.
	seedResetStorage := func(t *testing.T, setup *testSetup, runID, scopedToken string) {
		t.Helper()

		// The .rwx directory is placed at the repository root, so the temp dir
		// has to be one.
		cmd := exec.Command("git", "init", "-b", "main")
		cmd.Dir = setup.tmp
		require.NoError(t, cmd.Run())
		cmd = exec.Command("git", "commit", "--allow-empty", "-m", "init")
		cmd.Dir = setup.tmp
		require.NoError(t, cmd.Run())

		storageDir := filepath.Join(setup.tmp, ".rwx", "sandboxes")
		require.NoError(t, os.MkdirAll(storageDir, 0o755))

		configFile := filepath.Join(setup.tmp, ".rwx", "sandbox.yml")
		key := cli.SessionKey("main", configFile)
		storage := cli.SandboxStorage{
			Version: 1,
			Sandboxes: map[string]cli.SandboxSession{
				key: {
					RunID:       runID,
					ConfigFile:  configFile,
					ScopedToken: scopedToken,
				},
			},
		}
		data, err := json.Marshal(storage)
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(filepath.Join(storageDir, "sandboxes.json"), data, 0o644))
	}

	t.Run("calls CancelRun for active but not yet sandboxable run", func(t *testing.T) {
		setup := setupTest(t)
		setupResetMocks(setup)
		seedResetStorage(t, setup, "run-initializing", "scoped-token-123")

		cancelCalled := false
		connInfoCalls := atomic.Int32{}
		setup.mockAPI.MockGetSandboxConnectionInfo = func(runID, token string) (api.SandboxConnectionInfo, error) {
			if connInfoCalls.Add(1) == 1 {
				return api.SandboxConnectionInfo{
					Sandboxable: false,
					Polling:     api.PollingResult{Completed: false},
				}, nil
			}
			return api.SandboxConnectionInfo{Polling: api.PollingResult{Completed: true}}, nil
		}
		setup.mockAPI.MockCancelRun = func(runID, scopedToken string) error {
			require.Equal(t, "run-initializing", runID)
			require.Equal(t, "scoped-token-123", scopedToken)
			cancelCalled = true
			return nil
		}

		result, err := setup.service.ResetSandbox(cli.ResetSandboxConfig{
			ConfigFile: setup.absConfig(".rwx/sandbox.yml"),
			Json:       true,
		})

		require.NoError(t, err)
		require.True(t, cancelCalled, "CancelRun should have been called")
		require.Equal(t, "run-initializing", result.OldRunID)
		require.Equal(t, "run-new", result.NewRunID)

		resetEvent := findEvent(setup.drainEvents(), "sandbox.reset")
		require.NotNil(t, resetEvent)
		require.Equal(t, "api", resetEvent.Props["cancel_method"])
	})

	t.Run("calls CancelRun when SSH connection fails for sandboxable run", func(t *testing.T) {
		setup := setupTest(t)
		setupResetMocks(setup)
		seedResetStorage(t, setup, "run-ssh-fail", "token-ssh")

		connInfoCalls := atomic.Int32{}
		setup.mockAPI.MockGetSandboxConnectionInfo = func(runID, token string) (api.SandboxConnectionInfo, error) {
			if connInfoCalls.Add(1) == 1 {
				return api.SandboxConnectionInfo{
					Sandboxable:    true,
					Address:        "192.168.1.1:22",
					PrivateUserKey: sandboxPrivateTestKey,
					PublicHostKey:  sandboxPublicTestKey,
				}, nil
			}
			return api.SandboxConnectionInfo{Polling: api.PollingResult{Completed: true}}, nil
		}
		setup.mockSSH.MockConnect = func(addr string, _ ssh.ClientConfig) error {
			return errors.New("connection timed out")
		}
		cancelCalled := false
		setup.mockAPI.MockCancelRun = func(runID, scopedToken string) error {
			require.Equal(t, "run-ssh-fail", runID)
			require.Equal(t, "token-ssh", scopedToken)
			cancelCalled = true
			return nil
		}

		result, err := setup.service.ResetSandbox(cli.ResetSandboxConfig{
			ConfigFile: setup.absConfig(".rwx/sandbox.yml"),
			Json:       true,
		})

		require.NoError(t, err)
		require.True(t, cancelCalled, "CancelRun should have been called when SSH fails")
		require.Equal(t, "run-ssh-fail", result.OldRunID)
		require.Equal(t, "run-new", result.NewRunID)

		resetEvent := findEvent(setup.drainEvents(), "sandbox.reset")
		require.NotNil(t, resetEvent)
		require.Equal(t, "api", resetEvent.Props["cancel_method"])
	})

	t.Run("does not call CancelRun for completed run", func(t *testing.T) {
		setup := setupTest(t)
		setupResetMocks(setup)
		seedResetStorage(t, setup, "run-completed", "token-done")

		setup.mockAPI.MockGetSandboxConnectionInfo = func(runID, token string) (api.SandboxConnectionInfo, error) {
			return api.SandboxConnectionInfo{
				Sandboxable: false,
				Polling:     api.PollingResult{Completed: true},
			}, nil
		}
		setup.mockAPI.MockCancelRun = func(runID, scopedToken string) error {
			t.Fatal("CancelRun should not be called for completed runs")
			return nil
		}

		result, err := setup.service.ResetSandbox(cli.ResetSandboxConfig{
			ConfigFile: setup.absConfig(".rwx/sandbox.yml"),
			Json:       true,
		})

		require.NoError(t, err)
		require.Equal(t, "run-completed", result.OldRunID)
		require.Equal(t, "run-new", result.NewRunID)

		resetEvent := findEvent(setup.drainEvents(), "sandbox.reset")
		require.NotNil(t, resetEvent)
		require.Equal(t, "", resetEvent.Props["cancel_method"])
	})
}

// seedSandboxStorage writes a sandbox session into storage within the test's temp HOME directory.
func seedSandboxStorage(t *testing.T, tmpHome, runID, scopedToken string) {
	t.Helper()

	storageDir := filepath.Join(tmpHome, ".rwx", "sandboxes")
	require.NoError(t, os.MkdirAll(storageDir, 0o755))

	configFile := filepath.Join(tmpHome, ".rwx", "sandbox.yml")
	storage := cli.SandboxStorage{
		Version: 1,
		Sandboxes: map[string]cli.SandboxSession{
			"test-key": {
				RunID:       runID,
				ConfigFile:  configFile,
				ScopedToken: scopedToken,
			},
		},
	}

	data, err := json.Marshal(storage)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(storageDir, "sandboxes.json"), data, 0o644))
}

func TestService_ExecSandbox_RunURL(t *testing.T) {
	t.Run("returns empty RunURL when no server-provided URL is stored", func(t *testing.T) {
		setup := setupTest(t)

		runID := "run-no-url"
		address := "192.168.1.1:22"

		setup.mockAPI.MockGetSandboxConnectionInfo = func(id, token string) (api.SandboxConnectionInfo, error) {
			return api.SandboxConnectionInfo{
				Sandboxable:    true,
				Address:        address,
				PrivateUserKey: sandboxPrivateTestKey,
				PublicHostKey:  sandboxPublicTestKey,
			}, nil
		}

		setup.mockSSH.MockConnect = func(addr string, _ ssh.ClientConfig) error {
			return nil
		}

		setup.mockSSH.MockExecuteCommand = func(cmd string) (int, error) {
			return 0, nil
		}

		setup.mockVCS.MockGeneratePatch = func(pathspec []string) ([]byte, *vcs.LFSChangedFilesMetadata, error) {
			return nil, nil, nil
		}

		result, err := setup.service.ExecSandbox(cli.ExecSandboxConfig{
			ConfigFile: setup.absConfig(".rwx/sandbox.yml"),
			Command:    []string{"echo", "hello"},
			RunID:      runID,
			Json:       true,
		})

		require.NoError(t, err)
		require.Equal(t, "", result.RunURL)
	})
}

func TestService_StartSandbox_RunURL(t *testing.T) {
	t.Run("reattach via --id returns empty RunURL", func(t *testing.T) {
		setup := setupTest(t)

		runID := "run-reattach-no-url"

		setup.mockAPI.MockGetSandboxConnectionInfo = func(id, token string) (api.SandboxConnectionInfo, error) {
			return api.SandboxConnectionInfo{
				Sandboxable: true,
				Polling:     api.PollingResult{Completed: false},
			}, nil
		}

		setup.mockAPI.MockCreateSandboxToken = func(cfg api.CreateSandboxTokenConfig) (*api.CreateSandboxTokenResult, error) {
			return &api.CreateSandboxTokenResult{Token: "test-token"}, nil
		}

		result, err := setup.service.StartSandbox(cli.StartSandboxConfig{
			ConfigFile: setup.absConfig(".rwx/sandbox.yml"),
			RunID:      runID,
			Json:       true,
		})

		require.NoError(t, err)
		require.Equal(t, "", result.RunURL)
	})

	t.Run("normal start uses server-provided RunURL", func(t *testing.T) {
		setup := setupTest(t)

		// Create .rwx directory and sandbox config file
		rwxDir := filepath.Join(setup.tmp, ".rwx")
		err := os.MkdirAll(rwxDir, 0o755)
		require.NoError(t, err)

		sandboxConfig := "tasks:\n  - key: sandbox\n    run: rwx-sandbox\n"
		err = os.WriteFile(filepath.Join(rwxDir, "sandbox.yml"), []byte(sandboxConfig), 0o644)
		require.NoError(t, err)

		setup.mockVCS.MockGetBranch = "main"
		setup.mockVCS.MockGetCommit = "abc123"
		setup.mockVCS.MockGetOriginUrl = "git@github.com:example/repo.git"

		setup.mockAPI.MockGetDefaultBase = func() (api.DefaultBaseResult, error) {
			return api.DefaultBaseResult{
				Image:  "ubuntu:24.04",
				Config: "rwx/base 1.0.0",
				Arch:   "x86_64",
			}, nil
		}
		setup.mockAPI.MockGetPackageVersions = func() (*api.PackageVersionsResult, error) {
			return &api.PackageVersionsResult{
				LatestMajor: make(map[string]string),
				LatestMinor: make(map[string]map[string]string),
			}, nil
		}

		setup.mockAPI.MockInitiateRun = func(cfg api.InitiateRunConfig) (*api.InitiateRunResult, error) {
			return &api.InitiateRunResult{
				RunID:  "run-server-url",
				RunURL: "https://cloud.rwx.com/mint/my-org/runs/run-server-url",
			}, nil
		}
		setup.mockAPI.MockCreateSandboxToken = func(cfg api.CreateSandboxTokenConfig) (*api.CreateSandboxTokenResult, error) {
			return &api.CreateSandboxTokenResult{Token: "test-token"}, nil
		}

		result, err := setup.service.StartSandbox(cli.StartSandboxConfig{
			ConfigFile: setup.absConfig(".rwx/sandbox.yml"),
			Json:       true,
		})

		require.NoError(t, err)
		// Should use the server-provided URL (which includes org slug), not a constructed one
		require.Equal(t, "https://cloud.rwx.com/mint/my-org/runs/run-server-url", result.RunURL)
	})
}

func TestService_ExecSandbox_Lock(t *testing.T) {
	t.Run("lock_requested precedes sync and exec, lock_released is last", func(t *testing.T) {
		setup := setupTest(t)
		setup.recordSSHClients()

		runID := "run-lock-order"
		address := "192.168.1.1:22"

		setup.mockAPI.MockGetSandboxConnectionInfo = func(id, token string) (api.SandboxConnectionInfo, error) {
			return api.SandboxConnectionInfo{
				Sandboxable:    true,
				Address:        address,
				PrivateUserKey: sandboxPrivateTestKey,
				PublicHostKey:  sandboxPublicTestKey,
			}, nil
		}

		setup.mockSSH.MockConnect = func(addr string, _ ssh.ClientConfig) error {
			return nil
		}

		setup.mockVCS.MockGeneratePatch = func(pathspec []string) ([]byte, *vcs.LFSChangedFilesMetadata, error) {
			return nil, nil, nil
		}

		setup.mockSSH.MockExecuteCommandWithOutput = func(cmd string) (int, string, error) {
			return 0, "", nil
		}

		var commandOrder []string
		setup.mockSSH.MockExecuteCommand = func(cmd string) (int, error) {
			commandOrder = append(commandOrder, cmd)
			return 0, nil
		}

		result, err := setup.service.ExecSandbox(cli.ExecSandboxConfig{
			ConfigFile: setup.absConfig(".rwx/sandbox.yml"),
			Command:    []string{"echo", "hello"},
			RunID:      runID,
			Json:       true,
		})

		require.NoError(t, err)
		require.Equal(t, 0, result.ExitCode)
		require.Greater(t, len(commandOrder), 2)
		require.Equal(t, "__rwx_sandbox_lock_requested__", commandOrder[0])
		require.Equal(t, "__rwx_sandbox_lock_released__", commandOrder[len(commandOrder)-1])
		require.Len(t, setup.sshClients, 1)
		require.Equal(t, 1, setup.sshClients[0].closeCount)
	})

	t.Run("lock_released is sent when sync fails", func(t *testing.T) {
		setup := setupTest(t)
		setup.recordSSHClients()

		runID := "run-lock-sync-fail"
		address := "192.168.1.1:22"

		setup.mockAPI.MockGetSandboxConnectionInfo = func(id, token string) (api.SandboxConnectionInfo, error) {
			return api.SandboxConnectionInfo{
				Sandboxable:    true,
				Address:        address,
				PrivateUserKey: sandboxPrivateTestKey,
				PublicHostKey:  sandboxPublicTestKey,
			}, nil
		}

		setup.mockSSH.MockConnect = func(addr string, _ ssh.ClientConfig) error {
			return nil
		}

		setup.mockVCS.MockGenerateDirtyPatches = func() (vcs.DirtyPatches, error) {
			return vcs.DirtyPatches{Unstaged: []byte("invalid patch")}, nil
		}

		var commandOrder []string
		setup.mockSSH.MockExecuteCommand = func(cmd string) (int, error) {
			commandOrder = append(commandOrder, cmd)
			return 0, nil
		}

		setup.mockSSH.MockExecuteCommandWithOutput = func(cmd string) (int, string, error) {
			return 0, "", nil
		}

		setup.mockSSH.MockExecuteCommandWithStdinAndCombinedOutput = func(command string, stdin io.Reader) (int, string, error) {
			return 1, "error: patch failed", nil
		}

		_, err := setup.service.ExecSandbox(cli.ExecSandboxConfig{
			ConfigFile: setup.absConfig(".rwx/sandbox.yml"),
			Command:    []string{"echo", "hello"},
			RunID:      runID,
			Json:       true,
		})

		require.Error(t, err)
		require.Contains(t, err.Error(), "git apply failed")
		require.Equal(t, "__rwx_sandbox_lock_requested__", commandOrder[0])
		require.Equal(t, "__rwx_sandbox_lock_released__", commandOrder[len(commandOrder)-1])
		require.Len(t, setup.sshClients, 1)
		require.Equal(t, 1, setup.sshClients[0].closeCount)
	})

	t.Run("lock_released is not sent when lock_requested fails", func(t *testing.T) {
		setup := setupTest(t)
		setup.recordSSHClients()

		runID := "run-lock-fail"
		address := "192.168.1.1:22"

		setup.mockAPI.MockGetSandboxConnectionInfo = func(id, token string) (api.SandboxConnectionInfo, error) {
			return api.SandboxConnectionInfo{
				Sandboxable:    true,
				Address:        address,
				PrivateUserKey: sandboxPrivateTestKey,
				PublicHostKey:  sandboxPublicTestKey,
			}, nil
		}

		setup.mockSSH.MockConnect = func(addr string, _ ssh.ClientConfig) error {
			return nil
		}

		var commandOrder []string
		setup.mockSSH.MockExecuteCommand = func(cmd string) (int, error) {
			commandOrder = append(commandOrder, cmd)
			if cmd == "__rwx_sandbox_lock_requested__" {
				return -1, fmt.Errorf("SSH connection died")
			}
			return 0, nil
		}

		_, err := setup.service.ExecSandbox(cli.ExecSandboxConfig{
			ConfigFile: setup.absConfig(".rwx/sandbox.yml"),
			Command:    []string{"echo", "hello"},
			RunID:      runID,
			Json:       true,
		})

		require.Error(t, err)
		require.Contains(t, err.Error(), "failed to acquire sandbox lock")
		for _, cmd := range commandOrder {
			require.NotEqual(t, "__rwx_sandbox_lock_released__", cmd)
		}
		require.Len(t, setup.sshClients, 1)
		require.Equal(t, 1, setup.sshClients[0].closeCount)
	})

	t.Run("pre-exec cleanup runs between lock and sync", func(t *testing.T) {
		setup := setupTest(t)

		runID := "run-lock-clean"
		address := "192.168.1.1:22"

		setup.mockAPI.MockGetSandboxConnectionInfo = func(id, token string) (api.SandboxConnectionInfo, error) {
			return api.SandboxConnectionInfo{
				Sandboxable:    true,
				Address:        address,
				PrivateUserKey: sandboxPrivateTestKey,
				PublicHostKey:  sandboxPublicTestKey,
			}, nil
		}

		setup.mockSSH.MockConnect = func(addr string, _ ssh.ClientConfig) error {
			return nil
		}

		setup.mockVCS.MockGeneratePatch = func(pathspec []string) ([]byte, *vcs.LFSChangedFilesMetadata, error) {
			return nil, nil, nil
		}

		setup.mockSSH.MockExecuteCommandWithOutput = func(cmd string) (int, string, error) {
			return 0, "", nil
		}

		var commandOrder []string
		setup.mockSSH.MockExecuteCommand = func(cmd string) (int, error) {
			commandOrder = append(commandOrder, cmd)
			return 0, nil
		}

		result, err := setup.service.ExecSandbox(cli.ExecSandboxConfig{
			ConfigFile: setup.absConfig(".rwx/sandbox.yml"),
			Command:    []string{"echo", "hello"},
			RunID:      runID,
			Json:       true,
		})

		require.NoError(t, err)
		require.Equal(t, 0, result.ExitCode)

		// Verify the pre-exec checkout appears after lock but before the user command.
		lockIdx := -1
		checkoutStartIdx := -1
		checkoutIdx := -1
		checkoutEndIdx := -1
		execIdx := -1
		for i, cmd := range commandOrder {
			switch cmd {
			case "__rwx_sandbox_lock_requested__":
				lockIdx = i
			case "echo hello":
				execIdx = i
			}
			if strings.Contains(cmd, "git checkout -f") && checkoutIdx == -1 {
				checkoutIdx = i
			}
		}
		require.NotEqual(t, -1, checkoutIdx, "pre-exec checkout should run")

		for i := checkoutIdx - 1; i >= 0; i-- {
			if commandOrder[i] == "__rwx_sandbox_sync_start__" {
				checkoutStartIdx = i
				break
			}
			if commandOrder[i] == "__rwx_sandbox_sync_end__" {
				break
			}
		}
		for i := checkoutIdx + 1; i < len(commandOrder); i++ {
			if commandOrder[i] == "__rwx_sandbox_sync_end__" {
				checkoutEndIdx = i
				break
			}
			if commandOrder[i] == "__rwx_sandbox_sync_start__" {
				break
			}
		}

		require.Greater(t, checkoutStartIdx, lockIdx, "checkout sync_start should follow lock")
		require.Greater(t, checkoutIdx, checkoutStartIdx, "checkout command should follow sync_start")
		require.Greater(t, checkoutEndIdx, checkoutIdx, "checkout sync_end should follow checkout command")
		require.Greater(t, execIdx, checkoutEndIdx, "exec should follow checkout")
	})

	t.Run("lock_released is sent when user command exits non-zero", func(t *testing.T) {
		setup := setupTest(t)

		runID := "run-lock-nonzero"
		address := "192.168.1.1:22"

		setup.mockAPI.MockGetSandboxConnectionInfo = func(id, token string) (api.SandboxConnectionInfo, error) {
			return api.SandboxConnectionInfo{
				Sandboxable:    true,
				Address:        address,
				PrivateUserKey: sandboxPrivateTestKey,
				PublicHostKey:  sandboxPublicTestKey,
			}, nil
		}

		setup.mockSSH.MockConnect = func(addr string, _ ssh.ClientConfig) error {
			return nil
		}

		setup.mockVCS.MockGeneratePatch = func(pathspec []string) ([]byte, *vcs.LFSChangedFilesMetadata, error) {
			return nil, nil, nil
		}

		setup.mockSSH.MockExecuteCommandWithOutput = func(cmd string) (int, string, error) {
			return 0, "", nil
		}

		var commandOrder []string
		setup.mockSSH.MockExecuteCommand = func(cmd string) (int, error) {
			commandOrder = append(commandOrder, cmd)
			if cmd == "false" {
				return 1, nil
			}
			return 0, nil
		}

		result, err := setup.service.ExecSandbox(cli.ExecSandboxConfig{
			ConfigFile: setup.absConfig(".rwx/sandbox.yml"),
			Command:    []string{"false"},
			RunID:      runID,
			Json:       true,
		})

		require.NoError(t, err)
		require.Equal(t, 1, result.ExitCode)
		require.Equal(t, "__rwx_sandbox_lock_requested__", commandOrder[0])
		require.Equal(t, "__rwx_sandbox_lock_released__", commandOrder[len(commandOrder)-1])
	})
}

func TestService_ExecSandbox_DefinitionDrift(t *testing.T) {
	driftExecSetup := func(t *testing.T, setup *testSetup, runID string) {
		t.Helper()
		setup.mockAPI.MockGetSandboxConnectionInfo = func(id, token string) (api.SandboxConnectionInfo, error) {
			return api.SandboxConnectionInfo{
				Sandboxable:    true,
				Address:        "192.168.1.1:22",
				PrivateUserKey: sandboxPrivateTestKey,
				PublicHostKey:  sandboxPublicTestKey,
			}, nil
		}
		setup.mockSSH.MockConnect = func(addr string, _ ssh.ClientConfig) error { return nil }
		setup.mockSSH.MockExecuteCommand = func(cmd string) (int, error) { return 0, nil }
	}

	t.Run("warns when config file has changed since sandbox was started", func(t *testing.T) {
		setup := setupTest(t)
		runID := "run-drift"
		configFile := setup.absConfig(".rwx/sandbox.yml")
		configPath := configFile

		require.NoError(t, os.WriteFile(configPath, []byte("tasks:\n  - key: original\n"), 0o644))
		originalHash := cli.HashConfigFile(configPath)

		// Seed storage with original hash
		seedSandboxStorageMulti(t, setup.tmp, map[string]cli.SandboxSession{
			"test-key": {
				RunID:      runID,
				ConfigFile: configFile,
				ConfigHash: originalHash,
			},
		})

		// Modify the config file
		require.NoError(t, os.WriteFile(configPath, []byte("tasks:\n  - key: modified\n"), 0o644))

		driftExecSetup(t, setup, runID)

		_, err := setup.service.ExecSandbox(cli.ExecSandboxConfig{
			ConfigFile: configFile,
			Command:    []string{"echo", "hello"},
			RunID:      runID,
			Json:       true,
		})

		require.NoError(t, err)
		require.Contains(t, setup.mockStderr.String(), "has changed since this sandbox was started")
		require.Contains(t, setup.mockStderr.String(), "rwx sandbox reset")
	})

	t.Run("does not warn when config file has not changed", func(t *testing.T) {
		setup := setupTest(t)
		runID := "run-no-drift"
		configFile := setup.absConfig(".rwx/sandbox.yml")
		configPath := configFile

		require.NoError(t, os.WriteFile(configPath, []byte("tasks:\n  - key: stable\n"), 0o644))
		stableHash := cli.HashConfigFile(configPath)

		seedSandboxStorageMulti(t, setup.tmp, map[string]cli.SandboxSession{
			"test-key": {
				RunID:      runID,
				ConfigFile: configFile,
				ConfigHash: stableHash,
			},
		})

		driftExecSetup(t, setup, runID)

		_, err := setup.service.ExecSandbox(cli.ExecSandboxConfig{
			ConfigFile: configFile,
			Command:    []string{"echo", "hello"},
			RunID:      runID,
			Json:       true,
		})

		require.NoError(t, err)
		require.NotContains(t, setup.mockStderr.String(), "has changed since this sandbox was started")
	})

	t.Run("does not warn when no stored hash exists", func(t *testing.T) {
		setup := setupTest(t)
		runID := "run-no-hash"
		configFile := setup.absConfig(".rwx/sandbox.yml")
		configPath := configFile

		require.NoError(t, os.WriteFile(configPath, []byte("tasks:\n  - key: test\n"), 0o644))

		seedSandboxStorageMulti(t, setup.tmp, map[string]cli.SandboxSession{
			"test-key": {
				RunID:      runID,
				ConfigFile: configFile,
			},
		})

		driftExecSetup(t, setup, runID)

		_, err := setup.service.ExecSandbox(cli.ExecSandboxConfig{
			ConfigFile: configFile,
			Command:    []string{"echo", "hello"},
			RunID:      runID,
			Json:       true,
		})

		require.NoError(t, err)
		require.NotContains(t, setup.mockStderr.String(), "has changed since this sandbox was started")
	})
}

func TestService_ExecSandbox_Reset(t *testing.T) {
	// seedExecResetStorage creates the config file and seeds a session under the
	// branch key the mocked VCS client reports.
	seedExecResetStorage := func(t *testing.T, setup *testSetup, runID, scopedToken string, execCount int) string {
		t.Helper()
		configFile := setup.absConfig(".rwx/sandbox.yml")
		require.NoError(t, os.WriteFile(configFile, []byte("tasks:\n  - key: sandbox\n    run: rwx-sandbox\n"), 0o644))
		key := cli.SessionKey("main", configFile)
		seedSandboxStorageMulti(t, setup.tmp, map[string]cli.SandboxSession{
			key: {
				RunID:       runID,
				ConfigFile:  configFile,
				ScopedToken: scopedToken,
				ExecCount:   execCount,
			},
		})
		return configFile
	}

	// setupNewSandboxMocks configures the mocks needed for StartSandbox to succeed
	// and create "run-new".
	setupNewSandboxMocks := func(setup *testSetup) {
		setup.mockVCS.MockGetBranch = "main"
		setup.mockVCS.MockGetCommit = "abc123"
		setup.mockVCS.MockGetOriginUrl = "git@github.com:example/repo.git"
		setup.mockVCS.MockGeneratePatchFile = vcs.PatchFile{}
		setup.mockAPI.MockInitiateRun = func(cfg api.InitiateRunConfig) (*api.InitiateRunResult, error) {
			return &api.InitiateRunResult{
				RunID:  "run-new",
				RunURL: "https://cloud.rwx.com/runs/run-new",
			}, nil
		}
		setup.mockAPI.MockCreateSandboxToken = func(cfg api.CreateSandboxTokenConfig) (*api.CreateSandboxTokenResult, error) {
			return &api.CreateSandboxTokenResult{Token: "new-token"}, nil
		}
		setup.mockAPI.MockGetDefaultBase = func() (api.DefaultBaseResult, error) {
			return api.DefaultBaseResult{}, nil
		}
		setup.mockAPI.MockGetPackageVersions = func() (*api.PackageVersionsResult, error) {
			return &api.PackageVersionsResult{}, nil
		}
	}

	t.Run("stops existing sandbox via SSH and creates fresh sandbox", func(t *testing.T) {
		setup := setupTest(t)
		configFile := seedExecResetStorage(t, setup, "run-existing", "scoped-token", 2)
		setupNewSandboxMocks(setup)

		oldConnCalls := atomic.Int32{}
		setup.mockAPI.MockGetSandboxConnectionInfo = func(runID, token string) (api.SandboxConnectionInfo, error) {
			if runID == "run-existing" {
				n := oldConnCalls.Add(1)
				if n >= 3 {
					return api.SandboxConnectionInfo{Polling: api.PollingResult{Completed: true}}, nil
				}
				return api.SandboxConnectionInfo{
					Sandboxable:    true,
					Address:        "192.168.1.1:22",
					PrivateUserKey: sandboxPrivateTestKey,
					PublicHostKey:  sandboxPublicTestKey,
				}, nil
			}
			return api.SandboxConnectionInfo{
				Sandboxable:    true,
				Address:        "192.168.1.1:22",
				PrivateUserKey: sandboxPrivateTestKey,
				PublicHostKey:  sandboxPublicTestKey,
			}, nil
		}

		sshEndSent := false
		closedTunnelRunID := ""
		setup.mockTunnel.MockCloseAll = func(runID, stateDirectory string) error {
			closedTunnelRunID = runID
			return nil
		}
		setup.mockSSH.MockConnect = func(addr string, _ ssh.ClientConfig) error { return nil }
		setup.mockSSH.MockExecuteCommand = func(cmd string) (int, error) {
			if cmd == "__rwx_sandbox_end__" {
				sshEndSent = true
			}
			return 0, nil
		}
		setup.mockVCS.MockGeneratePatch = func(pathspec []string) ([]byte, *vcs.LFSChangedFilesMetadata, error) {
			return nil, nil, nil
		}

		result, err := setup.service.ExecSandbox(cli.ExecSandboxConfig{
			ConfigFile: configFile,
			Command:    []string{"echo", "hello"},
			Json:       true,
			Reset:      true,
		})

		require.NoError(t, err)
		require.True(t, sshEndSent, "expected __rwx_sandbox_end__ to be sent to old sandbox")
		require.Equal(t, "run-existing", closedTunnelRunID)
		require.Equal(t, "run-new", result.RunID)

		storage, loadErr := cli.LoadSandboxStorage()
		require.NoError(t, loadErr)
		_, _, foundOld := storage.FindByRunID("run-existing")
		require.False(t, foundOld, "old session should have been removed from storage")
	})

	t.Run("cancels via API when existing sandbox is not yet sandboxable", func(t *testing.T) {
		setup := setupTest(t)
		configFile := seedExecResetStorage(t, setup, "run-initializing", "scoped-token", 0)
		setupNewSandboxMocks(setup)

		oldConnCalls := atomic.Int32{}
		setup.mockAPI.MockGetSandboxConnectionInfo = func(runID, token string) (api.SandboxConnectionInfo, error) {
			if runID == "run-initializing" {
				n := oldConnCalls.Add(1)
				if n >= 3 {
					return api.SandboxConnectionInfo{Polling: api.PollingResult{Completed: true}}, nil
				}
				return api.SandboxConnectionInfo{
					Sandboxable: false,
					Polling:     api.PollingResult{Completed: false},
				}, nil
			}
			return api.SandboxConnectionInfo{
				Sandboxable:    true,
				Address:        "192.168.1.1:22",
				PrivateUserKey: sandboxPrivateTestKey,
				PublicHostKey:  sandboxPublicTestKey,
			}, nil
		}

		cancelCalled := false
		setup.mockAPI.MockCancelRun = func(runID, scopedToken string) error {
			require.Equal(t, "run-initializing", runID)
			require.Equal(t, "scoped-token", scopedToken)
			cancelCalled = true
			return nil
		}

		setup.mockSSH.MockConnect = func(addr string, _ ssh.ClientConfig) error { return nil }
		setup.mockSSH.MockExecuteCommand = func(cmd string) (int, error) { return 0, nil }
		setup.mockVCS.MockGeneratePatch = func(pathspec []string) ([]byte, *vcs.LFSChangedFilesMetadata, error) {
			return nil, nil, nil
		}

		result, err := setup.service.ExecSandbox(cli.ExecSandboxConfig{
			ConfigFile: configFile,
			Command:    []string{"echo", "hello"},
			Json:       true,
			Reset:      true,
		})

		require.NoError(t, err)
		require.True(t, cancelCalled, "CancelRun should have been called for pre-sandboxable run")
		require.Equal(t, "run-new", result.RunID)
	})

	t.Run("cancels via API when SSH fails for sandboxable existing sandbox", func(t *testing.T) {
		setup := setupTest(t)
		configFile := seedExecResetStorage(t, setup, "run-ssh-fail", "token-ssh", 0)
		setupNewSandboxMocks(setup)

		oldConnCalls := atomic.Int32{}
		setup.mockAPI.MockGetSandboxConnectionInfo = func(runID, token string) (api.SandboxConnectionInfo, error) {
			if runID == "run-ssh-fail" {
				n := oldConnCalls.Add(1)
				if n >= 3 {
					return api.SandboxConnectionInfo{Polling: api.PollingResult{Completed: true}}, nil
				}
				return api.SandboxConnectionInfo{
					Sandboxable:    true,
					Address:        "192.168.1.1:22",
					PrivateUserKey: sandboxPrivateTestKey,
					PublicHostKey:  sandboxPublicTestKey,
				}, nil
			}
			return api.SandboxConnectionInfo{
				Sandboxable:    true,
				Address:        "192.168.1.1:22",
				PrivateUserKey: sandboxPrivateTestKey,
				PublicHostKey:  sandboxPublicTestKey,
			}, nil
		}

		cancelCalled := false
		setup.mockAPI.MockCancelRun = func(runID, scopedToken string) error {
			require.Equal(t, "run-ssh-fail", runID)
			require.Equal(t, "token-ssh", scopedToken)
			cancelCalled = true
			return nil
		}

		connectCalls := atomic.Int32{}
		setup.mockSSH.MockConnect = func(addr string, _ ssh.ClientConfig) error {
			if connectCalls.Add(1) == 1 {
				return errors.New("connection refused")
			}
			return nil
		}
		setup.mockSSH.MockExecuteCommand = func(cmd string) (int, error) { return 0, nil }
		setup.mockVCS.MockGeneratePatch = func(pathspec []string) ([]byte, *vcs.LFSChangedFilesMetadata, error) {
			return nil, nil, nil
		}

		result, err := setup.service.ExecSandbox(cli.ExecSandboxConfig{
			ConfigFile: configFile,
			Command:    []string{"echo", "hello"},
			Json:       true,
			Reset:      true,
		})

		require.NoError(t, err)
		require.True(t, cancelCalled, "CancelRun should have been called when SSH fails")
		require.Equal(t, "run-new", result.RunID)
	})

	t.Run("creates new sandbox when no existing session", func(t *testing.T) {
		setup := setupTest(t)
		configFile := setup.absConfig(".rwx/sandbox.yml")
		require.NoError(t, os.WriteFile(configFile, []byte("tasks:\n  - key: sandbox\n    run: rwx-sandbox\n"), 0o644))
		setupNewSandboxMocks(setup)

		setup.mockAPI.MockGetSandboxConnectionInfo = func(runID, token string) (api.SandboxConnectionInfo, error) {
			return api.SandboxConnectionInfo{
				Sandboxable:    true,
				Address:        "192.168.1.1:22",
				PrivateUserKey: sandboxPrivateTestKey,
				PublicHostKey:  sandboxPublicTestKey,
			}, nil
		}
		setup.mockSSH.MockConnect = func(addr string, _ ssh.ClientConfig) error { return nil }
		setup.mockSSH.MockExecuteCommand = func(cmd string) (int, error) { return 0, nil }
		setup.mockVCS.MockGeneratePatch = func(pathspec []string) ([]byte, *vcs.LFSChangedFilesMetadata, error) {
			return nil, nil, nil
		}

		result, err := setup.service.ExecSandbox(cli.ExecSandboxConfig{
			ConfigFile: configFile,
			Command:    []string{"echo", "hello"},
			Json:       true,
			Reset:      true,
		})

		require.NoError(t, err)
		require.Equal(t, "run-new", result.RunID)
	})
}

func TestService_ExecSandbox_ReconnectionHint(t *testing.T) {
	// seedHintStorage creates the config file and seeds a session with the given
	// ExecCount and ResetNagShown under the "detached" branch key.
	seedHintStorage := func(t *testing.T, setup *testSetup, runID string, execCount int, resetNagShown bool) string {
		t.Helper()
		configFile := setup.absConfig(".rwx/sandbox.yml")
		require.NoError(t, os.WriteFile(configFile, []byte("tasks:\n  - key: sandbox\n"), 0o644))
		key := cli.SessionKey("detached", configFile)
		seedSandboxStorageMulti(t, setup.tmp, map[string]cli.SandboxSession{
			key: {
				RunID:         runID,
				ConfigFile:    configFile,
				ScopedToken:   "scoped-token",
				ExecCount:     execCount,
				ResetNagShown: resetNagShown,
			},
		})
		return configFile
	}

	// setupExecMocks configures standard SSH and connection info mocks for a
	// successful exec against an existing sandbox.
	setupExecMocks := func(setup *testSetup) {
		setup.mockAPI.MockGetSandboxConnectionInfo = func(id, token string) (api.SandboxConnectionInfo, error) {
			return api.SandboxConnectionInfo{
				Sandboxable:    true,
				Address:        "192.168.1.1:22",
				PrivateUserKey: sandboxPrivateTestKey,
				PublicHostKey:  sandboxPublicTestKey,
			}, nil
		}
		setup.mockSSH.MockConnect = func(addr string, _ ssh.ClientConfig) error { return nil }
		setup.mockSSH.MockExecuteCommand = func(cmd string) (int, error) { return 0, nil }
		setup.mockVCS.MockGeneratePatch = func(pathspec []string) ([]byte, *vcs.LFSChangedFilesMetadata, error) {
			return nil, nil, nil
		}
	}

	t.Run("shows reconnection hint on second exec", func(t *testing.T) {
		setup := setupTest(t)
		configFile := seedHintStorage(t, setup, "run-hint", 1, false)
		setupExecMocks(setup)

		_, err := setup.service.ExecSandbox(cli.ExecSandboxConfig{
			ConfigFile: configFile,
			Command:    []string{"echo", "hello"},
			Json:       true,
		})

		require.NoError(t, err)
		require.Contains(t, setup.mockStderr.String(), "Reconnecting to existing sandbox")
		require.Contains(t, setup.mockStderr.String(), "--reset")
	})

	t.Run("persists ResetNagShown to storage after showing hint", func(t *testing.T) {
		setup := setupTest(t)
		configFile := seedHintStorage(t, setup, "run-nag-persist", 1, false)
		setupExecMocks(setup)

		_, err := setup.service.ExecSandbox(cli.ExecSandboxConfig{
			ConfigFile: configFile,
			Command:    []string{"echo", "hello"},
			Json:       true,
		})

		require.NoError(t, err)

		storage, loadErr := cli.LoadSandboxStorage()
		require.NoError(t, loadErr)
		session, found := storage.GetSession("detached", configFile)
		require.True(t, found)
		require.True(t, session.ResetNagShown, "ResetNagShown should be persisted as true after hint is shown")
	})

	t.Run("does not show reconnection hint on first exec", func(t *testing.T) {
		setup := setupTest(t)
		configFile := seedHintStorage(t, setup, "run-first-exec", 0, false)
		setupExecMocks(setup)

		_, err := setup.service.ExecSandbox(cli.ExecSandboxConfig{
			ConfigFile: configFile,
			Command:    []string{"echo", "hello"},
			Json:       true,
		})

		require.NoError(t, err)
		require.NotContains(t, setup.mockStderr.String(), "Reconnecting to existing sandbox")
	})

	t.Run("does not show reconnection hint after it has been shown before", func(t *testing.T) {
		setup := setupTest(t)
		configFile := seedHintStorage(t, setup, "run-nag-done", 5, true)
		setupExecMocks(setup)

		_, err := setup.service.ExecSandbox(cli.ExecSandboxConfig{
			ConfigFile: configFile,
			Command:    []string{"echo", "hello"},
			Json:       true,
		})

		require.NoError(t, err)
		require.NotContains(t, setup.mockStderr.String(), "Reconnecting to existing sandbox")
	})

	t.Run("does not show reconnection hint for new sandboxes", func(t *testing.T) {
		setup := setupTest(t)
		configFile := setup.absConfig(".rwx/sandbox.yml")
		require.NoError(t, os.WriteFile(configFile, []byte("tasks:\n  - key: sandbox\n    run: rwx-sandbox\n"), 0o644))

		setup.mockVCS.MockGetBranch = "main"
		setup.mockVCS.MockGetCommit = "abc123"
		setup.mockVCS.MockGetOriginUrl = "git@github.com:example/repo.git"
		setup.mockVCS.MockGeneratePatchFile = vcs.PatchFile{}
		setup.mockAPI.MockInitiateRun = func(cfg api.InitiateRunConfig) (*api.InitiateRunResult, error) {
			return &api.InitiateRunResult{RunID: "run-brand-new", RunURL: "https://cloud.rwx.com/runs/run-brand-new"}, nil
		}
		setup.mockAPI.MockCreateSandboxToken = func(cfg api.CreateSandboxTokenConfig) (*api.CreateSandboxTokenResult, error) {
			return &api.CreateSandboxTokenResult{Token: "token"}, nil
		}
		setup.mockAPI.MockGetDefaultBase = func() (api.DefaultBaseResult, error) {
			return api.DefaultBaseResult{}, nil
		}
		setup.mockAPI.MockGetPackageVersions = func() (*api.PackageVersionsResult, error) {
			return &api.PackageVersionsResult{}, nil
		}
		setup.mockAPI.MockGetSandboxConnectionInfo = func(id, token string) (api.SandboxConnectionInfo, error) {
			return api.SandboxConnectionInfo{
				Sandboxable:    true,
				Address:        "192.168.1.1:22",
				PrivateUserKey: sandboxPrivateTestKey,
				PublicHostKey:  sandboxPublicTestKey,
			}, nil
		}
		setup.mockSSH.MockConnect = func(addr string, _ ssh.ClientConfig) error { return nil }
		setup.mockSSH.MockExecuteCommand = func(cmd string) (int, error) { return 0, nil }
		setup.mockVCS.MockGeneratePatch = func(pathspec []string) ([]byte, *vcs.LFSChangedFilesMetadata, error) {
			return nil, nil, nil
		}

		_, err := setup.service.ExecSandbox(cli.ExecSandboxConfig{
			ConfigFile: configFile,
			Command:    []string{"echo", "hello"},
			Json:       true,
		})

		require.NoError(t, err)
		require.NotContains(t, setup.mockStderr.String(), "Reconnecting to existing sandbox")
	})
}
