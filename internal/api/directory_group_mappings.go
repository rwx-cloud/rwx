package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"

	"github.com/rwx-cloud/rwx/internal/errors"
)

type DirectoryGroupMapping struct {
	ID               string `json:"id,omitempty"`
	DirectoryID      string `json:"directory_id"`
	DirectoryGroupID string `json:"directory_group_id"`
	GroupID          string `json:"group_id"`
}

type MappingReconciliation struct {
	ID     string `json:"reconciliation_id"`
	Status string `json:"status"`
	Error  string `json:"error"`
}

type DirectoryGroupMappingResult struct {
	Mapping        *DirectoryGroupMapping
	Reconciliation MappingReconciliation
}

func (r DirectoryGroupMappingResult) TargetGroupID() string {
	if r.Mapping == nil {
		return ""
	}
	return r.Mapping.GroupID
}

const directoryGroupMappings = "/mint/api/directory_group_mappings"

func (c Client) ShowDirectoryGroupMapping(ctx context.Context, id string) (*DirectoryGroupMappingResult, error) {
	return c.directoryGroupMappingRequest(ctx, http.MethodGet, id, nil)
}

func (c Client) CreateDirectoryGroupMapping(ctx context.Context, mapping DirectoryGroupMapping) (*DirectoryGroupMappingResult, error) {
	return c.directoryGroupMappingRequest(ctx, http.MethodPost, "", mapping)
}

func (c Client) UpdateDirectoryGroupMapping(ctx context.Context, id, groupID string) (*DirectoryGroupMappingResult, error) {
	return c.directoryGroupMappingRequest(ctx, http.MethodPatch, id, map[string]string{"group_id": groupID})
}

func (c Client) RemoveDirectoryGroupMapping(ctx context.Context, id string) (*DirectoryGroupMappingResult, error) {
	return c.directoryGroupMappingRequest(ctx, http.MethodDelete, id, nil)
}

func (c Client) directoryGroupMappingRequest(ctx context.Context, method, id string, body any) (*DirectoryGroupMappingResult, error) {
	endpoint := directoryGroupMappings
	if method != http.MethodPost {
		endpoint += "/" + url.PathEscape(id)
	}
	resp, err := c.sendIdentityRequest(ctx, method, endpoint, body)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	var response struct {
		Mapping        json.RawMessage       `json:"directory_group_mapping"`
		Reconciliation MappingReconciliation `json:"reconciliation"`
	}
	if method == http.MethodGet && resp.StatusCode == http.StatusNotFound {
		if err := json.NewDecoder(resp.Body).Decode(&response); err != nil || string(response.Mapping) != "null" || response.Reconciliation.Status == "" {
			return nil, errors.Wrap(errors.ErrNotFound, "directory group mapping source")
		}
		return &DirectoryGroupMappingResult{Reconciliation: response.Reconciliation}, nil
	}
	if err := c.decodeIdentityResponse(resp, &response); err != nil {
		return nil, err
	}
	result := &DirectoryGroupMappingResult{Reconciliation: response.Reconciliation}
	if method == http.MethodDelete {
		if string(response.Mapping) != "null" {
			return nil, errors.Wrap(errors.ErrInternalServerError, "RWX did not confirm mapping removal")
		}
		return result, nil
	}
	if err := json.Unmarshal(response.Mapping, &result.Mapping); err != nil || result.Mapping == nil {
		return nil, errors.Wrap(errors.ErrInternalServerError, "unexpected directory group mapping in API response")
	}
	return result, nil
}

func (c Client) GetMappingReconciliation(ctx context.Context, id, reconciliationID string) (MappingReconciliation, error) {
	endpoint := directoryGroupMappings + "/" + url.PathEscape(id) + "/reconciliation?reconciliation_id=" + url.QueryEscape(reconciliationID)
	resp, err := c.sendIdentityRequest(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return MappingReconciliation{}, err
	}
	defer resp.Body.Close()
	var response struct {
		Reconciliation MappingReconciliation `json:"reconciliation"`
	}
	if err := c.decodeIdentityResponse(resp, &response); err != nil {
		return MappingReconciliation{}, err
	}
	return response.Reconciliation, nil
}
