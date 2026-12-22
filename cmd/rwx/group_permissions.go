package main

import (
	"github.com/rwx-cloud/rwx/internal/cli"
	"github.com/spf13/cobra"
)

const permissionReplacementHelp = `Any direct permission omitted from the file will be removed.
If you omit a permission you can't remove, the entire operation
fails. Inherited permissions are unchanged.

Example file:
  {
    "permissions": [
      {"key": "run:read"},
      {"key": "vault:manage", "resource_id": "vault-id"}
    ]
  }

To clear direct permissions, use {"permissions": []}.
To read from stdin, use --file - --yes.`

func newGroupPermissionsCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "permissions",
		Short: "Manage direct permissions",
		Long: `Manage permissions granted directly to a group.
Inherited permissions are unchanged.

Use rwx permissions list --group-id ID to see which permissions
you can grant and which you can't remove.`,
	}
	show := &cobra.Command{
		Use:   "show NAME_OR_ID",
		Short: "Show direct permissions",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			_, err := service.ShowGroupPermissions(cli.ShowGroupPermissionsConfig{Group: args[0], Json: useJsonOutput()})
			return err
		},
	}
	var file string
	var replaceYes, clearYes bool
	replace := &cobra.Command{
		Use:   "replace NAME_OR_ID",
		Short: "Replace direct permissions from a JSON file",
		Long:  "Replace all direct permissions with those specified in a JSON file.\n\n" + permissionReplacementHelp,
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			_, err := service.ReplaceGroupPermissions(cli.ReplaceGroupPermissionsConfig{Group: args[0], File: file, Yes: replaceYes, Json: useJsonOutput()})
			return err
		},
	}
	replace.Flags().StringVar(&file, "file", "", "JSON file or - for stdin (required)")
	_ = replace.MarkFlagRequired("file")
	replace.Flags().BoolVarP(&replaceYes, "yes", "y", false, "skip the confirmation prompt (required in scripts)")
	clear := &cobra.Command{
		Use:   "clear NAME_OR_ID",
		Short: "Clear direct permissions",
		Long:  "Clear a group's direct permissions. Inherited permissions are unchanged.",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			_, err := service.ClearGroupPermissions(cli.ClearGroupPermissionsConfig{Group: args[0], Yes: clearYes, Json: useJsonOutput()})
			return err
		},
	}
	clear.Flags().BoolVarP(&clearYes, "yes", "y", false, "skip the confirmation prompt (required in scripts)")
	cmd.AddCommand(show, replace, clear)
	return cmd
}
