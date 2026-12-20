package builtin

import (
	"context"
	"slices"

	"github.com/crewlet/crewlet/internal/tools"
	"github.com/crewlet/crewlet/internal/words"
	"github.com/crewlet/crewlet/internal/worklet"
)

// ifOffered is said where offered holds tool, and "" where it does not: the
// words of a description that name another tool, said only to a reader
// offered that one (ADR-0214).
func ifOffered(offered []string, tool, said string) string {
	if slices.Contains(offered, tool) {
		return said
	}
	return ""
}

// ifOffers is [ifOffered] for an answer: said where the call's caller is
// offered tool ([tools.Offers]), so a caller that says nothing reads none.
func ifOffers(ctx context.Context, tool, said string) string {
	if tools.Offers(ctx, tool) {
		return said
	}
	return ""
}

// offeredOf is the tools of names that offered holds, in their order, each
// said as its name, which [words.Or] and [words.And] write unquoted: a tool's
// name is no value a reader typed.
func offeredOf(offered []string, names ...string) []words.Said {
	var out []words.Said
	for _, name := range names {
		if slices.Contains(offered, name) {
			out = append(out, words.Said(name))
		}
	}
	return out
}

// otherMarks is the sentence a domain's mark tool ends with: where offered
// holds the work's or the code's own (marks, in that order), which notices
// each marks, since each domain keeps its own marks; "" where it holds
// neither (ADR-0214).
func otherMarks(offered []string, marks ...string) string {
	kinds := map[string]string{worklet.MarkInboxTool: "your work notices with ",
		CodeMarkInboxTool: "your code notices with "}
	var said []words.Said
	for _, tool := range offeredOf(offered, marks...) {
		said = append(said, words.Said(kinds[string(tool)]+string(tool)))
	}
	if len(said) == 0 {
		return ""
	}
	return " Mark " + words.And(said) + ": each domain keeps its own marks."
}
