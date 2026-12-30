package cli

import (
	"context"
	"fmt"
	"math/rand/v2"
	"time"

	"github.com/rwx-cloud/rwx/internal/api"
	"github.com/rwx-cloud/rwx/internal/errors"
)

var readinessMaxWait = 5 * time.Minute

func (s Service) waitForReadiness(message string, poll func() (*api.PollingResult, error)) error {
	start := time.Now()
	deadline := start.Add(readinessMaxWait)
	notFoundDeadline := start.Add(2 * time.Minute)
	backoff := time.Second
	stopSpinner := func() {}
	defer func() { stopSpinner() }()
	waiting := false

	for {
		polling, err := poll()
		if err != nil {
			if !errors.Is(err, api.ErrNotFound) || !time.Now().Before(notFoundDeadline) {
				return err
			}
		} else if polling == nil || polling.Completed {
			return nil
		}
		if !waiting && message != "" {
			stopSpinner = Spin(message, s.StderrIsTTY, s.Stderr)
			waiting = true
		}

		delay := backoff/2 + time.Duration(rand.Int64N(int64(backoff/2)))
		if err != nil {
			delay = min(delay, time.Until(notFoundDeadline))
		} else if polling.BackoffMs != nil && *polling.BackoffMs > 0 {
			delay = min(time.Duration(*polling.BackoffMs)*time.Millisecond, 30*time.Second)
		}
		time.Sleep(min(delay, max(0, time.Until(deadline))))
		if !time.Now().Before(deadline) {
			if err != nil {
				return err
			}
			return fmt.Errorf("timed out waiting for readiness after %s: %w", readinessMaxWait, context.DeadlineExceeded)
		}
		backoff = min(backoff*2, 30*time.Second)
	}
}
