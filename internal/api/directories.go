package api

import (
	"net/http"
	"net/url"
	"strings"

	"github.com/google/uuid"
	"github.com/rwx-cloud/rwx/internal/errors"
)

type DirectoryEntry struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	DirectoryID string `json:"directory_id"`
}

func (c Client) LookupDirectory(selector string) (*DirectoryEntry, error) {
	return c.lookupDirectoryEntry("", selector)
}

func (c Client) LookupDirectoryGroup(directoryID, selector string) (*DirectoryEntry, error) {
	if directoryID == "" {
		return nil, errors.Wrap(errors.ErrBadRequest, "provide a directory ID")
	}
	return c.lookupDirectoryEntry(directoryID, selector)
}

func (c Client) lookupDirectoryEntry(directoryID, selector string) (*DirectoryEntry, error) {
	kind, endpoint := "directory", "/mint/api/directories"
	query := url.Values{}
	if directoryID != "" {
		kind, endpoint = "directory group", "/mint/api/directory_groups"
		query.Set("directory_id", directoryID)
	}
	if strings.TrimSpace(selector) == "" {
		return nil, errors.Wrapf(errors.ErrBadRequest, "provide a %s name or ID", kind)
	}
	if id, err := uuid.Parse(selector); err == nil {
		endpoint += "/" + id.String()
		if directoryID != "" {
			endpoint += "?" + query.Encode()
		}
		var response struct {
			Directory DirectoryEntry `json:"directory"`
			Group     DirectoryEntry `json:"directory_group"`
		}
		if err := c.identityRequest(http.MethodGet, endpoint, nil, &response); err != nil {
			if errors.Is(err, errors.ErrNotFound) {
				return nil, errors.Wrapf(errors.ErrNotFound, "%s %q", kind, selector)
			}
			return nil, err
		}
		entry := response.Directory
		if directoryID != "" {
			entry = response.Group
		}
		if entry.ID != id.String() || entry.DirectoryID != directoryID {
			return nil, errors.Wrapf(errors.ErrInternalServerError, "unexpected %s in API response", kind)
		}
		return &entry, nil
	}

	query.Set("name", selector)
	var match *DirectoryEntry
	for {
		var page struct {
			Directories []DirectoryEntry `json:"directories"`
			Groups      []DirectoryEntry `json:"directory_groups"`
			Pagination  GroupPagination  `json:"pagination"`
		}
		if err := c.identityRequest(http.MethodGet, endpoint+"?"+query.Encode(), nil, &page); err != nil {
			return nil, err
		}
		entries := page.Directories
		if directoryID != "" {
			entries = page.Groups
		}
		for _, entry := range entries {
			if entry.ID == "" || entry.DirectoryID != directoryID {
				return nil, errors.Wrapf(errors.ErrInternalServerError, "unexpected %s in API response", kind)
			}
			if entry.Name != selector {
				continue
			}
			if match != nil && match.ID != entry.ID {
				return nil, errors.Wrapf(errors.ErrBadRequest, "%s %q is ambiguous; use its RWX ID", kind, selector)
			}
			match = &entry
		}
		if next := page.Pagination.NextCursor; next != nil && *next != "" {
			query.Set("cursor", *next)
		} else {
			break
		}
	}
	if match == nil {
		return nil, errors.Wrapf(errors.ErrNotFound, "%s %q", kind, selector)
	}
	return match, nil
}
