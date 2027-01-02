package harness

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/crewlet/crewlet/internal/providers/llm"
	"github.com/crewlet/crewlet/internal/providers/llm/harness/boxrun"
	"github.com/crewlet/crewlet/internal/providers/llm/harness/childrun"
	"github.com/crewlet/crewlet/internal/providers/llm/harness/harnessprofile"
	"github.com/crewlet/crewlet/internal/providers/llm/harness/webgate"
)

// Box is where a run with the harness's own tools goes ([Provider.Boxed]): a box closed
// to everything, for that run alone and gone with it.
type Box struct {
	// Open is a box that has what needs names, found closed.
	Open func(ctx context.Context, needs BoxNeeds) (OpenBox, error)
	// Files is the directory that the run works in.
	Files BoxFiles
}

// BoxNeeds is what a box has to have for the runs of an entry. IT IS THE SAME FOR EACH OF
// THEM, so a box can be there before its run is.
type BoxNeeds struct {
	// Dirs are the directories that a run may write, each empty as the box begins.
	Dirs []string
	// Apart is where the entry's calls go, and the proxies on their way, each host:port. A
	// run reaches them through this machine alone, so none of them may answer in its box.
	Apart []string
}

// OpenBox is a box that has been given no run yet, as a [boxrun.Box] is.
type OpenBox interface {
	Run(ctx context.Context, job boxrun.Job) (*boxrun.Outcome, error)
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
	if box.Open == nil || !filepath.IsAbs(box.Files.Dir) || box.Files.Bytes <= 0 ||
		box.Files.Laid == nil || box.Files.Left == nil {
		return nil, errors.New("the box it would run in is not whole")
	}
	return p.boxed(box)
}

// BoxNeeds is what a box has to have for p's runs that work on files at dir, for whoever
// makes one ahead of them. An error is [Provider.Boxed]'s.
func (p *Provider) BoxNeeds(dir string) (BoxNeeds, error) {
	b, err := p.boxed(Box{Files: BoxFiles{Dir: dir}})
	if err != nil {
		return BoxNeeds{}, err
	}
	return b.boxNeeds, nil
}

func (p *Provider) boxed(box Box) (*Provider, error) {
	profile, ok := p.profile.BoxedRun()
	if !ok {
		return nil, fmt.Errorf("the %s harness %s", p.harness, p.profile.BoxedProblem())
	}
	homes := p.ws.boxRoot(p.boxEntry())
	if within(homes, box.Files.Dir) || within(box.Files.Dir, homes) {
		return nil, fmt.Errorf("a box has the files that a run works on at %s, and the state_dir of providers.llm.%s puts "+
			"the runs' homes at %s: neither can be inside the other", box.Files.Dir, p.key, homes)
	}
	if builtin, known := harnessprofile.Builtin(p.harness); known {
		// THE BOX'S OWN PROGRAM: an entry's `binary` is a file of this machine's.
		profile.Binary = builtin.Binary
	}
	b := p.over(profile, p.slots)
	b.box, b.boxNeeds = &box, BoxNeeds{Dirs: []string{homes, box.Files.Dir}}
	env := childEnv(b.profile, &Checkout{boxed: true}, b.callEnv(), b.auth)
	reach, _ := b.reach(env, nil)
	switch {
	case b.profile.SignsAsMachine(env, b.model) && !namesAnyFile(env):
		return nil, fmt.Errorf("providers.llm.%s signs in as the machine that it runs on, which a closed box does not reach", p.key)
	case len(reach.Addresses)+len(reach.Hosts) == 0:
		return nil, fmt.Errorf("nothing says which address the calls of providers.llm.%s go to, and a closed box lets out no others", p.key)
	}
	b.boxNeeds.Apart = apart(reach)
	return b, nil
}

// apart is [BoxNeeds.Apart] of calls that go where reach says. A name that stands for many,
// with a "*" in it, is no address.
func apart(reach webgate.Config) []string {
	var out []string
	for _, host := range reach.Hosts {
		if !strings.Contains(host, "*") {
			out = append(out, net.JoinHostPort(host, "443"))
		}
	}
	out = append(out, reach.Addresses...)
	way := wayOut(reach.Env)
	for _, address := range slices.Clone(out) {
		out = append(out, webgate.Proxies(way, address)...)
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// checkOut is the place that a call runs from: its seat's home, its key home, or a
// home for a box.
func (p *Provider) checkOut(ctx context.Context, seat, callID string) (*Checkout, error) {
	switch {
	case p.box != nil:
		return p.ws.AcquireForBox(ctx, p.boxEntry(), callID, p)
	case p.signsInWithKey():
		return p.ws.AcquireForKey(ctx, seat, p.key, callID, p)
	}
	return p.ws.Acquire(ctx, seat, callID, p)
}

// boxEntry is whose homes p's runs in boxes have ([Workspace.AcquireForBox]): the entry's
// own where a key signs it in, and "" where the shared login does.
func (p *Provider) boxEntry() string {
	if p.signsInWithKey() {
		return p.key
	}
	return ""
}

// boxedRun is one run in a box, put together as its call is and run where the call would
// have started the harness on this machine.
type boxedRun struct {
	box      *Box
	needs    BoxNeeds
	checkout *Checkout
	handed   *handed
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
	b := &boxedRun{box: p.box, needs: p.boxNeeds, checkout: checkout, handed: &handed{}, gate: gate.gate.Addr()}
	if !checkout.keyed {
		b.logins = p.profile.CredentialPaths
	}
	if err := b.bring(env); err != nil {
		return nil, err
	}
	b.handed.add(credentialsOf(&p.profile, env)...)
	b.handed.add(p.EnvReferences(env)...)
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
	box, err := b.box.Open(ctx, b.needs)
	if err != nil {
		return nil, err
	}
	out, err := box.Run(ctx, job)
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
	files := b.box.Files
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
