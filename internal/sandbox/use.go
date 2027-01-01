package sandbox

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/crewlet/crewlet/internal/procfs"
	"github.com/crewlet/crewlet/internal/procgroup"
)

// BoxUse is one box on this node's machine, whose it is and what it uses.
type BoxUse struct {
	SandboxID string
	// TurnID is the turn whose run it is and Seat the agent id of that run's seat,
	// or Check the check attempt it is for.
	TurnID, Seat, Check string
	Placement           Placement
	// Kept is whether that run is over, and the box kept for its conversation's next.
	Kept bool
	// Made is when the box was made, which Use counts from. Use is nil where it
	// could not be told.
	Made time.Time
	Use  *procgroup.Use
	// Group is the control group of the box's container by its name, where this machine
	// shows it: every process of the box is in it. A direct box's processes are told by
	// [BoxMarkVar].
	Group string
}

// MachineUse is what this process uses of its machine, apart from the boxes there,
// and every box there that records what it was made for, through every cell m
// reaches, retired ones included. m is nil on a node that makes none.
//
// WHAT COULD NOT BE TOLD IS NIL and the rest stands, boxes themselves where a cell's
// could not be listed: the error names what ought to have been and was not, never
// what this platform keeps no count of.
//
// A KUBERNETES BOX IS NOT AMONG THEM: its pod is on a machine of the cluster's.
func MachineUse(ctx context.Context, m *Manager) (own *procgroup.Use, boxes []BoxUse, _ error) {
	return machineUse(ctx, m, boxTally)
}

// teller is what a [procgroup.Tally] tells.
type teller interface {
	Uses(ctx context.Context, values map[string]bool) (own procgroup.Use, by map[string]procgroup.Use, err error)
}

// machineUse is [MachineUse] with the direct boxes' processes as tally tells them.
func machineUse(ctx context.Context, m *Manager, tally teller) (own *procgroup.Use, boxes []BoxUse, _ error) {
	var failed []error
	cells := m.here()
	boxes = []BoxUse{}
	for _, l := range cells {
		records, err := l.recordedBoxes()
		if err != nil {
			failed, boxes = append(failed, err), nil
			break
		}
		for _, r := range records {
			made, err := madeAt(r.layout)
			// Both cells keep theirs under one root, and each lists them all; and one
			// may have gone since.
			if err != nil || slices.ContainsFunc(boxes, func(b BoxUse) bool { return b.SandboxID == r.layout.id }) {
				continue
			}
			if r.run.Build {
				continue // No run's or check's, to be told as whose.
			}
			boxes = append(boxes, BoxUse{SandboxID: r.layout.id, TurnID: r.run.TurnID, Seat: r.run.Seat,
				Check: r.run.Check, Placement: r.run.Placement, Kept: r.run.Kept, Made: made})
		}
	}
	direct, contained := map[string]bool{}, []string(nil)
	for _, b := range boxes {
		if b.Placement == Direct {
			direct[b.SandboxID] = true
		} else {
			contained = append(contained, b.SandboxID)
		}
	}
	told, err := containerUses(ctx, cells, contained)
	failed = append(failed, err)
	// LAST, since a runtime may take seconds, and a rate between two of these goes
	// by when they were answered.
	counting, cancel := context.WithTimeout(ctx, useWait)
	defer cancel()
	used, by, err := tally.Uses(counting, direct)
	switch {
	case err == nil:
		own = &used
	case !errors.Is(err, errors.ErrUnsupported):
		failed = append(failed, err)
	}
	for i, b := range boxes {
		boxes[i].Use, boxes[i].Group = told[b.SandboxID], groupOf(cells, b.SandboxID)
		if b.Placement == Direct && own != nil {
			boxes[i].Use = new(by[b.SandboxID])
		}
	}
	return own, boxes, errors.Join(failed...)
}

// groupOf is the name of the control group known for a box in one of cells, "" for none.
func groupOf(cells []*Local, id string) string {
	for _, l := range cells {
		if name := l.groups.name(id); name != "" {
			return name
		}
	}
	return ""
}

// here is every backend whose boxes are on this node's machine, those configured
// before those retired.
func (m *Manager) here() []*Local {
	if m == nil {
		return nil
	}
	var out []*Local
	for _, providers := range []map[Placement]Provider{m.providers, m.retired} {
		for _, placement := range slices.Sorted(maps.Keys(providers)) {
			if l, is := providers[placement].(*Local); is {
				out = append(out, l)
			}
		}
	}
	return out
}

// ---------------------------------------------------------------------
// what a container uses
// ---------------------------------------------------------------------

// useWait is how long the container runtime is given to say what every box uses, in
// all, and after it the count of the direct boxes' processes, which waits for a child
// that has ended to be counted: each a third of the pace a machine is read at, since
// one that does not answer holds up the rest of the reading.
const useWait = 5 * time.Second

// containersAsked is how many boxes are asked at once what they use.
const containersAsked = 4

// containerUses is what each of boxes uses, by its id, as the container runtimes
// of cells have it: nothing where none has a container of it, which is not made yet
// or is gone, and nil where that could not be told.
func containerUses(ctx context.Context, cells []*Local, boxes []string) (map[string]*procgroup.Use, error) {
	ctx, cancel := context.WithTimeout(ctx, useWait)
	defer cancel()
	told, asked := map[string]*procgroup.Use{}, false
	var failed []error
	for _, l := range cells {
		if l.opts.Placement == Container {
			asked = true
			failed = append(failed, l.containerUse(ctx, boxes, told))
		}
	}
	for _, id := range boxes {
		if _, has := told[id]; asked && !has {
			told[id] = &procgroup.Use{}
		}
	}
	return told, errors.Join(failed...)
}

// containerUse sets in told what each of boxes with no figure there uses: nothing
// for one whose container runs nothing, nil for one that could not say, and no
// entry for one this runtime has no container of.
//
// THE KERNEL COUNTS IT FOR THE CONTAINER'S CONTROL GROUP, and is read here where
// this machine shows that group. It does not where the runtime's containers are on
// another kernel (Docker Desktop's machine of its own) or beside this process's
// container: there the box is asked, by an exec that reads its own group.
func (l *Local) containerUse(ctx context.Context, boxes []string, told map[string]*procgroup.Use) error {
	l.groups.keep(boxes)
	var unread []string
	for _, id := range boxes {
		if told[id] != nil {
			continue
		}
		if u, shown := l.groups.use(id); shown {
			told[id] = &u
		} else {
			unread = append(unread, id)
		}
	}
	if len(unread) == 0 {
		return nil
	}
	found, err := l.containers(ctx, unread)
	if err != nil {
		for _, id := range unread {
			told[id] = nil
		}
		return err
	}
	var ask []*containerBox
	for _, id := range unread {
		c, there := found[id]
		if !there {
			continue
		}
		told[id] = nil
		if c.pid == 0 {
			told[id] = &procgroup.Use{}
		} else if u, shown := l.groups.find(id, c); shown {
			told[id] = &u
		} else if c.state == "running" { // One paused refuses an exec.
			ask = append(ask, &containerBox{layout: boxLayout{id: id}, cli: l.cli, container: l.containerName(id)})
		}
	}
	said, failed := make([]procgroup.Use, len(ask)), make([]error, len(ask))
	var asked errgroup.Group
	asked.SetLimit(containersAsked)
	for i, box := range ask {
		asked.Go(func() error {
			said[i], failed[i] = box.use(ctx)
			return nil
		})
	}
	_ = asked.Wait()
	for i, box := range ask {
		if failed[i] == nil {
			told[box.layout.id] = &said[i]
		}
	}
	return errors.Join(failed...)
}

// container is one container as its runtime inspects it. Its pid is its first
// process's, as the runtime's own machine numbers them, and 0 while it runs none.
type container struct {
	id    string
	pid   int
	state string
}

// containers is the container of each of boxes, by the box's id, those the runtime
// has none of left out: one call for them all.
func (l *Local) containers(ctx context.Context, boxes []string) (map[string]container, error) {
	args := []string{"container", "inspect", "--format", "{{.Name}} {{.Id}} {{.State.Pid}} {{.State.Status}}"}
	for _, id := range boxes {
		args = append(args, l.containerName(id))
	}
	res, err := runHost(ctx, l.cli.command(0, args...))
	if err != nil {
		return nil, fmt.Errorf("sandbox: asking %s for its containers: %w", path.Base(l.cli.binary()), err)
	}
	out := map[string]container{}
	for line := range strings.Lines(res.Stdout) {
		f := strings.Fields(line)
		if len(f) != 4 {
			continue
		}
		// Docker names a container by its path.
		id, ours := strings.CutPrefix(strings.TrimPrefix(f[0], "/"), ContainerPrefix)
		if pid, convErr := strconv.Atoi(f[2]); ours && convErr == nil {
			out[id] = container{id: f[1], pid: pid, state: f[3]}
		}
	}
	if len(out) == 0 && res.ExitCode != 0 {
		// None of them there, or no runtime: it fails for either, having said what
		// there is, and only its listing tells the two apart.
		_, err = (&containerBox{layout: boxLayout{id: boxes[0]}, cli: l.cli, container: l.containerName(boxes[0])}).state(ctx)
	}
	return out, err
}

// boxGroups is the control groups this machine shows of a runtime's containers, by
// box: the one that counts its CPU time and the one that counts its memory, which
// on v2 are one. The zero value knows of none yet.
type boxGroups struct {
	// root is a fixture tree in a test, and nil for this machine's own.
	root fs.FS

	mu sync.Mutex
	at map[string][2]procfs.Group
}

func (b *boxGroups) files() fs.FS {
	if b.root != nil {
		return b.root
	}
	return os.DirFS("/")
}

// keep forgets every box but these.
func (b *boxGroups) keep(boxes []string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	maps.DeleteFunc(b.at, func(id string, _ [2]procfs.Group) bool { return !slices.Contains(boxes, id) })
}

// use is what the groups known for a box say it uses, false where none is, or its
// container has gone from them.
func (b *boxGroups) use(id string) (procgroup.Use, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	at, known := b.at[id]
	if !known {
		return procgroup.Use{}, false
	}
	if u, told := useOf(b.files(), at[0], at[1]); told {
		return u, true
	}
	delete(b.at, id)
	return procgroup.Use{}, false
}

// name is the group known for a box, the one that counts its CPU time, and "" for none.
func (b *boxGroups) name(id string) string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.at[id][0].Name
}

// find is [boxGroups.use] for a box whose container is c, found by its first
// process: the group of it, or above it, that carries the container's own id, since
// that pid is another process's where the runtime's machine is not this one.
func (b *boxGroups) find(id string, c container) (procgroup.Use, bool) {
	var ofCPU, ofMemory []procfs.Group
	for controller, to := range map[string]*[]procfs.Group{procfs.CPUAcct: &ofCPU, procfs.Memory: &ofMemory} {
		groups, err := procfs.GroupsOf(b.files(), c.pid, controller)
		if err != nil {
			return procgroup.Use{}, false
		}
		*to = slices.DeleteFunc(groups, func(g procfs.Group) bool { return !strings.Contains(path.Base(g.Name), c.id) })
	}
	for _, cpu := range ofCPU {
		for _, memory := range ofMemory {
			if u, told := useOf(b.files(), cpu, memory); told {
				b.mu.Lock()
				defer b.mu.Unlock()
				if b.at == nil {
					b.at = map[string][2]procfs.Group{}
				}
				b.at[id] = [2]procfs.Group{cpu, memory}
				return u, true
			}
		}
	}
	return procgroup.Use{}, false
}

// useOf is what cpu and memory say was used in them, false unless both say.
func useOf(root fs.FS, cpu, memory procfs.Group) (procgroup.Use, bool) {
	had, counted, err := cpu.CPUTime(root)
	if err != nil || !counted {
		return procgroup.Use{}, false
	}
	held, counted, err := memory.Held(root)
	return procgroup.Use{CPU: had, Memory: held}, err == nil && counted
}

// groupFiles is where a container sees its own control group, on v2 and on v1.
const groupFiles = "/sys/fs/cgroup"

// sayGroup prints the files of a container's own control group that say what it
// uses, each after its path: v2's, then v1's.
const sayGroup = `cd ` + groupFiles + ` || exit
for f in cpu.stat memory.current cpuacct/cpuacct.usage memory/memory.usage_in_bytes memory.stat memory/memory.stat; do
	[ ! -f "$f" ] || { echo "=$f" && cat "$f"; } || exit
done`

// use is what the box uses as its own processes read it.
func (b *containerBox) use(ctx context.Context) (procgroup.Use, error) {
	res, err := b.Exec(ctx, sayGroup, ExecOptions{Cwd: "/"})
	if err == nil && res.ExitCode != 0 {
		err = fmt.Errorf("exit %d: %s", res.ExitCode, strings.TrimSpace(res.Stderr))
	}
	if err != nil {
		return procgroup.Use{}, fmt.Errorf("sandbox: asking container %s what it uses: %w", b.container, err)
	}
	said := printed{}
	name := ""
	for line := range strings.Lines(res.Stdout) {
		if file, is := strings.CutPrefix(line, "="); is {
			name = strings.TrimPrefix(path.Join(groupFiles, strings.TrimSpace(file)), "/")
			continue
		}
		said[name] += line
	}
	v2 := procfs.Group{Dir: groupFiles, V2: true}
	if u, told := useOf(said, v2, v2); told {
		return u, nil
	}
	v1 := func(controller string) procfs.Group { return procfs.Group{Dir: path.Join(groupFiles, controller)} }
	if u, told := useOf(said, v1(procfs.CPUAcct), v1(procfs.Memory)); told {
		return u, nil
	}
	return procgroup.Use{}, fmt.Errorf("sandbox: container %s sees no control group of its own that says what it uses",
		b.container)
}

// printed is files by their names, as one command printed them.
type printed map[string]string

func (p printed) ReadFile(name string) ([]byte, error) {
	text, there := p[name]
	if !there {
		return nil, &fs.PathError{Op: "read", Path: name, Err: fs.ErrNotExist}
	}
	return []byte(text), nil
}

// Open is no way to read them: [fs.ReadFile] goes by ReadFile.
func (p printed) Open(name string) (fs.File, error) {
	return nil, &fs.PathError{Op: "open", Path: name, Err: fs.ErrInvalid}
}
