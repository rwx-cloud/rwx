package main

import (
	"io"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestDirectorySelectors(t *testing.T) {
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"show"}, "accepts 1 arg"},
		{[]string{"groups", "show", "Release"}, `required flag(s) "directory"`},
		{[]string{"mappings", "show", "--directory", "Work"}, `required flag(s) "source"`},
		{[]string{"mappings", "remove", "--source", "Release"}, `required flag(s) "directory"`},
		{[]string{"mappings", "set", "--directory", "Work", "--source", "Release"}, `required flag(s) "target"`},
		{[]string{"mappings", "set", "--directory", "Work", "--source", "Release", "--target="}, "target RWX group"},
		{[]string{"mappings", "set", "--directory", "Work", "--source", "Release", "--target", "Ship", "--wait", "--timeout=0"}, "positive duration"},
		{[]string{"mappings", "remove", "--directory", "Work", "--source", "Release", "--wait", "--timeout=-1s"}, "positive duration"},
		{[]string{"mappings", "set", "--directory", "Work", "--source", "Release", "--target", "Ship", "--timeout=5m"}, "--timeout requires --wait"},
		{[]string{"mappings", "remove", "--directory", "Work", "--source", "Release", "--wait=false", "--timeout=5m"}, "--timeout requires --wait"},
		{[]string{"mappings", "show", "--wait"}, "unknown flag"},
		{[]string{"mappings", "remove", "--target", "Ship"}, "unknown flag"},
	} {
		t.Run(strings.Join(tc.args, " "), func(t *testing.T) {
			cmd := newDirectoriesCommand()
			cmd.SetOut(io.Discard)
			cmd.SetErr(io.Discard)
			cmd.SetArgs(tc.args)
			require.ErrorContains(t, cmd.Execute(), tc.want)
		})
	}
	for _, action := range []string{"set", "remove"} {
		cmd := findSubcommand(newDirectoryMappingsCommand(), action)
		timeout, err := cmd.Flags().GetDuration("timeout")
		require.NoError(t, err)
		require.Equal(t, 20*time.Minute, timeout)
	}
}
