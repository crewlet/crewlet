//go:build unix

package sandbox

import (
	"context"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/hostbox"
	"github.com/crewlet/crewlet/internal/providers/llm/harness/harnessprofile"
)

// These cases hold a login a run refreshed to outliving its box where the shared directory
// did not take it as the box ended (local_logins.go).

// spentLogin is a shared login, a backend and the spec of a box signed in by it.
type spentLogin struct {
	t     *testing.T
	dir   string
	files map[string]string
	local *Local
}

func newSpentLogin(t *testing.T) *spentLogin {
	t.Helper()
	dir, files := twoFileBox(t)
	putLogin(t, dir, signedIn("seed"))
	return &spentLogin{t: t, dir: dir, files: files, local: newDirect(t)}
}

// ran is a box whose run refreshed both files to login.
func (s *spentLogin) ran(login map[string]string) Sandbox {
	s.t.Helper()
	box, err := s.local.Create(s.t.Context(), Spec{TurnID: "t-1", CredentialFiles: s.files, CredentialRules: s.rules()})
	if err != nil {
		s.t.Fatalf("Create: %v", err)
	}
	for name, body := range login {
		writeFile(s.t, filepath.Join(s.home(box), ".fake", name), body)
	}
	return box
}

// home is a box's home on this host.
func (s *spentLogin) home(box Sandbox) string { return s.local.layoutOf(box.ID()).home() }

// rules is testRules, with a time the file says it was refreshed at.
func (s *spentLogin) rules() map[string]harnessprofile.FileRule {
	rules := testRules(s.files)
	for rel, rule := range rules {
		rule.RefreshKeys = append(rule.RefreshKeys, "last_refresh")
		rules[rel] = rule
	}
	return rules
}

// refusing makes the shared login take no write until the answered func is called: something
// lies where a write's journal goes, beside the login's directory.
func (s *spentLogin) refusing() (taking func()) {
	s.t.Helper()
	inTheWay := hostbox.CredentialJournal(s.dir)
	if err := os.Mkdir(inTheWay, 0o700); err != nil {
		s.t.Fatal(err)
	}
	return func() {
		if err := os.Remove(inTheWay); err != nil {
			s.t.Error(err)
		}
	}
}

// waiting is each box whose login waits, by its id.
func (s *spentLogin) waiting() []string { return apartIn(filepath.Join(s.local.root, loginsDir)) }

// holds fails the test where the shared login is not want.
func (s *spentLogin) holds(when string, want map[string]string) {
	s.t.Helper()
	if got := sharedNow(s.t, s.dir); !maps.Equal(got, want) {
		s.t.Errorf("%s the shared login is %v, want %v", when, got, want)
	}
}

// A LOGIN THAT COULD NOT BE WRITTEN BACK IS WRITTEN BACK LATER, whichever way its box ended and
// whatever refused it, and the box itself is over: nothing of it stands in boxes/, and what
// waits is the login's files and their record.
//
// Mutations: remove the box with its login, and the shared one stays the spent seed; answer
// the box's end with an error, and its run's record stays open; keep the home.
func TestALoginThatCouldNotBeWrittenBackOutlivesItsBox(t *testing.T) {
	t.Parallel()
	closed := func(t *testing.T, _ *spentLogin, box Sandbox) error { return box.Close(t.Context()) }
	killed := func(t *testing.T, s *spentLogin, box Sandbox) error { return s.local.Kill(t.Context(), box.ID()) }
	const container = ", a container"
	ends := map[string]func(t *testing.T, s *spentLogin, box Sandbox) error{
		"closed": closed, "killed": killed, "closed" + container: closed, "killed" + container: killed,
		"refused its keep, and killed": func(t *testing.T, s *spentLogin, box Sandbox) error {
			if _, err := s.local.KeepBox(t.Context(), box.ID(), nil); err == nil {
				t.Error("a box whose login could not be written back was kept")
			}
			return s.local.Kill(t.Context(), box.ID())
		},
		"an orphan": func(t *testing.T, s *spentLogin, box Sandbox) error {
			layout := s.local.layoutOf(box.ID())
			if err := os.Remove(layout.runFile()); err != nil {
				return err
			}
			old := time.Now().Add(-48 * time.Hour)
			if err := os.Chtimes(layout.aliveFile(), old, old); err != nil {
				return err
			}
			s.local.reapOrphans(t.Context(), time.Hour)
			return nil
		},
	}
	refusals := map[string]func(t *testing.T, s *spentLogin) (over func()){
		"a directory that takes no write": func(_ *testing.T, s *spentLogin) func() { return s.refusing() },
		"a lock held past its wait": func(t *testing.T, s *spentLogin) func() {
			unlock, err := hostbox.LockCredentials(t.Context(), s.dir)
			if err != nil {
				t.Fatal(err)
			}
			return unlock
		},
	}
	for how, end := range ends {
		for why, refuse := range refusals {
			t.Run(how+", "+why, func(t *testing.T) {
				t.Parallel()
				s := newSpentLogin(t)
				if strings.HasSuffix(how, container) {
					s.local = containerLocal(t)
				}
				box := s.ran(signedIn("refreshed"))
				if err := writeRecord(s.local.layoutOf(box.ID()), setupRecord, []byte("k")); err != nil {
					t.Fatal(err)
				}
				writeFile(t, filepath.Join(s.home(box), WorkspaceSubdir, "checkout"), "large")
				over := refuse(t, s)
				if err := end(t, s, box); err != nil {
					t.Errorf("the box's end: %v, want it over", err)
				}
				if left, err := os.ReadDir(filepath.Join(s.local.root, "boxes")); err != nil || len(left) != 0 {
					t.Errorf("boxes/ holds %v (%v) after the box ended, want nothing", left, err)
				}
				kept := filepath.Join(s.local.root, loginsDir, box.ID())
				var names []string
				_ = filepath.WalkDir(kept, func(path string, d os.DirEntry, _ error) error {
					if d != nil && !d.IsDir() {
						names = append(names, strings.TrimPrefix(path, kept+"/records/"))
					}
					return nil
				})
				if got := strings.Join(names, " "); got != "credentials.json login.0 login.1" {
					t.Errorf("what is kept of the box is %q, want its login and the record of it", got)
				}
				s.local.RetryLogins(t.Context()) // refused still
				if got := s.waiting(); len(got) != 1 {
					t.Fatalf("after a try that was refused, %v wait, want the one", got)
				}
				over()
				s.holds("before a try", signedIn("seed"))
				s.ran(nil) // the next box is given what the write-back left
				s.holds("once a box was made", signedIn("refreshed"))
				if got := s.waiting(); len(got) != 0 {
					t.Errorf("%v wait still, want none", got)
				}
			})
		}
	}
}

// A LOGIN SIGNED IN TO AGAIN, OR OUT OF, WINS over the refresh that waits, which is let go.
//
// Mutation: write what waits over whatever is there.
func TestALoginThatWaitsYieldsToANewerOne(t *testing.T) {
	t.Parallel()
	for name, now := range map[string]map[string]string{"signed in again": signedIn("person"), "signed out": {}} {
		s := newSpentLogin(t)
		box := s.ran(signedIn("refreshed"))
		over := s.refusing()
		if err := box.Close(t.Context()); err != nil {
			t.Fatal(err)
		}
		over()
		for file := range signedIn("") {
			if err := os.Remove(filepath.Join(s.dir, file)); err != nil {
				t.Fatal(err)
			}
		}
		putLogin(t, s.dir, now)
		s.local.RetryLogins(t.Context())
		s.holds(name+",", now)
		if got := s.waiting(); len(got) != 0 {
			t.Errorf("%s: %v wait still, want the refresh let go", name, got)
		}
	}
}

// OF TWO BOXES' REFRESHES OF ONE LOGIN THE NEWEST IS WRITTEN BACK, as the files say, else as
// they were last written, and whichever box ended first.
//
// Mutations: in the order of their ids; the box that ends while another's waits tries its
// own at once.
func TestTheNewestOfTwoRefreshesThatWaitIsWrittenBack(t *testing.T) {
	t.Parallel()
	said := func(who, at string) map[string]string {
		return map[string]string{"auth.json": fmt.Sprintf(`{"token":%q,"last_refresh":%q}`, who, at), "config.toml": `provider = "seed"`}
	}
	early, late := said("early", "2026-12-20T10:00:00Z"), said("late", "2026-12-20T11:00:00Z")
	for name, tc := range map[string]struct {
		first, second map[string]string // by when their boxes end
		aged          int               // the box whose files were written an hour ago
		want          string
		// taken says that the directory takes writes again before the second ends.
		taken bool
	}{
		"the later said, written earlier, ended first":  {late, early, 0, "late", false},
		"the later said, written earlier, ended second": {early, late, 1, "late", false},
		"nothing said, the last written ended first":    {signedIn("a"), signedIn("b"), 1, "a", false},
		"nothing said, the last written ended second":   {signedIn("a"), signedIn("b"), 0, "b", false},
		"the second ends once writes are taken":         {late, early, 0, "late", true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := newSpentLogin(t)
			boxes := []Sandbox{s.ran(tc.first), s.ran(tc.second)}
			hourAgo := time.Now().Add(-time.Hour)
			for file := range signedIn("") {
				if err := os.Chtimes(filepath.Join(s.home(boxes[tc.aged]), ".fake", file), hourAgo, hourAgo); err != nil {
					t.Fatal(err)
				}
			}
			over := s.refusing()
			for i, box := range boxes {
				if i == 1 && tc.taken {
					over()
				}
				if err := box.Close(t.Context()); err != nil {
					t.Fatal(err)
				}
			}
			if !tc.taken {
				over()
			}
			s.local.RetryLogins(t.Context())
			if got := sharedNow(t, s.dir)["auth.json"]; !strings.Contains(got, `"token":"`+tc.want+`"`) {
				t.Errorf("the shared login is %s, want %s's", got, tc.want)
			}
			if got := s.waiting(); len(got) != 0 {
				t.Errorf("%v wait still, want both settled", got)
			}
		})
	}
}

// NO OLDER REFRESH PASSES THE NEWEST that the shared login does not take: written back, it would
// stand for the newer sign-in at the next try. Here the newest box's login has a file more, and
// something that is no file lies at its place in the shared directory.
//
// Mutation: go on to the next box whatever refused one.
func TestAnOlderRefreshNeverPassesTheNewestThatIsStuck(t *testing.T) {
	t.Parallel()
	s := newSpentLogin(t)
	older := s.ran(signedIn("older"))
	s.files[".fake/extra.json"] = filepath.Join(s.dir, "extra.json")
	newest := s.ran(signedIn("newest"))
	hourAgo := time.Now().Add(-time.Hour)
	for file := range signedIn("") {
		if err := os.Chtimes(filepath.Join(s.home(older), ".fake", file), hourAgo, hourAgo); err != nil {
			t.Fatal(err)
		}
	}
	over := s.refusing()
	for _, box := range []Sandbox{older, newest} {
		if err := box.Close(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	over()
	if err := os.Mkdir(filepath.Join(s.dir, "extra.json"), 0o700); err != nil {
		t.Fatal(err)
	}
	s.local.RetryLogins(t.Context())
	s.holds("while the newest is stuck,", signedIn("seed"))
	if err := os.Remove(filepath.Join(s.dir, "extra.json")); err != nil {
		t.Fatal(err)
	}
	s.local.RetryLogins(t.Context())
	s.holds("once it is not,", signedIn("newest"))
}

// A COPY THAT DOES NOT READ HOLDS UP NO OTHER box's refresh of the login, and waits itself.
//
// Mutation: take what is wrong with one box's copy for the shared login's.
func TestACopyThatDoesNotReadHoldsUpNoOther(t *testing.T) {
	t.Parallel()
	s := newSpentLogin(t)
	refreshed, unread := s.ran(signedIn("refreshed")), s.ran(nil)
	at := filepath.Join(s.home(unread), ".fake", "auth.json")
	if err := os.Remove(at); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(at, 0o700); err != nil {
		t.Fatal(err)
	}
	later := time.Now().Add(time.Minute)
	if err := os.Chtimes(at, later, later); err != nil {
		t.Fatal(err)
	}
	over := s.refusing()
	for _, box := range []Sandbox{refreshed, unread} {
		if err := box.Close(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	over()
	s.local.RetryLogins(t.Context())
	s.holds("beside a copy that does not read,", signedIn("refreshed"))
	if got := s.waiting(); len(got) != 1 || got[0] != unread.ID() {
		t.Errorf("%v wait, want the unread copy's box %s alone", got, unread.ID())
	}
}

// A RELAUNCH THAT CONTINUES IN ITS BOX IS SIGNED IN BY THE REFRESH THAT WAITED, not by the
// spent login its box was made with.
//
// Mutation: try what waits as a box is made alone.
func TestARelaunchIsGivenTheLoginThatWaited(t *testing.T) {
	t.Parallel()
	s := newSpentLogin(t)
	ended, lives := s.ran(signedIn("refreshed")), s.ran(nil)
	over := s.refusing()
	if err := ended.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	over()
	if _, err := lives.(loginHolder).HoldLogin(t.Context(), s.files, s.rules(), s.rules(), false); err != nil {
		t.Fatalf("HoldLogin: %v", err)
	}
	if got, want := boxHolds(t, lives), signedIn("refreshed"); !maps.Equal(got, want) {
		t.Errorf("the box continued in holds %v, want %v", got, want)
	}
}

// ENDED AT ANY STEP, A BOX'S LOGIN IS WRITTEN BACK AND THE BOX REMOVED by what comes next: the
// kill of a box still in boxes/, else a pass. Its login is reached through the links it was
// put through, one naming the home whole among them.
//
// Mutations: name the home by where it lies now, and the linked login is out of it; remove
// the home before the files are moved.
func TestABoxCutShortAsItsLoginIsKeptLosesNothing(t *testing.T) {
	t.Parallel()
	for _, linked := range []bool{false, true} {
		for _, step := range []string{loginKeptApart, loginMovedApart} {
			t.Run(fmt.Sprintf("%s, linked %v", step, linked), func(t *testing.T) {
				t.Parallel()
				s := newSpentLogin(t)
				box := s.ran(signedIn("refreshed"))
				if linked {
					held := filepath.Join(s.home(box), ".fake")
					if err := os.Rename(held, filepath.Join(s.home(box), "dotfiles")); err != nil {
						t.Fatal(err)
					}
					if err := os.Symlink(filepath.Join(s.home(box), "dotfiles"), held); err != nil {
						t.Fatal(err)
					}
				}
				over := s.refusing()
				s.local.loginStep = func(at string) {
					if at == step {
						panic(endedHere{})
					}
				}
				func() {
					defer func() {
						if _, cut := recover().(endedHere); !cut {
							t.Errorf("the box's end never came to %q", step)
						}
					}()
					_ = s.local.Kill(t.Context(), box.ID())
				}()
				s.local.loginStep = nil
				over()
				if err := s.local.Kill(t.Context(), box.ID()); err != nil {
					t.Errorf("the box killed again: %v", err)
				}
				s.local.RetryLogins(t.Context())
				s.holds("after the next pass", signedIn("refreshed"))
				left, _ := os.ReadDir(filepath.Join(s.local.root, "boxes"))
				if got := s.waiting(); len(got)+len(left) != 0 {
					t.Errorf("%v wait and boxes/ holds %v, want nothing", got, left)
				}
			})
		}
	}
}

// endedHere is what a step panics with where a case ends the process there.
type endedHere struct{}

// A LOGIN THAT NEVER GOES BACK IS GIVEN UP after a week, not before, and both that and its
// first failure are said, once each, naming the directory and never what a file holds.
//
// Not parallel: it captures the process-wide logger ([captureLogs]).
//
// Mutations: count from the box's making; say each try that fails.
func TestALoginThatWaitsAWeekIsGivenUp(t *testing.T) {
	s := newSpentLogin(t)
	logs := captureLogs(t)
	box := s.ran(signedIn("refreshed"))
	old := time.Now().Add(-30 * 24 * time.Hour)
	if err := os.Chtimes(s.local.layoutOf(box.ID()).credentialsFile(), old, old); err != nil {
		t.Fatal(err)
	}
	over := s.refusing()
	if err := box.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	record := filepath.Join(s.local.root, loginsDir, box.ID(), "records", credentialsRecord)
	for _, tc := range []struct {
		age  time.Duration
		left int
	}{{0, 1}, {loginsApartMax - time.Hour, 1}, {loginsApartMax + time.Hour, 0}} {
		if since := time.Now().Add(-tc.age); tc.age > 0 { // else as its box's end left it
			if err := os.Chtimes(record, since, since); err != nil {
				t.Fatal(err)
			}
		}
		s.local.RetryLogins(t.Context())
		if got := s.waiting(); len(got) != tc.left {
			t.Errorf("%s after its box %v wait, want %d", tc.age, got, tc.left)
		}
	}
	said := logs.String()
	for _, event := range []string{"local_sandbox_credential_writeback_failed", "local_sandbox_credential_abandoned"} {
		if n := strings.Count(said, event); n != 1 {
			t.Errorf("%s was said %d times, want once:\n%s", event, n, said)
		}
	}
	if !strings.Contains(said, s.dir) || strings.Contains(said, "refreshed\"") {
		t.Errorf("the log names %s and no token, want:\n%s", s.dir, said)
	}
	over()
	s.holds("given up,", signedIn("seed"))
}

// A HOME THAT CANNOT BE REMOVED TAKES NO LOGIN WITH IT: the login's files lie beside their
// record before a removal is tried, the box is over, and what stays of it is said once.
//
// Not parallel: it captures the process-wide logger ([captureLogs]).
//
// Mutations: remove the home before the files are moved; take a home left for a login unkept.
func TestAHomeThatCannotBeRemovedTakesNoLoginWithIt(t *testing.T) {
	if os.Geteuid() == 0 {
		return // root is refused nothing in a directory
	}
	s := newSpentLogin(t)
	logs := captureLogs(t)
	box := s.ran(signedIn("refreshed"))
	apart := s.local.layoutOf(box.ID()).apart()
	t.Cleanup(func() { _ = setDirMode(apart.root, 0o700) })
	safe := false
	box.(*directBox).layout.loginStep = func(at string) {
		switch at {
		case loginKeptApart: // from here on nothing directly in it can be moved or removed
			if err := setDirMode(apart.root, 0o500); err != nil {
				t.Error(err)
			}
		case loginMovedApart:
			safe = true
			if _, err := os.Lstat(apart.home()); err != nil {
				t.Errorf("the home went before the login was safe: %v", err)
			}
			held := map[string]bool{}
			for i := range len(s.files) {
				body, err := os.ReadFile(filepath.Join(apart.records(), apartName(i)))
				if err != nil {
					t.Error(err)
				}
				held[string(body)] = true
			}
			for file, body := range signedIn("refreshed") {
				if !held[body] {
					t.Errorf("%s does not lie beside its record before the home's removal", file)
				}
			}
		}
	}
	over := s.refusing()
	if err := box.Close(t.Context()); err != nil {
		t.Errorf("Close = %v, want a box that is over", err)
	}
	if n := strings.Count(logs.String(), "local_sandbox_credential_home_left"); !safe || n != 1 {
		t.Errorf("the login was moved: %v, and the home left said %d times; want true and once", safe, n)
	}
	if err := setDirMode(apart.root, 0o700); err != nil {
		t.Fatal(err)
	}
	over()
	s.local.RetryLogins(t.Context())
	s.holds("after the next pass", signedIn("refreshed"))
	if got := s.waiting(); len(got) != 0 {
		t.Errorf("%v wait still, want nothing", got)
	}
}

// WHAT STAYS OF A BOX WHOSE LOGIN WAITS NO MORE IS THE ORPHAN REAPER'S, back in boxes/ without
// its records: a pass would try it, and say so, for as long as the files stay. The box here
// kept its home, one file of its login being linked out of it.
//
// Mutation: remove it where it waited.
func TestAHomeLeftBesideALoginGoesBackToTheReaper(t *testing.T) {
	t.Parallel()
	s := newSpentLogin(t)
	box := s.ran(signedIn("refreshed"))
	layout, linked := s.local.layoutOf(box.ID()), filepath.Join(s.home(box), ".fake", "auth.json")
	if err := os.Remove(linked); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(t.TempDir(), "auth.json"), linked); err != nil {
		t.Fatal(err)
	}
	over := s.refusing()
	defer over()
	if err := box.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(layout.apart().home()); err != nil {
		t.Fatalf("the premise: the home stays beside the login: %v", err)
	}
	old := time.Now().Add(-loginsApartMax - time.Hour)
	if err := os.Chtimes(layout.apart().credentialsFile(), old, old); err != nil {
		t.Fatal(err)
	}
	s.local.loginStep = func(at string) {
		if at == loginLetGo {
			panic(endedHere{})
		}
	}
	func() {
		defer func() {
			if _, cut := recover().(endedHere); !cut {
				t.Errorf("the login let go never came to %q", loginLetGo)
			}
		}()
		s.local.RetryLogins(t.Context())
	}()
	s.local.loginStep = nil
	if _, err := os.Lstat(layout.home()); err != nil {
		t.Errorf("the home is not back in boxes/: %v", err)
	}
	if _, err := os.Lstat(layout.records()); err == nil {
		t.Error("its records are back with it, and would have its login kept again")
	}
	hourAgo := time.Now().Add(-2 * time.Hour)
	if err := os.Chtimes(layout.root, hourAgo, hourAgo); err != nil {
		t.Fatal(err)
	}
	s.local.reapOrphans(t.Context(), time.Minute)
	left, _ := os.ReadDir(filepath.Join(s.local.root, "boxes"))
	if got := s.waiting(); len(got)+len(left) != 0 {
		t.Errorf("%v wait and boxes/ holds %v, want nothing", got, left)
	}
}

// A BOX ROOT THAT KEEPS NO LOGIN EITHER leaves the box over and its login said to be lost, as
// an error that names the shared directory; one that only yielded to an earlier box's is
// written back at once instead.
//
// Not parallel: it captures the process-wide logger ([captureLogs]).
//
// Mutations: say nothing; take an earlier refresh for a write that failed.
func TestALoginThatCannotBeKeptIsSaidToBeLost(t *testing.T) {
	s := newSpentLogin(t)
	logs := captureLogs(t)
	inTheWay := filepath.Join(s.local.root, loginsDir)
	writeFile(t, inTheWay, "no directory")
	box, earlier, later := s.ran(signedIn("refreshed")), s.ran(signedIn("earlier")), s.ran(signedIn("later"))
	over := s.refusing()
	if err := box.Close(t.Context()); err != nil {
		t.Errorf("Close = %v, want a box that is over", err)
	}
	if _, err := os.Lstat(s.local.layoutOf(box.ID()).root); err == nil {
		t.Error("the box stands still")
	}
	said := logs.String()
	if strings.Count(said, "local_sandbox_credential_lost") != 1 || !strings.Contains(said, s.dir) ||
		strings.Contains(said, "refreshed\"") {
		t.Errorf("want the loss said once, naming %s and no token:\n%s", s.dir, said)
	}
	if err := os.Remove(inTheWay); err != nil {
		t.Fatal(err)
	}
	if os.Geteuid() == 0 {
		over()
		return // root is refused nothing in a directory
	}
	if err := earlier.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := s.waiting(); len(got) != 1 {
		t.Fatalf("the premise: the earlier box's login waits: %v", got)
	}
	over()
	t.Cleanup(func() { _ = setDirMode(inTheWay, 0o700) })
	if err := setDirMode(inTheWay, 0o500); err != nil {
		t.Fatal(err)
	}
	if err := later.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	s.holds("where the later one cannot wait,", signedIn("later"))
}

// THE NODE'S WAITER TRIES THEM with each pass, so a login other phases sign in by on the host
// waits for no launch.
//
// Mutation: try them as a box is made alone.
func TestTheWaitersPassTriesTheLoginsThatWait(t *testing.T) {
	t.Parallel()
	s := newSpentLogin(t)
	box := s.ran(signedIn("refreshed"))
	over := s.refusing()
	if err := box.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	over()
	manager := &Manager{providers: map[Placement]Provider{Direct: s.local}}
	(&Waiter{}).sweep(context.WithoutCancel(t.Context()), manager, nil, "")
	s.holds("after the waiter's pass", signedIn("refreshed"))
}
