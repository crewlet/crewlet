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
	"os/signal"
	"path/filepath"
	"slices"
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
// in the store's own directory, its OOM priority a box's, its CPU time, file
// size and (on Linux) data held to limits it sets before it opens anything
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

// storeRebuildCPUGraceSeconds is how far past its CPU time a rebuild is
// killed. Linux's kernel kills at the hard limit, set this far past the soft
// one, whose SIGXCPU the Go runtime ignores. macOS's never kills: it sends one
// SIGXCPU at the soft limit, so there both are set this far past and the child
// kills itself on it ([killOnCPULimit]). The kernel counts in sampled ticks,
// and the engine reads the child's CPU time scaled to its exact runtime
// ([rebuildInChild]), which can fall short of them: killed at the limit
// itself, a rebuild was once read as under it and refused as ending without
// an answer. One second is past any tick's error (1 to 10 ms) many times over.
const storeRebuildCPUGraceSeconds = 1

// storeRebuildLimits is what a store's rebuild is held to: the most its copy
// and the copy's log may hold ([rebuild.room]), which bounds any file it
// writes; the data it may hold in all ([holdData]); its CPU time; and its
// life, which the engine holds it to.
type storeRebuildLimits struct {
	room      int64
	dataBytes uint64
	cpu, life time.Duration
}

// storeRebuildRaceFactor is how many times its data past its base a race
// build's rebuild is given ([raceBuild] has the measurement).
const storeRebuildRaceFactor = 2

// storeRebuildRaceStepBytes is what a race build's rebuild is given beside the
// factor: the shadow the detector maps in one piece, twice an arena's size, for
// each 64 MiB arena the Go heap grows by. A small store's own share is one arena
// and little else, which the factor alone leaves no room for that shadow beside.
const storeRebuildRaceStepBytes = 128 << 20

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
// itself ([storeRebuildLimits]); the values the scrub takes out
// ([valueTable.olds]), which never ride an argument or the environment; and
// the holds it ends ([storeRelease]). Or, with Query, a question the store is
// only read for ([readStore]).
type storeRebuildRequest struct {
	Dir        string   `json:"dir"`
	Name       string   `json:"name"`
	Room       int64    `json:"room"`
	DataBytes  uint64   `json:"data_bytes"`
	CPUSeconds uint64   `json:"cpu_seconds"`
	Values     []string `json:"values"`

	Releases []storeRelease `json:"releases,omitempty"`
	Query    string         `json:"query,omitempty"`
}

// storeRebuildAnswer is the child's answer: why the store is refused, as the
// child's refusal says it ([storeRefusal]'s why); or that the volume under its
// copy refused it, as its failure said it and by which errno, which is the
// node's condition and no refusal of the store's ([storeRebuildAnswer.err]);
// or why its rebuild failed otherwise; or that the copy is written; or that
// its question was read, with the rows it came to. Exactly one of them, and
// success said like the rest: the child can be another build
// ([readStoreRebuildAnswer]).
type storeRebuildAnswer struct {
	Rebuilt     bool          `json:"rebuilt,omitempty"`
	Read        bool          `json:"read,omitempty"`
	Rows        [][]string    `json:"rows,omitempty"`
	Refused     string        `json:"refused,omitempty"`
	Volume      string        `json:"volume,omitempty"`
	VolumeErrno syscall.Errno `json:"volume_errno,omitempty"`
	Failed      string        `json:"failed,omitempty"`
}

// storeRebuildAnswerOf is the child's answer to its rebuild's err. A volume's
// refusal is told by its errno ([copyVolumeErrno]), which the process boundary
// would otherwise flatten into a failure's words.
func storeRebuildAnswerOf(err error) storeRebuildAnswer {
	if err == nil {
		return storeRebuildAnswer{Rebuilt: true}
	}
	if errno := copyVolumeErrno(err); errno != 0 {
		return storeRebuildAnswer{Volume: err.Error(), VolumeErrno: errno}
	}
	if refused := (*storeRefusal)(nil); errors.As(err, &refused) {
		return storeRebuildAnswer{Refused: refused.why}
	}
	return storeRebuildAnswer{Failed: err.Error()}
}

// readStoreRebuildAnswer is the child's answer in raw, false for a form this
// build does not read: a member it does not know, no outcome or two, more
// than one value, or a volume's refusal by no errno it knows. THE CHILD CAN
// BE A NEWER BUILD on macOS, where an upgrade in place moves the binary under
// the running engine ([sandbox.SelfExe]), and an answer read short would pass
// a copy half written as rebuilt.
func readStoreRebuildAnswer(raw []byte) (storeRebuildAnswer, bool) {
	var a storeRebuildAnswer
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if dec.Decode(&a) != nil {
		return storeRebuildAnswer{}, false
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return storeRebuildAnswer{}, false // more was said after it
	}
	outcomes := 0
	for _, said := range []bool{a.Rebuilt, a.Read, a.Refused != "", a.Volume != "", a.Failed != ""} {
		if said {
			outcomes++
		}
	}
	known := a.VolumeErrno == 0
	if a.Volume != "" {
		known = slices.Contains(volumeErrnos, a.VolumeErrno)
	}
	return a, outcomes == 1 && known && (a.Read || len(a.Rows) == 0)
}

// volumeErrnos are the errnos a volume refuses a store's copy with, as the
// store marks them: full, at its quota, read-only.
var volumeErrnos = []syscall.Errno{syscall.ENOSPC, syscall.EDQUOT, syscall.EROFS}

// copyVolumeErrno is the errno the volume under a rebuild's copy refused it
// with ([volumeErrnos]), or 0 for a failure that is not the volume's. A
// CHECKPOINT THAT LEFT THE COPY'S LOG UNFOLDED IS A FULL VOLUME'S: the row
// alone cannot tell one from a reader holding the log, but the copy has one
// connection, in the take's own directory, so nothing reads its log, and the
// busy row left is the one a full ext4 volume was measured to answer
// (internal/store's package doc).
func copyVolumeErrno(err error) syscall.Errno {
	for _, errno := range volumeErrnos {
		if errors.Is(err, errno) {
			return errno
		}
	}
	if errors.Is(err, store.ErrCheckpointIncomplete) {
		return syscall.ENOSPC
	}
	return 0
}

// err is what an answer read whole ([readStoreRebuildAnswer]) says of the
// store named name, nil for a copy written, the child's words scrubbed and
// redacted ([keptString]). A volume's refusal is its errno, as the take's
// other writes to that volume meet it (the unpack beside the copy, the
// spool), which the take's caller reads alike; never the store's refusal.
func (a storeRebuildAnswer) err(name string, s scrubber) error {
	switch {
	case a.Volume != "":
		return fmt.Errorf("executor: the store %s was not rebuilt, since the volume under its copy "+
			"refused it: %s: %w", memberNamed(name), keptString(s, a.Volume), a.VolumeErrno)
	case a.Refused != "":
		return errStoreRefused(name, "%s", keptString(s, a.Refused))
	case a.Failed != "":
		return errStoreRefused(name, "its rebuild failed: %s", keptString(s, a.Failed))
	}
	return nil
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
	answer, err := askStoreChild(ctx, e, l, s, storeRebuildRequest{Values: values, Releases: e.releases},
		storeRebuildAnswerBytes)
	if err != nil {
		return err
	}
	if answer.Read {
		return errStoreRefused(e.name, "its rebuild answered in a form this build does not read")
	}
	return answer.err(e.name, s)
}

// askStoreChild asks a child process for what req says of e's store, under l,
// reading at most answerBytes of its answer: the answer, or why there is none.
func askStoreChild(ctx context.Context, e *asideStore, l storeRebuildLimits, s scrubber, asked storeRebuildRequest,
	answerBytes int) (storeRebuildAnswer, error) {
	asked.Dir, asked.Name, asked.Room = e.dir, e.name, l.room
	asked.DataBytes, asked.CPUSeconds = l.dataBytes, uint64(l.cpu/time.Second)
	none := storeRebuildAnswer{}
	req, err := json.Marshal(asked)
	if err != nil {
		return none, err
	}
	child, cancel := context.WithTimeout(ctx, l.life)
	defer cancel()
	cmd := storeRebuildCmd(child, e.dir)
	out, errOut := &boundedBuffer{max: answerBytes}, &boundedBuffer{max: storeRebuildAnswerBytes}
	cmd.Stdin, cmd.Stdout, cmd.Stderr = bytes.NewReader(req), out, errOut
	runErr := cmd.Run()
	if ctx.Err() != nil {
		return none, readEnded(ctx.Err)
	}
	switch {
	case runErr == nil && out.Len() > 0:
		answer, read := readStoreRebuildAnswer(out.Bytes())
		if !read {
			return none, errStoreRefused(e.name, "its rebuild answered in a form this build does not read")
		}
		return answer, nil
	case errors.Is(child.Err(), context.DeadlineExceeded):
		return none, errStoreRefused(e.name, "its rebuild ran past the %s it is held to", l.life)
	case cmd.ProcessState != nil && cmd.ProcessState.UserTime()+cmd.ProcessState.SystemTime() >= l.cpu:
		return none, errStoreRefused(e.name, "its rebuild ran past the %s of CPU time it is held to", l.cpu)
	}
	return none, errStoreRefused(e.name, "its rebuild, of %d bytes with its log, ended without an answer (%v): %s",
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
	if err := holdStack(); err != nil {
		fmt.Fprintf(os.Stderr, "%s: %v\n", storeRebuildCommand, err)
		code = 1
	} else if err := runStoreRebuild(os.Args[2:], os.Stdin, os.Stdout); err != nil {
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
	dec := json.NewDecoder(stdin)
	dec.DisallowUnknownFields() // a limit a newer engine asks for is refused, never dropped
	if err := dec.Decode(&req); err != nil {
		return fmt.Errorf("%s: reading the request: %w", storeRebuildCommand, err)
	}
	if err := limitStoreRebuild(req); err != nil {
		return fmt.Errorf("%s: %w", storeRebuildCommand, err)
	}
	e := &asideStore{name: req.Name, dir: filepath.Clean(req.Dir), releases: req.Releases}
	var answer storeRebuildAnswer
	if req.Query != "" {
		answer = storeReadAnswerOf(readStoreRows(context.Background(), e, req.Query))
	} else {
		answer = storeRebuildAnswerOf(rebuildCopy(context.Background(), e, req.Room, scrubberOf(req.Values)))
	}
	return json.NewEncoder(stdout).Encode(answer)
}

// raiseOOMScore is [sandbox.RaiseOOMScoreAsBox], which a test's child fails.
var raiseOOMScore = sandbox.RaiseOOMScoreAsBox

// limitStoreRebuild holds this process to the child's limits: first a box's
// OOM priority ([sandbox.RaiseOOMScoreAsBox]), since the memory it takes is
// the box's file's doing and the engine's cgroup holds it; then no file it
// writes past room, which its copy and the copy's log share; its CPU time
// ([holdCPU]); and its data where the system holds a process to it
// ([holdData]). The driver's library is loaded before the limits: it is the
// engine's own, read from the engine's cache, and a cache to heal is written
// past any store's room.
func limitStoreRebuild(req storeRebuildRequest) error {
	if _, err := raiseOOMScore(); err != nil {
		return fmt.Errorf("going before the engine when memory runs out: %w", err)
	}
	if err := store.PrepareForeign(); err != nil {
		return err
	}
	if err := holdFileSize(uint64(max(req.Room, 0))); err != nil {
		return err
	}
	if err := holdCPU(req.CPUSeconds); err != nil {
		return err
	}
	return holdData(req.DataBytes)
}

// killOnCPULimit kills this process by SIGKILL on the first SIGXCPU it is
// sent, the death Linux's kernel gives a rebuild at its hard CPU limit and the
// engine reads as its CPU time's end ([rebuildInChild]): macOS's kernel sends
// the signal alone ([holdCPU]), which the Go runtime would ignore.
func killOnCPULimit() {
	xcpu := make(chan os.Signal, 1)
	signal.Notify(xcpu, syscall.SIGXCPU)
	go func() { // lives as long as the process, which it ends
		<-xcpu
		_ = syscall.Kill(os.Getpid(), syscall.SIGKILL)
	}()
}

// holdFileSize holds every file this process writes to room. The kernel
// writes up to it and refuses a write past it with EFBIG, and the SIGXFSZ it
// sends beside is ignored: a rebuild past its room is told by the file it
// leaves at the room ([rebuild.refused]).
func holdFileSize(room uint64) error {
	// The kernel's SIG_IGN means no handler runs on any thread, which is more
	// robust than Go's catch-and-drop.
	signal.Ignore(syscall.SIGXFSZ)
	if err := syscall.Setrlimit(syscall.RLIMIT_FSIZE, &syscall.Rlimit{Cur: room, Max: room}); err != nil {
		return fmt.Errorf("holding the rebuild's file size to %d: %w", room, err)
	}
	return nil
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
	r := &rebuild{e: e, from: from, to: copied, s: s, room: room,
		marks: &storeMarkers{of: map[string]int{}}, buffers: redact.NewStageBuffers(1)}
	err = r.run(ctx, pageSize)
	if cerr := copied.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = r.account(ctx)
	}
	return err
}
