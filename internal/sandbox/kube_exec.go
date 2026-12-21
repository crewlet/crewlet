package sandbox

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/shellword"
)

// HOW THE ENGINE DRIVES A KUBERNETES BOX (ADR-0192): every command is one
// exec of [kubeFrame] in the box's container, through the API server's
// pods/exec. The frame is the only command text the exec's URL, and so the
// API server's audit log, ever carries: the script it runs comes as the first
// line of its stdin, flattened ([kubeFlatten]), and the rest of stdin is what
// a write puts in the box. A script never names a secret either: the run's
// environment is the box's Secret, mounted as a file the script sources.

// kubeContainer is a box pod's one container.
const kubeContainer = "box"

// kubeFrameUnread is what the frame says on stderr where it read no script
// line, so its exit (125) is told from a command's own.
const kubeFrameUnread = "crewlet-frame-unread"

// kubeFrame reads the script line, unflattens it with printf's %b (the x keeps
// a trailing newline from the command substitution) and runs it.
var kubeFrame = []string{"/bin/sh", "-c",
	`IFS= read -r s || { echo ` + kubeFrameUnread + ` >&2; exit 125; }; s=$(printf '%bx' "$s"); eval "${s%x}"`}

// kubeFlatten is script on one line, as the frame's printf %b reads it back:
// each backslash doubled, each newline written \n. A NUL is refused: no shell
// word carries one.
func kubeFlatten(script string) (string, error) {
	if strings.IndexByte(script, 0) >= 0 {
		return "", errors.New("sandbox: a kubernetes box's command holds a NUL byte, which no shell runs")
	}
	return strings.NewReplacer(`\`, `\\`, "\n", `\n`).Replace(script), nil
}

// kubeEnvScript is where a box's environment, its Secret's env key, is
// mounted: a shell fragment each exec sources, never a dotenv file, so it is
// written in the shell's quoting (envfile's grammar refuses the quotes and
// newlines a value here may carry, for readers this file never has).
const kubeEnvScript = KubeBoxDir + "/" + kubeEnvKey

// kubeEnvKey is the box Secret's key holding the run's environment, as the
// export lines [kubeExports] writes.
const kubeEnvKey = "env"

// kubeExports is env as one `export NAME='value'` line each, sorted, so a
// sourced file or a script sets it exactly: a value is one quoted word,
// newlines included. A name no shell can export is dropped loudly, never
// mangled: an export of one would end the shell that ran it.
func kubeExports(box string, env map[string]string) string {
	var b strings.Builder
	for _, name := range slices.Sorted(maps.Keys(env)) {
		if !kubeEnvName(name) {
			log.Warn("kubernetes_box_env_var_unrepresentable", "sandbox_id", box, "var", kubeWord(name))
			continue
		}
		b.WriteString("export " + name + "=" + shellword.Quote(env[name]) + "\n")
	}
	return b.String()
}

// kubeEnvName reports a name a POSIX shell exports: a letter or '_', then
// letters, digits and '_'.
func kubeEnvName(name string) bool {
	if name == "" || (name[0] >= '0' && name[0] <= '9') {
		return false
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		if c != '_' && (c < 'a' || c > 'z') && (c < 'A' || c > 'Z') && (c < '0' || c > '9') {
			return false
		}
	}
	return true
}

// script is body as one exec runs it in the box: the box's environment
// sourced, opts.Env exported over it, in opts.Cwd (the workspace where it
// names none), made where it is missing. A working directory that cannot be
// made or entered exits 126, as a command that cannot run does.
func (b *kubeBox) script(body string, opts ExecOptions) string {
	cwd := opts.Cwd
	if cwd == "" {
		cwd = DefaultHome + "/" + WorkspaceSubdir
	}
	q := shellword.Quote
	return ". " + q(kubeEnvScript) + "\n" + kubeExports(b.id, opts.Env) +
		"mkdir -p -- " + q(cwd) + " && cd -- " + q(cwd) + " || exit 126\n" + body
}

// run execs script in the box, payload after its line on stdin (none where
// nil), its output to stdout and stderr. An exec that did not run to its exit
// is the box's pod read again: a pod that ended is the box gone.
func (b *kubeBox) run(ctx context.Context, script string, payload io.Reader, stdout, stderr io.Writer) (int, error) {
	line, err := kubeFlatten(script)
	if err != nil {
		return 0, err
	}
	stdin := io.Reader(strings.NewReader(line + "\n"))
	if payload != nil {
		stdin = io.MultiReader(stdin, payload)
	}
	said := &kubeFrameWatch{next: stderr}
	code, err := b.boxes.api.Exec(ctx, b.boxes.opts.Namespace, b.id, slices.Clone(kubeFrame), stdin, stdout, said)
	switch {
	case err != nil:
		return 0, b.boxes.lost(ctx, b.id, err)
	case code == 125 && said.unread:
		return 0, Because(WhyProviderUnavailable, fmt.Errorf("sandbox: kubernetes box %s did not read its "+
			"command: its exec's stdin ended before the command's line", b.id))
	}
	return code, nil
}

// kubeFrameWatch passes stderr on and notes the frame's [kubeFrameUnread].
type kubeFrameWatch struct {
	next   io.Writer
	head   []byte
	unread bool
}

func (w *kubeFrameWatch) Write(p []byte) (int, error) {
	if len(w.head) < len(kubeFrameUnread) {
		w.head = append(w.head, p[:min(len(p), len(kubeFrameUnread)-len(w.head))]...)
		w.unread = string(w.head) == kubeFrameUnread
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
	var stdout, stderr capture
	code, err := b.run(bounded, b.script(body, opts), input, &stdout, &stderr)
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
	code, err := b.run(ctx, b.script(script, ExecOptions{Cwd: DefaultHome}), nil, io.Discard, &stderr)
	if err != nil {
		return fmt.Errorf("sandbox: kubernetes box %s could not %s: %w", b.id, what, err)
	}
	if code != 0 {
		return fmt.Errorf("sandbox: kubernetes box %s could not %s (exit %d): %s", b.id, what,
			code, strings.TrimSpace(stderr.String()))
	}
	return nil
}
