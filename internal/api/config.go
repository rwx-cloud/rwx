package api

import (
	"encoding/json"
	"io"

	"github.com/rwx-cloud/rwx/internal/accesstoken"
	"github.com/rwx-cloud/rwx/internal/errors"
	"github.com/rwx-cloud/rwx/internal/versions"
)

type Config struct {
	Host                 string
	AccessToken          string
	AccessTokenBackend   accesstoken.Backend
	VersionsBackend      versions.Backend
	SkillVersionsBackend versions.Backend
}

func (c Config) Validate() error {
	if c.Host == "" {
		return errors.New("missing host")
	}

	return nil
}

type InitiateRunConfig struct {
	InitializationParameters []InitializationParameter `json:"initialization_parameters"`
	TaskDefinitions          []RwxDirectoryEntry       `json:"task_definitions"`
	RwxDirectory             []RwxDirectoryEntry       `json:"mint_directory"`
	TargetedTaskKeys         []string                  `json:"targeted_task_keys,omitempty"`
	Title                    string                    `json:"title,omitempty"`
	UseCache                 bool                      `json:"use_cache"`
	Git                      GitMetadata               `json:"git"`
	Patch                    PatchMetadata             `json:"patch"`
	CliState                 string                    `json:"cli_state,omitempty"`
}

type InitializationParameter struct {
	Key   string `json:"key"`
	Value string `json:"value"`
}

type GitMetadata struct {
	Branch    string `json:"branch,omitempty"`
	Sha       string `json:"sha,omitempty"`
	OriginUrl string `json:"origin_url,omitempty"`
}

type PatchMetadata struct {
	Sent           bool     `json:"sent"`
	LFSFiles       []string `json:"lfs_files"`
	LFSCount       int      `json:"lfs_count"`
	UntrackedFiles []string `json:"untracked_files"`
	UntrackedCount int      `json:"untracked_count"`
	ErrorMessage   string   `json:"cli_error_message,omitempty"`
	GitDirectory   bool     `json:"git_directory"`
	GitInstalled   bool     `json:"git_installed"`
}

type InitiateRunResult struct {
	RunID            string
	RunURL           string
	TargetedTaskKeys []string
	DefinitionPath   string
	Message          string

	// Deferred and the fields below it are only populated when the API returns a
	// 202 deferred response (an ephemeral org whose task servers are cold-starting).
	// The run does not exist yet; PollingURL must be polled until it does.
	Deferred       bool
	DeferredRunID  string
	PlaceholderURL string
	PollingURL     string
	ExpiresAt      string
}

func (c InitiateRunConfig) Validate() error {
	if len(c.TaskDefinitions) == 0 {
		return errors.New("no task definitions")
	}

	return nil
}

type InitiateDispatchConfig struct {
	DispatchKey string            `json:"key"`
	Params      map[string]string `json:"params"`
	Title       string            `json:"title,omitempty"`
	Ref         string            `json:"ref,omitempty"`
}

type InitiateDispatchResult struct {
	DispatchId string
}

func (c InitiateDispatchConfig) Validate() error {
	if c.DispatchKey == "" {
		return errors.New("no dispatch key was provided")
	}

	return nil
}

type GetDispatchConfig struct {
	DispatchId string
}

type GetDispatchRun = struct {
	RunID  string `json:"run_id"`
	RunUrl string `json:"run_url"`
}

type GetDispatchResult struct {
	Status string
	Error  string
	Runs   []GetDispatchRun
}

type ObtainAuthCodeConfig struct {
	Code ObtainAuthCodeCode `json:"code"`
}

type ObtainAuthCodeCode struct {
	DeviceName string `json:"device_name"`
}

type ObtainAuthCodeResult struct {
	AuthorizationUrl string `json:"authorization_url"`
	TokenUrl         string `json:"token_url"`
}

func (c ObtainAuthCodeConfig) Validate() error {
	if c.Code.DeviceName == "" {
		return errors.New("device name must be provided")
	}

	return nil
}

type AcquireTokenResult struct {
	State string `json:"state"` // consumed, expired, authorized, pending
	Token string `json:"token,omitempty"`
}

type WhoamiResult struct {
	OrganizationSlug   string  `json:"organization_slug"`
	TokenKind          string  `json:"token_kind"` // service_account, personal_access_token
	UserEmail          *string `json:"user_email,omitempty"`
	ServiceAccountName *string `json:"service_account_name,omitempty"`
	TokenDescription   *string `json:"token_description,omitempty"`
	TokenURL           *string `json:"token_url,omitempty"`
}

type DocsTokenResult struct {
	Token string `json:"token"`
}

type VaultSelector struct {
	VaultName string `json:"vault_name,omitempty"`
	VaultID   string `json:"vault_id,omitempty"`
}

type SetSecretsInVaultConfig struct {
	VaultSelector
	Secrets []Secret `json:"secrets"`
}

type Secret struct {
	Name        string  `json:"name"`
	Secret      string  `json:"secret"`
	Description *string `json:"description,omitempty"`
}

type SetSecretsInVaultResult struct {
	SetSecrets []string `json:"set_secrets"`
}

type CreateVaultConfig struct {
	Name                     string                      `json:"name"`
	Unlocked                 bool                        `json:"unlocked"`
	RepositoryPermissions    []CreateVaultRepoPermission `json:"repository_permissions"`
	ApprovalsEnabled         *bool                       `json:"approvals_enabled,omitempty"`
	RequiredApprovals        *int                        `json:"required_approvals,omitempty"`
	OpenSourceReposCanAccess *bool                       `json:"open_source_repos_can_access,omitempty"`
}

type CreateVaultRepoPermission struct {
	RepositorySlug string `json:"repository_slug"`
	BranchPattern  string `json:"branch_pattern"`
}

type CreateVaultResult struct {
	Vault Vault `json:"vault"`
}

type ListVaultsResult struct {
	Vaults []Vault `json:"vaults"`
}

type Vault struct {
	ID                       string                      `json:"id"`
	WebURL                   string                      `json:"web_url,omitempty"`
	Name                     string                      `json:"name"`
	LockStatus               string                      `json:"lock_status"`
	RepositoryPermissions    []CreateVaultRepoPermission `json:"repository_permissions"`
	OidcSubject              string                      `json:"oidc_subject"`
	ApprovalsEnabled         bool                        `json:"approvals_enabled"`
	RequiredApprovals        int                         `json:"required_approvals"`
	OpenSourceReposCanAccess bool                        `json:"open_source_repos_can_access"`
}

type ShowVaultConfig struct {
	VaultID string
}

type ShowVaultResult struct {
	Vault Vault `json:"vault"`
}

type UpdateVaultConfig struct {
	VaultID                  string                      `json:"-"`
	Name                     *string                     `json:"name,omitempty"`
	Unlocked                 *bool                       `json:"unlocked,omitempty"`
	RepositoryPermissions    []CreateVaultRepoPermission `json:"repository_permissions,omitzero"`
	ApprovalsEnabled         *bool                       `json:"approvals_enabled,omitempty"`
	RequiredApprovals        *int                        `json:"required_approvals,omitempty"`
	OpenSourceReposCanAccess *bool                       `json:"open_source_repos_can_access,omitempty"`
}

type UpdateVaultResult struct {
	Vault Vault `json:"vault"`
}

type DeleteVaultConfig struct {
	VaultID string
}

type DeleteVaultResult struct{}

type UserIdentity struct {
	ID    string `json:"id"`
	Email string `json:"email"`
}

type VaultApprover struct {
	ID    string        `json:"id"`
	Vault VaultIdentity `json:"vault"`
	User  UserIdentity  `json:"user"`
}

type ListVaultApproversConfig struct {
	VaultID string
}

type ListVaultApproversResult struct {
	Approvers []VaultApprover `json:"approvers"`
}

type AddVaultApproverConfig struct {
	VaultID string `json:"-"`
	Email   string `json:"email"`
}

type AddVaultApproverResult struct {
	Approver VaultApprover `json:"approver"`
}

type RemoveVaultApproverConfig struct {
	VaultID    string
	ApproverID string
}

type RemoveVaultApproverResult struct{}

type ServiceAccountIdentity struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type VaultServiceAccountAttachment struct {
	ID             string                 `json:"id"`
	Vault          VaultIdentity          `json:"vault"`
	ServiceAccount ServiceAccountIdentity `json:"service_account"`
	Expression     string                 `json:"expression"`
	CreatedAt      string                 `json:"created_at"`
}

type ListVaultServiceAccountAttachmentsConfig struct {
	VaultID string
}

type ListVaultServiceAccountAttachmentsResult struct {
	ServiceAccountAttachments []VaultServiceAccountAttachment `json:"service_account_attachments"`
}

type AttachVaultServiceAccountConfig struct {
	VaultID        string `json:"-"`
	ServiceAccount string `json:"service_account"`
}

type AttachVaultServiceAccountResult struct {
	ServiceAccountAttachment VaultServiceAccountAttachment `json:"service_account_attachment"`
}

type DetachVaultServiceAccountConfig struct {
	VaultID      string
	AttachmentID string
}

type DetachVaultServiceAccountResult struct{}

type VaultRepositoryPermission struct {
	ID             string        `json:"id"`
	Vault          VaultIdentity `json:"vault"`
	RepositorySlug string        `json:"repository_slug"`
	BranchPattern  string        `json:"branch_pattern"`
}

type ListVaultRepositoryPermissionsConfig struct {
	VaultID string
}

type ListVaultRepositoryPermissionsResult struct {
	RepositoryPermissions []VaultRepositoryPermission `json:"repository_permissions"`
}

type CreateVaultRepositoryPermissionConfig struct {
	VaultID        string `json:"-"`
	RepositorySlug string `json:"repository_slug"`
	BranchPattern  string `json:"branch_pattern"`
}

type CreateVaultRepositoryPermissionResult = VaultRepositoryPermission

type DeleteVaultRepositoryPermissionConfig struct {
	VaultID      string
	PermissionID string
}

type DeleteVaultRepositoryPermissionResult struct{}

type VaultAccessPrincipal struct {
	Type  string `json:"type"`
	ID    string `json:"id"`
	Email string `json:"email"`
	Name  string `json:"name"`
}

type VaultAccessGrant struct {
	ID        string               `json:"id"`
	Vault     VaultIdentity        `json:"vault"`
	Principal VaultAccessPrincipal `json:"principal"`
	ExpiresAt *string              `json:"expires_at"`
}

type ListVaultAccessGrantsConfig struct {
	VaultID string
}

type ListVaultAccessGrantsResult struct {
	AccessGrants []VaultAccessGrant `json:"access_grants"`
}

type CreateVaultAccessGrantConfig struct {
	VaultID        string  `json:"-"`
	PrincipalType  string  `json:"principal_type"`
	Email          string  `json:"email,omitempty"`
	ServiceAccount string  `json:"service_account,omitempty"`
	ExpiresAt      *string `json:"expires_at"`
}

type CreateVaultAccessGrantResult struct {
	AccessGrant VaultAccessGrant `json:"access_grant"`
}

type DeleteVaultAccessGrantConfig struct {
	VaultID string
	GrantID string
}

type DeleteVaultAccessGrantResult struct{}

type ListSecretsConfig struct {
	VaultSelector
}

type ListSecretsResult struct {
	Secrets []SecretInfo `json:"secrets"`
}

type SecretInfo struct {
	Name        string  `json:"name"`
	Description *string `json:"description"`
}

type DeleteSecretConfig struct {
	VaultSelector
	SecretName string
}

type DeleteSecretResult struct{}

type SetVarConfig struct {
	VaultSelector
	Var Var `json:"var"`
}

type Var struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

type SetVarResult struct{}

type ShowVarConfig struct {
	VaultSelector
	VarName string
}

type ShowVarResult struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

type ListVarsConfig struct {
	VaultSelector
}

type ListVarsResult struct {
	Vars []Var `json:"vars"`
}

type DeleteVarConfig struct {
	VaultSelector
	VarName string
}

type DeleteVarResult struct{}

type CreateVaultOidcTokenConfig struct {
	VaultSelector
	Name     string `json:"name,omitempty"`
	Audience string `json:"audience,omitempty"`
	Provider string `json:"provider,omitempty"`
}

type VaultIdentity struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type VaultOidcToken struct {
	ID               string        `json:"id"`
	Vault            VaultIdentity `json:"vault"`
	Name             string        `json:"name"`
	Audience         string        `json:"audience"`
	Subject          string        `json:"subject"`
	Expression       string        `json:"expression"`
	DocumentationURL string        `json:"documentation_url"`
}

type CreateVaultOidcTokenResult = VaultOidcToken

type ListVaultOidcTokensConfig struct {
	VaultID string
}

type ListVaultOidcTokensResult struct {
	OidcTokens []VaultOidcToken `json:"oidc_tokens"`
}

type ShowVaultOidcTokenConfig struct {
	VaultID string
	TokenID string
}

type ShowVaultOidcTokenResult = VaultOidcToken

type UpdateVaultOidcTokenConfig struct {
	VaultID  string
	TokenID  string
	Name     string
	Audience string
}

type UpdateVaultOidcTokenResult = VaultOidcToken

type DeleteVaultOidcTokenConfig struct {
	VaultID string
	TokenID string
}

type DeleteVaultOidcTokenResult struct{}

type ApiPackageInfo struct {
	Description string `json:"description"`
}

type PackageVersionsResult struct {
	Renames     map[string]string            `json:"renames"`
	LatestMajor map[string]string            `json:"latest_major"`
	LatestMinor map[string]map[string]string `json:"latest_minor"`
	Packages    map[string]ApiPackageInfo    `json:"packages"`
}

type UploadPackageConfig struct {
	FileName string
	Contents io.Reader
}

type UploadPackageResult struct {
	Digest string `json:"digest"`
}

type PackageDocumentationParameter struct {
	Name        string           `json:"name"`
	Required    bool             `json:"required"`
	Default     *json.RawMessage `json:"default"`
	Description string           `json:"description"`
}

type PackageDocumentationResult struct {
	Name            string                          `json:"name"`
	Version         string                          `json:"version"`
	Readme          string                          `json:"readme"`
	Description     string                          `json:"description"`
	SourceCodeUrl   string                          `json:"source_code_url"`
	IssueTrackerUrl string                          `json:"issue_tracker_url"`
	RenamedTo       *string                         `json:"renamed_to"`
	Parameters      []PackageDocumentationParameter `json:"parameters"`
}

type DefaultBaseResult struct {
	Image  string `json:"image,omitempty"`
	Config string `json:"config,omitempty"`
	Arch   string `json:"arch,omitempty"`
}

type StartImagePushConfig struct {
	TaskID      string                          `json:"task_id"`
	Image       StartImagePushConfigImage       `json:"image"`
	Credentials StartImagePushConfigCredentials `json:"credentials"`
	Compression string                          `json:"compression"`
}

type StartImagePushConfigImage struct {
	Registry   string   `json:"registry"`
	Repository string   `json:"repository"`
	Tags       []string `json:"tags"`
}

type StartImagePushConfigCredentials struct {
	Username string `json:"username"`
	Password string `json:"password"`
}

type StartImagePushResult struct {
	PushID string `json:"push_id"`
	RunURL string `json:"run_url"`
}

type ImagePushStatusResult struct {
	Status string `json:"status"`
}

type TaskKeyStatusConfig struct {
	RunID   string
	TaskKey string
}

type TaskIDStatusConfig struct {
	TaskID string
}

const (
	TaskStatusSucceeded = "succeeded"
)

type PollingResult struct {
	Completed bool `json:"completed"`
	BackoffMs *int `json:"backoff_ms,omitempty"`
}

const (
	DeferredRunStatePending = "pending"
	DeferredRunStateCreated = "created"
	DeferredRunStateExpired = "expired"
)

type DeferredRunStatusResult struct {
	State         string        `json:"state"`
	RunID         string        `json:"run_id,omitempty"`
	RunURL        string        `json:"run_url,omitempty"`
	FailureReason string        `json:"failure_reason,omitempty"`
	Polling       PollingResult `json:"polling"`
}

type TaskStatus struct {
	Result string `json:"result"`
}

type TaskStatusResult struct {
	Status  *TaskStatus   `json:"task_status,omitempty"`
	TaskID  string        `json:"task_id,omitempty"`
	Polling PollingResult `json:"polling"`
}

type LogDownloadRequestResult struct {
	URL      string `json:"url"`
	Token    string `json:"token"`
	Filename string `json:"filename"`
	Contents string `json:"contents"`
	RunID    string `json:"run_id"`
}

type ArtifactDownloadRequestResult struct {
	URL         string         `json:"url"`
	Filename    string         `json:"filename"`
	SizeInBytes int64          `json:"size_in_bytes"`
	Kind        string         `json:"kind"`
	Key         string         `json:"key"`
	Polling     *PollingResult `json:"polling,omitempty"`
}

// ArtifactDownloadsResult is the envelope Cloud returns from the artifact_downloads (list)
// endpoint for clients that support polling. Older Cloud returns a bare array, which is decoded
// into ArtifactDownloads with a nil Polling.
type ArtifactDownloadsResult struct {
	ArtifactDownloads []ArtifactDownloadRequestResult `json:"artifact_downloads"`
	Polling           *PollingResult                  `json:"polling,omitempty"`
}

type RunStatusConfig struct {
	RunID          string
	TaskKey        string
	BranchName     string
	RepositoryName string
	DefinitionPath string
	CommitSha      string
	FailFast       bool
}

type RunDetailsConfig struct {
	RunID         string
	TaskKey       string
	View          string
	AttemptNumber string
}

// PollingRunStatus is the minimal status object returned by the results
// status/latest polling endpoint (keyed `run_status`); the CLI reads only the
// result from it. It is intentionally a separate type from the richer shared
// RunStatus returned by the runs index and results details, whose status object
// has a different shape.
type PollingRunStatus struct {
	Result string `json:"result"`
}

// A subtask retry can supersede an attempt before the new task ID is visible.
// Synthetic run tasks have no user-facing key.
type TaskReplacement struct {
	TaskID  string `json:"task_id,omitempty"`
	TaskKey string `json:"task_key,omitempty"`
}

type RunStatusResult struct {
	Status          *PollingRunStatus `json:"run_status,omitempty"`
	TaskStatus      *TaskStatus       `json:"task_status,omitempty"`
	TaskReplacement *TaskReplacement  `json:"task_replacement,omitempty"`
	RunID           string            `json:"run_id,omitempty"`
	RunURL          string            `json:"run_url,omitempty"`
	TaskID          string            `json:"task_id,omitempty"`
	TaskURL         string            `json:"task_url,omitempty"`
	Commit          *string           `json:"commit_sha,omitempty"`
	Polling         PollingResult     `json:"polling"`
}

type AmbiguousTaskKeyError struct {
	TaskKey string
	Message string
}

func (e *AmbiguousTaskKeyError) Error() string {
	return e.Message
}

func (e *AmbiguousTaskKeyError) Unwrap() error {
	return errors.ErrAmbiguousTaskKey
}

type AmbiguousDefinitionPathError struct {
	Message                 string
	MatchingDefinitionPaths []string
}

func (e *AmbiguousDefinitionPathError) Error() string {
	return e.Message
}

func (e *AmbiguousDefinitionPathError) Unwrap() error {
	return errors.ErrAmbiguousDefinitionPath
}

type SandboxInitTemplateResult struct {
	Template string `json:"template"`
}

type ListSandboxRunsResult struct {
	Runs []RunSummary `json:"runs"`
}

// RunStatus is the shared status object returned by both the runs index (under
// `status`) and results details, where the two are kept identical. The CLI
// prefers this nested object over the legacy flat status fields in the payload.
type RunStatus struct {
	Result            string `json:"result"`
	Execution         string `json:"execution"`
	WaitingSubStatus  string `json:"waiting_sub_status"`
	AbortedSubStatus  string `json:"aborted_sub_status"`
	FinishedSubStatus string `json:"finished_sub_status"`
}

// RunSummary is one entry of the runs index payload.
type RunSummary struct {
	ID                      string    `json:"id"`
	Status                  RunStatus `json:"status"`
	StartedAt               *string   `json:"started_at"`
	CompletedAt             *string   `json:"completed_at"`
	CreatedAt               *string   `json:"created_at"`
	CompletedRuntimeSeconds *float64  `json:"completed_runtime_seconds"`
	RepositoryName          string    `json:"repository_name"`
	Branch                  string    `json:"branch"`
	Tag                     *string   `json:"tag"`
	CommitSha               string    `json:"commit_sha"`
	DefinitionPath          string    `json:"definition_path"`
	Trigger                 string    `json:"trigger"`
	Title                   string    `json:"title"`
	RunURL                  string    `json:"run_url"`
	// CliState is only populated for requests made by the RWX CLI, so it is optional.
	CliState *string `json:"cli_state,omitempty"`
}

// ListRunsPagination is the keyset-pagination envelope from the index. NextCursor
// is nil on the final page; Limit echoes the server-applied page size.
type ListRunsPagination struct {
	NextCursor *string `json:"next_cursor"`
	Limit      int     `json:"limit"`
}

// RunFilterSuggestion is a near-miss hint for an open-ended filter value on a
// successful (200) response. Distinct from RunFilterValidationEntry (the 400
// status-filter error leaf): `suggestions` here is a list, and there is no
// `valid_values` because the filter dictionary is open-ended.
type RunFilterSuggestion struct {
	Value       string   `json:"value"`
	Suggestions []string `json:"suggestions"`
}

// ListRunsResult is the decoded runs index response. Suggestions is keyed by the
// plural filter name (e.g. "branch_names") and is omitted when there is no
// near-miss; it is non-fatal and may appear even when Runs is non-empty.
type ListRunsResult struct {
	Runs        []RunSummary                     `json:"runs"`
	Pagination  ListRunsPagination               `json:"pagination"`
	Suggestions map[string][]RunFilterSuggestion `json:"suggestions,omitempty"`
	MyRunsHint  string                           `json:"my_runs_hint,omitempty"`
}

// ListRunsConfig holds the runs index filters plus pagination. Status values are
// intentionally not validated client-side: the server owns the enum and returns a
// structured 400 (with the valid values and a suggested correction) on a bad
// value, so the CLI keeps no copy of the set that could drift out of sync.
type ListRunsConfig struct {
	RepositoryNames   []string
	Branches          []string
	CommitShas        []string
	DefinitionPaths   []string
	ResultStatuses    []string
	ExecutionStatuses []string
	MyRuns            bool
	Limit             int
	Cursor            string

	// RetryProgress, when non-nil, receives a one-line notice before each
	// backoff sleep so a caller paging many pages can show that a rate-limited
	// or transient retry is underway rather than appearing hung. It is not part
	// of the request and is ignored by queryParams.
	RetryProgress io.Writer
}

type CreateSandboxTokenConfig struct {
	RunID            string `json:"run_id"`
	ExpiresInSeconds int    `json:"expires_in_seconds,omitempty"`
}

type CreateSandboxTokenResult struct {
	Token     string `json:"token"`
	ExpiresAt string `json:"expires_at"`
	RunID     string `json:"run_id"`
}
