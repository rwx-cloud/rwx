package integration_test

import (
	"encoding/pem"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestUsersShow(t *testing.T) {
	const id = "55551c0c-1cfd-4e87-985c-b3a99d589788"
	const identity = "48407904-50ae-4c1b-9a8c-b328775522d2"
	mux := http.NewServeMux()
	mux.HandleFunc("GET /mint/api/organization_users/{selector}", func(w http.ResponseWriter, r *http.Request) {
		switch r.PathValue("selector") {
		case "lookup":
			switch r.URL.Query().Get("email") {
			case "dev+ops@example.com":
			case "denied@example.com":
				w.WriteHeader(http.StatusForbidden)
				_, _ = io.WriteString(w, `{"errors":["org:access required"]}`)
				return
			default:
				w.WriteHeader(http.StatusNotFound)
				return
			}
		case id:
		default:
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_, _ = io.WriteString(w, `{"user":{"id":"`+id+`","identity_id":"`+identity+`","email":"Dev+Ops@example.com"}}`)
	})
	server := httptest.NewTLSServer(mux)
	defer server.Close()
	certFile := filepath.Join(t.TempDir(), "server.pem")
	require.NoError(t, os.WriteFile(certFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw}), 0600))
	t.Setenv("SSL_CERT_FILE", certFile)
	t.Setenv("RWX_HOST", strings.TrimPrefix(server.URL, "https://"))
	t.Setenv("RWX_ACCESS_TOKEN", "fake-for-test")

	for _, args := range [][]string{{"dev+ops@example.com", "--json"}, {id, "--format", "json"}} {
		res := runMint(t, input{args: append([]string{"users", "show"}, args...)})
		require.Zero(t, res.exitCode, res.stderr)
		require.JSONEq(t, `{"ID":"`+id+`","IdentityID":"`+identity+`","Email":"Dev+Ops@example.com"}`, res.stdout)
	}
	res := runMint(t, input{args: []string{"users", "show", id}})
	require.Zero(t, res.exitCode, res.stderr)
	require.Equal(t, "User ID: "+id+"\nIdentity ID: "+identity+"\nEmail: Dev+Ops@example.com", res.stdout)
	for _, tc := range []struct {
		args []string
		want string
	}{
		{nil, "accepts 1 arg"},
		{[]string{id, identity}, "accepts 1 arg"},
		{[]string{" "}, "provide an email address or RWX user ID"},
		{[]string{identity}, "not found"},
		{[]string{" dev+ops@example.com"}, "not found"},
		{[]string{"denied@example.com"}, "org:access required"},
	} {
		res := runMint(t, input{args: append([]string{"users", "show", "--json"}, tc.args...)})
		require.Equal(t, 1, res.exitCode)
		require.Empty(t, res.stdout)
		require.Contains(t, res.stderr, tc.want)
	}
}
