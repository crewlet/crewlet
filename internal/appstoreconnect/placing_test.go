package appstoreconnect_test

import (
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
