package executor

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/prereqtest"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/shellword"
)

// piFixture is a capture of Pi 1.6.0 run with the runner's own extension
// against a stand-in model and bridge (testdata/pi/1.6.0).
func piFixture(t *testing.T, name string) []byte {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "pi", "1.6.0", name))
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// piStream is a fixture's stream as a run's script leaves it: the mark the
// script prints before its harness ([piMarkLine]), then pi's own lines.
func piStream(t *testing.T, name string) []byte {
	t.Helper()
	return append([]byte(piMarkLine()+"\n"), piFixture(t, name+".stream.jsonl")...)
}

// A PI RUN IS HEADLESS AND TRUSTS ITS WORKING DIRECTORY: `--approve`, as a
// person answering pi's prompt, and no switch that stops pi discovering
// extensions, skills, prompt templates or themes; pi's MCP support and the
// run's own extension and skills named; its model and effort as the entry
// names them; and its session opened by its file. Never the brief or the
// system text on its command line (the extension adds the text as a prompt
// section), never `--session-id` (which finds a session only in the directory
// it was made in).
//
// Mutation: leave the working directory untrusted, add a --no-* switch, drop
// an `-e`, or pass the system text as a flag: this goes red.
func TestAPiRunIsHeadlessAndTrustsItsWorkingDirectory(t *testing.T) {
	t.Parallel()
	paths := Paths{Home: "/home/user"}
	req := sandbox.RunRequest{Model: "anthropic/claude-sonnet-4-5", Effort: "high", System: "SEAT TEXT",
		Brief: "BRIEF TEXT", Skills: []sandbox.Skill{{Name: "deploy", Description: "d", Body: "b"}}}
	script := piScript(req, Session{ID: "s-1"}, paths, paths.PiExtension(), time.Second)
	for _, want := range []string{
		`pi --mode json -p --approve --model 'anthropic/claude-sonnet-4-5' --thinking 'high' -e '/home/user/.crewlet/pi/extension.mjs' --skill '/home/user/.crewlet/pi/skills' --skill '/home/user/.crewlet/pi/checkout-skills' "$@"`,
		`set -- "$@" --session "$f"`, `f='/home/user/.pi/sessions/s-1.jsonl'`,
		`printf '%s\n' '{"type":"crewlet.extension"}'`,
	} {
		if !strings.Contains(script, want) {
			t.Errorf("the script lacks %q:\n%s", want, script)
		}
	}
	for _, never := range []string{"SEAT TEXT", "BRIEF TEXT", "--append-system-prompt", "--session-id", "--no-approve",
		"--no-extensions", "--no-skills", "--no-prompt-templates", "--no-themes"} {
		if strings.Contains(script, never) {
			t.Errorf("the script holds %q", never)
		}
	}
	pinned := map[string]string{}
	for _, p := range (Pi{}).Pins(t.Context(), req, paths) {
		pinned[p.Name] = p.Value
	}
	if pinned["PI_CODING_AGENT_DIR"] != "/home/user/.pi/agent" || pinned["PI_OFFLINE"] != "1" {
		t.Errorf("pins = %v", pinned)
	}
}

// piGate runs the script's session gate for session in a home of its own,
// from a working directory of its own, and is what it settled: s, k, w, and
// the arguments it handed pi.
func piGate(t *testing.T, home, cwd, release string, session Session) []string {
	t.Helper()
	settled, unchecked := piGateUnder(t, os.Getenv("PATH"), home, cwd, release, session)
	if unchecked != "" {
		t.Fatalf("the gate left the session unchecked: %s", unchecked)
	}
	return settled
}

// piGateUnder is [piGate] with its programs found on path, and what the gate
// says it could not check.
func piGateUnder(t *testing.T, path, home, cwd, release string, session Session) (settled []string, unchecked string) {
	t.Helper()
	paths := Paths{Home: home}
	script := "v=" + shellword.Quote(release) + "\n" + piReleaseParse() + piHeader + "set --\n" +
		piSessionGate(session, paths, false) +
		`printf '%s\n' "$u" "$s" "$k" "$w" "$@"` + "\n"
	cmd := exec.Command("sh", "-c", script) //nolint:gosec // the runner's own script
	cmd.Dir = cwd
	cmd.Env = append(os.Environ(), "PATH="+path)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("the gate failed: %v\n%s", err, stderr.String())
	}
	said := strings.Split(strings.TrimSuffix(string(out), "\n"), "\n")
	return said[1:], said[0]
}

// piGateTools fails or skips t where a program the session gate runs is not
// here.
func piGateTools(t *testing.T) {
	t.Helper()
	for _, tool := range []string{"sh", "tar", "gzip", "cksum", "sed", "date", "node"} {
		prereqtest.OnPath(t, tool, "the Pi session gate runs under sh with it", "install it")
	}
}

// piArchive is a carried archive of session's file holding body.
func piArchive(t *testing.T, session string, body []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	if err := tw.WriteHeader(&tar.Header{Name: ".pi/sessions/" + session + ".jsonl", Mode: 0o644,
		Size: int64(len(body)), Typeflag: tar.TypeReg}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write(body); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// A NEW PI SESSION'S FILE IS ITS HEADER ALONE, under the id the runner minted
// and naming the run's working directory; a CARRIED SESSION IS RESTORED INTO
// THIS BOX'S WORKING DIRECTORY, its header written again naming it (pi
// continues a session only where its header says it was) and every other line
// as carried, its digest recorded; and a session neither held nor carried
// starts the minted fresh one and says why.
//
// Mutation: restore the file as carried, keep the old header's directory, or
// continue a session the box does not hold: this goes red.
func TestAPiSessionOpensInTheBoxsWorkingDirectory(t *testing.T) {
	t.Parallel()
	piGateTools(t)
	const id = "22222222-2222-4222-8222-222222222222"
	cwd := t.TempDir()
	header := func(t *testing.T, file string) (map[string]any, []string) {
		t.Helper()
		raw, err := os.ReadFile(file) //nolint:gosec // the gate's own file
		if err != nil {
			t.Fatal(err)
		}
		lines := strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n")
		var h map[string]any
		if err := json.Unmarshal([]byte(lines[0]), &h); err != nil {
			t.Fatalf("the header %q: %v", lines[0], err)
		}
		return h, lines[1:]
	}

	t.Run("new", func(t *testing.T) {
		home := t.TempDir()
		got := piGate(t, home, cwd, "1.6.0", Session{ID: id})
		file := Paths{Home: home}.PiSessionFile(id)
		if !slices.Equal(got, []string{id, "no", "", "--session", file}) {
			t.Fatalf("the gate settled %q", got)
		}
		h, rest := header(t, file)
		if h["id"] != id || h["cwd"] != cwd || h["type"] != "session" || h["version"] != 3.0 || len(rest) != 0 {
			t.Fatalf("the new session's file opens %v and holds %d lines more", h, len(rest))
		}
	})
	t.Run("carried", func(t *testing.T) {
		home := t.TempDir()
		paths := Paths{Home: home}
		if err := os.MkdirAll(paths.WorkDir(), 0o700); err != nil {
			t.Fatal(err)
		}
		carried := piFixture(t, "steered.session.jsonl")
		if err := os.WriteFile(paths.SessionCarried(), piArchive(t, id, carried), 0o600); err != nil {
			t.Fatal(err)
		}
		got := piGate(t, home, cwd, "1.6.0", Session{ID: id, Continues: true, Fresh: "fresh-1"}.by(piSupported()))
		if !slices.Equal(got, []string{id, "yes", "", "--session", paths.PiSessionFile(id)}) {
			t.Fatalf("the gate settled %q", got)
		}
		h, rest := header(t, paths.PiSessionFile(id))
		if h["id"] != id || h["cwd"] != cwd {
			t.Fatalf("the restored file opens %v, want this box's directory %s", h, cwd)
		}
		want := strings.Split(strings.TrimSuffix(string(carried), "\n"), "\n")[1:]
		if !slices.Equal(rest, want) {
			t.Fatal("the restored file's lines after the header differ from those carried")
		}
		digests, err := os.ReadFile(paths.SessionDigests())
		if err != nil || !strings.HasPrefix(string(digests), id+" ") {
			t.Fatalf("the digests read %q (%v)", digests, err)
		}
	})
	carried := func(t *testing.T) Paths {
		t.Helper()
		paths := Paths{Home: t.TempDir()}
		if err := os.MkdirAll(paths.WorkDir(), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(paths.SessionCarried(), piArchive(t, id, piFixture(t, "steered.session.jsonl")),
			0o600); err != nil {
			t.Fatal(err)
		}
		return paths
	}
	held := func(t *testing.T) Paths {
		t.Helper()
		paths := Paths{Home: t.TempDir()}
		for path, body := range map[string]string{
			paths.PiSessionFile(id):    string(piFixture(t, "steered.session.jsonl")),
			paths.WorkDir() + "/.keep": "",
		} {
			if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		return paths
	}
	fresh := func(t *testing.T, got []string, paths Paths, releases ...string) {
		t.Helper()
		if len(got) != 5 || got[0] != "fresh-1" || got[1] != "no" || got[4] != paths.PiSessionFile("fresh-1") {
			t.Fatalf("the gate settled %q, want the fresh session", got)
		}
		for _, r := range releases {
			if !strings.Contains(got[2], r) {
				t.Errorf("why %q does not name %s", got[2], r)
			}
		}
	}
	t.Run("a newer box continues", func(t *testing.T) {
		paths := carried(t)
		got := piGate(t, paths.Home, cwd, "1.7.0", Session{ID: id, Continues: true, Fresh: "fresh-1"}.by("1.6.0"))
		if !slices.Equal(got, []string{id, "yes", "", "--session", paths.PiSessionFile(id)}) {
			t.Fatalf("the gate settled %q", got)
		}
	})
	t.Run("a copy a newer release wrote starts fresh", func(t *testing.T) {
		paths := held(t)
		fresh(t, piGate(t, paths.Home, cwd, "1.6.0", Session{ID: id, Continues: true, Fresh: "fresh-1"}.by("1.7.0")), paths,
			"1.6.0", "1.7.0")
	})
	t.Run("a pre-release box starts fresh", func(t *testing.T) {
		paths := carried(t)
		fresh(t, piGate(t, paths.Home, cwd, "1.6.0-rc.1", Session{ID: id, Continues: true, Fresh: "fresh-1"}.by(piSupported())), paths)
	})
	t.Run("a copy with no release recorded starts fresh", func(t *testing.T) {
		paths := held(t)
		fresh(t, piGate(t, paths.Home, cwd, "1.6.0", Session{ID: id, Continues: true, Fresh: "fresh-1"}), paths)
	})
	t.Run("the box's own copy on the release continues", func(t *testing.T) {
		paths := held(t)
		got := piGate(t, paths.Home, cwd, "1.6.0", Session{ID: id, Continues: true, Fresh: "fresh-1"}.by(piSupported()))
		if !slices.Equal(got, []string{id, "yes", "", "--session", paths.PiSessionFile(id)}) {
			t.Fatalf("the gate settled %q", got)
		}
	})
	t.Run("neither", func(t *testing.T) {
		home := t.TempDir()
		if err := os.MkdirAll(Paths{Home: home}.WorkDir(), 0o700); err != nil {
			t.Fatal(err)
		}
		got := piGate(t, home, cwd, "1.6.0", Session{ID: id, Continues: true, Fresh: "fresh-1"}.by(piSupported()))
		if len(got) != 5 || got[0] != "fresh-1" || got[1] != "no" || !strings.Contains(got[2], "not in this box") ||
			got[4] != (Paths{Home: home}).PiSessionFile("fresh-1") {
			t.Fatalf("the gate settled %q", got)
		}
	})
}

// A PI COPY STANDING BY FOR AN ARCHIVE THAT CANNOT BE RESTORED is held to the
// release that wrote it, not the archive's: one a newer Pi wrote, in a box
// downgraded since, is not taken up in the archive's place.
//
// Mutation: let the copy stand by whoever wrote it, and the first row goes red.
func TestAPiCopyStandingByIsHeldToTheReleaseThatWroteIt(t *testing.T) {
	t.Parallel()
	piGateTools(t)
	const id = "22222222-2222-4222-8222-222222222222"
	for writer, want := range map[string][]string{
		"99.0.0":      {"fresh-1", "no", "its archive could not be restored"},
		piSupported(): {id, "yes", ""},
	} {
		t.Run(writer, func(t *testing.T) {
			t.Parallel()
			paths := Paths{Home: t.TempDir()}
			for path, body := range map[string][]byte{
				paths.PiSessionFile(id): piFixture(t, "steered.session.jsonl"),
				paths.SessionCarried():  []byte("no archive"),
			} {
				if err := errors.Join(os.MkdirAll(filepath.Dir(path), 0o700), os.WriteFile(path, body, 0o600)); err != nil {
					t.Fatal(err)
				}
			}
			session := Session{ID: id, Continues: true, Fresh: "fresh-1", Writer: writer, CarriedWriter: piSupported()}
			got, said := piGateUnder(t, os.Getenv("PATH"), paths.Home, t.TempDir(), piSupported(), session)
			if len(got) < 3 || !slices.Equal(got[:3], want) {
				t.Errorf("the gate settled %q and says %q, want %q", got, said, want)
			}
		})
	}
}

// A PI SESSION IS CONTINUED ONLY WHERE PI READS ALL OF IT, the box's own copy
// as much as a carried archive's: one whose header pi refuses, or that lost a
// message on the way from its last entry to its root, gives way to the other,
// which the run says unless both end alike, and else to a fresh session that says
// why. What loses no message is no damage, a break past the first of them or past
// what the newest compaction kept included, whose tools the run then names.
//
// Mutation: check one copy, the header or the chain alone, or the header by its
// id's text; take a break past what was kept, or above the first message, for
// damage, or any other for none; name no tools, the compaction's own alone, or none as off;
// leave the box's own copy where the archive is not restored but not damaged;
// start at a line that does not parse; say an earlier copy never or always: red.
func TestAPiSessionIsContinuedOnlyWhereItIsWhole(t *testing.T) {
	t.Parallel()
	piGateTools(t)
	const id = "22222222-2222-4222-8222-222222222222"
	cwd, session := t.TempDir(), Session{ID: id, Continues: true, Fresh: "fresh-1"}.by(piSupported())
	whole := piFixture(t, "steered.session.jsonl")
	// The fixture's lines with the one numbered n, from 1, put as edit says;
	// "" leaves it out.
	edited := func(record []byte, n int, edit func(line string) string) []byte {
		lines := strings.SplitAfter(string(record), "\n")
		if lines[n-1] = edit(strings.TrimSuffix(lines[n-1], "\n")); lines[n-1] != "" {
			lines[n-1] += "\n"
		}
		return []byte(strings.Join(lines, ""))
	}
	replaced := func(old, repl string) func(string) string {
		return func(line string) string {
			if strings.Count(line, old) != 1 {
				t.Fatalf("the line %.80q does not hold %q once", line, old)
			}
			return strings.Replace(line, old, repl, 1)
		}
	}
	half := func(line string) string { return line[:len(line)/2] }
	gone := func(string) string { return "" }
	twice := edited(piFixture(t, "compacted-twice.session.jsonl"), 1,
		replaced("3f1c2a4e-5b00-4c00-8000-000000000001", id))
	// box is a home holding own, "" for none, as this box's copy, and carried,
	// "" for none, as the archive handed to the run; before, whether the box
	// has restored that archive already.
	box := func(t *testing.T, own, carried []byte, before bool) Paths {
		t.Helper()
		paths := Paths{Home: t.TempDir()}
		for _, dir := range []string{paths.WorkDir(), paths.PiSessions()} {
			if err := os.MkdirAll(dir, 0o700); err != nil {
				t.Fatal(err)
			}
		}
		write := func(path string, body []byte) {
			if err := os.WriteFile(path, body, 0o600); err != nil {
				t.Fatal(err)
			}
		}
		if before {
			write(paths.SessionCarried(), piArchive(t, id, carried))
			piGate(t, paths.Home, cwd, piSupported(), session)
		}
		if carried != nil {
			write(paths.SessionCarried(), piArchive(t, id, carried))
		}
		if own != nil {
			write(paths.PiSessionFile(id), own)
		}
		return paths
	}
	continues := func(t *testing.T, paths Paths, want []byte, says string, args ...string) {
		t.Helper()
		got, said := piGateUnder(t, os.Getenv("PATH"), paths.Home, cwd, piSupported(), session)
		if !slices.Equal(got, append([]string{id, "yes", "", "--session", paths.PiSessionFile(id)}, args...)) || said != says {
			t.Fatalf("the gate settled %q and says %q, want the session continued and %q", got, said, says)
		}
		held, err := os.ReadFile(paths.PiSessionFile(id))
		if err != nil {
			t.Fatal(err)
		}
		_, held, _ = bytes.Cut(held, []byte("\n"))
		if _, want, _ = bytes.Cut(want, []byte("\n")); !bytes.Equal(held, want) {
			t.Errorf("the session's lines after its header are not those of the copy to continue:\n%s",
				firstApart(string(held), string(want)))
		}
	}
	fresh := func(t *testing.T, paths Paths, why string) {
		t.Helper()
		if got := piGate(t, paths.Home, cwd, piSupported(), session); !slices.Equal(got,
			[]string{"fresh-1", "no", why, "--session", paths.PiSessionFile("fresh-1")}) {
			t.Fatalf("the gate settled %q, want a fresh session because %q", got, why)
		}
	}
	for name, damaged := range map[string][]byte{
		"a header that is another record": edited(whole, 1, func(string) string { return `{"crewlet":1}` }),
		"a header cut after its id": edited(whole, 1, func(line string) string {
			return strings.TrimSuffix(line, "}")
		}),
		"another session's header":                             edited(whole, 1, replaced(id, "33333333-3333-4333-8333-333333333333")),
		"a header of another type holding its id":              edited(whole, 1, replaced(`"type":"session"`, `"type":"sessio"`)),
		"a line cut in half":                                   edited(whole, 7, half),
		"a line missing":                                       edited(whole, 7, gone),
		"a last entry whose parent is missing":                 edited(whole, 15, replaced(`"parentId":"1737cce8"`, `"parentId":"deadbeef"`)),
		"a line missing between a compaction and what it kept": edited(twice, 20, gone),
		"the first message missing":                            edited(whole, 5, gone),
		// pi writes null for a root, and drops what is before one that says nothing.
		"an entry that names no parent": edited(whole, 7, func(line string) string {
			return regexp.MustCompile(`"parentId":"[0-9a-f]+",`).ReplaceAllString(line, "")
		}),
		// pi ends on it before any request.
		"a message entry that holds nothing": edited(whole, 7, replaced(`"message":{`, `"message":null,"was":{`)),
		"a line a compaction kept missing above the first message": edited(edited(twice, 22,
			replaced(`"firstKeptEntryId":"59dd48fa"`, `"firstKeptEntryId":"6bef7a09"`)), 3, gone),
		// The file's first message is a system message here, a later one's.
		"every line up to a later system message missing": slices.Concat(whole[:bytes.IndexByte(whole, '\n')+1],
			piTreeLine("message", "cccc0001", "deadbeef", `"message":{"role":"system","content":"","sections":{"cwd":"c"}}`)),
		"tools pi cannot be named": slices.Concat(edited(twice, 7, gone), piTreeLine("message", "cccc0001", "6e891265",
			`"message":{"role":"system","content":"","toolsAdded":[{"name":"a,b"}]}`)),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			fresh(t, box(t, damaged, nil, false), "its copy in this box is damaged, and no archive of it was carried here")
			says := piEarlier
			if lines := bytes.SplitAfter(whole, []byte("\n")); bytes.HasSuffix(damaged, lines[len(lines)-2]) {
				says = ""
			}
			continues(t, box(t, damaged, whole, true), whole, says)
			later := piTreeLine("message", "cccc0002", "01011f0d", `"message":{"role":"user","content":"since then"}`)
			continues(t, box(t, slices.Concat(damaged, later), whole, true), whole, piEarlier)
			fresh(t, box(t, nil, damaged, false), "its archive is damaged")
			// THE ARCHIVE DAMAGED and the box's own copy whole.
			if says != "" {
				says = piBehind
			}
			continues(t, box(t, whole, damaged, false), whole, says)
			fresh(t, box(t, damaged, damaged, false), "its copy in this box is damaged, and its archive is damaged")
		})
	}
	for name, read := range map[string][]byte{
		"whole":                     whole,
		"compacted twice":           twice,
		"a torn last line":          whole[:len(whole)-100],
		"a torn line, ended":        edited(whole, 15, half),
		"a message of a role alone": edited(whole, 7, replaced(`"message":{`, `"message":{"role":"assistant"},"was":{`)),
		"a header of version 99":    edited(whole, 1, replaced(`"version":3`, `"version":99`)),
		"a tree moved back":         piMovedTree(twice, "c4c6fcf4"),
		"a separator inside a text": edited(whole, 7, replaced(`"message":{`, `"was":"`+"\u2028"+`","message":{`)),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			continues(t, box(t, read, nil, false), read, "")
			continues(t, box(t, nil, read, false), read, "")
		})
	}
	// ENTRIES PI LEAVES OUT ARE COUNTED, those the model would be told: never one
	// a compaction summarized, nor one of a kind pi knows and tells nobody of.
	for name, c := range map[string]struct {
		read  []byte
		count int
	}{
		"an entry of unknown type":           {piOtherKinds(whole, 7, 7), 1},
		"three of them":                      {piOtherKinds(whole, 7, 9), 3},
		"one a compaction summarized":        {piOtherKinds(twice, 7, 7), 0},
		"an entry of a kind that tells none": {slices.Concat(whole, piTreeLine("usage", "cccc0003", "01011f0d", `"kind":"cache_warm"`)), 0},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			says := ""
			if c.count > 0 {
				says = piUnknownKinds + strconv.Itoa(c.count)
			}
			continues(t, box(t, c.read, nil, false), c.read, says)
			continues(t, box(t, nil, c.read, false), c.read, says)
		})
	}
	// NOTHING LEFT TO TELL IS NO SESSION: with every entry past the prompt of a kind pi
	// does not know it is damaged, until it holds one message, which it is continued with.
	t.Run("every entry but the prompt of a kind pi does not know", func(t *testing.T) {
		t.Parallel()
		untold := piOtherKinds(whole, 6, 1000)
		told := slices.Concat(untold, piTreeLine("message", "cccc0002", "01011f0d", `"message":{"role":"user","content":"since then"}`))
		fresh(t, box(t, untold, nil, false), "its copy in this box is damaged, and no archive of it was carried here")
		fresh(t, box(t, nil, untold, false), "its archive is damaged")
		continues(t, box(t, untold, whole, true), whole, piEarlier)
		continues(t, box(t, whole, untold, false), whole, piBehind)
		continues(t, box(t, told, whole, true), told, piUnknownKinds+strconv.Itoa(bytes.Count(whole, []byte("\n"))-5))
	})
	// compactedTo is twice with its newest compaction's tools, its session's then,
	// those named, broken before what it kept.
	compactedTo := func(tools ...string) []byte {
		return edited(edited(twice, 22, func(line string) string {
			var entry map[string]any
			if err := json.Unmarshal([]byte(line), &entry); err != nil {
				t.Fatal(err)
			}
			added := []map[string]string{}
			for _, name := range tools {
				added = append(added, map[string]string{"name": name})
			}
			entry["systemMessage"].(map[string]any)["toolsAdded"] = added
			out, err := json.Marshal(entry)
			if err != nil {
				t.Fatal(err)
			}
			return string(out)
		}), 7, gone)
	}
	// NO MESSAGE LOST: above the file's first message nothing pi sends, and before
	// what a compaction kept only tools, those the session had at its end.
	later := func(message string) []byte {
		return piTreeLine("message", "cccc0001", "6e891265", `"message":{"role":"system","content":""`+message+`}`)
	}
	for name, c := range map[string]struct {
		read  []byte
		tools string
	}{
		"the first line after the header missing": {read: edited(whole, 2, gone)},
		"the thinking level missing":              {read: edited(whole, 3, gone)},
		"an extension's first entry missing":      {read: edited(whole, 4, gone)},
		"the first line of a compacted session":   {read: edited(twice, 2, gone)},
		"before what a compaction kept":           {read: edited(twice, 7, gone), tools: "+read,+bash,+edit,+write,-powershell,-grep,-find,-ls"},
		"a later prompt": {read: slices.Concat(edited(twice, 7, gone), later(`,"sections":{"cwd":"c"}`)),
			tools: "+read,+bash,+edit,+write,-powershell,-grep,-find,-ls"},
		// Nothing after the break says so, and pi would start from its own four.
		"tools taken away before the compaction": {read: compactedTo("read", "edit"),
			tools: "+read,+edit,-bash,-powershell,-write,-grep,-find,-ls"},
		"every tool taken away before it": {read: compactedTo(),
			tools: "-read,-bash,-powershell,-edit,-write,-grep,-find,-ls"},
		"a tool taken away and one added since": {read: slices.Concat(edited(twice, 7, gone),
			later(`,"toolsRemoved":[{"name":"bash"}],"toolsAdded":[{"name":"mcp__crewlet__late_tool"}]`)),
			tools: "+read,+edit,+write,+mcp__crewlet__late_tool,-bash,-powershell,-grep,-find,-ls"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var args []string
			if c.tools != "" {
				args = []string{"--tools", c.tools}
			}
			continues(t, box(t, c.read, nil, false), c.read, "", args...)
			continues(t, box(t, nil, c.read, false), c.read, "", args...)
		})
	}
	// NOT RESTORED, whatever the reason, is not lost: the box's own copy goes on.
	bin := t.TempDir()
	for _, tool := range []string{"sh", "node", "gzip", "cksum", "sed", "date", "cat", "grep", "head", "tail", "mkdir", "mv", "rm"} {
		at := prereqtest.OnPath(t, tool, "the Pi session gate runs it", "install it")
		if err := os.Symlink(at, filepath.Join(bin, tool)); err != nil {
			t.Fatal(err)
		}
	}
	archive := piArchive(t, id, whole)
	for name, c := range map[string]struct {
		carried []byte
		path    string
		why     string
	}{
		"an archive cut short":  {archive[:len(archive)/2], os.Getenv("PATH"), "its archive could not be restored"},
		"a file that is none":   {[]byte("no archive"), os.Getenv("PATH"), "its archive could not be restored"},
		"a box that has no tar": {archive, bin, "this box has no tar and gzip to restore its archive with"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			for _, own := range []struct {
				copy []byte
				want []string
				says string
			}{
				{whole, []string{id, "yes", ""}, piBehind},
				{nil, []string{"fresh-1", "no", c.why}, ""},
				{edited(whole, 7, gone), []string{"fresh-1", "no", "its copy in this box is damaged, and " + c.why}, ""},
			} {
				paths := box(t, own.copy, nil, false)
				if err := os.WriteFile(paths.SessionCarried(), c.carried, 0o600); err != nil {
					t.Fatal(err)
				}
				got, says := piGateUnder(t, c.path, paths.Home, cwd, piSupported(), session)
				if want := append(own.want, "--session", paths.PiSessionFile(own.want[0])); !slices.Equal(got, want) || says != own.says {
					t.Errorf("the gate settled %q and says %q, want %q and %q", got, says, want, own.says)
				}
			}
		})
	}
	// THREE ANSWERS: a check that could not be made gives up no session.
	t.Run("unchecked", func(t *testing.T) {
		t.Parallel()
		bin := t.TempDir()
		writeHostProgram(t, filepath.Join(bin, "node"), []byte("#!/bin/sh\nexit 1\n"), 0o700)
		paths := box(t, edited(whole, 7, gone), nil, false)
		got, unchecked := piGateUnder(t, bin+":"+os.Getenv("PATH"), paths.Home, cwd, piSupported(), session)
		if len(got) != 5 || got[0] != id || got[1] != "yes" || unchecked != piUnchecked {
			t.Fatalf("the gate settled %q, unchecked %q; want the session continued and said unchecked", got, unchecked)
		}
		// One damaged and the other not read: both are said, whichever it is.
		again := slices.Concat(whole, piTreeLine("message", "cccc0003", "01011f0d", `"message":{}`))
		writeHostProgram(t, filepath.Join(bin, "node"), fmt.Appendf(nil, "#!/bin/sh\n[ ! -e %[1]s ] || exit 1\n: > %[1]s\nexit %[2]d\n",
			shellword.Quote(filepath.Join(bin, "asked")), piDamaged), 0o700)
		for before, says := range map[bool]string{true: piEarlier, false: piBehind} {
			if err := os.RemoveAll(filepath.Join(bin, "asked")); err != nil {
				t.Fatal(err)
			}
			paths = box(t, again, whole, before)
			got, unchecked = piGateUnder(t, bin+":"+os.Getenv("PATH"), paths.Home, cwd, piSupported(), session)
			if len(got) != 5 || got[0] != id || got[1] != "yes" || unchecked != piUnchecked+"; "+says {
				t.Fatalf("the gate settled %q, unchecked %q; want the other continued and both said", got, unchecked)
			}
		}
		// A session not continued was not left unchecked: its archive's digest
		// cannot be recorded here.
		writeHostProgram(t, filepath.Join(bin, "node"), []byte("#!/bin/sh\nexit 1\n"), 0o700)
		paths = box(t, nil, whole, false)
		if err := os.MkdirAll(paths.SessionDigests(), 0o700); err != nil {
			t.Fatal(err)
		}
		got, unchecked = piGateUnder(t, bin+":"+os.Getenv("PATH"), paths.Home, cwd, piSupported(), session)
		if len(got) != 5 || got[1] != "no" || unchecked != "" {
			t.Fatalf("the gate settled %q, unchecked %q; want a fresh session and nothing said of it", got, unchecked)
		}
	})
}

// THE TOOLS A BROKEN SESSION NAMES AS OFF ARE THE SUPPORTED RELEASE'S OWN, recorded
// from its `allToolNames`: a release with one more would give it back.
//
// Mutation: drop a name, or move the floor and not the record, and it goes red.
func TestTheToolsNamedAsOffArePisOwn(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile(filepath.Join("testdata", "pi", piSupported(), "tools.json"))
	if err != nil {
		t.Fatalf("record the allToolNames of Pi %s there: %v", piSupported(), err)
	}
	var own []string
	if err := json.Unmarshal(raw, &own); err != nil {
		t.Fatal(err)
	}
	if got := strings.Fields(piTools); !slices.Equal(got, own) {
		t.Errorf("piTools is %q, and Pi %s brings %q", got, piSupported(), own)
	}
}

// A PI RUN'S STREAM SAYS HOW IT ENDED, its exit code never (pi exits 0 on a
// model's error in JSON mode): an answer, the run's own spend summed over its
// requests and its compactions, the least window pi reported; a cap the
// extension enforced; a bridge that offered no tool, or that an mcp.json
// entry stood in for; the provider's error,
// words alone; a resumed run's own request only; an extension that never ran,
// and a cap it did not hold, each a failure whatever the run answered.
//
// Mutation: read success off the last message whatever its stop, drop the
// compaction's usage, or take a run whose extension never ran for one that
// did: this goes red.
func TestAPiRunsStreamSaysHowItEnded(t *testing.T) {
	t.Parallel()
	unarmed := bytes.ReplaceAll(piStream(t, "steered"), []byte(`"customType":"crewlet-armed"`),
		[]byte(`"customType":"another"`))
	redefined := bytes.ReplaceAll(piStream(t, "deadbridge"), []byte(`{"missing":["crewlet"]}`),
		[]byte(`{"redefined":["\"crewlet\" is defined again in /home/u/.pi/agent/mcp.json"]}`))
	for _, tc := range []struct {
		name                string
		stream              []byte
		success, capped     bool
		says, text          string
		input, output, turn int
		window              int64
	}{
		{name: "tools", stream: piStream(t, "tool"), success: true, text: "Finished the tool tour.",
			input: 848, output: 96, turn: 8, window: 200000},
		{name: "a note answered", stream: piStream(t, "steered"), success: true, text: "Final answer of notes1.",
			input: 318, output: 36, turn: 3, window: 200000},
		{name: "compacted", stream: piStream(t, "compacted"), success: true, text: "Final after compaction.",
			input: 7512, output: 64, turn: 3, window: 8000},
		{name: "resumed", stream: piStream(t, "resumed"), success: true,
			text: "Hello from the stub, plain answer.", input: 106, output: 12, turn: 1, window: 200000},
		{name: "capped", stream: piStream(t, "capped"), capped: true, says: "turn cap of 1",
			input: 106, output: 12, turn: 1, window: 200000},
		{name: "a dead bridge", stream: piStream(t, "deadbridge"), says: "no tool of crewlet was offered",
			window: 200000},
		{name: "a redefined bridge", stream: redefined,
			says: `"crewlet" is defined again in /home/u/.pi/agent/mcp.json, which pi uses in place`, window: 200000},
		{name: "a rate limit", stream: piStream(t, "ratelimit"), says: `429 {"type":"error","error":{"type":"rate_limit_error"`,
			turn: 1, window: 200000},
		{name: "an extension that never ran", stream: unarmed, says: "extension never ran", text: "Final answer of notes1.",
			input: 318, output: 36, turn: 3, window: 200000},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dec := &piEvents{}
			got := decodeAll(dec, tc.stream)
			if got.Success != tc.success || got.StoppedAtCap != tc.capped || !strings.Contains(got.Error, tc.says) ||
				got.Text != tc.text {
				t.Fatalf("result = success %v, capped %v, error %q, text %q", got.Success, got.StoppedAtCap,
					got.Error, got.Text)
			}
			if got.InputTokens != tc.input || got.OutputTokens != tc.output || got.Turns != tc.turn {
				t.Errorf("spend = %d in, %d out, %d turns; want %d, %d, %d", got.InputTokens, got.OutputTokens,
					got.Turns, tc.input, tc.output, tc.turn)
			}
			if w := dec.reportedWindow(); w != tc.window {
				t.Errorf("window = %d, want %d", w, tc.window)
			}
		})
	}
}

// piSessionLines is a fixture session's lines, each decoded.
func piSessionLines(t *testing.T, name string) []map[string]any {
	t.Helper()
	var out []map[string]any
	for l := range bytes.Lines(piFixture(t, name)) {
		var m map[string]any
		if err := json.Unmarshal(l, &m); err != nil {
			t.Fatal(err)
		}
		out = append(out, m)
	}
	return out
}

// piJoin is lines as a session file, each ended in a break.
func piJoin(t *testing.T, lines []map[string]any) []byte {
	t.Helper()
	var b bytes.Buffer
	for _, l := range lines {
		raw, err := json.Marshal(l)
		if err != nil {
			t.Fatal(err)
		}
		b.Write(raw)
		b.WriteByte('\n')
	}
	return b.Bytes()
}

// piNoteAt is the index of the line holding the note handed over under inbox.
func piNoteAt(t *testing.T, lines []map[string]any, inbox string) int {
	t.Helper()
	for i, l := range lines {
		if d, ok := l["details"].(map[string]any); ok && d["inbox"] == inbox {
			return i
		}
	}
	t.Fatalf("no note under %s", inbox)
	return -1
}

// A PI NOTE IS HELD ONLY WHERE THE SESSION'S ACTIVE BRANCH SHOWS AN ANSWER AFTER
// IT, with no compaction between (which leaves it only inside a summary) and no
// edit taking it out first: handed over mid-run or at the finish and answered,
// held, a resumed session's too; killed before the answer, answered only by an
// error, folded by a compaction, on a branch the session left, or edited out,
// not held, so it is served again. A last line cut off decides nothing.
//
// Mutation: hold a note on its record alone, ignore compactions, read the file
// in order rather than along its branch, count a torn last line, or drop an
// entry whose details are of another shape: this goes red.
func TestAPiNoteIsHeldOnlyByAnAnswerOnItsBranch(t *testing.T) {
	t.Parallel()
	steered := piSessionLines(t, "steered.session.jsonl")
	at := piNoteAt(t, steered, "inbox-steer-1")
	answer := at + 1
	if role := steered[answer]["message"].(map[string]any)["role"]; role != "assistant" {
		t.Fatalf("the line after the note is %v, not its answer", role)
	}
	withStop := func(stop string) []byte {
		lines := piSessionLines(t, "steered.session.jsonl")
		lines[answer]["message"].(map[string]any)["stopReason"] = stop
		return piJoin(t, lines[:answer+1])
	}
	offBranch := func() []byte {
		lines := piSessionLines(t, "steered.session.jsonl")[:answer+1]
		lines[answer]["parentId"] = lines[at]["parentId"]
		return piJoin(t, lines)
	}
	edited := func() []byte {
		lines := piSessionLines(t, "steered.session.jsonl")[:answer+1]
		edit := map[string]any{"type": "context_edit", "id": "edit0001", "parentId": lines[at]["id"],
			"targetId": lines[at]["id"], "replacement": nil}
		lines[answer]["parentId"] = "edit0001"
		return piJoin(t, append(lines[:answer], edit, lines[answer]))
	}
	foreign := func() []byte {
		lines := piSessionLines(t, "steered.session.jsonl")[:answer+1]
		other := map[string]any{"type": "custom_message", "customType": "another", "id": "other001",
			"parentId": lines[at]["id"], "content": "x", "details": "not an object", "data": []any{1}}
		lines[answer]["parentId"] = "other001"
		return piJoin(t, append(lines[:answer], other, lines[answer]))
	}
	whole := piJoin(t, steered[:answer+1])
	for _, tc := range []struct {
		name   string
		record []byte
		inbox  string
		held   bool
	}{
		{name: "answered mid-run", record: piFixture(t, "steered.session.jsonl"), inbox: "inbox-steer-1", held: true},
		{name: "answered at the finish", record: piFixture(t, "settled.session.jsonl"), inbox: "inbox-final-1", held: true},
		{name: "carried and resumed", record: piFixture(t, "resumed.session.jsonl"), inbox: "inbox-steer-1", held: true},
		{name: "folded by a compaction", record: piFixture(t, "compacted.session.jsonl"), inbox: "inbox-comp-1"},
		{name: "killed before the answer", record: piJoin(t, steered[:at+1]), inbox: "inbox-steer-1"},
		{name: "answered by an error", record: withStop("error"), inbox: "inbox-steer-1"},
		{name: "answered by an abort", record: withStop("aborted"), inbox: "inbox-steer-1"},
		{name: "answered then cut off", record: whole[:len(whole)-1], inbox: "inbox-steer-1"},
		{name: "answered, the line whole", record: whole, inbox: "inbox-steer-1", held: true},
		{name: "answered on another branch", record: offBranch(), inbox: "inbox-steer-1"},
		{name: "edited out before the answer", record: edited(), inbox: "inbox-steer-1"},
		{name: "another extension's entry between", record: foreign(), inbox: "inbox-steer-1", held: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := piNotesHeld(t.Context(), bytes.NewReader(tc.record),
				[]ServedTake{{InboxID: tc.inbox}, {InboxID: "never-served"}}, nil)
			if err != nil {
				t.Fatal(err)
			}
			if held := slices.Equal(inboxesOf(got), []string{tc.inbox}); held != tc.held || (!tc.held && len(got) != 0) {
				t.Fatalf("held = %v, want %v held", got, tc.held)
			}
		})
	}
}

// A PI RUN'S EXTENSION IS WRITTEN WITH THE RUN'S OWN WIRING: every engine
// server registered and the tool bridge's own required, the notes route, the
// cap, the seat's system text told of notes, each skill by the absolute path it
// is written at with the name it is listed under; the session record, which says
// whether the run continues one; a fresh session's copy with the job's other
// token; and the mcp.json files whose entry would stand in for
// one of its servers, which the extension checks at the first turn.
//
// Mutation: leave the fresh copy on the continued token, drop the required
// bridge, drop the mcp.json files or the session record, or key a skill by a
// relative path: this goes red.
func TestAPiRunsExtensionCarriesItsOwnWiring(t *testing.T) {
	t.Parallel()
	box := sandbox.NewFakeSandbox("b")
	p := PathsFor(box)
	bridge := func(token string) map[string]sandbox.MCPServer {
		return map[string]sandbox.MCPServer{
			"crewlet": {Name: "crewlet", Transport: sandbox.TransportHTTP, URL: "http://e/mcp/" + token,
				AlwaysLoaded: true, CallTimeout: 90 * time.Second},
			"docs": {Name: "docs", Transport: sandbox.TransportHTTP, URL: "http://e/mcp/" + token + "/docs"},
		}
	}
	steer := func(token string) sandbox.SteerWiring {
		return sandbox.SteerWiring{Server: "crewlet", Tool: "steer", URL: "http://e/mcp/" + token + "/steer"}
	}
	loads := func(token string) sandbox.SkillWiring {
		return sandbox.SkillWiring{Server: "crewlet", Tool: "skill_loaded", URL: "http://e/mcp/" + token + "/skill"}
	}
	req := sandbox.RunRequest{System: "SEAT", MCPServers: bridge("old"), Steer: steer("old"), SkillLoads: loads("old"),
		Limits:      sandbox.Limits{MaxTurns: 7},
		Skills:      []sandbox.Skill{{Name: "deploy", Description: "Deploys.", Body: "Do it."}},
		FreshWiring: &sandbox.Wiring{MCPServers: bridge("new"), Steer: steer("new"), SkillLoads: loads("new")}}
	file, err := (Pi{}).WriteConfig(t.Context(), box, req, Session{}, p)
	if err != nil || file != p.PiExtension() {
		t.Fatalf("WriteConfig = %q, %v", file, err)
	}
	read := func(path string) piExtensionSettings {
		t.Helper()
		raw, err := box.ReadFile(t.Context(), path)
		if err != nil {
			t.Fatal(err)
		}
		_, rest, ok := strings.Cut(string(raw), "const config = ")
		line, _, _ := strings.Cut(rest, "\n")
		var s piExtensionSettings
		if !ok || json.Unmarshal([]byte(line), &s) != nil {
			t.Fatalf("no settings in %s", path)
		}
		return s
	}
	skill := p.PiSkills() + "/crewlet:deploy/SKILL.md"
	for path, token := range map[string]string{p.PiExtension(): "old", p.PiExtensionFresh(): "new"} {
		s := read(path)
		if len(s.Servers) != 2 || s.Servers[0].Name != "crewlet" || s.Servers[0].Config["url"] != "http://e/mcp/"+token ||
			s.Servers[0].Config["exposure"] != "direct" || s.Servers[0].Config["timeout"] != 90.0 {
			t.Errorf("%s registers %+v", path, s.Servers)
		}
		if !slices.Equal(s.Required, []string{"crewlet"}) || s.Cap != 7 || s.Notes != "http://e/mcp/"+token+"/steer" ||
			s.SkillURL != "http://e/mcp/"+token+"/skill" || s.Skills[skill] != "crewlet:deploy" ||
			!strings.HasPrefix(s.System, "SEAT\n\n") || s.Record != p.SessionRecord() ||
			!slices.Equal(s.MCPFiles, []string{p.PiAgentDir() + "/mcp.json", ".pi/mcp.json"}) {
			t.Errorf("%s is written %+v", path, s)
		}
	}
	if body, _ := box.ReadFile(t.Context(), skill); !strings.Contains(string(body), "Do it.") {
		t.Errorf("the skill reads %q", body)
	}
	if mcp, _ := box.ReadFile(t.Context(), p.PiAgentDir()+"/mcp.json"); len(mcp) > 0 {
		t.Errorf("the run wrote the agent directory's own servers")
	}
}

// A BOX ON A PI OLDER THAN THE SUPPORTED RELEASE, OR ON A PRE-RELEASE, IS
// REFUSED AT THE RUN'S START, naming what it printed and the release this
// build supports; a newer one runs. The script's own check, against what a
// stand-in `pi --version` prints, as releaseOf reads it: a pre-release is no
// release at all.
//
// Mutation: drop the check, read a pre-release's leading numbers, or refuse a
// newer release: this goes red.
func TestAPiOlderThanTheSupportedReleaseIsRefusedAtTheStart(t *testing.T) {
	t.Parallel()
	prereqtest.OnPath(t, "sh", "the release check runs under sh", "install it")
	check := piReleaseRead + piReleaseParse() + piReleaseRefusal()
	if !strings.Contains(piScript(sandbox.RunRequest{}, Session{ID: "s"}, Paths{Home: "/h"}, "/h/e.mjs", time.Second),
		check) {
		t.Fatal("the run's script does not hold the release check this case runs")
	}
	for _, tc := range []struct {
		printed string
		runs    bool
	}{{"1.5.2", false}, {"1.6.0", true}, {"1.7.0", true}, {"1.6.0-rc.1", false}, {"1.7.0-rc.1", false}} {
		if releaseOf(tc.printed) == piSupported() && tc.printed != piSupported() {
			t.Errorf("releaseOf(%q) reads as the supported release", tc.printed)
		}
		bin := t.TempDir()
		writeHostProgram(t, filepath.Join(bin, "pi"), []byte("#!/bin/sh\necho "+tc.printed+"\n"), 0o700)
		cmd := exec.Command("sh", "-c", check+"echo started\n") //nolint:gosec // the runner's own script
		cmd.Env = append(os.Environ(), "PATH="+bin+":"+os.Getenv("PATH"))
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		out, err := cmd.Output()
		if runs := err == nil && string(out) == "started\n"; runs != tc.runs {
			t.Errorf("Pi %s: started %v (%v), want %v", tc.printed, runs, err, tc.runs)
		}
		if !tc.runs && (!strings.Contains(stderr.String(), tc.printed) || !strings.Contains(stderr.String(), piSupported())) {
			t.Errorf("Pi %s was refused saying %q", tc.printed, stderr.String())
		}
	}
}

// A CARRIED PI SESSION READS BACK AS ITS TRANSCRIPT: the brief, the model's
// words, each call by its tool and each result named by the call it answers,
// in recorded order, pi's own system messages and the extension's entries
// left out.
//
// Mutation: read a tool result's tool off the result rather than its call, or
// read the extension's entries as words: this goes red.
func TestACarriedPiSessionReadsBackAsItsTranscript(t *testing.T) {
	t.Parallel()
	const session = "11111111-1111-4111-8111-111111111111"
	got, err := newTranscriptBuilder(0, TranscriptReadBounds(), TranscriptFilter{}).decode(t.Context(), Pi{},
		bytes.NewReader(piArchive(t, session, piFixture(t, "tool.session.jsonl"))))
	if err != nil {
		t.Fatal(err)
	}
	var kinds []EntryKind
	for _, e := range got.Entries {
		kinds = append(kinds, e.Kind)
	}
	if len(got.Entries) < 4 || got.Entries[0].Kind != EntryBrief || got.Entries[0].Text != "Do the scripted steps." {
		t.Fatalf("the transcript opens %v", kinds)
	}
	first := got.Entries[1:]
	if first[0].Kind != EntryModel || first[1].Kind != EntryToolCall || first[1].Tool != "bash" ||
		first[2].Kind != EntryToolResult || first[2].Tool != "bash" || !strings.Contains(first[2].Text, "shell-ok") {
		t.Fatalf("the first step reads %+v", first[:3])
	}
	if last := got.Entries[len(got.Entries)-1]; last.Kind != EntryModel || last.Text != "Finished the tool tour." {
		t.Fatalf("the transcript ends %+v", last)
	}
}

// A REUSED PI BOX KEEPS THE HOME'S AGENT DIRECTORY, LESS ITS BIN: before the
// next run only the earlier run's own extension and skills go, with `bin`,
// which pi puts first on the model's shell PATH (a planted `rg` ran for the
// shell's, measured on 1.6.0); the home's extensions, skills, prompts,
// themes, packages, settings, MCP servers, system-prompt and context files,
// provider definitions and login stay as they were, for pi to load.
//
// Mutation: clear a path of the agent directory's other than `bin`, write
// settings.json or mcp.json, or keep `bin` or the run's own: this goes red.
func TestAReusedPiBoxKeepsTheHomesAgentDirectoryLessItsBin(t *testing.T) {
	t.Parallel()
	local, err := sandbox.NewLocal(sandbox.LocalOptions{Placement: sandbox.Direct, StateDir: t.TempDir()})
	if err != nil {
		t.Fatalf("NewLocal: %v", err)
	}
	b, err := local.Create(t.Context(), sandbox.Spec{})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	t.Cleanup(func() { b.Close(t.Context()) })
	p := PathsFor(b)
	a := p.PiAgentDir() + "/"
	kept := []string{"extensions/home.js", "skills/home/SKILL.md", "prompts/p.md", "themes/t.json", "SYSTEM.md",
		"APPEND_SYSTEM.md", "AGENTS.md", "models.json", "trust.json", "npm/x", "git/x", "sessions/x.jsonl",
		"settings.json", "mcp.json", "auth.json"}
	gone := []string{a + "bin/rg", a + "bin/fd", p.PiSkills() + "/crewlet:old/SKILL.md", p.PiExtensionFresh()}
	for _, name := range kept {
		if err := b.WriteFile(t.Context(), a+name, []byte("planted")); err != nil {
			t.Fatal(err)
		}
	}
	for _, path := range gone {
		if err := b.WriteFile(t.Context(), path, []byte("planted")); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := NewPi().ClearArtifacts(t.Context(), b); err != nil {
		t.Fatal(err)
	}
	if _, err := (Pi{}).WriteConfig(t.Context(), b, sandbox.RunRequest{}, Session{}, p); err != nil {
		t.Fatal(err)
	}
	for _, name := range kept {
		if got, err := b.ReadFile(t.Context(), a+name); err != nil || string(got) != "planted" {
			t.Errorf("the home's %s reads %q after the clear (%v), want it kept", name, got, err)
		}
	}
	for _, path := range gone {
		if got, err := b.ReadFile(t.Context(), path); err == nil && len(got) > 0 {
			t.Errorf("%s survived into the next run", path)
		}
	}
}

// PI'S BIN GOES ONLY WHERE THE AGENT DIRECTORY IS KNOWN TO LIE IN THE HOME: one
// outside it, or behind a link the box cannot follow, may hold a person's own
// programs, so its `bin` stands. In the home it goes, one a run left as a link
// as that link, never what it names.
//
// Mutations, each red: remove it wherever the directory lies; count one not
// known to lie inside as inside; judge `bin` itself rather than where it stands.
func TestAPiBinOutsideTheHomeOutlivesTheClear(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		// lay links the agent directory, or its bin, to theirs, which holds bin/rg.
		lay  func(t *testing.T, agent, theirs string)
		gone bool // agent's bin after the clear
	}{
		"the agent directory linked outside": {lay: func(t *testing.T, agent, theirs string) { link(t, theirs, agent) }},
		"its parent linked outside": {lay: func(t *testing.T, agent, theirs string) {
			link(t, theirs, filepath.Join(theirs, "agent"))
			link(t, theirs, filepath.Dir(agent))
		}},
		"a bin linked outside, in the home's directory": {gone: true, lay: func(t *testing.T, agent, theirs string) {
			put(t, agent, "settings.json", "{}")
			link(t, filepath.Join(theirs, "bin"), filepath.Join(agent, "bin"))
		}},
		"the agent directory linked in the home": {gone: true, lay: func(t *testing.T, agent, _ string) {
			inside := filepath.Join(filepath.Dir(filepath.Dir(agent)), "dotfiles")
			put(t, inside, "bin/rg", "a run's\n")
			link(t, inside, agent)
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			box := storesBox(t)
			agent, theirs := PathsFor(box).PiAgentDir(), t.TempDir()
			put(t, theirs, "bin/rg", "a person's\n")
			if err := os.MkdirAll(filepath.Dir(filepath.Dir(agent)), 0o755); err != nil {
				t.Fatal(err)
			}
			c.lay(t, agent, theirs)
			if _, err := NewPi().ClearArtifacts(t.Context(), box); err != nil {
				t.Fatal(err)
			}
			if got := readBoxFile(theirs, "bin/rg"); got != "a person's\n" {
				t.Errorf("the person's bin/rg reads %q after the clear, want it as it stood", got)
			}
			if _, err := os.Lstat(filepath.Join(agent, "bin")); os.IsNotExist(err) != c.gone {
				t.Errorf("the agent directory's bin after the clear: %v, want it gone: %v", err, c.gone)
			}
		})
	}
}

// A PI RUN'S OWN FILES OUTLIVE ANOTHER BOX'S CLEAR: with `~/.pi` one directory
// for two boxes, what the first one's running pi still reads (a skill, the note
// helper, a checkout's state) stands after the second one's clear, whose own
// box's clear removes it.
//
// Mutation, red: keep the run's directory under `~/.pi`.
func TestAPiRunsFilesOutliveAnotherBoxsClear(t *testing.T) {
	t.Parallel()
	shared, first, second := t.TempDir(), storesBox(t), storesBox(t)
	for _, box := range []sandbox.Sandbox{first, second} {
		link(t, shared, filepath.Dir(PathsFor(box).PiAgentDir()))
	}
	p := PathsFor(first)
	files := []string{p.PiExtension(), p.PiSkills() + "/crewlet:deploy/SKILL.md", p.PiNoteHelper(), p.PiCheckouts() + "/nested.json"}
	for _, f := range files {
		put(t, filepath.Dir(f), filepath.Base(f), "the first run's\n")
	}
	for _, c := range []struct {
		clears sandbox.Sandbox
		stands bool
	}{{second, true}, {first, false}} {
		if _, err := NewPi().ClearArtifacts(t.Context(), c.clears); err != nil {
			t.Fatal(err)
		}
		for _, f := range files {
			if _, err := os.Lstat(f); (err == nil) != c.stands {
				t.Errorf("%s after a clear: %v, want it to stand: %v", f, err, c.stands)
			}
		}
	}
}

// THE CLEAR REMOVES NO BIN IT CANNOT PLACE: with the home itself not to be
// entered, where the agent directory lies is unknown, which counts as outside.
//
// Mutation, red: remove it unless it is known to lie outside.
func TestTheClearLeavesABinItCannotPlace(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	p := Paths{Home: home}
	put(t, home, ".pi/agent/bin/rg", "a person's\n")
	script := clearHomeDirs(p)
	known := homeInsideShell(home)
	if !strings.HasPrefix(script, known) {
		t.Fatalf("the clear does not judge by where the home lies:\n%s", script)
	}
	script = homeInsideShell(home+"/none") + strings.TrimPrefix(script, known)
	if out, err := exec.CommandContext(t.Context(), "sh", "-c", script).CombinedOutput(); err != nil { //nolint:gosec // the script under test
		t.Fatalf("the clear's step failed: %v\n%s", err, out)
	}
	if got := readBoxFile(home, ".pi/agent/bin/rg"); got != "a person's\n" {
		t.Errorf("bin/rg reads %q, want it as it stood", got)
	}
}

// A PI REQUEST'S FAILED ATTEMPTS AND THEIR RETRY ARE ONE REQUEST: pi writes
// each failed attempt as an assistant message of its own (`stopReason:
// "error"`) before it retries, and a refused attempt bills nothing, so a 429
// retried into an answer counts once, as does one pi gave up on; an answer
// after it is a request of its own.
//
// Mutation: count every assistant message but an aborted one, or count none of
// a failed request's attempts, and the counts differ.
func TestAPiRequestsFailedAttemptsCountOnce(t *testing.T) {
	t.Parallel()
	msg := func(stop string) string {
		return `{"type":"message_end","message":{"role":"assistant","content":[],"stopReason":"` + stop + `"}}`
	}
	for name, c := range map[string]struct {
		stops []string
		want  int
	}{
		"retried into an answer":     {[]string{"error", "toolUse", "stop"}, 2},
		"retried twice":              {[]string{"toolUse", "error", "error", "stop"}, 2},
		"given up on":                {[]string{"error", "error", "error", "error"}, 1},
		"an answer after a failure":  {[]string{"error", "stop", "error", "stop"}, 2},
		"aborted before its request": {[]string{"toolUse", "aborted"}, 1},
	} {
		lines := []string{`{"type":"session","version":3,"id":"33333333-3333-4333-8333-333333333333"}`}
		for _, s := range c.stops {
			lines = append(lines, msg(s))
		}
		dec := &piEvents{}
		_ = eachLine(strings.NewReader(strings.Join(lines, "\n")), dec, maxLineBytes)
		if dec.Requests() != c.want {
			t.Errorf("%s: %d requests, want %d", name, dec.Requests(), c.want)
		}
	}
}

// A REQUEST NO REPLY OF THE AGENT'S CARRIES IS CHARGED: pi sends its last
// prompt again to keep the provider's cache warm, and an extension may make
// requests of its own, each written as a usage entry; a tool that asked a model
// itself states it on its result; a compaction an extension appends states it on
// its entry; and Crewlet's extension records a branch summary's. Those tokens
// are the run's spend, a usage entry's of whatever kind it is, and neither a
// turn of the agent's nor the prompt the context meter reads.
//
// Mutations, each red: drop the usage case, the tool result's, the appended
// compaction's or the branch summary's; take `cache_warm` alone; count one as a
// request; measure the newest prompt off one.
func TestAPiRunIsChargedTheRequestsNoReplyCarries(t *testing.T) {
	t.Parallel()
	usage := func(kind, tokens string) string {
		return `{"type":"entry_appended","entry":{"type":"usage","id":"f6a7b8c9","parentId":"e5f6a7b8",` +
			`"timestamp":"2026-12-22T09:00:00.000Z","kind":"` + kind + `","provider":"anthropic",` +
			`"model":"claude-sonnet-5-6","usage":` + tokens + `}}`
	}
	lines := []string{
		`{"type":"session","version":3,"id":"33333333-3333-4333-8333-333333333333"}`,
		`{"type":"message_end","message":{"role":"assistant","content":[],"stopReason":"stop",` +
			`"usage":{"input":100,"output":20,"cacheRead":3000,"cacheWrite":400}}}`,
		`{"type":"message_end","message":{"role":"toolResult","toolCallId":"t1","toolName":"codemode",` +
			`"content":[{"type":"text","text":"ok"}],` +
			`"usage":{"input":200,"output":30,"cacheRead":0,"cacheWrite":0},"isError":false}}`,
		`{"type":"message_end","message":{"role":"toolResult","toolCallId":"t2","toolName":"bash",` +
			`"content":[{"type":"text","text":"ok"}],"isError":false}}`,
		usage("cache_warm", `{"input":3,"output":1,"cacheRead":50000,"cacheWrite":7}`),
		usage("review", `{"input":40,"output":5,"cacheRead":600,"cacheWrite":0}`),
		`{"type":"entry_appended","entry":{"type":"usage","id":"a7b8c9d0","kind":"unstated"}}`,
		`{"type":"entry_appended","entry":{"type":"compaction","id":"c9d0e1f2","summary":"s","fromHook":true,` +
			`"usage":{"input":10000,"output":1000,"cacheRead":0,"cacheWrite":0}}}`,
		`{"type":"entry_appended","entry":{"type":"custom","id":"b8c9d0e1","customType":"` + piBranchType + `",` +
			`"data":{"usage":{"input":1000,"output":100,"cacheRead":0,"cacheWrite":0}}}}`,
	}
	dec := &piEvents{}
	if err := eachLine(strings.NewReader(strings.Join(lines, "\n")), dec, maxLineBytes); err != nil {
		t.Fatal(err)
	}
	want := runSpend{input: 11343, output: 1156, cacheRead: 53600, cacheWrite: 407}
	if got, stated := dec.runSpend(); !stated || got != want {
		t.Errorf("the run is charged %+v (stated %v), want %+v", got, stated, want)
	}
	if dec.Requests() != 1 {
		t.Errorf("%d requests counted, want the agent's one", dec.Requests())
	}
	if got := dec.request().measure.Tokens; got != 3500 {
		t.Errorf("the newest prompt measures %d tokens, want the message's 3500", got)
	}
}

// A RECORDED PI RUN IS CHARGED EVERY REQUEST IT MADE, ONCE: a run on 1.11.0 that
// made each kind (six answers, pi's own compaction and an extension's, two warmed
// caches, a tool's own request and a branch summary) is charged what the model
// was asked for in all and what pi's session sums to, and has six turns.
//
// Mutation: drop any kind, or count one twice, and the sum is another.
func TestARecordedPiRunIsChargedEveryRequestOnce(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile(filepath.Join("testdata", "pi", "1.11.0", "spend.stream.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	dec := &piEvents{}
	if err := eachLine(bytes.NewReader(raw), dec, maxLineBytes); err != nil {
		t.Fatal(err)
	}
	want := runSpend{input: 113152, output: 222354, cacheRead: 521456, cacheWrite: 444908}
	if got, stated := dec.runSpend(); !stated || got != want {
		t.Errorf("the run is charged %+v (stated %v), want %+v", got, stated, want)
	}
	if dec.Requests() != 6 {
		t.Errorf("%d requests counted, want the agent's six", dec.Requests())
	}
	if got := dec.request().measure.Tokens; got != 80 {
		t.Errorf("the newest prompt measures %d tokens, want the last answer's 80", got)
	}
}

// piOtherKinds is record with the entries on its lines from through to, the
// header its first, made of a kind pi does not know, their ids kept.
func piOtherKinds(record []byte, from, to int) []byte {
	kind := regexp.MustCompile(`^\{"type":"[a-z_]+"`)
	lines := bytes.SplitAfter(record, []byte("\n"))
	for i := from - 1; i < min(to, len(lines)); i++ {
		lines[i] = kind.ReplaceAll(lines[i], []byte(`{"type":"later"`))
	}
	return bytes.Join(lines, nil)
}
