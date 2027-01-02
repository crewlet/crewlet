package engine

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"path/filepath"
	"regexp"
	"slices"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/httpx"
	"github.com/crewlet/crewlet/internal/machine"
	"github.com/crewlet/crewlet/internal/nodetls"
	"github.com/crewlet/crewlet/internal/objstore"
	"github.com/crewlet/crewlet/internal/queue/jetstream"
	"github.com/crewlet/crewlet/internal/reach"
	"github.com/crewlet/crewlet/internal/seat/placement"
	"github.com/crewlet/crewlet/internal/version"
	"github.com/crewlet/crewlet/internal/words"
)

// A COMPANY THAT GROWS FROM ONE SERVER TO THREE STANDS STILL WHILE ITS DATA MOVES, since a broker that ran alone can't become a
// member of a cluster with what it holds ([jetstream]). So it is looked at first, and the look changes nothing: whether the two servers
// that are to keep the data beside this one are fit for it, whether all three reach one another, how much moves and for how long.
//
// ASKED OF THE ONE THAT KEEPS THE DATA, which is the only one of the three that serves whoever asks.

// DefaultRoutePort is where the brokers of servers that keep a company's data together listen for each other, unless somebody says
// otherwise: NATS's own.
const DefaultRoutePort = 6222

const (
	// growsBy is how many servers join the one: of three, one can be away. Two would stand still without either.
	growsBy = 2

	// growStill is how long the company stands still whatever it has: its agents finish, each server starts its broker and waits for
	// [restoreSettles], and the engines start.
	growStill = 90 * time.Second

	// growPerGB and growPerAgent are what its data and its agents' mailboxes add, as measured with 5 GB and with 1,000 agents on two to four
	// cores (docs/guides/backup.md, "Restoring onto a cluster").
	growPerGB    = time.Minute
	growPerAgent = 100 * time.Millisecond

	// growSpare is the part of what is needed that a server has to have free beside it: the logs grow while the move is waited for.
	growSpare = 10

	// growTenth is a tenth of a GiB, and a byte more: whole ones of it read as no less than they are ([objstore.SizeAbout] rounds down).
	growTenth = 1<<30/10 + 1
)

// FleetGrowthLookWait bounds a look, asked of whichever node: each of the three is asked twice, and for its settings.
func FleetGrowthLookWait() time.Duration { return 3 * NodeOrderWait() }

// ErrInvalidFleetGrowing is a question about a growth that names no two servers, or no port or address that there can be.
var ErrInvalidFleetGrowing = errors.New("engine: a company grows from one server to three")

// FleetGrowing is how an operator has the company's data kept on three servers in place of one.
type FleetGrowing struct{ e *Engine }

// FleetGrowing is it as this node reaches it.
func (e *Engine) FleetGrowing() *FleetGrowing { return &FleetGrowing{e: e} }

// FleetGrowthAsk is the servers that somebody wants to have keep the company's data beside this one.
type FleetGrowthAsk struct {
	With []string `json:"with"`
	// Port is where the three listen for each other, 0 for [DefaultRoutePort].
	Port int `json:"port,omitempty"`
	// Addresses is, by node, where the others reach it, for one that isn't reached at an address which it knows itself: behind a
	// router, or under a name.
	Addresses map[string]string `json:"addresses,omitempty"`
}

// FleetGrowthSaid is what a growth comes to.
type FleetGrowthSaid struct {
	// Ready is that nothing speaks against it.
	Ready bool `json:"ready"`
	// Whys are sentences on what does, and Warnings on what whoever asks should know beforehand.
	Whys     []string `json:"whys"`
	Warnings []string `json:"warnings"`
	// Servers are the three, this one first, with no address where one of the others doesn't reach it.
	Servers []coord.FleetGrowthServer `json:"servers"`
	Port    int                       `json:"port"`
	// Bytes is about how much moves, and StillSeconds about how long the company stands still for it.
	Bytes        int64 `json:"bytes"`
	StillSeconds int   `json:"still_seconds"`
}

// growAsked is what one server is asked: where it may be reached where others is empty, and else which of them it reaches at port.
type growAsked struct {
	Port   int            `json:"port,omitempty"`
	Others []reach.Server `json:"others,omitempty"`
	// Plan is what the server would take part in, as far as that is known: each one's address may yet be another.
	Plan *growPlan `json:"plan,omitempty"`
}

// growSays is what it answers.
type growSays struct {
	Addresses []string `json:"addresses,omitempty"`
	// Build is the release it runs, Free what its disk has for a new copy of the company's data, and StartsAgain that something starts
	// it again once it ends.
	Build       string `json:"build,omitempty"`
	Free        int64  `json:"free,omitempty"`
	StartsAgain bool   `json:"starts_again,omitempty"`

	Found []reach.Answer `json:"found,omitempty"`
	// Taken is why it couldn't listen at the port, and Unfit why it can't go by what Plan makes of its settings.
	Taken string `json:"taken,omitempty"`
	Unfit string `json:"unfit,omitempty"`
}

// ownFleetGrowth is what this server says.
func (e *Engine) ownFleetGrowth(ctx context.Context, asked growAsked) (growSays, error) {
	if len(asked.Others) > 0 {
		material, err := e.boot.Secrets.BrokerMaterial()
		if err != nil {
			return growSays{}, err
		}
		identity, err := nodetls.New(material, e.id)
		if err != nil {
			return growSays{}, err
		}
		out := growSays{}
		if asked.Plan != nil {
			if _, _, err = e.growTrial(*asked.Plan); err != nil {
				out.Unfit = whyFleetGrowth(err)
			}
		}
		out.Found, err = reach.Try(ctx, identity, e.id, asked.Port, asked.Others)
		if errors.Is(err, reach.ErrTaken) {
			out.Taken, err = err.Error(), nil
		}
		return out, err
	}
	addresses, err := reach.Addresses()
	if err != nil {
		return growSays{}, err
	}
	free, err := machine.FreeBytes(filepath.Dir(e.boot.Store.Path))
	if err != nil {
		return growSays{}, fmt.Errorf("engine: what is free on this server's disk: %w", err)
	}
	return growSays{Addresses: addresses, Build: version.String(), Free: free,
		StartsAgain: e.hasParent}, nil
}

// says is what node says to asked.
func (g *FleetGrowing) says(ctx context.Context, node string, asked growAsked) (growSays, error) {
	return lookInto(ctx, g.e.FleetNodes(), node, nodeRequest{Op: nodeSaysFleetGrowth, Growth: &asked}, func(r nodeReply) *growSays { return r.Growth })
}

// growSight is what there is to judge a growth by.
type growSight struct {
	port int
	// kind and cluster are this server's broker, and bytes and agents what moves with the company.
	kind    placement.BrokerKind
	cluster bool
	bytes   int64
	agents  int
	// lone is that no agent runs on this server, so that none works while the two others get ready.
	lone bool
	// leaving is each node that is being removed.
	leaving []string
	servers []growServer
}

// growServer is one of the three as it is.
type growServer struct {
	node string
	// runs is whether its engine does, away whether that takes no work, and broker how it takes part in the company's.
	runs, away bool
	broker     placement.BrokerKind
	// unread is why it gave no answer, and fixed why its settings file can't be changed.
	unread error
	fixed  string
	says   growSays
	// given is that somebody said where it is reached.
	given bool
	// found is what it reached of the others, and untried why that isn't known.
	found   growSays
	untried error
}

// growHost is a name that a server may be reached under.
var growHost = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9.-]{0,251}[A-Za-z0-9])?$`)

// checked is ask with what it leaves out filled in, or [ErrInvalidFleetGrowing].
func (ask FleetGrowthAsk) checked(own string) (FleetGrowthAsk, error) {
	if ask.Port == 0 {
		ask.Port = DefaultRoutePort
	}
	if ask.Port < 1 || ask.Port > 65535 {
		return ask, fmt.Errorf("%w: there is no port %d", ErrInvalidFleetGrowing, ask.Port)
	}
	with := slices.Compact(slices.Sorted(slices.Values(ask.With)))
	if len(with) != growsBy || len(ask.With) != growsBy || slices.Contains(with, own) {
		return ask, fmt.Errorf("%w: name the two that are to keep the company's data beside %s", ErrInvalidFleetGrowing, own)
	}
	for node, host := range ask.Addresses {
		if node != own && !slices.Contains(with, node) {
			return ask, fmt.Errorf("%w: %s is none of the three, so nobody asks where it is reached", ErrInvalidFleetGrowing, node)
		}
		if _, err := netip.ParseAddr(host); err != nil && !growHost.MatchString(host) || httpx.LoopbackHost(host) {
			return ask, fmt.Errorf("%w: %q is no address that another server reaches %s at: give a name or an IP address, without a port",
				ErrInvalidFleetGrowing, host, node)
		}
	}
	ask.With = with
	return ask, nil
}

// Look is what it comes to for the company's data to be kept on this server and on the two that ask names, and changes nothing.
func (g *FleetGrowing) Look(ctx context.Context, ask FleetGrowthAsk) (FleetGrowthSaid, error) {
	ask, err := ask.checked(g.e.id)
	if err != nil {
		return FleetGrowthSaid{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, FleetGrowthLookWait())
	defer cancel()
	is, err := g.sees(ctx, ask)
	if err != nil {
		return FleetGrowthSaid{}, err
	}
	return is.judged(), nil
}

// sees is everything the look goes by. WHAT ONE SERVER DOESN'T SAY IS PART OF IT, and no error: the others' answers are worth as much.
func (g *FleetGrowing) sees(ctx context.Context, ask FleetGrowthAsk) (*growSight, error) {
	boot := g.e.backends.Over(g.e.boot)
	where, err := g.e.whereAll(ctx)
	if err != nil {
		return nil, fmt.Errorf("engine: read which servers run: %w", err)
	}
	removals, err := removalsInOrder(ctx, g.e.backends.Fleet)
	if err != nil {
		return nil, err
	}
	out := &growSight{port: ask.Port, kind: boot.BrokerKind(), cluster: boot.Stream.Cluster.Name != "", lone: !g.e.profile.RunsSeats()}
	for _, r := range removals {
		if r.Step != coord.RemovalOut {
			out.leaving = append(out.leaving, r.Node)
		}
	}
	if c := g.e.Company(); c != nil {
		out.agents = len(c.Seats())
	}
	if out.kind == placement.BrokerMember && !out.cluster {
		if out.bytes, err = companyBytes(boot); err != nil {
			return nil, err
		}
	}
	for _, node := range append([]string{g.e.id}, ask.With...) {
		at := where.nodes[node]
		s := growServer{node: node, runs: true, away: at.entry() != nil, broker: out.kind}
		if node != g.e.id {
			_, s.runs = at.engine()
			is, _ := at.profile(node)
			s.broker = is.Broker
		}
		out.servers = append(out.servers, s)
	}
	g.asks(ctx, out, ask)
	return out, nil
}

// companyBytes is about how much the company's data is, as this server keeps it: its logs, with the files among them where the broker keeps
// those, and its databases.
func companyBytes(b *config.Bootstrap) (int64, error) {
	logs, err := jetstream.StoreBytes(b.Stream.StoreDir)
	if err != nil {
		return 0, fmt.Errorf("engine: how much the company's logs are: %w", err)
	}
	bases, err := machine.TreeBytes(storePaths(b)...)
	if err != nil {
		return 0, fmt.Errorf("engine: how much the company's databases are: %w", err)
	}
	return logs + bases, nil
}

// asks has each of is's servers say what it does, and then all at once whom of the others it reaches.
func (g *FleetGrowing) asks(ctx context.Context, is *growSight, ask FleetGrowthAsk) {
	each := func(do func(s *growServer)) {
		var all sync.WaitGroup
		for i := range is.servers {
			if s := &is.servers[i]; s.runs && s.unread == nil {
				all.Go(func() { do(s) })
			}
		}
		all.Wait()
	}
	each(func(s *growServer) {
		if s.says, s.unread = g.says(ctx, s.node, growAsked{}); s.unread != nil {
			return
		}
		if at := ask.Addresses[s.node]; at != "" {
			s.says.Addresses, s.given = []string{at}, true
		}
		settings, err := g.e.FleetNodes().Settings(ctx, s.node)
		switch {
		case err != nil:
			s.fixed = "whether its settings file can be changed couldn't be read: " + err.Error()
		case settings.Refusal != nil:
			s.fixed = settings.Refusal.Why()
		}
	})
	var heard []reach.Server
	for _, s := range is.servers {
		if s.runs && s.unread == nil {
			heard = append(heard, reach.Server{Node: s.node, Addresses: s.says.Addresses})
		}
	}
	if len(heard) < 2 {
		return
	}
	plan := g.supposed(ctx, is, heard)
	each(func(s *growServer) {
		others := slices.DeleteFunc(slices.Clone(heard), func(o reach.Server) bool { return o.Node == s.node })
		s.found, s.untried = g.says(ctx, s.node, growAsked{Port: is.port, Others: others, Plan: plan})
	})
}

// supposed is the plan that the three are to judge beforehand, with the first address that each has. Nil where one of them said none.
func (g *FleetGrowing) supposed(ctx context.Context, is *growSight, heard []reach.Server) *growPlan {
	on := coord.FleetGrowth{ID: uuid.NewString(), Keeper: g.e.id, Port: is.port}
	for _, s := range is.servers {
		i := slices.IndexFunc(heard, func(h reach.Server) bool { return h.Node == s.node })
		if i < 0 || len(heard[i].Addresses) == 0 {
			return nil
		}
		on.Servers = append(on.Servers, coord.FleetGrowthServer{Node: s.node, Address: heard[i].Addresses[0]})
	}
	plan, err := g.e.growPlan(on)
	if err != nil {
		log.WarnContext(ctx, "fleet_growth_not_supposed", "error", err.Error(), "detail", "the three are asked whether they reach each other alone")
		return nil
	}
	return &plan
}

// judged is what is comes to.
func (is *growSight) judged() FleetGrowthSaid {
	out := FleetGrowthSaid{Whys: []string{}, Warnings: []string{}, Port: is.port, Bytes: is.bytes, StillSeconds: int(is.still().Seconds())}
	for _, s := range is.servers {
		out.Servers = append(out.Servers, coord.FleetGrowthServer{Node: s.node, Address: is.reachedAt(s)})
	}
	switch {
	case is.kind == placement.BrokerLeaf:
		out.Whys = []string{is.servers[0].node + " only runs agents: ask the server that keeps the company's data, where the dashboard is."}
		return out
	case is.kind != placement.BrokerMember:
		out.Whys = []string{"The company's logs are on a NATS server of your own, which keeps them on as many servers as it has."}
		return out
	case is.cluster:
		out.Whys = []string{"The company's data is kept on several servers already."}
		return out
	}
	for _, node := range is.leaving {
		out.Whys = append(out.Whys, node+" is being removed: let that end first.")
	}
	for i, s := range is.servers {
		out.Whys = append(out.Whys, is.against(s, i == 0)...)
	}
	out.Whys = append(out.Whys, is.apart()...)
	out.Ready = len(out.Whys) == 0
	out.Warnings = append(out.Warnings, fmt.Sprintf("The company stands still for about %s while its data, about %s, moves.",
		stillFor(is.still()), objstore.SizeAbout(is.bytes)))
	if is.lone {
		out.Warnings = append(out.Warnings, "No agent runs on "+is.servers[0].node+", so the company's agents stand still from when the two others get "+
			"ready, unless another server runs them.")
	}
	out.Warnings = append(out.Warnings, "The dashboard and every webhook still arrive at "+is.servers[0].node+
		" alone: while that server is away, the company works on and nobody reaches it there.")
	return out
}

// still is about how long the company stands still.
func (is *growSight) still() time.Duration {
	perByte := float64(is.bytes) / (1 << 30)
	return (growStill + time.Duration(perByte*float64(growPerGB)) + time.Duration(is.agents)*growPerAgent).Round(time.Second)
}

func stillFor(d time.Duration) string {
	return words.Count(int((d+time.Minute-1)/time.Minute), "minute", "minutes")
}

// against is what speaks against s in itself, as sentences. keeps is that it is the one that has the data now.
func (is *growSight) against(s growServer, keeps bool) (out []string) {
	switch {
	case !s.runs:
		return []string{s.node + " isn't running."}
	case s.away:
		return []string{s.node + " takes no work now: have it start again first."}
	case !keeps && s.broker != placement.BrokerLeaf:
		return []string{s.node + " is no server that only runs agents."}
	case s.unread != nil:
		return []string{s.node + " gave no answer: " + s.unread.Error() + "."}
	}
	if own := is.servers[0].says.Build; !keeps && s.says.Build != own {
		out = append(out, fmt.Sprintf("%s runs release %s, and %s runs %s: all three have to run the same one.", s.node, s.says.Build,
			is.servers[0].node, own))
	}
	if !s.says.StartsAgain {
		out = append(out, "Nothing starts "+s.node+" again once it ends: run it with `crewlet run`.")
	}
	switch {
	case s.fixed != "":
		out = append(out, "The settings of "+s.node+" can't be changed: "+s.fixed+".")
	case s.found.Unfit != "":
		out = append(out, s.node+" can't keep the company's data: "+s.found.Unfit+".")
	}
	needs := is.bytes
	if keeps {
		needs *= 2 // The backup that is restored, and the new copy. The old one stays where it is.
	}
	needs += needs / growSpare
	if needs = (needs + growTenth - 1) / growTenth * growTenth; s.says.Free < needs {
		out = append(out, fmt.Sprintf("%s has %s free on its disk, and needs %s.", s.node, objstore.SizeAbout(s.says.Free), objstore.SizeAbout(needs)))
	}
	return out
}

// apart is which of the three don't reach each other, as sentences.
func (is *growSight) apart() (out []string) {
	blocked := false
	for _, s := range is.servers {
		switch {
		case !s.runs || s.unread != nil:
			continue
		case s.untried != nil:
			out = append(out, "Whether "+s.node+" reaches the others isn't known: "+s.untried.Error()+".")
			continue
		case s.found.Taken != "":
			out = append(out, fmt.Sprintf("Something else on %s has port %d.", s.node, is.port))
			continue
		}
		for _, other := range s.found.Found {
			if len(other.At) == 0 && !is.taken(other.Node) {
				blocked = true
				out = append(out, fmt.Sprintf("%s doesn't reach %s at port %d: %s.", s.node, other.Node, is.port, other.Why))
			}
		}
	}
	if blocked {
		out = append(out, fmt.Sprintf("The three have to reach each other at TCP port %d, which a server that only runs agents doesn't need: let it "+
			"through between them, or say at which address a server is reached.", is.port))
		return out
	}
	for _, s := range is.servers {
		if len(out) == 0 && s.runs && s.unread == nil && is.reachedAt(s) == "" {
			out = append(out, "No single address of "+s.node+" is reached by both others: say which one they are to use.")
		}
	}
	return out
}

// taken is whether node couldn't listen, which is why nobody reaches it.
func (is *growSight) taken(node string) bool {
	return slices.ContainsFunc(is.servers, func(s growServer) bool { return s.node == node && s.found.Taken != "" })
}

// reachedAt is where all the others reach s, "" where one of them doesn't or hasn't said.
func (is *growSight) reachedAt(s growServer) string {
	var answers []reach.Answer
	for _, other := range is.servers {
		if other.node == s.node {
			continue
		}
		i := slices.IndexFunc(other.found.Found, func(a reach.Answer) bool { return a.Node == s.node })
		if i < 0 {
			return ""
		}
		answers = append(answers, other.found.Found[i])
	}
	return reach.Common(s.says.Addresses, answers)
}
