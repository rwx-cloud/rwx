package integration_test

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestDirectoryLookups(t *testing.T) {
	const directory = "0199b3f5-6122-7649-93ea-e25f480ffb81"
	const source = "0199b3fc-ccd3-7cba-908c-e097ac360441"
	mux := http.NewServeMux()
	mux.HandleFunc("GET /mint/api/directories/"+directory, func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"directory":{"id":"`+directory+`","name":"Renamed"}}`)
	})
	mux.HandleFunc("GET /mint/api/directory_groups/"+source, func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, directory, r.URL.Query().Get("directory_id"))
		_, _ = io.WriteString(w, `{"directory_group":{"id":"`+source+`","directory_id":"`+directory+`","name":"New name"}}`)
	})
	useIdentityAPI(t, mux)
	res := runMint(t, input{args: []string{"directories", "show", directory, "--json"}})
	require.Zero(t, res.exitCode, res.stderr)
	require.JSONEq(t, `{"ID":"`+directory+`","Name":"Renamed"}`, res.stdout)
	args := []string{"directories", "groups", "show", source, "--directory", directory}
	res = runMint(t, input{args: append(args, "--format", "json")})
	require.Zero(t, res.exitCode, res.stderr)
	require.JSONEq(t, `{"ID":"`+source+`","DirectoryID":"`+directory+`","Name":"New name"}`, res.stdout)
	res = runMint(t, input{args: args})
	require.Zero(t, res.exitCode, res.stderr)
	require.Contains(t, res.stdout, source+"  New name  "+directory)
}

func TestDirectoryMappingLifecycle(t *testing.T) {
	const target = "ea94e04a-ccce-4574-af42-3ccb4295967e"
	const endpoint = "/mint/api/directory_group_mappings"
	mux := http.NewServeMux()
	mux.HandleFunc("GET /mint/api/directories", func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "Company", r.URL.Query().Get("name"))
		_, _ = io.WriteString(w, `{"directories":[{"id":"d","name":"Company"}]}`)
	})
	mux.HandleFunc("GET /mint/api/directory_groups", func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "d", r.URL.Query().Get("directory_id"))
		name := r.URL.Query().Get("name")
		if name == "team" {
			_, _ = io.WriteString(w, `{"directory_groups":[]}`)
			return
		}
		assert.Contains(t, []string{"Team", "Other"}, name)
		_, _ = fmt.Fprintf(w, `{"directory_groups":[{"directory_id":"d","id":"id-%s","name":"%s"}]}`, name, name)
	})
	mux.HandleFunc("GET /mint/api/groups", func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "Release", r.URL.Query().Get("name"))
		_, _ = io.WriteString(w, `{"groups":[{"id":"release","name":"Release"}]}`)
	})
	mux.HandleFunc("/mint/api/group_user_memberships", func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("mapping changes must not edit individual memberships: %s", r.Method)
	})
	var mu sync.Mutex
	mappings := map[string]string{"id-Other": "release"}
	status, writeID := "unknown", ""
	deny, allowPoll, settle := false, false, false
	var writes []string
	handle := func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		id := r.PathValue("id")
		assert.Empty(t, r.Header.Get("X-RWX-Terraform-Management"))
		assert.Empty(t, r.Header.Get("X-RWX-Pulumi-Management"))
		if r.Method != "GET" {
			if deny {
				w.WriteHeader(http.StatusForbidden)
				_, _ = io.WriteString(w, `{"errors":["group:manage required on the former target"]}`)
				return
			}
			writes = append(writes, r.Method)
			var body map[string]string
			if r.Method != "DELETE" {
				assert.NoError(t, json.NewDecoder(r.Body).Decode(&body))
			}
			switch r.Method {
			case "POST":
				assert.Equal(t, map[string]string{"directory_id": "d", "directory_group_id": "id-Team", "group_id": "release"}, body)
				id = body["directory_group_id"]
				mappings[id] = body["group_id"]
				status = "succeeded"
			case "PATCH":
				assert.Equal(t, map[string]string{"group_id": target}, body)
				mappings[id] = body["group_id"]
				status, writeID = "pending", "move+1"
			case "DELETE":
				delete(mappings, id)
				status, writeID = "pending", "remove+2"
			default:
				t.Errorf("unexpected method %s", r.Method)
			}
			assert.Equal(t, "id-Team", id)
		}
		var mapping any
		if group := mappings[id]; group != "" {
			mapping = map[string]string{"id": id, "directory_id": "d", "directory_group_id": id, "group_id": group}
			w.Header().Set("X-RWX-Iac-Warning", `["Managed by Terraform."]`)
		}
		if r.Method == "GET" && mapping == nil {
			w.WriteHeader(http.StatusNotFound)
		} else if r.Method != "GET" && status == "pending" {
			w.WriteHeader(http.StatusAccepted)
		}
		completion := map[string]string{"status": status, "reconciliation_id": writeID}
		if id == "id-Other" {
			completion = map[string]string{"status": "succeeded"}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"directory_group_mapping": mapping, "reconciliation": completion})
	}
	mux.HandleFunc("POST "+endpoint, handle)
	mux.HandleFunc(endpoint+"/{id}", handle)
	mux.HandleFunc("GET "+endpoint+"/id-Team/reconciliation", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if !allowPoll {
			t.Error("polled without --wait")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		assert.NotEmpty(t, writeID, "draft saves should not poll")
		assert.Equal(t, writeID, r.URL.Query().Get("reconciliation_id"))
		if settle {
			status = "succeeded"
		}
		_, _ = fmt.Fprintf(w, `{"reconciliation":{"status":"%s","reconciliation_id":"%s"}}`, status, writeID)
	})
	useIdentityAPI(t, mux)
	run := func(action, source string, flags ...string) result {
		args := []string{"directories", "mappings", action, "--directory", "Company", "--source", source}
		return runMint(t, input{args: append(args, flags...)})
	}
	checkContributions := func(want map[string][]string) {
		t.Helper()
		rosters := map[string][]string{"Team": {"shared", "team-only"}, "Other": {"shared", "other-only"}}
		contributions := map[string][]string{}
		for source, users := range rosters {
			res := run("show", source, "--json")
			require.Zero(t, res.exitCode, res.stderr)
			var state struct{ DirectoryGroupID, GroupID string }
			require.NoError(t, json.Unmarshal([]byte(res.stdout), &state))
			require.Equal(t, "id-"+source, state.DirectoryGroupID)
			if state.GroupID != "" {
				contributions[state.GroupID] = append(contributions[state.GroupID], users...)
			}
		}
		require.Len(t, contributions, len(want))
		for group, users := range want {
			require.ElementsMatch(t, users, contributions[group], group)
		}
	}
	res := run("set", "team", "--target", "Release", "--json")
	require.Equal(t, 1, res.exitCode)
	require.Contains(t, res.stderr, `directory group "team": not found`)
	require.Empty(t, res.stdout)
	res = run("set", "Team", "--target", "Release", "--wait", "--json")
	require.Zero(t, res.exitCode, res.stderr)
	require.Equal(t, "Warning: Managed by Terraform.", res.stderr)
	require.JSONEq(t, `{"DirectoryID":"d","DirectoryGroupID":"id-Team","GroupID":"release","ReconciliationStatus":"succeeded"}`, res.stdout)
	require.Equal(t, res.stdout, run("set", "Team", "--target", "Release", "--format", "json").stdout)
	checkContributions(map[string][]string{"release": {"team-only", "shared", "shared", "other-only"}})
	for _, args := range [][]string{{"set", "--target", target}, {"remove"}} {
		res = run(args[0], "Team", args[1:]...)
		require.Equal(t, 1, res.exitCode)
		require.Contains(t, res.stderr, "use --yes")
		require.Empty(t, res.stdout)
	}
	mu.Lock()
	deny = true
	mu.Unlock()
	res = run("set", "Team", "--target", target, "--yes")
	require.Equal(t, 1, res.exitCode)
	require.Contains(t, res.stderr, "group:manage required on the former target")
	require.Empty(t, res.stdout)
	require.Contains(t, run("show", "Team").stdout, "maps to RWX group release.")
	mu.Lock()
	deny = false
	mu.Unlock()
	res = run("set", "Team", "--target", target, "-y")
	require.Zero(t, res.exitCode, res.stderr)
	require.Contains(t, res.stdout, "maps to RWX group "+target)
	require.Contains(t, res.stdout, "Membership reconciliation: pending")
	require.Contains(t, res.stdout, "rwx directories mappings show --directory d --source id-Team")
	res = run("set", "Team", "--target", target, "--json")
	require.Zero(t, res.exitCode, res.stderr)
	require.Equal(t, "Warning: Managed by Terraform.", res.stderr)
	require.JSONEq(t, `{"DirectoryID":"d","DirectoryGroupID":"id-Team","GroupID":"`+target+`","ReconciliationID":"move+1","ReconciliationStatus":"pending"}`, res.stdout)
	require.JSONEq(t, res.stdout, run("show", "Team", "--json").stdout)
	mu.Lock()
	allowPoll = true
	mu.Unlock()
	res = run("set", "Team", "--target", target, "--wait", "--timeout", "50ms", "--json")
	require.Equal(t, 1, res.exitCode)
	require.Contains(t, res.stderr, "saved")
	require.Contains(t, res.stderr, "timed out")
	require.JSONEq(t, `{"DirectoryID":"d","DirectoryGroupID":"id-Team","GroupID":"`+target+`","ReconciliationID":"move+1","ReconciliationStatus":"pending"}`, res.stdout)
	require.JSONEq(t, res.stdout, run("show", "Team", "--json").stdout)
	mu.Lock()
	settle = true
	mu.Unlock()
	res = run("set", "Team", "--target", target, "--wait")
	require.Zero(t, res.exitCode, res.stderr)
	require.Contains(t, res.stdout, "Membership reconciliation: succeeded")
	checkContributions(map[string][]string{"release": {"shared", "other-only"}, target: {"shared", "team-only"}})
	mu.Lock()
	allowPoll, settle = false, false
	mu.Unlock()
	res = run("remove", "Team", "--yes", "--json")
	require.Zero(t, res.exitCode, res.stderr)
	require.JSONEq(t, `{"DirectoryID":"d","DirectoryGroupID":"id-Team","GroupID":null,"ReconciliationStatus":"pending","ReconciliationID":"remove+2"}`, res.stdout)
	require.JSONEq(t, res.stdout, run("show", "Team", "--json").stdout)
	mu.Lock()
	allowPoll = true
	mu.Unlock()
	res = run("remove", "Team", "--yes", "--json", "--wait", "--timeout=50ms")
	require.Equal(t, 1, res.exitCode)
	require.Contains(t, res.stderr, "timed out")
	require.JSONEq(t, `{"DirectoryID":"d","DirectoryGroupID":"id-Team","GroupID":null,"ReconciliationStatus":"pending","ReconciliationID":"remove+2"}`, res.stdout)
	require.JSONEq(t, res.stdout, run("show", "Team", "--json").stdout)
	mu.Lock()
	settle = true
	mu.Unlock()
	res = run("remove", "Team", "--yes", "--wait", "--format", "json")
	require.Zero(t, res.exitCode, res.stderr)
	require.JSONEq(t, `{"DirectoryID":"d","DirectoryGroupID":"id-Team","GroupID":null,"ReconciliationStatus":"succeeded","ReconciliationID":"remove+2"}`, res.stdout)
	require.JSONEq(t, res.stdout, run("show", "Team", "--json").stdout)
	checkContributions(map[string][]string{"release": {"shared", "other-only"}})
	mu.Lock()
	defer mu.Unlock()
	require.Equal(t, []string{"POST", "PATCH", "DELETE"}, writes)
}
