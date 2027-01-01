package executor_test

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
	"github.com/crewlet/crewlet/internal/shellword"
)

// qwenTranscript is the transcript of what a Qwen Code run's stream holds.
func qwenTranscript(stream string) []string {
	decoder := executor.QwenCode{}.Events()
	for line := range strings.Lines(stream) {
		decoder.Line([]byte(line))
	}
	return decoder.Entries(true)
}

// extensionBox is a box whose Qwen Code installs extensions as the stand-in does (qwen_extensions_standin.mjs). A run in it
// keeps the home and the directory it starts with under started, does what does says, and answers.
func extensionBox(t *testing.T, does string) (*executor.Runner, sandbox.Sandbox) {
	t.Helper()
	standIn, err := filepath.Abs("qwen_extensions_standin.mjs")
	if err != nil {
		t.Fatal(err)
	}
	fixture, err := filepath.Abs(filepath.Join("testdata", "qwen", "0.28.4", "stream-note.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	node := shellword.Quote(nodeForQwen(t))
	runner, box := qwenBox(t, "")
	bin := executor.PathsFor(box).BinDir()
	writeBoxStandIn(t, box, bin+"/node", "#!/bin/sh\ncase \"$2\" in guard) exit 0;; checkouts|extensions) exec "+node+` "$@";; esac`+
		"\nmkdir \"$HOME/started\"; cp -R \"$HOME/.qwen\" \"$HOME/started/home\"; cp -R \"$HOME/workspace\" \"$HOME/started\"\n"+
		does+"\nexec cat "+shellword.Quote(fixture)+"\n")
	writeBoxStandIn(t, box, bin+"/qwen", "#!/bin/sh\ncase \"$1\" in extensions) export SAW=\"$HOME/saw\"; exec "+node+" "+
		shellword.Quote(standIn)+` "$@";; esac`+"\necho "+qwenCapturedRelease+"\n")
	return runner, box
}

// AN EXTENSION ONE QWEN CODE RUN INSTALLS IS THERE AS THE SEAT'S NEXT ONE STARTS, IN A NEW BOX, THROUGH WHOLE RUNS: the
// first installs one from a repository and one for the directory it starts in, and writes one itself; the second has
// all three before its Qwen Code starts, those from a repository whole and at home in the new box. ONE THAT CAN'T COME
// is named in that run's transcript, and ends nothing: the run answers, its session found past what the step said.
//
// Mutations, each red: bring them once Qwen Code runs, or not at all; end the run over one; say nothing in the stream;
// take the step's line for what Qwen Code printed.
func TestAnExtensionOneQwenRunInstallsIsThereAsTheNextStarts(t *testing.T) {
	t.Parallel()
	const git, mine = "https://git.example.com/", ".qwen/extensions/mine/qwen-extension.json"
	// run is a whole run in a box of its own over the seat's files.
	run := func(does string, files ...sandbox.HarnessMemoryFile) (*executor.Runner, sandbox.Sandbox) {
		t.Helper()
		runner, box := extensionBox(t, does)
		_, res := runToEnd(t, runner, box, sandbox.RunRequest{Brief: "go", MemorySetup: sandbox.MemorySetup{Made: true},
			Memory: &sandbox.HarnessMemory{Files: files}})
		if !res.Success || res.Text != "Final answer." || res.SessionID != qwenCapturedSession {
			t.Fatalf("the run ends with success %v, %q (%s) and the session %q, want its answer on Qwen Code's", res.Success, res.Text,
				res.Error, res.SessionID)
		}
		return runner, box
	}
	runner, box := run(`export QWEN_HOME="$HOME/.qwen"
qwen extensions install ` + git + `acme --consent < /dev/null
qwen extensions install ` + git + `near --consent --scope project < /dev/null
mkdir -p "$QWEN_HOME/extensions/mine"; echo '{"name": "mine", "version": "1.0.0"}' > "$QWEN_HOME/extensions/mine/qwen-extension.json"`)
	take, err := runner.TakeMemory(t.Context(), box, nil, nil, true)
	if err != nil || !take.LeftOut.Empty() {
		t.Fatalf("the take leaves out %+v (%v), want nothing", take.LeftOut, err)
	}
	const acme, near, record = ".qwen/extensions/acme/", ".qwen/extension-versions/near/2.0.0-new/", ".qwen-extension-install.json"
	var files []sandbox.HarnessMemoryFile
	var paths []string
	for _, c := range take.Changes {
		if c.Captured == nil {
			t.Fatalf("the take hands back %+v, want what the run wrote", c)
		}
		files, paths = append(files, sandbox.HarnessMemoryFile{Path: c.Path, Content: *c.Captured}), append(paths, c.Path)
		if c.Path == acme+record {
			files = append(files, sandbox.HarnessMemoryFile{Path: ".qwen/extensions/gone/" + record,
				Content: strings.Replace(*c.Captured, git+"acme", git+"gone", 1)})
		}
	}
	slices.Sort(paths)
	if want := []string{acme + record, mine, "workspace/.qwen/extensions.json"}; !slices.Equal(paths, want) {
		t.Fatalf("the take hands back %q, want %q", paths, want)
	}

	_, box = run("", files...)
	started := func(rel string) string {
		return boxFile(t, box, box.Home()+"/started/"+strings.Replace(rel, ".qwen/", "home/", 1))
	}
	for _, dir := range []string{acme, near} {
		manifest, command := started(dir+"qwen-extension.json"), started(dir+"commands/go.md")
		if manifest == "" || !strings.HasPrefix(command, "Read "+box.Home()+"/"+dir+"guide.md") {
			t.Errorf("as the next run's Qwen Code starts, %s holds the manifest %q and the command %q", dir, manifest, command)
		}
	}
	if text := started(mine); text != "{\"name\": \"mine\", \"version\": \"1.0.0\"}\n" {
		t.Errorf("the one the run wrote itself holds %q there", text)
	}
	if text := boxFile(t, box, box.Home()+"/started/workspace/.qwen/extensions.json"); !strings.Contains(text, git+"near") {
		t.Errorf("the directory the run starts in declares %q", text)
	}
	const note = "[note] the extension gone, which an earlier run installed, was not there as the run began: " +
		"unable to access 'https://git.example.com/gone': refused"
	said := qwenTranscript(boxFile(t, box, executor.QwenCode{}.Output(executor.PathsFor(box)).Stdout))
	if n := strings.Count(strings.Join(said, "\n"), note); n != 1 || strings.Count(strings.Join(said, "\n"), "was not there") != 1 {
		t.Errorf("the run's transcript is\n%s\nwant it to say once\n%s", strings.Join(said, "\n"), note)
	}
}

// A RUN ASKED TO END WHILE ITS EXTENSIONS ARE FETCHED ENDS THERE, recorded as one ended before its harness started: it
// starts no Qwen Code, and says nothing of what did not come.
//
// Mutations, each red: give its script no word for such an end, or have that word record nothing.
func TestAQwenRunAskedToEndAsItFetchesNeverStarts(t *testing.T) {
	t.Parallel()
	runner, box := extensionBox(t, "")
	p := executor.PathsFor(box)
	handle, err := runner.Start(t.Context(), box, sandbox.RunRequest{Brief: "go", MemorySetup: sandbox.MemorySetup{Made: true},
		Memory: &sandbox.HarnessMemory{Files: []sandbox.HarnessMemoryFile{{Path: ".qwen/extensions/slow/.qwen-extension-install.json",
			Content: `{"source": "https://git.example.com/slow", "type": "git"}`}}}})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	boxFileAppears(t, box, box.Home()+"/saw.pids", "the install to begin")
	askEnd(t, runner, box, handle)
	awaitEnd(t, runner, box, handle)
	if ended, code := boxFile(t, box, p.JobEnded()), boxFile(t, box, p.ExitCode()); ended != "before\n" || code != "143\n" {
		t.Errorf("the run is recorded as ended %q, its exit %q; want before, 143", ended, code)
	}
	if said := boxFile(t, box, p.Err()); said != "" {
		t.Errorf("the run's error stream says %q, want nothing", said)
	}
	if _, err = os.Stat(box.Home() + "/started"); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("Qwen Code was started (%v)", err)
	}
}

// WHAT IS NOT THERE OF A QWEN CODE RUN'S EXTENSIONS IS SAID ONCE, by what had it there and why, a few of them and how
// many more. A run whose Qwen Code printed nothing is said to have, whatever stands in its stream before it.
//
// Mutations, each red: say it for each apart; say one the directory declares as one installed; put no bound on the
// notes; take the script's line for Qwen Code's.
func TestAQwenRunsTranscriptSaysWhichExtensionsAreNotThere(t *testing.T) {
	t.Parallel()
	const installed, declares = ", which an earlier run installed, ", ", which .qwen/extensions.json declares, "
	event := func(missing ...string) string {
		return `{"type":"crewlet_qwen_extensions","missing":[` + strings.Join(missing, ",") + "]}\n"
	}
	missing := func(name, why string) string { return `{"name":"` + name + `","why":"` + why + `"}` }
	declared := func(name, why string) string { return `{"name":"` + name + `","declared":true,"why":"` + why + `"}` }
	var many, few []string
	for i := range 7 {
		n := strconv.Itoa(i)
		if many = append(many, missing("e"+n, "w"+n)); i < 5 {
			few = append(few, "the extension e"+n+installed+"was not there as the run began: w"+n)
		}
	}
	for name, tc := range map[string]struct {
		stream string
		want   []string
	}{
		"one": {event(missing("acme", "it is gone")),
			[]string{"the extension acme" + installed + "was not there as the run began: it is gone"}},
		"several, by what had them there": {event(missing("a", "w"), declared("b", "w"), missing("c", "w")),
			[]string{"the extensions a and c" + installed + "were not there as the run began: w",
				"the extension b" + declares + "was not there as the run began: w"}},
		"more than a transcript names": {event(many...), append(few, "2 more notes like these left out here")},
		"a line of another shape":      {`{"type":"crewlet_qwen_extensions","missing":5}` + "\n", nil},
	} {
		want := make([]string, 0, len(tc.want))
		for _, note := range tc.want {
			want = append(want, "[note] "+note)
		}
		if got := qwenTranscript(tc.stream); !slices.Equal(got, want) {
			t.Errorf("%s: the transcript says %q, want %q", name, got, want)
		}
	}
	silent := executor.QwenCode{}
	if res, want := silent.Parse([]byte(event(missing("a", "w")))), silent.Parse(nil); res.Success || res.Error != want.Error {
		t.Errorf("a run whose Qwen Code printed nothing ended %t with %q, want %q", res.Success, res.Error, want.Error)
	}
}
