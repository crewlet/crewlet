package childrun

import (
	"bytes"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"strconv"
	"sync"
	"syscall"
	"testing"

	"github.com/crewlet/crewlet/internal/logging"
	"github.com/crewlet/crewlet/internal/procgroup/procgrouptest"
)

// standIn marks a re-execution of this test binary as a child that a case
// runs, in place of its cases, and says which ([standInRoles]).
const standIn = "CREWLET_CHILDRUN_STAND_IN"

// standInRoles are what a child does in place of a harness.
var standInRoles = map[string]func(){
	// echo copies its stdin to its stdout until it closes.
	"echo": func() { _, _ = io.Copy(os.Stdout, os.Stdin) },
	// fail says its working directory on stdout and a line on stderr, and
	// exits 3.
	"fail": func() {
		dir, _ := os.Getwd()
		fmt.Println(dir)
		fmt.Fprintln(os.Stderr, "it went wrong")
		os.Exit(3)
	},
	// stay says that it is up and stays until it is killed: a SIGTERM only
	// makes it say so.
	"stay": func() {
		terminated := make(chan os.Signal, 1)
		signal.Notify(terminated, syscall.SIGTERM)
		fmt.Fprintln(os.Stderr, "up "+strconv.Itoa(os.Getpid()))
		for range terminated {
			fmt.Fprintln(os.Stderr, "asked to stop")
		}
	},
	// leave says that it is up, and on a SIGTERM says so and exits 0.
	"leave": func() {
		terminated := make(chan os.Signal, 1)
		signal.Notify(terminated, syscall.SIGTERM)
		fmt.Fprintln(os.Stderr, "up")
		<-terminated
		fmt.Fprintln(os.Stderr, "asked to stop")
	},
}

// TestMain plays the child this binary was re-executed as, else runs the
// suite: a stand-in dispatched from a test function would be reported as one.
func TestMain(m *testing.M) {
	if role := os.Getenv(standIn); role != "" {
		standInRoles[role]()
		os.Exit(0)
	}
	os.Exit(m.Run())
}

// standInEnv is the whole environment of a stand-in that plays role.
func standInEnv(role string) []string {
	return append(os.Environ(), standIn+"="+role, procgrouptest.GORACE+"="+procgrouptest.StandInRaceOptions())
}

// captureLogs points the process's log at a buffer for one sequential test.
func captureLogs(t *testing.T) *syncBuffer {
	t.Helper()
	buf := &syncBuffer{}
	logging.Configure(slog.LevelInfo, logging.FormatText, buf)
	t.Cleanup(func() { logging.Configure(slog.LevelInfo, logging.FormatConsole, os.Stderr) })
	return buf
}

// syncBuffer is a log sink the logger may write to from any goroutine.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}
