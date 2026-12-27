package walled

import (
	"os"
	"os/exec"
	"runtime"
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

// A THREAD IT CANNOT HAVE IS MEMORY IT CANNOT HAVE, which the thread's stack is: whichever
// a process is refused first, its end is told as the same.
func TestAThreadRefusedIsMemoryRefused(t *testing.T) {
	said, err := exec.CommandContext(t.Context(), os.Args[0], "threads").CombinedOutput()
	if err == nil || !OutOfMemory(string(said)) {
		t.Errorf("a process that is refused a thread ended with %v and said %.300s", err, said)
	}
}
