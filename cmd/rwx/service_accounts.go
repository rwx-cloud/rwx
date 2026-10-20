package main

import (
	"github.com/rwx-cloud/rwx/internal/cli"
	"github.com/spf13/cobra"
)

var serviceAccountsCmd = &cobra.Command{
	GroupID: "api",
	Use:     "service-accounts",
	Short:   "Manage service accounts",
}

func newServiceAccountsListCommand() *cobra.Command {
	var limit int
	var cursor string
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List service accounts",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			_, err := service.ListServiceAccounts(cli.ListServiceAccountsConfig{Limit: limit, Cursor: cursor, Json: useJsonOutput()})
			return err
		},
	}
	cmd.Flags().IntVar(&limit, "limit", 0, "number of service accounts per page (max 100)")
	cmd.Flags().StringVar(&cursor, "cursor", "", "fetch the next page using the previous page's cursor")
	return cmd
}

func newServiceAccountsCreateCommand() *cobra.Command {
	var displayName, description string
	var showToken bool
	cmd := &cobra.Command{
		Use:   "create",
		Short: "Create a service account",
		Long: `Create a service account and issue an access token.

You can only see the token when you create the account.
JSON output always includes it. Use --show-token to see it in text output.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			cfg := cli.CreateServiceAccountConfig{DisplayName: displayName, ShowToken: showToken, Json: useJsonOutput()}
			if cmd.Flags().Changed("description") {
				cfg.Description = &description
			}
			_, err := service.CreateServiceAccount(cfg)
			return err
		},
	}
	cmd.Flags().StringVar(&displayName, "display-name", "", "display name for the new account (required)")
	cmd.Flags().StringVar(&description, "description", "", "account description")
	cmd.Flags().BoolVar(&showToken, "show-token", false, "print the access token in text output")
	_ = cmd.MarkFlagRequired("display-name")
	return cmd
}

func newServiceAccountCommand(use, short string, operation func(*cobra.Command, cli.ServiceAccountSelector) error) *cobra.Command {
	var displayName string
	selector := func(args []string) cli.ServiceAccountSelector {
		cfg := cli.ServiceAccountSelector{DisplayName: displayName}
		if len(args) == 1 {
			cfg.ServiceAccount = args[0]
		}
		return cfg
	}
	cmd := &cobra.Command{
		Use:   use + " (ID_OR_NAME | --display-name NAME)",
		Short: short,
		Args: func(cmd *cobra.Command, args []string) error {
			if err := cobra.MaximumNArgs(1)(cmd, args); err != nil {
				return err
			}
			if cmd.Flags().Changed("display-name") && len(args) != 0 {
				return cli.ServiceAccountSelector{}.Validate()
			}
			return selector(args).Validate()
		},
		RunE: func(cmd *cobra.Command, args []string) error { return operation(cmd, selector(args)) },
	}
	cmd.Flags().StringVar(&displayName, "display-name", "", "select by exact display name (must match one account)")
	return cmd
}

func newServiceAccountsShowCommand() *cobra.Command {
	return newServiceAccountCommand("show", "Show a service account", func(cmd *cobra.Command, selector cli.ServiceAccountSelector) error {
		_, err := service.ShowServiceAccount(cli.ShowServiceAccountConfig{ServiceAccountSelector: selector, Json: useJsonOutput()})
		return err
	})
}

func newServiceAccountsUpdateCommand() *cobra.Command {
	var displayName, description string
	cmd := newServiceAccountCommand("update", "Change a service account's display name or description", func(cmd *cobra.Command, selector cli.ServiceAccountSelector) error {
		cfg := cli.UpdateServiceAccountConfig{ServiceAccountSelector: selector, Json: useJsonOutput()}
		if cmd.Flags().Changed("new-display-name") {
			cfg.DisplayName = &displayName
		}
		if cmd.Flags().Changed("description") {
			cfg.Description = &description
		}
		_, err := service.UpdateServiceAccount(cfg)
		return err
	})
	cmd.Flags().StringVar(&displayName, "new-display-name", "", "new display name (the account name stays the same)")
	cmd.Flags().StringVar(&description, "description", "", `new description (use "" to clear it)`)
	return cmd
}

func newServiceAccountsDeactivateCommand() *cobra.Command {
	var yes bool
	cmd := newServiceAccountCommand("deactivate", "Deactivate a service account, revoke its tokens, and end its group memberships", func(cmd *cobra.Command, selector cli.ServiceAccountSelector) error {
		_, err := service.DeactivateServiceAccount(cli.DeactivateServiceAccountConfig{ServiceAccountSelector: selector, Yes: yes, Json: useJsonOutput()})
		return err
	})
	cmd.Flags().BoolVarP(&yes, "yes", "y", false, "skip the confirmation prompt (required in scripts)")
	return cmd
}

func init() {
	serviceAccountsCmd.AddCommand(newServiceAccountsListCommand(), newServiceAccountsShowCommand(), newServiceAccountsCreateCommand(), newServiceAccountsUpdateCommand(), newServiceAccountsDeactivateCommand())
}
