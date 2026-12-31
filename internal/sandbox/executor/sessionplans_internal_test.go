package executor

import (
	"archive/tar"
	"bytes"
	"cmp"
	"compress/gzip"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/providers/llm/harness/harnessprofile"
	"github.com/crewlet/crewlet/internal/shellword"
)

// EVERY REGISTERED RUNNER DECLARES ITS PLAN STORE, as measured at the release
// it drives: a row of [sessionPlans] of a valid kind, what was measured, and
// a fixture of it under testdata at that release (the floor, or a release of
// the series). A PlanFiles row names its root and files, a PlanInRecord row
// the calls its plans are read from; no other row either. Every row is a
// registered runner's, so a runner added or removed moves the table with it.
//
// Mutations, each red: drop a row; leave a row's Why or Fixture empty; name a
// fixture at another release; give a PlanNone row a path or a plan tool.
func TestEveryRegisteredRunnerDeclaresItsPlanStore(t *testing.T) {
	t.Parallel()
	seen := map[string]bool{}
	for _, h := range Registered() {
		name := h.Name()
		seen[name] = true
		row, ok := sessionPlans[name]
		switch {
		case !ok:
			t.Errorf("%s declares no plan store: measure where its release keeps a session's plans and "+
				"task lists, and add its row to sessionPlans", name)
			continue
		case !row.Kind.Valid():
			t.Errorf("%s's plan store is of kind %q, want one of files, in_record, none", name, row.Kind)
		case row.Why == "":
			t.Errorf("%s's plan store says nothing of what was measured", name)
		}
		if files := row.Kind == PlanFiles; files != (row.Root != nil) || files != (len(row.Paths) > 0) {
			t.Errorf("%s's %s row names root %v and %d paths: a files row names both, no other row either",
				name, row.Kind, row.Root != nil, len(row.Paths))
		}
		if inRecord := row.Kind == PlanInRecord; inRecord != (len(row.Tools) > 0) {
			t.Errorf("%s's %s row names %d plan tools: an in_record row names the calls its plans are "+
				"read from, no other row any", name, row.Kind, len(row.Tools))
		}
		runner, _ := harnessprofile.ExecutorOf(name)
		dir, release := filepath.Split(filepath.Dir(row.Fixture))
		if filepath.Base(row.Fixture) != "plans" || filepath.Dir(filepath.Dir(dir)) != "testdata" ||
			(runner.Floor != "" && release != runner.Floor) ||
			(runner.Series != "" && !strings.HasPrefix(release, runner.Series+".")) {
			t.Errorf("%s's plan store was measured at %q, want testdata/<runner>/<release>/plans at its "+
				"floor %q or of its series %q", name, row.Fixture, runner.Floor, runner.Series)
			continue
		}
		if files, err := os.ReadDir(row.Fixture); err != nil || len(files) == 0 {
			t.Errorf("%s's fixture %s holds nothing (%v): commit what the measurement found", name,
				row.Fixture, err)
		}
	}
	for name := range sessionPlans {
		if !seen[name] {
			t.Errorf("sessionPlans has a row for %s, which no runner registers", name)
		}
	}
}

// NO PLAN PATH IS A SETTINGS FILE, A HOOK, A LOGIN OR A MEMORY. A PlanFiles
// row's files are packed into an archive another box restores, so none of
// them may lie in or around what the engine writes for a run or keeps
// apart: a run's settings, hooks and configs the engine writes (every Paths
// file so named), a profile's login files, the harness's own settings, hooks
// and instructions in its home, and Claude Code's memory, which is the
// seat's and never the session's (projects/*/memory/).
//
// Mutations, each red: name Claude's projects/<key>/memory/, settings.json or
// the whole of .claude as a plan path; name Qwen's settings.json; drop `plans`
// from the names of Claude Code's folder that are its own.
func TestNoPlanPathIsSettingsHooksLoginOrMemory(t *testing.T) {
	t.Parallel()
	const session = "11111111-2222-4333-8444-0000000000a1"
	paths := Paths{Home: "/home/crewlet"}
	kept := planKeptApart(t, paths)
	if len(kept) < 20 {
		t.Fatalf("found %d paths to keep apart; the sweep reads nothing", len(kept))
	}
	for name, row := range sessionPlans {
		if row.Kind != PlanFiles {
			continue
		}
		for _, p := range row.Paths {
			got := path.Join(row.Root(paths), strings.ReplaceAll(p.Pattern, sessionToken, session))
			if folder := folderHolding(paths, got); folder != "" {
				t.Errorf("%s's plan path %s would be kept as one of the seat's files in %s", name, got, folder)
			}
			for _, k := range kept {
				if pathsOverlap(got, k) {
					t.Errorf("%s's plan path %s lies in or around %s, which is a run's settings, a hook, "+
						"a login or a memory", name, got, k)
				}
			}
		}
	}
}

// planKeptApart is every path (a glob) a plan path may not lie in or around.
func planKeptApart(t *testing.T, paths Paths) []string {
	t.Helper()
	var kept []string
	v := reflect.ValueOf(paths)
	for i := range v.NumMethod() {
		m, name := v.Method(i), v.Type().Method(i).Name
		// A harness's own directory (ClaudeConfigDir) holds its plans: what
		// lies in it is named below.
		if m.Type().NumIn() != 0 || m.Type().NumOut() != 1 || m.Type().Out(0).Kind() != reflect.String ||
			strings.HasSuffix(name, "Dir") {
			continue
		}
		for _, word := range []string{"Settings", "Hook", "Config", "Credential", "Memory"} {
			if strings.Contains(name, word) {
				kept = append(kept, m.Call(nil)[0].String())
				break
			}
		}
	}
	for _, name := range harnessprofile.ExecutorRunners() {
		prof, ok := harnessprofile.Builtin(name)
		if !ok {
			t.Fatalf("no built-in profile %s", name)
		}
		for _, rel := range slices.Concat(prof.CredentialPaths, prof.HostCredentialPaths) {
			kept = append(kept, path.Join(paths.Home, rel))
		}
	}
	kept = append(kept, memoryScopePaths(paths)...)
	claude, qwen := paths.ClaudeConfigDir(), paths.QwenDir()
	return append(kept,
		claude+"/settings.json", claude+"/settings.local.json",
		claude+"/hooks", claude+"/CLAUDE.md", claude+"/.credentials.json", paths.Home+"/.claude.json",
		qwen+"/settings.json", qwen+"/QWEN.md", qwen+"/oauth_creds.json",
		paths.AgyHome()+"/settings.json", paths.AgyHome()+"/mcp", paths.Home+"/.gemini/GEMINI.md",
		paths.Home+"/.gemini/AGENTS.md")
}

// pathsOverlap reports whether a and b, either a glob, are one path or one
// lies in the other.
func pathsOverlap(a, b string) bool {
	as, bs := strings.Split(path.Clean(a), "/"), strings.Split(path.Clean(b), "/")
	for i := range min(len(as), len(bs)) {
		ab, _ := path.Match(as[i], bs[i])
		ba, _ := path.Match(bs[i], as[i])
		if !ab && !ba {
			return false
		}
	}
	return true
}

// A PLAN FILE TRAVELS AS THE PLAIN FILE OR DIRECTORY THE SESSION NAMES, and
// only that. Both of a PlanFiles runner's shell halves run with sh: the pack's
// members ([planMembers]) are the session's own file or directory, never
// another session's, nor a link; the restore ([planRestore]) moves the
// archive's copy over the box's, removes the box's copy where the archive
// holds none or holds a link, and leaves another session's alone.
//
// Mutations, each red: pack a link; pack by a glob; restore a link; keep the
// box's copy where the archive holds none; remove every session's.
func TestAPlanFileTravelsAsThePlainFileTheSessionNames(t *testing.T) {
	t.Parallel()
	const session, other = "11111111-2222-4333-8444-0000000000a2", "11111111-2222-4333-8444-0000000000a3"
	for _, c := range []struct {
		runner, file string
		dir          bool
	}{
		{ClaudeCodeName, ".claude/tasks/%s/1.json", true},
		{QwenCodeName, ".qwen/todos/%s.json", false},
	} {
		at := func(root, s string) string { return filepath.Join(root, strings.Replace(c.file, "%s", s, 1)) }
		member := func(s string) string {
			rel := strings.SplitN(strings.Replace(c.file, "%s", s, 1), "/", 3)[1:]
			if c.dir {
				return path.Dir(path.Join(rel...))
			}
			return path.Join(rel...)
		}
		t.Run(c.runner+" packs", func(t *testing.T) {
			t.Parallel()
			for _, link := range []bool{false, true} {
				home := t.TempDir()
				paths := Paths{Home: home}
				planWrite(t, at(home, other), "the other session's")
				if link {
					planWrite(t, filepath.Join(home, "elsewhere", "1.json"), "a link's target")
					target := filepath.Join(home, "elsewhere")
					if !c.dir {
						target = filepath.Join(target, "1.json")
					}
					linked := at(home, session)
					if c.dir {
						linked = filepath.Dir(linked)
					}
					if err := os.MkdirAll(filepath.Dir(linked), 0o700); err != nil {
						t.Fatal(err)
					}
					if err := os.Symlink(target, linked); err != nil {
						t.Fatal(err)
					}
				} else {
					planWrite(t, at(home, session), "the session's")
				}
				out, errText, code := codexShell(t, home, "s="+session+"\nset -- record\n"+
					planMembers(c.runner, paths, "")+`printf '%s\n' "$@"`)
				want := "record\n" + member(session) + "\n"
				if link {
					want = "record\n"
				}
				if code != 0 || out != want {
					t.Errorf("a pack of a box holding %s link=%v tars %q (%d: %s), want %q", c.file, link, out,
						code, errText, want)
				}
			}
		})
		for _, tc := range []struct {
			name, archive, want string
			link                bool
		}{
			{"the archive's copy replaces the box's", "carried", "carried", false},
			{"the box's copy goes where the archive holds none", "", "", false},
			{"a link in the archive is not restored", "carried", "", true},
		} {
			t.Run(c.runner+" restores: "+tc.name, func(t *testing.T) {
				t.Parallel()
				home := t.TempDir()
				paths := Paths{Home: home}
				in := filepath.Join(home, "in")
				planWrite(t, at(home, session), "the box's own")
				planWrite(t, at(home, other), "the other session's")
				root := filepath.Join(in, filepath.Base(sessionPlans[c.runner].Root(paths)))
				carried := filepath.Join(root, strings.SplitN(strings.Replace(c.file, "%s", session, 1), "/", 2)[1])
				switch {
				case tc.link:
					planWrite(t, filepath.Join(home, "elsewhere", "1.json"), "carried")
					target, linked := filepath.Join(home, "elsewhere"), filepath.Dir(carried)
					if !c.dir {
						target, linked = filepath.Join(target, "1.json"), carried
					}
					if err := os.MkdirAll(filepath.Dir(linked), 0o700); err != nil {
						t.Fatal(err)
					}
					if err := os.Symlink(target, linked); err != nil {
						t.Fatal(err)
					}
				case tc.archive != "":
					planWrite(t, carried, tc.archive)
				}
				_, errText, code := codexShell(t, home, "s="+session+" in="+shellword.Quote(root)+"\n"+
					planRestore(c.runner, paths, `"$in"`))
				if code != 0 {
					t.Fatalf("the restore exited %d: %s", code, errText)
				}
				if got := planRead(t, at(home, session)); got != tc.want {
					t.Errorf("the box holds %q of the session's plans, want %q", got, tc.want)
				}
				if got := planRead(t, at(home, other)); got != "the other session's" {
					t.Errorf("the restore left the other session's plans as %q", got)
				}
			})
		}
	}
}

// planWrite writes body to name, its directories made.
func planWrite(t *testing.T, name, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(name), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(name, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

// planRead is the plain file at name, "" where there is none or a link is.
func planRead(t *testing.T, name string) string {
	t.Helper()
	if fi, err := os.Lstat(name); err != nil || fi.Mode()&os.ModeSymlink != 0 {
		return ""
	}
	raw, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// A TRIMMED ARCHIVE KEEPS EVERY PLAN MEMBER: a pack past the point cuts its
// record's lines, never a plan file, so the archive it trimmed (T) holds the
// session's task list whole beside the cut chat file, and so does the uncut
// archive kept beside it for a take at the kept bound (U, [wholeCheck]). The
// record's lines go first: a plan file is shed only from a pack still past the
// bound once they are cut ([TestAPlanPastTheBoundIsShedAndNamed]).
//
// Mutations, each red: tar the cut record alone; repack U without the plan
// members.
func TestATrimmedArchiveKeepsEveryPlanMember(t *testing.T) {
	t.Parallel()
	record := chatTrimFixture(t, qwenTrimHarness, "chat-compacted-thrice.jsonl")
	todos := codexFile(t, filepath.Join("testdata", "qwen", "0.28.4", "plans", "todos.json"))
	lines := strconv.Itoa(len(chatLinesOf(record)))
	for _, c := range []struct {
		name  string
		at    trimPoints
		whole bool
	}{
		{"trimmed alone", trimEverything, false},
		{"trimmed at the packed point, the cut archive kept beside",
			trimPoints{plain: 1 << 40, packed: 1, kept: 1 << 40, room: 1 << 40}, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			p := Paths{Home: t.TempDir()}
			h := qwenTrimHarness
			planWrite(t, filepath.Join(h.cfg(p), h.member), string(record))
			planWrite(t, filepath.Join(p.QwenDir(), "todos", "x.json"), string(todos))
			q := shellword.Quote
			staged, dest := p.SessionPackStaging("trim"), p.SessionPackHeld("trim")
			script := "s=x cm=" + q(h.member) + " " + trimRelVar + "=" + q(qwenRelease()) + " " + trimStartVar +
				"=" + lines + " packed=\n" + chatPackAt(p, packAt{staged: staged, dest: dest}, h.cfg(p), h.t, c.at) +
				`[ -n "$packed" ] || exit 9`
			if _, errText, code := codexShell(t, p.Home, script); code != 0 {
				t.Fatalf("the pack exited %d: %s", code, errText)
			}
			archives := map[string]string{"T": dest}
			if c.whole {
				archives["U"] = wholeArchiveOf(dest)
			}
			for name, file := range archives {
				members := codexMembers(t, codexFile(t, file))
				if len(members) != 2 || members["todos/x.json"] != string(todos) {
					t.Errorf("archive %s holds %d members, its task list %d of %d bytes; want the chat file "+
						"and the whole list", name, len(members), len(members["todos/x.json"]), len(todos))
				}
				if got := members[h.member]; (name == "U") != (got == string(record)) || len(got) == 0 {
					t.Errorf("archive %s holds %d of the record's %d bytes, want T's cut and U's whole", name,
						len(got), len(record))
				}
			}
		})
	}
}

// A PLAN PAST THE BOUND IS SHED, NAMED, AND THE SESSION KEPT: a pack still past
// the bound once its record is cut leaves out its largest plan file, keeping the
// record and every other one, and names it and its size beside the archive
// ([Runner.shedOf]); one still past with every plan file shed is put back as
// tar made it, naming nothing, for the take to refuse whole. A path past the
// bound, or a name no word can hold (a space, a newline), is shed and counted,
// never named or printed. Claude Code's pack (tasks/<s>/), Qwen Code's and
// Antigravity CLI's (brain/<s>/*.md).
//
// Mutations, each red: shed without naming; never shed (the take refuses the
// session whole); shed the smallest first; keep a pack shed while still past;
// name a path past the bound; list a name no word can hold as a name.
func TestAPlanPastTheBoundIsShedAndNamed(t *testing.T) {
	t.Parallel()
	big := strings.Repeat("0123456789abcdef", 16<<10)
	small := `{"id":"1","subject":"keep"}`
	record := `{"type":"user","message":"hello"}` + "\n"
	fits := trimPoints{plain: 128 << 10, packed: 1 << 40, kept: 1 << 40, room: 1 << 40}
	never := trimPoints{plain: 1, packed: 1 << 40, kept: 1 << 40, room: 1 << 40}
	long := strings.Repeat("l", executorkeep.ShedPathMaxBytes) + ".json"
	type pack struct {
		runner string
		plant  func(p Paths) (member string)
		script func(p Paths, at packAt, points trimPoints) string
		shed   string
		kept   []string
		// counted says the shed file's path is past the bound a capture
		// names, or holds a byte no word can, so the word counts it rather
		// than names it.
		counted bool
		// session is the session's id, "x" where unset.
		session string
	}
	// unnamedPack is Claude Code's pack whose largest plan file is name, one
	// no word can hold.
	unnamedPack := func(name string) pack {
		return pack{ClaudeCodeName, func(p Paths) string {
			member := "projects/" + claudeProjectDir + "/x.jsonl"
			planWrite(t, filepath.Join(p.ClaudeConfigDir(), member), record)
			planWrite(t, filepath.Join(p.ClaudeConfigDir(), "tasks", "x", name), big)
			planWrite(t, filepath.Join(p.ClaudeConfigDir(), "tasks", "x", "1.json"), small)
			return member
		}, func(p Paths, at packAt, points trimPoints) string {
			return "s=x packed=\n" + claudePack(p, at, points)
		}, "tasks/x/" + name, []string{"tasks/x/1.json"}, true, ""}
	}
	packs := map[string]pack{
		"Claude Code": {ClaudeCodeName, func(p Paths) string {
			member := "projects/" + claudeProjectDir + "/x.jsonl"
			planWrite(t, filepath.Join(p.ClaudeConfigDir(), member), record)
			planWrite(t, filepath.Join(p.ClaudeConfigDir(), "tasks", "x", "big.json"), big)
			planWrite(t, filepath.Join(p.ClaudeConfigDir(), "tasks", "x", "1.json"), small)
			return member
		}, func(p Paths, at packAt, points trimPoints) string {
			return "s=x packed=\n" + claudePack(p, at, points)
		}, "tasks/x/big.json", []string{"tasks/x/1.json"}, false, ""},
		"Claude Code, a long name": {ClaudeCodeName, func(p Paths) string {
			member := "projects/" + claudeProjectDir + "/x.jsonl"
			planWrite(t, filepath.Join(p.ClaudeConfigDir(), member), record)
			planWrite(t, filepath.Join(p.ClaudeConfigDir(), "tasks", "x", long), big)
			planWrite(t, filepath.Join(p.ClaudeConfigDir(), "tasks", "x", "1.json"), small)
			return member
		}, func(p Paths, at packAt, points trimPoints) string {
			return "s=x packed=\n" + claudePack(p, at, points)
		}, "tasks/x/" + long, []string{"tasks/x/1.json"}, true, ""},
		"Claude Code, a name no word holds":  unnamedPack("big plan.json"),
		"Claude Code, a name with a newline": unnamedPack("big.json\n1 1.json"),
		"Qwen Code": {QwenCodeName, func(p Paths) string {
			h := qwenTrimHarness
			planWrite(t, filepath.Join(h.cfg(p), h.member), record)
			planWrite(t, filepath.Join(p.QwenDir(), "todos", "x.json"), big)
			return h.member
		}, func(p Paths, at packAt, points trimPoints) string {
			h := qwenTrimHarness
			return "s=x cm=" + shellword.Quote(h.member) + " packed=\n" + chatPackAt(p, at, h.cfg(p), h.t, points)
		}, "todos/x.json", nil, false, ""},
		"Antigravity CLI": {AntigravityCLIName, func(p Paths) string {
			planWrite(t, filepath.Join(p.AgyConversations(), agyShedSession+".db"), record)
			planWrite(t, filepath.Join(p.AgyBrain(), agyShedSession, "task.md"), big)
			planWrite(t, filepath.Join(p.AgyBrain(), agyShedSession, "task.md.metadata.json"), small)
			return "conversations/" + agyShedSession + ".db"
		}, func(p Paths, at packAt, points trimPoints) string {
			return "s=" + agyShedSession + " packed=\n" + agyPackAt(p, at, points)
		}, "brain/" + agyShedSession + "/task.md", []string{"brain/" + agyShedSession + "/task.md.metadata.json"},
			false, agyShedSession},
	}
	for name, c := range packs {
		for _, at := range []struct {
			name   string
			points trimPoints
			shed   bool
		}{{"within once shed", fits, true}, {"past with every plan shed", never, false}} {
			t.Run(name+", "+at.name, func(t *testing.T) {
				t.Parallel()
				p := Paths{Home: t.TempDir()}
				member := c.plant(p)
				staged, dest := p.SessionPackStaging("shed"), p.SessionPackHeld("shed")
				script := c.script(p, packAt{staged: staged, dest: dest}, at.points) + `[ -n "$packed" ] || exit 9`
				if _, errText, code := codexShell(t, p.Home, script); code != 0 {
					t.Fatalf("the pack exited %d: %s", code, errText)
				}
				archive := codexFile(t, dest)
				members := codexMembers(t, archive)
				if members[member] != record {
					t.Errorf("the archive holds %q as its record, want it whole", members[member])
				}
				for _, kept := range c.kept {
					if members[kept] != small {
						t.Errorf("the archive holds %q as the plan file %s, which was never past the bound",
							members[kept], kept)
					}
				}
				if _, held := members[c.shed]; held == at.shed {
					t.Errorf("the archive holds the largest plan file %s: %v, want it shed: %v", c.shed, held,
						at.shed)
				}
				word := planRead(t, planShedMarkOf(dest))
				got := parseShedMark(word, int64(len(archive)), sessionPlans[c.runner], cmp.Or(c.session, "x"))
				want := &executorkeep.ShedPlans{Files: []executorkeep.ShedPlan{{Path: c.shed,
					Bytes: int64(len(big))}}}
				if c.counted {
					want = &executorkeep.ShedPlans{More: 1, MoreBytes: int64(len(big))}
				}
				if !at.shed {
					want = nil
				}
				if !reflect.DeepEqual(got, want) {
					t.Errorf("the pack's word %q names the shed %+v, want %+v", word, got, want)
				}
			})
		}
	}
}

// A SHED THAT COULD NOT READ EACH PLAN FILE SHEDS NONE: the pack stays as tar
// made it, and names nothing shed, where a batch of the files' sizes failed.
//
// Mutation, red: shed by the sizes the other batches gave.
func TestAShedThatMissedAPlanFileShedsNone(t *testing.T) {
	t.Parallel()
	big := strings.Repeat("0123456789abcdef", 16<<10)
	p := Paths{Home: t.TempDir()}
	planWrite(t, filepath.Join(p.ClaudeConfigDir(), "projects", claudeProjectDir, "x.jsonl"), "{}\n")
	planWrite(t, filepath.Join(p.ClaudeConfigDir(), "tasks", "x", "big.json"), big)
	staged, dest := p.SessionPackStaging("shed"), p.SessionPackHeld("shed")
	script := `xargs() { cat > /dev/null; echo '262144 tasks/x/big.json'; return 123; }
s=x packed=
` + claudePack(p, packAt{staged: staged, dest: dest}, trimPoints{plain: 128 << 10, packed: 1 << 40, kept: 1 << 40, room: 1 << 40}) +
		`[ -n "$packed" ] || exit 9`
	if _, errText, code := codexShell(t, p.Home, script); code != 0 {
		t.Fatalf("the pack exited %d: %s", code, errText)
	}
	if members := codexMembers(t, codexFile(t, dest)); members["tasks/x/big.json"] != big {
		t.Errorf("the archive holds %d bytes of the plan file, want it whole", len(members["tasks/x/big.json"]))
	}
	if _, err := os.Stat(planShedMarkOf(dest)); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the pack names what it shed (%v), want nothing", err)
	}
}

// agyShedSession is the conversation an Antigravity CLI shed packs: an id of
// its shape, which its pack holds every session to ([agyIDShape]).
const agyShedSession = "11111111-2222-4333-8444-0000000000b3"

// A SHED WORD HOLDS SIZES PAST 32 BITS: the pack's word ([planShedMarked]) is
// written by awk, which sums the files it counts in doubles, never by the
// shell's integers, so a shed file of 3 GB and a rest of 6 GB read back whole,
// as the take reads them ([parseShedMark]).
//
// Mutation: keep only the last file's bytes, and the rest's read wrong.
func TestAShedWordHoldsSizesPast32Bits(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	dest := filepath.Join(dir, "capture")
	planWrite(t, dest, "archive")
	const big = 3_000_000_000
	want := &executorkeep.ShedPlans{More: 2, MoreBytes: 2 * big}
	psw := ""
	for i := range executorkeep.ShedPlansMaxNamed + 2 {
		name := fmt.Sprintf("tasks/x/%d.json", i)
		psw += fmt.Sprintf("%d %s;", big, name)
		if i < executorkeep.ShedPlansMaxNamed {
			want.Files = append(want.Files, executorkeep.ShedPlan{Path: name, Bytes: big})
		}
	}
	if _, errText, code := codexShell(t, dir, "psw="+shellword.Quote(psw)+"\n"+planShedMarked(dest)); code != 0 {
		t.Fatalf("the word's shell exited %d: %s", code, errText)
	}
	word := planRead(t, planShedMarkOf(dest))
	if got := parseShedMark(word, int64(len("archive")), sessionPlans[ClaudeCodeName], "x"); !reflect.DeepEqual(got, want) {
		t.Errorf("the word %q reads as %+v, want %+v", word, got, want)
	}
}

// AN ANTIGRAVITY CONVERSATION'S ARTIFACTS TRAVEL WITH IT, AND NOTHING ELSE OF
// ITS BRAIN: the pack takes its store, its record and each plain
// brain/<s>/*.md and *.md.metadata.json, never a link, a medium, a dot file,
// .system_generated/'s other files or another conversation's; the restore
// puts the archive's over the box's, removes the box's where the archive holds
// none, and leaves another conversation's alone.
//
// Mutations, each red: drop a pattern from agy's row; pack a link; restore
// without planRestore; remove every conversation's artifacts.
func TestAnAntigravityConversationsArtifactsTravelWithIt(t *testing.T) {
	t.Parallel()
	const session, other = "11111111-2222-4333-8444-0000000000b1", "11111111-2222-4333-8444-0000000000b2"
	src := Paths{Home: t.TempDir()}
	brain := func(p Paths, s, name string) string { return filepath.Join(p.AgyBrain(), s, name) }
	planWrite(t, filepath.Join(src.AgyConversations(), session+".db"), "SQLite format 3\x00store")
	planWrite(t, brain(src, session, ".system_generated/logs/transcript.jsonl"), "{}\n")
	planWrite(t, brain(src, session, ".system_generated/steps/1.json"), "generated")
	for name, body := range map[string]string{"task.md": "- [ ] task", "task.md.metadata.json": `{"Summary":"s"}`,
		"implementation_plan.md": "# plan", "shot.png": "png", ".hidden.md": "dot"} {
		planWrite(t, brain(src, session, name), body)
	}
	planWrite(t, filepath.Join(src.Home, "elsewhere.md"), "a link's target")
	if err := os.Symlink(filepath.Join(src.Home, "elsewhere.md"), brain(src, session, "linked.md")); err != nil {
		t.Fatal(err)
	}
	planWrite(t, brain(src, other, "task.md"), "the other conversation's")
	staged, dest := src.SessionPackStaging("agy"), src.SessionPackHeld("agy")
	script := "s=" + session + " packed=\n" + agyPackAt(src, packAt{staged: staged, dest: dest}, trimAt()) +
		`[ -n "$packed" ] || exit 9`
	if _, errText, code := codexShell(t, src.Home, script); code != 0 {
		t.Fatalf("the pack exited %d: %s", code, errText)
	}
	members := codexMembers(t, codexFile(t, dest))
	b := "brain/" + session + "/"
	want := []string{b + ".system_generated/logs/transcript.jsonl", b + "implementation_plan.md", b + "task.md",
		b + "task.md.metadata.json", "conversations/" + session + ".db"}
	if got := slices.Sorted(maps.Keys(members)); !slices.Equal(got, want) {
		t.Fatalf("the archive holds %q, want %q", got, want)
	}
	if first := codexFirstMember(t, codexFile(t, dest)); first != "conversations/"+session+".db" {
		t.Errorf("the archive opens with %s, want the conversation's store", first)
	}

	box := Paths{Home: t.TempDir()}
	planWrite(t, box.SessionCarried(), string(codexFile(t, dest)))
	planWrite(t, brain(box, session, "task.md"), "the box's own")
	planWrite(t, brain(box, session, "stale.md"), "the box's own, which the archive does not hold")
	planWrite(t, brain(box, other, "task.md"), "the other conversation's")
	if _, errText, code := codexShell(t, box.Home, "s="+session+"\n"+agyRestore(box)); code != 0 {
		t.Fatalf("the restore exited %d: %s", code, errText)
	}
	for name, want := range map[string]string{"task.md": "- [ ] task", "task.md.metadata.json": `{"Summary":"s"}`,
		"implementation_plan.md": "# plan", "stale.md": ""} {
		if got := planRead(t, brain(box, session, name)); got != want {
			t.Errorf("the box holds %q as %s, want %q", got, name, want)
		}
	}
	if got := planRead(t, brain(box, other, "task.md")); got != "the other conversation's" {
		t.Errorf("the restore left the other conversation's task.md as %q", got)
	}
}

// codexFirstMember is the name of an archive's first member.
func codexFirstMember(t *testing.T, archive []byte) string {
	t.Helper()
	zr, err := gzip.NewReader(bytes.NewReader(archive))
	if err != nil {
		t.Fatalf("the archive is not gzip: %v", err)
	}
	h, err := tar.NewReader(zr).Next()
	if err != nil {
		t.Fatalf("reading the archive's first member: %v", err)
	}
	return h.Name
}

// EVERY PLAN STORE DROPS ITS FILES ON A RESET. A person's reset of a
// conversation's plans reaches a run as [Session.DropsPlans]: each PlanFiles
// runner's session gate, once it continues the session, removes the session's
// plan files ([planDrop]), the restored copy and its box's own alike, and no
// other session's; a run not reset, and a runner keeping none apart, removes
// nothing. Every PlanFiles runner names its gate here.
//
// Mutation: leave the drop out of Qwen Code's gate (the chat gate) or Antigravity
// CLI's, or remove every session's plans, and its case goes red.
func TestEveryPlanStoreDropsItsFilesOnReset(t *testing.T) {
	t.Parallel()
	const session, other = "11111111-2222-4333-8444-0000000000b1", "11111111-2222-4333-8444-0000000000b2"
	gates := map[string]func(Session, Paths) string{
		ClaudeCodeName:     func(s Session, p Paths) string { return claudeSessionGate(s, p, false) },
		QwenCodeName:       func(s Session, p Paths) string { return chatSessionGate(s, p, qwenGate(p, nil)) },
		AntigravityCLIName: func(s Session, p Paths) string { return agySessionGate(s, p) },
	}
	for _, runner := range slices.Sorted(maps.Keys(sessionPlans)) {
		row := sessionPlans[runner]
		gate, named := gates[runner]
		switch {
		case row.Kind != PlanFiles:
			if planDrop(runner, Paths{Home: "/home/agent"}) != "" {
				t.Errorf("%s keeps no plan files apart, and a reset removes some", runner)
			}
			continue
		case !named:
			t.Errorf("%s keeps plan files apart and names no session gate here to drop them on a reset", runner)
			continue
		}
		t.Run(runner, func(t *testing.T) {
			t.Parallel()
			home := t.TempDir()
			paths := Paths{Home: home}
			file := func(p planPath, s string) string {
				rel, _ := planShellPath(p.Pattern)
				rel = strings.ReplaceAll(rel, "*", "task") // a file the glob matches
				return filepath.Join(row.Root(paths), strings.ReplaceAll(rel, `"$s"`, s))
			}
			for _, p := range row.Paths {
				planWrite(t, file(p, session), "the session's")
				planWrite(t, file(p, other), "the other session's")
			}
			if _, errText, code := codexShell(t, home, "s="+session+"\n"+planDrop(runner, paths)+"\n"); code != 0 {
				t.Fatalf("the drop exited %d: %s", code, errText)
			}
			for _, p := range row.Paths {
				if _, err := os.Stat(file(p, session)); !errors.Is(err, os.ErrNotExist) {
					t.Errorf("the reset session's plan %s stands (%v)", file(p, session), err)
				}
				if _, err := os.Stat(file(p, other)); err != nil {
					t.Errorf("a reset removed another session's plan %s: %v", file(p, other), err)
				}
			}
			// THE GATE'S RESTORE REMOVES THE BOX'S COPY TOO, where the archive
			// holds none: a reset's drop is the one the reset adds.
			drop := planDrop(runner, paths)
			continued := Session{ID: session, Continues: true, Fresh: other}
			kept := strings.Count(gate(continued, paths), drop)
			continued.DropsPlans = true
			if dropped := strings.Count(gate(continued, paths), drop); dropped != kept+1 {
				t.Errorf("%s's gate drops a reset session's plans %d times beyond a kept one's, want once",
					runner, dropped-kept)
			}
		})
	}
}
