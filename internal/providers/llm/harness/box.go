package harness

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/crewlet/crewlet/internal/providers/llm"
	"github.com/crewlet/crewlet/internal/providers/llm/harness/boxrun"
	"github.com/crewlet/crewlet/internal/providers/llm/harness/childrun"
	"github.com/crewlet/crewlet/internal/providers/llm/harness/harnessprofile"
)

// Box is where a run with the harness's own tools goes ([Provider.Boxed]): a box closed
// to everything, made for that run and gone with it.
type Box struct {
	// Start runs argv in a new box as a [boxrun.Exec] does, each of dirs an empty
	// directory there that the run may write.
	Start func(ctx context.Context, dirs, argv []string, stdin io.Reader, stdout, stderr io.Writer) error
	// Helper is the engine's program at the box's end.
	Helper boxrun.Helper
	// Files is the directory that the run works in.
	Files BoxFiles
}

// BoxFiles is the one directory that outlives a box, as an archive that only a box
// opens: the next run's is given what the last one's left.
type BoxFiles struct {
	// Dir is where it stands in the box.
	Dir string
	// Bytes is the most of it that is kept.
	Bytes int64
	// Laid is what a run begins with, nil for nothing.
	Laid func() []byte
	// Left is told what a run left there, nil for nothing, or why that is lost. A run
	// that never started tells nothing: what it was to begin with is still what there is.
	Left func(archive []byte, lost string)
	// Puts is where a run is given a file while it goes on, nil for nowhere.
	Puts *boxrun.Puts
}

// boxCarried bounds what a box is given of its call's home and directory: a login, some
// settings and the call's words, a few hundred KiB with a long conversation.
const boxCarried = 32 << 20

// relaySocket is where the engine's tools answer in a box.
const relaySocket = "/tmp/crewlet-tools.sock"

// NoBoxError is a run in a box of which nothing ran, for Cause: the box was not made, or
// did not start the harness. IT SAYS NOTHING OF THE ENTRY, whose runs on this machine are
// what they were, so it is never taken for [llm.ErrNotRunnable].
type NoBoxError struct{ Cause error }

func (e *NoBoxError) Error() string { return "no box ran the model's harness: " + e.Cause.Error() }
func (e *NoBoxError) Unwrap() error { return e.Cause }

// Boxed is p with its runs made in box, where the harness has tools of its own
// ([harnessprofile.Boxed]): the same entry, with its login, its sit-outs and its slots.
// An error is why p has no such run, in words for whoever set the entry up.
//
// THE ONE PLACE THAT GIVES A RUN THOSE TOOLS GIVES IT THE BOX, so none with them is ever
// made on this machine.
func (p *Provider) Boxed(box Box) (*Provider, error) {
	profile, ok := p.profile.BoxedRun()
	if !ok {
		return nil, fmt.Errorf("the %s harness %s", p.harness, p.profile.BoxedProblem())
	}
	if box.Start == nil || box.Helper == nil || !filepath.IsAbs(box.Files.Dir) || box.Files.Bytes <= 0 ||
		box.Files.Laid == nil || box.Files.Left == nil {
		return nil, errors.New("the box it would run in is not whole")
	}
	if builtin, known := harnessprofile.Builtin(p.harness); known {
		// THE BOX'S OWN PROGRAM: an entry's `binary` is a file of this machine's.
		profile.Binary = builtin.Binary
	}
	b := p.over(profile, p.slots)
	b.box = &box
	env := childEnv(b.profile, &Checkout{boxed: true}, b.callEnv(), b.auth)
	reach, _ := b.reach(env, nil)
	switch {
	case b.profile.SignsAsMachine(env, b.model) && !namesAnyFile(env):
		return nil, fmt.Errorf("providers.llm.%s signs in as the machine that it runs on, which a closed box does not reach", p.key)
	case len(reach.Addresses)+len(reach.Hosts) == 0:
		return nil, fmt.Errorf("nothing says which address the calls of providers.llm.%s go to, and a closed box lets out no others", p.key)
	}
	return b, nil
}

// checkOut is the place that a call runs from: its seat's home, its key home, or a
// home for a box.
func (p *Provider) checkOut(ctx context.Context, seat, callID string) (*Checkout, error) {
	keyed := p.signsInWithKey()
	switch {
	case p.box != nil && keyed:
		return p.ws.AcquireForBox(ctx, p.key, callID, p)
	case p.box != nil:
		return p.ws.AcquireForBox(ctx, "", callID, p)
	case keyed:
		return p.ws.AcquireForKey(ctx, seat, p.key, callID, p)
	}
	return p.ws.Acquire(ctx, seat, callID, p)
}

// boxedRun is one run in a box, put together as its call is and run where the call would
// have started the harness on this machine.
type boxedRun struct {
	box      *Box
	checkout *Checkout
	handed   *handed
	hooks    *runHooks
	// prose is the run's words on their way to whoever watches, nil for nobody.
	prose *liveProse

	// logins are the login files that come back as the harness renews them, relative
	// to the home, and renewed is told of one that has.
	logins  []string
	renewed func()

	// gate is where the run's proxy listens, socket where the engine's tools answer on
	// this machine, and record the file that the harness keeps of its run, a pattern,
	// "" where it prints that.
	gate, socket, record string
}

// inBox is the run of checkout in p's box behind gate. env, its environment, is made one
// for the box: what it names of this machine's files goes there with it.
func (p *Provider) inBox(checkout *Checkout, gate callGate, env map[string]string) (*boxedRun, error) {
	b := &boxedRun{box: p.box, checkout: checkout, handed: &handed{}, hooks: p.hooks, gate: gate.gate.Addr()}
	if !checkout.keyed {
		b.logins = p.profile.CredentialPaths
	}
	if err := b.bring(env); err != nil {
		return nil, err
	}
	b.handed.add(credentialsOf(&p.profile, env)...)
	b.learnLogins()
	return b, nil
}

// relay is how the harness in the box reaches the engine's tools, which on this machine
// served would, its socket the last of its arguments (toolsession's Command).
func (b *boxedRun) relay(served llm.Served) (command string, args []string) {
	if n := len(served.Args); n > 0 {
		b.socket = served.Args[n-1]
	}
	return boxrun.Program, []string{"-adapter", "mcp-relay", "-socket", relaySocket}
}

// run is [childrun.Run] in the run's box.
func (b *boxedRun) run(ctx context.Context, spec childrun.Spec) (*childrun.Result, error) {
	job, err := b.job(spec)
	if err != nil {
		return nil, err
	}
	dirs, inBox := []string{b.checkout.dir(), b.box.Files.Dir}, boxrun.Run
	if b.hooks != nil && b.hooks.boxed != nil {
		inBox = b.hooks.boxed
	}
	out, err := inBox(ctx, func(ctx context.Context, argv []string, stdin io.Reader, stdout, stderr io.Writer) error {
		return b.box.Start(ctx, dirs, argv, stdin, stdout, stderr)
	}, b.box.Helper, job)
	if err != nil {
		return nil, err
	}
	b.box.Files.Left(out.Kept, out.Unkept)
	out.Stdout, out.Stderr = b.handed.withheld(out.Stdout), b.handed.withheld(out.Stderr)
	return &out.Result, nil
}

// job is spec as a box runs it: at the paths that it has here, which its arguments, its
// variables and its files name.
func (b *boxedRun) job(spec childrun.Spec) (boxrun.Job, error) {
	own, files := b.checkout.dir(), b.box.Files
	if within(own, files.Dir) || within(files.Dir, own) {
		return boxrun.Job{}, fmt.Errorf("a box has the files that a run works on at %s, and this entry's state_dir puts the "+
			"run's home at %s: neither can be inside the other", files.Dir, own)
	}
	// NOT THIS PROCESS'S, nor this disk's: the box's end has seams and memory of its own.
	spec.Hooks, spec.Janitor, spec.OutDir, spec.Setting = nil, nil, "", ""
	spec.Out.OnLine, spec.Err.OnLine = b.handed.lines(spec.Out.OnLine), b.handed.lines(spec.Err.OnLine)
	job := boxrun.Job{
		Child: spec, Dirs: []string{b.checkout.Cache}, Keep: files.Dir, KeepBytes: files.Bytes, Puts: files.Puts,
		Forward: []boxrun.Forward{
			{At: boxrun.Address{Network: "tcp", Address: b.gate}, To: boxrun.Address{Network: "tcp", Address: b.gate}},
			{At: boxrun.Address{Network: "unix", Address: relaySocket}, To: boxrun.Address{Network: "unix", Address: b.socket}},
		},
	}
	for _, dir := range []string{b.checkout.Home, b.checkout.Work} {
		packed, err := boxrun.Pack(dir, boxCarried)
		if err != nil {
			return boxrun.Job{}, fmt.Errorf("packing %s for the box: %w", dir, err)
		}
		job.Trees = append(job.Trees, boxrun.Tree{Dir: dir, Archive: packed})
	}
	if laid := files.Laid(); laid != nil {
		job.Trees = append(job.Trees, boxrun.Tree{Dir: files.Dir, Archive: laid})
	}
	copyOut := func(c boxrun.Copy) error {
		c.To = filepath.Dir(c.At)
		job.Copies = append(job.Copies, c)
		return os.MkdirAll(c.To, 0o700)
	}
	for _, rel := range b.logins {
		at, err := harnessprofile.UnderRoot(b.checkout.Home, rel)
		if err == nil {
			err = copyOut(boxrun.Copy{At: at, Changed: b.loginReturned})
		}
		if err != nil {
			return boxrun.Job{}, fmt.Errorf("making room for the login that the box may renew: %w", err)
		}
	}
	if b.record != "" {
		if err := copyOut(boxrun.Copy{At: b.record, Grows: true}); err != nil {
			return boxrun.Job{}, fmt.Errorf("making room for the harness's record of the run: %w", err)
		}
	}
	return job, nil
}

// loginReturned is told that a login file came back out of the box.
func (b *boxedRun) loginReturned() {
	b.learnLogins()
	if b.renewed != nil {
		b.renewed()
	}
}

// learnLogins has what the login files of the home hold taken out of the run's words. One
// that cannot be read signs nobody in, which the harness says itself.
func (b *boxedRun) learnLogins() {
	for _, login := range loginTexts(&harnessprofile.Profile{CredentialPaths: b.logins}, b.checkout.Home) {
		b.handed.add(login.text)
	}
}

// within reports whether at is dir or lies below it.
func within(dir, at string) bool {
	rel, err := filepath.Rel(dir, at)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}
