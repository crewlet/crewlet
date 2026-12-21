package sandboxtest

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/crewlet/crewlet/internal/sandbox"
)

// HomeFiles drives the file contract for a HOME FILE kept as a link
// ([sandbox.HomeFiles]): a link in the home is read and written where it
// leads, through the contract, and every other link stays refused.
//
// ONE SUITE FOR EVERY BACKEND, the twin included, as [Box] is: each resolves a
// link in its own box and accesses its own files. fresh is as [Box]'s, its
// [InPlace] with Link and Pipe.
func HomeFiles(t *testing.T, fresh func(t *testing.T) (sandbox.Sandbox, InPlace)) {
	t.Helper()
	cases := []struct {
		name string
		fn   func(*testing.T, sandbox.Sandbox, InPlace)
	}{
		{"AHomeFileIsReadAndWrittenWhereItsLinkLeads", testAHomeFileIsReadAndWrittenWhereItsLinkLeads},
		{"EveryReadOfAHomeFileFollowsItsLink", testEveryReadOfAHomeFileFollowsItsLink},
		{"AWriteUnderALinkedDirectoryMakesWhatIsMissing", testAWriteUnderALinkedDirectoryMakesWhatIsMissing},
		{"AWriteThroughALinkLeadingToNothingLandsWhereItLeads", testAWriteThroughALinkLeadingToNothingLandsWhereItLeads},
		{"ALinkOutOfTheHomeIsRefusedSayingWhereItLeads", testALinkOutOfTheHomeIsRefusedSayingWhereItLeads},
		{"ALinkIntoTheWorkDirectoryIsRefused", testALinkIntoTheWorkDirectoryIsRefused},
		{"APathInTheWorkDirectoryIsNeverResolved", testAPathInTheWorkDirectoryIsNeverResolved},
		{"ALinkLoopIsRefused", testALinkLoopIsRefused},
		{"ARefusalNoLinkMadeIsTheBoxsOwn", testARefusalNoLinkMadeIsTheBoxsOwn},
		{"ALinkSwappedInAfterTheResolveIsRefused", testALinkSwappedInAfterTheResolveIsRefused},
		{"AStaleTargetIsResolvedAgainOnceAndNoMore", testAStaleTargetIsResolvedAgainOnceAndNoMore},
		{"AReadKeepsItsTargetForTheWrappersLifeAndAWriteNone", testAReadKeepsItsTargetForTheWrappersLifeAndAWriteNone},
		{"AKilledWriteLeavesItsTargetWholeAndAClearTakesItsStage", testAKilledWriteLeavesItsTargetWholeAndAClearTakesItsStage},
		{"AFailedWritesLeftStageIsClearedByItsRecord", testAFailedWritesLeftStageIsClearedByItsRecord},
		{"AnotherWritersStageSurvivesAWriteAndAClear", testAnotherWritersStageSurvivesAWriteAndAClear},
		{"AClearOfRecordsReachedThroughALinkIsRefused", testAClearOfRecordsReachedThroughALinkIsRefused},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			box, edit := fresh(t)
			c.fn(t, box, edit)
		})
	}
}

// StagedWrites is a box's write through a staged name its caller gives
// ([sandbox.HomeFiles]), which a box that wraps another forwards.
type StagedWrites interface {
	WriteFileStaged(ctx context.Context, path string, content []byte, stage string) error
	WriteStreamStaged(ctx context.Context, path string, content io.Reader, stage string) error
}

// homeAskedVar is the variable a home file's resolution is handed: an exec
// carrying it is one, and [watched] counts no other.
const homeAskedVar = "CREWLET_HOME_FILE"

// watched is a box counting the resolutions it was asked and its whole reads
// and writes, the engine's records in the work directory not among them, and
// keeping every stage its writes were handed, and apart those of the writes
// that landed. after runs once the next
// resolution has answered, every after each. A staged write while kill is set
// is killed ([killedWrite]); while fail is set it fails with its stage left.
type watched struct {
	sandbox.Sandbox
	staged               StagedWrites
	work                 string
	mu                   sync.Mutex
	execs, reads, writes int
	after, every         func()
	stages, landed       []string
	kill, fail           bool
}

func (w *watched) Exec(ctx context.Context, cmd string, opts sandbox.ExecOptions) (sandbox.ExecResult, error) {
	if opts.Env[homeAskedVar] == "" {
		return w.Sandbox.Exec(ctx, cmd, opts)
	}
	res, err := w.Sandbox.Exec(ctx, cmd, opts)
	w.mu.Lock()
	w.execs++
	after, every := w.after, w.every
	w.after = nil
	w.mu.Unlock()
	if after != nil {
		after()
	}
	if every != nil {
		every()
	}
	return res, err
}

func (w *watched) ReadFile(ctx context.Context, path string) ([]byte, error) {
	w.mu.Lock()
	w.reads++
	w.mu.Unlock()
	return w.Sandbox.ReadFile(ctx, path)
}

func (w *watched) WriteFile(ctx context.Context, path string, content []byte) error {
	if !strings.HasPrefix(path, w.work) {
		w.mu.Lock()
		w.writes++
		w.mu.Unlock()
	}
	return w.Sandbox.WriteFile(ctx, path, content)
}

func (w *watched) WriteFileStaged(ctx context.Context, path string, content []byte, stage string) error {
	if err := w.staging(ctx, stage, bytes.NewReader(content)); err != nil {
		return err
	}
	return w.landing(stage, w.staged.WriteFileStaged(ctx, path, content, stage))
}

func (w *watched) WriteStreamStaged(ctx context.Context, path string, content io.Reader, stage string) error {
	if err := w.staging(ctx, stage, content); err != nil {
		return err
	}
	return w.landing(stage, w.staged.WriteStreamStaged(ctx, path, content, stage))
}

// landing keeps stage among the landed writes' where err is nil, and is err.
func (w *watched) landing(stage string, err error) error {
	if err == nil {
		w.mu.Lock()
		w.landed = append(w.landed, stage)
		w.mu.Unlock()
	}
	return err
}

// errStageLeft is a staged write that failed with its stage left behind, as
// a backend's best-effort removal of it may.
var errStageLeft = errors.New("the write failed after staging, its stage left")

// staging counts a staged write and keeps its stage. While kill or fail is
// set it leaves the stage holding content, as a write cut before its rename
// does: kill ends the goroutine there, as a killed engine never returns; fail
// answers [errStageLeft].
func (w *watched) staging(ctx context.Context, stage string, content io.Reader) error {
	w.mu.Lock()
	w.writes++
	w.stages = append(w.stages, stage)
	kill, fail := w.kill, w.fail
	w.mu.Unlock()
	if !kill && !fail {
		return nil
	}
	got, err := io.ReadAll(content)
	if err == nil {
		err = w.Sandbox.WriteFile(ctx, stage, got)
	}
	if err != nil {
		panic(fmt.Sprintf("leaving the stage %s of a cut write: %v", stage, err))
	}
	if kill {
		runtime.Goexit()
	}
	return errStageLeft
}

// killedWrite runs write with w killing its staged write, as an engine killed
// between a write's stage and its rename, and is the stage it left.
func killedWrite(t *testing.T, w *watched, write func()) string {
	t.Helper()
	w.mu.Lock()
	w.kill, w.stages = true, nil
	w.mu.Unlock()
	done := make(chan struct{})
	go func() {
		defer close(done)
		write()
	}()
	<-done
	w.mu.Lock()
	defer w.mu.Unlock()
	w.kill = false
	if len(w.stages) != 1 {
		t.Fatalf("the killed write staged at %q, want one stage", w.stages)
	}
	return w.stages[0]
}

// KilledHomeWrite has a new [sandbox.HomeFiles] over box write content to
// path and kills that write between its stage and its rename, as an engine
// killed mid-write; it is the stage the write left, beside its record.
func KilledHomeWrite(t *testing.T, box sandbox.Sandbox, path, content string) string {
	t.Helper()
	w, h := homeFiles(t, box)
	return killedWrite(t, w, func() { _ = writeAs(t.Context(), h, "WriteFile", path, content) })
}

// counts is how many execs, whole reads and writes the box was asked for.
func (w *watched) counts() (execs, reads, writes int) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.execs, w.reads, w.writes
}

// set sets the box's after and every.
func (w *watched) set(after, every func()) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.after, w.every = after, every
}

// homeFiles is box watched, and its home files with the work directory at
// ~/.crewlet.
func homeFiles(t *testing.T, box sandbox.Sandbox) (*watched, *sandbox.HomeFiles) {
	t.Helper()
	staged, ok := box.(StagedWrites)
	if !ok {
		t.Fatalf("a %T stages no write under a name its caller gives", box)
	}
	w := &watched{Sandbox: box, staged: staged, work: homePath(box, ".crewlet") + "/"}
	h, err := sandbox.NewHomeFiles(w, homePath(box, ".crewlet"))
	if err != nil {
		t.Fatal(err)
	}
	return w, h
}

// homePath is rel under the box's home.
func homePath(box sandbox.Sandbox, rel string) string {
	return strings.TrimRight(box.Home(), "/") + "/" + rel
}

// read is path's content through box, failing the case on an error.
func read(t *testing.T, box sandbox.Sandbox, path string) string {
	t.Helper()
	got, err := box.ReadFile(t.Context(), path)
	if err != nil {
		t.Fatalf("ReadFile %s: %v", path, err)
	}
	return string(got)
}

// refusedFor is whether err is a refusal of a path for where it leads, of
// the kind given, naming every one of words.
func refusedFor(err error, kind sandbox.PathRefusal, words ...string) bool {
	var refused *sandbox.PathRefusedError
	if !errors.As(err, &refused) || refused.Refusal != kind {
		return false
	}
	for _, word := range words {
		if !strings.Contains(err.Error(), word) {
			return false
		}
	}
	return true
}

// linkRefused is whether err is the contract's refusal of what a path is or
// where it leads.
func linkRefused(err error) bool {
	var refused *sandbox.PathRefusedError
	return errors.Is(err, sandbox.ErrNotRegularFile) || errors.As(err, &refused)
}

// A HOME FILE IS READ AND WRITTEN WHERE ITS LINK LEADS, a link at the file or
// on the way to it, absolute or relative, or a chain of them: the write lands
// in the target, so the link stays a link.
//
// Mutation: return the contract's refusal, or retry at the asked path.
func testAHomeFileIsReadAndWrittenWhereItsLinkLeads(t *testing.T, box sandbox.Sandbox, edit InPlace) {
	_, h := homeFiles(t, box)
	abs := func(rel string) string { return homePath(box, rel) }
	for _, c := range []struct {
		name  string
		links [][2]string
		asked string
		file  string
	}{
		{"absolute, at the file", [][2]string{{".kimi-code/mcp.json", abs("dotfiles/kimi/mcp.json")}},
			".kimi-code/mcp.json", "dotfiles/kimi/mcp.json"},
		{"relative, at the file", [][2]string{{".qwen/settings.json", "../dotfiles/qwen/settings.json"}},
			".qwen/settings.json", "dotfiles/qwen/settings.json"},
		{"absolute, on the way", [][2]string{{".codex", abs("dotfiles/codex")}}, ".codex/config.toml",
			"dotfiles/codex/config.toml"},
		{"relative, on the way", [][2]string{{".grok", "dotfiles/grok"}}, ".grok/config.json",
			"dotfiles/grok/config.json"},
		{"a chain", [][2]string{{".pi/agent.json", "../.pi-old/agent.json"},
			{".pi-old/agent.json", abs("dotfiles/pi/agent.json")}}, ".pi/agent.json", "dotfiles/pi/agent.json"},
	} {
		write(t, box, abs(c.file), []byte("seed"))
		for _, link := range c.links {
			edit.Link(t, abs(link[0]), link[1])
		}
		asked := abs(c.asked)
		if got, err := h.ReadFile(t.Context(), asked); err != nil || string(got) != "seed" {
			t.Errorf("%s: ReadFile through the link = %q, %v; want the target's %q", c.name, got, err, "seed")
		}
		if err := h.WriteFile(t.Context(), asked, []byte("written")); err != nil {
			t.Errorf("%s: WriteFile through the link: %v", c.name, err)
		} else if got := read(t, box, abs(c.file)); got != "written" {
			t.Errorf("%s: the target holds %q after a write through the link, want %q", c.name, got, "written")
		}
		if err := h.WriteStream(t.Context(), asked, strings.NewReader("streamed")); err != nil {
			t.Errorf("%s: WriteStream through the link: %v", c.name, err)
		} else if got := read(t, box, abs(c.file)); got != "streamed" {
			t.Errorf("%s: the target holds %q after a stream through the link, want %q", c.name, got, "streamed")
		}
	}
}

// EVERY READ OF A HOME FILE FOLLOWS ITS LINK, each open sized as the target's
// own: the whole read, the whole open, the stream, the tail and its stream,
// and a range.
//
// Mutation: leave one of the reads on the box's own contract.
func testEveryReadOfAHomeFileFollowsItsLink(t *testing.T, box sandbox.Sandbox, edit InPlace) {
	_, h := homeFiles(t, box)
	ctx := t.Context()
	whole := pattern(1000)
	write(t, box, homePath(box, "dotfiles/agent/events.jsonl"), whole)
	edit.Link(t, homePath(box, ".agent/events.jsonl"), homePath(box, "dotfiles/agent/events.jsonl"))
	asked := homePath(box, ".agent/events.jsonl")
	streamed := func(name string, r io.ReadCloser, size int64, err error, want []byte) {
		t.Helper()
		if err != nil {
			t.Errorf("%s through the link: %v", name, err)
			return
		}
		defer func() { _ = r.Close() }()
		got, err := io.ReadAll(r)
		if err != nil || !bytes.Equal(got, want) || size != int64(len(whole)) {
			t.Errorf("%s through the link = %d bytes of %d (%v), want %d of %d", name, len(got), size, err,
				len(want), len(whole))
		}
	}
	if got, err := h.ReadFile(ctx, asked); err != nil || !bytes.Equal(got, whole) {
		t.Errorf("ReadFile through the link = %d bytes, %v; want the target's %d", len(got), err, len(whole))
	}
	r, size, err := h.OpenWhole(ctx, asked)
	streamed("OpenWhole", r, size, err, whole)
	r, err = h.OpenFile(ctx, asked)
	streamed("OpenFile", r, int64(len(whole)), err, whole)
	tail, err := h.ReadTail(ctx, asked, 10)
	if err != nil || !bytes.Equal(tail.Data, whole[990:]) || tail.Size != int64(len(whole)) {
		t.Errorf("ReadTail through the link = %d bytes of %d, %v; want the target's last 10 of %d",
			len(tail.Data), tail.Size, err, len(whole))
	}
	r, size, err = h.OpenTail(ctx, asked, 10)
	streamed("OpenTail", r, size, err, whole[990:])
	r, size, err = h.OpenRange(ctx, asked, 100, 50)
	streamed("OpenRange", r, size, err, whole[100:150])
}

// A WRITE UNDER A LINKED DIRECTORY MAKES WHAT IS MISSING IN THE TARGET: the
// directories a harness's session file needs, beneath the directory the link
// names, made there rather than refused.
//
// Mutation: resolve only a path whose every directory exists.
func testAWriteUnderALinkedDirectoryMakesWhatIsMissing(t *testing.T, box sandbox.Sandbox, edit InPlace) {
	_, h := homeFiles(t, box)
	write(t, box, homePath(box, "dotfiles/codex/keep"), []byte("k"))
	edit.Link(t, homePath(box, ".codex"), homePath(box, "dotfiles/codex"))
	if err := h.WriteFile(t.Context(), homePath(box, ".codex/sessions/2026/new.jsonl"), []byte("new")); err != nil {
		t.Fatalf("WriteFile under the linked directory: %v", err)
	}
	if got := read(t, box, homePath(box, "dotfiles/codex/sessions/2026/new.jsonl")); got != "new" {
		t.Errorf("the target directory holds %q, want %q", got, "new")
	}
	err := h.WriteStream(t.Context(), homePath(box, ".codex/archive/s.tar"), strings.NewReader("archive"))
	if err != nil {
		t.Fatalf("WriteStream under the linked directory: %v", err)
	}
	if got := read(t, box, homePath(box, "dotfiles/codex/archive/s.tar")); got != "archive" {
		t.Errorf("the target directory holds %q, want %q", got, "archive")
	}
}

// A WRITE THROUGH A LINK LEADING TO NOTHING LANDS WHERE THE LINK LEADS, the
// directories it names made and the link kept: the box refuses the write as
// on the way ([sandbox.NotRegularFileError]), and the refusal is resolved.
// A stream's path, which a read finds absent, is resolved as well.
//
// Mutation: resolve a stream only where its read is refused, and the stream
// is refused.
func testAWriteThroughALinkLeadingToNothingLandsWhereItLeads(t *testing.T, box sandbox.Sandbox, edit InPlace) {
	_, h := homeFiles(t, box)
	edit.Link(t, homePath(box, ".x"), "nothere")
	if err := h.WriteFile(t.Context(), homePath(box, ".x/f"), []byte("w")); err != nil {
		t.Fatalf("WriteFile through the link leading to nothing: %v", err)
	}
	edit.Link(t, homePath(box, ".y"), "nowhere/deep")
	if err := h.WriteStream(t.Context(), homePath(box, ".y/g"), strings.NewReader("s")); err != nil {
		t.Fatalf("WriteStream through the link leading to nothing: %v", err)
	}
	for at, want := range map[string]string{"nothere/f": "w", "nowhere/deep/g": "s"} {
		if got := read(t, box, homePath(box, at)); got != want {
			t.Errorf("~/%s holds %q, want %q", at, got, want)
		}
	}
	write(t, box, homePath(box, "nothere/kept"), []byte("k"))
	if got := read(t, box, homePath(box, ".x/kept")); got != "k" {
		t.Errorf("~/.x/kept reads %q once ~/nothere/kept was written, want %q: the link was not kept", got, "k")
	}
}

// A LINK OUT OF THE HOME IS REFUSED, SAYING WHERE IT LEADS and what to do: keep
// the file under the home. Neither read nor write reaches the target, whether
// the link is at the file or on its way, relative or absolute.
//
// Mutation: follow a target out of the home, or refuse it without the link,
// where it leads or the remedy.
func testALinkOutOfTheHomeIsRefusedSayingWhereItLeads(t *testing.T, box sandbox.Sandbox, edit InPlace) {
	for _, c := range []struct{ name, asked, link, target string }{
		{"at the file", ".kimi-code/mcp.json", ".kimi-code/mcp.json", "../../outside/mcp.json"},
		{"relative, on the way", ".kimi/mcp.json", ".kimi", "../outside"},
		{"absolute, on the way", ".qwen/mcp.json", ".qwen", homePath(box, "../outside")},
	} {
		t.Run(c.name, func(t *testing.T) {
			_, h := homeFiles(t, box)
			asked := homePath(box, c.asked)
			edit.Link(t, homePath(box, c.link), c.target)
			words := []string{asked, "outside/mcp.json", "~/dotfiles", "~/.crewlet"}
			if got, err := h.ReadFile(t.Context(), asked); !refusedFor(err, sandbox.PathOutside, words...) ||
				got != nil {
				t.Errorf("ReadFile of a link out of the home = %q, %v; want it refused as leading out, naming %q",
					got, err, words)
			}
			if err := h.WriteFile(t.Context(), asked, []byte("x")); !refusedFor(err, sandbox.PathOutside, words...) {
				t.Errorf("WriteFile of a link out of the home = %v; want it refused as leading out, naming %q",
					err, words)
			}
			if err := h.WriteStream(t.Context(), asked, strings.NewReader("x")); !refusedFor(err,
				sandbox.PathOutside, words...) {
				t.Errorf("WriteStream of a link out of the home = %v; want it refused as leading out, naming %q",
					err, words)
			}
			if got, there := edit.Peek(t, homePath(box, "../outside/mcp.json")); there {
				t.Errorf("a write through the link put %q out of the home", got)
			}
		})
	}
}

// A LINK INTO THE WORK DIRECTORY IS REFUSED as one out of the home is, at the
// file or, absolute, on its way: a home file must not read or forge the
// engine's own records. (A relative link on the way is the box's own to
// follow, as it follows one anywhere in the home.)
//
// Mutation: judge the target by the home alone.
func testALinkIntoTheWorkDirectoryIsRefused(t *testing.T, box sandbox.Sandbox, edit InPlace) {
	for _, c := range []struct{ name, asked, link, target string }{
		{"at the file", ".codex/auth.json", ".codex/auth.json", "../.crewlet/token"},
		{"absolute, on the way", ".grok/token", ".grok", homePath(box, ".crewlet")},
	} {
		t.Run(c.name, func(t *testing.T) {
			_, h := homeFiles(t, box)
			write(t, box, homePath(box, ".crewlet/token"), []byte("secret"))
			asked := homePath(box, c.asked)
			edit.Link(t, homePath(box, c.link), c.target)
			if got, err := h.ReadFile(t.Context(), asked); !refusedFor(err, sandbox.PathOutside, asked,
				"~/.crewlet") || got != nil {
				t.Errorf("ReadFile of a link into the work directory = %q, %v; want it refused, naming it", got, err)
			}
			if err := h.WriteFile(t.Context(), asked, []byte("forged")); !refusedFor(err, sandbox.PathOutside,
				asked, "~/.crewlet") {
				t.Errorf("WriteFile of a link into the work directory = %v; want it refused", err)
			}
			if err := h.WriteStream(t.Context(), asked, strings.NewReader("forged")); !refusedFor(err,
				sandbox.PathOutside, asked, "~/.crewlet") {
				t.Errorf("WriteStream of a link into the work directory = %v; want it refused", err)
			}
			if got := read(t, box, homePath(box, ".crewlet/token")); got != "secret" {
				t.Errorf("the work directory's file holds %q, want it untouched", got)
			}
		})
	}
}

// A PATH IN THE WORK DIRECTORY IS NEVER RESOLVED: a link a run planted there
// stays refused as the contract refuses it, and the box is not asked.
//
// Mutation: resolve every path under the home.
func testAPathInTheWorkDirectoryIsNeverResolved(t *testing.T, box sandbox.Sandbox, edit InPlace) {
	w, h := homeFiles(t, box)
	write(t, box, homePath(box, "elsewhere/report"), []byte("planted"))
	asked := homePath(box, ".crewlet/report")
	edit.Link(t, asked, homePath(box, "elsewhere/report"))
	if got, err := h.ReadFile(t.Context(), asked); !errors.Is(err, sandbox.ErrNotRegularFile) || got != nil {
		t.Errorf("ReadFile of a link in the work directory = %q, %v; want it refused as a link", got, err)
	}
	if err := h.WriteFile(t.Context(), asked, []byte("x")); !errors.Is(err, sandbox.ErrNotRegularFile) {
		t.Errorf("WriteFile of a link in the work directory = %v; want it refused as a link", err)
	}
	if execs, _, _ := w.counts(); execs != 0 {
		t.Errorf("the box was asked to resolve %d times, want none for the work directory", execs)
	}
}

// A LINK LOOP IS REFUSED as leading round, never followed without end.
//
// Mutation: answer a loop as the contract's refusal of the link.
func testALinkLoopIsRefused(t *testing.T, box sandbox.Sandbox, edit InPlace) {
	_, h := homeFiles(t, box)
	edit.Link(t, homePath(box, ".loop/a"), "b")
	edit.Link(t, homePath(box, ".loop/b"), "a")
	asked := homePath(box, ".loop/a")
	if _, err := h.ReadFile(t.Context(), asked); !refusedFor(err, sandbox.PathLoops, asked) {
		t.Errorf("ReadFile of a link loop = %v; want it refused as looping, naming it", err)
	}
	if err := h.WriteFile(t.Context(), asked, []byte("x")); !refusedFor(err, sandbox.PathLoops, asked) {
		t.Errorf("WriteFile of a link loop = %v; want it refused as looping, naming it", err)
	}
}

// A REFUSAL NO LINK MADE IS THE BOX'S OWN, word for word, and the access is
// not tried again: a named pipe in the home is refused once.
//
// Mutation: retry where the resolution found no link, or answer another error.
func testARefusalNoLinkMadeIsTheBoxsOwn(t *testing.T, box sandbox.Sandbox, edit InPlace) {
	w, h := homeFiles(t, box)
	asked := homePath(box, ".config/pipe")
	edit.Pipe(t, asked)
	_, own := box.ReadFile(t.Context(), asked)
	_, err := h.ReadFile(t.Context(), asked)
	var refused *sandbox.NotRegularFileError
	if !errors.As(err, &refused) || own == nil || err.Error() != own.Error() {
		t.Errorf("ReadFile of a named pipe = %v; want the box's own %v", err, own)
	}
	ownWrite := box.WriteFile(t.Context(), asked, []byte("x"))
	err = h.WriteFile(t.Context(), asked, []byte("x"))
	if !errors.As(err, &refused) || ownWrite == nil || err.Error() != ownWrite.Error() {
		t.Errorf("WriteFile of a named pipe = %v; want the box's own %v", err, ownWrite)
	}
	if execs, reads, writes := w.counts(); execs != 2 || reads != 1 || writes != 1 {
		t.Errorf("the box was asked %d resolutions, %d reads and %d writes; want one resolution and one access "+
			"each, none again", execs, reads, writes)
	}
}

// A LINK SWAPPED IN AFTER THE RESOLVE IS REFUSED, NOT FOLLOWED: the access at
// the target goes through the contract, so a target the box made a link
// between the two is refused as one, though it leads inside the home.
//
// Mutation: resolve again and follow where the target is refused.
func testALinkSwappedInAfterTheResolveIsRefused(t *testing.T, box sandbox.Sandbox, edit InPlace) {
	w, h := homeFiles(t, box)
	secret := homePath(box, "secret.txt")
	write(t, box, secret, []byte("secret"))
	for _, which := range []string{"read", "write"} {
		target := homePath(box, "dotfiles/"+which+"/f")
		asked := homePath(box, "."+which+"/f")
		write(t, box, target, []byte("seed"))
		edit.Link(t, asked, target)
		w.set(func() { edit.Link(t, target, secret) }, nil)
		if which == "read" {
			if got, err := h.ReadFile(t.Context(), asked); !linkRefused(err) || string(got) == "secret" {
				t.Errorf("ReadFile of a target swapped for a link = %q, %v; want it refused", got, err)
			}
			continue
		}
		if err := h.WriteFile(t.Context(), asked, []byte("forged")); !linkRefused(err) {
			t.Errorf("WriteFile of a target swapped for a link = %v; want it refused", err)
		}
		if got := read(t, box, secret); got != "secret" {
			t.Errorf("the file the swapped link names holds %q, want it untouched", got)
		}
	}
}

// A STALE TARGET IS RESOLVED AGAIN ONCE AND NO MORE: a target cached from an
// earlier read is read without asking the box; one the contract now refuses is
// resolved again, and one refused after that is the answer, not a loop.
//
// Mutation: drop the cache, resolve a refused target without bound, or keep
// using a refused one.
func testAStaleTargetIsResolvedAgainOnceAndNoMore(t *testing.T, box sandbox.Sandbox, edit InPlace) {
	w, h := homeFiles(t, box)
	file := func(n string) string { return homePath(box, "dotfiles/"+n+"/f") }
	for _, n := range []string{"one", "two", "three", "four"} {
		write(t, box, file(n), []byte(n))
	}
	asked := homePath(box, ".stale/f")
	edit.Link(t, asked, file("one"))
	check := func(want string, execs int) {
		t.Helper()
		got, err := h.ReadFile(t.Context(), asked)
		if err != nil || string(got) != want {
			t.Errorf("ReadFile = %q, %v; want %q", got, err, want)
		}
		if n, _, _ := w.counts(); n != execs {
			t.Errorf("the box was asked to resolve %d times, want %d", n, execs)
		}
	}
	check("one", 1)
	check("one", 1)
	edit.Link(t, file("one"), file("two"))
	check("two", 2)
	edit.Link(t, file("two"), file("three"))
	w.set(nil, func() { edit.Link(t, file("three"), file("four")) })
	if got, err := h.ReadFile(t.Context(), asked); !linkRefused(err) || string(got) == "four" {
		t.Errorf("ReadFile of a target refused again after its second resolve = %q, %v; want it refused", got, err)
	}
	if n, _, _ := w.counts(); n != 3 {
		t.Errorf("the box was asked to resolve %d times in all, want 3: one more for the stale target", n)
	}
}

// A READ KEEPS ITS TARGET FOR THE WRAPPER'S LIFE, AND A WRITE NONE: a link
// re-pointed since a read resolved it, whose old target is still a file, is
// read from the old target until the wrapper goes (its caller gives one a
// launch or a collection), and a new wrapper reads the new one. A write
// resolves the link afresh every time, so it replaces the file the link
// names now, and asks the box each time.
//
// Mutation: drop the read's cache, or cache a write's target, and a row goes
// red.
func testAReadKeepsItsTargetForTheWrappersLifeAndAWriteNone(t *testing.T, box sandbox.Sandbox, edit InPlace) {
	w, h := homeFiles(t, box)
	file := func(n string) string { return homePath(box, "dotfiles/"+n+"/config") }
	write(t, box, file("old"), []byte("old"))
	write(t, box, file("new"), []byte("new"))
	asked := homePath(box, ".codex/config")
	edit.Link(t, asked, file("old"))
	if got, err := h.ReadFile(t.Context(), asked); err != nil || string(got) != "old" {
		t.Fatalf("ReadFile through the link = %q, %v; want %q", got, err, "old")
	}
	edit.Link(t, asked, file("new"))
	for range 2 {
		if err := h.WriteFile(t.Context(), asked, []byte("written")); err != nil {
			t.Fatalf("WriteFile through the re-pointed link: %v", err)
		}
	}
	if execs, _, _ := w.counts(); execs != 3 {
		t.Errorf("the box was asked to resolve %d times, want 3: once for the read, once for each write", execs)
	}
	for at, want := range map[string]string{"old": "old", "new": "written"} {
		if got := read(t, box, file(at)); got != want {
			t.Errorf("~/dotfiles/%s/config holds %q, want %q", at, got, want)
		}
	}
	if got, err := h.ReadFile(t.Context(), asked); err != nil || string(got) != "old" {
		t.Errorf("ReadFile through the re-pointed link = %q, %v; want the old target's %q for the wrapper's life",
			got, err, "old")
	}
	_, fresh := homeFiles(t, box)
	if got, err := fresh.ReadFile(t.Context(), asked); err != nil || string(got) != "written" {
		t.Errorf("a new wrapper's ReadFile = %q, %v; want the new target's %q", got, err, "written")
	}
}

// writeAs is content written to path through h by how, WriteFile or
// WriteStream.
func writeAs(ctx context.Context, h *sandbox.HomeFiles, how, path, content string) error {
	if how == "WriteFile" {
		return h.WriteFile(ctx, path, []byte(content))
	}
	return h.WriteStream(ctx, path, strings.NewReader(content))
}

// A KILLED WRITE LEAVES ITS TARGET WHOLE, AND A CLEAR TAKES ITS STAGE: a write
// killed between its stage and its rename leaves the file it was replacing as
// it was, and its stage, recorded before the stage existed; the next launch's
// clear, a new wrapper over the home, removes the stage and its record, so a
// file put at that name later is no longer the write's. The suite's box
// stands for the home; a new pod over a kept kubernetes home is
// TestAKilledHomeWriteIsClearedByTheNextLaunchOverItsKeptHome.
//
// Mutation: record after staging, drop the record in a defer, or keep the
// record through a clear, and a row goes red.
func testAKilledWriteLeavesItsTargetWholeAndAClearTakesItsStage(t *testing.T, box sandbox.Sandbox, _ InPlace) {
	w, h := homeFiles(t, box)
	target := homePath(box, ".config/tool/settings.json")
	write(t, box, target, []byte("old"))
	for _, how := range []string{"WriteFile", "WriteStream"} {
		stage := killedWrite(t, w, func() { _ = writeAs(t.Context(), h, how, target, how) })
		if got := read(t, box, target); got != "old" {
			t.Errorf("a %s killed before its rename left the target holding %q, want %q", how, got, "old")
		}
		if got := read(t, box, stage); got != how {
			t.Fatalf("a %s killed before its rename left %s holding %q, want its content", how, stage, got)
		}
		_, next := homeFiles(t, box)
		for _, want := range []string{"", "planted"} {
			if err := next.ClearStaged(t.Context()); err != nil {
				t.Fatalf("ClearStaged after the killed %s: %v", how, err)
			}
			if got := read(t, box, stage); got != want {
				t.Errorf("after a clear, %s holds %q, want %q", stage, got, want)
			}
			write(t, box, stage, []byte("planted"))
		}
	}
}

// A FAILED WRITE'S LEFT STAGE IS CLEARED BY ITS RECORD: a staged write that
// fails may leave its stage (a backend's removal of it is best effort, and a
// pod's may never hear it was made), so a failed write keeps its record, and
// the next launch's clear, a new wrapper over the home, removes the stage by
// it and the record with it, so a file put at that name later stays.
//
// Mutation: drop the record on every return, and the stage outlives it.
func testAFailedWritesLeftStageIsClearedByItsRecord(t *testing.T, box sandbox.Sandbox, _ InPlace) {
	w, h := homeFiles(t, box)
	target := homePath(box, ".config/tool/settings.json")
	write(t, box, target, []byte("old"))
	for _, how := range []string{"WriteFile", "WriteStream"} {
		w.mu.Lock()
		w.fail, w.stages = true, nil
		w.mu.Unlock()
		err := writeAs(t.Context(), h, how, target, how)
		w.mu.Lock()
		w.fail = false
		stages := slices.Clone(w.stages)
		w.mu.Unlock()
		if !errors.Is(err, errStageLeft) || len(stages) != 1 {
			t.Fatalf("a failing %s = %v, staged at %q; want it failed once staged", how, err, stages)
		}
		if got := read(t, box, stages[0]); got != how {
			t.Fatalf("the failed %s left %s holding %q, want its content", how, stages[0], got)
		}
		for _, want := range []string{"", "planted"} {
			_, next := homeFiles(t, box)
			if err := next.ClearStaged(t.Context()); err != nil {
				t.Fatalf("ClearStaged after the failed %s: %v", how, err)
			}
			if got := read(t, box, stages[0]); got != want {
				t.Errorf("after a clear, the failed %s's stage %s holds %q, want %q", how, stages[0], got, want)
			}
			write(t, box, stages[0], []byte("planted"))
		}
	}
	if got := read(t, box, target); got != "old" {
		t.Errorf("the failed writes left the target holding %q, want %q", got, "old")
	}
}

// ANOTHER WRITER'S STAGE SURVIVES A WRITE AND A CLEAR: what stands beside a
// home file under a staged name the run did not record (another engine's,
// the backends' own, one under the run's own prefix) is never removed, and a
// write that landed keeps no record, so a file put later at the name it
// staged under stays through a clear.
//
// Mutation: sweep beside the target on a write, clear by prefix, or keep a
// landed write's record.
func testAnotherWritersStageSurvivesAWriteAndAClear(t *testing.T, box sandbox.Sandbox, edit InPlace) {
	w, h := homeFiles(t, box)
	dir := func(rel string) string { return homePath(box, "dotfiles/kimi/"+rel) }
	others := []string{dir(".crewlet-home-OTHER"), dir(".crewlet-tmp-left"), dir(".crewlet-write-left")}
	write(t, box, dir("mcp.json"), []byte("seed"))
	for _, other := range others {
		write(t, box, other, []byte("theirs"))
	}
	asked := homePath(box, ".kimi-code/mcp.json")
	edit.Link(t, asked, dir("mcp.json"))
	for _, how := range []string{"WriteFile", "WriteStream"} {
		if err := writeAs(t.Context(), h, how, asked, how); err != nil {
			t.Fatalf("%s through the link: %v", how, err)
		}
		if got := read(t, box, dir("mcp.json")); got != how {
			t.Errorf("%s through the link: the target holds %q, want %q", how, got, how)
		}
	}
	w.mu.Lock()
	landed := slices.Clone(w.landed)
	w.mu.Unlock()
	for _, stage := range landed {
		write(t, box, stage, []byte("planted"))
	}
	if err := h.ClearStaged(t.Context()); err != nil {
		t.Fatalf("ClearStaged: %v", err)
	}
	for _, other := range others {
		if got := read(t, box, other); got != "theirs" {
			t.Errorf("a write and a clear left %s holding %q, want it untouched", other, got)
		}
	}
	for _, stage := range landed {
		if got := read(t, box, stage); got != "planted" {
			t.Errorf("a clear took %s, where a landed write staged: %q", stage, got)
		}
	}
}

// A CLEAR OF RECORDS REACHED THROUGH A LINK IS REFUSED, removing nothing: a
// run that points the box's records at a directory of its own making would
// otherwise have the clear remove whatever its forged records name.
//
// Mutation: enter the records wherever a link leads, and the forged record's
// file goes.
func testAClearOfRecordsReachedThroughALinkIsRefused(t *testing.T, box sandbox.Sandbox, edit InPlace) {
	_, h := homeFiles(t, box)
	stage := homePath(box, "dotfiles/kimi/.crewlet-home-FORGED")
	write(t, box, stage, []byte("theirs"))
	write(t, box, homePath(box, "elsewhere/R"), []byte("dotfiles/kimi/.crewlet-home-FORGED"))
	write(t, box, homePath(box, ".crewlet/.keep"), []byte("x"))
	edit.Link(t, homePath(box, ".crewlet/home-staged"), "../elsewhere")
	if err := h.ClearStaged(t.Context()); !refusedFor(err, sandbox.PathOutside) {
		t.Errorf("ClearStaged of records reached through a link = %v, want it refused as leading out", err)
	}
	if got := read(t, box, stage); got != "theirs" {
		t.Errorf("the refused clear left %s holding %q, want it untouched", stage, got)
	}
}
