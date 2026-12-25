package sandbox

import (
	"context"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/shellword"
)

// HOW THE ENGINE DRIVES A KUBERNETES BOX (ADR-0192): every command is one
// exec of a frame ([framed]) in the box's container, through the API server's
// pods/exec. The frame is the only command text the exec's URL, and so the
// API server's audit log, ever carries: the script it runs comes on its stdin,
// before what a write puts in the box. A script never names a secret of the
// box's own environment either: that is the box's Secret, mounted as a file
// the script sources.

// kubeContainer is a box pod's one container.
const kubeContainer = "box"

// kubeEnvScript is where a box's environment, its Secret's env key, is
// mounted: a shell fragment each exec sources, never a dotenv file, so it is
// written in the shell's quoting (envfile's grammar refuses the quotes and
// newlines a value here may carry, for readers this file never has).
const kubeEnvScript = KubeBoxDir + "/" + kubeEnvKey

// kubeEnvKey is the box Secret's key holding the run's environment, as the
// lines [exports] writes.
const kubeEnvKey = "env"

// script is body as one exec runs it in the box: the box's environment
// sourced, opts.Env exported over it, in opts.Cwd (the workspace where it
// names none), made where it is missing. A working directory that cannot be
// made or entered exits 126, as a command that cannot run does.
func (b *kubeBox) script(body string, opts ExecOptions) (string, error) {
	cwd := opts.Cwd
	if cwd == "" {
		cwd = DefaultHome + "/" + WorkspaceSubdir
	}
	env, err := exports(opts.Env)
	if err != nil {
		return "", err
	}
	q := shellword.Quote
	return ". " + q(kubeEnvScript) + "\n" + env +
		"mkdir -p -- " + q(cwd) + " && cd -- " + q(cwd) + " || exit 126\n" + body, nil
}

// run execs script in the box, payload after it on stdin (none where nil), its
// output to stdout and stderr. An exec that did not run to its exit is the
// box's pod read again: a pod that ended is the box gone.
func (b *kubeBox) run(ctx context.Context, script string, payload io.Reader, stdout, stderr io.Writer) (int, error) {
	frame, stdin, err := framed(script, payload)
	if err != nil {
		return 0, err
	}
	said := &kubeFrameWatch{next: stderr}
	code, err := b.boxes.api.Exec(ctx, b.boxes.opts.Namespace, b.id, []string{"/bin/sh", "-c", frame}, stdin, stdout, said)
	switch {
	case err != nil:
		return 0, b.boxes.lost(ctx, b.id, err)
	case code == 125 && said.unread:
		return 0, Because(WhyProviderUnavailable, fmt.Errorf("sandbox: kubernetes box %s did not read its "+
			"command: its exec's stdin ended before the command did", b.id))
	}
	return code, nil
}

// kubeFrameWatch passes stderr on and notes the frame's [frameUnread].
type kubeFrameWatch struct {
	next   io.Writer
	head   []byte
	unread bool
}

func (w *kubeFrameWatch) Write(p []byte) (int, error) {
	if len(w.head) < len(frameUnread) {
		w.head = append(w.head, p[:min(len(p), len(frameUnread)-len(w.head))]...)
		w.unread = string(w.head) == frameUnread
	}
	return w.next.Write(p)
}

// Exec runs cmd to its end in the box, reading opts.Stdin, bounded by its
// timeout ([ControlTimeout] where it names none). A timeout stops the engine's wait
// alone, as a container box's does: it answers exit 124, and the command
// runs on in the box until its pod ends. A caller that cancelled is an error.
func (b *kubeBox) Exec(ctx context.Context, cmd string, opts ExecOptions) (ExecResult, error) {
	timeout := time.Duration(opts.TimeoutSec * float64(time.Second))
	if timeout <= 0 {
		timeout = ControlTimeout
	}
	bounded, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	// Its input follows the script's line on the exec's stdin, as a write's
	// content does, held so the exec's stream reads none of it once Exec has
	// returned ([heldReader]); none is /dev/null, never the frame's stdin.
	body, input, held := "exec /bin/sh -c "+shellword.Quote(cmd)+" </dev/null", io.Reader(nil), (*heldReader)(nil)
	if opts.Stdin != nil {
		held = &heldReader{r: opts.Stdin}
		defer held.release()
		body, input = "exec /bin/sh -c "+shellword.Quote(cmd), held
	}
	script, err := b.script(body, opts)
	if err != nil {
		return ExecResult{}, err
	}
	var stdout, stderr capture
	code, err := b.run(bounded, script, input, &stdout, &stderr)
	switch {
	case cancelledBy(ctx):
		return ExecResult{}, fmt.Errorf("sandbox: kubernetes box %s's command was stopped by its caller: %w",
			b.id, ctx.Err())
	case err != nil && bounded.Err() != nil:
		detail := fmt.Sprintf("timed out after %s", timeout)
		if said := strings.TrimSpace(stderr.String()); said != "" {
			detail += "\n" + said
		}
		return ExecResult{ExitCode: 124, Stdout: stdout.String(), Stderr: detail}, nil
	case err != nil:
		return ExecResult{}, err
	}
	// A source that failed is closed to the command as an end, which it cannot
	// tell from the input's own ([stdinUnread]).
	return ExecResult{ExitCode: code, Stdout: stdout.String(), Stderr: stderr.String()}, stdinUnread(held)
}

// control runs script for one of the box's own requests (a job's probe or
// kill, a pause), from the box's home, bounded by [ControlTimeout]; a
// non-zero exit is an error naming what.
func (b *kubeBox) control(ctx context.Context, what, script string) error {
	ctx, cancel := context.WithTimeout(ctx, ControlTimeout)
	defer cancel()
	var stderr capture
	code, err := b.runHome(ctx, script, nil, io.Discard, &stderr)
	if err != nil {
		return fmt.Errorf("sandbox: kubernetes box %s could not %s: %w", b.id, what, err)
	}
	if code != 0 {
		return fmt.Errorf("sandbox: kubernetes box %s could not %s (exit %d): %s", b.id, what,
			code, strings.TrimSpace(stderr.String()))
	}
	return nil
}
