package main

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// THE STOP HOOK'S ASK: grok-hook, muse-hook and agy-hook, given -hold-file, the
// file holding the hold route, ask the hold client ([holder.hold]) at the main
// agent's finish. Their harness waits on its Stop hook as its agent rests, so
// the hook IS the rest: it reports what still runs, read from the harness's own
// record, until the engine's word, for at most -hook-seconds, the hook's limit,
// and hands it back as the harness's block (`say`) or as nothing (`end`,
// `none`). -say keeps the last note's number, heard at the next Stop; -ended is
// marked on the run's first `end` ([markEnded]), for a script whose harness
// would wait on its work. The agent's turn after a block is beaten by
// hook-beat, a process named in -beat, which the next Stop ends, so the two
// never write the tries record at once. -asking and -beat each name their
// process by its id and a nonce on its command line ([procMark]).

// hookHoldMargin is how long before the harness's limit on the hook the ask
// gives up: a try in flight ends with its context at once, so this covers the
// answer written, the beat started, and the hook started before this process, as
// well as a note's take under way and the last one, [onceBudget] each at most.
const hookHoldMargin = time.Minute

// hookFirstLook bounds the looks before one reads the run's work, and the
// counts before one counts its requests ([counted]): a source that cannot be
// read reports nothing, which would rest the agent until the hook's limit, so
// the ask is given up and the run goes on as one that asks nothing.
const hookFirstLook = 10 * time.Second

// hookBeatGone bounds the wait for a turn's beat to end once told: its last try
// ends with its context at once; one that has not is killed.
const hookBeatGone = 5 * time.Second

// hookLineBytes bounds one record line read: a tool's result whole is past it,
// and no line the looks need (a start, an end, a shell's state) comes close.
const hookLineBytes = 16 << 20

// hookHeadBytes and hookTailBytes are how much of each end of a line past its
// bound a count reads, as internal/sandbox/executor's skipHeadBytes and
// skipTailBytes are of a line its count skips.
const (
	hookHeadBytes = 4 << 10
	hookTailBytes = 16 << 10
)

// errHookUnread is a run whose source of what runs could not be read at all.
var errHookUnread = errors.New("what the run leaves running could not be read")

// errHookUncounted is a capped run whose count could not be read at all.
var errHookUncounted = errors.New("what the run made under its cap could not be counted")

// hookLook is what the run's main agent left running now, from its harness's
// own record, with what of it ended untold ([heldWork.untold]).
type hookLook func(ctx context.Context) ([]heldWork, error)

// reported is a look's work as the engine is told of it, said the last note heard.
func reported(work []heldWork, said int) *holdReport {
	r := &holdReport{Work: []heldWork{}, Said: said}
	for _, w := range work {
		if w.untold {
			r.Untold = append(r.Untold, w.ID)
		} else {
			r.Work = append(r.Work, w)
		}
	}
	return r
}

// stopAsk is what a Stop hook's ask runs on, a value so its suite can run it on
// a stand-in engine and process table.
type stopAsk struct {
	holder   func(holdConfig, io.Writer) (*holder, error)
	beat     func(ctx context.Context, f flags, said int) error
	stopBeat func(path string)
	// due and take are the notes' half ([stopAsk.watchNotes]): whether one
	// waits, and the take that is served it.
	due  func(ctx context.Context, cfg takeConfig, bound time.Duration) (bool, error)
	take func(ctx context.Context, cfg takeConfig, boundary string) (answer, token string, err error)
	// endWait bounds [stopAsk.stays].
	endWait time.Duration
}

// hookAsk is a Stop hook's ask in a box.
var hookAsk = stopAsk{holder: newHolder, beat: startBeat(selfCommand), stopBeat: stopBeat,
	due: noteDue, take: take, endWait: hookEndWait}

// hookEndWait is how long a hook that marked its run's end waits for the script to end
// the harness: past the longest the script itself waits after the mark, for a memory
// Grok Build is still to save (internal/sandbox/executor's grokCaptureWait, 4 minutes).
const hookEndWait = 5 * time.Minute

// stays keeps a harness in this hook, its run's end marked, until the script ends it: one
// that opens a turn once its hook returns, on work that ended, would go on past the end.
func (a stopAsk) stays(ctx context.Context, f flags) {
	if endMarked(f) {
		sleep(ctx, a.endWait)
	}
}

// endMarked reports whether the engine ended the run ([markEnded]).
func endMarked(f flags) bool {
	_, err := os.Stat(f.ended)
	return f.ended != "" && err == nil
}

// keepSaid keeps a turn's last words in -out, a JSON string, for the run's script, until
// the run's end is marked: a later turn's are none of the ended run's.
func keepSaid(f flags, said string) error {
	if f.out == "" || endMarked(f) {
		return nil
	}
	raw, err := json.Marshal(said)
	if err != nil {
		return err
	}
	return writeAtomic(f.out, raw)
}

// hookHoldWired reports whether f asks at the finish.
func hookHoldWired(f flags) bool { return f.holdFile != "" }

// readHoldRoute is the hold route path holds, "" for one that cannot be read,
// which the hold client then refuses: a file, so no word of the hook's command
// holds the route, and no harness's rule for its hooks' environment or words
// stands between it and the helper.
func readHoldRoute(path string) string {
	raw, err := os.ReadFile(path) //nolint:gosec // the run's own record, in its work directory
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(raw))
}

// rest is a Stop firing's start: the turn is over, so its beat is ended before
// anything is taken or asked, and -asking is marked until the firing returns
// (done), so a script's watch never ends the harness under an ask in flight
// (internal/sandbox/executor's grokOver), and a hook its run outlived is found
// and ended. done removes the mark only while it is this firing's: one that
// outlived its run must never take the next job's own.
func (a stopAsk) rest(f flags) (done func()) {
	if !hookHoldWired(f) {
		return func() {}
	}
	mark := procMark(os.Getpid(), f.askingNonce)
	if f.asking != "" {
		_ = writeAtomic(f.asking, mark)
	}
	if f.beat != "" {
		a.stopBeat(f.beat)
	}
	return func() {
		if f.asking != "" {
			removeOwn(f.asking, mark)
		}
	}
}

// procMark is a mark naming a process: its id, then the nonce its command line
// carries (-asking-nonce, -beat-nonce), by which ps tells it from another
// process under that id: a nonce is lowercase hex, which ps lists as written,
// where a path may be escaped (darwin's strvis) or hold a space.
func procMark(pid int, nonce string) []byte { return []byte(strconv.Itoa(pid) + " " + nonce + "\n") }

// readProcMark is the process and nonce the mark at path names, false for no
// mark or one malformed.
func readProcMark(path string) (pid int, nonce string, ok bool) {
	raw, err := os.ReadFile(path) //nolint:gosec // the run's own record, in its work directory
	if err != nil {
		return 0, "", false
	}
	id, nonce, found := strings.Cut(strings.TrimSuffix(string(raw), "\n"), " ")
	pid, err = strconv.Atoi(id)
	if !found || err != nil || pid <= 0 || !isNonce(nonce) {
		return 0, "", false
	}
	return pid, nonce, true
}

// isNonce reports whether s is a mark's nonce: lowercase hex.
func isNonce(s string) bool { return s != "" && strings.Trim(s, "0123456789abcdef") == "" }

// newNonce is a beat's nonce, eight random bytes: crypto/rand's Read never
// fails.
func newNonce() string {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// removeOwn removes path while it holds mark: a mark another process wrote
// since stands.
func removeOwn(path string, mark []byte) {
	if holds(path, mark) {
		_ = os.Remove(path)
	}
}

// holds reports whether path holds mark, a process's own: false once it is
// gone or another's.
func holds(path string, mark []byte) bool {
	raw, err := os.ReadFile(path) //nolint:gosec // the run's own record
	return err == nil && bytes.Equal(raw, mark)
}

// errHookOutlived is a Stop hook whose -asking no longer holds its firing's
// mark: the next job's clear removed it, or that job's hook wrote its own.
var errHookOutlived = errors.New("-asking no longer names this hook: its run is over")

// errBeatOutlived is a turn's beat whose -beat no longer holds its mark, as
// errHookOutlived is a hook's.
var errBeatOutlived = errors.New("-beat no longer names this beat: its run is over")

// owned is a holder's mine ([holder.mine]) for a process path names by mark:
// nil while path holds it ([holds]), else outlived.
func owned(path string, mark []byte, outlived error) func() error {
	return func() error {
		if holds(path, mark) {
			return nil
		}
		return outlived
	}
}

// ask reports the run's work, read by look, and the requests steps says the run has
// left, none said for a run with no cap, until the engine's word,
// and is that word with the note last heard: `say`, `end` (marked in -ended)
// or `none`, the last also for every failure, so the finish goes on as one
// that asks nothing; or [doNote], a note that came meanwhile, or by the end of
// the ask: with no `say` to hand over, this is the run's last step to read one,
// so it takes once more, and an `end` it crossed is not marked. A hook given
// -asking asks, marks and hands on a note only while it holds this firing's mark
// ([stopAsk.rest]): one its run outlived would write the next job's tries, note
// and beat, and end that job's harness.
func (a stopAsk) ask(ctx context.Context, f flags, cfg takeConfig, stderr io.Writer, name string, look hookLook,
	steps *capSteps) (holdWord, int) {
	logger := log.New(stderr, "notehelper: ", 0)
	none := holdWord{Do: "none"}
	budget := time.Duration(f.hookSeconds)*time.Second - hookHoldMargin
	if f.tries == "" || f.say == "" || f.beat == "" || budget <= 0 {
		logger.Printf("%s: nothing was asked: -hold-file takes -tries, -say, -beat and -hook-seconds past %v", name,
			hookHoldMargin)
		return none, 0
	}
	if f.asking != "" && !isNonce(f.askingNonce) {
		logger.Printf("%s: nothing was asked: -asking takes -asking-nonce, lowercase hex, which names the hook to "+
			"whatever ends it", name)
		return none, 0
	}
	said := readSaid(f.say)
	h, err := a.holder(holdConfig{route: readHoldRoute(f.holdFile), tries: f.tries, said: said, tells: f.tells,
		name: name}, stderr)
	if err != nil {
		logger.Printf("%s: nothing was asked: %v", name, err)
		return none, said
	}
	firing := ctx
	ctx, cancel := context.WithTimeout(ctx, budget)
	defer cancel()
	look = readHookTurns(f.say).dated(look)
	src := newHoldSource()
	h.stepsLeft = counted(src, steps.told)
	if f.asking != "" {
		h.mine = owned(f.asking, procMark(os.Getpid(), f.askingNonce), errHookOutlived)
	}
	// NO LOOK OUTLASTS THE ASK: what one reads on is its caller's again.
	var watching sync.WaitGroup
	defer func() { cancel(); watching.Wait() }()
	watching.Go(func() { watchHook(ctx, look, said, steps.told, src, h.pace) })
	stop := a.watchNotes(firing, cfg, steps.left, src, h.pace, logger)
	word, err := h.hold(ctx, src, true, nil)
	note := stop()
	if note.answer == "" && word.Do != "say" && h.outlived() == nil {
		note = a.takeHeld(firing, cfg, steps.left, logger)
	}
	switch {
	case note.answer != "" && h.outlived() == nil:
		return holdWord{Do: doNote, note: note}, said
	case errors.Is(err, errHookLets) && h.outlived() == nil:
		return holdWord{Do: doLet}, said
	case errors.Is(err, context.DeadlineExceeded):
		logger.Printf("%s: no answer within the hook's limit (%v); the finish goes on unasked", name,
			time.Duration(f.hookSeconds)*time.Second)
		return none, said
	case err != nil:
		logger.Printf("%s: the finish goes on unasked: %v", name, err)
		return none, said
	case h.outlived() != nil:
		logger.Printf("%s: the engine's %q goes unheeded: %v", name, word.Do, errHookOutlived)
		return none, said
	case word.Do == "end" && f.ended != "":
		if err = markEnded(f, word.Why); err != nil {
			logger.Printf("%s: the run's end could not be marked: %v", name, err)
		}
	}
	return word, said
}

// markEnded marks -ended, unless a mark stands: its first line the size of
// -report, the harness's stdout, as the engine ended the run (`-` where none
// is named or it cannot be read), its second the engine's why. The harness
// writes nothing there while its agent rests in this hook, so what follows
// that size is the ended run's report. ONLY THE FIRST END MARKS: a run the
// harness starts of its own after it (Muse, on a sub-agent's result) is one
// the end never chose, and its own Stop's end would move the size past the
// ended run's report (measured on Muse Code 1.4.25).
func markEnded(f flags, why string) error { return markEndedBy(f, why, os.Link) }

// markEndedBy is [markEnded] with link the hard link it marks by: written
// whole beside the mark, then linked, never renamed, as a link fails on a
// standing mark, which it keeps. Where the directory takes no link
// ([refusesLinks]), the mark is created only where none stands and written in
// one write: a reader takes an empty mark for none yet
// (internal/sandbox/executor's grokOver and museHeldOpen).
func markEndedBy(f flags, why string, link func(oldname, newname string) error) error {
	size := "-"
	if info, err := os.Stat(f.report); err == nil {
		size = strconv.FormatInt(info.Size(), 10)
	}
	mark := []byte(size + "\n" + why + "\n")
	tmp, err := os.CreateTemp(filepath.Dir(f.ended), ".hold-ended-*")
	if err != nil {
		return fmt.Errorf("writing %s: %w", f.ended, err)
	}
	name := tmp.Name()
	defer func() { _ = os.Remove(name) }()
	_, err = tmp.Write(mark)
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = link(name, f.ended)
		if refusesLinks(err) {
			err = createOnce(f.ended, mark)
		}
		if errors.Is(err, fs.ErrExist) {
			err = nil
		}
	}
	if err != nil {
		return fmt.Errorf("writing %s: %w", f.ended, err)
	}
	return nil
}

// refusesLinks reports whether a link failed as its directory takes no hard
// link: ENOSYS too, an older kernel's FUSE link, which link(2) gives for
// nothing else. Any other failure is the mark's: a temp file the next job's
// clear removed (ENOENT) must not mark that job's directory.
func refusesLinks(err error) bool {
	return errors.Is(err, syscall.EPERM) || errors.Is(err, syscall.ENOTSUP) || errors.Is(err, syscall.EOPNOTSUPP) ||
		errors.Is(err, syscall.EMLINK) || errors.Is(err, syscall.ENOSYS)
}

// createOnce creates path, failing with [fs.ErrExist] where it stands, and
// writes b in one write.
func createOnce(path string, b []byte) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600) //nolint:gosec // the run's own record
	if err != nil {
		return err
	}
	_, err = f.Write(b)
	return errors.Join(err, f.Close())
}

// handed is a `say` whose block was written whole: its number kept in -say,
// heard at the next Stop, and in the record of tries as the note given, at
// once ([holder.delivered]), so a run that ends before its next report is
// never resumed with an answer the note carried; and the agent's turn after it
// beaten. A block that was not written leaves all three, so the note is said
// again; so does a hook its run outlived since the engine's word, as in
// [stopAsk.ask], whose -say, tries and beat are the next job's.
func (a stopAsk) handed(ctx context.Context, f flags, word holdWord, said int, stderr io.Writer) {
	var mine func() error
	if f.asking != "" {
		mine = owned(f.asking, procMark(os.Getpid(), f.askingNonce), errHookOutlived)
	}
	h, made := a.holder(holdConfig{route: readHoldRoute(f.holdFile), tries: f.tries, said: said, name: "hook"}, stderr)
	if mine != nil {
		if out := mine(); out != nil {
			fmt.Fprintf(stderr, "notehelper: the note handed goes unrecorded: %v\n", out)
			return
		}
	}
	if err := writeAtomic(f.say, []byte(strconv.Itoa(word.Said)+"\n")); err != nil {
		fmt.Fprintf(stderr, "notehelper: the note's number could not be kept: %v\n", err)
	}
	if made != nil {
		fmt.Fprintf(stderr, "notehelper: the note given could not be recorded: %v\n", made)
	} else {
		h.mine = mine
		h.delivered(word.Said)
	}
	a.given(ctx, f, said, stderr)
}

// given starts the beat of the agent's turn after a block, said its last note heard.
func (a stopAsk) given(ctx context.Context, f flags, said int, stderr io.Writer) {
	if !hookHoldWired(f) || f.beat == "" {
		return
	}
	if err := a.beat(ctx, f, said); err != nil {
		fmt.Fprintf(stderr, "notehelper: the turn's beat did not start: %v\n", err)
	}
}

// watchHook says what look reads to src, and once left counts no step more
// ([holdReport.spent]), looking every waitFirst rising to waitMost while it reads,
// and backing off while it cannot: the last report stands meanwhile. One that never
// read in [hookFirstLook] ends src, and so does one that says the hook is to let its
// harness go on ([errHookLets]).
func watchHook(ctx context.Context, look hookLook, said int, left func(context.Context) (*int, error), src *holdSource,
	pace pacing) {

	var wait, failed time.Duration
	start, read := time.Now(), false
	for {
		work, err := look(ctx)
		var pause time.Duration
		switch {
		case ctx.Err() != nil:
			return
		case errors.Is(err, errHookLets):
			src.fail(err)
			return
		case err != nil && !read && time.Since(start) >= hookFirstLook:
			src.fail(fmt.Errorf("%w: %w", errHookUnread, err))
			return
		case err != nil:
			failed = next(failed, pace.backoffFirst, pace.backoffMost)
			pause = failed
		default:
			read, failed = true, 0
			wait = next(wait, pace.waitFirst, pace.waitMost)
			pause = wait
			src.set(reported(work, said).spent(ctx, left))
		}
		if !sleep(ctx, pause) {
			return
		}
	}
}

// counted is left giving the ask up, by ending src, where it never counted within
// [hookFirstLook], as a look that never read does ([watchHook]): the hold client asks
// again after a count that failed, and a record never written would rest the agent
// until the hook's limit.
func counted(src *holdSource, left func(context.Context) (*int, error)) func(context.Context) (*int, error) {
	var first time.Time
	read := false
	return func(ctx context.Context) (*int, error) {
		if first.IsZero() {
			first = time.Now()
		}
		n, err := left(ctx)
		switch {
		case err == nil:
			read = true
		case !read && time.Since(first) >= hookFirstLook:
			src.fail(fmt.Errorf("%w: %w", errHookUncounted, err))
		}
		return n, err
	}
}

// readSaid is the last note's number path keeps, 0 for none.
func readSaid(path string) int {
	raw, err := os.ReadFile(path) //nolint:gosec // the run's own record, in its work directory
	if err != nil {
		return 0
	}
	n, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil || n < 0 {
		return 0
	}
	return n
}

// recordTail reads a record a harness appends to, a line at a time, from where
// it last stopped: a line not yet ended is read whole next time, and one past
// its bound, [hookLineBytes] where bound is 0, is passed over. Its first skip
// lines, an earlier run's, are passed over too, a line past the bound counted
// among them as the run's count counts it (internal/sandbox/executor's
// CountRecord). Where long is set, a line past the bound hands it its first
// [hookHeadBytes] and its last [hookTailBytes], its line break left out.
type recordTail struct {
	path  string
	skip  int
	bound int
	off   int64
	lines int
	long  func(head, tail []byte)
}

// read hands each whole line past the last read to each.
func (t *recordTail) read(each func(line []byte)) error {
	f, err := os.Open(t.path)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	if _, err = f.Seek(t.off, io.SeekStart); err != nil {
		return err
	}
	r := bufio.NewReaderSize(f, 64<<10)
	bound := cmp.Or(t.bound, hookLineBytes)
	var line, head, tail []byte
	n, long := 0, false
	for {
		part, err := r.ReadSlice('\n')
		n += len(part)
		switch {
		case long:
			tail = lastBytes(append(tail, part...), hookTailBytes+1)
		case len(line)+len(part) > bound:
			head = append(append(head[:0], line[:min(len(line), hookHeadBytes)]...),
				part[:min(len(part), max(hookHeadBytes-len(line), 0))]...)
			tail = lastBytes(append(append(tail[:0], lastBytes(line, hookTailBytes+1)...), part...), hookTailBytes+1)
			long, line = true, nil
		default:
			line = append(line, part...)
		}
		switch {
		case errors.Is(err, bufio.ErrBufferFull):
			continue
		case errors.Is(err, io.EOF):
			return nil
		case err != nil:
			return err
		}
		t.off += int64(n)
		switch t.lines++; {
		case t.lines <= t.skip:
		case !long:
			each(line)
		case t.long != nil:
			t.long(head, lastBytes(bytes.TrimSuffix(tail, []byte("\n")), hookTailBytes))
		}
		line, n, long = line[:0], 0, false
	}
}

// lastBytes is b's last n bytes, moved to its start.
func lastBytes(b []byte, n int) []byte {
	if len(b) <= n {
		return b
	}
	return append(b[:0], b[len(b)-n:]...)
}

// lastLine is the last whole line of the file at path, "" for none.
func lastLine(path string) string {
	f, err := os.Open(path) //nolint:gosec // a harness's record in the box
	if err != nil {
		return ""
	}
	defer func() { _ = f.Close() }()
	const tail = 64 << 10
	end, err := f.Seek(0, io.SeekEnd)
	if err != nil {
		return ""
	}
	buf := make([]byte, min(end, tail))
	if _, err = f.ReadAt(buf, end-int64(len(buf))); err != nil {
		return ""
	}
	text := strings.TrimRight(string(buf), "\n")
	return text[strings.LastIndexByte(text, '\n')+1:]
}

// processGone reports whether no process pid runs, by signal 0 (`kill -0`),
// which a box without /proc answers too.
func processGone(pid int) bool {
	p, err := os.FindProcess(pid)
	if err != nil {
		return true
	}
	defer func() { _ = p.Release() }()
	return errors.Is(p.Signal(syscall.Signal(0)), os.ErrProcessDone)
}

// selfCommand is this program run again with args.
func selfCommand(ctx context.Context, args ...string) (*exec.Cmd, error) {
	exe, err := os.Executable()
	if err != nil {
		return nil, err
	}
	return exec.CommandContext(ctx, exe, args...), nil //nolint:gosec // itself
}

// startBeat starts the turn's beat (hook-beat) by self, apart from the hook so
// it outlives it, and marks it in -beat ([procMark]), where the next Stop
// finds it, then closes the beat's stdin, whose end it waits for: it goes on
// only while -beat names it ([beatTurn]). THE BEAT OUTLIVES THE FIRING BY
// DESIGN, so the firing's end cancels nothing.
func startBeat(self func(context.Context, ...string) (*exec.Cmd, error)) func(context.Context, flags, int) error {
	return func(ctx context.Context, f flags, said int) error {
		nonce := newNonce()
		cmd, err := self(context.WithoutCancel(ctx), "-adapter", "hook-beat", "-hold-file", f.holdFile,
			"-tries", f.tries, "-said", strconv.Itoa(said), "-beat", f.beat, "-beat-nonce", nonce)
		if err != nil {
			return err
		}
		cmd.SysProcAttr = detached()
		stdin, marked, err := os.Pipe()
		if err != nil {
			return err
		}
		defer func() { _ = marked.Close() }()
		cmd.Stdin = stdin
		err = cmd.Start()
		_ = stdin.Close()
		if err != nil {
			return err
		}
		pid := cmd.Process.Pid
		_ = cmd.Process.Release()
		return writeAtomic(f.beat, procMark(pid, nonce))
	}
}

// stopBeat ends the beat path names, waiting [hookBeatGone] for it to say so by
// removing path after its last try, then killing it. A process of that id that
// is no beat of path's, an earlier one's id taken again, is left alone.
func stopBeat(path string) {
	pid, nonce, ok := readProcMark(path)
	if !ok || !isBeat(pid, path, nonce) {
		_ = os.Remove(path)
		return
	}
	p, err := os.FindProcess(pid)
	if err != nil {
		_ = os.Remove(path)
		return
	}
	defer func() { _ = p.Release() }()
	_ = p.Signal(syscall.SIGTERM)
	for waited := time.Duration(0); waited < hookBeatGone; waited += 50 * time.Millisecond {
		if _, err = os.Stat(path); errors.Is(err, os.ErrNotExist) || processGone(pid) {
			_ = os.Remove(path)
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	_ = p.Kill()
	_ = os.Remove(path)
}

// isBeat reports whether process pid runs hook-beat named by path (-beat) and
// nonce (-beat-nonce), by its command line: /proc's, both words exact, else
// ps's (`ps -ww -o args= -p`, a darwin box's), by the nonce. A ps without -p
// or -ww (busybox's) answers nothing, so an earlier one's id taken again is
// never taken for a beat, nor is another box's beat, which a Direct box on the
// same host may run under that id.
func isBeat(pid int, path, nonce string) bool { return beatIn("/proc", pid, path, nonce, psArgs) }

// psArgs is the command line ps lists for process pid, within the wait a
// beat's end is given ([hookBeatGone]), whole: darwin's ps cuts nothing when
// its output is no terminal, as here, and -ww keeps it whole on a ps that may
// cut at the terminal's width (another BSD's), which would lose the nonce,
// last on the line.
func psArgs(pid int) ([]byte, error) { return psArgsBy([]string{"ps"}, pid) }

// psArgsBy is [psArgs] run by ps, a program and the words it takes first.
func psArgsBy(ps []string, pid int) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), hookBeatGone)
	defer cancel()
	cmd := exec.CommandContext(ctx, ps[0], ps[1:]...) //nolint:gosec // ps
	cmd.Args = append(cmd.Args, "-ww", "-o", "args=", "-p", strconv.Itoa(pid))
	return cmd.Output()
}

// beatIn is [isBeat] with proc the kernel's process table and ps the command
// line ps lists for a pid.
func beatIn(proc string, pid int, path, nonce string, ps func(int) ([]byte, error)) bool {
	if !isNonce(nonce) {
		return false
	}
	raw, err := os.ReadFile(filepath.Join(proc, strconv.Itoa(pid), "cmdline")) //nolint:gosec // a pid's own record
	if err == nil {
		line := "\x00" + string(raw)
		return strings.Contains(line, "\x00-beat\x00"+path+"\x00") &&
			strings.Contains(line, "\x00-beat-nonce\x00"+nonce+"\x00")
	}
	out, err := ps(pid)
	return err == nil && strings.Contains(" "+strings.TrimSpace(string(out))+" ", " -beat-nonce "+nonce+" ")
}

// runHookBeat is -adapter hook-beat: a turn's beat for a run whose agent rests
// in its Stop hook ([stopAsk]), going on once its stdin ends and saying within
// every beat that the agent has a turn, until it is told to stop (SIGTERM),
// -beat names it no more, or the engine forgets the run ([beatTurn]); then it
// removes -beat, where it names it, after its last try.
func runHookBeat(ctx context.Context, f flags, stdin io.Reader, _, stderr io.Writer, _ func(string) string) int {
	if f.holdFile == "" || f.tries == "" || f.beat == "" || !isNonce(f.beatNonce) {
		fmt.Fprintln(stderr, "notehelper: hook-beat takes -hold-file, the file holding the hold route, -tries, "+
			"the file keeping its tries, -beat, the file naming it, and -beat-nonce, the lowercase hex it is named by")
		return exitUsage
	}
	h, err := newHolder(holdConfig{route: readHoldRoute(f.holdFile), tries: f.tries, said: f.said, name: "hook-beat"},
		stderr)
	if err != nil {
		fmt.Fprintf(stderr, "notehelper: hook-beat: %v\n", err)
		return exitUsage
	}
	beatTurn(ctx, h, f.said, f.beat, procMark(os.Getpid(), f.beatNonce), stdin)
	return exitDone
}

// beatTurn beats on h, once marked has ended ([startBeat]: beat then names this
// process, or never will), until ctx ends, the engine forgot the run, or beat no
// longer holds mark, the beat's own, which the next job's clear removes and
// that job's beat replaces: so outlived, the beat writes nothing more, says
// so, and stops. THE ENGINE'S END IS NOT ITS END: a note that crossed it gives
// the agent one more turn, which the run's script must not take for its rest
// (internal/sandbox/executor's grokOver), so it reports on, and one whose script
// was killed stops once the engine forgets the run. Then it removes beat where
// it still holds mark.
func beatTurn(ctx context.Context, h *holder, said int, beat string, mark []byte, marked io.Reader) {
	_, _ = io.Copy(io.Discard, marked)
	h.mine = owned(beat, mark, errBeatOutlived)
	src := newHoldSource()
	src.set(&holdReport{Work: []heldWork{}, Said: said, Working: true})
	word, err := h.hold(ctx, src, false, nil)
	for err == nil && !word.forgot && sleep(ctx, h.beat) {
		word, err = h.hold(ctx, src, false, nil)
	}
	if errors.Is(err, errBeatOutlived) {
		fmt.Fprintf(h.warn, "notehelper: hook-beat: %v\n", err)
	}
	removeOwn(beat, mark)
}

// writeBlock writes the harness's answer that makes its agent go on with text,
// `{"decision":decision,"reason":text}`, within most bytes where most is not
// 0, text cut short to fit and ended with [noteCut], so the agent knows it
// has a part; false where nothing was written.
func writeBlock(stdout io.Writer, decision, text string, most int) bool {
	cut := ""
	for {
		var b strings.Builder
		enc := json.NewEncoder(&b)
		enc.SetEscapeHTML(false)
		if enc.Encode(map[string]string{"decision": decision, "reason": text + cut}) != nil {
			return false
		}
		answer := strings.TrimSuffix(b.String(), "\n")
		if most == 0 || len(answer) <= most {
			_, err := io.WriteString(stdout, answer)
			return err == nil
		}
		runes := []rune(text)
		if len(runes) == 0 {
			return false
		}
		cut = fmt.Sprintf(noteCut, most)
		text = string(runes[:len(runes)*most/len(answer)])
	}
}

// noteCut ends a note [writeBlock] cut, naming the harness's bound.
const noteCut = "\n\n(The rest of this note passes the %d bytes the harness takes from its hook and is not shown.)"
