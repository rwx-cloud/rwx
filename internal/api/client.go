package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/rwx-cloud/rwx/cmd/rwx/config"
	"github.com/rwx-cloud/rwx/internal/accesstoken"
	"github.com/rwx-cloud/rwx/internal/errors"
	"github.com/rwx-cloud/rwx/internal/messages"
	"github.com/rwx-cloud/rwx/internal/versions"
)

// ErrNotFound aliases the shared sentinel so existing api.ErrNotFound callers
// also satisfy errors.Is(err, internalerrors.ErrNotFound) for telemetry classification.
var ErrNotFound = errors.ErrNotFound

// httpClient uses a transport with a reduced idle connection timeout to avoid
// reusing connections that the load balancer has already closed (default ALB
// idle timeout is 60s; Go's default IdleConnTimeout is 90s).
var httpClient = newHTTPClient()

func newHTTPClient() *http.Client {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.IdleConnTimeout = 50 * time.Second
	return &http.Client{Transport: transport}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (rtf roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return rtf(r)
}

// Client is an API Client for Mint
type Client struct {
	http.RoundTripper
	OnIACWarning func(string)
	// RetryProgress, when non-nil, receives a notice before each wait on a rate limit.
	RetryProgress io.Writer

	accessToken        string
	accessTokenBackend accesstoken.Backend
}

func (c Client) AccessToken() (string, error) {
	return accesstoken.Get(c.accessTokenBackend, c.accessToken)
}

func NewClient(cfg Config) (Client, error) {
	if err := cfg.Validate(); err != nil {
		return Client{}, errors.Wrap(err, "validation failed")
	}

	client := Client{
		accessToken:        cfg.AccessToken,
		accessTokenBackend: cfg.AccessTokenBackend,
	}

	roundTrip := func(req *http.Request) (*http.Response, error) {
		if req.URL.Scheme == "" {
			req.URL.Scheme = "https"
		}
		if req.URL.Host == "" {
			req.URL.Host = cfg.Host
		}
		req.Header.Set("User-Agent", fmt.Sprintf("rwx-cli/%s", config.Version))

		token, err := client.AccessToken()
		if err != nil {
			return nil, errors.Wrap(err, "unable to retrieve access token")
		}
		if token != "" {
			req.Header.Set("Authorization", fmt.Sprintf("Bearer %s", token))
		}

		return httpClient.Do(req)
	}

	client.RoundTripper = versions.NewRoundTripper(roundTripFunc(roundTrip), cfg.VersionsBackend, cfg.SkillVersionsBackend)

	return client, nil
}

func NewClientWithRoundTrip(rt func(*http.Request) (*http.Response, error)) Client {
	return Client{RoundTripper: roundTripFunc(rt)}
}

// RoundTrip retries explicit Cloud unavailability responses, including writes:
// Cloud must reject the operation before returning 503 with Retry-After. Rate
// limit responses with Retry-After are retried only for GET requests.
func (c Client) RoundTrip(req *http.Request) (*http.Response, error) {
	const maxAttempts = 5
	for attempt := 1; ; attempt++ {
		resp, err := c.RoundTripper.RoundTrip(req)
		if err == nil && resp.StatusCode == http.StatusUnauthorized {
			defer resp.Body.Close()
			return nil, decodeResponseJSON(resp, nil)
		}
		if err != nil || attempt >= maxAttempts {
			return resp, err
		}
		rateLimited := resp.StatusCode == http.StatusTooManyRequests && req.Method == http.MethodGet
		if !rateLimited && resp.StatusCode != http.StatusServiceUnavailable {
			return resp, nil
		}
		delay, ok := retryAfterDelay(resp.Header.Get("Retry-After"), time.Now())
		if !ok || (req.Body != nil && req.Body != http.NoBody && req.GetBody == nil) {
			return resp, nil
		}
		resp.Body.Close()
		if rateLimited && c.RetryProgress != nil {
			fmt.Fprintf(c.RetryProgress, "rate limited by RWX, retrying in %ds (attempt %d/%d)\n", int(delay.Round(time.Second).Seconds()), attempt+1, maxAttempts)
		}
		timer := time.NewTimer(delay)
		select {
		case <-req.Context().Done():
			timer.Stop()
			return nil, req.Context().Err()
		case <-timer.C:
		}
		next := req.Clone(req.Context())
		if req.GetBody != nil {
			next.Body, err = req.GetBody()
			if err != nil {
				return nil, errors.Wrap(err, "unable to replay HTTP request body")
			}
		}
		req = next
	}
}

func retryAfterDelay(value string, now time.Time) (time.Duration, bool) {
	value = strings.TrimSpace(value)
	if value != "" && strings.Trim(value, "0123456789") == "" {
		seconds, err := strconv.ParseUint(value, 10, 63)
		if err != nil || seconds > uint64((1<<63-1)/time.Second) {
			return 0, false
		}
		return time.Duration(seconds) * time.Second, true
	}
	when, err := http.ParseTime(value)
	if err != nil {
		return 0, false
	}
	return max(0, when.Sub(now)), true
}

func (c Client) GetSkillContent() (string, error) {
	req, err := http.NewRequest(http.MethodGet, "/api/skill/content", nil)
	if err != nil {
		return "", errors.Wrap(err, "unable to create new HTTP request")
	}

	resp, err := c.RoundTrip(req)
	if err != nil {
		return "", errors.Wrap(err, "HTTP request failed")
	}
	defer resp.Body.Close()

	if resp.StatusCode != 200 {
		msg := extractErrorMessage(resp.Body)
		if msg == "" {
			msg = fmt.Sprintf("Unable to call RWX API - %s", resp.Status)
		}
		return "", errors.New(msg)
	}

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return "", errors.Wrap(err, "unable to read response body")
	}

	return string(body), nil
}

type SkillSnapshot struct {
	LatestVersion string            `json:"latest_version"`
	LatestContent string            `json:"latest_content"`
	SHA256Digests map[string]string `json:"sha256_digests"`
}

func (c Client) GetSkillSnapshot() (*SkillSnapshot, error) {
	req, err := http.NewRequest(http.MethodGet, "/api/skill", nil)
	if err != nil {
		return nil, errors.Wrap(err, "unable to create new HTTP request")
	}

	resp, err := c.RoundTrip(req)
	if err != nil {
		return nil, errors.Wrap(err, "HTTP request failed")
	}
	defer resp.Body.Close()

	if resp.StatusCode != 200 {
		msg := extractErrorMessage(resp.Body)
		if msg == "" {
			msg = fmt.Sprintf("Unable to call RWX API - %s", resp.Status)
		}
		return nil, errors.New(msg)
	}

	var result SkillSnapshot
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return nil, errors.Wrap(err, "unable to parse API response")
	}

	return &result, nil
}

func (c Client) GetSkillLatestVersion() (string, error) {
	req, err := http.NewRequest(http.MethodGet, "/api/skill/latest", nil)
	if err != nil {
		return "", errors.Wrap(err, "unable to create new HTTP request")
	}

	resp, err := c.RoundTrip(req)
	if err != nil {
		return "", errors.Wrap(err, "HTTP request failed")
	}
	defer resp.Body.Close()

	if resp.StatusCode != 200 {
		msg := extractErrorMessage(resp.Body)
		if msg == "" {
			msg = fmt.Sprintf("Unable to call RWX API - %s", resp.Status)
		}
		return "", errors.New(msg)
	}

	var result struct {
		Version string `json:"version"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return "", errors.Wrap(err, "unable to parse API response")
	}

	return result.Version, nil
}

func (c Client) GetDebugConnectionInfo(cfg GetDebugConnectionInfoConfig) (DebugConnectionInfo, error) {
	connectionInfo := DebugConnectionInfo{}

	if cfg.DebugKey == "" {
		return connectionInfo, errors.New("missing debugKey")
	}

	params := url.Values{"debug_key": []string{cfg.DebugKey}}
	if cfg.Session != "" {
		params.Set("session", cfg.Session)
	}
	endpoint := "/mint/api/debug_connection_info?" + params.Encode()
	req, err := http.NewRequest(http.MethodGet, endpoint, nil)
	if err != nil {
		return connectionInfo, errors.Wrap(err, "unable to create new HTTP request")
	}

	resp, err := c.RoundTrip(req)
	if err != nil {
		return connectionInfo, errors.Wrap(err, "HTTP request failed")
	}
	defer resp.Body.Close()

	switch resp.StatusCode {
	case 200:
		break
	case 400:
		connectionError := DebugConnectionInfoError{}
		if err := json.NewDecoder(resp.Body).Decode(&connectionError); err == nil {
			if connectionError.Error == "session_requires_task" {
				return connectionInfo, &DebugSessionRequiresTaskError{}
			}
			if connectionError.Error != "" {
				return connectionInfo, errors.WrapSentinel(errors.New(connectionError.Error), errors.ErrBadRequest)
			}
		}
		return connectionInfo, errors.ErrBadRequest
	case 404:
		connectionError := DebugConnectionInfoError{}
		if err := json.NewDecoder(resp.Body).Decode(&connectionError); err == nil {
			if connectionError.Error == "debug_session_not_found" {
				return connectionInfo, &DebugSessionNotFoundError{Selector: cfg.Session}
			}
			if connectionError.Error != "" {
				return connectionInfo, errors.WrapSentinel(errors.New(connectionError.Error), errors.ErrNotFound)
			}
		}
		return connectionInfo, errors.ErrNotFound
	case http.StatusUnprocessableEntity:
		connectionError := DebugConnectionInfoError{}
		if err := json.NewDecoder(resp.Body).Decode(&connectionError); err == nil {
			switch connectionError.Error {
			case "selection_required":
				return connectionInfo, &DebugSessionSelectionError{DebugSessions: connectionError.DebugSessions}
			case "debug_session_not_connectable":
				return connectionInfo, &DebugSessionNotConnectableError{DebugSession: connectionError.DebugSession}
			}
			if connectionError.Error != "" {
				return connectionInfo, errors.WrapSentinel(errors.New(connectionError.Error), errors.ErrBadRequest)
			}
		}
		return connectionInfo, errors.WrapSentinel(errors.New("Unable to call RWX API - 422 Unprocessable Entity"), errors.ErrBadRequest)
	case 410:
		connectionError := DebugConnectionInfoError{}
		if err := json.NewDecoder(resp.Body).Decode(&connectionError); err == nil {
			if connectionError.Error != "" {
				return connectionInfo, errors.WrapSentinel(errors.New(connectionError.Error), errors.ErrGone)
			}
		}
		return connectionInfo, errors.ErrGone
	default:
		msg := extractErrorMessage(resp.Body)
		if msg == "" {
			msg = fmt.Sprintf("Unable to call RWX API - %s", resp.Status)
		}
		return connectionInfo, classifyHTTPStatusError(resp.StatusCode, msg)
	}

	if err := json.NewDecoder(resp.Body).Decode(&connectionInfo); err != nil {
		return connectionInfo, errors.Wrap(err, "unable to parse API response")
	}

	return connectionInfo, nil
}

func (c Client) GetSandboxConnectionInfo(runID, scopedToken string) (SandboxConnectionInfo, error) {
	connectionInfo := SandboxConnectionInfo{}

	if runID == "" {
		return connectionInfo, errors.New("missing runID")
	}

	endpoint := fmt.Sprintf("/mint/api/sandbox_connection_info?sandbox_key=%s", url.QueryEscape(runID))
	req, err := http.NewRequest(http.MethodGet, endpoint, nil)
	if err != nil {
		return connectionInfo, errors.Wrap(err, "unable to create new HTTP request")
	}

	// If a scoped token is provided, set it directly on the request
	// This overrides the default token from the RoundTripper
	if scopedToken != "" {
		req.Header.Set("Authorization", fmt.Sprintf("Bearer %s", scopedToken))
	}

	resp, err := c.RoundTrip(req)
	if err != nil {
		return connectionInfo, errors.Wrap(err, "HTTP request failed")
	}
	defer resp.Body.Close()

	switch resp.StatusCode {
	case 200:
		break
	case 400:
		connectionError := SandboxConnectionInfoError{}
		if err := json.NewDecoder(resp.Body).Decode(&connectionError); err == nil && connectionError.Error != "" {
			return connectionInfo, errors.New(connectionError.Error)
		}
		return connectionInfo, errors.ErrBadRequest
	case 404:
		connectionError := SandboxConnectionInfoError{}
		if err := json.NewDecoder(resp.Body).Decode(&connectionError); err == nil && connectionError.Error != "" {
			return connectionInfo, errors.New(connectionError.Error)
		}
		return connectionInfo, errors.ErrNotFound
	case 410:
		connectionError := SandboxConnectionInfoError{}
		if err := json.NewDecoder(resp.Body).Decode(&connectionError); err == nil && connectionError.Error != "" {
			return connectionInfo, errors.New(connectionError.Error)
		}
		return connectionInfo, errors.ErrGone
	default:
		msg := extractErrorMessage(resp.Body)
		if msg == "" {
			msg = fmt.Sprintf("Unable to call RWX API - %s", resp.Status)
		}
		return connectionInfo, classifyHTTPStatusError(resp.StatusCode, msg)
	}

	if err := json.NewDecoder(resp.Body).Decode(&connectionInfo); err != nil {
		return connectionInfo, errors.Wrap(err, "unable to parse API response")
	}

	return connectionInfo, nil
}

func (c Client) CreateSandboxToken(cfg CreateSandboxTokenConfig) (*CreateSandboxTokenResult, error) {
	endpoint := "/mint/api/sandbox_tokens"

	encodedBody, err := json.Marshal(cfg)
	if err != nil {
		return nil, errors.Wrap(err, "unable to encode as JSON")
	}

	req, err := http.NewRequest(http.MethodPost, endpoint, bytes.NewBuffer(encodedBody))
	if err != nil {
		return nil, errors.Wrap(err, "unable to create new HTTP request")
	}

	req.Header.Set("Content-Type", "application/json")

	resp, err := c.RoundTrip(req)
	if err != nil {
		return nil, errors.Wrap(err, "HTTP request failed")
	}
	defer resp.Body.Close()

	if resp.StatusCode != 201 && resp.StatusCode != 200 {
		msg := extractErrorMessage(resp.Body)
		if msg == "" {
			msg = fmt.Sprintf("Unable to call RWX API - %s", resp.Status)
		}
		return nil, errors.New(msg)
	}

	result := CreateSandboxTokenResult{}
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return nil, errors.Wrap(err, "unable to parse API response")
	}

	return &result, nil
}

// InitiateRun sends a request to Mint for starting a new run
func (c Client) InitiateRun(cfg InitiateRunConfig) (*InitiateRunResult, error) {
	endpoint := "/mint/api/runs"

	if err := cfg.Validate(); err != nil {
		return nil, errors.Wrap(err, "validation failed")
	}

	encodedBody, err := json.Marshal(struct {
		Run InitiateRunConfig `json:"run"`
	}{cfg})
	if err != nil {
		return nil, errors.Wrap(err, "unable to encode as JSON")
	}

	req, err := http.NewRequest(http.MethodPost, endpoint, bytes.NewBuffer(encodedBody))
	if err != nil {
		return nil, errors.Wrap(err, "unable to create new HTTP request")
	}

	req.Header.Set("Content-Type", "application/json")

	resp, err := c.RoundTrip(req)
	if err != nil {
		return nil, errors.Wrap(err, "HTTP request failed")
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusAccepted {
		return parseDeferredRunResponse(resp.Body)
	}

	if resp.StatusCode != 201 {
		msg := extractErrorMessage(resp.Body)
		if msg == "" {
			msg = fmt.Sprintf("Unable to call RWX API - %s", resp.Status)
		}

		return nil, errors.New(msg)
	}

	respBody := struct {
		SnakeRunId            string   `json:"run_id"`
		SnakeRunURL           string   `json:"run_url"`
		SnakeTargetedTaskKeys []string `json:"targeted_task_keys"`
		SnakeDefinitionPath   string   `json:"definition_path"`
		SnakeMessage          string   `json:"cli_message"`
		CamelRunId            string   `json:"runId"`
		CamelRunURL           string   `json:"runURL"`
		CamelTargetedTaskKeys []string `json:"targetedTaskKeys"`
		CamelDefinitionPath   string   `json:"definitionPath"`
		CamelMessage          string   `json:"cliMessage"`
	}{}

	if err := json.NewDecoder(resp.Body).Decode(&respBody); err != nil {
		return nil, errors.Wrap(err, "unable to parse API response")
	}

	if respBody.CamelRunId != "" {
		return &InitiateRunResult{
			RunID:            respBody.CamelRunId,
			RunURL:           respBody.CamelRunURL,
			TargetedTaskKeys: respBody.CamelTargetedTaskKeys,
			DefinitionPath:   respBody.CamelDefinitionPath,
			Message:          respBody.CamelMessage,
		}, nil
	} else {
		return &InitiateRunResult{
			RunID:            respBody.SnakeRunId,
			RunURL:           respBody.SnakeRunURL,
			TargetedTaskKeys: respBody.SnakeTargetedTaskKeys,
			DefinitionPath:   respBody.SnakeDefinitionPath,
			Message:          respBody.SnakeMessage,
		}, nil
	}
}

func parseDeferredRunResponse(body io.Reader) (*InitiateRunResult, error) {
	respBody := struct {
		Status      string `json:"status"`
		DeferredRun struct {
			ID             string `json:"id"`
			PlaceholderURL string `json:"placeholderUrl"`
			PollingURL     string `json:"pollingUrl"`
			ExpiresAt      string `json:"expiresAt"`
		} `json:"deferredRun"`
	}{}

	if err := json.NewDecoder(body).Decode(&respBody); err != nil {
		return nil, errors.Wrap(err, "unable to parse deferred run response")
	}

	return &InitiateRunResult{
		Deferred:       true,
		DeferredRunID:  respBody.DeferredRun.ID,
		PlaceholderURL: respBody.DeferredRun.PlaceholderURL,
		PollingURL:     respBody.DeferredRun.PollingURL,
		ExpiresAt:      respBody.DeferredRun.ExpiresAt,
	}, nil
}

// DeferredRunStatus polls the deferred-run status endpoint whose URL the server
// returned in the 202 response. The URL is absolute, so RoundTrip leaves its
// scheme/host intact.
func (c Client) DeferredRunStatus(pollingURL string) (DeferredRunStatusResult, error) {
	result := DeferredRunStatusResult{}

	if pollingURL == "" {
		return result, errors.New("deferred run response did not include a polling URL")
	}

	req, err := http.NewRequest(http.MethodGet, pollingURL, nil)
	if err != nil {
		return result, errors.Wrap(err, "unable to create new HTTP request")
	}
	req.Header.Set("Accept", "application/json")

	resp, err := c.RoundTrip(req)
	if err != nil {
		return result, errors.Wrap(err, "HTTP request failed")
	}
	defer resp.Body.Close()

	if err = decodeResponseJSON(resp, &result); err != nil {
		return result, err
	}

	return result, nil
}

func (c Client) InitiateDispatch(cfg InitiateDispatchConfig) (*InitiateDispatchResult, error) {
	endpoint := "/mint/api/runs/dispatches"

	if err := cfg.Validate(); err != nil {
		return nil, errors.Wrap(err, "validation failed")
	}

	encodedBody, err := json.Marshal(cfg)
	if err != nil {
		return nil, errors.Wrap(err, "unable to encode as JSON")
	}

	req, err := http.NewRequest(http.MethodPost, endpoint, bytes.NewBuffer(encodedBody))
	if err != nil {
		return nil, errors.Wrap(err, "unable to create new HTTP request")
	}

	req.Header.Set("Content-Type", "application/json")

	resp, err := c.RoundTrip(req)
	if err != nil {
		return nil, errors.Wrap(err, "HTTP request failed")
	}
	defer resp.Body.Close()

	if resp.StatusCode != 201 {
		msg := extractErrorMessage(resp.Body)
		if msg == "" {
			msg = fmt.Sprintf("Unable to call RWX API - %s", resp.Status)
		}
		return nil, errors.New(msg)
	}

	respBody := struct {
		DispatchId string `json:"dispatch_id"`
	}{}

	if err := json.NewDecoder(resp.Body).Decode(&respBody); err != nil {
		return nil, errors.Wrap(err, "unable to parse API response")
	}

	return &InitiateDispatchResult{
		DispatchId: respBody.DispatchId,
	}, nil
}

func (c Client) GetDispatch(cfg GetDispatchConfig) (*GetDispatchResult, error) {
	endpoint := fmt.Sprintf("/mint/api/runs/dispatches/%s", cfg.DispatchId)

	req, err := http.NewRequest(http.MethodGet, endpoint, bytes.NewBuffer(make([]byte, 0)))
	if err != nil {
		return nil, errors.Wrap(err, "unable to create new HTTP request")
	}

	req.Header.Set("Content-Type", "application/json")

	resp, err := c.RoundTrip(req)
	if err != nil {
		return nil, errors.Wrap(err, "HTTP request failed")
	}
	defer resp.Body.Close()

	if resp.StatusCode != 200 {
		msg := extractErrorMessage(resp.Body)
		if msg == "" {
			msg = fmt.Sprintf("Unable to call RWX API - %s", resp.Status)
		}
		return nil, errors.New(msg)
	}

	respBody := struct {
		Status string           `json:"status"`
		Error  string           `json:"error"`
		Runs   []GetDispatchRun `json:"runs"`
	}{}

	if err := json.NewDecoder(resp.Body).Decode(&respBody); err != nil {
		return nil, errors.Wrap(err, "unable to parse API response")
	}

	return &GetDispatchResult{
		Status: respBody.Status,
		Error:  respBody.Error,
		Runs:   respBody.Runs,
	}, nil
}

// ObtainAuthCode requests a new one-time-use code to login on a device
func (c Client) ObtainAuthCode(cfg ObtainAuthCodeConfig) (*ObtainAuthCodeResult, error) {
	endpoint := "/api/auth/codes"

	if err := cfg.Validate(); err != nil {
		return nil, errors.Wrap(err, "validation failed")
	}

	encodedBody, err := json.Marshal(cfg)
	if err != nil {
		return nil, errors.Wrap(err, "unable to encode as JSON")
	}

	req, err := http.NewRequest(http.MethodPost, endpoint, bytes.NewBuffer(encodedBody))
	if err != nil {
		return nil, errors.Wrap(err, "unable to create new HTTP request")
	}

	req.Header.Set("Content-Type", "application/json")

	resp, err := c.RoundTrip(req)
	if err != nil {
		return nil, errors.Wrap(err, "HTTP request failed")
	}
	defer resp.Body.Close()

	if resp.StatusCode != 201 {
		msg := extractErrorMessage(resp.Body)
		if msg == "" {
			msg = fmt.Sprintf("Unable to call RWX API - %s", resp.Status)
		}
		return nil, errors.New(msg)
	}

	respBody := ObtainAuthCodeResult{}
	if err := json.NewDecoder(resp.Body).Decode(&respBody); err != nil {
		return nil, errors.Wrap(err, "unable to parse API response")
	}

	return &respBody, nil
}

// AcquireToken consumes the one-time-use code once authorized
func (c Client) AcquireToken(tokenUrl string) (*AcquireTokenResult, error) {
	req, err := http.NewRequest(http.MethodGet, tokenUrl, bytes.NewBuffer(make([]byte, 0)))
	if err != nil {
		return nil, errors.Wrap(err, "unable to create new HTTP request")
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := c.RoundTrip(req)
	if err != nil {
		return nil, errors.Wrap(err, "HTTP request failed")
	}
	defer resp.Body.Close()

	if resp.StatusCode != 200 {
		msg := extractErrorMessage(resp.Body)
		if msg == "" {
			msg = fmt.Sprintf("Unable to query the token URL - %s", resp.Status)
		}
		return nil, errors.New(msg)
	}

	respBody := AcquireTokenResult{}
	if err := json.NewDecoder(resp.Body).Decode(&respBody); err != nil {
		return nil, errors.Wrap(err, "unable to parse API response")
	}

	return &respBody, nil
}

// Whoami provides details about the authenticated token
func (c Client) Whoami(ctx context.Context) (*WhoamiResult, error) {
	endpoint := "/api/auth/whoami"

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, errors.Wrap(err, "unable to create new HTTP request")
	}

	req.Header.Set("Content-Type", "application/json")

	resp, err := c.RoundTrip(req)
	if err != nil {
		return nil, errors.Wrap(err, "HTTP request failed")
	}
	defer resp.Body.Close()

	if resp.StatusCode != 200 {
		msg := extractErrorMessage(resp.Body)
		if msg == "" {
			msg = fmt.Sprintf("Unable to call RWX API - %s", resp.Status)
		}
		return nil, errors.New(msg)
	}

	respBody := WhoamiResult{}
	if err := json.NewDecoder(resp.Body).Decode(&respBody); err != nil {
		return nil, errors.Wrap(err, "unable to parse API response")
	}

	return &respBody, nil
}

func (c Client) CreateDocsToken() (*DocsTokenResult, error) {
	endpoint := "/api/auth/docs_token"

	req, err := http.NewRequest(http.MethodPost, endpoint, bytes.NewBuffer([]byte{}))
	if err != nil {
		return nil, errors.Wrap(err, "unable to create new HTTP request")
	}

	req.Header.Set("Content-Type", "application/json")

	resp, err := c.RoundTrip(req)
	if err != nil {
		return nil, errors.Wrap(err, "HTTP request failed")
	}
	defer resp.Body.Close()

	if resp.StatusCode != 201 && resp.StatusCode != 200 {
		msg := extractErrorMessage(resp.Body)
		if msg == "" {
			msg = fmt.Sprintf("Unable to call RWX API - %s", resp.Status)
		}
		return nil, errors.New(msg)
	}

	respBody := DocsTokenResult{}
	if err := json.NewDecoder(resp.Body).Decode(&respBody); err != nil {
		return nil, errors.Wrap(err, "unable to parse API response")
	}

	return &respBody, nil
}

func (c Client) SetSecretsInVault(cfg SetSecretsInVaultConfig) (*SetSecretsInVaultResult, error) {
	endpoint := "/mint/api/vaults/secrets"

	encodedBody, err := json.Marshal(cfg)
	if err != nil {
		return nil, errors.Wrap(err, "unable to encode as JSON")
	}

	req, err := http.NewRequest(http.MethodPost, endpoint, bytes.NewBuffer(encodedBody))
	if err != nil {
		return nil, errors.Wrap(err, "unable to create new HTTP request")
	}

	req.Header.Set("Content-Type", "application/json")

	resp, err := c.RoundTrip(req)
	if err != nil {
		return nil, errors.Wrap(err, "HTTP request failed")
	}
	defer resp.Body.Close()

	if resp.StatusCode != 200 {
		msg := extractErrorMessage(resp.Body)
		if msg == "" {
			msg = fmt.Sprintf("Unable to call RWX API - %s", resp.Status)
		}

		return nil, errors.New(msg)
	}

	respBody := SetSecretsInVaultResult{}
	if err := json.NewDecoder(resp.Body).Decode(&respBody); err != nil {
		return nil, errors.Wrap(err, "unable to parse API response")
	}

	return &respBody, nil
}

func (c Client) CreateVault(cfg CreateVaultConfig) (*CreateVaultResult, error) {
	endpoint := "/mint/api/vaults"

	encodedBody, err := json.Marshal(cfg)
	if err != nil {
		return nil, errors.Wrap(err, "unable to encode as JSON")
	}

	req, err := http.NewRequest(http.MethodPost, endpoint, bytes.NewBuffer(encodedBody))
	if err != nil {
		return nil, errors.Wrap(err, "unable to create new HTTP request")
	}

	req.Header.Set("Content-Type", "application/json")

	resp, err := c.RoundTrip(req)
	if err != nil {
		return nil, errors.Wrap(err, "HTTP request failed")
	}
	defer resp.Body.Close()

	result := CreateVaultResult{}
	if err := decodeResponseJSON(resp, &result); err != nil {
		return nil, err
	}

	return &result, nil
}

func (c Client) ListVaults() (*ListVaultsResult, error) {
	result := &ListVaultsResult{}
	cursor := ""
	for {
		endpoint := "/mint/api/vaults"
		if cursor != "" {
			endpoint += "?" + url.Values{"cursor": {cursor}}.Encode()
		}
		req, err := http.NewRequest(http.MethodGet, endpoint, nil)
		if err != nil {
			return nil, errors.Wrap(err, "unable to create new HTTP request")
		}

		resp, err := c.RoundTrip(req)
		if err != nil {
			return nil, errors.Wrap(err, "HTTP request failed")
		}
		if resp.StatusCode != 200 {
			msg := extractErrorMessage(resp.Body)
			resp.Body.Close()
			if msg == "" {
				msg = fmt.Sprintf("Unable to call RWX API - %s", resp.Status)
			}
			return nil, errors.New(msg)
		}

		var page struct {
			ListVaultsResult
			Pagination struct {
				NextCursor string `json:"next_cursor"`
			} `json:"pagination"`
		}
		err = json.NewDecoder(resp.Body).Decode(&page)
		resp.Body.Close()
		if err != nil {
			return nil, errors.Wrap(err, "unable to parse API response")
		}
		result.Vaults = append(result.Vaults, page.Vaults...)
		cursor = page.Pagination.NextCursor
		if cursor == "" {
			return result, nil
		}
	}
}

func (c Client) ShowVault(cfg ShowVaultConfig) (*ShowVaultResult, error) {
	endpoint := fmt.Sprintf("/mint/api/vaults/%s", url.PathEscape(cfg.VaultID))
	req, err := http.NewRequest(http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, errors.Wrap(err, "unable to create new HTTP request")
	}

	resp, err := c.RoundTrip(req)
	if err != nil {
		return nil, errors.Wrap(err, "HTTP request failed")
	}
	defer resp.Body.Close()

	result := ShowVaultResult{}
	if err := decodeResponseJSON(resp, &result); err != nil {
		return nil, err
	}

	return &result, nil
}

func (c Client) UpdateVault(cfg UpdateVaultConfig) (*UpdateVaultResult, error) {
	endpoint := fmt.Sprintf("/mint/api/vaults/%s", url.PathEscape(cfg.VaultID))
	encodedBody, err := json.Marshal(cfg)
	if err != nil {
		return nil, errors.Wrap(err, "unable to encode as JSON")
	}

	req, err := http.NewRequest(http.MethodPatch, endpoint, bytes.NewBuffer(encodedBody))
	if err != nil {
		return nil, errors.Wrap(err, "unable to create new HTTP request")
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := c.RoundTrip(req)
	if err != nil {
		return nil, errors.Wrap(err, "HTTP request failed")
	}
	defer resp.Body.Close()

	result := UpdateVaultResult{}
	if err := decodeResponseJSON(resp, &result); err != nil {
		return nil, err
	}

	return &result, nil
}

func (c Client) DeleteVault(cfg DeleteVaultConfig) (*DeleteVaultResult, error) {
	endpoint := fmt.Sprintf("/mint/api/vaults/%s", url.PathEscape(cfg.VaultID))
	req, err := http.NewRequest(http.MethodDelete, endpoint, nil)
	if err != nil {
		return nil, errors.Wrap(err, "unable to create new HTTP request")
	}

	resp, err := c.RoundTrip(req)
	if err != nil {
		return nil, errors.Wrap(err, "HTTP request failed")
	}
	defer resp.Body.Close()

	if err := decodeResponseJSON(resp, nil); err != nil {
		return nil, err
	}

	return &DeleteVaultResult{}, nil
}

func (c Client) ListVaultApprovers(cfg ListVaultApproversConfig) (*ListVaultApproversResult, error) {
	endpoint := fmt.Sprintf("/mint/api/vaults/%s/approvers", url.PathEscape(cfg.VaultID))
	req, err := http.NewRequest(http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, errors.Wrap(err, "unable to create new HTTP request")
	}

	resp, err := c.RoundTrip(req)
	if err != nil {
		return nil, errors.Wrap(err, "HTTP request failed")
	}
	defer resp.Body.Close()

	result := ListVaultApproversResult{}
	if err := decodeResponseJSON(resp, &result); err != nil {
		return nil, err
	}
	return &result, nil
}

func (c Client) AddVaultApprover(cfg AddVaultApproverConfig) (*AddVaultApproverResult, error) {
	endpoint := fmt.Sprintf("/mint/api/vaults/%s/approvers", url.PathEscape(cfg.VaultID))
	encodedBody, err := json.Marshal(cfg)
	if err != nil {
		return nil, errors.Wrap(err, "unable to encode as JSON")
	}
	req, err := http.NewRequest(http.MethodPost, endpoint, bytes.NewBuffer(encodedBody))
	if err != nil {
		return nil, errors.Wrap(err, "unable to create new HTTP request")
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := c.RoundTrip(req)
	if err != nil {
		return nil, errors.Wrap(err, "HTTP request failed")
	}
	defer resp.Body.Close()

	result := AddVaultApproverResult{}
	if err := decodeResponseJSON(resp, &result); err != nil {
		return nil, err
	}
	return &result, nil
}

func (c Client) RemoveVaultApprover(cfg RemoveVaultApproverConfig) (*RemoveVaultApproverResult, error) {
	endpoint := fmt.Sprintf("/mint/api/vaults/%s/approvers/%s", url.PathEscape(cfg.VaultID), url.PathEscape(cfg.ApproverID))
	req, err := http.NewRequest(http.MethodDelete, endpoint, nil)
	if err != nil {
		return nil, errors.Wrap(err, "unable to create new HTTP request")
	}

	resp, err := c.RoundTrip(req)
	if err != nil {
		return nil, errors.Wrap(err, "HTTP request failed")
	}
	defer resp.Body.Close()

	if err := decodeResponseJSON(resp, nil); err != nil {
		return nil, err
	}
	return &RemoveVaultApproverResult{}, nil
}

func (c Client) ListVaultServiceAccountAttachments(cfg ListVaultServiceAccountAttachmentsConfig) (*ListVaultServiceAccountAttachmentsResult, error) {
	endpoint := fmt.Sprintf("/mint/api/vaults/%s/service_account_attachments", url.PathEscape(cfg.VaultID))
	req, err := http.NewRequest(http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, errors.Wrap(err, "unable to create new HTTP request")
	}

	resp, err := c.RoundTrip(req)
	if err != nil {
		return nil, errors.Wrap(err, "HTTP request failed")
	}
	defer resp.Body.Close()

	result := ListVaultServiceAccountAttachmentsResult{}
	if err := decodeResponseJSON(resp, &result); err != nil {
		return nil, err
	}
	return &result, nil
}

func (c Client) AttachVaultServiceAccount(cfg AttachVaultServiceAccountConfig) (*AttachVaultServiceAccountResult, error) {
	endpoint := fmt.Sprintf("/mint/api/vaults/%s/service_account_attachments", url.PathEscape(cfg.VaultID))
	encodedBody, err := json.Marshal(cfg)
	if err != nil {
		return nil, errors.Wrap(err, "unable to encode as JSON")
	}
	req, err := http.NewRequest(http.MethodPost, endpoint, bytes.NewBuffer(encodedBody))
	if err != nil {
		return nil, errors.Wrap(err, "unable to create new HTTP request")
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := c.RoundTrip(req)
	if err != nil {
		return nil, errors.Wrap(err, "HTTP request failed")
	}
	defer resp.Body.Close()

	result := AttachVaultServiceAccountResult{}
	if err := decodeResponseJSON(resp, &result); err != nil {
		return nil, err
	}
	return &result, nil
}

func (c Client) DetachVaultServiceAccount(cfg DetachVaultServiceAccountConfig) (*DetachVaultServiceAccountResult, error) {
	endpoint := fmt.Sprintf("/mint/api/vaults/%s/service_account_attachments/%s", url.PathEscape(cfg.VaultID), url.PathEscape(cfg.AttachmentID))
	req, err := http.NewRequest(http.MethodDelete, endpoint, nil)
	if err != nil {
		return nil, errors.Wrap(err, "unable to create new HTTP request")
	}

	resp, err := c.RoundTrip(req)
	if err != nil {
		return nil, errors.Wrap(err, "HTTP request failed")
	}
	defer resp.Body.Close()

	if err := decodeResponseJSON(resp, nil); err != nil {
		return nil, err
	}
	return &DetachVaultServiceAccountResult{}, nil
}

func (c Client) ListVaultRepositoryPermissions(cfg ListVaultRepositoryPermissionsConfig) (*ListVaultRepositoryPermissionsResult, error) {
	endpoint := fmt.Sprintf("/mint/api/vaults/%s/repository_permissions", url.PathEscape(cfg.VaultID))
	req, err := http.NewRequest(http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, errors.Wrap(err, "unable to create new HTTP request")
	}

	resp, err := c.RoundTrip(req)
	if err != nil {
		return nil, errors.Wrap(err, "HTTP request failed")
	}
	defer resp.Body.Close()

	result := ListVaultRepositoryPermissionsResult{}
	if err := decodeResponseJSON(resp, &result); err != nil {
		return nil, err
	}
	return &result, nil
}

func (c Client) CreateVaultRepositoryPermission(cfg CreateVaultRepositoryPermissionConfig) (*CreateVaultRepositoryPermissionResult, error) {
	endpoint := fmt.Sprintf("/mint/api/vaults/%s/repository_permissions", url.PathEscape(cfg.VaultID))
	encodedBody, err := json.Marshal(cfg)
	if err != nil {
		return nil, errors.Wrap(err, "unable to encode as JSON")
	}
	req, err := http.NewRequest(http.MethodPost, endpoint, bytes.NewBuffer(encodedBody))
	if err != nil {
		return nil, errors.Wrap(err, "unable to create new HTTP request")
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := c.RoundTrip(req)
	if err != nil {
		return nil, errors.Wrap(err, "HTTP request failed")
	}
	defer resp.Body.Close()

	result := CreateVaultRepositoryPermissionResult{}
	if err := decodeResponseJSON(resp, &result); err != nil {
		return nil, err
	}
	return &result, nil
}

func (c Client) DeleteVaultRepositoryPermission(cfg DeleteVaultRepositoryPermissionConfig) (*DeleteVaultRepositoryPermissionResult, error) {
	endpoint := fmt.Sprintf("/mint/api/vaults/%s/repository_permissions/%s", url.PathEscape(cfg.VaultID), url.PathEscape(cfg.PermissionID))
	req, err := http.NewRequest(http.MethodDelete, endpoint, nil)
	if err != nil {
		return nil, errors.Wrap(err, "unable to create new HTTP request")
	}

	resp, err := c.RoundTrip(req)
	if err != nil {
		return nil, errors.Wrap(err, "HTTP request failed")
	}
	defer resp.Body.Close()

	if err := decodeResponseJSON(resp, nil); err != nil {
		return nil, err
	}

	return &DeleteVaultRepositoryPermissionResult{}, nil
}

func (c Client) ListVaultAccessGrants(cfg ListVaultAccessGrantsConfig) (*ListVaultAccessGrantsResult, error) {
	endpoint := fmt.Sprintf("/mint/api/vaults/%s/access_grants", url.PathEscape(cfg.VaultID))
	req, err := http.NewRequest(http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, errors.Wrap(err, "unable to create new HTTP request")
	}

	resp, err := c.RoundTrip(req)
	if err != nil {
		return nil, errors.Wrap(err, "HTTP request failed")
	}
	defer resp.Body.Close()

	result := ListVaultAccessGrantsResult{}
	if err := decodeResponseJSON(resp, &result); err != nil {
		return nil, err
	}
	return &result, nil
}

func (c Client) CreateVaultAccessGrant(cfg CreateVaultAccessGrantConfig) (*CreateVaultAccessGrantResult, error) {
	endpoint := fmt.Sprintf("/mint/api/vaults/%s/access_grants", url.PathEscape(cfg.VaultID))
	encodedBody, err := json.Marshal(cfg)
	if err != nil {
		return nil, errors.Wrap(err, "unable to encode as JSON")
	}
	req, err := http.NewRequest(http.MethodPost, endpoint, bytes.NewBuffer(encodedBody))
	if err != nil {
		return nil, errors.Wrap(err, "unable to create new HTTP request")
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := c.RoundTrip(req)
	if err != nil {
		return nil, errors.Wrap(err, "HTTP request failed")
	}
	defer resp.Body.Close()

	result := CreateVaultAccessGrantResult{}
	if err := decodeResponseJSON(resp, &result); err != nil {
		return nil, err
	}
	return &result, nil
}

func (c Client) DeleteVaultAccessGrant(cfg DeleteVaultAccessGrantConfig) (*DeleteVaultAccessGrantResult, error) {
	endpoint := fmt.Sprintf("/mint/api/vaults/%s/access_grants/%s", url.PathEscape(cfg.VaultID), url.PathEscape(cfg.GrantID))
	req, err := http.NewRequest(http.MethodDelete, endpoint, nil)
	if err != nil {
		return nil, errors.Wrap(err, "unable to create new HTTP request")
	}

	resp, err := c.RoundTrip(req)
	if err != nil {
		return nil, errors.Wrap(err, "HTTP request failed")
	}
	defer resp.Body.Close()

	if err := decodeResponseJSON(resp, nil); err != nil {
		return nil, err
	}
	return &DeleteVaultAccessGrantResult{}, nil
}

func (v VaultSelector) vaultQuery() string {
	if v.VaultID != "" {
		return "vault_id=" + url.QueryEscape(v.VaultID)
	}
	return "vault_name=" + url.QueryEscape(v.VaultName)
}

func (c Client) ListSecrets(cfg ListSecretsConfig) (*ListSecretsResult, error) {
	endpoint := "/mint/api/vaults/secrets?" + cfg.vaultQuery()
	req, err := http.NewRequest(http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, errors.Wrap(err, "unable to create new HTTP request")
	}

	resp, err := c.RoundTrip(req)
	if err != nil {
		return nil, errors.Wrap(err, "HTTP request failed")
	}
	defer resp.Body.Close()

	if resp.StatusCode != 200 {
		msg := extractErrorMessage(resp.Body)
		if msg == "" {
			msg = fmt.Sprintf("Unable to call RWX API - %s", resp.Status)
		}
		return nil, errors.New(msg)
	}

	result := ListSecretsResult{}
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return nil, errors.Wrap(err, "unable to parse API response")
	}

	return &result, nil
}

func (c Client) DeleteSecret(cfg DeleteSecretConfig) (*DeleteSecretResult, error) {
	endpoint := fmt.Sprintf("/mint/api/vaults/secrets/%s?%s", url.PathEscape(cfg.SecretName), cfg.vaultQuery())

	req, err := http.NewRequest(http.MethodDelete, endpoint, nil)
	if err != nil {
		return nil, errors.Wrap(err, "unable to create new HTTP request")
	}

	resp, err := c.RoundTrip(req)
	if err != nil {
		return nil, errors.Wrap(err, "HTTP request failed")
	}
	defer resp.Body.Close()

	if resp.StatusCode != 200 {
		msg := extractErrorMessage(resp.Body)
		if msg == "" {
			msg = fmt.Sprintf("Unable to call RWX API - %s", resp.Status)
		}

		return nil, errors.New(msg)
	}

	return &DeleteSecretResult{}, nil
}

func (c Client) SetVar(cfg SetVarConfig) (*SetVarResult, error) {
	endpoint := "/mint/api/vaults/vars"

	encodedBody, err := json.Marshal(cfg)
	if err != nil {
		return nil, errors.Wrap(err, "unable to encode as JSON")
	}

	req, err := http.NewRequest(http.MethodPost, endpoint, bytes.NewBuffer(encodedBody))
	if err != nil {
		return nil, errors.Wrap(err, "unable to create new HTTP request")
	}

	req.Header.Set("Content-Type", "application/json")

	resp, err := c.RoundTrip(req)
	if err != nil {
		return nil, errors.Wrap(err, "HTTP request failed")
	}
	defer resp.Body.Close()

	if resp.StatusCode != 200 {
		msg := extractErrorMessage(resp.Body)
		if msg == "" {
			msg = fmt.Sprintf("Unable to call RWX API - %s", resp.Status)
		}

		return nil, errors.New(msg)
	}

	return &SetVarResult{}, nil
}

func (c Client) ShowVar(cfg ShowVarConfig) (*ShowVarResult, error) {
	endpoint := fmt.Sprintf("/mint/api/vaults/vars/%s?%s", url.PathEscape(cfg.VarName), cfg.vaultQuery())

	req, err := http.NewRequest(http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, errors.Wrap(err, "unable to create new HTTP request")
	}

	resp, err := c.RoundTrip(req)
	if err != nil {
		return nil, errors.Wrap(err, "HTTP request failed")
	}
	defer resp.Body.Close()

	if resp.StatusCode != 200 {
		msg := extractErrorMessage(resp.Body)
		if msg == "" {
			msg = fmt.Sprintf("Unable to call RWX API - %s", resp.Status)
		}

		return nil, errors.New(msg)
	}

	respBody := ShowVarResult{}
	if err := json.NewDecoder(resp.Body).Decode(&respBody); err != nil {
		return nil, errors.Wrap(err, "unable to parse API response")
	}

	return &respBody, nil
}

func (c Client) ListVars(cfg ListVarsConfig) (*ListVarsResult, error) {
	endpoint := "/mint/api/vaults/vars?" + cfg.vaultQuery()
	req, err := http.NewRequest(http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, errors.Wrap(err, "unable to create new HTTP request")
	}

	resp, err := c.RoundTrip(req)
	if err != nil {
		return nil, errors.Wrap(err, "HTTP request failed")
	}
	defer resp.Body.Close()

	if resp.StatusCode != 200 {
		msg := extractErrorMessage(resp.Body)
		if msg == "" {
			msg = fmt.Sprintf("Unable to call RWX API - %s", resp.Status)
		}
		return nil, errors.New(msg)
	}

	result := ListVarsResult{}
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return nil, errors.Wrap(err, "unable to parse API response")
	}

	return &result, nil
}

func (c Client) DeleteVar(cfg DeleteVarConfig) (*DeleteVarResult, error) {
	endpoint := fmt.Sprintf("/mint/api/vaults/vars/%s?%s", url.PathEscape(cfg.VarName), cfg.vaultQuery())

	req, err := http.NewRequest(http.MethodDelete, endpoint, nil)
	if err != nil {
		return nil, errors.Wrap(err, "unable to create new HTTP request")
	}

	resp, err := c.RoundTrip(req)
	if err != nil {
		return nil, errors.Wrap(err, "HTTP request failed")
	}
	defer resp.Body.Close()

	if resp.StatusCode != 200 {
		msg := extractErrorMessage(resp.Body)
		if msg == "" {
			msg = fmt.Sprintf("Unable to call RWX API - %s", resp.Status)
		}

		return nil, errors.New(msg)
	}

	return &DeleteVarResult{}, nil
}

func (c Client) CreateVaultOidcToken(cfg CreateVaultOidcTokenConfig) (*CreateVaultOidcTokenResult, error) {
	endpoint := "/mint/api/vaults/oidc_tokens"

	encodedBody, err := json.Marshal(cfg)
	if err != nil {
		return nil, errors.Wrap(err, "unable to encode as JSON")
	}

	req, err := http.NewRequest(http.MethodPost, endpoint, bytes.NewBuffer(encodedBody))
	if err != nil {
		return nil, errors.Wrap(err, "unable to create new HTTP request")
	}

	req.Header.Set("Content-Type", "application/json")

	resp, err := c.RoundTrip(req)
	if err != nil {
		return nil, errors.Wrap(err, "HTTP request failed")
	}
	defer resp.Body.Close()

	if resp.StatusCode != 201 {
		msg := extractErrorMessage(resp.Body)
		if msg == "" {
			msg = fmt.Sprintf("Unable to call RWX API - %s", resp.Status)
		}

		return nil, errors.New(msg)
	}

	result := CreateVaultOidcTokenResult{}
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return nil, errors.Wrap(err, "unable to parse API response")
	}

	return &result, nil
}

func (c Client) ListVaultOidcTokens(cfg ListVaultOidcTokensConfig) (*ListVaultOidcTokensResult, error) {
	endpoint := fmt.Sprintf("/mint/api/vaults/%s/oidc_tokens", url.PathEscape(cfg.VaultID))
	req, err := http.NewRequest(http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, errors.Wrap(err, "unable to create new HTTP request")
	}

	resp, err := c.RoundTrip(req)
	if err != nil {
		return nil, errors.Wrap(err, "HTTP request failed")
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		msg := extractErrorMessage(resp.Body)
		if msg == "" {
			msg = fmt.Sprintf("Unable to call RWX API - %s", resp.Status)
		}
		return nil, errors.New(msg)
	}

	result := ListVaultOidcTokensResult{}
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return nil, errors.Wrap(err, "unable to parse API response")
	}
	return &result, nil
}

func (c Client) ShowVaultOidcToken(cfg ShowVaultOidcTokenConfig) (*ShowVaultOidcTokenResult, error) {
	endpoint := fmt.Sprintf("/mint/api/vaults/%s/oidc_tokens/%s", url.PathEscape(cfg.VaultID), url.PathEscape(cfg.TokenID))
	req, err := http.NewRequest(http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, errors.Wrap(err, "unable to create new HTTP request")
	}

	resp, err := c.RoundTrip(req)
	if err != nil {
		return nil, errors.Wrap(err, "HTTP request failed")
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		msg := extractErrorMessage(resp.Body)
		if msg == "" {
			msg = fmt.Sprintf("Unable to call RWX API - %s", resp.Status)
		}
		return nil, errors.New(msg)
	}

	result := ShowVaultOidcTokenResult{}
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return nil, errors.Wrap(err, "unable to parse API response")
	}
	return &result, nil
}

func (c Client) UpdateVaultOidcToken(cfg UpdateVaultOidcTokenConfig) (*UpdateVaultOidcTokenResult, error) {
	endpoint := fmt.Sprintf("/mint/api/vaults/%s/oidc_tokens/%s", url.PathEscape(cfg.VaultID), url.PathEscape(cfg.TokenID))
	body := struct {
		Name     string `json:"name,omitempty"`
		Audience string `json:"audience,omitempty"`
	}{Name: cfg.Name, Audience: cfg.Audience}
	encodedBody, err := json.Marshal(body)
	if err != nil {
		return nil, errors.Wrap(err, "unable to encode as JSON")
	}

	req, err := http.NewRequest(http.MethodPatch, endpoint, bytes.NewBuffer(encodedBody))
	if err != nil {
		return nil, errors.Wrap(err, "unable to create new HTTP request")
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := c.RoundTrip(req)
	if err != nil {
		return nil, errors.Wrap(err, "HTTP request failed")
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		msg := extractErrorMessage(resp.Body)
		if msg == "" {
			msg = fmt.Sprintf("Unable to call RWX API - %s", resp.Status)
		}
		return nil, errors.New(msg)
	}

	result := UpdateVaultOidcTokenResult{}
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return nil, errors.Wrap(err, "unable to parse API response")
	}
	return &result, nil
}

func (c Client) DeleteVaultOidcToken(cfg DeleteVaultOidcTokenConfig) (*DeleteVaultOidcTokenResult, error) {
	endpoint := fmt.Sprintf("/mint/api/vaults/%s/oidc_tokens/%s", url.PathEscape(cfg.VaultID), url.PathEscape(cfg.TokenID))
	req, err := http.NewRequest(http.MethodDelete, endpoint, nil)
	if err != nil {
		return nil, errors.Wrap(err, "unable to create new HTTP request")
	}

	resp, err := c.RoundTrip(req)
	if err != nil {
		return nil, errors.Wrap(err, "HTTP request failed")
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		msg := extractErrorMessage(resp.Body)
		if msg == "" {
			msg = fmt.Sprintf("Unable to call RWX API - %s", resp.Status)
		}
		return nil, errors.New(msg)
	}

	return &DeleteVaultOidcTokenResult{}, nil
}

func (c Client) GetPackageVersions() (*PackageVersionsResult, error) {
	endpoint := "/mint/api/leaves"

	req, err := http.NewRequest(http.MethodGet, endpoint, bytes.NewBuffer([]byte{}))
	if err != nil {
		return nil, errors.Wrap(err, "unable to create new HTTP request")
	}

	resp, err := c.RoundTrip(req)
	if err != nil {
		return nil, errors.Wrap(err, "HTTP request failed")
	}
	defer resp.Body.Close()

	if resp.StatusCode != 200 {
		msg := extractErrorMessage(resp.Body)
		if msg == "" {
			msg = fmt.Sprintf("Unable to call RWX API - %s", resp.Status)
		}
		return nil, errors.New(msg)
	}

	respBody := PackageVersionsResult{}
	if err := json.NewDecoder(resp.Body).Decode(&respBody); err != nil {
		return nil, errors.Wrap(err, "unable to parse API response")
	}

	return &respBody, nil
}

// UploadPackage uploads a zipped package to the RWX package registry and
// returns the content digest assigned by the server.
func (c Client) UploadPackage(cfg UploadPackageConfig) (*UploadPackageResult, error) {
	endpoint := "/mint/api/leaves"

	var body bytes.Buffer
	form := multipart.NewWriter(&body)

	part, err := form.CreateFormFile("file", cfg.FileName)
	if err != nil {
		return nil, errors.Wrap(err, "unable to build multipart form")
	}

	if _, err := io.Copy(part, cfg.Contents); err != nil {
		return nil, errors.Wrap(err, "unable to write package contents")
	}

	if err := form.Close(); err != nil {
		return nil, errors.Wrap(err, "unable to finalize multipart form")
	}

	req, err := http.NewRequest(http.MethodPost, endpoint, &body)
	if err != nil {
		return nil, errors.Wrap(err, "unable to create new HTTP request")
	}

	req.Header.Set("Content-Type", form.FormDataContentType())
	req.Header.Set("Accept", "application/json")

	resp, err := c.RoundTrip(req)
	if err != nil {
		return nil, errors.Wrap(err, "HTTP request failed")
	}
	defer resp.Body.Close()

	// Package validation failures (missing rwx-package.yml or README.md, invalid
	// YAML, a name owned by another organization, ...) come back as
	// {"error": "..."} and are surfaced verbatim to the user.
	result := UploadPackageResult{}
	if err := decodeResponseJSON(resp, &result); err != nil {
		return nil, err
	}

	return &result, nil
}

func (c Client) PublishPackage(digest string) error {
	body, err := json.Marshal(map[string]string{"digest": digest})
	if err != nil {
		return errors.Wrap(err, "unable to encode package digest")
	}
	req, err := http.NewRequest(http.MethodPost, "/mint/api/leaves/publish", bytes.NewReader(body))
	if err != nil {
		return errors.Wrap(err, "unable to create new HTTP request")
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	resp, err := c.RoundTrip(req)
	if err != nil {
		return errors.Wrap(err, "HTTP request failed")
	}
	defer resp.Body.Close()
	return decodeResponseJSON(resp, &struct{}{})
}

func (c Client) GetPackageDocumentation(packageName string) (*PackageDocumentationResult, error) {
	endpoint := fmt.Sprintf("/mint/api/leaves/%s/documentation", packageName)

	req, err := http.NewRequest(http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, errors.Wrap(err, "unable to create new HTTP request")
	}

	resp, err := c.RoundTrip(req)
	if err != nil {
		return nil, errors.Wrap(err, "HTTP request failed")
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusNotFound {
		return nil, ErrNotFound
	}

	if resp.StatusCode != 200 {
		msg := extractErrorMessage(resp.Body)
		if msg == "" {
			msg = fmt.Sprintf("Unable to call RWX API - %s", resp.Status)
		}
		return nil, errors.New(msg)
	}

	respBody := PackageDocumentationResult{}
	if err := json.NewDecoder(resp.Body).Decode(&respBody); err != nil {
		return nil, errors.Wrap(err, "unable to parse API response")
	}

	return &respBody, nil
}

func (c Client) GetDefaultBase() (DefaultBaseResult, error) {
	endpoint := "/mint/api/base/default"
	result := DefaultBaseResult{}

	req, err := http.NewRequest(http.MethodGet, endpoint, nil)
	if err != nil {
		return result, errors.Wrap(err, "unable to create new HTTP request")
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")

	resp, err := c.RoundTrip(req)
	if err != nil {
		return result, errors.Wrap(err, "HTTP request failed")
	}
	defer resp.Body.Close()

	if err = decodeResponseJSON(resp, &result); err != nil {
		return result, err
	}

	return result, nil
}

func (c Client) StartImagePush(cfg StartImagePushConfig) (StartImagePushResult, error) {
	endpoint := "/mint/api/images/pushes"
	result := StartImagePushResult{}

	encodedBody, err := json.Marshal(cfg)
	if err != nil {
		return result, errors.Wrap(err, "unable to encode as JSON")
	}

	req, err := http.NewRequest(http.MethodPost, endpoint, bytes.NewBuffer(encodedBody))
	if err != nil {
		return result, errors.Wrap(err, "unable to create new HTTP request")
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")

	resp, err := c.RoundTrip(req)
	if err != nil {
		return result, errors.Wrap(err, "HTTP request failed")
	}
	defer resp.Body.Close()

	if err = decodeResponseJSON(resp, &result); err != nil {
		return result, err
	}

	return result, nil
}

func (c Client) ImagePushStatus(pushID string) (ImagePushStatusResult, error) {
	endpoint := "/mint/api/images/pushes/" + url.PathEscape(pushID)
	result := ImagePushStatusResult{}

	req, err := http.NewRequest(http.MethodGet, endpoint, nil)
	if err != nil {
		return result, errors.Wrap(err, "unable to create new HTTP request")
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")

	resp, err := c.RoundTrip(req)
	if err != nil {
		return result, errors.Wrap(err, "HTTP request failed")
	}
	defer resp.Body.Close()

	if err = decodeResponseJSON(resp, &result); err != nil {
		return result, err
	}

	return result, nil
}

func (c Client) TaskKeyStatus(cfg TaskKeyStatusConfig) (TaskStatusResult, error) {
	params := url.Values{}
	params.Set("run_id", cfg.RunID)
	params.Set("task_key", cfg.TaskKey)
	endpoint := "/mint/api/results/task_status?" + params.Encode()
	result := TaskStatusResult{}

	req, err := http.NewRequest(http.MethodGet, endpoint, nil)
	if err != nil {
		return result, errors.Wrap(err, "unable to create new HTTP request")
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")

	resp, err := c.RoundTrip(req)
	if err != nil {
		return result, errors.Wrap(err, "HTTP request failed")
	}
	defer resp.Body.Close()

	if err = decodeResponseJSON(resp, &result); err != nil {
		return result, err
	}

	return result, nil
}

func (c Client) TaskIDStatus(cfg TaskIDStatusConfig) (TaskStatusResult, error) {
	endpoint := fmt.Sprintf("/mint/api/results/status?id=%s", url.QueryEscape(cfg.TaskID))
	result := TaskStatusResult{}

	req, err := http.NewRequest(http.MethodGet, endpoint, nil)
	if err != nil {
		return result, errors.Wrap(err, "unable to create new HTTP request")
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")

	resp, err := c.RoundTrip(req)
	if err != nil {
		return result, errors.Wrap(err, "HTTP request failed")
	}
	defer resp.Body.Close()

	if err = decodeResponseJSON(resp, &result); err != nil {
		return result, err
	}

	return result, nil
}

func (c Client) RunStatus(cfg RunStatusConfig) (RunStatusResult, error) {
	var endpoint string
	failFast := fmt.Sprintf("%t", cfg.FailFast)
	if cfg.RunID != "" && cfg.TaskKey != "" {
		params := url.Values{}
		params.Set("run_id", cfg.RunID)
		params.Set("task_key", cfg.TaskKey)
		params.Set("fail_fast", failFast)
		endpoint = "/mint/api/results/status?" + params.Encode()
	} else if cfg.RunID != "" {
		params := url.Values{}
		params.Set("id", cfg.RunID)
		params.Set("fail_fast", failFast)
		endpoint = "/mint/api/results/status?" + params.Encode()
	} else {
		params := url.Values{}
		params.Set("fail_fast", failFast)
		if cfg.BranchName != "" {
			params.Set("branch_name", cfg.BranchName)
		}
		params.Set("repository_name", cfg.RepositoryName)
		if cfg.DefinitionPath != "" {
			params.Set("definition_path", cfg.DefinitionPath)
		}
		if cfg.CommitSha != "" {
			params.Set("commit_sha", cfg.CommitSha)
		}
		endpoint = "/mint/api/results/latest?" + params.Encode()
	}
	result := RunStatusResult{}

	req, err := http.NewRequest(http.MethodGet, endpoint, nil)
	if err != nil {
		return result, errors.Wrap(err, "unable to create new HTTP request")
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")

	resp, err := c.RoundTrip(req)
	if err != nil {
		return result, errors.Wrap(err, "HTTP request failed")
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusUnprocessableEntity {
		bodyBytes, readErr := io.ReadAll(resp.Body)
		if readErr != nil {
			return result, errors.New("Unable to call RWX API - 422 Unprocessable Entity")
		}
		if cfg.TaskKey != "" {
			if ambiguousErr := parseAmbiguousTaskKeyError(bytes.NewReader(bodyBytes), cfg.TaskKey); ambiguousErr != nil {
				return result, ambiguousErr
			}
		} else if cfg.RunID == "" {
			if ambiguousErr := parseAmbiguousDefinitionPathError(bytes.NewReader(bodyBytes)); ambiguousErr != nil {
				return result, ambiguousErr
			}
		}
		resp.Body = io.NopCloser(bytes.NewReader(bodyBytes))
	}

	if err = decodeResponseJSON(resp, &result); err != nil {
		return result, err
	}

	return result, nil
}

func (c Client) GetRunDetails(cfg RunDetailsConfig) (map[string]any, error) {
	endpoint := "/mint/api/results/" + url.PathEscape(cfg.RunID)
	params := url.Values{}
	if cfg.TaskKey != "" {
		params.Set("task_key", cfg.TaskKey)
	}
	if cfg.View != "" {
		params.Set("view", cfg.View)
	}
	if cfg.AttemptNumber != "" {
		params.Set("attempt_number", cfg.AttemptNumber)
	}
	if len(params) > 0 {
		endpoint += "?" + params.Encode()
	}

	req, err := http.NewRequest(http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, errors.Wrap(err, "unable to create new HTTP request")
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")

	resp, err := c.RoundTrip(req)
	if err != nil {
		return nil, errors.Wrap(err, "HTTP request failed")
	}
	defer resp.Body.Close()

	result := map[string]any{}
	if cfg.TaskKey != "" && cfg.AttemptNumber != "" {
		err = decodeTaskKeyResponseJSON(resp, cfg.TaskKey, &result)
	} else {
		err = decodeResponseJSON(resp, &result)
	}
	if err != nil {
		return nil, err
	}

	return result, nil
}

func (c Client) GetRunPrompt(runID string) (string, error) {
	endpoint := fmt.Sprintf("/mint/api/results/prompt?id=%s", url.QueryEscape(runID))

	req, err := http.NewRequest(http.MethodGet, endpoint, nil)
	if err != nil {
		return "", errors.Wrap(err, "unable to create new HTTP request")
	}
	req.Header.Set("Accept", "text/plain")
	req.Header.Set("X-RWX-Prompt-Presentation", "cli")

	resp, err := c.RoundTrip(req)
	if err != nil {
		return "", errors.Wrap(err, "HTTP request failed")
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		errMsg := extractErrorMessage(resp.Body)
		if errMsg == "" {
			errMsg = fmt.Sprintf("Unable to call RWX API - %s", resp.Status)
		}
		if resp.StatusCode == http.StatusNotFound {
			return "", errors.Wrap(ErrNotFound, errMsg)
		}
		return "", errors.New(errMsg)
	}

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return "", errors.Wrap(err, "unable to read response body")
	}

	return string(body), nil
}

func (c Client) GetRunPromptByTaskKey(runID, taskKey string) (string, error) {
	params := url.Values{}
	params.Set("run_id", runID)
	params.Set("task_key", taskKey)
	endpoint := "/mint/api/results/prompt?" + params.Encode()

	req, err := http.NewRequest(http.MethodGet, endpoint, nil)
	if err != nil {
		return "", errors.Wrap(err, "unable to create new HTTP request")
	}
	req.Header.Set("Accept", "text/plain")
	req.Header.Set("X-RWX-Prompt-Presentation", "cli")

	resp, err := c.RoundTrip(req)
	if err != nil {
		return "", errors.Wrap(err, "HTTP request failed")
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusUnprocessableEntity {
		bodyBytes, readErr := io.ReadAll(resp.Body)
		if readErr != nil {
			return "", errors.New("Unable to call RWX API - 422 Unprocessable Entity")
		}
		if ambiguousErr := parseAmbiguousTaskKeyError(bytes.NewReader(bodyBytes), taskKey); ambiguousErr != nil {
			return "", ambiguousErr
		}
		return "", errors.New(string(bodyBytes))
	}

	if resp.StatusCode != http.StatusOK {
		errMsg := extractErrorMessage(resp.Body)
		if errMsg == "" {
			errMsg = fmt.Sprintf("Unable to call RWX API - %s", resp.Status)
		}
		if resp.StatusCode == http.StatusNotFound {
			return "", errors.Wrap(ErrNotFound, errMsg)
		}
		return "", errors.New(errMsg)
	}

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return "", errors.Wrap(err, "unable to read response body")
	}

	return string(body), nil
}

func (c Client) GetLogDownloadRequest(taskId string) (LogDownloadRequestResult, error) {
	params := url.Values{}
	params.Set("id", taskId)
	endpoint := "/mint/api/log_download?" + params.Encode()
	result := LogDownloadRequestResult{}

	req, err := http.NewRequest(http.MethodGet, endpoint, nil)
	if err != nil {
		return result, errors.Wrap(err, "unable to create new HTTP request")
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")

	resp, err := c.RoundTrip(req)
	if err != nil {
		return result, errors.Wrap(err, "HTTP request failed")
	}
	defer resp.Body.Close()

	if err = decodeResponseJSON(resp, &result); err != nil {
		return result, err
	}

	return result, nil
}

func (c Client) GetLogDownloadRequestByTaskKey(runID, taskKey string) (LogDownloadRequestResult, error) {
	params := url.Values{}
	params.Set("run_id", runID)
	params.Set("task_key", taskKey)
	endpoint := "/mint/api/log_download?" + params.Encode()
	result := LogDownloadRequestResult{}

	req, err := http.NewRequest(http.MethodGet, endpoint, nil)
	if err != nil {
		return result, errors.Wrap(err, "unable to create new HTTP request")
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")

	resp, err := c.RoundTrip(req)
	if err != nil {
		return result, errors.Wrap(err, "HTTP request failed")
	}
	defer resp.Body.Close()

	if err = decodeTaskKeyResponseJSON(resp, taskKey, &result); err != nil {
		return result, err
	}

	return result, nil
}

func (c Client) DownloadLogs(request LogDownloadRequestResult, maxRetryDurationSeconds ...int) ([]byte, error) {
	maxRetryDuration := 30 * time.Second
	if len(maxRetryDurationSeconds) > 0 && maxRetryDurationSeconds[0] > 0 {
		maxRetryDuration = time.Duration(maxRetryDurationSeconds[0]) * time.Second
	}
	const initialBackoff = 1 * time.Second

	startTime := time.Now()
	backoff := initialBackoff
	attempt := 0

	var lastErr error

	for {
		attempt++

		// need to recreate for each attempt since body readers are consumed
		var req *http.Request
		var err error

		formData := url.Values{}
		formData.Set("token", request.Token)
		formData.Set("filename", request.Filename)
		formData.Set("contents", request.Contents)
		encodedBody := formData.Encode()

		req, err = http.NewRequest(http.MethodPost, request.URL, strings.NewReader(encodedBody))
		if err != nil {
			return nil, errors.Wrap(err, "unable to create new HTTP request")
		}
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Accept", "application/octet-stream")

		// Use http.DefaultClient directly since the logs will come from a task server URL rather than Cloud
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			lastErr = errors.Wrap(err, "HTTP request failed")

			if time.Since(startTime) >= maxRetryDuration {
				return nil, errors.Wrapf(lastErr, "failed after %d attempts over %v", attempt, time.Since(startTime).Round(time.Second))
			}

			time.Sleep(backoff)
			backoff *= 2
			if backoff > 5*time.Second {
				backoff = 5 * time.Second
			}
			continue
		}

		if resp.StatusCode >= 200 && resp.StatusCode < 300 {
			defer resp.Body.Close()
			logBytes, err := io.ReadAll(resp.Body)
			if err != nil {
				return nil, errors.Wrap(err, "unable to read response body")
			}
			return logBytes, nil
		}

		bodyBytes, _ := io.ReadAll(resp.Body)
		resp.Body.Close()

		// Don't retry on 4xx errors
		if resp.StatusCode >= 400 && resp.StatusCode < 500 {
			errMsg := extractErrorMessage(bytes.NewReader(bodyBytes))
			if errMsg == "" {
				errMsg = fmt.Sprintf("Unable to download logs - %s", resp.Status)
			}
			return nil, errors.New(errMsg)
		}

		// Retry on 5xx errors - task server may be waking up
		errMsg := extractErrorMessage(bytes.NewReader(bodyBytes))
		if errMsg == "" {
			errMsg = fmt.Sprintf("Unable to download logs - %s", resp.Status)
		}
		lastErr = errors.New(errMsg)

		if time.Since(startTime) >= maxRetryDuration {
			return nil, errors.Wrapf(lastErr, "failed after %d attempts over %v", attempt, time.Since(startTime).Round(time.Second))
		}

		time.Sleep(backoff)
		backoff *= 2
		if backoff > 5*time.Second {
			backoff = 5 * time.Second
		}
	}
}

// decodeArtifactDownloadsResult parses the artifact_downloads (list) response, tolerating both
// the legacy bare JSON array and the newer envelope object carrying a polling retry hint.
func decodeArtifactDownloadsResult(r io.Reader) (ArtifactDownloadsResult, error) {
	body, err := io.ReadAll(r)
	if err != nil {
		return ArtifactDownloadsResult{}, errors.Wrap(err, "unable to read API response")
	}

	if trimmed := bytes.TrimLeft(body, " \t\r\n"); len(trimmed) > 0 && trimmed[0] == '[' {
		var results []ArtifactDownloadRequestResult
		if err := json.Unmarshal(body, &results); err != nil {
			return ArtifactDownloadsResult{}, errors.Wrap(err, "unable to parse API response")
		}
		return ArtifactDownloadsResult{ArtifactDownloads: results}, nil
	}

	var result ArtifactDownloadsResult
	if err := json.Unmarshal(body, &result); err != nil {
		return ArtifactDownloadsResult{}, errors.Wrap(err, "unable to parse API response")
	}
	return result, nil
}

func (c Client) GetAllArtifactDownloadRequests(taskId string) (ArtifactDownloadsResult, error) {
	params := url.Values{}
	params.Set("task_id", taskId)
	endpoint := "/mint/api/artifact_downloads?" + params.Encode()

	req, err := http.NewRequest(http.MethodGet, endpoint, nil)
	if err != nil {
		return ArtifactDownloadsResult{}, errors.Wrap(err, "unable to create new HTTP request")
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")

	resp, err := c.RoundTrip(req)
	if err != nil {
		return ArtifactDownloadsResult{}, errors.Wrap(err, "HTTP request failed")
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		errMsg := extractErrorMessage(resp.Body)
		if errMsg == "" {
			errMsg = fmt.Sprintf("Unable to call RWX API - %s", resp.Status)
		}
		if resp.StatusCode == http.StatusNotFound {
			return ArtifactDownloadsResult{}, errors.Wrap(ErrNotFound, errMsg)
		}
		return ArtifactDownloadsResult{}, errors.New(errMsg)
	}

	return decodeArtifactDownloadsResult(resp.Body)
}

func (c Client) GetAllArtifactDownloadRequestsByTaskKey(runID, taskKey string) (ArtifactDownloadsResult, error) {
	params := url.Values{}
	params.Set("run_id", runID)
	params.Set("task_key", taskKey)
	endpoint := "/mint/api/artifact_downloads?" + params.Encode()

	req, err := http.NewRequest(http.MethodGet, endpoint, nil)
	if err != nil {
		return ArtifactDownloadsResult{}, errors.Wrap(err, "unable to create new HTTP request")
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")

	resp, err := c.RoundTrip(req)
	if err != nil {
		return ArtifactDownloadsResult{}, errors.Wrap(err, "HTTP request failed")
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusUnprocessableEntity {
		bodyBytes, readErr := io.ReadAll(resp.Body)
		if readErr != nil {
			return ArtifactDownloadsResult{}, errors.New("Unable to call RWX API - 422 Unprocessable Entity")
		}
		if ambiguousErr := parseAmbiguousTaskKeyError(bytes.NewReader(bodyBytes), taskKey); ambiguousErr != nil {
			return ArtifactDownloadsResult{}, ambiguousErr
		}
		resp.Body = io.NopCloser(bytes.NewReader(bodyBytes))
	}

	if resp.StatusCode != http.StatusOK {
		errMsg := extractErrorMessage(resp.Body)
		if errMsg == "" {
			errMsg = fmt.Sprintf("Unable to call RWX API - %s", resp.Status)
		}
		if resp.StatusCode == http.StatusNotFound {
			return ArtifactDownloadsResult{}, errors.Wrap(ErrNotFound, errMsg)
		}
		return ArtifactDownloadsResult{}, errors.New(errMsg)
	}

	return decodeArtifactDownloadsResult(resp.Body)
}

func (c Client) GetArtifactDownloadRequest(taskId, artifactKey string) (ArtifactDownloadRequestResult, error) {
	params := url.Values{}
	params.Set("task_id", taskId)
	params.Set("key", artifactKey)
	endpoint := fmt.Sprintf("/mint/api/artifact_download?%s", params.Encode())
	result := ArtifactDownloadRequestResult{}

	req, err := http.NewRequest(http.MethodGet, endpoint, nil)
	if err != nil {
		return result, errors.Wrap(err, "unable to create new HTTP request")
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")

	resp, err := c.RoundTrip(req)
	if err != nil {
		return result, errors.Wrap(err, "HTTP request failed")
	}
	defer resp.Body.Close()

	if err = decodeResponseJSON(resp, &result); err != nil {
		return result, err
	}

	return result, nil
}

func (c Client) GetArtifactDownloadRequestByTaskKey(runID, taskKey, artifactKey string) (ArtifactDownloadRequestResult, error) {
	params := url.Values{}
	params.Set("run_id", runID)
	params.Set("task_key", taskKey)
	params.Set("key", artifactKey)
	endpoint := fmt.Sprintf("/mint/api/artifact_download?%s", params.Encode())
	result := ArtifactDownloadRequestResult{}

	req, err := http.NewRequest(http.MethodGet, endpoint, nil)
	if err != nil {
		return result, errors.Wrap(err, "unable to create new HTTP request")
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")

	resp, err := c.RoundTrip(req)
	if err != nil {
		return result, errors.Wrap(err, "HTTP request failed")
	}
	defer resp.Body.Close()

	if err = decodeTaskKeyResponseJSON(resp, taskKey, &result); err != nil {
		return result, err
	}

	return result, nil
}

func (c Client) DownloadArtifact(request ArtifactDownloadRequestResult) ([]byte, error) {
	req, err := http.NewRequest(http.MethodGet, request.URL, nil)
	if err != nil {
		return nil, errors.Wrap(err, "unable to create new HTTP request")
	}
	req.Header.Set("Accept", "application/octet-stream")

	// Use http.DefaultClient directly since the artifact will come from storage (S3, etc.)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, errors.Wrap(err, "HTTP request failed")
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		artifactBytes, err := io.ReadAll(resp.Body)
		if err != nil {
			return nil, errors.Wrap(err, "unable to read response body")
		}
		return artifactBytes, nil
	}

	bodyBytes, _ := io.ReadAll(resp.Body)
	errMsg := extractErrorMessage(bytes.NewReader(bodyBytes))
	if errMsg == "" {
		errMsg = fmt.Sprintf("Unable to download artifact - %s", resp.Status)
	}
	return nil, errors.New(errMsg)
}

func (c Client) CancelRun(runID, scopedToken string) error {
	if runID == "" {
		return errors.New("missing runID")
	}

	endpoint := fmt.Sprintf("/mint/api/runs/%s/cancel", url.PathEscape(runID))
	req, err := http.NewRequest(http.MethodPost, endpoint, nil)
	if err != nil {
		return errors.Wrap(err, "unable to create new HTTP request")
	}

	if scopedToken != "" {
		req.Header.Set("Authorization", fmt.Sprintf("Bearer %s", scopedToken))
	}

	resp, err := c.RoundTrip(req)
	if err != nil {
		return errors.Wrap(err, "HTTP request failed")
	}
	defer resp.Body.Close()

	if resp.StatusCode != 200 {
		msg := extractErrorMessage(resp.Body)
		if msg == "" {
			msg = fmt.Sprintf("Unable to call RWX API - %s", resp.Status)
		}
		return errors.New(msg)
	}

	return nil
}

func (c Client) ListSandboxRuns(retryProgress io.Writer) (*ListSandboxRunsResult, error) {
	result, err := c.ListRuns(ListRunsConfig{
		ResultStatuses:    []string{"sandboxed"},
		ExecutionStatuses: []string{"in_progress"},
		MyRuns:            true,
		RetryProgress:     retryProgress,
	})
	if err != nil {
		return nil, err
	}

	return &ListSandboxRunsResult{Runs: result.Runs}, nil
}

func (c Client) GetSandboxInitTemplate() (SandboxInitTemplateResult, error) {
	endpoint := "/mint/api/sandbox_init_template"
	result := SandboxInitTemplateResult{}

	req, err := http.NewRequest(http.MethodGet, endpoint, nil)
	if err != nil {
		return result, errors.Wrap(err, "unable to create new HTTP request")
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")

	resp, err := c.RoundTrip(req)
	if err != nil {
		return result, errors.Wrap(err, "HTTP request failed")
	}
	defer resp.Body.Close()

	if err = decodeResponseJSON(resp, &result); err != nil {
		return result, err
	}

	return result, nil
}

func decodeResponseJSON(resp *http.Response, result any) error {
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		if result == nil {
			return nil
		}

		if err := json.NewDecoder(resp.Body).Decode(result); err != nil {
			return errors.Wrap(err, "unable to parse API response")
		}
		return nil
	}

	errMsg := extractErrorMessage(resp.Body)
	if errMsg == "" {
		errMsg = fmt.Sprintf("Unable to call RWX API - %s", resp.Status)
	}

	return classifyHTTPStatusError(resp.StatusCode, errMsg)
}

// classifyHTTPStatusError returns an error wrapped with a sentinel that matches
// the HTTP status class, so CLI telemetry can distinguish user-actionable
// failures (401/403/404) from server-side issues (5xx).
func classifyHTTPStatusError(statusCode int, errMsg string) error {
	switch {
	case statusCode == http.StatusUnauthorized:
		return errors.WrapSentinel(errors.New(errMsg+"\n\n"+
			"This command requires authentication with RWX Cloud. "+
			"You can authenticate via the `rwx login` command, or supply the "+
			"`--access-token` option or `RWX_ACCESS_TOKEN` environment variable.\n\n"+
			"Once you do so, go ahead and run the command again."), errors.ErrUnauthenticated)
	case statusCode == http.StatusForbidden:
		return errors.WrapSentinel(errors.New(errMsg), errors.ErrUnauthenticated)
	case statusCode == http.StatusNotFound:
		return errors.Wrap(ErrNotFound, errMsg)
	case statusCode == http.StatusTooManyRequests:
		return &RateLimitedError{Message: errMsg}
	case statusCode >= 500 && statusCode < 600:
		return errors.WrapSentinel(errors.New(errMsg), errors.ErrInternalServerError)
	}
	return errors.New(errMsg)
}

type ErrorMessage struct {
	Message    string                `json:"message"`
	StackTrace []messages.StackEntry `json:"stack_trace,omitempty"`
	Frame      string                `json:"frame"`
	Advice     string                `json:"advice"`
}

func decodeTaskKeyResponseJSON(resp *http.Response, taskKey string, result any) error {
	if resp.StatusCode == http.StatusUnprocessableEntity {
		bodyBytes, readErr := io.ReadAll(resp.Body)
		if readErr != nil {
			return errors.New("Unable to call RWX API - 422 Unprocessable Entity")
		}
		if ambiguousErr := parseAmbiguousTaskKeyError(bytes.NewReader(bodyBytes), taskKey); ambiguousErr != nil {
			return ambiguousErr
		}
		resp.Body = io.NopCloser(bytes.NewReader(bodyBytes))
	}
	return decodeResponseJSON(resp, result)
}

func parseAmbiguousTaskKeyError(body io.Reader, taskKey string) error {
	respBody := struct {
		Error string `json:"error"`
	}{}
	if err := json.NewDecoder(body).Decode(&respBody); err != nil || respBody.Error == "" {
		return nil
	}
	return &AmbiguousTaskKeyError{
		TaskKey: taskKey,
		Message: respBody.Error,
	}
}

func parseAmbiguousDefinitionPathError(body io.Reader) error {
	respBody := struct {
		Error                   string   `json:"error"`
		MatchingDefinitionPaths []string `json:"matching_definition_paths"`
	}{}
	if err := json.NewDecoder(body).Decode(&respBody); err != nil || len(respBody.MatchingDefinitionPaths) == 0 {
		return nil
	}
	return &AmbiguousDefinitionPathError{
		Message:                 respBody.Error,
		MatchingDefinitionPaths: respBody.MatchingDefinitionPaths,
	}
}

// extractErrorMessage is a small helper function for parsing an API error message
func extractErrorMessage(reader io.Reader) string {
	errorStruct := struct {
		Error         string         `json:"error,omitempty"`
		Errors        []string       `json:"errors,omitempty"`
		ErrorMessages []ErrorMessage `json:"error_messages,omitempty"`
	}{}

	if err := json.NewDecoder(reader).Decode(&errorStruct); err != nil {
		return ""
	}

	if len(errorStruct.ErrorMessages) > 0 {
		var message strings.Builder
		for _, errorMessage := range errorStruct.ErrorMessages {
			message.WriteString("\n\n")
			message.WriteString(messages.FormatUserMessage(errorMessage.Message, errorMessage.Frame, errorMessage.StackTrace, errorMessage.Advice))
		}

		return message.String()
	}

	// Fallback to Error field
	if errorStruct.Error != "" {
		return errorStruct.Error
	}

	if len(errorStruct.Errors) > 0 {
		return strings.Join(errorStruct.Errors, "\n")
	}

	// Fallback to an empty string
	return ""
}
