package gather

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/crewlet/crewlet/internal/accessdomain"
	"github.com/crewlet/crewlet/internal/atlas"
	"github.com/crewlet/crewlet/internal/atlas/derive"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/integration"
	"github.com/crewlet/crewlet/internal/jsprovision"
	"github.com/crewlet/crewlet/internal/period"
	"github.com/crewlet/crewlet/internal/seat/placement"
	"github.com/crewlet/crewlet/internal/seataccess"
	"github.com/crewlet/crewlet/internal/ssh"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/usage"
)

// IntegrationStates is each integration's standing as its reconcile pass left
// it (integration.CoordStore).
type IntegrationStates interface {
	LoadIntegrations(ctx context.Context) ([]integration.State, error)
}

// SeatAccess is the ledger of the accounts the engine made for agents at each
// integration (seataccess.CoordLedger), read whole in one listing: one per
// integration was a pass over the bucket each, in sequence, on every turn's
// atlas read (crewlet/crewlet#2037). An integration it could not decode is
// left out beside the error naming it.
type SeatAccess interface {
	AllRecords(ctx context.Context) (map[integration.Kind]map[string]seataccess.Record, error)
}

// Listings is what each node's MCP server instances listed, as this node
// watches it (the engine's): a read on a turn waits for no listing to cross
// a link, each up to 896 KiB. An error until the watch has answered.
type Listings interface {
	MCPListings(ctx context.Context) ([]coord.MCPListing, error)
}

// SignIns is the public half of each tool server's sign-in, as the
// coordination store keeps it.
type SignIns interface {
	ListOAuthGrants(ctx context.Context, f coord.GrantFamily) ([]coord.OAuthGrant, error)
}

// Nodes is the live nodes' leases, each carrying the node's last beat.
type Nodes interface {
	ListLive(ctx context.Context, class coord.Class) ([]coord.Lease, error)
}

// NodeStatuses is the nodes' status records ([coord.NodeStatusRecords]): each
// node's MCP and model rows and what it runs on, counted against its presence.
type NodeStatuses interface {
	NodeStatusRecords(ctx context.Context, read coord.NodeStatusRead) ([]coord.NodeStatusRecord, error)
}

// ServerTests is the connection tests people ran against the servers.
type ServerTests interface {
	ListSSHTests(ctx context.Context) ([]coord.SSHTest, error)
}

// AccessLog counts each server's use from the commands the engine ran there
// (accessdomain.Reader).
type AccessLog interface {
	HostUse(ctx context.Context, week, month time.Time, fresh statelog.Freshness) ([]accessdomain.HostUse, error)
}

// Usage is the replicated usage history (usage.Reader): model calls per entry
// and tool calls per server.
type Usage interface {
	Spend(ctx context.Context, q usage.SpendQuery) ([]usage.SpendRow, error)
	ServerToolCalls(ctx context.Context, q usage.ServerToolCallsQuery) ([]usage.ServerToolCallsRow, error)
}

// Alarms is this node's latest alarm evaluation (the engine's), and whether
// it has evaluated any yet.
type Alarms interface {
	LatestAlarms() []statelog.Alarm
	AlarmsEvaluated() bool
}

// errAlarmsUnevaluated is a node that has not evaluated its alarms yet: no
// alarm is unknown, not none.
var errAlarmsUnevaluated = errors.New("this node has not evaluated its alarms yet")

// UseWeek is the short window a use is counted over beside the month.
const UseWeek = 7 * 24 * time.Hour

// window is the company days and the instants a read counts use over: the
// last week and the last [atlas.NotUsedFor], each ending today.
type window struct {
	week, month            time.Time
	today, weekDay, month0 string
	loc                    *time.Location
}

func windowAt(now time.Time, loc *time.Location) window {
	today := period.At(period.Day, now, loc)
	return window{
		week: now.Add(-UseWeek), month: now.Add(-atlas.NotUsedFor),
		today: today.Label, weekDay: today.Shift(-6).Label, month0: today.Shift(-29).Label, loc: loc,
	}
}

// The bounds of one atlas read's store reads, which a caller waiting on a
// [Read] is sized from ([ReadDeadline]). Each read waits its own bound, then
// the atlas answers without it, its coverage naming the source and the bound.
// Listings and estate reads draw on different resources, so each kind has
// its own ceiling and the two run side by side.
const (
	// ListingsInFlight is the most coordination listings in flight at once:
	// SIX, every one. A read asks its listings' requests whatever the ceiling
	// (three each: the stream's info, an ordered consumer's create and its
	// delete, the last two decided by the metadata group's leader on a
	// cluster), so a lower one lightens no member and only lengthens the
	// read. A burst of turn starts puts nodes × turns × this in that leader's
	// queue, far below the 10,000 at which nats-server drops it whole
	// (JSDefaultRequestQueueLimit).
	ListingsInFlight = 6

	// EstateReadsInFlight is the most estate reads in flight at once: FOUR,
	// one client's share of the store's reader pool, whose floor of eight
	// (store.MinReaderConns) is sized at four queries a client, so two turn
	// starts cannot exhaust it.
	EstateReadsInFlight = 4

	// EstateBound is an estate read's: statelog.ReadBudget for its floor and
	// again for its level, then its query, given one second. That second is
	// INFERRED, not measured: the atlas's estate reads answered in 0.2 to
	// 4 s, waits included, on a loaded three-member fleet (crewlet/crewlet#2037).
	EstateBound = 2*statelog.ReadBudget + time.Second

	// ListingReads and EstateReads are the most of each a Read makes, Gitlet
	// aside: six coordination listings, and five estate reads (the log, the
	// access log, the spend and the tool calls' two windows). A test counts
	// each kind's.
	ListingReads = 6
	EstateReads  = 5
)

// SettingsBound is the read of the settings an atlas read is asked with, made
// before it (the fleet's activation pointer, internal/engine's
// runningRevision): a leader's read asked again to the lookup ceiling.
const SettingsBound = jsprovision.LookupBudget

// ListingBound is a coordination listing's on a broker of topology c: its key
// index read asked again to the lookup ceiling (jsprovision.LookupBudget),
// then its consumer's create at the broker's own ask term (jsprovision.AskTerm,
// the term internal/coord/kv asks it under): 45 s on a cluster, 60 s solo,
// where a create can honestly take the solo budget.
func ListingBound(c jsprovision.Clustered) time.Duration {
	return jsprovision.LookupBudget + c.AskTerm()
}

// ReadDeadline is the most a [Read] over a coordination store of topology c
// waits: SettingsBound, then the longer of its listings' waves and its estate
// reads', each wave at most its kind's bound. A WEDGED STORE HOLDS ITS CALLER
// THAT LONG (75 s clustered, 90 s solo), and that is right: every read waits
// on its own honest bound, a source past it drops alone, and the caller's own
// reads of that store would wait as long. A test holds the figures together.
func ReadDeadline(c jsprovision.Clustered) time.Duration {
	return SettingsBound + max(waves(ListingReads, ListingsInFlight)*ListingBound(c),
		waves(EstateReads, EstateReadsInFlight)*EstateBound)
}

// waves is how many reads of one kind wait in turn, inFlight at a time.
func waves(reads, inFlight int) time.Duration {
	return time.Duration((reads + inFlight - 1) / inFlight)
}

// storeReads runs a read's store reads side by side, each kind under its own
// ceiling and every read under its own bound: in sequence, a turn's atlas read
// was the sum of a dozen store round trips, 12 to 44 s on a loaded
// three-member fleet, and one slow source held the whole of it
// (crewlet/crewlet#2037).
//
// The read's context is handed to each read, never kept here: a read started
// under it ends with it.
type storeReads struct {
	wg       sync.WaitGroup
	listing  time.Duration
	listings chan struct{}
	estate   chan struct{}
}

func newStoreReads(c jsprovision.Clustered) *storeReads {
	return &storeReads{listing: ListingBound(c),
		listings: make(chan struct{}, ListingsInFlight), estate: make(chan struct{}, EstateReadsInFlight)}
}

// list starts f as a coordination listing: a listing's slot and bound.
func (r *storeReads) list(ctx context.Context, errp *error, f func(ctx context.Context) error) {
	r.read(ctx, r.listings, r.listing, errp, f)
}

// estateRead starts f as an estate read: an estate read's slot and bound.
func (r *storeReads) estateRead(ctx context.Context, errp *error, f func(ctx context.Context) error) {
	r.read(ctx, r.estate, EstateBound, errp, f)
}

// read starts f under bound, from when it takes a slot of slots, and sets
// *errp to how it went: past its bound, to an error naming the bound,
// whatever f answered.
func (r *storeReads) read(ctx context.Context, slots chan struct{}, bound time.Duration, errp *error,
	f func(ctx context.Context) error) {

	r.wg.Go(func() {
		select {
		case slots <- struct{}{}:
			defer func() { <-slots }()
		case <-ctx.Done():
		}
		bounded, cancel := context.WithTimeout(ctx, bound)
		defer cancel()
		err := f(bounded)
		if bounded.Err() != nil && ctx.Err() == nil {
			err = fmt.Errorf("not answered within its bound of %s, so this read goes without it: %w",
				bound, cmp.Or(err, ctx.Err()))
		}
		*errp = err
	})
}

// wait is every read answered.
func (r *storeReads) wait() { r.wg.Wait() }

// readRecords reads every record source this node serves through reads, each
// into the closed projections derive takes, and says how each read went. The
// reads are started here and answered by the time reads.wait returns, which
// readRecords calls.
func readRecords(ctx context.Context, reads *storeReads, src Sources, s derive.Settings, req Request,
	pushes []derive.RepoPush, pushesRead bool) (derive.Records, []Coverage) {
	w := windowAt(req.Now, s.Location())
	var (
		states               []integration.State
		statesErr            error
		ledger               map[integration.Kind]map[string]seataccess.Record
		ledgerErr            error
		leases               []coord.Lease
		leaseErr             = ErrNoSource
		listings             []coord.MCPListing
		listErr              error
		grants               []coord.OAuthGrant
		grantErr             error
		statuses             []coord.NodeStatusRecord
		statusErr            = ErrNoSource
		tests                []coord.SSHTest
		testsErr             error
		use                  []accessdomain.HostUse
		useErr               error
		models               []derive.ModelUse
		modelErr             error
		month, week          []usage.ServerToolCallsRow
		monthErr, weekErr    error
		toolServersReadable  = src.Listings != nil && src.SignIns != nil
		integrationsReadable = src.Integrations != nil
		seatAccessReadable   = src.SeatAccess != nil
		serverTestsReadable  = src.ServerTests != nil
		accessLogReadable    = src.AccessLog != nil
		usageReadable        = src.Usage != nil
	)
	if integrationsReadable {
		reads.list(ctx, &statesErr, func(ctx context.Context) (err error) {
			states, err = src.Integrations.LoadIntegrations(ctx)
			return err
		})
	}
	if seatAccessReadable {
		reads.list(ctx, &ledgerErr, func(ctx context.Context) (err error) {
			ledger, err = src.SeatAccess.AllRecords(ctx)
			return err
		})
	}
	if src.Nodes != nil {
		reads.list(ctx, &leaseErr, func(ctx context.Context) (err error) {
			leases, err = src.Nodes.ListLive(ctx, coord.ClassNode)
			return err
		})
	}
	if toolServersReadable {
		// THIS NODE'S WATCHED COPY, from memory: no store read, so no slot.
		listings, listErr = src.Listings.MCPListings(ctx)
		reads.list(ctx, &grantErr, func(ctx context.Context) (err error) {
			grants, err = src.SignIns.ListOAuthGrants(ctx, coord.MCPGrantFamily)
			return err
		})
	}
	if src.NodeStatuses != nil {
		reads.list(ctx, &statusErr, func(ctx context.Context) (err error) {
			statuses, err = src.NodeStatuses.NodeStatusRecords(ctx, coord.NodeStatusRead{MCP: true, Models: true})
			return err
		})
	}
	if serverTestsReadable {
		reads.list(ctx, &testsErr, func(ctx context.Context) (err error) {
			tests, err = src.ServerTests.ListSSHTests(ctx)
			return err
		})
	}
	if accessLogReadable {
		reads.estateRead(ctx, &useErr, func(ctx context.Context) (err error) {
			use, err = src.AccessLog.HostUse(ctx, w.week, w.month, req.Fresh)
			return err
		})
	}
	if usageReadable {
		reads.estateRead(ctx, &modelErr, func(ctx context.Context) (err error) {
			models, err = modelCalls(ctx, src.Usage, w)
			return err
		})
		if servers := s.ToolServers(); len(servers) > 0 {
			reads.estateRead(ctx, &monthErr, func(ctx context.Context) (err error) {
				month, err = src.Usage.ServerToolCalls(ctx,
					usage.ServerToolCallsQuery{From: w.month0, To: w.today, Servers: servers})
				return err
			})
			reads.estateRead(ctx, &weekErr, func(ctx context.Context) (err error) {
				week, err = src.Usage.ServerToolCalls(ctx,
					usage.ServerToolCallsQuery{From: w.weekDay, To: w.today, Servers: servers})
				return err
			})
		}
	}
	reads.wait()
	tools, toolErr := foldToolCalls(month, week), errors.Join(monthErr, weekErr)

	var r derive.Records
	var cov []Coverage
	note := func(name SourceName, err error) {
		c := Coverage{Source: name, Complete: err == nil}
		if err != nil {
			c.Reason = err.Error()
		}
		cov = append(cov, c)
	}

	if !integrationsReadable {
		note(SourceIntegrations, ErrNoSource)
	} else {
		for _, st := range states {
			r.Integrations = append(r.Integrations, derive.IntegrationStatus{Kind: st.Kind, Endpoint: st.Endpoint,
				Blocked: st.Outcome == integration.OutcomeBlocked, Failing: st.LastError != "",
				Since: cmp.Or(st.LastAttemptAt, st.SettledAt)})
		}
		note(SourceIntegrations, statesErr)
	}
	if !seatAccessReadable {
		note(SourceSeatAccess, ErrNoSource)
	} else {
		r.Holders = []derive.AccountHolder{}
		for _, kind := range integration.Kinds {
			for _, rec := range ledger[kind] {
				for lane, l := range rec.Lanes {
					r.Holders = append(r.Holders, derive.AccountHolder{Kind: kind, Seat: rec.Handle, Lane: string(lane),
						Level: l.Observed.Level, Exists: l.Observed.Exists, Enabled: l.Observed.Enabled,
						ObservedAt: l.ObservedAt})
				}
			}
		}
		note(SourceSeatAccess, ledgerErr)
	}
	switch {
	case !toolServersReadable:
		note(SourceToolServers, ErrNoSource)
	case leaseErr != nil:
		note(SourceToolServers, fmt.Errorf("a listing counts only while its node is live, and the nodes are unread: %w",
			leaseErr))
	default:
		for _, l := range coord.LiveMCPListings(listings, leases) {
			p := derive.ToolServerListing{Server: l.Server, ToolCount: len(l.Tools), At: l.At}
			if l.Info != nil {
				p.Name, p.Version = l.Info.Name, l.Info.Version
			}
			r.Listings = append(r.Listings, p)
		}
		for _, g := range grants {
			p := derive.ToolServerSignIn{Server: g.Name, Issuer: g.Issuer}
			if g.Expiry != nil {
				p.Expiry = *g.Expiry
			}
			if g.FailedAt != nil {
				p.FailedAt = *g.FailedAt
			}
			r.SignIns = append(r.SignIns, p)
		}
		note(SourceToolServers, errors.Join(listErr, grantErr))
	}
	if leaseErr != nil {
		note(SourceNodes, leaseErr)
	} else {
		// WHAT EACH NODE SAYS OF ITSELF rides its status record, counted
		// against its presence. A store that cannot answer leaves every node
		// drawn from its presence alone — its id and its broker — and says
		// the source was not read whole.
		var live map[string]coord.NodeStatusRecord
		if statusErr == nil {
			live = coord.LiveNodeStatuses(statuses, leases)
		}
		for _, lease := range leases {
			id, _ := coord.ClassNode.Name(lease.Resource)
			status, ok := live[id]
			r.Fleet = append(r.Fleet, fleetNode(lease, status.Infra))
			if !ok {
				continue
			}
			for _, m := range status.MCP {
				r.ToolHealth = append(r.ToolHealth, derive.ToolServerHealth{Server: m.Server, Failed: m.Failed,
					Waiting: m.Waiting, DownSince: m.DownSince, At: req.Now})
			}
			for _, m := range status.Models {
				p := derive.ModelHealth{Key: m.Key, LastAnswer: m.LastAnswer}
				if m.SittingOut != nil {
					p.SittingOutSince = cmp.Or(m.SittingOut.Since, req.Now)
				}
				if m.LastFailure != nil {
					p.LastFailure = m.LastFailure.At
				}
				r.Models = append(r.Models, p)
			}
		}
		if statusErr != nil {
			statusErr = fmt.Errorf("each node's status record, which says what it runs on: %w", statusErr)
		}
		note(SourceNodes, statusErr)
	}
	if !serverTestsReadable {
		note(SourceServerTests, ErrNoSource)
	} else {
		r.ServerTests = currentTests(tests, s)
		note(SourceServerTests, testsErr)
	}
	if !accessLogReadable {
		note(SourceAccessLog, ErrNoSource)
	} else {
		if useErr == nil {
			r.Commands = make([]derive.HostUse, 0, len(use))
			for _, u := range use {
				r.Commands = append(r.Commands, derive.HostUse{Host: u.Host, Seat: u.Handle, Week: u.Week,
					Month: u.Month, Last: u.Last})
			}
		}
		note(SourceAccessLog, useErr)
	}
	if !usageReadable {
		note(SourceUsage, ErrNoSource)
	} else {
		if modelErr == nil {
			r.ModelCalls = models
		}
		if toolErr == nil {
			r.ToolCalls = tools
		}
		note(SourceUsage, errors.Join(modelErr, toolErr))
	}
	switch {
	case src.Alarms == nil:
		note(SourceAlarms, ErrNoSource)
	case !src.Alarms.AlarmsEvaluated():
		note(SourceAlarms, errAlarmsUnevaluated)
	default:
		r.Alarms = standingAlarms(src.Alarms.LatestAlarms())
		note(SourceAlarms, nil)
	}
	if pushesRead {
		r.Pushes = pushes
	}
	return r, cov
}

// standingAlarms is every standing alarm about one model entry or one tool
// server, by its kind and the entry it names. An alarm's detail is the
// engine's sentence about it, and is never read: the kind says what it is.
func standingAlarms(alarms []statelog.Alarm) []derive.Alarm {
	models, servers := statelog.PerModelKinds(), statelog.PerServerKinds()
	out := []derive.Alarm{}
	for _, a := range alarms {
		var about atlas.Kind
		switch {
		case slices.Contains(models, a.Kind):
			about = atlas.KindModel
		case slices.Contains(servers, a.Kind):
			about = atlas.KindToolServer
		default:
			continue
		}
		for _, e := range a.Entries {
			out = append(out, derive.Alarm{Kind: string(a.Kind), About: about, Key: e.Key, Since: e.Since})
		}
	}
	return out
}

// currentTests is each server's test written last, of every authority's,
// against its settings as they are now: a test of an address or a key since
// changed says nothing about it.
func currentTests(tests []coord.SSHTest, s derive.Settings) []derive.ServerTest {
	newest := map[string]coord.SSHTest{}
	for _, t := range tests {
		host, ok := s.SSHHost(t.Host)
		if !ok || t.HostDigest != ssh.HostDigest(host) {
			continue
		}
		if prior, ok := newest[t.Host]; !ok || t.WrittenAfter(prior) {
			newest[t.Host] = t
		}
	}
	out := make([]derive.ServerTest, 0, len(newest))
	for _, t := range newest {
		out = append(out, derive.ServerTest{Host: t.Host, OK: t.OK, At: t.At})
	}
	return out
}

// modelCalls is each seat's model calls per entry over the month, the week's
// counted apart, read from the usage history's day rows.
func modelCalls(ctx context.Context, u Usage, w window) ([]derive.ModelUse, error) {
	rows, err := u.Spend(ctx, usage.SpendQuery{From: w.month0, To: w.today})
	if err != nil {
		return nil, err
	}
	type key struct{ entry, seat string }
	sums := map[key]*derive.ModelUse{}
	for _, row := range rows {
		if row.ProviderKey == "" || row.Calls == 0 {
			continue
		}
		k := key{row.ProviderKey, row.Handle}
		m, ok := sums[k]
		if !ok {
			m = &derive.ModelUse{Key: row.ProviderKey, Seat: row.Handle}
			sums[k] = m
		}
		m.Month += row.Calls
		if row.Day >= w.weekDay {
			m.Week += row.Calls
		}
		if day, err := period.Parse(period.Day, row.Day, w.loc); err == nil && day.Start.After(m.Last) {
			m.Last = day.Start
		}
	}
	out := make([]derive.ModelUse, 0, len(sums))
	for _, m := range sums {
		out = append(out, *m)
	}
	return out, nil
}

// foldToolCalls is each seat's calls to each tool server over the month and
// the week, from one read of every server a window: the reads do not grow
// with the servers configured.
func foldToolCalls(month, week []usage.ServerToolCallsRow) []derive.ToolUse {
	type key struct{ server, seat string }
	bySeat := map[key]*derive.ToolUse{}
	seat := func(row usage.ServerToolCallsRow) *derive.ToolUse {
		k := key{row.Server, row.Handle}
		t, ok := bySeat[k]
		if !ok {
			t = &derive.ToolUse{Server: row.Server, Seat: row.Handle}
			bySeat[k] = t
		}
		return t
	}
	for _, row := range month {
		t := seat(row)
		t.Month += row.Calls
		if row.LastAt.After(t.Last) {
			t.Last = row.LastAt
		}
	}
	for _, row := range week {
		seat(row).Week += row.Calls
	}
	out := make([]derive.ToolUse, 0, len(bySeat))
	for _, t := range bySeat {
		out = append(out, *t)
	}
	return out
}

// fleetNode is one live node as the atlas draws it: its id and how its broker
// takes part off its profile, and what its status record says of what it runs
// on. A node whose record says nothing, or is not counted yet, is still drawn,
// with nothing beyond those.
func fleetNode(lease coord.Lease, infra coord.NodeInfra) derive.FleetNode {
	id, _ := coord.ClassNode.Name(lease.Resource)
	profile := placement.FromMeta(id, lease.Meta)
	n := derive.FleetNode{ID: id, BrokerMember: profile.Broker == placement.BrokerMember,
		ExternalBroker: profile.Broker == placement.BrokerClient}
	n.Address = infra.Address
	n.BrokerServers = infra.BrokerServers
	n.ObjectsKnown = infra.ObjectsBackend != ""
	n.ObjectsS3 = infra.ObjectsBackend == string(config.ObjectBackendS3) && infra.Bucket != ""
	n.Bucket, n.Region = infra.Bucket, infra.Region
	return n
}
