package appstoreconnect_test

import (
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"

	"github.com/crewlet/crewlet/internal/appstoreconnect"
	"github.com/crewlet/crewlet/internal/growth"
	"github.com/crewlet/crewlet/internal/httpx/httpxtest"
)

// gate holds each read of a path beginning with prefix until open is closed,
// and the read of early until its own channel is.
type gate struct {
	s             *store
	prefix, early string
	open, first   chan struct{}
	// came counts the reads it held, those let go among them.
	came atomic.Int64
}

func (g *gate) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if strings.HasPrefix(r.URL.Path, g.prefix) {
		g.came.Add(1)
		if r.URL.Path == g.early {
			<-g.first
		} else {
			<-g.open
		}
	}
	g.s.ServeHTTP(w, r)
}

// throughGate asks for operation with body over a product whose requests pass
// g, in a goroutine of the bubble's, and answers where its error comes.
func throughGate(t *testing.T, g *gate, team bool, tool, operation string, body object) <-chan error {
	t.Helper()
	g.open, g.first = make(chan struct{}), make(chan struct{})
	p, _, _ := productOver(t, g.s, httpxtest.InProcess(t, g).Transport, "https://api.example.com", "operate", team,
		levelRole("operate"))
	done := make(chan error, 1)
	go func() { done <- prepareWith(t, p, tool, operation, "", body) }()
	return done
}

// A CALL'S RESOURCES ARE READ EIGHT AT A TIME, and each once: a schedule of
// twenty price points has eight reads waiting for Apple, never more or fewer.
//
// Mutation: read them one after another, or all at once, and this fails.
func TestACallsResourcesAreReadEightAtATime(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s := &store{answers: map[string]string{}}
		g := &gate{s: s, prefix: "/v3/appPricePoints/"}
		done := throughGate(t, g, false, appstoreconnect.ToolPublish, "appPriceSchedules_createInstance", s.schedule(20))
		synctest.Wait()
		if n := g.came.Load(); n != 8 {
			t.Errorf("%d reads wait for Apple at once, want 8", n)
		}
		close(g.open)
		if err := <-done; err != nil || g.came.Load() != 20 {
			t.Errorf("a schedule of 20 price points = %v after %d reads, want it taken after 20", err, g.came.Load())
		}
	})
}

// A RESOURCE THAT TWO OF A CALL'S LEAD THROUGH IS READ ONCE, though both are
// read up from at the same time: two texts of one version ask for it once.
//
// Mutation: read a resource for each that leads to it, and this fails.
func TestASharedParentIsReadOnce(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s := &store{state: "PREPARE_FOR_SUBMISSION", answers: map[string]string{
			"/v1/appStoreVersionLocalizations/L2": `{"data": {"type": "appStoreVersionLocalizations", "id": "L2",
				"relationships": {"appStoreVersion": {"data": {"type": "appStoreVersions", "id": "V1"}}}}}`}}
		g := &gate{s: s, prefix: "/v1/appStoreVersions/"}
		done := throughGate(t, g, false, appstoreconnect.ToolOperate, "appCustomProductPages_createInstance",
			page(func(data, _, _ object) {
				data["texts"] = related([]any{named("appStoreVersionLocalizations", "L1"), named("appStoreVersionLocalizations", "L2")})
			}))
		synctest.Wait()
		if n, texts := g.came.Load(), s.reads("/v1/appStoreVersionLocalizations/"); n != 1 || texts != 2 {
			t.Errorf("%d reads of the version wait after %d of its texts, want one after two", n, texts)
		}
		close(g.open)
		if err := <-done; err != nil {
			t.Errorf("a page naming two texts of one version = %v, want it taken", err)
		}
	})
}

// ONE RESOURCE IN NO APP OF THE AGENT'S ENDS THE READING, and the refusal names
// the first in the body's order, whichever answer came first.
//
// Mutation: read on past it, or refuse what was answered first, and this fails.
func TestARefusedResourceEndsTheReading(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s := &store{answers: map[string]string{}}
		body := s.schedule(20)
		for _, id := range []string{"A2", "A5"} {
			at := "/v3/appPricePoints/" + id
			s.answers[at] = strings.Replace(s.answers[at], `"id": "111"`, `"id": "222"`, 1)
		}
		g := &gate{s: s, prefix: "/v3/appPricePoints/", early: "/v3/appPricePoints/A5"}
		done := throughGate(t, g, false, appstoreconnect.ToolPublish, "appPriceSchedules_createInstance", body)
		synctest.Wait()
		close(g.first)
		synctest.Wait()
		if n := g.came.Load(); n != 8 {
			t.Errorf("%d reads are made once the sixth price point is another app's, want the eight begun before", n)
		}
		close(g.open)
		err := <-done
		if refusal(err) != growth.RefusedForbidden || !strings.Contains(err.Error(), "`body.included[2].") || g.came.Load() != 8 {
			t.Errorf("a schedule with another app's third and sixth price points = %v after %d reads, want the third "+
				"refused after 8", err, g.came.Load())
		}
	})
}

// A CHECK APPLE REFUSES SAYS THAT NO CALL WAS MADE, whichever read before the
// call it was and however Apple refused it, and gives Apple's own answer once: a
// review whose app can't be read is never said to be another app's. The call's
// own refusal doesn't say so.
//
// Mutation: answer a check's failure as the call's own, or an unread review as
// another app's, and this fails.
func TestARefusedCheckSaysNoCallWasMade(t *testing.T) {
	t.Parallel()
	edit := draftEdit()
	edit.Tool = appstoreconnect.ToolPublish
	reply := growth.Call{ID: "c2", Handle: "growth", Tool: appstoreconnect.ToolReply, Args: object{"app": "111",
		"replies": []any{object{"review": "R1", "text": "Fixed in 2.1."}}, "reason": "answer the crash report"}}
	queue := growth.Call{ID: "c3", Handle: "growth", Tool: appstoreconnect.ToolOperate, Args: object{
		"operation": "gameCenterMatchmakingQueues_createInstance", "reason": "the next season", "body": object{"data": object{
			"type": "gameCenterMatchmakingQueues", "attributes": object{"classicMatchmakingBundleIds": []any{"com.example.notes"}}}}}}
	const text = "/v1/appStoreVersionLocalizations/L1"
	for name, c := range map[string]struct {
		call  growth.Call
		check func(*http.Request) bool
	}{
		"finding the app":        {edit, func(r *http.Request) bool { return r.URL.Path == text && r.URL.Query().Has("include") }},
		"listing the apps":       {edit, func(r *http.Request) bool { return r.URL.Path == "/v1/apps" }},
		"reading what it edits":  {edit, func(r *http.Request) bool { return r.URL.Path == text && !r.URL.Query().Has("include") }},
		"holding a bundle ID":    {queue, func(r *http.Request) bool { return r.URL.Path == "/v1/apps" }},
		"finding a review's app": {reply, func(r *http.Request) bool { return r.URL.Path == "/v1/apps/111/customerReviews" }},
		"reading a review":       {reply, func(r *http.Request) bool { return r.URL.Path == "/v1/customerReviews/R1" }},
	} {
		for status, kind := range map[int]growth.RefusalKind{403: growth.RefusedForbidden, 429: growth.RefusedUnavailable,
			500: growth.RefusedUnavailable} {
			s := &store{state: "READY_FOR_SALE", refuse: func(r *http.Request) int {
				if c.check(r) {
					return status
				}
				return 0
			}}
			role := levelRole("operate")
			if c.call.Tool == appstoreconnect.ToolReply {
				role = "Customer Support"
			}
			approved := c.call
			if approved.Tool != appstoreconnect.ToolOperate {
				approved.HeldCall, approved.Approver = "h1", "founder"
			}
			p, _, _ := productLeases(t, s, "operate", true, role)
			_, asked := p.Prepare(t.Context(), c.call)
			_, applied := p.Apply(t.Context(), approved, "")
			want := fmt.Sprintf("App Store Connect answered %d REFUSED: Not now. Ask again later. No call was made.", status)
			for step, err := range map[string]error{"asking": asked, "applying": applied} {
				if refusal(err) != kind || !strings.HasSuffix(err.Error(), want) ||
					strings.Count(err.Error(), "App Store Connect answered") != 1 {
					t.Errorf("%s, %s, refused with %d = %v, want refusal %q saying %q", step, name, status, err, kind, want)
				}
			}
		}
	}
	s := &store{state: "PREPARE_FOR_SUBMISSION", refuse: func(r *http.Request) int {
		if r.Method == "PATCH" {
			return http.StatusInternalServerError
		}
		return 0
	}}
	p, _ := product(t, s, "operate", false)
	hold, err := p.Prepare(t.Context(), draftEdit())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.Apply(t.Context(), draftEdit(), hold.Binding); refusal(err) != growth.RefusedUnavailable ||
		strings.Contains(err.Error(), "No call was made") {
		t.Errorf("an edit Apple answers with 500 = %v, want its answer without a word of no call", err)
	}
}
