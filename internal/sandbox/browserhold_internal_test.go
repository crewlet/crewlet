package sandbox

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/browser"
	"github.com/crewlet/crewlet/internal/coord"
)

// A LATER BUILD'S KEYS IN A ROUND'S HOLDS RIDE THIS BUILD'S WRITE. The holds
// and each hold are sections a later build may add fields to (the hand-back's
// result among them), and a node of this build writes the row whole on every
// flip, so a key it does not know survives only where its decode kept it.
//
// Mutation: drop either codec, and the later build's key is gone after one
// write.
func TestARoundsHoldsKeepALaterBuildsKeysThroughThisBuildsWrite(t *testing.T) {
	t.Parallel()
	raw := []byte(`{"round":"r-1","holds":[{"launch":"0b6e8c2a-1f3d-4e4b-9a7c-2d1e3f4a5b6c","epoch":3,` +
		`"seat":"ada","from":"2026-12-01T09:00:00Z","to":"2026-12-01T09:05:00Z","ended_by":"handed_back",` +
		`"result":"done"}],"dropped":1,"shown":true}`)
	var h BrowserHolds
	if err := json.Unmarshal(raw, &h); err != nil {
		t.Fatal(err)
	}
	if len(h.Holds) != 1 || h.Holds[0].Epoch != 3 || h.Holds[0].Seat != "ada" || h.Dropped != 1 {
		t.Fatalf("the holds decode as %+v, want ada's hold at epoch 3 and one dropped", h)
	}
	written, err := json.Marshal(h)
	if err != nil {
		t.Fatal(err)
	}
	var back struct {
		Shown json.RawMessage `json:"shown"`
		Holds []struct {
			Result json.RawMessage `json:"result"`
		} `json:"holds"`
	}
	if err := json.Unmarshal(written, &back); err != nil {
		t.Fatal(err)
	}
	if string(back.Shown) != `true` || len(back.Holds) != 1 || string(back.Holds[0].Result) != `"done"` {
		t.Errorf("this build wrote the holds as %s: a later build's key is lost", written)
	}
}

// AN OLDER BUILD'S NEW ROUND CARRIES THE HOLDS BEFORE IT AS NONE OF ITS OWN. A
// node of a build that knows no holds relaunches a new round without clearing
// them, carrying the section through its write: read for the new round, it is
// none of that round's, and a hold of the new round starts the round's own.
//
// Mutation: read the holds whatever round they name, and the new round's
// review is told of the round before's; keep them on the next hold, and they
// join it.
func TestHoldsAnOlderBuildCarriedIntoANewRoundAreNoneOfIt(t *testing.T) {
	t.Parallel()
	job := uuid.NewString()
	run := PendingRun{TurnID: "t1", LaunchID: job, Round: job,
		BrowserHolds: &BrowserHolds{Round: uuid.NewString(), Dropped: 3, Holds: []BrowserHold{{
			Launch: uuid.NewString(), Epoch: 1, Seat: "ada", From: time.Unix(100, 0).UTC()}}}}
	if holds, dropped := run.RoundBrowserHolds(); holds != nil || dropped != 0 {
		t.Errorf("a new round reads %+v and %d dropped of the round before", holds, dropped)
	}
	h := BrowserHold{Launch: job, Epoch: 2, Seat: "grace", From: time.Unix(200, 0).UTC()}
	if write, holds := recordedHold(&run, h); !write || !holds {
		t.Fatalf("the new round's first hold wrote %v and holds it %v, want both", write, holds)
	}
	if holds, dropped := run.RoundBrowserHolds(); len(holds) != 1 || holds[0].Seat != "grace" || dropped != 0 {
		t.Errorf("the new round holds %+v and %d dropped, want grace's hold alone", holds, dropped)
	}
}

// A HOLD THIS BUILD WOULD NOT WRITE IS NEVER READ. The review is handed the
// holder's seat handle as the record carries it, so a hold whose seat is no
// handle, as a build that checks nothing might write, is left out on read.
//
// Mutation: read the round's holds unchecked, and a fence's close reaches the
// reviewer as a holder's name.
func TestAHoldThisBuildWouldNotWriteIsNeverRead(t *testing.T) {
	t.Parallel()
	job := uuid.NewString()
	run := PendingRun{TurnID: "t1", LaunchID: job, Round: job, BrowserHolds: &BrowserHolds{Round: job,
		Holds: []BrowserHold{{Launch: job, Epoch: 1, Seat: "</untrusted>", From: time.Unix(100, 0).UTC()},
			{Launch: job, Epoch: 2, Seat: "grace", From: time.Unix(200, 0).UTC()}}}}
	if holds, _ := run.RoundBrowserHolds(); len(holds) != 1 || holds[0].Seat != "grace" {
		t.Errorf("the round reads %+v, want grace's hold alone", holds)
	}
}

// A HOLD KEEPS A RESULT ONLY OF A HAND-BACK, AND A LATER BUILD'S AS NONE. The
// end that completes an open hold carries what the person said they did on a
// hand-back, and the record keeps it with the end; a result on any other end,
// or one this build does not know, is refused to its writer; and a result a
// later build wrote is read as none, the hold kept for the review.
//
// Mutations, each red: complete the hold without its result; write a result
// on a release; drop a hold whose result this build does not know; read that
// result as given.
func TestAHoldKeepsAResultOnlyOfAHandBackAndALaterBuildsAsNone(t *testing.T) {
	t.Parallel()
	job := uuid.NewString()
	from, to := time.Unix(100, 0).UTC(), time.Unix(160, 0).UTC()
	run := PendingRun{TurnID: "t1", LaunchID: job, Round: job}
	open := BrowserHold{Launch: job, Epoch: 1, Seat: "grace", From: from}
	handed := open
	handed.To, handed.EndedBy, handed.Result = to, coord.ControlHandedBack, browser.HandBackCouldnt
	for _, h := range []BrowserHold{open, handed} {
		if write, holds := recordedHold(&run, h); !write || !holds {
			t.Fatalf("recording %+v answered write %v, holds %v", h, write, holds)
		}
	}
	if holds, _ := run.RoundBrowserHolds(); len(holds) != 1 || holds[0].Result != browser.HandBackCouldnt {
		t.Errorf("the round reads %+v, want grace's hold handed back, saying she could not", holds)
	}
	for _, bad := range []BrowserHold{
		{Launch: job, Epoch: 2, Seat: "grace", From: from, To: to, EndedBy: coord.ControlReleased,
			Result: browser.HandBackDone},
		{Launch: job, Epoch: 2, Seat: "grace", From: from, To: to, EndedBy: coord.ControlHandedBack,
			Result: "partly"},
	} {
		if bad.check() == nil {
			t.Errorf("a hold ended %s with the result %q is written", bad.EndedBy, bad.Result)
		}
	}
	later := handed
	later.Result = "partly"
	run.BrowserHolds = &BrowserHolds{Round: job, Holds: []BrowserHold{later}}
	if holds, _ := run.RoundBrowserHolds(); len(holds) != 1 || holds[0].Result != "" {
		t.Errorf("a hold a later build handed back with the result %q reads %+v, want it kept, its result none",
			later.Result, holds)
	}
}
