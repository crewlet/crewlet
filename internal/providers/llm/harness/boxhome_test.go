package harness

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/hostbox"
)

// boxHome is the checkout of one run in a box.
func boxHome(t *testing.T, ws *Workspace, entry string, store loginStore) *Checkout {
	t.Helper()
	c, err := ws.AcquireForBox(t.Context(), entry, "call", store)
	if err != nil {
		t.Fatalf("AcquireForBox: %v", err)
	}
	return c
}

func released(t *testing.T, c *Checkout) {
	t.Helper()
	if err := c.Release(t.Context()); err != nil {
		t.Fatalf("Release: %v", err)
	}
}

// A HOME FOR A BOX IS ONE RUN'S, AND THEN ANOTHER'S: two at once have one each, each with the
// shared login, the next takes the first that is free, and what a box renewed is the login
// that every other run begins with.
//
// Mutation: hand a home out twice, or make one for every run.
func TestABoxsHomeIsOneRunsAndThenAnothers(t *testing.T) {
	t.Parallel()
	ws := newWorkspace(t)
	writeCreds(t, &Provider{ws: ws}, `{"token":"R0"}`)
	first, second := boxHome(t, ws, "", nil), boxHome(t, ws, "", nil)
	if first.Home != filepath.Join(ws.root, "boxes", "0", "home") || second.Home != filepath.Join(ws.root, "boxes", "1", "home") {
		t.Fatalf("two runs at once have %s and %s", first.Home, second.Home)
	}
	for _, c := range []*Checkout{first, second} {
		if got, err := os.ReadFile(filepath.Join(c.Home, ".fake", "creds.json")); err != nil || string(got) != `{"token":"R0"}` {
			t.Errorf("%s begins with the login %s, %v", c.Home, got, err)
		}
	}
	refreshFile(t, first, `{"token":"R1"}`)
	released(t, first)
	if got := readCreds(t, &Provider{ws: ws}); got != `{"token":"R1"}` {
		t.Errorf("the shared login is %s after a box renewed it", got)
	}
	third := boxHome(t, ws, "", nil)
	if third.Home != first.Home {
		t.Errorf("the next run has %s, want the home that is free", third.Home)
	}
	if got, err := os.ReadFile(filepath.Join(third.Home, ".fake", "creds.json")); err != nil || string(got) != `{"token":"R1"}` {
		t.Errorf("it begins with the login %s, %v", got, err)
	}
	released(t, third)
	released(t, second)
	if entries, err := os.ReadDir(filepath.Join(ws.root, "boxes")); err != nil || len(entries) != 2 {
		t.Errorf("three runs, two of them at once, left %d homes, %v", len(entries), err)
	}
}

// ONE THAT ANOTHER ENGINE'S RUN IS IN IS PASSED OVER, not waited for: a home is as good as
// another here, and somebody waits for the answer.
//
// Mutation: wait for its lock as a seat's first call does.
func TestABoxsHomeInUseIsPassedOver(t *testing.T) {
	t.Parallel()
	for _, one := range []struct{ entry, homes string }{{"", "boxes"}, {"seat-llm", filepath.Join("key-boxes", "seat-llm")}} {
		ws := newWorkspace(t)
		zero := filepath.Join(ws.root, one.homes, "0")
		if one.entry != "" {
			zero = filepath.Join(ws.root, "key-boxes", seatSlug(one.entry), "0")
		}
		if err := os.MkdirAll(zero, 0o700); err != nil {
			t.Fatal(err)
		}
		release, err := hostbox.LockFile(t.Context(), filepath.Join(zero, seatLockFile), 0, "the test")
		if err != nil {
			t.Fatal(err)
		}
		c := boxHome(t, ws, one.entry, nil)
		if want := filepath.Join(filepath.Dir(zero), "1", "home"); c.Home != want {
			t.Errorf("beside another engine's run it has %s, want %s", c.Home, want)
		}
		released(t, c)
		release()
	}
}

// A LOGIN THAT COULD NOT BE CARRIED OUT KEEPS ITS HOME, for a sweep to try again, and the next
// run has another; once it can be, the next run of any kind carries it out.
//
// Mutation: refuse the run for it, or seed that home anew.
func TestABoxsHomeWithAKeptLoginIsPassedOver(t *testing.T) {
	t.Parallel()
	ws := storeWorkspace(t)
	writeLogin(t, ws, `{"token":"R0"}`, `[{"id":"c","refresh":"R0"}]`)
	zero := filepath.Join(ws.root, "boxes", "0")
	store := &routedStore{fail: filepath.Join(zero, "home")}
	c := boxHome(t, ws, "", store)
	if err := c.Release(t.Context()); err == nil {
		t.Fatal("a login that could not be exported was carried out")
	}
	for range 2 {
		next := boxHome(t, ws, "", store)
		if next.Home != filepath.Join(ws.root, "boxes", "1", "home") {
			t.Errorf("the next run has %s, want another home than the one that is kept", next.Home)
		}
		released(t, next)
	}
	if _, err := os.Stat(filepath.Join(zero, generationFile)); err != nil {
		t.Errorf("the kept home has lost its record: %v", err)
	}

	store.failing("")
	ws.mu.Lock()
	r := ws.retries["boxes/0"]
	r.next = time.Now().Add(-time.Second)
	ws.retries["boxes/0"] = r
	ws.mu.Unlock()
	seat, err := ws.Acquire(t.Context(), "dev", "call", store)
	if err != nil {
		t.Fatal(err)
	}
	released(t, seat)
	if _, err := os.Stat(filepath.Join(zero, generationFile)); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("a seat's call did not carry the box's login out: %v", err)
	}
}

// AN ENTRY'S KEY SIGNS NO OTHER ENTRY IN: its boxes have homes of its own, which begin with no
// login, and what a harness wrote its key down in goes with the run.
func TestAKeysBoxHomeHoldsNoLogin(t *testing.T) {
	t.Parallel()
	ws := newWorkspace(t)
	writeCreds(t, &Provider{ws: ws}, `{"token":"R0"}`)
	mine, yours := boxHome(t, ws, "mine", nil), boxHome(t, ws, "yours", nil)
	for entry, home := range map[string]string{"mine": mine.Home, "yours": yours.Home} {
		if want := filepath.Join(ws.root, "key-boxes", seatSlug(entry), "0", "home"); home != want {
			t.Errorf("the box of the entry %s has %s, want %s", entry, home, want)
		}
	}
	login := filepath.Join(mine.Home, ".fake", "creds.json")
	if _, err := os.Stat(login); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("a key's home begins with a login: %v", err)
	}
	writeFile(t, login, `{"token":"the key"}`)
	released(t, mine)
	if _, err := os.Stat(login); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("what the key was written down in is still there: %v", err)
	}
	released(t, yours)
	if got := readCreds(t, &Provider{ws: ws}); got != `{"token":"R0"}` {
		t.Errorf("the shared login is %s", got)
	}
}

// NO HOME IS MADE WITHOUT AN END: with as many in use as a workspace makes, the next run is
// refused and says so.
func TestBoxHomesHaveAnEnd(t *testing.T) {
	t.Parallel()
	ws := newWorkspace(t)
	for range mostBoxHomes {
		c := boxHome(t, ws, "", nil)
		t.Cleanup(func() { _ = c.Release(t.Context()) })
	}
	if _, err := ws.AcquireForBox(t.Context(), "", "call", nil); err == nil || !strings.Contains(err.Error(), "none of the 64 homes for boxes") {
		t.Errorf("one more is answered %v", err)
	}
}
