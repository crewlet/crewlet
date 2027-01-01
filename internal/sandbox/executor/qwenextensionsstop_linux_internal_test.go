//go:build linux

package executor

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"testing"
	"time"
)

// slowBox is a box that lacks an extension whose install never ends, nor does what it starts.
func slowBox(t *testing.T) *fetchBox {
	t.Helper()
	return newFetchBox(t, map[string]string{
		qwenExtensions + "/slow/" + qwenInstalled: `{"source":"https://git.example.com/slow","type":"git"}`})
}

// over fails the case where an install that had begun outlives the step, or what it started does.
func (b *fetchBox) over() {
	b.t.Helper()
	pids := readAt(b.saw + ".pids")
	if pids == "" {
		return // given up before it began, on a busy machine
	}
	var own, child int
	if _, err := fmt.Sscan(pids, &own, &child); err != nil {
		b.t.Fatalf("the install says it is %q: %v", pids, err)
	}
	for name, pid := range map[string]int{"Qwen Code": own, "what it started": child} {
		if running(b.t, pid) {
			b.t.Errorf("%s (process %d) outlives the step", name, pid)
		}
	}
}

// begun waits until the install has begun, failing the case where the step ends first.
func (b *fetchBox) begun(ended <-chan error) {
	b.t.Helper()
	giveUp := time.After(30 * time.Second) //fixedwait:liveness
	for readAt(b.saw+".pids") == "" {
		select {
		case err := <-ended:
			b.t.Fatalf("the step ended with %v before an install began", err)
		case <-giveUp:
			b.t.Fatal("no install began within 30s")
		case <-time.After(20 * time.Millisecond): //fixedwait:liveness
		}
	}
}

// A RUN WAITS FOR ITS EXTENSIONS NO LONGER THAN ITS LAUNCH SAYS, one that never ends and those after it: each is said,
// and nothing of it runs on beside the run.
//
// Mutations, each red: put no bound on an install; end Qwen Code alone, not what it started; say nothing of it.
func TestAnExtensionThatNeverComesIsGivenUp(t *testing.T) {
	t.Parallel()
	b := slowBox(t)
	put(t, b.home, qwenExtensions+"/slow2/"+qwenInstalled, `{"source":"https://git.example.com/slow","type":"git"}`)
	b.config.Extensions.AtOnce, b.config.Extensions.BoundMs = 1, 3000
	const why = ": the time a run has to fetch what its box lacks was over"
	if got := b.fetch(); strings.Join(got, "\n") != "slow"+why+"\nslow2"+why {
		t.Errorf("the step says %q, want both given up", got)
	}
	b.over()
}

// A RUN ASKED TO END WHILE IT FETCHES ENDS WHAT FETCHES TOO, by whichever signal its box sends, as one asked to end;
// and what the step left half done is gone once the next one ran.
//
// Mutations, each red: let any one signal take the helper alone; end with another code.
func TestARunAskedToEndEndsWhatFetchesItsExtensions(t *testing.T) {
	t.Parallel()
	for _, sig := range []syscall.Signal{syscall.SIGTERM, syscall.SIGINT, syscall.SIGHUP} {
		t.Run(sig.String(), func(t *testing.T) {
			t.Parallel()
			b := slowBox(t)
			step := b.step()
			if err := step.Start(); err != nil {
				t.Fatal(err)
			}
			ended := make(chan error, 1)
			go func() { ended <- step.Wait() }()
			b.begun(ended)
			if err := step.Process.Signal(sig); err != nil {
				t.Fatal(err)
			}
			var exit *exec.ExitError
			if err := <-ended; !errors.As(err, &exit) || exit.ExitCode() != 143 {
				t.Errorf("the step ends with %v, want 143", err)
			}
			b.over()
			if err := os.RemoveAll(b.home + "/" + qwenExtensions); err != nil {
				t.Fatal(err)
			}
			put(t, b.home, qwenAcme+"/"+qwenInstalled, `{"source":"https://git.example.com/acme","type":"git"}`)
			if missing := b.fetch(); missing != nil {
				t.Errorf("the next step says %q did not come", missing)
			}
		})
	}
}
