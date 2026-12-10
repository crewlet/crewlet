package sandbox

import (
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
	"sync/atomic"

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
	err := b.control(ctx, "pause its job", kubePause)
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
		"umask 077\ntrap 'rm -f -- \"$t\"' EXIT\ncat > \"$t\" || exit 1\n" + kubeStagedSize + "\n"
}

// kubeStagedSize sets s to the size of the staged $t, its digits alone (a
// wc may pad them). A write compares it with what it sent AS TEXT
// ([kubeSizeIs]), never as a number: a box's sh may be mksh, whose integers
// wrap at 2³¹, so a staged file of 4 GiB and ten bytes would read as ten.
const kubeStagedSize = `s=$(wc -c < "$t") || exit 1; s=${s##*[!0-9]}`

// kubeSizeIs is the shell test that the staged size s is n bytes.
func kubeSizeIs(n int64) string { return `[ "$s" = ` + strconv.FormatInt(n, 10) + ` ]` }

// kubeWriting is WriteFile's script: content of n bytes staged beside abs as
// stage, held to its length and renamed over a regular file or nothing.
func kubeWriting(abs, stage string, n int64) string {
	return staging(abs, stage) + `if ! ` + kubeSizeIs(n) + `; then echo "short $s" >&2; exit 1; fi` + "\n" +
		kubeRegular + `mv -f -- "$t" "$p" || exit 1` + "\necho " + kubeWritten + "\n"
}

// kubeLanding is WriteStream's second script: the staged file, n bytes as
// the engine sent it, renamed over a regular file or nothing.
func kubeLanding(abs, stage string, n int64) string {
	q := shellword.Quote
	return "p=" + q(abs) + "; t=" + q(stage) + "\ntrap 'rm -f -- \"$t\"' EXIT\n" + kubeStagedSize + "; if ! " +
		kubeSizeIs(n) + `; then echo "short $s" >&2; exit 1; fi` + "\n" + kubeRegular +
		`mv -f -- "$t" "$p" || exit 1` + "\necho " + kubeWritten + "\n"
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
	return b.write(ctx, p, kubeWriting(abs, stage, int64(len(content))), bytes.NewReader(content))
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
		if err := b.control(context.WithoutCancel(ctx), "remove a staged write", "rm -f -- "+q(stage)); err != nil {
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
	return b.write(context.WithoutCancel(ctx), p, kubeLanding(abs, stage, n), nil)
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

// heldReader reads its source only until released, and never closes it: an
// exec's stream may go on reading its stdin after the write returns. failed
// keeps the source's own error, so a write whose content failed is never
// blamed on the box ([kubeBox.WriteStream]).
type heldReader struct {
	mu       sync.Mutex
	r        io.Reader
	released bool
	failed   atomic.Pointer[error]
}

func (h *heldReader) Read(p []byte) (int, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.released {
		return 0, errors.New("sandbox: the write already returned")
	}
	n, err := h.r.Read(p)
	if err != nil && !errors.Is(err, io.EOF) {
		h.failed.CompareAndSwap(nil, &err)
	}
	return n, err
}

func (h *heldReader) release() {
	h.mu.Lock()
	h.released = true
	h.mu.Unlock()
}

// errContentUnread is a write whose own content failed to read: the engine's
// failure, which no wait on the box clears.
var errContentUnread = errors.New("sandbox: the content to write could not be read")

// contentUnread is [errContentUnread], wrapping the source's own error so a
// caller still finds it (its cancel among them); its text is the engine's
// closed words alone.
type contentUnread struct{ err error }

func (e *contentUnread) Error() string   { return errContentUnread.Error() }
func (e *contentUnread) Unwrap() []error { return []error{errContentUnread, e.err} }
