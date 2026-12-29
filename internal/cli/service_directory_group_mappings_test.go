package cli_test

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/rwx-cloud/rwx/internal/api"
	"github.com/rwx-cloud/rwx/internal/cli"
	"github.com/rwx-cloud/rwx/internal/errors"
	"github.com/rwx-cloud/rwx/internal/mocks"
	"github.com/stretchr/testify/require"
)

func mappingClient(current *api.DirectoryGroupMappingResult) *mocks.API {
	return &mocks.API{
		MockLookupDirectory: func(string) (*api.DirectoryEntry, error) {
			return &api.DirectoryEntry{ID: "d"}, nil
		},
		MockLookupDirectoryGroup: func(string, string) (*api.DirectoryEntry, error) {
			return &api.DirectoryEntry{ID: "source", DirectoryID: "d", Name: "Team"}, nil
		},
		MockShowDirectoryGroupMapping: func(context.Context, string) (*api.DirectoryGroupMappingResult, error) {
			return current, nil
		},
	}
}

func TestDirectoryMappingReconciliation(t *testing.T) {
	const target = "2207f951-ab70-4d17-a57c-db1f6594d08f"
	for _, tc := range []struct {
		name, id, status, message, wantStatus, wantErr string
	}{
		{"worker failure", "write", "failed", "Unable to fetch roster", "failed", "reconciliation failed"},
		{"superseded", "", "unknown", "No current reconciliation for this write", "unknown", "reconciliation unknown"},
		{"different write", "new", "succeeded", "", "unknown", "ID changed"},
		{"unexpected status", "write", "scheduled", "", "scheduled", "unexpected"},
		{"blocked poll", "write", "pending", "", "pending", "timed out"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := mappingClient(&api.DirectoryGroupMappingResult{Reconciliation: api.MappingReconciliation{Status: "unknown"}})
			client.MockCreateDirectoryGroupMapping = func(ctx context.Context, m api.DirectoryGroupMapping) (*api.DirectoryGroupMappingResult, error) {
				m.ID = m.DirectoryGroupID
				return &api.DirectoryGroupMappingResult{Mapping: &m, Reconciliation: api.MappingReconciliation{ID: "write", Status: "pending"}}, nil
			}
			client.MockGetMappingReconciliation = func(ctx context.Context, id, write string) (api.MappingReconciliation, error) {
				require.Equal(t, "source", id)
				require.Equal(t, "write", write)
				if tc.status == "pending" {
					<-ctx.Done()
					return api.MappingReconciliation{}, ctx.Err()
				}
				return api.MappingReconciliation{ID: tc.id, Status: tc.status, Error: tc.message}, nil
			}
			var out bytes.Buffer
			s := cli.Service{Config: cli.Config{APIClient: client, Stdout: &out}}
			result, err := s.SetDirectoryGroupMapping(t.Context(), cli.DirectoryGroupMappingConfig{Group: target, Wait: true, Timeout: 10 * time.Millisecond})
			require.ErrorContains(t, err, tc.wantErr)
			require.ErrorContains(t, err, "mappings show")
			if tc.status == "pending" {
				require.ErrorIs(t, err, errors.ErrTimeout)
			}
			require.Equal(t, target, *result.GroupID)
			require.Equal(t, tc.wantStatus, result.ReconciliationStatus)
			require.Contains(t, out.String(), target)
			require.Contains(t, out.String(), tc.message)
		})
	}
}

func TestDirectoryMappingRepairAfterQueueFailure(t *testing.T) {
	const target = "2207f951-ab70-4d17-a57c-db1f6594d08f"
	current := &api.DirectoryGroupMappingResult{Reconciliation: api.MappingReconciliation{Status: "unknown"}}
	client := mappingClient(current)
	client.MockCreateDirectoryGroupMapping = func(ctx context.Context, m api.DirectoryGroupMapping) (*api.DirectoryGroupMappingResult, error) {
		m.ID = m.DirectoryGroupID
		current.Mapping = &m
		current.Reconciliation = api.MappingReconciliation{ID: "one", Status: "failed", Error: "queue full"}
		return nil, errors.New("Mapping saved but reconciliation could not be queued.")
	}
	client.MockUpdateDirectoryGroupMapping = func(ctx context.Context, id, groupID string) (*api.DirectoryGroupMappingResult, error) {
		require.Equal(t, "source", id)
		require.Equal(t, target, groupID)
		current.Reconciliation = api.MappingReconciliation{ID: "two", Status: "succeeded"}
		return current, nil
	}
	var out bytes.Buffer
	s := cli.Service{Config: cli.Config{APIClient: client, Stdout: &out}}
	cfg := cli.DirectoryGroupMappingConfig{Group: target, Timeout: time.Second, Json: true}
	_, err := s.SetDirectoryGroupMapping(t.Context(), cfg)
	require.ErrorContains(t, err, "could not be queued")
	require.JSONEq(t, `{"DirectoryID":"d","DirectoryGroupID":"source","GroupID":"`+target+`","ReconciliationID":"one","ReconciliationStatus":"failed","ReconciliationError":"queue full"}`, out.String())
	result, err := s.SetDirectoryGroupMapping(t.Context(), cfg)
	require.NoError(t, err)
	require.Equal(t, "two", result.ReconciliationID)
	require.Equal(t, "succeeded", result.ReconciliationStatus)
}

func TestDirectoryMappingRetargetConfirmation(t *testing.T) {
	const target = "2207f951-ab70-4d17-a57c-db1f6594d08f"
	for _, tc := range []struct{ name, answer, secondTarget, wantErr string }{
		{"declined", "n\n", "old", "aborted"},
		{"target changed", "yes\n", "other", "changed during confirmation"},
		{"confirmed", "y\n", "old", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out, stderr bytes.Buffer
			var updated bool
			client := api.NewClientWithRoundTrip(func(req *http.Request) (*http.Response, error) {
				resp := &http.Response{StatusCode: 200, Header: http.Header{}}
				var body string
				switch req.URL.Path {
				case "/mint/api/directories":
					body = `{"directories":[{"id":"d","name":"Work"}]}`
				case "/mint/api/directory_groups":
					body = `{"directory_groups":[{"id":"source","directory_id":"d","name":"Team"}]}`
				case "/mint/api/directory_group_mappings/source":
					group := "old"
					if strings.Contains(stderr.String(), "[y/N]") {
						group = tc.secondTarget
					}
					if req.Method == http.MethodPatch {
						updated = true
						group = target
					}
					resp.Header.Set("X-RWX-Iac-Warning", `["Managed by Pulumi."]`)
					body = `{"directory_group_mapping":{"id":"source","directory_group_id":"source","directory_id":"d","group_id":"` + group + `"},"reconciliation":{"status":"succeeded"}}`
				default:
					t.Fatalf("unexpected request: %s", req.URL)
				}
				resp.Body = io.NopCloser(strings.NewReader(body))
				return resp, nil
			})
			client.OnIACWarning = cli.NewIACWarningPrinter(&stderr)
			s := cli.Service{Config: cli.Config{APIClient: client, Stdin: strings.NewReader(tc.answer), Stdout: &out, Stderr: &stderr, StderrIsTTY: true}}
			_, err := s.SetDirectoryGroupMapping(t.Context(), cli.DirectoryGroupMappingConfig{Directory: "Work", DirectoryGroup: "Team", Group: target})
			require.Contains(t, stderr.String(), "Warning: Managed by Pulumi.\nMove directory group")
			require.Contains(t, stderr.String(), "from RWX group old to "+target)
			if tc.wantErr != "" {
				require.ErrorContains(t, err, tc.wantErr)
				require.False(t, updated)
				require.Empty(t, out.String())
			} else {
				require.NoError(t, err)
				require.True(t, updated)
				require.Contains(t, out.String(), target)
			}
		})
	}
}

func TestDirectoryMappingRemoval(t *testing.T) {
	for _, tc := range []struct{ answer, wantErr string }{{"no\n", "aborted"}, {"yes\n", "changed while verifying removal"}} {
		t.Run(tc.wantErr, func(t *testing.T) {
			current := &api.DirectoryGroupMappingResult{
				Mapping:        &api.DirectoryGroupMapping{ID: "source", DirectoryID: "d", DirectoryGroupID: "source", GroupID: "old"},
				Reconciliation: api.MappingReconciliation{Status: "succeeded"},
			}
			client := mappingClient(current)
			client.MockRemoveDirectoryGroupMapping = func(context.Context, string) (*api.DirectoryGroupMappingResult, error) {
				current.Mapping.GroupID = "new"
				return &api.DirectoryGroupMappingResult{Reconciliation: api.MappingReconciliation{Status: "succeeded"}}, nil
			}
			var stderr bytes.Buffer
			s := cli.Service{Config: cli.Config{APIClient: client, Stdin: strings.NewReader(tc.answer), Stdout: io.Discard, Stderr: &stderr, StderrIsTTY: true}}
			result, err := s.RemoveDirectoryGroupMapping(t.Context(), cli.DirectoryGroupMappingConfig{Wait: true, Timeout: time.Second})
			require.ErrorContains(t, err, tc.wantErr)
			require.Contains(t, stderr.String(), "to RWX group old?")
			if tc.wantErr == "aborted" {
				require.Equal(t, "old", current.Mapping.GroupID)
			} else {
				require.Equal(t, "new", *result.GroupID)
			}
		})
	}
}
