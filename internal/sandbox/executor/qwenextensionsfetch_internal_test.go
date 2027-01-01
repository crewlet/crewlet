package executor

import (
	"bytes"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/prereqtest"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/shellword"
)

// fetchBox is a box whose helper brings the extensions it lacks as a run's script has it do, its `qwen` the stand-in
// that installs them (qwen_extensions_standin.mjs).
type fetchBox struct {
	t      *testing.T
	home   string // links followed, as Qwen Code says where it is
	saw    string
	node   string
	config qwenHelperConfig
	env    []string
	stuck  bool // what the step installed in can't be removed
}

// newFetchBox is a box with files, each by its path under the home.
func newFetchBox(t *testing.T, files map[string]string) *fetchBox {
	t.Helper()
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	standIn, err := filepath.Abs("qwen_extensions_standin.mjs")
	if err != nil {
		t.Fatal(err)
	}
	b := &fetchBox{t: t, home: home, saw: filepath.Join(home, "saw"),
		node: prereqtest.OnPath(t, "node", "a Qwen Code run's helper and the stand-in it drives run under it",
			"install any current node, as ci.yml does (CONTRIBUTING.md, \"A skip is not a pass\")"),
		config: qwenHelperConfigOf(sandbox.RunRequest{}, Paths{Home: home, Box: "b"})}
	put(t, home, "workspace/made/linked/README.md", "")
	for rel, content := range files {
		put(t, home, rel, content)
	}
	writeHostProgram(t, filepath.Join(home, "bin", "qwen"),
		[]byte("#!/bin/sh\nexec "+shellword.Quote(b.node)+" "+shellword.Quote(standIn)+` "$@"`+"\n"), 0o700)
	return b
}

// step is the helper's, to be started in the directory a run starts in, with no program on its PATH but the box's own:
// a Qwen Code of this machine's is none of a case's.
func (b *fetchBox) step() *exec.Cmd {
	b.t.Helper()
	put(b.t, b.home, "config.json", mustJSON(b.t, b.config))
	helper, err := filepath.Abs("qwen_helper.mjs")
	if err != nil {
		b.t.Fatal(err)
	}
	cmd := exec.CommandContext(b.t.Context(), b.node, helper, "extensions", filepath.Join(b.home, "config.json"))
	cmd.Dir = filepath.Join(b.home, "workspace")
	cmd.Env = append([]string{"HOME=" + b.home, "SAW=" + b.saw, "PATH=" + filepath.Join(b.home, "bin")}, b.env...)
	return cmd
}

// fetch runs the step and answers each extension it says did not come, its name and why.
func (b *fetchBox) fetch() []string {
	b.t.Helper()
	var said bytes.Buffer
	cmd := b.step()
	cmd.Stderr = &said
	out, err := cmd.Output()
	if err != nil || said.Len() != 0 {
		b.t.Fatalf("the step ended with %v and says %q", err, &said)
	}
	if _, err = os.Lstat(b.config.Extensions.Dir); errors.Is(err, os.ErrNotExist) == b.stuck {
		b.t.Errorf("the step left %s (%v), want that %t", b.config.Extensions.Dir, err, b.stuck)
	}
	if len(out) == 0 {
		return nil
	}
	var line struct {
		Type    string
		Missing []struct {
			Name, Why string
			Declared  bool
		}
	}
	if err = json.Unmarshal(out, &line); err != nil || line.Type != qwenExtensionsEvent || bytes.Count(out, []byte("\n")) != 1 {
		b.t.Fatalf("the step prints %q (%v), want one line of %s", out, err, qwenExtensionsEvent)
	}
	var missing []string
	for _, m := range line.Missing {
		missing = append(missing, m.Name+map[bool]string{true: " (declared)"}[m.Declared]+": "+m.Why)
	}
	return missing
}

// asked is what the box's Qwen Code was asked since this was last read, by its words: `extensions` and the rest, what
// it was told on its input and what the directory it was asked in declares. EACH IN A HOME AND A DIRECTORY OF ITS OWN
// WITH NOTHING IN THEM, where no source is a path by chance, and as the box's user, whose sign-ins it goes by.
func (b *fetchBox) asked() []string {
	b.t.Helper()
	raw := readAt(b.saw)
	if err := os.RemoveAll(b.saw); err != nil {
		b.t.Fatal(err)
	}
	homes, asked := map[string]bool{}, []string(nil)
	for line := range strings.Lines(raw) {
		var call struct {
			Argv, User, Home, Input string
			Declared, Around        []string
		}
		if err := json.Unmarshal([]byte(line), &call); err != nil {
			b.t.Fatal(err)
		}
		if homes[call.Home] || !strings.HasPrefix(call.Home, b.config.Extensions.Dir+"/") ||
			!slices.Equal(call.Around, []string{".qwen"}) || call.User != b.home {
			b.t.Errorf("%s is asked in the home %s beside %q, for the user of %s", call.Argv, call.Home, call.Around, call.User)
		}
		homes[call.Home] = true
		words := strings.TrimPrefix(call.Argv, "extensions ")
		if call.Input != "" || len(call.Declared) != 0 {
			words += " <" + strconv.Quote(call.Input) + " beside " + strings.Join(call.Declared, ",")
		}
		asked = append(asked, words)
	}
	slices.Sort(asked)
	return asked
}

// holds is each file under dir, of the box's home, by its path there.
func (b *fetchBox) holds(dir string) map[string]string {
	files := map[string]string{}
	for at, entry := range treeOf(b.t, filepath.Join(b.home, dir)) {
		if _, content, file := strings.Cut(entry, " "); file {
			files[dir+at] = content
		}
	}
	return files
}

// installs adds to files what the stand-in leaves at dir, of the box's home, of one named name it has from source.
func (b *fetchBox) installs(files map[string]string, dir, name, source, kind, versionKey string) {
	record := "{\n  \"source\": \"" + source + "\",\n  \"type\": \"" + kind + "\",\n  \"gitCommit\": \"new\""
	if versionKey != "" {
		record += ",\n  \"versionKey\": \"" + versionKey + `"`
	}
	files[dir+"/"+qwenInstalled] = record + "\n}"
	if kind != qwenLink {
		at := b.home + "/" + dir
		files[dir+"/"+qwenManifest] = `{"name":"` + name + `","version":"2.0.0"}`
		files[dir+"/commands/go.md"] = "Read " + at + "/guide.md, " + at + "/more.md\n"
	}
}

// EACH EXTENSION QWEN CODE FETCHED IS THERE AS A RUN STARTS, in a box that has no more of it than the record the seat
// keeps: installed again by what that record says, with Qwen Code's own record and with its documents naming where they
// are now. WHAT ELSE STANDS THERE IS AS IT WAS: one that is whole, one a run wrote, linked or copied in, and what is no
// extension. The next run in the box asks for nothing.
//
// Mutations, each red: leave out any one word a record has for an install, or any one type; take one that is whole, a
// link's, a local one's or a linked directory's for one lacking, or read its name from the other of its manifests; leave
// the scratch home in the documents, or in the first place alone; keep the seat's record over Qwen Code's; leave the
// scratch behind.
func TestEachExtensionQwenCodeFetchedIsThereAsARunStarts(t *testing.T) {
	t.Parallel()
	const git, at = "https://git.example.com/", qwenExtensions + "/"
	files := map[string]string{
		at + "acme/" + qwenInstalled: `{"source":"` + git + `acme","type":"git","ref":"v1","autoUpdate":true,"allowPreRelease":true}`,
		at + "rel/" + qwenInstalled:  `{"source":"` + git + `x/rel","type":"github-release","ref":"","autoUpdate":false}`,
		at + "zeta/" + qwenInstalled: `{"source":"` + git + `tools","type":"git","pluginName":"zeta"}`,
		at + "npm1/" + qwenInstalled: `{"source":"@acme/npm1@1.0.0","type":"npm","registryUrl":"https://npm.example.com"}`,
		at + "zip1/" + qwenInstalled: `{"source":"` + git + `zip1.zip","type":"archive-url"}`,

		at + "whole/" + qwenInstalled: `{"source":"` + git + `whole","type":"git"}`, at + "whole/" + qwenPlugin: qwenNamed("other"),
		at + "whole/" + qwenManifest:   "\uFEFF" + qwenNamed("whole"),
		at + "agents/" + qwenInstalled: `{"source":"` + git + `agents","type":"git"}`, at + "agents/" + qwenPlugin: qwenAgents("agents"),
		at + "agents/" + qwenManifest: qwenNamed("other"),
		at + "mine/" + qwenManifest:   qwenNamed("mine"), at + "empty/EXT.md": "x",
		at + "linked/" + qwenInstalled: `{"source":"/made/linked","type":"link"}`,
		at + "copied/" + qwenInstalled: `{"source":"/made/copied","type":"local"}`,
		at + "snap/" + qwenInstalled:   `{"source":"/made/snap","type":"snapshot"}`,
		at + "broken/" + qwenInstalled: `{"source":`, at + "list/" + qwenInstalled: `["git"]`,
		at + "marketplaces.json": "[]", "elsewhere/" + qwenInstalled: `{"source":"` + git + `elsewhere","type":"git"}`,
	}
	b := newFetchBox(t, files)
	link(t, "../../elsewhere", filepath.Join(b.home, at, "elsewhere"))
	want := b.holds(".qwen")
	b.installs(want, at+"acme", "acme", git+"acme", "git", "")
	b.installs(want, at+"rel", "rel", git+"x/rel", "git", "")
	b.installs(want, at+"zeta", "zeta", git+"tools:zeta", "git", "")
	b.installs(want, at+"npm1", "npm1", "@acme/npm1@1.0.0", "npm", "")
	b.installs(want, at+"zip1", "zip1", git+"zip1.zip", "archive-url", "")
	if missing := b.fetch(); missing != nil {
		t.Errorf("the step says %q did not come", missing)
	}
	if got, asks := b.asked(), []string{"install @acme/npm1@1.0.0 --consent --registry https://npm.example.com",
		"install " + git + "acme --consent --ref v1 --auto-update --pre-release", "install " + git + "tools:zeta --consent",
		"install " + git + "x/rel --consent", "install " + git + "zip1.zip --consent"}; !slices.Equal(got, asks) {
		t.Errorf("Qwen Code is asked for\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(asks, "\n"))
	}
	if got := b.holds(".qwen"); !maps.Equal(got, want) {
		t.Errorf("the box has now\n%q\nwant\n%q", got, want)
	}
	if missing, got := b.fetch(), b.asked(); missing != nil || got != nil {
		t.Errorf("as the next run starts Qwen Code is asked for %q, and %q did not come; want nothing", got, missing)
	}
}

// A COPY OF A FETCHED EXTENSION COSTS THE RUNS AFTER IT ITSELF ALONE: one a run made in a directory of its own, install
// record and all, stands beside the first in a box that is kept, and with two of one name Qwen Code starts no session
// (measured, 0.35.1). So it is none from the next launch on, whether its source can be had or not, and is said as in a new
// box, where that source gives the first again. One whose name a run changed where it stands is as its source has it.
//
// Mutations, each red: take one for whole whatever its name; leave a copy there, or either manifest of one; take one away
// only where its source gives another name.
func TestACopyOfAnExtensionIsNoSecondOfItsName(t *testing.T) {
	t.Parallel()
	const git, at = "https://git.example.com/", qwenExtensions + "/"
	from := func(name string) string { return `{"source":"` + git + name + `","type":"git"}` }
	b := newFetchBox(t, map[string]string{
		at + "acme/" + qwenInstalled: from("acme"), at + "acme/" + qwenManifest: qwenNamed("acme"),
		at + "mine/" + qwenInstalled: from("acme"), at + "mine/" + qwenManifest: qwenNamed("acme"), at + "mine/more.md": "x",
		at + "ours/" + qwenInstalled: from("agents"), at + "ours/" + qwenPlugin: qwenAgents("agents"),
		at + "lost/" + qwenInstalled: from("gone"), at + "lost/" + qwenManifest: qwenNamed("acme"),
		at + "zeta/" + qwenInstalled: from("zeta"), at + "zeta/" + qwenManifest: qwenNamed("acme"), at + "zeta/more.md": "x",
	})
	want := b.holds(".qwen")
	for _, gone := range []string{"mine/" + qwenManifest, "ours/" + qwenPlugin, "lost/" + qwenManifest, "zeta/more.md"} {
		delete(want, at+gone)
	}
	b.installs(want, at+"zeta", "zeta", git+"zeta", "git", "")
	said := []string{"lost: unable to access '" + git + "gone': refused", "mine: its source has one named acme in its place",
		"ours: its source has one named agents in its place"}
	if got := b.fetch(); !slices.Equal(got, said) {
		t.Errorf("the step says of those that did not come\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(said, "\n"))
	}
	if got := b.holds(".qwen"); !maps.Equal(got, want) {
		t.Errorf("the box has now\n%q\nwant\n%q", got, want)
	}
}

// EACH EXTENSION THE DIRECTORY A RUN STARTS IN DECLARES IS THERE AS IT STARTS, switched on and in no home yet: installed
// for that directory, beside its own declaration alone, and declared as Qwen Code now says, what it was asked and told
// before among it. One from a directory of the box stays declared by its path there. WHAT ELSE IS DECLARED STAYS AS IT
// WAS, and so does another version the home has. The next run in the box asks for nothing. A release that knows of no
// declaration installs it for the home, as its runs have it: nothing is moved, or said to be lacking.
//
// Mutations, each red: bring one that is switched off, or there; go by its name, not its version; ask for it beside the
// others; leave the declaration as it was, or write Qwen Code's alone; say a near one by its whole path; answer yes to
// any install; take what an older release left for none.
func TestEachExtensionItsDirectoryDeclaresIsThereAsARunStarts(t *testing.T) {
	t.Parallel()
	const git, versions, file = "https://git.example.com/", ".qwen/extension-versions/", "workspace/.qwen/extensions.json"
	declare := func(name, source, more string) string {
		return `"` + name + `":{"source":{` + source + `}` + more + `}`
	}
	is := func(kind, source string) string { return `"type":"` + kind + `","source":"` + source + `"` }
	stays := []string{declare("off", is("git", git+"off"), `,"versionKey":"k","enabled":false`), declare("there", is("git", git+"there"),
		`,"versionKey":"k","enabled":true`), declare("..", is("git", git+"up"), `,"versionKey":"k"`), `"odd":5`, declare("none", "", "")}
	b := newFetchBox(t, map[string]string{
		file: `{"version":1,"more":[1],"extensions":{` + strings.Join(append(stays,
			declare("acme", is("git", git+"acme")+`,"ref":"v1","gitCommit":"old"`, `,"versionKey":"old","enabled":true,"settings":{"A":"1"}`),
			declare("npm1", is("npm", "npm1")+`,"registryUrl":"https://npm.example.com"`, `,"versionKey":"old"`),
			declare("copied", is("local", "./made/copied"), `,"versionKey":"old","enabled":true`),
			declare("linked", is("link", "./made/linked"), `,"versionKey":"link:./made/linked","enabled":true`)), ",") + `}}`,
		versions + "there/1/" + qwenInstalled: `{"type":"git","versionKey":"k"}`, versions + "there/1/" + qwenManifest: qwenNamed("there"),
		versions + "acme/1/" + qwenInstalled: `{"type":"git","versionKey":"older"}`, versions + "acme/1/" + qwenManifest: qwenNamed("acme"),
		qwenExtensions + "/npm1/" + qwenManifest: qwenNamed("npm1"),
	})
	work, before := b.home+"/workspace/", b.holds(".qwen")
	want := maps.Clone(before)
	b.installs(want, versions+"acme/2.0.0-new", "acme", git+"acme", "git", "git:"+git+"acme:new")
	b.installs(want, versions+"npm1/2.0.0-new", "npm1", "npm1", "npm", "npm:npm1:new")
	b.installs(want, versions+"copied/2.0.0-new", "copied", work+"made/copied", "local", "local:"+work+"made/copied:new")
	b.installs(want, versions+"linked/2.0.0-new", "linked", work+"made/linked", qwenLink, "link:"+work+"made/linked")
	declared := `{"version":1,"more":[1],"extensions":{` + strings.Join(append(stays,
		declare("acme", is("git", git+"acme")+`,"gitCommit":"new"`, `,"versionKey":"git:`+git+`acme:new","enabled":true,"settings":{"A":"1"}`),
		declare("npm1", is("npm", "npm1")+`,"gitCommit":"new"`, `,"versionKey":"npm:npm1:new","enabled":true`),
		declare("copied", is("local", "./made/copied"), `,"versionKey":"local:`+work+`made/copied:new","enabled":true`),
		declare("linked", is("link", "./made/linked"), `,"versionKey":"link:./made/linked","enabled":true`)), ",") + `}}`
	asks := []string{"install " + work + `made/copied --consent --scope project <"" beside copied`,
		"install " + git + `acme --consent --ref v1 --scope project <"" beside acme`,
		`install npm1 --consent --registry https://npm.example.com --scope project <"" beside npm1`,
		"link " + work + `made/linked --scope project <"y\n" beside linked`}
	check := func(what string, holds map[string]string, says string, asks []string) {
		t.Helper()
		if missing := b.fetch(); missing != nil {
			t.Errorf("%s the step says %q did not come", what, missing)
		}
		if got := b.asked(); !slices.Equal(got, asks) {
			t.Errorf("%s Qwen Code is asked for\n%s\nwant\n%s", what, strings.Join(got, "\n"), strings.Join(asks, "\n"))
		}
		if got := b.holds(".qwen"); !maps.Equal(got, holds) {
			t.Errorf("%s the home has\n%q\nwant\n%q", what, got, holds)
		}
		if got := readBoxFile(b.home, file); !reflect.DeepEqual(jsonOf(t, got), jsonOf(t, says)) {
			t.Errorf("%s the directory declares\n%s\nwant\n%s", what, got, says)
		}
	}
	was := readBoxFile(b.home, file)
	b.env = []string{"QWEN_OLD=1"}
	check("by an older release", before, was, asks)
	b.env = nil
	check("as a run starts", want, declared, asks)
	check("as the next one starts", want, declared, nil)

	put(t, b.home, file, was)
	if err := os.RemoveAll(filepath.Join(b.home, versions, "acme", "2.0.0-new")); err != nil {
		t.Fatal(err)
	}
	lacking := b.holds(".qwen")
	put(t, b.home, strings.TrimPrefix(b.config.Checkouts, b.home+"/"), mustJSON(t, []string{"/elsewhere", b.home + "/workspace"}))
	check("in what a launch recorded as a repository's checkout", lacking, was, nil)
	put(t, b.home, strings.TrimPrefix(b.config.Checkouts, b.home+"/"), `["/elsewhere"]`)
	put(t, b.home, "workspace/.git/HEAD", "ref: refs/heads/main\n")
	check("in a repository's checkout", lacking, was, nil)
}

// jsonOf is the value text, a JSON, holds.
func jsonOf(t *testing.T, text string) any {
	t.Helper()
	var v any
	if err := json.Unmarshal([]byte(text), &v); err != nil {
		t.Fatalf("%v in\n%s", err, text)
	}
	return v
}

// ONE THAT CAN'T COME COSTS A RUN ITSELF ALONE: it is said, with the reason in its install's own words, a repository's
// where git has one and never what node warns of; the others come; and what the seat has of it is as it was, for its
// next run to try again. So where Qwen Code itself doesn't start.
//
// Mutations, each red: go by the install's exit alone; give up at the first; take the first line, a warning, for the
// reason, or the last; say a failed install asked for something; put what came under another name in place.
func TestAnExtensionThatCannotComeCostsARunItselfAlone(t *testing.T) {
	t.Parallel()
	const git, file = "https://git.example.com/", "workspace/.qwen/extensions.json"
	files := map[string]string{file: `{"version":1,"extensions":{
		"gone":{"source":{"type":"git","source":"` + git + `gone"},"versionKey":"k"},
		"renamed":{"source":{"type":"git","source":"` + git + `renamed"},"versionKey":"k"}}}`}
	for _, name := range []string{"acme", "asks", "gone", "mute", "odd", "renamed", "zeta"} {
		files[qwenExtensions+"/"+name+"/"+qwenInstalled] = `{"source":"` + git + name + `","type":"git"}`
	}
	const refused, renamed = ": unable to access '" + git + "gone': refused", ": its source has one named other in its place"
	b := newFetchBox(t, files)
	want := b.holds(".qwen")
	b.installs(want, qwenExtensions+"/acme", "acme", git+"acme", "git", "")
	b.installs(want, qwenExtensions+"/zeta", "zeta", git+"zeta", "git", "")
	said := []string{"asks: its install asked for something, and nobody is there to give it", "gone" + refused,
		"mute: Qwen Code did not say why", "odd: Extension odd is " + strings.Repeat("x", 483), "renamed" + renamed,
		"gone (declared)" + refused, "renamed (declared)" + renamed}
	if got := b.fetch(); !slices.Equal(got, said) {
		t.Errorf("the step says of those that did not come\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(said, "\n"))
	}
	if has := b.holds(".qwen"); !maps.Equal(has, want) || readBoxFile(b.home, file) != files[file] {
		t.Errorf("the box has now\n%q\nwant\n%q\nand declared is %s", has, want, readBoxFile(b.home, file))
	}
	if err := os.Remove(filepath.Join(b.home, "bin", "qwen")); err != nil {
		t.Fatal(err)
	}
	got := strings.Join(b.fetch(), "\n")
	if strings.Count(got, "\n") != len(said)-1 || strings.Count(got, ": Qwen Code could not be started: ") != len(said) {
		t.Errorf("where no Qwen Code starts the step says\n%s\nwant it said of each of the %d", got, len(said))
	}
}

// HALF OF ONE IS NO EXTENSION: what one cut short left is no whole one, whose manifest comes last, so the next run
// starts without it, has it brought again and keeps nothing of the half. What can't be removed of the scratch costs the
// run nothing more: the next launch's clear has it.
//
// Mutations, each red: move the manifest before the rest; leave what stood in the place; fail over the scratch.
func TestHalfOfAnExtensionIsBroughtAgainWhole(t *testing.T) {
	t.Parallel()
	if os.Geteuid() == 0 {
		t.Fatal("run the suite as a user of its own: no move is refused to root")
	}
	const source, at = "https://git.example.com/stuck", qwenExtensions + "/stuck"
	kept := `{"source":"` + source + `","type":"git"}`
	b := newFetchBox(t, map[string]string{at + "/" + qwenInstalled: kept, at + "/old/deep.md": "x", at + "/old.crewlet/x": "x"})
	open := func() { _ = os.Chmod(filepath.Join(b.config.Extensions.Dir, "0/home/extensions/stuck/zz"), 0o700) }
	t.Cleanup(open)
	b.stuck = true
	if got := b.fetch(); len(got) != 1 || !strings.HasPrefix(got[0], "stuck: EACCES: ") {
		t.Fatalf("the step says %q, want the move it could not make", got)
	}
	half := b.holds(at)
	if half[at+"/"+qwenInstalled] != kept || half[at+"/"+qwenManifest] != "" || half[at+"/commands/go.md"] == "" {
		t.Fatalf("there stands %q, want the seat's record, no manifest and what was moved", half)
	}
	open()
	b.stuck = false
	put(t, b.home, at+"/left.md", "of the half")
	want := map[string]string{}
	b.installs(want, at, "stuck", source, "git", "")
	if missing, got := b.fetch(), b.holds(at); missing != nil || !maps.Equal(got, want) {
		t.Errorf("as the next run starts there stands\n%q\nwant\n%q; said are %q", got, want, missing)
	}
}

// ONE COMES TO ITS PLACE FROM ANOTHER FILE SYSTEM TOO, between which nothing is renamed: a box may have one mounted for
// its harness's folder.
//
// Mutation: say of each that it did not come.
func TestAnExtensionComesFromAnotherFileSystem(t *testing.T) {
	t.Parallel()
	const source = "https://git.example.com/acme"
	b := newFetchBox(t, map[string]string{qwenAcme + "/" + qwenInstalled: `{"source":"` + source + `","type":"git"}`,
		"apart.mjs": `import fs from "node:fs"
import path from "node:path"
const rename = fs.renameSync
fs.renameSync = (from, to) => {
  if (path.dirname(from) !== path.dirname(to)) throw Object.assign(new Error("EXDEV"), { code: "EXDEV" })
  rename(from, to)
}
`})
	b.env = []string{"NODE_OPTIONS=--import=" + b.home + "/apart.mjs"}
	want := map[string]string{}
	b.installs(want, qwenAcme, "acme", source, "git", "")
	if missing, got := b.fetch(), b.holds(qwenAcme); missing != nil || !maps.Equal(got, want) {
		t.Errorf("there stands\n%q\nwant\n%q; said are %q", got, want, missing)
	}
}

// AS MANY ARE INSTALLED SIDE BY SIDE AS THE LAUNCH SAYS, no more and no fewer while there are.
//
// Mutations, each red: one at a time (each here waits for another), or all at once.
func TestExtensionsAreInstalledSideBySide(t *testing.T) {
	t.Parallel()
	files := map[string]string{}
	for i := range 4 {
		name := "beside-" + strconv.Itoa(i)
		files[qwenExtensions+"/"+name+"/"+qwenInstalled] = `{"source":"https://git.example.com/` + name + `","type":"git"}`
	}
	b := newFetchBox(t, files)
	b.config.Extensions.AtOnce = 2
	if missing := b.fetch(); missing != nil {
		t.Errorf("the step says %q did not come", missing)
	}
	now, most := 0, 0
	runs := readAt(b.saw + ".runs")
	for _, r := range runs {
		now += map[rune]int{'+': 1, '-': -1}[r]
		most = max(most, now)
	}
	if most != 2 || strings.Count(runs, "+") != 4 {
		t.Errorf("as Qwen Code's installs start and end, %s, up to %d run at once; want each of 4, 2 at once", runs, most)
	}
}

// NOTHING IS BROUGHT TO WHERE A LINK LEADS OUT OF THE BOX'S HOME, a repository's or a person's own place, nor are the
// switches there touched. One that leads within the home is a place as any other.
//
// Mutations, each red: drop any one of the looks at where a place lies; bring none through any link.
func TestNothingIsBroughtToAPlaceOutsideTheHome(t *testing.T) {
	t.Parallel()
	const (
		git   = "https://git.example.com/"
		state = `{"version":2,"extensions":{"id":{"user":false}}}`
		store = ".qwen/extension-store"
		acme  = "install " + git + "acme --consent"
		near  = "install " + git + `near --consent --scope project <"" beside near`
	)
	for at, asks := range map[string][]string{ // what is asked for though the link there leads out
		qwenExtensions: {near}, ".qwen/extension-versions": {acme}, "workspace/.qwen/extensions.json": {acme}, store: {acme, near},
	} {
		for _, out := range []bool{true, false} {
			t.Run(at+map[bool]string{true: " out of the home", false: " within it"}[out], func(t *testing.T) {
				t.Parallel()
				b := newFetchBox(t, map[string]string{qwenAcme + "/" + qwenInstalled: `{"source":"` + git + `acme","type":"git"}`,
					"workspace/.qwen/extensions.json": `{"version":1,"extensions":{"near":{"source":{"type":"git","source":"` + git +
						`near"},"versionKey":"k"}}}`,
					".qwen/extension-versions/other/1/" + qwenManifest: qwenNamed("other"), store + "/state.json": state})
				to, want := filepath.Join(b.home, "shared", "place"), []string{acme, near}
				if out {
					to, want = filepath.Join(t.TempDir(), "place"), asks
				}
				moveBehindLink(t, filepath.Join(b.home, at), to)
				was := treeOf(t, to)
				if missing, got := b.fetch(), b.asked(); missing != nil || !slices.Equal(got, want) {
					t.Errorf("Qwen Code is asked for %q and %q did not come, want %q asked for", got, missing, want)
				}
				if same := maps.Equal(treeOf(t, to), was); same != out {
					t.Errorf("where the link leads stands what stood there: %t, now\n%q", same, treeOf(t, to))
				}
				if now := readBoxFile(b.home, store+"/state.json"); (now == state) != (at == store && out) {
					t.Errorf("Qwen Code's own state is %s", now)
				}
			})
		}
	}
}

// WHICH EXTENSIONS ARE ON IS WHAT THE SEAT'S FILE SAYS, in a kept box too, where Qwen Code has a state of its own: that
// says nothing of the home's, whichever of its copies reads, and is older than the file, whose word Qwen Code then
// takes (measured, 0.28.4 and 0.35.1). What it says of those installed for one directory stays, and what an extension
// keeps beside it.
//
// Mutations, each red: leave the state; drop it whole; leave its last copy, or read it first; leave either's word of
// what the file held; date it as it is written; drop the store.
func TestTheSeatsFileSaysWhichExtensionsAreOn(t *testing.T) {
	t.Parallel()
	const store = ".qwen/extension-store/"
	state := func(generation string) string {
		return `{"version":2,"generation":` + generation + `,"legacyProjectionHash":"h","legacyProjectionRemainder":{"a":{}},` +
			`"extensions":{"id":{"user":false}},"versionedExtensions":{"id:k":{"versionSlot":"s"}}}`
	}
	left := func(generation string) string {
		return `{"version":2,"generation":` + generation + `,"legacyProjectionHash":"h","extensions":{},` +
			`"versionedExtensions":{"id:k":{"versionSlot":"s"}}}`
	}
	for name, tc := range map[string]struct{ state, previous, left string }{
		"both":                {state("4"), state("3"), left("4")},
		"the state alone":     {state("4"), "", left("4")},
		"its last copy alone": {"", state("3"), left("3")},
		"a broken state":      {`{"version":2,"ext`, state("3"), left("3")},
		"a state of nothing":  {`{"version":2}`, state("3"), left("3")},
		"both broken":         {`{"version":2,"ext`, `null`, ""},
		"neither":             {"", "", ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			want := map[string]string{qwenSwitchesStored: `{"a":{"overrides":[]}}`, store + "plugin-data/agent-plugins/0a1b/x": "its own"}
			files := map[string]string{store + "state.json": tc.state, store + "state.previous.json": tc.previous}
			maps.Copy(files, want)
			maps.DeleteFunc(files, func(_, text string) bool { return text == "" })
			b := newFetchBox(t, files)
			if missing, got := b.fetch(), b.asked(); missing != nil || got != nil {
				t.Errorf("Qwen Code is asked for %q, and %q did not come; want nothing", got, missing)
			}
			got, now := b.holds(".qwen"), ""
			if text, there := got[store+"state.json"]; there {
				now = mustJSON(t, json.RawMessage(text))
				delete(got, store+"state.json")
			}
			if now != tc.left || !maps.Equal(got, want) {
				t.Errorf("the state is %s, want %s; beside it stand %q, want %q", now, tc.left, got, want)
			}
			if tc.left == "" {
				return
			}
			kept, err := os.Stat(filepath.Join(b.home, store, "state.json"))
			if err != nil {
				t.Fatal(err)
			}
			if at := kept.ModTime(); !at.Equal(time.Unix(1, 0)) {
				t.Errorf("the state is of %s, want it older than any file of the seat's", at)
			}
		})
	}
}

// A RUN WAITS FOR ITS EXTENSIONS AND GOES ON WHATEVER BECOMES OF THEM, under every shell a box may have: the helper
// brings them before anything else of the run's, with nothing of the run's brief on its input; where it fails itself,
// the run's error stream says so; a run asked to end meanwhile ends it.
//
// Mutations, each red: don't wait; end the run where it fails, or say nothing; hand it the script's input; leave it
// running as the run ends.
func TestAQwenRunGoesOnWhateverBecomesOfItsExtensions(t *testing.T) {
	t.Parallel()
	forEachBoxShell(t, func(t *testing.T, sh shellHere) {
		for name, tc := range map[string]struct {
			helper, asked string
			out, said     string
			code          int
		}{
			"brought":        {helper: `sleep 0.2; echo '{"a":1}'`, out: "{\"a\":1}\nthe run has its brief\n"},
			"one that fails": {helper: "echo why >&2; exit 1", out: "the run has its brief\n", said: "why\n" + qwenExtensionsUnbrought + "\n"},
			"asked to end":   {helper: `echo $$ > "$0.pid"; exec sleep 600`, asked: "1", out: "ended\n", code: 143},
		} {
			dir := t.TempDir()
			node := filepath.Join(dir, "node")
			writeHostProgram(t, node, []byte("#!/bin/sh\n{ printf '%s\\n' \"$*\"; cat; } >> \"$0.asked\"\n"+tc.helper+"\n"), 0o700)
			p := Paths{Home: dir, Box: "b"}
			script := "PATH=" + shellword.Quote(dir) + `:"$PATH"; endasked=` + tc.asked + "; at=" + shellword.Quote(node+".pid") + "\n" +
				`end() { while [ ! -s "$at" ]; do sleep 0.02; done; kill "$1"; wait "$1" 2> /dev/null; echo ended; }` + "\n" +
				"endbefore() { exit 143; }\n" + qwenExtensionsBring(p) + "printf 'the run has '; cat\n"
			var out, said bytes.Buffer
			argv := append(slices.Clone(sh.argv), "-c", script)
			cmd := exec.CommandContext(t.Context(), argv[0], argv[1:]...) //nolint:gosec // the script under test
			cmd.Stdin, cmd.Stdout, cmd.Stderr = strings.NewReader("its brief\n"), &out, &said
			err := cmd.Run()
			if code := cmd.ProcessState.ExitCode(); out.String() != tc.out || said.String() != tc.said || code != tc.code {
				t.Errorf("%s: the script says %q and %q and ends with %d (%v), want %q, %q and %d",
					name, &out, &said, code, err, tc.out, tc.said, tc.code)
			}
			if got, want := readAt(node+".asked"), p.QwenHelper()+" extensions "+p.QwenHelperConfig()+"\n"; got != want {
				t.Errorf("%s: the helper is started as\n%s\nwant\n%s", name, got, want)
			}
		}
	})
}
