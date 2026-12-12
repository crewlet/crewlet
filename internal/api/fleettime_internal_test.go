package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/statelog"
)

// beatSource is a fleet clock's measure driven by hand: offset reads it, and
// measure sets it and wakes every wait, as an engine's beat does.
type beatSource struct {
	mu      sync.Mutex
	d       time.Duration
	within  time.Duration
	ok      bool
	waiting chan struct{}
}

func (s *beatSource) offset() (time.Duration, time.Duration, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.d, s.within, s.ok
}

func (s *beatSource) next() <-chan struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.waiting == nil {
		s.waiting = make(chan struct{})
	}
	return s.waiting
}

func (s *beatSource) measure(d, within time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.d, s.within, s.ok = d, within, true
	if s.waiting != nil {
		close(s.waiting)
		s.waiting = nil
	}
}

func (s *beatSource) clock() fleettime.Clock {
	return fleettime.New(time.Now, s.offset).WithMeasured(s.next)
}

// A STAMP WAITS FOR THE MEASURE AND IS THE FLEET'S TIME: asked before this
// node's clock is measured, GET /fleet/time answers nothing until a beat
// measures it, then the latest edge of that measure.
//
// Mutation: answer on the first read, measured or not, and the stamp lands
// before the beat on this node's own clock.
func TestAFleetTimeStampWaitsForTheMeasure(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		src := &beatSource{}
		a := &App{fleet: src.clock()}
		rec := httptest.NewRecorder()
		done := make(chan struct{})
		go func() {
			defer close(done)
			a.serveFleetTime(rec, httptest.NewRequest(http.MethodGet, "/fleet/time", nil))
		}()
		synctest.Wait()
		select {
		case <-done:
			t.Fatalf("answered %d %s before any measure", rec.Code, rec.Body)
		default:
		}
		time.Sleep(statelog.PositionHeartbeat)
		const ahead, within = time.Hour, 2 * time.Second
		measuredAt := time.Now()
		src.measure(ahead, within)
		<-done
		var got FleetTimeAnswer
		if err := json.Unmarshal(rec.Body.Bytes(), &got); rec.Code != http.StatusOK || err != nil {
			t.Fatalf("answered %d %s (%v), want 200", rec.Code, rec.Body, err)
		}
		if want := measuredAt.Add(-ahead + within).UTC(); !got.Happened.Shown().Equal(want) {
			t.Errorf("stamped %v, want the measure's latest edge %v", got.Happened.Shown(), want)
		}
	})
}

// A STAMP THE MEASURE NEVER COMES FOR IS REFUSED AT THE SERVER'S BOUND, with
// a Retry-After of one beat: the bound is the node's, whatever the caller's
// context allows.
//
// Mutation: drop the bound and wait on the request's context alone, and the
// request never ends.
func TestAFleetTimeStampPastItsBoundIsRefusedWithARetry(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		a := &App{fleet: (&beatSource{}).clock()}
		rec := httptest.NewRecorder()
		start := time.Now()
		a.serveFleetTime(rec, httptest.NewRequest(http.MethodGet, "/fleet/time", nil))
		if waited := time.Since(start); waited != FleetTimeWait {
			t.Errorf("refused after %v, want the bound %v", waited, FleetTimeWait)
		}
		if rec.Code != http.StatusServiceUnavailable || rec.Header().Get("Retry-After") != "10" {
			t.Fatalf("answered %d with Retry-After %q, want 503 with 10",
				rec.Code, rec.Header().Get("Retry-After"))
		}
	})
}
