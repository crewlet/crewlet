//go:build linux

package executor

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/prereqtest"
	"github.com/crewlet/crewlet/internal/procgroup/procgrouptest"
	"github.com/crewlet/crewlet/internal/shellword"
)

// A GATEWAY THAT IS OVER ENDS THE STOP'S WAIT AT ONCE, though its parent has
// not reaped it: endgw reads it through `gone`, which its own text defines, so
// the stop goes on without a single beat of its wait, let alone the whole of
// it and a SIGKILL. Linux alone, where the gateway is read through /proc.
//
// Mutation: wait on `kill -0`, which a zombie passes, or leave `gone` out of
// the stop's text, and the stop sleeps out its whole wait.
func TestAGatewayThatIsOverEndsTheStopsWaitAtOnce(t *testing.T) {
	t.Parallel()
	sh := prereqtest.OnPath(t, "sh", "the case runs the box's script", "install a POSIX shell")
	paths := Paths{Home: t.TempDir()}
	if err := os.MkdirAll(paths.HermesHome(), 0o700); err != nil {
		t.Fatal(err)
	}
	// THE GATEWAY, OVER AND UNREAPED: this test binary is its parent, and reaps
	// it only once the case ends.
	gateway := procgrouptest.StartExitedMainThread(t, nil)
	if err := syscall.Kill(gateway, syscall.SIGKILL); err != nil {
		t.Fatalf("ending the gateway: %v", err)
	}
	if !procgrouptest.AwaitGone(t, gateway, time.Minute) {
		t.Fatalf("the gateway, pid %d, runs on after SIGKILL", gateway)
	}
	pidFile := `{"pid": ` + strconv.Itoa(gateway) + `, "kind": "hermes-gateway", "start_time": ` +
		startTime(t, gateway) + `}`
	if err := os.WriteFile(paths.HermesGatewayPID(), []byte(pidFile), 0o600); err != nil {
		t.Fatal(err)
	}
	// Each beat of the wait, counted by a `sleep` of the script's own, which
	// every shell calls before any builtin or program of that name.
	beats := filepath.Join(paths.Home, "beats")
	script := `sleep() { echo >> ` + shellword.Quote(beats) + `; }` + "\n" +
		hermesStopGateway(paths, time.Second) + "endgw\n"
	if out, err := exec.CommandContext(t.Context(), sh, "-c", script).CombinedOutput(); err != nil { //nolint:gosec // the script under test
		t.Fatalf("endgw: %v: %s", err, out)
	}
	raw, err := os.ReadFile(beats)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	if n := strings.Count(string(raw), "\n"); n > 1 {
		t.Errorf("endgw waited %d beats on a gateway that was over, pid %d; want 1 at most", n, gateway)
	}
}
