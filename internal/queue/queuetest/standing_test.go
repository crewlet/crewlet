package queuetest

import (
	"context"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/queue"
)

// parkedQueue is a backend whose Start leaves one goroutine parked in
// parkedInTheBackend until its Stop.
type parkedQueue struct {
	queue.EventQueue
	parked, release chan struct{}
}

func (q parkedQueue) Start(context.Context) error {
	go q.parkedInTheBackend()
	<-q.parked
	return nil
}

func (q parkedQueue) Stop(context.Context) error {
	close(q.release)
	return nil
}

func (q parkedQueue) parkedInTheBackend() {
	close(q.parked)
	<-q.release
}

// A WAIT THAT FAILED SAYS WHERE ITS OWN CASE'S BACKEND STANDS, and nothing of a
// case beside it: read off another's, it would send its reader to a step this
// case never reached. One whose deliveries were wrong says none of it, since
// where the backend stands is not the question there.
//
// Mutation: leave out startQueue's labelCase and no stack is named; read every
// stack whatever its label and the case beside it is counted too; drop standing
// from timeoutReport and no verdict names one.
func TestAFailedWaitSaysWhereItsCaseStands(t *testing.T) {
	const parked = "queue/queuetest.parkedQueue.parkedInTheBackend (standing_test.go:"
	s := &suite{caps: Capabilities{Settle: func(context.Context, *testing.T, queue.EventQueue) error { return nil }}}
	start := func(t *testing.T) {
		s.startQueue(t.Context(), t, parkedQueue{parked: make(chan struct{}), release: make(chan struct{})})
	}
	t.Run("beside", func(t *testing.T) {
		start(t)
		t.Run("its own", func(t *testing.T) {
			start(t)
			for _, v := range []deliveryVerdict{verdictNothing, verdictPartial, verdictUnknown, verdictUnmet} {
				report := timeoutReport(t, "a delivery", endStalled, v, nil)
				if got := strings.Count(report, "1 at "+parked); got != 1 || strings.Contains(report, "2 at ") {
					t.Errorf("verdict %v names the parked goroutine of this case %d times, want once and "+
						"no other case's: %s", v, got, report)
				}
				if strings.Contains(report, "queuetest.timeoutReport") {
					t.Errorf("verdict %v names the goroutine that asks: %s", v, report)
				}
			}
			if report := timeoutReport(t, "a delivery", endDiverged, verdictDiverged, nil); strings.Contains(report, parked) {
				t.Errorf("a wait whose deliveries were wrong names where the backend stands: %s", report)
			}
		})
	})
}
