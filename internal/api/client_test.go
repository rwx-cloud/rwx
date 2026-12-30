package api_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/rwx-cloud/rwx/internal/accesstoken"
	"github.com/rwx-cloud/rwx/internal/api"
	"github.com/rwx-cloud/rwx/internal/config"
	internalErrors "github.com/rwx-cloud/rwx/internal/errors"
	"github.com/stretchr/testify/require"
)

func TestAPIClient_AccessTokenMatchesRequestAuthentication(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Received-Authorization", r.Header.Get("Authorization"))
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	fileBackend, err := config.NewFileBackend([]string{t.TempDir()})
	require.NoError(t, err)

	backend := accesstoken.NewFileBackend(fileBackend)
	require.NoError(t, backend.Set("saved-token"))

	t.Run("explicit token overrides saved token", func(t *testing.T) {
		client, err := api.NewClient(api.Config{
			Host:               strings.TrimPrefix(server.URL, "http://"),
			AccessToken:        "explicit-token",
			AccessTokenBackend: backend,
		})
		require.NoError(t, err)

		token, err := client.AccessToken()
		require.NoError(t, err)
		require.Equal(t, "explicit-token", token)

		request, err := http.NewRequest(http.MethodGet, server.URL, nil)
		require.NoError(t, err)

		response, err := client.RoundTrip(request)
		require.NoError(t, err)
		defer response.Body.Close()

		require.Equal(t, "Bearer explicit-token", response.Header.Get("Received-Authorization"))
	})

	t.Run("saved token is resolved on each use", func(t *testing.T) {
		client, err := api.NewClient(api.Config{
			Host:               strings.TrimPrefix(server.URL, "http://"),
			AccessTokenBackend: backend,
		})
		require.NoError(t, err)

		token, err := client.AccessToken()
		require.NoError(t, err)
		require.Equal(t, "saved-token", token)

		request, err := http.NewRequest(http.MethodGet, server.URL, nil)
		require.NoError(t, err)

		response, err := client.RoundTrip(request)
		require.NoError(t, err)
		require.NoError(t, response.Body.Close())
		require.Equal(t, "Bearer saved-token", response.Header.Get("Received-Authorization"))

		require.NoError(t, backend.Set("updated-saved-token"))

		token, err = client.AccessToken()
		require.NoError(t, err)
		require.Equal(t, "updated-saved-token", token)

		response, err = client.RoundTrip(request)
		require.NoError(t, err)
		defer response.Body.Close()

		require.Equal(t, "Bearer updated-saved-token", response.Header.Get("Received-Authorization"))
	})
}

func TestAPIClient_GetSkillSnapshot(t *testing.T) {
	t.Run("parses the atomic skill snapshot", func(t *testing.T) {
		roundTrip := func(req *http.Request) (*http.Response, error) {
			require.Equal(t, "/api/skill", req.URL.Path)
			return &http.Response{
				Status:     "200 OK",
				StatusCode: http.StatusOK,
				Body: io.NopCloser(strings.NewReader(`{
					"latest_version":"2.0.0",
					"latest_content":"latest content",
					"sha256_digests":{"1.0.0":"abc","2.0.0":"def"}
				}`)),
			}, nil
		}

		result, err := api.NewClientWithRoundTrip(roundTrip).GetSkillSnapshot()
		require.NoError(t, err)
		require.Equal(t, "2.0.0", result.LatestVersion)
		require.Equal(t, "latest content", result.LatestContent)
		require.Equal(t, map[string]string{"1.0.0": "abc", "2.0.0": "def"}, result.SHA256Digests)
	})

	t.Run("returns API errors", func(t *testing.T) {
		roundTrip := func(req *http.Request) (*http.Response, error) {
			return &http.Response{
				Status:     "503 Service Unavailable",
				StatusCode: http.StatusServiceUnavailable,
				Body:       io.NopCloser(strings.NewReader("")),
			}, nil
		}

		_, err := api.NewClientWithRoundTrip(roundTrip).GetSkillSnapshot()
		require.EqualError(t, err, "Unable to call RWX API - 503 Service Unavailable")
	})
}

func TestAPIClient_InitiateRun(t *testing.T) {
	t.Run("prefixes the endpoint with the base path and parses camelcase responses", func(t *testing.T) {
		body := struct {
			RunID            string   `json:"runId"`
			RunURL           string   `json:"runUrl"`
			TargetedTaskKeys []string `json:"targetedTaskKeys"`
			DefinitionPath   string   `json:"definitionPath"`
		}{
			RunID:            "123",
			RunURL:           "https://cloud.rwx.com/mint/org/runs/123",
			TargetedTaskKeys: []string{},
			DefinitionPath:   "foo",
		}
		bodyBytes, _ := json.Marshal(body)

		roundTrip := func(req *http.Request) (*http.Response, error) {
			require.Equal(t, "/mint/api/runs", req.URL.Path)
			return &http.Response{
				Status:     "201 Created",
				StatusCode: 201,
				Body:       io.NopCloser(bytes.NewReader(bodyBytes)),
			}, nil
		}

		c := api.NewClientWithRoundTrip(roundTrip)

		initRunConfig := api.InitiateRunConfig{
			InitializationParameters: []api.InitializationParameter{},
			TaskDefinitions: []api.RwxDirectoryEntry{
				{Path: "foo", FileContents: "echo 'bar'", Permissions: 0o644, Type: "file"},
			},
			TargetedTaskKeys: []string{},
			UseCache:         false,
		}

		result, err := c.InitiateRun(initRunConfig)
		require.NoError(t, err)
		require.Equal(t, "123", result.RunID)
	})

	t.Run("prefixes the endpoint with the base path and parses snakecase responses", func(t *testing.T) {
		body := struct {
			RunID            string   `json:"run_id"`
			RunURL           string   `json:"run_url"`
			TargetedTaskKeys []string `json:"targeted_task_keys"`
			DefinitionPath   string   `json:"definition_path"`
		}{
			RunID:            "123",
			RunURL:           "https://cloud.rwx.com/mint/org/runs/123",
			TargetedTaskKeys: []string{},
			DefinitionPath:   "foo",
		}
		bodyBytes, _ := json.Marshal(body)

		roundTrip := func(req *http.Request) (*http.Response, error) {
			require.Equal(t, "/mint/api/runs", req.URL.Path)
			return &http.Response{
				Status:     "201 Created",
				StatusCode: 201,
				Body:       io.NopCloser(bytes.NewReader(bodyBytes)),
			}, nil
		}

		c := api.NewClientWithRoundTrip(roundTrip)

		initRunConfig := api.InitiateRunConfig{
			InitializationParameters: []api.InitializationParameter{},
			TaskDefinitions: []api.RwxDirectoryEntry{
				{Path: "foo", FileContents: "echo 'bar'", Permissions: 0o644, Type: "file"},
			},
			TargetedTaskKeys: []string{},
			UseCache:         false,
		}

		result, err := c.InitiateRun(initRunConfig)
		require.NoError(t, err)
		require.Equal(t, "123", result.RunID)
	})

	t.Run("parses a 202 deferred response", func(t *testing.T) {
		bodyBytes := []byte(`{
			"status": "deferred",
			"deferredRun": {
				"id": "deferred-123",
				"placeholderUrl": "https://cloud.rwx.com/mint/org/runs/pending/deferred-123",
				"pollingUrl": "https://cloud.rwx.com/mint/api/deferred_runs/deferred-123",
				"expiresAt": "2026-06-12T00:07:00Z"
			}
		}`)

		roundTrip := func(req *http.Request) (*http.Response, error) {
			return &http.Response{
				Status:     "202 Accepted",
				StatusCode: 202,
				Body:       io.NopCloser(bytes.NewReader(bodyBytes)),
			}, nil
		}

		c := api.NewClientWithRoundTrip(roundTrip)

		result, err := c.InitiateRun(api.InitiateRunConfig{
			TaskDefinitions: []api.RwxDirectoryEntry{
				{Path: "foo", FileContents: "echo 'bar'", Permissions: 0o644, Type: "file"},
			},
		})
		require.NoError(t, err)
		require.True(t, result.Deferred)
		require.Equal(t, "deferred-123", result.DeferredRunID)
		require.Equal(t, "https://cloud.rwx.com/mint/org/runs/pending/deferred-123", result.PlaceholderURL)
		require.Equal(t, "https://cloud.rwx.com/mint/api/deferred_runs/deferred-123", result.PollingURL)
		require.Equal(t, "2026-06-12T00:07:00Z", result.ExpiresAt)
		require.Empty(t, result.RunID)
	})

}

func TestAPIClient_DeferredRunStatus(t *testing.T) {
	t.Run("returns an error when the polling URL is empty", func(t *testing.T) {
		c := api.NewClientWithRoundTrip(func(req *http.Request) (*http.Response, error) {
			t.Fatal("should not make a request without a polling URL")
			return nil, nil
		})

		_, err := c.DeferredRunStatus("")
		require.Error(t, err)
	})

	t.Run("parses a pending response", func(t *testing.T) {
		bodyBytes := []byte(`{"state": "pending", "polling": {"completed": false, "backoff_ms": 2000}}`)

		c := api.NewClientWithRoundTrip(func(req *http.Request) (*http.Response, error) {
			require.Equal(t, "/mint/api/deferred_runs/deferred-123", req.URL.Path)
			return &http.Response{StatusCode: 200, Body: io.NopCloser(bytes.NewReader(bodyBytes))}, nil
		})

		result, err := c.DeferredRunStatus("https://cloud.rwx.com/mint/api/deferred_runs/deferred-123")
		require.NoError(t, err)
		require.Equal(t, api.DeferredRunStatePending, result.State)
		require.False(t, result.Polling.Completed)
		require.NotNil(t, result.Polling.BackoffMs)
		require.Equal(t, 2000, *result.Polling.BackoffMs)
	})

	t.Run("parses a created response", func(t *testing.T) {
		bodyBytes := []byte(`{"state": "created", "run_id": "run-789", "run_url": "https://cloud.rwx.com/mint/org/runs/run-789", "polling": {"completed": true}}`)

		c := api.NewClientWithRoundTrip(func(req *http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: 200, Body: io.NopCloser(bytes.NewReader(bodyBytes))}, nil
		})

		result, err := c.DeferredRunStatus("https://cloud.rwx.com/mint/api/deferred_runs/deferred-123")
		require.NoError(t, err)
		require.Equal(t, api.DeferredRunStateCreated, result.State)
		require.Equal(t, "run-789", result.RunID)
		require.Equal(t, "https://cloud.rwx.com/mint/org/runs/run-789", result.RunURL)
		require.True(t, result.Polling.Completed)
	})

	t.Run("parses an expired response", func(t *testing.T) {
		bodyBytes := []byte(`{"state": "expired", "failure_reason": "no task server became available", "polling": {"completed": true}}`)

		c := api.NewClientWithRoundTrip(func(req *http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: 200, Body: io.NopCloser(bytes.NewReader(bodyBytes))}, nil
		})

		result, err := c.DeferredRunStatus("https://cloud.rwx.com/mint/api/deferred_runs/deferred-123")
		require.NoError(t, err)
		require.Equal(t, api.DeferredRunStateExpired, result.State)
		require.Equal(t, "no task server became available", result.FailureReason)
		require.True(t, result.Polling.Completed)
	})
}

func TestAPIClient_ObtainAuthCode(t *testing.T) {
	t.Run("builds the request", func(t *testing.T) {
		body := struct {
			AuthorizationUrl string `json:"authorization_url"`
			TokenUrl         string `json:"token_url"`
		}{
			AuthorizationUrl: "https://cloud.rwx.com/_/auth/code?code=foobar",
			TokenUrl:         "https://cloud.rwx.com/api/auth/codes/code-uuid/token",
		}
		bodyBytes, _ := json.Marshal(body)

		roundTrip := func(req *http.Request) (*http.Response, error) {
			require.Equal(t, "/api/auth/codes", req.URL.Path)
			return &http.Response{
				Status:     "201 Created",
				StatusCode: 201,
				Body:       io.NopCloser(bytes.NewReader(bodyBytes)),
			}, nil
		}

		c := api.NewClientWithRoundTrip(roundTrip)

		obtainAuthCodeConfig := api.ObtainAuthCodeConfig{
			Code: api.ObtainAuthCodeCode{
				DeviceName: "some-device",
			},
		}

		_, err := c.ObtainAuthCode(obtainAuthCodeConfig)
		require.NoError(t, err)
	})
}

func TestAPIClient_AcquireToken(t *testing.T) {
	t.Run("builds the request using the supplied url", func(t *testing.T) {
		body := struct {
			State string `json:"state"`
			Token string `json:"token"`
		}{
			State: "authorized",
			Token: "some-token",
		}
		bodyBytes, _ := json.Marshal(body)

		roundTrip := func(req *http.Request) (*http.Response, error) {
			expected, err := url.Parse("https://cloud.rwx.com/api/auth/codes/some-uuid/token")
			require.NoError(t, err)
			require.Equal(t, expected, req.URL)
			return &http.Response{
				Status:     "200 OK",
				StatusCode: 200,
				Body:       io.NopCloser(bytes.NewReader(bodyBytes)),
			}, nil
		}

		c := api.NewClientWithRoundTrip(roundTrip)

		_, err := c.AcquireToken("https://cloud.rwx.com/api/auth/codes/some-uuid/token")
		require.NoError(t, err)
	})
}

func TestAPIClient_Whoami(t *testing.T) {
	t.Run("makes the request", func(t *testing.T) {
		email := "some-email@example.com"
		serviceAccountName := "deploy bot"
		tokenDescription := "CI release token"
		tokenURL := "https://cloud.rwx.com/org/some-org/manage/service_accounts/123"
		body := struct {
			OrganizationSlug   string  `json:"organization_slug"`
			TokenKind          string  `json:"token_kind"`
			UserEmail          *string `json:"user_email,omitempty"`
			ServiceAccountName *string `json:"service_account_name,omitempty"`
			TokenDescription   *string `json:"token_description,omitempty"`
			TokenURL           *string `json:"token_url,omitempty"`
		}{
			OrganizationSlug:   "some-org",
			TokenKind:          "personal_access_token",
			UserEmail:          &email,
			ServiceAccountName: &serviceAccountName,
			TokenDescription:   &tokenDescription,
			TokenURL:           &tokenURL,
		}
		bodyBytes, _ := json.Marshal(body)

		roundTrip := func(req *http.Request) (*http.Response, error) {
			require.Equal(t, "/api/auth/whoami", req.URL.Path)
			return &http.Response{
				Status:     "200 OK",
				StatusCode: 200,
				Body:       io.NopCloser(bytes.NewReader(bodyBytes)),
			}, nil
		}

		c := api.NewClientWithRoundTrip(roundTrip)

		result, err := c.Whoami(t.Context())
		require.NoError(t, err)
		require.Equal(t, &serviceAccountName, result.ServiceAccountName)
		require.Equal(t, &tokenDescription, result.TokenDescription)
		require.Equal(t, &tokenURL, result.TokenURL)
	})
}

func TestAPIClient_SetSecretsInVault(t *testing.T) {
	t.Run("distinguishes omitted and empty descriptions", func(t *testing.T) {
		clear := ""
		body := api.SetSecretsInVaultConfig{
			VaultSelector: api.VaultSelector{VaultName: "default"},
			Secrets: []api.Secret{
				{Name: "ABC", Secret: "123"},
				{Name: "DEF", Secret: "456", Description: &clear},
			},
		}

		roundTrip := func(req *http.Request) (*http.Response, error) {
			require.Equal(t, "/mint/api/vaults/secrets", req.URL.Path)
			data, err := io.ReadAll(req.Body)
			require.NoError(t, err)
			require.JSONEq(t, `{"vault_name":"default","secrets":[{"name":"ABC","secret":"123"},{"name":"DEF","secret":"456","description":""}]}`, string(data))
			return &http.Response{
				Status:     "200 OK",
				StatusCode: 200,
				Body:       io.NopCloser(strings.NewReader(`{"set_secrets":["ABC","DEF"]}`)),
			}, nil
		}

		c := api.NewClientWithRoundTrip(roundTrip)

		_, err := c.SetSecretsInVault(body)
		require.NoError(t, err)
	})
}

func TestAPIClient_ListVaultData(t *testing.T) {
	t.Run("lists vaults", func(t *testing.T) {
		body := `{"vaults":[{"id":"vault-1","web_url":"https://console.example.com/new-vault-route/vault-1","name":"deploys","lock_status":"locked","repository_permissions":[{"repository_slug":"rwx-cloud/cloud","branch_pattern":"main"}],"oidc_subject":"org:acme:vault:deploys"}]}`
		roundTrip := func(req *http.Request) (*http.Response, error) {
			require.Equal(t, http.MethodGet, req.Method)
			require.Equal(t, "/mint/api/vaults", req.URL.Path)
			return &http.Response{Status: "200 OK", StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
		}

		result, err := api.NewClientWithRoundTrip(roundTrip).ListVaults()
		require.NoError(t, err)
		require.Equal(t, "vault-1", result.Vaults[0].ID)
		require.Equal(t, "https://console.example.com/new-vault-route/vault-1", result.Vaults[0].WebURL)
		require.Equal(t, "deploys", result.Vaults[0].Name)
		require.Equal(t, "locked", result.Vaults[0].LockStatus)
		require.Equal(t, "rwx-cloud/cloud", result.Vaults[0].RepositoryPermissions[0].RepositorySlug)
		require.Equal(t, "org:acme:vault:deploys", result.Vaults[0].OidcSubject)
	})

	t.Run("lists every page of vaults", func(t *testing.T) {
		roundTrip := func(req *http.Request) (*http.Response, error) {
			require.Equal(t, http.MethodGet, req.Method)
			require.Equal(t, "/mint/api/vaults", req.URL.Path)
			var body string
			switch req.URL.Query().Get("cursor") {
			case "":
				body = `{"vaults":[{"id":"vault-1","name":"first"}],"pagination":{"next_cursor":"next+page/=&","limit":1}}`
			case "next+page/=&":
				body = `{"vaults":[{"id":"vault-2","name":"second"}],"pagination":{"next_cursor":"last-page","limit":1}}`
			case "last-page":
				body = `{"vaults":[{"id":"vault-3","name":"last"}],"pagination":{"next_cursor":null,"limit":1}}`
			default:
				t.Fatalf("unexpected cursor: %q", req.URL.Query().Get("cursor"))
			}
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body))}, nil
		}

		result, err := api.NewClientWithRoundTrip(roundTrip).ListVaults()
		require.NoError(t, err)
		require.Equal(t, []api.Vault{
			{ID: "vault-1", Name: "first"},
			{ID: "vault-2", Name: "second"},
			{ID: "vault-3", Name: "last"},
		}, result.Vaults)
	})

	t.Run("does not return partial vaults when a later page fails", func(t *testing.T) {
		for _, tc := range []struct {
			name   string
			status int
			body   string
			err    error
			want   string
		}{
			{name: "transport", err: errors.New("offline"), want: "HTTP request failed: offline"},
			{name: "API", status: http.StatusInternalServerError, body: `{"error":"unavailable"}`, want: "unavailable"},
			{name: "JSON", status: http.StatusOK, body: `invalid`, want: "unable to parse API response"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				client := api.NewClientWithRoundTrip(func(req *http.Request) (*http.Response, error) {
					if req.URL.Query().Get("cursor") == "" {
						return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{"vaults":[{"id":"vault-1"}],"pagination":{"next_cursor":"next-page"}}`))}, nil
					}
					return &http.Response{StatusCode: tc.status, Body: io.NopCloser(strings.NewReader(tc.body))}, tc.err
				})
				result, err := client.ListVaults()
				require.ErrorContains(t, err, tc.want)
				require.Nil(t, result)
			})
		}
	})

	t.Run("lists secret metadata", func(t *testing.T) {
		body := `{"secrets":[{"name":"API_KEY","description":"Production API key"},{"name":"ZEBRA","description":null}]}`
		roundTrip := func(req *http.Request) (*http.Response, error) {
			require.Equal(t, http.MethodGet, req.Method)
			require.Equal(t, "/mint/api/vaults/secrets", req.URL.Path)
			require.Equal(t, "deploys & releases", req.URL.Query().Get("vault_name"))
			return &http.Response{Status: "200 OK", StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
		}

		result, err := api.NewClientWithRoundTrip(roundTrip).ListSecrets(api.ListSecretsConfig{VaultSelector: api.VaultSelector{VaultName: "deploys & releases"}})
		require.NoError(t, err)
		require.Equal(t, "API_KEY", result.Secrets[0].Name)
		require.Equal(t, "Production API key", *result.Secrets[0].Description)
		require.Nil(t, result.Secrets[1].Description)
	})

	t.Run("lists vars with values", func(t *testing.T) {
		body := `{"vars":[{"name":"API_URL","value":"https://example.com"}]}`
		roundTrip := func(req *http.Request) (*http.Response, error) {
			require.Equal(t, http.MethodGet, req.Method)
			require.Equal(t, "/mint/api/vaults/vars", req.URL.Path)
			require.Equal(t, "default", req.URL.Query().Get("vault_name"))
			return &http.Response{Status: "200 OK", StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
		}

		result, err := api.NewClientWithRoundTrip(roundTrip).ListVars(api.ListVarsConfig{VaultSelector: api.VaultSelector{VaultName: "default"}})
		require.NoError(t, err)
		require.Equal(t, "API_URL", result.Vars[0].Name)
		require.Equal(t, "https://example.com", result.Vars[0].Value)
	})
}

func TestAPIClient_VaultLifecycle(t *testing.T) {
	vaultJSON := `{"id":"vault-1","web_url":"https://console.example.com/new-vault-route/vault-1","name":"deploys","lock_status":"unlocked","repository_permissions":[{"repository_slug":"rwx-cloud/cloud","branch_pattern":"main"}],"oidc_subject":"org:acme:vault:deploys","approvals_enabled":true,"required_approvals":2}`

	t.Run("creates a vault and parses its complete state", func(t *testing.T) {
		approvalsEnabled := true
		requiredApprovals := 2
		client := api.NewClientWithRoundTrip(func(req *http.Request) (*http.Response, error) {
			require.Equal(t, http.MethodPost, req.Method)
			require.Equal(t, "/mint/api/vaults", req.URL.Path)
			body, err := io.ReadAll(req.Body)
			require.NoError(t, err)
			require.JSONEq(t, `{"name":"deploys","unlocked":true,"repository_permissions":[{"repository_slug":"rwx-cloud/cloud","branch_pattern":"main"}],"approvals_enabled":true,"required_approvals":2}`, string(body))
			return &http.Response{Status: "201 Created", StatusCode: http.StatusCreated, Body: io.NopCloser(strings.NewReader(`{"vault":` + vaultJSON + `}`))}, nil
		})

		result, err := client.CreateVault(api.CreateVaultConfig{
			Name:     "deploys",
			Unlocked: true,
			RepositoryPermissions: []api.CreateVaultRepoPermission{
				{RepositorySlug: "rwx-cloud/cloud", BranchPattern: "main"},
			},
			ApprovalsEnabled:  &approvalsEnabled,
			RequiredApprovals: &requiredApprovals,
		})
		require.NoError(t, err)
		require.Equal(t, "vault-1", result.Vault.ID)
		require.Equal(t, "https://console.example.com/new-vault-route/vault-1", result.Vault.WebURL)
		require.Equal(t, "org:acme:vault:deploys", result.Vault.OidcSubject)
		require.True(t, result.Vault.ApprovalsEnabled)
		require.Equal(t, 2, result.Vault.RequiredApprovals)
	})

	t.Run("shows a vault by ID", func(t *testing.T) {
		client := api.NewClientWithRoundTrip(func(req *http.Request) (*http.Response, error) {
			require.Equal(t, http.MethodGet, req.Method)
			require.Equal(t, "/mint/api/vaults/vault-1", req.URL.Path)
			return &http.Response{Status: "200 OK", StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{"vault":` + vaultJSON + `}`))}, nil
		})

		result, err := client.ShowVault(api.ShowVaultConfig{VaultID: "vault-1"})
		require.NoError(t, err)
		require.Equal(t, "https://console.example.com/new-vault-route/vault-1", result.Vault.WebURL)
		require.Equal(t, "deploys", result.Vault.Name)
		require.Equal(t, "unlocked", result.Vault.LockStatus)
		require.True(t, result.Vault.ApprovalsEnabled)
		require.Equal(t, 2, result.Vault.RequiredApprovals)
	})

	t.Run("updates only supplied fields", func(t *testing.T) {
		name := "production"
		unlocked := false
		client := api.NewClientWithRoundTrip(func(req *http.Request) (*http.Response, error) {
			require.Equal(t, http.MethodPatch, req.Method)
			require.Equal(t, "/mint/api/vaults/vault-1", req.URL.Path)
			require.Equal(t, "application/json", req.Header.Get("Content-Type"))
			body, err := io.ReadAll(req.Body)
			require.NoError(t, err)
			require.JSONEq(t, `{"name":"production","unlocked":false}`, string(body))
			return &http.Response{Status: "200 OK", StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{"vault":` + vaultJSON + `}`))}, nil
		})

		result, err := client.UpdateVault(api.UpdateVaultConfig{
			VaultID:  "vault-1",
			Name:     &name,
			Unlocked: &unlocked,
		})
		require.NoError(t, err)
		require.Equal(t, "https://console.example.com/new-vault-route/vault-1", result.Vault.WebURL)
	})

	t.Run("updates approval fields including false", func(t *testing.T) {
		approvalsEnabled := false
		requiredApprovals := 3
		client := api.NewClientWithRoundTrip(func(req *http.Request) (*http.Response, error) {
			body, err := io.ReadAll(req.Body)
			require.NoError(t, err)
			require.JSONEq(t, `{"approvals_enabled":false,"required_approvals":3}`, string(body))
			return &http.Response{Status: "200 OK", StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{"vault":` + vaultJSON + `}`))}, nil
		})

		_, err := client.UpdateVault(api.UpdateVaultConfig{
			VaultID:           "vault-1",
			ApprovalsEnabled:  &approvalsEnabled,
			RequiredApprovals: &requiredApprovals,
		})
		require.NoError(t, err)
	})

	t.Run("deletes a vault by ID", func(t *testing.T) {
		client := api.NewClientWithRoundTrip(func(req *http.Request) (*http.Response, error) {
			require.Equal(t, http.MethodDelete, req.Method)
			require.Equal(t, "/mint/api/vaults/vault-1", req.URL.Path)
			return &http.Response{Status: "204 No Content", StatusCode: http.StatusNoContent, Body: io.NopCloser(strings.NewReader(""))}, nil
		})

		_, err := client.DeleteVault(api.DeleteVaultConfig{VaultID: "vault-1"})
		require.NoError(t, err)
	})

	for _, tc := range []struct {
		name       string
		statusCode int
		status     string
		body       string
		want       string
	}{
		{name: "validation", statusCode: http.StatusUnprocessableEntity, status: "422 Unprocessable Content", body: `{"errors":["unlocked must be true or false"]}`, want: "unlocked must be true or false"},
		{name: "conflict", statusCode: http.StatusConflict, status: "409 Conflict", body: `{"errors":["The default vault cannot be deleted."]}`, want: "default vault cannot be deleted"},
		{name: "permission", statusCode: http.StatusForbidden, status: "403 Forbidden", body: `{"error_messages":[{"message":"The vault:manage permission is required"}]}`, want: "vault:manage permission is required"},
		{name: "not found", statusCode: http.StatusNotFound, status: "404 Not Found", body: `{}`, want: "Unable to call RWX API - 404 Not Found"},
	} {
		t.Run("surfaces "+tc.name+" errors", func(t *testing.T) {
			client := api.NewClientWithRoundTrip(func(req *http.Request) (*http.Response, error) {
				return &http.Response{Status: tc.status, StatusCode: tc.statusCode, Body: io.NopCloser(strings.NewReader(tc.body))}, nil
			})
			_, err := client.DeleteVault(api.DeleteVaultConfig{VaultID: "vault-1"})
			require.ErrorContains(t, err, tc.want)
		})
	}
}

func TestAPIClient_VaultApprovers(t *testing.T) {
	approverJSON := `{"id":"identity-1","vault":{"id":"vault-1","name":"deploys"},"user":{"id":"user-1","email":"reviewer@example.com"}}`

	t.Run("lists approvers", func(t *testing.T) {
		client := api.NewClientWithRoundTrip(func(req *http.Request) (*http.Response, error) {
			require.Equal(t, http.MethodGet, req.Method)
			require.Equal(t, "/mint/api/vaults/vault-1/approvers", req.URL.Path)
			return &http.Response{Status: "200 OK", StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{"approvers":[` + approverJSON + `]}`))}, nil
		})

		result, err := client.ListVaultApprovers(api.ListVaultApproversConfig{VaultID: "vault-1"})
		require.NoError(t, err)
		require.Equal(t, "identity-1", result.Approvers[0].ID)
		require.Equal(t, "user-1", result.Approvers[0].User.ID)
	})

	t.Run("adds an approver by email", func(t *testing.T) {
		client := api.NewClientWithRoundTrip(func(req *http.Request) (*http.Response, error) {
			require.Equal(t, http.MethodPost, req.Method)
			require.Equal(t, "/mint/api/vaults/vault-1/approvers", req.URL.Path)
			body, err := io.ReadAll(req.Body)
			require.NoError(t, err)
			require.JSONEq(t, `{"email":"reviewer@example.com"}`, string(body))
			return &http.Response{Status: "201 Created", StatusCode: http.StatusCreated, Body: io.NopCloser(strings.NewReader(`{"approver":` + approverJSON + `}`))}, nil
		})

		result, err := client.AddVaultApprover(api.AddVaultApproverConfig{VaultID: "vault-1", Email: "reviewer@example.com"})
		require.NoError(t, err)
		require.Equal(t, "identity-1", result.Approver.ID)
	})

	t.Run("removes an approver by stable ID", func(t *testing.T) {
		client := api.NewClientWithRoundTrip(func(req *http.Request) (*http.Response, error) {
			require.Equal(t, http.MethodDelete, req.Method)
			require.Equal(t, "/mint/api/vaults/vault-1/approvers/identity-1", req.URL.Path)
			return &http.Response{Status: "204 No Content", StatusCode: http.StatusNoContent, Body: io.NopCloser(strings.NewReader(""))}, nil
		})

		_, err := client.RemoveVaultApprover(api.RemoveVaultApproverConfig{VaultID: "vault-1", ApproverID: "identity-1"})
		require.NoError(t, err)
	})
}

func TestAPIClient_VaultServiceAccountAttachments(t *testing.T) {
	attachmentJSON := `{"id":"attachment-1","vault":{"id":"vault-1","name":"deploys"},"service_account":{"id":"account-1","name":"deploy-bot"},"expression":"${{ vaults.api-vault.service-accounts.api-account.token }}","created_at":"2026-10-01T12:34:56.123456Z"}`

	t.Run("lists attachments", func(t *testing.T) {
		client := api.NewClientWithRoundTrip(func(req *http.Request) (*http.Response, error) {
			require.Equal(t, http.MethodGet, req.Method)
			require.Equal(t, "/mint/api/vaults/vault-1/service_account_attachments", req.URL.Path)
			return &http.Response{Status: "200 OK", StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{"service_account_attachments":[` + attachmentJSON + `]}`))}, nil
		})

		result, err := client.ListVaultServiceAccountAttachments(api.ListVaultServiceAccountAttachmentsConfig{VaultID: "vault-1"})
		require.NoError(t, err)
		require.Equal(t, "attachment-1", result.ServiceAccountAttachments[0].ID)
		require.Equal(t, "deploy-bot", result.ServiceAccountAttachments[0].ServiceAccount.Name)
		require.Equal(t, "${{ vaults.api-vault.service-accounts.api-account.token }}", result.ServiceAccountAttachments[0].Expression)
	})

	t.Run("attaches by service account name", func(t *testing.T) {
		client := api.NewClientWithRoundTrip(func(req *http.Request) (*http.Response, error) {
			require.Equal(t, http.MethodPost, req.Method)
			require.Equal(t, "/mint/api/vaults/vault-1/service_account_attachments", req.URL.Path)
			body, err := io.ReadAll(req.Body)
			require.NoError(t, err)
			require.JSONEq(t, `{"service_account":"deploy-bot"}`, string(body))
			return &http.Response{Status: "201 Created", StatusCode: http.StatusCreated, Body: io.NopCloser(strings.NewReader(`{"service_account_attachment":` + attachmentJSON + `}`))}, nil
		})

		result, err := client.AttachVaultServiceAccount(api.AttachVaultServiceAccountConfig{VaultID: "vault-1", ServiceAccount: "deploy-bot"})
		require.NoError(t, err)
		require.Equal(t, "attachment-1", result.ServiceAccountAttachment.ID)
		require.Equal(t, "${{ vaults.api-vault.service-accounts.api-account.token }}", result.ServiceAccountAttachment.Expression)
	})

	t.Run("detaches by stable attachment ID", func(t *testing.T) {
		client := api.NewClientWithRoundTrip(func(req *http.Request) (*http.Response, error) {
			require.Equal(t, http.MethodDelete, req.Method)
			require.Equal(t, "/mint/api/vaults/vault-1/service_account_attachments/attachment-1", req.URL.Path)
			return &http.Response{Status: "204 No Content", StatusCode: http.StatusNoContent, Body: io.NopCloser(strings.NewReader(""))}, nil
		})

		_, err := client.DetachVaultServiceAccount(api.DetachVaultServiceAccountConfig{VaultID: "vault-1", AttachmentID: "attachment-1"})
		require.NoError(t, err)
	})

	t.Run("surfaces attachment API errors", func(t *testing.T) {
		client := api.NewClientWithRoundTrip(func(req *http.Request) (*http.Response, error) {
			return &http.Response{Status: "403 Forbidden", StatusCode: http.StatusForbidden, Body: io.NopCloser(strings.NewReader(`{"error_messages":[{"message":"service_account:manage permission is required"}]}`))}, nil
		})

		_, err := client.AttachVaultServiceAccount(api.AttachVaultServiceAccountConfig{VaultID: "vault-1", ServiceAccount: "deploy-bot"})
		require.ErrorContains(t, err, "service_account:manage permission is required")
	})
}

func TestAPIClient_InitiateDispatch(t *testing.T) {
	t.Run("builds the request and parses the response", func(t *testing.T) {
		body := struct {
			DispatchId string `json:"dispatch_id"`
		}{
			DispatchId: "dispatch-123",
		}
		bodyBytes, _ := json.Marshal(body)

		roundTrip := func(req *http.Request) (*http.Response, error) {
			require.Equal(t, "/mint/api/runs/dispatches", req.URL.Path)
			require.Equal(t, http.MethodPost, req.Method)
			return &http.Response{
				Status:     "201 Created",
				StatusCode: 201,
				Body:       io.NopCloser(bytes.NewReader(bodyBytes)),
			}, nil
		}

		c := api.NewClientWithRoundTrip(roundTrip)

		dispatchConfig := api.InitiateDispatchConfig{
			DispatchKey: "test-dispatch-key",
			Params:      map[string]string{"key1": "value1"},
			Ref:         "main",
			Title:       "Test Dispatch",
		}

		result, err := c.InitiateDispatch(dispatchConfig)
		require.NoError(t, err)
		require.Equal(t, "dispatch-123", result.DispatchId)
	})
}

func TestAPIClient_GetDispatch(t *testing.T) {
	t.Run("builds the request and parses the response", func(t *testing.T) {
		body := struct {
			Status string               `json:"status"`
			Error  string               `json:"error"`
			Runs   []api.GetDispatchRun `json:"runs"`
		}{
			Status: "ready",
			Error:  "",
			Runs:   []api.GetDispatchRun{{RunID: "run-123", RunUrl: "https://example.com/run-123"}},
		}
		bodyBytes, _ := json.Marshal(body)

		roundTrip := func(req *http.Request) (*http.Response, error) {
			require.Equal(t, "/mint/api/runs/dispatches/dispatch-123", req.URL.Path)
			require.Equal(t, http.MethodGet, req.Method)
			return &http.Response{
				Status:     "200 OK",
				StatusCode: 200,
				Body:       io.NopCloser(bytes.NewReader(bodyBytes)),
			}, nil
		}

		c := api.NewClientWithRoundTrip(roundTrip)

		dispatchConfig := api.GetDispatchConfig{
			DispatchId: "dispatch-123",
		}

		result, err := c.GetDispatch(dispatchConfig)
		require.NoError(t, err)
		require.Equal(t, "ready", result.Status)
		require.Len(t, result.Runs, 1)
		require.Equal(t, "run-123", result.Runs[0].RunID)
		require.Equal(t, "https://example.com/run-123", result.Runs[0].RunUrl)
	})
}

func TestAPIClient_GetDefaultBase(t *testing.T) {
	t.Run("builds the request and parses the response", func(t *testing.T) {
		roundTrip := func(req *http.Request) (*http.Response, error) {
			require.Equal(t, "/mint/api/base/default", req.URL.Path)
			require.Equal(t, http.MethodGet, req.Method)

			body := `{"image": "ubuntu:24.04", "config": "rwx/base 1.0.0", "arch": "x86_64"}`
			return &http.Response{
				Status:     "200 OK",
				StatusCode: 200,
				Body:       io.NopCloser(bytes.NewReader([]byte(body))),
			}, nil
		}

		c := api.NewClientWithRoundTrip(roundTrip)

		result, err := c.GetDefaultBase()
		require.NoError(t, err)
		require.Equal(t, "ubuntu:24.04", result.Image)
		require.Equal(t, "rwx/base 1.0.0", result.Config)
		require.Equal(t, "x86_64", result.Arch)
	})
}

func TestAPIClient_StartImagePush(t *testing.T) {
	t.Run("builds the request and parses the response", func(t *testing.T) {
		roundTrip := func(req *http.Request) (*http.Response, error) {
			require.Equal(t, "/mint/api/images/pushes", req.URL.Path)
			require.Equal(t, http.MethodPost, req.Method)
			reqBody, err := io.ReadAll(req.Body)
			require.NoError(t, err)
			require.Contains(t, string(reqBody), "task-123")
			require.Contains(t, string(reqBody), "myuser")
			require.Contains(t, string(reqBody), "mypass")
			require.Contains(t, string(reqBody), "dockerhub.io")
			require.Contains(t, string(reqBody), "myimage")
			require.Contains(t, string(reqBody), "latest")
			require.Contains(t, string(reqBody), "other")

			body := `{"push_id": "push-123"}`
			return &http.Response{
				Status:     "202 Accepted",
				StatusCode: 202,
				Body:       io.NopCloser(bytes.NewReader([]byte(body))),
			}, nil
		}

		c := api.NewClientWithRoundTrip(roundTrip)

		pushConfig := api.StartImagePushConfig{
			TaskID: "task-123",
			Credentials: api.StartImagePushConfigCredentials{
				Username: "myuser",
				Password: "mypass",
			},
			Image: api.StartImagePushConfigImage{
				Registry:   "dockerhub.io",
				Repository: "myimage",
				Tags:       []string{"latest", "other"},
			},
		}

		result, err := c.StartImagePush(pushConfig)
		require.NoError(t, err)
		require.Equal(t, "push-123", result.PushID)
	})
}

func TestAPIClient_ImagePushStatus(t *testing.T) {
	t.Run("builds the request and parses the response", func(t *testing.T) {
		roundTrip := func(req *http.Request) (*http.Response, error) {
			require.Equal(t, "/mint/api/images/pushes/abc123", req.URL.Path)
			require.Equal(t, http.MethodGet, req.Method)

			body := `{"status": "in_progress"}`
			return &http.Response{
				Status:     "200 OK",
				StatusCode: 200,
				Body:       io.NopCloser(bytes.NewReader([]byte(body))),
			}, nil
		}

		c := api.NewClientWithRoundTrip(roundTrip)

		result, err := c.ImagePushStatus("abc123")
		require.NoError(t, err)
		require.Equal(t, "in_progress", result.Status)
	})
}

func TestAPIClient_TaskIDStatus(t *testing.T) {
	t.Run("builds the request and parses the response", func(t *testing.T) {
		roundTrip := func(req *http.Request) (*http.Response, error) {
			require.Equal(t, "/mint/api/results/status", req.URL.Path)
			require.Equal(t, "abc123", req.URL.Query().Get("id"))
			require.Equal(t, http.MethodGet, req.Method)

			body := `{"task_status": {"result": "succeeded"}, "polling": {"completed": true}}`
			return &http.Response{
				Status:     "200 OK",
				StatusCode: 200,
				Body:       io.NopCloser(bytes.NewReader([]byte(body))),
			}, nil
		}

		c := api.NewClientWithRoundTrip(roundTrip)

		result, err := c.TaskIDStatus(api.TaskIDStatusConfig{TaskID: "abc123"})
		require.NoError(t, err)
		require.True(t, result.Polling.Completed)
	})
}

func TestAPIClient_GetLogDownloadRequest(t *testing.T) {
	t.Run("builds the request and parses the response without contents", func(t *testing.T) {
		body := struct {
			URL      string `json:"url"`
			Token    string `json:"token"`
			Filename string `json:"filename"`
		}{
			URL:      "https://example.com/logs/download",
			Token:    "jwt-token-123",
			Filename: "task-123-logs.log",
		}
		bodyBytes, _ := json.Marshal(body)

		roundTrip := func(req *http.Request) (*http.Response, error) {
			require.Equal(t, "/mint/api/log_download", req.URL.Path)
			require.Equal(t, "task-123", req.URL.Query().Get("id"))
			require.Equal(t, http.MethodGet, req.Method)
			return &http.Response{
				Status:     "200 OK",
				StatusCode: 200,
				Body:       io.NopCloser(bytes.NewReader(bodyBytes)),
			}, nil
		}

		c := api.NewClientWithRoundTrip(roundTrip)

		result, err := c.GetLogDownloadRequest("task-123")
		require.NoError(t, err)
		require.Equal(t, "https://example.com/logs/download", result.URL)
		require.Equal(t, "jwt-token-123", result.Token)
		require.Equal(t, "task-123-logs.log", result.Filename)
		require.Equal(t, "", result.Contents)
	})

	t.Run("builds the request and parses the response with contents", func(t *testing.T) {
		body := struct {
			URL      string `json:"url"`
			Token    string `json:"token"`
			Filename string `json:"filename"`
			Contents string `json:"contents"`
		}{
			URL:      "https://example.com/logs/download",
			Token:    "jwt-token-123",
			Filename: "task-123-logs.zip",
			Contents: `{"key":"value"}`,
		}
		bodyBytes, _ := json.Marshal(body)

		roundTrip := func(req *http.Request) (*http.Response, error) {
			require.Equal(t, "/mint/api/log_download", req.URL.Path)
			require.Equal(t, "task-123", req.URL.Query().Get("id"))
			require.Equal(t, http.MethodGet, req.Method)
			return &http.Response{
				Status:     "200 OK",
				StatusCode: 200,
				Body:       io.NopCloser(bytes.NewReader(bodyBytes)),
			}, nil
		}

		c := api.NewClientWithRoundTrip(roundTrip)

		result, err := c.GetLogDownloadRequest("task-123")
		require.NoError(t, err)
		require.Equal(t, "https://example.com/logs/download", result.URL)
		require.Equal(t, "jwt-token-123", result.Token)
		require.Equal(t, "task-123-logs.zip", result.Filename)
		require.Equal(t, `{"key":"value"}`, result.Contents)
	})

	t.Run("handles 404 not found", func(t *testing.T) {
		roundTrip := func(req *http.Request) (*http.Response, error) {
			require.Equal(t, "/mint/api/log_download", req.URL.Path)
			require.Equal(t, "task-999", req.URL.Query().Get("id"))
			return &http.Response{
				Status:     "404 Not Found",
				StatusCode: 404,
				Body:       io.NopCloser(bytes.NewReader([]byte(`{"error": "Task not found"}`))),
			}, nil
		}

		c := api.NewClientWithRoundTrip(roundTrip)

		_, err := c.GetLogDownloadRequest("task-999")
		require.Error(t, err)
		require.Contains(t, err.Error(), "not found")
	})
}

func TestAPIClient_DownloadLogs(t *testing.T) {
	t.Run("makes POST request with form data", func(t *testing.T) {
		zipContents := []byte("PK\x03\x04\x14\x00\x08\x00\x08\x00")
		contents := `{"key":"value"}`

		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			require.Equal(t, http.MethodPost, r.Method)
			require.Equal(t, "application/x-www-form-urlencoded", r.Header.Get("Content-Type"))

			err := r.ParseForm()
			require.NoError(t, err)
			require.Equal(t, "jwt-token-123", r.Form.Get("token"))
			require.Equal(t, "task-123-logs.zip", r.Form.Get("filename"))
			require.Equal(t, contents, r.Form.Get("contents"))

			w.WriteHeader(http.StatusOK)
			_, writeErr := w.Write(zipContents)
			require.NoError(t, writeErr)
		}))
		defer server.Close()

		c := api.NewClientWithRoundTrip(func(req *http.Request) (*http.Response, error) {
			return http.DefaultClient.Do(req)
		})

		result, err := c.DownloadLogs(api.LogDownloadRequestResult{
			URL:      server.URL,
			Token:    "jwt-token-123",
			Filename: "task-123-logs.zip",
			Contents: contents,
		})

		require.NoError(t, err)
		require.Equal(t, zipContents, result)
	})

	t.Run("returns error on 4xx response without retry", func(t *testing.T) {
		attemptCount := 0
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			attemptCount++
			w.WriteHeader(http.StatusBadRequest)
			_, err := w.Write([]byte(`{"error": "Bad request"}`))
			require.NoError(t, err)
		}))
		defer server.Close()

		c := api.NewClientWithRoundTrip(func(req *http.Request) (*http.Response, error) {
			return http.DefaultClient.Do(req)
		})

		_, err := c.DownloadLogs(api.LogDownloadRequestResult{
			URL:      server.URL,
			Token:    "token",
			Filename: "logs.log",
		})

		require.Error(t, err)
		require.Contains(t, err.Error(), "Bad request")
		require.Equal(t, 1, attemptCount, "should not retry on 4xx errors")
	})

	t.Run("returns error on request failure after retries", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
		serverURL := server.URL
		server.Close() // Close immediately so connections fail

		c := api.NewClientWithRoundTrip(func(req *http.Request) (*http.Response, error) {
			return http.DefaultClient.Do(req)
		})

		startTime := time.Now()
		// Use 2 seconds for faster test execution
		_, err := c.DownloadLogs(api.LogDownloadRequestResult{
			URL:      serverURL,
			Token:    "token",
			Filename: "logs.log",
		}, 2)

		elapsed := time.Since(startTime)
		require.Error(t, err)
		require.Contains(t, err.Error(), "HTTP request failed")
		require.Contains(t, err.Error(), "failed after")
		require.Contains(t, err.Error(), "attempts")
		require.Greater(t, elapsed, 1*time.Second, "should retry for approximately 2 seconds")
		require.Less(t, elapsed, 4*time.Second, "should not exceed 2 seconds significantly (allowing for backoff delays)")
	})

	t.Run("retries on 5xx errors and succeeds", func(t *testing.T) {
		attemptCount := 0
		logContents := []byte("log data")

		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			attemptCount++
			if attemptCount < 3 {
				w.WriteHeader(http.StatusServiceUnavailable)
				_, _ = w.Write([]byte(`{"error": "Service temporarily unavailable"}`))
				return
			}
			// Third attempt succeeds
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(logContents)
		}))
		defer server.Close()

		c := api.NewClientWithRoundTrip(func(req *http.Request) (*http.Response, error) {
			return http.DefaultClient.Do(req)
		})

		// Use 5 seconds for faster test execution
		result, err := c.DownloadLogs(api.LogDownloadRequestResult{
			URL:      server.URL,
			Token:    "token",
			Filename: "logs.log",
		}, 5)

		require.NoError(t, err)
		require.Equal(t, logContents, result)
		require.Equal(t, 3, attemptCount)
	})

	t.Run("does not retry on 4xx errors", func(t *testing.T) {
		attemptCount := 0

		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			attemptCount++
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error": "Not found"}`))
		}))
		defer server.Close()

		c := api.NewClientWithRoundTrip(func(req *http.Request) (*http.Response, error) {
			return http.DefaultClient.Do(req)
		})

		_, err := c.DownloadLogs(api.LogDownloadRequestResult{
			URL:      server.URL,
			Token:    "token",
			Filename: "logs.log",
		})

		require.Error(t, err)
		require.Contains(t, err.Error(), "Not found")
		require.Equal(t, 1, attemptCount, "should not retry on 404")
	})
}

func TestAPIClient_GetArtifactDownloadRequest(t *testing.T) {
	t.Run("builds the request and parses the response", func(t *testing.T) {
		body := struct {
			URL         string `json:"url"`
			Filename    string `json:"filename"`
			SizeInBytes int64  `json:"size_in_bytes"`
			Kind        string `json:"kind"`
			Key         string `json:"key"`
		}{
			URL:         "https://s3.example.com/artifacts/abc123",
			Filename:    "task-123-my-artifact.tar",
			SizeInBytes: 1024,
			Kind:        "file",
			Key:         "my-artifact",
		}
		bodyBytes, _ := json.Marshal(body)

		roundTrip := func(req *http.Request) (*http.Response, error) {
			require.Equal(t, "/mint/api/artifact_download", req.URL.Path)
			require.Equal(t, "task-123", req.URL.Query().Get("task_id"))
			require.Equal(t, "my-artifact", req.URL.Query().Get("key"))
			require.Equal(t, http.MethodGet, req.Method)
			return &http.Response{
				Status:     "200 OK",
				StatusCode: 200,
				Body:       io.NopCloser(bytes.NewReader(bodyBytes)),
			}, nil
		}

		c := api.NewClientWithRoundTrip(roundTrip)

		result, err := c.GetArtifactDownloadRequest("task-123", "my-artifact")
		require.NoError(t, err)
		require.Equal(t, "https://s3.example.com/artifacts/abc123", result.URL)
		require.Equal(t, "task-123-my-artifact.tar", result.Filename)
		require.Equal(t, int64(1024), result.SizeInBytes)
		require.Equal(t, "file", result.Kind)
		require.Equal(t, "my-artifact", result.Key)
		require.Nil(t, result.Polling)
	})

	t.Run("parses a polling retry hint", func(t *testing.T) {
		backoffMs := 1000
		body := api.ArtifactDownloadRequestResult{
			Polling: &api.PollingResult{Completed: false, BackoffMs: &backoffMs},
		}
		bodyBytes, _ := json.Marshal(body)

		roundTrip := func(req *http.Request) (*http.Response, error) {
			return &http.Response{
				Status:     "200 OK",
				StatusCode: 200,
				Body:       io.NopCloser(bytes.NewReader(bodyBytes)),
			}, nil
		}

		c := api.NewClientWithRoundTrip(roundTrip)

		result, err := c.GetArtifactDownloadRequest("task-123", "my-artifact")
		require.NoError(t, err)
		require.Empty(t, result.URL)
		require.NotNil(t, result.Polling)
		require.False(t, result.Polling.Completed)
		require.Equal(t, 1000, *result.Polling.BackoffMs)
	})

	t.Run("builds the request with directory kind", func(t *testing.T) {
		body := struct {
			URL         string `json:"url"`
			Filename    string `json:"filename"`
			SizeInBytes int64  `json:"size_in_bytes"`
			Kind        string `json:"kind"`
			Key         string `json:"key"`
		}{
			URL:         "https://s3.example.com/artifacts/def456",
			Filename:    "task-456~my-dir.tar",
			SizeInBytes: 4096,
			Kind:        "directory",
			Key:         "my-dir",
		}
		bodyBytes, _ := json.Marshal(body)

		roundTrip := func(req *http.Request) (*http.Response, error) {
			require.Equal(t, "/mint/api/artifact_download", req.URL.Path)
			require.Equal(t, "task-456", req.URL.Query().Get("task_id"))
			require.Equal(t, "my-dir", req.URL.Query().Get("key"))
			require.Equal(t, http.MethodGet, req.Method)
			return &http.Response{
				Status:     "200 OK",
				StatusCode: 200,
				Body:       io.NopCloser(bytes.NewReader(bodyBytes)),
			}, nil
		}

		c := api.NewClientWithRoundTrip(roundTrip)

		result, err := c.GetArtifactDownloadRequest("task-456", "my-dir")
		require.NoError(t, err)
		require.Equal(t, "directory", result.Kind)
	})

	t.Run("handles 404 not found", func(t *testing.T) {
		roundTrip := func(req *http.Request) (*http.Response, error) {
			require.Equal(t, "/mint/api/artifact_download", req.URL.Path)
			require.Equal(t, "task-999", req.URL.Query().Get("task_id"))
			require.Equal(t, "missing", req.URL.Query().Get("key"))
			return &http.Response{
				Status:     "404 Not Found",
				StatusCode: 404,
				Body:       io.NopCloser(bytes.NewReader([]byte(`{"error": "Artifact not found"}`))),
			}, nil
		}

		c := api.NewClientWithRoundTrip(roundTrip)

		_, err := c.GetArtifactDownloadRequest("task-999", "missing")
		require.Error(t, err)
		require.Contains(t, err.Error(), "not found")
	})

	t.Run("handles special characters in artifact key", func(t *testing.T) {
		body := struct {
			URL      string `json:"url"`
			Filename string `json:"filename"`
			Kind     string `json:"kind"`
			Key      string `json:"key"`
		}{
			URL:      "https://example.com/artifact",
			Filename: "file.tar",
			Kind:     "file",
			Key:      "my-artifact-v1.2.3",
		}
		bodyBytes, _ := json.Marshal(body)

		roundTrip := func(req *http.Request) (*http.Response, error) {
			require.Equal(t, "/mint/api/artifact_download", req.URL.Path)
			require.Equal(t, "my-artifact-v1.2.3", req.URL.Query().Get("key"))
			return &http.Response{
				Status:     "200 OK",
				StatusCode: 200,
				Body:       io.NopCloser(bytes.NewReader(bodyBytes)),
			}, nil
		}

		c := api.NewClientWithRoundTrip(roundTrip)

		_, err := c.GetArtifactDownloadRequest("task-123", "my-artifact-v1.2.3")
		require.NoError(t, err)
	})
}

func TestAPIClient_GetArtifactDownloadRequestByTaskKey(t *testing.T) {
	t.Run("sends run_id, task_key, and key as query params", func(t *testing.T) {
		body := struct {
			URL         string `json:"url"`
			Filename    string `json:"filename"`
			SizeInBytes int64  `json:"size_in_bytes"`
			Kind        string `json:"kind"`
			Key         string `json:"key"`
		}{
			URL:         "https://s3.example.com/artifacts/abc123",
			Filename:    "build-task-123-my-artifact.tar",
			SizeInBytes: 1024,
			Kind:        "file",
			Key:         "my-artifact",
		}
		bodyBytes, _ := json.Marshal(body)

		roundTrip := func(req *http.Request) (*http.Response, error) {
			require.Equal(t, "/mint/api/artifact_download", req.URL.Path)
			require.Equal(t, "run-123", req.URL.Query().Get("run_id"))
			require.Equal(t, "build", req.URL.Query().Get("task_key"))
			require.Equal(t, "my-artifact", req.URL.Query().Get("key"))
			require.Equal(t, http.MethodGet, req.Method)
			return &http.Response{
				Status:     "200 OK",
				StatusCode: 200,
				Body:       io.NopCloser(bytes.NewReader(bodyBytes)),
			}, nil
		}

		c := api.NewClientWithRoundTrip(roundTrip)

		result, err := c.GetArtifactDownloadRequestByTaskKey("run-123", "build", "my-artifact")
		require.NoError(t, err)
		require.Equal(t, "https://s3.example.com/artifacts/abc123", result.URL)
		require.Equal(t, "file", result.Kind)
		require.Equal(t, "my-artifact", result.Key)
	})
}

func TestAPIClient_GetAllArtifactDownloadRequests(t *testing.T) {
	t.Run("parses array response", func(t *testing.T) {
		body := []struct {
			URL         string `json:"url"`
			Filename    string `json:"filename"`
			SizeInBytes int64  `json:"size_in_bytes"`
			Kind        string `json:"kind"`
			Key         string `json:"key"`
		}{
			{
				URL:         "https://s3.example.com/artifacts/abc123",
				Filename:    "task-123~artifact-a.tar",
				SizeInBytes: 1024,
				Kind:        "file",
				Key:         "artifact-a",
			},
			{
				URL:         "https://s3.example.com/artifacts/def456",
				Filename:    "task-123~artifact-b.tar",
				SizeInBytes: 2048,
				Kind:        "directory",
				Key:         "artifact-b",
			},
		}
		bodyBytes, _ := json.Marshal(body)

		roundTrip := func(req *http.Request) (*http.Response, error) {
			require.Equal(t, "/mint/api/artifact_downloads", req.URL.Path)
			require.Equal(t, "task-123", req.URL.Query().Get("task_id"))
			require.Equal(t, http.MethodGet, req.Method)
			return &http.Response{
				Status:     "200 OK",
				StatusCode: 200,
				Body:       io.NopCloser(bytes.NewReader(bodyBytes)),
			}, nil
		}

		c := api.NewClientWithRoundTrip(roundTrip)

		results, err := c.GetAllArtifactDownloadRequests("task-123")
		require.NoError(t, err)
		require.Nil(t, results.Polling)
		require.Len(t, results.ArtifactDownloads, 2)
		require.Equal(t, "artifact-a", results.ArtifactDownloads[0].Key)
		require.Equal(t, "file", results.ArtifactDownloads[0].Kind)
		require.Equal(t, "artifact-b", results.ArtifactDownloads[1].Key)
		require.Equal(t, "directory", results.ArtifactDownloads[1].Kind)
	})

	t.Run("handles 404 not found", func(t *testing.T) {
		roundTrip := func(req *http.Request) (*http.Response, error) {
			return &http.Response{
				Status:     "404 Not Found",
				StatusCode: 404,
				Body:       io.NopCloser(bytes.NewReader([]byte(`{"error": "Task not found"}`))),
			}, nil
		}

		c := api.NewClientWithRoundTrip(roundTrip)

		_, err := c.GetAllArtifactDownloadRequests("task-999")
		require.Error(t, err)
		require.Contains(t, err.Error(), "not found")
	})

	t.Run("handles empty array", func(t *testing.T) {
		bodyBytes, _ := json.Marshal([]struct{}{})

		roundTrip := func(req *http.Request) (*http.Response, error) {
			return &http.Response{
				Status:     "200 OK",
				StatusCode: 200,
				Body:       io.NopCloser(bytes.NewReader(bodyBytes)),
			}, nil
		}

		c := api.NewClientWithRoundTrip(roundTrip)

		results, err := c.GetAllArtifactDownloadRequests("task-123")
		require.NoError(t, err)
		require.Empty(t, results.ArtifactDownloads)
	})

	t.Run("parses envelope response with polling hint", func(t *testing.T) {
		backoffMs := 1000
		body := api.ArtifactDownloadsResult{
			ArtifactDownloads: []api.ArtifactDownloadRequestResult{},
			Polling:           &api.PollingResult{Completed: false, BackoffMs: &backoffMs},
		}
		bodyBytes, _ := json.Marshal(body)

		roundTrip := func(req *http.Request) (*http.Response, error) {
			return &http.Response{
				Status:     "200 OK",
				StatusCode: 200,
				Body:       io.NopCloser(bytes.NewReader(bodyBytes)),
			}, nil
		}

		c := api.NewClientWithRoundTrip(roundTrip)

		results, err := c.GetAllArtifactDownloadRequests("task-123")
		require.NoError(t, err)
		require.Empty(t, results.ArtifactDownloads)
		require.NotNil(t, results.Polling)
		require.False(t, results.Polling.Completed)
		require.NotNil(t, results.Polling.BackoffMs)
		require.Equal(t, 1000, *results.Polling.BackoffMs)
	})
}

func TestAPIClient_RunStatus(t *testing.T) {
	t.Run("parses the response when run is in progress", func(t *testing.T) {
		backoffMs := 2000
		body := struct {
			Status  *api.PollingRunStatus `json:"run_status"`
			RunID   string                `json:"run_id"`
			Polling api.PollingResult     `json:"polling"`
		}{
			Status:  &api.PollingRunStatus{Result: ""},
			RunID:   "run-123",
			Polling: api.PollingResult{Completed: false, BackoffMs: &backoffMs},
		}
		bodyBytes, _ := json.Marshal(body)

		roundTrip := func(req *http.Request) (*http.Response, error) {
			require.Equal(t, "/mint/api/results/status", req.URL.Path)
			require.Equal(t, "run-123", req.URL.Query().Get("id"))
			require.Equal(t, "true", req.URL.Query().Get("fail_fast"))
			require.Equal(t, http.MethodGet, req.Method)
			return &http.Response{
				Status:     "200 OK",
				StatusCode: 200,
				Body:       io.NopCloser(bytes.NewReader(bodyBytes)),
			}, nil
		}

		c := api.NewClientWithRoundTrip(roundTrip)

		result, err := c.RunStatus(api.RunStatusConfig{RunID: "run-123", FailFast: true})
		require.NoError(t, err)
		require.NotNil(t, result.Status)
		require.Equal(t, "", result.Status.Result)
		require.Equal(t, "run-123", result.RunID)
		require.False(t, result.Polling.Completed)
		require.NotNil(t, result.Polling.BackoffMs)
		require.Equal(t, 2000, *result.Polling.BackoffMs)
	})

	t.Run("sends fail_fast as false by default", func(t *testing.T) {
		body := struct {
			Status  *api.PollingRunStatus `json:"run_status"`
			Polling api.PollingResult     `json:"polling"`
		}{
			Status:  &api.PollingRunStatus{Result: "succeeded"},
			Polling: api.PollingResult{Completed: true},
		}
		bodyBytes, _ := json.Marshal(body)

		roundTrip := func(req *http.Request) (*http.Response, error) {
			require.Equal(t, "false", req.URL.Query().Get("fail_fast"))
			return &http.Response{
				Status:     "200 OK",
				StatusCode: 200,
				Body:       io.NopCloser(bytes.NewReader(bodyBytes)),
			}, nil
		}

		c := api.NewClientWithRoundTrip(roundTrip)

		_, err := c.RunStatus(api.RunStatusConfig{RunID: "run-123"})
		require.NoError(t, err)
	})

	t.Run("parses the response when run is completed", func(t *testing.T) {
		body := struct {
			Status  *api.PollingRunStatus `json:"run_status"`
			RunID   string                `json:"run_id"`
			Polling api.PollingResult     `json:"polling"`
		}{
			Status:  &api.PollingRunStatus{Result: "succeeded"},
			RunID:   "run-456",
			Polling: api.PollingResult{Completed: true},
		}
		bodyBytes, _ := json.Marshal(body)

		roundTrip := func(req *http.Request) (*http.Response, error) {
			require.Equal(t, "/mint/api/results/status", req.URL.Path)
			require.Equal(t, "run-456", req.URL.Query().Get("id"))
			require.Equal(t, http.MethodGet, req.Method)
			return &http.Response{
				Status:     "200 OK",
				StatusCode: 200,
				Body:       io.NopCloser(bytes.NewReader(bodyBytes)),
			}, nil
		}

		c := api.NewClientWithRoundTrip(roundTrip)

		result, err := c.RunStatus(api.RunStatusConfig{RunID: "run-456"})
		require.NoError(t, err)
		require.NotNil(t, result.Status)
		require.Equal(t, "succeeded", result.Status.Result)
		require.Equal(t, "run-456", result.RunID)
		require.True(t, result.Polling.Completed)
		require.Nil(t, result.Polling.BackoffMs)
	})

	t.Run("parses the response when run is not found", func(t *testing.T) {
		body := struct {
			Status  *api.PollingRunStatus `json:"run_status"`
			Polling api.PollingResult     `json:"polling"`
		}{
			Status:  nil,
			Polling: api.PollingResult{Completed: true},
		}
		bodyBytes, _ := json.Marshal(body)

		roundTrip := func(req *http.Request) (*http.Response, error) {
			return &http.Response{
				Status:     "200 OK",
				StatusCode: 200,
				Body:       io.NopCloser(bytes.NewReader(bodyBytes)),
			}, nil
		}

		c := api.NewClientWithRoundTrip(roundTrip)

		result, err := c.RunStatus(api.RunStatusConfig{RunID: "nonexistent"})
		require.NoError(t, err)
		require.Nil(t, result.Status)
		require.True(t, result.Polling.Completed)
	})
}

func TestAPIClient_RunStatus_AmbiguousDefinitionPath(t *testing.T) {
	t.Run("returns AmbiguousDefinitionPathError when 422 has matching_definition_paths", func(t *testing.T) {
		respBody := `{"error":"multiple definitions found","matching_definition_paths":[".rwx/ci.yml",".rwx/deploy.yml"]}`

		roundTrip := func(req *http.Request) (*http.Response, error) {
			return &http.Response{
				Status:     "422 Unprocessable Entity",
				StatusCode: 422,
				Body:       io.NopCloser(bytes.NewReader([]byte(respBody))),
			}, nil
		}

		c := api.NewClientWithRoundTrip(roundTrip)

		_, err := c.RunStatus(api.RunStatusConfig{BranchName: "main", RepositoryName: "cloud"})
		require.Error(t, err)

		var ambiguousErr *api.AmbiguousDefinitionPathError
		require.ErrorAs(t, err, &ambiguousErr)
		require.Equal(t, "multiple definitions found", ambiguousErr.Message)
		require.Equal(t, []string{".rwx/ci.yml", ".rwx/deploy.yml"}, ambiguousErr.MatchingDefinitionPaths)
	})

	t.Run("falls through to generic error when 422 is not an ambiguous definition path", func(t *testing.T) {
		respBody := `{"error":"something else went wrong"}`

		roundTrip := func(req *http.Request) (*http.Response, error) {
			return &http.Response{
				Status:     "422 Unprocessable Entity",
				StatusCode: 422,
				Body:       io.NopCloser(bytes.NewReader([]byte(respBody))),
			}, nil
		}

		c := api.NewClientWithRoundTrip(roundTrip)

		_, err := c.RunStatus(api.RunStatusConfig{BranchName: "main", RepositoryName: "cloud"})
		require.Error(t, err)
		require.Contains(t, err.Error(), "something else went wrong")

		var ambiguousErr *api.AmbiguousDefinitionPathError
		require.False(t, errors.As(err, &ambiguousErr))
	})

	t.Run("does not attempt ambiguous definition path parsing when RunID is set", func(t *testing.T) {
		respBody := `{"error":"some 422 error"}`

		roundTrip := func(req *http.Request) (*http.Response, error) {
			return &http.Response{
				Status:     "422 Unprocessable Entity",
				StatusCode: 422,
				Body:       io.NopCloser(bytes.NewReader([]byte(respBody))),
			}, nil
		}

		c := api.NewClientWithRoundTrip(roundTrip)

		_, err := c.RunStatus(api.RunStatusConfig{RunID: "run-123"})
		require.Error(t, err)
		require.Contains(t, err.Error(), "some 422 error")

		var ambiguousErr *api.AmbiguousDefinitionPathError
		require.False(t, errors.As(err, &ambiguousErr))
	})
}

func TestAPIClient_GetLogDownloadRequestByTaskKey_AmbiguousTaskKey(t *testing.T) {
	t.Run("returns AmbiguousTaskKeyError when 422 has an error message", func(t *testing.T) {
		respBody := `{"error":"The task key 'build' is ambiguous"}`

		roundTrip := func(req *http.Request) (*http.Response, error) {
			return &http.Response{
				Status:     "422 Unprocessable Entity",
				StatusCode: 422,
				Body:       io.NopCloser(bytes.NewReader([]byte(respBody))),
			}, nil
		}

		c := api.NewClientWithRoundTrip(roundTrip)

		_, err := c.GetLogDownloadRequestByTaskKey("run-123", "build")
		require.Error(t, err)

		var ambiguousErr *api.AmbiguousTaskKeyError
		require.ErrorAs(t, err, &ambiguousErr)
		require.Equal(t, "The task key 'build' is ambiguous", ambiguousErr.Message)
	})

	t.Run("falls through to generic error when 422 has no error message", func(t *testing.T) {
		respBody := `{}`

		roundTrip := func(req *http.Request) (*http.Response, error) {
			return &http.Response{
				Status:     "422 Unprocessable Entity",
				StatusCode: 422,
				Body:       io.NopCloser(bytes.NewReader([]byte(respBody))),
			}, nil
		}

		c := api.NewClientWithRoundTrip(roundTrip)

		_, err := c.GetLogDownloadRequestByTaskKey("run-123", "build")
		require.Error(t, err)
		require.Contains(t, err.Error(), "422 Unprocessable Entity")

		var ambiguousErr *api.AmbiguousTaskKeyError
		require.False(t, errors.As(err, &ambiguousErr))
	})

	t.Run("falls through to generic error when 422 body is not JSON", func(t *testing.T) {
		roundTrip := func(req *http.Request) (*http.Response, error) {
			return &http.Response{
				Status:     "422 Unprocessable Entity",
				StatusCode: 422,
				Body:       io.NopCloser(bytes.NewReader([]byte("not json"))),
			}, nil
		}

		c := api.NewClientWithRoundTrip(roundTrip)

		_, err := c.GetLogDownloadRequestByTaskKey("run-123", "build")
		require.Error(t, err)

		var ambiguousErr *api.AmbiguousTaskKeyError
		require.False(t, errors.As(err, &ambiguousErr))
	})
}

func TestAPIClient_GetAllArtifactDownloadRequestsByTaskKey_AmbiguousTaskKey(t *testing.T) {
	t.Run("returns AmbiguousTaskKeyError when 422 has an error message", func(t *testing.T) {
		respBody := `{"error":"The task key 'build' is ambiguous"}`

		roundTrip := func(req *http.Request) (*http.Response, error) {
			return &http.Response{
				Status:     "422 Unprocessable Entity",
				StatusCode: 422,
				Body:       io.NopCloser(bytes.NewReader([]byte(respBody))),
			}, nil
		}

		c := api.NewClientWithRoundTrip(roundTrip)

		_, err := c.GetAllArtifactDownloadRequestsByTaskKey("run-123", "build")
		require.Error(t, err)

		var ambiguousErr *api.AmbiguousTaskKeyError
		require.ErrorAs(t, err, &ambiguousErr)
		require.Equal(t, "The task key 'build' is ambiguous", ambiguousErr.Message)
	})

	t.Run("falls through to generic error when 422 has no error message", func(t *testing.T) {
		respBody := `{"error":"something unrelated"}`

		roundTrip := func(req *http.Request) (*http.Response, error) {
			return &http.Response{
				Status:     "422 Unprocessable Entity",
				StatusCode: 422,
				Body:       io.NopCloser(bytes.NewReader([]byte(respBody))),
			}, nil
		}

		c := api.NewClientWithRoundTrip(roundTrip)

		_, err := c.GetAllArtifactDownloadRequestsByTaskKey("run-123", "build")
		require.Error(t, err)

		// This endpoint does return AmbiguousTaskKeyError for any 422 with a non-empty error field
		var ambiguousErr *api.AmbiguousTaskKeyError
		require.ErrorAs(t, err, &ambiguousErr)
	})

	t.Run("falls through to generic error when 422 body is empty JSON", func(t *testing.T) {
		respBody := `{}`

		roundTrip := func(req *http.Request) (*http.Response, error) {
			return &http.Response{
				Status:     "422 Unprocessable Entity",
				StatusCode: 422,
				Body:       io.NopCloser(bytes.NewReader([]byte(respBody))),
			}, nil
		}

		c := api.NewClientWithRoundTrip(roundTrip)

		_, err := c.GetAllArtifactDownloadRequestsByTaskKey("run-123", "build")
		require.Error(t, err)
		require.Contains(t, err.Error(), "422 Unprocessable Entity")

		var ambiguousErr *api.AmbiguousTaskKeyError
		require.False(t, errors.As(err, &ambiguousErr))
	})
}

func TestAPIClient_GetArtifactDownloadRequestByTaskKey_AmbiguousTaskKey(t *testing.T) {
	t.Run("returns AmbiguousTaskKeyError when 422 has an error message", func(t *testing.T) {
		respBody := `{"error":"The task key 'build' is ambiguous"}`

		roundTrip := func(req *http.Request) (*http.Response, error) {
			return &http.Response{
				Status:     "422 Unprocessable Entity",
				StatusCode: 422,
				Body:       io.NopCloser(bytes.NewReader([]byte(respBody))),
			}, nil
		}

		c := api.NewClientWithRoundTrip(roundTrip)

		_, err := c.GetArtifactDownloadRequestByTaskKey("run-123", "build", "my-artifact")
		require.Error(t, err)

		var ambiguousErr *api.AmbiguousTaskKeyError
		require.ErrorAs(t, err, &ambiguousErr)
		require.Equal(t, "The task key 'build' is ambiguous", ambiguousErr.Message)
	})

	t.Run("falls through to generic error when 422 has no error message", func(t *testing.T) {
		respBody := `{}`

		roundTrip := func(req *http.Request) (*http.Response, error) {
			return &http.Response{
				Status:     "422 Unprocessable Entity",
				StatusCode: 422,
				Body:       io.NopCloser(bytes.NewReader([]byte(respBody))),
			}, nil
		}

		c := api.NewClientWithRoundTrip(roundTrip)

		_, err := c.GetArtifactDownloadRequestByTaskKey("run-123", "build", "my-artifact")
		require.Error(t, err)
		require.Contains(t, err.Error(), "422 Unprocessable Entity")

		var ambiguousErr *api.AmbiguousTaskKeyError
		require.False(t, errors.As(err, &ambiguousErr))
	})
}

func TestAPIClient_GetSandboxConnectionInfo(t *testing.T) {
	t.Run("returns connection info when sandbox is ready", func(t *testing.T) {
		backoffMs := 1000
		body := struct {
			Sandboxable    bool              `json:"sandboxable"`
			Address        string            `json:"address"`
			PublicHostKey  string            `json:"public_host_key"`
			PrivateUserKey string            `json:"private_user_key"`
			Polling        api.PollingResult `json:"polling"`
		}{
			Sandboxable:    true,
			Address:        "192.168.1.1:22",
			PublicHostKey:  "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5...",
			PrivateUserKey: "-----BEGIN OPENSSH PRIVATE KEY-----...",
			Polling:        api.PollingResult{Completed: false, BackoffMs: &backoffMs},
		}
		bodyBytes, _ := json.Marshal(body)

		roundTrip := func(req *http.Request) (*http.Response, error) {
			require.Equal(t, "/mint/api/sandbox_connection_info", req.URL.Path)
			require.Equal(t, "run-123", req.URL.Query().Get("sandbox_key"))
			require.Equal(t, http.MethodGet, req.Method)
			return &http.Response{
				Status:     "200 OK",
				StatusCode: 200,
				Body:       io.NopCloser(bytes.NewReader(bodyBytes)),
			}, nil
		}

		c := api.NewClientWithRoundTrip(roundTrip)

		result, err := c.GetSandboxConnectionInfo("run-123", "")
		require.NoError(t, err)
		require.True(t, result.Sandboxable)
		require.Equal(t, "192.168.1.1:22", result.Address)
		require.Equal(t, "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5...", result.PublicHostKey)
		require.Equal(t, "-----BEGIN OPENSSH PRIVATE KEY-----...", result.PrivateUserKey)
		require.False(t, result.Polling.Completed)
	})

	t.Run("returns connection info when sandbox is not ready yet", func(t *testing.T) {
		backoffMs := 2000
		body := struct {
			Sandboxable bool              `json:"sandboxable"`
			Polling     api.PollingResult `json:"polling"`
		}{
			Sandboxable: false,
			Polling:     api.PollingResult{Completed: false, BackoffMs: &backoffMs},
		}
		bodyBytes, _ := json.Marshal(body)

		roundTrip := func(req *http.Request) (*http.Response, error) {
			return &http.Response{
				Status:     "200 OK",
				StatusCode: 200,
				Body:       io.NopCloser(bytes.NewReader(bodyBytes)),
			}, nil
		}

		c := api.NewClientWithRoundTrip(roundTrip)

		result, err := c.GetSandboxConnectionInfo("run-456", "")
		require.NoError(t, err)
		require.False(t, result.Sandboxable)
		require.NotNil(t, result.Polling.BackoffMs)
		require.Equal(t, 2000, *result.Polling.BackoffMs)
	})

	t.Run("returns error on 404", func(t *testing.T) {
		roundTrip := func(req *http.Request) (*http.Response, error) {
			return &http.Response{
				Status:     "404 Not Found",
				StatusCode: 404,
				Body:       io.NopCloser(bytes.NewReader([]byte(`{"error": "Run not found"}`))),
			}, nil
		}

		c := api.NewClientWithRoundTrip(roundTrip)

		_, err := c.GetSandboxConnectionInfo("nonexistent", "")
		require.Error(t, err)
	})

	t.Run("returns error on 410 gone", func(t *testing.T) {
		roundTrip := func(req *http.Request) (*http.Response, error) {
			return &http.Response{
				Status:     "410 Gone",
				StatusCode: 410,
				Body:       io.NopCloser(bytes.NewReader([]byte(`{"error": "Run has ended"}`))),
			}, nil
		}

		c := api.NewClientWithRoundTrip(roundTrip)

		_, err := c.GetSandboxConnectionInfo("ended-run", "")
		require.Error(t, err)
	})

	t.Run("returns error when runID is empty", func(t *testing.T) {
		c := api.NewClientWithRoundTrip(func(req *http.Request) (*http.Response, error) {
			t.Fatal("should not make request")
			return nil, nil
		})

		_, err := c.GetSandboxConnectionInfo("", "")
		require.Error(t, err)
		require.Contains(t, err.Error(), "missing runID")
	})

	t.Run("sets Authorization header when scoped token is provided", func(t *testing.T) {
		backoffMs := 1000
		body := struct {
			Sandboxable bool              `json:"sandboxable"`
			Polling     api.PollingResult `json:"polling"`
		}{
			Sandboxable: true,
			Polling:     api.PollingResult{Completed: false, BackoffMs: &backoffMs},
		}
		bodyBytes, _ := json.Marshal(body)

		roundTrip := func(req *http.Request) (*http.Response, error) {
			require.Equal(t, "/mint/api/sandbox_connection_info", req.URL.Path)
			require.Equal(t, "run-123", req.URL.Query().Get("sandbox_key"))
			require.Equal(t, "Bearer scoped-token-abc", req.Header.Get("Authorization"))
			return &http.Response{
				Status:     "200 OK",
				StatusCode: 200,
				Body:       io.NopCloser(bytes.NewReader(bodyBytes)),
			}, nil
		}

		c := api.NewClientWithRoundTrip(roundTrip)

		result, err := c.GetSandboxConnectionInfo("run-123", "scoped-token-abc")
		require.NoError(t, err)
		require.True(t, result.Sandboxable)
	})
}

func TestAPIClient_GetDebugConnectionInfo(t *testing.T) {
	t.Run("selects a debug session and returns its SSH username", func(t *testing.T) {
		roundTrip := func(req *http.Request) (*http.Response, error) {
			require.Equal(t, "/mint/api/debug_connection_info", req.URL.Path)
			require.Equal(t, "task-123", req.URL.Query().Get("debug_key"))
			require.Equal(t, "shell", req.URL.Query().Get("session"))
			return &http.Response{
				Status:     "200 OK",
				StatusCode: http.StatusOK,
				Body: io.NopCloser(strings.NewReader(`{
					"debuggable": true,
					"address": "192.168.1.1:22",
					"public_host_key": "public-key",
					"private_user_key": "private-key",
					"username": "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
				}`)),
			}, nil
		}

		c := api.NewClientWithRoundTrip(roundTrip)

		result, err := c.GetDebugConnectionInfo(api.GetDebugConnectionInfoConfig{
			DebugKey: "task-123",
			Session:  "shell",
		})
		require.NoError(t, err)
		require.Equal(t, "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", result.Username)
	})

	t.Run("returns every session when selection is required", func(t *testing.T) {
		roundTrip := func(req *http.Request) (*http.Response, error) {
			return &http.Response{
				Status:     "422 Unprocessable Entity",
				StatusCode: http.StatusUnprocessableEntity,
				Body: io.NopCloser(strings.NewReader(`{
					"error": "selection_required",
					"debug_sessions": [
						{"id": "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", "name": "shell", "status": "connectable"},
						{"id": "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb", "name": null, "status": "connectable"}
					]
				}`)),
			}, nil
		}

		c := api.NewClientWithRoundTrip(roundTrip)

		_, err := c.GetDebugConnectionInfo(api.GetDebugConnectionInfoConfig{DebugKey: "task-123"})
		var selectionErr *api.DebugSessionSelectionError
		require.ErrorAs(t, err, &selectionErr)
		require.ErrorIs(t, err, internalErrors.ErrBadRequest)
		require.Equal(t, []api.DebugSessionSummary{
			{ID: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", Name: "shell", Status: "connectable"},
			{ID: "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb", Status: "connectable"},
		}, selectionErr.DebugSessions)
	})

	t.Run("returns the session lifecycle when it is not connectable", func(t *testing.T) {
		roundTrip := func(req *http.Request) (*http.Response, error) {
			return &http.Response{
				Status:     "422 Unprocessable Entity",
				StatusCode: http.StatusUnprocessableEntity,
				Body: io.NopCloser(strings.NewReader(`{
					"error": "debug_session_not_connectable",
					"debug_session": {
						"id": "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
						"name": "shell",
						"status": "starting"
					}
				}`)),
			}, nil
		}

		c := api.NewClientWithRoundTrip(roundTrip)

		_, err := c.GetDebugConnectionInfo(api.GetDebugConnectionInfoConfig{
			DebugKey: "task-123",
			Session:  "shell",
		})
		var notConnectableErr *api.DebugSessionNotConnectableError
		require.ErrorAs(t, err, &notConnectableErr)
		require.ErrorIs(t, err, internalErrors.ErrBadRequest)
		require.Equal(t, api.DebugSessionSummary{
			ID:     "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
			Name:   "shell",
			Status: "starting",
		}, notConnectableErr.DebugSession)
	})

	t.Run("requires a task key when selecting a session", func(t *testing.T) {
		roundTrip := func(req *http.Request) (*http.Response, error) {
			return &http.Response{
				Status:     "400 Bad Request",
				StatusCode: http.StatusBadRequest,
				Body:       io.NopCloser(strings.NewReader(`{"error":"session_requires_task"}`)),
			}, nil
		}

		c := api.NewClientWithRoundTrip(roundTrip)

		_, err := c.GetDebugConnectionInfo(api.GetDebugConnectionInfoConfig{
			DebugKey: "run-123",
			Session:  "shell",
		})
		var requiresTaskErr *api.DebugSessionRequiresTaskError
		require.ErrorAs(t, err, &requiresTaskErr)
		require.ErrorIs(t, err, internalErrors.ErrBadRequest)
		require.EqualError(t, err, "--session requires a task ID or task URL")
	})

	t.Run("reports a missing session selector", func(t *testing.T) {
		roundTrip := func(req *http.Request) (*http.Response, error) {
			return &http.Response{
				Status:     "404 Not Found",
				StatusCode: http.StatusNotFound,
				Body:       io.NopCloser(strings.NewReader(`{"error":"debug_session_not_found"}`)),
			}, nil
		}

		c := api.NewClientWithRoundTrip(roundTrip)

		_, err := c.GetDebugConnectionInfo(api.GetDebugConnectionInfoConfig{
			DebugKey: "task-123",
			Session:  "missing",
		})
		var notFoundErr *api.DebugSessionNotFoundError
		require.ErrorAs(t, err, &notFoundErr)
		require.ErrorIs(t, err, internalErrors.ErrNotFound)
		require.Equal(t, "missing", notFoundErr.Selector)
		require.EqualError(t, err, `debug session "missing" was not found`)
	})

	t.Run("preserves an unknown unprocessable error", func(t *testing.T) {
		roundTrip := func(req *http.Request) (*http.Response, error) {
			return &http.Response{
				Status:     "422 Unprocessable Entity",
				StatusCode: http.StatusUnprocessableEntity,
				Body:       io.NopCloser(strings.NewReader(`{"error":"future_session_error"}`)),
			}, nil
		}

		c := api.NewClientWithRoundTrip(roundTrip)

		_, err := c.GetDebugConnectionInfo(api.GetDebugConnectionInfoConfig{DebugKey: "task-123"})
		require.EqualError(t, err, "future_session_error")
		require.ErrorIs(t, err, internalErrors.ErrBadRequest)
	})

	t.Run("classifies forbidden and unexpected server errors", func(t *testing.T) {
		tests := []struct {
			name       string
			status     string
			statusCode int
			body       string
			sentinel   error
		}{
			{
				name:       "forbidden",
				status:     "403 Forbidden",
				statusCode: http.StatusForbidden,
				body:       `{}`,
				sentinel:   internalErrors.ErrUnauthenticated,
			},
			{
				name:       "unexpected server error",
				status:     "500 Internal Server Error",
				statusCode: http.StatusInternalServerError,
				body:       `{"error":"unexpected_error"}`,
				sentinel:   internalErrors.ErrInternalServerError,
			},
		}

		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				c := api.NewClientWithRoundTrip(func(req *http.Request) (*http.Response, error) {
					return &http.Response{
						Status:     tt.status,
						StatusCode: tt.statusCode,
						Body:       io.NopCloser(strings.NewReader(tt.body)),
					}, nil
				})

				_, err := c.GetDebugConnectionInfo(api.GetDebugConnectionInfoConfig{DebugKey: "task-123"})
				require.ErrorIs(t, err, tt.sentinel)
			})
		}
	})

	t.Run("preserves invalid and ended run messages", func(t *testing.T) {
		tests := []struct {
			name       string
			status     string
			statusCode int
			message    string
			sentinel   error
		}{
			{
				name:       "invalid debug key",
				status:     "400 Bad Request",
				statusCode: http.StatusBadRequest,
				message:    "We could not find a run or task with ID `missing`.",
				sentinel:   internalErrors.ErrBadRequest,
			},
			{
				name:       "ended run",
				status:     "410 Gone",
				statusCode: http.StatusGone,
				message:    "This run or task is no longer debuggable.",
				sentinel:   internalErrors.ErrGone,
			},
		}

		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				c := api.NewClientWithRoundTrip(func(req *http.Request) (*http.Response, error) {
					body, err := json.Marshal(api.DebugConnectionInfoError{Error: tt.message})
					require.NoError(t, err)
					return &http.Response{
						Status:     tt.status,
						StatusCode: tt.statusCode,
						Body:       io.NopCloser(bytes.NewReader(body)),
					}, nil
				})

				_, err := c.GetDebugConnectionInfo(api.GetDebugConnectionInfoConfig{DebugKey: "missing"})
				require.EqualError(t, err, tt.message)
				require.ErrorIs(t, err, tt.sentinel)
			})
		}
	})
}

func TestAPIClient_CreateSandboxToken(t *testing.T) {
	t.Run("creates a sandbox token successfully", func(t *testing.T) {
		body := struct {
			Token     string `json:"token"`
			ExpiresAt string `json:"expires_at"`
			RunID     string `json:"run_id"`
		}{
			Token:     "scoped-token-xyz",
			ExpiresAt: "2024-12-31T23:59:59Z",
			RunID:     "run-123",
		}
		bodyBytes, _ := json.Marshal(body)

		roundTrip := func(req *http.Request) (*http.Response, error) {
			require.Equal(t, "/mint/api/sandbox_tokens", req.URL.Path)
			require.Equal(t, http.MethodPost, req.Method)
			require.Equal(t, "application/json", req.Header.Get("Content-Type"))

			// Verify request body
			var reqBody api.CreateSandboxTokenConfig
			err := json.NewDecoder(req.Body).Decode(&reqBody)
			require.NoError(t, err)
			require.Equal(t, "run-123", reqBody.RunID)

			return &http.Response{
				Status:     "201 Created",
				StatusCode: 201,
				Body:       io.NopCloser(bytes.NewReader(bodyBytes)),
			}, nil
		}

		c := api.NewClientWithRoundTrip(roundTrip)

		result, err := c.CreateSandboxToken(api.CreateSandboxTokenConfig{
			RunID: "run-123",
		})
		require.NoError(t, err)
		require.Equal(t, "scoped-token-xyz", result.Token)
		require.Equal(t, "2024-12-31T23:59:59Z", result.ExpiresAt)
		require.Equal(t, "run-123", result.RunID)
	})

	t.Run("returns error on failure", func(t *testing.T) {
		roundTrip := func(req *http.Request) (*http.Response, error) {
			return &http.Response{
				Status:     "403 Forbidden",
				StatusCode: 403,
				Body:       io.NopCloser(bytes.NewReader([]byte(`{"error": "Not authorized to create token for this run"}`))),
			}, nil
		}

		c := api.NewClientWithRoundTrip(roundTrip)

		_, err := c.CreateSandboxToken(api.CreateSandboxTokenConfig{
			RunID: "run-123",
		})
		require.Error(t, err)
		require.Contains(t, err.Error(), "Not authorized")
	})
}

func TestAPIClient_GetRunDetails(t *testing.T) {
	t.Run("requests the RESTful results path with the id in the path", func(t *testing.T) {
		roundTrip := func(req *http.Request) (*http.Response, error) {
			require.Equal(t, "/mint/api/results/run-123", req.URL.Path)
			require.Empty(t, req.URL.RawQuery)
			require.Equal(t, http.MethodGet, req.Method)
			return &http.Response{
				Status:     "200 OK",
				StatusCode: 200,
				Body:       io.NopCloser(bytes.NewReader([]byte(`{"run":{}}`))),
			}, nil
		}

		c := api.NewClientWithRoundTrip(roundTrip)

		_, err := c.GetRunDetails(api.RunDetailsConfig{RunID: "run-123"})
		require.NoError(t, err)
	})

	t.Run("scopes to a task via the task_key query param on the run path", func(t *testing.T) {
		roundTrip := func(req *http.Request) (*http.Response, error) {
			require.Equal(t, "/mint/api/results/run-123", req.URL.Path)
			require.Equal(t, "build", req.URL.Query().Get("task_key"))
			require.Empty(t, req.URL.Query().Get("run_id"))
			require.Empty(t, req.URL.Query().Get("id"))
			return &http.Response{
				Status:     "200 OK",
				StatusCode: 200,
				Body:       io.NopCloser(bytes.NewReader([]byte(`{"run":{}}`))),
			}, nil
		}

		c := api.NewClientWithRoundTrip(roundTrip)

		_, err := c.GetRunDetails(api.RunDetailsConfig{RunID: "run-123", TaskKey: "build"})
		require.NoError(t, err)
	})
}

func TestAPIClient_GetRunPrompt(t *testing.T) {
	t.Run("builds the request and returns the prompt text", func(t *testing.T) {
		roundTrip := func(req *http.Request) (*http.Response, error) {
			require.Equal(t, "/mint/api/results/prompt", req.URL.Path)
			require.Equal(t, "run-123", req.URL.Query().Get("id"))
			require.Equal(t, http.MethodGet, req.Method)
			require.Equal(t, "text/plain", req.Header.Get("Accept"))
			return &http.Response{
				Status:     "200 OK",
				StatusCode: 200,
				Body:       io.NopCloser(bytes.NewReader([]byte("some prompt text"))),
			}, nil
		}

		c := api.NewClientWithRoundTrip(roundTrip)

		result, err := c.GetRunPrompt("run-123")
		require.NoError(t, err)
		require.NotEmpty(t, result)
	})

	t.Run("handles 404 not found", func(t *testing.T) {
		roundTrip := func(req *http.Request) (*http.Response, error) {
			return &http.Response{
				Status:     "404 Not Found",
				StatusCode: 404,
				Body:       io.NopCloser(bytes.NewReader([]byte(`{"error": "Run not found"}`))),
			}, nil
		}

		c := api.NewClientWithRoundTrip(roundTrip)

		_, err := c.GetRunPrompt("nonexistent")
		require.Error(t, err)
		require.Contains(t, err.Error(), "not found")
	})
}

func TestAPIClient_PromptRequests(t *testing.T) {
	for _, endpoint := range []string{"run", "task key"} {
		t.Run(endpoint, func(t *testing.T) {
			for _, tc := range []struct {
				name string
				text string
			}{
				{name: "full server prompt", text: "# Failed task:\n\nYou can pull the logs for this task using `rwx logs <task-id>` and see available artifacts using `rwx artifacts list <task-id>`\n\n- tests (task-id: task-123) (has artifacts)\n\nFor more documentation on the RWX CLI, see `rwx --help`\n"},
				{name: "empty prompt"},
			} {
				t.Run(tc.name, func(t *testing.T) {
					client := api.NewClientWithRoundTrip(func(req *http.Request) (*http.Response, error) {
						require.Equal(t, http.MethodGet, req.Method)
						require.Equal(t, "/mint/api/results/prompt", req.URL.Path)
						require.Equal(t, "text/plain", req.Header.Get("Accept"))
						require.Equal(t, "cli", req.Header.Get("X-RWX-Prompt-Presentation"))
						if endpoint == "task key" {
							require.Equal(t, "run-123", req.URL.Query().Get("run_id"))
							require.Equal(t, "ci.tests", req.URL.Query().Get("task_key"))
						} else {
							require.Equal(t, "run-123", req.URL.Query().Get("id"))
						}
						return &http.Response{
							StatusCode: http.StatusOK,
							Body:       io.NopCloser(strings.NewReader(tc.text)),
						}, nil
					})

					var text string
					var err error
					if endpoint == "run" {
						text, err = client.GetRunPrompt("run-123")
					} else {
						text, err = client.GetRunPromptByTaskKey("run-123", "ci.tests")
					}
					require.NoError(t, err)
					require.Equal(t, tc.text, text)
				})
			}
		})
	}
}

func TestAPIClient_DownloadArtifact(t *testing.T) {
	t.Run("makes GET request to presigned URL", func(t *testing.T) {
		artifactContents := []byte("artifact binary data")

		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			require.Equal(t, http.MethodGet, r.Method)
			require.Equal(t, "application/octet-stream", r.Header.Get("Accept"))

			w.WriteHeader(http.StatusOK)
			_, writeErr := w.Write(artifactContents)
			require.NoError(t, writeErr)
		}))
		defer server.Close()

		c := api.NewClientWithRoundTrip(func(req *http.Request) (*http.Response, error) {
			return http.DefaultClient.Do(req)
		})

		result, err := c.DownloadArtifact(api.ArtifactDownloadRequestResult{
			URL:      server.URL,
			Filename: "artifact.tar",
			Kind:     "file",
			Key:      "my-artifact",
		})

		require.NoError(t, err)
		require.Equal(t, artifactContents, result)
	})

	t.Run("returns error on 4xx response", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusForbidden)
			_, err := w.Write([]byte(`<?xml version="1.0"?><Error><Code>AccessDenied</Code></Error>`))
			require.NoError(t, err)
		}))
		defer server.Close()

		c := api.NewClientWithRoundTrip(func(req *http.Request) (*http.Response, error) {
			return http.DefaultClient.Do(req)
		})

		_, err := c.DownloadArtifact(api.ArtifactDownloadRequestResult{
			URL:      server.URL,
			Filename: "artifact.tar",
			Kind:     "file",
			Key:      "my-artifact",
		})

		require.Error(t, err)
		require.Contains(t, err.Error(), "Unable to download artifact")
	})

	t.Run("returns error on 404 from S3", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusNotFound)
			_, err := w.Write([]byte(`<?xml version="1.0"?><Error><Code>NoSuchKey</Code><Message>The specified key does not exist.</Message></Error>`))
			require.NoError(t, err)
		}))
		defer server.Close()

		c := api.NewClientWithRoundTrip(func(req *http.Request) (*http.Response, error) {
			return http.DefaultClient.Do(req)
		})

		_, err := c.DownloadArtifact(api.ArtifactDownloadRequestResult{
			URL:      server.URL,
			Filename: "artifact.tar",
			Kind:     "file",
			Key:      "my-artifact",
		})

		require.Error(t, err)
		require.Contains(t, err.Error(), "404")
	})

	t.Run("returns error on 403 errors", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`<?xml version="1.0"?><Error><Code>AccessDenied</Code></Error>`))
		}))
		defer server.Close()

		c := api.NewClientWithRoundTrip(func(req *http.Request) (*http.Response, error) {
			return http.DefaultClient.Do(req)
		})

		_, err := c.DownloadArtifact(api.ArtifactDownloadRequestResult{
			URL:      server.URL,
			Filename: "artifact.tar",
			Kind:     "file",
			Key:      "my-artifact",
		})

		require.Error(t, err)
		require.Contains(t, err.Error(), "Unable to download artifact")
	})

	t.Run("handles large artifact download", func(t *testing.T) {
		// Create a 1MB artifact
		largeContent := make([]byte, 1024*1024)
		for i := range largeContent {
			largeContent[i] = byte(i % 256)
		}

		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusOK)
			_, writeErr := w.Write(largeContent)
			require.NoError(t, writeErr)
		}))
		defer server.Close()

		c := api.NewClientWithRoundTrip(func(req *http.Request) (*http.Response, error) {
			return http.DefaultClient.Do(req)
		})

		result, err := c.DownloadArtifact(api.ArtifactDownloadRequestResult{
			URL:      server.URL,
			Filename: "large-artifact.tar",
			Kind:     "directory",
			Key:      "large-artifact",
		})

		require.NoError(t, err)
		require.Equal(t, largeContent, result)
		require.Equal(t, 1024*1024, len(result))
	})
}

func TestAPIClient_VaultOidcTokens(t *testing.T) {
	tokenJSON := `{"id":"token-1","vault":{"id":"vault-1","name":"deploys"},"name":"aws","audience":"sts.amazonaws.com","subject":"org:acme:vault:deploys","expression":"${{ vaults.deploys.oidc.aws }}","documentation_url":"https://www.rwx.com/docs/oidc-aws"}`

	t.Run("creates using the compatible name-based route", func(t *testing.T) {
		client := api.NewClientWithRoundTrip(func(req *http.Request) (*http.Response, error) {
			require.Equal(t, http.MethodPost, req.Method)
			require.Equal(t, "/mint/api/vaults/oidc_tokens", req.URL.Path)
			body, err := io.ReadAll(req.Body)
			require.NoError(t, err)
			require.JSONEq(t, `{"vault_name":"deploys","provider":"aws"}`, string(body))
			return &http.Response{Status: "201 Created", StatusCode: http.StatusCreated, Body: io.NopCloser(strings.NewReader(tokenJSON))}, nil
		})

		result, err := client.CreateVaultOidcToken(api.CreateVaultOidcTokenConfig{VaultSelector: api.VaultSelector{VaultName: "deploys"}, Provider: "aws"})
		require.NoError(t, err)
		require.Equal(t, "token-1", result.ID)
		require.Equal(t, "vault-1", result.Vault.ID)
		require.Equal(t, "aws", result.Name)
	})

	t.Run("lists complete token state", func(t *testing.T) {
		client := api.NewClientWithRoundTrip(func(req *http.Request) (*http.Response, error) {
			require.Equal(t, http.MethodGet, req.Method)
			require.Equal(t, "/mint/api/vaults/vault-1/oidc_tokens", req.URL.Path)
			return &http.Response{Status: "200 OK", StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{"oidc_tokens":[` + tokenJSON + `]}`))}, nil
		})

		result, err := client.ListVaultOidcTokens(api.ListVaultOidcTokensConfig{VaultID: "vault-1"})
		require.NoError(t, err)
		require.Len(t, result.OidcTokens, 1)
		require.Equal(t, "${{ vaults.deploys.oidc.aws }}", result.OidcTokens[0].Expression)
	})

	t.Run("shows by IDs", func(t *testing.T) {
		client := api.NewClientWithRoundTrip(func(req *http.Request) (*http.Response, error) {
			require.Equal(t, http.MethodGet, req.Method)
			require.Equal(t, "/mint/api/vaults/vault-1/oidc_tokens/token-1", req.URL.Path)
			return &http.Response{Status: "200 OK", StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(tokenJSON))}, nil
		})

		result, err := client.ShowVaultOidcToken(api.ShowVaultOidcTokenConfig{VaultID: "vault-1", TokenID: "token-1"})
		require.NoError(t, err)
		require.Equal(t, "sts.amazonaws.com", result.Audience)
		require.Equal(t, "org:acme:vault:deploys", result.Subject)
	})

	t.Run("updates only supplied fields", func(t *testing.T) {
		client := api.NewClientWithRoundTrip(func(req *http.Request) (*http.Response, error) {
			require.Equal(t, http.MethodPatch, req.Method)
			require.Equal(t, "/mint/api/vaults/vault-1/oidc_tokens/token-1", req.URL.Path)
			require.Equal(t, "application/json", req.Header.Get("Content-Type"))
			body, err := io.ReadAll(req.Body)
			require.NoError(t, err)
			require.JSONEq(t, `{"name":"production"}`, string(body))
			return &http.Response{Status: "200 OK", StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(tokenJSON))}, nil
		})

		_, err := client.UpdateVaultOidcToken(api.UpdateVaultOidcTokenConfig{VaultID: "vault-1", TokenID: "token-1", Name: "production"})
		require.NoError(t, err)
	})

	t.Run("deletes by IDs", func(t *testing.T) {
		client := api.NewClientWithRoundTrip(func(req *http.Request) (*http.Response, error) {
			require.Equal(t, http.MethodDelete, req.Method)
			require.Equal(t, "/mint/api/vaults/vault-1/oidc_tokens/token-1", req.URL.Path)
			return &http.Response{Status: "200 OK", StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{}`))}, nil
		})

		_, err := client.DeleteVaultOidcToken(api.DeleteVaultOidcTokenConfig{VaultID: "vault-1", TokenID: "token-1"})
		require.NoError(t, err)
	})

	for _, tc := range []struct {
		name       string
		statusCode int
		status     string
		body       string
		want       string
	}{
		{name: "validation", statusCode: http.StatusUnprocessableEntity, status: "422 Unprocessable Content", body: `{"errors":["audience is required"]}`, want: "audience is required"},
		{name: "conflict", statusCode: http.StatusConflict, status: "409 Conflict", body: `{"errors":["Name must be unique"]}`, want: "Name must be unique"},
		{name: "permission", statusCode: http.StatusForbidden, status: "403 Forbidden", body: `{"error_messages":[{"message":"The vault:manage permission is required"}]}`, want: "vault:manage permission is required"},
		{name: "not found", statusCode: http.StatusNotFound, status: "404 Not Found", body: `{}`, want: "Unable to call RWX API - 404 Not Found"},
	} {
		t.Run("surfaces "+tc.name+" errors", func(t *testing.T) {
			client := api.NewClientWithRoundTrip(func(req *http.Request) (*http.Response, error) {
				return &http.Response{Status: tc.status, StatusCode: tc.statusCode, Body: io.NopCloser(strings.NewReader(tc.body))}, nil
			})
			_, err := client.UpdateVaultOidcToken(api.UpdateVaultOidcTokenConfig{VaultID: "vault-1", TokenID: "token-1", Name: "production"})
			require.ErrorContains(t, err, tc.want)
		})
	}
}

func TestAPIClient_VaultRepositoryPermissionLifecycle(t *testing.T) {
	permissionJSON := `{"id":"permission-1","vault":{"id":"vault-1","name":"deploys"},"repository_slug":"rwx-cloud/cloud","branch_pattern":"main"}`

	t.Run("lists permissions by vault ID", func(t *testing.T) {
		client := api.NewClientWithRoundTrip(func(req *http.Request) (*http.Response, error) {
			require.Equal(t, http.MethodGet, req.Method)
			require.Equal(t, "/mint/api/vaults/vault-1/repository_permissions", req.URL.Path)
			return &http.Response{Status: "200 OK", StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{"repository_permissions":[` + permissionJSON + `]}`))}, nil
		})

		result, err := client.ListVaultRepositoryPermissions(api.ListVaultRepositoryPermissionsConfig{VaultID: "vault-1"})
		require.NoError(t, err)
		require.Equal(t, "permission-1", result.RepositoryPermissions[0].ID)
		require.Equal(t, "vault-1", result.RepositoryPermissions[0].Vault.ID)
		require.Equal(t, "rwx-cloud/cloud", result.RepositoryPermissions[0].RepositorySlug)
		require.Equal(t, "main", result.RepositoryPermissions[0].BranchPattern)
	})

	t.Run("creates a permission", func(t *testing.T) {
		client := api.NewClientWithRoundTrip(func(req *http.Request) (*http.Response, error) {
			require.Equal(t, http.MethodPost, req.Method)
			require.Equal(t, "/mint/api/vaults/vault-1/repository_permissions", req.URL.Path)
			require.Equal(t, "application/json", req.Header.Get("Content-Type"))
			body, err := io.ReadAll(req.Body)
			require.NoError(t, err)
			require.JSONEq(t, `{"repository_slug":"rwx-cloud/cloud","branch_pattern":"main"}`, string(body))
			return &http.Response{Status: "201 Created", StatusCode: http.StatusCreated, Body: io.NopCloser(strings.NewReader(permissionJSON))}, nil
		})

		result, err := client.CreateVaultRepositoryPermission(api.CreateVaultRepositoryPermissionConfig{
			VaultID: "vault-1", RepositorySlug: "rwx-cloud/cloud", BranchPattern: "main",
		})
		require.NoError(t, err)
		require.Equal(t, "permission-1", result.ID)
	})

	t.Run("deletes a permission by stable ID", func(t *testing.T) {
		client := api.NewClientWithRoundTrip(func(req *http.Request) (*http.Response, error) {
			require.Equal(t, http.MethodDelete, req.Method)
			require.Equal(t, "/mint/api/vaults/vault-1/repository_permissions/permission-1", req.URL.Path)
			return &http.Response{Status: "204 No Content", StatusCode: http.StatusNoContent, Body: io.NopCloser(strings.NewReader(""))}, nil
		})

		_, err := client.DeleteVaultRepositoryPermission(api.DeleteVaultRepositoryPermissionConfig{VaultID: "vault-1", PermissionID: "permission-1"})
		require.NoError(t, err)
	})

	for _, tc := range []struct {
		name       string
		statusCode int
		status     string
		body       string
		want       string
	}{
		{name: "validation", statusCode: http.StatusUnprocessableEntity, status: "422 Unprocessable Content", body: `{"errors":["Branch pattern must be provided"]}`, want: "Branch pattern must be provided"},
		{name: "conflict", statusCode: http.StatusConflict, status: "409 Conflict", body: `{"errors":["Repository slug and branch pattern must be unique"]}`, want: "must be unique"},
		{name: "permission", statusCode: http.StatusForbidden, status: "403 Forbidden", body: `{"error_messages":[{"message":"The vault:manage permission is required"}]}`, want: "vault:manage permission is required"},
		{name: "not found", statusCode: http.StatusNotFound, status: "404 Not Found", body: `{}`, want: "Unable to call RWX API - 404 Not Found"},
	} {
		t.Run("surfaces "+tc.name+" errors", func(t *testing.T) {
			client := api.NewClientWithRoundTrip(func(req *http.Request) (*http.Response, error) {
				return &http.Response{Status: tc.status, StatusCode: tc.statusCode, Body: io.NopCloser(strings.NewReader(tc.body))}, nil
			})
			_, err := client.CreateVaultRepositoryPermission(api.CreateVaultRepositoryPermissionConfig{
				VaultID: "vault-1", RepositorySlug: "rwx-cloud/cloud", BranchPattern: "main",
			})
			require.ErrorContains(t, err, tc.want)
		})
	}
}

func TestAPIClient_VaultAccessGrantLifecycle(t *testing.T) {
	grantJSON := `{"id":"identity-1","vault":{"id":"vault-1","name":"deploys"},"principal":{"type":"user","id":"user-1","email":"person@example.com"},"expires_at":"2026-10-31T17:00:00.123456Z"}`

	t.Run("lists mixed principal grants by vault ID", func(t *testing.T) {
		client := api.NewClientWithRoundTrip(func(req *http.Request) (*http.Response, error) {
			require.Equal(t, http.MethodGet, req.Method)
			require.Equal(t, "/mint/api/vaults/vault-1/access_grants", req.URL.Path)
			body := `{"access_grants":[` + grantJSON + `,{"id":"identity-2","vault":{"id":"vault-1","name":"deploys"},"principal":{"type":"service_account","id":"account-1","name":"deploy-bot"},"expires_at":null}]}`
			return &http.Response{Status: "200 OK", StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body))}, nil
		})

		result, err := client.ListVaultAccessGrants(api.ListVaultAccessGrantsConfig{VaultID: "vault-1"})
		require.NoError(t, err)
		require.Len(t, result.AccessGrants, 2)
		require.Equal(t, "person@example.com", result.AccessGrants[0].Principal.Email)
		require.Equal(t, "deploy-bot", result.AccessGrants[1].Principal.Name)
		require.Nil(t, result.AccessGrants[1].ExpiresAt)
	})

	t.Run("upserts a user grant with expiration", func(t *testing.T) {
		expiresAt := "2026-10-31T17:00:00.123456Z"
		client := api.NewClientWithRoundTrip(func(req *http.Request) (*http.Response, error) {
			require.Equal(t, http.MethodPost, req.Method)
			require.Equal(t, "/mint/api/vaults/vault-1/access_grants", req.URL.Path)
			body, err := io.ReadAll(req.Body)
			require.NoError(t, err)
			require.JSONEq(t, `{"principal_type":"user","email":"person@example.com","expires_at":"2026-10-31T17:00:00.123456Z"}`, string(body))
			return &http.Response{Status: "201 Created", StatusCode: http.StatusCreated, Body: io.NopCloser(strings.NewReader(`{"access_grant":` + grantJSON + `}`))}, nil
		})

		result, err := client.CreateVaultAccessGrant(api.CreateVaultAccessGrantConfig{
			VaultID: "vault-1", PrincipalType: "user", Email: "person@example.com", ExpiresAt: &expiresAt,
		})
		require.NoError(t, err)
		require.Equal(t, "identity-1", result.AccessGrant.ID)
	})

	t.Run("upserts a permanent service account grant", func(t *testing.T) {
		client := api.NewClientWithRoundTrip(func(req *http.Request) (*http.Response, error) {
			body, err := io.ReadAll(req.Body)
			require.NoError(t, err)
			require.JSONEq(t, `{"principal_type":"service_account","service_account":"deploy-bot","expires_at":null}`, string(body))
			response := `{"access_grant":{"id":"identity-2","vault":{"id":"vault-1","name":"deploys"},"principal":{"type":"service_account","id":"account-1","name":"deploy-bot"},"expires_at":null}}`
			return &http.Response{Status: "201 Created", StatusCode: http.StatusCreated, Body: io.NopCloser(strings.NewReader(response))}, nil
		})

		result, err := client.CreateVaultAccessGrant(api.CreateVaultAccessGrantConfig{
			VaultID: "vault-1", PrincipalType: "service_account", ServiceAccount: "deploy-bot",
		})
		require.NoError(t, err)
		require.Equal(t, "identity-2", result.AccessGrant.ID)
	})

	t.Run("deletes a grant by stable ID", func(t *testing.T) {
		client := api.NewClientWithRoundTrip(func(req *http.Request) (*http.Response, error) {
			require.Equal(t, http.MethodDelete, req.Method)
			require.Equal(t, "/mint/api/vaults/vault-1/access_grants/identity-1", req.URL.Path)
			return &http.Response{Status: "204 No Content", StatusCode: http.StatusNoContent, Body: io.NopCloser(strings.NewReader(""))}, nil
		})

		_, err := client.DeleteVaultAccessGrant(api.DeleteVaultAccessGrantConfig{VaultID: "vault-1", GrantID: "identity-1"})
		require.NoError(t, err)
	})
}
