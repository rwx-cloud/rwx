package cli

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/google/uuid"
	"github.com/rwx-cloud/rwx/internal/api"
	"github.com/rwx-cloud/rwx/internal/errors"
)

type GroupMembershipConfig struct {
	Group          string
	User           string
	ServiceAccount string
	Json           bool
	Yes            bool
}

type GroupMembershipResult struct {
	GroupID          string
	UserID           string `json:",omitempty"`
	ServiceAccountID string `json:",omitempty"`
}

func (s Service) resolveGroupMembership(cfg GroupMembershipConfig) (api.GroupMembership, error) {
	hasUser := strings.TrimSpace(cfg.User) != ""
	hasAccount := strings.TrimSpace(cfg.ServiceAccount) != ""
	if hasUser == hasAccount {
		return api.GroupMembership{}, errors.Wrap(errors.ErrBadRequest, "provide exactly one of --user or --service-account")
	}
	group, err := s.ResolveGroup(cfg.Group)
	if err != nil {
		return api.GroupMembership{}, err
	}
	if hasUser {
		userID, err := s.APIClient.LookupUserID(cfg.User)
		if errors.Is(err, errors.ErrNotFound) {
			return api.GroupMembership{}, errors.Wrapf(errors.ErrNotFound, "active user %q", cfg.User)
		}
		if err != nil {
			return api.GroupMembership{}, errors.Wrap(err, "unable to look up user")
		}
		return api.GroupMembership{GroupID: group.ID, UserID: userID}, nil
	}
	if id, err := uuid.Parse(cfg.ServiceAccount); err == nil {
		return api.GroupMembership{GroupID: group.ID, ServiceAccountID: id.String()}, nil
	}
	account, err := s.ResolveServiceAccount(ServiceAccountSelector{ServiceAccount: cfg.ServiceAccount})
	if err != nil {
		return api.GroupMembership{}, err
	}
	return api.GroupMembership{GroupID: group.ID, ServiceAccountID: account.ID}, nil
}

func membershipSubject(pair api.GroupMembership) string {
	if pair.ServiceAccountID != "" {
		return "service account " + pair.ServiceAccountID
	}
	return "user " + pair.UserID
}

func groupMembershipError(action string, err error) error {
	if errors.Is(err, errors.ErrNotFound) {
		err = errors.ErrNotFound
	}
	return errors.Wrapf(err, "unable to %s direct group membership", action)
}

func (s Service) ShowGroupMembership(cfg GroupMembershipConfig) (*GroupMembershipResult, error) {
	pair, err := s.resolveGroupMembership(cfg)
	if err != nil {
		return nil, err
	}
	membership, err := s.APIClient.ShowGroupMembership(pair)
	if err != nil {
		return nil, groupMembershipError("show", err)
	}
	return s.outputGroupMembership(*membership, cfg.Json, "Direct member of group %[2]s: %[1]s.\n")
}

func (s Service) AddGroupMembership(cfg GroupMembershipConfig) (*GroupMembershipResult, error) {
	pair, err := s.resolveGroupMembership(cfg)
	if err != nil {
		return nil, err
	}
	membership, err := s.APIClient.AddGroupMembership(pair)
	if err != nil {
		return nil, groupMembershipError("add", err)
	}
	return s.outputGroupMembership(*membership, cfg.Json, "Added %s directly to group %s.\n")
}

func (s Service) RemoveGroupMembership(cfg GroupMembershipConfig) (*GroupMembershipResult, error) {
	pair, err := s.resolveGroupMembership(cfg)
	if err != nil {
		return nil, err
	}
	if !cfg.Yes && s.StderrIsTTY {
		if _, err := s.APIClient.ShowGroupMembership(pair); err != nil {
			return nil, groupMembershipError("show", err)
		}
	}
	prompt := fmt.Sprintf("Remove the direct membership of %s in group %s?", membershipSubject(pair), pair.GroupID)
	if err := s.confirmDestruction(prompt, cfg.Yes); err != nil {
		return nil, err
	}
	if err := s.APIClient.RemoveGroupMembership(pair); err != nil {
		return nil, groupMembershipError("remove", err)
	}
	return s.outputGroupMembership(pair, cfg.Json, "Removed the direct membership of %s in group %s.\n")
}

func (s Service) outputGroupMembership(pair api.GroupMembership, jsonOutput bool, message string) (*GroupMembershipResult, error) {
	result := &GroupMembershipResult{GroupID: pair.GroupID, UserID: pair.UserID, ServiceAccountID: pair.ServiceAccountID}
	if jsonOutput {
		if err := json.NewEncoder(s.Stdout).Encode(result); err != nil {
			return nil, err
		}
	} else {
		fmt.Fprintf(s.Stdout, message, membershipSubject(pair), pair.GroupID)
	}
	return result, nil
}
