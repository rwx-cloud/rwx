package mocks

import (
	"github.com/rwx-cloud/rwx/internal/api"
	"github.com/rwx-cloud/rwx/internal/errors"
)

func (c *API) ShowGroupMembership(pair api.GroupMembership) (*api.GroupMembership, error) {
	if c.MockShowGroupMembership != nil {
		return c.MockShowGroupMembership(pair)
	}
	return nil, errors.New("MockShowGroupMembership was not configured")
}

func (c *API) AddGroupMembership(pair api.GroupMembership) (*api.GroupMembership, error) {
	if c.MockAddGroupMembership != nil {
		return c.MockAddGroupMembership(pair)
	}
	return nil, errors.New("MockAddGroupMembership was not configured")
}

func (c *API) RemoveGroupMembership(pair api.GroupMembership) error {
	if c.MockRemoveGroupMembership != nil {
		return c.MockRemoveGroupMembership(pair)
	}
	return errors.New("MockRemoveGroupMembership was not configured")
}
