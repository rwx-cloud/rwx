package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/rwx-cloud/rwx/internal/cli"
	internalerrors "github.com/rwx-cloud/rwx/internal/errors"
	"github.com/rwx-cloud/rwx/internal/vcs"
	"github.com/spf13/pflag"
)

// A HandledError has already been handled in the called function,
// but should return a non-zero exit code.
var HandledError = cli.HandledError

func main() {
	start := time.Now()

	// Init telemetry before Execute so errors that bypass PersistentPreRunE
	// (e.g. unknown commands, bad global flags) are still recorded.
	initTelemetry()

	err := rootCmd.Execute()

	recordTelemetry(err, start)

	if err == nil {
		return
	}

	var exitErr *cli.ExitCodeError
	if errors.As(err, &exitErr) {
		os.Exit(exitErr.Code)
	}

	if !errors.Is(err, HandledError) {
		printError(os.Stderr, err, service.APIClient)
	}

	os.Exit(1)
}

func printError(w io.Writer, err error, client cli.APIClient) {
	fmt.Fprintf(w, "Error: %s\n", err)
	if !errors.Is(err, internalerrors.ErrNotFound) || client == nil {
		return
	}

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	identity, lookupErr := client.Whoami(ctx)
	if lookupErr == nil && identity.OrganizationSlug != "" {
		fmt.Fprintf(w, "Organization: %s\n", identity.OrganizationSlug)
	}
}

func recordTelemetry(err error, start time.Time) {
	if telem == nil {
		return
	}

	cmd, _, _ := rootCmd.Find(os.Args[1:])

	commandName := "rwx"
	if cmd != nil {
		commandName = cmd.CommandPath()
	}
	// Normalize "rwx <sub>" to just the subcommand path (e.g. "sandbox exec")
	commandName = strings.TrimPrefix(commandName, "rwx ")

	var flagNames []string
	if cmd != nil {
		cmd.Flags().Visit(func(f *pflag.Flag) {
			flagNames = append(flagNames, f.Name)
		})
	}

	// Cobra shows help and returns nil when a non-runnable parent command is
	// invoked with extra positional args (e.g. `rwx sandbox push`). Treat that
	// as an unknown_command so we don't silently drop the signal.
	unknownSubcommand := err == nil && cmd != nil && !cmd.Runnable() && len(cmd.Flags().Args()) > 0

	telem.Record("cli.command", map[string]any{
		"command":       commandName,
		"flags":         flagNames,
		"output_format": Format,
		"duration_ms":   time.Since(start).Milliseconds(),
		"success":       err == nil && !unknownSubcommand,
	})

	switch {
	case err != nil:
		errType := classifyError(err)
		handled := errors.Is(err, HandledError)
		props := map[string]any{
			"command":    commandName,
			"flags":      flagNames,
			"error_type": errType,
			"handled":    handled,
		}
		// Only attach the raw message for unclassified, non-handled errors:
		// classified buckets already carry signal via the tag, and handled
		// errors expose the sentinel string rather than what the user saw.
		if errType == "unknown" && !handled {
			props["error_message"] = scrubErrorMessage(err.Error())
		}
		if errType == "patch_failed" {
			props["patch_error_reason"] = vcs.PatchFailureReason(err)
		}
		if errType == "unknown_command" {
			if attempt := extractUnknownCommandAttempt(err); attempt != "" {
				props["attempted_command"] = scrubErrorMessage(attempt)
			}
		}
		telem.Record("cli.error", props)
	case unknownSubcommand:
		props := map[string]any{
			"command":    commandName,
			"flags":      flagNames,
			"error_type": "unknown_command",
			"handled":    false,
		}
		if extras := cmd.Flags().Args(); len(extras) > 0 {
			props["attempted_command"] = scrubErrorMessage(extras[0])
		}
		telem.Record("cli.error", props)
	}

	telem.Flush()
}

const errorMessageMaxRunes = 200

var (
	// urlCredentialRe matches a URL userinfo segment (e.g. user:token@host).
	urlCredentialRe = regexp.MustCompile(`://[^@\s/]+@`)
	// jwtRe matches three base64url-shaped segments separated by dots. Segment
	// minimum of 10 chars keeps dotted Java-style identifiers out of the match.
	jwtRe = regexp.MustCompile(`[A-Za-z0-9_\-]{10,}\.[A-Za-z0-9_\-]{10,}\.[A-Za-z0-9_\-]{10,}`)
	// tokenRe matches standalone token-shaped runs (hex/base64/UUID-ish).
	tokenRe = regexp.MustCompile(`[A-Za-z0-9_\-]{32,}`)
	// unknownCommandRe pulls the attempted name out of Cobra's
	// `unknown command "X" for "Y"` error. Cobra formats X with %q, so
	// embedded quotes are escaped and the simple [^"] match is safe.
	unknownCommandRe = regexp.MustCompile(`^unknown command "([^"]+)"`)
)

func scrubErrorMessage(msg string) string {
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		msg = strings.ReplaceAll(msg, home, "~")
	}
	msg = urlCredentialRe.ReplaceAllString(msg, "://<redacted>@")
	msg = jwtRe.ReplaceAllString(msg, "<redacted>")
	msg = tokenRe.ReplaceAllString(msg, "<redacted>")
	if runes := []rune(msg); len(runes) > errorMessageMaxRunes {
		msg = string(runes[:errorMessageMaxRunes]) + "..."
	}
	return msg
}

func extractUnknownCommandAttempt(err error) string {
	if err == nil {
		return ""
	}
	m := unknownCommandRe.FindStringSubmatch(err.Error())
	if len(m) < 2 {
		return ""
	}
	return m[1]
}

func classifyError(err error) string {
	// Cobra emits unknown-command errors as a plain fmt.Errorf with no sentinel,
	// so match by message prefix. The error is surfaced before any PreRun hook
	// fires, which is why telemetry is initialized in main() rather than in
	// rootCmd.PersistentPreRunE.
	if err != nil && strings.HasPrefix(err.Error(), "unknown command ") {
		return "unknown_command"
	}

	switch {
	case errors.Is(err, internalerrors.ErrBadRequest):
		return "bad_request"
	case errors.Is(err, internalerrors.ErrUnauthenticated):
		return "unauthenticated"
	case errors.Is(err, internalerrors.ErrNotFound):
		return "not_found"
	case errors.Is(err, internalerrors.ErrFileNotExists):
		return "file_not_found"
	case errors.Is(err, internalerrors.ErrGone):
		return "gone"
	case errors.Is(err, internalerrors.ErrInternalServerError):
		return "internal_server_error"
	case errors.Is(err, internalerrors.ErrSSH):
		return "ssh_failed"
	case errors.Is(err, internalerrors.ErrPatch):
		return "patch_failed"
	case errors.Is(err, internalerrors.ErrTimeout):
		return "timeout"
	case errors.Is(err, internalerrors.ErrLSP):
		return "lsp_error"
	case errors.Is(err, internalerrors.ErrAmbiguousTaskKey):
		return "ambiguous_task_key"
	case errors.Is(err, internalerrors.ErrAmbiguousDefinitionPath):
		return "ambiguous_definition_path"
	case errors.Is(err, internalerrors.ErrSandboxDefinitionRequired):
		return "sandbox_definition_required"
	case errors.Is(err, internalerrors.ErrNetworkTransient):
		return "network_transient_error"
	case errors.Is(err, internalerrors.ErrSandboxSetupFailure):
		return "sandbox_setup_failure"
	case errors.Is(err, internalerrors.ErrSandboxNoGitDir):
		return "sandbox_no_git_dir"
	case errors.Is(err, internalerrors.ErrShallowClone):
		return "shallow_clone"
	case errors.Is(err, internalerrors.ErrMissingDependency):
		return "missing_dependency"
	case errors.Is(err, internalerrors.ErrRateLimited):
		return "rate_limited"
	default:
		return "unknown"
	}
}
