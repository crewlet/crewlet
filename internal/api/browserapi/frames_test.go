package browserapi_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/api/auth"
	"github.com/crewlet/crewlet/internal/api/browserapi"
	"github.com/crewlet/crewlet/internal/api/httpjson"
	"github.com/crewlet/crewlet/internal/api/paced"
	"github.com/crewlet/crewlet/internal/api/stream"
	"github.com/crewlet/crewlet/internal/authz"
	"github.com/crewlet/crewlet/internal/browser"
	"github.com/crewlet/crewlet/internal/browser/screen"
	"github.com/crewlet/crewlet/internal/coord"
	coordmemory "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/recordseal"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// A STREAM IS OPENED ONLY BY A REQUEST THAT NAMES ITS READER.
//
// A watch is recorded in its reader's name and turns the box's screen on, and
// the session cookie rides a navigation, a link or an image from a page
// elsewhere, none of which can name a reader. So a request carrying the cookie
// and naming none in the header, a handshake naming it only in its URL
// included, is refused `403 csrf_origin` first: no record is read, so nothing
// is decided or held, nothing is audited and no follower is asked. The same
// request naming its reader in the header is streamed.
// Mutations: drop the handler's RefuseUnnamedReader, or take a handshake's
// reader parameter as naming its reader, and a request naming none in the
// header goes on past the rule.
func TestAStreamIsOpenedOnlyByARequestThatNamesItsReader(t *testing.T) {
	t.Parallel()
	w := &watches{}
	s := newSurface(t, w, readyRun())
	for _, q := range []request{
		{as: ana, target: frames, unnamed: true},
		{as: ana, target: frames + "&" + auth.ReaderParam + "=" + ana.ID.String(), unnamed: true, handshake: true},
	} {
		unnamed := s.serve(t, q)
		if code := unnamed.code(); code != http.StatusForbidden {
			unnamed.leave()
			t.Fatalf("a cookie naming no reader in the header (handshake %v) was answered %d, want 403",
				q.handshake, code)
		}
		if body := unnamed.refusal(t); body["error"] != string(httpjson.CodeCSRFOrigin) {
			t.Errorf("a cookie naming no reader in the header (handshake %v) was refused %v, want csrf_origin",
				q.handshake, body)
		}
	}
	if reads, asked, records := s.runs.reads.Load(), w.asked(), len(s.audit.taken()); reads != 0 ||
		asked != 0 || records != 0 {
		t.Errorf("the refused requests read %d records, asked %d followers and were audited %d times, want "+
			"none", reads, asked, records)
	}
	named := s.serve(t, request{as: ana, target: frames})
	if code := named.code(); code != http.StatusOK {
		t.Fatalf("the cookie naming its reader was answered %d, want the stream", code)
	}
	if _, head := named.next(t); head["kind"] != "hello" {
		t.Errorf("the stream opened with %v, want hello", head)
	}
	named.leave()
}

// ONLY THE PEOPLE WHO LEAD A SEAT ARE STREAMED ITS BROWSER, and an
// administrator: a page can show a credential, so the screen is decided on the
// run's seat as its state is, and never for an agent seat or an assistant,
// which the router refuses before the handler reads any record. A lead's own
// machine token is the lead.
//
// Mutation: mount the route on `audit.read`, and the lead's assistant is
// streamed.
func TestOnlyThePeopleWhoLeadASeatAreStreamedItsBrowser(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name   string
		as     iam.Principal
		status int
		reason authz.Reason
		read   bool
	}{
		{"the seat's lead", ana, http.StatusOK, "", true},
		{"an administrator", root, http.StatusOK, "", true},
		{"the lead's machine token", token(ana), http.StatusOK, "", true},
		{"a lead of another seat", bo, http.StatusForbidden, authz.ReasonNotSelf, true},
		{"an agent seat", agent, http.StatusForbidden, authz.ReasonSeatRefused, false},
		{"the lead's assistant", assisted(ana), http.StatusForbidden, authz.ReasonAssistRefused, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			w := &watches{}
			s := newSurface(t, w, readyRun())
			resp := s.serve(t, request{as: c.as, target: frames})
			if code := resp.code(); code != c.status {
				t.Fatalf("answered %d, want %d", code, c.status)
			}
			if c.status == http.StatusOK {
				if _, head := resp.next(t); head["kind"] != "hello" {
					t.Errorf("the stream opened with %v, want hello", head)
				}
				resp.leave()
			} else {
				body := resp.refusal(t)
				if body["reason"] != string(c.reason) {
					t.Errorf("refused %v, want the reason %s", body, c.reason)
				}
				if c.reason == authz.ReasonAssistRefused &&
					body["detail"] != authz.AssistNeverSentence(authz.ActionBrowserWatch) {
					t.Errorf("the assistant was refused %v, want the person's sentence", body)
				}
			}
			if read := s.runs.reads.Load() > 0; read != c.read {
				t.Errorf("the run's record was read: %v, want %v", read, c.read)
			}
			if started := w.asked() > 0; started != (c.status == http.StatusOK) {
				t.Errorf("a watch was started: %v", started)
			}
		})
	}
}

// THE STREAM IS SERVED INERT UNDER A FIXED TYPE: the screen is somebody's bytes
// on the session's origin, so it carries a repository download's headers
// (ADR-0153) under a type no browser renders, never cached and never held back
// by a proxy that buffers.
//
// Mutation: drop pagepolicy.Download, and the stream goes out with no policy.
func TestTheStreamIsServedInertUnderAFixedType(t *testing.T) {
	t.Parallel()
	s := newSurface(t, &watches{}, readyRun())
	resp := s.serve(t, request{as: ana, target: frames})
	if code := resp.code(); code != http.StatusOK {
		t.Fatalf("answered %d, want the stream", code)
	}
	for key, want := range map[string]string{
		"Content-Type":                 browserapi.StreamType,
		"Cache-Control":                "no-store",
		"X-Accel-Buffering":            "no",
		"Content-Security-Policy":      "default-src 'none'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'; sandbox",
		"X-Content-Type-Options":       "nosniff",
		"X-Frame-Options":              "DENY",
		"Referrer-Policy":              "no-referrer",
		"Cross-Origin-Resource-Policy": "same-origin",
	} {
		if got := resp.header.Get(key); got != want {
			t.Errorf("%s is %q, want %q", key, got, want)
		}
	}
	resp.leave()
}

// fleet is a fleet broker that hears nothing, counting what a follower asks of
// it: an ask of a seat's holder, or a subscription to a job's screen, which
// it refuses while deaf is set.
type fleet struct {
	mu      sync.Mutex
	asks    int
	listens int
	deaf    error
}

func (f *fleet) AskEach(context.Context, string, []byte, func([]byte) bool) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.asks++
	return nil
}

func (f *fleet) Listen(context.Context, string, queue.ListenFunc) (queue.Unsubscribe, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.listens++
	if f.deaf != nil {
		return nil, f.deaf
	}
	return func(context.Context) error { return nil }, nil
}

// counts is how many times the fleet was asked and listened to.
func (f *fleet) counts() (asks, listens int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.asks, f.listens
}

// followersOn is a node's real followers of the fleet heard, whose run records
// are records and whose seats nothing holds, closed as t ends.
func followersOn(t *testing.T, heard *fleet, records *runs) *screen.Followers {
	t.Helper()
	return followersOver(t, heard, records, coordmemory.New())
}

// followersOfAHeldSeat is followersOn where node B holds readyRun's seat, so
// a watch started asks the fleet for B's answer.
func followersOfAHeldSeat(t *testing.T, heard *fleet, records *runs) *screen.Followers {
	t.Helper()
	leases := coordmemory.New()
	seat := coord.SeatResource(uuid.MustParse(readyRun().AgentID))
	if lease, _, err := leases.TryAcquire(t.Context(), seat, coord.AcquireOptions{
		Owner: "node-b:" + uuid.NewString(), TTL: time.Hour}); err != nil || lease == nil {
		t.Fatalf("hold the seat for node B: %v", err)
	}
	return followersOver(t, heard, records, leases)
}

// followersOver is a node's real followers of the fleet heard, whose run
// records are records and whose seats' holders leases names, closed as t ends.
func followersOver(t *testing.T, heard *fleet, records *runs, leases coord.LeaseGetter) *screen.Followers {
	t.Helper()
	wires, err := screen.NewWires(recordseal.OneKey("k1", "the frames stream's fleet key"))
	if err != nil {
		t.Fatal(err)
	}
	followers, err := screen.NewFollowers(t.Context(), screen.FleetOptions{Node: "node-a", Broker: heard,
		Leases: leases, Wires: wires, Records: records})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { followers.Close(context.WithoutCancel(t.Context())) })
	return followers
}

// A RUN WITH NO BROWSER TO WATCH IS REFUSED BEFORE THE STREAM STARTS, by the
// record the decision read, over the node's real followers: `409 not_running`
// with the record's status for no record, a launch a later one replaced and a
// run that no longer runs with no box held, and `ended` for a running one whose
// stop is decided; `409 no_browser` with the browser's account and the floor
// for none, withheld and below the floor; and a parameter the stream does not
// take is `400 bad_params`. Nothing is audited and no follower asks or listens.
// A parked run holding its box is no refusal: it is watched as `box_paused`
// until the record names the next launch or its ending is decided.
//
// Mutations, each red: start the stream and end it, and every case answers
// 200; judge the record by its status alone, and the stopped run's is 200.
func TestARunWithNoBrowserToWatchIsRefusedBeforeTheStreamStarts(t *testing.T) {
	t.Parallel()
	with := func(change func(*sandbox.PendingRun)) sandbox.PendingRun {
		run := readyRun()
		change(&run)
		return run
	}
	for _, c := range []struct {
		name   string
		run    *sandbox.PendingRun
		target string
		status int
		code   httpjson.Code
		detail map[string]any
	}{
		{"no record", nil, frames, http.StatusConflict, httpjson.CodeNotRunning, map[string]any{"status": ""}},
		{"a launch a later one replaced", new(with(func(r *sandbox.PendingRun) { r.LaunchID = uuid.NewString() })),
			frames, http.StatusConflict, httpjson.CodeNotRunning, map[string]any{"status": sandbox.StatusReplaced}},
		{"a run that no longer runs", new(with(func(r *sandbox.PendingRun) { r.Status = sandbox.StatusResumed })),
			frames, http.StatusConflict, httpjson.CodeNotRunning, map[string]any{"status": sandbox.StatusResumed}},
		{"a running run whose stop is decided", new(with(func(r *sandbox.PendingRun) {
			r.Ending = &sandbox.RecordedEnding{ID: "ending-1", Reclaim: true}
			r.Stop = &sandbox.RunStop{By: "founder", ByKind: "human"}
		})), frames, http.StatusConflict, httpjson.CodeNotRunning, map[string]any{"status": screen.StatusEnded}},
		{"no browser", new(with(func(r *sandbox.PendingRun) { r.Launch.Browser = nil })), frames,
			http.StatusConflict, httpjson.CodeNoBrowser, map[string]any{"outcome": "no_browser", "reason": "",
				"cause": "", "floor": float64(browser.MinChromiumMajor), "chromium_major": float64(0)}},
		{"a withheld browser", new(with(func(r *sandbox.PendingRun) {
			r.Launch.Browser = &types.ExecutorBrowser{State: browser.EnsureWithheld,
				Reason: browser.ReasonNodeMissing, Cause: browser.CauseNotOnPath}
		})), frames, http.StatusConflict, httpjson.CodeNoBrowser, map[string]any{"outcome": "withheld",
			"reason": string(browser.ReasonNodeMissing), "cause": string(browser.CauseNotOnPath),
			"floor": float64(browser.MinChromiumMajor), "chromium_major": float64(0)}},
		{"a browser below the floor", new(with(func(r *sandbox.PendingRun) {
			r.Launch.Browser.ChromiumMajor = browser.MinChromiumMajor - 1
		})), frames, http.StatusConflict, httpjson.CodeNoBrowser, map[string]any{
			"outcome": "live_view_unavailable", "reason": "", "cause": "",
			"floor":          float64(browser.MinChromiumMajor),
			"chromium_major": float64(browser.MinChromiumMajor - 1)}},
		{"a parameter the stream does not take", new(readyRun()), frames + "&after=7", http.StatusBadRequest,
			httpjson.CodeBadParams, nil},
		{"a launch named twice", new(readyRun()), frames + "&launch_id=" + launch.String(),
			http.StatusBadRequest, httpjson.CodeBadParams, nil},
		{"a launch that is no UUID", new(readyRun()), "/executors/t1/browser/frames?launch_id=job-1",
			http.StatusBadRequest, httpjson.CodeBadParams, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			heard, records := &fleet{}, newRuns()
			if c.run != nil {
				records = newRuns(*c.run)
			}
			s := newSurfaceOver(t, browserapi.Followers(followersOn(t, heard, records)), records)
			resp := s.serve(t, request{as: ana, target: c.target})
			if code := resp.code(); code != c.status {
				resp.leave()
				t.Fatalf("answered %d, want %d", code, c.status)
			}
			body := resp.refusal(t)
			if body["error"] != string(c.code) {
				t.Errorf("refused %v, want %s", body, c.code)
			}
			for key, want := range c.detail {
				if body[key] != want {
					t.Errorf("refused with %s %#v, want %#v", key, body[key], want)
				}
			}
			heard.mu.Lock()
			defer heard.mu.Unlock()
			if heard.asks != 0 || heard.listens != 0 || len(s.audit.taken()) != 0 {
				t.Errorf("a refused watch asked %d holders, listened %d times and was audited %d times, "+
					"want none", heard.asks, heard.listens, len(s.audit.taken()))
			}
		})
	}
}

// A STREAM THIS NODE CANNOT START YET SAYS WHEN TO ASK AGAIN: a run record
// it cannot read, so cannot decide the watch on, and followers that closed as
// the node drains are each refused `503 unavailable` with the Retry-After a
// wait clears it by, no hello written. A record unread refuses the watch
// before it is judged, so nothing is recorded; followers that closed refuse it
// only once its start is recorded, so it is recorded as started and as ended
// `draining`, one session, lasting as long as its start took to record.
//
// Mutations: answer a watch the closed followers refuse 500, and the drain's
// case says nothing of when to ask again; record no end of it, an end other
// than draining, or one with no duration, and its records are red.
func TestAStreamThisNodeCannotStartYetSaysWhenToAskAgain(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name    string
		build   func(t *testing.T) *surface
		drained bool
	}{
		{"a run record it cannot read", func(t *testing.T) *surface {
			records := newRuns(readyRun())
			records.unread = errors.New("the coordination store did not answer")
			return newSurfaceOver(t, &watches{}, records)
		}, false},
		{"followers that closed", func(t *testing.T) *surface {
			records := newRuns(readyRun())
			followers := followersOn(t, &fleet{}, records)
			followers.Close(context.WithoutCancel(t.Context()))
			return newSurfaceOver(t, browserapi.Followers(followers), records)
		}, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				s := c.build(t)
				release := s.audit.hold()
				resp := s.serve(t, request{as: ana, target: frames})
				// A START TAKES ITS TIME TO RECORD, which a watch's end
				// counts in how long the watch lasted.
				const took = 3 * time.Second
				time.Sleep(took)
				release(nil)
				if code := resp.code(); code != http.StatusServiceUnavailable {
					resp.leave()
					t.Fatalf("answered %d, want 503", code)
				}
				if body := resp.refusal(t); body["error"] != string(httpjson.CodeUnavailable) {
					t.Errorf("refused %v, want unavailable", body)
				}
				if after, err := strconv.Atoi(resp.header.Get("Retry-After")); err != nil || after < 1 {
					t.Errorf("Retry-After is %q, want the wait that clears it", resp.header.Get("Retry-After"))
				}
				taken := s.audit.taken()
				if !c.drained {
					if len(taken) != 0 {
						t.Errorf("a watch refused before it was judged was recorded %d times", len(taken))
					}
					return
				}
				if len(taken) != 2 {
					t.Fatalf("a watch the closed followers refused was recorded %d times, want its start and "+
						"its end", len(taken))
				}
				started, ended := taken[0], taken[1]
				if started.Phase != types.WatchStarted || ended.Phase != types.WatchEnded ||
					ended.EndedBy != types.WatchDraining || ended.Session != started.Session ||
					ended.DurationMS != took.Milliseconds() {
					t.Errorf("recorded %+v then %+v, want a start then an end draining of one session, "+
						"lasting %v", started, ended, took)
				}
			})
		})
	}
}

// A REFUSAL BEFORE THE STREAM IS MADE AT ITS STEP, in the reference's order,
// over the node's real followers and a run that has ended: a node that cannot
// read the run's record answers the decision's `503 unavailable` before the
// record is judged, never its `409`; followers closed as the node shuts down
// refuse only a watch the record admits, so the record's `409 not_running` is
// answered first. Neither records anything, asks the fleet or listens to it.
//
// Mutations: judge a record the decision could not read as no record, and the
// first case is refused 409; refuse a watch on closed followers before its
// record is judged, and the second is answered as the node's state.
func TestARefusalBeforeTheStreamIsMadeAtItsStep(t *testing.T) {
	t.Parallel()
	ended := readyRun()
	ended.Status = sandbox.StatusResumed
	for _, c := range []struct {
		name           string
		unread, closed bool
		status         int
		code           httpjson.Code
	}{
		{"a record this node cannot read, of a run that ended", true, false, http.StatusServiceUnavailable,
			httpjson.CodeUnavailable},
		{"followers that closed, asked of a run that ended", false, true, http.StatusConflict,
			httpjson.CodeNotRunning},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			heard, records := &fleet{}, newRuns(ended)
			if c.unread {
				records.unread = errors.New("the coordination store did not answer")
			}
			followers := followersOn(t, heard, records)
			if c.closed {
				followers.Close(context.WithoutCancel(t.Context()))
			}
			s := newSurfaceOver(t, browserapi.Followers(followers), records)
			resp := s.serve(t, request{as: ana, target: frames})
			if code := resp.code(); code != c.status {
				resp.leave()
				t.Fatalf("answered %d, want %d", code, c.status)
			}
			body := resp.refusal(t)
			if body["error"] != string(c.code) {
				t.Errorf("refused %v, want %s", body, c.code)
			}
			switch c.status {
			case http.StatusServiceUnavailable:
				if after, err := strconv.Atoi(resp.header.Get("Retry-After")); err != nil || after < 1 {
					t.Errorf("Retry-After is %q, want the wait that clears it", resp.header.Get("Retry-After"))
				}
			case http.StatusConflict:
				if body["status"] != sandbox.StatusResumed {
					t.Errorf("refused with the status %#v, want the record's %q", body["status"],
						sandbox.StatusResumed)
				}
			}
			asks, listens := heard.counts()
			if taken := s.audit.taken(); len(taken) != 0 || asks != 0 || listens != 0 {
				t.Errorf("a refused watch was recorded %d times, asked the fleet %d times and listened %d "+
					"times, want none", len(taken), asks, listens)
			}
		})
	}
}

// A WATCH IS RECORDED BEFORE THE SEAT'S HOLDER IS ASKED, over the node's real
// followers and a seat another node holds: while its start is being published
// nothing asks the holder or listens for the job's screen, and once the start
// is recorded the stream opens with hello and the watch listens and asks the
// holder, once.
//
// Mutation: start the watch before publishing its start, and the holder is
// asked while the publish is held.
func TestAWatchIsRecordedBeforeTheSeatsHolderIsAsked(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		heard, records := &fleet{}, newRuns(readyRun())
		s := newSurfaceOver(t, browserapi.Followers(followersOfAHeldSeat(t, heard, records)), records)
		release := s.audit.hold()
		resp := s.serve(t, request{as: ana, target: frames})
		synctest.Wait()
		if asks, listens := heard.counts(); asks != 0 || listens != 0 {
			t.Errorf("while its start was being recorded the watch asked the holder %d times and listened %d "+
				"times, want neither", asks, listens)
		}
		release(nil)
		if code := resp.code(); code != http.StatusOK {
			resp.leave()
			t.Fatalf("answered %d, want the stream", code)
		}
		if _, head := resp.next(t); head["kind"] != "hello" {
			t.Errorf("the stream opened with %v, want hello", head)
		}
		synctest.Wait()
		if asks, listens := heard.counts(); asks != 1 || listens != 1 {
			t.Errorf("once its start was recorded the watch asked the holder %d times and listened %d times, "+
				"want once each", asks, listens)
		}
		if taken := s.audit.taken(); len(taken) != 1 || taken[0].Phase != types.WatchStarted {
			t.Errorf("the open watch was recorded %+v, want its start alone", taken)
		}
		resp.leave()
	})
}

// A WATCH THAT CANNOT BE RECORDED SHOWS NOTHING, over the node's real
// followers and a seat another node holds: its start is published before the
// seat's holder is asked, and a start the node cannot publish refuses the
// stream `503 unavailable`, with the wait that clears it, writing no hello,
// recording nothing, and leaving the holder never asked and the job's screen
// never listened for, while the publish was held or after.
//
// Mutations: start the watch before publishing its start, and the holder is
// asked while the publish is held; publish the start with operator.Audit,
// whose failure is only logged, and the stream opens unrecorded.
func TestAWatchThatCannotBeRecordedShowsNothing(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		heard, records := &fleet{}, newRuns(readyRun())
		s := newSurfaceOver(t, browserapi.Followers(followersOfAHeldSeat(t, heard, records)), records)
		release := s.audit.hold()
		resp := s.serve(t, request{as: ana, target: frames})
		synctest.Wait()
		if asks, listens := heard.counts(); asks != 0 || listens != 0 {
			t.Errorf("while its start was being recorded the watch asked the holder %d times and listened %d "+
				"times, want neither", asks, listens)
		}
		release(errors.New("the queue refused the publish"))
		if code := resp.code(); code != http.StatusServiceUnavailable {
			resp.leave()
			t.Fatalf("an unrecordable watch was answered %d, want 503", code)
		}
		if body := resp.refusal(t); body["error"] != string(httpjson.CodeUnavailable) {
			t.Errorf("refused %v, want unavailable", body)
		}
		if after, err := strconv.Atoi(resp.header.Get("Retry-After")); err != nil || after < 1 {
			t.Errorf("Retry-After is %q, want the wait that clears it", resp.header.Get("Retry-After"))
		}
		synctest.Wait()
		asks, listens := heard.counts()
		if taken := s.audit.taken(); asks != 0 || listens != 0 || len(taken) != 0 {
			t.Errorf("a watch whose start could not be recorded asked the holder %d times, listened %d times "+
				"and was recorded %d times, want none", asks, listens, len(taken))
		}
	})
}

// EACH WATCH SESSION IS AUDITED ONCE WHEN IT STARTS AND ONCE WHEN IT ENDS:
// one `started` before the stream's first record and one `ended`, the same
// session, the watcher, the seat, the run as `run_turn_id` and never
// `turn_id`, and how the watch ended, whatever ended it. The follower, the
// node's drain and a refusal of the credential are each told by an `end`
// record of that reason; a reader that left, or was cut for its pace, is told
// nothing.
//
// Mutations: name the run `turn_id`, publish the start after the first record,
// or record every end as closed.
func TestEachWatchSessionIsAuditedOnceWhenItStartsAndOnceWhenItEnds(t *testing.T) {
	t.Parallel()
	refuse := func(outcome screen.ViewOutcome, status string) *screen.Unwatchable {
		return &screen.Unwatchable{Outcome: outcome, Status: status, Floor: browser.MinChromiumMajor}
	}
	for _, c := range []struct {
		name string
		end  func(s *surface, st *stand, resp *response)
		want types.WatchEnd
		told bool
	}{
		{"its reader left", func(_ *surface, _ *stand, resp *response) { resp.leave() }, types.WatchClosed, false},
		{"its reader was cut for its pace", nil, types.WatchTooSlow, false},
		{"the record replaced its launch", func(_ *surface, st *stand, _ *response) {
			st.end(&screen.Ended{Reason: types.WatchNotRunning,
				Unwatchable: refuse(screen.OutcomeNotRunning, sandbox.StatusReplaced)})
		}, types.WatchNotRunning, true},
		{"the record named no browser", func(_ *surface, st *stand, _ *response) {
			st.end(&screen.Ended{Reason: types.WatchNoBrowser, Unwatchable: refuse(screen.OutcomeNoBrowser, "")})
		}, types.WatchNoBrowser, true},
		{"a newer stream of the person", func(_ *surface, st *stand, _ *response) {
			st.end(&screen.Ended{Reason: types.WatchSuperseded})
		}, types.WatchSuperseded, true},
		{"the node's followers closed", func(_ *surface, st *stand, _ *response) {
			st.end(&screen.Ended{Reason: types.WatchDraining})
		}, types.WatchDraining, true},
		{"the follower could not listen", func(_ *surface, st *stand, _ *response) {
			st.end(errors.New("the follower cannot listen"))
		}, types.WatchFailed, true},
		{"the node's drain", func(s *surface, _ *stand, _ *response) { s.svc.End() }, types.WatchDraining, true},
		{"the person signed out", func(s *surface, _ *stand, _ *response) {
			s.sessions.signOut(ana)
			s.held.CredentialsMoved(stream.Moved{People: []string{ana.ID.String()}})
		}, types.WatchRefused, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				w := &watches{}
				s := newSurface(t, w, readyRun())
				resp := s.serve(t, request{as: ana, target: frames})
				if code := resp.code(); code != http.StatusOK {
					t.Fatalf("answered %d, want the stream", code)
				}
				if _, head := resp.next(t); head["kind"] != "hello" || len(s.audit.taken()) != 1 {
					t.Fatalf("the stream opened with %v having published %d records, want hello after the "+
						"start", head, len(s.audit.taken()))
				}
				if c.want == types.WatchTooSlow {
					// A READER CUT FOR ITS PACE takes a view only once the pace
					// for its mebibyte has run out.
					w.stream(0).hand(screen.Record{View: &screen.StreamView{Tabs: []browser.Tab{}}})
					time.Sleep(paced.Pace + time.Second)
					resp.next(t)
				} else {
					c.end(s, w.stream(0), resp)
				}
				switch {
				case c.told:
					if head := resp.endWithin(t, time.Minute); head["reason"] != string(c.want) {
						t.Errorf("the stream ended with %v, want the reason %s", head, c.want)
					}
				case c.want == types.WatchTooSlow:
					if records := resp.rest(t); len(records) > 0 {
						t.Errorf("a reader cut for its pace was written %d more records, the first a %s",
							len(records), records[0].Kind)
					}
				}
				records := s.audit.taken()
				if len(records) != 2 {
					t.Fatalf("the watch was recorded %d times, want twice", len(records))
				}
				started, ended := records[0], records[1]
				if started.Phase != types.WatchStarted || started.EndedBy != "" || started.DurationMS != 0 ||
					ended.Phase != types.WatchEnded || ended.EndedBy != c.want || ended.Session != started.Session {
					t.Errorf("recorded %+v then %+v, want a start then an end %s of one session", started, ended,
						c.want)
				}
				run := readyRun()
				for _, r := range records {
					if r.ActorName != "ana" || r.AgentHandle != "swe" || r.Agent != run.AgentID ||
						r.RunTurnID != "t1" || r.LaunchID != launch.String() {
						t.Errorf("recorded %+v, want ana watching swe's job of run t1", r)
					}
					var wire map[string]any
					if raw, err := json.Marshal(r); err != nil || json.Unmarshal(raw, &wire) != nil {
						t.Fatalf("a watch's record does not encode: %v", err)
					}
					if _, tagged := wire["turn_id"]; tagged || wire["run_turn_id"] != "t1" {
						t.Errorf("a watch's record is sent as %v, naming its run run_turn_id and never turn_id", wire)
					}
				}
				if w.specs[0].Session.String() != started.Session || w.specs[0].Person != ana.ID ||
					w.specs[0].Name != "ana" {
					t.Errorf("the watch was started as %+v, want ana's session the records name", w.specs[0])
				}
			})
		})
	}
}
