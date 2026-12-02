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
	deadline := time.Now().Add(readinessMaxWait)
	backoff := time.Second
	stopSpinner := func() {}
	defer func() { stopSpinner() }()
	waiting := false

	for {
		polling, err := poll()
		if err != nil && !errors.Is(err, api.ErrNotFound) {
			return err
		}
		if err == nil && (polling == nil || polling.Completed) {
			return nil
		}
		if !waiting && message != "" {
			stopSpinner = Spin(message, s.StderrIsTTY, s.Stderr)
			waiting = true
		}

		delay := backoff/2 + time.Duration(rand.Int64N(int64(backoff/2)))
		if err == nil && polling.BackoffMs != nil && *polling.BackoffMs > 0 {
			delay = min(time.Duration(*polling.BackoffMs)*time.Millisecond, 30*time.Second)
		}
		time.Sleep(min(delay, max(0, time.Until(deadline))))
		if !time.Now().Before(deadline) {
			if err != nil {
				return fmt.Errorf("timed out waiting for readiness after %s: %w: %w", readinessMaxWait, context.DeadlineExceeded, err)
			}
			return fmt.Errorf("timed out waiting for readiness after %s: %w", readinessMaxWait, context.DeadlineExceeded)
		}
		backoff = min(backoff*2, 30*time.Second)
	}
}
