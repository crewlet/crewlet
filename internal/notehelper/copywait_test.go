package main

import (
	"encoding/json"
	"errors"
	"io"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// waitRig is a run whose skills directory's lock another run holds as long as
// its file stands, and a firing's wait for it a moment.
type waitRig struct {
	repoRun
	spec checkoutSpec
}

func newWaitRig(t *testing.T, files map[string]string) waitRig {
	t.Helper()
	r := waitRig{repoRun: newRepoRun(t, files)}
	if err := errors.Join(os.MkdirAll(r.state, 0o700), os.MkdirAll(r.skills, 0o700)); err != nil {
		t.Fatal(err)
	}
	writeAt(t, filepath.Join(r.state, "handed"), "") // as the launch leaves it
	real, err := filepath.EvalSymlinks(r.skills)
	if err != nil {
		t.Fatal(err)
	}
	r.skills = real
	r.spec = codexSpec(r.skills)
	r.spec.Copied, r.spec.Share, r.spec.lockWait = "", standInShare(r.state), time.Millisecond
	asked := r.state + "-asked"
	r.spec.Share.Lock = `printf '%s|%s\n' "$3" "$4" >> '` + asked + `'; while [ -e "$1.lock" ]; do sleep 0.02; done; ` + r.spec.Share.Lock
	return r
}

func (r waitRig) lock() string { return r.skills + copyShared + ".lock" }

// asked is what each firing told the lock's shell of the wait before it, how
// long and for what.
func (r waitRig) asked(t *testing.T) []string {
	t.Helper()
	return strings.Split(strings.TrimSpace(read(t, r.state+"-asked")), "\n")
}

// fire is one firing: the checkouts it handed and what it said.
func (r waitRig) fire(t *testing.T) (handed []handedCheckout, said []string) {
	t.Helper()
	lines := &skips{stderr: io.Discard}
	firing := &firingBound{left: math.MaxInt, count: byteCount, unitBytes: 1, names: math.MaxInt, namesCap: true}
	handed, err := handCheckouts(t.Context(), r.state, r.work, nil, r.spec, firing, lines)
	if err != nil {
		t.Fatal(err)
	}
	return handed, lines.lines
}

// waited puts the run's record of its wait ago back by.
func (r waitRig) waited(t *testing.T, by time.Duration) {
	t.Helper()
	w := readLockWait(r.state)
	if w.First.IsZero() {
		t.Fatal("no wait is recorded")
	}
	w.First, w.Since = w.First.Add(-by), w.Since.Add(-by)
	raw, err := json.Marshal(w)
	if err != nil {
		t.Fatal(err)
	}
	writeAt(t, filepath.Join(r.state, lockWaitFile), string(raw))
}

// A CHECKOUT CLONED WHILE THE SKILLS' LOCK IS ANOTHER'S WAITS WHOLE FOR THE FIRING
// THAT HAS IT: neither its instructions nor its skills are handed before, it is
// not claimed, and no firing says so, while one with no skills is handed at once;
// the firing that has the lock hands both.
//
// Mutations, each red: claim before the lock is had; hand the instructions of one
// that waits; say each wait; hold every checkout back.
func TestACheckoutWaitsWholeForTheSkillsLock(t *testing.T) {
	t.Parallel()
	r := newWaitRig(t, map[string]string{"plain/.git/": "", "plain/AGENTS.md": "PLAIN", "repo/.git/": "", "repo/AGENTS.md": "REPO",
		"repo/.codex/skills/s/SKILL.md": "---\nname: s\ndescription: S.\n---\n"})
	writeAt(t, r.lock(), "another")
	names := func(handed []handedCheckout) (names []string) {
		for _, h := range handed {
			names = append(names, h.name)
		}
		return names
	}
	for i, want := range [][]string{{"plain"}, nil, nil} {
		handed, said := r.fire(t)
		if got := names(handed); !slices.Equal(got, want) || len(said) != 0 {
			t.Errorf("firing %d handed %q and said %q, want %q handed in silence", i, got, said, want)
		}
	}
	if got := read(t, filepath.Join(r.state, "handed")); strings.Contains(got, "repo") {
		t.Errorf("the checkout that waits is claimed: %q", got)
	}
	if err := os.Remove(r.lock()); err != nil {
		t.Fatal(err)
	}
	handed, said := r.fire(t)
	if !slices.Equal(names(handed), []string{"repo"}) || len(said) != 0 {
		t.Fatalf("with the lock free the firing handed %q and said %q", names(handed), said)
	}
	if !strings.Contains(handed[0].text, "REPO") || len(handed[0].skills) != 1 || handed[0].skills[0].name != "repo:s" {
		t.Errorf("the checkout is handed with %q and the skills %v, want both", handed[0].text, handed[0].skills)
	}
	if _, err := os.Lstat(filepath.Join(r.state, lockWaitFile)); !os.IsNotExist(err) {
		t.Errorf("the wait's record is left once the lock was had (%v)", err)
	}
}

// A RUN'S FIRINGS WAIT FOR ONE LOCK TOGETHER: each tells the lock's shell how long
// the lock has stood with the same holder since the run first saw it so, a new
// holder counting from the start, so a killed run's is broken though no one firing
// waits as long; and past a launch's own wait the checkout goes without its
// skills, said once, and the next one waits anew.
//
// Mutations, each red: tell every firing it is the first; count a new holder's
// time from the first's; wait for good; give up at once.
func TestARunsFiringsWaitForOneLockTogether(t *testing.T) {
	t.Parallel()
	r := newWaitRig(t, map[string]string{"repo/.git/": "", "repo/AGENTS.md": "REPO",
		"repo/.codex/skills/s/SKILL.md": "---\nname: s\ndescription: S.\n---\n"})
	const by = 20 * time.Second
	writeAt(t, r.lock(), "one")
	r.fire(t)
	r.waited(t, by)
	r.fire(t)
	writeAt(t, r.lock(), "two")
	r.fire(t)
	r.waited(t, by)
	r.fire(t)
	asked := r.asked(t)
	within := func(line, holder string) bool { // the case's own seconds may add to it
		stood, of, _ := strings.Cut(line, "|")
		return of == holder && len(stood) == 2 && stood[0] == '2'
	}
	if len(asked) != 4 || asked[0] != "|" || !within(asked[1], "one") || !within(asked[2], "one") || !within(asked[3], "two") {
		t.Fatalf("the firings told the lock's shell %q, want the time of the holder each run saw last", asked)
	}
	r.waited(t, by)
	handed, said := r.fire(t)
	if len(handed) != 1 || !strings.Contains(handed[0].text, "REPO") || len(handed[0].skills) != 0 {
		t.Fatalf("past the wait the firing handed %v, want the checkout's instructions", handed)
	}
	if len(said) != 1 || !strings.Contains(said[0], "is left out") || !strings.Contains(said[0], "another run kept the lock") {
		t.Errorf("it said %q, want its skill left out for the lock, once", said)
	}
	r.add(t, map[string]string{"next/.git/": "", "next/.codex/skills/n/SKILL.md": "---\nname: n\ndescription: N.\n---\n"})
	if handed, said = r.fire(t); len(handed) != 0 || len(said) != 0 {
		t.Errorf("a checkout cloned after it was handed %v and said %q, want it to wait anew", handed, said)
	}
}
