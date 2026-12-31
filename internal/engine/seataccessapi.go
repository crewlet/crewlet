package engine

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"slices"
	"sync"
	"time"

	"github.com/crewlet/crewlet/internal/api/setupapi"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/integration"
	"github.com/crewlet/crewlet/internal/logging"
	"github.com/crewlet/crewlet/internal/module/host"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/seataccess"
	"github.com/crewlet/crewlet/internal/setup"
)

// The per-seat access half of the setup surface ([setupapi.Access]), composed
// from the engine's plan, ledger, vendor sessions and sync so a preview, a tab
// and a sync are one function's answers.

// optionsTTL is how long one integration's offer (each lane's levels, read live
// from the vendor) is reused: the tab rereads every second during a sync, and
// the list changes only when somebody edits a role at the vendor.
const optionsTTL = time.Minute

// optionsDeadline bounds one vendor listing, so a slow vendor makes the tab
// read the static offer rather than hang.
const optionsDeadline = 10 * time.Second

// appliedWait is how long a save's sync waits for this node to apply the
// revision the save wrote before it gives the work to the reconcile loop.
const appliedWait = 30 * time.Second

// heldRetry is how often a save's sync asks for an integration another sync
// holds. The reconcile loop sweeps every integration as the save's revision
// applies, so most saves meet it, and the tab reads as syncing, hiding what the
// loop found, until this sync has had its turn. A second is the tab's own poll.
const heldRetry = time.Second

// SeatAccessAPI is [setupapi.Access] over this engine.
type SeatAccessAPI struct {
	engine *Engine
	// fleet is the fleet's company and revision, which a save's sync waits
	// for this node to run.
	fleet func(ctx context.Context) (*config.Company, string, error)

	mu sync.Mutex
	// running is each integration's syncs this node has under way, and when
	// the first of them began.
	running map[integration.Kind]syncMark
}

// syncMark is how many syncs of one integration run here, since when.
type syncMark struct {
	since time.Time
	n     int
}

// offerCache is what was last read of each connection's offer, and the one read
// of it under way.
type offerCache struct {
	mu     sync.Mutex
	read   map[integration.Kind]offerRead
	asking map[integration.Kind]*offerAsk
	now    func() time.Time // nil is time.Now

	// changes counts how often who the agents are changed, by connection and, under
	// "", at all of them at once. A MODULE MAY LOOK AS THEM, and no revision tells: the
	// page asks at the save, and the sync after it finds the account or turns it on.
	changes map[integration.Kind]int

	// The reads under way, which [offerCache.stop] ends and waits for.
	reads  sync.WaitGroup
	closed bool
}

// offerRead is one read's offer, of one revision and of the agents' accounts as they
// were ([offerCache.accounts]). whole is that everything asked of the app was answered,
// and unbegun that this node had not begun with the module's program ([host.Unready]),
// as in its first minutes: nobody was asked, so there is no answer to let stand.
type offerRead struct {
	revision string
	accounts int
	at       time.Time
	options  []seataccess.Options
	whole    bool
	unbegun  bool
}

// offerAsk is a read under way ([Engine.shownOffers]), and what ends it.
type offerAsk struct {
	revision string
	end      context.CancelFunc
}

// clock is now; the caller holds mu.
func (c *offerCache) clock() time.Time {
	if c.now != nil {
		return c.now()
	}
	return time.Now()
}

// accounts is which accounts kind's agents have, as the count of their changes; the
// caller holds mu.
func (c *offerCache) accounts(kind integration.Kind) int { return c.changes[""] + c.changes[kind] }

// accountsChanged makes what was read of kind's offer old, or with "" of every
// connection's: it is shown until it is read again, and nothing is judged by it. A read
// under way asks as those the agents were, so it ends.
func (c *offerCache) accountsChanged(kind integration.Kind) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.changes == nil {
		c.changes = map[integration.Kind]int{}
	}
	c.changes[kind]++
	for of, ask := range c.asking {
		if kind == "" || kind == of {
			ask.end()
			delete(c.asking, of)
		}
	}
}

// keep replaces what was last read of kind, unless an account changed since that read
// began; the caller holds mu.
//
// ONE THAT HAD NOT BEGUN REPLACES NO ANSWER of the app's: what is here stays, as old as
// it was, so the next look asks again.
func (c *offerCache) keep(kind integration.Kind, read offerRead) {
	if read.accounts != c.accounts(kind) {
		return
	}
	if last, held := c.read[kind]; read.unbegun && held && !last.unbegun {
		return
	}
	if c.read == nil {
		c.read = map[integration.Kind]offerRead{}
	}
	read.at = c.clock()
	c.read[kind] = read
}

// stop ends every read under way, and starts none from then on.
func (c *offerCache) stop() {
	c.mu.Lock()
	c.closed = true
	for _, ask := range c.asking {
		ask.end()
	}
	c.mu.Unlock()
	c.reads.Wait()
}

var _ setupapi.Access = (*SeatAccessAPI)(nil)

// SeatAccessAPI builds the access routes' engine half. fleet reads the fleet's
// company (configapi's FleetCompany).
func (e *Engine) SeatAccessAPI(fleet func(ctx context.Context) (*config.Company, string, error)) *SeatAccessAPI {
	return &SeatAccessAPI{engine: e, fleet: fleet,
		running: map[integration.Kind]syncMark{}}
}

// Answer composes one integration's Agents tab.
func (a *SeatAccessAPI) Answer(ctx context.Context, q setupapi.AccessQuery) (seataccess.Answer, error) {
	answer, _, err := a.compose(ctx, q, nil)
	return answer, err
}

// LastNamed is what the ledger has of one connection's names.
func (a *SeatAccessAPI) LastNamed(ctx context.Context, c *config.Company, kind integration.Kind) (seataccess.Options, error) {
	none := seataccess.Options{Lane: seataccess.Lane(kind)}
	ledger, err := a.engine.SeatAccessLedger()
	if err != nil {
		return none, err
	}
	records, err := ledger.Records(ctx, kind)
	if err != nil {
		return none, err
	}
	return seataccess.NamedFrom(c, []seataccess.Options{none}, records)[0], nil
}

// Plan is what a draft would do, from the same composition.
func (a *SeatAccessAPI) Plan(ctx context.Context, q setupapi.AccessQuery,
	draft seataccess.Draft) (seataccess.PlanAnswer, error) {

	_, plan, err := a.compose(ctx, q, &draft)
	return plan, err
}

// compose reads the ledger and the vendor's offer once and answers the tab and,
// given a draft, its plan, both from [seataccess.Plan], as the sync is.
func (a *SeatAccessAPI) compose(ctx context.Context, q setupapi.AccessQuery,
	draft *seataccess.Draft) (seataccess.Answer, seataccess.PlanAnswer, error) {

	answer := seataccess.Answer{Kind: q.Kind, Name: seataccess.KindNameIn(q.Company, q.Kind),
		Revision: q.Revision, Unconnected: seataccess.Unconnected(q.Company, q.Kind), Seats: []seataccess.SeatAnswer{}}
	plan := seataccess.PlanAnswer{Kind: q.Kind, Revision: q.Revision, Plans: []seataccess.SeatPlan{}}
	ledger, err := a.engine.SeatAccessLedger()
	if err != nil {
		return answer, plan, err
	}
	records, err := ledger.Records(ctx, q.Kind)
	if errors.Is(err, coord.ErrUnavailable) {
		return answer, plan, fmt.Errorf("%w: %w", setupapi.ErrAccessUnavailable, err)
	}
	if err != nil {
		return answer, plan, err
	}
	store, err := a.engine.IntegrationStore()
	if err != nil {
		return answer, plan, err
	}
	state, _, err := store.LoadIntegration(ctx, q.Kind)
	if err != nil {
		return answer, plan, fmt.Errorf("%w: whether %s is being disconnected: %w", setupapi.ErrAccessUnavailable, q.Kind, err)
	}
	answer.Disconnecting = seataccess.Disconnecting(q.Company, q.Kind, state)
	vendor, registered := seataccess.VendorOf(q.Company, q.Kind)
	if q.Shown && draft == nil && !answer.Disconnecting {
		answer.Options, answer.OptionsPending = a.engine.shownOffers(ctx, q.Kind, q.Company, q.Roster, q.Revision)
	} else {
		answer.Options = a.engine.seatOffers(ctx, q.Kind, q.Company, q.Roster, q.Revision, answer.Disconnecting)
	}
	// A NAME ONCE KNOWN STAYS while the app is silent or no longer lists what it is of.
	answer.Options = seataccess.NamedFrom(q.Company, answer.Options, records)
	offers := map[seataccess.Lane]seataccess.Options{}
	for _, o := range answer.Options {
		offers[o.Lane] = o
	}
	a.mu.Lock()
	running := a.running[q.Kind]
	a.mu.Unlock()
	answer.Syncing, answer.StartedAt = running.n > 0, running.since

	elsewhere := alsoAt(ctx, q, vendor, ledger, records)

	// ONE READING OF THE FLEET'S TIME answers the whole tab: every seat's
	// plan and every lane's settling are judged at that one instant.
	fleet := a.engine.FleetTime().Pinned()
	lanes := seataccess.LanesOf(q.Kind)
	seen := map[string]bool{}
	for _, seat := range seataccess.SeatsOf(q.Company) {
		seen[seat.Handle] = true
		rec, held := records[seat.Handle]
		want := map[seataccess.Lane]seataccess.Desired{}
		for _, lane := range lanes {
			want[lane], _ = seataccess.DesiredOf(q.Company, seat.Role, lane)
		}
		sa, err := a.seatAnswer(q, vendor, registered, seat.SeatRef, want, rec, held, offers, elsewhere[seat.Handle], fleet)
		if err != nil {
			return answer, plan, err
		}
		answer.Seats = append(answer.Seats, sa)
		if draft == nil {
			continue
		}
		edits, named := draft.Seats[seat.Handle]
		if !named {
			continue
		}
		next := map[seataccess.Lane]seataccess.Desired{}
		for lane, d := range want {
			next[lane] = d
		}
		for lane, d := range edits {
			next[lane] = d.Normalized()
		}
		// ONE WAITING ON ITS MIGRATION HAS NO STEPS YET but still asks a
		// raise's step-up: the sync applies the saved setting afterwards
		// without asking anybody again.
		steps := map[seataccess.Lane][]seataccess.Step{}
		if registered {
			if steps, err = seataccess.Plan(vendor, seatInput(seat.SeatRef, next, rec, held,
				offers, fleet)); err != nil {
				return answer, plan, err
			}
		}
		for _, lane := range lanes {
			if _, edited := edits[lane]; !edited {
				continue
			}
			stepUp := seataccess.AsksStepUp(offers[lane], want[lane], next[lane])
			plan.StepUp = plan.StepUp || stepUp
			plan.Plans = append(plan.Plans, seataccess.SeatPlan{Handle: seat.Handle,
				Lane: lane, Steps: nonNilSteps(steps[lane]), StepUp: stepUp})
		}
	}
	// A SEAT THAT LEFT THE DOCUMENT WITH AN ACCOUNT STILL RECORDED is listed,
	// off, so a person can remove it.
	for _, handle := range sortedHandles(records) {
		if seen[handle] || !records[handle].Held() {
			continue
		}
		rec := records[handle]
		sa, err := a.seatAnswer(q, vendor, registered,
			seataccess.SeatRef{Handle: handle, Name: rec.Name},
			map[seataccess.Lane]seataccess.Desired{}, rec, true, offers, elsewhere[handle], fleet)
		if err != nil {
			return answer, plan, err
		}
		sa.Departed = true
		answer.Seats = append(answer.Seats, sa)
	}
	answer.SetStatuses()
	for _, rec := range records {
		for _, lr := range rec.Lanes {
			if lr.Sync != nil && lr.Sync.At.After(answer.LastSyncAt) {
				answer.LastSyncAt = lr.Sync.At
			}
		}
	}
	if draft != nil {
		// WHO WILL REVIEW WHAT ONCE SAVED (ADR-0111): a count it could not
		// take is logged and left out, never a zero.
		reviews, err := a.engine.draftReviews(ctx, q.Company, q.Roster, answer, *draft, a.engine.openWork)
		if err != nil {
			log.WarnContext(ctx, "access_plan_reviews_uncounted", "kind", string(q.Kind),
				"error", err.Error(), "detail", "the plan names no agent's open work to review")
		}
		plan.Reviews = reviews
	}
	return answer, plan, nil
}

// seatAnswer is one seat on the tab. registered is whether the company still has the
// kind: one it disconnected has no vendor to plan by.
func (a *SeatAccessAPI) seatAnswer(q setupapi.AccessQuery, vendor seataccess.Vendor,
	registered bool, ref seataccess.SeatRef, want map[seataccess.Lane]seataccess.Desired,
	rec seataccess.Record, held bool, offers map[seataccess.Lane]seataccess.Options,
	alsoAt []seataccess.OtherUse, fleet fleettime.Clock) (seataccess.SeatAnswer, error) {

	sa := seataccess.SeatAnswer{Handle: ref.Handle, Name: ref.Name,
		Lanes: map[seataccess.Lane]seataccess.LaneAnswer{}}
	steps := map[seataccess.Lane][]seataccess.Step{}
	if registered {
		var err error
		if steps, err = seataccess.Plan(vendor, seatInput(ref, want, rec, held, offers,
			fleet)); err != nil {
			return sa, err
		}
	}
	for _, lane := range seataccess.LanesOf(q.Kind) {
		lr := rec.Lanes[lane]
		observed := lr.Observed
		if observed.Credential == nil && rec.Credential != nil {
			observed.Credential = rec.Credential
		}
		d := want[lane]
		// A CREDENTIAL ISSUED AT USE is the seat's while on, though nothing
		// seals it, so its tool reads live like any other.
		if issued := seataccess.IssuedCredential(q.Kind, lane, ref.Handle, d, observed); issued != nil {
			observed.Credential = issued
		}
		tool, reason := seataccess.ToolOf(q.Company, lane, d, observed, lr.Settling, fleet)
		sa.Lanes[lane] = seataccess.LaneAnswer{
			Desired: d, Observed: observed, ObservedAt: lr.ObservedAt, Sync: lr.Sync,
			Plan: nonNilSteps(steps[lane]),
			Tool: tool, ToolReason: reason,
			Administers: seataccess.Administers(offers[lane], d),
			Box:         seataccess.BoxOf(q.Company, q.Kind, ref.Handle),
			Identity:    seataccess.IdentityOf(vendor, q.Company, ref, lane, d, observed),
			AlsoAt:      alsoAt,
		}
	}
	return sa, nil
}

// alsoAt is where else each agent has the account it has at q's connection, by handle. Not
// where the agents sign in with what a person gave: Crewlet made none of those accounts.
func alsoAt(ctx context.Context, q setupapi.AccessQuery, vendor seataccess.Vendor, ledger seataccess.Ledger,
	records map[string]seataccess.Record) map[string][]seataccess.OtherUse {

	if vendor == nil || vendor.Catalog().SignedIn {
		return nil
	}
	also, err := seataccess.AlsoAt(ctx, q.Company, q.Kind, records, ledger.Records)
	if err != nil {
		log.Log(ctx, logging.UnreadLevel(ctx), "seat_access_also_at_unread", "kind", q.Kind, "error", err,
			"detail", "the answer says of each account that it may be another connection's too")
	}
	return also
}

// seatInput is one seat's plan input from its document and ledger record, with
// each lane's current offer so a step names a live role as the vendor does,
// not by id.
func seatInput(ref seataccess.SeatRef, want map[seataccess.Lane]seataccess.Desired,
	rec seataccess.Record, held bool,
	offers map[seataccess.Lane]seataccess.Options, fleet fleettime.Clock) seataccess.SeatInput {

	// A PLAN READS ONLY LIVE GRANTS on the fleet's time, as the sync does
	// ([seataccess.DesiredAt]), every lane at one reading.
	fleet = fleet.Pinned()
	live := make(map[seataccess.Lane]seataccess.Desired, len(want))
	for lane, d := range want {
		d.Grants = seataccess.LiveGrants(d.Grants, fleet)
		live[lane] = d
	}
	in := seataccess.SeatInput{Seat: ref, Want: live, Have: map[seataccess.Lane]seataccess.Observed{},
		Options: offers}
	for lane, lr := range rec.Lanes {
		in.Have[lane] = lr.Observed
	}
	if held {
		r := rec
		in.Record = &r
	}
	return in
}

// liveOffer is a vendor's answer for a lane with the catalog's facts kept from
// base and a scoped lane's scope marked as read.
func liveOffer(base, live seataccess.Options) seataccess.Options {
	live.Rotatable = base.Rotatable
	live.Scoped, live.ScopeRequired = base.Scoped, base.ScopeRequired
	live.ScopeWords, live.Levelled, live.SignedIn = base.ScopeWords, base.Levelled, base.SignedIn
	live.ScopeLive, live.Identity = base.Scoped, base.Identity
	return live
}

// offerInput opens the session an offer is read from.
func (e *Engine) offerInput(company *config.Company, roster *org.Organization) seataccess.OpenInput {
	return seataccess.OpenInput{Config: company, Org: roster, Env: e.resolver()}
}

// shownOffers is seatOffers for an answer somebody is only shown, which never
// waits for a connected app: what was last read of it, and where nothing was, an
// offer without what the app says. pending is that a read of the connection is
// running, so the answer is worth asking for again.
//
// ONE READ OF A CONNECTION AT A TIME, started by whoever looks once the last of
// this revision is old: after [optionsTTL] if it was whole, else after
// [optionsDeadline], so that a silent app is not asked back to back, and at once
// where an agent's account changed or the module's program had not begun.
func (e *Engine) shownOffers(ctx context.Context, kind integration.Kind, company *config.Company,
	roster *org.Organization, revision string) (options []seataccess.Options, pending bool) {

	// A SERVER'S LANE ASKS NO APP, and an unsaved revision keeps nothing by.
	if _, away := company.Integrations.Connections[string(kind)]; !away || revision == "" {
		return e.seatOffers(ctx, kind, company, roster, revision, false), false
	}
	c := &e.offers
	c.mu.Lock()
	defer c.mu.Unlock()
	last, held := c.read[kind]
	if ask := c.asking[kind]; ask != nil && ask.revision != revision {
		ask.end()
		delete(c.asking, kind)
	}
	stands := optionsDeadline
	if last.whole {
		stands = optionsTTL
	}
	old := !held || last.unbegun || last.revision != revision || last.accounts != c.accounts(kind) || c.clock().Sub(last.at) >= stands
	if c.asking[kind] == nil && old && !c.closed {
		c.ask(ctx, kind, revision, func(reading context.Context) offerRead {
			return e.readOffers(reading, kind, company, roster, false)
		})
	}
	pending = c.asking[kind] != nil
	if held {
		// ANOTHER REVISION'S STANDS while this one's is read.
		return last.options, pending
	}
	return e.readOffers(ctx, kind, company, roster, true).options, pending // no app asked
}

// ask starts the read of kind's offer at revision; the caller holds mu.
func (c *offerCache) ask(ctx context.Context, kind integration.Kind, revision string,
	read func(context.Context) offerRead) {

	if c.asking == nil {
		c.asking = map[integration.Kind]*offerAsk{}
	}
	// ITS OWN END, NOT THE ASKER'S: the answer is back before the app is.
	reading, end := context.WithCancel(context.WithoutCancel(ctx))
	ask, accounts := &offerAsk{revision: revision, end: end}, c.accounts(kind)
	c.asking[kind] = ask
	c.reads.Go(func() {
		defer end()
		got := read(reading)
		c.mu.Lock()
		defer c.mu.Unlock()
		if c.asking[kind] == ask {
			delete(c.asking, kind)
		}
		// ONE THAT WAS ENDED STORES NOTHING, or an old revision's answer
		// would replace a newer one.
		if reading.Err() == nil {
			got.revision, got.accounts = revision, accounts
			c.keep(kind, got)
		}
	})
}

// seatOffers is what each of kind's lanes offers now on company, read live and
// reused for [optionsTTL] per revision while the agents' accounts stay as they were:
// the Agents tab's pickers and every write's raise ([seataccess.AsksStepUp]) judge by
// it. A lane the engine does not provision is marked external and offers no rotation.
//
// FAIL CLOSED, NEVER CACHED WHEN IT FAILED: an unanswered vendor's level lane
// offers no levels, so a turn-on or level change asks a step-up
// ([seataccess.NeedsStepUp]), and an offer not read whole is read again. An
// empty revision (a document not yet stored) is never cached.
//
// ONE THAT IS LEAVING IS NOT ASKED, since an app that never answers would hold
// back the answer that says so: what was last read of it stands, however old.
func (e *Engine) seatOffers(ctx context.Context, kind integration.Kind,
	company *config.Company, roster *org.Organization, revision string, leaving bool) []seataccess.Options {

	e.offers.mu.Lock()
	last, held := e.offers.read[kind]
	accounts := e.offers.accounts(kind)
	stands := held && last.revision == revision &&
		(leaving || last.whole && last.accounts == accounts && e.offers.clock().Sub(last.at) < optionsTTL)
	e.offers.mu.Unlock()
	if stands {
		return last.options
	}
	got := e.readOffers(ctx, kind, company, roster, leaving)
	if got.whole && revision != "" {
		got.revision, got.accounts = revision, accounts
		e.offers.mu.Lock()
		e.offers.keep(kind, got)
		e.offers.mu.Unlock()
	}
	return got.options
}

// readOffers reads seatOffers' offer, for the caller to say of which revision and
// accounts. leaving asks the app nothing.
func (e *Engine) readOffers(ctx context.Context, kind integration.Kind, company *config.Company,
	roster *org.Organization, leaving bool) offerRead {

	vendor, registered := seataccess.VendorOf(company, kind)
	provisioned := company.SeatAccessProvisioned(string(kind))
	base := seataccess.UnreadOffers(company, kind)
	got := offerRead{whole: !provisioned}
	var session seataccess.Session
	openCtx, cancel := context.WithTimeout(ctx, optionsDeadline)
	defer cancel()
	open := e.offerInput(company, roster)
	if registered && provisioned && !leaving {
		open.Reads = e.seatReads(kind, company)
		var err error
		if session, err = vendor.Open(openCtx, open); err != nil {
			session, got.unbegun = nil, host.Unready(err)
			log.Log(ctx, offerUnreadLevel(ctx, err), "seat_access_offer_unread", "kind", kind, "error", err.Error(),
				"detail", "a turn-on or a change of level asks a step-up until the vendor answers")
		}
		got.whole = session != nil
	}
	lanes := seataccess.LanesOf(kind)
	got.options = make([]seataccess.Options, 0, len(lanes))
	for _, lane := range lanes {
		o := base[lane]
		if registered {
			if spec, ok := vendor.Catalog().Lane(lane); ok {
				o.Rotatable = spec.Rotatable
			}
		}
		read := false
		if session != nil {
			if live, err := seataccess.ReadOptions(openCtx, vendor, session, open, lane); err == nil {
				o, read = liveOffer(o, live), true
			} else {
				got.whole, got.unbegun = false, got.unbegun || host.Unready(err)
				log.Log(ctx, offerUnreadLevel(ctx, err), "seat_access_offer_unread", "kind", kind,
					"lane", lane, "error", err.Error())
			}
		}
		if spender, ok := session.(seataccess.Spender); ok {
			var err error
			if o.SpendAccounts, o.SpendUnlisted, err = spender.SpendAccounts(openCtx); err != nil {
				// NO AGENT'S ACCESS DEPENDS ON IT, and an account can be typed.
				o.SpendUnlisted = spendUnlisted(company, kind, err)
				got.whole, got.unbegun = false, got.unbegun || host.Unready(err)
				log.Log(ctx, offerUnreadLevel(ctx, err), "spend_accounts_unread", "kind", kind, "error", err.Error())
			}
		}
		o.Lane = lane
		if registered && !read {
			// THE DOCUMENT'S REACH WITHOUT THE VENDOR: an offer read live
			// carries it already ([seataccess.ReadOptions]).
			o = seataccess.WithReach(o, vendor, company, roster)
		}
		if !provisioned {
			o.Rotatable = false
		}
		got.options = append(got.options, o)
	}
	return got
}

// offerUnreadLevel is [logging.UnreadLevel], and DEBUG where the program had not begun:
// nothing is at fault, and it is read again at once.
func offerUnreadLevel(ctx context.Context, err error) slog.Level {
	if host.Unready(err) {
		return slog.LevelDebug
	}
	return logging.UnreadLevel(ctx)
}

// spendUnlisted is why the accounts agents spend in could not be listed, in whole sentences
// for a person: the vendor's own word where it said no, else that it did not answer.
func spendUnlisted(company *config.Company, kind integration.Kind, err error) string {
	if no, refused := seataccess.RefusalOf(err); refused {
		return no.Said + ". " + no.Remedy + "."
	}
	d, _ := company.Connected(string(kind))
	return d.Title + " did not list its accounts just now."
}

// SeatAccessRaises is every agent seat's lane a write from prior to next raises
// to an administration grant, or cannot be shown not to
// ([seataccess.RaisesBetween]): what the config surface asks a fresh step-up
// for (D10). priorRevision is prior's stored revision.
//
// JUDGED ON THE CONNECTION THE WRITE LEAVES: prior's offer where integrations
// are unchanged, next's where one changes, since the next sync grants there.
// An unreadable offer fails closed.
func (e *Engine) SeatAccessRaises(ctx context.Context, prior *config.Company,
	priorRevision string, next *config.Company) []seataccess.Raise {

	company, revision := next, ""
	if prior != nil && reflect.DeepEqual(prior.Integrations, next.Integrations) {
		company, revision = prior, priorRevision
	}
	return seataccess.RaisesBetween(prior, next, func(kind integration.Kind) map[seataccess.Lane]seataccess.Options {
		roster, err := company.Organization()
		if err != nil {
			return seataccess.UnreadOffers(company, kind)
		}
		out := map[seataccess.Lane]seataccess.Options{}
		for _, o := range e.seatOffers(ctx, kind, company, roster, revision, false) {
			out[o.Lane] = o
		}
		return out
	})
}

// Sync starts one integration's sync.
//
// AN ASK IS TAKEN NOW, under the kind's lease, so a person asking during
// another sync is told so rather than queued. A SAVE'S SYNC waits until this
// node applies the saved revision, since the sync reads the company this node
// runs; one not applied in time is left to the reconcile loop, which sweeps
// every integration when a revision applies. The one after a trip waits as a
// save's does, since nobody can come back a second time.
func (a *SeatAccessAPI) Sync(ctx context.Context, req setupapi.AccessSync) error {
	asks := map[string]seataccess.Ask{}
	var handles []string
	for _, s := range req.Asks {
		ask := asks[s.Handle]
		ask.Rotate = ask.Rotate || s.Ask.Rotate
		ask.Remove = ask.Remove || s.Ask.Remove
		ask.Reenable = ask.Reenable || s.Ask.Reenable
		ask.Back = ask.Back || s.Ask.Back
		ask.Brought = ask.Brought || s.Ask.Brought
		if s.Lane != "" {
			ask.Lane = s.Lane
		}
		asks[s.Handle] = ask
		if !slices.Contains(handles, s.Handle) {
			handles = append(handles, s.Handle)
		}
	}
	for _, handle := range req.Handles {
		if !slices.Contains(handles, handle) {
			handles = append(handles, handle)
		}
	}
	if !req.AfterSave {
		return a.syncNow(context.WithoutCancel(ctx), req.Kind, req.By, asks, handles, req.Then)
	}
	// MARKED BEFORE THE ANSWER IS READ, so the save's answer already shows a
	// sync, and held through the follow-up.
	a.mark(req.Kind, true)
	go func() {
		defer a.mark(req.Kind, false)
		detached := context.WithoutCancel(ctx)
		if a.syncAfterApply(detached, req, asks) && req.Then != nil {
			req.Then(detached)
		}
	}()
	return nil
}

// syncNow runs one sync under the kind's lease, bounded as a pass is, and then
// its follow-up ([setupapi.AccessSync.Then]) wherever the sync ran.
//
// THE FOLLOW-UP IS DETACHED and holds the syncing mark, so the person is
// answered once the seat's sync is done and the tab reads as syncing until the
// follow-up ends.
func (a *SeatAccessAPI) syncNow(ctx context.Context, kind integration.Kind, by iam.Actor,
	asks map[string]seataccess.Ask, handles []string, then func(context.Context)) error {

	detached := context.WithoutCancel(ctx)
	ctx, cancel := context.WithTimeout(ctx, setup.PassDeadline)
	defer cancel()
	a.mark(kind, true)
	defer a.mark(kind, false)
	// DEFERRED AFTER THE MARK, so it runs first and the integration never
	// reads idle between the sync and its follow-up.
	ran := false
	defer func() {
		if !ran || then == nil {
			return
		}
		a.mark(kind, true)
		go func() {
			defer a.mark(kind, false)
			then(detached)
		}()
	}()
	report, err := a.engine.SyncSeatAccess(ctx, kind, by, asks, handles)
	switch {
	case errors.Is(err, ErrSeatAccessBusy):
		return fmt.Errorf("%w: %w", setupapi.ErrAccessSyncInFlight, err)
	case errors.Is(err, seataccess.ErrStillOn):
		return err
	case errors.Is(err, coord.ErrUnavailable):
		return fmt.Errorf("%w: %w", setupapi.ErrAccessUnavailable, err)
	case errors.Is(err, integration.ErrNotConfigured):
		return nil
	case err != nil:
		// THE LANE'S RECORD SAYS WHAT FAILED (reason and remedy), which the
		// tab reads back, so the request is answered rather than refused.
		log.WarnContext(ctx, "seat_access_sync_failed", "kind", kind, "error", err.Error(),
			"by", by.Name)
		ran = true
		return nil
	}
	log.InfoContext(ctx, "seat_access_synced", "kind", kind, "findings",
		len(report.Findings), "by", by.Name)
	ran = true
	return nil
}

// syncAfterApply waits for this node to run the saved revision, then syncs, as
// soon as no other sync holds the integration ([heldRetry]). It reports whether the sync ran, which is
// when a follow-up is owed; a sync left to the reconcile loop gets the loop's
// own pass.
func (a *SeatAccessAPI) syncAfterApply(ctx context.Context, req setupapi.AccessSync, asks map[string]seataccess.Ask) bool {
	if err := a.waitApplied(ctx, req.Kind); err != nil {
		log.InfoContext(ctx, "seat_access_sync_deferred", "kind", req.Kind,
			"revision", req.Revision, "detail", err.Error())
		return false
	}
	if req.Company {
		return true
	}
	// NO SYNC HOLDS IT LONGER than a pass may run, so one still held then is
	// held by others in turn, each of which reads the saved revision.
	for waited := time.Duration(0); waited <= setup.PassDeadline; waited += heldRetry {
		passCtx, cancel := context.WithTimeout(ctx, setup.PassDeadline)
		report, err := a.engine.SyncSeatAccess(passCtx, req.Kind, req.By, asks, req.Handles)
		cancel()
		switch {
		case errors.Is(err, ErrSeatAccessBusy):
			select {
			case <-ctx.Done():
				return false
			case <-time.After(heldRetry):
			}
			continue
		case errors.Is(err, integration.ErrNotConfigured):
			return false
		case err != nil:
			log.WarnContext(ctx, "seat_access_sync_failed", "kind", req.Kind,
				"revision", req.Revision, "error", err.Error(), "by", req.By.Name)
			return true
		}
		log.InfoContext(ctx, "seat_access_synced", "kind", req.Kind,
			"revision", req.Revision, "findings", len(report.Findings), "by", req.By.Name)
		return true
	}
	log.InfoContext(ctx, "seat_access_sync_deferred", "kind", req.Kind,
		"revision", req.Revision, "detail", "another sync held the integration; the "+
			"reconcile loop takes the saved revision on its next pass")
	return false
}

// waitApplied waits until this node runs the fleet's setting for every seat of
// kind, and the company's own where kind is a connection to a module, or
// [appliedWait] passes.
func (a *SeatAccessAPI) waitApplied(ctx context.Context, kind integration.Kind) error {
	fleet, _, err := a.fleet(ctx)
	if err != nil {
		return err
	}
	want, connected := settingsOf(fleet, kind), fleet.Integrations.Connections[string(kind)]
	deadline := time.Now().Add(appliedWait)
	for {
		if running := a.engine.Company(); running != nil &&
			equalSettings(settingsOf(running.Config, kind), want) &&
			reflect.DeepEqual(running.Config.Integrations.Connections[string(kind)], connected) {
			return nil
		}
		if time.Now().After(deadline) {
			return errors.New("this node has not applied the saved revision yet; the " +
				"reconcile loop takes it when it does")
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(250 * time.Millisecond):
		}
	}
}

// seatSettings is what the document says of one agent at an integration: its
// setting on each lane, and its answers at a connected module.
type seatSettings struct {
	lanes   map[seataccess.Lane]seataccess.Desired
	answers map[string]any
}

// settingsOf is every agent seat's settings at kind.
func settingsOf(c *config.Company, kind integration.Kind) map[string]seatSettings {
	out := map[string]seatSettings{}
	for _, seat := range seataccess.SeatsOf(c) {
		lanes := map[seataccess.Lane]seataccess.Desired{}
		for _, lane := range seataccess.LanesOf(kind) {
			d, _ := seataccess.DesiredOf(c, seat.Role, lane)
			lanes[lane] = d.Normalized()
		}
		out[seat.Handle] = seatSettings{lanes, seat.Role.Integrations.Connections[string(kind)].Settings}
	}
	return out
}

func equalSettings(a, b map[string]seatSettings) bool {
	if len(a) != len(b) {
		return false
	}
	for handle, held := range a {
		other, ok := b[handle]
		if !ok || len(other.lanes) != len(held.lanes) || !reflect.DeepEqual(other.answers, held.answers) {
			return false
		}
		for lane, d := range held.lanes {
			o := other.lanes[lane]
			if d.Enabled != o.Enabled || !d.SameAccess(o) || d.Identity != o.Identity {
				return false
			}
		}
	}
	return true
}

func (a *SeatAccessAPI) mark(kind integration.Kind, on bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	m := a.running[kind]
	if on {
		if m.n == 0 {
			m.since = time.Now().UTC()
		}
		m.n++
		a.running[kind] = m
		return
	}
	if m.n--; m.n <= 0 {
		delete(a.running, kind)
		return
	}
	a.running[kind] = m
}

func nonNilSteps(steps []seataccess.Step) []seataccess.Step {
	if steps == nil {
		return []seataccess.Step{}
	}
	return steps
}

func sortedHandles[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}
