package executorkeep

import (
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/redact"
	"github.com/crewlet/crewlet/internal/textcut"
)

// AN ENDING'S PROSE IS CUT TO ITS BOUND, MARKED, AND NEVER INSIDE A RUNE: a
// reviewer's account past its cap is recorded rather than refusing the turn's
// end, and the cut is visible to the turn that reads it.
//
// Mutation: cut with textcut.Bytes, which marks nothing, and the reader takes
// a severed account for the whole of it.
func TestAnEndingsProseIsCutToItsBoundAndMarked(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("é", CompletedWorkMaxBytes)
	fitted := Ending{Outcome: OutcomeCompleted, CompletedWork: long}.Fit()
	if len(fitted.CompletedWork) > CompletedWorkMaxBytes {
		t.Fatalf("the fitted account is %d bytes past its %d-byte cap",
			len(fitted.CompletedWork), CompletedWorkMaxBytes)
	}
	if !strings.HasSuffix(fitted.CompletedWork, "…") {
		t.Error("a cut account carries no marker")
	}
	if err := (Ending{Outcome: OutcomeCompleted,
		Decision: strings.Repeat("d", WordMaxBytes+1)}).Validate(); err == nil {
		t.Error("an engine word past its bound was accepted rather than refused")
	}
	if e := (Ending{Outcome: OutcomeCompleted, KeptOn: strings.Repeat("n", NodeIDMaxBytes+1)}); e.Validate() == nil ||
		e.Within() {
		t.Error("a keeping node past its bound was accepted rather than refused")
	}
	if e := (Ending{Outcome: OutcomeCompleted, HandedTo: strings.Repeat("t", TurnIDMaxBytes+1)}); e.Validate() == nil ||
		e.Within() {
		t.Error("a taker's turn id past its bound was accepted rather than refused")
	}
	if err := (Ending{Outcome: "abandoned"}).Validate(); err == nil {
		t.Error("an outcome this build does not know was accepted")
	}
	if err := (Ending{Outcome: OutcomeCompleted, Unkept: &Unkept{Loss: LossStoreRefused, Reason: "refused"}}).Validate(); err == nil {
		t.Error("an unkept capture placed nowhere was accepted")
	}
	cut := Ending{Outcome: OutcomeCompleted,
		Unkept: &Unkept{Loss: LossStoreRefused, LaunchSeq: 1, CaptureSeq: 1, Reason: long}}.Fit()
	if len(cut.Unkept.Reason) > UnkeptReasonMaxBytes || !cut.Within() {
		t.Errorf("the unkept capture's reason is %d bytes past its %d-byte cap",
			len(cut.Unkept.Reason), UnkeptReasonMaxBytes)
	}
}

// githubToken is a credential's shape the redaction knows: its body is the
// rule's thirty-six characters, so any part of it is no token it recognises.
const githubToken = "ghp_Q7wErTy9UiOp3AsDfGh5JkLzXcVbNm1PqRsT"

// A RECORD'S WORDS ARE REDACTED BEFORE THEY ARE CUT. A credential its bound
// runs across is a marker before the cut is made, never a head of itself no
// later redaction recognises — in an ask's excerpt and in every prose field
// of an ending alike — and a cut that would split the marker is made where the
// marker begins, so no marker is kept in part either. Words inside the bound
// are kept redacted, whole.
//
// Mutation: cut a record's words before redacting them, or cut through a
// marker, and a check goes red.
func TestARecordsWordsAreRedactedBeforeTheyAreCut(t *testing.T) {
	t.Parallel()
	// THE TOKEN BEGINS SIXTEEN BYTES BEFORE THE BOUND: cut first, its first
	// sixteen characters were kept, and no rule reads them as a token.
	across := func(bound int) string {
		return strings.Repeat("a", bound-16) + githubToken + " and more after it"
	}
	if got := Excerpt("push with "+githubToken, 1<<10); got != "push with [REDACTED:github-token]" {
		t.Errorf("words inside the bound are kept as %q, want them redacted, whole", got)
	}
	ask := Excerpt(across(1<<10), 1<<10)
	if len(ask) > 1<<10 || !strings.HasSuffix(ask, strings.Repeat("a", 8)+"…") ||
		strings.Contains(ask, "ghp_") || strings.Contains(ask, "[REDACTED") {
		t.Errorf("an excerpt whose bound runs across a token keeps %q, want it cut where the token's "+
			"marker begins: no head of the token, no piece of its marker", ask[max(len(ask)-40, 0):])
	}
	fitted := Ending{Outcome: OutcomeCompleted, CompletedWork: across(CompletedWorkMaxBytes),
		BlockedOn: across(BlockedOnMaxBytes), StopReason: across(StopReasonMaxBytes),
		Failure: across(FailureMaxBytes),
		Unkept:  &Unkept{Loss: LossStoreRefused, LaunchSeq: 1, CaptureSeq: 1, Reason: across(UnkeptReasonMaxBytes)}}.Fit()
	for field, prose := range map[string]string{
		"completed_work": fitted.CompletedWork, "blocked_on": fitted.BlockedOn,
		"stop_reason": fitted.StopReason, "failure": fitted.Failure, "unkept reason": fitted.Unkept.Reason,
	} {
		if strings.Contains(prose, "ghp_") || strings.Contains(prose, "Q7w") {
			t.Errorf("the ending's %s keeps the head of a token its bound ran across: %q", field,
				prose[max(len(prose)-40, 0):])
		}
	}
	if !fitted.Within() {
		t.Error("the fitted ending is not within its bounds")
	}
}

// An ending's spent sessions are refused past their bounds, never cut: a shortened id
// names another session, and one naming no loss is no retirement the next turn can say.
// Mutation: drop the count, size, empty or loss check from spentWithin and a case goes red.
func TestAnEndingsSpentSessionsAreBounded(t *testing.T) {
	t.Parallel()
	spent := func(session string) SpentSession { return SpentSession{Session: session, Loss: LossContextExhausted} }
	for name, tc := range map[string]struct {
		sessions []SpentSession
		ok       bool
	}{
		"none":                    {ok: true},
		"at the most":             {sessions: slices.Repeat([]SpentSession{spent("s-1")}, SpentMaxSessions), ok: true},
		"one past":                {sessions: slices.Repeat([]SpentSession{spent("s-1")}, SpentMaxSessions+1)},
		"an empty id":             {sessions: []SpentSession{spent("")}},
		"an id at its bound":      {sessions: []SpentSession{spent(strings.Repeat("s", SessionIDMaxBytes))}, ok: true},
		"an id past its bound":    {sessions: []SpentSession{spent(strings.Repeat("s", SessionIDMaxBytes+1))}},
		"an id that is not UTF-8": {sessions: []SpentSession{spent("s-\xff")}},
		"no loss":                 {sessions: []SpentSession{{Session: "s-1"}}},
		"a newer build's loss":    {sessions: []SpentSession{{Session: "s-1", Loss: "a_newer_loss"}}, ok: true},
		"a loss past its bound": {sessions: []SpentSession{{Session: "s-1",
			Loss: Loss(strings.Repeat("l", WordMaxBytes+1))}}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := Ending{Outcome: OutcomeFailed, SpentSessions: tc.sessions}
			if err := e.Validate(); (err == nil) != tc.ok {
				t.Errorf("Validate = %v, want ok %v", err, tc.ok)
			}
			if e.Within() != tc.ok {
				t.Errorf("Within = %v, want %v", e.Within(), tc.ok)
			}
			if got := e.Fit().SpentSessions; !slices.Equal(got, tc.sessions) {
				t.Errorf("Fit changed the sessions to %q: a shortened id names another session", got)
			}
		})
	}
}

// AN ENDING'S FURTHER SURFACES ARE REFUSED PAST THEIR BOUNDS, NEVER CUT: a
// surface dropped is a party the next turn is never told was waiting.
// Mutation: drop the count, empty, size, escaping or UTF-8 check from
// checkWord, plainWord or surfacesWithin and a case goes red.
func TestAnEndingsFurtherSurfacesAreBounded(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		surfaces []string
		ok       bool
		// within is what Within says, which holds sizes alone, as it does
		// DeliveredTo's: the write's Validate is what refuses bad UTF-8.
		within bool
	}{
		"none":                        {ok: true, within: true},
		"at the most":                 {surfaces: slices.Repeat([]string{"jira"}, DeliveredMaxSurfaces-1), ok: true, within: true},
		"one past":                    {surfaces: slices.Repeat([]string{"jira"}, DeliveredMaxSurfaces)},
		"an empty surface":            {surfaces: []string{""}},
		"a surface at its bound":      {surfaces: []string{strings.Repeat("s", WordMaxBytes)}, ok: true, within: true},
		"a surface past its bound":    {surfaces: []string{strings.Repeat("s", WordMaxBytes+1)}},
		"a surface that is not UTF-8": {surfaces: []string{"jira-\xff"}, within: true},
		// A BYTE JSON ESCAPES costs the record six: refused at the write and
		// out of bounds at the applier, which sizes the record by them.
		"a surface JSON escapes":      {surfaces: []string{"<jira>"}},
		"a surface holding a quote":   {surfaces: []string{`ji"ra`}},
		"a surface holding a control": {surfaces: []string{"ji\tra"}},
		"a surface holding U+2028":    {surfaces: []string{"ji\u2028ra"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := Ending{Outcome: OutcomeCompleted, DeliveredTo: "slack", DeliveredAlso: tc.surfaces}
			err := e.Validate()
			if (err == nil) != tc.ok {
				t.Errorf("Validate = %v, want ok %v", err, tc.ok)
			}
			if err != nil && len(tc.surfaces) == 1 && !strings.Contains(err.Error(), "delivered_also") {
				t.Errorf("Validate = %v, want it to name delivered_also", err)
			}
			if e.Within() != tc.within {
				t.Errorf("Within = %v, want %v", e.Within(), tc.within)
			}
			if got := e.Fit().DeliveredAlso; !slices.Equal(got, tc.surfaces) {
				t.Errorf("Fit changed the surfaces to %q: a surface cut names another", got)
			}
		})
	}
}

// THE SURFACE A REPLY WENT TO IS HELD TO THE FURTHER SURFACES' RULE, so the two
// cannot drift: a word of 1 to WordMaxBytes bytes of UTF-8 that JSON writes as
// itself, or none where nobody waited. Refused at the write naming the field,
// out of bounds at the applier but for UTF-8, which the write alone refuses.
// Mutation: hold DeliveredTo to its size alone, in Validate or surfacesWithin,
// and an escaping case goes red.
func TestAnEndingsDeliveredToIsHeldToTheSurfaceRule(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		surface    string
		ok, within bool
	}{
		"none":                        {ok: true, within: true},
		"a surface":                   {surface: "slack", ok: true, within: true},
		"a surface at its bound":      {surface: strings.Repeat("s", WordMaxBytes), ok: true, within: true},
		"a surface past its bound":    {surface: strings.Repeat("s", WordMaxBytes+1)},
		"a surface that is not UTF-8": {surface: "jira-\xff", within: true},
		"a surface JSON escapes":      {surface: "<jira>"},
		"a surface holding a quote":   {surface: `ji"ra`},
		"a surface holding a control": {surface: "ji\tra"},
		"a surface holding U+2028":    {surface: "ji\u2028ra"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := Ending{Outcome: OutcomeCompleted, DeliveredTo: tc.surface}
			err := e.Validate()
			if (err == nil) != tc.ok {
				t.Errorf("Validate = %v, want ok %v", err, tc.ok)
			}
			if err != nil && !strings.Contains(err.Error(), "delivered_to") {
				t.Errorf("Validate = %v, want it to name delivered_to", err)
			}
			if e.Within() != tc.within {
				t.Errorf("Within = %v, want %v", e.Within(), tc.within)
			}
		})
	}
}

// A SPENT SESSION'S WHY SAYS HOW IT WAS SPENT, never both causes: the log keeps
// the loss, so a reader is told the one that happened.
// Mutation: word SpentWhy without its loss and a case goes red.
func TestASpentSessionsWhySaysHowItWasSpent(t *testing.T) {
	t.Parallel()
	for _, loss := range []Loss{LossContextExhausted, LossRequestRefused, LossResumeRefused, LossResumeUnstarted} {
		why := SpentWhy("s-1", "t-1", loss)
		if !strings.Contains(why, "s-1") || !strings.Contains(why, "t-1") || !strings.Contains(why, loss.Words()) {
			t.Errorf("SpentWhy(%s) = %q, want the session, the turn and %q", loss, why, loss.Words())
		}
		for _, other := range []Loss{LossContextExhausted, LossRequestRefused, LossResumeRefused, LossResumeUnstarted} {
			if other != loss && strings.Contains(why, other.Words()) {
				t.Errorf("SpentWhy(%s) = %q, also saying %q", loss, why, other.Words())
			}
		}
	}
}

// AN ENDING'S LAST WORD IS PLACED FROM THE FIRST CAPTURE, as every capture of
// a turn is: a reader holds the row's place to it, so a last word placed at
// nothing — a zero launch or a zero capture — is no capture's place, and is
// refused by the log's writer and by its applier alike rather than read as one
// older than every row. One at the first capture or any later is kept as it
// is.
//
// Mutation: drop the last word's place check from Validate, or from Within,
// and a case goes red.
func TestAnEndingsLastWordIsPlacedFromTheFirstCapture(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		place *CapturePlace
		ok    bool
	}{
		"none":                 {ok: true},
		"the first capture":    {place: &CapturePlace{LaunchSeq: 1, CaptureSeq: 1}, ok: true},
		"a later one":          {place: &CapturePlace{LaunchSeq: 3, CaptureSeq: 7}, ok: true},
		"no launch":            {place: &CapturePlace{LaunchSeq: 0, CaptureSeq: 1}},
		"no capture":           {place: &CapturePlace{LaunchSeq: 1, CaptureSeq: 0}},
		"before the first one": {place: &CapturePlace{LaunchSeq: -1, CaptureSeq: -1}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := Ending{Outcome: OutcomeFailed, WentOn: true, LastWord: tc.place}
			if err := e.Validate(); (err == nil) != tc.ok {
				t.Errorf("Validate = %v, want ok %v", err, tc.ok)
			}
			if e.Within() != tc.ok {
				t.Errorf("Within = %v, want %v", e.Within(), tc.ok)
			}
			if got := e.Fit().LastWord; (got == nil) != (tc.place == nil) || (got != nil && *got != *tc.place) {
				t.Errorf("Fit moved the last word to %+v, want %+v", got, tc.place)
			}
		})
	}
}

// excerptOfTheWhole is [Excerpt] over the whole text's redaction: the answer
// an excerpt read from an opening must give.
func excerptOfTheWhole(text string, bound int) string {
	shown := redact.Secrets(text)
	if len(shown) <= bound {
		return shown
	}
	kept := textcut.Bytes(shown, bound-len(textcut.Opening("", bound)))
	if begin, _, inside := redact.MarkersAround(shown, len(kept)); inside {
		kept = kept[:begin]
	}
	return textcut.Opening(kept, bound)
}

// AN EXCERPT IS THE WHOLE REDACTED, THEN CUT: read from an opening of the
// redaction, it answers what cutting the whole redaction answers, with a run
// of markers at every cut near the bound, the longest marker the pass writes
// straddling where the cut falls, and past the length up to which the
// redaction reads a text whole (32 MiB). A literal [REDACTED: run in the
// text's own words longer than any marker the pass writes is not one of its
// markers; an excerpt there shows the text's own words and nothing else. The
// run of markers is a password's value in pieces opening a string: only in one
// is a value written apart at its escaped breaks, a marker a piece.
//
// Mutation: read the opening only one byte past the bound, and a marker the
// cut falls in is kept in part.
func TestAnExcerptIsTheWholeRedactedThenCut(t *testing.T) {
	t.Parallel()
	// The DigitalOcean token's marker, [REDACTED:digitalocean-token], is the
	// longest a rule writes, and longer than the token it replaces.
	do := "dop_v1_" + strings.Repeat("0a", 16)
	words := func(n int) string { return strings.Repeat("work went on ", n/13+1)[:n] }
	runs := []string{do, do + " " + githubToken, githubToken + do, `"pwd=` + strings.Repeat(`x\n`, 6) + "\n" + do}
	for _, bound := range []int{64, 1 << 10} {
		for _, run := range runs {
			for at := bound - 3 - 2*len(redact.Secrets(run)); at <= bound+1; at++ {
				text := words(max(at, 0)) + " " + run + " and after it " + words(bound)
				if got, want := Excerpt(text, bound), excerptOfTheWhole(text, bound); got != want {
					t.Errorf("bound %d, %q at byte %d: got %q, want %q", bound, run, at, got, want)
				}
			}
		}
	}
	long := words(FailureMaxBytes-20) + " " + do + " " + words(33<<20)
	if got, want := Excerpt(long, FailureMaxBytes), excerptOfTheWhole(long, FailureMaxBytes); got != want {
		t.Errorf("a %d-byte text: got %q, want %q", len(long), got[max(0, len(got)-80):],
			want[max(0, len(want)-80):])
	}
	const bound = 1 << 10
	literal := words(bound-20) + redact.Marker + strings.Repeat("a", 2*redact.LongestMarker()) + "] after"
	got := Excerpt(literal, bound)
	if len(got) > bound || !strings.HasPrefix(literal, strings.TrimSuffix(got, "…")) {
		t.Errorf("a literal marker run across the cut gave %q, want an opening of the text's own words",
			got[max(0, len(got)-80):])
	}
}

// A LATER PLACE IS A LATER LAUNCH'S, OR A LATER CAPTURE OF THE SAME LAUNCH,
// and a place is never after itself: what tells a summary found by a later box
// read from one the capture it is compared with already holds ([Summary.Place]).
//
// Mutation: compare the capture before the launch, or take an equal place as
// later, and a case goes red.
func TestALaterPlaceIsALaterLaunchsOrALaterCaptureOfIt(t *testing.T) {
	t.Parallel()
	at := func(launch, capture int64) CapturePlace { return CapturePlace{LaunchSeq: launch, CaptureSeq: capture} }
	for name, c := range map[string]struct {
		p, o  CapturePlace
		after bool
	}{
		"a later launch, an earlier capture": {p: at(3, 1), o: at(2, 9), after: true},
		"a later capture of the launch":      {p: at(2, 4), o: at(2, 3), after: true},
		"the same place":                     {p: at(2, 3), o: at(2, 3)},
		"an earlier capture of the launch":   {p: at(2, 3), o: at(2, 4)},
		"an earlier launch, a later capture": {p: at(1, 9), o: at(2, 1)},
	} {
		if got := c.p.After(c.o); got != c.after {
			t.Errorf("%s: (%d, %d) after (%d, %d) is %v, want %v", name, c.p.LaunchSeq, c.p.CaptureSeq,
				c.o.LaunchSeq, c.o.CaptureSeq, got, c.after)
		}
	}
}

// EVERY ENGINE WORD ON AN ENDING WRITES AS ITSELF: the decision and each loss
// and instead are code constants, so one JSON escapes is
// refused by Validate and Within alike, and the end record's bound counts each
// at its bytes (internal/executordomain.MaxRecordBytes).
//
// Mutation: hold wordWithin, or the decision, to size and UTF-8 alone, and a
// case goes red.
func TestEveryEngineWordOnAnEndingWritesAsItself(t *testing.T) {
	t.Parallel()
	place := CapturePlace{LaunchSeq: 1, CaptureSeq: 1}
	for name, with := range map[string]func(e *Ending, word string){
		"decision": func(e *Ending, w string) { e.Decision = w },
		"an unkept capture's loss": func(e *Ending, w string) {
			e.Unkept = &Unkept{Loss: Loss(w), LaunchSeq: place.LaunchSeq, CaptureSeq: place.CaptureSeq}
		},
		"a spent session's loss": func(e *Ending, w string) {
			e.SpentSessions = []SpentSession{{Session: "s-1", Loss: Loss(w)}}
		},
		"a session not continued's loss": func(e *Ending, w string) {
			e.NotContinued = []NotContinued{{Loss: Loss(w), Instead: InsteadFresh}}
		},
		"what the run did instead": func(e *Ending, w string) {
			e.NotContinued = []NotContinued{{Loss: LossBoxLost, Instead: Instead(w)}}
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			plain := Ending{Outcome: OutcomeCompleted}
			with(&plain, "context_exhausted")
			if err := plain.Validate(); err != nil || !plain.Within() {
				t.Errorf("a plain word: Validate = %v, Within = %v, want both to take it", err, plain.Within())
			}
			for _, word := range []string{"<lost>", `lo"st`, "lo\u2028st"} {
				escaped := Ending{Outcome: OutcomeCompleted}
				with(&escaped, word)
				if escaped.Validate() == nil || escaped.Within() {
					t.Errorf("%q: Validate = %v, Within = %v, want both to refuse it", word,
						escaped.Validate(), escaped.Within())
				}
			}
		})
	}
}

// AN ID NO SESSION HAS NEVER COSTS A TURN ITS END: the writer refuses an ending that names
// one, so it is left out first, with what was said of it alone, and an apply takes a
// record that names one, as an older build's does.
//
// Mutation: drop a field from NameableSessions, or its check from Validate, or hold Within
// to it, and this goes red.
func TestAnEndingLeavesOutASessionNoRecordMayName(t *testing.T) {
	t.Parallel()
	const odd = "s<1"
	good := SpentSession{Session: "s-1", Loss: LossContextExhausted}
	summary := wholeSummary()
	summary.Session = odd
	for name, tc := range map[string]struct{ named, want Ending }{
		"a spent session": {Ending{SpentSessions: []SpentSession{{Session: odd, Loss: LossContextExhausted}, good}},
			Ending{SpentSessions: []SpentSession{good}}},
		"one runs did not start in": {Ending{Unstarted: &Unstarted{Session: odd, Times: 1}, SpentSessions: []SpentSession{good}},
			Ending{SpentSessions: []SpentSession{good}}},
		"the summary's": {Ending{Summary: &summary}, Ending{Summary: func() *Summary {
			unnamed := summary
			unnamed.Session = ""
			return &unnamed
		}()}},
	} {
		tc.named.Outcome, tc.want.Outcome = OutcomeFailed, OutcomeFailed
		if tc.named.Validate() == nil || !tc.named.Within() {
			t.Errorf("%s: Validate = %v, Within = %v; want the writer alone to refuse it", name,
				tc.named.Validate(), tc.named.Within())
		}
		got, left := tc.named.NameableSessions()
		if left != 1 || !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s: left out %d of %+v, want %+v", name, left, got, tc.want)
		}
		if err := got.Validate(); err != nil {
			t.Errorf("%s: what is left is refused: %v", name, err)
		}
	}
}

// A COUNT OF RUNS THAT DID NOT START NAMES ITS SESSION AND STAYS IN ITS BOUND,
// zero, which clears it, included.
//
// Mutation: drop a bound from Unstarted.Within, or its check from Validate, and
// a case goes red.
func TestACountOfRunsThatDidNotStartIsHeldToItsBounds(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		count Unstarted
		ok    bool
	}{
		"cleared":       {Unstarted{Session: "s-1"}, true},
		"at its bound":  {Unstarted{Session: "s-1", Times: UnstartedLimit}, true},
		"past it":       {Unstarted{Session: "s-1", Times: UnstartedLimit + 1}, false},
		"below zero":    {Unstarted{Session: "s-1", Times: -1}, false},
		"of no session": {Unstarted{Times: 1}, false},
	} {
		if err := (Ending{Outcome: OutcomeFailed, Unstarted: &tc.count}).Validate(); (err == nil) != tc.ok {
			t.Errorf("%s: Validate = %v, want it taken: %v", name, err, tc.ok)
		}
	}
}
