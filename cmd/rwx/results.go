package main

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"

	"github.com/rwx-cloud/rwx/internal/api"
	"github.com/rwx-cloud/rwx/internal/cli"
	"github.com/rwx-cloud/rwx/internal/errors"
	"github.com/rwx-cloud/rwx/internal/vcs"

	"al.essio.dev/pkg/shellescape"
	"github.com/skratchdot/open-golang/open"
	"github.com/spf13/cobra"
)

type taskReplacementOutput struct {
	TaskID        string `json:",omitempty"`
	TaskKey       string `json:",omitempty"`
	FollowCommand string
}

var (
	ResultsWait       bool
	ResultsFailFast   bool
	ResultsOpen       bool
	ResultsBranch     string
	ResultsRepo       string
	ResultsDefinition string
	ResultsCommit     string
	ResultsTaskKey    string
	ResultsAttempt    string

	resultsCmd = &cobra.Command{
		GroupID: "outputs",
		Use:     "results [run-id | task-id]",
		Short:   "Get results for a run or task",
		Long: `Get results for a run or task.

A task ID identifies one attempt. With a task ID or --attempt, --wait stops
when that attempt finishes, even if a retry replaces it. To wait for the latest
attempt after a retry, use the run ID and scoped task key:

    rwx results <run-id> --task ci.checks.lint --wait

The default output is an LLM-friendly prompt for investigating run failures: the
run's status plus a failure summary you can hand to a coding agent.

Pass --format json to get structured run and task fields instead. For the full
list of JSON fields, see https://rwx.com/docs/results or run:

    rwx docs pull /results`,
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			useJson := useJsonOutput()
			taskKeySet := cmd.Flags().Changed("task")
			attemptSet := cmd.Flags().Changed("attempt")
			if attemptSet && ResultsTaskKey == "" && len(args) == 0 {
				return errors.New("--attempt requires a task ID or --task")
			}

			var runID string
			runIDFromGit := false
			if len(args) > 0 {
				runID = args[0]
			} else {
				var err error
				runID, err = service.ResolveRunIDFromGitContext(cli.ResolveRunIDConfig{
					BranchName:     ResultsBranch,
					RepositoryName: ResultsRepo,
					DefinitionPath: ResultsDefinition,
					CommitSha:      ResultsCommit,
				})
				if err != nil {
					return HandleAmbiguousDefinitionPathError(err, ResultsBranch, ResultsRepo)
				}
				runIDFromGit = true
			}

			taskKey := ResultsTaskKey
			if attemptSet {
				var err error
				runID, err = service.ResolveTaskAttempt(runID, taskKey, ResultsAttempt)
				if err != nil {
					return handleResultsTaskKeyError(err)
				}
				taskKey = ""
			}

			result, err := service.GetRunStatus(cli.GetRunStatusConfig{
				RunID:    runID,
				TaskKey:  taskKey,
				Wait:     ResultsWait,
				FailFast: ResultsFailFast,
				Json:     useJson,
			})
			if err != nil {
				if taskKeySet {
					return handleResultsTaskKeyError(err)
				}
				return err
			}

			var replacement *taskReplacementOutput
			if next := result.TaskReplacement; next != nil {
				replacement = &taskReplacementOutput{
					TaskID:        next.TaskID,
					TaskKey:       next.TaskKey,
					FollowCommand: resultsWaitCommand(result.RunID, next.TaskKey),
				}
				// A key may already resolve to the replacement by the time we
				// fetch the prompt and details for the reported attempt.
				runID, taskKey = result.TaskID, ""
			}

			var promptResult *cli.GetRunPromptResult
			var promptErr error
			if taskKey != "" {
				promptResult, promptErr = service.GetRunPromptByTaskKey(runID, taskKey)
				if promptErr != nil {
					promptErr = handleResultsTaskKeyError(promptErr)
				}
			} else {
				promptID := result.RunID
				if result.TaskID != "" {
					promptID = result.TaskID
				}
				if attemptSet {
					promptID = runID
				}
				promptResult, promptErr = service.GetRunPrompt(promptID)
			}

			if useJson {
				jsonOutput := struct {
					RunID           string
					TaskID          string                 `json:",omitempty"`
					TaskReplacement *taskReplacementOutput `json:",omitempty"`
					ResultStatus    string
					Completed       bool
					ResultPrompt    string `json:",omitempty"`
				}{
					RunID:           result.RunID,
					TaskID:          result.TaskID,
					TaskReplacement: replacement,
					ResultStatus:    result.ResultStatus,
					Completed:       result.Completed,
				}
				if promptErr == nil {
					jsonOutput.ResultPrompt = promptResult.Prompt
				}

				baseJson, err := json.Marshal(jsonOutput)
				if err != nil {
					return err
				}
				var base map[string]any
				if err := json.Unmarshal(baseJson, &base); err != nil {
					return err
				}

				// Fetch the enriched payload and fold it into the base output. An
				// empty object means enrichment is not enabled for the org, so the
				// merge is a no-op. Pass the original run/task identifier (not the
				// resolved run ID) so a task-scoped lookup stays task-scoped.
				details, err := service.GetRunDetails(cli.GetRunDetailsConfig{
					RunID:   runID,
					TaskKey: taskKey,
				})
				var rateErr *api.RateLimitedError
				if errors.As(err, &rateErr) {
					// The status is already known, so report it rather than failing.
					fmt.Fprintf(service.Stderr, "Warning: omitting full results from the output: %s\n", err)
				} else if err != nil {
					return err
				}
				if len(details) > 0 {
					base = MergeEnrichedResults(base, details)
				}

				resultJson, err := json.Marshal(base)
				if err != nil {
					return err
				}
				fmt.Fprintln(service.Stdout, string(resultJson))
			} else {
				if runIDFromGit && ResultsBranch == "" && ResultsRepo == "" && result.Commit != "" {
					if note := CommitDriftNote(service.VCSClient, result.Commit); note != "" {
						fmt.Fprintln(service.Stdout, note)
					}
				}
				if result.TaskURL != "" {
					fmt.Fprintf(service.Stdout, "Task URL: %s\n", result.TaskURL)
				} else if result.RunURL != "" {
					fmt.Fprintf(service.Stdout, "Run URL: %s\n", result.RunURL)
				}
				statusLabel := "Run"
				if result.TaskID != "" || result.TaskURL != "" {
					statusLabel = "Task"
				}
				if result.Completed {
					fmt.Fprintf(service.Stdout, "%s result status: %s\n", statusLabel, result.ResultStatus)
				} else {
					fmt.Fprintf(service.Stdout, "%s status: %s (in progress)\n", statusLabel, result.ResultStatus)
				}
				if replacement != nil {
					fmt.Fprintln(service.Stdout, "A subtask retry superseded this task attempt.")
					if replacement.TaskID != "" {
						fmt.Fprintf(service.Stdout, "Replacement task ID: %s\n", replacement.TaskID)
					} else {
						fmt.Fprintln(service.Stdout, "The replacement task ID is not yet available.")
					}
					if replacement.TaskKey != "" {
						fmt.Fprintf(service.Stdout, "Follow the latest attempt: %s\n", replacement.FollowCommand)
					} else {
						fmt.Fprintf(service.Stdout, "Follow the run: %s\n", replacement.FollowCommand)
					}
				}

				if promptErr == nil {
					fmt.Fprintf(service.Stdout, "\n%s", promptResult.Prompt)
				}
			}

			if ResultsOpen {
				openURL := result.RunURL
				if result.TaskURL != "" {
					openURL = result.TaskURL
				}
				if openURL != "" {
					if err := open.Run(openURL); err != nil {
						fmt.Fprintf(os.Stderr, "Failed to open browser.\n")
					}
				}
			}

			if result.Completed && result.ResultStatus != "succeeded" {
				return HandledError
			}

			return nil
		},
	}
)

func init() {
	resultsCmd.Flags().BoolVar(&ResultsOpen, "open", false, "open the run in a browser")
	resultsCmd.Flags().BoolVar(&ResultsWait, "wait", false, "wait for the selected run or task attempt to complete")
	resultsCmd.Flags().BoolVar(&ResultsFailFast, "fail-fast", false, "stop waiting when failures are available (only has an effect when used with --wait)")
	resultsCmd.Flags().StringVar(&ResultsBranch, "branch", "", "get results for a specific branch instead of the current git branch")
	resultsCmd.Flags().StringVar(&ResultsRepo, "repo", "", "get results for a specific repository instead of the current git repository")
	resultsCmd.Flags().StringVar(&ResultsDefinition, "definition", "", "get results for a specific definition path")
	resultsCmd.Flags().StringVar(&ResultsCommit, "commit", "", "get results for a specific commit SHA")
	resultsCmd.Flags().StringVar(&ResultsTaskKey, "task", "", "select the latest attempt by scoped task key (e.g., ci.checks.lint)")
	resultsCmd.Flags().StringVar(&ResultsAttempt, "attempt", "", "select a specific attempt number (requires a task ID or --task)")
}

func resultsWaitCommand(runID, taskKey string) string {
	args := []string{"rwx", "results", runID}
	if taskKey != "" {
		args = append(args, "--task", taskKey)
	}
	return shellescape.QuoteCommand(append(args, "--wait"))
}

func handleResultsTaskKeyError(err error) error {
	var ambiguousErr *api.AmbiguousTaskKeyError
	if errors.As(err, &ambiguousErr) {
		return errors.WrapSentinel(errors.New(ambiguousErr.Error()), errors.ErrAmbiguousTaskKey)
	}

	return err
}

// CommitDriftNote warns when the branch's latest run was not made from the last
// local commit.
func CommitDriftNote(client vcs.Client, runCommit string) string {
	last, err := client.GetLastCommit()
	if err != nil || last == "" {
		return ""
	}
	return vcs.CommitMismatchNote(last, runCommit)
}

func HandleAmbiguousDefinitionPathError(err error, branch, repo string) error {
	var ambiguousErr *api.AmbiguousDefinitionPathError
	if errors.As(err, &ambiguousErr) {
		msg := ambiguousErr.Error()
		for _, path := range ambiguousErr.MatchingDefinitionPaths {
			cmd := "rwx results"
			if branch != "" {
				cmd += " --branch " + branch
			}
			if repo != "" {
				cmd += " --repo " + repo
			}
			cmd += " --definition " + path
			msg += "\n  " + cmd
		}
		return errors.WrapSentinel(errors.New(msg), errors.ErrAmbiguousDefinitionPath)
	}

	return err
}

// MergeEnrichedResults overlays the enriched /details payload onto the base JSON
// map. The enriched payload uses snake_case keys, which are rewritten to
// PascalCase to match the casing of the base payload. The enriched id is kept and
// surfaced as ID (mirroring the run/task id already exposed as RunID/TaskID), so
// callers can read it under any of those keys. Existing base keys are preserved on
// collision.
func MergeEnrichedResults(base, details map[string]any) map[string]any {
	merged := make(map[string]any, len(base)+len(details))
	for key, value := range base {
		merged[key] = value
	}
	for key, value := range pascalCaseKeys(details).(map[string]any) {
		if _, exists := merged[key]; !exists {
			merged[key] = value
		}
	}

	return merged
}

// opaqueValueKeys names the fields whose values are user-controlled maps rather
// than wire schema: environment variable names, init parameters, and package
// parameters. Their keys carry meaning, so rewriting them destroys data. For
// example, pascalCase turns GIT_LFS_SKIP_SMUDGE into GITLFSSKIPSMUDGE.
var opaqueValueKeys = map[string]bool{
	"env":            true,
	"init":           true,
	"package_params": true,
}

// pascalCaseKeys recursively rewrites map keys from snake_case to PascalCase,
// recursing into nested maps and slices. Non-map/slice values are returned
// unchanged. Values under an opaqueValueKeys field are copied through untouched.
func pascalCaseKeys(v any) any {
	switch value := v.(type) {
	case map[string]any:
		result := make(map[string]any, len(value))
		for key, nested := range value {
			if opaqueValueKeys[key] {
				result[pascalCase(key)] = nested
				continue
			}
			result[pascalCase(key)] = pascalCaseKeys(nested)
		}
		return result
	case []any:
		for i, element := range value {
			value[i] = pascalCaseKeys(element)
		}
		return value
	default:
		return v
	}
}

// pascalCase converts a snake_case identifier to PascalCase by upper-casing the
// first rune of each underscore-delimited segment (e.g. completed_runtime_seconds
// -> CompletedRuntimeSeconds). The "id" segment is treated as an initialism and
// rendered as "ID" to match the base payload's RunID/TaskID keys.
func pascalCase(key string) string {
	var builder strings.Builder
	for _, segment := range strings.Split(key, "_") {
		if segment == "" {
			continue
		}
		if strings.EqualFold(segment, "id") {
			builder.WriteString("ID")
			continue
		}
		runes := []rune(segment)
		builder.WriteString(strings.ToUpper(string(runes[0])))
		builder.WriteString(string(runes[1:]))
	}
	return builder.String()
}
