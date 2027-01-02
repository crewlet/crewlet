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
	"github.com/crewlet/crewlet/internal/browser/boxhelper"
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
	"github.com/crewlet/crewlet/internal/provenance"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sourcetree"
	"github.com/crewlet/crewlet/internal/store"
)

// A PERSON TAKES A SEAT'S BROWSER FROM ITS AGENT, LOSES IT TO THE RUN'S PARK
// AND HANDS IT BACK, in a real container box, through REST in her session: the
// agent's named call is refused in her words; she renews and lets go; the park
// ends her second hold job_ended, as her stream, renewal and record tell; the
// continued job's first call is refused once with both ends, its next not; a
// third hold, handed back with a note, answers the job's wait_for_browser, the
// note fenced as hers and traced, is free and offered to her in read and
// stream alike, and refuses no call; a fourth's refuses the next once; each
// gesture audited once. Mutations, each red: no hold restated; a park leaving
// the lease live; a release unaudited; the named call unmade; a paused stream
// told a hold; an end without its note; the holder never asked; a hand-back
// unaudited or told to no view; the wait unoffered or queuing no told.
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
		string(bytes.TrimSpace(body)) != fmt.Sprintf(`{"epoch":%d}`, first.epoch) {
		t.Errorf("her renewal answered %d %s, want 200 naming epoch %d, as her take", status, body, first.epoch)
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
	answerOf(t, jane.insistedAct(n.node, builtin.AnswerExecutorTool, map[string]any{"turn_id": l1.TurnID,
		"launch_id": l1.LaunchID, "choice": "main"}))
	l2 := n.browsingRun(t, l1.LaunchID)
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

	// THE HAND-BACK, of a third take while the continued job waits for its
	// browser back, with a note: delivered by the node holding the seat, her
	// read right after it shows the browser free and offered to her, her take
	// admitted, as her stream of the job does, one teller telling both; it
	// answers the wait with her end, the note fenced as hers, and the box,
	// told so before the job's next call, refuses that call nothing.
	third := hand.take(t, l2)
	since3 := hand.held(t, l2, third)
	watched := watchOf(t, n.node, jane, hand.reader, l2)
	_, held3 := watched.next(t, "a view of her third hold", 0, func(r streamed) bool {
		v := r.head.View
		return v != nil && v.Control != nil && v.Control.Phase == control.PhaseHeld &&
			v.Control.Epoch == third.epoch && v.Control.You
	})
	releaseRun(t, home)
	inFlight(t, n, l2, builtin.WaitForBrowserTool)
	const note = "Approved the invoice.\nThe export is in Downloads."
	if status, body := hand.send(t, http.MethodPost, l2, third.handBack(l2, seatbrowser.HandBackDone, note)); status !=
		http.StatusOK || !bytes.Equal(bytes.TrimSpace(body), []byte(`{"note":"delivered"}`)) {
		t.Errorf("her hand-back answered %d %s, want 200, the note delivered", status, body)
	}
	if read, raw := hand.read(t, l2); read.Outcome != screen.OutcomeReady || !freed(read.Control) ||
		!read.MayControl {
		t.Errorf("her read right after her hand-back answered %s, want the browser ready, free and offered "+
			"to her", raw)
	}
	if shown, _ := watched.next(t, "a view of the browser handed back", held3, func(r streamed) bool {
		return r.head.View != nil && r.head.View.Control != nil && r.head.View.Control.Phase == control.PhaseFree
	}); shown.head.View.Outcome != screen.OutcomeReady || !freed(shown.head.View.Control) ||
		!shown.head.View.MayControl {
		t.Errorf("her stream shows the browser handed back as %s with control %+v, offered %v; want it ready, "+
			"free and offered to her, as her read tells", shown.head.View.Outcome, shown.head.View.Control,
			shown.head.View.MayControl)
	}
	if trace := heldTraced(t, n.node, l2, third.epoch); trace.EndedBy != coord.ControlHandedBack ||
		trace.Result != seatbrowser.HandBackDone || trace.Note != note || !trace.BoxReport {
		t.Errorf("the hand-back's hold was traced as %+v, want handed back, done, with her note and the box's "+
			"report", trace)
	}
	if waited := callsFiled(t, release, 4)[3]; waited.Tool != builtin.WaitForBrowserTool || waited.Error ||
		!waitAnsweredHandBack(waited.Text, since3, note) {
		t.Errorf("the continued job's wait for its browser was answered %+v, want her end from %s UTC alone, "+
			"handed back saying she did what she took it for, her note fenced as hers", waited, clock(since3))
	}
	boxLogged(t, home, "the box dropping the end the wait told", "wait_told", func(fields []byte) bool {
		var told struct {
			Epoch   int64 `json:"epoch"`
			Dropped bool  `json:"dropped"`
		}
		return json.Unmarshal(fields, &told) == nil && told.Epoch == third.epoch && told.Dropped
	})
	releaseRun(t, home)
	if call := callsFiled(t, release, 5)[4]; call.Error {
		t.Errorf("the continued job's call once its wait told her hand-back was refused: %q", call.Text)
	}

	// AND ONE NO WAIT TELLS, of a fourth take: the box tells the job's next
	// call, refused once with her words for that end.
	fourth := hand.take(t, l2)
	since4 := hand.held(t, l2, fourth)
	if status, body := hand.send(t, http.MethodPost, l2, fourth.handBack(l2, seatbrowser.HandBackDone, note)); status !=
		http.StatusOK || !bytes.Equal(bytes.TrimSpace(body), []byte(`{"note":"delivered"}`)) {
		t.Errorf("her second hand-back answered %d %s, want 200, the note delivered", status, body)
	}
	if trace := heldTraced(t, n.node, l2, fourth.epoch); trace.EndedBy != coord.ControlHandedBack ||
		trace.Note != note || !trace.BoxReport {
		t.Errorf("the second hand-back's hold was traced as %+v, want handed back with her note and the box's "+
			"report", trace)
	}
	releaseRun(t, home)
	if told := callsFiled(t, release, 6)[5]; !told.Error || !handedBackWith(told.Text, since4, note) {
		t.Errorf("the continued job's call after her second hand-back was answered %+v, want refused with her "+
			"words for it from %s UTC, her note fenced as hers, then %q", told, clock(since4),
			seatbrowser.ClosingWords)
	}
	releaseRun(t, home)
	if outcome := n.settledOutcome(t, l1.TurnID); outcome != "delivered" {
		t.Errorf("the turn settled %q, want the carried-on run's own delivered", outcome)
	}

	// THE AUDIT: each take, the release and each hand-back, once, the last
	// hand-back saying what she said she did and that she left a note.
	controlsRecorded(t, n.node, l1, []controlGesture{{types.ControlPhaseTaken, first.epoch},
		{types.ControlPhaseReleased, first.epoch}, {types.ControlPhaseTaken, second.epoch}})
	handed := controlsRecorded(t, n.node, l2, []controlGesture{{types.ControlPhaseTaken, third.epoch},
		{types.ControlPhaseHandedBack, third.epoch}, {types.ControlPhaseTaken, fourth.epoch},
		{types.ControlPhaseHandedBack, fourth.epoch}})
	if r := handed[len(handed)-1]; r.Result != seatbrowser.HandBackDone || !r.Noted {
		t.Errorf("the hand-back was recorded %+v, want it done, with a note", *r)
	}
}

// waitAnsweredHandBack reports whether text is a wait_for_browser answer
// telling one end alone, her hold since since handed back, saying she did what
// she took it for, with note fenced as hers under the fence the answer
// carries.
func waitAnsweredHandBack(text string, since time.Time, note string) bool {
	var answer struct {
		Outcome string `json:"outcome"`
		Ends    []struct {
			By      string    `json:"by"`
			From    time.Time `json:"from"`
			EndedBy string    `json:"ended_by"`
			Result  string    `json:"result"`
			Note    string    `json:"note"`
		} `json:"ends"`
	}
	if json.Unmarshal([]byte(text), &answer) != nil || answer.Outcome != string(control.OutcomeEnded) ||
		len(answer.Ends) != 1 {
		return false
	}
	end := answer.Ends[0]
	const marker = "[untrusted:"
	token := len(provenance.NewBoundary())
	if !strings.HasPrefix(end.Note, marker) || len(end.Note) < len(marker)+token {
		return false
	}
	fence := provenance.Boundary(end.Note[len(marker) : len(marker)+token])
	fenced := provenance.LabelForHosted("swe", provenance.SourceBrowserHandBack,
		[]provenance.Author{{Kind: iam.ActorHuman, Seat: janeSeat}}, true).Fence(fence, note)
	return end.By == janeSeat && clock(end.From) == clock(since) && end.EndedBy == string(coord.ControlHandedBack) &&
		end.Result == string(seatbrowser.HandBackDone) && end.Note == fenced
}

// inFlight waits for the bridged log of run's job to hold a call of tool in
// flight: one the node took, and has not answered.
func inFlight(t *testing.T, n *codingNode, run sandbox.PendingRun, tool string) {
	t.Helper()
	runs := sandbox.NewCoordStore(n.engine.Backends().Fleet, n.engine.FleetTime)
	var logged sandbox.BridgeLog
	waitFor(t, tool+" in flight on the job's log", func() bool {
		var err error
		logged, err = runs.BridgeLog(t.Context(), run)
		return err == nil && slices.ContainsFunc(logged.InFlight, func(c sandbox.BridgeCall) bool {
			return c.Name == tool
		})
	}, func() string { return fmt.Sprintf("%+v", logged.InFlight) })
}

// boxLogged waits for the supervisor.log of the box whose home is home to hold
// an entry of kind whose fields match holds for: what the box did that it
// records nowhere a case reads otherwise.
func boxLogged(t *testing.T, home, what, kind string, match func(fields []byte) bool) {
	t.Helper()
	file := filepath.Join(boxhelper.Folder(home), "supervisor.log")
	waitFor(t, what, func() bool {
		raw, err := os.ReadFile(file) //nolint:gosec // the case's own box's log
		if err != nil {
			return false
		}
		for line := range strings.Lines(string(raw)) {
			_, rest, _ := strings.Cut(strings.TrimSuffix(line, "\n"), " ")
			if k, fields, ok := strings.Cut(rest, " "); ok && k == kind && match([]byte(fields)) {
				return true
			}
		}
		return false
	})
}

// handedBackWith reports whether text is the refusal of a job's call once the
// hold since since was handed back with note, saying she did what she took it
// for: her words for that end, the note fenced as hers under the fence the
// words carry, then the closing words.
func handedBackWith(text string, since time.Time, note string) bool {
	const marker = " Their note:\n[untrusted:"
	at := strings.Index(text, marker)
	token := len(provenance.NewBoundary())
	if at < 0 || len(text) < at+len(marker)+token {
		return false
	}
	fence := provenance.Boundary(text[at+len(marker) : at+len(marker)+token])
	fenced := provenance.LabelForHosted("swe", provenance.SourceBrowserHandBack,
		[]provenance.Author{{Kind: iam.ActorHuman, Seat: janeSeat}}, true).Fence(fence, note)
	return strings.HasPrefix(text, janeSeat+" had control of your browser from "+clock(since)+" to ") &&
		strings.HasSuffix(text, " UTC, and handed it back, saying they did what they took it for. Their note:\n"+
			fenced+"\n\n"+seatbrowser.ClosingWords)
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

// handBack is the tenure's hand-back's body for run's job: what she says she
// did, and her note.
func (te tenure) handBack(run sandbox.PendingRun, result seatbrowser.HandBackResult, note string) map[string]any {
	return map[string]any{"launch_id": run.LaunchID, "take": te.take.String(), "epoch": te.epoch,
		"result": result, "note": note}
}

// query is the tenure's release's query for run's job.
func (te tenure) query(run sandbox.PendingRun) url.Values {
	return url.Values{"launch_id": {run.LaunchID}, "take": {te.take.String()},
		"epoch": {strconv.FormatInt(te.epoch, 10)}}
}

// send makes one gesture on run's control: a body for a PUT, or a POST, its
// hand-back; a query for a DELETE.
func (h controlHand) send(t *testing.T, method string, run sandbox.PendingRun, with any) (int, []byte) {
	t.Helper()
	target := h.n.server.URL + "/executors/" + run.TurnID + "/browser/control"
	if method == http.MethodPost {
		target += "/hand-back"
	}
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
	if method != http.MethodDelete {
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
		st, raw = h.read(t, run)
		return st.Outcome == screen.OutcomeReady && match(st.Control)
	}, func() string { return string(raw) })
	return st.Control
}

// read is one read of run's browser's state as the hand's person reads it,
// and the answer as it came; a read not answered 200 with a state is the zero
// state.
func (h controlHand) read(t *testing.T, run sandbox.PendingRun) (screen.Status, []byte) {
	t.Helper()
	status, raw := h.b.sendRaw(h.n, http.MethodGet, "/executors/"+run.TurnID+"/browser?launch_id="+run.LaunchID,
		"", nil)
	var st screen.Status
	if status != http.StatusOK || json.Unmarshal(raw, &st) != nil {
		return screen.Status{}, raw
	}
	return st, raw
}

// freed reports whether c is a control nobody holds: free, of no epoch,
// holder or since, and not the reader's.
func freed(c *screen.StatusControl) bool {
	return c != nil && c.Phase == control.PhaseFree && c.Epoch == 0 && c.Holder == "" && !c.You && c.Since == nil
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
// run and its job, and answers them in that order.
func controlsRecorded(t *testing.T, n *node, run sandbox.PendingRun,
	want []controlGesture) []*types.ExecutorBrowserControlled {
	t.Helper()
	var got []*types.ExecutorBrowserControlled
	waitFor(t, "every gesture's record", func() bool {
		got = slices.DeleteFunc(controlRecords(t, n), func(r *types.ExecutorBrowserControlled) bool {
			return r.LaunchID != run.LaunchID
		})
		return len(got) >= len(want)
	}, func() string {
		seen := make([]controlGesture, 0, len(got))
		for _, r := range got {
			seen = append(seen, controlGesture{r.Phase, r.Epoch})
		}
		return fmt.Sprintf("%v", seen)
	})
	slices.SortStableFunc(got, func(a, b *types.ExecutorBrowserControlled) int {
		if a.Epoch != b.Epoch {
			return int(a.Epoch - b.Epoch)
		}
		return slices.Index(types.ControlPhases(), a.Phase) - slices.Index(types.ControlPhases(), b.Phase)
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
		t.Fatalf("the gestures recorded were %v, want %v", gestures, want)
	}
	return got
}

// controlRecords is every record of a gesture on a seat's browser n's store
// holds.
func controlRecords(t *testing.T, n *node) []*types.ExecutorBrowserControlled {
	t.Helper()
	var out []*types.ExecutorBrowserControlled
	for _, ev := range storedEvents(t, n, types.ExecutorBrowserControlled{}.EventType()) {
		if record, ok := events.DataAs[*types.ExecutorBrowserControlled](&ev); ok {
			out = append(out, record)
		}
	}
	return out
}

// heldTraced waits for n's trace of the hold of run's job at epoch, and
// answers it.
func heldTraced(t *testing.T, n *node, run sandbox.PendingRun, epoch int64) *types.AgentTurnBrowserHeld {
	t.Helper()
	var trace *types.AgentTurnBrowserHeld
	waitFor(t, "the hold's trace", func() bool {
		for _, ev := range storedEvents(t, n, types.AgentTurnBrowserHeld{}.EventType()) {
			if held, ok := events.DataAs[*types.AgentTurnBrowserHeld](&ev); ok && held.LaunchID == run.LaunchID &&
				held.Epoch == epoch {
				trace = held
			}
		}
		return trace != nil
	})
	return trace
}

// storedEvents is every event of the type kind n's store holds, the newest
// 50.
func storedEvents(t *testing.T, n *node, kind string) []events.Event {
	t.Helper()
	stored := n.engine.Backends().Store.Events()
	rows, err := stored.List(t.Context(), store.ListQuery{FloorAt: time.Now(), Type: kind, Limit: 50})
	if err != nil {
		return nil
	}
	var out []events.Event
	for _, row := range rows {
		full, err := stored.ByID(t.Context(), row.ID, time.Now())
		if err != nil {
			continue
		}
		var ev events.Event
		if json.Unmarshal(full.Payload, &ev) == nil {
			out = append(out, ev)
		}
	}
	return out
}
