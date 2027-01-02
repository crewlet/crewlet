package browserapi_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/api/browserapi"
	"github.com/crewlet/crewlet/internal/api/httpjson"
	"github.com/crewlet/crewlet/internal/api/queries"
	"github.com/crewlet/crewlet/internal/browser"
	"github.com/crewlet/crewlet/internal/browser/control"
	"github.com/crewlet/crewlet/internal/browser/screen"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/sandbox/sandboxtest"
)

// holder is the node holding the seat as a hand-back and a batch ask it:
// unless a case has it answer otherwise, it carries a hand-back out as the
// job's control does, writing the tenure's end `handed_back` itself, a
// compare-and-set at its epoch for its owner, and answering delivered, none
// where no note came, or control_not_held where the write answered false; and
// it plays a batch whole under the owner's live tenure at its epoch, as the
// store holds it, control_not_held otherwise. It keeps what it was asked, and
// as control.Inputs does, answers ctx's error, and nothing it heard, where
// ctx ended before the answer.
type holder struct {
	controls *controls
	mu       sync.Mutex
	answer   func(ctx context.Context, h *holder, in control.Input) control.InputHeard
	asked    []control.Input
}

func (h *holder) Ask(ctx context.Context, in control.Input) (control.InputHeard, error) {
	h.mu.Lock()
	h.asked = append(h.asked, in)
	answer := h.answer
	h.mu.Unlock()
	switch {
	case answer != nil:
	case in.Batch != nil:
		answer = plays
	default:
		answer = carriesOut
	}
	heard := answer(ctx, h, in)
	if err := ctx.Err(); err != nil {
		return control.InputHeard{}, err
	}
	return heard, nil
}

// plays is the job's control playing a batch: applied whole under the owner's
// live tenure at its epoch, control_not_held otherwise.
func plays(ctx context.Context, h *holder, in control.Input) control.InputHeard {
	heard := control.InputHeard{Holder: "node-b:incarnation", Node: "node-b", Answered: true}
	c, _, err := h.controls.Backend.BrowserControl(ctx, in.Launch)
	held, live := c.Held()
	switch {
	case err != nil:
		heard.Result = control.InputUnavailable
	case !live || held.Epoch != in.Epoch || held.Owner != in.Owner:
		heard.Result = control.InputControlNotHeld
	default:
		heard.Result, heard.Played = control.InputApplied, control.Played{Applied: len(in.Batch.Events)}
	}
	return heard
}

// answering has the holder answer every hand-back and batch from now as
// answer does, nil carrying it out.
func (h *holder) answering(answer func(ctx context.Context, h *holder, in control.Input) control.InputHeard) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.answer = answer
}

// questions is every hand-back and batch the holder was asked.
func (h *holder) questions() []control.Input {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]control.Input(nil), h.asked...)
}

// carriesOut is the job's control's own answer: its compare-and-set, then
// what became of the note.
func carriesOut(ctx context.Context, h *holder, in control.Input) control.InputHeard {
	heard := control.InputHeard{Holder: "node-b:incarnation", Node: "node-b", Answered: true}
	_, ended, err := h.controls.Backend.EndBrowserControl(ctx, in.Launch, in.Owner, in.Epoch,
		coord.ControlHandedBack)
	switch {
	case err != nil:
		heard.Result = control.InputUnavailable
	case !ended:
		heard.Result = control.InputControlNotHeld
	case in.HandBack.Note != "":
		heard.Result = control.InputDelivered
	default:
		heard.Result = control.InputNone
	}
	return heard
}

// silent is nobody holding the seat answering.
func silent(context.Context, *holder, control.Input) control.InputHeard { return control.InputHeard{} }

// answerLost is a holder that carried the hand-back out and whose answer
// never came.
func answerLost(ctx context.Context, h *holder, in control.Input) control.InputHeard {
	carriesOut(ctx, h, in)
	return control.InputHeard{}
}

// unsettledLanded is a holder whose write ended the tenure and whose store's
// answer to it was lost, so it answers unsettled, keeping nothing.
func unsettledLanded(ctx context.Context, h *holder, in control.Input) control.InputHeard {
	carriesOut(ctx, h, in)
	return saying(control.InputUnsettled)(ctx, h, in)
}

// saying is a holder answering result, touching nothing.
func saying(result control.InputResult) func(context.Context, *holder, control.Input) control.InputHeard {
	return func(context.Context, *holder, control.Input) control.InputHeard {
		return control.InputHeard{Holder: "node-b:incarnation", Node: "node-b", Answered: true, Result: result,
			Why: "as the case has it"}
	}
}

// endingFirst is a holder whose job's control ended the tenure by before the
// hand-back came, so its own write answers false.
func endingFirst(by coord.BrowserControlEnd) func(context.Context, *holder, control.Input) control.InputHeard {
	return func(ctx context.Context, h *holder, in control.Input) control.InputHeard {
		if _, _, err := h.controls.Backend.EndBrowserControl(ctx, in.Launch, in.Owner, in.Epoch, by); err != nil {
			panic(err)
		}
		return carriesOut(ctx, h, in)
	}
}

// handBack hands the tenure at epoch back as `as`, saying result, with note.
func (s *surface) handBack(t *testing.T, as iam.Principal, turn, launch, take uuid.UUID, epoch int64,
	result browser.HandBackResult, note string) (int, http.Header, map[string]any) {

	t.Helper()
	return s.answerAt(t, as, http.MethodPost, turn.String(), "control/hand-back", map[string]any{"launch_id": launch,
		"take": take, "epoch": epoch, "result": result, "note": note})
}

// taken is ana's take of a run of swe's of its own: the run, its job, the take
// and the tenure's epoch.
func (s *surface) taken(t *testing.T) (turn, launch, take uuid.UUID, epoch int64) {
	t.Helper()
	turn, launch = s.run("swe")
	take = uuid.New()
	status, body := s.take(t, ana, turn, launch, take)
	if status != http.StatusAccepted {
		t.Fatalf("the take answered %d %v", status, body)
	}
	return turn, launch, take, int64(body["epoch"].(float64))
}

// A HAND-BACK SAYS WHAT BECAME OF THE NOTE: `delivered` where the seat's
// holder carried it out, asked with the person's result and note; where none
// is heard doing so (silent, holding no open job, moved again, or its store
// not answering its write), this node ends the tenure `handed_back` itself:
// `undelivered`, or `unknown` where it finds it handed back already, an answer
// lost, its own read back; `none` on every 200 without a note. Asked again
// after a lost 200, it is 409 control_not_held naming `handed_back`, the
// holder not asked again.
//
// Mutations, each red: answer `delivered` on silence; answer `undelivered`
// where the write found it handed back; ask before the tenure is read live;
// answer 503 where this node's own end landed and its answer was lost.
func TestAHandBackSaysWhatBecameOfTheNote(t *testing.T) {
	t.Parallel()
	s := newSurface(t, &watches{})
	const note = "Signed in and approved the invoice.\nThe export is in Downloads."
	for _, c := range []struct {
		name   string
		answer func(context.Context, *holder, control.Input) control.InputHeard
		note   string
		want   browserapi.NoteDelivery
	}{
		{"carried out by the seat's holder", nil, note, browserapi.NoteDelivered},
		{"carried out, with no note", nil, "", browserapi.NoteNone},
		{"heard by nobody", silent, note, browserapi.NoteUndelivered},
		{"heard by nobody, with no note", silent, "", browserapi.NoteNone},
		{"held by a node with no open job", saying(control.InputNotRunning), note, browserapi.NoteUndelivered},
		{"held by a node that says the seat moved again", saying(control.InputMoved), note,
			browserapi.NoteUndelivered},
		{"carried out, the holder's answer lost", answerLost, note, browserapi.NoteUnknown},
		{"carried out, the holder's answer lost, with no note", answerLost, "", browserapi.NoteNone},
		{"held by a node whose store did not answer its write", saying(control.InputUnsettled), note,
			browserapi.NoteUndelivered},
		{"held by a node whose write landed, its answer lost", unsettledLanded, note, browserapi.NoteUnknown},
	} {
		turn, launch, take, epoch := s.taken(t)
		s.holder.answering(c.answer)
		asked := len(s.holder.questions())
		status, _, body := s.handBack(t, ana, turn, launch, take, epoch, browser.HandBackDone, c.note)
		tenure, _ := s.tenure(t, launch)
		if status != http.StatusOK || body["note"] != string(c.want) || tenure.Current == nil ||
			tenure.Current.EndedBy != coord.ControlHandedBack {
			t.Errorf("%s: answered %d %v and left %+v, want 200 %s and the tenure handed back", c.name, status,
				body, tenure.Current, c.want)
		}
		if q := s.holder.questions(); len(q) != asked+1 || q[asked].Seat.String() != tenure.Seat.String() ||
			q[asked].Epoch != epoch || q[asked].HandBack.Result != browser.HandBackDone ||
			q[asked].HandBack.Note != c.note || q[asked].Owner.Take != take {
			t.Errorf("%s: the seat's holder was asked %+v, want once, for ana's tenure at epoch %d with what "+
				"she said", c.name, q[asked:], epoch)
		}
	}
	turn, launch, take, epoch := s.taken(t)
	s.holder.answering(nil)
	if status, _, body := s.handBack(t, ana, turn, launch, take, epoch, browser.HandBackDone, note); status !=
		http.StatusOK || body["note"] != string(browserapi.NoteDelivered) {
		t.Fatalf("the hand-back answered %d %v, want 200 delivered", status, body)
	}
	asked := len(s.holder.questions())
	status, _, body := s.handBack(t, ana, turn, launch, take, epoch, browser.HandBackDone, note)
	if status != http.StatusConflict || body["error"] != "control_not_held" || body["ended_by"] != "handed_back" ||
		len(s.holder.questions()) != asked {
		t.Errorf("the hand-back asked again after its 200 answered %d %v and asked the holder %d times, want "+
			"409 control_not_held naming handed_back and no question", status, body,
			len(s.holder.questions())-asked)
	}
	turn, launch, take, epoch = s.taken(t)
	s.holder.answering(silent)
	s.controls.failing("end", lost)
	status, _, body = s.handBack(t, ana, turn, launch, take, epoch, browser.HandBackDone, note)
	s.controls.failing("end", answered)
	if tenure, _ := s.tenure(t, launch); status != http.StatusOK || body["note"] != string(browserapi.NoteUnknown) ||
		tenure.Current == nil || tenure.Current.EndedBy != coord.ControlHandedBack {
		t.Errorf("a hand-back nobody carried out, whose own end landed with its answer lost, answered %d %v and "+
			"left %+v, want 200 unknown and the tenure handed back", status, body, tenure.Current)
	}
}

// A HAND-BACK THE SEAT'S HOLDER DOES NOT CARRY OUT ENDS NOTHING HERE. A holder
// that cannot carry it out yet (its lease unread, a hand-back of the job in
// flight) or of another build is 503 at the holder's pace; one that finds the
// request invalid, which this build never sends, is 500; and neither ends the
// tenure. One whose job's control found the tenure ended otherwise is 409
// naming that end as the store holds it. Where nobody carried it out and this
// node's own write is not answered, nor landed, it is 503, and the tenure is
// as it was.
//
// Mutations, each red: end the tenure here on `unavailable`; answer
// control_not_held with no end named; answer a write the store did not
// answer 200.
func TestAHandBackTheSeatsHolderDoesNotCarryOutEndsNothingHere(t *testing.T) {
	t.Parallel()
	s := newSurface(t, &watches{})
	pace := strconv.Itoa(httpjson.RetrySeconds(coord.HolderRetryCeiling))
	for _, c := range []struct {
		name   string
		answer func(context.Context, *holder, control.Input) control.InputHeard
		status int
		after  string
	}{
		{"a holder that cannot carry it out yet", saying(control.InputUnavailable),
			http.StatusServiceUnavailable, pace},
		{"a holder of another build", saying(control.InputUndeclared), http.StatusServiceUnavailable, pace},
		{"a holder that finds the request invalid", saying(control.InputInvalid),
			http.StatusInternalServerError, ""},
	} {
		turn, launch, take, epoch := s.taken(t)
		s.holder.answering(c.answer)
		status, header, body := s.handBack(t, ana, turn, launch, take, epoch, browser.HandBackDone, "Done.")
		if tenure, _ := s.tenure(t, launch); status != c.status || header.Get("Retry-After") != c.after ||
			tenure.Current == nil || tenure.Current.Ended() {
			t.Errorf("%s: answered %d %v, Retry-After %q, and left %+v; want %d, Retry-After %q, the tenure live",
				c.name, status, body, header.Get("Retry-After"), tenure.Current, c.status, c.after)
		}
	}
	turn, launch, take, epoch := s.taken(t)
	s.holder.answering(endingFirst(coord.ControlJobEnded))
	status, _, body := s.handBack(t, ana, turn, launch, take, epoch, browser.HandBackDone, "Done.")
	if status != http.StatusConflict || body["error"] != "control_not_held" || body["ended_by"] != "job_ended" {
		t.Errorf("a hand-back whose tenure the job's end ended answered %d %v, want 409 control_not_held naming "+
			"job_ended", status, body)
	}
	turn, launch, take, epoch = s.taken(t)
	s.holder.answering(silent)
	s.controls.failing("end", down)
	status, header, _ := s.handBack(t, ana, turn, launch, take, epoch, browser.HandBackDone, "Done.")
	s.controls.failing("end", answered)
	if tenure, _ := s.tenure(t, launch); status != http.StatusServiceUnavailable ||
		header.Get("Retry-After") == "" || tenure.Current == nil || tenure.Current.Ended() {
		t.Errorf("a hand-back nobody carried out, whose own end the store did not answer, answered %d and left "+
			"%+v, want 503 naming a wait and the tenure live", status, tenure.Current)
	}
	for _, g := range s.audit.gestured() {
		if g.Phase != "taken" {
			t.Errorf("a hand-back that ended nothing, or that the holder ended otherwise, recorded %+v", g)
		}
	}
}

// A HAND-BACK'S NOTE CROSSES AS THE PERSON WROTE IT, BOUNDED: every control
// character but the line feed is stripped before it is counted and before the
// seat's holder is asked, a carriage return included, so a note of
// browser.MaxNoteChars characters once stripped is carried, and one a
// character past it is 400, nobody asked.
//
// Mutations, each red: count the note before stripping it; send it unstripped.
func TestAHandBacksNoteCrossesAsThePersonWroteItBounded(t *testing.T) {
	t.Parallel()
	s := newSurface(t, &watches{})
	longest := strings.Repeat("ab\n", browser.MaxNoteChars/3) + strings.Repeat("c", browser.MaxNoteChars%3)
	turn, launch, take, epoch := s.taken(t)
	written := strings.ReplaceAll(longest, "\n", "\r\n") + "\x00\u0085"
	status, _, body := s.handBack(t, ana, turn, launch, take, epoch, browser.HandBackCouldnt, written)
	if q := s.holder.questions(); status != http.StatusOK || len(q) != 1 || q[0].HandBack.Note != longest ||
		q[0].HandBack.Result != browser.HandBackCouldnt {
		t.Errorf("a note of %d characters once stripped answered %d %v and asked %+v, want 200 and the note "+
			"stripped", browser.MaxNoteChars, status, body, q)
	}
	turn, launch, take, epoch = s.taken(t)
	status, _, body = s.handBack(t, ana, turn, launch, take, epoch, browser.HandBackDone, longest+"d")
	if detail, _ := body["detail"].(string); status != http.StatusBadRequest || body["error"] != "invalid_body" ||
		!strings.Contains(detail, strconv.Itoa(browser.MaxNoteChars)) || len(s.holder.questions()) != 1 {
		t.Errorf("a note a character past its bound answered %d %v, want 400 invalid_body naming %d, nobody "+
			"asked", status, body, browser.MaxNoteChars)
	}
	if tenure, _ := s.tenure(t, launch); tenure.Current == nil || tenure.Current.Ended() {
		t.Errorf("a refused hand-back left %+v, want the tenure live", tenure.Current)
	}
}

// A HAND-BACK'S BODY TAKES ITS LONGEST NOTE HOWEVER JSON ESCAPES IT: a note of
// browser.MaxNoteChars characters past the Basic Multilingual Plane, each
// escaped as a surrogate pair of twelve bytes, as Python's json.dumps writes
// it by default, is carried whole; a body padded to MaxHandBackBodyBytes is
// read, and one a byte past it is 413 body_too_large, nobody asked.
//
// Mutations, each red: bound the body at 4 KiB; read it a byte short of its
// bound; read it a byte past.
func TestAHandBacksBodyTakesItsLongestNoteHoweverJSONEscapesIt(t *testing.T) {
	t.Parallel()
	s := newSurface(t, &watches{})
	// U+1F600 as JSON escapes it, written out: never the character itself,
	// which a body would carry as four bytes of UTF-8.
	const escapedChar = `\ud83d\ude00`
	escaped := func(launch, take uuid.UUID, epoch int64, size int) []byte {
		body := fmt.Sprintf(`{"launch_id":%q,"take":%q,"epoch":%d,"result":"couldnt","note":"%s"}`, launch, take,
			epoch, strings.Repeat(escapedChar, browser.MaxNoteChars))
		return []byte(strings.Repeat(" ", max(0, size-len(body))) + body)
	}
	for _, c := range []struct {
		name   string
		size   int
		status int
	}{
		{"the note alone", 0, http.StatusOK},
		{"padded to the bound", browserapi.MaxHandBackBodyBytes, http.StatusOK},
		{"a byte past the bound", browserapi.MaxHandBackBodyBytes + 1, http.StatusRequestEntityTooLarge},
	} {
		turn, launch, take, epoch := s.taken(t)
		asked := len(s.holder.questions())
		raw := escaped(launch, take, epoch, c.size)
		status, _, body := s.answerAt(t, ana, http.MethodPost, turn.String(), "control/hand-back",
			sent{contentType: "application/json", body: raw})
		q := s.holder.questions()[asked:]
		if c.status == http.StatusOK && (status != c.status || len(q) != 1 ||
			q[0].HandBack.Note != strings.Repeat("\U0001F600", browser.MaxNoteChars)) {
			t.Errorf("%s, %d bytes: answered %d %v and asked %d times, want %d and the note whole", c.name,
				len(raw), status, body, len(q), c.status)
		}
		if c.status != http.StatusOK && (status != c.status || body["error"] != "body_too_large" || len(q) != 0) {
			t.Errorf("%s, %d bytes: answered %d %v and asked %d times, want %d body_too_large and nobody asked",
				c.name, len(raw), status, body, len(q), c.status)
		}
	}
}

// A HAND-BACK IS SEEN THROUGH WHEN ITS CALLER LEAVES MID-ASK: the seat's
// holder carries it out whether or not anybody waits for the answer, so the
// node serving the person hears what it did, records `handed_back` and then
// tells its views, though the caller left before the holder answered.
//
// Mutations, each red: ask under the request's own context, and the end the
// holder writes once the caller has gone is never recorded nor told; tell the
// views nothing of the end the holder carried out.
func TestAHandBackIsSeenThroughWhenItsCallerLeavesMidAsk(t *testing.T) {
	t.Parallel()
	s := newSurface(t, &watches{})
	turn, launch, take, epoch := s.taken(t)
	asked, proceed, landing, wrote := make(chan struct{}), make(chan struct{}), make(chan struct{}),
		make(chan struct{})
	s.holder.answering(func(ctx context.Context, h *holder, in control.Input) control.InputHeard {
		close(asked)
		<-proceed
		if ctx.Err() != nil {
			// THE ASKER GAVE UP: the holder carries it out all the same, its
			// write landing once the route has answered nobody.
			go func() {
				defer close(wrote)
				<-landing
				carriesOut(context.WithoutCancel(ctx), h, in)
			}()
			return control.InputHeard{}
		}
		defer close(wrote)
		return carriesOut(ctx, h, in)
	})
	ctx, leave := context.WithCancel(t.Context())
	go func() {
		select {
		case <-asked:
			leave()
			close(proceed)
		case <-ctx.Done():
		}
	}()
	s.answerIn(ctx, t, ana, http.MethodPost, turn.String(), "control/hand-back", map[string]any{"launch_id": launch,
		"take": take, "epoch": epoch, "result": browser.HandBackDone, "note": "Done."})
	leave()
	select {
	case <-asked:
	default:
		t.Fatal("the hand-back never asked the seat's holder")
	}
	close(landing)
	<-wrote
	var handed []*types.ExecutorBrowserControlled
	for _, g := range s.audit.gestured() {
		if g.Phase == types.ControlPhaseHandedBack {
			handed = append(handed, g)
		}
	}
	if tenure, _ := s.tenure(t, launch); tenure.Current == nil || tenure.Current.EndedBy != coord.ControlHandedBack ||
		len(handed) != 1 || handed[0].Result != browser.HandBackDone || !handed[0].Noted {
		t.Errorf("a hand-back whose caller left mid-ask left %+v and recorded %+v, want it handed back and "+
			"recorded so once, saying done and noted", tenure.Current, handed)
	}
	// THE TAKE, THEN THE HAND-BACK, each told once its record was published.
	told := s.views.toldSince(0)
	if len(told) != 2 || told[1].launch != launch || told[1].published != s.audit.published() {
		t.Fatalf("the views were told %+v, want the take and then the hand-back, after its record", told)
	}
	if tenure, ok := told[1].held.Of(epoch); !ok || tenure.EndedBy != coord.ControlHandedBack {
		t.Errorf("the views were told of the hand-back with the store holding %+v, want epoch %d handed back",
			told[1].held, epoch)
	}
}

// A PERSON'S READ RIGHT AFTER HER HAND-BACK SHOWS THE BROWSER FREE, never her
// old tenure, though a node's reads share one ask for ten seconds, and offers
// it to her again (may_control), as executor_browser answers her: handed back
// by the seat's holder, or by this node where nobody was heard carrying it
// out, a read made meanwhile included, while the hand-back's record was
// published and before the holder's hub heard of the write.
//
// Mutations, each red: tell the views nothing of a hand-back its holder
// carried out, or of one this node ended; tell them before the record; have
// Offering hand the question's reader back unwrapped.
func TestAPersonsReadRightAfterHerHandBackShowsTheBrowserFree(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name      string
		answer    func(context.Context, *holder, control.Input) control.InputHeard
		said      browserapi.NoteDelivery
		meanwhile bool
	}{
		{"carried out by the seat's holder", nil, browserapi.NoteDelivered, false},
		{"carried out by the seat's holder, read meanwhile", nil, browserapi.NoteDelivered, true},
		{"ended here, nobody heard carrying it out", silent, browserapi.NoteUndelivered, false},
		{"ended here, nobody heard carrying it out, read meanwhile", silent, browserapi.NoteUndelivered, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				f := gestureFleet(t)
				take := takenAndHeard(t, f)
				if got := readControl(t, f.reader, f.run); !heldBy(got, 1) {
					t.Fatalf("her read before her hand-back shows %+v, want her tenure at epoch 1", got)
				}
				f.s.holder.answering(c.answer)
				if c.meanwhile {
					f.s.audit.whileRecording(func() {
						if got := readControl(t, f.reader, f.run); !heldBy(got, 1) {
							t.Errorf("a read made while her hand-back was recorded shows %+v; the case wants "+
								"B's hub not yet told of its write", got)
						}
						f.control.hear(t)
					})
				}
				status, _, body := f.s.handBack(t, ana, f.turn, launch, take, 1, browser.HandBackDone, "Done.")
				if status != http.StatusOK || body["note"] != string(c.said) {
					t.Fatalf("her hand-back answered %d %v, want 200 %s", status, body, c.said)
				}
				f.control.hear(t)
				if got, may := f.readAsked(t); got == nil || got.Phase != control.PhaseFree || !may {
					t.Errorf("her read right after her hand-back's 200 shows %+v, offered %v; want the browser free "+
						"and offered to her", got, may)
				}
			})
		})
	}
}

// readAsked is ana's read of the run's browser on node A as executor_browser
// answers it: the question asked through the surface's wrapper of A's real
// reader ([browserapi.Service.Offering]), as the app registers it, so its
// may_control is told from her take's admission. It answers the control shown
// her and whether she is offered the browser.
func (f *twoNodes) readAsked(t *testing.T) (*screen.StatusControl, bool) {
	t.Helper()
	r := queries.NewRegistry()
	queries.Register(r, queries.Sources{FleetTime: fleettime.New(nil, nil), ExecutorBrowser: f.s.svc.Offering(f.reader),
		Audience: sandboxtest.Audiences{}, Sandbox: f.s.runs, Chart: f.s.chart})
	answer, err := r.Answer(iam.WithPrincipal(t.Context(), f.s.resolved(t, ana)), "executor_browser",
		map[string]any{"turn_id": f.run.TurnID, "launch_id": launch.String()})
	if err != nil {
		t.Fatalf("ana's read was refused: %v", err)
	}
	raw, err := json.Marshal(answer)
	if err != nil {
		t.Fatal(err)
	}
	var st struct {
		Outcome    screen.ViewOutcome    `json:"outcome"`
		Control    *screen.StatusControl `json:"control"`
		MayControl *bool                 `json:"may_control"`
	}
	if err := json.Unmarshal(raw, &st); err != nil || st.Outcome != screen.OutcomeReady || st.MayControl == nil {
		t.Fatalf("ana's read was answered %s (%v); want ready, telling may_control", raw, err)
	}
	return st.Control, *st.MayControl
}
