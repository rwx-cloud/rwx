package cli

import (
	"fmt"
	"io"
)

func NewIACWarningPrinter(stderr io.Writer) func(string) {
	seen := make(map[string]bool)
	return func(warning string) {
		if !seen[warning] {
			fmt.Fprintln(stderr, "Warning:", warning)
			seen[warning] = true
		}
	}
}
