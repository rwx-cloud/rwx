package cli

import (
	"encoding/json"
	"fmt"

	"github.com/rwx-cloud/rwx/internal/api"
	"github.com/rwx-cloud/rwx/internal/errors"
)

type GroupMembershipConfig struct {
	Group string
	User  string
	Json  bool
	Yes   bool
}

type GroupMembershipResult struct {
	GroupID string
	UserID  string
}

func (s Service) resolveGroupMembership(cfg GroupMembershipConfig) (api.GroupMembership, error) {
	group, err := s.ResolveGroup(cfg.Group)
	if err != nil {
		return api.GroupMembership{}, err
	}
	userID, err := s.APIClient.LookupUserID(cfg.User)
	if errors.Is(err, errors.ErrNotFound) {
		return api.GroupMembership{}, errors.Wrapf(errors.ErrNotFound, "active user %q", cfg.User)
	}
	if err != nil {
		return api.GroupMembership{}, errors.Wrap(err, "unable to look up user")
	}
	return api.GroupMembership{GroupID: group.ID, UserID: userID}, nil
}

func (s Service) ShowGroupMembership(cfg GroupMembershipConfig) (*GroupMembershipResult, error) {
	pair, err := s.resolveGroupMembership(cfg)
	if err != nil {
		return nil, err
	}
	membership, err := s.APIClient.ShowGroupMembership(pair)
	if err != nil {
		return nil, errors.Wrap(err, "unable to show direct group membership")
	}
	return s.outputGroupMembership(*membership, cfg.Json, "User %s is a direct member of group %s.\n")
}

func (s Service) AddGroupMembership(cfg GroupMembershipConfig) (*GroupMembershipResult, error) {
	pair, err := s.resolveGroupMembership(cfg)
	if err != nil {
		return nil, err
	}
	membership, err := s.APIClient.AddGroupMembership(pair)
	if err != nil {
		return nil, errors.Wrap(err, "unable to add direct group membership")
	}
	return s.outputGroupMembership(*membership, cfg.Json, "Added user %s directly to group %s.\n")
}

func (s Service) RemoveGroupMembership(cfg GroupMembershipConfig) (*GroupMembershipResult, error) {
	pair, err := s.resolveGroupMembership(cfg)
	if err != nil {
		return nil, err
	}
	if !cfg.Yes && s.StderrIsTTY {
		if _, err := s.APIClient.ShowGroupMembership(pair); err != nil {
			return nil, errors.Wrap(err, "unable to show direct group membership")
		}
	}
	prompt := fmt.Sprintf("Remove the direct membership of user %s in group %s?", pair.UserID, pair.GroupID)
	if err := s.confirmDestruction(prompt, cfg.Yes); err != nil {
		return nil, err
	}
	if err := s.APIClient.RemoveGroupMembership(pair); err != nil {
		return nil, errors.Wrap(err, "unable to remove direct group membership")
	}
	return s.outputGroupMembership(pair, cfg.Json, "Removed the direct membership of user %s in group %s.\n")
}

func (s Service) outputGroupMembership(pair api.GroupMembership, jsonOutput bool, message string) (*GroupMembershipResult, error) {
	result := &GroupMembershipResult{GroupID: pair.GroupID, UserID: pair.UserID}
	if jsonOutput {
		if err := json.NewEncoder(s.Stdout).Encode(result); err != nil {
			return nil, err
		}
	} else {
		fmt.Fprintf(s.Stdout, message, pair.UserID, pair.GroupID)
	}
	return result, nil
}
