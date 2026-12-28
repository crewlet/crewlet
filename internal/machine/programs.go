package machine

import (
	"cmp"
	"context"
	"fmt"
	"math"
	"os"
	"os/user"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/crewlet/crewlet/internal/procgroup"
)

// Programs is what runs on this node's machine and how much of it each program takes, watched for a moment.
type Programs struct {
	At time.Time `json:"at"`
	// Seconds is how long was watched, until At. CPU, Memory and Pressure are the machine's own figures of that time,
	// as a [Reading] has them.
	Seconds  float64   `json:"seconds"`
	CPU      *CPU      `json:"cpu,omitempty"`
	Memory   *Memory   `json:"memory,omitempty"`
	Pressure *Pressure `json:"pressure,omitempty"`

	// Programs are those that took most of the machine, by whichever is the larger share, of its processors or of
	// its memory. Rest is all others together.
	Programs []Program `json:"programs"`
	Rest     *Rest     `json:"rest,omitempty"`

	// Unseen is what of the machine this answer can't say.
	Unseen []Unseen `json:"unseen,omitempty"`
}

// Program is every process of one name that is one owner's, and what they take together. A figure that wasn't measured
// is absent.
type Program struct {
	// Name is the kernel's for it, some fifteen bytes that a process may set itself. NEVER THE COMMAND IT WAS STARTED
	// WITH, whose arguments can hold a secret.
	Name string `json:"name" untrusted:"name"`
	Of   Owner  `json:"of"`
	// Box is the box they run in, and Agent, TurnID and Check whose that is ([Box]): none for one that this node
	// has no record of. User is who another program runs as.
	Box    string `json:"box,omitempty"`
	Agent  string `json:"agent,omitempty"`
	TurnID string `json:"turn_id,omitempty"`
	Check  string `json:"check,omitempty"`
	User   string `json:"user,omitempty"`

	// Count is how many there are, and Since when the oldest of them began.
	Count int       `json:"count"`
	Since time.Time `json:"since"`
	Share
	// Swapped is what of their memory is on a disk instead, and Stuck how many of their threads waited for a disk.
	Swapped *int64 `json:"swapped_bytes,omitempty"`
	Stuck   *int   `json:"waiting_for_disk,omitempty"`
	// Read and Written are bytes a second, off the machine's disks and to them.
	Read    *int64 `json:"read_bytes_per_second,omitempty"`
	Written *int64 `json:"written_bytes_per_second,omitempty"`
}

// Rest is what the programs that aren't listed take together: how many they are, and their processes.
type Rest struct {
	Programs int `json:"programs"`
	Count    int `json:"count"`
	Share
}

// Owner is whose a program is.
type Owner string

// Whose a program can be.
const (
	// OfEngine is the node's own: its engine, what that started outside any box, and `crewlet run` above it.
	OfEngine Owner = "engine"
	// OfBox is one that runs in a box, for an agent's turn or a check.
	OfBox Owner = "box"
	// OfKernel is a thread of the kernel's, and OfOther any other program.
	OfKernel Owner = "kernel"
	OfOther  Owner = "other"
)

// Owners are all of them.
var Owners = []Owner{OfEngine, OfBox, OfKernel, OfOther}

// Valid reports whether o is an owner this build names.
func (o Owner) Valid() bool { return slices.Contains(Owners, o) }

// Unseen is something that [Programs] can't say.
type Unseen string

// What it can't say.
const (
	// UnseenOtherUsers is other users' programs, which the system hides from this one's: /proc mounted with hidepid,
	// or macOS.
	UnseenOtherUsers Unseen = "other_users"
	// UnseenOutside is what runs outside the container that the node runs in, its boxes there among it.
	UnseenOutside Unseen = "outside_this_container"
	// UnseenBoxes is what runs in the containers of this node's boxes: this machine doesn't show it, as where they are
	// on a machine of their own, or it is listed as another's, since nothing says which containers those are.
	UnseenBoxes Unseen = "boxes"
)

// EveryUnseen is all that it may be unable to say.
var EveryUnseen = []Unseen{UnseenOtherUsers, UnseenOutside, UnseenBoxes}

// Valid reports whether u is one this build names.
func (u Unseen) Valid() bool { return slices.Contains(EveryUnseen, u) }

// watchedFor is how long the programs are watched. A process's time is counted in hundredths of a second, so what one
// takes is told to half a percent of a processor, and whoever asked waits no longer than for a page.
const watchedFor = 2 * time.Second

// programsListed is how many programs an answer lists: of the hundred and more that a machine runs, those that take any
// of it are a handful, and what else is slow is a few lines further down.
const programsListed = 25

// ReadPrograms watches what runs on this machine. mark is the variable that a direct box's processes are started with,
// and uses tells the boxes here as it does a [Meter]: asked meanwhile, and nil where nothing knows of any.
func ReadPrograms(ctx context.Context, mark string, uses func(context.Context) (Counted, error)) (Programs, error) {
	return (&watcher{self: os.Getpid(), look: newLook(), spent: procgroup.AllSpent, all: procgroup.All,
		hides: procgroup.Hides, login: loginOf}).watch(ctx, mark, uses)
}

// loginOf is the name of the user whose id is uid, or the id where the machine has no name for it.
func loginOf(uid string) string {
	u, err := user.LookupId(uid)
	if err != nil {
		return uid
	}
	return u.Username
}

// watcher is what [ReadPrograms] reads: the system's, or a test's.
type watcher struct {
	self  int
	look  func([]Dir) (look, error)
	spent func(context.Context) ([]procgroup.Spent, error)
	all   func(context.Context, string) ([]procgroup.Seen, error)
	hides func() (procgroup.Unshown, error)
	login func(uid string) string
}

func (w *watcher) watch(ctx context.Context, mark string, uses func(context.Context) (Counted, error)) (Programs, error) {
	hidden, err := w.hides()
	if err != nil {
		return Programs{}, err
	}
	// The machine's own figures of the same time are a meter's. What it can't read is absent here, and is said where the
	// node's own meter can't (engine.readMachine), as what uses couldn't tell is.
	meter := &Meter{dirs: func() []Dir { return nil }, now: time.Now, look: w.look,
		uses: func(context.Context) (Counted, error) { return Counted{}, nil }}
	_, _, _ = meter.Read(ctx)
	began := time.Now()
	before, err := w.spent(ctx)
	if err != nil {
		return Programs{}, err
	}
	over := time.NewTimer(watchedFor)
	defer over.Stop()
	var known Counted
	if uses != nil {
		known, _ = uses(ctx)
	}
	select {
	case <-over.C:
	case <-ctx.Done():
		return Programs{}, fmt.Errorf("machine: watching what runs here: %w", ctx.Err())
	}
	after, err := w.all(ctx, mark)
	if err != nil {
		return Programs{}, err
	}
	reading, _, _ := meter.Read(ctx)
	out := Programs{At: reading.At, Seconds: round(time.Since(began).Seconds(), 10), CPU: reading.CPU,
		Memory: reading.Memory, Pressure: reading.Pressure}
	for unseen, is := range map[Unseen]bool{UnseenOtherUsers: hidden.OtherUsers, UnseenOutside: hidden.Outside,
		UnseenBoxes: known.Boxes == nil || slices.ContainsFunc(known.Boxes, CountedBox.unseen)} {
		if is {
			out.Unseen = append(out.Unseen, unseen)
		}
	}
	slices.Sort(out.Unseen)
	out.list(w.grouped(ownersOf(w.self, after, known.Boxes), ratesOf(before, after, began), after))
	return out, nil
}

// unseen is whether programs run in b that can't be told to: in a container of which nothing says how its processes are
// known here.
func (b CountedBox) unseen() bool {
	return b.Contained && b.Group == "" && (b.Use == nil || *b.Use != (procgroup.Use{}))
}

// list sets the programs that took most, and the rest together.
func (p *Programs) list(all []Program) {
	cores, memory := math.Inf(1), math.Inf(1) // Nothing is a share of what the machine doesn't say it has.
	if p.CPU != nil {
		cores = p.CPU.Cores
	}
	if p.Memory != nil {
		memory = float64(p.Memory.Total)
	}
	took := func(a Program) float64 { return max(or0(a.Cores)/cores, float64(or0(a.Memory))/memory) }
	slices.SortFunc(all, func(a, b Program) int {
		return cmp.Or(cmp.Compare(took(b), took(a)), cmp.Compare(b.Count, a.Count), cmp.Compare(a.Name, b.Name),
			cmp.Compare(a.Box, b.Box), cmp.Compare(a.User, b.User))
	})
	listed := min(len(all), programsListed)
	p.Programs = all[:listed:listed]
	if listed == len(all) {
		return
	}
	p.Rest = &Rest{Programs: len(all) - listed, Share: Share{Cores: new(0.0), Memory: new(int64(0))}}
	for _, a := range all[listed:] {
		p.Rest.Count += a.Count
		*p.Rest.Cores += or0(a.Cores)
		*p.Rest.Memory += or0(a.Memory)
	}
	*p.Rest.Cores = round(*p.Rest.Cores, 100)
}

// or0 is what v points at, and nothing for one that wasn't measured.
func or0[T int64 | float64](v *T) T {
	if v == nil {
		return 0
	}
	return *v
}

// grouped is the processes of all by name and owner, each a [Program].
func (w *watcher) grouped(owners map[int]owned, rates map[int]rate, all []procgroup.Seen) []Program {
	type group struct {
		name, user string
		owned
	}
	held, shared, groups := map[group]int64{}, map[group]int64{}, map[group]*Program{}
	logins := map[string]string{}
	for _, s := range all {
		if s.Exited {
			continue // What it had is its parent's ([ratesOf]).
		}
		g := group{name: programName(s), owned: owners[s.PID]}
		if g.of == OfOther {
			login, known := logins[s.User]
			if !known {
				login = w.login(s.User)
				logins[s.User] = login
			}
			g.user = login
		}
		p := groups[g]
		if p == nil {
			p = &Program{Name: g.name, Of: g.of, Box: g.box.ID, Agent: g.box.Agent, TurnID: g.box.TurnID, Check: g.box.Check,
				User: g.user, Since: s.Began, Swapped: s.Swapped, Stuck: s.Stuck, Share: Share{Cores: new(0.0)}}
			groups[g] = p
		} else {
			p.Swapped, p.Stuck = plus(p.Swapped, s.Swapped), plus(p.Stuck, s.Stuck)
		}
		p.Count++
		if s.Began.Before(p.Since) {
			p.Since = s.Began
		}
		*p.Cores += rates[s.PID].cores
		if moved := rates[s.PID].moved; moved != nil {
			p.Read, p.Written = new(or0(p.Read)+moved[0]), new(or0(p.Written)+moved[1])
		}
		held[g] += s.Held
		// ONCE FOR THEM ALL: a program's processes hold the same memory made to be shared, as a database's do its
		// cache. Counted for each, thirty of those would hold more than the machine has.
		shared[g] = max(shared[g], s.Shared)
	}
	out := make([]Program, 0, len(groups))
	for g, p := range groups {
		p.Since = p.Since.UTC().Truncate(time.Second)
		*p.Cores = round(*p.Cores, 100)
		p.Memory = new(held[g] + shared[g])
		out = append(out, *p)
	}
	return out
}

// programName is the name that s is listed by: printable, and a thread of the kernel's by what it is for, without the
// processor or the disk that it serves.
func programName(s procgroup.Seen) string {
	name := s.Program
	if s.Kernel {
		if at := strings.IndexAny(name, "/:"); at > 0 {
			name = name[:at]
		}
	}
	return strings.Map(func(r rune) rune {
		if !unicode.IsPrint(r) {
			return '?'
		}
		return r
	}, name)
}

// owned is whose a process is, and the box it is in, but for that one's figures.
type owned struct {
	of  Owner
	box boxOf
}

// boxOf is which box, and whose.
type boxOf struct{ ID, Agent, TurnID, Check string }

// ownersOf is whose each process of all is, by its pid. self is this process's, and known every box here.
//
// THE NEAREST ABOVE IT THAT SAYS: a box of ours, by what it was started with; or this process, for what it started
// itself. A box within one of ours, as an engine that is tested in it makes, is ours. One that this node knows nothing
// of is still a box: an engine that ended left it, or another on this machine has it.
func ownersOf(self int, all []procgroup.Seen, known []CountedBox) map[int]owned {
	at := make(map[int]procgroup.Seen, len(all))
	for _, s := range all {
		at[s.PID] = s
	}
	boxes, contained := map[string]boxOf{}, map[string]boxOf{}
	for _, b := range known {
		is := boxOf{ID: b.ID, Agent: b.Agent, TurnID: b.TurnID, Check: b.Check}
		if boxes[b.ID] = is; b.Group != "" {
			contained[b.Group] = is
		}
	}
	out := make(map[int]owned, len(all))
	for _, s := range all {
		out[s.PID] = ownerOf(self, s, at, boxes, contained)
	}
	return out
}

// ownerOf is [ownersOf] of s alone: at is every process by its pid, boxes every box by its id, and contained each
// container's by its control group.
func ownerOf(self int, s procgroup.Seen, at map[int]procgroup.Seen, boxes, contained map[string]boxOf) owned {
	if s.Kernel {
		return owned{of: OfKernel}
	}
	for _, in := range s.Groups {
		for group, box := range contained {
			if in == group || strings.HasPrefix(in, group+"/") {
				return owned{OfBox, box}
			}
		}
	}
	// In as many steps as there are processes: a table read as it changed can name two each other's parent.
	p := s
	for range at {
		if box, is := boxes[p.Mark]; is && p.Mark != "" {
			return owned{OfBox, box}
		}
		if p.PID == self {
			return owned{of: OfEngine}
		}
		above, is := at[p.Parent]
		if !is {
			break
		}
		p = above
	}
	switch me := at[self]; {
	case s.PID == me.Parent && s.Program == me.Program:
		return owned{of: OfEngine} // `crewlet run`, which starts the engine again.
	case s.Mark != "":
		return owned{OfBox, boxOf{ID: s.Mark}}
	}
	return owned{of: OfOther}
}

// rate is what one process took: how many processors it kept busy, and the bytes a second it read and wrote.
type rate struct {
	cores float64
	moved *[2]int64
}

// ratesOf is what each process of after took since before, by its pid. began is when before was read.
//
// WHAT ENDED MEANWHILE IS ITS PARENT'S, as the kernel counts it: the time a child had is in its parent's once that has
// waited for it, all it had since it began. So what it had had before is taken off the nearest process above it that is
// still there, and never below nothing: a figure is short of what one took, never past it. One that has ended and wasn't
// waited for yet is counted there already.
func ratesOf(before []procgroup.Spent, after []procgroup.Seen, began time.Time) map[int]rate {
	first := make(map[procgroup.Running]procgroup.Spent, len(before))
	was := make(map[int]procgroup.Spent, len(before))
	for _, s := range before {
		first[s.Running], was[s.PID] = s, s
	}
	runs := make(map[int]procgroup.Seen, len(after))
	for _, s := range after {
		if !s.Exited {
			runs[s.PID] = s
		}
	}
	// above is the nearest process above one that is still there.
	above := func(parent int) (int, bool) {
		for range len(was) + len(after) {
			if s, is := runs[parent]; is {
				return s.PID, true
			}
			s, is := was[parent]
			if !is {
				break
			}
			parent = s.Parent
		}
		return 0, false
	}
	type part struct {
		cpu           time.Duration
		read, written int64
	}
	owed, ended := map[int]part{}, map[int]time.Duration{}
	there := make(map[procgroup.Running]bool, len(after))
	for _, s := range after {
		there[s.Running] = true
		if pid, is := above(s.Parent); s.Exited && is {
			had := first[s.Running]
			ended[pid] += max(0, s.CPU+s.Waited-had.CPU-had.Waited)
		}
	}
	for _, s := range before {
		if pid, is := above(s.Parent); !there[s.Running] && is {
			o := owed[pid]
			o.cpu += s.CPU + s.Waited
			if s.Moved != nil {
				o.read, o.written = o.read+int64(s.Moved.Read), o.written+int64(s.Moved.Written) //nolint:gosec // bytes of a disk
			}
			owed[pid] = o
		}
	}
	out := make(map[int]rate, len(runs))
	for pid, s := range runs {
		had, seen := first[s.Running]
		since := had.At
		if !seen {
			if s.Began.Before(began) {
				continue // It was there and wasn't told of, so what it had until then isn't known.
			}
			since = began
		}
		elapsed := s.At.Sub(since)
		if elapsed <= 0 {
			continue
		}
		spent := max(0, s.CPU-had.CPU) + max(0, s.Waited-had.Waited-owed[pid].cpu) + ended[pid]
		r := rate{cores: float64(spent) / float64(elapsed)}
		if s.Moved != nil && (had.Moved != nil || !seen) {
			from := cmp.Or(had.Moved, &procgroup.Moved{})
			moved := func(now, then uint64, owed int64) int64 {
				return perSecond(uint64(max(0, int64(climbed(then, now))-owed)), elapsed) //nolint:gosec // never below nothing
			}
			r.moved = &[2]int64{moved(s.Moved.Read, from.Read, owed[pid].read),
				moved(s.Moved.Written, from.Written, owed[pid].written)}
		}
		out[pid] = r
	}
	return out
}
