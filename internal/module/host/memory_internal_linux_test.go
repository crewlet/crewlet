package host

import (
	"encoding/json"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

// WHAT NO CAP OF A RUN'S COUNTS ENDS ITS PROCESS, and not the machine: a table is
// outside its memory. The runs in it are lost, and the next has a new one.
func TestAWorkerThatTakesTooMuchIsEnded(t *testing.T) {
	for how, takes := range map[string]step{"bit by bit": pile, "a gigabyte at once": gigabyte} {
		t.Run(how, func(t *testing.T) {
			// ITS MEMORY ENDS IT, never the time it computes for: a machine that is busy
			// takes more than a run's ten seconds to fill what a worker may have.
			h := node(t, func(l *limits) { l.own = time.Hour })
			p := shipped("tracker", built(either('b', []step{takes}, asking)))
			v := newVendor()
			beside := begun(t, h, p, `"a"`, v)
			<-v.came
			_, err := h.Run(t.Context(), p, json.RawMessage(`"b"`), newVendor())
			wantReason(t, err, Lost, "its process ended: it took more memory than its module's runs may have together")
			o := <-beside
			wantReason(t, o.err, Lost, "its process ended")
			serves(t, h, "tracker")
		})
	}
}

// A PROGRAM THAT DOES NOT FIT is told as that, and not as runs that took too much.
func TestAProgramTooLargeToLoad(t *testing.T) {
	h := alone(t, func(l *limits) { l.program, l.spare = 16<<20, 0 })
	p := shipped("tracker", built(complain(strings.Repeat("x", 60<<20))))
	_, err := h.Run(t.Context(), p, json.RawMessage(`{}`), newVendor())
	wantReason(t, err, Unloadable, "loading it takes more than the 16 MiB a node has for that")
	h.limits.program, h.limits.spare = programRoom, spareRoom
	serves(t, h, "docs")
}

// A PROGRAM THAT WOULD LEAVE NO ROOM FOR A RUN IS REFUSED once that is known: each run of
// it would wait for memory that never comes, and the other modules' runs behind it.
func TestAProgramThatLeavesNoRoomForARun(t *testing.T) {
	h := alone(t, func(l *limits) { l.program, l.memory = 1<<20, l.line-beside-1<<20 })
	p := shipped("tracker", answers)
	for range 2 {
		_, err := h.Run(t.Context(), p, json.RawMessage(`{}`), newVendor())
		wantReason(t, err, Unloadable, "once it has loaded, and this node has 1 MiB for it beside one run")
	}
	h.limits.memory = memoryCap
	serves(t, h, "docs")
}

// A THREAD IT CANNOT HAVE IS MEMORY IT CANNOT HAVE, which the thread's stack is: whichever
// a process is refused first, its end is told as the same.
func TestAThreadRefusedIsMemoryRefused(t *testing.T) {
	said, err := exec.CommandContext(t.Context(), os.Args[0], "threads").CombinedOutput()
	if err == nil || !outOfMemory(string(said)) {
		t.Errorf("a process that is refused a thread ended with %v and said %.300s", err, said)
	}
}

// A COMPILE THAT TAKES TOO MUCH MEMORY ends alone. Fifteen bytes are enough for one: the
// runtime takes a program's word for how many functions it has, and makes room for them
// before it looks for the first.
func TestACompileThatTakesTooMuch(t *testing.T) {
	h := alone(t)
	p := shipped("tracker", module(section(3, u(1<<28))))
	wantReason(t, h.Prepare(t.Context(), p), Unloadable, "compiling it takes more than the 640 MiB a node has for that")
	serves(t, h, "docs")
}
