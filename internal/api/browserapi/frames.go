package browserapi

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/api/auth"
	"github.com/crewlet/crewlet/internal/api/httpjson"
	"github.com/crewlet/crewlet/internal/api/operator"
	"github.com/crewlet/crewlet/internal/api/paced"
	"github.com/crewlet/crewlet/internal/api/pagepolicy"
	"github.com/crewlet/crewlet/internal/api/queries"
	"github.com/crewlet/crewlet/internal/api/stream"
	"github.com/crewlet/crewlet/internal/authz"
	"github.com/crewlet/crewlet/internal/browser"
	"github.com/crewlet/crewlet/internal/browser/screen"
	"github.com/crewlet/crewlet/internal/events/types"
)

// serveFrames is the stream, in the package doc's order: the reader rule
// before anything is read, decided or recorded; the caller and the parameters;
// the decision on the run's seat; the hold; the watch judged, refused before
// any stream where the record the decision read gives nothing to stream; the
// start record, BEFORE THE SEAT'S HOLDER IS ASKED; the watch started; then the
// records until something ends the stream, and the end record whatever did.
func (s *Service) serveFrames(w http.ResponseWriter, r *http.Request) {
	if s.o.CrossSite.RefuseUnnamedReader(w, r) {
		return
	}
	principal, ok := auth.Caller(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	turnID := r.PathValue("turn_id")
	launch, ok := launchOf(w, r)
	if !ok {
		return
	}
	run, found, err := s.o.Decide(ctx, turnID)
	if err != nil {
		refuseDecision(ctx, w, err)
		return
	}
	// A TAKE'S ADMISSION, which may_control is told from, is decided on the
	// record the decision read, and again by the hold wherever it keeps the
	// stream, never by Recheck, whose refusal would end a stream its reader
	// may still watch.
	mayTake := s.takeAdmitted(ctx, turnID, launch, run, found)
	offer := &offered{admitted: mayTake}
	held := s.o.Holds.Hold(ctx, s.o.Credentials, r, stream.HoldOptions{
		Recheck: func(ctx context.Context) authz.Decision { return s.o.Recheck(ctx, run.AgentHandle) },
		Kept:    func(ctx context.Context) { offer.set(s.takeAdmitted(ctx, turnID, launch, run, found)) }})
	defer held.Release()
	rec := watchRecord{by: auth.AttributionOf(ctx), session: uuid.Must(uuid.NewV7()), run: run, launch: launch}
	admitted, err := s.o.Watches.Admit(screen.WatchSpec{Run: run, Found: found, LaunchID: launch,
		Session: rec.session, Person: principal.ID, Name: rec.by.Name, TakeAdmitted: mayTake})
	var unwatchable *screen.Unwatchable
	switch {
	case errors.As(err, &unwatchable):
		refusalOf(unwatchable).write(w)
		return
	case err != nil:
		// A watch naming no person, or a name past its bound: this node's
		// fault, which no wait clears.
		stream.LogFailed(ctx, log, "executor_browser_watch_failed", err)
		httpjson.Fail(w, http.StatusInternalServerError, httpjson.CodeInternalError)
		return
	}
	// THE START IS RECORDED BEFORE THE SEAT'S HOLDER IS ASKED, so a watch whose
	// start cannot be recorded starts nothing (the package doc's "One watch,
	// two records").
	started := s.o.Now()
	if err = operator.Publish(ctx, s.o.Audit, rec.record(types.WatchStarted, "", 0)); err != nil {
		unavailable(ctx, w, "executor_browser_watch_unrecorded", err, turnID, launch)
		return
	}
	st, err := s.o.Watches.Watch(ctx, admitted)
	if err != nil {
		// THE FOLLOWERS HAVE CLOSED, the node draining: the watch recorded as
		// started ends draining, as one open as the drain began does.
		operator.Audit(ctx, s.o.Audit,
			rec.record(types.WatchEnded, types.WatchDraining, s.o.Now().Sub(started)))
		unavailable(ctx, w, "executor_browser_watch_unavailable", err, turnID, launch)
		return
	}
	offer.attach(st)
	ended := types.WatchClosed
	defer func() {
		st.Close()
		operator.Audit(ctx, s.o.Audit, rec.record(types.WatchEnded, ended, s.o.Now().Sub(started)))
	}()
	h := w.Header()
	pagepolicy.Download(h)
	h.Set("Content-Type", StreamType)
	h.Set("Cache-Control", "no-store")
	h.Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	pw := paced.NewWriter(w, s.o.Now)
	defer pw.End()
	end := s.follow(ctx, pw, st, held, helloHead{head: head{Kind: KindHello}, V: StreamVersion,
		Session: rec.session, TurnID: turnID, LaunchID: launch, MaxFrameBytes: browser.MaxFrameBytes})
	ended = end.Reason
	if slices.Contains(StreamEnds(), end.Reason) {
		// The reader is told why, where it still reads: one that left, or was
		// cut for its pace, is told nothing, and the watch ended as it did.
		_ = writeRecord(pw, end, nil)
	}
}

// follow writes hello, then each record the stream takes, a keepalive after
// [Keepalive] of quiet, until something ends the watch, and answers the end
// record that says how. ITS ONE GOROUTINE IS THE REQUEST'S: it waits on the
// stream, the hold, the drain, the request and the keepalive in one select.
// AN END IS DECIDED AT THE LOOP'S HEAD, BEFORE EACH RECORD ([Service.stopped]):
// a pass takes one record at most, and waits only when the stream holds none,
// so a page that changes during every write is ended after the record in
// flight rather than written for as long as it changes.
func (s *Service) follow(ctx context.Context, pw *paced.Writer, st Watched, held *stream.Held,
	hello helloHead) endHead {

	if err := writeRecord(pw, hello, nil); err != nil {
		return wrote(ctx, err)
	}
	keepalive := time.NewTimer(Keepalive)
	defer keepalive.Stop()
	for {
		if end, ok := s.stopped(ctx, held); ok {
			return end
		}
		taken, ok, err := st.Take()
		switch {
		case err != nil:
			return followerEnd(ctx, err)
		case ok:
			if err := writeTaken(pw, taken); err != nil {
				return wrote(ctx, err)
			}
			keepalive.Reset(Keepalive)
			continue
		}
		select {
		case <-ctx.Done():
		case <-s.ending:
		case <-held.Done():
		case <-st.Ready():
		case <-keepalive.C:
			if err := writeRecord(pw, head{Kind: KindKeepalive}, nil); err != nil {
				return wrote(ctx, err)
			}
			keepalive.Reset(Keepalive)
		}
	}
}

// stopped is the end of a watch something beside its stream ended, in the
// order each wins: its reader gone, told nothing; its credential let go
// ([heldEnd]); the node's drain, a stream begun after it included. False while
// none has.
func (s *Service) stopped(ctx context.Context, held *stream.Held) (endHead, bool) {
	select {
	case <-ctx.Done():
		return endOf(types.WatchClosed), true
	default:
	}
	select {
	case <-held.Done():
		return heldEnd(held.Ending()), true
	default:
	}
	select {
	case <-s.ending:
		return endOf(types.WatchDraining), true
	default:
		return endHead{}, false
	}
}

// writeTaken writes what the stream handed over: its view, or its frame with
// the JPEG as the payload.
func writeTaken(pw *paced.Writer, taken screen.Record) error {
	if taken.View != nil {
		return writeRecord(pw, viewHead{head: head{Kind: KindView}, View: taken.View}, nil)
	}
	return writeRecord(pw, frameHead{head: head{Kind: KindFrame, Bytes: len(taken.JPEG)}, Frame: *taken.Frame},
		taken.JPEG)
}

// endedBy is how a watch ended whose record could not be written: cut for its
// pace (paced.ErrTooSlow), or its reader gone, and a head past its bound a
// failure of this node.
func endedBy(err error) types.WatchEnd {
	switch {
	case errors.Is(err, paced.ErrTooSlow):
		return types.WatchTooSlow
	case errors.Is(err, errHeadTooLarge):
		return types.WatchFailed
	}
	return types.WatchClosed
}

// wrote is the end of a watch whose record could not be written ([endedBy]),
// a head past its bound logged as the defect it is.
func wrote(ctx context.Context, err error) endHead {
	end := endedBy(err)
	if end == types.WatchFailed {
		log.ErrorContext(ctx, "executor_browser_record_refused", "error", err.Error())
	}
	return endOf(end)
}

// heldEnd is the end of a watch whose credential let it go: refused, a
// sign-out included, carrying the refusal a request presenting the credential
// now is answered with ([stream.Ending.Envelope]); failed where this node
// could not decide it.
func heldEnd(e stream.Ending) endHead {
	switch e.Kind {
	case stream.EndRefused, stream.EndSignedOut:
		status, code, detail := e.Envelope()
		return refusal{status: status, code: code, detail: detail}.ended(types.WatchRefused)
	}
	return endOf(types.WatchFailed)
}

// followerEnd is the end of a watch its follower ended ([screen.Ended]): the
// record's not_running or no_browser, carrying the refusal a watch of the
// record meets now ([refusalOf]); superseded, draining or failed as named; and
// failed, logged, for anything else.
func followerEnd(ctx context.Context, err error) endHead {
	var ended *screen.Ended
	switch {
	case !errors.As(err, &ended):
	case ended.Unwatchable != nil &&
		(ended.Reason == types.WatchNotRunning || ended.Reason == types.WatchNoBrowser):
		return refusalOf(ended.Unwatchable).ended(ended.Reason)
	case ended.Reason == types.WatchSuperseded || ended.Reason == types.WatchDraining ||
		ended.Reason == types.WatchFailed:
		return endOf(ended.Reason)
	}
	log.WarnContext(ctx, "executor_browser_follower_failed", "error", err.Error())
	return endOf(types.WatchFailed)
}

// launchOf reads the one parameter the stream takes, `launch_id`, exactly
// once and a UUID, refusing anything else `bad_params`: a parameter a newer
// dashboard sends that this node does not read would stream it short.
func launchOf(w http.ResponseWriter, r *http.Request) (uuid.UUID, bool) {
	query, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		badParams(w, "the query string is not one this stream can read: "+err.Error())
		return uuid.Nil, false
	}
	for _, name := range slices.Sorted(maps.Keys(query)) {
		if name != "launch_id" {
			badParams(w, fmt.Sprintf("the %s parameter is not one this stream reads: it takes launch_id alone",
				name))
			return uuid.Nil, false
		}
	}
	values := query["launch_id"]
	if len(values) != 1 {
		badParams(w, "the launch_id parameter names the job watched, exactly once: a run can launch more "+
			"than one job, and a browser is its job's")
		return uuid.Nil, false
	}
	launch, err := uuid.Parse(values[0])
	if err != nil || launch == uuid.Nil {
		badParams(w, fmt.Sprintf("the launch_id parameter is the job's id, a UUID, and %q isn't one",
			values[0]))
		return uuid.Nil, false
	}
	return launch, true
}

// badParams refuses a request whose parameters this stream does not take.
func badParams(w http.ResponseWriter, why string) {
	httpjson.FailWithFields(w, http.StatusBadRequest, httpjson.CodeBadParams, httpjson.Detail{"detail": why})
}

// refuseDecision answers a watch its decision did not admit, as the question
// route answers `executor_browser`, which the same decision makes: a refusal
// by the authority table's mapping, the one a held stream's decision ends it
// with, a node that cannot decide yet 503, and anything else the fault it is.
func refuseDecision(ctx context.Context, w http.ResponseWriter, err error) {
	var refused *queries.Refusal
	switch {
	case errors.As(err, &refused):
		status, code, detail := authz.RefusalFields(refused.Decision)
		refusal{status: status, code: code, detail: detail}.write(w)
	case errors.Is(err, queries.ErrUnavailable):
		stream.LogUnavailable(ctx, log, "executor_browser_watch_undecided", err)
		u := stream.UnavailableOf(err)
		httpjson.UnavailableWith(w, httpjson.CodeUnavailable, u.RetryAfter, u.Fields())
	default:
		stream.LogFailed(ctx, log, "executor_browser_watch_failed", err)
		httpjson.Fail(w, http.StatusInternalServerError, httpjson.CodeInternalError)
	}
}

// unavailable answers a watch this node could not start, 503 with the wait
// that clears it where one does.
func unavailable(ctx context.Context, w http.ResponseWriter, event string, err error, turnID string,
	launch uuid.UUID) {

	stream.LogUnavailable(ctx, log, event, err, "turn_id", turnID, "launch_id", launch.String())
	u := stream.UnavailableOf(err)
	httpjson.UnavailableWith(w, httpjson.CodeUnavailable, u.RetryAfter, u.Fields())
}

// refusal is what a request is refused with: its HTTP status, code and
// detail. Before the stream it is the answer ([refusal.write]); a stream that
// ends for the same cause carries it ([refusal.ended]), so a refusal during
// the stream reads as the same refusal before it.
type refusal struct {
	status int
	code   httpjson.Code
	detail httpjson.Detail
}

// write answers the request with r, before any stream.
func (r refusal) write(w http.ResponseWriter) { httpjson.FailWithFields(w, r.status, r.code, r.detail) }

// ended is the end record of reason, carrying r as [refusal.write] answers it:
// its envelope, and its status beside it.
func (r refusal) ended(reason types.WatchEnd) endHead {
	return endHead{head: head{Kind: KindEnd}, Reason: reason, Refusal: httpjson.Envelope(r.code, r.detail),
		RefusalStatus: r.status}
}

// endOf is the end record of reason, an end no request before the stream is
// refused for.
func endOf(reason types.WatchEnd) endHead { return endHead{head: head{Kind: KindEnd}, Reason: reason} }

// refusalOf is a watch its record refuses, as it is answered before any
// stream and as a stream the record ended says it: `409 not_running` with the
// record's status, or `409 no_browser` with what the record says of the
// browser and the floor it is shown at.
func refusalOf(u *screen.Unwatchable) refusal {
	if u.Outcome == screen.OutcomeNotRunning {
		return refusal{status: http.StatusConflict, code: httpjson.CodeNotRunning,
			detail: httpjson.Detail{"status": u.Status}}
	}
	detail := httpjson.Detail{"outcome": u.Outcome, "reason": "", "cause": "", "floor": u.Floor,
		"chromium_major": 0}
	if b := u.Browser; b != nil {
		detail["reason"], detail["cause"], detail["chromium_major"] = b.Reason, b.Cause, b.ChromiumMajor
	}
	return refusal{status: http.StatusConflict, code: httpjson.CodeNoBrowser, detail: detail}
}
