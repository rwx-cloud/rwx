package main

import (
	"github.com/rwx-cloud/rwx/internal/cli"
	"github.com/rwx-cloud/rwx/internal/errors"
	"github.com/spf13/cobra"
)

func newGroupMembersCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "members",
		Short: "Manage direct group memberships",
		Long: `Manage one direct group membership at a time.
Select a user with --user or a service account with --service-account.

Viewing a membership requires org:access. Adding or removing one
requires group:manage on the group.

SCIM directory sync blocks manual changes to user memberships.
You can still add and remove service accounts.`,
	}
	for _, action := range []struct {
		name  string
		short string
		long  string
		run   func(cli.Service, cli.GroupMembershipConfig) (*cli.GroupMembershipResult, error)
	}{
		{
			name:  "show",
			short: "Show a direct group membership",
			long: `Show a direct group membership. If access comes only from another
group or a directory, this command returns "not found".`,
			run: cli.Service.ShowGroupMembership,
		},
		{
			name:  "add",
			short: "Add a direct group membership",
			long:  "Add a user or service account directly to a group.",
			run:   cli.Service.AddGroupMembership,
		},
		{
			name:  "remove",
			short: "Remove a direct group membership",
			long: `Remove only the direct membership. Access through other groups or
a directory stays in place.`,
			run: cli.Service.RemoveGroupMembership,
		},
	} {
		var cfg cli.GroupMembershipConfig
		sub := &cobra.Command{
			Use:   action.name + " GROUP (--user EMAIL_OR_ID | --service-account ID_OR_NAME)",
			Short: action.short,
			Long:  action.long + "\n\nGROUP is the group name or ID.",
			Args:  cobra.ExactArgs(1),
			RunE: func(cmd *cobra.Command, args []string) error {
				if cmd.Flags().Changed("user") && cmd.Flags().Changed("service-account") {
					return errors.Wrap(errors.ErrBadRequest, "use --user or --service-account, not both")
				}
				cfg.Group = args[0]
				cfg.Json = useJsonOutput()
				_, err := action.run(service, cfg)
				return err
			},
		}
		sub.Flags().StringVar(&cfg.User, "user", "", "user email or RWX user ID (not identity ID)")
		sub.Flags().StringVar(&cfg.ServiceAccount, "service-account", "", "service account ID or immutable name")
		if action.name != "show" {
			sub.Long += "\nWith SCIM enabled, you can only change service account memberships."
		}
		if action.name == "remove" {
			sub.Flags().BoolVarP(&cfg.Yes, "yes", "y", false, "skip the confirmation prompt (required in scripts)")
		}
		cmd.AddCommand(sub)
	}
	return cmd
}
