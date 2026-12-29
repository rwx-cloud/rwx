package main

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rwx-cloud/rwx/internal/api"
	"github.com/rwx-cloud/rwx/internal/cli"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/require"
)

func TestTaskAttemptCommands(t *testing.T) {
	require.NotNil(t, resultsCmd.Flags().Lookup("attempt"))
	require.NotNil(t, logsCmd.Flags().Lookup("attempt"))
	for _, command := range []string{"results", "logs"} {
		for _, taskKey := range []string{"", "ci.build"} {
			for _, attempt := range []string{"", "2"} {
				t.Run(fmt.Sprintf("%s/key=%s/attempt=%s", command, taskKey, attempt), func(t *testing.T) {
					originalService, originalFormat := service, Format
					originalTask, originalAttempt, originalWait := ResultsTaskKey, ResultsAttempt, ResultsWait
					originalLogsTask, originalLogsAttempt, originalOutput, originalZip := LogsTaskKey, LogsAttempt, LogsOutput, LogsZip
					t.Cleanup(func() {
						service, Format = originalService, originalFormat
						ResultsTaskKey, ResultsAttempt, ResultsWait = originalTask, originalAttempt, originalWait
						LogsTaskKey, LogsAttempt, LogsOutput, LogsZip = originalLogsTask, originalLogsAttempt, originalOutput, originalZip
					})

					inputID, selectedID := "task-original", "task-original"
					if taskKey != "" {
						inputID, selectedID = "run-123", "task-latest"
					}
					if attempt != "" {
						selectedID = "task-attempt-2"
					}
					archive := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
						fmt.Fprint(w, "selected attempt archive")
					}))
					defer archive.Close()
					statusCalls, summaryCalls, promptCalls, detailCalls, logCalls := 0, 0, 0, 0, 0
					client := api.NewClientWithRoundTrip(func(req *http.Request) (*http.Response, error) {
						query := req.URL.Query()
						body := ""
						if query.Get("view") == "summary" {
							summaryCalls++
							require.Equal(t, "/mint/api/results/"+inputID, req.URL.Path)
							require.Equal(t, taskKey, query.Get("task_key"))
							require.Equal(t, "2", query.Get("attempt_number"))
							body = `{"id":"task-attempt-2","attempt_number":2,"latest_attempt_number":3}`
						} else {
							require.Empty(t, query.Get("attempt_number"))
							wantID, wantKey := inputID, taskKey
							if attempt != "" {
								wantID, wantKey = selectedID, ""
							}
							switch req.URL.Path {
							case "/mint/api/results/status":
								statusCalls++
								if wantKey != "" {
									require.Equal(t, wantID, query.Get("run_id"))
								} else {
									require.Equal(t, wantID, query.Get("id"))
								}
								require.Equal(t, wantKey, query.Get("task_key"))
								body = fmt.Sprintf(`{"run_id":"run-123","task_id":%q,"task_status":{"result":"succeeded"},"polling":{"completed":%t,"backoff_ms":0}}`, selectedID, statusCalls == 2)
							case "/mint/api/results/prompt":
								promptCalls++
								require.Equal(t, "cli", req.Header.Get("X-RWX-Prompt-Presentation"))
								if wantKey != "" {
									require.Equal(t, inputID, query.Get("run_id"))
								} else {
									require.Equal(t, selectedID, query.Get("id"))
								}
								require.Equal(t, wantKey, query.Get("task_key"))
								body = "selected attempt prompt"
							case "/mint/api/results/" + wantID:
								detailCalls++
								require.Empty(t, query.Get("view"))
								require.Equal(t, wantKey, query.Get("task_key"))
								body = fmt.Sprintf(`{"id":%q}`, selectedID)
							case "/mint/api/log_download":
								logCalls++
								if wantKey != "" {
									require.Equal(t, wantID, query.Get("run_id"))
								} else {
									require.Equal(t, wantID, query.Get("id"))
								}
								require.Equal(t, wantKey, query.Get("task_key"))
								body = fmt.Sprintf(`{"url":%q,"filename":"logs.zip","run_id":"run-123"}`, archive.URL)
							default:
								t.Fatalf("unexpected request: %s", req.URL)
							}
						}
						return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
					})
					service = cli.Service{Config: cli.Config{APIClient: client, Stdout: io.Discard, Stderr: io.Discard}}
					Format = "json"
					cmd := &cobra.Command{}
					cmd.Flags().String("task", "", "")
					cmd.Flags().String("attempt", "", "")
					cmd.Flags().String("output", "", "")
					if taskKey != "" {
						require.NoError(t, cmd.Flags().Set("task", taskKey))
					}
					if attempt != "" {
						require.NoError(t, cmd.Flags().Set("attempt", attempt))
					}
					if command == "results" {
						ResultsTaskKey, ResultsAttempt, ResultsWait = taskKey, attempt, true
						var output strings.Builder
						service.Stdout = &output
						require.NoError(t, resultsCmd.RunE(cmd, []string{inputID}))
						require.Contains(t, output.String(), `"TaskID":"`+selectedID+`"`)
						require.Contains(t, output.String(), `"ResultPrompt":"selected attempt prompt"`)
						require.NotContains(t, output.String(), `"TaskReplacement"`)
						require.Equal(t, 2, statusCalls)
						require.Equal(t, 1, promptCalls)
						require.Equal(t, 1, detailCalls)
					} else {
						LogsTaskKey, LogsAttempt, LogsZip = taskKey, attempt, true
						LogsOutput = filepath.Join(t.TempDir(), "logs.zip")
						require.NoError(t, cmd.Flags().Set("output", LogsOutput))
						require.NoError(t, logsCmd.RunE(cmd, []string{inputID}))
						data, err := os.ReadFile(LogsOutput)
						require.NoError(t, err)
						require.Equal(t, "selected attempt archive", string(data))
						require.Equal(t, 1, logCalls)
					}
					if attempt != "" {
						require.Equal(t, 1, summaryCalls)
					} else {
						require.Zero(t, summaryCalls)
					}
				})
			}
		}
	}
}

func TestResultsSupersededAttempt(t *testing.T) {
	for _, tc := range []struct {
		name, taskKey, attempt string
		replacement, wantJSON  string
		wantText               string
	}{
		{
			name:        "task ID",
			replacement: `{"task_id":"task-new","task_key":"ci.checks"}`,
			wantText:    "Replacement task ID: task-new\nFollow the latest attempt: rwx results run-123 --task ci.checks --wait",
		},
		{
			name: "numbered attempt", taskKey: "checks", attempt: "2",
			replacement: `{"task_id":"task-new","task_key":"ci.checks"}`,
			wantJSON:    `{"TaskID":"task-new","TaskKey":"ci.checks","FollowCommand":"rwx results run-123 --task ci.checks --wait"}`,
		},
		{
			name: "key before replacement ID is visible", taskKey: "ci.checks",
			replacement: `{"task_key":"ci.checks"}`,
			wantJSON:    `{"TaskKey":"ci.checks","FollowCommand":"rwx results run-123 --task ci.checks --wait"}`,
		},
		{
			name:        "synthetic run task",
			replacement: `{"task_id":"task-new"}`,
			wantText:    "Replacement task ID: task-new\nFollow the run: rwx results run-123 --wait",
		},
		{
			name:        "empty replacement",
			replacement: `{}`,
			wantJSON:    `{"FollowCommand":"rwx results run-123 --wait"}`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			originalService, originalFormat := service, Format
			originalTask, originalAttempt, originalWait := ResultsTaskKey, ResultsAttempt, ResultsWait
			t.Cleanup(func() {
				service, Format = originalService, originalFormat
				ResultsTaskKey, ResultsAttempt, ResultsWait = originalTask, originalAttempt, originalWait
			})

			cmd := &cobra.Command{}
			cmd.Flags().StringVar(&ResultsTaskKey, "task", "", "")
			cmd.Flags().StringVar(&ResultsAttempt, "attempt", "", "")
			inputID := "task-old"
			if tc.taskKey != "" {
				inputID = "run-123"
				require.NoError(t, cmd.Flags().Set("task", tc.taskKey))
			}
			if tc.attempt != "" {
				require.NoError(t, cmd.Flags().Set("attempt", tc.attempt))
			}
			ResultsWait, Format = true, "text"
			if tc.wantJSON != "" {
				Format = "json"
			}

			polls := 0
			client := api.NewClientWithRoundTrip(func(req *http.Request) (*http.Response, error) {
				query := req.URL.Query()
				var body string
				switch req.URL.Path {
				case "/mint/api/results/run-123":
					require.Equal(t, "summary", query.Get("view"))
					require.Equal(t, "2", query.Get("attempt_number"))
					body = `{"id":"task-old","attempt_number":2}`
				case "/mint/api/results/status":
					polls++
					if tc.taskKey != "" && tc.attempt == "" {
						require.Equal(t, tc.taskKey, query.Get("task_key"))
					} else {
						require.Equal(t, "task-old", query.Get("id"))
					}
					body = `{"run_id":"run-123","task_id":"task-old","run_status":{"result":"succeeded"},
						"task_status":{"result":"failed","aborted_status":"subtasks_retried"},
						"polling":{"completed":true},"task_replacement":` + tc.replacement + `}`
				case "/mint/api/results/prompt":
					require.Equal(t, "task-old", query.Get("id"))
					body = "original prompt"
				case "/mint/api/results/task-old":
					body = `{"id":"task-old"}`
				default:
					t.Fatalf("unexpected request: %s", req.URL)
				}
				return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
			})
			var output strings.Builder
			service = cli.Service{Config: cli.Config{APIClient: client, Stdout: &output}}
			require.ErrorIs(t, resultsCmd.RunE(cmd, []string{inputID}), HandledError)
			require.Equal(t, 1, polls)
			if tc.wantJSON != "" {
				require.JSONEq(t, `{"RunID":"run-123","TaskID":"task-old","ID":"task-old","Completed":true,
					"ResultStatus":"failed","ResultPrompt":"original prompt","TaskReplacement":`+tc.wantJSON+`}`, output.String())
			} else {
				require.Contains(t, output.String(), "Task result status: failed\nA subtask retry superseded this task attempt.\n"+tc.wantText+"\n\noriginal prompt")
			}
		})
	}
}

func TestResultsRateLimitedDetails(t *testing.T) {
	for _, tc := range []struct {
		name, result string
		completed    bool
		wantErr      error
	}{
		{name: "in progress", result: "no_result"},
		{name: "failed", result: "failed", completed: true, wantErr: HandledError},
	} {
		t.Run(tc.name, func(t *testing.T) {
			originalService, originalFormat := service, Format
			t.Cleanup(func() { service, Format = originalService, originalFormat })

			detailCalls := 0
			client := api.NewClientWithRoundTrip(func(req *http.Request) (*http.Response, error) {
				status, body := http.StatusOK, ""
				switch req.URL.Path {
				case "/mint/api/results/status":
					body = fmt.Sprintf(`{"run_id":"run-123","run_status":{"result":%q},"polling":{"completed":%t}}`, tc.result, tc.completed)
				case "/mint/api/results/prompt":
					body = "run prompt"
				case "/mint/api/results/run-123":
					detailCalls++
					status, body = http.StatusTooManyRequests, `{"error":"Too many different runs"}`
				default:
					t.Fatalf("unexpected request: %s", req.URL)
				}
				return &http.Response{StatusCode: status, Header: http.Header{"Retry-After": {"0"}}, Body: io.NopCloser(strings.NewReader(body))}, nil
			})
			var stdout, stderr strings.Builder
			service = cli.Service{Config: cli.Config{APIClient: client, Stdout: &stdout, Stderr: &stderr}}
			Format = "json"
			cmd := &cobra.Command{}
			cmd.Flags().String("task", "", "")
			cmd.Flags().String("attempt", "", "")

			require.ErrorIs(t, resultsCmd.RunE(cmd, []string{"run-123"}), tc.wantErr)
			require.Equal(t, 5, detailCalls)
			require.JSONEq(t, fmt.Sprintf(`{"RunID":"run-123","ResultStatus":%q,"Completed":%t,"ResultPrompt":"run prompt"}`, tc.result, tc.completed), stdout.String())
			require.Equal(t, "Warning: omitting full results from the output: Too many different runs\n", stderr.String())
		})
	}
}

func TestTaskAttemptCommandsRejectInvalidSelection(t *testing.T) {
	for _, command := range []*cobra.Command{resultsCmd, logsCmd} {
		for _, tc := range []struct {
			name    string
			attempt string
			args    []string
			key     string
			status  int
			body    string
			want    string
		}{
			{name: "no task", attempt: "2", want: "task ID or --task"},
			{name: "invalid", attempt: "0", args: []string{"task-original"}, want: "positive integer"},
			{name: "empty", args: []string{"task-original"}, want: "positive integer"},
			{name: "run only", attempt: "2", args: []string{"run-123"}, status: 400, body: `{"error":"attempt_number requires a task ID or scoped task key."}`, want: "requires a task ID"},
			{name: "missing", attempt: "2", args: []string{"task-original"}, status: 404, body: `{"error":"Not found"}`, want: "Not found"},
			{name: "wrong attempt", attempt: "2", args: []string{"task-original"}, status: 200, body: `{"id":"task-latest","attempt_number":3}`, want: "requested task attempt was not returned"},
			{name: "ambiguous key", attempt: "2", args: []string{"run-123"}, key: "build", status: 422, body: `{"error":"The task key 'build' is ambiguous"}`, want: "ambiguous"},
		} {
			t.Run(command.Name()+"/"+tc.name, func(t *testing.T) {
				originalService := service
				originalTask, originalAttempt := ResultsTaskKey, ResultsAttempt
				originalLogsTask, originalLogsAttempt := LogsTaskKey, LogsAttempt
				t.Cleanup(func() {
					service = originalService
					ResultsTaskKey, ResultsAttempt = originalTask, originalAttempt
					LogsTaskKey, LogsAttempt = originalLogsTask, originalLogsAttempt
				})
				calls := 0
				client := api.NewClientWithRoundTrip(func(req *http.Request) (*http.Response, error) {
					calls++
					require.Equal(t, "summary", req.URL.Query().Get("view"))
					return &http.Response{StatusCode: tc.status, Body: io.NopCloser(strings.NewReader(tc.body))}, nil
				})
				service = cli.Service{Config: cli.Config{APIClient: client}}
				ResultsTaskKey, ResultsAttempt = tc.key, tc.attempt
				LogsTaskKey, LogsAttempt = tc.key, tc.attempt
				cmd := &cobra.Command{}
				cmd.Flags().String("attempt", "", "")
				cmd.Flags().String("task", "", "")
				require.NoError(t, cmd.Flags().Set("attempt", tc.attempt))
				if tc.key != "" {
					require.NoError(t, cmd.Flags().Set("task", tc.key))
				}
				err := command.RunE(cmd, tc.args)
				require.ErrorContains(t, err, tc.want)
				if tc.status == 0 {
					require.Zero(t, calls)
				} else {
					require.Equal(t, 1, calls)
				}
				if tc.status == 404 {
					require.ErrorIs(t, err, api.ErrNotFound)
				}
			})
		}
	}
}
