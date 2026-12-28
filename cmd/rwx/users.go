package main

import (
	"github.com/rwx-cloud/rwx/internal/cli"
	"github.com/spf13/cobra"
)

var usersCmd = &cobra.Command{
	GroupID: "api",
	Use:     "users",
	Short:   "Look up users in your organization",
}

func init() {
	usersCmd.AddCommand(&cobra.Command{
		Use:   "show EMAIL_OR_ID",
		Short: "Show an active user by email or RWX user ID",
		Long: `Show an active user in your organization. Requires org:access.

Enter the full email address (case-insensitive) or the RWX user ID.
Group memberships use the user ID, not the identity ID.`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			_, err := service.ShowUser(cli.ShowUserConfig{User: args[0], Json: useJsonOutput()})
			return err
		},
	})
}
