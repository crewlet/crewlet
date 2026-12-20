package executor

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/nativelib"
	"github.com/crewlet/crewlet/internal/redact"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/store"
)

// A STORE IS REBUILT IN A CHILD PROCESS. The store is the box's own file: the
// rebuild runs its schema's text through the driver and so evaluates what the
// box chose (a CHECK, a DEFAULT, an expression index) in the driver's native
// code, where a bomb or a crash would end the engine. So the rebuild is this
// very binary run again ([sandbox.SelfExe]), dispatched by this package's init
// ([dispatchStoreRebuild]), with no environment but the driver's library cache,
// in the store's own directory, its OOM priority a box's and its data, CPU
// time and file size held to limits it sets before it opens anything
// ([limitStoreRebuild]), and the take's time and [storeRebuildTimeout] to live.
// Its request and answer are JSON; a child ending without an answer refuses the
// store. The engine checks the copy itself ([checkRebuilt]);
// docs/concepts/code-sandbox.md has the whole account.

// storeRebuildCommand is the child's one argument and [storeRebuildMarker]
// its environment's mark: a process started with both is a store's rebuild.
// Both, so neither an operator's variable nor a person's argument makes the
// engine one.
const (
	storeRebuildCommand = "store-rebuild"
	storeRebuildMarker  = "CREWLET_STORE_REBUILD"
)

// storeRebuildProcs is the child's GOMAXPROCS: its work is one connection's,
// in sequence, and the collector keeps a second. Pinned, because each thread
// the driver's calls run on maps a stack the data limit counts, and a node's
// core count would otherwise spend it before any row.
const storeRebuildProcs = 2

// The child's CPU time and life; its data is its store's
// (executorkeep.StoreRebuildDataBytes). A store at the bound rebuilt in
// 32 s of CPU at most (one row of 239 MiB at 512-byte pages; 243 MiB of 4 KiB
// rows took 29 s), measured. The CPU limit is near six times that, for a
// slower node's cores, and the life twice the CPU, for a node whose quota
// throttles it, within the take's own scrub (internal/sandbox's
// SessionScrubWait).
const (
	storeRebuildCPU     = 3 * time.Minute
	storeRebuildTimeout = 6 * time.Minute
)

// storeRebuildWaitDelay bounds the wait for the child's output once it has
// been killed: it starts no process of its own, so its pipes close with it.
const storeRebuildWaitDelay = time.Second

// storeRebuildAnswerBytes bounds what is read of the child's answer and of
// its error stream: a refusal is a sentence the stamp holds to a KiB
// (executorkeep.UnkeptReasonMaxBytes), and a crash's message is read for its
// first lines.
const storeRebuildAnswerBytes = 16 << 10

// storeRebuildCPUGraceSeconds is how far past its CPU time the kernel kills a
// rebuild. The kernel kills at its sampled ticks, and the engine reads the
// child's CPU time scaled to its exact runtime ([rebuildInChild]), which can
// fall short of the ticks: killed at the limit itself, a rebuild was once
// read as under it and refused as ending without an answer. One second is
// past any tick's error (1 to 10 ms) many times over; the Go runtime ignores
// the SIGXCPU the soft limit sends meanwhile.
const storeRebuildCPUGraceSeconds = 1

// storeRebuildLimits is what a store's rebuild is held to: the most its copy
// and the copy's log may hold ([rebuild.room]), which bounds any file it
// writes; the data it may hold in all ([dataLimit]); its CPU time; and its
// life, which the engine holds it to.
type storeRebuildLimits struct {
	room      int64
	dataBytes uint64
	cpu, life time.Duration
}

// storeRebuildRaceFactor is how many times its data past its base a race
// build's rebuild is given ([raceBuild] has the measurement).
const storeRebuildRaceFactor = 2

// storeRebuildLimitsOf is the limits of the rebuild of a store and its log of
// n bytes: the room its copy may take (executorkeep.StoreCopyBytes) and the
// data the node's rebuild room reserved for it
// (executorkeep.StoreRebuildDataBytes).
func storeRebuildLimitsOf(n int64) storeRebuildLimits {
	return storeRebuildLimits{room: executorkeep.StoreCopyBytes(n),
		dataBytes: uint64(executorkeep.StoreRebuildDataBytes(n)), cpu: storeRebuildCPU, life: storeRebuildTimeout}
}

// storeRebuildRequest is what the engine hands its child on stdin: the
// store's directory, holding the store, its log and nothing else, where the
// copy is written; the store's name, for a refusal; the limits the child sets
// itself ([storeRebuildLimits]); and the values the scrub takes out
// ([valueTable.olds]), which never ride an argument or the environment.
type storeRebuildRequest struct {
	Dir        string   `json:"dir"`
	Name       string   `json:"name"`
	Room       int64    `json:"room"`
	DataBytes  uint64   `json:"data_bytes"`
	CPUSeconds uint64   `json:"cpu_seconds"`
	Values     []string `json:"values"`
}

// storeRebuildAnswer is the child's answer: why the store is refused, as the
// child's refusal says it ([storeRefusal]'s why), or why its rebuild failed
// otherwise, or neither, for a copy written.
type storeRebuildAnswer struct {
	Refused string `json:"refused,omitempty"`
	Failed  string `json:"failed,omitempty"`
}

// storeRebuildCmd is the child's command for the store in dir: this binary,
// in dir, with no environment but its mark, its GOMAXPROCS and where the
// driver's library is cached.
func storeRebuildCmd(ctx context.Context, dir string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, sandbox.SelfExe(), storeRebuildCommand) //nolint:gosec // this binary
	cmd.Env = []string{storeRebuildMarker + "=1", "GOMAXPROCS=" + strconv.Itoa(storeRebuildProcs),
		nativelib.CacheEnv + "=" + nativelib.CacheRoot()}
	cmd.Dir, cmd.WaitDelay = dir, storeRebuildWaitDelay
	return cmd
}

// rebuildInChild rebuilds e's store into its copy in a child process: nil
// once the child answers it rebuilt it, else the store refused, the child's
// words scrubbed and redacted ([keptString]); a take that ended meanwhile is
// that end.
func rebuildInChild(ctx context.Context, e *asideStore, l storeRebuildLimits, s scrubber) error {
	var values []string
	if s.values != nil {
		values = s.values.olds
	}
	req, err := json.Marshal(storeRebuildRequest{Dir: e.dir, Name: e.name, Room: l.room,
		DataBytes: l.dataBytes, CPUSeconds: uint64(l.cpu / time.Second), Values: values})
	if err != nil {
		return err
	}
	child, cancel := context.WithTimeout(ctx, l.life)
	defer cancel()
	cmd := storeRebuildCmd(child, e.dir)
	out, errOut := &boundedBuffer{max: storeRebuildAnswerBytes}, &boundedBuffer{max: storeRebuildAnswerBytes}
	cmd.Stdin, cmd.Stdout, cmd.Stderr = bytes.NewReader(req), out, errOut
	runErr := cmd.Run()
	if ctx.Err() != nil {
		return readEnded(ctx.Err)
	}
	var answer storeRebuildAnswer
	answered := runErr == nil && json.Unmarshal(out.Bytes(), &answer) == nil
	switch {
	case answered && answer.Refused != "":
		return errStoreRefused(e.name, "%s", keptString(s, answer.Refused))
	case answered && answer.Failed != "":
		return errStoreRefused(e.name, "its rebuild failed: %s", keptString(s, answer.Failed))
	case answered:
		return nil
	case errors.Is(child.Err(), context.DeadlineExceeded):
		return errStoreRefused(e.name, "its rebuild ran past the %s it is held to", l.life)
	case cmd.ProcessState != nil && cmd.ProcessState.UserTime()+cmd.ProcessState.SystemTime() >= l.cpu:
		return errStoreRefused(e.name, "its rebuild ran past the %s of CPU time it is held to", l.cpu)
	}
	return errStoreRefused(e.name, "its rebuild, of %d bytes with its log, ended without an answer (%v): %s",
		fileBytes(e.storePath())+fileBytes(e.logPath()), runErr, keptString(s, strings.TrimSpace(errOut.String())))
}

// boundedBuffer holds the first max bytes written to it and drops the rest.
type boundedBuffer struct {
	bytes.Buffer
	max int
}

func (b *boundedBuffer) Write(p []byte) (int, error) {
	if room := b.max - b.Len(); room > 0 {
		b.Buffer.Write(p[:min(len(p), room)])
	}
	return len(p), nil
}

func init() { dispatchStoreRebuild() }

// dispatchStoreRebuild runs this process as a store's rebuild when it was
// started as one ([storeRebuildCmd]), and exits; otherwise it returns at once.
// From this package's init, before any main or TestMain: every binary that
// links the rebuild starts its child as itself.
func dispatchStoreRebuild() {
	if os.Getenv(storeRebuildMarker) != "1" || len(os.Args) < 2 || os.Args[1] != storeRebuildCommand {
		return
	}
	code := 0
	if err := runStoreRebuild(os.Args[2:], os.Stdin, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, err)
		code = 1
	}
	// NOT os.Exit: a race-built binary that exits 0 sleeps a second in the
	// race runtime's finaliser, a second every store of the suite would wait.
	syscall.Exit(code)
}

// runStoreRebuild is the child: the store [rebuildInChild] asks for, read
// from stdin, rebuilt under the child's limits, its answer one JSON line on
// stdout. An error is the child failing, which refuses the store.
func runStoreRebuild(args []string, stdin io.Reader, stdout io.Writer) error {
	if len(args) != 0 {
		return fmt.Errorf("%s takes no argument: it reads its request on stdin, from the engine", storeRebuildCommand)
	}
	var req storeRebuildRequest
	if err := json.NewDecoder(stdin).Decode(&req); err != nil {
		return fmt.Errorf("%s: reading the request: %w", storeRebuildCommand, err)
	}
	if err := limitStoreRebuild(req); err != nil {
		return fmt.Errorf("%s: %w", storeRebuildCommand, err)
	}
	e := &asideStore{name: req.Name, dir: filepath.Clean(req.Dir)}
	var answer storeRebuildAnswer
	if err := rebuildCopy(context.Background(), e, req.Room, scrubberOf(req.Values)); err != nil {
		answer.Failed = err.Error()
		if refused := (*storeRefusal)(nil); errors.As(err, &refused) {
			answer.Refused, answer.Failed = refused.why, ""
		}
	}
	return json.NewEncoder(stdout).Encode(answer)
}

// raiseOOMScore is [sandbox.RaiseOOMScoreAsBox], which a test's child fails.
var raiseOOMScore = sandbox.RaiseOOMScoreAsBox

// limitStoreRebuild holds this process to the child's limits: first a box's
// OOM priority ([sandbox.RaiseOOMScoreAsBox]), since the memory it takes is
// the box's file's doing and the engine's cgroup holds it; then no file it
// writes past room, which its copy and the copy's log share; its CPU time,
// a second past whose end the kernel kills it ([storeRebuildCPUGraceSeconds]);
// and its data ([dataLimit]), which the kernel must be seen to enforce
// ([dataLimitHeld]). The driver's library is loaded before the limits: it is
// the engine's own, read from the engine's cache, and a cache to heal is
// written past any store's room.
func limitStoreRebuild(req storeRebuildRequest) error {
	if _, err := raiseOOMScore(); err != nil {
		return fmt.Errorf("going before the engine when memory runs out: %w", err)
	}
	if err := store.PrepareForeign(); err != nil {
		return err
	}
	data, err := dataLimit(req.DataBytes)
	if err != nil {
		return err
	}
	limits := []struct {
		name     string
		resource int
		cur, max uint64
	}{
		{"file size", syscall.RLIMIT_FSIZE, uint64(max(req.Room, 0)), uint64(max(req.Room, 0))},
		{"CPU time", syscall.RLIMIT_CPU, req.CPUSeconds, req.CPUSeconds + storeRebuildCPUGraceSeconds},
		{"data", syscall.RLIMIT_DATA, data, data},
	}
	for _, l := range limits {
		if err := syscall.Setrlimit(l.resource, &syscall.Rlimit{Cur: l.cur, Max: l.max}); err != nil {
			return fmt.Errorf("holding the rebuild's %s to %d: %w", l.name, l.max, err)
		}
	}
	return dataLimitHeld(data)
}

// rebuildCopy rebuilds the store e holds, its log replayed, into its copy
// through the driver: the child's work ([rebuild.run]), in room.
func rebuildCopy(ctx context.Context, e *asideStore, room int64, s scrubber) error {
	pageSize, err := readStoreHeader(e.name, e.storePath())
	if err != nil {
		return err
	}
	from, err := store.OpenForeign(ctx, e.storePath())
	if err != nil {
		return refusedRead(e, err)
	}
	defer func() { _ = from.Close() }()
	copied, err := store.CreateForeign(ctx, e.copyPath())
	if err != nil {
		return err
	}
	r := &rebuild{e: e, from: from, to: copied, s: s, room: room, marks: &storeMarkers{of: map[string]int{}},
		buffers: redact.NewStageBuffers(1)}
	err = r.run(ctx, pageSize)
	if cerr := copied.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = r.account(ctx)
	}
	return err
}
