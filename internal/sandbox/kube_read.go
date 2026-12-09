package sandbox

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"sync"

	"github.com/crewlet/crewlet/internal/shellword"
)

// A KUBERNETES BOX READS BY PATH ACROSS EXECS, as a remote box reads across
// requests ([FileIdentity]): each read's exec opens the file once, as fd 3,
// and says the open's identity in its first line and, once it has read, the
// same descriptor's again on stderr; [ChangeOf] stats the path in a later exec
// and, where it still names that file, compares it with the open, else takes
// the read's own word; and [ReadAgain] reads the path again, refused
// where it names another file. The identity is `stat -L -c` of the open's
// /proc descriptor, which GNU coreutils' and BusyBox's stat both answer: POSIX
// has no tool that names an inode with its times.

// kubeStatFormat is the identity a box's stat prints: device, inode, size,
// link count and both times in seconds, then both times as text, whose
// fraction is the nanoseconds (parseKubeIdentity).
const kubeStatFormat = "%d %i %s %h %Y %Z|%y|%z"

// kubeEnd is the word of a read's last line on stderr: the open's identity
// once it read.
const kubeEnd = "crewlet-end"

// kubeStat is the shell command that prints the identity of what at names.
func kubeStat(at string) string { return "stat -L -c " + shellword.Quote(kubeStatFormat) + " " + at }

// kubeOpen is the script that opens the file at p once, as fd 3, and says
// what it is: absent, not a regular file (a link at it included), or a file
// whose open's identity sets i and its size n. refuse runs once n is known,
// before the header; read then reads fd 3 to stdout, failing the exec where
// it fails; and the identity of fd 3 once read goes to stderr.
func kubeOpen(p, refuse, read string) string {
	return "p=" + shellword.Quote(p) + "\n" +
		`if [ ! -e "$p" ] && [ ! -L "$p" ]; then echo ` + kubeAbsent + "; exit 0; fi\n" +
		`if [ -L "$p" ] || [ ! -f "$p" ]; then ` + kubeKind + `; echo "` + kubeNotRegular + ` $k"; exit 0; fi` + "\n" +
		`exec 3< "$p" || exit 1` + "\n" +
		`i=$(` + kubeStat("/proc/$$/fd/3") + `) || exit 1; set -- $i; n=$3` + "\n" +
		refuse + `echo "` + kubeFile + ` $i"` + "\n" +
		read + " || exit 1\n" +
		`i=$(` + kubeStat("/proc/$$/fd/3") + `) || exit 1; echo "` + kubeEnd + ` $i" >&2` + "\n"
}

// kubeBlock is the block the reads move by: dd skips whole blocks, seeking,
// and the engine drops the bytes before the offset within one.
const kubeBlock = 64 << 10

// kubeRange is the read of n bytes of fd 3 from off: dd from the block holding
// off for the blocks the range spans, nothing where off is at or past the
// open's size.
func kubeRange(off, n int64) string {
	dd := "dd bs=" + strconv.Itoa(kubeBlock) + " skip=" + strconv.FormatInt(off/kubeBlock, 10)
	if span := off%kubeBlock + n; span >= 0 && span < 1<<60 {
		dd += " count=" + strconv.FormatInt((span+kubeBlock-1)/kubeBlock, 10)
	}
	return `{ [ ` + strconv.FormatInt(off, 10) + ` -ge "$n" ] || ` + dd + " <&3 2> /dev/null; }"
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

// open runs script, a [kubeOpen], and answers the open's identity and the
// stream after its first line, which runs until closed. A file that is absent
// answers an absent identity and no stream.
func (b *kubeBox) open(ctx context.Context, p, script string) (FileIdentity, *kubeStream, error) {
	ctx, cancel := context.WithCancel(ctx)
	pr, pw := io.Pipe()
	s := &kubeStream{r: bufio.NewReader(pr), pr: pr, cancel: cancel, done: make(chan struct{})}
	go func() {
		defer close(s.done)
		code, err := b.run(ctx, b.script(script, ExecOptions{Cwd: DefaultHome}), nil, pw, &s.stderr)
		if err == nil && code != 0 {
			err = fmt.Errorf("sandbox: kubernetes box %s could not read %s (exit %d): %s", b.id, p, code,
				strings.TrimSpace(s.stderr.String()))
		}
		pw.CloseWithError(err)
	}()
	header, err := s.r.ReadString('\n')
	if err != nil {
		_ = s.Close()
		if errors.Is(err, io.EOF) {
			err = fmt.Errorf("sandbox: kubernetes box %s said nothing of %s", b.id, p)
		}
		return FileIdentity{}, nil, err
	}
	word, value, _ := strings.Cut(strings.TrimSpace(header), " ")
	switch word {
	case kubeAbsent:
		_ = s.Close()
		return FileIdentity{Absent: true}, nil, nil
	case kubeNotRegular:
		_ = s.Close()
		kind, ok := kubeKinds[value]
		if !ok {
			kind = "something other than a file"
		}
		return FileIdentity{}, nil, &NotRegularFileError{Path: p, Kind: kind}
	case kubeTooLarge:
		_ = s.Close()
		size, _ := strconv.ParseInt(value, 10, 64)
		return FileIdentity{}, nil, &FileTooLargeError{Path: p, Limit: readLimit(b.readCap), Size: size}
	case kubeFile:
		if id, perr := parseKubeIdentity(value); perr == nil {
			return id, s, nil
		}
	}
	_ = s.Close()
	return FileIdentity{}, nil, fmt.Errorf("sandbox: kubernetes box %s answered a read of %s with %q", b.id, p,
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
}

func (s *kubeStream) Read(p []byte) (int, error) { return s.r.Read(p) }

func (s *kubeStream) Close() error {
	s.once.Do(func() {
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
// ([ReadAgain]) by later execs. Those take the open's context, as a remote
// read's take its request's: a body's methods carry none.
type kubeRead struct {
	view   io.Reader
	stream *kubeStream
	box    *kubeBox
	ctx    context.Context
	path   string
	opened FileIdentity
	// from and most are the range the open read: where it began in the file
	// and the most bytes it may carry.
	from, most int64
}

// newKubeRead is the read of stream from from, at most most bytes, the
// stream starting at the block holding from.
func (b *kubeBox) newKubeRead(ctx context.Context, abs string, id FileIdentity, s *kubeStream,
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
	return &kubeRead{view: view, stream: s, box: b, ctx: ctx, path: abs, opened: id, from: from, most: most}, nil
}

func (r *kubeRead) Read(p []byte) (int, error) { return r.view.Read(p) }

func (r *kubeRead) Close() error { return r.stream.Close() }

// Identity implements [IdentityOf].
func (r *kubeRead) Identity() FileIdentity { return r.opened }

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
	res, err := r.box.Exec(r.ctx, `p=`+shellword.Quote(r.path)+"\n"+`if [ ! -e "$p" ]; then echo `+kubeAbsent+
		"; exit 0; fi\n"+kubeStat(`"$p"`)+"\n", ExecOptions{Cwd: DefaultHome})
	switch {
	case err != nil:
		return "", fmt.Errorf("sandbox: kubernetes box %s could not stat %s again: %w", r.box.id, r.path, err)
	case res.ExitCode != 0:
		return "", fmt.Errorf("sandbox: kubernetes box %s could not stat %s again (exit %d): %s", r.box.id, r.path,
			res.ExitCode, strings.TrimSpace(res.Stderr))
	case strings.TrimSpace(res.Stdout) == kubeAbsent:
		return told, nil
	}
	now, err := parseKubeIdentity(res.Stdout)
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
	id, s, err := r.box.open(r.ctx, r.path, kubeOpen(r.path, "", kubeRange(start, want)))
	if notRegular := (*NotRegularFileError)(nil); errors.As(err, &notRegular) {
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
	again, err := r.box.newKubeRead(r.ctx, r.path, id, s, start, want)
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

// opened is a read of p through script, a [kubeOpen], of the range span names
// by the open's size, an absent file's being [absentFile].
func (b *kubeBox) opened(ctx context.Context, p string, script func(abs string) string,
	span func(size int64) (from, most int64)) (io.ReadCloser, int64, error) {
	abs, err := b.inHome(p)
	if err != nil {
		return nil, 0, err
	}
	id, s, err := b.open(ctx, p, script(abs))
	switch {
	case err != nil:
		return nil, 0, err
	case id.Absent:
		return absentFile(), 0, nil
	}
	from, most := span(id.Size)
	r, err := b.newKubeRead(ctx, abs, id, s, from, most)
	if err != nil {
		return nil, 0, err
	}
	return r, id.Size, nil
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

// OpenWhole implements [Sandbox]: the cap is judged in the box, against the
// size of the one open, so a file past it costs no transfer.
func (b *kubeBox) OpenWhole(ctx context.Context, p string) (io.ReadCloser, int64, error) {
	limit := strconv.Itoa(readLimit(b.readCap))
	return b.opened(ctx, p, func(abs string) string {
		return kubeOpen(abs, `if [ "$n" -gt `+limit+` ]; then echo "`+kubeTooLarge+` $n"; exit 0; fi`+"\n",
			`{ dd bs=`+strconv.Itoa(kubeBlock)+` count=$(((n + `+strconv.Itoa(kubeBlock-1)+`) / `+
				strconv.Itoa(kubeBlock)+`)) <&3 2> /dev/null; }`)
	}, func(size int64) (int64, int64) { return 0, size })
}

// OpenFile implements [Sandbox]: the file front to back, as it grows.
func (b *kubeBox) OpenFile(ctx context.Context, p string) (io.ReadCloser, error) {
	abs, err := b.inHome(p)
	if err != nil {
		return nil, err
	}
	id, s, err := b.open(ctx, p, kubeOpen(abs, "", "cat <&3"))
	switch {
	case err != nil:
		return nil, err
	case id.Absent:
		return absentFile(), nil
	}
	return &kubeRead{view: s, stream: s, box: b, ctx: ctx, path: abs, opened: id, most: id.Size}, nil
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

// OpenTail implements [Sandbox]: dd seeks to the block holding the tail's
// start, computed in the box from the size of its one open.
func (b *kubeBox) OpenTail(ctx context.Context, p string, n int64) (io.ReadCloser, int64, error) {
	n = max(n, 0)
	block := strconv.Itoa(kubeBlock)
	return b.opened(ctx, p, func(abs string) string {
		return kubeOpen(abs, "", `{ s=$((n - `+strconv.FormatInt(n, 10)+`)); if [ "$s" -lt 0 ]; then s=0; fi; `+
			`dd bs=`+block+` skip=$((s / `+block+`)) <&3 2> /dev/null; }`)
	}, func(size int64) (int64, int64) { from := max(size-n, 0); return from, size - from })
}

// OpenRange implements [Sandbox]: dd seeks to the block holding off and reads
// the blocks the range spans.
func (b *kubeBox) OpenRange(ctx context.Context, p string, off, n int64) (io.ReadCloser, int64, error) {
	if err := rangeRefused(p, off, n); err != nil {
		return nil, 0, err
	}
	return b.opened(ctx, p, func(abs string) string { return kubeOpen(abs, "", kubeRange(off, n)) },
		func(size int64) (int64, int64) { from := min(off, size); return from, min(n, size-from) })
}
