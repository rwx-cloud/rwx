package cli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"slices"
	"text/tabwriter"

	"github.com/rwx-cloud/rwx/internal/api"
	"github.com/rwx-cloud/rwx/internal/errors"
)

type PermissionInfo struct {
	Key        string
	ResourceID *string
}

func (s Service) readPermissionReplacement(path string, yes bool) ([]api.Permission, error) {
	if path == "" {
		return nil, errors.Wrap(errors.ErrBadRequest, "--file is required")
	}
	if path == "-" && !yes {
		return nil, errors.Wrap(errors.ErrBadRequest, "use --yes to confirm when reading permissions from stdin")
	}
	reader := s.Stdin
	if path != "-" {
		file, err := os.Open(path)
		if err != nil {
			return nil, errors.Wrap(err, "unable to open permission replacement file")
		}
		defer file.Close()
		reader = file
	}
	var entries []json.RawMessage
	if err := decodePermissionObject(reader, map[string]any{"permissions": &entries}); err != nil {
		return nil, errors.Wrap(errors.WrapSentinel(err, errors.ErrBadRequest), "invalid permission replacement file")
	}
	if entries == nil {
		return nil, errors.Wrap(errors.ErrBadRequest, "permissions must be an array; use [] to explicitly clear direct permissions")
	}
	permissions := make([]api.Permission, len(entries))
	for i, entry := range entries {
		fields := map[string]any{"key": &permissions[i].Key, "resource_id": &permissions[i].ResourceID}
		if err := decodePermissionObject(bytes.NewReader(entry), fields); err != nil {
			return nil, errors.Wrapf(errors.WrapSentinel(err, errors.ErrBadRequest), "invalid permissions[%d]", i)
		}
		if permissions[i].Key == "" {
			return nil, errors.Wrapf(errors.ErrBadRequest, "permissions[%d] requires a key", i)
		}
	}
	return permissions, nil
}

func decodePermissionObject(reader io.Reader, fields map[string]any) error {
	decoder := json.NewDecoder(reader)
	if token, err := decoder.Token(); err != nil || token != json.Delim('{') {
		return errors.New("expected a JSON object")
	}
	for decoder.More() {
		token, err := decoder.Token()
		if err != nil {
			return err
		}
		name := token.(string)
		field, ok := fields[name]
		if !ok {
			return fmt.Errorf("unknown or duplicate field %q", name)
		}
		delete(fields, name)
		if err := decoder.Decode(field); err != nil {
			return err
		}
	}
	if _, err := decoder.Token(); err != nil {
		return err
	}
	if _, err := decoder.Token(); err != io.EOF {
		return errors.New("expected a single JSON object")
	}
	return nil
}

func canonicalPermission(permission api.Permission) string {
	if permission.ResourceID != nil {
		return fmt.Sprintf("%s(id: %s)", permission.Key, *permission.ResourceID)
	}
	return permission.Key
}

func validatePermissionReplacement(desired, current []api.Permission, catalog *api.PermissionCatalog) error {
	retained := make(map[string]bool, len(current))
	for _, permission := range current {
		retained[canonicalPermission(permission)] = true
	}
	wanted := make(map[string]bool, len(desired))
	for _, permission := range desired {
		canonical := canonicalPermission(permission)
		index := slices.IndexFunc(catalog.Permissions, func(entry api.CatalogPermission) bool { return entry.Key == permission.Key })
		if index < 0 {
			return errors.Wrapf(errors.ErrBadRequest, "unknown permission key %q", permission.Key)
		}
		entry := catalog.Permissions[index]
		if permission.ResourceID != nil && (!entry.SupportsResourceScope || *permission.ResourceID == "") {
			return errors.Wrapf(errors.ErrBadRequest, "permission %q does not support this resource scope", canonical)
		}
		if wanted[canonical] {
			return errors.Wrapf(errors.ErrBadRequest, "duplicate permission %q", canonical)
		}
		wanted[canonical] = true
		if retained[canonical] {
			continue
		}
		grantable := entry.Grantable.Unscoped
		if permission.ResourceID != nil {
			grantable = slices.Contains(entry.Grantable.ResourceIDs, *permission.ResourceID)
		}
		if !grantable {
			return errors.Wrapf(errors.ErrBadRequest, "permission %q cannot be granted by the caller", canonical)
		}
	}
	for _, permission := range catalog.UnremovablePermissions {
		if !wanted[permission] {
			return errors.Wrapf(errors.ErrBadRequest, "permission %q cannot be removed by the caller", permission)
		}
	}
	return nil
}

func permissionInfos(permissions []api.Permission) []PermissionInfo {
	result := make([]PermissionInfo, len(permissions))
	for i, permission := range permissions {
		result[i] = PermissionInfo{Key: permission.Key, ResourceID: permission.ResourceID}
	}
	return result
}

func (s Service) confirmPermissionReplacement(target string, count int, yes bool) error {
	prompt := fmt.Sprintf("Replace direct permissions for %s with %d grants?", target, count)
	switch count {
	case 0:
		prompt = fmt.Sprintf("Clear direct permissions for %s?", target)
	case 1:
		prompt = fmt.Sprintf("Replace direct permissions for %s with one grant?", target)
	}
	return s.confirmDestruction(prompt+" Inherited permissions remain unchanged.", yes)
}

func (s Service) writeDirectPermissions(permissions []PermissionInfo) error {
	if len(permissions) == 0 {
		_, err := fmt.Fprintln(s.Stdout, "No direct permissions.")
		return err
	}
	fmt.Fprintln(s.Stdout, "Direct permissions:")
	w := tabwriter.NewWriter(s.Stdout, 0, 4, 2, ' ', 0)
	fmt.Fprintln(w, "KEY\tRESOURCE ID")
	for _, permission := range permissions {
		resource := "(unscoped)"
		if permission.ResourceID != nil {
			resource = *permission.ResourceID
		}
		fmt.Fprintf(w, "%s\t%s\n", permission.Key, resource)
	}
	return w.Flush()
}
