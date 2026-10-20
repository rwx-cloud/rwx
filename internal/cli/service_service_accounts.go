package cli

import (
	"encoding/json"
	"fmt"
	"strings"
	"text/tabwriter"

	"github.com/google/uuid"
	"github.com/rwx-cloud/rwx/internal/api"
	"github.com/rwx-cloud/rwx/internal/errors"
)

type ServiceAccountInfo struct {
	ID          string
	IdentityID  string
	Name        string
	DisplayName string
	Description *string
}

type ServiceAccountSelector struct {
	ServiceAccount string
	DisplayName    string
}

func (cfg ServiceAccountSelector) Validate() error {
	if (cfg.ServiceAccount == "") == (cfg.DisplayName == "") {
		return errors.Wrap(errors.ErrBadRequest, "provide a service-account ID or immutable name, or --display-name, but not both")
	}
	return nil
}

func serviceAccountInfo(account api.ServiceAccount) ServiceAccountInfo {
	return ServiceAccountInfo{ID: account.ID, IdentityID: account.IdentityID, Name: account.Name, DisplayName: account.DisplayName, Description: account.Description}
}

func (s Service) ResolveServiceAccount(cfg ServiceAccountSelector) (*ServiceAccountInfo, error) {
	return s.resolveServiceAccount(cfg, false)
}

func (s Service) resolveServiceAccount(cfg ServiceAccountSelector, includeWarnings bool) (*ServiceAccountInfo, error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	id := cfg.ServiceAccount
	if _, err := uuid.Parse(id); err != nil {
		account, err := s.serviceAccountByName(cfg)
		if err != nil || !includeWarnings {
			return account, err
		}
		id = account.ID
	}
	result, err := s.APIClient.ShowServiceAccount(id)
	if err != nil {
		return nil, errors.Wrap(err, "unable to show service account")
	}
	account := serviceAccountInfo(result.ServiceAccount)
	return &account, nil
}

func (s Service) serviceAccountByName(cfg ServiceAccountSelector) (*ServiceAccountInfo, error) {
	selector := cfg.ServiceAccount
	if cfg.DisplayName != "" {
		selector = cfg.DisplayName
	}
	query := api.ListServiceAccountsConfig{Key: cfg.ServiceAccount, Limit: 100}
	var match *ServiceAccountInfo
	for {
		page, err := s.APIClient.ListServiceAccounts(query)
		if err != nil {
			return nil, errors.Wrap(err, "unable to find service account")
		}
		for _, account := range page.ServiceAccounts {
			name := account.Name
			if cfg.DisplayName != "" {
				name = account.DisplayName
			}
			if name != selector {
				continue
			}
			if match != nil && match.ID != account.ID {
				return nil, errors.Wrapf(errors.ErrBadRequest, "more than one service account matches %q; use its ID or immutable name", selector)
			}
			info := serviceAccountInfo(account)
			match = &info
		}
		if page.Pagination.NextCursor == nil || *page.Pagination.NextCursor == "" {
			break
		}
		query.Cursor = *page.Pagination.NextCursor
	}
	if match == nil {
		return nil, errors.Wrapf(errors.ErrNotFound, "service account %q was not found", selector)
	}
	return match, nil
}

type ListServiceAccountsConfig struct {
	Limit  int
	Cursor string
	Json   bool
}

type ListServiceAccountsResult struct {
	ServiceAccounts []ServiceAccountInfo
	Pagination      ServiceAccountPagination
}

type ServiceAccountPagination struct {
	NextCursor *string
	Limit      int
}

func (s Service) ListServiceAccounts(cfg ListServiceAccountsConfig) (*ListServiceAccountsResult, error) {
	if cfg.Limit < 0 || cfg.Limit > 100 {
		return nil, errors.Wrap(errors.ErrBadRequest, "limit must be between 1 and 100")
	}
	page, err := s.APIClient.ListServiceAccounts(api.ListServiceAccountsConfig{Limit: cfg.Limit, Cursor: cfg.Cursor})
	if err != nil {
		return nil, errors.Wrap(err, "unable to list service accounts")
	}
	result := &ListServiceAccountsResult{ServiceAccounts: make([]ServiceAccountInfo, 0, len(page.ServiceAccounts)), Pagination: ServiceAccountPagination{NextCursor: page.Pagination.NextCursor, Limit: page.Pagination.Limit}}
	for _, account := range page.ServiceAccounts {
		result.ServiceAccounts = append(result.ServiceAccounts, serviceAccountInfo(account))
	}
	if cfg.Json {
		if err := json.NewEncoder(s.Stdout).Encode(result); err != nil {
			return nil, errors.Wrap(err, "unable to encode JSON output")
		}
	} else {
		writer := tabwriter.NewWriter(s.Stdout, 0, 0, 2, ' ', 0)
		if len(result.ServiceAccounts) > 0 {
			fmt.Fprintln(writer, "ID\tNAME\tDISPLAY NAME")
		}
		for _, account := range result.ServiceAccounts {
			fmt.Fprintf(writer, "%s\t%s\t%s\n", account.ID, account.Name, account.DisplayName)
		}
		if err := writer.Flush(); err != nil {
			return nil, errors.Wrap(err, "unable to write service accounts")
		}
		if len(result.ServiceAccounts) == 0 {
			fmt.Fprintln(s.Stdout, "No service accounts found.")
		}
		if result.Pagination.NextCursor != nil && *result.Pagination.NextCursor != "" {
			fmt.Fprintf(s.Stderr, "\nMore results available. Fetch the next page with --cursor %s\n", *result.Pagination.NextCursor)
		}
	}
	return result, nil
}

type ShowServiceAccountConfig struct {
	ServiceAccountSelector
	Json bool
}

type ShowServiceAccountResult = ServiceAccountInfo
type UpdateServiceAccountResult = ServiceAccountInfo
type DeactivateServiceAccountResult = ServiceAccountInfo

func (s Service) ShowServiceAccount(cfg ShowServiceAccountConfig) (*ShowServiceAccountResult, error) {
	account, err := s.resolveServiceAccount(cfg.ServiceAccountSelector, true)
	if err != nil {
		return nil, err
	}
	if err := s.writeServiceAccount(*account, cfg.Json); err != nil {
		return nil, err
	}
	return account, nil
}

type CreateServiceAccountConfig struct {
	DisplayName string
	Description *string
	ShowToken   bool
	Json        bool
}

type CreateServiceAccountResult struct {
	ServiceAccountInfo
	Token string
}

func (s Service) CreateServiceAccount(cfg CreateServiceAccountConfig) (*CreateServiceAccountResult, error) {
	if strings.TrimSpace(cfg.DisplayName) == "" {
		return nil, errors.Wrap(errors.ErrBadRequest, "display name must be provided")
	}
	response, err := s.APIClient.CreateServiceAccount(api.CreateServiceAccountConfig{DisplayName: cfg.DisplayName, Description: cfg.Description})
	if err != nil {
		return nil, errors.Wrap(err, "unable to create service account")
	}
	result := &CreateServiceAccountResult{ServiceAccountInfo: serviceAccountInfo(response.ServiceAccount), Token: response.Token}
	if cfg.Json {
		if err := json.NewEncoder(s.Stdout).Encode(result); err != nil {
			return nil, errors.Wrap(err, "unable to encode JSON output")
		}
		return result, nil
	}
	if err := s.writeServiceAccount(result.ServiceAccountInfo, false); err != nil {
		return nil, err
	}
	if cfg.ShowToken {
		if _, err := fmt.Fprintf(s.Stdout, "Token: %s\n", result.Token); err != nil {
			return nil, errors.Wrap(err, "unable to write access token")
		}
	} else {
		fmt.Fprintln(s.Stdout, "RWX issued an access token. You can only view it at creation with --show-token or --json.")
	}
	return result, nil
}

type UpdateServiceAccountConfig struct {
	ServiceAccountSelector
	DisplayName *string
	Description *string
	Json        bool
}

func (s Service) UpdateServiceAccount(cfg UpdateServiceAccountConfig) (*UpdateServiceAccountResult, error) {
	if cfg.DisplayName == nil && cfg.Description == nil {
		return nil, errors.Wrap(errors.ErrBadRequest, "provide --new-display-name or --description to update")
	}
	if cfg.DisplayName != nil && strings.TrimSpace(*cfg.DisplayName) == "" {
		return nil, errors.Wrap(errors.ErrBadRequest, "display name must not be empty")
	}
	account, err := s.ResolveServiceAccount(cfg.ServiceAccountSelector)
	if err != nil {
		return nil, err
	}
	response, err := s.APIClient.UpdateServiceAccount(api.UpdateServiceAccountConfig{ID: account.ID, DisplayName: cfg.DisplayName, Description: cfg.Description})
	if err != nil {
		return nil, errors.Wrap(err, "unable to update service account")
	}
	updated := serviceAccountInfo(response.ServiceAccount)
	if err := s.writeServiceAccount(updated, cfg.Json); err != nil {
		return nil, err
	}
	return &updated, nil
}

type DeactivateServiceAccountConfig struct {
	ServiceAccountSelector
	Yes  bool
	Json bool
}

func (s Service) DeactivateServiceAccount(cfg DeactivateServiceAccountConfig) (*DeactivateServiceAccountResult, error) {
	account, err := s.resolveServiceAccount(cfg.ServiceAccountSelector, !cfg.Yes && s.StderrIsTTY)
	if err != nil {
		return nil, err
	}
	prompt := fmt.Sprintf("Deactivate service account %q (%s)? This revokes its access tokens and ends its group memberships.", account.Name, account.ID)
	if err := s.confirmDestruction(prompt, cfg.Yes); err != nil {
		return nil, err
	}
	if err := s.APIClient.DeactivateServiceAccount(account.ID); err != nil {
		return nil, errors.Wrap(err, "unable to deactivate service account")
	}
	if !cfg.Json {
		fmt.Fprintln(s.Stdout, "Deactivated service account. Its access tokens were revoked and its group memberships ended.")
	}
	if err := s.writeServiceAccount(*account, cfg.Json); err != nil {
		return nil, err
	}
	return account, nil
}

func (s Service) writeServiceAccount(account ServiceAccountInfo, useJSON bool) error {
	if useJSON {
		return errors.Wrap(json.NewEncoder(s.Stdout).Encode(account), "unable to encode JSON output")
	}
	fmt.Fprintf(s.Stdout, "ID: %s\nIdentity ID: %s\nName: %s\nDisplay name: %s\n", account.ID, account.IdentityID, account.Name, account.DisplayName)
	if account.Description != nil {
		fmt.Fprintf(s.Stdout, "Description: %s\n", *account.Description)
	}
	return nil
}
