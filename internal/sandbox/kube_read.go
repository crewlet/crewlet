package sandbox

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"strconv"
	"strings"
	"sync"

	"github.com/crewlet/crewlet/internal/shellword"
)

// A KUBERNETES BOX READS BY PATH ACROSS EXECS ([FileIdentity]): each read's
// exec opens the file once, as fd 3, and says the open's identity in its first
// line and, once it has read, the same descriptor's again on stderr; [ChangeOf]
// stats the path in a later exec and, where it still names that file, compares
// it with the open, else takes the read's own word; and [ReadAgain] reads the
// path again, refused where it names another file. The identity is `stat -L -c` of the open's
// /proc descriptor, which GNU coreutils' and BusyBox's stat both answer: POSIX
// has no tool that names an inode with its times.

// THE ENGINE SIZES EVERY READ, NEVER THE BOX'S SHELL: its integers may be
// 32 bits (mksh wraps at 2³¹), so a size the open's stat gives is never summed
// or compared there. The read's script says the open's identity and waits on
// its stdin for one line, the blocks dd skips and reads, which the engine
// works out from the size that identity carries ([kubeSeekLine]); a read the
// engine refuses (a whole file past its cap) gets no line, and the box's read
// of its stdin fails and ends it.

// kubeStatFormat is the identity a box's stat prints: device, inode, size,
// link count and both times in seconds, then both times as text, whose
// fraction is the nanoseconds (parseKubeIdentity).
const kubeStatFormat = "%d %i %s %h %Y %Z|%y|%z"

// kubeHeaderMost is the longest first line a read's exec may print, the
// [kubeFile] word and its open's identity ([kubeStatFormat]): six numbers of at
// most 20 characters (a 64-bit value and its sign), two times as text of at
// most 48 (a year of 12 digits and its sign, the nanoseconds and the zone),
// their separators and the newline, 237 bytes; doubled, for a stat that pads a
// field. A longer line is no identity: it is refused once the buffer of this
// size it is read through fills ([kubeHeader]).
const kubeHeaderMost = 2 * (len(kubeFile) + 1 + 6*20 + 5 + 2*(1+48) + 1)

// kubeHeaderLongError is a read's first line past [kubeHeaderMost].
type kubeHeaderLongError struct {
	box, path string
}

func (e *kubeHeaderLongError) Error() string {
	return fmt.Sprintf("sandbox: %s answered a read of %s with a first line past the %d bytes "+
		"an open's identity takes", e.box, e.path, kubeHeaderMost)
}

// kubeHeaderReader is the reader a read's exec is read through: one of
// [kubeHeaderMost] bytes, which holds its first line ([kubeHeader]); a read of
// the stream past it at least that long goes to the exec directly.
func kubeHeaderReader(r io.Reader) *bufio.Reader { return bufio.NewReaderSize(r, kubeHeaderMost) }

// kubeHeader is the first line of r, a [kubeHeaderReader], read no further
// than its buffer: a longer one is refused.
func kubeHeader(r *bufio.Reader, box, path string) (string, error) {
	line, err := r.ReadSlice('\n')
	if errors.Is(err, bufio.ErrBufferFull) || len(line) > kubeHeaderMost {
		return "", &kubeHeaderLongError{box: box, path: path}
	}
	return string(line), err
}

// kubeEnd is the word of a read's last line on stderr: the open's identity
// once it read.
const kubeEnd = "crewlet-end"

// kubeStat is the shell command that prints the identity of what at names.
func kubeStat(at string) string { return "stat -L -c " + shellword.Quote(kubeStatFormat) + " " + at }

// kubeOpen is the script that opens the file at p, in the home, once, as fd
// 3, and says what it is ([openBy]).
func kubeOpen(p, read string) string { return openBy(kubeWalk, p, read) }

// openBy is the script that walks p by walk and opens its file once, as fd 3,
// and says what it is: absent, not a regular file (a link at it included),
// closed to the box's own user, or a file, with its open's identity. read
// then reads fd 3 to stdout, failing the exec where it fails; and the
// identity of fd 3 once read goes to stderr.
func openBy(walk scriptWalk, p, read string) string {
	return walk(p, false) +
		`if [ ! -e "$p" ] && [ ! -L "$p" ]; then echo ` + kubeAbsent + "; exit 0; fi\n" +
		`if [ -L "$p" ] || [ ! -f "$p" ]; then ` + kubeKind + `; echo "` + kubeNotRegular + ` $k"; exit 0; fi` + "\n" +
		`if [ ! -r "$p" ]; then echo ` + kubeDenied + "; exit 0; fi\n" +
		`exec 3< "$p" || exit 1` + "\n" +
		`i=$(` + kubeStat("/proc/$$/fd/3") + `) || exit 1; echo "` + kubeFile + ` $i"` + "\n" +
		read + " || exit 1\n" +
		`i=$(` + kubeStat("/proc/$$/fd/3") + `) || exit 1; echo "` + kubeEnd + ` $i" >&2` + "\n"
}

// kubeBlock is the block the reads move by: dd skips whole blocks, seeking,
// and the engine drops the bytes before the offset within one.
const kubeBlock = 64 << 10

// kubeSought is the read of fd 3 the engine sizes: the line on stdin
// ([kubeSeekLine]), its two words handed to dd as they are. Where stdin closes
// with no line, the engine having let the read go, it reads nothing and fails.
var kubeSought = `{ IFS=' ' read -r skip count || exit 1; ` +
	`dd bs=` + strconv.Itoa(kubeBlock) + ` skip="$skip" count="$count" <&3 2> /dev/null; }`

// kubeSeekLine is the line a [kubeSought] read is handed for the range
// from..from+most of its open: the blocks dd skips to the one holding from and
// the blocks the range spans from there. Two numbers of digits alone: a range
// that has none (a negative bound, or one past int64) is refused, never
// written as a sign or a wrapped count the box's dd would take another way.
func kubeSeekLine(from, most int64) (string, error) {
	if from < 0 || most < 0 || most > math.MaxInt64-2*kubeBlock {
		return "", fmt.Errorf("sandbox: a kubernetes read of %d bytes from %d is no range", most, from)
	}
	return strconv.FormatInt(from/kubeBlock, 10) + " " +
		strconv.FormatInt((from%kubeBlock+most+kubeBlock-1)/kubeBlock, 10) + "\n", nil
}

// parseKubeIdentity reads a [kubeStatFormat] line: each time is its seconds
// and its text's fraction, so a rewrite within one second still moves it.
func parseKubeIdentity(s string) (FileIdentity, error) {
	parts := strings.Split(strings.TrimSpace(s), "|")
	if len(parts) != 3 {
		return FileIdentity{}, fmt.Errorf("sandbox: a kubernetes box's stat said %q, not its format", kubeWord(s))
	}
	f := strings.Fields(parts[0])
	if len(f) != 6 {
		return FileIdentity{}, fmt.Errorf("sandbox: a kubernetes box's stat said %q, not six numbers", kubeWord(s))
	}
	id, err := ParseFileIdentity(strings.Join([]string{f[0], f[1], f[2], f[4], f[5], f[3]}, "."))
	if err != nil {
		return FileIdentity{}, err
	}
	id.Mtime = id.Mtime*1_000_000_000 + kubeNanos(parts[1])
	id.Ctime = id.Ctime*1_000_000_000 + kubeNanos(parts[2])
	return id, nil
}

// kubeNanos is the fraction of a second a stat's time text carries (its
// clock's "hh:mm:ss.fffffffff"), none where it carries none.
func kubeNanos(text string) int64 {
	for _, field := range strings.Fields(text) {
		_, frac, ok := strings.Cut(field, ".")
		if !ok || !strings.Contains(field, ":") {
			continue
		}
		frac = (frac + "000000000")[:9]
		if n, err := strconv.ParseInt(frac, 10, 64); err == nil {
			return n
		}
	}
	return 0
}

// kubeSpan names the range of a file a read takes, by the size of its open:
// from where, and at most how many bytes. An error refuses the read before
// the box reads any of it.
type kubeSpan func(size int64) (from, most int64, err error)

// open runs script, a [kubeOpen], and answers the open's identity and the
// stream after its first line, which runs until closed. A file that is absent
// answers an absent identity and no stream. Where span is set, script reads
// [kubeSought] and is handed the range span names once the identity is read
// ([kubeSeekLine]); refused, it is handed nothing, and its stdin closes.
func (b scripted) open(ctx context.Context, p, script string, span kubeSpan) (FileIdentity, *kubeStream, error) {
	ctx, cancel := context.WithCancel(ctx)
	pr, pw := io.Pipe()
	s := &kubeStream{r: kubeHeaderReader(pr), pr: pr, cancel: cancel, done: make(chan struct{})}
	var payload io.Reader
	if span != nil {
		seek, sought := io.Pipe()
		payload, s.seek = seek, sought
		defer func() { _ = sought.Close() }()
	}
	go func() {
		defer close(s.done)
		code, err := b.run(ctx, script, payload, pw, &s.stderr)
		if s.seek != nil {
			// An exec that ended reads its stdin no more: the line's write is
			// let go, never left waiting on a reader that is gone.
			_ = s.seek.CloseWithError(io.ErrClosedPipe)
		}
		if err == nil && code != 0 {
			err = fmt.Errorf("sandbox: %s could not read %s (exit %d): %s", b.name, p, code,
				strings.TrimSpace(s.stderr.String()))
		}
		pw.CloseWithError(err)
	}()
	header, err := kubeHeader(s.r, b.name, p)
	if err != nil {
		_ = s.Close()
		if errors.Is(err, io.EOF) {
			err = fmt.Errorf("sandbox: %s said nothing of %s", b.name, p)
		}
		return FileIdentity{}, nil, err
	}
	if refused := b.said(p, strings.TrimSpace(header), false); refused != nil {
		_ = s.Close()
		return FileIdentity{}, nil, refused
	}
	word, value, _ := strings.Cut(strings.TrimSpace(header), " ")
	switch word {
	case kubeAbsent:
		_ = s.Close()
		return FileIdentity{Absent: true}, nil, nil
	case kubeNotRegular:
		_ = s.Close()
		return FileIdentity{}, nil, &NotRegularFileError{Path: p, Kind: kubeKindNamed(value)}
	case kubeDenied:
		_ = s.Close()
		return FileIdentity{}, nil, &PathRefusedError{Path: p, Refusal: PathDenied,
			err: fmt.Errorf("sandbox: %s may not read %s: its permissions refuse the box's user", b.name, p)}
	case kubeFile:
		if id, perr := parseKubeIdentity(value); perr == nil {
			if err := s.sought(span, id.Size); err != nil {
				_ = s.Close()
				return FileIdentity{}, nil, err
			}
			return id, s, nil
		}
	}
	_ = s.Close()
	return FileIdentity{}, nil, fmt.Errorf("sandbox: %s answered a read of %s with %q", b.name, p,
		kubeWord(header))
}

// kubeStream is a read's exec after its first line; Close ends the exec and
// waits for it. stderr is the exec's, whole once done is closed.
type kubeStream struct {
	r      *bufio.Reader
	pr     *io.PipeReader
	cancel context.CancelFunc
	done   chan struct{}
	stderr capture
	once   sync.Once
	// seek is the exec's stdin after its script's line, a [kubeSought]
	// read's; nil for a read that sizes itself.
	seek *io.PipeWriter
}

// sought hands a [kubeSought] read the range span names of an open of size
// bytes, and closes its stdin; nothing where span is nil.
func (s *kubeStream) sought(span kubeSpan, size int64) error {
	if span == nil {
		return nil
	}
	from, most, err := span(size)
	if err != nil {
		return err
	}
	line, err := kubeSeekLine(from, most)
	if err != nil {
		return err
	}
	if _, err := io.WriteString(s.seek, line); err != nil {
		return fmt.Errorf("sandbox: a kubernetes read's exec ended before it was told what to read: %w", err)
	}
	return s.seek.Close()
}

func (s *kubeStream) Read(p []byte) (int, error) { return s.r.Read(p) }

func (s *kubeStream) Close() error {
	s.once.Do(func() {
		// Its stdin ends first: a script run on the engine host is reaped
		// only once its input is copied out (os/exec), and a read refused
		// before its range was sent would otherwise wait on it for ever.
		if s.seek != nil {
			_ = s.seek.Close()
		}
		s.cancel()
		_ = s.pr.Close()
		<-s.done
	})
	return nil
}

// end reads the exec out and answers the identity its read ended at, false
// where it said none.
func (s *kubeStream) end() (FileIdentity, bool, error) {
	if _, err := io.Copy(io.Discard, s.r); err != nil {
		return FileIdentity{}, false, err
	}
	<-s.done
	lines := strings.Split(strings.TrimSpace(s.stderr.String()), "\n")
	word, value, _ := strings.Cut(lines[len(lines)-1], " ")
	if word != kubeEnd {
		return FileIdentity{}, false, nil
	}
	id, err := parseKubeIdentity(value)
	return id, err == nil, nil
}

// kubeRead is a read of a kubernetes box's file: the range from..from+most of
// the open, told what became of the file ([ChangeOf]) and read again
// ([ReadAgain]) by later execs. Those take the open's context: a body's
// methods carry none.
type kubeRead struct {
	view   io.Reader
	stream *kubeStream
	files  scripted
	ctx    context.Context
	path   string
	opened FileIdentity
	// from and most are the range the open read: where it began in the file
	// and the most bytes it may carry.
	from, most int64
}

// newKubeRead is the read of stream from from, at most most bytes, the
// stream starting at the block holding from.
func (b scripted) newKubeRead(ctx context.Context, abs string, id FileIdentity, s *kubeStream,
	from, most int64) (*kubeRead, error) {
	most = max(min(most, id.Size-from), 0)
	view := io.LimitReader(s, most)
	if most > 0 {
		switch _, err := io.CopyN(io.Discard, s, from%kubeBlock); {
		case errors.Is(err, io.EOF):
			view = strings.NewReader("")
		case err != nil:
			_ = s.Close()
			return nil, err
		}
	}
	return &kubeRead{view: view, stream: s, files: b, ctx: ctx, path: abs, opened: id, from: from, most: most}, nil
}

func (r *kubeRead) Read(p []byte) (int, error) { return r.view.Read(p) }

func (r *kubeRead) Close() error { return r.stream.Close() }

// Identity implements [IdentityOf].
func (r *kubeRead) Identity() FileIdentity { return r.opened }

// kubeWayLost is whether a stat by path said its path no longer reaches a
// file: absent, or a way refused ([kubeWay]).
func kubeWayLost(said string) bool {
	word, _, _ := strings.Cut(said, " ")
	return word == kubeAbsent || word == kubeOutside || word == kubeLoops || word == kubeNotDirOnWay ||
		word == kubeClosedOnWay
}

// Change implements [ChangeOf]: a stat of the path, compared with the open
// as a local box compares its descriptor now, where the path still names the
// file; else what the read's own descriptor said once read, the only word
// left of a file replaced at its path. Not the worse of the two: a stat made
// while an append is in flight can see its new time before its new size, so
// the read's word may be a change that the later stat shows was an append.
func (r *kubeRead) Change() (FileChange, error) {
	end, said, err := r.stream.end()
	if err != nil {
		return "", err
	}
	told := FileChanged
	if said && r.opened.SameFile(end) {
		told = r.opened.Change(end)
	}
	stat, err := r.files.capture(r.ctx, r.files.walk(r.path, false)+`if [ ! -e "$p" ]; then echo `+kubeAbsent+
		"; exit 0; fi\n"+kubeStat(`"$p"`)+"\n")
	switch {
	case err != nil:
		return "", fmt.Errorf("sandbox: %s could not stat %s again: %w", r.files.name, r.path, err)
	case kubeWayLost(strings.TrimSpace(stat)):
		return told, nil
	}
	now, err := parseKubeIdentity(stat)
	if err != nil {
		return "", err
	}
	if r.opened.SameFile(now) {
		return r.opened.Change(now), nil
	}
	return told, nil
}

// ReadAgain implements [ReadAgain]: the range read again by its path, within
// the range the open read, refused [ErrCannotReadAgain] where the path no
// longer names the file the open opened.
func (r *kubeRead) ReadAgain(p []byte, off int64) (int, error) {
	if off < 0 {
		return 0, errors.New("sandbox: a negative offset")
	}
	if len(p) == 0 {
		return 0, nil
	}
	if off >= r.most {
		return 0, io.EOF
	}
	want := min(int64(len(p)), r.most-off)
	start := r.from + off
	id, s, err := r.files.open(r.ctx, r.path, openBy(r.files.walk, r.path, kubeSought), kubeRange(start, want))
	if errors.Is(err, ErrNotRegularFile) || errors.As(err, new(*PathRefusedError)) {
		return 0, fmt.Errorf("%w: %s is no longer the file the read opened", ErrCannotReadAgain, r.path)
	}
	if err != nil {
		return 0, err
	}
	if !r.opened.SameFile(id) {
		if s != nil {
			_ = s.Close()
		}
		return 0, fmt.Errorf("%w: %s is no longer the file the read opened", ErrCannotReadAgain, r.path)
	}
	again, err := r.files.newKubeRead(r.ctx, r.path, id, s, start, want)
	if err != nil {
		return 0, err
	}
	defer func() { _ = again.Close() }()
	n, err := io.ReadFull(again, p[:want])
	if errors.Is(err, io.ErrUnexpectedEOF) || err == nil && n < len(p) {
		err = io.EOF
	}
	return n, err
}

// kubeRange is the span of n bytes from off, within the open: none where off
// is at or past its size.
func kubeRange(off, n int64) kubeSpan {
	return func(size int64) (int64, int64, error) { from := min(off, size); return from, min(n, size-from), nil }
}

// opened is a read of p, walked as abs, a [kubeSought] one, of the range
// span names by the open's size, an absent file's being [absentFile].
func (b scripted) opened(ctx context.Context, p, abs string, span kubeSpan) (io.ReadCloser, int64, error) {
	var from, most int64
	id, s, err := b.open(ctx, p, openBy(b.walk, abs, kubeSought), func(size int64) (int64, int64, error) {
		f, m, refused := span(size)
		from, most = f, m
		return f, m, refused
	})
	switch {
	case err != nil:
		return nil, 0, err
	case id.Absent:
		return absentFile(), 0, nil
	}
	r, err := b.newKubeRead(ctx, abs, id, s, from, most)
	if err != nil {
		return nil, 0, err
	}
	return r, id.Size, nil
}

// openWhole is [kubeBox.OpenWhole] of p, walked as abs: the cap is judged
// against the size of the one open before the box reads any of it, so a file
// past it costs no transfer.
func (b scripted) openWhole(ctx context.Context, p, abs string) (io.ReadCloser, int64, error) {
	limit := readLimit(b.readCap)
	return b.opened(ctx, p, abs, func(size int64) (int64, int64, error) {
		if size > int64(limit) {
			return 0, 0, &FileTooLargeError{Path: p, Limit: limit, Size: size}
		}
		return 0, size, nil
	})
}

// openTail is [kubeBox.OpenTail] of p, walked as abs: dd seeks to the block
// holding the tail's start, which the size of its one open sets, so bytes the
// file gained since are not the tail.
func (b scripted) openTail(ctx context.Context, p, abs string, n int64) (io.ReadCloser, int64, error) {
	n = max(n, 0)
	return b.opened(ctx, p, abs, func(size int64) (int64, int64, error) {
		from := max(size-n, 0)
		return from, size - from, nil
	})
}

// openRange is [kubeBox.OpenRange] of p, walked as abs: dd seeks to the
// block holding off and reads the blocks the range spans.
func (b scripted) openRange(ctx context.Context, p, abs string, off, n int64) (io.ReadCloser, int64, error) {
	if err := rangeRefused(p, off, n); err != nil {
		return nil, 0, err
	}
	return b.opened(ctx, p, abs, kubeRange(off, n))
}

func (b *kubeBox) ReadFile(ctx context.Context, p string) ([]byte, error) {
	r, size, err := b.OpenWhole(ctx, p)
	if err != nil {
		return nil, err
	}
	defer func() { _ = r.Close() }()
	if size == 0 {
		return nil, nil
	}
	return io.ReadAll(r)
}

// OpenWhole implements [Sandbox] ([scripted.openWhole]).
func (b *kubeBox) OpenWhole(ctx context.Context, p string) (io.ReadCloser, int64, error) {
	abs, err := b.inHome(p)
	if err != nil {
		return nil, 0, err
	}
	return b.files().openWhole(ctx, p, abs)
}

// OpenFile implements [Sandbox]: the file front to back, as it grows
// ([scripted.openFile]).
func (b *kubeBox) OpenFile(ctx context.Context, p string) (io.ReadCloser, error) {
	abs, err := b.inHome(p)
	if err != nil {
		return nil, err
	}
	return b.files().openFile(ctx, p, abs)
}

// openFile is p, walked as abs, front to back as it grows: no range, so the
// stream reads all the file holds by the time it gets there.
func (b scripted) openFile(ctx context.Context, p, abs string) (io.ReadCloser, error) {
	id, s, err := b.open(ctx, p, openBy(b.walk, abs, "cat <&3"), nil)
	switch {
	case err != nil:
		return nil, err
	case id.Absent:
		return absentFile(), nil
	}
	return &kubeRead{view: s, stream: s, files: b, ctx: ctx, path: abs, opened: id, most: id.Size}, nil
}

func (b *kubeBox) ReadTail(ctx context.Context, p string, n int) (FileTail, error) {
	r, size, err := b.OpenTail(ctx, p, int64(n))
	if err != nil {
		return FileTail{}, err
	}
	defer func() { _ = r.Close() }()
	data, err := io.ReadAll(r)
	if err != nil {
		return FileTail{}, err
	}
	return FileTail{Data: data, Size: size}, nil
}

// OpenTail implements [Sandbox] ([scripted.openTail]).
func (b *kubeBox) OpenTail(ctx context.Context, p string, n int64) (io.ReadCloser, int64, error) {
	abs, err := b.inHome(p)
	if err != nil {
		return nil, 0, err
	}
	return b.files().openTail(ctx, p, abs, n)
}

// OpenRange implements [Sandbox] ([scripted.openRange]).
func (b *kubeBox) OpenRange(ctx context.Context, p string, off, n int64) (io.ReadCloser, int64, error) {
	if err := rangeRefused(p, off, n); err != nil {
		return nil, 0, err
	}
	abs, err := b.inHome(p)
	if err != nil {
		return nil, 0, err
	}
	return b.files().openRange(ctx, p, abs, off, n)
}
