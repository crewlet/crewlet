package sandbox

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"path"
	"strconv"
	"strings"
	"sync"

	"github.com/crewlet/crewlet/internal/hostbox"
	"github.com/crewlet/crewlet/internal/shellword"
)

// kubeBox is one box of the kubernetes cell, driven by one exec per request
// (kube_exec.go). nodeNetwork is its pod's hostNetwork as the API server held
// it when the box was reached; readCap is as [directBox]'s.
type kubeBox struct {
	id          string
	boxes       *KubeBoxes
	nodeNetwork bool
	readCap     int
}

var _ Sandbox = (*kubeBox)(nil)

func (b *kubeBox) ID() string   { return b.id }
func (b *kubeBox) Home() string { return DefaultHome }

// SharesNodeNetwork reports whether the box's pod shares its node's network
// namespace, which a seat's browser never runs in (ADR-0196). A pod's spec
// cannot change, so the read that reached the box answers for its life.
func (b *kubeBox) SharesNodeNetwork() bool { return b.nodeNetwork }

// kubeJobFile records the running job's process group and first pid, "g p",
// in the box's state directory, where only a start whose exec shell leads its
// own session (runc's every exec) writes it ([kubeBox.StartBackground]).
const kubeJobFile = KubeBoxStateDir + "/job"

// kubeGroupReport is [groupReport] that also records the job's group where it
// is the exec shell's own.
var kubeGroupReport = `p=$!; read -r s < /proc/$p/stat; s=${s##*) }; set -- $s; ` +
	`if [ "$3" = "$$" ]; then echo "$3 $p" > ` + shellword.Quote(kubeJobFile) + `; fi; ` +
	`echo "` + groupLine + ` $$ $3"; echo "$p"`

// StartBackground starts the job in the background of one exec and answers
// its pid; the exec returns at once, the job's streams on /dev/null so none
// holds it open, and the pod's pause process (sharing the pod's process
// namespace) takes the job as its shell exits, and reaps it.
func (b *kubeBox) StartBackground(ctx context.Context, cmd string, opts ExecOptions) (string, error) {
	q := shellword.Quote
	// THE LAST JOB'S GROUP GOES BEFORE THIS ONE STARTS, so a start failing part
	// way leaves this job with none, never with that one's.
	body := "rm -f " + q(kubeJobFile) + "; /bin/sh -c " + q(cmd) + " </dev/null >/dev/null 2>&1 & " + kubeGroupReport
	ctx, cancel := context.WithTimeout(ctx, ControlTimeout)
	defer cancel()
	var stdout, stderr capture
	code, err := b.run(ctx, b.script(body, opts), nil, &stdout, &stderr)
	if err != nil {
		return "", fmt.Errorf("sandbox: kubernetes box %s could not start a background job: %w", b.id, err)
	}
	pid := trailingPID(stdout.String())
	if code != 0 || pid == "" {
		return "", fmt.Errorf("sandbox: kubernetes box %s could not start a background job (exit %d): %s", b.id,
			code, strings.TrimSpace(stderr.String()+" "+stdout.String()))
	}
	if shell, group, ok := reportedGroup(stdout.String()); !ok || group != shell || group < 2 {
		log.InfoContext(ctx, "kubernetes_box_job_group_unrecorded", "sandbox_id", b.id, "pid", pid,
			"detail", "the box's exec did not lead a process group of its own, so a kill of the job signals "+
				"nothing of it unless its first process is in a group an exec's own session leads")
	}
	log.InfoContext(ctx, "kubernetes_box_job_started", "sandbox_id", b.id, "pid", pid)
	return pid, nil
}

// Job implements [Sandbox]: the handle is a pid in the pod's own namespace,
// whose pause process reaps a finished job, so `kill -0` there answers it. A
// box that cannot be reached is an error, never a lost job: a box that is
// gone ran its job down with it, and says so as [ErrBoxGone].
func (b *kubeBox) Job(ctx context.Context, commandID string) (JobState, error) {
	running, err := probeByKill(ctx, b, commandID)
	switch {
	case err != nil:
		return "", err
	case running:
		return JobRunning, nil
	}
	return JobEnded, nil
}

// EndJob implements [Sandbox]: script is a pid in the pod's namespace,
// signalled there ([endByKill]).
func (b *kubeBox) EndJob(ctx context.Context, _ string, script int) error {
	return endByKill(ctx, b, script)
}

// KillJob implements [Sandbox] in the pod: the job's group as its start
// recorded it, continued first where a pause stopped it, or else the group its
// first process is in where an exec's own session leads it
// ([killFirstProcessGroup]); [ErrNoJobGroup] where neither names one.
// Read and signalled in one exec, so a reissued pid is never taken for it.
func (b *kubeBox) KillJob(ctx context.Context, commandID string) error {
	pid, err := strconv.Atoi(commandID)
	if err != nil || pid <= 1 {
		return fmt.Errorf("sandbox: kubernetes box %s: job handle %q is not a process id", b.id, commandID)
	}
	script := "if read -r g p < " + shellword.Quote(kubeJobFile) + " 2> /dev/null && [ \"$p\" = " +
		strconv.Itoa(pid) + " ] && [ \"$g\" -ge 2 ] 2> /dev/null; then\nkill -CONT \"-$g\" 2> /dev/null\n" +
		killScript(`"-$g"`) + "else\n" + killFirstProcessGroup(pid) + "fi\n"
	res, err := b.Exec(ctx, script, ExecOptions{Cwd: DefaultHome})
	if err != nil {
		return fmt.Errorf("sandbox: kubernetes box %s: ending its job: %w", b.id, err)
	}
	if lastLine(res.Stdout) == killUngrouped {
		return fmt.Errorf("sandbox: kubernetes box %s: job %d recorded no process group as it started, and its "+
			"first process is gone or in a group no exec's own session leads: %w", b.id, pid, ErrNoJobGroup)
	}
	if res.ExitCode != 0 {
		return fmt.Errorf("sandbox: kubernetes box %s: ending its job failed with exit %d: %s", b.id,
			res.ExitCode, strings.TrimSpace(res.Stderr))
	}
	return nil
}

// kubePause stops the recorded job's group, and kubeResume continues it; a
// box with no job recorded has nothing to stop.
var (
	kubePause = "if read -r g p < " + shellword.Quote(kubeJobFile) + " 2> /dev/null; then " +
		"kill -STOP \"-$g\" 2> /dev/null; fi; exit 0"
	kubeResume = "if read -r g p < " + shellword.Quote(kubeJobFile) + " 2> /dev/null; then " +
		"kill -CONT \"-$g\" 2> /dev/null; fi; exit 0"
)

// Pause stops the box's job where it stands, its pod and files kept, so its
// room in the namespace's quota stays held; [KubeBoxes.Connect] continues it.
func (b *kubeBox) Pause(ctx context.Context) error {
	_, err := b.control(ctx, "pause its job", kubePause)
	return err
}

// Touch implements [Sandbox]: nothing, since nothing in a kubernetes box ends
// it for going untouched (the meter's sweep judges its node instead).
func (b *kubeBox) Touch(context.Context) error { return nil }

// Close deletes the box's pod, its processes ending with it.
func (b *kubeBox) Close(ctx context.Context) error { return b.boxes.Kill(ctx, b.id) }

// inHome is path in the box, which must lie under its home, as a container
// box's ([containerBox.homeRel]).
func (b *kubeBox) inHome(p string) (string, error) {
	rel, inside := hostbox.InHome(DefaultHome, p)
	if !inside {
		return "", fmt.Errorf("sandbox: %q is not a file under the kubernetes box's home %s, the only place "+
			"the engine reads or writes a box's files; name it relative to the home (\".npmrc\", "+
			"\".local/bin/tool\"), or have a setup command write it under \"$HOME\"", p, DefaultHome)
	}
	return path.Join(DefaultHome, rel), nil
}

// The words a read's first line says of its file.
const (
	kubeAbsent     = "crewlet-absent"
	kubeNotRegular = "crewlet-notregular"
	kubeTooLarge   = "crewlet-toolarge"
	kubeFile       = "crewlet-file"
)

// kubeKind sets k to what $p is, without following a link at it.
const kubeKind = `if [ -L "$p" ]; then k=link; elif [ -d "$p" ]; then k=directory; elif [ -p "$p" ]; then k=fifo; ` +
	`elif [ -S "$p" ]; then k=socket; elif [ -c "$p" ]; then k=char; elif [ -b "$p" ]; then k=block; else k=other; fi`

// kubeKinds are [kubeKind]'s words as a [NotRegularFileError] says them.
var kubeKinds = map[string]string{
	"link": kindSymlink, "directory": "a directory", "fifo": "a named pipe", "socket": "a socket",
	"char": "a character device", "block": "a block device",
}

// kubeOpen is the script that opens the file at p once, as fd 3, and says
// what it is: absent, not a regular file (a link at it included), or its
// size in n, which it then reads through /proc so fd 3's offset stays put.
// then runs once n is known.
func kubeOpen(p, then string) string {
	return "p=" + shellword.Quote(p) + "\n" +
		`if [ ! -e "$p" ] && [ ! -L "$p" ]; then echo ` + kubeAbsent + "; exit 0; fi\n" +
		`if [ -L "$p" ] || [ ! -f "$p" ]; then ` + kubeKind + `; echo "` + kubeNotRegular + ` $k"; exit 0; fi` + "\n" +
		`exec 3< "$p" || exit 1` + "\n" +
		`n=$(wc -c < /proc/$$/fd/3) || exit 1; n=$((n + 0))` + "\n" + then
}

// kubeBlock is the block the range reads move by: dd skips whole blocks,
// seeking, and the engine drops the bytes before the offset within one.
const kubeBlock = 64 << 10

// open runs script, a [kubeOpen], and answers what its first line says and
// the body after it, which streams until closed. A file that is absent
// answers size -1.
func (b *kubeBox) open(ctx context.Context, p, script string) (int64, io.ReadCloser, error) {
	ctx, cancel := context.WithCancel(ctx)
	pr, pw := io.Pipe()
	done := make(chan struct{})
	var stderr capture
	go func() {
		defer close(done)
		code, err := b.run(ctx, b.script(script, ExecOptions{Cwd: DefaultHome}), nil, pw, &stderr)
		if err == nil && code != 0 {
			err = fmt.Errorf("sandbox: kubernetes box %s could not read %s (exit %d): %s", b.id, p, code,
				strings.TrimSpace(stderr.String()))
		}
		pw.CloseWithError(err)
	}()
	body := &kubeStream{r: bufio.NewReader(pr), pr: pr, cancel: cancel, done: done}
	header, err := body.r.ReadString('\n')
	if err != nil {
		_ = body.Close()
		if errors.Is(err, io.EOF) {
			err = fmt.Errorf("sandbox: kubernetes box %s said nothing of %s", b.id, p)
		}
		return 0, nil, err
	}
	word, value, _ := strings.Cut(strings.TrimSpace(header), " ")
	size, _ := strconv.ParseInt(value, 10, 64)
	switch word {
	case kubeAbsent:
		_ = body.Close()
		return -1, nil, nil
	case kubeNotRegular:
		_ = body.Close()
		kind, ok := kubeKinds[value]
		if !ok {
			kind = "something other than a file"
		}
		return 0, nil, &NotRegularFileError{Path: p, Kind: kind}
	case kubeTooLarge:
		_ = body.Close()
		return 0, nil, &FileTooLargeError{Path: p, Limit: readLimit(b.readCap), Size: size}
	case kubeFile:
		if size >= 0 {
			return size, body, nil
		}
	}
	_ = body.Close()
	return 0, nil, fmt.Errorf("sandbox: kubernetes box %s answered a read of %s with %q", b.id, p,
		kubeWord(header))
}

// kubeStream is a read's body; Close ends its exec and waits for it.
type kubeStream struct {
	r      *bufio.Reader
	pr     *io.PipeReader
	cancel context.CancelFunc
	done   chan struct{}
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

// limited is r yielding at most n bytes after dropping skip, closed with r.
func limited(r io.ReadCloser, skip, n int64) (io.ReadCloser, error) {
	if _, err := io.CopyN(io.Discard, r, skip); err != nil {
		_ = r.Close()
		if errors.Is(err, io.EOF) {
			return io.NopCloser(strings.NewReader("")), nil
		}
		return nil, err
	}
	return struct {
		io.Reader
		io.Closer
	}{io.LimitReader(r, max(n, 0)), r}, nil
}

func (b *kubeBox) ReadFile(ctx context.Context, p string) ([]byte, error) {
	r, size, err := b.OpenWhole(ctx, p)
	if err != nil || r == nil {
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
	abs, err := b.inHome(p)
	if err != nil {
		return nil, 0, err
	}
	limit := readLimit(b.readCap)
	size, body, err := b.open(ctx, p, kubeOpen(abs, `if [ "$n" -gt `+strconv.Itoa(limit)+` ]; then echo "`+
		kubeTooLarge+` $n"; exit 0; fi; echo "`+kubeFile+` $n"; exec cat <&3`+"\n"))
	switch {
	case err != nil:
		return nil, 0, err
	case size < 0:
		return io.NopCloser(strings.NewReader("")), 0, nil
	}
	r, err := limited(body, 0, size)
	return r, size, err
}

// OpenFile implements [Sandbox]: the file front to back, as it grows.
func (b *kubeBox) OpenFile(ctx context.Context, p string) (io.ReadCloser, error) {
	abs, err := b.inHome(p)
	if err != nil {
		return nil, err
	}
	size, body, err := b.open(ctx, p, kubeOpen(abs, `echo "`+kubeFile+` $n"; exec cat <&3`+"\n"))
	switch {
	case err != nil:
		return nil, err
	case size < 0:
		return io.NopCloser(strings.NewReader("")), nil
	}
	return body, nil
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
	abs, err := b.inHome(p)
	if err != nil {
		return nil, 0, err
	}
	n = max(n, 0)
	block := strconv.Itoa(kubeBlock)
	size, body, err := b.open(ctx, p, kubeOpen(abs, `echo "`+kubeFile+` $n"; s=$((n - `+
		strconv.FormatInt(n, 10)+`)); if [ "$s" -lt 0 ]; then s=0; fi; `+
		`exec dd bs=`+block+` skip=$((s / `+block+`)) <&3 2> /dev/null`+"\n"))
	switch {
	case err != nil:
		return nil, 0, err
	case size < 0:
		return io.NopCloser(strings.NewReader("")), 0, nil
	}
	start := max(size-n, 0)
	r, err := limited(body, start%kubeBlock, size-start)
	return r, size, err
}

// OpenRange implements [Sandbox]: dd seeks to the block holding off and reads
// the blocks the range spans.
func (b *kubeBox) OpenRange(ctx context.Context, p string, off, n int64) (io.ReadCloser, int64, error) {
	if err := rangeRefused(p, off, n); err != nil {
		return nil, 0, err
	}
	abs, err := b.inHome(p)
	if err != nil {
		return nil, 0, err
	}
	dd := "exec dd bs=" + strconv.Itoa(kubeBlock) + " skip=" + strconv.FormatInt(off/kubeBlock, 10)
	if span := off%kubeBlock + n; span >= 0 && span < 1<<60 {
		dd += " count=" + strconv.FormatInt((span+kubeBlock-1)/kubeBlock, 10)
	}
	size, body, err := b.open(ctx, p, kubeOpen(abs, `echo "`+kubeFile+` $n"; if [ `+strconv.FormatInt(off, 10)+
		` -ge "$n" ]; then exit 0; fi; `+dd+" <&3 2> /dev/null\n"))
	switch {
	case err != nil:
		return nil, 0, err
	case size < 0:
		return io.NopCloser(strings.NewReader("")), 0, nil
	case off >= size:
		_ = body.Close()
		return io.NopCloser(strings.NewReader("")), size, nil
	}
	r, err := limited(body, off%kubeBlock, min(n, size-off))
	return r, size, err
}

// The words a write's script answers in.
const (
	kubeWritten = "crewlet-written"
	kubeStaged  = "crewlet-staged"
)

// kubeRegular is the script line that refuses to replace anything at $p but
// a regular file, saying what it is instead.
const kubeRegular = `if [ -L "$p" ] || { [ -e "$p" ] && [ ! -f "$p" ]; }; then ` + kubeKind +
	`; echo "` + kubeNotRegular + ` $k"; exit 0; fi` + "\n"

// staging is the script lines that stage stdin beside $p as $t, under the
// box's own file mode, removed on any exit until the script clears the trap.
func staging(abs, stage string) string {
	q := shellword.Quote
	return "p=" + q(abs) + "; t=" + q(stage) + "\nmkdir -p -- " + q(path.Dir(abs)) + " || exit 1\n" + kubeRegular +
		"umask 077\ntrap 'rm -f -- \"$t\"' EXIT\ncat > \"$t\" || exit 1\ns=$(wc -c < \"$t\") || exit 1; s=$((s + 0))\n"
}

// kubeStage is a fresh name to stage a write of abs under, beside it.
func kubeStage(abs string) (string, error) {
	var id [8]byte
	if _, err := rand.Read(id[:]); err != nil {
		return "", fmt.Errorf("sandbox: drawing a staged file's name: %w", err)
	}
	return path.Join(path.Dir(abs), ".crewlet-write-"+hex.EncodeToString(id[:])), nil
}

// WriteFile implements [Sandbox] in one exec: content staged beside the path,
// held to its length, and renamed over a regular file or nothing.
func (b *kubeBox) WriteFile(ctx context.Context, p string, content []byte) error {
	abs, err := b.inHome(p)
	if err != nil {
		return err
	}
	stage, err := kubeStage(abs)
	if err != nil {
		return err
	}
	script := staging(abs, stage) + `if [ "$s" -ne ` + strconv.Itoa(len(content)) + ` ]; then echo "short $s" >&2; ` +
		"exit 1; fi\n" + kubeRegular + `mv -f -- "$t" "$p" || exit 1` + "\necho " + kubeWritten + "\n"
	return b.write(ctx, p, script, bytes.NewReader(content))
}

// write runs a write's script with payload on stdin, answering its refusal
// of a file that is not regular, or its failure.
func (b *kubeBox) write(ctx context.Context, p, script string, payload io.Reader) error {
	var stdout, stderr capture
	code, err := b.run(ctx, b.script(script, ExecOptions{Cwd: DefaultHome}), payload, &stdout, &stderr)
	if err != nil {
		return fmt.Errorf("sandbox: kubernetes box %s could not write %s: %w", b.id, p, err)
	}
	said := lastLine(stdout.String())
	if word, kind, ok := strings.Cut(said, " "); ok && word == kubeNotRegular {
		named, known := kubeKinds[kind]
		if !known {
			named = "something other than a file"
		}
		return &NotRegularFileError{Path: p, Kind: named, Write: true}
	}
	if code != 0 || (said != kubeWritten && !strings.HasPrefix(said, kubeStaged+" ")) {
		return fmt.Errorf("sandbox: kubernetes box %s could not write %s (exit %d): %s", b.id, p, code,
			strings.TrimSpace(stderr.String()))
	}
	return nil
}

// WriteStream implements [Sandbox] in two execs: the first stages content
// and says its size; the second renames it into place only once content
// read to a clean end and the box staged every byte of it, and removes it
// otherwise, so a source that failed part way leaves the file as it was.
func (b *kubeBox) WriteStream(ctx context.Context, p string, content io.Reader) error {
	abs, err := b.inHome(p)
	if err != nil {
		return err
	}
	stage, err := kubeStage(abs)
	if err != nil {
		return err
	}
	source := &kubeCounted{held: &heldReader{r: readUnder(ctx, content)}}
	staged := b.write(ctx, p, staging(abs, stage)+"trap - EXIT\necho \""+kubeStaged+" $s\"\n", source)
	source.held.release()
	q := shellword.Quote
	unstage := func() {
		if _, err := b.control(context.WithoutCancel(ctx), "remove a staged write", "rm -f -- "+q(stage)); err != nil {
			log.WarnContext(ctx, "kubernetes_box_stage_not_removed", "sandbox_id", b.id, "error", err.Error())
		}
	}
	if failed := source.held.failed.Load(); failed != nil {
		unstage()
		return &contentUnread{err: *failed}
	}
	if staged != nil {
		unstage()
		return staged
	}
	n, ended := source.read()
	if !ended {
		unstage()
		return fmt.Errorf("sandbox: kubernetes box %s staged %s before its content ended", b.id, p)
	}
	script := "p=" + q(abs) + "; t=" + q(stage) + "\ntrap 'rm -f -- \"$t\"' EXIT\n" +
		`s=$(wc -c < "$t") || exit 1; if [ "$((s + 0))" -ne ` + strconv.FormatInt(n, 10) +
		` ]; then echo "short $s" >&2; exit 1; fi` + "\n" + kubeRegular + `mv -f -- "$t" "$p" || exit 1` +
		"\necho " + kubeWritten + "\n"
	return b.write(context.WithoutCancel(ctx), p, script, nil)
}

// kubeCounted counts what a write's content yields, and whether it ended.
type kubeCounted struct {
	held *heldReader
	mu   sync.Mutex
	n    int64
	eof  bool
}

func (c *kubeCounted) Read(p []byte) (int, error) {
	n, err := c.held.Read(p)
	c.mu.Lock()
	defer c.mu.Unlock()
	c.n += int64(n)
	c.eof = c.eof || errors.Is(err, io.EOF)
	return n, err
}

// read is how much the content yielded, and whether it ended.
func (c *kubeCounted) read() (int64, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.n, c.eof
}
