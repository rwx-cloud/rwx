package main

import (
	"github.com/rwx-cloud/rwx/internal/cli"
	"github.com/spf13/cobra"
)

func newServiceAccountPermissionsCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "permissions",
		Short: "Manage direct permissions",
		Long: `Manage permissions granted directly to a service account.

These commands only affect permissions supported by the service
account API. Permissions inherited from groups are unchanged.

Use rwx permissions list --service-account-id ID to see which
permissions you can grant and which you can't remove.

A service account that can manage itself or its groups can
change its own access. Treat its credentials as privileged.`,
	}
	cmd.AddCommand(newServiceAccountPermissionsShowCommand(), newServiceAccountPermissionsReplaceCommand(), newServiceAccountPermissionsClearCommand())
	return cmd
}

func newServiceAccountPermissionsShowCommand() *cobra.Command {
	cmd := newServiceAccountCommand("show", "Show direct permissions", func(cmd *cobra.Command, selector cli.ServiceAccountSelector) error {
		_, err := service.ShowServiceAccountPermissions(cli.ShowServiceAccountPermissionsConfig{ServiceAccountSelector: selector, Json: useJsonOutput()})
		return err
	})
	cmd.Long = "Show direct permissions supported by the service account API."
	return cmd
}

func newServiceAccountPermissionsReplaceCommand() *cobra.Command {
	var file string
	var yes bool
	cmd := newServiceAccountCommand("replace", "Replace direct permissions from a JSON file", func(cmd *cobra.Command, selector cli.ServiceAccountSelector) error {
		_, err := service.ReplaceServiceAccountPermissions(cli.ReplaceServiceAccountPermissionsConfig{ServiceAccountSelector: selector, File: file, Yes: yes, Json: useJsonOutput()})
		return err
	})
	cmd.Long = `Replace all direct permissions with those specified in a JSON file.
This only affects permissions supported by the service account API.

` + permissionReplacementHelp
	cmd.Flags().StringVar(&file, "file", "", "JSON file or - for stdin (required)")
	cmd.Flags().BoolVarP(&yes, "yes", "y", false, "skip the confirmation prompt (required in scripts)")
	_ = cmd.MarkFlagRequired("file")
	return cmd
}

func newServiceAccountPermissionsClearCommand() *cobra.Command {
	var yes bool
	cmd := newServiceAccountCommand("clear", "Clear direct permissions", func(cmd *cobra.Command, selector cli.ServiceAccountSelector) error {
		_, err := service.ClearServiceAccountPermissions(cli.ClearServiceAccountPermissionsConfig{ServiceAccountSelector: selector, Yes: yes, Json: useJsonOutput()})
		return err
	})
	cmd.Long = `Clear direct permissions supported by the service account API.
Permissions inherited from groups are unchanged.`
	cmd.Flags().BoolVarP(&yes, "yes", "y", false, "skip the confirmation prompt (required in scripts)")
	return cmd
}

func init() {
	serviceAccountsCmd.AddCommand(newServiceAccountPermissionsCommand())
}
