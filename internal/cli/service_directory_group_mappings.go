package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/rwx-cloud/rwx/internal/api"
	"github.com/rwx-cloud/rwx/internal/errors"
)

type DirectoryGroupMappingConfig struct {
	Directory      string
	DirectoryGroup string
	Group          string
	Wait           bool
	Timeout        time.Duration
	Yes            bool
	Json           bool
}

type DirectoryGroupMappingResult struct {
	DirectoryID          string
	DirectoryGroupID     string
	GroupID              *string
	ReconciliationStatus string
	ReconciliationID     string `json:",omitempty"`
	ReconciliationError  string `json:",omitempty"`
}

func (s Service) readDirectoryGroupMapping(ctx context.Context, source *api.DirectoryEntry) (*api.DirectoryGroupMappingResult, error) {
	current, err := s.APIClient.ShowDirectoryGroupMapping(ctx, source.ID)
	if err != nil {
		return nil, errors.Wrap(err, "unable to read directory group mapping")
	}
	if m := current.Mapping; m != nil && (m.ID != source.ID || m.DirectoryGroupID != source.ID || m.DirectoryID != source.DirectoryID || m.GroupID == "") {
		return nil, errors.Wrap(errors.ErrInternalServerError, "unexpected directory group mapping in API response")
	}
	switch current.Reconciliation.Status {
	case "pending", "succeeded", "failed", "unknown":
		return current, nil
	default:
		return nil, errors.Wrapf(errors.ErrInternalServerError, "unexpected membership reconciliation status %q", current.Reconciliation.Status)
	}
}

func (s Service) ShowDirectoryGroupMapping(ctx context.Context, cfg DirectoryGroupMappingConfig) (*DirectoryGroupMappingResult, error) {
	source, err := s.resolveDirectoryGroup(cfg.Directory, cfg.DirectoryGroup)
	if err != nil {
		return nil, err
	}
	current, err := s.readDirectoryGroupMapping(ctx, source)
	if err != nil {
		return nil, err
	}
	return s.outputDirectoryGroupMapping(source, current, cfg.Json)
}

func (s Service) SetDirectoryGroupMapping(ctx context.Context, cfg DirectoryGroupMappingConfig) (*DirectoryGroupMappingResult, error) {
	if strings.TrimSpace(cfg.Group) == "" {
		return nil, errors.Wrap(errors.ErrBadRequest, "provide a target RWX group name or ID")
	}
	return s.changeDirectoryGroupMapping(ctx, cfg, cfg.Group)
}

func (s Service) RemoveDirectoryGroupMapping(ctx context.Context, cfg DirectoryGroupMappingConfig) (*DirectoryGroupMappingResult, error) {
	return s.changeDirectoryGroupMapping(ctx, cfg, "")
}

func (s Service) changeDirectoryGroupMapping(ctx context.Context, cfg DirectoryGroupMappingConfig, target string) (*DirectoryGroupMappingResult, error) {
	if cfg.Wait && cfg.Timeout <= 0 {
		return nil, errors.Wrap(errors.ErrBadRequest, "--timeout must be a positive duration")
	}
	source, err := s.resolveDirectoryGroup(cfg.Directory, cfg.DirectoryGroup)
	if err != nil {
		return nil, err
	}
	var groupID string
	if id, err := uuid.Parse(target); err == nil {
		groupID = id.String()
	} else if target != "" {
		group, err := s.ResolveGroup(target)
		if err != nil {
			return nil, errors.Wrap(err, "unable to resolve target RWX group")
		}
		if group.ID == "" {
			return nil, errors.Wrap(errors.ErrInternalServerError, "missing target group ID in API response")
		}
		groupID = group.ID
	}
	current, err := s.readDirectoryGroupMapping(ctx, source)
	if err != nil {
		return nil, err
	}
	previous := current.TargetGroupID()
	if previous == groupID {
		switch current.Reconciliation.Status {
		case "succeeded":
			return s.outputDirectoryGroupMapping(source, current, cfg.Json)
		case "pending":
			return s.finishDirectoryGroupMapping(ctx, cfg, source, current)
		}
	}
	if !cfg.Yes && (groupID == "" || (previous != "" && previous != groupID)) {
		if err := s.confirmMappingChange(ctx, source, previous, groupID); err != nil {
			return nil, err
		}
	}
	var saved *api.DirectoryGroupMappingResult
	switch {
	case groupID == "":
		saved, err = s.APIClient.RemoveDirectoryGroupMapping(ctx, source.ID)
	case current.Mapping == nil:
		saved, err = s.APIClient.CreateDirectoryGroupMapping(ctx, api.DirectoryGroupMapping{
			DirectoryID: source.DirectoryID, DirectoryGroupID: source.ID, GroupID: groupID,
		})
	default:
		saved, err = s.APIClient.UpdateDirectoryGroupMapping(ctx, source.ID, groupID)
	}
	if err != nil {
		if errors.Is(err, errors.ErrUnauthenticated) || errors.Is(err, errors.ErrNotFound) {
			return nil, errors.Wrap(err, "unable to change directory group mapping")
		}
		observed, readErr := s.readDirectoryGroupMapping(ctx, source)
		if readErr == nil && observed.TargetGroupID() == groupID {
			result, _ := s.outputDirectoryGroupMapping(source, observed, cfg.Json)
			return result, errors.Wrap(err, "RWX shows the requested mapping state but reported an error")
		}
		return nil, errors.Wrap(err, "unable to confirm the mapping change; check `rwx directories mappings show` before retrying")
	}
	if groupID != "" {
		want := api.DirectoryGroupMapping{ID: source.ID, DirectoryID: source.DirectoryID, DirectoryGroupID: source.ID, GroupID: groupID}
		if saved.Mapping == nil || *saved.Mapping != want {
			return nil, errors.Wrap(errors.ErrInternalServerError, "RWX did not confirm the requested mapping; check `rwx directories mappings show` before retrying")
		}
	}
	return s.finishDirectoryGroupMapping(ctx, cfg, source, saved)
}

func (s Service) confirmMappingChange(ctx context.Context, source *api.DirectoryEntry, previous, target string) error {
	var prompt string
	switch {
	case previous == "":
		prompt = fmt.Sprintf("Retry removal for directory group %q (%s)?", source.Name, source.ID)
	case target == "":
		prompt = fmt.Sprintf("Remove the mapping from directory group %q (%s) to RWX group %s?", source.Name, source.ID, previous)
	default:
		prompt = fmt.Sprintf("Move directory group %q (%s) from RWX group %s to %s?", source.Name, source.ID, previous, target)
	}
	if err := s.confirmDestruction(prompt+" Members may lose access.", false); err != nil {
		return err
	}
	current, err := s.readDirectoryGroupMapping(ctx, source)
	if err != nil {
		return err
	}
	if current.TargetGroupID() != previous {
		return errors.Wrap(errors.ErrBadRequest, "the mapping changed during confirmation; review it before retrying")
	}
	return nil
}

func (s Service) finishDirectoryGroupMapping(ctx context.Context, cfg DirectoryGroupMappingConfig, source *api.DirectoryEntry, saved *api.DirectoryGroupMappingResult) (*DirectoryGroupMappingResult, error) {
	if !cfg.Wait && (saved.Reconciliation.Status == "pending" || saved.Reconciliation.Status == "succeeded") {
		return s.outputDirectoryGroupMapping(source, saved, cfg.Json)
	}
	ctx, cancel := context.WithTimeout(ctx, cfg.Timeout)
	defer cancel()
	if saved.Reconciliation.Status == "pending" && s.StderrIsTTY {
		fmt.Fprintln(s.Stderr, "Mapping change saved. Waiting for membership reconciliation...")
	}
	completion, err := s.waitForMappingReconciliation(ctx, source.ID, saved.Reconciliation)
	saved.Reconciliation = completion
	if err == nil && saved.Mapping == nil {
		var current *api.DirectoryGroupMappingResult
		current, err = s.readDirectoryGroupMapping(ctx, source)
		if err == nil {
			saved = current
			if current.Mapping != nil || current.Reconciliation.Status != "succeeded" {
				err = errors.Wrap(errors.ErrBadRequest, "the mapping changed while verifying removal")
			}
		}
	}
	result, outputErr := s.outputDirectoryGroupMapping(source, saved, cfg.Json)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			err = errors.WrapSentinel(errors.Errorf("timed out after %s waiting for membership reconciliation", cfg.Timeout), errors.ErrTimeout)
		}
		return result, errors.Wrap(err, "RWX saved the mapping change; check `rwx directories mappings show` before retrying")
	}
	return result, outputErr
}

func (s Service) waitForMappingReconciliation(ctx context.Context, sourceID string, state api.MappingReconciliation) (api.MappingReconciliation, error) {
	for state.Status == "pending" {
		if state.ID == "" {
			return state, errors.Wrap(errors.ErrInternalServerError, "pending membership reconciliation has no ID")
		}
		next, err := s.APIClient.GetMappingReconciliation(ctx, sourceID, state.ID)
		if err != nil {
			return state, err
		}
		if next.Status != "unknown" && next.ID != state.ID {
			return api.MappingReconciliation{Status: "unknown"}, errors.Wrap(errors.ErrInternalServerError, "membership reconciliation ID changed")
		}
		state = next
		if state.Status == "pending" {
			select {
			case <-ctx.Done():
				return state, ctx.Err()
			case <-time.After(time.Second):
			}
		}
	}
	switch state.Status {
	case "succeeded":
		return state, nil
	case "failed", "unknown":
		return state, errors.WrapSentinel(errors.Errorf("membership reconciliation %s", state.Status), errors.ErrBadRequest)
	default:
		return state, errors.Wrapf(errors.ErrInternalServerError, "unexpected membership reconciliation status %q", state.Status)
	}
}

func (s Service) outputDirectoryGroupMapping(source *api.DirectoryEntry, saved *api.DirectoryGroupMappingResult, jsonOutput bool) (*DirectoryGroupMappingResult, error) {
	result := &DirectoryGroupMappingResult{
		DirectoryID:          source.DirectoryID,
		DirectoryGroupID:     source.ID,
		ReconciliationStatus: saved.Reconciliation.Status,
		ReconciliationID:     saved.Reconciliation.ID,
		ReconciliationError:  saved.Reconciliation.Error,
	}
	if saved.Mapping != nil {
		result.GroupID = &saved.Mapping.GroupID
	}
	if jsonOutput {
		return result, json.NewEncoder(s.Stdout).Encode(result)
	}
	if result.GroupID == nil {
		fmt.Fprintf(s.Stdout, "Directory group %q (%s) is not mapped.\n", source.Name, source.ID)
	} else {
		fmt.Fprintf(s.Stdout, "Directory group %q (%s) maps to RWX group %s.\n", source.Name, source.ID, *result.GroupID)
	}
	fmt.Fprintln(s.Stdout, "Membership reconciliation:", result.ReconciliationStatus)
	if result.ReconciliationStatus == "pending" {
		fmt.Fprintf(s.Stdout, "Check progress with: rwx directories mappings show --directory %s --source %s\n", source.DirectoryID, source.ID)
	}
	if result.ReconciliationError != "" {
		fmt.Fprintln(s.Stdout, result.ReconciliationError)
	}
	return result, nil
}
