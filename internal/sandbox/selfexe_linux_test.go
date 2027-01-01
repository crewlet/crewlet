package sandbox

import (
	"bytes"
	"os"
	"os/exec"
	"testing"
)

// saysItsNameEnv has this binary write what the kernel calls it, and do nothing else.
const saysItsNameEnv = "CREWLET_TEST_SAYS_ITS_NAME"

// A PROCESS THAT THE ENGINE STARTS OF ITSELF HAS THE ENGINE'S NAME, in a list of
// processes and where the kernel tells which it ended, and not that of the link it
// was started by.
//
// Mutation: leave out the init function, and it is called `exe`.
func TestAProcessStartedByItsLinkHasItsBinarysName(t *testing.T) {
	own, err := os.ReadFile("/proc/self/comm")
	if err != nil {
		t.Fatal(err)
	}
	if os.Getenv(saysItsNameEnv) != "" {
		_, _ = os.Stderr.Write(own)
		return
	}
	var said bytes.Buffer
	cmd := exec.CommandContext(t.Context(), SelfExe(), "-test.run=^"+t.Name()+"$")
	cmd.Env, cmd.Stderr = append(os.Environ(), saysItsNameEnv+"=1"), &said
	if err := cmd.Run(); err != nil || said.String() != string(own) {
		t.Errorf("the kernel calls it %q (%v), and its engine %q", said.String(), err, own)
	}
}
