package cli

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/rwx-cloud/rwx/internal/errors"
)

type ShowUserConfig struct {
	User string
	Json bool
}

type UserInfo struct {
	ID         string
	IdentityID string
	Email      string
}

func (s Service) ResolveUser(emailOrID string) (*UserInfo, error) {
	if strings.TrimSpace(emailOrID) == "" {
		return nil, errors.Wrap(errors.ErrBadRequest, "provide an email address or RWX user ID")
	}
	user, err := s.APIClient.ShowUser(emailOrID)
	if errors.Is(err, errors.ErrNotFound) {
		return nil, errors.Wrapf(errors.ErrNotFound, "active user %q", emailOrID)
	}
	if err != nil {
		return nil, errors.Wrap(err, "unable to look up user")
	}
	return &UserInfo{ID: user.ID, IdentityID: user.IdentityID, Email: user.Email}, nil
}

func (s Service) ShowUser(cfg ShowUserConfig) (*UserInfo, error) {
	user, err := s.ResolveUser(cfg.User)
	if err != nil {
		return nil, err
	}
	if cfg.Json {
		if err := json.NewEncoder(s.Stdout).Encode(user); err != nil {
			return nil, err
		}
	} else {
		fmt.Fprintf(s.Stdout, "User ID: %s\nIdentity ID: %s\nEmail: %s\n", user.ID, user.IdentityID, user.Email)
	}
	return user, nil
}
