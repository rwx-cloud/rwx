package cli

import (
	"encoding/json"
	"fmt"
	"text/tabwriter"

	"github.com/rwx-cloud/rwx/internal/api"
	"github.com/rwx-cloud/rwx/internal/errors"
)

type DirectoryEntryInfo struct {
	ID          string
	Name        string
	DirectoryID string `json:",omitempty"`
}

func (s Service) ShowDirectory(selector string, jsonOutput bool) (*DirectoryEntryInfo, error) {
	directory, err := s.APIClient.LookupDirectory(selector)
	if err != nil {
		return nil, errors.Wrap(err, "unable to look up directory")
	}
	return s.outputDirectoryEntry(directory, jsonOutput)
}

func (s Service) ShowDirectoryGroup(directory, group string, jsonOutput bool) (*DirectoryEntryInfo, error) {
	entry, err := s.resolveDirectoryGroup(directory, group)
	if err != nil {
		return nil, err
	}
	return s.outputDirectoryEntry(entry, jsonOutput)
}

func (s Service) resolveDirectoryGroup(directory, group string) (*api.DirectoryEntry, error) {
	parent, err := s.APIClient.LookupDirectory(directory)
	if err != nil {
		return nil, errors.Wrap(err, "unable to look up directory")
	}
	entry, err := s.APIClient.LookupDirectoryGroup(parent.ID, group)
	if err != nil {
		return nil, errors.Wrapf(err, "unable to look up group in directory %q", directory)
	}
	return entry, nil
}

func (s Service) outputDirectoryEntry(entry *api.DirectoryEntry, jsonOutput bool) (*DirectoryEntryInfo, error) {
	info := &DirectoryEntryInfo{ID: entry.ID, Name: entry.Name, DirectoryID: entry.DirectoryID}
	if jsonOutput {
		return info, json.NewEncoder(s.Stdout).Encode(info)
	}
	w := tabwriter.NewWriter(s.Stdout, 0, 0, 2, ' ', 0)
	if entry.DirectoryID == "" {
		fmt.Fprintln(w, "ID\tNAME")
		fmt.Fprintf(w, "%s\t%s\n", entry.ID, entry.Name)
	} else {
		fmt.Fprintln(w, "ID\tNAME\tDIRECTORY ID")
		fmt.Fprintf(w, "%s\t%s\t%s\n", entry.ID, entry.Name, entry.DirectoryID)
	}
	return info, w.Flush()
}
