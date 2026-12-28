package api

import (
	"net/http"
	"net/url"

	"github.com/rwx-cloud/rwx/internal/errors"
)

type GroupMembership struct {
	GroupID          string `json:"group_id"`
	UserID           string `json:"user_id,omitempty"`
	ServiceAccountID string `json:"service_account_id,omitempty"`
}

func (pair GroupMembership) endpoint() string {
	if pair.ServiceAccountID != "" {
		return "/mint/api/group_service_account_memberships"
	}
	return "/mint/api/group_user_memberships"
}

func (c Client) ShowGroupMembership(pair GroupMembership) (*GroupMembership, error) {
	return c.groupMembershipRequest(http.MethodGet, pair)
}

func (c Client) AddGroupMembership(pair GroupMembership) (*GroupMembership, error) {
	return c.groupMembershipRequest(http.MethodPost, pair)
}

func (c Client) RemoveGroupMembership(pair GroupMembership) error {
	return c.identityRequest(http.MethodDelete, pair.endpoint(), pair, nil)
}

func (c Client) groupMembershipRequest(method string, pair GroupMembership) (*GroupMembership, error) {
	endpoint := pair.endpoint()
	var body any = pair
	if method == http.MethodGet {
		params := url.Values{"group_id": {pair.GroupID}}
		if pair.ServiceAccountID != "" {
			params.Set("service_account_id", pair.ServiceAccountID)
		} else {
			params.Set("user_id", pair.UserID)
		}
		endpoint += "?" + params.Encode()
		body = nil
	}
	var result struct {
		User           GroupMembership `json:"group_user_membership"`
		ServiceAccount GroupMembership `json:"group_service_account_membership"`
	}
	if err := c.identityRequest(method, endpoint, body, &result); err != nil {
		return nil, err
	}
	membership := result.User
	if pair.ServiceAccountID != "" {
		membership = result.ServiceAccount
	}
	if membership != pair {
		return nil, errors.New("unexpected group membership in API response")
	}
	return &membership, nil
}
