package e2e

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/agent/builtin"
	"github.com/crewlet/crewlet/internal/api/httpjson"
	"github.com/crewlet/crewlet/internal/api/mcpbridge"
	seatbrowser "github.com/crewlet/crewlet/internal/browser"
	"github.com/crewlet/crewlet/internal/browser/boxhelper/boxhelpertest"
	"github.com/crewlet/crewlet/internal/browser/chromiumtest"
	"github.com/crewlet/crewlet/internal/browser/control"
	"github.com/crewlet/crewlet/internal/browser/screen"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/e2e/standintest"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/imagetest"
	"github.com/crewlet/crewlet/internal/prereqtest"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sourcetree"
	"github.com/crewlet/crewlet/internal/store"
)

// A PERSON TAKES A SEAT'S BROWSER FROM ITS AGENT, LETS IT GO, AND LOSES IT TO
// THE RUN'S PARK, in a real container box on the watch case's harness: the
// lead takes it through REST with her session and her reader named, waiting
// out the box's first check-in; the agent's next call, a script the case
// names, is refused in her words; she renews and lets go; she takes again,
// her stream showing it, and the run parks, ending her hold job_ended: her
// stream's paused view shows no control, her renewal is refused naming it, the
// record keeps both holds; the continued job's first call is refused once with
// both ends, the second in the words for an end its box never heard, its next
// is not; each take and the release audited once. Mutations, each red: no hold
// restated to the box; a park leaving the hold's lease live; a release left
// unaudited; the call the case names left unmade; a paused stream told a hold.
func TestAPersonTakesASeatsBrowserFromItsAgentInAContainer(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("a container runs Linux, and the newest Chromium pin is this host's build")
	}
	rt := imagetest.Require(t)
	logs.attribute(t)
	floor := prereqtest.ReadPins(t, filepath.Join(sourcetree.Root(t), "scripts", "node-pin.env"))["NODE_FLOOR_VERSION"]
	if floor == "" {
		t.Fatal("scripts/node-pin.env names no NODE_FLOOR_VERSION")
	}
	image := browserBoxImage(t, floor)
	ln, bridge := gatewayListener(t, rt, image)
	standIn, err := boxStandIns()
	if err != nil {
		t.Fatal(err)
	}
	stateDir := t.TempDir()
	runArgs := []string{"-v", filepath.Join(boxhelpertest.Tree(t), "npm-cache") + ":" + boxNPMCache + ":ro",
		"-v", chromiumtest.Unpacked(t, chromiumtest.Newest(t)) + ":" + boxChromium + ":ro",
		"-v", standIn + ":" + boxStandInMount + ":ro"}
	// Not parallel: one Chromium beside nothing else, as the watch's case runs.
	n := &codingNode{node: startNode(t, nodeSpec{
		doc: func(model *scriptedModel) string {
			return browseCompany(model, stateDir, image, rt, runArgs)
		},
		boot: withSignIn, listener: ln,
		env: map[string]string{standintest.ModeEnv: standintest.ModeTaken, mcpbridge.BaseURLVar: bridge,
			standintest.ReleaseEnv: path.Join(sandbox.DefaultHome, browseRelease)},
	}), stateDir: stateDir}
	t.Cleanup(func() { removeBoxes(context.WithoutCancel(t.Context()), rt, stateDir) })
	waitFor(t, "the seat to be claimed", func() bool {
		return slices.Contains(n.engine.Node().Host().Held(), "swe")
	})
	jane := signedIn(t, n.node, browseLead)
	hand := controlHand{n: n.node, b: jane, reader: personOf(t, n.node, jane)}
	n.wake(t, "swe", "look the pages over, and ask before you go on")
	l1 := n.browsingRun(t, "")
	home, box := boxHome(stateDir, l1.SandboxID), sandbox.ContainerPrefix+l1.SandboxID
	release := filepath.Join(home, filepath.FromSlash(browseRelease))

	// THE TAKE, asked again while the box has not checked in, and the agent
	// refused.
	first := hand.take(t, l1)
	since1 := hand.held(t, l1, first)
	script := standintest.BrowserCall{Tool: "browser_evaluate", Arguments: map[string]any{
		"function": "() => document.title"}}
	nameCall(t, release, script)
	releaseRun(t, home)
	refusal := janeSeat + " has had your browser since " + clock(since1) + " UTC. " +
		seatbrowser.OtherWorkWords + " " + seatbrowser.GoOnWords
	if call := callsFiled(t, release, 1)[0]; call.Tool != script.Tool || !call.Error || call.Text != refusal {
		t.Errorf("the agent's call while she held the browser was %+v, want its %s refused %q", call,
			script.Tool, refusal)
	}

	// THE RENEWAL AND THE RELEASE.
	if status, body := hand.send(t, http.MethodPut, l1, first.body(l1)); status != http.StatusOK ||
		!bytes.Equal(bytes.TrimSpace(body), []byte(`{"epoch":1}`)) {
		t.Errorf("her renewal answered %d %s, want 200 naming epoch 1", status, body)
	}
	if status, body := hand.send(t, http.MethodDelete, l1, first.query(l1)); status != http.StatusNoContent {
		t.Errorf("her release answered %d %s, want 204", status, body)
	}

	// THE SECOND TAKE while the agent waits, her stream showing it, and the
	// park on its question, whose view tells no hold, as the state read does.
	second := hand.take(t, l1)
	since2 := hand.held(t, l1, second)
	stream := watchOf(t, n.node, jane, hand.reader, l1)
	stream.next(t, "a view of her hold", 0, func(r streamed) bool {
		v := r.head.View
		return v != nil && v.Outcome == screen.OutcomeReady && v.Control != nil &&
			v.Control.Phase == control.PhaseHeld && v.Control.Epoch == second.epoch && v.Control.You
	})
	releaseRun(t, home)
	waitFor(t, "the run to park, its box paused", func() bool {
		runs := n.activeRuns(t)
		return len(runs) == 1 && runs[0].Status == sandbox.StatusAwaiting && boxPaused(t, rt, box)
	}, n.diagnose)
	paused, _ := stream.next(t, "a view of the paused box", 0, func(r streamed) bool {
		return r.head.View != nil && r.head.View.Outcome == screen.OutcomeBoxPaused
	})
	if v := paused.head.View; v.Control != nil || v.Checkin != nil || v.Running != "" || v.RelaySeen != nil ||
		len(v.Watchers) != 0 {
		t.Errorf("her stream shows the paused box with control %+v, check-in %+v, running %q, relay seen %v and "+
			"watchers %+v, want none of the hub's, as the state read tells", v.Control, v.Checkin, v.Running,
			v.RelaySeen, v.Watchers)
	}
	holds := heldOnRecord(t, n, l1, 2)
	for i, want := range []sandbox.BrowserHold{
		{Launch: l1.LaunchID, Epoch: first.epoch, Seat: janeSeat, EndedBy: coord.ControlReleased},
		{Launch: l1.LaunchID, Epoch: second.epoch, Seat: janeSeat, EndedBy: coord.ControlJobEnded},
	} {
		got := holds[i]
		if got.Launch != want.Launch || got.Epoch != want.Epoch || got.Seat != want.Seat || got.EndedBy != want.EndedBy {
			t.Errorf("the run's record keeps hold %d as %+v, want %+v", i, got, want)
		}
	}
	status, body := hand.send(t, http.MethodPut, l1, second.body(l1))
	var notHeld map[string]any
	_ = json.Unmarshal(body, &notHeld)
	if status != http.StatusConflict || notHeld["error"] != string(httpjson.CodeControlNotHeld) ||
		notHeld["ended_by"] != string(coord.ControlJobEnded) {
		t.Errorf("her renewal after the park answered %d %s, want 409 %s ending %s", status, body,
			httpjson.CodeControlNotHeld, coord.ControlJobEnded)
	}

	// THE ANSWER: the continued job refused once with both ends, then not.
	answerOf(t, jane.act(n.node, builtin.AnswerExecutorTool, map[string]any{"turn_id": l1.TurnID,
		"launch_id": l1.LaunchID, "choice": "main"}))
	n.browsingRun(t, l1.LaunchID)
	calls := callsFiled(t, release, 3)
	released := janeSeat + " had control of your browser from " + clock(since1) + " to " + clock(holds[0].To) +
		" UTC, and let it go."
	lost := janeSeat + " had your browser from " + clock(since2) +
		" UTC, and Crewlet lost touch with it before telling you how their control ended."
	if told := calls[1]; !told.Error || !strings.HasPrefix(told.Text, released) ||
		!strings.Contains(told.Text, "\n\n"+lost) || !strings.HasSuffix(told.Text, seatbrowser.ClosingWords) {
		t.Errorf("the continued job's first call was answered %+v, want refused with %q, then %q, then %q",
			told, released, lost, seatbrowser.ClosingWords)
	}
	if calls[2].Error {
		t.Errorf("the continued job's second call was refused: %q", calls[2].Text)
	}
	releaseRun(t, home)
	if outcome := n.settledOutcome(t, l1.TurnID); outcome != "delivered" {
		t.Errorf("the turn settled %q, want the carried-on run's own delivered", outcome)
	}

	// THE AUDIT: each take and the release, once.
	controlsRecorded(t, n.node, l1, []controlGesture{{types.ControlPhaseTaken, first.epoch},
		{types.ControlPhaseReleased, first.epoch}, {types.ControlPhaseTaken, second.epoch}})
}

// controlHand is a person's hand on a seat's browser as the dashboard's would
// be: their session, the Origin the cross-site gate admits, and their reader.
type controlHand struct {
	n      *node
	b      *browser
	reader string
}

// tenure is a take the hand made: its gesture's id and the epoch it took.
type tenure struct {
	take  uuid.UUID
	epoch int64
}

// body is the tenure's renewal's body for run's job.
func (te tenure) body(run sandbox.PendingRun) map[string]any {
	return map[string]any{"launch_id": run.LaunchID, "take": te.take.String(), "epoch": te.epoch}
}

// query is the tenure's release's query for run's job.
func (te tenure) query(run sandbox.PendingRun) url.Values {
	return url.Values{"launch_id": {run.LaunchID}, "take": {te.take.String()},
		"epoch": {strconv.FormatInt(te.epoch, 10)}}
}

// send makes one gesture on run's control: a body for a PUT, a query for a
// DELETE.
func (h controlHand) send(t *testing.T, method string, run sandbox.PendingRun, with any) (int, []byte) {
	t.Helper()
	target := h.n.server.URL + "/executors/" + run.TurnID + "/browser/control"
	var payload *bytes.Reader
	switch with := with.(type) {
	case url.Values:
		target += "?" + with.Encode()
		payload = bytes.NewReader(nil)
	default:
		raw, err := json.Marshal(with)
		if err != nil {
			t.Fatal(err)
		}
		payload = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(t.Context(), method, target, payload)
	if err != nil {
		t.Fatal(err)
	}
	if method == http.MethodPut {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Origin", deploymentURL)
	req.Header.Set(httpjson.ReaderHeader, h.reader)
	for _, c := range h.b.jar() {
		req.AddCookie(c)
	}
	res, err := h.n.server.Client().Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, target, err)
	}
	defer func() { _ = res.Body.Close() }()
	var raw bytes.Buffer
	if _, err := raw.ReadFrom(res.Body); err != nil {
		t.Fatalf("%s %s: reading the answer: %v", method, target, err)
	}
	return res.StatusCode, raw.Bytes()
}

// take takes run's browser as its caller does: one take, asked again while
// it is 503, as it is until the box first checks in playing the hold,
// failing t unless it is then a 202 naming the figures its caller counts.
func (h controlHand) take(t *testing.T, run sandbox.PendingRun) tenure {
	t.Helper()
	te := tenure{take: uuid.New()}
	var status int
	var body []byte
	waitFor(t, "her take answered, the box checked in", func() bool {
		status, body = h.send(t, http.MethodPut, run, map[string]any{"launch_id": run.LaunchID,
			"take": te.take.String()})
		return status != http.StatusServiceUnavailable
	}, func() string { return string(body) })
	var taken struct {
		Epoch        int64         `json:"epoch"`
		Phase        control.Phase `json:"phase"`
		TTLMS        int64         `json:"ttl_ms"`
		RenewEveryMS int64         `json:"renew_every_ms"`
		IdleLimitMS  int64         `json:"idle_limit_ms"`
	}
	if status != http.StatusAccepted || json.Unmarshal(body, &taken) != nil || taken.Epoch < 1 ||
		taken.Phase != control.PhaseTaking || taken.TTLMS != coord.BrowserControlTTL.Milliseconds() ||
		taken.RenewEveryMS != coord.BrowserControlRenewEvery.Milliseconds() ||
		taken.IdleLimitMS != seatbrowser.IdleLimit.Milliseconds() {
		t.Fatalf("her take answered %d %s, want 202 taking an epoch with the take's figures", status, body)
	}
	te.epoch = taken.Epoch
	return te
}

// held waits for run's browser's state, as the hand's person reads it, to say
// she holds it at te's epoch, the box holding the agent off, and answers since
// when.
func (h controlHand) held(t *testing.T, run sandbox.PendingRun, te tenure) time.Time {
	t.Helper()
	c := h.state(t, run, "the browser's state to say she holds it", func(c *screen.StatusControl) bool {
		return c != nil && c.Phase == control.PhaseHeld && c.Epoch == te.epoch && c.Holder == janeSeat && c.You &&
			c.Since != nil
	})
	return *c.Since
}

// state waits for run's browser's state, as the hand's person reads it, to be
// ready with a control match holds for, and answers that control.
func (h controlHand) state(t *testing.T, run sandbox.PendingRun, what string,
	match func(*screen.StatusControl) bool) *screen.StatusControl {
	t.Helper()
	var raw []byte
	var st screen.Status
	waitFor(t, what, func() bool {
		var status int
		status, raw = h.b.sendRaw(h.n, http.MethodGet, "/executors/"+run.TurnID+"/browser?launch_id="+
			run.LaunchID, "", nil)
		st = screen.Status{}
		return status == http.StatusOK && json.Unmarshal(raw, &st) == nil && st.Outcome == screen.OutcomeReady &&
			match(st.Control)
	}, func() string { return string(raw) })
	return st.Control
}

// nameCall names the call the browse run holding beside release makes once
// released ([standintest.NextCall]), writing it whole before the release.
func nameCall(t *testing.T, release string, call standintest.BrowserCall) {
	t.Helper()
	raw, err := json.Marshal(call)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.MkdirAll(filepath.Dir(release), 0o700); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(standintest.NextCall(release), raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

// clock is an instant as the engine's words to the agent show it.
func clock(at time.Time) string { return at.UTC().Format("15:04") }

// callsFiled waits for the browse run to have filed at least count calls'
// answers beside release, from the host side, and answers them in order.
func callsFiled(t *testing.T, release string, count int) []standintest.TakenCall {
	t.Helper()
	var calls []standintest.TakenCall
	waitFor(t, fmt.Sprintf("%d calls' answers filed", count), func() bool {
		calls = calls[:0]
		raw, err := os.ReadFile(standintest.TakenCalls(release))
		if err != nil {
			return false
		}
		lines := bufio.NewScanner(bytes.NewReader(raw))
		lines.Buffer(nil, 1<<20)
		for lines.Scan() {
			var c standintest.TakenCall
			if json.Unmarshal(lines.Bytes(), &c) != nil {
				return false
			}
			calls = append(calls, c)
		}
		return len(calls) >= count
	}, func() string { return fmt.Sprintf("%+v", calls) })
	return calls
}

// heldOnRecord waits for run's record to keep count ended holds of its round's
// browsers, and answers them, oldest first.
func heldOnRecord(t *testing.T, n *codingNode, run sandbox.PendingRun, count int) []sandbox.BrowserHold {
	t.Helper()
	var holds []sandbox.BrowserHold
	waitFor(t, fmt.Sprintf("the run's record to keep %d ended holds", count), func() bool {
		holds = nil
		for _, r := range n.activeRuns(t) {
			if r.TurnID == run.TurnID {
				holds, _ = r.RoundBrowserHolds()
			}
		}
		return len(holds) == count && !slices.ContainsFunc(holds, func(h sandbox.BrowserHold) bool {
			return !h.Ended()
		})
	}, func() string { return fmt.Sprintf("%+v", holds) })
	return holds
}

// controlGesture is one record of a gesture on a seat's browser a case wants.
type controlGesture struct {
	phase types.ControlPhase
	epoch int64
}

// controlsRecorded waits for n's record of every gesture want names on run's
// job, in order, each once, each naming the lead on her seat, the seat, the
// run and its job.
func controlsRecorded(t *testing.T, n *node, run sandbox.PendingRun, want []controlGesture) {
	t.Helper()
	var got []*types.ExecutorBrowserControlled
	waitFor(t, "every gesture's record", func() bool {
		got = controlRecords(t, n)
		return len(got) >= len(want)
	}, func() string {
		seen := make([]controlGesture, 0, len(got))
		for _, r := range got {
			seen = append(seen, controlGesture{r.Phase, r.Epoch})
		}
		return fmt.Sprintf("%v", seen)
	})
	order := []types.ControlPhase{types.ControlPhaseTaken, types.ControlPhaseReleased, types.ControlPhaseRevoked}
	slices.SortStableFunc(got, func(a, b *types.ExecutorBrowserControlled) int {
		if a.Epoch != b.Epoch {
			return int(a.Epoch - b.Epoch)
		}
		return slices.Index(order, a.Phase) - slices.Index(order, b.Phase)
	})
	var gestures []controlGesture
	for _, r := range got {
		if r.ActorName != janeSeat || r.ActorKind != string(iam.ActorHuman) || r.Agent != run.AgentID ||
			r.AgentHandle != "swe" || r.RunTurnID != run.TurnID || r.LaunchID != run.LaunchID {
			t.Errorf("a gesture was recorded %+v, want the lead on %s on swe's run %s, job %s", *r, janeSeat,
				run.TurnID, run.LaunchID)
		}
		gestures = append(gestures, controlGesture{r.Phase, r.Epoch})
	}
	if !slices.Equal(gestures, want) {
		t.Errorf("the gestures recorded were %v, want %v", gestures, want)
	}
}

// controlRecords is every record of a gesture on a seat's browser n's store
// holds.
func controlRecords(t *testing.T, n *node) []*types.ExecutorBrowserControlled {
	t.Helper()
	stored := n.engine.Backends().Store.Events()
	rows, err := stored.List(t.Context(), store.ListQuery{Type: types.ExecutorBrowserControlled{}.EventType(),
		Limit: 50})
	if err != nil {
		return nil
	}
	var out []*types.ExecutorBrowserControlled
	for _, row := range rows {
		full, err := stored.ByID(t.Context(), row.ID, time.Now())
		if err != nil {
			continue
		}
		var ev events.Event
		if json.Unmarshal(full.Payload, &ev) != nil {
			continue
		}
		if record, ok := events.DataAs[*types.ExecutorBrowserControlled](&ev); ok {
			out = append(out, record)
		}
	}
	return out
}
