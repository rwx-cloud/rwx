package cli

import (
	"encoding/json"
	"fmt"
	"strings"
	"unicode"

	"github.com/rwx-cloud/rwx/internal/api"
	"github.com/rwx-cloud/rwx/internal/errors"
)

type CreateVaultConfig struct {
	Name                       string
	Unlocked                   bool
	RepositoryPermissions      []string
	ApprovalsEnabled           bool
	ApprovalsEnabledSet        bool
	RequiredApprovals          int
	RequiredApprovalsSet       bool
	AllowPublicRepositories    bool
	AllowPublicRepositoriesSet bool
	Json                       bool
}

func (c CreateVaultConfig) Validate() error {
	if c.Name == "" {
		return errors.New("the vault name must be provided")
	}

	for _, rp := range c.RepositoryPermissions {
		if !strings.Contains(rp, ":") {
			return errors.New(fmt.Sprintf("invalid repository permission %q: must be in the format REPO_SLUG:REF_PATTERN", rp))
		}
	}

	return nil
}

type CreateVaultResult struct {
	Vault                   string
	ID                      string
	WebURL                  string `json:",omitempty"`
	Name                    string
	LockStatus              string
	RepositoryPermissions   []RepositoryPermissionInfo
	OidcSubject             string
	ApprovalsEnabled        bool
	RequiredApprovals       int
	AllowPublicRepositories bool
}

func (s Service) CreateVault(cfg CreateVaultConfig) (*CreateVaultResult, error) {
	err := cfg.Validate()
	if err != nil {
		return nil, errors.Wrap(err, "validation failed")
	}

	repoPermissions := []api.CreateVaultRepoPermission{}
	for _, rp := range cfg.RepositoryPermissions {
		slug, pattern, _ := strings.Cut(rp, ":")
		repoPermissions = append(repoPermissions, api.CreateVaultRepoPermission{
			RepositorySlug: slug,
			BranchPattern:  pattern,
		})
	}

	apiConfig := api.CreateVaultConfig{
		Name:                  cfg.Name,
		Unlocked:              cfg.Unlocked,
		RepositoryPermissions: repoPermissions,
	}
	if cfg.ApprovalsEnabledSet {
		apiConfig.ApprovalsEnabled = &cfg.ApprovalsEnabled
	}
	if cfg.RequiredApprovalsSet {
		apiConfig.RequiredApprovals = &cfg.RequiredApprovals
	}
	if cfg.AllowPublicRepositoriesSet {
		apiConfig.OpenSourceReposCanAccess = &cfg.AllowPublicRepositories
	}

	apiResult, err := s.APIClient.CreateVault(apiConfig)

	if err != nil {
		return nil, errors.Wrap(err, "unable to create vault")
	}

	vault := vaultInfo(apiResult.Vault)
	if vault.Name == "" {
		vault.Name = cfg.Name
		if cfg.Unlocked {
			vault.LockStatus = "unlocked"
		} else {
			vault.LockStatus = "locked"
		}
		vault.RepositoryPermissions = make([]RepositoryPermissionInfo, len(repoPermissions))
		for i, permission := range repoPermissions {
			vault.RepositoryPermissions[i] = RepositoryPermissionInfo{
				RepositorySlug: permission.RepositorySlug,
				BranchPattern:  permission.BranchPattern,
			}
		}
	}
	result := &CreateVaultResult{
		Vault:                   cfg.Name,
		ID:                      vault.ID,
		WebURL:                  vault.WebURL,
		Name:                    vault.Name,
		LockStatus:              vault.LockStatus,
		RepositoryPermissions:   vault.RepositoryPermissions,
		OidcSubject:             vault.OidcSubject,
		ApprovalsEnabled:        vault.ApprovalsEnabled,
		RequiredApprovals:       vault.RequiredApprovals,
		AllowPublicRepositories: vault.AllowPublicRepositories,
	}

	if cfg.Json {
		if err := json.NewEncoder(s.Stdout).Encode(result); err != nil {
			return nil, errors.Wrap(err, "unable to encode JSON output")
		}
	} else {
		fmt.Fprintf(s.Stdout, "Created vault %q.\n", cfg.Name)
	}

	return result, nil
}

type VaultInfo struct {
	ID                      string
	WebURL                  string `json:",omitempty"`
	Name                    string
	LockStatus              string
	RepositoryPermissions   []RepositoryPermissionInfo
	OidcSubject             string
	ApprovalsEnabled        bool
	RequiredApprovals       int
	AllowPublicRepositories bool
}

type RepositoryPermissionInfo struct {
	RepositorySlug string
	BranchPattern  string
}

type ListVaultsResult struct {
	Vaults []VaultInfo
}

type ListVaultsConfig struct {
	Json bool
}

type ShowVaultConfig struct {
	Vault string
	Json  bool
}

type ShowVaultResult = VaultInfo

type UpdateVaultConfig struct {
	Vault                      string
	Name                       string
	NameSet                    bool
	Unlocked                   bool
	UnlockedSet                bool
	RepositoryPermissions      []string
	ClearRepositoryPermissions bool
	Yes                        bool
	ApprovalsEnabled           bool
	ApprovalsEnabledSet        bool
	RequiredApprovals          int
	RequiredApprovalsSet       bool
	AllowPublicRepositories    bool
	AllowPublicRepositoriesSet bool
	Json                       bool
}

type UpdateVaultResult = VaultInfo

type DeleteVaultConfig struct {
	Vault string
	Json  bool
	Yes   bool
}

type DeleteVaultResult = VaultInfo

func vaultInfo(vault api.Vault) VaultInfo {
	permissions := make([]RepositoryPermissionInfo, len(vault.RepositoryPermissions))
	for i, permission := range vault.RepositoryPermissions {
		permissions[i] = RepositoryPermissionInfo{
			RepositorySlug: permission.RepositorySlug,
			BranchPattern:  permission.BranchPattern,
		}
	}
	return VaultInfo{
		ID:                      vault.ID,
		WebURL:                  vault.WebURL,
		Name:                    vault.Name,
		LockStatus:              vault.LockStatus,
		RepositoryPermissions:   permissions,
		OidcSubject:             vault.OidcSubject,
		ApprovalsEnabled:        vault.ApprovalsEnabled,
		RequiredApprovals:       vault.RequiredApprovals,
		AllowPublicRepositories: vault.OpenSourceReposCanAccess,
	}
}

func writeVault(stdout interface{ Write([]byte) (int, error) }, vault VaultInfo) {
	permissions := make([]string, len(vault.RepositoryPermissions))
	for i, permission := range vault.RepositoryPermissions {
		permissions[i] = permission.RepositorySlug + ":" + permission.BranchPattern
	}
	fmt.Fprintf(stdout, "ID: %s\n", vault.ID)
	fmt.Fprintf(stdout, "Name: %s\n", vault.Name)
	fmt.Fprintf(stdout, "Lock status: %s\n", vault.LockStatus)
	fmt.Fprintf(stdout, "Repository permissions: %s\n", strings.Join(permissions, ", "))
	fmt.Fprintf(stdout, "OIDC subject: %s\n", vault.OidcSubject)
	fmt.Fprintf(stdout, "Approvals enabled: %t\n", vault.ApprovalsEnabled)
	fmt.Fprintf(stdout, "Required approvals: %d\n", vault.RequiredApprovals)
	fmt.Fprintf(stdout, "Allow public repositories: %t\n", vault.AllowPublicRepositories)
}

func (s Service) ListVaults(cfg ListVaultsConfig) (*ListVaultsResult, error) {
	apiResult, err := s.APIClient.ListVaults()
	if err != nil {
		return nil, errors.Wrap(err, "unable to list vaults")
	}

	vaults := make([]VaultInfo, len(apiResult.Vaults))
	for i, vault := range apiResult.Vaults {
		vaults[i] = vaultInfo(vault)
	}

	result := &ListVaultsResult{Vaults: vaults}
	if cfg.Json {
		if err := json.NewEncoder(s.Stdout).Encode(result); err != nil {
			return nil, errors.Wrap(err, "unable to encode JSON output")
		}
	} else if len(vaults) == 0 {
		fmt.Fprintln(s.Stdout, "No vaults found.")
	} else {
		nameWidth := len("NAME")
		statusWidth := len("LOCK STATUS")
		for _, vault := range vaults {
			if len(vault.Name) > nameWidth {
				nameWidth = len(vault.Name)
			}
			if len(vault.LockStatus) > statusWidth {
				statusWidth = len(vault.LockStatus)
			}
		}
		format := fmt.Sprintf("%%-%ds  %%-%ds  %%s\n", nameWidth, statusWidth)
		fmt.Fprintf(s.Stdout, format, "NAME", "LOCK STATUS", "REPOSITORY PERMISSIONS")
		for _, vault := range vaults {
			permissions := make([]string, len(vault.RepositoryPermissions))
			for i, permission := range vault.RepositoryPermissions {
				permissions[i] = permission.RepositorySlug + ":" + permission.BranchPattern
			}
			fmt.Fprintf(s.Stdout, format, vault.Name, vault.LockStatus, strings.Join(permissions, ", "))
		}
	}

	return result, nil
}

func (s Service) ShowVault(cfg ShowVaultConfig) (*ShowVaultResult, error) {
	vaultID, err := s.resolveVaultID(cfg.Vault)
	if err != nil {
		return nil, err
	}

	apiResult, err := s.APIClient.ShowVault(api.ShowVaultConfig{VaultID: vaultID})
	if err != nil {
		return nil, errors.Wrap(err, "unable to show vault")
	}
	result := vaultInfo(apiResult.Vault)
	if cfg.Json {
		if err := json.NewEncoder(s.Stdout).Encode(result); err != nil {
			return nil, errors.Wrap(err, "unable to encode JSON output")
		}
	} else {
		writeVault(s.Stdout, result)
	}

	return &result, nil
}

func (s Service) UpdateVault(cfg UpdateVaultConfig) (*UpdateVaultResult, error) {
	if len(cfg.RepositoryPermissions) > 0 && cfg.ClearRepositoryPermissions {
		return nil, errors.New("use either --repository-permission or --clear-repository-permissions, not both")
	}
	if !cfg.NameSet && !cfg.UnlockedSet && !cfg.ApprovalsEnabledSet && !cfg.RequiredApprovalsSet &&
		!cfg.AllowPublicRepositoriesSet && len(cfg.RepositoryPermissions) == 0 && !cfg.ClearRepositoryPermissions {
		return nil, errors.New("provide at least one field to update")
	}
	if cfg.NameSet && cfg.Name == "" {
		return nil, errors.New("the vault name must not be empty")
	}

	apiConfig := api.UpdateVaultConfig{}
	if cfg.ClearRepositoryPermissions {
		apiConfig.RepositoryPermissions = []api.CreateVaultRepoPermission{}
	}
	for _, permission := range cfg.RepositoryPermissions {
		slug, pattern, _ := strings.Cut(permission, ":")
		if slug == "" || pattern == "" || strings.Contains(pattern, ":") || strings.ContainsFunc(permission, unicode.IsSpace) {
			return nil, errors.Errorf("invalid repository permission %q: expected REPO_SLUG:REF_PATTERN", permission)
		}
		apiConfig.RepositoryPermissions = append(apiConfig.RepositoryPermissions, api.CreateVaultRepoPermission{
			RepositorySlug: slug,
			BranchPattern:  pattern,
		})
	}
	if cfg.NameSet {
		apiConfig.Name = &cfg.Name
	}
	if cfg.UnlockedSet {
		apiConfig.Unlocked = &cfg.Unlocked
	}
	if cfg.ApprovalsEnabledSet {
		apiConfig.ApprovalsEnabled = &cfg.ApprovalsEnabled
	}
	if cfg.RequiredApprovalsSet {
		apiConfig.RequiredApprovals = &cfg.RequiredApprovals
	}
	if cfg.AllowPublicRepositoriesSet {
		apiConfig.OpenSourceReposCanAccess = &cfg.AllowPublicRepositories
	}

	vaultID, err := s.resolveVaultID(cfg.Vault)
	if err != nil {
		return nil, err
	}
	if apiConfig.RepositoryPermissions != nil {
		prompt := fmt.Sprintf("Replace repository grants on vault %q, removing any repository grants you omitted?", cfg.Vault)
		if cfg.ClearRepositoryPermissions {
			prompt = fmt.Sprintf("Remove all repository grants from vault %q?", cfg.Vault)
		}
		if err := s.confirmDestruction(prompt, cfg.Yes); err != nil {
			return nil, err
		}
	}
	apiConfig.VaultID = vaultID
	apiResult, err := s.APIClient.UpdateVault(apiConfig)
	if err != nil {
		return nil, errors.Wrap(err, "unable to update vault")
	}
	result := vaultInfo(apiResult.Vault)
	if cfg.Json {
		if err := json.NewEncoder(s.Stdout).Encode(result); err != nil {
			return nil, errors.Wrap(err, "unable to encode JSON output")
		}
	} else {
		fmt.Fprintf(s.Stdout, "Updated vault %q.\n\n", result.Name)
		writeVault(s.Stdout, result)
	}

	return &result, nil
}

func (s Service) DeleteVault(cfg DeleteVaultConfig) (*DeleteVaultResult, error) {
	vaultID, err := s.resolveVaultID(cfg.Vault)
	if err != nil {
		return nil, err
	}
	apiResult, err := s.APIClient.ShowVault(api.ShowVaultConfig{VaultID: vaultID})
	if err != nil {
		return nil, errors.Wrap(err, "unable to show vault")
	}
	vault := vaultInfo(apiResult.Vault)

	if err := s.confirmDestruction(fmt.Sprintf("Delete vault %q?", vault.Name), cfg.Yes); err != nil {
		return nil, err
	}
	if _, err := s.APIClient.DeleteVault(api.DeleteVaultConfig{VaultID: vault.ID}); err != nil {
		return nil, errors.Wrap(err, "unable to delete vault")
	}
	vault.WebURL = ""

	if cfg.Json {
		if err := json.NewEncoder(s.Stdout).Encode(vault); err != nil {
			return nil, errors.Wrap(err, "unable to encode JSON output")
		}
	} else {
		fmt.Fprintf(s.Stdout, "Deleted vault %q.\n", vault.Name)
	}

	return &vault, nil
}
