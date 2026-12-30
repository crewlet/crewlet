package engine

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/integration"
	"github.com/crewlet/crewlet/internal/module/connection"
	"github.com/crewlet/crewlet/internal/provision"
	"github.com/crewlet/crewlet/internal/queue/topics"
	"github.com/crewlet/crewlet/internal/seataccess"
	"github.com/crewlet/crewlet/internal/setup"
	"github.com/crewlet/crewlet/internal/words"
)

// PER-SEAT INTEGRATION ACCESS, run by the engine. Each vendor registers with
// internal/seataccess, so nothing here names one: a setup pass runs its
// company-level work then [seataccess.Sync] ([Engine.withSeatAccess]), an access
// route syncs one seat's action ([Engine.SyncSeatAccess]), and a disconnect
// turns every seat off and, when asked, removes the accounts
// ([Engine.tearDownSeatAccess]).
//
// ONE WRITER AT A TIME, through the kind's provisioning lease: a pass already
// holds it (the loop's worker or [setup.Runner]), a seat action takes it here.
// The ledger relies on that ([seataccess.Ledger]).

// ErrSeatAccessBusy is a seat action asked while another writer (a pass, a
// disconnect, another action) holds the integration; the caller answers 409.
var ErrSeatAccessBusy = errors.New("engine: a sync for this integration is running")

// SeatAccessLedger is the fleet's account ledger, or an error on an engine
// built with no fleet store, which [New] never builds.
func (e *Engine) SeatAccessLedger() (seataccess.Ledger, error) {
	ledger, err := e.seatAccessReads()
	if err != nil {
		return nil, err
	}
	// A WRITE NAMING A SEAT MEASURES ITS ACCESS REVIEW (ADR-0111).
	return reviewingLedger{Ledger: ledger, kick: e.kickAccessReviews}, nil
}

// seatAccessReads is the fleet's account ledger as stored, which a reader of
// all of it reads whole, or an error on an engine built with no fleet store.
func (e *Engine) seatAccessReads() (*seataccess.CoordLedger, error) {
	if e == nil || e.backends == nil || e.backends.Fleet == nil {
		return nil, errors.New("engine: this engine holds no coordination store to " +
			"keep the seat access ledger in; it was not built by engine.New")
	}
	return seataccess.NewCoordLedger(e.backends.Fleet)
}

// SyncSeatAccess runs one integration's seat access sync for a person's
// action on the access routes (save, rotate, remove, restore, retry, done),
// under the integration's provisioning lease, sealing as by. A lease already
// held answers [ErrSeatAccessBusy] rather than waiting: the sync in flight
// carries the document's latest setting anyway.
func (e *Engine) SyncSeatAccess(
	ctx context.Context, kind integration.Kind, by iam.Actor,
	asks map[string]seataccess.Ask, handles []string,
) (seataccess.SyncReport, error) {
	held, release, ok, err := e.holdSurface(ctx, kind)
	if err != nil {
		return seataccess.SyncReport{}, fmt.Errorf("engine: %s access sync: %w", kind, err)
	}
	if !ok {
		return seataccess.SyncReport{}, ErrSeatAccessBusy
	}
	defer release()
	sink, err := e.SetupSink(by)
	if err != nil {
		return seataccess.SyncReport{}, fmt.Errorf("engine: %s access sync: %w", kind, err)
	}
	return e.syncSeatAccess(held, kind, seatSync{
		sink: sink, by: by, asks: asks, handles: handles, webhookBase: e.webhookBase,
	})
}

// SecretResolver is the resolver a vendor session reads the document's
// `${VAR}` references through, the sealed store included: what the access
// routes hand [seataccess.Vendor.Open] for a preview.
func (e *Engine) SecretResolver() *config.Resolver { return e.resolver() }

// seatSync is one sync's inputs beyond the integration.
type seatSync struct {
	sink        provision.TokenSink
	by          iam.Actor
	webhookBase string
	asks        map[string]seataccess.Ask
	handles     []string
	disconnect  bool

	// reads is what the pass's company half read at the vendor, for its
	// session to read no second time ([seataccess.OpenInput.Reads]).
	reads seataccess.PassReads
}

// syncSeatAccess runs the sync for kind and flushes its sink, so what it
// sealed or cleared reaches this node's snapshot and every seat waiting on it.
// [integration.ErrNotConfigured] is an integration with no vendor
// ([seataccess.VendorOf]), no company document, one the company does not
// connect, or one that is switched off.
func (e *Engine) syncSeatAccess(
	ctx context.Context, kind integration.Kind, in seatSync,
) (seataccess.SyncReport, error) {
	company := e.Company()
	if company == nil {
		return seataccess.SyncReport{}, integration.ErrNotConfigured
	}
	vendor, ok := seataccess.VendorOf(company.Config, kind)
	if !ok {
		return seataccess.SyncReport{}, integration.ErrNotConfigured
	}
	// SWITCHED OFF, NOTHING IS SET UP THERE. A disconnect still runs: it acts only
	// on accounts the ledger records this engine made.
	if !in.disconnect && !company.Config.SeatAccessProvisioned(string(kind)) {
		return seataccess.SyncReport{}, integration.ErrNotConfigured
	}
	ledger, err := e.SeatAccessLedger()
	if err != nil {
		return seataccess.SyncReport{}, err
	}
	if in.reads == nil {
		// A SYNC NO PASS STARTED (a change on the Agents tab) offers what
		// the module's connection last read, as the access routes do.
		in.reads = e.seatReads(kind, company.Config)
	}
	report, err := seataccess.Sync(ctx, seataccess.SyncInput{
		Vendor: vendor,
		Open: seataccess.OpenInput{
			Config: company.Config, Org: company.Org, Env: e.resolver(),
			// A DRY RUN HANDS NEITHER, so a session rotates and registers
			// nothing (vendor.go).
			Sink: in.sink, WebhookBase: in.webhookBase,
			Reads: in.reads,
		},
		Ledger:     ledger,
		Sink:       in.sink,
		Pass:       uuid.NewString(),
		By:         in.by.Name,
		Asks:       in.asks,
		Handles:    in.handles,
		Disconnect: in.disconnect,
		OnDrift:    e.publishDriftRestored,
		Fleet:      e.FleetTime(),
	})
	if in.sink != nil {
		// FLUSHED WHATEVER THE SYNC CONCLUDED: what it recorded is durable,
		// and a seat waiting for one value must not wait on the rest converging.
		if ferr := in.sink.Flush(ctx); ferr != nil {
			err = errors.Join(err, fmt.Errorf("engine: %s access sync: %w", kind, ferr))
		}
	}
	return report, err
}

// withSeatAccess runs a pass's company-level work and then its integration's
// seat access sync, and reports both in one finding list.
//
// A company-level [integration.ErrNotConfigured] skips the seats: a removed
// block touches no vendor (internal/integration's package doc). A vendor that
// does not provision seats leaves the company-level findings as they are.
func (e *Engine) withSeatAccess(
	ctx context.Context, kind integration.Kind, in setup.PassInput,
	company func(context.Context, setup.PassInput) ([]integration.Finding, error),
) ([]integration.Finding, error) {
	return e.withSeatAccessReads(ctx, kind, in,
		func(ctx context.Context, in setup.PassInput) ([]integration.Finding, seataccess.PassReads, error) {
			findings, err := company(ctx, in)
			return findings, nil, err
		})
}

// withSeatAccessReads is [Engine.withSeatAccess] for a company half that
// hands its session what it already read at the vendor, so a pass reads a
// listing once.
func (e *Engine) withSeatAccessReads(
	ctx context.Context, kind integration.Kind, in setup.PassInput,
	company func(context.Context, setup.PassInput) ([]integration.Finding, seataccess.PassReads, error),
) ([]integration.Finding, error) {
	// ONE WRITER PER SEAT CREDENTIAL: the company half writes through a sink
	// that refuses every seat's own sealed name, so only the sync below can
	// seal, rotate or forget one ([seatCredentialGuard]).
	half := in
	half.Sink = e.seatCredentialGuard(kind, in.Sink)
	findings, reads, err := company(ctx, half)
	if err != nil {
		return nil, err
	}
	report, err := e.syncSeatAccess(ctx, kind, seatSync{
		sink: in.Sink, by: in.By, webhookBase: in.WebhookBase, reads: reads,
	})
	switch {
	case errors.Is(err, integration.ErrNotConfigured):
		return findings, nil
	case err != nil:
		return nil, fmt.Errorf("engine: %s access sync: %w", kind, err)
	}
	return besideAway(kind, append(findings, report.Findings...), report.Away)
}

// besideAway is what a pass over kind reports that made findings, where the vendor itself was
// behind a fault on the way ([seataccess.SyncReport.Away]) or away is nil. THE PASS ENDS ON
// THAT FAULT, as where the vendor does not answer the company's own look, unless a person owes
// something: that stays, whichever agents the vendor had an answer for.
func besideAway(kind integration.Kind, findings []integration.Finding, away error) ([]integration.Finding, error) {
	switch {
	case away == nil:
		return findings, nil
	case !integration.PersonHolds(findings):
		return nil, fmt.Errorf("engine: %s access sync: %w", kind, away)
	}
	return append(findings, integration.Finding{Kind: integration.FindingIdentityPending,
		Detail: strings.TrimRight(integration.Problem(away), "."), Remedy: "Crewlet tries again by itself"}), nil
}

// errSeatCredentialOwned is a pass's company half writing a seat's own
// credential, which only the access sync writes.
var errSeatCredentialOwned = errors.New("only the access sync writes an agent's own credential")

// seatCredentialGuard is the sink a pass's company half writes through: sink
// itself, except that a Record or Forget naming any agent seat's own sealed
// name at kind is refused with [errSeatCredentialOwned]: the access sync is a
// seat credential's one writer, and a second could undo it on any pass, so a
// company half reaching for one fails its pass rather than racing the sync. A
// nil sink stays nil: a dry run is a nil sink, and a guard around nothing would
// read as permission to write.
func (e *Engine) seatCredentialGuard(kind integration.Kind, sink provision.TokenSink) provision.TokenSink {
	company := e.Company()
	if sink == nil || company == nil {
		return sink
	}
	vendor, ok := seataccess.VendorOf(company.Config, kind)
	if !ok {
		return sink
	}
	owned := map[string]string{}
	for _, seat := range seataccess.SeatsOf(company.Config) {
		for _, name := range seataccess.SinkNames(vendor.Catalog(), seat.Handle) {
			owned[name] = seat.Handle
		}
	}
	return &guardedSink{TokenSink: sink, kind: kind, owned: owned}
}

// guardedSink is [Engine.seatCredentialGuard]'s sink.
type guardedSink struct {
	provision.TokenSink
	kind  integration.Kind
	owned map[string]string
}

// Record implements [provision.TokenSink].
func (s *guardedSink) Record(ctx context.Context, name, value string) error {
	if err := s.refuse(name); err != nil {
		return err
	}
	return s.TokenSink.Record(ctx, name, value)
}

// Create is a connected module's ([connection.Sealer]), on the sink a pass is
// handed.
func (s *guardedSink) Create(ctx context.Context, name, value string) (bool, error) {
	if err := s.refuse(name); err != nil {
		return false, err
	}
	sealer, ok := s.TokenSink.(connection.Sealer)
	if !ok {
		return false, fmt.Errorf("engine: %T cannot keep what a module makes", s.TokenSink)
	}
	return sealer.Create(ctx, name, value)
}

// Forget implements [provision.TokenSink].
func (s *guardedSink) Forget(ctx context.Context, names ...string) error {
	for _, name := range names {
		if err := s.refuse(name); err != nil {
			return err
		}
	}
	return s.TokenSink.Forget(ctx, names...)
}

// refuse is the error for writing name, or nil where name is no seat's.
func (s *guardedSink) refuse(name string) error {
	handle, owned := s.owned[name]
	if !owned {
		return nil
	}
	return fmt.Errorf("engine: the %s pass wrote ${%s}, agent %s's own credential: %w",
		s.kind, name, handle, errSeatCredentialOwned)
}

// tearDownSeatAccess is a disconnect's seat half: every seat of kind turned
// off (each account disabled and its credential revoked), and every account
// removed where remove is set. Run inside the disconnect's own lease.
func (e *Engine) tearDownSeatAccess(
	ctx context.Context, kind integration.Kind, by iam.Actor, remove bool,
) error {
	connected := !kind.Valid()
	if connected {
		_, err := e.connection(string(kind))
		if errors.Is(err, connection.ErrNone) {
			return nil // the settings no longer have it
		}
		if err != nil {
			return err
		}
	}
	ledger, err := e.SeatAccessLedger()
	if err != nil {
		return err
	}
	records, err := ledger.Records(ctx, kind)
	if err != nil {
		return err
	}
	app := seataccess.KindNameIn(e.Company().Config, kind)
	var held int
	asks := make(map[string]seataccess.Ask, len(records))
	for handle, rec := range records {
		if rec.Held() {
			held++
		}
		if remove {
			asks[handle] = seataccess.Ask{Remove: true}
		}
	}
	sink, err := e.SetupSink(by)
	if err != nil {
		return err
	}
	report, err := e.syncSeatAccess(ctx, kind, seatSync{
		sink: sink, by: by, asks: asks, disconnect: true, webhookBase: e.webhookBase,
	})
	switch {
	case err == nil:
		if remove || connected {
			if err = accountsLeft(ctx, ledger, kind, app, remove, report.Findings); err != nil {
				return err
			}
		}
		tellLeft(ctx, kind, report)
		return nil
	case connected || !errors.Is(err, integration.ErrNotConfigured):
		state := "on"
		if remove {
			state = "there"
		}
		return integration.Because("The agents' accounts at "+app+" may still be "+state, err)
	case remove && held > 0:
		// REMOVAL WAS ASKED FOR AND CANNOT BE DONE: nil here would drop the
		// block, the only credential reaching these accounts, while each stays
		// live at the vendor and the operator is told remove_seats succeeded.
		return &integration.Plain{
			Says: app + " is not connected, so Crewlet can't remove the agents' accounts there. Connect it again, " +
				"or disconnect without removing the accounts and remove them there yourself.",
			Err: fmt.Errorf("the ledger records %d agent account(s) to remove and the vendor cannot be reached "+
				"to remove them: %w", held, err),
		}
	default:
		// KEPT AS THEY ARE: removing nothing needs no vendor, and the ledger
		// keeps every account for a reconnect.
		if held > 0 {
			log.WarnContext(ctx, "seat_access_teardown_unreachable",
				"integration", kind.String(), "accounts", held, "error", err,
				"detail", "the agents' accounts stay as they are at the vendor; "+
					"the ledger keeps them for a reconnect")
		}
		return nil
	}
}

// tellLeft logs what stays at the vendor of the agents that a disconnect turned
// off. The integration has no row to say it on from now on, and the records that
// hold it go with the block.
func tellLeft(ctx context.Context, kind integration.Kind, report seataccess.SyncReport) {
	for _, f := range report.Findings {
		if f.Kind == integration.FindingRegistrationOrphaned {
			log.WarnContext(ctx, "seat_access_left_at_vendor", "integration", kind.String(),
				"agent", f.Subject, "detail", f.Detail, "remedy", f.Remedy, "url", f.ActionURL)
		}
	}
}

// accountsLeft refuses a disconnect while the ledger still holds an account it
// was to remove (a removal waiting on a person, or one the vendor refused), or
// one that is still on. Dropping the block then would drop the only connection
// to those accounts and the sealed credentials that reach them, with the
// operator told it finished. The loop keeps the surface disconnecting and
// retries. found is what the sync says each account waits on.
//
// ONE THAT IS STILL ON HOLDS A MODULE'S CONNECTION ALONE: its records go with
// it, where the ledger keeps those of an integration of the engine's own for a
// reconnect.
func accountsLeft(
	ctx context.Context, ledger seataccess.Ledger, kind integration.Kind, app string, remove bool, found []integration.Finding,
) error {
	records, err := ledger.Records(ctx, kind)
	if err != nil {
		return fmt.Errorf("read what is left to remove: %w", err)
	}
	why := map[string]integration.Finding{} // by the agent's handle, and under none what the vendor says of the company
	for _, f := range found {
		if _, has := why[f.Subject]; !has && (f.Seat || f.Subject == "") {
			why[f.Subject] = f
		}
	}
	var left, names, reasons []string
	of := map[string][]string{} // whose accounts each reason keeps, by their names
	for _, handle := range slices.Sorted(maps.Keys(records)) {
		rec := records[handle]
		if rec.Off() && (!remove || !rec.Held()) {
			continue
		}
		f, own := why[handle]
		if !own {
			f = why[""]
		}
		name := cmp.Or(rec.Name, handle)
		left, names = append(left, handle+": "+cmp.Or(f.Detail, "nothing says why")), append(names, name)
		reason := heldUp(f, rec)
		if of[reason] == nil {
			reasons = append(reasons, reason)
		}
		of[reason] = append(of[reason], name)
	}
	if len(left) == 0 {
		return nil
	}
	done := "turned off"
	if remove {
		done = "removed"
	}
	says := accountsOf(names, "The account of ", "The accounts of ") + " at " + app +
		map[bool]string{true: " is not ", false: " are not "}[len(names) == 1] + done + " yet"
	switch {
	case len(reasons) == 1 && reasons[0] == "":
		says += "."
	case len(reasons) == 1:
		says += ": " + reasons[0]
	default:
		says += "."
		for _, reason := range reasons {
			if reason != "" {
				says += " " + accountsOf(of[reason], "", "") + ": " + reason
			}
		}
	}
	return &integration.Plain{Says: says, Err: fmt.Errorf("%d agent account(s) are not %s yet, so the integration "+
		"stays connected until each one is (%s)", len(left), done, strings.Join(left, "; "))}
}

// accountsOf is these agents after the words for one of them, or for several. A long list
// names the first few.
func accountsOf(names []string, one, several string) string {
	said := make([]words.Said, len(names))
	for i, name := range names {
		said[i] = words.Said(name)
	}
	if len(names) == 1 {
		return one + names[0]
	}
	return several + words.AndMore(said, 5)
}

// heldUp is why an account stays, in sentences, with what somebody has to do about it. What
// the engine tries again by itself is nobody's to do.
func heldUp(f integration.Finding, rec seataccess.Record) string {
	says := strings.TrimRight(f.Detail, ". ")
	if says == "" {
		return ""
	}
	for _, lane := range rec.Lanes {
		if f.Seat && lane.Sync != nil && lane.Sync.Error != nil && lane.Sync.Error.Actor == seataccess.ByCrewlet {
			return says + "."
		}
	}
	if remedy := strings.TrimRight(f.Remedy, ". "); remedy != "" {
		says += ". " + remedy + ", then disconnect again"
	}
	return says + "."
}

// publishDriftRestored announces one restored setting (D2).
func (e *Engine) publishDriftRestored(ctx context.Context, d seataccess.DriftRestored) {
	if e.backends == nil || e.backends.Queue == nil {
		return
	}
	ev := events.NewFrom(&types.SeatAccessDriftRestored{
		Integration: string(d.Kind), Lane: string(d.Lane), AgentHandle: d.Handle,
		Before: accessSetting(d.Before), After: accessSetting(d.After), RestoredAt: d.At,
	}, events.TraceContext{})
	if ev == nil {
		return
	}
	if company := e.Company(); company != nil {
		if seat := company.Org.AgentSeatByHandle(d.Handle); seat != nil {
			ev.Source = seat.Name
		}
	}
	if err := e.backends.Queue.Publish(ctx, topics.Event(ev.Type), ev); err != nil {
		// LOGGED, NOT RAISED: the restore landed at the vendor and in the
		// ledger; losing the announcement costs only the activity row, and
		// failing the sync would retry a restore that already happened.
		log.WarnContext(ctx, "seat_access_drift_publish_failed",
			"integration", d.Kind.String(), "lane", d.Lane.String(),
			"seat", d.Handle, "error", err)
	}
}

func accessSetting(d seataccess.Desired) types.AccessSetting {
	out := types.AccessSetting{Level: d.Level, Scope: d.Scope, Grants: grantSettings(d.Grants)}
	if len(d.Permissions) > 0 {
		out.Permissions = make(map[string]string, len(d.Permissions))
		for key, access := range d.Permissions {
			out.Permissions[key] = string(access)
		}
	}
	return out
}
