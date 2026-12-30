package setupapi

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/crewlet/crewlet/internal/api/httpjson"
	"github.com/crewlet/crewlet/internal/authz"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/integration"
	"github.com/crewlet/crewlet/internal/provision"
	"github.com/crewlet/crewlet/internal/setup"

	"github.com/google/uuid"
)

// Running a third-party app's provisioning pass over the API.
//
// `provision` runs the pass with a sink and the public base, which lets it
// mint a credential and register a webhook. `check` runs the SAME pass with
// no sink, which makes it read-only (check.go).
//
// Both write their outcome to the fleet status through the reconcile loop's
// fold, so a pass run by hand never disagrees with the next tick. Refusals
// are entries on the one refusal table ([httpjson.CodePassInFlight] and its
// five siblings), never route-local codes.

// Status is where a pass records what it found.
//
// The consumer's own interface over the fleet's integration status: read one
// surface's status by its key and the findings it names, record a fold (its
// findings and the status naming them) or a status alone, forget one. The
// loop's store satisfies it, which is the point: one record, two writers.
type Status interface {
	LoadIntegration(ctx context.Context, kind integration.Kind) (integration.State, bool, error)
	LoadFindings(ctx context.Context, state integration.State) (integration.State, error)
	SaveIntegration(ctx context.Context, state integration.State) error
	RecordPass(ctx context.Context, state integration.State) error
	ForgetIntegration(ctx context.Context, kind integration.Kind) error
}

// provision serves POST /setup/integrations/{kind}/provision.
//
// `secrets.write` ON TOP OF THE ROUTE'S VERB, asked before the body is read:
// a writing pass is handed a sink that mints and seals credentials, so it is a
// credential write whether or not this particular pass ends up minting one.
func (s *Service) provision(w http.ResponseWriter, r *http.Request) {
	if !s.mayWriteCredentials(w, r) {
		return
	}
	kind, state, ok := s.passOf(w, r)
	if !ok {
		return
	}
	// A PASS DOES NOT COLLECT INPUTS. Every value it needs is already in
	// the document, so an incomplete configuration is refused with the
	// list rather than run half way.
	if missing := setup.Outstanding(state.Requirements); len(missing) > 0 {
		names := make([]string, 0, len(missing))
		for _, m := range missing {
			names = append(names, m.Field)
		}
		httpjson.FailWithFields(w, http.StatusConflict,
			httpjson.CodeRequirementsOutstanding, httpjson.Detail{
				// THE FIELD NAMES, AS A LIST. A client puts each
				// one beside the input it belongs to, which is
				// what a sentence naming them cannot be used for.
				"fields": names,
				"hint": "supply these first; a pass writes at the third-party app and " +
					"must not run against a half-configured integration",
			})
		return
	}
	in := s.readOnlyInput(setup.CauseProvision, attributionOf(r))
	if in.WebhookBase == "" {
		// A WRITING PASS WITH NO ADDRESS IS REFUSED BY NAME, rather
		// than run to register nothing and report success.
		httpjson.FailWith(w, http.StatusConflict, httpjson.CodeNoExternalURL, map[string]string{
			"config_path": s.webhookBaseKey,
			"hint": "set `" + s.webhookBaseKey + "` in this node's Tier A " +
				"file to the HTTPS address a vendor reaches this " +
				"deployment on, and restart it; without one the pass can " +
				"register no webhook",
		})
		return
	}
	sink, err := s.sink(attributionOf(r))
	if err != nil {
		// A FAULT IN THIS NODE'S WIRING, never a deployment's posture:
		// every node holds the keyring a sink seals under, so a sink
		// that cannot be built is a process assembled without its
		// secret store, which no wait and no setting clears. The
		// detail goes to the log; the caller learns only that it
		// failed.
		log.ErrorContext(r.Context(), "setup_pass_not_started",
			"integration", kind, "error", err.Error(),
			"by", attributionOf(r).Name, "operator", attributionOf(r).OperatorID)
		httpjson.Fail(w, http.StatusInternalServerError, httpjson.CodeInternalError)
		return
	}
	in.Sink = sink

	// DETACHED FROM THE CALLER: a pass WRITES AT THE VENDOR (it creates
	// accounts, mints tokens and registers webhooks). Run on a request's own
	// context, a browser tab closing or a reverse proxy hitting its read timeout
	// cancels it mid-way, and what is left behind is an account created with no
	// credential sealed, or a credential sealed with no pointer written. The next
	// pass then either duplicates the account or reports a half-finished
	// integration nobody asked for. Nothing about the operator's connection
	// should decide that.
	run, err := s.runHeld(context.WithoutCancel(r.Context()), kind, in, nil)
	var unread leaseUnread
	switch {
	case errors.As(err, &unread):
		// The pass never started: the lease could not be read, which is
		// three-valued and is NOT evidence that somebody else is minting.
		// There is nothing to record, because nothing was observed.
		log.ErrorContext(r.Context(), "setup_pass_not_started",
			"integration", kind, "error", unread.err.Error(),
			"by", attributionOf(r).Name, "operator", attributionOf(r).OperatorID)
		// UNAVAILABLE AND NOT internal_error: the store could not say, which
		// is transient, and a client told "internal error" treats it as
		// terminal. Retried on the undecidable scale: a coordination blip
		// is seconds, not an outage.
		httpjson.UnavailableWith(w, httpjson.CodeUnavailable, authz.RetryUndecidedSeconds,
			httpjson.Detail{
				"hint": "the coordination store could not say whether another node " +
					"is already provisioning this integration; try again",
			})
		return
	case errors.Is(err, errSurfaceHeld):
		httpjson.FailWith(w, http.StatusConflict, httpjson.CodePassInFlight, map[string]string{
			"hint": "another pass for this integration is running; wait for it " +
				"rather than minting twice",
		})
		return
	case errors.Is(err, setup.ErrNoPass):
		httpjson.Fail(w, http.StatusConflict, httpjson.CodeNotProvisionable)
		return
	}

	if err != nil {
		log.ErrorContext(r.Context(), "setup_pass_failed",
			"integration", kind, "run", run.ID, "error", err.Error(),
			"by", attributionOf(r).Name, "operator", attributionOf(r).OperatorID)
		if refuseUnready(w, err) {
			return
		}
		status, code, detail := passFault(err)
		// THE WHOLE RUN, with its findings and attempts: a
		// refusal detail is typed JSON rather than text, so
		// the Findings tab renders the same record it would
		// have read from the runs route. It carries the fault's own
		// words, which quote no config value.
		detail["run"] = run
		detail["hint"] = "nothing this pass had already done is undone, and re-running is safe"
		httpjson.FailWithFields(w, status, code, detail)
		return
	}
	log.InfoContext(r.Context(), "setup_pass_ran",
		"integration", kind, "run", run.ID, "read_only", false,
		"findings", len(run.Findings),
		"by", attributionOf(r).Name, "operator", attributionOf(r).OperatorID)
	httpjson.Write(w, http.StatusOK, run)
}

// passOf is the integration a request asks for a pass of, as it stands, refusing
// one this build runs no pass for and one the company does not have.
func (s *Service) passOf(w http.ResponseWriter, r *http.Request) (integration.Kind, ToolState, bool) {
	kind := integration.Kind(r.PathValue("kind"))
	if !s.passes.Serves(kind) {
		httpjson.FailWith(w, http.StatusConflict, httpjson.CodeNotProvisionable, map[string]string{
			"detail": "this build runs no provisioning pass for " + string(kind),
			"hint":   "its setup is the values on this surface; anything at the third-party app is done there",
		})
		return kind, ToolState{}, false
	}
	fc, ok := s.companyFor(w, r, "no company configuration is active")
	if !ok {
		return kind, ToolState{}, false
	}
	state, ok := s.state(r.Context(), fc.company, fc.roster, kind)
	if !ok {
		refuseKind(w, fc.company, kind)
	}
	return kind, state, ok
}

// passFault is what a pass that ended on err is answered with. NONE SAYS THAT THE APP
// REFUSED: what it refuses is a finding of a pass that ran, and a person told so of an app
// nobody reached goes to look for what is wrong with a key that works.
func passFault(err error) (int, httpjson.Code, httpjson.Detail) {
	if plain, ok := errors.AsType[*integration.Plain](err); ok && plain.Away() {
		return http.StatusBadGateway, httpjson.CodeVendorUnreached, httpjson.Detail{"detail": plain.Says + " Try again."}
	}
	return http.StatusInternalServerError, httpjson.CodePassFailed, httpjson.Detail{}
}

// readOnlyInput is the input every pass starts from, and all a read-only one
// gets: who started it and by what, the address and the key it is read from, and
// nothing that writes.
func (s *Service) readOnlyInput(cause setup.Cause, by iam.Actor) setup.PassInput {
	return setup.PassInput{
		Cause: cause,
		By:    by,
		// THE ADDRESS EVERY RUN GETS, INCLUDING A READ-ONLY ONE. A vendor
		// reads an empty base as "no public base URL" and reports
		// ingress_blocked, and `check` persists its findings through the
		// loop's fold: an address withheld from a read-only run flipped a
		// healthy card to Action required.
		//
		// The permission to register is the SINK, not the address: every
		// vendor gates registration on having one, so a read-only run holding
		// the address still writes nothing at the third-party app, and can
		// say what is TRUE (the webhook points elsewhere, or which Tier A key
		// to set).
		WebhookBase:    s.webhookBase,
		WebhookBaseKey: s.webhookBaseKey,
	}
}

// errSurfaceHeld is a pass not run because another writer holds the surface.
var errSurfaceHeld = errors.New("setupapi: another writer holds this integration")

// leaseUnread is a pass not run because the surface's lease could not be
// read: three-valued, and NOT evidence that somebody else is writing.
type leaseUnread struct{ err error }

func (e leaseUnread) Error() string { return "setupapi: the lease could not be read: " + e.err.Error() }
func (e leaseUnread) Unwrap() error { return e.err }

// runHeld runs one pass of kind under the surface's lease and records what it
// found through the loop's fold: the check and provision routes' pass, and the
// check every access sync ends in ([Service.recheck]), are one machine. ctx is
// never a request's own, which ends with whoever asked.
//
// since, where it is set, answers since when a look is the pass asked for: where the
// status has one that began then or later, no pass runs ([errLookedSince]). It is
// called once, as the pass's turn comes.
//
// It answers the run and the pass's own error; [errSurfaceHeld] or a
// [leaseUnread] where no pass ran; [errStopping] where this node's stop cut it
// off; and [setup.ErrNoPass] for a kind this build runs none for.
func (s *Service) runHeld(ctx context.Context, kind integration.Kind, in setup.PassInput,
	since func() time.Time,
) (*setup.Run, error) {
	// THE GUARD IS TAKEN HERE AND HELD PAST THE RECORD: [setup.Runner.Execute]
	// used to take it and give it back the moment the pass returned, leaving
	// `s.record` below (the write carrying the phase, the findings and the
	// attempts) outside the lease that is supposed to make these rows safe to
	// write. A reconcile tick folding a row it read a moment earlier then put
	// its own copy back over the top.
	//
	// The context it returns carries [setup.PassDeadline], measured from the
	// moment the lease was actually acquired rather than from here, so the
	// margin inside [setup.LeaseTTL] is the whole minute.
	bounded, release, held, err := s.passes.Hold(ctx, kind)
	switch {
	case err != nil:
		return nil, leaseUnread{err: err}
	case !held:
		return nil, errSurfaceHeld
	}
	defer release()

	// READ BEFORE THE PASS, whose outcome is written over this status or not
	// at all: one read after it may be of a connection made meanwhile, which
	// this pass never saw.
	was, unread := s.currentState(bounded, kind)
	switch {
	case since == nil:
	case unread != nil: // whether it was looked at since, nobody can say
		return nil, leaseUnread{err: unread}
	case !was.LastAttemptAt.Before(since()):
		return nil, errLookedSince
	}

	run, err := s.passes.Execute(bounded, kind, in, uuid.NewString())
	if errors.Is(err, setup.ErrNoPass) {
		return nil, err
	}
	recordCtx, cancelRecord := context.WithTimeout(context.WithoutCancel(ctx), setup.RecordDeadline)
	defer cancelRecord()
	if errors.Is(context.Cause(bounded), errStopping) {
		s.cutOff(recordCtx, kind, was, unread)
		return nil, errStopping
	}

	// THE STATUS IS WRITTEN WHETHER OR NOT THE PASS SUCCEEDED, through the
	// fold the loop uses. A pass that failed is a fact about the
	// integration, and hiding it here would leave the screen showing the
	// last good answer under a fresh timestamp.
	//
	// ON A CONTEXT OF ITS OWN, not the pass's, which may be over by now: the
	// work at the vendor is durable, and the record of it has to be. Bounded by
	// [setup.RecordDeadline], the margin this lease deliberately keeps behind
	// the pass.
	s.record(recordCtx, kind, was, unread, run, err)
	return run, err
}

// cutOff leaves an integration whose check this node's stop cut off due at once,
// so the loop of a node that is up makes the look a person asked for. What the
// pass made of being cut off is no fact about the app, and is not recorded. One
// never looked at (no row) is due already.
func (s *Service) cutOff(ctx context.Context, kind integration.Kind, was integration.State, unread error) {
	if unread != nil || was.Kind == "" {
		return
	}
	was.NextAttemptAt = time.Time{}
	if err := s.status.SaveIntegration(ctx, was); err != nil {
		log.WarnContext(ctx, "setup_check_not_handed_on", "integration", kind, "error", err,
			"detail", "the reconcile loop looks at the integration when it was due before")
	}
}

// recheckAfter is the follow-up every access sync carries ([AccessSync.Then]).
func (s *Service) recheckAfter(req AccessSync) func(context.Context) {
	cause := setup.CauseAccess
	if req.AfterSave && len(req.Asks) == 0 { // with one, somebody is back from the vendor
		cause = setup.CauseSave
	}
	return func(ctx context.Context) { s.recheck(ctx, req.Kind, s.readOnlyInput(cause, req.By)) }
}

// recheck is what pressing Check now does, done by the engine once a sync of
// kind's seats has finished: the read-only pass, recorded through the loop's
// fold, so the integration's issues, notes and card say what the sync left
// rather than what the last pass found before it.
//
// NOTHING IS ANSWERED, because nobody is waiting on it: the person's write was
// answered when the sync started, and the tab reads the record this writes.
// A surface another writer holds is left to that writer, whose own pass
// records; a kind this build runs no pass for has nothing to look at.
func (s *Service) recheck(ctx context.Context, kind integration.Kind, in setup.PassInput) {
	if !s.passes.Serves(kind) {
		return
	}
	run, err := s.runHeld(ctx, kind, in, nil)
	switch {
	case errors.Is(err, errSurfaceHeld):
		log.InfoContext(ctx, "setup_access_recheck_deferred", "integration", kind,
			"detail", "another writer holds this integration, and its own pass records")
	case err != nil:
		log.WarnContext(ctx, "setup_access_recheck_failed", "integration", kind,
			"error", err.Error())
	default:
		log.InfoContext(ctx, "setup_access_rechecked", "integration", kind,
			"run", run.ID, "findings", len(run.Findings))
	}
}

// recordEndpoint remembers the address a surface was set up against, for a
// surface whose address only a person can change ([integration.IngressOperator]).
//
// A ROW WITH NOTHING ELSE IN IT, which is the honest shape: no pass has
// observed this surface, so there is no phase, no finding and no attempt to
// report. What the row carries is the one fact only this write knows, and a
// reader that finds a report on it is reading one some other writer put
// there. module is [ToolState.installed]'s.
func (s *Service) recordEndpoint(ctx context.Context, kind integration.Kind, module, base string) {
	if base == "" {
		return
	}
	_, release, held, err := s.passes.Hold(ctx, kind)
	if err != nil || !held {
		log.WarnContext(ctx, "setup_endpoint_unrecorded",
			"integration", kind, "error", errorOrBusy(err),
			"detail", "another writer holds this surface, so the address is "+
				"not recorded and a later change of the public base URL will "+
				"not be reported for it")
		return
	}
	defer release()

	current, err := s.currentState(ctx, kind)
	if err != nil {
		log.WarnContext(ctx, "setup_endpoint_unrecorded",
			"integration", kind, "error", err,
			"detail", "the prior row could not be read, so nothing is written "+
				"over it; a later change of the public base URL will not be "+
				"reported for this surface until a pass records one")
		return
	}
	if current.Endpoint == base && current.Module == module {
		return
	}
	current.Kind, current.Module, current.Endpoint = kind, module, base
	if err := s.status.SaveIntegration(ctx, current); err != nil {
		log.WarnContext(ctx, "setup_endpoint_unrecorded",
			"integration", kind, "error", err,
			"detail", "a later change of the public base URL will not be "+
				"reported for this surface")
	}
}

// runs serves GET /setup/integrations/{kind}/runs.
//
// THE ROUTE THAT MADE THE OTHER ONE REACHABLE. `runs/{id}` could answer one
// pass and nothing could name an id, so it was reachable only by a caller that
// had just started a pass itself — an operator opening a Findings tab had no
// way in. The loop's passes are in it as well as those a person started. The
// listing is deliberately THIS NODE's: a pass is executed by whichever node held
// the surface's lease and remembered in that node's own process, so the answer
// says so rather than implying a fleet history it does not have.
func (s *Service) runs(w http.ResponseWriter, r *http.Request) {
	kind := integration.Kind(r.PathValue("kind"))
	if !kind.Valid() && !s.passes.Serves(kind) {
		httpjson.FailWith(w, http.StatusNotFound, httpjson.CodeRunNotFound, map[string]string{
			"hint": "there is no integration or connection called " + string(kind),
		})
		return
	}
	recent := s.passes.Recent(kind)
	if recent == nil {
		// AN EMPTY LIST, never null: a client rendering `runs.length`
		// should not have to guard the field as well.
		recent = []setup.Run{}
	}
	httpjson.Write(w, http.StatusOK, map[string]any{
		"runs": recent,
		// SAYS WHOSE HISTORY THIS IS. An operator reading an empty list on
		// a fleet where another node ran the pass is looking at an honest
		// answer to a question they did not mean to ask.
		"scope": "this node",
	})
}

// runByID serves GET /setup/integrations/{kind}/runs/{id}.
func (s *Service) runByID(w http.ResponseWriter, r *http.Request) {
	run, ok := s.passes.Get(integration.Kind(r.PathValue("kind")), r.PathValue("id"))
	if !ok {
		httpjson.FailWith(w, http.StatusNotFound, httpjson.CodeRunNotFound, map[string]string{
			"hint": "a run is remembered by the node that executed it, and only " +
				"for the last few passes",
		})
		return
	}
	httpjson.Write(w, http.StatusOK, run)
}

// currentState is the row a surface already has, or the error that stopped
// this node reading it.
//
// THREE-VALUED, and every caller reads the error as a reason to write
// NOTHING. The row carries attempts, cadence, the registered address and the
// last fault on the FLEET's store, so a failed read is not evidence of no row:
// folding it into the zero State and saving is a blind overwrite that a short
// coordination blip turns into erased history reported as freshly reconciled.
//
// An absent row IS the zero State, a real answer, not an error. The status
// alone, by its key at the read term: no write here reads the findings.
func (s *Service) currentState(
	ctx context.Context, kind integration.Kind,
) (integration.State, error) {
	state, _, err := s.status.LoadIntegration(ctx, kind)
	return state, err
}

// record folds a pass's outcome into the fleet's integration status, over
// current: the row this integration had as the pass began, so attempts and
// settled-at carry across rather than resetting because a person pressed a
// button. unread is why it could not be read.
func (s *Service) record(
	ctx context.Context, kind integration.Kind, current integration.State, unread error,
	run *setup.Run, passErr error,
) {
	if run == nil {
		return
	}
	now := s.now()
	if unread != nil {
		// NOTHING IS WRITTEN. See [Service.currentState]: without the
		// prior row this would save a state built from an empty one,
		// erasing the attempts, the cadence and the address the surface
		// had. The pass itself happened and its work is durable; what is
		// lost is the record of it, which the loop's next tick rebuilds.
		log.WarnContext(ctx, "setup_status_unreadable",
			"integration", kind, "error", unread,
			"detail", "the pass ran; its outcome is not recorded, and the "+
				"loop's next tick reports it")
		return
	}
	integration.LogWhole(ctx, kind, run.Findings, passErr)
	// AS OF WHEN THE PASS BEGAN, which is what the loop writes of its own: a look can't
	// have seen what changed at the app after that, and a check asks for one that began
	// since ([CheckAsked]).
	next, forget := integration.Observe(current, kind, run.Findings, passErr, run.StartedAt)
	next.Module = s.passes.Module(kind)
	// THE ADDRESS THIS PASS RAN AGAINST, and only where this pass is what
	// keeps that address current — the same three-way rule the loop applies,
	// through the same helper, so a row cannot mean one thing when a tick
	// wrote it and another when a button did.
	integration.StampEndpoint(&next, s.passes.Ingress(kind), s.webhookBase)
	if forget {
		if err := s.status.ForgetIntegration(ctx, kind); err != nil {
			log.WarnContext(ctx, "setup_status_not_forgotten",
				"integration", kind, "error", err)
		}
		return
	}
	// The SAME cadence the loop computes, so the next tick is due when the
	// loop would have made it due. A pass by hand changes what is true, not
	// how often the engine looks ([integration.Observe]).
	next.Again(now.Add(integration.Schedule{}.WithDefaults().
		Next(next.Report, next.Attempts)))
	if err := s.status.RecordPass(ctx, next); err != nil {
		// The pass happened and its work at the third-party app is durable. What is
		// lost is the record, so the loop re-runs a pass with nothing left
		// to do, which is the cheap failure.
		log.WarnContext(ctx, "setup_status_unrecorded", "integration", kind, "error", err)
	}
}

func (s *Service) now() time.Time {
	if s.clock != nil {
		return s.clock()
	}
	return time.Now().UTC()
}

// sinkFactory is how the service obtains a recorder for a pass, recording
// what it seals under the party the pass runs for.
type sinkFactory func(by iam.Actor) (provision.TokenSink, error)

// errorOrBusy names why a status write did not happen: the store's own failure
// when there was one, or the peer that holds the surface when there was not.
func errorOrBusy(err error) string {
	if err != nil {
		return err.Error()
	}
	return "another writer holds this surface"
}
