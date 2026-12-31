package seataccess

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/integration"
	"github.com/crewlet/crewlet/internal/logging"
	"github.com/crewlet/crewlet/internal/provision"
)

// SyncInput is one kind's sync: which vendor, the document, the ledger, and
// where minted credentials are sealed.
type SyncInput struct {
	Vendor Vendor
	Open   OpenInput
	Ledger Ledger

	// Sink seals minted credentials. NIL IS A DRY RUN, as it is for every
	// pass: the vendor is read back and the ledger's observed state
	// refreshed, and nothing is changed at the vendor. It reports of each seat
	// what a writing sync does, from what the last one left ([syncer.looked]).
	Sink provision.TokenSink

	// Pass identifies this sync, recorded on every account it creates.
	Pass string

	// By is who the sync runs for, recorded on every credential it seals.
	By string

	// Asks are one-offs a person asked for, by handle.
	Asks map[string]Ask

	// Handles limits the sync to these seats; empty is every seat.
	Handles []string

	// Disconnect is a sync for an integration being disconnected: every
	// seat is off whatever the document says, so each account is disabled
	// and its credential revoked, and removed where Asks says so.
	Disconnect bool

	// Now is the clock a record is dated on; nil is the wall clock in UTC.
	Now func() time.Time

	// Fleet is the fleet's time a seat's grants are judged live on (the
	// engine's FleetTime), so a grant leaves the credential before any node
	// would stop honouring it. Required.
	Fleet fleettime.Clock

	// OnDrift is told of every drift a sync restored (D2), for the
	// drift_restored event. Nil records none.
	OnDrift func(ctx context.Context, d DriftRestored)
}

// DriftRestored is one setting a sync put back after somebody changed it at
// the vendor (D2): the vendor's value before, the document's after.
type DriftRestored struct {
	Kind   integration.Kind
	Lane   Lane
	Handle string
	Before Desired
	After  Desired
	At     time.Time
}

// SyncReport is what a sync left: each seat's ledger record, and the findings
// for the integration's status in the shared vocabulary.
type SyncReport struct {
	Records  map[string]Record
	Findings []integration.Finding

	// Away is the fault that the vendor itself was behind ([integration.Plain.Away]) as a seat
	// was read or a step taken, nil where there was none and where it showed the account of
	// another. NO FINDING SAYS IT OF THE SEAT: it is no agent's, and a person can do nothing
	// about it.
	Away error
}

var log = logging.Get("seataccess")

// Sync holds the vendor to the document for every seat at one kind: it reads
// the vendor back, plans each seat with [Plan]'s rules, takes the steps,
// seals what was minted, and records the outcome in the ledger.
//
// An error is a fault the whole kind shares (the vendor could not be opened
// or read, the ledger could not be read or written); a failure confined to one
// seat is that seat's finding and its lane's sync result, and the next seat is
// synced regardless. A vendor refusing the company itself at Open (a
// [*Refusal]) is one finding on the integration, not an error. An error
// wrapping [integration.ErrNotConfigured] is a company that does not provision
// this vendor.
func Sync(ctx context.Context, in SyncInput) (SyncReport, error) {
	if in.Vendor == nil || in.Ledger == nil {
		return SyncReport{}, errors.New("seataccess: a sync needs its vendor and the ledger")
	}
	if in.Fleet.IsZero() {
		return SyncReport{}, errors.New("seataccess: a sync judges grants on the fleet's time; " +
			"set SyncInput.Fleet to the engine's FleetTime()")
	}
	if in.Open.Config == nil {
		return SyncReport{}, integration.ErrNotConfigured
	}
	cat := in.Vendor.Catalog()
	kind := cat.Kind
	now := in.Now
	if now == nil {
		now = func() time.Time { return time.Now().UTC() }
	}
	refs, err := in.Open.Config.References()
	if err != nil {
		return SyncReport{}, fmt.Errorf("seataccess: %s: %w", kind, err)
	}
	sess, err := in.Vendor.Open(ctx, in.Open)
	if r, ok := RefusalOf(err); ok {
		return refusedWhole(r), nil
	}
	if err != nil {
		return SyncReport{}, fmt.Errorf("seataccess: open %s: %w", kind, err)
	}
	records, err := in.Ledger.Records(ctx, kind)
	if err != nil {
		return SyncReport{}, fmt.Errorf("seataccess: read the %s ledger: %w", kind, err)
	}
	records = sinceTrips(records, kind, in.Asks, now())
	seats := map[string]Seat{}
	for _, seat := range SeatsOf(in.Open.Config) {
		seats[seat.Handle] = seat
	}
	handles := syncHandles(seats, records, in.Handles)
	observeSeats := make([]SeatRef, 0, len(handles))
	for _, h := range handles {
		if seat, ok := seats[h]; ok {
			observeSeats = append(observeSeats, seat.SeatRef)
		} else {
			observeSeats = append(observeSeats, SeatRef{Handle: h, Name: records[h].Name})
		}
	}
	obs, err := sess.Observe(ctx, ObserveInput{Seats: observeSeats, Records: records, Fleet: in.Fleet, Disconnect: in.Disconnect})
	unread, partial := errors.AsType[SeatFaults](err)
	if r, ok := RefusalOf(err); ok && !partial {
		return refusedWhole(r), nil
	}
	if err != nil && !partial {
		return SyncReport{}, fmt.Errorf("seataccess: read %s back: %w", kind, err)
	}
	// THE NODE'S CLOCK IS READ BEFORE THE FLEET'S IS PINNED: a step's settling
	// is converted as Until − now on these readings ([syncer.settlingOf]), so
	// the pin, read after, only moves it later than the write plus its window.
	passNow := now()
	passFleet := in.Fleet.Pinned()
	s := &syncer{
		in: in, cat: cat, kind: kind, sess: sess, refs: refs, now: passNow, fleet: passFleet,
		options: map[Lane]Options{}, records: records, there: shown(obs, unread),
		report: SyncReport{Records: map[string]Record{}},
	}
	for _, h := range handles {
		if err := ctx.Err(); err != nil {
			return s.report, err
		}
		seat, inDoc := seats[h]
		if fault, ok := unread[h]; ok {
			if err := s.unread(ctx, h, seat, inDoc, records[h], fault); err != nil {
				return s.report, err
			}
			continue
		}
		if err := s.seat(ctx, h, seat, inDoc, records[h], obs[h]); err != nil {
			return s.report, err
		}
	}
	if f, ok := sess.(Finisher); ok && !in.Disconnect {
		if err := f.Finish(ctx, s.working(unread)); err != nil {
			return s.report, err
		}
	}
	if r, ok := sess.(Reporter); ok {
		s.report.Findings = append(s.report.Findings, r.Findings()...)
	}
	return s.report, nil
}

// shown reports whether obs has an account of a seat that was read.
func shown(obs map[string]map[Lane]Observed, unread SeatFaults) bool {
	for h, lanes := range obs {
		if _, faulty := unread[h]; !faulty && anyExists(lanes) {
			return true
		}
	}
	return false
}

// working is the record of each seat whose account works now, as far as this sync
// could read it: what a [Finisher] is handed.
func (s *syncer) working(unread SeatFaults) map[string]Record {
	out := map[string]Record{}
	for h, rec := range s.report.Records {
		if _, faulty := unread[h]; faulty || rec.Account == nil || rec.Account.State != AccountActive {
			continue
		}
		on, settling := false, false
		for _, lr := range rec.Lanes {
			on = on || lr.Observed.Exists && lr.Observed.Enabled && !lr.Observed.CredentialGone
			settling = settling || lr.Settling.active(s.fleet)
		}
		if on && !settling {
			out[h] = rec
		}
	}
	return out
}

// sinceTrips is what the ledger can still say of the seats that somebody came back for
// ([Ask.Back]), and every other record as it is.
func sinceTrips(records map[string]Record, kind integration.Kind, asks map[string]Ask, now time.Time) map[string]Record {
	out := map[string]Record{}
	maps.Copy(out, records)
	for h, ask := range asks {
		if !ask.Back {
			continue
		}
		rec := out[h]
		rec.Kind, rec.Handle = kind, h
		if ask.Brought {
			rec.Credential = nil
		}
		if !rec.Held() {
			rec.Tried = now
		}
		out[h] = rec
	}
	return out
}

// syncHandles is every seat a sync visits: the document's agents and every
// seat the ledger still records, limited to only where that is set, sorted.
func syncHandles(seats map[string]Seat, records map[string]Record, only []string) []string {
	set := map[string]bool{}
	for h := range seats {
		set[h] = true
	}
	for h := range records {
		set[h] = true
	}
	out := slices.Sorted(maps.Keys(set))
	if len(only) == 0 {
		return out
	}
	return slices.DeleteFunc(out, func(h string) bool { return !slices.Contains(only, h) })
}

// syncer is one kind's sync in progress.
type syncer struct {
	in      SyncInput
	cat     Catalog
	kind    integration.Kind
	sess    Session
	refs    config.VariableReferences
	now     time.Time
	fleet   fleettime.Clock // the pass's one reading of the fleet's time, as now is of the node's clock
	options map[Lane]Options
	report  SyncReport
	// records is every seat's record of the kind as the pass began, so an
	// identity another seat keeps is refused, and a record the ledger refuses
	// for its size falls back to its seat's ([syncer.put]).
	records map[string]Record
	// there is whether the vendor showed this pass anybody's account, so that it
	// is no vendor out of reach.
	there bool
}

// seat syncs one seat. An error is a fault the kind shares.
func (s *syncer) seat(
	ctx context.Context, h string, seat Seat, inDoc bool, rec Record, got map[Lane]Observed,
) error {
	if rec.Handle == "" {
		rec = Record{Kind: s.kind, Handle: h}
	}
	if inDoc {
		rec.Name = seat.Name
	}
	// ITS OWN LANES, so the record the pass read stays as read.
	rec.Lanes = maps.Clone(rec.Lanes)
	if rec.Lanes == nil {
		rec.Lanes = map[Lane]LaneRecord{}
	}
	ref := SeatRef{Handle: h, Name: rec.Name}
	lanes := LanesOf(s.kind)
	want := map[Lane]Desired{}
	if inDoc && !s.in.Disconnect {
		for _, lane := range lanes {
			d, _ := DesiredAt(s.in.Open.Config, seat.Role, lane, s.fleet)
			want[lane] = s.cat.accountFor(lane, d)
		}
	}
	// AN ACCOUNT THE VENDOR SHOWS ON IS ACTIVE, whoever turned it on: a
	// disabled state the ledger kept from an earlier off would otherwise
	// credit this engine with a later off made by hand, and turn it back on
	// against D3.
	if rec.Account != nil && rec.Account.State == AccountDisabled && anyEnabled(got) {
		rec.Account.State = AccountActive
	}
	have := observedFor(lanes, got, rec, s.now)
	s.adopt(&rec, want, have)

	// THE VENDOR SHOWS THE ACCOUNT GONE: its sealed credential is dead and is
	// cleared, then the record is closed, and a seat that is on is created
	// afresh by the plan below. CLOSED ONLY ONCE CLEARED: a closed record is
	// not visited for its credential again, so one closed first would leave
	// a dead value sealed for good after a failed clear. So a dry run, which
	// clears nothing, closes none.
	if rec.Held() && !anyExists(have) && s.in.Sink != nil {
		if err := s.forget(ctx, &rec, s.cat.Credentials); err != nil {
			s.faultAll(&rec, lanes, VerbRevoke, err)
			return s.put(ctx, rec)
		}
		rec.Account.State = AccountClosed
	}

	// DEFENCE IN DEPTH: never seal into a name something else reads. Only
	// the steps that seal are refused: turning the agent off, which takes
	// access away and clears nothing another reader holds ([Forgettable]),
	// goes ahead.
	var sharedFailure *Failure
	if refusal := SharedRefusal(s.cat, h, s.refs); refusal != nil {
		sharedFailure = s.failureOf(h, Step{Verb: VerbMint}, refusal)
	}

	// A LEVEL OR SCOPE THE VENDOR DOES NOT OFFER is a finding, never a
	// silent fallback: the lane is left as it is until the document names one
	// the vendor has.
	blocked, unread := map[Lane]*Failure{}, map[Lane]bool{}
	for _, lane := range lanes {
		d := want[lane]
		if !d.Enabled {
			continue
		}
		f, offerErr := s.offered(ctx, lane, d)
		if _, refused := RefusalOf(offerErr); refused {
			// A PERSON'S TO FIX, and it stops only who is on: one that is off
			// needs nothing of what is offered.
			f, unread[lane] = s.failureOf(h, Step{Verb: VerbObserve}, offerErr), true
		} else if offerErr != nil {
			return offerErr
		}
		if f != nil {
			blocked[lane] = f
			continue
		}
		want[lane] = s.grantable(h, lane, d)
	}

	var removed bool
	held := map[Lane]bool{}
	err := walk(s.in.Vendor, SeatInput{
		Seat: ref, Want: want, Have: have, Record: &rec, Ask: s.in.Asks[h],
		Options: s.options,
	}, func(lane Lane, w Desired, hv Observed, steps []Step) laneEffect {
		f, kind := blocked[lane], integration.FindingUnknownTier
		switch {
		case f != nil && unread[lane]:
			kind = integration.FindingIdentityFailed
		case f != nil:
		case sharedFailure != nil && slices.ContainsFunc(steps, func(st Step) bool { return st.Op.Seals() }):
			f, kind = sharedFailure, integration.FindingIdentityFailed
		case w.Enabled && !s.fits(rec, lane, w, hv, steps, GrantWordsOf(s.options[lane], want[lane])):
			// A LANE WHOSE RECORD WOULD OUTGROW ITS KEY takes no step: a step
			// whose record cannot be kept is one the next pass cannot tell from a
			// change made by hand. A lane going off is never held, since taking
			// access away is what a person asked for.
			f, kind = s.outgrown(h, lane, want[lane]), integration.FindingIdentityFailed
			held[lane] = true
		}
		if s.in.Sink == nil {
			s.looked(&rec, lane, w, hv, steps, f, kind)
			return laneEffect{}
		}
		if f != nil {
			s.finish(&rec, lane, w, hv, SyncResult{At: s.now, Outcome: OutcomeFailed, Steps: []StepOutcome{}, Error: f})
			s.finding(kind, h, f)
			return laneEffect{}
		}
		eff := s.take(ctx, &rec, ref, lane, w, hv, steps)
		removed = removed || eff.removed
		return eff
	})
	if err != nil {
		return fmt.Errorf("seataccess: plan %s for %s: %w", s.kind, h, err)
	}
	// THE VENDOR'S NAMES FOR THE GRANT, as this pass read its offer, so a turn
	// names the level as the vendor does without asking the vendor.
	for _, lane := range lanes {
		lr, kept := rec.Lanes[lane]
		if !kept {
			continue
		}
		offer, read := s.options[lane]
		if !read {
			offer = Options{Lane: lane}.namedFrom(s.records)
		}
		if s.in.Sink != nil && read && want[lane].Enabled && !held[lane] {
			lr.Words = GrantWordsOf(offer, want[lane])
		}
		lr.Shown = shownWords(offer, lr)
		rec.Lanes[lane] = lr
	}
	if removed {
		if err := s.forget(ctx, &rec, s.cat.Credentials); err != nil {
			s.faultAll(&rec, lanes, VerbRemove, err)
			return s.put(ctx, rec)
		}
	}
	s.leftover(&rec, ref, inDoc, want)
	// A RECORD WITH NOTHING LEFT TO REPORT OR REACH GOES: a removed account's,
	// and that of a seat that left the document, whose account is gone. One stays
	// while an identity of the seat's own is kept or waits for its revoke, or
	// something of it is left at the vendor: the record is what says so.
	done := removed || !inDoc && !rec.Held()
	if done && len(rec.Leftovers) == 0 {
		if err := s.in.Ledger.Drop(ctx, s.kind, h); err != nil {
			return fmt.Errorf("seataccess: drop %s's %s record: %w", h, s.kind, err)
		}
		return nil
	}
	return s.put(ctx, rec)
}

// leftoverFor is how long a person is told of a [Leftover]. A week has a day in it
// on which somebody looks at the integrations, and what they took away meanwhile
// is not told of for much longer.
const leftoverFor = 7 * 24 * time.Hour

// leftover tells of what the seat's record says is left at the vendor, and forgets
// each once its time is over, and all once the seat is on again, whose sync sees to
// them anew.
func (s *syncer) leftover(rec *Record, ref SeatRef, inDoc bool, want map[Lane]Desired) {
	for _, d := range want {
		if d.Enabled {
			rec.Leftovers = nil
			return
		}
	}
	clock := SettleClock(s.fleet)
	rec.Leftovers = slices.DeleteFunc(slices.Clone(rec.Leftovers), func(l Leftover) bool { return l.Until.Passed(clock) })
	for _, left := range rec.Leftovers {
		said := left.Said
		if !inDoc {
			said = ref.Label() + " has left the company. " + said // no other word on the page names them
		}
		s.report.Findings = append(s.report.Findings, integration.Finding{
			Kind: integration.FindingRegistrationOrphaned, Subject: ref.Handle, Title: left.Title,
			Detail: said, Remedy: left.Remedy, ActionURL: left.ActionURL,
		})
	}
}

// unread records a seat the vendor could not read: a fault on each of its
// lanes, which the next pass retries, with its account and its last
// observation left as the ledger holds them. Nothing is planned or taken for
// it, because a plan drawn from no answer would act on a guess.
func (s *syncer) unread(ctx context.Context, h string, seat Seat, inDoc bool, rec Record, err error) error {
	if rec.Handle == "" {
		rec = Record{Kind: s.kind, Handle: h}
	}
	if inDoc {
		rec.Name = seat.Name
	}
	// ITS OWN LANES, so the record the pass read stays as read.
	rec.Lanes = maps.Clone(rec.Lanes)
	if rec.Lanes == nil {
		rec.Lanes = map[Lane]LaneRecord{}
	}
	f := s.failureOf(h, Step{Verb: VerbObserve}, err)
	if s.away(err) && (s.in.Sink == nil || len(s.in.Handles) == 0) {
		// ITS RECORD STAYS AS IT WAS READ LAST, since nothing was learned of the seat. A sync
		// that somebody asked for on its row says below what came of that.
		s.report.Records[h] = rec
		return nil
	}
	if s.in.Sink == nil {
		// A DRY RUN keeps the last sync's result, and still says the seat
		// could not be read: on the integration, since the seat's record
		// does not carry it.
		s.report.Findings = append(s.report.Findings, seatFinding(integration.FindingIdentityFailed, h, f, false))
		s.report.Records[h] = rec
		return nil
	}
	s.failAll(&rec, LanesOf(s.kind), f)
	return s.put(ctx, rec)
}

// adopt records, rather than duplicates, what the vendor already holds for a
// seat the ledger has no account for: an account under the engine's naming (one
// made before the ledger existed), where the seat is on; and a credential
// sealed outside the sync (what a person brought back from a trip), wherever it
// is found. Where the account is whoever the credential signs in as, the record
// follows it ([Catalog.SignedIn]). One a create left behind unanswered is the
// engine's own, so it is recorded for a seat that is off by now as well, which
// takes it away.
func (s *syncer) adopt(rec *Record, want map[Lane]Desired, have map[Lane]Observed) {
	on := false
	for _, d := range want {
		on = on || d.Enabled
	}
	for _, lane := range LanesOf(s.kind) {
		o := have[lane]
		if !o.Exists {
			continue
		}
		switch {
		case !on && rec.Tried.IsZero() || o.AccountID == "":
		case !rec.Held():
			created := o.CreatedAt
			if created.IsZero() {
				created = s.now
			}
			rec.Account = &Account{
				ID: o.AccountID, Name: o.Account, Also: o.Also, CreatedAt: created,
				CreatedByPass: s.in.Pass, State: AccountActive, Adopted: rec.Tried.IsZero(),
			}
		case s.cat.SignedIn:
			account := *rec.Account
			account.ID, account.Name, account.Also = o.AccountID, o.Account, o.Also
			rec.Account = &account
		case s.cat.Looks && o.AccountID == rec.Account.ID:
			account := *rec.Account
			account.Name, account.Also = firstNonEmpty(o.Account, account.Name), o.Also
			rec.Account = &account
		}
		if rec.Credential == nil && o.Credential != nil && (o.Credential.Variable != "" || len(s.cat.Credentials) > 0) {
			cred := *o.Credential
			if cred.Variable == "" {
				cred.Variable = s.cat.SinkName(s.cat.Credentials[0], rec.Handle)
			}
			if cred.Source == "" {
				// SEALED OUTSIDE THE SYNC, BY THE ENGINE all the same (what
				// somebody brought back from a trip): minted, not handed in.
				cred.Source = CredentialMinted
			}
			if s.in.Asks[rec.Handle].Brought {
				cred.By = s.in.By // who is back with it, since the sync after them runs for them
			}
			rec.Credential = &cred
		}
	}
	// THE VENDOR WAS READ, so whatever came of a create is known now.
	rec.Tried = time.Time{}
}

// put records the seat's record, each word in it held to its bound
// ([Record.bounded]), and reports it.
//
// A RECORD PAST ITS CLASS is the seat's failure, never the pass's: the record
// the pass read is kept with the failure on each lane, so the seat's row says
// why, and the kind's other seats are still synced. One the ledger cannot
// keep even so (an older build's, past the class) is left as it is.
func (s *syncer) put(ctx context.Context, rec Record) error {
	rec = rec.bounded()
	err := s.in.Ledger.Put(ctx, rec)
	if less, had := rec.showingNoNames(); had && errors.Is(err, coord.ErrValueTooLarge) {
		// THE NAMES OF WHAT THE VENDOR SHOWED go before anything else does:
		// they only spare a reader an id.
		rec = less
		err = s.in.Ledger.Put(ctx, rec)
	}
	if errors.Is(err, coord.ErrValueTooLarge) {
		kept, _ := s.records[rec.Handle].showingNoNames()
		kept.Kind, kept.Handle, kept.Name = rec.Kind, rec.Handle, rec.Name
		if kept.Lanes == nil {
			kept.Lanes = map[Lane]LaneRecord{}
		}
		s.failAll(&kept, LanesOf(s.kind), &Failure{Step: VerbScope, Actor: ByYou,
			Said: fmt.Sprintf("%s's record of its %s access outgrew what its ledger holds, so this "+
				"sync's changes to it are not recorded", rec.Handle, KindNameIn(s.in.Open.Config, s.kind)),
			Remedy: "Narrow its access on the integration's Agents tab"})
		rec = kept.bounded()
		if err = s.in.Ledger.Put(ctx, rec); errors.Is(err, coord.ErrValueTooLarge) {
			return nil
		}
	}
	if err != nil {
		return fmt.Errorf("seataccess: record %s's %s account: %w", rec.Handle, s.kind, err)
	}
	s.report.Records[rec.Handle] = rec
	return nil
}

// offered is the failure for a lane whose level or scope the vendor does not
// offer now, or nil.
func (s *syncer) offered(ctx context.Context, lane Lane, d Desired) (*Failure, error) {
	spec, ok := s.cat.Lane(lane)
	if !ok || (!spec.Levels && !spec.Scoped && !spec.Grants) {
		return nil, nil
	}
	if spec.ScopeRequired && len(d.Scope) == 0 {
		// NOTHING TO REACH, judged before the vendor is asked anything.
		return &Failure{
			Step: VerbScope, Actor: ByYou, Unasked: true,
			Said:   fmt.Sprintf("no %s scope is chosen for this agent, so it can reach nothing", LaneNameIn(s.in.Open.Config, lane)),
			Remedy: "Choose at least one on the integration's Agents tab",
		}, nil
	}
	opts, ok := s.options[lane]
	if !ok {
		var err error
		if opts, err = ReadOptions(ctx, s.in.Vendor, s.sess, s.in.Open, lane); err != nil {
			return nil, fmt.Errorf("seataccess: read what %s offers: %w", LaneNameIn(s.in.Open.Config, lane), err)
		}
		opts = opts.namedFrom(s.records)
		s.options[lane] = opts
	}
	if spec.Levels {
		_, _, offered := opts.Level(d.Level)
		switch {
		case d.Level == "":
			return &Failure{
				Step: VerbGrant, Actor: ByYou, Unasked: true,
				Said:   fmt.Sprintf("no %s access is set for this agent", LaneNameIn(s.in.Open.Config, lane)),
				Remedy: "Choose its access on the integration's Agents tab",
			}, nil
		case !offered:
			return &Failure{
				Step: VerbGrant, Actor: ByYou, Unasked: true,
				Said:   fmt.Sprintf("%s does not offer the access %q any more", LaneNameIn(s.in.Open.Config, lane), opts.LevelName(d.Level)),
				Remedy: "Choose one it offers on the integration's Agents tab",
			}, nil
		}
	}
	if spec.Scoped {
		for _, entry := range d.Scope {
			if !opts.Reaches(entry) {
				return &Failure{
					Step: VerbScope, Actor: ByYou, Unasked: true,
					Said:   fmt.Sprintf("%s is outside what the company's %s connection reaches", opts.ScopeName(entry), LaneNameIn(s.in.Open.Config, lane)),
					Remedy: "Add it to the company's connection, or remove it from this agent",
				}, nil
			}
		}
	}
	return nil, nil
}

// grantable is d with every grant the lane's catalogue cannot give left out,
// each reported: a permission the catalogue does not list, one the connection
// cannot grant yet, or a scope outside what a grant may name. The rest of the
// seat's access still converges, since a level alone is a state the seat may
// hold, where a level short of its own groups is not.
func (s *syncer) grantable(h string, lane Lane, d Desired) Desired {
	spec, _ := s.cat.Lane(lane)
	if !spec.Grants || len(d.Grants) == 0 {
		return d
	}
	opts := s.options[lane]
	if opts.GrantsUnseen {
		return d
	}
	kept := make([]Grant, 0, len(d.Grants))
	for _, g := range d.Grants {
		entry, listed := opts.Grantable(g.Permission)
		err := CheckGrant(opts, "", g)
		if err == nil {
			kept = append(kept, g)
			continue
		}
		f := integration.Finding{
			Kind: integration.FindingUnknownTier, Subject: h,
			Title:  "Grant not applied",
			Detail: fmt.Sprintf("%s's grant of %s is not applied: %v", h, SaidID(g.Permission), err),
			Remedy: "Remove the grant on the Agents tab, or grant one the catalogue offers",
		}
		if listed && entry.Unavailable != "" {
			f.Kind, f.Title = integration.FindingGrantShort, "Grant waits on the provisioner"
			f.Remedy, f.ActionURL, f.Subjects = "Add "+strings.Join(entry.Missing, ", ")+
				" to the company's own credential at "+KindNameIn(s.in.Open.Config, s.kind)+", or remove the grant",
				entry.ActionURL, slices.Clone(entry.Missing)
		}
		s.report.Findings = append(s.report.Findings, f)
	}
	d.Grants = kept
	return d
}

// looked ends a dry run of one lane: what the vendor shows is refreshed, and what the last
// writing sync ended with is kept, with its clock, and reported again, as it is on the
// seat's row. f is why that sync would take no step now, and kind the finding that is.
//
// ELSE A LOOK CLEARS WHAT NOBODY MENDED: one follows every change on the Agents tab and is
// recorded as any pass is, so the integration read as ready over an agent that waits.
func (s *syncer) looked(rec *Record, lane Lane, want Desired, have Observed, steps []Step, f *Failure, kind integration.FindingKind) {
	lr := rec.Lanes[lane]
	lr.Observed, lr.ObservedAt = have, s.now
	if f == nil {
		f, kind = s.leftOff(lane, want, have, steps), integration.FindingIdentityFailed
	}
	failed := lr.Sync != nil && lr.Sync.Error != nil
	if failed && f == nil && len(steps) == 0 && !lr.Settling.active(s.fleet) && lr.Sync.Error.visible() {
		// MENDED AT THE VENDOR, which is what somebody who asks for a look wants to
		// know: the lane is as the document asks, on or off, so nothing of the failure
		// is left. While a step is, the sync that stopped has not been made good.
		lr.Sync, failed = &SyncResult{At: lr.Sync.At, Outcome: OutcomeOK, Steps: []StepOutcome{}}, false
	}
	rec.Lanes[lane] = lr
	switch {
	case failed:
		if f == nil && lr.Sync.Outcome == OutcomeWaiting {
			kind = integration.FindingApprovalRequired
		}
		s.finding(kind, rec.Handle, lr.Sync.Error)
	case f != nil:
		// ON THE INTEGRATION, since no record of the seat's carries it.
		s.report.Findings = append(s.report.Findings, seatFinding(kind, rec.Handle, f, false))
	}
}

// visible reports a failure whose end the vendor shows. Taking a credential back is
// over only once its sealed value is cleared too, which nothing the vendor shows tells:
// silence there would call done what may not be, so it stays until a writing sync has
// cleared the value.
func (f *Failure) visible() bool { return f.Step != VerbRevoke && f.Step != VerbRemove }

// offByHand reports a lane that is on and whose account somebody else turned off at the
// vendor (D3), which the plan leaves off for a person to decide.
func offByHand(want Desired, have Observed) bool {
	return want.Enabled && have.Exists && !have.Enabled && have.DisabledBy == DisabledByHand
}

// leftOff is the failure of a lane that is [offByHand] and that nobody turned back on, or nil.
func (s *syncer) leftOff(lane Lane, want Desired, have Observed, steps []Step) *Failure {
	if len(steps) > 0 || !offByHand(want, have) {
		return nil
	}
	return &Failure{
		Step: VerbEnable, Actor: ByYou,
		Said: fmt.Sprintf("the account was turned off at %s by somebody else", LaneNameIn(s.in.Open.Config, lane)),
		Remedy: "Turn it back on from the integration's Agents tab, or keep it off, " +
			"which turns the agent off there",
	}
}

// take takes one lane's steps in order, stopping at the first that fails or
// waits on a person, and records how the lane ended.
func (s *syncer) take(
	ctx context.Context, rec *Record, ref SeatRef, lane Lane, want Desired, have Observed, steps []Step,
) laneEffect {
	result := SyncResult{At: s.now, Outcome: OutcomeOK, Steps: []StepOutcome{}}
	var eff laneEffect
	if f := s.leftOff(lane, want, have, steps); f != nil {
		result.Outcome, result.Error = OutcomeWaiting, f
		s.finish(rec, lane, want, have, result)
		s.finding(integration.FindingIdentityFailed, ref.Handle, f)
		return eff
	}
	sinks := SinkNames(s.cat, ref.Handle)
	var prior []StepResult
	var began *Credential // never changed in place: a new one takes its place in rec
	var settling *Settling
	away := false // the vendor itself stopped it, which is said once for every seat
	for i, step := range steps {
		if i == 0 || steps[i-1].Op != step.Op {
			prior, began = nil, rec.Credential
		}
		res, err := s.apply(ctx, ApplyInput{
			Seat: ref, Lane: lane, Step: step, Want: want, Have: have, Record: rec, Sinks: sinks,
			Prior: slices.Clone(prior), Credential: began,
			Disconnect: s.in.Disconnect,
		})
		if err == nil && res.Waiting != nil {
			if merr := s.made(ctx, rec, res, &eff); merr != nil {
				result.Steps = append(result.Steps, StepOutcome{Step: step})
				result.Outcome, result.Error = OutcomeFailed, s.failureOf(ref.Handle, step, merr)
				break
			}
			result.Steps = append(result.Steps, StepOutcome{Step: step})
			result.Outcome = OutcomeWaiting
			// NO REMEDY: the sentence IS what to do, the action URL is
			// where, and the tab's own Done is how to say it is done. A
			// second line saying "take this step, then choose Done" only
			// restated the two buttons beside it.
			result.Error = &Failure{
				Step: step.Verb, Actor: ByYou, ActionURL: firstNonEmpty(res.Waiting.ActionURL, step.ActionURL),
				Said: firstNonEmpty(res.Waiting.Detail, step.Text), Trip: res.Waiting.Trip,
			}
			break
		}
		if err == nil {
			err = s.absorb(ctx, rec, step, res, &eff)
		} else if merr := s.made(ctx, rec, res, &eff); merr != nil {
			err = errors.Join(err, merr)
		}
		// A WRITE THE STEP MADE SETTLES whether or not the step then failed.
		settling = settling.later(s.settlingOf(res.Settling))
		if err != nil {
			result.Steps = append(result.Steps, StepOutcome{Step: step})
			result.Outcome = OutcomeFailed
			result.Error, away = s.failureOf(ref.Handle, step, err), s.away(err)
			break
		}
		prior = append(prior, res)
		done := StepOutcome{Step: step, Done: true}
		if res.Did != "" {
			done.Text = res.Did
		}
		result.Steps = append(result.Steps, done)
	}
	s.finish(rec, lane, want, have, result)
	// A LANE TURNED OFF KEEPS ITS SETTLING too: its tool reads off whatever it
	// holds, and a vendor's read-back bound counts from the write it marks.
	if settling.active(s.fleet) {
		lr := rec.Lanes[lane]
		lr.Settling = lr.Settling.later(settling)
		rec.Lanes[lane] = lr
	}
	switch result.Outcome {
	case OutcomeFailed:
		eff.removed = false
		if !away {
			s.finding(integration.FindingIdentityFailed, ref.Handle, result.Error)
		}
	case OutcomeWaiting:
		eff.removed = false
		s.finding(integration.FindingApprovalRequired, ref.Handle, result.Error)
	case OutcomeOK:
		s.drifted(ctx, ref.Handle, lane, want, have, result.Steps)
	}
	return eff
}

// apply takes one step. Of a create that may go unanswered it first records that it
// was tried, which only an answer clears.
func (s *syncer) apply(ctx context.Context, in ApplyInput) (StepResult, error) {
	if in.Step.Op != OpCreate || !s.cat.Looks || in.Record.Held() {
		return s.sess.Apply(ctx, in)
	}
	in.Record.Tried = s.now
	if err := s.in.Ledger.Put(ctx, in.Record.bounded()); err != nil {
		in.Record.Tried = time.Time{}
		return StepResult{}, fmt.Errorf("record that the account is made: %w", err)
	}
	res, err := s.sess.Apply(ctx, in)
	if !errors.Is(err, ErrUnanswered) {
		in.Record.Tried = time.Time{}
	}
	return res, err
}

// made records what a step made before it failed or came to wait for a person: that is
// there, so the next pass goes on from it. Nothing else of the step is taken for done.
func (s *syncer) made(ctx context.Context, rec *Record, res StepResult, eff *laneEffect) error {
	return s.absorb(ctx, rec, Step{Op: OpMint}, StepResult{
		AccountID: res.AccountID, Account: res.Account, Also: res.Also, Kept: res.Kept, CredentialID: res.CredentialID,
	}, eff)
}

// absorb records what one step did: the account it created, the credentials
// it minted (sealed here, and revoked if they cannot be), what it left at the
// vendor, the values it made dead, and the account's state.
func (s *syncer) absorb(ctx context.Context, rec *Record, step Step, res StepResult, eff *laneEffect) error {
	if res.AccountID != "" {
		rec.Account = &Account{
			ID: res.AccountID, Name: res.Account, Also: res.Also, CreatedAt: s.now,
			CreatedByPass: s.in.Pass, State: AccountActive,
		}
		eff.created = true
	}
	if len(res.Minted) > 0 {
		cred, err := s.seal(ctx, rec.Handle, res.Minted)
		if err != nil {
			return err
		}
		if cred != nil {
			rec.Credential = cred
			eff.credential = cred
		}
	}
	if slices.ContainsFunc(res.Kept, s.cat.isCredential) {
		cred := s.minted(rec.Handle)
		cred.ID = res.CredentialID
		rec.Credential, eff.credential = cred, cred
	}
	if left := res.Leftover; left != nil {
		rec.Leftovers = slices.DeleteFunc(slices.Clone(rec.Leftovers), func(l Leftover) bool { return l.Title == left.Title })
		if left.Said != "" {
			dated := *left
			dated.Until = SettleClock(s.fleet).DeadlineIn(leftoverFor)
			rec.Leftovers = append(rec.Leftovers, dated)
		}
	}
	if len(res.Revoked) > 0 {
		if err := s.forget(ctx, rec, res.Revoked); err != nil {
			return err
		}
		eff.revoked = eff.revoked || slices.ContainsFunc(res.Revoked, s.cat.isCredential)
	}
	if rec.Account != nil {
		switch {
		case res.Gone:
			// CLOSED ONLY ONCE CLEARED, as the seat's own check above.
			if err := s.forget(ctx, rec, s.cat.Credentials); err != nil {
				return err
			}
			rec.Account.State = AccountClosed
		case res.Disabled:
			rec.Account.State = AccountDisabled
		case step.Op == OpEnable || step.Op == OpCreate:
			rec.Account.State = AccountActive
		}
	}
	if step.Op == OpRemove {
		eff.removed = true
	}
	return nil
}

// seal records every minted value under the seat's engine-owned name.
//
// A FAILED RECORD REVOKES WHAT WAS MINTED, for every vendor: a credential that
// exists at the vendor and is sealed nowhere is one nobody can use and nobody
// will remember to remove. The values this call did record are forgotten
// again, so a dead value never reads like a live one.
func (s *syncer) seal(ctx context.Context, handle string, minted []Minted) (*Credential, error) {
	var recorded []string
	var err error
	for _, m := range minted {
		if !slices.Contains(s.cat.Credentials, m.Field) {
			err = fmt.Errorf("seataccess: %s minted %q, which is not one of its credential fields", s.kind, m.Field)
			break
		}
		name := s.cat.SinkName(m.Field, handle)
		if err = s.in.Sink.Record(ctx, name, m.Value); err != nil {
			err = fmt.Errorf("seal %s: %w", name, err)
			break
		}
		recorded = append(recorded, name)
	}
	if err != nil {
		cleanup := context.WithoutCancel(ctx)
		var undo []error
		for _, m := range minted {
			if m.Revoke == nil {
				continue
			}
			if rerr := m.Revoke(cleanup); rerr != nil {
				undo = append(undo, fmt.Errorf("revoke the minted %s: %w", m.Field, rerr))
			}
		}
		if len(recorded) > 0 {
			if ferr := s.in.Sink.Forget(cleanup, recorded...); ferr != nil {
				undo = append(undo, fmt.Errorf("clear %s: %w", strings.Join(recorded, ", "), ferr))
			}
		}
		return nil, errors.Join(append([]error{err}, undo...)...)
	}
	// THE CREDENTIAL ITSELF, OR NOTHING TO RECORD: a step that minted only
	// the account's other values (an app's secrets before a person
	// approves it) has sealed no credential the seat can use yet.
	if !slices.ContainsFunc(minted, func(m Minted) bool { return m.Field == s.cat.Credentials[0] }) {
		return nil, nil
	}
	return s.minted(handle), nil
}

// minted is the credential a seat has once its fields are sealed.
func (s *syncer) minted(handle string) *Credential {
	sinks := SinkNames(s.cat, handle)
	cred := &Credential{
		Variable: sinks[s.cat.Credentials[0]], MintedAt: s.now, By: s.in.By, Source: CredentialMinted,
	}
	for _, field := range s.cat.Credentials[1:] {
		cred.Others = append(cred.Others, sinks[field])
	}
	return cred
}

// forget clears the sealed values for fields, never one something outside the
// seat names, and drops the record's credential when the credential itself
// went.
func (s *syncer) forget(ctx context.Context, rec *Record, fields []string) error {
	if s.in.Sink == nil {
		return nil
	}
	names := make([]string, 0, len(fields))
	for _, field := range fields {
		names = append(names, s.cat.SinkName(field, rec.Handle))
	}
	names = Forgettable(names, rec.Handle, s.refs)
	if len(names) > 0 {
		if err := s.in.Sink.Forget(ctx, names...); err != nil {
			return fmt.Errorf("clear %s: %w", strings.Join(names, ", "), err)
		}
	}
	if slices.ContainsFunc(fields, s.cat.isCredential) {
		rec.Credential = nil
	}
	return nil
}

// settlingOf is a step's settling converted at receipt (ADR-0203): what is
// left of its vendor's guess on the pass's reading of this node's clock,
// minted on the pass's pinned fleet reading, held to [fleettime.WindowClockErr].
// Nil for none.
func (s *syncer) settlingOf(st *StepSettling) *Settling {
	if st == nil {
		return nil
	}
	return &Settling{Reason: st.Reason, Until: SettleClock(s.fleet).DeadlineIn(st.Until.Sub(s.now))}
}

// widestDeadline is a deadline on the pass's reading that encodes as long as
// any can: nine fractional digits, as a record's settling may carry.
func (s *syncer) widestDeadline() fleettime.Deadline {
	dl := SettleClock(s.fleet).DeadlineIn(0)
	return dl.Plus(time.Duration(999_999_999 - dl.Shown().Nanosecond()))
}

// finish records how a lane's sync ended: on success the document's setting
// is what was applied and what the vendor now holds.
func (s *syncer) finish(rec *Record, lane Lane, want Desired, have Observed, result SyncResult) {
	lr := rec.Lanes[lane]
	lr.Sync = &result
	lr.Observed, lr.ObservedAt = have, s.now
	if slices.ContainsFunc(result.Steps, func(o StepOutcome) bool { return o.Op == OpRetire && o.Done }) {
		have.Retired, lr.Observed.Retired = nil, nil // a pass that ends them need not look again
	}
	// A GRANT THAT HAS SETTLED holds nothing.
	if !lr.Settling.active(s.fleet) {
		lr.Settling = nil
	}
	if result.Outcome == OutcomeOK {
		applied := want
		lr.Applied = &applied
		lr.Observed = converged(rec, want, have)
	}
	rec.Lanes[lane] = lr
}

// converged is what the vendor holds once a lane's steps all succeeded.
func converged(rec *Record, want Desired, have Observed) Observed {
	out := have
	out.Exists = rec.Held()
	out.Credential = rec.Credential
	if rec.Account != nil {
		out.AccountID, out.Account, out.CreatedAt = rec.Account.ID, rec.Account.Name, rec.Account.CreatedAt
	}
	if !out.Exists {
		return Observed{}
	}
	out.Enabled = want.Enabled && (have.Enabled || have.DisabledBy != DisabledByHand)
	if !out.Enabled && want.Enabled {
		return out
	}
	if want.Enabled {
		out.Level, out.Permissions, out.Scope, out.Grants = want.Level, want.Permissions, want.Scope, want.Grants
		out.DisabledBy = ""
		out.ChangedByHandAt = time.Time{}
		out.CredentialGone = false // a mint was among the steps
	} else {
		out.DisabledBy = DisabledByCrewlet
	}
	return out
}

// drifted tells OnDrift of every drift step the lane took.
func (s *syncer) drifted(ctx context.Context, h string, lane Lane, want Desired, have Observed, steps []StepOutcome) {
	if s.in.OnDrift == nil {
		return
	}
	for _, step := range steps {
		if step.Drift && step.Done {
			s.in.OnDrift(ctx, DriftRestored{
				Kind: s.kind, Lane: lane, Handle: h,
				Before: have.Access(), After: want, At: s.now,
			})
			return
		}
	}
}

// fits reports whether rec, once lane's steps are taken, is within its class
// whichever way they end: converged, with want applied and named in the
// vendor's words, or stopped, with the vendor's reading kept. Each step is
// counted at its widest sentence, since a vendor may say what it did in its
// own, beside a failure and a settling at theirs; every other lane with room
// for a failure of its own, which a later lane's hold or a fault records.
func (s *syncer) fits(rec Record, lane Lane, want Desired, have Observed, steps []Step, words *GrantWords) bool {
	widest := strings.Repeat("a", MaxSeatAccessTextBytes)
	failure := &Failure{Step: VerbScope, Actor: ByYou, Said: widest, Remedy: widest,
		ActionURL: strings.Repeat("a", MaxSeatAccessURLBytes), Trip: &Trip{Name: widest, Label: widest}}
	failed := SyncResult{At: s.now, Outcome: OutcomeFailed, Steps: []StepOutcome{}, Error: failure}
	taken := make([]StepOutcome, len(steps))
	for i, step := range steps {
		step.Text = widest
		taken[i] = StepOutcome{Step: step, Done: true}
	}
	for _, outcome := range []SyncResult{
		{At: s.now, Outcome: OutcomeOK, Steps: taken},
		{At: s.now, Outcome: OutcomeFailed, Steps: taken, Error: failure},
	} {
		sized := rec
		sized.Lanes = maps.Clone(rec.Lanes)
		for other, lr := range sized.Lanes {
			if other != lane && (lr.Sync == nil || encodedLen(lr.Sync.bounded()) < encodedLen(failed)) {
				lr.Sync = &failed
				sized.Lanes[other] = lr
			}
		}
		s.finish(&sized, lane, want, have, outcome)
		lr := sized.Lanes[lane]
		lr.Words = words
		lr.Settling = &Settling{Reason: widest, Until: s.widestDeadline()}
		sized.Lanes[lane] = lr
		if !sized.fitsItsClass() {
			return false
		}
	}
	return true
}

// outgrown is the failure of h's lane whose access would take its record past
// its class: a person narrows the scope, or the grants where they weigh more.
func (s *syncer) outgrown(h string, lane Lane, want Desired) *Failure {
	remedy := "Narrow its scope on the integration's Agents tab"
	if encodedLen(want.Grants) > encodedLen(want.Scope) {
		remedy = "Remove the grants it no longer needs on the integration's Agents tab, or shorten their reasons"
	}
	return &Failure{Step: VerbScope, Actor: ByYou, Remedy: remedy,
		Said: fmt.Sprintf("%s's access on %s names %d scope entries and %d grants, more than its ledger "+
			"record holds", h, LaneNameIn(s.in.Open.Config, lane), len(want.Scope), len(want.Grants))}
}

// failAll records one failure on every lane of a seat that cannot be synced
// at all.
func (s *syncer) failAll(rec *Record, lanes []Lane, f *Failure) {
	for _, lane := range lanes {
		lr := rec.Lanes[lane]
		lr.Sync = &SyncResult{At: s.now, Outcome: OutcomeFailed, Steps: []StepOutcome{}, Error: f}
		rec.Lanes[lane] = lr
	}
	s.finding(integration.FindingIdentityFailed, rec.Handle, f)
}

// away reports that the vendor itself is behind err, and keeps the first such fault for the
// report. ONE THAT SHOWED ANOTHER SEAT'S ACCOUNT IS THERE, so what it does to this seat is
// said of it, or nobody learns whose account never answers. A DISCONNECT ANSWERS FOR EACH
// ACCOUNT, so there it is that account's failure too.
func (s *syncer) away(err error) bool {
	plain, ok := errors.AsType[*integration.Plain](err)
	if !ok || !plain.Away() || s.there || s.in.Disconnect {
		return false
	}
	if s.report.Away == nil {
		s.report.Away = plain
	}
	return true
}

// faultAll is failAll for a fault rather than a refusal.
func (s *syncer) faultAll(rec *Record, lanes []Lane, verb StepVerb, err error) {
	s.failAll(rec, lanes, s.failureOf(rec.Handle, Step{Verb: verb}, err))
}

// finding adds one seat's finding to the report.
//
// IT DOESN'T NAME THE INTEGRATION, which every list that draws a finding already
// does: a lead of "SSH: " read as "SSH: SSH: ..." on the Integrations landing.
func (s *syncer) finding(kind integration.FindingKind, h string, f *Failure) {
	// SEAT, because the seat's own record carries the same failure, which
	// its agent's row draws with the step's own control; see
	// [integration.Finding.Seat].
	s.report.Findings = append(s.report.Findings, seatFinding(kind, h, f, true))
}

// seatFinding is one seat's failure as a finding; seat is whether its record
// carries the failure too. ONE THAT CREWLET ACTS ON is nobody else's to put right.
func seatFinding(kind integration.FindingKind, h string, f *Failure, seat bool) integration.Finding {
	if kind == integration.FindingIdentityFailed && f.Actor == ByCrewlet {
		kind = integration.FindingIdentityPending
	}
	return integration.Finding{
		Kind: kind, Subject: h, Detail: f.Said, Remedy: f.Remedy, ActionURL: f.ActionURL,
		Seat: seat,
	}
}

// refusedWhole is the report where the vendor refuses the company as configured (new
// terms nobody accepted, say), which stops every seat alike and only a
// person can fix: one finding on the integration with the vendor's reason and remedy, and
// nothing changed. Reported, not raised, because the pass ran and found exactly that; a
// fault (the vendor not answering) still fails the pass.
func refusedWhole(r *Refusal) SyncReport {
	return SyncReport{Findings: []integration.Finding{{
		Kind: integration.FindingIdentityFailed, Detail: r.Said, Remedy: r.Remedy, ActionURL: r.ActionURL,
	}}}
}

// failureOf is the failure a step's error reports: the vendor's own refusal,
// or a fault the next pass retries.
func (s *syncer) failureOf(h string, step Step, err error) *Failure {
	if r, ok := RefusalOf(err); ok {
		actor := r.Actor
		if !actor.Valid() {
			actor = ByYou
		}
		return &Failure{Step: step.Verb, Said: r.Said, Remedy: r.Remedy, Actor: actor, ActionURL: r.ActionURL}
	}
	said := err.Error()
	if plain, ok := errors.AsType[*integration.Plain](err); ok {
		// THE RECORD HAS A PERSON'S WORDS, so the fault's own go to the log.
		log.Warn("seat_access_step_failed", "integration", s.kind.String(), "agent", h, "step", string(step.Verb), "error", err)
		said = strings.TrimRight(plain.Says, ".")
	}
	return &Failure{Step: step.Verb, Actor: ByCrewlet, Said: said, Remedy: "Crewlet tries again by itself"}
}

// observedFor is what the vendor showed for each lane, with the ledger's
// half filled in: the account's identity, the sealed credential, who disabled
// it (D3) and when it was changed by hand (D2).
func observedFor(lanes []Lane, got map[Lane]Observed, rec Record, now time.Time) map[Lane]Observed {
	out := make(map[Lane]Observed, len(lanes))
	for _, lane := range lanes {
		o := got[lane]
		if !o.Exists {
			out[lane] = o
			continue
		}
		if rec.Account != nil {
			o.AccountID = firstNonEmpty(o.AccountID, rec.Account.ID)
			if o.AccountID == rec.Account.ID {
				o.Account = firstNonEmpty(o.Account, rec.Account.Name)
			}
			if o.CreatedAt.IsZero() {
				o.CreatedAt = rec.Account.CreatedAt
			}
		}
		if o.Credential == nil && !o.CredentialGone {
			o.Credential = rec.Credential
		}
		prior := rec.Lanes[lane]
		applied := prior.Applied
		if !o.Enabled && o.DisabledBy == "" {
			switch {
			case rec.Account != nil && rec.Account.State == AccountDisabled,
				applied != nil && !applied.Enabled:
				o.DisabledBy = DisabledByCrewlet
			case applied != nil && applied.Enabled:
				o.DisabledBy = DisabledByHand
			}
		}
		if o.Enabled && applied != nil && applied.Enabled && !applied.Keyed().SameAccess(o.Access()) {
			o.ChangedByHandAt = prior.Observed.ChangedByHandAt
			if o.ChangedByHandAt.IsZero() {
				o.ChangedByHandAt = now
			}
		}
		out[lane] = o
	}
	return out
}

// anyEnabled reports whether the vendor shows the account on at any lane.
func anyEnabled(got map[Lane]Observed) bool {
	for _, o := range got {
		if o.Exists && o.Enabled {
			return true
		}
	}
	return false
}

func anyExists(have map[Lane]Observed) bool {
	for _, o := range have {
		if o.Exists {
			return true
		}
	}
	return false
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

// LaneName is a lane as its vendor names itself, for a sentence.
func LaneName(lane Lane) string {
	switch lane {
	case LaneSSH:
		return "SSH"
	default:
		return string(lane)
	}
}
