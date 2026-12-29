package mocks

import (
	"context"
	"io"

	"github.com/rwx-cloud/rwx/internal/api"
	"github.com/rwx-cloud/rwx/internal/errors"
)

type API struct {
	MockAccessToken                             func() (string, error)
	MockGetPermissionCatalog                    func(api.GetPermissionCatalogConfig) (*api.PermissionCatalog, error)
	MockGetGroupPermissions                     func(string) (*api.GroupPermissionsResult, error)
	MockReplaceGroupPermissions                 func(string, []api.Permission) (*api.GroupPermissionsResult, error)
	MockListServiceAccounts                     func(api.ListServiceAccountsConfig) (*api.ListServiceAccountsResult, error)
	MockShowServiceAccount                      func(string) (*api.ServiceAccountResult, error)
	MockCreateServiceAccount                    func(api.CreateServiceAccountConfig) (*api.CreateServiceAccountResult, error)
	MockUpdateServiceAccount                    func(api.UpdateServiceAccountConfig) (*api.ServiceAccountResult, error)
	MockDeactivateServiceAccount                func(string) error
	MockGetServiceAccountPermissions            func(string) (*api.ServiceAccountPermissionsResult, error)
	MockReplaceServiceAccountPermissions        func(api.ReplaceServiceAccountPermissionsConfig) (*api.ServiceAccountPermissionsResult, error)
	MockDisableApp                              func(string) error
	MockEnableApp                               func(string) error
	MockBillingUsage                            func(string) (*api.BillingUsageResult, error)
	MockShareApp                                func(api.ShareAppConfig) (*api.ShareAppResult, error)
	MockListCrons                               func() (*api.ListCronsResult, error)
	MockShowCron                                func(string) (*api.CronResult, error)
	MockPauseCron                               func(string) (*api.CronResult, error)
	MockResumeCron                              func(string) (*api.CronResult, error)
	MockSnoozeCron                              func(string, string) (*api.CronResult, error)
	MockGetSkillContent                         func() (string, error)
	MockGetSkillSnapshot                        func() (*api.SkillSnapshot, error)
	MockGetSkillLatestVersion                   func() (string, error)
	MockInitiateRun                             func(api.InitiateRunConfig) (*api.InitiateRunResult, error)
	MockDeferredRunStatus                       func(pollingURL string) (api.DeferredRunStatusResult, error)
	MockAttachDebugSession                      func(api.AttachDebugSessionConfig) (api.DebugSessionSummary, error)
	MockGetDebugConnectionInfo                  func(api.GetDebugConnectionInfoConfig) (api.DebugConnectionInfo, error)
	MockGetSandboxConnectionInfo                func(runID, scopedToken string) (api.SandboxConnectionInfo, error)
	MockCreateSandboxToken                      func(api.CreateSandboxTokenConfig) (*api.CreateSandboxTokenResult, error)
	MockObtainAuthCode                          func(api.ObtainAuthCodeConfig) (*api.ObtainAuthCodeResult, error)
	MockAcquireToken                            func(tokenUrl string) (*api.AcquireTokenResult, error)
	MockWhoami                                  func() (*api.WhoamiResult, error)
	MockCreateDocsToken                         func() (*api.DocsTokenResult, error)
	MockSetSecretsInVault                       func(api.SetSecretsInVaultConfig) (*api.SetSecretsInVaultResult, error)
	MockCreateVault                             func(api.CreateVaultConfig) (*api.CreateVaultResult, error)
	MockListVaults                              func() (*api.ListVaultsResult, error)
	MockListVaultToolCaches                     func(api.ListVaultToolCachesConfig) (*api.ListVaultToolCachesResult, error)
	MockEvictVaultToolCache                     func(api.EvictVaultToolCacheConfig) (*api.EvictVaultToolCacheResult, error)
	MockShowVault                               func(api.ShowVaultConfig) (*api.ShowVaultResult, error)
	MockUpdateVault                             func(api.UpdateVaultConfig) (*api.UpdateVaultResult, error)
	MockDeleteVault                             func(api.DeleteVaultConfig) (*api.DeleteVaultResult, error)
	MockListVaultApprovers                      func(api.ListVaultApproversConfig) (*api.ListVaultApproversResult, error)
	MockAddVaultApprover                        func(api.AddVaultApproverConfig) (*api.AddVaultApproverResult, error)
	MockRemoveVaultApprover                     func(api.RemoveVaultApproverConfig) (*api.RemoveVaultApproverResult, error)
	MockListVaultServiceAccountAttachments      func(api.ListVaultServiceAccountAttachmentsConfig) (*api.ListVaultServiceAccountAttachmentsResult, error)
	MockAttachVaultServiceAccount               func(api.AttachVaultServiceAccountConfig) (*api.AttachVaultServiceAccountResult, error)
	MockDetachVaultServiceAccount               func(api.DetachVaultServiceAccountConfig) (*api.DetachVaultServiceAccountResult, error)
	MockListVaultRepositoryPermissions          func(api.ListVaultRepositoryPermissionsConfig) (*api.ListVaultRepositoryPermissionsResult, error)
	MockCreateVaultRepositoryPermission         func(api.CreateVaultRepositoryPermissionConfig) (*api.CreateVaultRepositoryPermissionResult, error)
	MockDeleteVaultRepositoryPermission         func(api.DeleteVaultRepositoryPermissionConfig) (*api.DeleteVaultRepositoryPermissionResult, error)
	MockListVaultAccessGrants                   func(api.ListVaultAccessGrantsConfig) (*api.ListVaultAccessGrantsResult, error)
	MockCreateVaultAccessGrant                  func(api.CreateVaultAccessGrantConfig) (*api.CreateVaultAccessGrantResult, error)
	MockDeleteVaultAccessGrant                  func(api.DeleteVaultAccessGrantConfig) (*api.DeleteVaultAccessGrantResult, error)
	MockListSecrets                             func(api.ListSecretsConfig) (*api.ListSecretsResult, error)
	MockCreateVaultOidcToken                    func(api.CreateVaultOidcTokenConfig) (*api.CreateVaultOidcTokenResult, error)
	MockListVaultOidcTokens                     func(api.ListVaultOidcTokensConfig) (*api.ListVaultOidcTokensResult, error)
	MockShowVaultOidcToken                      func(api.ShowVaultOidcTokenConfig) (*api.ShowVaultOidcTokenResult, error)
	MockUpdateVaultOidcToken                    func(api.UpdateVaultOidcTokenConfig) (*api.UpdateVaultOidcTokenResult, error)
	MockDeleteVaultOidcToken                    func(api.DeleteVaultOidcTokenConfig) (*api.DeleteVaultOidcTokenResult, error)
	MockDeleteSecret                            func(api.DeleteSecretConfig) (*api.DeleteSecretResult, error)
	MockSetVar                                  func(api.SetVarConfig) (*api.SetVarResult, error)
	MockShowVar                                 func(api.ShowVarConfig) (*api.ShowVarResult, error)
	MockListVars                                func(api.ListVarsConfig) (*api.ListVarsResult, error)
	MockDeleteVar                               func(api.DeleteVarConfig) (*api.DeleteVarResult, error)
	MockGetPackageVersions                      func() (*api.PackageVersionsResult, error)
	MockGetPackageDocumentation                 func(string) (*api.PackageDocumentationResult, error)
	MockUploadPackage                           func(api.UploadPackageConfig) (*api.UploadPackageResult, error)
	MockPublishPackage                          func(string) error
	MockInitiateDispatch                        func(api.InitiateDispatchConfig) (*api.InitiateDispatchResult, error)
	MockGetDispatch                             func(api.GetDispatchConfig) (*api.GetDispatchResult, error)
	MockGetDefaultBase                          func() (api.DefaultBaseResult, error)
	MockMcpGetRunTestFailures                   func(api.McpGetRunTestFailuresRequest) (*api.McpTextResult, error)
	MockStartImagePush                          func(api.StartImagePushConfig) (api.StartImagePushResult, error)
	MockImagePushStatus                         func(string) (api.ImagePushStatusResult, error)
	MockTaskKeyStatus                           func(api.TaskKeyStatusConfig) (api.TaskStatusResult, error)
	MockTaskIDStatus                            func(api.TaskIDStatusConfig) (api.TaskStatusResult, error)
	MockRunStatus                               func(api.RunStatusConfig) (api.RunStatusResult, error)
	MockGetRunDetails                           func(api.RunDetailsConfig) (map[string]any, error)
	MockListRuns                                func(api.ListRunsConfig) (*api.ListRunsResult, error)
	MockLookupDirectory                         func(string) (*api.DirectoryEntry, error)
	MockLookupDirectoryGroup                    func(string, string) (*api.DirectoryEntry, error)
	MockShowDirectoryGroupMapping               func(context.Context, string) (*api.DirectoryGroupMappingResult, error)
	MockCreateDirectoryGroupMapping             func(context.Context, api.DirectoryGroupMapping) (*api.DirectoryGroupMappingResult, error)
	MockUpdateDirectoryGroupMapping             func(context.Context, string, string) (*api.DirectoryGroupMappingResult, error)
	MockRemoveDirectoryGroupMapping             func(context.Context, string) (*api.DirectoryGroupMappingResult, error)
	MockGetMappingReconciliation                func(context.Context, string, string) (api.MappingReconciliation, error)
	MockLookupUserID                            func(string) (string, error)
	MockListGroups                              func(api.ListGroupsConfig) (*api.ListGroupsResult, error)
	MockShowGroup                               func(string) (*api.GroupResult, error)
	MockCreateGroup                             func(api.CreateGroupConfig) (*api.GroupResult, error)
	MockUpdateGroup                             func(string, api.UpdateGroupConfig) (*api.GroupResult, error)
	MockDeleteGroup                             func(string) error
	MockShowGroupMembership                     func(api.GroupMembership) (*api.GroupMembership, error)
	MockAddGroupMembership                      func(api.GroupMembership) (*api.GroupMembership, error)
	MockRemoveGroupMembership                   func(api.GroupMembership) error
	MockShowGroupRelationship                   func(api.GroupRelationship) (*api.GroupRelationshipResult, error)
	MockAddGroupRelationship                    func(api.GroupRelationship) (*api.GroupRelationshipResult, error)
	MockRemoveGroupRelationship                 func(api.GroupRelationship) error
	MockListConcurrencyPools                    func(api.ListConcurrencyPoolsConfig) (*api.ListConcurrencyPoolsResult, error)
	MockShowConcurrencyPool                     func(string) (*api.ConcurrencyPool, error)
	MockListConcurrencyPoolQueue                func(api.ListConcurrencyPoolQueueConfig) (*api.ListConcurrencyPoolQueueResult, error)
	MockGetRetryOptions                         func(api.RetryTarget) (api.RetryOptions, error)
	MockRequestRetry                            func(api.RequestRetryConfig) (api.RequestRetryResult, error)
	MockGetLogDownloadRequest                   func(string) (api.LogDownloadRequestResult, error)
	MockGetLogDownloadRequestByTaskKey          func(string, string) (api.LogDownloadRequestResult, error)
	MockDownloadLogs                            func(api.LogDownloadRequestResult) ([]byte, error)
	MockGetAllArtifactDownloadRequests          func(string) ([]api.ArtifactDownloadRequestResult, error)
	MockGetAllArtifactDownloadRequestsByTaskKey func(string, string) ([]api.ArtifactDownloadRequestResult, error)
	// The *Result variants let tests return the full envelope (including a polling retry hint).
	// When unset, the slice-returning variants above are wrapped into an envelope.
	MockGetAllArtifactDownloadRequestsResult          func(string) (api.ArtifactDownloadsResult, error)
	MockGetAllArtifactDownloadRequestsByTaskKeyResult func(string, string) (api.ArtifactDownloadsResult, error)
	MockGetArtifactDownloadRequest                    func(string, string) (api.ArtifactDownloadRequestResult, error)
	MockGetArtifactDownloadRequestByTaskKey           func(string, string, string) (api.ArtifactDownloadRequestResult, error)
	MockDownloadArtifact                              func(api.ArtifactDownloadRequestResult) ([]byte, error)
	MockGetRunPrompt                                  func(string) (string, error)
	MockGetRunPromptByTaskKey                         func(string, string) (string, error)
	MockGetSandboxInitTemplate                        func() (api.SandboxInitTemplateResult, error)
	MockListSandboxRuns                               func() (*api.ListSandboxRunsResult, error)
	MockCancelRun                                     func(runID, scopedToken string) error
}

func (c *API) AccessToken() (string, error) {
	if c.MockAccessToken != nil {
		return c.MockAccessToken()
	}

	return "", errors.New("MockAccessToken was not configured")
}

func (c *API) LookupUserID(selector string) (string, error) {
	if c.MockLookupUserID != nil {
		return c.MockLookupUserID(selector)
	}
	return "", errors.New("MockLookupUserID was not configured")
}

func (c *API) GetSkillContent() (string, error) {
	if c.MockGetSkillContent != nil {
		return c.MockGetSkillContent()
	}

	return "", errors.New("MockGetSkillContent was not configured")
}

func (c *API) GetSkillSnapshot() (*api.SkillSnapshot, error) {
	if c.MockGetSkillSnapshot != nil {
		return c.MockGetSkillSnapshot()
	}

	return nil, errors.New("MockGetSkillSnapshot was not configured")
}

func (c *API) GetSkillLatestVersion() (string, error) {
	if c.MockGetSkillLatestVersion != nil {
		return c.MockGetSkillLatestVersion()
	}

	return "", errors.New("MockGetSkillLatestVersion was not configured")
}

func (c *API) InitiateRun(cfg api.InitiateRunConfig) (*api.InitiateRunResult, error) {
	if c.MockInitiateRun != nil {
		return c.MockInitiateRun(cfg)
	}

	return nil, errors.New("MockInitiateRun was not configured")
}

func (c *API) DeferredRunStatus(pollingURL string) (api.DeferredRunStatusResult, error) {
	if c.MockDeferredRunStatus != nil {
		return c.MockDeferredRunStatus(pollingURL)
	}

	return api.DeferredRunStatusResult{}, errors.New("MockDeferredRunStatus was not configured")
}

func (c *API) AttachDebugSession(cfg api.AttachDebugSessionConfig) (api.DebugSessionSummary, error) {
	if c.MockAttachDebugSession != nil {
		return c.MockAttachDebugSession(cfg)
	}

	return api.DebugSessionSummary{}, errors.New("MockAttachDebugSession was not configured")
}

func (c *API) GetDebugConnectionInfo(cfg api.GetDebugConnectionInfoConfig) (api.DebugConnectionInfo, error) {
	if c.MockGetDebugConnectionInfo != nil {
		return c.MockGetDebugConnectionInfo(cfg)
	}

	return api.DebugConnectionInfo{}, errors.New("MockGetDebugConnectionInfo was not configured")
}

func (c *API) GetSandboxConnectionInfo(runID, scopedToken string) (api.SandboxConnectionInfo, error) {
	if c.MockGetSandboxConnectionInfo != nil {
		return c.MockGetSandboxConnectionInfo(runID, scopedToken)
	}

	return api.SandboxConnectionInfo{}, errors.New("MockGetSandboxConnectionInfo was not configured")
}

func (c *API) CreateSandboxToken(cfg api.CreateSandboxTokenConfig) (*api.CreateSandboxTokenResult, error) {
	if c.MockCreateSandboxToken != nil {
		return c.MockCreateSandboxToken(cfg)
	}

	return nil, errors.New("MockCreateSandboxToken was not configured")
}

func (c *API) ObtainAuthCode(cfg api.ObtainAuthCodeConfig) (*api.ObtainAuthCodeResult, error) {
	if c.MockObtainAuthCode != nil {
		return c.MockObtainAuthCode(cfg)
	}

	return nil, errors.New("MockObtainAuthCode was not configured")
}

func (c *API) AcquireToken(tokenUrl string) (*api.AcquireTokenResult, error) {
	if c.MockAcquireToken != nil {
		return c.MockAcquireToken(tokenUrl)
	}

	return nil, errors.New("MockAcquireToken was not configured")
}

func (c *API) Whoami() (*api.WhoamiResult, error) {
	if c.MockWhoami != nil {
		return c.MockWhoami()
	}

	return nil, errors.New("MockWhoami was not configured")
}

func (c *API) CreateDocsToken() (*api.DocsTokenResult, error) {
	if c.MockCreateDocsToken != nil {
		return c.MockCreateDocsToken()
	}

	return nil, errors.New("MockCreateDocsToken was not configured")
}

func (c *API) SetSecretsInVault(cfg api.SetSecretsInVaultConfig) (*api.SetSecretsInVaultResult, error) {
	if c.MockSetSecretsInVault != nil {
		return c.MockSetSecretsInVault(cfg)
	}

	return nil, errors.New("MockSetSecretsInVault was not configured")
}

func (c *API) GetPermissionCatalog(cfg api.GetPermissionCatalogConfig) (*api.PermissionCatalog, error) {
	if c.MockGetPermissionCatalog != nil {
		return c.MockGetPermissionCatalog(cfg)
	}

	return nil, errors.New("MockGetPermissionCatalog was not configured")
}

func (c *API) GetGroupPermissions(id string) (*api.GroupPermissionsResult, error) {
	if c.MockGetGroupPermissions != nil {
		return c.MockGetGroupPermissions(id)
	}
	return nil, errors.New("MockGetGroupPermissions was not configured")
}

func (c *API) ReplaceGroupPermissions(id string, permissions []api.Permission) (*api.GroupPermissionsResult, error) {
	if c.MockReplaceGroupPermissions != nil {
		return c.MockReplaceGroupPermissions(id, permissions)
	}
	return nil, errors.New("MockReplaceGroupPermissions was not configured")
}

func (c *API) CreateVault(cfg api.CreateVaultConfig) (*api.CreateVaultResult, error) {
	if c.MockCreateVault != nil {
		return c.MockCreateVault(cfg)
	}

	return nil, errors.New("MockCreateVault was not configured")
}

func (c *API) ListVaults() (*api.ListVaultsResult, error) {
	if c.MockListVaults != nil {
		return c.MockListVaults()
	}

	return nil, errors.New("MockListVaults was not configured")
}

func (c *API) ShowVault(cfg api.ShowVaultConfig) (*api.ShowVaultResult, error) {
	if c.MockShowVault != nil {
		return c.MockShowVault(cfg)
	}

	return nil, errors.New("MockShowVault was not configured")
}

func (c *API) UpdateVault(cfg api.UpdateVaultConfig) (*api.UpdateVaultResult, error) {
	if c.MockUpdateVault != nil {
		return c.MockUpdateVault(cfg)
	}

	return nil, errors.New("MockUpdateVault was not configured")
}

func (c *API) DeleteVault(cfg api.DeleteVaultConfig) (*api.DeleteVaultResult, error) {
	if c.MockDeleteVault != nil {
		return c.MockDeleteVault(cfg)
	}

	return nil, errors.New("MockDeleteVault was not configured")
}

func (c *API) ListVaultApprovers(cfg api.ListVaultApproversConfig) (*api.ListVaultApproversResult, error) {
	if c.MockListVaultApprovers != nil {
		return c.MockListVaultApprovers(cfg)
	}

	return nil, errors.New("MockListVaultApprovers was not configured")
}

func (c *API) AddVaultApprover(cfg api.AddVaultApproverConfig) (*api.AddVaultApproverResult, error) {
	if c.MockAddVaultApprover != nil {
		return c.MockAddVaultApprover(cfg)
	}

	return nil, errors.New("MockAddVaultApprover was not configured")
}

func (c *API) RemoveVaultApprover(cfg api.RemoveVaultApproverConfig) (*api.RemoveVaultApproverResult, error) {
	if c.MockRemoveVaultApprover != nil {
		return c.MockRemoveVaultApprover(cfg)
	}

	return nil, errors.New("MockRemoveVaultApprover was not configured")
}

func (c *API) ListVaultServiceAccountAttachments(cfg api.ListVaultServiceAccountAttachmentsConfig) (*api.ListVaultServiceAccountAttachmentsResult, error) {
	if c.MockListVaultServiceAccountAttachments != nil {
		return c.MockListVaultServiceAccountAttachments(cfg)
	}

	return nil, errors.New("MockListVaultServiceAccountAttachments was not configured")
}

func (c *API) AttachVaultServiceAccount(cfg api.AttachVaultServiceAccountConfig) (*api.AttachVaultServiceAccountResult, error) {
	if c.MockAttachVaultServiceAccount != nil {
		return c.MockAttachVaultServiceAccount(cfg)
	}

	return nil, errors.New("MockAttachVaultServiceAccount was not configured")
}

func (c *API) DetachVaultServiceAccount(cfg api.DetachVaultServiceAccountConfig) (*api.DetachVaultServiceAccountResult, error) {
	if c.MockDetachVaultServiceAccount != nil {
		return c.MockDetachVaultServiceAccount(cfg)
	}

	return nil, errors.New("MockDetachVaultServiceAccount was not configured")
}

func (c *API) ListVaultRepositoryPermissions(cfg api.ListVaultRepositoryPermissionsConfig) (*api.ListVaultRepositoryPermissionsResult, error) {
	if c.MockListVaultRepositoryPermissions != nil {
		return c.MockListVaultRepositoryPermissions(cfg)
	}

	return nil, errors.New("MockListVaultRepositoryPermissions was not configured")
}

func (c *API) CreateVaultRepositoryPermission(cfg api.CreateVaultRepositoryPermissionConfig) (*api.CreateVaultRepositoryPermissionResult, error) {
	if c.MockCreateVaultRepositoryPermission != nil {
		return c.MockCreateVaultRepositoryPermission(cfg)
	}

	return nil, errors.New("MockCreateVaultRepositoryPermission was not configured")
}

func (c *API) DeleteVaultRepositoryPermission(cfg api.DeleteVaultRepositoryPermissionConfig) (*api.DeleteVaultRepositoryPermissionResult, error) {
	if c.MockDeleteVaultRepositoryPermission != nil {
		return c.MockDeleteVaultRepositoryPermission(cfg)
	}

	return nil, errors.New("MockDeleteVaultRepositoryPermission was not configured")
}

func (c *API) ListVaultAccessGrants(cfg api.ListVaultAccessGrantsConfig) (*api.ListVaultAccessGrantsResult, error) {
	if c.MockListVaultAccessGrants != nil {
		return c.MockListVaultAccessGrants(cfg)
	}

	return nil, errors.New("MockListVaultAccessGrants was not configured")
}

func (c *API) CreateVaultAccessGrant(cfg api.CreateVaultAccessGrantConfig) (*api.CreateVaultAccessGrantResult, error) {
	if c.MockCreateVaultAccessGrant != nil {
		return c.MockCreateVaultAccessGrant(cfg)
	}

	return nil, errors.New("MockCreateVaultAccessGrant was not configured")
}

func (c *API) DeleteVaultAccessGrant(cfg api.DeleteVaultAccessGrantConfig) (*api.DeleteVaultAccessGrantResult, error) {
	if c.MockDeleteVaultAccessGrant != nil {
		return c.MockDeleteVaultAccessGrant(cfg)
	}

	return nil, errors.New("MockDeleteVaultAccessGrant was not configured")
}

func (c *API) ListSecrets(cfg api.ListSecretsConfig) (*api.ListSecretsResult, error) {
	if c.MockListSecrets != nil {
		return c.MockListSecrets(cfg)
	}

	return nil, errors.New("MockListSecrets was not configured")
}

func (c *API) ListVaultToolCaches(cfg api.ListVaultToolCachesConfig) (*api.ListVaultToolCachesResult, error) {
	if c.MockListVaultToolCaches != nil {
		return c.MockListVaultToolCaches(cfg)
	}
	return nil, errors.New("MockListVaultToolCaches was not configured")
}

func (c *API) EvictVaultToolCache(cfg api.EvictVaultToolCacheConfig) (*api.EvictVaultToolCacheResult, error) {
	if c.MockEvictVaultToolCache != nil {
		return c.MockEvictVaultToolCache(cfg)
	}
	return nil, errors.New("MockEvictVaultToolCache was not configured")
}

func (c *API) CreateVaultOidcToken(cfg api.CreateVaultOidcTokenConfig) (*api.CreateVaultOidcTokenResult, error) {
	if c.MockCreateVaultOidcToken != nil {
		return c.MockCreateVaultOidcToken(cfg)
	}

	return nil, errors.New("MockCreateVaultOidcToken was not configured")
}

func (c *API) ListVaultOidcTokens(cfg api.ListVaultOidcTokensConfig) (*api.ListVaultOidcTokensResult, error) {
	if c.MockListVaultOidcTokens != nil {
		return c.MockListVaultOidcTokens(cfg)
	}

	return nil, errors.New("MockListVaultOidcTokens was not configured")
}

func (c *API) ShowVaultOidcToken(cfg api.ShowVaultOidcTokenConfig) (*api.ShowVaultOidcTokenResult, error) {
	if c.MockShowVaultOidcToken != nil {
		return c.MockShowVaultOidcToken(cfg)
	}

	return nil, errors.New("MockShowVaultOidcToken was not configured")
}

func (c *API) UpdateVaultOidcToken(cfg api.UpdateVaultOidcTokenConfig) (*api.UpdateVaultOidcTokenResult, error) {
	if c.MockUpdateVaultOidcToken != nil {
		return c.MockUpdateVaultOidcToken(cfg)
	}

	return nil, errors.New("MockUpdateVaultOidcToken was not configured")
}

func (c *API) DeleteVaultOidcToken(cfg api.DeleteVaultOidcTokenConfig) (*api.DeleteVaultOidcTokenResult, error) {
	if c.MockDeleteVaultOidcToken != nil {
		return c.MockDeleteVaultOidcToken(cfg)
	}

	return nil, errors.New("MockDeleteVaultOidcToken was not configured")
}

func (c *API) DeleteSecret(cfg api.DeleteSecretConfig) (*api.DeleteSecretResult, error) {
	if c.MockDeleteSecret != nil {
		return c.MockDeleteSecret(cfg)
	}

	return nil, errors.New("MockDeleteSecret was not configured")
}

func (c *API) SetVar(cfg api.SetVarConfig) (*api.SetVarResult, error) {
	if c.MockSetVar != nil {
		return c.MockSetVar(cfg)
	}

	return nil, errors.New("MockSetVar was not configured")
}

func (c *API) ShowVar(cfg api.ShowVarConfig) (*api.ShowVarResult, error) {
	if c.MockShowVar != nil {
		return c.MockShowVar(cfg)
	}

	return nil, errors.New("MockShowVar was not configured")
}

func (c *API) ListVars(cfg api.ListVarsConfig) (*api.ListVarsResult, error) {
	if c.MockListVars != nil {
		return c.MockListVars(cfg)
	}

	return nil, errors.New("MockListVars was not configured")
}

func (c *API) DeleteVar(cfg api.DeleteVarConfig) (*api.DeleteVarResult, error) {
	if c.MockDeleteVar != nil {
		return c.MockDeleteVar(cfg)
	}

	return nil, errors.New("MockDeleteVar was not configured")
}

func (c *API) GetPackageVersions() (*api.PackageVersionsResult, error) {
	if c.MockGetPackageVersions != nil {
		return c.MockGetPackageVersions()
	}

	return nil, errors.New("MockGetPackageVersions was not configured")
}

func (c *API) GetPackageDocumentation(packageName string) (*api.PackageDocumentationResult, error) {
	if c.MockGetPackageDocumentation != nil {
		return c.MockGetPackageDocumentation(packageName)
	}

	return nil, errors.New("MockGetPackageDocumentation was not configured")
}

func (c *API) UploadPackage(cfg api.UploadPackageConfig) (*api.UploadPackageResult, error) {
	if c.MockUploadPackage != nil {
		return c.MockUploadPackage(cfg)
	}

	return nil, errors.New("MockUploadPackage was not configured")
}

func (c *API) PublishPackage(digest string) error {
	if c.MockPublishPackage != nil {
		return c.MockPublishPackage(digest)
	}

	return errors.New("MockPublishPackage was not configured")
}

func (c *API) InitiateDispatch(cfg api.InitiateDispatchConfig) (*api.InitiateDispatchResult, error) {
	if c.MockInitiateDispatch != nil {
		return c.MockInitiateDispatch(cfg)
	}

	return nil, errors.New("MockInitiateDispatch was not configured")
}

func (c *API) GetDispatch(cfg api.GetDispatchConfig) (*api.GetDispatchResult, error) {
	if c.MockGetDispatch != nil {
		return c.MockGetDispatch(cfg)
	}

	return nil, errors.New("MockGetDispatch was not configured")
}

func (c *API) GetDefaultBase() (api.DefaultBaseResult, error) {
	if c.MockGetDefaultBase != nil {
		return c.MockGetDefaultBase()
	}

	return api.DefaultBaseResult{}, errors.New("MockGetDefaultBase was not configured")
}

func (c *API) McpGetRunTestFailures(cfg api.McpGetRunTestFailuresRequest) (*api.McpTextResult, error) {
	if c.MockMcpGetRunTestFailures != nil {
		return c.MockMcpGetRunTestFailures(cfg)
	}

	return nil, errors.New("MockMcpGetRunTestFailures was not configured")
}

func (c *API) StartImagePush(cfg api.StartImagePushConfig) (api.StartImagePushResult, error) {
	if c.MockStartImagePush != nil {
		return c.MockStartImagePush(cfg)
	}

	return api.StartImagePushResult{}, errors.New("MockStartImagePush was not configured")
}

func (c *API) ImagePushStatus(pushID string) (api.ImagePushStatusResult, error) {
	if c.MockImagePushStatus != nil {
		return c.MockImagePushStatus(pushID)
	}

	return api.ImagePushStatusResult{}, errors.New("MockImagePushStatus was not configured")
}

func (c *API) TaskKeyStatus(cfg api.TaskKeyStatusConfig) (api.TaskStatusResult, error) {
	if c.MockTaskKeyStatus != nil {
		return c.MockTaskKeyStatus(cfg)
	}

	return api.TaskStatusResult{}, errors.New("MockTaskKeyStatus was not configured")
}

func (c *API) TaskIDStatus(cfg api.TaskIDStatusConfig) (api.TaskStatusResult, error) {
	if c.MockTaskIDStatus != nil {
		return c.MockTaskIDStatus(cfg)
	}

	return api.TaskStatusResult{}, errors.New("MockTaskIDStatus was not configured")
}

func (c *API) RunStatus(cfg api.RunStatusConfig) (api.RunStatusResult, error) {
	if c.MockRunStatus != nil {
		return c.MockRunStatus(cfg)
	}

	return api.RunStatusResult{}, errors.New("MockRunStatus was not configured")
}

func (c *API) GetRunDetails(cfg api.RunDetailsConfig) (map[string]any, error) {
	if c.MockGetRunDetails != nil {
		return c.MockGetRunDetails(cfg)
	}

	return nil, errors.New("MockGetRunDetails was not configured")
}

func (c *API) ListRuns(cfg api.ListRunsConfig) (*api.ListRunsResult, error) {
	if c.MockListRuns != nil {
		return c.MockListRuns(cfg)
	}

	return nil, errors.New("MockListRuns was not configured")
}

func (c *API) ListConcurrencyPools(cfg api.ListConcurrencyPoolsConfig) (*api.ListConcurrencyPoolsResult, error) {
	if c.MockListConcurrencyPools != nil {
		return c.MockListConcurrencyPools(cfg)
	}

	return nil, errors.New("MockListConcurrencyPools was not configured")
}

func (c *API) ShowConcurrencyPool(id string) (*api.ConcurrencyPool, error) {
	if c.MockShowConcurrencyPool != nil {
		return c.MockShowConcurrencyPool(id)
	}

	return nil, errors.New("MockShowConcurrencyPool was not configured")
}

func (c *API) ListConcurrencyPoolQueue(cfg api.ListConcurrencyPoolQueueConfig) (*api.ListConcurrencyPoolQueueResult, error) {
	if c.MockListConcurrencyPoolQueue != nil {
		return c.MockListConcurrencyPoolQueue(cfg)
	}

	return nil, errors.New("MockListConcurrencyPoolQueue was not configured")
}

func (c *API) GetLogDownloadRequest(taskId string) (api.LogDownloadRequestResult, error) {
	if c.MockGetLogDownloadRequest != nil {
		return c.MockGetLogDownloadRequest(taskId)
	}

	return api.LogDownloadRequestResult{}, errors.New("MockGetLogDownloadRequest was not configured")
}

func (c *API) GetLogDownloadRequestByTaskKey(runID, taskKey string) (api.LogDownloadRequestResult, error) {
	if c.MockGetLogDownloadRequestByTaskKey != nil {
		return c.MockGetLogDownloadRequestByTaskKey(runID, taskKey)
	}
	return api.LogDownloadRequestResult{}, errors.New("MockGetLogDownloadRequestByTaskKey was not configured")
}

func (c *API) DownloadLogs(request api.LogDownloadRequestResult, maxRetryDurationSeconds ...int) ([]byte, error) {
	if c.MockDownloadLogs != nil {
		return c.MockDownloadLogs(request)
	}

	return nil, errors.New("MockDownloadLogs was not configured")
}

func (c *API) GetAllArtifactDownloadRequests(taskId string) (api.ArtifactDownloadsResult, error) {
	if c.MockGetAllArtifactDownloadRequestsResult != nil {
		return c.MockGetAllArtifactDownloadRequestsResult(taskId)
	}
	if c.MockGetAllArtifactDownloadRequests != nil {
		results, err := c.MockGetAllArtifactDownloadRequests(taskId)
		return api.ArtifactDownloadsResult{ArtifactDownloads: results}, err
	}

	return api.ArtifactDownloadsResult{}, errors.New("MockGetAllArtifactDownloadRequests was not configured")
}

func (c *API) GetAllArtifactDownloadRequestsByTaskKey(runID, taskKey string) (api.ArtifactDownloadsResult, error) {
	if c.MockGetAllArtifactDownloadRequestsByTaskKeyResult != nil {
		return c.MockGetAllArtifactDownloadRequestsByTaskKeyResult(runID, taskKey)
	}
	if c.MockGetAllArtifactDownloadRequestsByTaskKey != nil {
		results, err := c.MockGetAllArtifactDownloadRequestsByTaskKey(runID, taskKey)
		return api.ArtifactDownloadsResult{ArtifactDownloads: results}, err
	}
	return api.ArtifactDownloadsResult{}, errors.New("MockGetAllArtifactDownloadRequestsByTaskKey was not configured")
}

func (c *API) GetArtifactDownloadRequest(taskId, artifactKey string) (api.ArtifactDownloadRequestResult, error) {
	if c.MockGetArtifactDownloadRequest != nil {
		return c.MockGetArtifactDownloadRequest(taskId, artifactKey)
	}

	return api.ArtifactDownloadRequestResult{}, errors.New("MockGetArtifactDownloadRequest was not configured")
}

func (c *API) GetArtifactDownloadRequestByTaskKey(runID, taskKey, artifactKey string) (api.ArtifactDownloadRequestResult, error) {
	if c.MockGetArtifactDownloadRequestByTaskKey != nil {
		return c.MockGetArtifactDownloadRequestByTaskKey(runID, taskKey, artifactKey)
	}
	return api.ArtifactDownloadRequestResult{}, errors.New("MockGetArtifactDownloadRequestByTaskKey was not configured")
}

func (c *API) DownloadArtifact(request api.ArtifactDownloadRequestResult) ([]byte, error) {
	if c.MockDownloadArtifact != nil {
		return c.MockDownloadArtifact(request)
	}

	return nil, errors.New("MockDownloadArtifact was not configured")
}

func (c *API) GetRunPrompt(runID string) (string, error) {
	if c.MockGetRunPrompt != nil {
		return c.MockGetRunPrompt(runID)
	}

	return "", errors.New("MockGetRunPrompt was not configured")
}

func (c *API) GetRunPromptByTaskKey(runID, taskKey string) (string, error) {
	if c.MockGetRunPromptByTaskKey != nil {
		return c.MockGetRunPromptByTaskKey(runID, taskKey)
	}

	return "", errors.New("MockGetRunPromptByTaskKey was not configured")
}

// retryProgress is part of the production signature for surfacing retry chatter;
// the mock ignores it since tests don't exercise the live backoff loop.
func (c *API) ListSandboxRuns(_ io.Writer) (*api.ListSandboxRunsResult, error) {
	if c.MockListSandboxRuns != nil {
		return c.MockListSandboxRuns()
	}

	return nil, errors.New("MockListSandboxRuns was not configured")
}

func (c *API) CancelRun(runID, scopedToken string) error {
	if c.MockCancelRun != nil {
		return c.MockCancelRun(runID, scopedToken)
	}

	return errors.New("MockCancelRun was not configured")
}

func (c *API) GetRetryOptions(target api.RetryTarget) (api.RetryOptions, error) {
	if c.MockGetRetryOptions != nil {
		return c.MockGetRetryOptions(target)
	}

	return api.RetryOptions{}, errors.New("MockGetRetryOptions was not configured")
}

func (c *API) RequestRetry(cfg api.RequestRetryConfig) (api.RequestRetryResult, error) {
	if c.MockRequestRetry != nil {
		return c.MockRequestRetry(cfg)
	}

	return api.RequestRetryResult{}, errors.New("MockRequestRetry was not configured")
}

func (c *API) GetSandboxInitTemplate() (api.SandboxInitTemplateResult, error) {
	if c.MockGetSandboxInitTemplate != nil {
		return c.MockGetSandboxInitTemplate()
	}

	return api.SandboxInitTemplateResult{}, errors.New("MockGetSandboxInitTemplate was not configured")
}
