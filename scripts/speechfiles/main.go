// Command speechfiles writes dictation's files for English into a directory, as `crewlet speech prepare` does, for
// the dashboard's layout suites (`make speech-files`): a build of the whole engine only for that would take a
// cold runner minutes.
package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"

	"github.com/crewlet/crewlet/internal/speech"
)

func main() {
	if len(os.Args) != 2 {
		fmt.Fprintln(os.Stderr, "usage: go run ./scripts/speechfiles DIR")
		os.Exit(2)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	err := speech.Prepare(ctx, os.Args[1], []string{"en-US"}, func(int64, int64) {})
	stop()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
