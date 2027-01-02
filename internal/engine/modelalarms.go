package engine

import (
	"cmp"
	"context"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/envref"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/seat/placement"
	"github.com/crewlet/crewlet/internal/secrets"
	"github.com/crewlet/crewlet/internal/statelog"
)

// THE MODEL ALARMS' INPUTS (M15 of the Models design): each entry's condition
// across the fleet, judged at the owner's fixed thresholds
// ([statelog.KindLLMCredentialExpiring] and the five beside it), read off the
// live nodes' status records, save its harness's token lifetime and when its
// token was written, which are this node's own (the last its secret snapshot,
// [Engine.storedAt]). A read that fails carries the last good one, so a blip
// neither clears nor raises an alarm; a live node whose record is not counted
// keeps its last one at the same epoch, all but this node, whose rows are its
// memory; and one listing feeds the MCP alarms too ([mcpConditions]). The
// package doc's "The model alarms' inputs" holds the why of each.

// entryInputs is the last good read of each fleet-wide input the per-entry
// alarms judge.
type entryInputs struct {
	mu sync.Mutex
	// statuses is every live node's status record, by node id, a live node
	// whose record is not counted keeping the one it last had.
	statuses map[string]coord.NodeStatusRecord
	// profiles is what each live node is, off the listing statuses was read with.
	profiles map[string]placement.NodeProfile
	// grants are the MCP servers' OAuth grants, by server.
	grants map[string]coord.OAuthGrant
	// runs is the fleet's active runs, read for the calls they hold for a
	// person's approval ([heldConditions]).
	// runsRead is that they were ever read: until then there is no last word of them.
	runs     []sandbox.PendingRun
	runsRead bool
	// unserved is since when agents that use an entry have waited for a node
	// that can run it, by its key, as far back as this node has judged it.
	unserved map[string]time.Time
}

// entriesReading fills the per-entry half of an alarm reading: each model
// entry's condition and each MCP server's, across the fleet.
func (e *Engine) entriesReading(ctx context.Context, now time.Time, out *statelog.Reading) {
	c := e.Company()
	if c == nil || c.Config == nil {
		return
	}
	// A COMPANY THAT HAS NONE IS AN ANSWER, which ends the alarms about the last one it had: only a zero instant says that
	// nobody gathered them, and leaves them standing.
	models, servers := len(c.Config.Providers.LLM) > 0, len(c.Config.MCPServers) > 0
	if !models {
		out.ModelsAt = now
	}
	if !servers {
		out.MCPServersAt = now
	}
	if !models && !servers {
		return
	}
	in := &e.entryInputs
	leases, records, err := e.statusListings(ctx, coord.NodeStatusRead{MCP: servers, Models: models})
	in.mu.Lock()
	if err != nil {
		log.WarnContext(ctx, "entry_alarms_status_unread", "error", err,
			"detail", "the model and MCP alarms are judged on the last status records this node read")
		out.Misses(statelog.SourceStatuses, in.statuses != nil)
	} else {
		// NEVER THIS NODE'S OWN, which its memory answers below.
		last := maps.Clone(in.statuses)
		delete(last, e.selfNode())
		in.statuses = coord.LiveNodeStatusesKept(records, leases, last)
		in.profiles = make(map[string]placement.NodeProfile, len(leases))
		for _, lease := range leases {
			if profile, ok := placement.FromLease(lease); ok {
				in.profiles[profile.ID] = profile
			}
		}
	}
	statuses, profiles := in.statuses, in.profiles
	in.mu.Unlock()
	if statuses == nil {
		return
	}
	statuses = maps.Clone(statuses)
	if _, reported := statuses[e.selfNode()]; !reported {
		// THIS NODE'S OWN ROWS, read now where no record of its counts in
		// this listing: a node before its first write at its presence
		// epoch, or one whose record aged out while its writes failed.
		statuses[e.selfNode()] = coord.NodeStatusRecord{Node: e.selfNode(),
			Models: e.modelStatus(ctx), MCP: e.mcpStatus(ctx)}
	}
	if models {
		// THE BUCKET'S CLOCK, read after the rows it judges, and this node's
		// own instant right after it (fleettime's package doc):
		statusNow, err := e.statusClock(ctx)
		//fleettime:local the conditions are restated on it, never stored or judged elsewhere.
		heard := e.now()
		if err != nil {
			log.WarnContext(ctx, "model_alarms_status_clock_unread", "error", err,
				"detail", "the model alarms stand as last judged; no other clock judges the rows")
			out.Misses(statelog.SourceStatusClock, false)
		} else {
			e.modelsReading(c, statuses, profiles, statusNow, heard, now, out)
		}
	}
	if servers {
		out.MCPServers = mcpConditions(c, statuses, e.grantsReading(ctx, c, out), now)
		if grants, missed := out.Unread[statelog.SourceGrants]; missed && !grants.Kept {
			for _, s := range out.MCPServers {
				if s.SignIn != nil {
					s.SignIn.Unread = true
				}
			}
		}
		heldConditions(out.MCPServers, e.heldRuns(ctx, out))
		if !e.changedConditions(ctx, c, out.MCPServers) {
			out.Misses(statelog.SourceToolLists, false)
		}
		out.MCPServersAt = now
	}
}

// heldRuns is the fleet's active runs, for the calls they hold for a person's
// approval: the last good read where this one fails, as the status records are,
// so a blip neither clears a standing `mcp_approval_waiting` nor raises it
// again on the next tick.
func (e *Engine) heldRuns(ctx context.Context, out *statelog.Reading) []sandbox.PendingRun {
	in := &e.entryInputs
	if e.backends == nil || e.backends.Fleet == nil {
		return nil
	}
	runs, err := sandbox.NewCoordStore(e.backends.Fleet, e.FleetTime).ListActive(ctx)
	in.mu.Lock()
	defer in.mu.Unlock()
	if err != nil {
		log.WarnContext(ctx, "entry_alarms_runs_unread", "error", err,
			"detail", "the calls waiting for approval are judged on the runs this node last read")
		out.Misses(statelog.SourceRuns, in.runsRead)
		return in.runs
	}
	in.runs, in.runsRead = runs, true
	return runs
}

// modelsReading fills the model half of an alarm reading from the status
// records and the nodes' profiles [Engine.entriesReading] read, judged at
// statusNow, restated on this node's clock at heard, and gathered at now.
func (e *Engine) modelsReading(c *Company, statuses map[string]coord.NodeStatusRecord,
	profiles map[string]placement.NodeProfile, statusNow coord.StoreNow[coord.InNodeStatus],
	heard, now time.Time, out *statelog.Reading) {

	all := maps.Clone(profiles)
	if all == nil {
		all = map[string]placement.NodeProfile{}
	}
	all[e.selfNode()] = e.itself()
	for id, n := range all {
		// WHERE AN AGENT MAY RUN, never where it runs now: a node that is
		// draining its seats takes them again, and what it lacks would come
		// and go with them.
		n.ID, n.Withdrawn = id, false
		all[id] = n
	}
	plan := placement.Over(c.Seats(), slices.Collect(maps.Values(all)))
	runs := entriesRun(c, all, plan)
	nodes := make(map[string]nodeModels, len(statuses))
	for node, status := range statuses {
		nodes[node] = nodeModels{rows: status.Models, runs: runs[node]}
	}
	out.Models = modelConditions(c, nodes, e.storedAt(), e.tokenLifetimes(c), statusNow, heard)
	unserved := e.modelsUnserved(c, plan, now)
	for i := range out.Models {
		out.Models[i].Unserved = unserved[out.Models[i].Key]
	}
	out.ModelsAt = now
}

// nodeModels is one live node as the model alarms read it: its model rows, and
// the entries something would run there ([entriesRun]).
type nodeModels struct {
	rows []coord.ModelStatus
	runs map[string]bool
}

// modelConditions joins every node's rows into one condition per entry.
//
// JUDGED ON THE NODE STATUS BUCKET'S CLOCK, RESTATED ON THIS NODE'S: a window
// is in force while the bucket's clock leaves it time, the latest is the one
// with the most left, the longest wait is the most waited, and a refusal
// stands over the youngest answer by age ([coord.ModelStatus.SitOutLeft],
// [coord.ModelStatus.Waited], [coord.SignInRefused]). Each is carried onto
// heard, an instant this node read after the bucket's clock, so the alarm
// judging them at the reading's earlier instant ends a window late and counts
// a wait short, never the other way, and no writer's clock enters.
func modelConditions(c *Company, nodes map[string]nodeModels, stored map[string]time.Time,
	lifetimes map[string]time.Duration, statusNow coord.StoreNow[coord.InNodeStatus],
	heard time.Time) []statelog.ModelCondition {

	keys := slices.Sorted(maps.Keys(c.Config.Providers.LLM))
	out := make([]statelog.ModelCondition, 0, len(keys))
	for _, key := range keys {
		m := statelog.ModelCondition{Key: key}
		spec := c.Config.Providers.LLM[key]
		if lifetime := lifetimes[key]; lifetime > 0 && spec.ResolvedAuthMode() == config.AuthSubscription {
			// THE TOKEN'S EXPIRY, computed from when the store last
			// wrote it: the token is opaque. A value read from the
			// environment has no write instant, so no expiry.
			if variable := variableOf(spec.CredentialSources(key).Token); variable != "" {
				m.Variable = variable
				if at, ok := stored[variable]; ok {
					m.ExpiresAt = at.Add(lifetime)
				}
			}
		}
		var refused *coord.ModelFailure
		var refusedOn string
		var left, waited, answered, refusedAge time.Duration
		waits, answers := false, false
		for _, node := range slices.Sorted(maps.Keys(nodes)) {
			for _, row := range nodes[node].rows {
				if row.Key != key {
					continue
				}
				if age, ok := row.AnswerAge(statusNow); ok && (!answers || age < answered) {
					answered, answers = age, true
				}
				if age, ok := row.FailureAge(statusNow); ok && row.LastFailure.Kind == "auth" &&
					(refused == nil || age < refusedAge) {
					failure := *row.LastFailure
					refused, refusedOn, refusedAge = &failure, node, age
				}
				if l := row.SitOutLeft(statusNow); l > left {
					latest := *row.SittingOut
					left, m.SittingOut = l, &latest
				}
				// THE FIRST WAIT, which travels whole beside the
				// bounded list of seats ([coord.MaxModelParkedSeats]).
				if w, ok := row.Waited(statusNow); ok && (!waits || w > waited) {
					waited, waits = w, true
				}
				if !row.Resolves && nodes[node].runs[key] {
					m.NoSignInOn = append(m.NoSignInOn, node)
				}
			}
		}
		if m.SittingOut != nil {
			m.SittingOut.Until, m.SittingOut.Left = heard.Add(left), left
		}
		if waits {
			m.WaitingSince = heard.Add(-waited)
		}
		// THE WRITER'S INSTANT, shown in the alarm's words and never judged.
		if refused != nil && coord.SignInRefused(refusedAge, answered, answers) {
			m.RefusedAt, m.RefusedOn, m.RefusedSaid = refused.At, refusedOn, refused.Said
		}
		out = append(out, m)
	}
	return out
}

// variableOf is the variable a credential is read from: the ${VAR} the entry
// names, else the profile's default.
func variableOf(source config.CredentialSource) string {
	if name, whole := envref.Whole(source.Value); whole {
		return name
	}
	if source.Value != "" {
		// A literal written into the document is no variable.
		return ""
	}
	return source.Fallback
}

// storedRecords is the row of each secret this node resolves from, by name,
// as its snapshot holds it ([secretView]): empty before one is installed. THE
// SNAPSHOT, never the store, for the alarm beat ([Engine.storedAt]) and
// Settings › Models & Fleets ([Engine.LocalModels]) alike: what both judge is the value
// this node sends, and a listing every beat on every node would carry every
// sealed value across its link (ADR-0175, "The secrets bucket declares its
// class"). A value written with its reload deferred keeps its earlier row
// until the next apply, as it keeps its earlier value.
func (e *Engine) storedRecords() map[string]secrets.Record {
	if v := e.env.Load(); v != nil && v.records != nil {
		return v.records
	}
	return map[string]secrets.Record{}
}

// storedAt is when the store wrote each value this node resolves, by name
// ([Engine.storedRecords]).
func (e *Engine) storedAt() map[string]time.Time {
	records := e.storedRecords()
	out := make(map[string]time.Time, len(records))
	for name, rec := range records {
		out[name] = rec.UpdatedAt
	}
	return out
}

// tokenLifetimes is each harness entry's headless-token lifetime, zero where
// its harness declares none.
func (e *Engine) tokenLifetimes(c *Company) map[string]time.Duration {
	out := map[string]time.Duration{}
	for key := range c.Config.Providers.LLM {
		if agent, ok := e.harnessEntry(key); ok {
			out[key] = agent.TokenLifetime()
		}
	}
	return out
}

// entriesRun is, by node, every entry that something would run there: one that
// nothing would is no alarm when nothing signs it in there. An agent's phases run
// on each node that may take its seat, which is none that it passes over for a
// sign-in ([placement.Plan.Homes]), on the entries they reach there
// ([workPart.reaches]), and a helper on the entry or the fleet it names
// ([config.Company.HelperModels]) where it runs ([helperRuns]).
func entriesRun(c *Company, nodes map[string]placement.NodeProfile, plan placement.Plan) map[string]map[string]bool {
	out := make(map[string]map[string]bool, len(nodes))
	for id := range nodes {
		out[id] = map[string]bool{}
	}
	for handle, parts := range c.work {
		for _, id := range plan.Homes(handle) {
			for _, part := range parts {
				for _, key := range part.reaches(nodes[id].Lacks) {
					out[id][key] = true
				}
			}
		}
	}
	for _, h := range c.Config.HelperModels() {
		ref, err := c.Config.HelperModel(h.Job)
		if err != nil {
			continue
		}
		runs := helperRuns(h.Job)
		for id, n := range nodes {
			if !runs(n) {
				continue
			}
			for _, key := range c.Config.FleetMembers(ref) {
				out[id][key] = true
			}
		}
	}
	return out
}

// modelsUnserved is what keeps agents from every node, by the entry whose harness
// runs in it, and since when this node has found it so.
//
// NOT AN AGENT WHOSE PLACEMENT NAMES NO LIVE NODE: nothing is missing on a machine
// then, and a laptop that an agent is bound to goes off every night.
func (e *Engine) modelsUnserved(c *Company, plan placement.Plan, now time.Time) map[string]*statelog.ModelUnserved {
	type lack struct {
		thing placement.Thing
		node  string
	}
	waits, lacks := map[string][]string{}, map[string][]lack{} // by entry
	for _, seat := range c.Seats() {
		if plan.Best(seat.Handle) != placement.Unfit {
			continue
		}
		missing := plan.KeptFrom(seat)
		for key, thing := range c.runsOn(seat.Handle) {
			for node, things := range missing {
				if slices.Contains(things, thing) {
					waits[key] = append(waits[key], seat.Handle)
					lacks[key] = append(lacks[key], lack{thing, node})
				}
			}
		}
	}
	in := &e.entryInputs
	in.mu.Lock()
	defer in.mu.Unlock()
	out, since := make(map[string]*statelog.ModelUnserved, len(waits)), make(map[string]time.Time, len(waits))
	for key, seats := range waits {
		at, known := in.unserved[key]
		if !known {
			at = now
		}
		since[key] = at
		slices.Sort(seats)
		u := &statelog.ModelUnserved{Seats: slices.Compact(seats), For: now.Sub(at)}
		found := lacks[key]
		slices.SortFunc(found, func(a, b lack) int {
			return cmp.Or(cmp.Compare(a.thing, b.thing), cmp.Compare(a.node, b.node))
		})
		found = slices.Compact(found)
		for i, l := range found {
			if i == 0 || l.thing != found[i-1].thing {
				u.Lacks = append(u.Lacks, statelog.ModelLack{Said: lackSaid(l.thing)})
			}
			last := &u.Lacks[len(u.Lacks)-1]
			last.Nodes = append(last.Nodes, l.node)
		}
		out[key] = u
	}
	in.unserved = since
	return out
}

// lackSaid says that a machine is without t, up to where its node's name follows
// ([statelog.ModelLack.Said]).
func lackSaid(t placement.Thing) string {
	switch t {
	case placement.CellThing.Named(string(config.PlacementDirect)):
		return "no run starts beside the engine on"
	case placement.CellThing.Named(string(config.PlacementContainer)):
		return "no run starts in a container on"
	case placement.CellThing.Named(string(config.PlacementKubernetes)):
		return "no run starts in a pod from"
	}
	if t.Kind() == placement.BoxProgramThing {
		return "a run doesn't find `" + t.Name() + "` on"
	}
	return "the engine doesn't find `" + t.Name() + "` on"
}

// helperRuns is which nodes ask a helper's model: a mail server each check of an email,
// which it has just taken or is about to send, and whatever serves the API every other
// ([Engine.AdvisorClaim]).
func helperRuns(job config.ProviderJob) func(placement.NodeProfile) bool {
	switch job {
	case config.JobEmailCheck, config.JobEmailSecondCheck:
		return placement.NodeProfile.RunsMail
	default:
		return placement.NodeProfile.RunsIngress
	}
}

// LatestAlarms is this node's latest alarm evaluation, every kind it found
// standing with what it measured, nil before one has run: what the Models page
// shows of the model kinds, so the page and the health count cannot disagree.
func (e *Engine) LatestAlarms() []statelog.Alarm {
	tracker := e.alarms.Load()
	if tracker == nil {
		return nil
	}
	return tracker.Latest()
}

// AlarmsEvaluated reports whether this node's alarm table has been evaluated,
// which an empty [Engine.LatestAlarms] cannot tell from none standing.
func (e *Engine) AlarmsEvaluated() bool {
	tracker := e.alarms.Load()
	if tracker == nil {
		return false
	}
	_, evaluated := tracker.Standing()
	return evaluated
}

// AlarmMarks is the alarms that stand on this node, as its presence heartbeat gives them
// ([statelog.Tracker.Marks]), false before an evaluation has run.
func (e *Engine) AlarmMarks() ([]coord.AlarmMark, []coord.AlarmLapse, bool) {
	tracker := e.alarms.Load()
	if tracker == nil {
		return nil, nil, false
	}
	return tracker.Marks()
}

// AlarmRuns is the company's alarms as this node's table judges them
// ([statelog.Tracker.Runs]), nil before an evaluation has run, and on a node without
// `data`, whose table judges none ([statelog.LocalKinds]).
func (e *Engine) AlarmRuns() *coord.AlarmRuns {
	tracker := e.alarms.Load()
	if tracker == nil || !HoldsEstate(e.boot) {
		return nil
	}
	return tracker.Runs()
}
