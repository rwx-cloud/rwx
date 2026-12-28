package cli_test

import (
	"bytes"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/rwx-cloud/rwx/internal/api"
	"github.com/rwx-cloud/rwx/internal/cli"
	"github.com/stretchr/testify/require"
)

func TestGroupMembershipPrompt(t *testing.T) {
	for _, tc := range []struct{ input, wantError string }{
		{"n\n", "aborted"}, {"", "no input"}, {"yes\n", ""},
	} {
		t.Run(tc.input, func(t *testing.T) {
			var out, stderr bytes.Buffer
			removed := false
			client := api.NewClientWithRoundTrip(func(req *http.Request) (*http.Response, error) {
				response := &http.Response{StatusCode: 200, Header: http.Header{}}
				switch req.URL.Path {
				case "/mint/api/groups":
					response.Body = io.NopCloser(strings.NewReader(`{"groups":[{"id":"g","name":"Release"}]}`))
				case "/mint/api/organization_users/lookup":
					response.Body = io.NopCloser(strings.NewReader(`{"user":{"id":"u","identity_id":"i"}}`))
				case "/mint/api/group_user_memberships":
					response.Header.Set("X-RWX-Iac-Warning", `["Managed by Pulumi."]`)
					response.Body = io.NopCloser(strings.NewReader(`{"group_user_membership":{"group_id":"g","user_id":"u"}}`))
					if req.Method == http.MethodDelete {
						removed = true
						response.StatusCode = 204
					}
				default:
					t.Fatalf("unexpected request: %s", req.URL)
				}
				return response, nil
			})
			client.OnIACWarning = cli.NewIACWarningPrinter(&stderr)
			s := cli.Service{Config: cli.Config{APIClient: client, Stdin: strings.NewReader(tc.input), Stdout: &out, Stderr: &stderr, StderrIsTTY: true}}
			_, err := s.RemoveGroupMembership(cli.GroupMembershipConfig{Group: "Release", User: "dev@example.com"})
			require.Equal(t, "Warning: Managed by Pulumi.\nRemove the direct membership of user u in group g? [y/N]: ", stderr.String())
			if tc.wantError != "" {
				require.ErrorContains(t, err, tc.wantError)
				require.False(t, removed)
				require.Empty(t, out.String())
			} else {
				require.NoError(t, err)
				require.True(t, removed)
				require.Equal(t, "Removed the direct membership of user u in group g.\n", out.String())
			}
		})
	}
}
