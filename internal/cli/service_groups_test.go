package cli_test

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/rwx-cloud/rwx/internal/api"
	"github.com/rwx-cloud/rwx/internal/cli"
	"github.com/rwx-cloud/rwx/internal/errors"
	"github.com/stretchr/testify/require"
)

func TestResolveGroupAcrossPages(t *testing.T) {
	const id = "4fc7e888-aaf5-4418-becb-b85f83ed1ee8"
	for _, tc := range []struct {
		name, selector, secondPage string
		status                     int
		wantID, wantError          string
	}{
		{"later name", "Release + QA & CI", `{"groups":[{"id":"target","name":"Release + QA & CI"}]}`, 200, "target", ""},
		{"later ID", id, `{"groups":[{"id":"` + id + `","name":"Release"}]}`, 200, id, ""},
		{"UUID as name", id, `{"groups":[{"id":"other","name":"` + id + `"}]}`, 200, "other", ""},
		{"ID name collision", id, `{"groups":[{"id":"` + id + `","name":"Release"},{"id":"other","name":"` + id + `"}]}`, 200, "", "ambiguous"},
		{"case sensitive", "release", `{"groups":[{"id":"target","name":"Release"}]}`, 200, "", "was not found"},
		{"duplicate name", "Build", `{"groups":[{"id":"other","name":"Build"}]}`, 200, "", "ambiguous"},
		{"later failure after match", "Build", `{"error":"later page denied"}`, 403, "", "later page denied"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := api.NewClientWithRoundTrip(func(req *http.Request) (*http.Response, error) {
				if tc.selector == id {
					require.NotContains(t, req.URL.Query(), "name")
				} else {
					require.Equal(t, tc.selector, req.URL.Query().Get("name"))
				}
				require.Equal(t, "100", req.URL.Query().Get("limit"))
				body, status := `{"groups":[{"id":"first","name":"Build"}],"pagination":{"next_cursor":"page+2"}}`, 200
				if req.URL.Query().Get("cursor") == "page+2" {
					body, status = tc.secondPage, tc.status
				}
				return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body))}, nil
			})
			s := cli.Service{Config: cli.Config{APIClient: client}}
			group, err := s.ResolveGroup(tc.selector)
			if tc.wantError != "" {
				require.Nil(t, group)
				require.ErrorContains(t, err, tc.wantError)
				if tc.wantError == "was not found" {
					require.ErrorIs(t, err, errors.ErrNotFound)
				}
				return
			}
			require.NoError(t, err)
			require.Equal(t, tc.wantID, group.ID)
		})
	}
}

func TestDeleteGroupSafety(t *testing.T) {
	for _, tc := range []struct {
		name, input  string
		tty, yes     bool
		serverStatus int
		wantError    string
		deleted      bool
	}{
		{"noninteractive", "", false, false, 204, "use --yes", false},
		{"decline", "n\n", true, false, 204, "aborted", false},
		{"EOF", "", true, false, 204, "no input", false},
		{"confirm", "yes\n", true, false, 204, "", true},
		{"explicit yes", "", false, true, 204, "", true},
		{"protected", "", false, true, 409, "only source of admin permissions", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			deleted := false
			client := api.NewClientWithRoundTrip(func(req *http.Request) (*http.Response, error) {
				header := http.Header{}
				header.Set("X-RWX-Iac-Warning", `["This resource is managed by Terraform."]`)
				if req.Method == "DELETE" {
					require.Equal(t, "/mint/api/groups/id", req.URL.Path)
					deleted = tc.serverStatus == 204
					return &http.Response{StatusCode: tc.serverStatus, Header: header, Body: io.NopCloser(strings.NewReader(`{"errors":["only source of admin permissions"]}`))}, nil
				}
				if req.URL.Path == "/mint/api/groups/id" {
					return &http.Response{StatusCode: 200, Header: header, Body: io.NopCloser(strings.NewReader(`{"group":{"id":"id","name":"Release"}}`))}, nil
				}
				return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"groups":[{"id":"id","name":"Release"}]}`))}, nil
			})
			var out, stderr bytes.Buffer
			client.OnIACWarning = cli.NewIACWarningPrinter(&stderr)
			s := cli.Service{Config: cli.Config{APIClient: client, Stdout: &out, Stderr: &stderr, StderrIsTTY: tc.tty, Stdin: strings.NewReader(tc.input)}}
			result, err := s.DeleteGroup(cli.DeleteGroupConfig{Group: "Release", Yes: tc.yes, Json: true})
			require.Equal(t, tc.deleted, deleted)
			const warning = "Warning: This resource is managed by Terraform.\n"
			switch {
			case tc.tty:
				require.Equal(t, warning+`Delete group "Release" (id)? [y/N]: `, stderr.String())
			case tc.deleted:
				require.Equal(t, warning, stderr.String())
			default:
				require.Empty(t, stderr.String())
			}
			if tc.wantError != "" {
				require.ErrorContains(t, err, tc.wantError)
				require.Nil(t, result)
				require.Empty(t, out.String())
			} else {
				require.NoError(t, err)
				require.JSONEq(t, `{"ID":"id","Name":"Release","Description":null}`, out.String())
			}
		})
	}
}

func TestListGroupsJSONAndText(t *testing.T) {
	for _, jsonOutput := range []bool{true, false} {
		var out, stderr bytes.Buffer
		client := api.NewClientWithRoundTrip(func(req *http.Request) (*http.Response, error) {
			require.NotContains(t, req.URL.Query(), "name")
			require.Equal(t, "7", req.URL.Query().Get("limit"))
			require.Equal(t, "start", req.URL.Query().Get("cursor"))
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"groups":null,"pagination":{"next_cursor":"next","limit":7}}`))}, nil
		})
		s := cli.Service{Config: cli.Config{APIClient: client, Stdout: &out, Stderr: &stderr}}
		result, err := s.ListGroups(cli.ListGroupsConfig{Limit: 7, Cursor: "start", Json: jsonOutput})
		require.NoError(t, err)
		require.NotNil(t, result.Groups)
		if jsonOutput {
			var value map[string]any
			require.NoError(t, json.Unmarshal(out.Bytes(), &value))
			require.JSONEq(t, `{"Groups":[],"Pagination":{"NextCursor":"next","Limit":7}}`, out.String())
			require.Empty(t, stderr.String())
		} else {
			require.Contains(t, out.String(), "No groups found.")
			require.Contains(t, stderr.String(), "--cursor next")
		}
	}
}
