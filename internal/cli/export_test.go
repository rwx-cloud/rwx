package cli

import "time"

func SetArtifactReadyMaxWaitForTest(d time.Duration) (restore func()) {
	prev := readinessMaxWait
	readinessMaxWait = d
	return func() { readinessMaxWait = prev }
}
