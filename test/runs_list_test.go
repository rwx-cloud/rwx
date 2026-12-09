package integration_test

import (
	"encoding/json"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestRunsListMyRunsHint(t *testing.T) {
	const hint = "My runs includes runs you started and runs whose pusher or commit author matches your aliases. Missing runs? Manage aliases: https://cloud.rwx.com/_/user_aliases"
	for _, tc := range []struct {
		name     string
		flags    []string
		empty    bool
		omitHint bool
		failure  bool
		wantHint bool
		json     bool
	}{
		{name: "mine text", flags: []string{"--mine"}, wantHint: true},
		{name: "mine empty", flags: []string{"--mine"}, empty: true, wantHint: true},
		{name: "ordinary text"},
		{name: "ordinary empty", empty: true},
		{name: "mine json", flags: []string{"--mine", "--json"}, json: true},
		{name: "mine format json empty", flags: []string{"--mine", "--format", "json"}, empty: true, json: true},
		{name: "ordinary json", flags: []string{"--json"}, json: true},
		{name: "mine missing hint", flags: []string{"--mine"}, omitHint: true},
		{name: "mine empty missing hint", flags: []string{"--mine"}, empty: true, omitHint: true},
		{name: "mine failure", flags: []string{"--mine"}, failure: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			requests := make(chan *http.Request, 10)
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/api/skill/latest" || r.URL.Path == "/api/telemetry" {
					w.WriteHeader(http.StatusNoContent)
					return
				}
				requests <- r
				w.Header().Set("Content-Type", "application/json")
				if tc.failure {
					w.WriteHeader(http.StatusBadRequest)
				}
				runs := []map[string]any{}
				if !tc.empty {
					runs = append(runs, map[string]any{"id": "run-1", "title": "CI", "status": map[string]string{"result": "succeeded", "execution": "finished"}})
				}
				body := map[string]any{"runs": runs, "pagination": map[string]any{"next_cursor": nil, "limit": 50}}
				if !tc.omitHint {
					body["my_runs_hint"] = hint
				}
				_ = json.NewEncoder(w).Encode(body)
			}))
			defer server.Close()
			home := t.TempDir()
			certFile := filepath.Join(home, "server.pem")
			require.NoError(t, os.WriteFile(certFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw}), 0600))
			t.Setenv("HOME", home)
			t.Setenv("SSL_CERT_FILE", certFile)
			t.Setenv("RWX_HOST", strings.TrimPrefix(server.URL, "https://"))

			args := append([]string{"runs", "list", "--access-token", "fake-for-test"}, tc.flags...)
			result := runMint(t, input{args: args})
			require.Len(t, requests, 1, result.stderr)
			req := <-requests
			require.Equal(t, "/mint/api/runs", req.URL.Path)
			require.Equal(t, http.MethodGet, req.Method)
			if len(tc.flags) > 0 && tc.flags[0] == "--mine" {
				require.Equal(t, "true", req.URL.Query().Get("my_runs"))
			} else {
				require.Empty(t, req.URL.Query().Get("my_runs"))
			}
			require.NotContains(t, result.stdout, hint)
			if tc.failure {
				require.Equal(t, 1, result.exitCode)
				require.Empty(t, result.stdout)
				require.NotContains(t, result.stderr, hint)
				return
			}
			require.Zero(t, result.exitCode, result.stderr)
			if tc.wantHint {
				require.Equal(t, hint, result.stderr)
			} else {
				require.Empty(t, result.stderr)
			}
			if tc.json {
				var output map[string]any
				require.NoError(t, json.Unmarshal([]byte(result.stdout), &output))
				require.NotContains(t, output, "MyRunsHint")
				require.NotContains(t, output, "my_runs_hint")
				require.Len(t, output, 2)
				require.Contains(t, output, "Runs")
				require.Contains(t, output, "Pagination")
			} else if tc.empty {
				require.Equal(t, "No runs found.", result.stdout)
			} else {
				require.Contains(t, result.stdout, "TITLE")
				require.Contains(t, result.stdout, "run-1")
			}
		})
	}
}
