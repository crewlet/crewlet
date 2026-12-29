package mcpbridge_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/api/httpjson"
	"github.com/crewlet/crewlet/internal/api/mcpbridge"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/httpx/httpxtest"
	"github.com/crewlet/crewlet/internal/redact/redacttest"
	"github.com/crewlet/crewlet/internal/runtoken"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/toolname"
	"github.com/crewlet/crewlet/internal/tools"
)

// openHold opens a session whose surface holds finish_run, readied by edit, and
// answers its endpoint.
func openHold(t *testing.T, edit func(*mcpbridge.Session)) string {
	t.Helper()
	reg := tools.NewRegistry()
	for _, name := range []string{"read_page", toolname.FinishRun} {
		if err := reg.Register(&stubTool{name: name}, tools.OriginBuiltin); err != nil {
			t.Fatalf("Register(%s): %v", name, err)
		}
	}
	mux := http.NewServeMux()
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	bridge := bridgeFor(t, mcpbridge.Options{Clock: fleettime.New(nil, nil),
		Material: runtoken.OneKey("k", "test-key"), BaseURL: server.URL})
	mountAll(mux, bridge)
	session := &mcpbridge.Session{RunID: "run-1", Launch: "job-1", Handle: "dev", Role: "Engineer", Ledger: &ledger{},
		Surface: tools.NewSurface("execute", reg.Snapshot(), []string{"read_page", toolname.FinishRun}).ForTurn(seatTurn())}
	if edit != nil {
		edit(session)
	}
	endpoint := bridge.Open(t.Context(), session)
	if endpoint == "" {
		t.Fatal("the bridge opened no session")
	}
	return endpoint
}

// postHold makes one request of endpoint's hold route.
func postHold(t *testing.T, endpoint, method, body string) (*http.Response, string) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), method, mcpbridge.HoldURL(endpoint), strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	resp, err := httpxtest.Pool(t).Do(req)
	if err != nil {
		t.Fatalf("%s the hold route: %v", method, err)
	}
	defer func() { _ = resp.Body.Close() }()
	got, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp, string(got)
}

// A BOX'S REPORT REACHES THE SESSION WHOLE and its answer the box: a run with
// no cap has no steps left to count, which is not none left.
func TestABoxAsksWhatToDoWithWorkStillRunning(t *testing.T) {
	t.Parallel()
	var got []sandbox.HoldReport
	endpoint := openHold(t, func(s *mcpbridge.Session) {
		s.Hold = func(_ context.Context, r sandbox.HoldReport) (mcpbridge.HoldWord, error) {
			got = append(got, r)
			return mcpbridge.HoldWord{Do: sandbox.HoldSay, Say: "choose", Said: 3}, nil
		}
	})
	resp, body := postHold(t, endpoint, http.MethodPost,
		`{"work":[{"id":"a1","kind":"subagent","name":"survey"}],"said":2,"tells":true,"untold":["s9","","s 8"],"steps_left":0,"later":1}`)
	var word mcpbridge.HoldWord
	if err := json.Unmarshal([]byte(body), &word); err != nil || resp.StatusCode != http.StatusOK ||
		word != (mcpbridge.HoldWord{Do: sandbox.HoldSay, Say: "choose", Said: 3}) {
		t.Errorf("answered %d %s (%v), want the session's word", resp.StatusCode, body, err)
	}
	if resp, body = postHold(t, endpoint, http.MethodPost, `{"work":[]}`); resp.StatusCode != http.StatusOK {
		t.Errorf("a report of nothing running answered %d %s", resp.StatusCode, body)
	}
	if len(got) != 2 || len(got[0].Untold) != 2 || !sandbox.ValidWorkID(got[0].Untold[1]) {
		t.Fatalf("the session was told %+v, want what ended by two ids an agent can repeat", got)
	}
	want := []sandbox.HoldReport{{Work: []sandbox.HeldWork{{ID: "a1", Kind: sandbox.WorkSubagent, Name: "survey"}},
		Said: 2, Tells: true, Untold: []string{"s9", got[0].Untold[1]}}, {Work: []sandbox.HeldWork{}, StepsLeft: -1}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("the session was told %+v, want %+v", got, want)
	}
}

// A PIECE OF WORK IS AS OLD AS ITS TURN ONLY WHERE ITS BOX SAYS SO: an age the box
// leaves out is none, never zero, which would have the agent asked about work it chose
// for; an age is kept under the id the work is; and no age a box can write is one the
// hold cannot reckon with.
func TestAReportSaysHowLongAgoTheTurnOfItsWorkOpened(t *testing.T) {
	t.Parallel()
	var got sandbox.HoldReport
	endpoint := openHold(t, func(s *mcpbridge.Session) {
		s.Hold = func(_ context.Context, r sandbox.HoldReport) (mcpbridge.HoldWord, error) {
			got = r
			return mcpbridge.HoldWord{Do: sandbox.HoldWait, WaitSeconds: 1}, nil
		}
	})
	postHold(t, endpoint, http.MethodPost, `{"work":[{"id":"a1","kind":"subagent"},{"id":"a2","kind":"shell","turn_age_ms":1500},`+
		`{"id":"a3","kind":"shell","turn_age_ms":0},{"id":"a 4","kind":"shell","turn_age_ms":7},`+
		`{"id":"a5","kind":"shell","turn_age_ms":-9},{"id":"a6","kind":"shell","turn_age_ms":9223372036854775807}]}`)
	if len(got.Work) != 6 {
		t.Fatalf("the session was told of %+v, want all six pieces", got.Work)
	}
	want := map[string]time.Duration{"a2": 1500 * time.Millisecond, "a3": 0, got.Work[3].ID: 7 * time.Millisecond, "a5": 0, "a6": 365 * 24 * time.Hour}
	if !maps.Equal(got.TurnAges, want) {
		t.Errorf("the turns opened %v ago, want %v", got.TurnAges, want)
	}
	postHold(t, endpoint, http.MethodPost, `{"work":[{"id":"a1","kind":"subagent"}]}`)
	if len(got.TurnAges) != 0 {
		t.Errorf("a box that dates nothing is read as %v", got.TurnAges)
	}
}

// A SHELL WHOSE END WAKES A SUB-AGENT IS TOLD FROM ONE THAT WAKES NOBODY, under the id
// the work is: its box alone knows whose command it is.
//
// Mutations: read none; read each shell as one; keep one under the id the box gave it.
func TestAReportSaysWhichShellsWakeASubAgent(t *testing.T) {
	t.Parallel()
	var got sandbox.HoldReport
	endpoint := openHold(t, func(s *mcpbridge.Session) {
		s.Hold = func(_ context.Context, r sandbox.HoldReport) (mcpbridge.HoldWord, error) {
			got = r
			return mcpbridge.HoldWord{Do: sandbox.HoldWait, WaitSeconds: 1}, nil
		}
	})
	postHold(t, endpoint, http.MethodPost, `{"work":[{"id":"a1","kind":"subagent"},{"id":"a2","kind":"shell","wakes":true},`+
		`{"id":"a3","kind":"shell","wakes":false},{"id":"a 4","kind":"shell","wakes":true}]}`)
	if len(got.Work) != 4 {
		t.Fatalf("the session was told of %+v, want all four pieces", got.Work)
	}
	if want := map[string]bool{"a2": true, got.Work[3].ID: true}; !maps.Equal(got.Wakes, want) {
		t.Errorf("the shells that wake a sub-agent are read as %v, want %v", got.Wakes, want)
	}
	postHold(t, endpoint, http.MethodPost, `{"work":[{"id":"a2","kind":"shell"}]}`)
	if len(got.Wakes) != 0 {
		t.Errorf("a box that says it of none is read as %v", got.Wakes)
	}
}

// ONE ID NOBODY COULD REPEAT COSTS NO REPORT: it would be refused each time, and
// its run held with nobody asked. The work is kept under a plain stand-in, its own
// and the same from report to report whatever it is called by then, derived under a
// key of this job's, so another job's is another. Work with no id, which is no
// piece of work two reports could agree on, is left out, and it alone.
func TestWorkWithAnIDNobodyCanRepeatIsKept(t *testing.T) {
	t.Parallel()
	var got []sandbox.HeldWork
	open := func(job string) string {
		return openHold(t, func(s *mcpbridge.Session) {
			s.Launch = job
			s.Hold = func(_ context.Context, r sandbox.HoldReport) (mcpbridge.HoldWord, error) {
				got = r.Work
				return mcpbridge.HoldWord{Do: sandbox.HoldWait, WaitSeconds: 1}, nil
			}
		})
	}
	ids := func(endpoint, name string) []string {
		t.Helper()
		got = nil
		report := `{"work":[{"id":"the build","kind":"shell","name":"` + name + `"},{"kind":"shell","name":"` + name +
			`"},{"id":"` + strings.Repeat("x", sandbox.MaxWorkIDBytes+1) + `","kind":"shell","name":"` + name +
			`"},{"id":"the tests","kind":"shell"},{"kind":"shell"},{"id":"s1","kind":"shell"}]}`
		if resp, body := postHold(t, endpoint, http.MethodPost, report); resp.StatusCode != http.StatusOK {
			t.Fatalf("answered %d %s, want the report taken", resp.StatusCode, body)
		}
		var ids []string
		for _, w := range got {
			ids = append(ids, w.ID)
			if !sandbox.ValidWorkID(w.ID) {
				t.Errorf("work is kept as %q, which no agent can repeat", w.ID)
			}
		}
		return ids
	}
	first := open("job-1")
	kept := ids(first, "make watch")
	if len(kept) != 4 || kept[3] != "s1" || len(slices.Compact(slices.Sorted(slices.Values(kept)))) != 4 {
		t.Fatalf("the work is known by %q, want four ids of four pieces, the last as it named itself", kept)
	}
	if again := ids(first, "make test"); !slices.Equal(again, kept) {
		t.Errorf("under another name the same work is known by %q, first %q", again, kept)
	}
	for i, id := range ids(open("job-2"), "make watch")[:3] {
		if id == kept[i] {
			t.Errorf("another job's work of the same id is known by %q too", id)
		}
	}
}

// A HELD RUN'S WORK IS KEPT REDACTED, whatever the box sent: the route is
// where the engine stops trusting the box, so a name holding a credential is
// redacted and bounded before anything of the engine's sees it, and an id that
// reads as one is kept under its stand-in.
//
// Mutations: take the names as the box sent them; keep a plain id redaction
// would change.
func TestAHeldRunsWorkIsKeptRedacted(t *testing.T) {
	t.Parallel()
	var got []sandbox.HeldWork
	endpoint := openHold(t, func(s *mcpbridge.Session) {
		s.Hold = func(_ context.Context, r sandbox.HoldReport) (mcpbridge.HoldWord, error) {
			got = r.Work
			return mcpbridge.HoldWord{Do: sandbox.HoldWait, WaitSeconds: 1}, nil
		}
	})
	for _, shape := range redacttest.Shapes() {
		name := "deploy --credential " + shape.Sample + " &"
		report, _ := json.Marshal(map[string]any{"work": []map[string]string{{"id": "s1", "kind": "shell", "name": name}}})
		if resp, body := postHold(t, endpoint, http.MethodPost, string(report)); resp.StatusCode != http.StatusOK {
			t.Fatalf("%s: answered %d %s, want the report taken", shape.Name, resp.StatusCode, body)
		}
		if len(got) != 1 || got[0].Name != sandbox.HeldName(name) || strings.Contains(got[0].Name, shape.Sample) {
			t.Errorf("%s: the work is kept as %+v, want its name redacted", shape.Name, got)
		}
		if shape.Name != "anthropic-key" {
			continue
		}
		report, _ = json.Marshal(map[string]any{"work": []map[string]string{{"id": shape.Sample, "kind": "shell"}}})
		if resp, body := postHold(t, endpoint, http.MethodPost, string(report)); resp.StatusCode != http.StatusOK {
			t.Fatalf("%s: answered %d %s, want the report taken", shape.Name, resp.StatusCode, body)
		}
		if len(got) != 1 || got[0].ID == shape.Sample || !sandbox.ValidWorkID(got[0].ID) {
			t.Errorf("work under a credential's id is kept as %+v, want a stand-in", got)
		}
	}
}

// A NEWER BOX'S KIND OF WORK HOLDS ITS RUN TOO: the report is taken whole and
// the kind kept as unknown, where a refusal would end the hold on a node still
// to be upgraded.
func TestWorkOfAKindThisBuildDoesNotKnowIsKept(t *testing.T) {
	t.Parallel()
	var got sandbox.HoldReport
	endpoint := openHold(t, func(s *mcpbridge.Session) {
		s.Hold = func(_ context.Context, r sandbox.HoldReport) (mcpbridge.HoldWord, error) {
			got = r
			return mcpbridge.HoldWord{Do: sandbox.HoldStop, Why: sandbox.WhyCheck}, nil
		}
	})
	resp, body := postHold(t, endpoint, http.MethodPost,
		`{"work":[{"id":"w1","kind":"workflow","name":"nightly"},{"id":"s1","kind":"shell"}]}`)
	want := []sandbox.HeldWork{{ID: "w1", Kind: sandbox.WorkUnknown, Name: "nightly"}, {ID: "s1", Kind: sandbox.WorkShell}}
	if resp.StatusCode != http.StatusOK || !reflect.DeepEqual(got.Work, want) {
		t.Errorf("answered %d %s of %+v, want 200 of %+v", resp.StatusCode, body, got.Work, want)
	}
	if !strings.Contains(body, `"why":"check"`) {
		t.Errorf("a box told to end is not told why: %s", body)
	}
}

// WHAT A BOX ASKS AGAIN ON, AND WHAT ENDS ITS RUN, are told apart by status: a
// store that did not answer and a seat leaving this node are a 503 with a
// Retry-After, since an end would cut work the agent chose to wait for.
func TestAHoldThatCannotBeAnsweredIsAskedAgain(t *testing.T) {
	t.Parallel()
	asked := 0
	answer := func(err error, fence func() error) func(*mcpbridge.Session) {
		return func(s *mcpbridge.Session) {
			s.Fence = fence
			s.Hold = func(context.Context, sandbox.HoldReport) (mcpbridge.HoldWord, error) {
				asked++
				return mcpbridge.HoldWord{Do: sandbox.HoldStop}, err
			}
		}
	}
	for _, c := range []struct {
		name         string
		edit         func(*mcpbridge.Session)
		method, body string
		want, asks   int
		retry        time.Duration
	}{
		{"the store is away", answer(fmt.Errorf("the row: %w", coord.ErrUnavailable), nil), http.MethodPost, `{}`,
			http.StatusServiceUnavailable, 1, coord.HolderRetryCeiling},
		{"the report cannot be recorded", answer(errors.New("the row is past its bound"), nil), http.MethodPost, `{}`,
			http.StatusInternalServerError, 1, sandbox.HoldBeat},
		{"the seat is leaving", answer(nil, func() error { return errors.New("not held") }), http.MethodPost, `{}`,
			http.StatusServiceUnavailable, 0, coord.HolderRetryCeiling},
		{"a run whose box never asks", nil, http.MethodPost, `{}`, http.StatusNotFound, 0, 0},
		{"a read", answer(nil, nil), http.MethodGet, ``, http.StatusMethodNotAllowed, 0, 0},
		{"no report", answer(nil, nil), http.MethodPost, `[`, http.StatusBadRequest, 0, sandbox.HoldBeat},
		{"a body past its bound", answer(nil, nil), http.MethodPost, `{"later":"` + strings.Repeat("x", 256<<10) + `"}`,
			http.StatusRequestEntityTooLarge, 0, sandbox.HoldBeat},
	} {
		asked = 0
		resp, body := postHold(t, openHold(t, c.edit), c.method, c.body)
		retry := ""
		if c.retry > 0 {
			retry = strconv.Itoa(httpjson.RetrySeconds(c.retry))
		}
		if resp.StatusCode != c.want || asked != c.asks || resp.Header.Get("Retry-After") != retry {
			t.Errorf("%s: answered %d (Retry-After %q, asked %d times) %s; want %d", c.name, resp.StatusCode,
				resp.Header.Get("Retry-After"), asked, body, c.want)
		}
	}
}

// THE CHOICE IS OFFERED ONLY WHERE IT COUNTS: a run whose box never asks ends
// by the default policy, and told it could keep itself open it would stop with
// work it was counting on.
func TestTheChoiceIsListedOnlyToARunThatIsAsked(t *testing.T) {
	t.Parallel()
	asks := func(s *mcpbridge.Session) {
		s.Hold = func(context.Context, sandbox.HoldReport) (mcpbridge.HoldWord, error) {
			return mcpbridge.HoldWord{}, nil
		}
	}
	if names, _ := listed(t, openHold(t, asks)); !slices.Equal(names, []string{toolname.FinishRun, "read_page"}) {
		t.Errorf("a run that is asked is listed %v, want finish_run too", names)
	}
	if names, _ := listed(t, openHold(t, nil)); !slices.Equal(names, []string{"read_page"}) {
		t.Errorf("a run that is never asked is listed %v, want read_page alone", names)
	}
}

// holdAwareStub is a tool whose description and answer name finish_run only to
// a reader offered it, as ask_and_wait's do.
type holdAwareStub struct{ stubTool }

func (h *holdAwareStub) Description() string { return h.DescriptionAmong(nil) }

func (h *holdAwareStub) DescriptionAmong(offered []string) string {
	if slices.Contains(offered, toolname.FinishRun) {
		return "Ask, keeping your work running with " + toolname.FinishRun + "."
	}
	return "Ask."
}

func (h *holdAwareStub) Call(ctx context.Context, _ map[string]any) (tools.Result, error) {
	if tools.Offers(ctx, toolname.FinishRun) {
		return tools.Result{Output: "Asked; " + toolname.FinishRun + " keeps the run open."}, nil
	}
	return tools.Result{Output: "Asked."}, nil
}

// A RUN IS TOLD OF ANOTHER TOOL ONLY WHERE ITS BRIDGE LISTS IT (ADR-0214): each
// description is rendered among what the opening lists, not the surface's whole
// offer, and every call carries that list, so a run whose box never asks, listed
// no finish_run though its surface holds it, reads of that tool in no
// description or answer, and one whose box asks reads of it in both.
//
// Mutations, each red: render the descriptions among the surface's active
// names; put no list on a call, or let the surface's offer replace it.
func TestARunIsToldOfAToolOnlyWhereItsBridgeListsIt(t *testing.T) {
	t.Parallel()
	for name, asks := range map[string]bool{"a run whose box asks": true, "a run whose box never asks": false} {
		endpoint := openHold(t, func(s *mcpbridge.Session) {
			reg := tools.NewRegistry()
			for _, tool := range []tools.Callable{&holdAwareStub{stubTool{name: "ask"}},
				&stubTool{name: toolname.FinishRun}} {
				if err := reg.Register(tool, tools.OriginBuiltin); err != nil {
					t.Fatalf("Register(%s): %v", tool.Name(), err)
				}
			}
			s.Surface = tools.NewSurface("execute", reg.Snapshot(), []string{"ask", toolname.FinishRun}).
				ForTurn(seatTurn())
			if asks {
				s.Hold = func(context.Context, sandbox.HoldReport) (mcpbridge.HoldWord, error) {
					return mcpbridge.HoldWord{}, nil
				}
			}
		})
		sess := dial(t, endpoint)
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		res, err := sess.ListTools(ctx, nil)
		cancel()
		if err != nil {
			t.Fatalf("%s: ListTools: %v", name, err)
		}
		var names []string
		description := ""
		for _, tool := range res.Tools {
			names = append(names, tool.Name)
			if tool.Name == "ask" {
				description = tool.Description
			}
		}
		if slices.Contains(names, toolname.FinishRun) != asks {
			t.Fatalf("the premise: %s is listed %v", name, names)
		}
		answer := text(callTool(t, sess, "ask", map[string]any{}))
		for where, said := range map[string]string{"the description": description, "the answer": answer} {
			if strings.Contains(said, toolname.FinishRun) != asks {
				t.Errorf("%s reads %s in %s: %q", name, toolname.FinishRun, where, said)
			}
		}
	}
}
