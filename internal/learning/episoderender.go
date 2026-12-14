package learning

import (
	"fmt"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/provenance"
	"github.com/crewlet/crewlet/internal/textcut"
	"github.com/crewlet/crewlet/internal/toolname"
)

// EpisodeAccountBytes bounds what a prompt a reader sees carries of one past
// turn's own words — its account of what it did ([Episode.PlanSummary]), and
// what it was asked ([Episode.Ask]) — before its middle is left out.
//
// Six hundred: the three or four sentences a review's account of what landed
// runs to — the longest the engine's own prompts ask of it — so an account a
// review wrote is shown whole, and an ask of a chat message or two is shown
// whole. The recall block carries three turns, about a quarter to a half of the
// room the thread block is given (8000 bytes) in the same system prompt, which
// is re-sent on every round of every phase.
const EpisodeAccountBytes = 600

// EpisodeReadWhole is what the note standing for a past turn's left-out middle
// tells a reader: query_episodes reads one episode whole by its id.
const EpisodeReadWhole = toolname.QueryEpisodes + " with this turn's id reads it whole"

// PastTurn is what a prompt carries of one recalled turn's own words, each on
// one line within the caller's bound: what it was asked and what it did. Both
// "" for a compacted row, which has neither and is rendered as its pattern.
// Elided says either left its middle out, so the render names the turn's id
// for the read that shows it whole ([EpisodeReadWhole]).
type PastTurn struct {
	Ask, Account string
	Elided       bool
}

// PastTurns renders episodes' asks and accounts within bytes, positionally:
// each whole within bytes, and past them its two ends kept with a note where
// its middle was ([textcut.Middle]) saying how to read it whole — never a
// fragment, which a reader takes for the whole. A bytes of 0 or less carries
// every text whole, for a reader that asked for one turn whole.
//
// ONE IMPLEMENTATION for the turn-start block and the query_episodes tool, so
// the two cannot come to differ about what a past turn shows.
func PastTurns(episodes []Episode, bytes int) []PastTurn {
	out := make([]PastTurn, len(episodes))
	for i, ep := range episodes {
		if ep.Kind == KindCompacted {
			continue
		}
		ask, account := episodeLine(ep.Ask, bytes), episodeLine(ep.PlanSummary, bytes)
		out[i] = PastTurn{Ask: ask, Account: account,
			Elided: ask != flatten(ep.Ask) || account != flatten(ep.PlanSummary)}
	}
	return out
}

// RenderPastTurn is one recalled turn as a model reads it: THE ONE RENDERING,
// shared by the turn-start "## Similar prior work" block, the episode summary
// model's input and `query_episodes` (ADR-0040). past is what [PastTurns] made
// of its ask and account; b is the token the reader's fences carry.
//
// A raw turn is its start, wake label, outcome, tools, ask and account. The ask
// is usually somebody else's words, so it sits inside a fence of b under the
// label it was asked with ([Episode.AskProvenance]), neutralised where it was
// the company's or the seat's own. Everything else is the engine's label or the
// seat's account, neutralised so nothing opens or closes a fence. A turn with
// none of label, ask, account renders nothing. A compacted row is the pattern,
// its turn and done counts, and what varied (neutralised); it keeps no ask.
func RenderPastTurn(b provenance.Boundary, ep Episode, past PastTurn) string {
	var out strings.Builder
	if ep.Kind == KindCompacted {
		count := max(ep.Count, 1)
		fmt.Fprintf(&out, "- %s to %s — %d turns like this: %s\n",
			ep.StartedAt.Format(time.DateOnly), ep.EndedAt.Format(time.DateOnly), count,
			provenance.Neutralise(b, flatten(ep.CommonTaskPattern)))
		if ep.ReviewOutcome != "" {
			fmt.Fprintf(&out, "  outcome: %s (%d of %d done)\n",
				provenance.Neutralise(b, ep.ReviewOutcome), ep.DoneCount(), count)
		}
		if notable := flatten(ep.NotablePatterns); notable != "" {
			fmt.Fprintf(&out, "  what varied: %s\n", provenance.Neutralise(b, notable))
		}
		return strings.TrimRight(out.String(), "\n")
	}
	label := flatten(ep.TaskSummary)
	if label == "" && past.Ask == "" && past.Account == "" {
		return ""
	}
	out.WriteString("- ")
	if !ep.StartedAt.IsZero() {
		out.WriteString(ep.StartedAt.UTC().Format(time.RFC3339) + " — ")
	}
	out.WriteString("woken by: " + provenance.Neutralise(b, orElse(label, "(not recorded)")))
	var notes []string
	if ep.ReviewOutcome != "" {
		notes = append(notes, "outcome: "+ep.ReviewOutcome)
	}
	if len(ep.ToolSequence) > 0 {
		notes = append(notes, "tools: "+strings.Join(ep.ToolSequence, " → "))
	}
	if len(notes) > 0 {
		out.WriteString(" (" + provenance.Neutralise(b, strings.Join(notes, "; ")) + ")")
	}
	switch {
	case past.Ask == "":
	case ep.AskProvenance != nil:
		out.WriteString("\n  asked:\n" + ep.AskProvenance.Fence(b, past.Ask))
	default:
		out.WriteString("\n  asked: " + provenance.Neutralise(b, past.Ask))
	}
	if past.Account != "" {
		out.WriteString("\n  what it did: " + provenance.Neutralise(b, past.Account))
	}
	if past.Elided {
		out.WriteString("\n  id: " + provenance.Neutralise(b, ep.ID))
	}
	return out.String()
}

// episodeLine is one of a past turn's texts on one line, within bytes.
func episodeLine(text string, bytes int) string {
	line := flatten(text)
	if bytes <= 0 {
		return line
	}
	return textcut.Middle(line, bytes, EpisodeReadWhole)
}
