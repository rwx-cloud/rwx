package api

import (
	"net/http"
	"net/url"

	"github.com/google/uuid"
)

type User struct {
	ID         string `json:"id"`
	IdentityID string `json:"identity_id"`
	Email      string `json:"email"`
}

func (c Client) ShowUser(emailOrID string) (*User, error) {
	const base = "/mint/api/organization_users/"
	endpoint := base + "lookup?email=" + url.QueryEscape(emailOrID)
	if id, err := uuid.Parse(emailOrID); err == nil {
		endpoint = base + id.String()
	}
	var result struct {
		User User `json:"user"`
	}
	if err := c.identityRequest(http.MethodGet, endpoint, nil, &result); err != nil {
		return nil, err
	}
	return &result.User, nil
}
