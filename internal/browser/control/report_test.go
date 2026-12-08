package control

import (
	"fmt"
	"math"
	"slices"
	"strconv"
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/browser"
	"github.com/crewlet/crewlet/internal/coord"
)

// reportOf is a hold report a box posts for epoch under the id n names,
// refusing refused calls.
func reportOf(epoch, refused int64, n int) browser.HoldReport {
	return browser.HoldReport{V: browser.WireVersion, T: browser.OutcomeHoldReport, Epoch: epoch,
		ID: fmt.Sprintf("%016x", n), Origins: []string{"https://example.com"}, ModelRefused: refused, Hubs: 1}
}

// A HOLD IS REPORTED ONCE, WITH THE BOX'S REPORT OR AFTER ONE POLL'S HOLD: a
// tenure's end is traced once its box's report comes, with it, when the box
// first said it held the tenure and whether the job's model connection was
// checked in throughout; with none, at HoldReportWait, a later one dropped;
// reports of the live tenure before its end, two where the box placed it
// again, go with it at once as one, each taken once however often posted,
// unless the box keeps the hold again, whose next report the trace waits for;
// a report of no tenure the job read is dropped. Each epoch is traced once.
//
// Mutations, each red: trace at the end without waiting; trace again at the
// report; drop a report that came before its end; take a repeated post again;
// trace at once a tenure whose hold the box keeps again.
func TestAHoldIsReportedOnceWithTheBoxsReportOrAfterOnePollsHold(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s := newStore()
		c, b := controlsBooked(t, s)
		launch := uuid.New()
		j := open(t, c, launch)
		j.Checkin(browser.Checkin{Connected: true})
		synctest.Wait()
		owner, epoch := take(t, s, launch, "jane")
		synctest.Wait()
		armed := time.Now().UTC()
		j.Box(&browser.StateHold{Job: launch.String(), Epoch: epoch, Phase: browser.HoldHeld})
		end(t, s, launch, owner, epoch, coord.ControlReleased)
		synctest.Wait()
		if got := b.traced(); len(got) != 0 {
			t.Fatalf("an end not yet reported was traced at once: %+v", got)
		}
		report := reportOf(epoch, 2, 1)
		j.Report(report)
		synctest.Wait()
		got := b.traced()
		if len(got) != 1 || got[0].Tenure != tenureOf(t, s, launch, epoch) || got[0].Report == nil ||
			got[0].Report.ModelRefused != 2 || !got[0].ArmedAt.Equal(armed) || !got[0].HeldOff ||
			got[0].Turn != "run-1" || got[0].Seat != "dev" || got[0].Launch != launch {
			t.Fatalf("the reported end was traced as %+v, want once with its report, armed at %s, held off", got,
				armed)
		}

		owner, epoch = take(t, s, launch, "kim")
		synctest.Wait()
		j.Checkin(browser.Checkin{Connected: false, Supervisor: browser.SupervisorAbsent})
		end(t, s, launch, owner, epoch, coord.ControlReleased)
		synctest.Wait()
		ended := time.Now()
		time.Sleep(HoldReportWait - time.Nanosecond)
		synctest.Wait()
		if got := b.traced(); len(got) != 1 {
			t.Fatalf("an unreported end was traced before HoldReportWait: %+v", got[1:])
		}
		time.Sleep(time.Nanosecond)
		synctest.Wait()
		got = b.traced()
		if len(got) != 2 || got[1].Tenure.Epoch != epoch || got[1].Report != nil || !got[1].ArmedAt.IsZero() ||
			got[1].HeldOff {
			t.Fatalf("an end never reported was traced as %+v at %s past it, want once without a report, never "+
				"armed, not held off", got[1:], time.Since(ended))
		}
		j.Report(reportOf(epoch, 1, 2))
		j.Report(reportOf(epoch+10, 1, 3))
		synctest.Wait()
		if got := b.traced(); len(got) != 2 {
			t.Errorf("a report after its trace, and one of no tenure read, were traced: %+v", got[2:])
		}

		owner, epoch = take(t, s, launch, "lee")
		synctest.Wait()
		j.Report(reportOf(epoch, 1, 4))
		j.Report(reportOf(epoch, 3, 5))
		j.Report(reportOf(epoch, 1, 4))
		end(t, s, launch, owner, epoch, coord.ControlReleased)
		synctest.Wait()
		got = b.traced()
		if len(got) != 3 || got[2].Tenure.Epoch != epoch || got[2].Report == nil || got[2].Report.ModelRefused != 4 {
			t.Fatalf("two reports of the live tenure before its end, one posted twice, were traced as %+v, want "+
				"them as one at its end", got[2:])
		}

		owner, epoch = take(t, s, launch, "max")
		synctest.Wait()
		j.Box(&browser.StateHold{Job: launch.String(), Epoch: epoch, Phase: browser.HoldHeld})
		j.Box(nil)
		j.Report(reportOf(epoch, 1, 6))
		j.Box(&browser.StateHold{Job: launch.String(), Epoch: epoch, Phase: browser.HoldArming})
		end(t, s, launch, owner, epoch, coord.ControlReleased)
		synctest.Wait()
		j.Report(reportOf(epoch, 1, 6))
		synctest.Wait()
		if got := b.traced(); len(got) != 3 {
			t.Fatalf("an end whose hold the box keeps again was traced before its next report: %+v", got[3:])
		}
		j.Report(reportOf(epoch, 2, 7))
		synctest.Wait()
		got = b.traced()
		if len(got) != 4 || got[3].Tenure.Epoch != epoch || got[3].Report == nil || got[3].Report.ModelRefused != 3 {
			t.Errorf("a hold the box placed again was traced as %+v, want its two reports as one once the "+
				"second came", got[3:])
		}
	})
}

// A HOLD IS TRACED HELD OFF ONLY AS ITS JOB'S CHECK-INS SAY: a job's tally
// starts from the newest check-in as it first reads a tenure live, so one
// saying the model connection was gone, none after, traces the hold not held
// off, and one going and coming back during it does too; a job that first
// reads a tenure live before any check-in, as one a seat move or a recovery
// opens mid-hold does, its relay restating the check-in only once the new hub
// answers it, starts the tally at its first: connected traces it held off,
// armed when that job first heard the box hold it, and gone or none at all
// traces it not.
//
// Mutations, each red: start every tally held off; read no check-in yet as
// gone; start a tally at every check-in; start one at its first as held off.
func TestAHoldIsTracedHeldOffOnlyAsItsJobsCheckinsSay(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s := newStore()
		c, b := controlsBooked(t, s)
		connected := func(on bool) browser.Checkin { return browser.Checkin{Connected: on} }
		traced := func(what string, j *opened, launch uuid.UUID, owner coord.BrowserControlOwner,
			epoch int64) Held {
			t.Helper()
			end(t, s, launch, owner, epoch, coord.ControlReleased)
			synctest.Wait()
			j.Report(reportOf(epoch, 1, int(epoch)))
			synctest.Wait()
			got := b.traced()
			if len(got) == 0 || got[len(got)-1].Launch != launch || got[len(got)-1].Tenure.Epoch != epoch {
				t.Fatalf("%s: traced %+v, want launch %s's epoch %d last", what, got, launch, epoch)
			}
			return got[len(got)-1]
		}
		hold := func(j *opened, launch uuid.UUID, epoch int64) {
			j.Box(&browser.StateHold{Job: launch.String(), Epoch: epoch, Phase: browser.HoldHeld})
		}

		launch := uuid.New()
		j := open(t, c, launch)
		j.Checkin(connected(false))
		synctest.Wait()
		owner, epoch := take(t, s, launch, "jane")
		synctest.Wait()
		hold(j, launch, epoch)
		if h := traced("gone before the take", j, launch, owner, epoch); h.HeldOff {
			t.Errorf("a hold read live after a check-in saying the connection was gone, none after, was traced "+
				"held off: %+v", h)
		}
		j.Checkin(connected(true))
		owner, epoch = take(t, s, launch, "kim")
		synctest.Wait()
		j.Checkin(connected(false))
		j.Checkin(connected(true))
		if h := traced("gone and back", j, launch, owner, epoch); h.HeldOff {
			t.Errorf("a hold whose connection went and came back during it was traced held off: %+v", h)
		}

		for _, tc := range []struct {
			name    string
			checkin *browser.Checkin
			heldOff bool
		}{
			{"connected", &browser.Checkin{Connected: true}, true},
			{"gone", &browser.Checkin{Connected: false}, false},
			{"never checked in", nil, false},
		} {
			launch := uuid.New()
			first := open(t, c, launch)
			first.Checkin(connected(true))
			synctest.Wait()
			owner, epoch := take(t, s, launch, "lee")
			synctest.Wait()
			hold(first, launch, epoch)
			first.Close(false)
			next := open(t, c, launch)
			synctest.Wait()
			time.Sleep(time.Second)
			armed := time.Now().UTC()
			if tc.checkin != nil {
				next.Checkin(*tc.checkin)
			}
			hold(next, launch, epoch)
			h := traced("moved, "+tc.name, next, launch, owner, epoch)
			if h.HeldOff != tc.heldOff || !h.ArmedAt.Equal(armed) {
				t.Errorf("a hold its next job read live before any check-in, its first %s, was traced held off "+
					"%v armed at %s, want %v armed at %s, as that job first heard it", tc.name, h.HeldOff, h.ArmedAt,
					tc.heldOff, armed)
			}
		}
	})
}

// TWO REPORTS OF ONE TENURE ARE ONE WITHIN EVERY BOUND: where the box placed
// a tenure again after its own hold lapsed, its two reports are traced as
// one: each origin once, the first browser.MaxReportOrigins; the first
// browser.MaxReportTabs tabs each way, the rest counted; the counts summed,
// held at their largest rather than wrapping below zero; cut if either was;
// and the most hubs either counted.
//
// Mutations, each red: keep every tab of both; sum the counts as they wrap.
func TestTwoReportsOfOneTenureAreOneWithinEveryBound(t *testing.T) {
	t.Parallel()
	tabs := func(from, n int) []browser.ReportedTab {
		out := make([]browser.ReportedTab, n)
		for i := range out {
			out[i] = browser.ReportedTab{ID: "t" + strconv.Itoa(from+i), Title: "x", Origin: "https://example.com"}
		}
		return out
	}
	origins := func(from, n int) []string {
		out := make([]string, n)
		for i := range out {
			out[i] = "https://o" + strconv.Itoa(from+i) + ".example"
		}
		return out
	}
	a := browser.HoldReport{Epoch: 3, Origins: origins(0, 40), TabsOpened: tabs(1, 10), TabsClosed: tabs(1, 2),
		More: 1, ModelRefused: math.MaxInt64, Hubs: 2}
	b := browser.HoldReport{Epoch: 3, Origins: origins(20, 60), TabsOpened: tabs(11, 10), More: 2, ModelRefused: 3,
		Cut: true, Hubs: 1}
	m := merged(a, b)
	if want := origins(0, browser.MaxReportOrigins); !slices.Equal(m.Origins, want) {
		t.Errorf("the origins merged as %v, want each once, the first %d", m.Origins, browser.MaxReportOrigins)
	}
	if !slices.Equal(m.TabsOpened, tabs(1, browser.MaxReportTabs)) || !slices.Equal(m.TabsClosed, tabs(1, 2)) ||
		m.More != 1+2+4 {
		t.Errorf("the tabs merged as %d opened, %d closed and %d more, want %d, 2 and 7", len(m.TabsOpened),
			len(m.TabsClosed), m.More, browser.MaxReportTabs)
	}
	if m.ModelRefused != math.MaxInt64 || !m.Cut || m.Hubs != 2 || m.Epoch != 3 {
		t.Errorf("the counts merged as refused %d, cut %v, hubs %d, epoch %d, want the most an int64 holds, cut, 2, 3",
			m.ModelRefused, m.Cut, m.Hubs, m.Epoch)
	}
}
