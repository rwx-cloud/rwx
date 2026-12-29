package cli

import (
	"context"
	"io"

	"github.com/rwx-cloud/rwx/internal/api"
	"github.com/rwx-cloud/rwx/internal/ssh"

	gossh "golang.org/x/crypto/ssh"
)

type APIClient interface {
	AccessToken() (string, error)
	GetPermissionCatalog(api.GetPermissionCatalogConfig) (*api.PermissionCatalog, error)
	GetGroupPermissions(string) (*api.GroupPermissionsResult, error)
	ReplaceGroupPermissions(string, []api.Permission) (*api.GroupPermissionsResult, error)
	ListServiceAccounts(api.ListServiceAccountsConfig) (*api.ListServiceAccountsResult, error)
	ShowServiceAccount(string) (*api.ServiceAccountResult, error)
	CreateServiceAccount(api.CreateServiceAccountConfig) (*api.CreateServiceAccountResult, error)
	UpdateServiceAccount(api.UpdateServiceAccountConfig) (*api.ServiceAccountResult, error)
	DeactivateServiceAccount(string) error
	GetServiceAccountPermissions(string) (*api.ServiceAccountPermissionsResult, error)
	ReplaceServiceAccountPermissions(api.ReplaceServiceAccountPermissionsConfig) (*api.ServiceAccountPermissionsResult, error)
	GetSkillContent() (string, error)
	GetSkillSnapshot() (*api.SkillSnapshot, error)
	GetSkillLatestVersion() (string, error)
	AttachDebugSession(api.AttachDebugSessionConfig) (api.DebugSessionSummary, error)
	GetDebugConnectionInfo(api.GetDebugConnectionInfoConfig) (api.DebugConnectionInfo, error)
	GetSandboxConnectionInfo(runID, scopedToken string) (api.SandboxConnectionInfo, error)
	CreateSandboxToken(api.CreateSandboxTokenConfig) (*api.CreateSandboxTokenResult, error)
	GetDispatch(api.GetDispatchConfig) (*api.GetDispatchResult, error)
	InitiateRun(api.InitiateRunConfig) (*api.InitiateRunResult, error)
	DeferredRunStatus(pollingURL string) (api.DeferredRunStatusResult, error)
	InitiateDispatch(api.InitiateDispatchConfig) (*api.InitiateDispatchResult, error)
	ObtainAuthCode(api.ObtainAuthCodeConfig) (*api.ObtainAuthCodeResult, error)
	AcquireToken(tokenUrl string) (*api.AcquireTokenResult, error)
	Whoami() (*api.WhoamiResult, error)
	CreateDocsToken() (*api.DocsTokenResult, error)
	SetSecretsInVault(api.SetSecretsInVaultConfig) (*api.SetSecretsInVaultResult, error)
	CreateVault(api.CreateVaultConfig) (*api.CreateVaultResult, error)
	ListVaults() (*api.ListVaultsResult, error)
	ListVaultToolCaches(api.ListVaultToolCachesConfig) (*api.ListVaultToolCachesResult, error)
	EvictVaultToolCache(api.EvictVaultToolCacheConfig) (*api.EvictVaultToolCacheResult, error)
	ShowVault(api.ShowVaultConfig) (*api.ShowVaultResult, error)
	UpdateVault(api.UpdateVaultConfig) (*api.UpdateVaultResult, error)
	DeleteVault(api.DeleteVaultConfig) (*api.DeleteVaultResult, error)
	ListVaultApprovers(api.ListVaultApproversConfig) (*api.ListVaultApproversResult, error)
	AddVaultApprover(api.AddVaultApproverConfig) (*api.AddVaultApproverResult, error)
	RemoveVaultApprover(api.RemoveVaultApproverConfig) (*api.RemoveVaultApproverResult, error)
	ListVaultServiceAccountAttachments(api.ListVaultServiceAccountAttachmentsConfig) (*api.ListVaultServiceAccountAttachmentsResult, error)
	AttachVaultServiceAccount(api.AttachVaultServiceAccountConfig) (*api.AttachVaultServiceAccountResult, error)
	DetachVaultServiceAccount(api.DetachVaultServiceAccountConfig) (*api.DetachVaultServiceAccountResult, error)
	ListVaultRepositoryPermissions(api.ListVaultRepositoryPermissionsConfig) (*api.ListVaultRepositoryPermissionsResult, error)
	CreateVaultRepositoryPermission(api.CreateVaultRepositoryPermissionConfig) (*api.CreateVaultRepositoryPermissionResult, error)
	DeleteVaultRepositoryPermission(api.DeleteVaultRepositoryPermissionConfig) (*api.DeleteVaultRepositoryPermissionResult, error)
	ListVaultAccessGrants(api.ListVaultAccessGrantsConfig) (*api.ListVaultAccessGrantsResult, error)
	CreateVaultAccessGrant(api.CreateVaultAccessGrantConfig) (*api.CreateVaultAccessGrantResult, error)
	DeleteVaultAccessGrant(api.DeleteVaultAccessGrantConfig) (*api.DeleteVaultAccessGrantResult, error)
	DisableApp(string) error
	EnableApp(string) error
	BillingUsage(string) (*api.BillingUsageResult, error)
	ShareApp(api.ShareAppConfig) (*api.ShareAppResult, error)
	ListCrons() (*api.ListCronsResult, error)
	ShowCron(string) (*api.CronResult, error)
	PauseCron(string) (*api.CronResult, error)
	ResumeCron(string) (*api.CronResult, error)
	SnoozeCron(string, string) (*api.CronResult, error)
	ListSecrets(api.ListSecretsConfig) (*api.ListSecretsResult, error)
	CreateVaultOidcToken(api.CreateVaultOidcTokenConfig) (*api.CreateVaultOidcTokenResult, error)
	ListVaultOidcTokens(api.ListVaultOidcTokensConfig) (*api.ListVaultOidcTokensResult, error)
	ShowVaultOidcToken(api.ShowVaultOidcTokenConfig) (*api.ShowVaultOidcTokenResult, error)
	UpdateVaultOidcToken(api.UpdateVaultOidcTokenConfig) (*api.UpdateVaultOidcTokenResult, error)
	DeleteVaultOidcToken(api.DeleteVaultOidcTokenConfig) (*api.DeleteVaultOidcTokenResult, error)
	DeleteSecret(api.DeleteSecretConfig) (*api.DeleteSecretResult, error)
	SetVar(api.SetVarConfig) (*api.SetVarResult, error)
	ShowVar(api.ShowVarConfig) (*api.ShowVarResult, error)
	ListVars(api.ListVarsConfig) (*api.ListVarsResult, error)
	DeleteVar(api.DeleteVarConfig) (*api.DeleteVarResult, error)
	GetPackageVersions() (*api.PackageVersionsResult, error)
	GetPackageDocumentation(packageName string) (*api.PackageDocumentationResult, error)
	UploadPackage(api.UploadPackageConfig) (*api.UploadPackageResult, error)
	PublishPackage(digest string) error
	GetDefaultBase() (api.DefaultBaseResult, error)
	StartImagePush(cfg api.StartImagePushConfig) (api.StartImagePushResult, error)
	ImagePushStatus(pushID string) (api.ImagePushStatusResult, error)
	TaskKeyStatus(api.TaskKeyStatusConfig) (api.TaskStatusResult, error)
	TaskIDStatus(api.TaskIDStatusConfig) (api.TaskStatusResult, error)
	RunStatus(api.RunStatusConfig) (api.RunStatusResult, error)
	GetRunDetails(api.RunDetailsConfig) (map[string]any, error)
	ListRuns(api.ListRunsConfig) (*api.ListRunsResult, error)
	LookupDirectory(string) (*api.DirectoryEntry, error)
	LookupDirectoryGroup(string, string) (*api.DirectoryEntry, error)
	ShowDirectoryGroupMapping(context.Context, string) (*api.DirectoryGroupMappingResult, error)
	CreateDirectoryGroupMapping(context.Context, api.DirectoryGroupMapping) (*api.DirectoryGroupMappingResult, error)
	UpdateDirectoryGroupMapping(context.Context, string, string) (*api.DirectoryGroupMappingResult, error)
	RemoveDirectoryGroupMapping(context.Context, string) (*api.DirectoryGroupMappingResult, error)
	GetMappingReconciliation(context.Context, string, string) (api.MappingReconciliation, error)
	LookupUserID(string) (string, error)
	ListGroups(api.ListGroupsConfig) (*api.ListGroupsResult, error)
	ShowGroup(string) (*api.GroupResult, error)
	CreateGroup(api.CreateGroupConfig) (*api.GroupResult, error)
	UpdateGroup(string, api.UpdateGroupConfig) (*api.GroupResult, error)
	DeleteGroup(string) error
	ShowGroupMembership(api.GroupMembership) (*api.GroupMembership, error)
	AddGroupMembership(api.GroupMembership) (*api.GroupMembership, error)
	RemoveGroupMembership(api.GroupMembership) error
	ShowGroupRelationship(api.GroupRelationship) (*api.GroupRelationshipResult, error)
	AddGroupRelationship(api.GroupRelationship) (*api.GroupRelationshipResult, error)
	RemoveGroupRelationship(api.GroupRelationship) error
	ListConcurrencyPools(api.ListConcurrencyPoolsConfig) (*api.ListConcurrencyPoolsResult, error)
	ShowConcurrencyPool(string) (*api.ConcurrencyPool, error)
	ListConcurrencyPoolQueue(api.ListConcurrencyPoolQueueConfig) (*api.ListConcurrencyPoolQueueResult, error)
	GetRetryOptions(api.RetryTarget) (api.RetryOptions, error)
	RequestRetry(api.RequestRetryConfig) (api.RequestRetryResult, error)
	GetLogDownloadRequest(taskId string) (api.LogDownloadRequestResult, error)
	GetLogDownloadRequestByTaskKey(runID, taskKey string) (api.LogDownloadRequestResult, error)
	DownloadLogs(api.LogDownloadRequestResult, ...int) ([]byte, error)
	GetAllArtifactDownloadRequests(taskId string) (api.ArtifactDownloadsResult, error)
	GetAllArtifactDownloadRequestsByTaskKey(runID, taskKey string) (api.ArtifactDownloadsResult, error)
	GetArtifactDownloadRequest(taskId, artifactKey string) (api.ArtifactDownloadRequestResult, error)
	GetArtifactDownloadRequestByTaskKey(runID, taskKey, artifactKey string) (api.ArtifactDownloadRequestResult, error)
	DownloadArtifact(api.ArtifactDownloadRequestResult) ([]byte, error)
	GetRunPrompt(runID string) (string, error)
	GetRunPromptByTaskKey(runID, taskKey string) (string, error)
	GetSandboxInitTemplate() (api.SandboxInitTemplateResult, error)
	ListSandboxRuns(retryProgress io.Writer) (*api.ListSandboxRunsResult, error)
	CancelRun(runID, scopedToken string) error
}

var _ APIClient = api.Client{}

type SSHClient interface {
	Close() error
	Connect(addr string, cfg gossh.ClientConfig, transport ssh.Transport) error
	InteractiveSession() error
	ExecuteCommand(command string) (int, error)
	ExecuteCommandWithStdin(command string, stdin io.Reader) (int, error)
	ExecuteCommandWithOutput(command string) (int, string, error)
	ExecuteCommandWithSeparateOutput(command string) (int, string, string, error)
	ExecuteCommandWithStdinAndCombinedOutput(command string, stdin io.Reader) (int, string, error)
}

var _ SSHClient = (*ssh.Client)(nil)
