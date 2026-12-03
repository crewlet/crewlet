// Command standin is internal/e2e's stand-in harness for a container box:
// [standintest.Run], built static by internal/e2e for a box whose libc is its
// image's. A `direct` box runs the same harness as internal/e2e's test binary.
package main

import (
	"fmt"
	"os"

	"github.com/crewlet/crewlet/internal/e2e/standintest"
)

func main() {
	endpoint := os.Getenv(standintest.HarnessEnv)
	if endpoint == "" {
		fmt.Fprintf(os.Stderr, "standin: %s is unset, which the box's shim sets\n", standintest.HarnessEnv)
		os.Exit(2)
	}
	os.Exit(standintest.Run(endpoint))
}
