package api_test

import (
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/rwx-cloud/rwx/internal/api"
	"github.com/rwx-cloud/rwx/internal/errors"
	"github.com/stretchr/testify/require"
)

func TestDirectoryNameLookup(t *testing.T) {
	for _, tc := range []struct {
		name, first, second string
		status              int
		wantErr             error
	}{
		{"exact match on second page", `{"id":"a","name":"dev + QA"}`, `{"id":"b","name":"Dev + QA"}`, 200, nil},
		{"case mismatch", `{"id":"a","name":"dev + QA"}`, `{"id":"b","name":"DEV + QA"}`, 200, errors.ErrNotFound},
		{"ambiguous across pages", `{"id":"a","name":"Dev + QA"}`, `{"id":"b","name":"Dev + QA"}`, 200, errors.ErrBadRequest},
		{"incomplete results", `{"id":"a","name":"Dev + QA"}`, ``, 403, errors.ErrUnauthenticated},
	} {
		for _, kind := range []string{"directories", "directory_groups"} {
			t.Run(kind+"/"+tc.name, func(t *testing.T) {
				client := api.NewClientWithRoundTrip(func(req *http.Request) (*http.Response, error) {
					require.Equal(t, "GET", req.Method)
					require.Equal(t, "/mint/api/"+kind, req.URL.Path)
					require.Equal(t, "Dev + QA", req.URL.Query().Get("name"))
					entry, cursor, status := tc.first, `,"pagination":{"next_cursor":"a&b"}`, 200
					if next := req.URL.Query().Get("cursor"); next != "" {
						require.Equal(t, "a&b", next)
						entry, cursor, status = tc.second, "", tc.status
					}
					if kind == "directory_groups" {
						require.Equal(t, "dir", req.URL.Query().Get("directory_id"))
						entry = strings.Replace(entry, `{`, `{"directory_id":"dir",`, 1)
					}
					body := `{"` + kind + `":[` + entry + `]` + cursor + `}`
					return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body))}, nil
				})
				var entry *api.DirectoryEntry
				var err error
				if kind == "directory_groups" {
					entry, err = client.LookupDirectoryGroup("dir", "Dev + QA")
				} else {
					entry, err = client.LookupDirectory("Dev + QA")
				}
				if tc.wantErr != nil {
					require.ErrorIs(t, err, tc.wantErr)
					require.Nil(t, entry)
					return
				}
				require.NoError(t, err)
				require.Equal(t, "b", entry.ID)
			})
		}
	}
}

func TestDirectoryIDLookup(t *testing.T) {
	const id = "7edd1545-791b-41c8-ac41-ce5cf1010c36"
	for _, tc := range []struct {
		name, path, body string
		status           int
		wantErr          error
	}{
		{"missing directory", "directories/" + id, "", 404, errors.ErrNotFound},
		{"missing group", "directory_groups/" + id + "?directory_id=d", "", 404, errors.ErrNotFound},
		{"replacement", "directories/" + id, `{"directory":{"id":"replacement","name":"` + id + `"}}`, 200, errors.ErrInternalServerError},
		{"wrong directory", "directory_groups/" + id + "?directory_id=d", `{"directory_group":{"id":"` + id + `","directory_id":"other"}}`, 200, errors.ErrInternalServerError},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := api.NewClientWithRoundTrip(func(req *http.Request) (*http.Response, error) {
				require.Equal(t, "/mint/api/"+tc.path, req.URL.RequestURI())
				return &http.Response{StatusCode: tc.status, Body: io.NopCloser(strings.NewReader(tc.body))}, nil
			})
			var err error
			if strings.HasPrefix(tc.path, "directories/") {
				_, err = client.LookupDirectory(id)
			} else {
				_, err = client.LookupDirectoryGroup("d", id)
			}
			require.ErrorIs(t, err, tc.wantErr)
		})
	}
}

func TestMappingAbsenceRequiresExplicitNull(t *testing.T) {
	for _, body := range []string{
		`{"errors":["The directory group mapping was not found."]}`,
		`{"reconciliation":{"status":"succeeded"}}`,
		`{"directory_group_mapping":null}`,
		`{"directory_group_mapping":{},"reconciliation":{"status":"succeeded"}}`,
	} {
		client := api.NewClientWithRoundTrip(func(req *http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: 404, Body: io.NopCloser(strings.NewReader(body))}, nil
		})
		_, err := client.ShowDirectoryGroupMapping(t.Context(), "g")
		require.ErrorIs(t, err, errors.ErrNotFound)
	}
}
