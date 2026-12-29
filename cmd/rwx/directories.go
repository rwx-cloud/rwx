package main

import (
	"context"
	"time"

	"github.com/rwx-cloud/rwx/internal/cli"
	"github.com/rwx-cloud/rwx/internal/errors"
	"github.com/spf13/cobra"
)

func newDirectoriesCommand() *cobra.Command {
	cmd := &cobra.Command{
		GroupID: "api",
		Use:     "directories",
		Short:   "Manage directory group mappings",
		Long: `Look up connected directories and map imported groups to RWX groups.

Connect a directory and enable sync in the RWX UI. Your identity provider
controls who belongs to each directory group. Lookups require org:access.
Names are case-sensitive. The CLI treats UUIDs as local RWX IDs and never
falls back to a name lookup. Use RWX IDs rather than identity provider IDs.`,
	}
	show := &cobra.Command{
		Use:   "show NAME_OR_ID",
		Short: "Show a connected directory",
		Long: `Show a connected directory by its exact, case-sensitive name or local
RWX ID. Use the RWX ID if more than one directory has the same name.`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			_, err := service.ShowDirectory(args[0], useJsonOutput())
			return err
		},
	}
	groups := &cobra.Command{Use: "groups", Short: "Look up imported directory groups"}
	var directory string
	showGroup := &cobra.Command{
		Use:   "show NAME_OR_ID",
		Short: "Show an imported directory group",
		Long: `Look up an imported group in the directory specified by --directory.
For both selectors, use an exact, case-sensitive name or local RWX ID.
The group ID stays the same when the identity provider renames the group.`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			_, err := service.ShowDirectoryGroup(directory, args[0], useJsonOutput())
			return err
		},
	}
	showGroup.Flags().StringVar(&directory, "directory", "", "connected directory name or RWX ID (required)")
	_ = showGroup.MarkFlagRequired("directory")
	groups.AddCommand(showGroup)
	cmd.AddCommand(show, groups, newDirectoryMappingsCommand())
	return cmd
}

func newDirectoryMappingsCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "mappings",
		Short: "Manage group mappings",
		Long: `Map an imported directory group to one RWX group. Several directory
groups can contribute members to the same RWX group. Moving or removing
one mapping preserves memberships from the others.

Viewing mappings requires org:access. Changes require group:manage on
all affected RWX groups, including former targets. If RWX no longer knows
the former target, removal requires unscoped group:manage.`,
		Example: `  rwx directories mappings set --directory Company --source Engineering --target Developers
  rwx directories mappings show --directory Company --source Engineering
  rwx directories mappings remove --directory Company --source Engineering`,
	}
	const selectors = `

Use --source for the imported group in --directory. Select groups and
directories by exact, case-sensitive name or local RWX ID.`
	const otherSources = `
Users keep access through other mappings. Sync leaves service accounts
unchanged.`
	const waitHelp = `

By default, this command returns as soon as RWX saves the change.
Draft changes don't affect memberships until you enable sync. With sync
enabled, pass --wait to wait for membership reconciliation or use
'rwx directories mappings show' to check later. A timeout or reconciliation
failure leaves the change saved.`
	for _, action := range []struct {
		name  string
		short string
		long  string
		run   func(cli.Service, context.Context, cli.DirectoryGroupMappingConfig) (*cli.DirectoryGroupMappingResult, error)
	}{
		{
			name:  "show",
			short: "Show a group mapping",
			long: `Show which RWX group the directory group maps to and whether RWX has
finished reconciling memberships. A removal can still be pending or have
failed even when the directory group is no longer mapped.` + selectors,
			run: cli.Service.ShowDirectoryGroupMapping,
		},
		{
			name:  "set",
			short: "Map a directory group to an RWX group",
			long: `Map a directory group to the RWX group specified by --target.` + selectors + `

Sync can remove users you added manually to the target RWX group if no
directory group grants them membership. Changing the target can revoke
access to the previous group and requires confirmation or --yes.` + otherSources + waitHelp,
			run: cli.Service.SetDirectoryGroupMapping,
		},
		{
			name:  "remove",
			short: "Remove a group mapping",
			long: `Remove the mapping from a directory group to its RWX group without
deleting either group.` + selectors + `

Users lose access through this mapping. Removal requires confirmation
or --yes.` + otherSources + waitHelp,
			run: cli.Service.RemoveDirectoryGroupMapping,
		},
	} {
		var cfg cli.DirectoryGroupMappingConfig
		sub := &cobra.Command{
			Use:   action.name,
			Short: action.short,
			Long:  action.long,
			Args:  cobra.NoArgs,
			RunE: func(cmd *cobra.Command, args []string) error {
				if cmd.Flags().Changed("timeout") && !cfg.Wait {
					return errors.Wrap(errors.ErrBadRequest, "--timeout requires --wait")
				}
				cfg.Json = useJsonOutput()
				_, err := action.run(service, cmd.Context(), cfg)
				return err
			},
		}
		sub.Flags().StringVar(&cfg.Directory, "directory", "", "connected directory name or RWX ID (required)")
		sub.Flags().StringVar(&cfg.DirectoryGroup, "source", "", "imported group name or RWX ID in this directory (required)")
		_ = sub.MarkFlagRequired("directory")
		_ = sub.MarkFlagRequired("source")
		if action.name == "set" {
			sub.Flags().StringVar(&cfg.Group, "target", "", "target RWX group name or ID (required)")
			_ = sub.MarkFlagRequired("target")
			sub.Flags().BoolVarP(&cfg.Yes, "yes", "y", false, "skip confirmation when changing the target (required in scripts)")
		}
		if action.name == "remove" {
			sub.Flags().BoolVarP(&cfg.Yes, "yes", "y", false, "skip the confirmation prompt (required in scripts)")
		}
		if action.name != "show" {
			sub.Flags().BoolVar(&cfg.Wait, "wait", false, "wait for membership reconciliation")
			sub.Flags().DurationVar(&cfg.Timeout, "timeout", 20*time.Minute, "maximum time to wait with --wait (e.g. 90s or 20m)")
		}
		cmd.AddCommand(sub)
	}
	return cmd
}
