package api

import (
	"net/http"
	"net/url"
	"strconv"
)

type Group struct {
	ID          string  `json:"id"`
	Name        string  `json:"name"`
	Description *string `json:"description"`
}

type GroupPagination struct {
	NextCursor *string `json:"next_cursor"`
	Limit      int     `json:"limit"`
}

type ListGroupsConfig struct {
	Name   string
	Limit  int
	Cursor string
}

type ListGroupsResult struct {
	Groups     []Group         `json:"groups"`
	Pagination GroupPagination `json:"pagination"`
}

type GroupResult struct {
	Group Group `json:"group"`
}

type CreateGroupConfig struct {
	Name        string  `json:"name"`
	Description *string `json:"description,omitempty"`
}

type UpdateGroupConfig struct {
	Name        *string `json:"name,omitempty"`
	Description *string `json:"description,omitempty"`
}

func (c Client) ListGroups(cfg ListGroupsConfig) (*ListGroupsResult, error) {
	params := url.Values{}
	if cfg.Name != "" {
		params.Set("name", cfg.Name)
	}
	if cfg.Limit > 0 {
		params.Set("limit", strconv.Itoa(cfg.Limit))
	}
	if cfg.Cursor != "" {
		params.Set("cursor", cfg.Cursor)
	}
	result := &ListGroupsResult{}
	if err := c.identityRequest(http.MethodGet, "/mint/api/groups?"+params.Encode(), nil, result); err != nil {
		return nil, err
	}
	return result, nil
}

func (c Client) ShowGroup(id string) (*GroupResult, error) {
	result := &GroupResult{}
	if err := c.identityRequest(http.MethodGet, "/mint/api/groups/"+url.PathEscape(id), nil, result); err != nil {
		return nil, err
	}
	return result, nil
}

func (c Client) CreateGroup(cfg CreateGroupConfig) (*GroupResult, error) {
	result := &GroupResult{}
	if err := c.identityRequest(http.MethodPost, "/mint/api/groups", cfg, result); err != nil {
		return nil, err
	}
	return result, nil
}

func (c Client) UpdateGroup(id string, cfg UpdateGroupConfig) (*GroupResult, error) {
	result := &GroupResult{}
	if err := c.identityRequest(http.MethodPatch, "/mint/api/groups/"+url.PathEscape(id), cfg, result); err != nil {
		return nil, err
	}
	return result, nil
}

func (c Client) DeleteGroup(id string) error {
	return c.identityRequest(http.MethodDelete, "/mint/api/groups/"+url.PathEscape(id), nil, nil)
}
