package learning

import (
	"strconv"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/provenance"
)

// A PAST TURN'S TEXT PAST ITS BOUND KEEPS BOTH ENDS AND SAYS HOW TO READ IT
// WHOLE. The ask is the task a turn was given and the account what it
// concluded: a cut keeping only the opening drops the conclusion, and a cut
// with no note reads as the whole. So each keeps its two ends with a note where
// its middle was, the note names the read that shows it whole, and the turn's
// rendering carries its id for that read. A compacted row has neither text.
//
// Mutation: keep only the opening, or drop the id line, and the case fails.
func TestAPastTurnPastItsBoundKeepsBothEndsAndNamesItsID(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("the staging deploy keeps failing on the cache key ", 40)
	episodes := make([]Episode, 3)
	for i := range episodes {
		episodes[i] = Episode{ID: "ep-" + strconv.Itoa(i), Kind: KindRaw,
			TaskSummary: "Message from Ana: Slack message",
			Ask:         strconv.Itoa(i) + " ask " + long + " END-ASK",
			PlanSummary: strconv.Itoa(i) + " did " + long + " END-DID"}
	}
	episodes = append(episodes, Episode{Kind: KindCompacted, CommonTaskPattern: "Triaging a deploy",
		PlanSummary: long})

	turns := PastTurns(episodes, EpisodeAccountBytes)

	if len(turns) != len(episodes) {
		t.Fatalf("%d past turns for %d episodes", len(turns), len(episodes))
	}
	for i, turn := range turns[:3] {
		for _, text := range []string{turn.Ask, turn.Account} {
			if len(text) > EpisodeAccountBytes+len(EpisodeReadWhole)+64 {
				t.Fatalf("turn %d carries %d bytes past its bound %d", i, len(text), EpisodeAccountBytes)
			}
			if !strings.HasPrefix(text, strconv.Itoa(i)+" ") || !strings.Contains(text, EpisodeReadWhole) {
				t.Fatalf("turn %d text %q keeps no opening or names no whole read", i, text)
			}
		}
		if !strings.HasSuffix(turn.Ask, "END-ASK") || !strings.HasSuffix(turn.Account, "END-DID") {
			t.Fatalf("turn %d = %+v, want each text's end kept", i, turn)
		}
		if !turn.Elided {
			t.Fatalf("turn %d is not marked elided", i)
		}
		if shown := RenderPastTurn(provenance.NewBoundary(), episodes[i], turn); !strings.Contains(shown, "\n  id: ep-"+strconv.Itoa(i)) {
			t.Fatalf("an elided turn's rendering names no id:\n%s", shown)
		}
	}
	if compacted := turns[3]; compacted != (PastTurn{}) {
		t.Fatalf("a compacted row rendered as a turn: %+v", compacted)
	}
}

// A TEXT THAT FITS IS CARRIED WHOLE, and a turn asked nothing says nothing:
// its ask is empty, and the reader is shown no "asked" line rather than an
// invented one, and no id line either, since nothing is left to read.
func TestPastTurnsCarriesAShortAskAndAccountWhole(t *testing.T) {
	t.Parallel()
	episodes := []Episode{
		{ID: "a", Kind: KindRaw, Ask: "Why is\nstaging red?", PlanSummary: "Rolled back to v41."},
		{ID: "b", Kind: KindRaw, PlanSummary: "answered"},
	}
	turns := PastTurns(episodes, EpisodeAccountBytes)

	want := []PastTurn{{Ask: "Why is staging red?", Account: "Rolled back to v41."}, {Account: "answered"}}
	for i := range want {
		if turns[i] != want[i] {
			t.Fatalf("turn %d = %+v, want %+v", i, turns[i], want[i])
		}
		if shown := RenderPastTurn(provenance.NewBoundary(), episodes[i], turns[i]); strings.Contains(shown, "\n  id: ") {
			t.Fatalf("a whole turn's rendering names its id:\n%s", shown)
		}
	}
}

// A READ OF ONE TURN WHOLE CARRIES EVERY BYTE: a bound of zero is the
// query_episodes read by id, the one a shortened turn's note points at, and
// the ask stays fenced under the label it was asked with (ADR-0040).
func TestAWholeReadCarriesEveryByteUnderItsLabel(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("the staging deploy keeps failing on the cache key ", 400)
	label := provenance.Label{Source: provenance.SourceWorkComment, Trust: provenance.TrustColleague,
		Authors: []provenance.Author{{Kind: iam.ActorHuman, Seat: "ana"}}}
	ep := Episode{ID: "x", Kind: KindRaw, TaskSummary: "a comment", Ask: "ask " + long,
		AskProvenance: &label, PlanSummary: "did " + long}
	turns := PastTurns([]Episode{ep}, 0)
	if turns[0].Ask != flatten(ep.Ask) || turns[0].Account != flatten(ep.PlanSummary) || turns[0].Elided {
		t.Fatalf("a whole read shortened the turn: ask %d of %d bytes, account %d of %d",
			len(turns[0].Ask), len(ep.Ask), len(turns[0].Account), len(ep.PlanSummary))
	}
	shown := RenderPastTurn(provenance.NewBoundary(), ep, turns[0])
	if !strings.Contains(shown, " source=work_comment trust=colleague authors=human:ana]\n") {
		t.Fatalf("the whole ask is not fenced under its label:\n%s", shown[:min(len(shown), 400)])
	}
}
