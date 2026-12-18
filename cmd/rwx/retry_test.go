package main

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/rwx-cloud/rwx/internal/api"
	"github.com/rwx-cloud/rwx/internal/cli"
	internalErrors "github.com/rwx-cloud/rwx/internal/errors"
	"github.com/rwx-cloud/rwx/internal/mocks"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/require"
)

func TestRetryCommandsAreRegistered(t *testing.T) {
	tests := []struct {
		name       string
		parent     *cobra.Command
		command    string
		identifier string
	}{
		{name: "inferred target", parent: rootCmd, command: "retry", identifier: "run-or-task-id"},
		{name: "run", parent: runsCmd, command: "retry", identifier: "run-id"},
		{name: "task", parent: tasksCmd, command: "retry", identifier: "task-id"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cmd := findSubcommand(tt.parent, tt.command)
			require.NotNil(t, cmd)
			require.Contains(t, cmd.Use, tt.identifier)
			require.NoError(t, cmd.Args(cmd, []string{"target-123"}))
			require.Error(t, cmd.Args(cmd, nil))
			require.Error(t, cmd.Args(cmd, []string{"one", "two"}))

			for _, flag := range []string{"action", "without-tool-cache", "debug"} {
				require.NotNil(t, cmd.Flags().Lookup(flag), "retry should expose --%s", flag)
			}
			require.Nil(t, cmd.Flags().Lookup("kind"))
			require.Equal(t, "string", cmd.Flags().Lookup("debug").Value.Type())
			require.Nil(t, cmd.Flags().Lookup("debug-placement"))
		})
	}

	tasks := findSubcommand(rootCmd, "tasks")
	require.NotNil(t, tasks)
	require.False(t, tasks.Runnable())
	require.NotNil(t, findSubcommand(tasks, "retry"))
}

func TestRetryCommandPassesFlagSelectionsToService(t *testing.T) {
	originalService := service
	originalFormat := Format
	t.Cleanup(func() {
		service = originalService
		Format = originalFormat
	})

	mockAPI := new(mocks.API)
	mockAPI.MockGetRetryOptions = func(target api.RetryTarget) (api.RetryOptions, error) {
		require.Equal(t, api.RetryTarget{ID: "task-123", Type: api.RetryTargetTask}, target)
		return api.RetryOptions{
			Retryable: true,
			Actions: []api.RetryAction{{
				Value: "no-tool-cache",
				Label: "Retry without tool caches",
			}},
			Debug:      api.RetryDebugOptions{Supported: true, Placements: []string{"end", "start"}},
			ToolCaches: []api.RetryToolCache{{Name: "bundler"}, {Name: "golang"}},
		}, nil
	}
	mockAPI.MockRequestRetry = func(cfg api.RequestRetryConfig) (api.RequestRetryResult, error) {
		require.Equal(t, "no-tool-cache", cfg.Action)
		require.Equal(t, []string{"bundler", "golang"}, cfg.ToolCacheNames)
		require.NotNil(t, cfg.Debug)
		require.True(t, *cfg.Debug)
		require.Equal(t, "start", cfg.DebugPlacement)
		return api.RequestRetryResult{
			Status: "retry_requested",
			RunID:  "run-123",
			TaskID: "task-123",
		}, nil
	}

	var stdout strings.Builder
	service = cli.Service{Config: cli.Config{
		APIClient: mockAPI,
		Stdout:    &stdout,
	}}
	cmd := newRetryCommand("retry [flags] <task-id>", "Retry a task", api.RetryTargetTask, "")
	require.NoError(t, cmd.Flags().Parse([]string{
		"--action", "no-tool-cache",
		"--without-tool-cache", "bundler",
		"--without-tool-cache", "golang",
		"--debug", "start",
	}))

	err := cmd.RunE(cmd, []string{"task-123"})

	require.NoError(t, err)
	require.Equal(t, "Retry requested for task task-123 (original attempt).\nFollow the run: rwx results run-123 --wait\n", stdout.String())

	stdout.Reset()
	Format = "json"
	require.NoError(t, cmd.RunE(cmd, []string{"task-123"}))
	require.JSONEq(t, `{"status":"retry_requested","run_id":"run-123","task_id":"task-123","follow_command":"rwx results run-123 --wait"}`, stdout.String())
}

func TestRetryCommandOutputsEndpointErrorAsJSON(t *testing.T) {
	originalService := service
	originalFormat := Format
	t.Cleanup(func() {
		service = originalService
		Format = originalFormat
	})

	options := api.RetryOptions{
		Retryable:  true,
		Actions:    []api.RetryAction{{Value: "standard", Label: "Standard retry"}},
		Debug:      api.RetryDebugOptions{Placements: []string{}},
		ToolCaches: []api.RetryToolCache{},
	}
	mockAPI := new(mocks.API)
	mockAPI.MockGetRetryOptions = func(target api.RetryTarget) (api.RetryOptions, error) {
		return options, nil
	}
	mockAPI.MockRequestRetry = func(cfg api.RequestRetryConfig) (api.RequestRetryResult, error) {
		return api.RequestRetryResult{}, &api.RetryRequestError{
			Message: "This retry configuration is not supported.",
			Errors:  []api.RetryFieldError{{Field: "action", Message: "Choose `standard`."}},
			Options: options,
		}
	}

	var stdout strings.Builder
	service = cli.Service{Config: cli.Config{APIClient: mockAPI, Stdout: &stdout}}
	Format = "json"
	cmd := newRetryCommand("retry [flags] <task-id>", "Retry a task", api.RetryTargetTask, "")
	require.NoError(t, cmd.Flags().Parse([]string{"--action", "standard"}))

	err := cmd.RunE(cmd, []string{"task-123"})

	require.ErrorIs(t, err, HandledError)
	require.ErrorIs(t, err, internalErrors.ErrBadRequest)
	var output map[string]any
	require.NoError(t, json.Unmarshal([]byte(stdout.String()), &output))
	require.Equal(t, "This retry configuration is not supported.", output["error"])
	require.Equal(t, "Choose `standard`.", output["errors"].([]any)[0].(map[string]any)["message"])
	require.Equal(t, "standard", output["options"].(map[string]any)["actions"].([]any)[0].(map[string]any)["value"])
}

func TestRetryDebugRequiresPlacement(t *testing.T) {
	cmd := newRetryCommand("retry [flags] <task-id>", "Retry a task", api.RetryTargetTask, "")

	err := cmd.Flags().Parse([]string{"--debug"})

	require.ErrorContains(t, err, "flag needs an argument")
}
