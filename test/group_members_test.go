package integration_test

import (
	"encoding/json"
	"encoding/pem"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func useIdentityAPI(t *testing.T, mux *http.ServeMux) {
	t.Helper()
	server := httptest.NewTLSServer(mux)
	t.Cleanup(server.Close)
	certFile := filepath.Join(t.TempDir(), "server.pem")
	require.NoError(t, os.WriteFile(certFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw}), 0600))
	t.Setenv("SSL_CERT_FILE", certFile)
	t.Setenv("RWX_HOST", strings.TrimPrefix(server.URL, "https://"))
	t.Setenv("RWX_ACCESS_TOKEN", "fake-for-test")
}

func TestGroupUserMembership(t *testing.T) {
	const userID = "3c245568-ff56-48c7-a34c-af1fa867706f"
	const identityID = "d3b81fcf-5a38-448d-95a9-e50c7b56c2cf"
	const email = "dev+ops@example.com"
	const expected = `{"GroupID":"g","UserID":"` + userID + `"}`
	var direct atomic.Bool
	var rejection atomic.Int32
	mux := http.NewServeMux()
	mux.HandleFunc("GET /mint/api/groups", func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"groups":[{"id":"g","name":"Release"}]}`)
	})
	mux.HandleFunc("GET /mint/api/organization_users/{selector}", func(w http.ResponseWriter, r *http.Request) {
		selector := r.PathValue("selector")
		if r.URL.Query().Get("email") == "denied@example.com" {
			w.WriteHeader(http.StatusForbidden)
			_, _ = io.WriteString(w, `{"errors":["org:access required"]}`)
			return
		}
		if selector != userID && !(selector == "lookup" && r.URL.Query().Get("email") == email) {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_, _ = io.WriteString(w, `{"user":{"id":"`+userID+`","identity_id":"`+identityID+`","email":"Dev+Ops@example.com"}}`)
	})
	mux.HandleFunc("/mint/api/group_user_memberships", func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			assert.Equal(t, "group_id=g&user_id="+userID, r.URL.Query().Encode())
		} else {
			var body map[string]string
			assert.NoError(t, json.NewDecoder(r.Body).Decode(&body))
			assert.Equal(t, map[string]string{"group_id": "g", "user_id": userID}, body)
			switch rejection.Load() {
			case 403:
				w.WriteHeader(http.StatusForbidden)
				_, _ = io.WriteString(w, `{"errors":["group:manage required"]}`)
				return
			case 422:
				w.WriteHeader(http.StatusUnprocessableEntity)
				_, _ = io.WriteString(w, `{"errors":["Directory sync manages user membership in every RWX group."]}`)
				return
			}
		}
		w.Header().Set("X-RWX-Iac-Warning", `["Managed by Terraform.","Managed by Pulumi."]`)
		switch r.Method {
		case http.MethodGet:
			if !direct.Load() {
				w.WriteHeader(http.StatusNotFound)
				return
			}
		case http.MethodPost:
			direct.Store(true)
			w.WriteHeader(http.StatusCreated)
		case http.MethodDelete:
			direct.Store(false)
			w.WriteHeader(http.StatusNoContent)
			return
		default:
			t.Errorf("unexpected method: %s", r.Method)
		}
		_, _ = io.WriteString(w, `{"group_user_membership":{"group_id":"g","user_id":"`+userID+`"}}`)
	})
	useIdentityAPI(t, mux)
	run := func(action, user string, flags ...string) result {
		return runMint(t, input{args: append([]string{"groups", "members", action, "Release", "--user", user}, flags...)})
	}
	checkJSON := func(res result) {
		t.Helper()
		require.Zero(t, res.exitCode, res.stderr)
		require.JSONEq(t, expected, res.stdout)
		require.Equal(t, "Warning: Managed by Terraform.\nWarning: Managed by Pulumi.", res.stderr)
	}
	checkError := func(res result, message string) {
		t.Helper()
		require.Equal(t, 1, res.exitCode)
		require.Empty(t, res.stdout)
		require.Contains(t, res.stderr, message)
	}
	checkError(run("add", identityID), "active user")
	checkError(run("add", " "+email), "active user")
	checkError(run("add", "denied@example.com"), "org:access required")
	checkError(run("show", email), "not found")
	checkJSON(run("add", email, "--json"))
	checkJSON(run("show", userID, "--format", "json"))
	require.Equal(t, "Direct member of group g: user "+userID+".", run("show", email).stdout)
	checkError(run("remove", email, "--json"), "use --yes")
	checkJSON(run("show", email, "--json"))
	rejection.Store(403)
	checkError(run("remove", userID, "--yes"), "group:manage required")
	checkJSON(run("show", email, "--json"))
	rejection.Store(422)
	checkError(run("add", email), "Directory sync manages user membership")
	checkError(run("remove", email, "--yes"), "Directory sync manages user membership")
	checkJSON(run("show", userID, "--json"))
	rejection.Store(0)
	checkJSON(run("remove", userID, "--yes", "--json"))
	checkError(run("show", email), "not found")
}

func TestGroupMemberSelectors(t *testing.T) {
	useIdentityAPI(t, http.NewServeMux())
	for _, action := range []string{"show", "add", "remove"} {
		for _, tc := range []struct {
			args []string
			want string
		}{
			{[]string{"--user", "dev@example.com"}, "accepts 1 arg"},
			{[]string{"Release", "Other", "--service-account", "ci"}, "accepts 1 arg"},
			{[]string{"Release"}, "exactly one of --user or --service-account"},
			{[]string{"Release", "--user", ""}, "exactly one"},
			{[]string{"Release", "--service-account", " "}, "exactly one"},
			{[]string{"Release", "--user", "dev@example.com", "--service-account", "ci"}, "not both"},
			{[]string{"Release", "--user=", "--service-account", "ci"}, "not both"},
		} {
			res := runMint(t, input{args: append([]string{"groups", "members", action}, tc.args...)})
			require.Equal(t, 1, res.exitCode)
			require.Empty(t, res.stdout)
			require.Contains(t, res.stderr, tc.want)
		}
	}
}

func TestGroupServiceAccountMembership(t *testing.T) {
	const account = "628f8453-dc59-4c1a-9226-20d130ef6986"
	const expected = `{"GroupID":"g","ServiceAccountID":"` + account + `"}`
	mux := http.NewServeMux()
	mux.HandleFunc("GET /mint/api/groups", func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"groups":[{"id":"g","name":"Release"}]}`)
	})
	mux.HandleFunc("GET /mint/api/service_accounts", func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"service_accounts":[{"id":"`+account+`","identity_id":"i","name":"ci","display_name":"Runner"}]}`)
	})
	mux.HandleFunc("/mint/api/group_service_account_memberships", func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			assert.Equal(t, "group_id=g&service_account_id="+account, r.URL.Query().Encode())
		} else {
			var body map[string]string
			assert.NoError(t, json.NewDecoder(r.Body).Decode(&body))
			assert.Equal(t, map[string]string{"group_id": "g", "service_account_id": account}, body)
		}
		if r.Method == http.MethodDelete {
			w.WriteHeader(http.StatusConflict)
			_, _ = io.WriteString(w, `{"errors":["Release is their only source of permissions."]}`)
			return
		}
		w.Header().Set("X-RWX-Iac-Warning", `["Managed by Pulumi."]`)
		_, _ = io.WriteString(w, `{"group_service_account_membership":{"group_id":"g","service_account_id":"`+account+`"}}`)
	})
	useIdentityAPI(t, mux)
	run := func(action, selector string, flags ...string) result {
		return runMint(t, input{args: append([]string{"groups", "members", action, "Release", "--service-account", selector}, flags...)})
	}
	res := run("add", "Runner")
	require.Equal(t, 1, res.exitCode)
	require.Contains(t, res.stderr, "not found")
	res = run("add", "ci", "--json")
	require.Zero(t, res.exitCode, res.stderr)
	require.JSONEq(t, expected, res.stdout)
	require.Equal(t, "Warning: Managed by Pulumi.", res.stderr)
	res = run("remove", account, "--yes", "--json")
	require.Equal(t, 1, res.exitCode)
	require.Empty(t, res.stdout)
	require.Contains(t, res.stderr, "only source of permissions")
	res = run("show", account, "--format", "json")
	require.Zero(t, res.exitCode, res.stderr)
	require.JSONEq(t, expected, res.stdout)
}
