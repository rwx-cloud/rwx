package api

import (
	"net/http"
	"net/url"
	"strconv"
)

type ServiceAccount struct {
	ID          string  `json:"id"`
	IdentityID  string  `json:"identity_id"`
	Name        string  `json:"name"`
	DisplayName string  `json:"display_name"`
	Description *string `json:"description"`
}

type ListServiceAccountsConfig struct {
	Key    string
	Limit  int
	Cursor string
}

type ServiceAccountPagination struct {
	NextCursor *string `json:"next_cursor"`
	Limit      int     `json:"limit"`
}

type ListServiceAccountsResult struct {
	ServiceAccounts []ServiceAccount         `json:"service_accounts"`
	Pagination      ServiceAccountPagination `json:"pagination"`
}

type ServiceAccountResult struct {
	ServiceAccount ServiceAccount `json:"service_account"`
}

type CreateServiceAccountConfig struct {
	DisplayName string  `json:"display_name"`
	Description *string `json:"description,omitempty"`
}

type CreateServiceAccountResult struct {
	ServiceAccount
	Token string `json:"token"`
}

type UpdateServiceAccountConfig struct {
	ID          string  `json:"-"`
	DisplayName *string `json:"display_name,omitempty"`
	Description *string `json:"description,omitempty"`
}

func (c Client) ListServiceAccounts(cfg ListServiceAccountsConfig) (*ListServiceAccountsResult, error) {
	query := url.Values{}
	if cfg.Key != "" {
		query.Set("key", cfg.Key)
	}
	if cfg.Limit != 0 {
		query.Set("limit", strconv.Itoa(cfg.Limit))
	}
	if cfg.Cursor != "" {
		query.Set("cursor", cfg.Cursor)
	}
	result := &ListServiceAccountsResult{ServiceAccounts: []ServiceAccount{}}
	if err := c.identityRequest(http.MethodGet, "/mint/api/service_accounts?"+query.Encode(), nil, result); err != nil {
		return nil, err
	}
	return result, nil
}

func (c Client) ShowServiceAccount(id string) (*ServiceAccountResult, error) {
	result := &ServiceAccountResult{}
	if err := c.identityRequest(http.MethodGet, "/mint/api/service_accounts/"+url.PathEscape(id), nil, result); err != nil {
		return nil, err
	}
	return result, nil
}

func (c Client) CreateServiceAccount(cfg CreateServiceAccountConfig) (*CreateServiceAccountResult, error) {
	var response struct {
		ServiceAccount CreateServiceAccountResult `json:"service_account"`
	}
	if err := c.identityRequest(http.MethodPost, "/mint/api/service_accounts", cfg, &response); err != nil {
		return nil, err
	}
	return &response.ServiceAccount, nil
}

func (c Client) UpdateServiceAccount(cfg UpdateServiceAccountConfig) (*ServiceAccountResult, error) {
	result := &ServiceAccountResult{}
	if err := c.identityRequest(http.MethodPatch, "/mint/api/service_accounts/"+url.PathEscape(cfg.ID), cfg, result); err != nil {
		return nil, err
	}
	return result, nil
}

func (c Client) DeactivateServiceAccount(id string) error {
	return c.identityRequest(http.MethodDelete, "/mint/api/service_accounts/"+url.PathEscape(id), nil, nil)
}
