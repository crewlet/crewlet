package sandboxtest

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/crewlet/crewlet/internal/sandbox"
)

// HomeFiles drives the file contract for a HOME FILE kept as a link
// ([sandbox.HomeFiles]): a link in the home is read and written wherever it
// leads, through the contract in the home and by the box's own reach beyond
// it; only a link into the work directory, or past 40 links, is refused.
//
// ONE SUITE FOR EVERY BACKEND, the twin included, as [Box] is: each resolves a
// link in its own box and accesses its own files. fresh is as [Box]'s, its
// [InPlace] with Link, Pipe, Peek, Plant, Chmod and Mode.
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
		{"ALinkOutOfTheHomeIsFollowedWhereverItLeads", testALinkOutOfTheHomeIsFollowedWhereverItLeads},
		{"AWriteToAReadOnlyTargetFailsByName", testAWriteToAReadOnlyTargetFailsByName},
		{"AWriteInADirectoryTheBoxCannotWriteFailsByName", testAWriteInADirectoryTheBoxCannotWriteFailsByName},
		{"AFileTheEngineKeepsIsReplacedThroughItsLink", testAFileTheEngineKeepsIsReplacedThroughItsLink},
		{"ARefusedWriteReadsAlikeEachTime", testARefusedWriteReadsAlikeEachTime},
		{"ADirectoryAWriteMakesIsTheBoxUsersOwn", testADirectoryAWriteMakesIsTheBoxUsersOwn},
		{"ATargetOutOfTheHomeThatIsNoFileIsRefused", testATargetOutOfTheHomeThatIsNoFileIsRefused},
		{"AChainOutOfTheHomeIsFollowedThrough40LinksAndNoMore", testAChainOutOfTheHomeIsFollowedThrough40LinksAndNoMore},
		{"AStreamOutOfTheHomeReadsWhatTheFileGrows", testAStreamOutOfTheHomeReadsWhatTheFileGrows},
		{"AKilledWriteOutOfTheHomeIsClearedByItsRecord", testAKilledWriteOutOfTheHomeIsClearedByItsRecord},
		{"AStreamOutOfTheHomeWhoseSourceBreaksLeavesNoStage", testAStreamOutOfTheHomeWhoseSourceBreaksLeavesNoStage},
		{"ALinkIntoTheWorkDirectoryIsRefused", testALinkIntoTheWorkDirectoryIsRefused},
		{"APathInTheWorkDirectoryIsNeverResolved", testAPathInTheWorkDirectoryIsNeverResolved},
		{"ALinkLoopIsRefused", testALinkLoopIsRefused},
		{"ALinkWhoseTargetHoldsANewlineIsRefusedByName", testALinkWhoseTargetHoldsANewlineIsRefusedByName},
		{"ARefusalNoLinkMadeIsTheBoxsOwn", testARefusalNoLinkMadeIsTheBoxsOwn},
		{"ALinkSwappedInAfterTheResolveIsRefused", testALinkSwappedInAfterTheResolveIsRefused},
		{"AStaleTargetIsResolvedAgainOnceAndNoMore", testAStaleTargetIsResolvedAgainOnceAndNoMore},
		{"AReadKeepsItsTargetForTheWrappersLifeAndAWriteNone", testAReadKeepsItsTargetForTheWrappersLifeAndAWriteNone},
		{"AKilledWriteLeavesItsTargetWholeAndAClearTakesItsStage", testAKilledWriteLeavesItsTargetWholeAndAClearTakesItsStage},
		{"AFailedWritesLeftStageIsClearedByItsRecord", testAFailedWritesLeftStageIsClearedByItsRecord},
		{"AnotherWritersStageSurvivesAWriteAndAClear", testAnotherWritersStageSurvivesAWriteAndAClear},
		{"AClearOfRecordsReachedThroughALinkIsRefused", testAClearOfRecordsReachedThroughALinkIsRefused},
		{"AClearTakesNoStageInTheWorkDirectory", testAClearTakesNoStageInTheWorkDirectory},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			box, edit := fresh(t)
			c.fn(t, box, edit)
		})
	}
}

// StagedWrites is a box's writes through a staged name their caller gives
// ([sandbox.HomeFiles]), which a box that wraps another forwards.
type StagedWrites interface {
	ReplaceFileStaged(ctx context.Context, path string, content []byte, stage string) error
	WriteFileStaged(ctx context.Context, path string, content []byte, stage string) error
	WriteStreamStaged(ctx context.Context, path string, content io.Reader, stage string) error
}

// BeyondHome is a box's reach of a file beyond its home ([sandbox.HomeFiles]
// follows a home file's link there), which a box that wraps another
// forwards.
type BeyondHome interface {
	OpenWholeOutside(ctx context.Context, path string) (io.ReadCloser, int64, error)
	OpenFileOutside(ctx context.Context, path string) (io.ReadCloser, error)
	OpenTailOutside(ctx context.Context, path string, n int64) (io.ReadCloser, int64, error)
	OpenRangeOutside(ctx context.Context, path string, off, n int64) (io.ReadCloser, int64, error)
	WriteOutsideStaged(ctx context.Context, path string, content io.Reader, stage string) error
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
	beyond               BeyondHome
	work, home           string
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

func (w *watched) ReplaceFileStaged(ctx context.Context, path string, content []byte, stage string) error {
	if err := w.staging(ctx, stage, bytes.NewReader(content)); err != nil {
		return err
	}
	return w.landing(stage, w.staged.ReplaceFileStaged(ctx, path, content, stage))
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

func (w *watched) OpenWholeOutside(ctx context.Context, path string) (io.ReadCloser, int64, error) {
	w.mu.Lock()
	w.reads++
	w.mu.Unlock()
	return w.beyond.OpenWholeOutside(ctx, path)
}

func (w *watched) OpenFileOutside(ctx context.Context, path string) (io.ReadCloser, error) {
	return w.beyond.OpenFileOutside(ctx, path)
}

func (w *watched) OpenTailOutside(ctx context.Context, path string, n int64) (io.ReadCloser, int64, error) {
	return w.beyond.OpenTailOutside(ctx, path, n)
}

func (w *watched) OpenRangeOutside(ctx context.Context, path string, off, n int64) (io.ReadCloser, int64, error) {
	return w.beyond.OpenRangeOutside(ctx, path, off, n)
}

func (w *watched) WriteOutsideStaged(ctx context.Context, path string, content io.Reader, stage string) error {
	if err := w.staging(ctx, stage, content); err != nil {
		return err
	}
	return w.landing(stage, w.beyond.WriteOutsideStaged(ctx, path, content, stage))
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
	switch {
	case err != nil:
	case strings.HasPrefix(stage, w.home):
		err = w.Sandbox.WriteFile(ctx, stage, got)
	default:
		// Beyond the home the contract writes nothing: the stage is left by
		// the box's own reach there, through a stage of its own beside it.
		err = w.beyond.WriteOutsideStaged(ctx, stage, bytes.NewReader(got), stage+".cut")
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
	beyond, ok := box.(BeyondHome)
	if !ok {
		t.Fatalf("a %T reaches no file beyond its home", box)
	}
	w := &watched{Sandbox: box, staged: staged, beyond: beyond, work: homePath(box, ".crewlet") + "/",
		home: homePath(box, "")}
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
		{"a chain", [][2]string{{".grok/chain.json", "../.grok-old/chain.json"},
			{".grok-old/chain.json", abs("dotfiles/grok-chain/chain.json")}}, ".grok/chain.json", "dotfiles/grok-chain/chain.json"},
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
	whole := pattern(1000)
	write(t, box, homePath(box, "dotfiles/agent/events.jsonl"), whole)
	edit.Link(t, homePath(box, ".agent/events.jsonl"), homePath(box, "dotfiles/agent/events.jsonl"))
	everyRead(t, h, homePath(box, ".agent/events.jsonl"), whole)
}

// everyRead holds every read of asked through h to whole, its target's
// content: the whole read, the whole open, the stream, the tail and its
// stream, and a range, each sized as the target.
func everyRead(t *testing.T, h *sandbox.HomeFiles, asked string, whole []byte) {
	t.Helper()
	ctx := t.Context()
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
	if err != nil || !bytes.Equal(tail.Data, whole[len(whole)-10:]) || tail.Size != int64(len(whole)) {
		t.Errorf("ReadTail through the link = %d bytes of %d, %v; want the target's last 10 of %d",
			len(tail.Data), tail.Size, err, len(whole))
	}
	r, size, err = h.OpenTail(ctx, asked, 10)
	streamed("OpenTail", r, size, err, whole[len(whole)-10:])
	r, size, err = h.OpenRange(ctx, asked, 100, 50)
	streamed("OpenRange", r, size, err, whole[100:150])
}

// growingBytes is more than every buffer between a box's read and its reader
// holds (a pipe, a stream's frames, a socket's), so the read is still short
// of the file's end when the file grows.
const growingBytes = 24 << 20

// A STREAM OUT OF THE HOME READS WHAT THE FILE GROWS, as one in it does: an
// OpenFile through a link out of the home reads to the end the file has when
// the read gets there, never the size it had at the open.
//
// Mutation: read beyond the home as a range to the open's size, and the
// appended bytes are missed.
func testAStreamOutOfTheHomeReadsWhatTheFileGrows(t *testing.T, box sandbox.Sandbox, edit InPlace) {
	_, h := homeFiles(t, box)
	whole, more := pattern(growingBytes), []byte("appended after the open\n")
	edit.Plant(t, beyond(box, "agent/events.jsonl"), whole)
	edit.Link(t, homePath(box, ".agent/events.jsonl"), beyond(box, "agent/events.jsonl"))
	r, err := h.OpenFile(t.Context(), homePath(box, ".agent/events.jsonl"))
	if err != nil {
		t.Fatalf("OpenFile through the link: %v", err)
	}
	defer func() { _ = r.Close() }()
	head := make([]byte, 1024)
	if _, err = io.ReadFull(r, head); err != nil {
		t.Fatalf("reading the stream's start: %v", err)
	}
	edit.Append(t, beyond(box, "agent/events.jsonl"), more)
	rest, err := io.ReadAll(r)
	if err != nil || !bytes.Equal(append(head, rest...), append(whole, more...)) {
		t.Errorf("the stream read %d bytes (%v), want the %d the file held once grown, its last %q",
			len(head)+len(rest), err, len(whole)+len(more), more)
	}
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

// beyond is rel in a directory beside the box's home, spelled from the home
// ("~/../outside/rel"), so every box's edits and the links a case makes reach
// the same place: the person's files out of the home.
func beyond(box sandbox.Sandbox, rel string) string { return homePath(box, "../outside/"+rel) }

// A LINK OUT OF THE HOME IS FOLLOWED WHEREVER IT LEADS, at the file or on its
// way, relative or absolute: every read reads the target, a write and a
// stream replace it, the link kept and no stage left beside it.
//
// Mutation: refuse a target beyond the home, reach it through the box's own
// contract, or write the link's own path, and a row goes red.
func testALinkOutOfTheHomeIsFollowedWhereverItLeads(t *testing.T, box sandbox.Sandbox, edit InPlace) {
	for _, c := range []struct{ name, asked, link, target, file string }{
		{"relative, at the file", ".kimi-code/mcp.json", ".kimi-code/mcp.json", "../../outside/kimi/mcp.json",
			"kimi/mcp.json"},
		{"absolute, at the file", ".nix/mcp.json", ".nix/mcp.json", beyond(box, "nix/mcp.json"), "nix/mcp.json"},
		{"relative, on the way", ".grok/mcp.json", ".grok", "../outside/grok", "grok/mcp.json"},
		{"absolute, on the way", ".qwen/mcp.json", ".qwen", beyond(box, "qwen"), "qwen/mcp.json"},
	} {
		t.Run(c.name, func(t *testing.T) {
			w, h := homeFiles(t, box)
			whole := pattern(1000)
			edit.Plant(t, beyond(box, c.file), whole)
			asked := homePath(box, c.asked)
			edit.Link(t, homePath(box, c.link), c.target)
			everyRead(t, h, asked, whole)
			for _, how := range []string{"WriteFile", "WriteStream"} {
				if err := writeAs(t.Context(), h, how, asked, how); err != nil {
					t.Errorf("%s through the link: %v", how, err)
				} else if got, _ := edit.Peek(t, beyond(box, c.file)); string(got) != how {
					t.Errorf("the target holds %q after a %s through the link, want %q", got, how, how)
				}
			}
			if _, err := box.ReadFile(t.Context(), asked); !linkRefused(err) {
				t.Errorf("the box's own read of %s = %v, want it refused: the writes replaced the link", asked, err)
			}
			w.mu.Lock()
			stages := slices.Clone(w.stages)
			w.mu.Unlock()
			beyondStages := 0
			for _, stage := range stages {
				if !strings.HasPrefix(stage, w.home) {
					beyondStages++
				}
				if got, there := edit.Peek(t, stage); there {
					t.Errorf("a write through the link left its stage %s holding %q", stage, got)
				}
			}
			if beyondStages != 2 {
				t.Errorf("the writes staged at %q, want one stage beyond the home each", stages)
			}
		})
	}
}

// A WRITE TO A READ-ONLY TARGET FAILS NAMING THE PATH ASKED, the target
// untouched, in the home or beyond it, at an absolute or relative link's end,
// through a link on its way or a plain file: one whose mode grants no write
// is not replaced, though its directory would let it be. The mode decides,
// never the box user's access, so a box whose exec runs as root refuses it
// too, and a file whose owner may not write it but its group may is written,
// its mode kept. It is judged before what it is: a read-only pipe is refused
// as read-only.
//
// Mutation: judge by access or the link's own path, replace the target
// whatever its mode, look at what it is first, or name only the target, and
// a row goes red.
func testAWriteToAReadOnlyTargetFailsByName(t *testing.T, box sandbox.Sandbox, edit InPlace) {
	_, h := homeFiles(t, box)
	for _, c := range []struct{ name, asked, target, linkAt, linkTo string }{
		{"beyond, at a link's end", homePath(box, ".config/ro/settings.json"), beyond(box, "ro/settings.json"),
			homePath(box, ".config/ro/settings.json"), beyond(box, "ro/settings.json")},
		{"in the home, at a link's end", homePath(box, ".config/rolink"), homePath(box, "rotarget"),
			homePath(box, ".config/rolink"), homePath(box, "rotarget")},
		{"in the home, at a relative link's end", homePath(box, ".config/rorel"), homePath(box, "rorel"),
			homePath(box, ".config/rorel"), "../rorel"},
		{"in the home, through a link on its way", homePath(box, ".rodir/settings.json"),
			homePath(box, "rodir/settings.json"), homePath(box, ".rodir"), "rodir"},
		{"in the home, a plain file", homePath(box, ".config/roplain"), homePath(box, ".config/roplain"), "", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			target := c.target
			if c.linkAt != "" {
				edit.Link(t, c.linkAt, c.linkTo)
			}
			edit.Plant(t, target, []byte("seed"))
			edit.Chmod(t, target, 0o444)
			for _, how := range []string{"WriteFile", "WriteStream"} {
				if err := writeAs(t.Context(), h, how, c.asked, how); !refusedFor(err, sandbox.PathDenied, c.asked,
					"read-only", "writable") {
					t.Errorf("%s of a read-only target = %v; want it refused by name, saying what to do", how, err)
				}
			}
			if got, _ := edit.Peek(t, target); string(got) != "seed" {
				t.Errorf("the read-only target holds %q, want it untouched", got)
			}
			if got, err := h.ReadFile(t.Context(), c.asked); err != nil || string(got) != "seed" {
				t.Errorf("ReadFile of the read-only target = %q, %v; want it read", got, err)
			}
		})
	}
	edit.Pipe(t, beyond(box, "ro/pipe"))
	edit.Chmod(t, beyond(box, "ro/pipe"), 0o444)
	edit.Link(t, homePath(box, ".config/ropipe"), beyond(box, "ro/pipe"))
	if err := h.WriteFile(t.Context(), homePath(box, ".config/ropipe"), []byte("x")); !refusedFor(err,
		sandbox.PathDenied, "read-only") {
		t.Errorf("WriteFile of a read-only pipe = %v; want it refused as read-only, before what it is", err)
	}
	for _, mode := range []fs.FileMode{0o464, 0o640} {
		for at, target := range map[string]string{"beyond": beyond(box, "kept/settings.json"),
			"in the home": homePath(box, "kept/settings.json")} {
			asked := homePath(box, ".config/kept-"+strconv.Itoa(int(mode))+"-"+strings.ReplaceAll(at, " ", "-"))
			edit.Plant(t, target, []byte("seed"))
			edit.Link(t, asked, target)
			edit.Chmod(t, target, mode)
			for _, how := range []string{"WriteFile", "WriteStream"} {
				if err := writeAs(t.Context(), h, how, asked, how); err != nil {
					t.Errorf("%s of a %s target of mode %v = %v; want it written, its mode granting a write",
						how, at, mode, err)
				}
				if got := edit.Mode(t, target); got != mode {
					t.Errorf("after a %s, the %s target's mode is %v, want %v kept", how, at, got, mode)
				}
			}
			if got, _ := edit.Peek(t, target); string(got) != "WriteStream" {
				t.Errorf("the %s target of mode %v holds %q, want the last write", at, mode, got)
			}
		}
	}
}

// A DIRECTORY A WRITE MAKES IS THE BOX USER'S OWN, mode 0700, on every
// backend, in the home and beyond it: a link leading to nothing is written
// where it leads, and what the write makes there opens to nobody else.
//
// Mutation: make the directories under the box's umask, and a row goes red.
func testADirectoryAWriteMakesIsTheBoxUsersOwn(t *testing.T, box sandbox.Sandbox, edit InPlace) {
	_, h := homeFiles(t, box)
	for at, target := range map[string]string{"beyond": beyond(box, "made/deep"), "in the home": "made/deep"} {
		asked := homePath(box, ".made-"+strings.ReplaceAll(at, " ", "-"))
		edit.Link(t, asked, target)
		if err := h.WriteFile(t.Context(), asked+"/f", []byte("w")); err != nil {
			t.Fatalf("WriteFile through a link %s leading to nothing: %v", at, err)
		}
		made := target
		if !strings.HasPrefix(made, "/") {
			made = homePath(box, made)
		}
		for _, dir := range []string{made[:strings.LastIndex(made, "/")], made} {
			if got := edit.Mode(t, dir); got != 0o700 {
				t.Errorf("the write %s made %s with mode %v, want 0700", at, dir, got)
			}
		}
	}
}

// A WRITE IN A DIRECTORY THE BOX CANNOT WRITE FAILS BY NAME: a write stages
// beside the file it replaces, so a writable target whose directory the
// box's user cannot write is refused naming the directory, never written in
// place, where a reader could find it half written. Out of the home the
// directory is looked at first: a read-only target there is refused for it.
//
// Mutation: write the target in place where its directory refuses a stage,
// or judge a target out of the home by its mode before its directory.
func testAWriteInADirectoryTheBoxCannotWriteFailsByName(t *testing.T, box sandbox.Sandbox, edit InPlace) {
	_, h := homeFiles(t, box)
	target, readOnly := beyond(box, "locked/settings.json"), beyond(box, "locked/ro.json")
	edit.Plant(t, target, []byte("seed"))
	edit.Plant(t, readOnly, []byte("seed"))
	edit.Chmod(t, readOnly, 0o444)
	if !edit.Chmod(t, beyond(box, "locked"), 0o500) {
		return // root writes any directory
	}
	for asked, at := range map[string]string{homePath(box, ".config/locked/settings.json"): target,
		homePath(box, ".config/locked/ro.json"): readOnly} {
		edit.Link(t, asked, at)
		for _, how := range []string{"WriteFile", "WriteStream"} {
			err := writeAs(t.Context(), h, how, asked, how)
			if !refusedFor(err, sandbox.PathDenied, asked, "locked", "cannot be written") ||
				strings.Contains(err.Error(), "its mode granting no write") {
				t.Errorf("%s of %s in a directory the box cannot write = %v; want it refused naming the "+
					"directory", how, at, err)
			}
		}
		if got, _ := edit.Peek(t, at); string(got) != "seed" {
			t.Errorf("%s holds %q, want it untouched", at, got)
		}
	}
}

// A FILE THE ENGINE KEEPS WHOLE IS REPLACED THROUGH THE LINK A PERSON KEEPS IT
// BY: a setup step's file, written at launch and again over itself, lands
// where its link leads, in the home and beyond it, the link kept, and is read
// back through it. A plain file is the engine's own, replaced though a step
// closed it to 0400; a linked one that grants no write is the person's, left
// as it is. A refusal names the path asked.
//
// Mutation: write a step's file through the box's own contract, replace the
// link, or hold a plain file to its mode, and a check below goes red.
func testAFileTheEngineKeepsIsReplacedThroughItsLink(t *testing.T, box sandbox.Sandbox, edit InPlace) {
	setup := func(path, content string) error {
		return sandbox.ApplySetup(t.Context(), box, []sandbox.SetupStep{{Name: "token",
			Files: map[string]string{path: content}}}, nil)
	}
	for at, target := range map[string]string{"in the home": homePath(box, "dotfiles/token"),
		"beyond": beyond(box, "secrets/token")} {
		asked := homePath(box, ".config/linked-"+strings.ReplaceAll(at, " ", "-"))
		edit.Plant(t, target, []byte("the person's"))
		edit.Link(t, asked, target)
		for _, content := range []string{"at launch", "renewed"} {
			if err := setup(asked, content); err != nil {
				t.Errorf("%s: a step's file kept as a link: %v", at, err)
			}
			if got, _ := edit.Peek(t, target); string(got) != content {
				t.Errorf("%s: the link's target holds %q, want %q", at, got, content)
			}
			if got, err := sandbox.ReadHomeFile(t.Context(), box, asked); err != nil || string(got) != content {
				t.Errorf("%s: the file reads %q (%v) through its link, want %q", at, got, err, content)
			}
		}
		if _, err := box.ReadFile(t.Context(), asked); !linkRefused(err) {
			t.Errorf("%s: the box's own read of %s = %v, want it refused: the link was replaced", at, asked, err)
		}
		edit.Chmod(t, target, 0o400)
		if err := setup(asked, "over the person's"); !refusedFor(err, sandbox.PathDenied, asked) {
			t.Errorf("%s: a step's file whose link leads to a read-only file = %v, want it refused naming %s",
				at, err, asked)
		}
		if got, _ := edit.Peek(t, target); string(got) != "renewed" {
			t.Errorf("%s: the read-only target holds %q after the refused step, want it untouched", at, got)
		}
	}
	plain := homePath(box, ".ssh/id_closed")
	edit.Plant(t, plain, []byte("the last launch's"))
	edit.Chmod(t, plain, 0o400)
	if err := setup(plain, "this launch's"); err != nil {
		t.Errorf("a step's own file closed to 0400: %v, want it replaced", err)
	}
	if got, _ := edit.Peek(t, plain); string(got) != "this launch's" {
		t.Errorf("a step's own file closed to 0400 holds %q, want this launch's", got)
	}
	loop := homePath(box, ".config/round")
	edit.Link(t, loop, "round")
	if err := setup(loop, "x"); !refusedFor(err, sandbox.PathLoops, loop) {
		t.Errorf("a step's file kept as a link to itself = %v, want it refused as looping, naming %s", err, loop)
	}
}

// A REFUSED WRITE READS ALIKE EACH TIME: a write tried on every poll is told
// once, by its words, so they never hold the name it staged or recorded
// under, drawn afresh each time. A home whose directory the box cannot write,
// of a plain file, a linked one, and the records' own.
//
// Mutation: hand back a backend's words with the staged name in them, or the
// record's path, and two tries differ.
func testARefusedWriteReadsAlikeEachTime(t *testing.T, box sandbox.Sandbox, edit InPlace) {
	plain, linked := homePath(box, "shut/plain"), homePath(box, ".config/shut")
	edit.Plant(t, plain, []byte("seed"))
	edit.Plant(t, homePath(box, "shut/target"), []byte("seed"))
	edit.Link(t, linked, homePath(box, "shut/target"))
	alike := func(asked string) {
		t.Helper()
		first := sandbox.ReplaceHomeFile(t.Context(), box, asked, []byte("x"))
		again := sandbox.ReplaceHomeFile(t.Context(), box, asked, []byte("x"))
		if first == nil || again == nil {
			t.Errorf("writes of %s in a directory closed to the box = %v, %v; want both refused", asked, first, again)
		} else if first.Error() != again.Error() {
			t.Errorf("a write of %s refused twice reads:\n%v\n%v\nwant one refusal alike each time", asked, first, again)
		}
	}
	if !edit.Chmod(t, homePath(box, "shut"), 0o500) {
		return // root writes any directory
	}
	alike(plain)
	alike(linked)
	records := homePath(box, ".crewlet/home-staged")
	edit.Plant(t, records+"/seed", []byte("seed"))
	edit.Chmod(t, records, 0o500)
	alike(linked)
	edit.Chmod(t, records, 0o700)
}

// A TARGET OUT OF THE HOME THAT IS NO FILE IS REFUSED as what it is, read or
// written, never opened to wait on: a named pipe the link leads to.
//
// Mutation: open the target without the box's checks, and the read waits on
// the pipe's writer, or the write replaces it.
func testATargetOutOfTheHomeThatIsNoFileIsRefused(t *testing.T, box sandbox.Sandbox, edit InPlace) {
	_, h := homeFiles(t, box)
	asked := homePath(box, ".config/pipe")
	edit.Pipe(t, beyond(box, "pipe"))
	edit.Link(t, asked, beyond(box, "pipe"))
	if got, err := h.ReadFile(t.Context(), asked); !errors.Is(err, sandbox.ErrNotRegularFile) || got != nil {
		t.Errorf("ReadFile of a pipe out of the home = %q, %v; want it refused as no file", got, err)
	}
	for _, how := range []string{"WriteFile", "WriteStream"} {
		if err := writeAs(t.Context(), h, how, asked, how); !errors.Is(err, sandbox.ErrNotRegularFile) {
			t.Errorf("%s of a pipe out of the home = %v; want it refused as no file", how, err)
		}
	}
}

// A CHAIN OUT OF THE HOME IS FOLLOWED THROUGH 40 LINKS AND NO MORE, as the
// kernel follows one: the 41st is refused as a loop, read or written.
//
// Mutation: bound the resolution's hops lower, or not at all.
func testAChainOutOfTheHomeIsFollowedThrough40LinksAndNoMore(t *testing.T, box sandbox.Sandbox, edit InPlace) {
	_, h := homeFiles(t, box)
	for _, n := range []int{40, 41} {
		dir := beyond(box, "chain"+strconv.Itoa(n))
		edit.Plant(t, dir+"/f", []byte("end"))
		asked := homePath(box, ".chain"+strconv.Itoa(n))
		edit.Link(t, asked, dir+"/c1")
		for i := 1; i < n-1; i++ {
			edit.Link(t, dir+"/c"+strconv.Itoa(i), "c"+strconv.Itoa(i+1))
		}
		edit.Link(t, dir+"/c"+strconv.Itoa(n-1), "f")
		got, err := h.ReadFile(t.Context(), asked)
		werr := h.WriteFile(t.Context(), asked, []byte("x"))
		switch {
		case n == 40 && (err != nil || string(got) != "end" || werr != nil):
			t.Errorf("a chain of 40 links read %q, %v and wrote %v; want it followed", got, err, werr)
		case n == 41 && (!refusedFor(err, sandbox.PathLoops, asked) || !refusedFor(werr, sandbox.PathLoops, asked)):
			t.Errorf("a chain of 41 links read %q, %v and wrote %v; want both refused as looping", got, err, werr)
		}
	}
}

// A LINK WHOSE TARGET HOLDS A NEWLINE IS REFUSED BY NAME, read or written,
// never followed: the box answers its resolution in lines, so such a target
// could make it answer another path.
//
// Mutation: let the resolution follow it, and the answer is misread.
func testALinkWhoseTargetHoldsANewlineIsRefusedByName(t *testing.T, box sandbox.Sandbox, edit InPlace) {
	_, h := homeFiles(t, box)
	asked := homePath(box, ".nl/f")
	edit.Link(t, homePath(box, ".nl"), homePath(box, "real")+"\n"+homePath(box, "other"))
	if got, err := h.ReadFile(t.Context(), asked); !refusedFor(err, sandbox.PathDenied, "newline") {
		t.Errorf("ReadFile through a link whose target holds a newline = %q, %v; want it refused by name", got, err)
	}
	for _, how := range []string{"WriteFile", "WriteStream"} {
		if err := writeAs(t.Context(), h, how, asked, how); !refusedFor(err, sandbox.PathDenied, "newline") {
			t.Errorf("%s through a link whose target holds a newline = %v; want it refused by name", how, err)
		}
	}
}

// A KILLED WRITE OUT OF THE HOME IS CLEARED BY ITS RECORD: its stage, beside
// the target, is recorded before it exists, so the next launch's clear, a
// new wrapper over the home, removes it and the record, the target whole.
//
// Mutation: record only a stage in the home, or clear only one there, and
// the stage outlives the clear.
func testAKilledWriteOutOfTheHomeIsClearedByItsRecord(t *testing.T, box sandbox.Sandbox, edit InPlace) {
	w, h := homeFiles(t, box)
	target := beyond(box, "killed/settings.json")
	edit.Plant(t, target, []byte("old"))
	asked := homePath(box, ".config/killed/settings.json")
	edit.Link(t, asked, target)
	for _, how := range []string{"WriteFile", "WriteStream"} {
		stage := killedWrite(t, w, func() { _ = writeAs(t.Context(), h, how, asked, how) })
		if got, _ := edit.Peek(t, stage); string(got) != how {
			t.Fatalf("a %s killed before its rename left %s holding %q, want its content", how, stage, got)
		}
		_, next := homeFiles(t, box)
		if err := next.ClearStaged(t.Context()); err != nil {
			t.Fatalf("ClearStaged after the killed %s: %v", how, err)
		}
		if got, there := edit.Peek(t, stage); there {
			t.Errorf("the clear left %s holding %q", stage, got)
		}
		if got, _ := edit.Peek(t, target); string(got) != "old" {
			t.Errorf("a %s killed before its rename left the target holding %q, want %q", how, got, "old")
		}
	}
	if got, there := edit.Peek(t, homePath(box, ".crewlet/home-staged")); there {
		t.Errorf("the clear left the records: %q", got)
	}
}

// A STREAM OUT OF THE HOME WHOSE SOURCE BREAKS LEAVES NO STAGE: the box's
// exec fails for its input, after the script made and filled its stage, and
// the write still removes that stage by what the script said, never leaving
// it to the next launch's clear; the target is as it was.
//
// Mutation: answer nothing the failed exec said, and its stage stays.
func testAStreamOutOfTheHomeWhoseSourceBreaksLeavesNoStage(t *testing.T, box sandbox.Sandbox, edit InPlace) {
	w, h := homeFiles(t, box)
	target := beyond(box, "broken/settings.json")
	edit.Plant(t, target, []byte("old"))
	asked := homePath(box, ".config/broken/settings.json")
	edit.Link(t, asked, target)
	w.mu.Lock()
	w.stages = nil
	w.mu.Unlock()
	broken := &brokenSource{head: pieces{rest: pattern(wholeReadBytes / 2), size: streamPiece}}
	if err := h.WriteStream(t.Context(), asked, broken); err == nil {
		t.Fatal("a stream out of the home whose source broke off succeeded")
	}
	w.mu.Lock()
	stages := slices.Clone(w.stages)
	w.mu.Unlock()
	if len(stages) != 1 {
		t.Fatalf("the broken stream staged at %q, want one stage", stages)
	}
	if got, there := edit.Peek(t, stages[0]); there {
		t.Errorf("the broken stream left its stage %s holding %d bytes", stages[0], len(got))
	}
	if got, _ := edit.Peek(t, target); string(got) != "old" {
		t.Errorf("the broken stream left the target holding %q, want %q", got, "old")
	}
}

// A LINK INTO THE WORK DIRECTORY IS REFUSED, at the file or, absolute, on its
// way, saying why: the engine clears ~/.crewlet before every launch and keeps
// its own records there, so a home file there would be deleted or collide
// with one; the remedy is to keep it anywhere else. (A relative link on the
// way is the box's own to follow, as it follows one anywhere in the home.)
//
// Mutation: judge the target by the home alone, or follow it.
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
			words := []string{asked, "~/.crewlet", "clears", "anywhere else"}
			if got, err := h.ReadFile(t.Context(), asked); !refusedFor(err, sandbox.PathEngineDir, words...) ||
				got != nil {
				t.Errorf("ReadFile of a link into the work directory = %q, %v; want it refused, naming %q", got, err,
					words)
			}
			for _, how := range []string{"WriteFile", "WriteStream"} {
				if err := writeAs(t.Context(), h, how, asked, "forged"); !refusedFor(err, sandbox.PathEngineDir,
					words...) {
					t.Errorf("%s of a link into the work directory = %v; want it refused, naming %q", how, err, words)
				}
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

// writeAs is content written to path through h by how, WriteFile, WriteStream
// or ReplaceHomeFile.
func writeAs(ctx context.Context, h *sandbox.HomeFiles, how, path, content string) error {
	switch how {
	case "WriteFile":
		return h.WriteFile(ctx, path, []byte(content))
	case "ReplaceHomeFile":
		return sandbox.ReplaceHomeFile(ctx, h, path, []byte(content))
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
// Mutation: record after staging, drop the record in a defer, keep the record
// through a clear, or write a file the engine keeps whole by the box's own
// write, and a row goes red.
func testAKilledWriteLeavesItsTargetWholeAndAClearTakesItsStage(t *testing.T, box sandbox.Sandbox, _ InPlace) {
	w, h := homeFiles(t, box)
	target := homePath(box, ".config/tool/settings.json")
	write(t, box, target, []byte("old"))
	for _, how := range []string{"WriteFile", "WriteStream", "ReplaceHomeFile"} {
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

// A CLEAR TAKES NO STAGE IN THE WORK DIRECTORY, however its record names it
// (relative to the home, absolute, or through a link into it): the files there
// are the engine's own, and a record a run planted must not remove one. The
// records themselves go.
//
// Mutation: drop the work directory's check from the clear, and the planted
// records' files go.
func testAClearTakesNoStageInTheWorkDirectory(t *testing.T, box sandbox.Sandbox, edit InPlace) {
	_, h := homeFiles(t, box)
	kept := map[string]string{
		".crewlet/.crewlet-home-RELATIVE":     ".crewlet/.crewlet-home-RELATIVE",
		".crewlet/sub/.crewlet-home-ABSOLUTE": homePath(box, ".crewlet/sub/.crewlet-home-ABSOLUTE"),
		".crewlet/.crewlet-home-LINKED":       "work/.crewlet-home-LINKED",
	}
	edit.Link(t, homePath(box, "work"), ".crewlet")
	n := 0
	for file, named := range kept {
		write(t, box, homePath(box, file), []byte("engine's"))
		n++
		write(t, box, homePath(box, ".crewlet/home-staged/R"+strconv.Itoa(n)), []byte(named))
	}
	if err := h.ClearStaged(t.Context()); err != nil {
		t.Fatalf("ClearStaged: %v", err)
	}
	for file, named := range kept {
		if got := read(t, box, homePath(box, file)); got != "engine's" {
			t.Errorf("a clear took %s, which a record named as %s: %q", file, named, got)
		}
	}
	for i := 1; i <= n; i++ {
		if _, there := edit.Peek(t, homePath(box, ".crewlet/home-staged/R"+strconv.Itoa(i))); there {
			t.Errorf("a clear left the record R%d", i)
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
