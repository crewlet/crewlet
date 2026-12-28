package executor

import (
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/prereqtest"
	"github.com/crewlet/crewlet/internal/shellword"
)

// startCase is a start directory, a run's file for it ([startRules]) and where
// the script's words go.
type startCase struct {
	start               startRules
	dir, sections, said string
}

const startSections = "for `repo` with root /w/repo\n\nREPO\n"

// newStartCase is a start directory holding files, whose launch found answer
// there, the run's file of the fixed name given, or of a name of its own.
func newStartCase(t *testing.T, fixed string, answer string, files map[string]string) startCase {
	t.Helper()
	home := t.TempDir()
	c := startCase{dir: home + "/w it's", sections: home + "/sections", said: home + "/said"}
	c.start = startRules{dir: c.dir, reads: []string{"AGENTS.md", "CLAUDE.md"}, asked: home + "/asked", name: fixed,
		sum: home + "/sum", box: "b1", lease: leased{record: home + "/own" + stagingRecord, dir: c.dir, names: startRulesNames}}
	put := map[string]string{c.sections: startSections, c.start.asked: answer + "\n.git\nAGENTS.md\nCLAUDE.md\n",
		c.start.lease.record: c.dir + "/.crewlet-run-0123456789ab.md"}
	for name, body := range files {
		put[c.dir+"/"+name] = body
	}
	if err := os.Mkdir(c.dir, 0o700); err != nil {
		t.Fatal(err)
	}
	for path, body := range put {
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return c
}

// holds is every entry of the directory, by name, with its text or its link.
func (c startCase) holds(t *testing.T) map[string]string {
	t.Helper()
	entries, err := os.ReadDir(c.dir)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, e := range entries {
		at := filepath.Join(c.dir, e.Name())
		if target, err := os.Readlink(at); err == nil {
			out[e.Name()] = "-> " + target
			continue
		}
		out[e.Name()] = readHome(t, at)
	}
	return out
}

// THE RUN'S FILE IN ITS START DIRECTORY REPLACES NONE AND LEAVES NONE, under
// each shell a box may run: it stands there while the run lasts, by the
// harness's own name or by one of the run's, and is gone after, a second
// release changing nothing. Anything else that stands by a name the harness
// reads (since the launch looked too) stays as it is, the run told nothing of
// a file it did not write; and a file changed since is the directory's own.
//
// Mutation: write over what stands there, by a link or without, drop the
// script's own look, remove by the name alone, keep the digest of a file that
// was not written or half of one, or leave the staged copy, and a row goes red.
func TestTheRunsFileInItsStartDirectoryReplacesNoneAndLeavesNone(t *testing.T) {
	t.Parallel()
	const own = ".crewlet-run-0123456789ab.md"
	for name, c := range map[string]struct {
		fixed, answer string // answer is what the launch found, free where empty
		files         map[string]string
		before        string // the shell run before the script's part
		noLinks       bool   // on a filesystem with no hard links
		amid          string // what happens between the script's look and its write
		during        string // what happens in the directory while the run lasts
		runs          map[string]string
		after         map[string]string
		says          string
	}{
		"the harness's name": {fixed: "AGENTS.md", files: map[string]string{"notes": "N\n"},
			runs: map[string]string{"notes": "N\n", "AGENTS.md": startSections}, after: map[string]string{"notes": "N\n"}},
		"the harness's name, no hard links": {fixed: "AGENTS.md", noLinks: true, runs: map[string]string{"AGENTS.md": startSections}},
		"a name of its own": {files: map[string]string{"notes": "N\n"},
			runs: map[string]string{"notes": "N\n", own: startSections}, after: map[string]string{"notes": "N\n"}},
		"a directory with its own": {fixed: "AGENTS.md", answer: startRulesTaken, files: map[string]string{"CLAUDE.md": "C\n"},
			runs: map[string]string{"CLAUDE.md": "C\n"}, after: map[string]string{"CLAUDE.md": "C\n"}, says: "standing instructions name"},
		"names that could not be read": {answer: startRulesTaken, says: "standing instructions name"},
		"the name there since the launch": {fixed: "AGENTS.md", before: "echo T > AGENTS.md",
			runs: map[string]string{"AGENTS.md": "T\n"}, after: map[string]string{"AGENTS.md": "T\n"}, says: "where AGENTS.md stands since the launch"},
		"another name there since the launch": {before: "echo T > CLAUDE.md",
			runs: map[string]string{"CLAUDE.md": "T\n"}, after: map[string]string{"CLAUDE.md": "T\n"}, says: "where CLAUDE.md stands since the launch"},
		"a link that leads nowhere": {fixed: "AGENTS.md", before: "ln -s gone AGENTS.md",
			runs: map[string]string{"AGENTS.md": "-> gone"}, after: map[string]string{"AGENTS.md": "-> gone"}, says: "where AGENTS.md stands since the launch"},
		"a repository since the launch": {before: "echo G > .git",
			runs: map[string]string{".git": "G\n"}, after: map[string]string{".git": "G\n"}, says: "where .git stands since the launch"},
		"the name there since the script's look": {fixed: "AGENTS.md", amid: "echo T > AGENTS.md",
			runs: map[string]string{"AGENTS.md": "T\n"}, after: map[string]string{"AGENTS.md": "T\n"}, says: "could not be written beside them"},
		"the name there since the script's look, no hard links": {fixed: "AGENTS.md", noLinks: true, amid: "echo T > AGENTS.md",
			runs: map[string]string{"AGENTS.md": "T\n"}, after: map[string]string{"AGENTS.md": "T\n"}, says: "could not be written beside them"},
		"another run's file of the same text since the script's look": {fixed: "AGENTS.md", amid: "command cat ../sections > AGENTS.md",
			runs: map[string]string{"AGENTS.md": startSections}, after: map[string]string{"AGENTS.md": startSections}, says: "could not be written beside them"},
		"a disk that fills, no hard links": {fixed: "AGENTS.md", noLinks: true,
			amid: "cat() { echo HALF; return 1; }", says: "could not be written beside them"},
		"a directory closed to it": {fixed: "AGENTS.md", before: "chmod a-w .", during: "chmod u+w .", says: "could not be written beside them"},
		"changed while the run lasts": {fixed: "AGENTS.md", during: "echo MORE >> AGENTS.md",
			runs: map[string]string{"AGENTS.md": startSections}, after: map[string]string{"AGENTS.md": startSections + "MORE\n"}},
		"replaced by a link to the same text": {fixed: "AGENTS.md", during: "rm AGENTS.md; ln -s ../sections AGENTS.md",
			runs: map[string]string{"AGENTS.md": startSections}, after: map[string]string{"AGENTS.md": "-> ../sections"}},
		"nothing to say": {fixed: "AGENTS.md", before: ": > ../sections"},
	} {
		for _, shell := range []string{"dash", "bash", "busybox", "mksh"} {
			t.Run(name+", "+shell, func(t *testing.T) {
				t.Parallel()
				if os.Geteuid() == 0 {
					t.Fatal("run the suite as a user of its own: nothing is closed to root")
				}
				argv := []string{prereqtest.OnPath(t, shell, "a box's image may run its scripts under it",
					"install "+shell+", as ci.yml does")}
				if shell == "busybox" {
					argv = append(argv, "sh")
				}
				answer := c.answer
				if answer == "" {
					answer = startRulesFree
				}
				s := newStartCase(t, c.fixed, answer, c.files)
				run := func(script string) string {
					t.Helper()
					cmd := exec.Command(argv[0], append(argv[1:len(argv):len(argv)], "-c", "cd "+shellword.Quote(s.dir)+" || exit 1\n"+script)...)
					out, err := cmd.CombinedOutput()
					if err != nil {
						t.Fatalf("the script failed: %v\n%s", err, out)
					}
					return strings.TrimSpace(string(out))
				}
				stands := ""
				if c.noLinks {
					stands = "ln() { return 1; }\n"
				}
				if c.amid != "" {
					stands += "cksum() { command cksum; " + c.amid + "; }\n"
				}
				before := c.before
				if before == "" {
					before = ":"
				}
				wrote := run(stands + before + "\n" + s.start.place(shellword.Quote(s.sections), shellword.Quote(s.said)) + `echo "rp=$rp"`)
				_, mine := c.runs[own]
				if want := mine || c.fixed != "" && c.says == "" && c.runs[c.fixed] == startSections; (wrote == "rp=1") != want || !strings.HasPrefix(wrote, "rp=") {
					t.Errorf("the script answered %q, want the file said as written: %v", wrote, want)
				}
				if got := s.holds(t); !maps.Equal(got, c.runs) {
					t.Errorf("while the run lasts the directory holds %q, want %q", got, c.runs)
				}
				if said := readHome(t, s.said); (said != "") != (c.says != "") || !strings.Contains(said, c.says) {
					t.Errorf("the script said %q, want %q", said, c.says)
				}
				if c.during != "" {
					run(c.during)
				}
				for range 2 {
					if said := run(s.start.release()); said != "" {
						t.Errorf("the release said %q", said)
					}
					if got := s.holds(t); !maps.Equal(got, c.after) {
						t.Errorf("after the run the directory holds %q, want %q", got, c.after)
					}
				}
				for _, record := range []string{s.start.sum, s.start.lease.record} {
					if _, err := os.Lstat(record); err == nil && (c.fixed == "") == (record != s.start.sum) {
						t.Errorf("%s is left after the release", record)
					}
				}
			})
		}
	}
}

// TWO RUNS IN ONE START DIRECTORY EACH KEEP TO THEIR OWN: two boxes may share
// one. By a name of its own each has its file, and either's end leaves the
// other's; by the harness's one name the first has it, the second writes none
// and its end takes nothing.
//
// Mutation: release by the glob of names, or by the fixed name alone, and a
// row goes red.
func TestTwoRunsInOneStartDirectoryEachKeepToTheirOwn(t *testing.T) {
	t.Parallel()
	sh := prereqtest.OnPath(t, "sh", "the case runs the box's script", "install a POSIX shell")
	const first, second = ".crewlet-run-0123456789ab.md", ".crewlet-run-ba9876543210.md"
	for name, c := range map[string]struct {
		fixed        string
		both, second map[string]string // the directory with both running, and once the first ended
	}{
		"names of their own": {both: map[string]string{first: startSections, second: startSections},
			second: map[string]string{second: startSections}},
		"one name": {fixed: "AGENTS.md", both: map[string]string{"AGENTS.md": startSections}},
	} {
		for _, endsFirst := range []string{"the first ends first", "the second ends first"} {
			t.Run(name+", "+endsFirst, func(t *testing.T) {
				t.Parallel()
				a := newStartCase(t, c.fixed, startRulesFree, nil)
				b := a
				b.said, b.start.box, b.start.sum, b.start.lease.record = a.said+"2", "b2", a.start.sum+"2", a.start.lease.record+"2"
				if err := os.WriteFile(b.start.lease.record, []byte(b.dir+"/"+second), 0o600); err != nil {
					t.Fatal(err)
				}
				run := func(script string) {
					t.Helper()
					if out, err := exec.Command(sh, "-c", script).CombinedOutput(); err != nil {
						t.Fatalf("the script failed: %v\n%s", err, out)
					}
				}
				for _, s := range []startCase{a, b} {
					run(s.start.place(shellword.Quote(s.sections), shellword.Quote(s.said)))
				}
				if got := a.holds(t); !maps.Equal(got, c.both) {
					t.Fatalf("with both running the directory holds %q, want %q", got, c.both)
				}
				ends, left := []startCase{a, b}, c.second
				if endsFirst == "the second ends first" {
					ends, left = []startCase{b, a}, maps.Clone(c.both)
					delete(left, second)
				}
				run(ends[0].start.release())
				if got := a.holds(t); !maps.Equal(got, left) {
					t.Errorf("once one ended the directory holds %q, want %q", got, left)
				}
				run(ends[1].start.release())
				if got := a.holds(t); len(got) != 0 {
					t.Errorf("once both ended the directory holds %q, want nothing", got)
				}
			})
		}
	}
}
