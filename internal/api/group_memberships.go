package api

import (
	"net/http"
	"net/url"
)

type GroupMembership struct {
	GroupID string `json:"group_id"`
	UserID  string `json:"user_id"`
}

func (c Client) ShowGroupMembership(pair GroupMembership) (*GroupMembership, error) {
	params := url.Values{"group_id": {pair.GroupID}, "user_id": {pair.UserID}}
	return c.groupMembershipRequest(http.MethodGet, "/mint/api/group_user_memberships?"+params.Encode(), nil)
}

func (c Client) AddGroupMembership(pair GroupMembership) (*GroupMembership, error) {
	return c.groupMembershipRequest(http.MethodPost, "/mint/api/group_user_memberships", pair)
}

func (c Client) RemoveGroupMembership(pair GroupMembership) error {
	return c.identityRequest(http.MethodDelete, "/mint/api/group_user_memberships", pair, nil)
}

func (c Client) groupMembershipRequest(method, endpoint string, body any) (*GroupMembership, error) {
	var result struct {
		Membership GroupMembership `json:"group_user_membership"`
	}
	if err := c.identityRequest(method, endpoint, body, &result); err != nil {
		return nil, err
	}
	return &result.Membership, nil
}
