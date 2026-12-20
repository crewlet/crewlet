package browser_test

import (
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/browser"
	"github.com/crewlet/crewlet/internal/clientsource"
)

// clientList reads one of the dashboard's lists, sorted.
func clientList(t *testing.T, name string) []string {
	t.Helper()
	body, err := clientsource.Literal(clientsource.Tree(t), name)
	if err != nil {
		t.Fatal(err)
	}
	return slices.Sorted(slices.Values(clientsource.Strings(body)))
}

// clientNumber reads one of the dashboard's whole numbers, `_` between its
// digits or not.
func clientNumber(t *testing.T, name string) int64 {
	t.Helper()
	raw, err := clientsource.Scalar(clientsource.Tree(t), name)
	if err != nil {
		t.Fatal(err)
	}
	n, err := strconv.ParseInt(strings.ReplaceAll(raw, "_", ""), 10, 64)
	if err != nil {
		t.Fatalf("contract/browser.ts's %s = %q is not a whole number: %v", name, raw, err)
	}
	return n
}

// sortedStrings is a list of the engine's values as strings, sorted.
func sortedStrings[T ~string](values []T) []string {
	out := make([]string, 0, len(values))
	for _, v := range values {
		out = append(out, string(v))
	}
	return slices.Sorted(slices.Values(out))
}

// THE DASHBOARD KNOWS EVERY REASON, CAUSE AND STATE A SEAT'S BROWSER IS SHOWN
// IN, both ways: the box card words a withheld browser by its reason and cause,
// and a running one by what it is doing, so a value it does not know is drawn
// as nothing a person can act on, and one it names that the engine never sends
// is a word nothing reaches.
//
// Mutation: drop a reason, a cause or `crashed_out` from contract/browser.ts,
// and this names it.
func TestTheDashboardKnowsEveryWithheldReasonCauseAndState(t *testing.T) {
	t.Parallel()
	var causes []browser.EnsureCause
	for _, r := range browser.EnsureReasons() {
		for _, c := range r.Causes() {
			if !slices.Contains(causes, c) {
				causes = append(causes, c)
			}
		}
	}
	for _, c := range []struct {
		name   string
		engine []string
	}{
		{"BROWSER_WITHHELD_REASONS", sortedStrings(browser.EnsureReasons())},
		{"BROWSER_WITHHELD_CAUSES", sortedStrings(causes)},
		{"BROWSER_RUN_STATES", sortedStrings(browser.RunStates())},
	} {
		if client := clientList(t, c.name); !slices.Equal(client, c.engine) {
			t.Errorf("the dashboard's %s are %v and the engine's %v: change contract/browser.ts to the "+
				"engine's set", c.name, client, c.engine)
		}
	}
}

// THE DASHBOARD KNOWS EVERY VERDICT, BUILD AND SANDBOX A LAUNCH RECORDS OF ITS
// BROWSER, both ways: the box card reads an answer only while each of them is
// on its list, so a value it does not know turns the answer into the row's
// word and a reload, and one it names that the engine never records is a
// check nothing reaches. The trace carries a launch's verdict on its span only
// while it is on its list: one it does not know is a launch with no browser.
//
// Mutation: drop `untested` from contract/browser.ts's BROWSER_CHROMIUM_BUILDS,
// or a setting from browser.ChromiumSandboxes, and this names it.
func TestTheDashboardKnowsEveryVerdictBuildAndSandboxOfABrowser(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name   string
		engine []string
	}{
		{"BROWSER_ENSURE_VERDICTS", sortedStrings(browser.EnsureVerdicts())},
		{"BROWSER_CHROMIUM_BUILDS", sortedStrings(browser.ChromiumBuilds())},
		{"BROWSER_CHROMIUM_SANDBOXES", sortedStrings(browser.ChromiumSandboxes())},
	} {
		if client := clientList(t, c.name); !slices.Equal(client, c.engine) {
			t.Errorf("the dashboard's %s are %v and the engine's %v: change contract/browser.ts to the "+
				"engine's set", c.name, client, c.engine)
		}
	}
}

// THE DASHBOARD KNOWS WHETHER A BOX'S SUPERVISOR ANSWERS, both ways: a ready
// browser whose relay checks in with no supervisor answering it is still ready,
// and the box card says the supervisor is absent rather than "Ready" alone.
//
// Mutation: drop `absent` from contract/browser.ts's
// BROWSER_SUPERVISOR_PRESENCES, and this names it.
func TestTheDashboardKnowsEveryPresenceOfABoxsSupervisor(t *testing.T) {
	t.Parallel()
	client, engine := clientList(t, "BROWSER_SUPERVISOR_PRESENCES"), sortedStrings(browser.SupervisorPresences())
	if !slices.Equal(client, engine) {
		t.Errorf("the dashboard knows the supervisor %v and the engine reports it %v: change "+
			"contract/browser.ts's BROWSER_SUPERVISOR_PRESENCES to the engine's set", client, engine)
	}
}

// THE DASHBOARD KNOWS EVERY TYPE OF DIALOG A PAGE OPENS, both ways: a view
// holding a dialog of a type it does not know is refused whole, so a panel
// keeps its last view while a page waits on that dialog, and a type it names
// that a box never reports is an answer nothing reaches.
//
// Mutation: drop `beforeunload` from contract/browser.ts's
// BROWSER_DIALOG_TYPES, or add a type to browser.DialogTypes, and this names
// it.
func TestTheDashboardKnowsEveryTypeOfDialogAPageOpens(t *testing.T) {
	t.Parallel()
	client, engine := clientList(t, "BROWSER_DIALOG_TYPES"), sortedStrings(browser.DialogTypes())
	if !slices.Equal(client, engine) {
		t.Errorf("the dashboard knows the dialogs %v and a page opens %v: change contract/browser.ts's "+
			"BROWSER_DIALOG_TYPES to the engine's set", client, engine)
	}
}

// THE DASHBOARD HANDS A BROWSER BACK AS THE ENGINE READS IT: a hand-back
// whose result the engine does not know, or whose note runs past its bound,
// is refused whole, so a copy naming a result the engine lacks, or bounding a
// note above its, sends a hand-back that cannot land, and one below it keeps
// a person from saying what the engine would take.
//
// Mutation: drop `couldnt` from contract/browser.ts's
// BROWSER_HAND_BACK_RESULTS, or put 4_000 in BROWSER_NOTE_MAX_CHARS, and this
// names it.
func TestTheDashboardHandsABrowserBackAsTheEngineReadsIt(t *testing.T) {
	t.Parallel()
	client, engine := clientList(t, "BROWSER_HAND_BACK_RESULTS"), sortedStrings(browser.HandBackResults())
	if !slices.Equal(client, engine) {
		t.Errorf("the dashboard hands a browser back saying %v and the engine reads %v: change "+
			"contract/browser.ts's BROWSER_HAND_BACK_RESULTS to the engine's set", client, engine)
	}
	if client := clientNumber(t, "BROWSER_NOTE_MAX_CHARS"); client != browser.MaxNoteChars {
		t.Errorf("contract/browser.ts's BROWSER_NOTE_MAX_CHARS is %d and the engine's bound %d: change it "+
			"to the engine's", client, browser.MaxNoteChars)
	}
}

// THE DASHBOARD BOUNDS A FRAME AT THE BOX'S VIEWPORT AND BYTES: its stream's
// reader fails a frame past them, so a copy below the box wire's would refuse
// a frame the box sends whole, and one above would hold one the hub never
// relays.
//
// Mutation: put 262_144 in contract/browser.ts's BROWSER_MAX_FRAME_BYTES, or
// 1_920 in BROWSER_FRAME_MAX_WIDTH, and this names it.
func TestTheDashboardBoundsAFrameAtTheBoxsViewportAndBytes(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name   string
		engine int64
	}{
		{"BROWSER_MAX_FRAME_BYTES", browser.MaxFrameBytes},
		{"BROWSER_FRAME_MAX_WIDTH", browser.MaxFrameWidth},
		{"BROWSER_FRAME_MAX_HEIGHT", browser.MaxFrameHeight},
	} {
		if client := clientNumber(t, c.name); client != c.engine {
			t.Errorf("contract/browser.ts's %s is %d and the box wire's %d: change it to the engine's", c.name,
				client, c.engine)
		}
	}
}

// THE DASHBOARD MAPS A POINT WITHIN THE ENGINE'S BOUND ON ONE: a batch holding
// a point past it is refused whole, the person's other events with it, so the
// panel maps no point past its copy. A copy above the engine's would send
// points that sink their batch, and one below would drop points the box acts
// on, on a page zoomed out.
//
// Mutation: put 4_096 in contract/browser.ts's BROWSER_MAX_DEVICE_SIZE, and
// this names it.
func TestTheDashboardMapsAPointWithinTheEnginesBound(t *testing.T) {
	t.Parallel()
	if client := clientNumber(t, "BROWSER_MAX_DEVICE_SIZE"); client != browser.MaxDeviceSize {
		t.Errorf("contract/browser.ts's BROWSER_MAX_DEVICE_SIZE is %d and the engine's bound on a point %d: "+
			"change it to the engine's", client, browser.MaxDeviceSize)
	}
}

// THE DASHBOARD BATCHES A PERSON'S INPUT WITHIN THE ENGINE'S BOUNDS AND PACE:
// a batch past a bound is refused whole, the person's events with it, and
// one past the job's bucket is refused too_fast, so the outbox builds and
// paces every batch at its copies. A copy above the engine's sends batches
// that sink; one below splits or slows input the engine would take, or drops
// a measure of how fast it showed.
//
// Mutation: put 25 in contract/browser.ts's BROWSER_BATCH_RATE, 32_768 in
// BROWSER_BATCH_MAX_BYTES or 17 in BROWSER_LATENCY_MAX_SAMPLES, and this
// names it.
func TestTheDashboardBatchesInputWithinTheEnginesBounds(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name   string
		engine int64
	}{
		{"BROWSER_BATCH_RATE", browser.BatchRate},
		{"BROWSER_BATCH_BURST", browser.BatchBurst},
		{"BROWSER_BATCH_MAX_EVENTS", browser.MaxBatchEvents},
		{"BROWSER_BATCH_MAX_BYTES", browser.MaxBatchBytes},
		{"BROWSER_TEXT_MAX_CHARS", browser.MaxTextChars},
		{"BROWSER_WHEEL_MAX", browser.MaxWheelDelta},
		{"BROWSER_LATENCY_MAX_SAMPLES", browser.MaxLatencySamples},
		{"BROWSER_LATENCY_MAX_MS", browser.MaxLatencyMS},
	} {
		if client := clientNumber(t, c.name); client != c.engine {
			t.Errorf("contract/browser.ts's %s is %d and the engine's %d: change it to the engine's", c.name,
				client, c.engine)
		}
	}
}

// THE DASHBOARD READS EVERY ANSWER A BOX GIVES A BATCH, both ways: the
// outbox reads a refusal's reason, what it asks the person's word about, by
// the letter of its id, and a batch's result off its copies, so a reason it
// does not know is said as one it cannot tell, an id of a letter it does not
// know is never asked about, and one it names that no box sends is words
// nothing reaches.
//
// Mutation: drop `keys_only` from contract/browser.ts's
// BROWSER_INPUT_REFUSALS or `p` from its BROWSER_ASK_LETTERS, or add a result
// to browser.BatchResults, and this names it.
func TestTheDashboardReadsEveryAnswerToABatch(t *testing.T) {
	t.Parallel()
	client, engine := clientList(t, "BROWSER_INPUT_REFUSALS"), sortedStrings(browser.RefusalReasons())
	if !slices.Equal(client, engine) {
		t.Errorf("the dashboard knows the refusals %v and a box gives %v: change contract/browser.ts's "+
			"BROWSER_INPUT_REFUSALS to the engine's set", client, engine)
	}
	// The engine lists no letters: they are those an id a confirm_field takes
	// begins with.
	engine = nil
	for letter := 'a'; letter <= 'z'; letter++ {
		word := browser.Event{Kind: browser.EventConfirmField, Field: string(letter) + "1"}
		if browser.CheckBatch(batchOf(word), nil) == nil {
			engine = append(engine, string(letter))
		}
	}
	if client = clientList(t, "BROWSER_ASK_LETTERS"); !slices.Equal(client, engine) {
		t.Errorf("the dashboard asks the person's word on ids of the letters %v and a confirm_field takes %v: "+
			"change contract/browser.ts's BROWSER_ASK_LETTERS to the engine's", client, engine)
	}
	client, engine = clientList(t, "BROWSER_BATCH_RESULTS"), sortedStrings(browser.BatchResults())
	if !slices.Equal(client, engine) {
		t.Errorf("the dashboard knows the results %v and a box gives %v: change contract/browser.ts's "+
			"BROWSER_BATCH_RESULTS to the engine's set", client, engine)
	}
}

// THE DASHBOARD BUILDS EVERY EVENT AS THE BOX READS IT, both ways: a batch
// holding an event of a kind, action, key, source or modifier the engine does
// not declare is refused whole, the person's other events with it, and the
// capture sends a key by its name or place only where the box takes one. A
// copy the engine has outgrown leaves a key or a press it would play unsent.
//
// Mutation: drop `ContextMenu` from contract/browser.ts's BROWSER_NAMED_KEYS,
// or put 2 in BROWSER_MAX_CLICKS, and this names it.
func TestTheDashboardBuildsEveryEventAsTheBoxReadsIt(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name   string
		engine []string
	}{
		{"BROWSER_INPUT_EVENT_KINDS", sortedStrings(browser.EventKinds())},
		{"BROWSER_MOUSE_ACTIONS", sortedStrings(browser.MouseActions())},
		{"BROWSER_MOUSE_BUTTONS", sortedStrings(browser.MouseButtons())},
		{"BROWSER_KEY_ACTIONS", sortedStrings(browser.KeyActions())},
		{"BROWSER_NAMED_KEYS", sortedStrings(browser.NamedKeys())},
		{"BROWSER_KEY_CODES", sortedStrings(browser.KeyCodes())},
		{"BROWSER_TEXT_SOURCES", sortedStrings(browser.TextSources())},
		{"BROWSER_MODIFIERS", sortedStrings(browser.Modifiers())},
		{"BROWSER_NAV_ACTIONS", sortedStrings(browser.NavActions())},
		{"BROWSER_DIALOG_ACTIONS", sortedStrings(browser.DialogActions())},
	} {
		if client := clientList(t, c.name); !slices.Equal(client, c.engine) {
			t.Errorf("the dashboard builds %v and a box reads %v: change contract/browser.ts's %s to the "+
				"engine's set", client, c.engine, c.name)
		}
	}
	if client := clientNumber(t, "BROWSER_MAX_CLICKS"); client != browser.MaxClicks {
		t.Errorf("contract/browser.ts's BROWSER_MAX_CLICKS is %d and the engine's bound %d: change it to the "+
			"engine's", client, browser.MaxClicks)
	}
}

// THE DASHBOARD NAMES SHIFT ON THE ONE TEXT THE ENGINE TAKES IT ON, both
// ways: a batch holding a text whose modifiers the engine does not take is
// refused whole, the person's other events with it, and a text a key types
// that the engine takes a modifier on goes from the capture without it, so a
// page reads another key than the one the person pressed.
//
// Mutation: put "Control" in contract/browser.ts's BROWSER_SHIFT_SPACE, or
// have browser.CheckBatch take Shift on a line feed, and this names it.
func TestTheDashboardNamesShiftOnTheOneTextTheEngineTakesItOn(t *testing.T) {
	t.Parallel()
	body, err := clientsource.Literal(clientsource.Tree(t), "BROWSER_SHIFT_SPACE")
	if err != nil {
		t.Fatal(err)
	}
	mods, err := clientsource.Property(body, "modifiers")
	if err != nil {
		t.Fatal(err)
	}
	client := slices.Concat(clientsource.Field(body, "text"), clientsource.Field(body, "source"),
		slices.Sorted(slices.Values(clientsource.Strings(mods))))
	// The engine's: each text one key types, by each source, under each set
	// of modifiers it may name, that a batch takes.
	var engine [][]string
	texts := []string{"\n", "\t"}
	for c := ' '; c <= '~'; c++ {
		texts = append(texts, string(c))
	}
	all := browser.Modifiers()
	for _, text := range texts {
		for _, source := range browser.TextSources() {
			for set := 1; set < 1<<len(all); set++ {
				var named []browser.Modifier
				for i, m := range all {
					if set&(1<<i) != 0 {
						named = append(named, m)
					}
				}
				e := browser.Event{Kind: browser.EventText, Text: text, Source: source, Modifiers: named}
				if browser.CheckBatch(batchOf(e), nil) == nil {
					engine = append(engine, slices.Concat([]string{text, string(source)}, sortedStrings(named)))
				}
			}
		}
	}
	if len(engine) != 1 || !slices.Equal(engine[0], client) {
		t.Errorf("the dashboard names modifiers on the text, source and modifiers %q and a batch takes %q: change "+
			"contract/browser.ts's BROWSER_SHIFT_SPACE to the engine's", client, engine)
	}
}
