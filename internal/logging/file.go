package logging

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
)

// DefaultMaxSizeMB is how large the live log file grows before it rotates.
//
// A line here is a structured record, not prose: ~200 bytes in `text`,
// ~300-600 in `json` once `component`, `node`, the event name and a handful
// of attributes are on it. 100 MB is therefore on the order of 200 000 lines
// — days of an `info`-level company, and hours of a `debug` one, which is the
// window an incident is actually read back over. It is also small enough that
// `grep` over one file is instant and that the file can be attached to a bug
// report, which a multi-gigabyte log cannot.
const DefaultMaxSizeMB = 100

// MaxSizeMBCeiling is the largest max_size_mb that still means what it says.
//
// The cap is held in BYTES (`int64(maxSizeMB) << 20`), so a value at or above
// 1<<43 MB wraps int64 to zero or negative. A non-positive cap makes the
// guard in [File.Write] true for every record after the first: the sink
// rotates on EVERY LINE, silently, because rotating is what success looks
// like. The documented way to run beside logrotate(8) is to give this field
// "a size this engine will never reach", which walks toward that cliff.
// 1<<30 MB is a pebibyte: past any filesystem (ext4 caps a file at 16 TiB)
// and 8192 times under the wrap.
const MaxSizeMBCeiling = 1 << 30

// MaxBackupsCeiling is the largest max_backups a rotation can honour.
//
// [File.rotate] renames max_backups-1 files each time it fires, so the value
// is a syscall count as well as a history depth. Unbounded, a config typo of
// a few billion does not wrap — it HANGS the first rotation for hours in
// ENOENT renames, with the process still logging and nothing saying why.
// A thousand rotated files is already far past what anybody reads back, and
// bounds a rotation at a millisecond of metadata work.
const MaxBackupsCeiling = 1000

// DefaultMaxBackups is how many rotated files are kept beside the live one.
//
// Five plus the live file bounds the estate at 600 MB with the default size —
// a log directory that fits beside the store on the smallest host anyone runs
// this on, and enough history that a restart loop overnight has not thrown
// away the first failure by morning.
const DefaultMaxBackups = 5

// DirMode is the mode of a log directory this package creates, and FileMode
// the mode of the log file itself.
//
// A log line is redacted (every record passes internal/redact on its way to
// any destination, [redacting]) but it is not a public document: it carries
// seat handles, channel names, repository and issue identifiers, and whatever
// a vendor put in an error string. The engine's own
// files are 0600 for the same reason — see internal/hostbox — and a deployment
// that wants its logs readable by a shipper running as another user says so
// with its own `chmod`, which is a decision an operator makes rather than one
// a default makes for them.
const (
	DirMode  os.FileMode = 0o700
	FileMode os.FileMode = 0o600
)

// FileOptions is what an operator asked for about the log file.
//
// The two caps are POINTERS so that "nothing was said" and "0" are different
// answers: `max_backups: 0` is the deployment that wants its disk capped at
// one file and no history, and reading it as "apply the default" would give
// that operator five files they asked not to have. See [File].
type FileOptions struct {
	// Path is the live log file. A relative path is relative to the
	// process's working directory, exactly as `store.path` is.
	Path string
	// MaxSizeMB is the size the live file reaches before it rotates. Nil
	// is [DefaultMaxSizeMB]; a value below 1 is refused by the config
	// validator rather than clamped here.
	MaxSizeMB *int
	// MaxBackups is how many rotated files are kept. Nil is
	// [DefaultMaxBackups]; 0 keeps none, so the estate is one file.
	MaxBackups *int
}

// File is the engine's log file: an io.Writer that rotates itself.
//
// Rotation is built in, not left to logrotate(8): a node writes for months
// unwatched, and `crewlet run` runs in containers as often as under systemd,
// with no logrotate, cron or way to signal a reopen. An unbounded sink is a
// disk-fill incident, so the cap is not optional and there is no "never
// rotate" spelling; an operator who runs logrotate can use `copytruncate` and
// a size this engine never reaches.
type File struct {
	path       string
	maxSize    int64
	maxBackups int
	// report is where a write failure and its recovery are announced, never
	// a slog logger: slog discards what Handle returns, and a logger logging
	// about its own sink is a loop. fate says what becomes of the dropped
	// records.
	report io.Writer
	fate   func() string

	// mu serialises whole records onto the file, the same guarantee
	// syncWriter gives the console sink: every goroutine in the engine
	// logs, and a record split by another goroutine's write is a line
	// nothing can parse.
	mu     sync.Mutex
	f      *os.File
	size   int64
	failed bool
	closed bool
}

// errFileClosed is what a write after [File.Close] answers.
//
// Closing is the LAST thing a shutdown does, after the sink is detached from
// the handler (the CLI's runEngine), so reaching this means the ordering was
// broken: worth an error AND a line on the report writer, since slog discards
// the error.
var errFileClosed = errors.New("log file is closed")

// OpenFile opens (or creates) the log file and returns the sink to install.
//
// It APPENDS rather than rotating on start: in a restart loop the previous
// incarnation's last lines matter, and rotate-on-open would push them down
// the stack on every boot.
//
// It fails rather than falling back to stderr alone. Other bad values here
// resolve to a default (a misspelled level must not stop a company booting),
// but an operator who configured a durable record and silently did not get
// one cannot discover it; the error names the path and permission to change.
func OpenFile(opts FileOptions, report io.Writer) (*File, error) {
	if opts.Path == "" {
		return nil, errors.New("logging.file.path is empty; name the file to write or remove the block")
	}
	if report == nil {
		report = os.Stderr
	}
	maxSizeMB := DefaultMaxSizeMB
	if opts.MaxSizeMB != nil {
		maxSizeMB = *opts.MaxSizeMB
	}
	if maxSizeMB < 1 {
		return nil, fmt.Errorf(
			"logging.file.max_size_mb is %d; it must be at least 1, because a "+
				"log file with no ceiling fills the disk the engine runs on",
			maxSizeMB)
	}
	if maxSizeMB > MaxSizeMBCeiling {
		return nil, fmt.Errorf(
			"logging.file.max_size_mb is %d; it must be at most %d (a pebibyte). "+
				"The cap is held in bytes, so a larger value wraps to zero or "+
				"negative and the file would rotate on every single line — the "+
				"opposite of what it asks for. To run beside logrotate(8), any "+
				"size this host cannot fill will do",
			maxSizeMB, MaxSizeMBCeiling)
	}
	maxBackups := DefaultMaxBackups
	if opts.MaxBackups != nil {
		maxBackups = *opts.MaxBackups
	}
	if maxBackups < 0 || maxBackups > MaxBackupsCeiling {
		return nil, fmt.Errorf(
			"logging.file.max_backups is %d; it must be between 0 (keep no "+
				"rotated files) and %d — each rotation renames every kept file, "+
				"so a larger value stalls the rotation rather than keeping more "+
				"history", maxBackups, MaxBackupsCeiling)
	}

	f := &File{
		path:       opts.Path,
		maxSize:    int64(maxSizeMB) << 20,
		maxBackups: maxBackups,
		report:     report,
		fate:       fateOfTheseLines,
	}
	if err := f.begin(); err != nil {
		return nil, fmt.Errorf("logging.file.path %q: %w", opts.Path, err)
	}
	return f, nil
}

// OpenKept is the file of a node's own copy of its log ([SetKept]), at path: maxSizeMB
// large at most, with maxBackups rotated ones beside it.
//
// NEVER AN ERROR, since the log goes elsewhere as well and nobody asked for this one. One
// that can't be opened is told on report and tried again at each line, and what it holds
// from before is read all the same ([File.Parts]): a full disk is what an engine fails at.
func OpenKept(path string, maxSizeMB, maxBackups int, report io.Writer) *File {
	f := &File{
		path:       path,
		maxSize:    int64(maxSizeMB) << 20,
		maxBackups: maxBackups,
		report:     report,
		fate: func() string {
			return "the log itself goes on, and the copy this node answers from misses these lines"
		},
	}
	if err := f.begin(); err != nil {
		_ = f.note(err)
	}
	return f
}

// begin opens the live file, and prunes what an earlier start may have left past the cap.
func (f *File) begin() error {
	if err := f.open(); err != nil {
		return err
	}
	// AND THE ESTATE CONVERGES ON THE CAP AT OPEN, not only at the next
	// rotation. Lowering max_backups on a quiet node would otherwise leave
	// the higher setting's files on the disk indefinitely — the rotation
	// that would prune them may be days away, or never. Pruning from
	// maxBackups+1 rather than maxBackups is the difference between this
	// call site and [File.rotate]'s: nothing is about to be shifted here,
	// so `.1`..`.maxBackups` are all legitimate.
	//
	// Best effort: a directory this process cannot prune is not a reason
	// to refuse to log, but it is a reason to say so.
	if err := f.pruneFrom(f.maxBackups + 1); err != nil {
		fmt.Fprintf(f.report, "crewlet: log file %s: could not prune backups "+
			"above %d: %v\n", f.path, f.maxBackups, err)
	}
	return nil
}

// Path is the live file this sink writes, for the line that says where the
// logs went.
func (f *File) Path() string { return f.path }

// open creates the directory and opens the live file for appending.
//
// The size is read from the file rather than counted from zero, or an
// appended-to file would be allowed to grow by a whole cap beyond it on
// every restart.
func (f *File) open() error {
	dir := filepath.Dir(f.path)
	if err := os.MkdirAll(dir, DirMode); err != nil {
		return fmt.Errorf("create %s: %w", dir, err)
	}
	file, err := os.OpenFile(f.path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, FileMode)
	if err != nil {
		return err
	}
	size := int64(0)
	if info, statErr := file.Stat(); statErr == nil {
		size = info.Size()
	}
	f.f, f.size = file, size
	return nil
}

// Write puts one whole record in the file, rotating first if it would not fit.
//
// A record is never split across files: rotation happens only BETWEEN Write
// calls, and every handler installed here issues exactly ONE Write per record
// (a handler writing in two calls would break this undetected). The size check
// comes BEFORE the write that would overflow, so `max_size_mb × (max_backups +
// 1)` is a true disk budget. A record larger than the cap goes whole into an
// empty file rather than rotating forever. A write failure never fails a turn.
func (f *File) Write(p []byte) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	if f.closed {
		// REPORTED, not dropped in silence. Closing is the last thing a
		// shutdown does and the sink is detached from the handler first
		// (see the CLI's attachLogFile), so a line arriving here means
		// that ordering was broken and every line after it is being
		// thrown away. A logger that quietly stopped recording is the
		// failure this whole file is written against.
		return 0, f.note(errFileClosed)
	}
	// A REOPEN RATHER THAN A DEAD SINK. The file handle is nil only after
	// an open or a rotate failed, and the cause is usually transient and
	// outside this process — a directory replaced under a bind mount, a
	// full disk that a sweep then cleared. Retrying costs one syscall on
	// the lines after a failure and nothing at all on a healthy node.
	if f.f == nil {
		if err := f.open(); err != nil {
			return 0, f.note(err)
		}
	}
	// THE CHECK IS BEFORE THE WRITE — see the type doc. `f.size > 0` is
	// what stops a record larger than the whole cap rotating on every
	// line: an empty file takes it whole.
	if f.size > 0 && f.size+int64(len(p)) > f.maxSize {
		if err := f.rotate(); err != nil {
			return 0, f.note(err)
		}
	}
	before := f.size
	n, err := f.f.Write(p)
	f.size += int64(n)
	if err != nil {
		// A SHORT WRITE LEAVES HALF A RECORD IN THE FILE, and os.File
		// does return one — a disk that fills mid-write reports the
		// bytes it took alongside ENOSPC. Left there it is the exact
		// corruption the size check is arranged to prevent: the next
		// write rotates the fragment into a backup, and a shipper
		// parsing that file hits half a JSON object at its end. So the
		// fragment is rolled back before the descriptor goes, and only
		// if the rollback itself fails does the file keep it — in which
		// case the notice says so, because half a record nobody is told
		// about is worse than a gap.
		n, err = f.rollBackPartial(before, n, err)
		// THE DESCRIPTOR IS GIVEN UP ON, not just this write. The two
		// failures that recover on their own recover only through a
		// fresh open — a file replaced underneath a bind mount, a
		// descriptor closed by something outside this package — and the
		// one that does not (a full disk) pays one extra openat per line
		// on a node that is already recording nothing. Holding a
		// descriptor that has failed once buys the opposite: a sink that
		// stays dead after the cause has gone away.
		_ = f.f.Close()
		f.f = nil
		return n, f.note(err)
	}
	f.recovered()
	return n, nil
}

// rollBackPartial discards a fragment a failed write left in the file, and
// reports what the caller should say happened.
//
// It is its own method because it is the one piece of [File.Write] that
// cannot be driven through the public surface: os.File short-writes only on
// a full disk or a hit RLIMIT_FSIZE, neither of which a test can arrange on
// every platform this ships to. Kept whole here, it is exercised directly.
//
// A successful rollback reports ZERO bytes written, because that is what
// happened: io.Writer's contract is the count the file holds, and the file
// holds none of them. A failed one leaves the fragment and says so in the
// error, because half a record nobody is told about is worse than a gap.
func (f *File) rollBackPartial(before int64, n int, err error) (int, error) {
	if n <= 0 {
		return n, err
	}
	if truncErr := f.f.Truncate(before); truncErr != nil {
		return n, fmt.Errorf("%w (and %d bytes of a partial record could not "+
			"be rolled back: %v)", err, n, truncErr)
	}
	f.size = before
	return 0, err
}

// rotate renames the live file down the stack and opens a fresh one.
//
// A numbered shift, not a timestamp in the name: `.1` is always the newest
// and `.N` the oldest, so there is no clock, scan or sort to keep agreeing
// with a format string, and it is deterministic in a test. The cost is
// max_backups renames, once per max_size_mb of log.
//
// Everything past the cap is pruned FIRST, so nothing is renamed over a file
// still wanted, and a missing file at any step is not an error: an operator
// clearing out `.3` by hand must not break the next rotation.
func (f *File) rotate() error {
	if f.f != nil {
		// A CLOSE ERROR IS A WRITE ERROR THE FILESYSTEM DEFERRED (NFS
		// reports a failed flush only here), so it enters the failure
		// episode. Not fatal to the rotation: refusing to rotate would pin
		// the sink to a file it has already given up on.
		if closeErr := f.f.Close(); closeErr != nil {
			_ = f.note(closeErr)
		}
		f.f = nil
	}
	// Every backup the shift below would push past the cap, gone before
	// the shift rather than after it.
	if err := f.pruneFrom(f.maxBackups); err != nil {
		return err
	}
	if f.maxBackups == 0 {
		// KEEP NONE means the estate is one file: the live one is
		// dropped rather than renamed. This is the explicit `0`, never
		// an unset value — see [FileOptions].
		if err := os.Remove(f.path); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		return f.open()
	}
	for i := f.maxBackups - 1; i >= 1; i-- {
		if err := os.Rename(f.backup(i), f.backup(i+1)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	if err := os.Rename(f.path, f.backup(1)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return f.open()
}

// pruneFrom removes every rotated file numbered n or higher.
//
// The directory is read rather than counted down from max_backups, because
// config changes: lowering `max_backups` from 5 to 2 with a rotation that only
// removed `.2` would leave `.3` to `.5` on disk for good. One readdir per
// rotation converges on the configured number from either direction.
//
// It deletes only what it wrote: a sibling that is not `<path>.<number>` (an
// operator's `crewlet.log.old`, a shipper's cursor) is left alone.
func (f *File) pruneFrom(n int) error {
	// BACKUPS ARE NUMBERED FROM 1. `<path>.0` is not one of ours — this
	// rotator has never created one — so a caller asking to prune from 0
	// (max_backups: 0, meaning keep none) must still not take an
	// operator's own `.0` sibling with it.
	if n < 1 {
		n = 1
	}
	dir := filepath.Dir(f.path)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	prefix := filepath.Base(f.path) + "."
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasPrefix(name, prefix) {
			continue
		}
		i, convErr := strconv.Atoi(name[len(prefix):])
		if convErr != nil || i < n {
			continue
		}
		if err = os.Remove(filepath.Join(dir, name)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	return nil
}

// backup names the i-th rotated file: `crewlet.log.1` is the newest.
func (f *File) backup(i int) string { return fmt.Sprintf("%s.%d", f.path, i) }

// note announces the first failure of an episode and returns the error it
// was given, so the caller stays honest about what happened.
//
// ONCE PER EPISODE, not once per line: a full disk fails every write, and a
// process that printed a line about it for each one would bury the engine's
// own output under its complaint about not being able to write it.
func (f *File) note(err error) error {
	if !f.failed {
		f.failed = true
		fmt.Fprintf(f.report, "crewlet: log file %s: %v — %s\n",
			f.path, err, f.fate())
	}
	return err
}

// fateOfTheseLines says what actually happens to the records the operator's file
// is dropping, which depends on whether anything else is installed.
//
// Under `logging.stderr: false` the file is the ONLY destination, so a failure
// loses the log; a notice wrong in the worst case is the one somebody acts on.
//
// Reading [current] takes [mu] while [File.mu] is held. That ordering must stay
// one-directional: nothing under mu writes to a log file ([install] prints its
// backstop notice to the CONSOLE writer), so mu is never taken before File.mu.
func fateOfTheseLines() string {
	mu.Lock()
	defer mu.Unlock()
	if current.consoleOff {
		return "AND THESE LOG LINES ARE LOST: logging.stderr is false, so this " +
			"file is the only destination this node has"
	}
	return "logging continues on stderr"
}

// recovered closes an episode, so the next failure is announced again and an
// operator watching stderr is told the record is whole once more.
func (f *File) recovered() {
	if f.failed {
		f.failed = false
		fmt.Fprintf(f.report, "crewlet: log file %s: writing again\n", f.path)
	}
}

// Part is one file of a log as [File.Parts] found it: every byte of it up to then,
// however much is written after.
type Part struct {
	*io.SectionReader
	file *os.File
}

// Close closes it.
func (p *Part) Close() error { return p.file.Close() }

// Parts opens what the log holds now, the newest file first, for a reader that closes
// each. UNDER THE LOCK A WRITE AND A ROTATION TAKE, so each ends on a whole record and
// none is read twice, or not at all, for having been renamed meanwhile.
func (f *File) Parts() ([]*Part, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []*Part
	for i := range f.maxBackups + 1 {
		path := f.path
		if i > 0 {
			path = f.backup(i)
		}
		part, err := openPart(path)
		switch {
		case errors.Is(err, fs.ErrNotExist): // One that somebody took away, or that no rotation has made yet.
			continue
		case err != nil:
			for _, opened := range out {
				_ = opened.Close()
			}
			return nil, fmt.Errorf("log file %s: %w", path, err)
		}
		out = append(out, part)
	}
	return out, nil
}

func openPart(path string) (*Part, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	info, err := file.Stat()
	if err != nil {
		_ = file.Close()
		return nil, err
	}
	return &Part{SectionReader: io.NewSectionReader(file, 0, info.Size()), file: file}, nil
}

// Close closes the live file. Detach the sink from the logger first — see
// [errFileClosed].
func (f *File) Close() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.closed {
		return nil
	}
	f.closed = true
	if f.f == nil {
		return nil
	}
	err := f.f.Close()
	f.f = nil
	return err
}
