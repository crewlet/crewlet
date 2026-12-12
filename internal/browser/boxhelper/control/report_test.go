package control_test

import (
	"encoding/json"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/browser"
	"github.com/crewlet/crewlet/internal/browser/boxhelper/boxhelpertest"
	"github.com/crewlet/crewlet/internal/provenance"
)

// pageOf is a page as the probe's control op tells its page observer of it.
func pageOf(id, title, url string) map[string]any {
	return map[string]any{"id": id, "title": title, "url": url}
}

// sentReports is every hold report the control sent its job's relay so far,
// each read as the seat's holder reads one, whole or refused.
func sentReports(t *testing.T, seen holdSeen) []browser.HoldReport {
	t.Helper()
	var reports []browser.HoldReport
	for _, s := range seen.Sent {
		r, err := browser.ParseHoldReport(s.Header)
		if err != nil || s.Job != jobA {
			t.Fatalf("the control sent %s to job %s's relay, refused as %v: want job A's hold reports alone", s.Header,
				s.Job, err)
		}
		reports = append(reports, r)
	}
	return reports
}

// fitted is a hold's report as the box writes one, its keys in its order and
// nothing escaped that JavaScript leaves alone, so its length is the bytes
// the box measures it at.
type fitted struct {
	T            string                `json:"t"`
	V            int                   `json:"v"`
	Epoch        int64                 `json:"epoch"`
	ID           string                `json:"id"`
	Origins      []string              `json:"origins"`
	TabsOpened   []browser.ReportedTab `json:"tabs_opened"`
	TabsClosed   []browser.ReportedTab `json:"tabs_closed"`
	More         int64                 `json:"more"`
	ModelRefused int64                 `json:"model_refused"`
	Cut          bool                  `json:"cut"`
}

// THE HOLD REPORT SAYS WHERE THEY WENT AND WHAT THE MODEL MET: sent once to
// its job's relay as the hold ends, under an id of its own, so a hold placed
// again after its lapse reports anew, and read whole by the seat's holder, it
// names each main frame's commit's origin once, in order, the longest a page
// commits to by name whole, one past control.origin_bytes or with none by its
// scheme; each tab opened, as it is or closed, and each closed; the calls
// refused and any cut; past control.report_bytes, tabs leave from the end into
// more. On each Node's probe clock, and in Chromium on the newest pair.
//
// Mutations, each red: name every commit's origin; post it twice; fit it past
// report_bytes; miss a popup's first commit; fence tabs anew; reuse one id;
// bound an origin short of a host at DNS's bound.
func TestTheHoldReportSaysWhereTheyWentAndWhatTheModelMet(t *testing.T) {
	t.Parallel()
	long := "https://" + strings.Repeat("a", browser.MaxOriginBytes) + ".example/"
	label := strings.Repeat("a", 63)
	longest := "https://" + strings.Join([]string{label, label, label, strings.Repeat("b", 61)}, ".") + ".:65535"
	boxhelpertest.EachNode(t, func(t *testing.T, env boxhelpertest.Env) {
		p := boxhelpertest.Start(t, env, boxhelpertest.Options{Route: boxhelpertest.NoChromium,
			Config: map[string]any{"control": map[string]any{"arm_limit_ms": 1_000}}}).Probe(t)
		controlDo(t, p, "new")
		controlDo(t, p, "link", jobA)
		controlDo(t, p, "page", "opened", pageOf("t1", "Start", "https://start.example/"))
		controlDo(t, p, "flown", jobA, 1)
		controlDo(t, p, "record", jobA, holdOf(jobA, 1))
		controlDo(t, p, "page", "opened", pageOf("t2", "Fish & chips", "https://example.com/menu"))
		for _, url := range []string{"https://example.com/menu", "https://other.example/a", "https://other.example/b",
			"https://jane:pw@user.example/", "data:text/html,x", longest + "/x", long} {
			controlDo(t, p, "page", "committed", pageOf("t1", "Start", url))
		}
		controlDo(t, p, "page", "opened", pageOf("t3", "Three", "https://three.example/x"))
		controlDo(t, p, "page", "closed", pageOf("t2", "Fish & chips\x01 menu", "https://example.com/menu"))
		if got := told(t, p, jobA); got != refusal {
			t.Fatalf("a call while held was answered %q, want the hold's refusal", got)
		}
		advance(p, 1_000)
		seen := controlDo(t, p, "record", jobA, released)
		gone := browser.ReportedTab{ID: "t2", Title: "Fish & chips menu", Origin: "https://example.com"}
		want := browser.HoldReport{V: 1, T: browser.OutcomeHoldReport, Epoch: 1,
			Origins: []string{"https://example.com", "https://other.example", "https://user.example", "data:",
				longest, "https:"},
			TabsOpened:   []browser.ReportedTab{gone, {ID: "t3", Title: "Three", Origin: "https://three.example"}},
			TabsClosed:   []browser.ReportedTab{gone},
			ModelRefused: 1, Cut: true}
		got := sentReports(t, seen)
		if len(got) == 1 {
			want.ID = got[0].ID
		}
		if len(got) != 1 || !reflect.DeepEqual(got[0], want) {
			t.Errorf("the hold's end sent the reports %+v, want once %+v", got, want)
		}

		tabs := []browser.ReportedTab{{ID: "t2", Title: "Two", Origin: "https://two.example"},
			{ID: "t3", Title: "Three", Origin: "https://three.example"},
			{ID: "t4", Title: "Four", Origin: "https://four.example"}}
		raw, err := json.Marshal(fitted{T: "hold_report", V: 1, Epoch: 1, ID: "0123456789abcdef", Origins: []string{},
			TabsOpened: tabs[:2], TabsClosed: []browser.ReportedTab{}, More: 1})
		if err != nil {
			t.Fatal(err)
		}
		q := boxhelpertest.Start(t, env, boxhelpertest.Options{Route: boxhelpertest.NoChromium,
			Config: map[string]any{"control": map[string]any{"report_bytes": len(raw)}}}).Probe(t)
		controlDo(t, q, "new")
		controlDo(t, q, "link", jobA)
		controlDo(t, q, "record", jobA, holdOf(jobA, 1))
		for _, tab := range tabs {
			controlDo(t, q, "page", "opened", pageOf(tab.ID, tab.Title, tab.Origin+"/"))
		}
		got = sentReports(t, controlDo(t, q, "record", jobA, released))
		if len(got) != 1 || !slices.Equal(got[0].TabsOpened, tabs[:2]) || got[0].More != 1 {
			t.Errorf("three tabs past a report_bytes of two sent %+v, want the last left out into more", got)
		}

		again := boxhelpertest.Start(t, env, boxhelpertest.Options{Route: boxhelpertest.NoChromium}).Probe(t)
		controlDo(t, again, "new")
		controlDo(t, again, "link", jobA)
		controlDo(t, again, "record", jobA, holdOf(jobA, 1))
		advance(again, 30_000)
		controlDo(t, again, "record", jobA, holdOf(jobA, 1))
		got = sentReports(t, controlDo(t, again, "record", jobA, released))
		if len(got) != 2 || got[0].Epoch != 1 || got[1].Epoch != 1 || got[0].ID == got[1].ID {
			t.Errorf("a hold lapsed, placed again and released sent the reports %+v, want two of epoch 1, each "+
				"under an id of its own", got)
		}
	})

	h := hold(t, boxhelpertest.Options{})
	other := h.page.Other()
	h.page.Serve("/pop", `<!doctype html><title>Pop</title><script>location.href = `+strconv.Quote(other+"two")+
		`</script>`)
	h.page.Serve("/two", `<!doctype html><title>Two</title><script>fetch("/held/close").then(() => window.close())`+
		`</script>`)
	h.page.Serve("/one", `<!doctype html><title>One</title><p>one`)
	running := h.model.Begin("browser_evaluate", map[string]any{"function": `() => fetch("/held/go").then(() => {` +
		` window.open(` + strconv.Quote(h.page.URL()+"pop") + `); location.href = ` + strconv.Quote(other+"one") + ` })`})
	h.page.Arrived("go")
	h.relay.Send(holdOf(jobA, 1))
	h.expect(t, h.relay, "the hold placed over the running call", jobA, 1, browser.HoldArming)
	h.page.Release("go")
	running.Await()
	var opened browser.Tab
	stateIs(t, h.relay, "the hold held and the tab the page opened, on the other site", func(s browser.State) bool {
		at := slices.IndexFunc(s.Tabs, func(tab browser.Tab) bool { return tab.Title == "Two" })
		if at >= 0 {
			opened = s.Tabs[at]
		}
		return at >= 0 && s.Hold != nil && s.Hold.Phase == browser.HoldHeld
	})
	if r := h.model.Call("browser_snapshot", nil); r.Error != nil || !r.IsError || r.Text() != refusal {
		t.Fatalf("a call while held was answered %+v %q, want the hold's refusal", r.Error, r.Text())
	}
	h.page.Release("close")
	stateIs(t, h.relay, "the opened tab closed and the first on the other site", func(s browser.State) bool {
		return len(s.Tabs) == 1 && s.Tabs[0].Title == "One"
	})
	h.relay.Send(released)
	rec := h.relay.Next("hold_report", "the hold's report", func(boxhelpertest.Record) bool { return true })
	got, err := browser.ParseHoldReport(rec.Header)
	site := strings.TrimSuffix(other, "/")
	gone := browser.ReportedTab{ID: opened.ID, Title: "Two", Origin: site}
	want := browser.HoldReport{V: 1, T: browser.OutcomeHoldReport, Epoch: 1, ID: got.ID, Origins: got.Origins,
		TabsOpened: []browser.ReportedTab{gone}, TabsClosed: []browser.ReportedTab{gone}, ModelRefused: 1}
	if origins := slices.Sorted(slices.Values(got.Origins)); err != nil || !reflect.DeepEqual(got, want) ||
		!slices.Equal(origins, []string{strings.TrimSuffix(h.page.URL(), "/"), site}) {
		t.Errorf("the hold's report was read as %+v (%v), want %+v naming both sites' origins", got, err, want)
	}
	h.settled(t, 1)
	told := h.model.Call("browser_snapshot", nil)
	r := h.model.Call("browser_snapshot", nil)
	acted(t, r, "the call after the model was told the hold ended")
	b := provenance.Boundary(strings.TrimPrefix(strings.Fields(r.Text())[0], "[untrusted:"))
	line := provenance.Fence(b, provenance.SourceBrowserPage, provenance.TrustExternal, nil, "Two ("+site+")")
	tabsTold := browser.TabsWords + "\n- " + browser.OpenedWords + ": " + line + "\n- " + browser.ClosedWords + ": " +
		line
	toldOnce(t, told, "the first call once the hold ended", lost, tabsTold)
	reports := 0
	for _, rec := range h.relay.Records() {
		if rec.T == "hold_report" {
			reports++
		}
	}
	if reports != 1 {
		t.Errorf("the supervisor sent %d hold reports for one hold, want one", reports)
	}
}

// stateIs waits for the next state relay carries that ok holds, each a whole
// account of the box, so the newest comes to hold it.
func stateIs(t *testing.T, relay *boxhelpertest.RelaySock, what string, ok func(browser.State) bool) {
	t.Helper()
	relay.Next("state", what, func(r boxhelpertest.Record) bool {
		var s browser.State
		r.Decode(t, &s)
		return ok(s)
	})
}

// A HOLD'S REPORT KEEPS NO MORE TABS THAN IT NAMES: while a hold lives, a page
// opening and closing windows in a loop leaves its report keeping the first
// control.report_tabs tabs each way and a count of the rest, so the
// supervisor's memory holds no more than the report sends, and the report
// sent as the hold ends names those tabs and counts every other. On the
// probe's clock on each Node.
//
// Mutation: keep every tab opened and closed until the hold ends.
func TestAHoldsReportKeepsNoMoreTabsThanItNames(t *testing.T) {
	t.Parallel()
	boxhelpertest.EachNode(t, func(t *testing.T, env boxhelpertest.Env) {
		p := boxhelpertest.Start(t, env, boxhelpertest.Options{Route: boxhelpertest.NoChromium,
			Config: map[string]any{"control": map[string]any{"report_tabs": 2}}}).Probe(t)
		controlDo(t, p, "new")
		controlDo(t, p, "link", jobA)
		controlDo(t, p, "record", jobA, holdOf(jobA, 1))
		var seen holdSeen
		for i := range 5 {
			n := strconv.Itoa(i + 1)
			page := pageOf("t"+n, "Pop "+n, "https://p"+n+".example/")
			controlDo(t, p, "page", "opened", page)
			seen = controlDo(t, p, "page", "closed", page)
		}
		if seen.Kept == nil || seen.Kept.Opened != 2 || seen.Kept.Closed != 2 {
			t.Errorf("five tabs opened and closed under report_tabs 2 left the report keeping %+v, want two each way",
				seen.Kept)
		}
		got := sentReports(t, controlDo(t, p, "record", jobA, released))
		first := []browser.ReportedTab{{ID: "t1", Title: "Pop 1", Origin: "https://p1.example"},
			{ID: "t2", Title: "Pop 2", Origin: "https://p2.example"}}
		if len(got) != 1 || !slices.Equal(got[0].TabsOpened, first) || !slices.Equal(got[0].TabsClosed, first) ||
			got[0].More != 6 {
			t.Errorf("five tabs opened and closed under report_tabs 2 were reported as %+v, want the first two each "+
				"way and 6 more", got)
		}
	})
}

// A HOLD REPORT REACHES ONLY A RELAY OF ITS JOB: a report whose job's relay
// is not linked as its hold ends waits for that relay's hello and is sent
// then, at most control.untold of them, the newest; another job's relay's
// hello drops it, whose hub would take no report of another job's, and so
// does one of a hold that hello ends. On the probe's clock on each Node.
//
// Mutations, each red: send a report to any relay; keep every report.
func TestAHoldReportReachesOnlyARelayOfItsJob(t *testing.T) {
	t.Parallel()
	boxhelpertest.EachNode(t, func(t *testing.T, env boxhelpertest.Env) {
		epochs := func(seen holdSeen, from int) []int64 {
			var got []int64
			for _, r := range sentReports(t, seen)[from:] {
				got = append(got, r.Epoch)
			}
			return got
		}
		p := boxhelpertest.Start(t, env, boxhelpertest.Options{Route: boxhelpertest.NoChromium}).Probe(t)
		controlDo(t, p, "new")
		controlDo(t, p, "record", jobA, holdOf(jobA, 1))
		if got := epochs(controlDo(t, p, "record", jobA, released), 0); len(got) != 0 {
			t.Fatalf("a hold ended with no relay linked sent the reports of %v, want them kept", got)
		}
		if got := epochs(controlDo(t, p, "link", jobA), 0); !slices.Equal(got, []int64{1}) {
			t.Errorf("job A's relay's hello was sent the reports of %v, want epoch 1's", got)
		}
		controlDo(t, p, "record", jobA, holdOf(jobA, 2))
		controlDo(t, p, "link", nil)
		controlDo(t, p, "record", jobA, released)
		controlDo(t, p, "link", jobB)
		if got := epochs(controlDo(t, p, "link", jobA), 1); len(got) != 0 {
			t.Errorf("a report of job A kept through job B's relay's hello was sent %v, want it dropped", got)
		}
		controlDo(t, p, "record", jobA, holdOf(jobA, 3))
		if got := epochs(controlDo(t, p, "link", jobB), 1); len(got) != 0 {
			t.Errorf("job B's relay's hello, ending job A's hold, was sent the reports of %v, want none", got)
		}
		controlDo(t, p, "link", nil)
		for epoch := 4; epoch <= 8; epoch++ {
			controlDo(t, p, "record", jobA, holdOf(jobA, epoch))
			controlDo(t, p, "record", jobA, released)
		}
		if got, want := epochs(controlDo(t, p, "link", jobA), 1), []int64{5, 6, 7, 8}; !slices.Equal(got, want) {
			t.Errorf("five reports kept for job A's relay were sent %v, want the newest four, %v", got, want)
		}
	})
}
