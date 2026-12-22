package main

import (
	"github.com/rwx-cloud/rwx/internal/cli"
	"github.com/spf13/cobra"
)

func newGroupRelationshipsCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "relationships",
		Short: "Manage relationships between groups",
		Long: `Manage relationships between groups.

A child group inherits its parent's permissions. These commands
operate on direct relationships between two groups.

Viewing a relationship requires org:access. Adding or removing
one requires group:manage on the parent group.`,
	}
	for _, action := range []struct {
		name  string
		short string
		long  string
		run   func(cli.Service, cli.GroupRelationshipConfig) (*cli.GroupRelationshipResult, error)
	}{
		{
			name:  "show",
			short: "Show a direct relationship between two groups",
			long: `Show a direct relationship between two groups.

The child inherits the parent's permissions. If it only inherits
them through another group, this command returns "not found".`,
			run: cli.Service.ShowGroupRelationship,
		},
		{
			name:  "add",
			short: "Make a group inherit another group's permissions",
			long:  "Make the child group inherit the parent group's permissions.",
			run:   cli.Service.AddGroupRelationship,
		},
		{
			name:  "remove",
			short: "Remove a relationship without deleting either group",
			long: `Remove the direct relationship without deleting either group.
The child may still inherit the parent's permissions through other groups.`,
			run: cli.Service.RemoveGroupRelationship,
		},
	} {
		var cfg cli.GroupRelationshipConfig
		sub := &cobra.Command{
			Use:   action.name,
			Short: action.short,
			Long:  action.long,
			Args:  cobra.NoArgs,
			RunE: func(cmd *cobra.Command, args []string) error {
				cfg.Json = useJsonOutput()
				_, err := action.run(service, cfg)
				return err
			},
		}
		sub.Flags().StringVar(&cfg.Parent, "parent", "", "parent group name or ID (required)")
		sub.Flags().StringVar(&cfg.Child, "child", "", "child group name or ID (required)")
		_ = sub.MarkFlagRequired("parent")
		_ = sub.MarkFlagRequired("child")
		if action.name == "remove" {
			sub.Flags().BoolVarP(&cfg.Yes, "yes", "y", false, "skip the confirmation prompt (required in scripts)")
		}
		cmd.AddCommand(sub)
	}
	return cmd
}
