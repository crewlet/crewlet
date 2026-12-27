package stacks_test

import (
	"context"
	"runtime/pprof"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/panics"
	"github.com/crewlet/crewlet/internal/stacks"
)

const here = panics.ModulePrefix + "internal/stacks_test."

// WHAT THIS TOOLCHAIN PRINTS IS READ: a goroutine's state in the runtime's own word, whatever its labels hold, and the
// functions that it is in.
//
// Mutations: take the state up to the header's last bracket; keep a function's arguments; forget who called.
func TestTheStacksThisToolchainPrintsAreRead(t *testing.T) {
	t.Parallel()
	var held sync.Mutex
	held.Lock()
	var done sync.WaitGroup
	done.Go(func() {
		pprof.Do(t.Context(), pprof.Labels("a label", "it's [idle, 9 minutes]: so"), func(context.Context) { waitsFor(&held, "secret") })
	})
	defer done.Wait()
	defer held.Unlock()
	var found stacks.Stack
	for found.State != "sync.Mutex.Lock" { // It gets there: nothing else keeps it.
		all := stacks.Read(string(stacks.Every()))
		if at := slices.IndexFunc(all, func(s stacks.Stack) bool { return slices.Contains(s.Functions, here+"waitsFor") }); at >= 0 {
			found = all[at]
		}
		if t.Context().Err() != nil {
			t.Fatalf("the last that was read of it is %+v", found)
		}
	}
	at := slices.Index(found.Functions, here+"waitsFor")
	if at < 1 || !strings.HasPrefix(found.Functions[at-1], "sync.(*Mutex).Lock") || found.Waited != 0 || found.System {
		t.Errorf("a goroutine that waits for a lock is read as %+v", found)
	}
	if last := found.Functions[len(found.Functions)-1]; !strings.HasPrefix(last, "sync.(*WaitGroup).Go") {
		t.Errorf("it was started in %q", last)
	}
	if len(found.Module) == 0 || found.Module[0].Function != here+"waitsFor" || found.Module[0].Line < 1 ||
		!strings.HasSuffix(found.Module[0].File, "stacks_test.go") {
		t.Errorf("of the module's own frames are read %+v", found.Module)
	}
}

//go:noinline
func waitsFor(held *sync.Mutex, _ string) {
	held.Lock()
	defer held.Unlock()
}

// A HEADER IS READ IN EVERY FORM that the runtime has for one, and a frame's arguments never are.
//
// Mutations: take what the collector does for the state; read the thread's note as how long; count a frame past the end
// of a stack.
func TestEveryFormOfAStackIsRead(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		text string
		want stacks.Stack
	}{
		"a crash's":              {"goroutine 7 gp=0xc000 m=3 mp=0xc001 [running, locked to thread]:", stacks.Stack{State: "running"}},
		"beside the collector":   {"goroutine 7 [running (scan)]:", stacks.Stack{State: "running"}},
		"for a while":            {"goroutine 7 [chan receive (nil chan), 12 minutes, locked to thread]:", stacks.Stack{State: "chan receive (nil chan)", Waited: 12 * time.Minute}},
		"with labels":            {"goroutine 7 [select, 3 minutes] {seat: a], 40 minutes}:", stacks.Stack{State: "select", Waited: 3 * time.Minute}},
		"the system's":           {"runtime stack:", stacks.Stack{System: true}},
		"in a method":            {"goroutine 7 [select]:\na/b.(*T).f(0x1, {0xc0, 0x5})\n\t/b.go:3 +0x1", stacks.Stack{State: "select", Functions: []string{"a/b.(*T).f"}}},
		"in one of any type":     {"goroutine 7 [select]:\na/b.(*T[...]).f(...)\n\t/b.go:3", stacks.Stack{State: "select", Functions: []string{"a/b.(*T[...]).f"}}},
		"started by another":     {"goroutine 7 [select]:\na.f()\n\t/a.go:3 +0x1\ncreated by a.g in goroutine 1\n\t/a.go:9\na.h()", stacks.Stack{State: "select", Functions: []string{"a.f"}}},
		"cut by the runtime":     {"goroutine 7 [select]:\na.f()\n\t/a.go:3 +0x1\n...12 frames elided...\na.g()", stacks.Stack{State: "select", Functions: []string{"a.f", "a.g"}}},
		"where nothing is shown": {"goroutine 7 [runnable]:\n\tgoroutine running on other thread; stack unavailable", stacks.Stack{State: "runnable"}},
	} {
		got := stacks.Read("some words before\n\n" + c.text + "\n\nand after()\n")
		if len(got) != 1 || got[0].System != c.want.System || got[0].State != c.want.State || got[0].Waited != c.want.Waited ||
			!slices.Equal(got[0].Functions, c.want.Functions) || got[0].Module != nil {
			t.Errorf("%s: read as %+v, want %+v", name, got, c.want)
		}
	}
}
