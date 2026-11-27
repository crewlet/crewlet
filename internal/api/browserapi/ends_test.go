package browserapi_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/api/browserapi"
	"github.com/crewlet/crewlet/internal/api/httpjson"
	"github.com/crewlet/crewlet/internal/api/stream"
	"github.com/crewlet/crewlet/internal/browser"
	"github.com/crewlet/crewlet/internal/browser/screen"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// twinOf is the refusal the stream's end must carry: the answer a request of
// ana's for the same job meets now, before any stream, its status and body.
func (s *surface) twinOf(t *testing.T) (int, map[string]any) {
	t.Helper()
	twin := s.serve(t, request{as: ana, target: frames})
	status := twin.code()
	if status == http.StatusOK {
		twin.leave()
		t.Fatal("a request presenting the credential now is streamed, so the stream's end has no twin")
	}
	return status, twin.refusal(t)
}

// carries reports how end differs from an end carrying the refusal answered
// status and body, "" where it carries exactly that.
func carries(end map[string]any, status int, body map[string]any) string {
	switch {
	case end["refusal_status"] != float64(status):
		return "its refusal_status is not the twin's status"
	case !reflect.DeepEqual(end["refusal"], body):
		return "its refusal is not the twin's envelope"
	}
	return ""
}

// refusesNothing reports whether end carries no refusal, as an end no request
// before the stream is refused for.
func refusesNothing(end map[string]any) bool {
	_, refusal := end["refusal"]
	_, status := end["refusal_status"]
	return !refusal && !status
}

// A STREAM ENDS WHEN ITS CREDENTIAL ENDS OR ITS SEAT LEAVES ITS LEAD, decided
// as a socket is, and says so as a fresh request is refused, field for field
// and its status beside it: a sign-out, or the session's own end, is
// `end{refused}` with `401 invalid_token`; a company taking the seat from its
// lead, the decision's 403; one no longer holding the watcher's own seat as a
// human seat, the guard's `403 seat_unavailable` naming it. A move naming
// nobody is `end{failed}`, refusing nothing. An end is decided before every
// record: a sign-out while the page changes during every write ends the
// stream after the record in flight. Mutations: decide the watch only as it
// starts, write a refusal's end without its status, end a seat gone in words
// other than the guard's, or write every record held before deciding an end,
// and a case is red.
func TestAStreamEndsWhenItsCredentialEndsOrItsSeatLeavesItsLead(t *testing.T) {
	t.Parallel()
	signOut := func(s *surface) {
		s.sessions.signOut(ana)
		s.held.CredentialsMoved(stream.Moved{People: []string{ana.ID.String()}})
	}
	for _, c := range []struct {
		name     string
		end      func(s *surface)
		within   time.Duration
		want     types.WatchEnd
		status   int
		code     httpjson.Code
		changing bool
	}{
		{"a sign-out", signOut, time.Minute, types.WatchRefused, http.StatusUnauthorized, httpjson.CodeInvalidToken,
			false},
		{"a sign-out while the page changes during every write", signOut, 0, types.WatchRefused,
			http.StatusUnauthorized, httpjson.CodeInvalidToken, true},
		{"the session's own end", func(*surface) {}, 9 * time.Hour, types.WatchRefused,
			http.StatusUnauthorized, httpjson.CodeInvalidToken, false},
		{"a published company taking the seat from its lead", func(s *surface) {
			s.chart.lead("ana", "ops")
			s.held.CompanyPublished()
		}, time.Minute, types.WatchRefused, http.StatusForbidden, httpjson.CodeUnauthorized, false},
		{"a published company without the watcher's own seat", func(s *surface) {
			s.sessions.unseat(ana.Seat, "")
			s.held.CompanyPublished()
		}, time.Minute, types.WatchRefused, http.StatusForbidden, httpjson.CodeSeatUnavailable, false},
		{"a published company turning the watcher's own seat over to an agent", func(s *surface) {
			s.sessions.unseat(ana.Seat, "agent")
			s.held.CompanyPublished()
		}, time.Minute, types.WatchRefused, http.StatusForbidden, httpjson.CodeSeatUnavailable, false},
		{"a move naming nobody", func(s *surface) {
			s.held.CredentialsMoved(stream.Moved{Everyone: true})
		}, time.Minute, types.WatchFailed, 0, "", false},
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
				resp.next(t)
				// THE OPENING'S OWN DECISION SETTLES FIRST (a hold decides its
				// credential once as it registers), so the case's move is
				// heard by the decision it names rather than folded into that.
				synctest.Wait()
				if c.changing {
					w.stream(0).change()
					for range 3 {
						if rec, head := resp.next(t); rec.Kind != browserapi.KindFrame {
							t.Fatalf("the changing page was written as %v, want a frame", head)
						}
					}
				}
				c.end(s)
				var end map[string]any
				if c.changing {
					// THE HOLD DECIDES while the handler is held inside the
					// write of the record in flight, which is the one record
					// it may still write.
					synctest.Wait()
					end = resp.endAmong(t, 2)
				} else {
					end = resp.endWithin(t, c.within)
				}
				if end["reason"] != string(c.want) {
					t.Fatalf("the stream ended %v, want the reason %s", end, c.want)
				}
				if c.status == 0 {
					if !refusesNothing(end) {
						t.Errorf("the stream ended %v, carrying a refusal no request meets", end)
					}
					return
				}
				status, body := s.twinOf(t)
				if status != c.status || body["error"] != string(c.code) {
					t.Fatalf("a request presenting the credential now is answered %d %v, want %d %s", status,
						body, c.status, c.code)
				}
				if why := carries(end, status, body); why != "" {
					t.Errorf("the stream ended %v: %s, %d %v", end, why, status, body)
				}
			})
		})
	}
}

// EACH END THE FOLLOWER DECIDES IS WRITTEN AS ITS OWN, over the node's real
// followers. The record taking the launch from the run is `end{not_running}`,
// and taking its browser away `end{no_browser}`, each carrying the refusal a
// watch of that record now meets before any stream: its envelope, field for
// field, and its 409 as `refusal_status`. A fifth stream of the person ends
// the oldest `end{superseded}`, the followers' close is `end{draining}` and a
// follower that cannot listen `end{failed}`, each refusing nothing.
//
// Mutations: answer every follower end `failed`; or drop the refusal, its
// status or any field of its detail from an end, and its case is red.
func TestEachEndTheFollowerDecidesIsWrittenAsItsOwn(t *testing.T) {
	t.Parallel()
	recorded := func(change func(*sandbox.PendingRun)) func(*testing.T, *surface, *screen.Followers) {
		return func(_ *testing.T, s *surface, _ *screen.Followers) {
			run := readyRun()
			change(&run)
			s.runs.set(run)
		}
	}
	floor := float64(browser.MinChromiumMajor)
	for _, c := range []struct {
		name    string
		deaf    bool
		end     func(*testing.T, *surface, *screen.Followers)
		want    types.WatchEnd
		refusal map[string]any
	}{
		{"a later launch replaced the job", false,
			recorded(func(r *sandbox.PendingRun) { r.LaunchID = uuid.NewString() }), types.WatchNotRunning,
			map[string]any{"error": "not_running", "status": sandbox.StatusReplaced}},
		{"the run no longer runs", false, recorded(func(r *sandbox.PendingRun) { r.Status = sandbox.StatusResumed }),
			types.WatchNotRunning, map[string]any{"error": "not_running", "status": sandbox.StatusResumed}},
		{"the job has no browser", false, recorded(func(r *sandbox.PendingRun) { r.Launch.Browser = nil }),
			types.WatchNoBrowser, map[string]any{"error": "no_browser", "outcome": "no_browser", "reason": "",
				"cause": "", "floor": floor, "chromium_major": 0.0}},
		{"its launch withheld the browser", false, recorded(func(r *sandbox.PendingRun) {
			r.Launch.Browser = &types.ExecutorBrowser{State: browser.EnsureWithheld,
				Reason: browser.ReasonNodeMissing, Cause: browser.CauseNotOnPath}
		}), types.WatchNoBrowser, map[string]any{"error": "no_browser", "outcome": "withheld",
			"reason": string(browser.ReasonNodeMissing), "cause": string(browser.CauseNotOnPath), "floor": floor,
			"chromium_major": 0.0}},
		{"its browser is below the floor", false, recorded(func(r *sandbox.PendingRun) {
			r.Launch.Browser.ChromiumMajor = browser.MinChromiumMajor - 1
		}), types.WatchNoBrowser, map[string]any{"error": "no_browser", "outcome": "live_view_unavailable",
			"reason": "", "cause": "", "floor": floor, "chromium_major": floor - 1}},
		{"a fifth stream of the person", false, func(t *testing.T, s *surface, _ *screen.Followers) {
			for range screen.MaxStreamsPerPerson {
				newer := s.serve(t, request{as: ana, target: frames})
				if code := newer.code(); code != http.StatusOK {
					t.Fatalf("a newer stream was answered %d, want the stream", code)
				}
				newer.next(t)
				t.Cleanup(newer.leave)
			}
		}, types.WatchSuperseded, nil},
		{"the node's followers closed", false, func(t *testing.T, _ *surface, f *screen.Followers) {
			f.Close(context.WithoutCancel(t.Context()))
		}, types.WatchDraining, nil},
		{"a follower that cannot listen", true, func(*testing.T, *surface, *screen.Followers) {},
			types.WatchFailed, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				heard, records := &fleet{}, newRuns(readyRun())
				if c.deaf {
					heard.deaf = errors.New("the broker refuses the subscription")
				}
				followers := followersOn(t, heard, records)
				s := newSurfaceOver(t, browserapi.Followers(followers), records)
				resp := s.serve(t, request{as: ana, target: frames})
				if code := resp.code(); code != http.StatusOK {
					t.Fatalf("answered %d, want the stream", code)
				}
				resp.next(t)
				c.end(t, s, followers)
				end := resp.endWithin(t, time.Minute)
				if end["reason"] != string(c.want) {
					t.Fatalf("the stream ended %v, want the reason %s", end, c.want)
				}
				if c.refusal == nil {
					if !refusesNothing(end) {
						t.Errorf("the stream ended %v, carrying a refusal no request meets", end)
					}
					return
				}
				refusal, _ := end["refusal"].(map[string]any)
				for key, want := range c.refusal {
					if refusal[key] != want {
						t.Errorf("the end's refusal has %s %#v, want %#v", key, refusal[key], want)
					}
				}
				status, body := s.twinOf(t)
				if status != http.StatusConflict {
					t.Fatalf("a watch of the record now is answered %d %v, want 409", status, body)
				}
				if why := carries(end, status, body); why != "" {
					t.Errorf("the stream ended %v: %s, %d %v", end, why, status, body)
				}
			})
		})
	}
}

// A DRAIN ENDS EVERY STREAM WITH DRAINING: api.port's shutdown (End) ends each
// open stream `end{draining}`, one whose page changes during every write
// after the record in flight, and one begun after it opens and ends at once
// the same way, writing nothing between, so the shutdown waits on none; each
// is one watch, audited as it starts and as it ends draining.
//
// Mutations: have End close nothing, and no open stream ends; or write every
// record the stream holds before deciding an end, and the changing page is
// never ended.
func TestADrainEndsEveryStreamWithDraining(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		w := &watches{}
		s := newSurface(t, w, readyRun())
		var open []*response
		for _, p := range []iam.Principal{ana, root} {
			resp := s.serve(t, request{as: p, target: frames})
			if code := resp.code(); code != http.StatusOK {
				t.Fatalf("answered %d, want the stream", code)
			}
			resp.next(t)
			open = append(open, resp)
		}
		changing := open[1]
		w.stream(1).change()
		for range 3 {
			if rec, head := changing.next(t); rec.Kind != browserapi.KindFrame {
				t.Fatalf("the changing page was written as %v, want a frame", head)
			}
		}
		s.svc.End()
		s.svc.End()
		if end := open[0].endWithin(t, time.Minute); end["reason"] != string(types.WatchDraining) ||
			!refusesNothing(end) {
			t.Errorf("the open stream ended %v, want draining", end)
		}
		if end := changing.endAmong(t, 2); end["reason"] != string(types.WatchDraining) || !refusesNothing(end) {
			t.Errorf("the stream of a changing page ended %v, want draining", end)
		}
		late := s.serve(t, request{as: ana, target: frames})
		if code := late.code(); code != http.StatusOK {
			t.Fatalf("a stream begun after the drain was answered %d, want it streamed and ended", code)
		}
		records := late.rest(t)
		if len(records) != 2 || records[0].Kind != browserapi.KindHello || records[1].Kind != browserapi.KindEnd {
			t.Fatalf("a stream begun after the drain wrote %d records, want hello and its end", len(records))
		}
		var end map[string]any
		if err := json.Unmarshal(records[1].Head, &end); err != nil || end["reason"] != string(types.WatchDraining) {
			t.Errorf("a stream begun after the drain ended %v (%v), want draining", end, err)
		}
		ended := map[string]types.WatchEnd{}
		for _, r := range s.audit.taken() {
			if r.Phase == types.WatchEnded {
				ended[r.Session] = r.EndedBy
			}
		}
		if len(ended) != 3 || len(s.audit.taken()) != 6 {
			t.Errorf("three streams were recorded %d times, %d of them ends, want each started and ended",
				len(s.audit.taken()), len(ended))
		}
		for session, by := range ended {
			if by != types.WatchDraining {
				t.Errorf("watch %s ended %s, want draining", session, by)
			}
		}
	})
}
