package main

import (
	"encoding/json"
	"errors"
	"io"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// waitRig is a run whose skills directory's lock another run holds as long as
// its file stands. A firing's wait for it is a moment, which may end its shell
// before that ran a line, so only what [waitRig.had] did is told by the shell.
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

// had is a firing that has the lock, let go of first, however long its shell takes.
func (r waitRig) had(t *testing.T) (handed []handedCheckout, said []string) {
	t.Helper()
	if err := os.Remove(r.lock()); err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	r.spec.lockWait = 0
	return r.fire(t)
}

// asked is what the last firing to ask told the lock's shell of the wait before
// it: how long in seconds, and for what.
func (r waitRig) asked(t *testing.T) (stood, of string) {
	t.Helper()
	lines := strings.Split(strings.TrimSpace(read(t, r.state+"-asked")), "\n")
	stood, of, _ = strings.Cut(lines[len(lines)-1], "|")
	return stood, of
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

// waited puts back the run's record of its wait: all of it, and how long its
// lock has stood so.
func (r waitRig) waited(t *testing.T, all, stood time.Duration) {
	t.Helper()
	w := readLockWait(r.state)
	if w.First.IsZero() {
		t.Fatal("no wait is recorded")
	}
	w.First, w.Since = w.First.Add(-all), w.Since.Add(-stood)
	raw, err := json.Marshal(w)
	if err != nil {
		t.Fatal(err)
	}
	writeAt(t, filepath.Join(r.state, lockWaitFile), string(raw))
}

// A CHECKOUT CLONED WHILE THE SKILLS' LOCK IS ANOTHER'S IS HANDED ITS INSTRUCTIONS
// AT ONCE, AND ITS SKILLS BY THE FIRING THAT HAS THE LOCK: each once, no firing
// saying it waits, and under the names they would have had, though another
// checkout of its tag was cloned meanwhile.
//
// Mutations, each red: hold its instructions back; hand them again with the skills;
// name the skills by the tag free as they land; forget what is owed; hand the
// skills at every firing after; say each wait.
func TestACheckoutsSkillsAloneWaitForTheirLock(t *testing.T) {
	t.Parallel()
	const skill = "---\nname: s\ndescription: S.\n---\n"
	r := newWaitRig(t, map[string]string{"plain/.git/": "", "plain/AGENTS.md": "PLAIN", "Repo/.git/": "", "Repo/AGENTS.md": "FIRST",
		"Repo/.codex/skills/s/SKILL.md": skill})
	writeAt(t, r.lock(), "another")
	hand := func(when string, fire func(*testing.T) ([]handedCheckout, []string), want ...string) {
		t.Helper()
		handed, said := fire(t)
		var got []string
		for _, h := range handed {
			one := h.name + ":" + strings.TrimSpace(h.text)
			for _, s := range h.skills {
				one += " " + s.name
			}
			got = append(got, one)
		}
		if !slices.Equal(got, want) || len(said) != 0 {
			t.Errorf("%s the firing handed %q and said %q, want %q handed in silence", when, got, said, want)
		}
	}
	hand("with the lock another's", r.fire, "Repo:FIRST", "plain:PLAIN")
	hand("with it another's still", r.fire)
	r.add(t, map[string]string{"repo/.git/": "", "repo/AGENTS.md": "SECOND", "repo/.codex/skills/s/SKILL.md": skill})
	hand("with it another's and a checkout cloned since", r.fire, "repo:SECOND")
	hand("with the lock free", r.had, "Repo: repo:s", "repo: repo-2:s")
	hand("with nothing owed", r.had)
	if _, err := os.Lstat(filepath.Join(r.state, lockWaitFile)); !os.IsNotExist(err) {
		t.Errorf("the wait's record is left once the lock was had (%v)", err)
	}
}

// A RUN'S FIRINGS WAIT FOR ONE LOCK TOGETHER: each tells the lock's shell how long
// the lock has stood with the same holder since the run first saw it so, a new
// holder counting from the start, so a killed run's is broken though no one firing
// waits as long.
//
// Mutations, each red: tell every firing it is the first; count a new holder's
// time from the first's.
func TestARunsFiringsWaitForOneLockTogether(t *testing.T) {
	t.Parallel()
	const step = 1000 // seconds, which no case takes itself
	for name, c := range map[string]struct {
		holders []string // as each firing before found them
		of      string
		steps   int
	}{
		"no firing waited":   {},
		"one holder":         {holders: []string{"one"}, of: "one", steps: 1},
		"one, found twice":   {holders: []string{"one", "one"}, of: "one", steps: 2},
		"another after that": {holders: []string{"one", "two"}, of: "two", steps: 1},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newWaitRig(t, map[string]string{"repo/.git/": "", "repo/AGENTS.md": "REPO",
				"repo/.codex/skills/s/SKILL.md": "---\nname: s\ndescription: S.\n---\n"})
			for _, holder := range c.holders {
				writeAt(t, r.lock(), holder)
				r.fire(t)
				r.waited(t, 0, step*time.Second)
			}
			if handed, said := r.had(t); len(handed) != 1 || len(said) != 0 {
				t.Fatalf("with the lock free the firing handed %v and said %q", handed, said)
			}
			stood, of := r.asked(t)
			if len(c.holders) == 0 {
				if stood != "" || of != "" {
					t.Errorf("the first firing told the lock's shell of a wait of %q for %q", stood, of)
				}
				return
			}
			if n, err := strconv.Atoi(stood); err != nil || of != c.of || n/step != c.steps {
				t.Errorf("the firing told the lock's shell of a wait of %q for %q, want %d and some for %q", stood, of, c.steps*step, c.of)
			}
		})
	}
}

// PAST A LAUNCH'S OWN WAIT A CHECKOUT GOES WITHOUT ITS SKILLS, said once, and the
// next one waits anew.
//
// Mutation: wait for good, and it goes red.
func TestACheckoutGoesWithoutItsSkillsPastTheRunsWait(t *testing.T) {
	t.Parallel()
	r := newWaitRig(t, map[string]string{"repo/.git/": "", "repo/AGENTS.md": "REPO",
		"repo/.codex/skills/s/SKILL.md": "---\nname: s\ndescription: S.\n---\n"})
	writeAt(t, r.lock(), "another")
	handed, said := r.fire(t)
	if len(handed) != 1 || !strings.Contains(handed[0].text, "REPO") || len(handed[0].skills) != 0 || len(said) != 0 {
		t.Fatalf("the first firing handed %v and said %q, want the checkout's instructions alone", handed, said)
	}
	r.waited(t, lockGiveUp, lockGiveUp)
	if handed, said = r.fire(t); len(handed) != 1 || handed[0].text != "" || len(handed[0].skills) != 0 {
		t.Fatalf("past the wait the firing handed %v, want nothing of it again", handed)
	}
	if len(said) != 1 || !strings.Contains(said[0], "is left out") || !strings.Contains(said[0], "another run kept the lock") {
		t.Errorf("it said %q, want its skill left out for the lock, once", said)
	}
	r.add(t, map[string]string{"next/.git/": "", "next/.codex/skills/n/SKILL.md": "---\nname: n\ndescription: N.\n---\n"})
	for i, want := range []int{1, 0} {
		if handed, said = r.fire(t); len(handed) != want || len(said) != 0 {
			t.Errorf("firing %d after another was cloned handed %v and said %q, want its skills to wait anew", i, handed, said)
		}
	}
}

// A WAIT DATED AFTER NOW STARTS AGAIN, the clock set back since: the checkout goes
// without its skills once the run waited as long from there, not an hour later.
//
// Mutation: go on with a wait dated after now, and it goes red.
func TestAWaitDatedAfterNowStartsAgain(t *testing.T) {
	t.Parallel()
	r := newWaitRig(t, map[string]string{"repo/.git/": "", "repo/AGENTS.md": "REPO",
		"repo/.codex/skills/s/SKILL.md": "---\nname: s\ndescription: S.\n---\n"})
	writeAt(t, r.lock(), "another")
	r.fire(t)
	r.waited(t, -time.Hour, -time.Hour)
	if handed, said := r.fire(t); len(handed) != 0 || len(said) != 0 {
		t.Fatalf("the firing after the clock was set back handed %v and said %q, want it to wait", handed, said)
	}
	r.waited(t, lockGiveUp, lockGiveUp)
	if handed, said := r.fire(t); len(handed) != 1 || len(said) != 1 {
		t.Errorf("past the wait from there the firing handed %v and said %q, want the checkout, its skill left out", handed, said)
	}
}
