package walled

import (
	"os"
	"os/exec"
	"runtime"
	"strings"
	"testing"
)

func init() { standIns["threads"] = threads }

// threads has this process keep to the memory it has, with less to come than a thread's
// stack takes, and start threads until it is refused one.
func threads() {
	if err := Hold(os.Getpid(), 1<<20, true); err != nil {
		panic(err)
	}
	for range 1000 {
		started := make(chan struct{})
		go func() {
			runtime.LockOSThread()
			close(started)
			select {}
		}()
		<-started
	}
}

// THE KERNEL'S REFUSAL HAS SEVERAL WORDS, by what a Go process was at when it came. No other
// fault of one is told as it, a job's own of the same kind least of all.
func TestWhatAProcessSaysThatIsRefusedMemory(t *testing.T) {
	for said, want := range map[string]bool{
		"runtime: out of memory: cannot allocate 67108864-byte block (331776000 in use)\nfatal error: out of memory\n": true,
		"fatal error: runtime: cannot allocate memory\n":                                                               true,
		"runtime/cgo: pthread_create failed: Resource temporarily unavailable\nSIGABRT: abort\nPC=0x7b":                true,
		// The collector's own, as Go 1.27.5 said it.
		"SIGSEGV: segmentation violation\nPC=0x437adc m=5 sigcode=1 addr=0x0\n\n" +
			"goroutine 0 gp=0x3b54e15860 m=5 mp=0x3b54ea1808 [idle]:\nruntime.(*spanQueue).tryDrain(0x740a00000400?, 0x740a1a7bdb20?, 0x1855b000?)\n": true,

		// A race build's, which no other says.
		"==1==ERROR: ThreadSanitizer failed to allocate 0x40000 (262144) bytes (errno: 12)\n": raceBuild,
		"fatal error: too many address space collisions for -race mode\n":                     raceBuild,

		"SIGSEGV: segmentation violation\nPC=0x7f1 m=0 sigcode=1 addr=0x0\nsignal arrived during cgo execution\n": false,
		"panic: runtime error: invalid memory address or nil pointer dereference\n" +
			"[signal SIGSEGV: segmentation violation code=0x1 addr=0x0 pc=0x4a]\n\ngoroutine 7 [running]:\n": false,
		"fatal error: all goroutines are asleep - deadlock!\n": false,
		"": false,
	} {
		if OutOfMemory(said) != want {
			t.Errorf("%q is told as a want of memory: %t, want %t", said, !want, want)
		}
	}
}

// A THREAD IT CANNOT HAVE IS MEMORY IT CANNOT HAVE, which the thread's stack is: whichever
// a process is refused first, its end is told as the same. Nearly always that is a thread, and
// the words for it are the ones that [OutOfThreads] goes by.
func TestAThreadRefusedIsMemoryRefused(t *testing.T) {
	words := raceBuild // its detector runs out of memory first
	for range 3 {      // one in 300 is refused a piece of heap before a thread
		said, err := exec.CommandContext(t.Context(), os.Args[0], "threads").CombinedOutput()
		if err == nil || !OutOfMemory(string(said)) {
			t.Errorf("a process that is refused a thread ended with %v and said %.300s", err, said)
		}
		words = words || strings.Contains(string(said), noThread)
	}
	if !words {
		t.Errorf("no process that is refused a thread said %q", noThread)
	}
}
