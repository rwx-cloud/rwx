package main

import (
	"github.com/rwx-cloud/rwx/internal/cli"
	"github.com/spf13/cobra"
)

var permissionsCmd = &cobra.Command{
	GroupID: "api",
	Use:     "permissions",
	Short:   "Discover available permissions",
}

var permissionsListCmd = &cobra.Command{
	Use:   "list",
	Short: "List available permissions and which ones you can grant",
	Args:  cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		groupID, _ := cmd.Flags().GetString("group-id")
		serviceAccountID, _ := cmd.Flags().GetString("service-account-id")
		_, err := service.ListPermissions(cli.ListPermissionsConfig{
			GroupID: groupID, ServiceAccountID: serviceAccountID, Json: useJsonOutput(),
		})
		return err
	},
}

func init() {
	permissionsListCmd.Flags().String("group-id", "", "also show permissions you can't remove from this group")
	permissionsListCmd.Flags().String("service-account-id", "", "also show permissions you can't remove from this service account")
	permissionsListCmd.MarkFlagsMutuallyExclusive("group-id", "service-account-id")
	permissionsCmd.AddCommand(permissionsListCmd)
}
