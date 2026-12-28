package api

import (
	"net/http"
	"net/url"

	"github.com/google/uuid"
	"github.com/rwx-cloud/rwx/internal/errors"
)

func (c Client) LookupUserID(emailOrID string) (string, error) {
	const base = "/mint/api/organization_users/"
	endpoint := base + "lookup?email=" + url.QueryEscape(emailOrID)
	if id, err := uuid.Parse(emailOrID); err == nil {
		endpoint = base + id.String()
	}
	var result struct {
		User struct {
			ID string `json:"id"`
		} `json:"user"`
	}
	if err := c.identityRequest(http.MethodGet, endpoint, nil, &result); err != nil {
		return "", err
	}
	if result.User.ID == "" {
		return "", errors.New("missing user ID in API response")
	}
	return result.User.ID, nil
}
