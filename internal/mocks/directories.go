package mocks

import (
	"context"

	"github.com/rwx-cloud/rwx/internal/api"
	"github.com/rwx-cloud/rwx/internal/errors"
)

func (c *API) LookupDirectory(selector string) (*api.DirectoryEntry, error) {
	if c.MockLookupDirectory != nil {
		return c.MockLookupDirectory(selector)
	}
	return nil, errors.New("MockLookupDirectory was not configured")
}

func (c *API) LookupDirectoryGroup(directoryID, selector string) (*api.DirectoryEntry, error) {
	if c.MockLookupDirectoryGroup != nil {
		return c.MockLookupDirectoryGroup(directoryID, selector)
	}
	return nil, errors.New("MockLookupDirectoryGroup was not configured")
}

func (c *API) ShowDirectoryGroupMapping(ctx context.Context, id string) (*api.DirectoryGroupMappingResult, error) {
	if c.MockShowDirectoryGroupMapping != nil {
		return c.MockShowDirectoryGroupMapping(ctx, id)
	}
	return nil, errors.New("MockShowDirectoryGroupMapping was not configured")
}

func (c *API) CreateDirectoryGroupMapping(ctx context.Context, mapping api.DirectoryGroupMapping) (*api.DirectoryGroupMappingResult, error) {
	if c.MockCreateDirectoryGroupMapping != nil {
		return c.MockCreateDirectoryGroupMapping(ctx, mapping)
	}
	return nil, errors.New("MockCreateDirectoryGroupMapping was not configured")
}

func (c *API) UpdateDirectoryGroupMapping(ctx context.Context, id, groupID string) (*api.DirectoryGroupMappingResult, error) {
	if c.MockUpdateDirectoryGroupMapping != nil {
		return c.MockUpdateDirectoryGroupMapping(ctx, id, groupID)
	}
	return nil, errors.New("MockUpdateDirectoryGroupMapping was not configured")
}

func (c *API) RemoveDirectoryGroupMapping(ctx context.Context, id string) (*api.DirectoryGroupMappingResult, error) {
	if c.MockRemoveDirectoryGroupMapping != nil {
		return c.MockRemoveDirectoryGroupMapping(ctx, id)
	}
	return nil, errors.New("MockRemoveDirectoryGroupMapping was not configured")
}

func (c *API) GetMappingReconciliation(ctx context.Context, id, reconciliationID string) (api.MappingReconciliation, error) {
	if c.MockGetMappingReconciliation != nil {
		return c.MockGetMappingReconciliation(ctx, id, reconciliationID)
	}
	return api.MappingReconciliation{}, errors.New("MockGetMappingReconciliation was not configured")
}
