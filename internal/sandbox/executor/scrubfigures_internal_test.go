package executor

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/sourcetree"
)

// mebibytes is n in MiB, rounded to the nearest, as a page states a figure.
func mebibytes(n int64) int64 { return (n + 1<<19) >> 20 }

// pageWords is text with every run of blanks, and every comment's `//`, one space.
func pageWords(text string) string {
	return strings.Join(strings.Fields(strings.ReplaceAll(text, "//", "")), " ")
}

// THE SCRUB'S MEMORY IS STATED AS IT IS COUNTED: what code-sandbox.md and the
// package doc say a take's scrub holds at its bound, of what, and what the
// large slot counts past the take's base, are the figures scrubHeldBytes and
// largeReadHeldBytes add up, to the MiB, so a term that moves (a redaction's
// stream, a payload's hold) moves every page that states it.
//
// Mutation: count a term otherwise, or state a figure by hand, and a figure
// goes red.
func TestTheScrubsStatedMemoryIsWhatItCounts(t *testing.T) {
	t.Parallel()
	root := sourcetree.Root(t)
	scrub := mebibytes(scrubHeldBytes(scrubPlainMax, scrubLongestMax))
	line := mebibytes(int64(threadLineMax-collectionBaseLineCharge) * 5 / 4)
	count := mebibytes(geminiCountLargeHeldBytes - meterBaseHeldBytes)
	for file, wants := range map[string][]string{
		filepath.Join("docs", "concepts", "code-sandbox.md"): {
			fmt.Sprintf("holds at most about %d MiB while it does", scrub),
			fmt.Sprintf("the scrub's %d MiB less its %d MiB base, beside the most a meter holds past its own base "+
				"(a Gemini CLI count of 65,536 ids, %d MiB; a Claude Code meter's line, %d MiB), %d MiB,", scrub,
				mebibytes(scrubBaseHeldBytes), count, line, mebibytes(largeReadHeldBytes())),
		},
		filepath.Join("internal", "sandbox", "executor", "paths.go"): {
			fmt.Sprintf("About %d MiB at the bound and [scrubLongestMax], %d MiB of it the plan and %d MiB that value",
				scrub, mebibytes(termFigure(t, "plan", scrubPlainMax, scrubLongestMax)),
				mebibytes(termFigure(t, "values", scrubPlainMax, scrubLongestMax))),
		},
	} {
		raw, err := os.ReadFile(filepath.Join(root, file))
		if err != nil {
			t.Fatal(err)
		}
		text := pageWords(string(raw))
		for _, want := range wants {
			if !strings.Contains(text, want) {
				t.Errorf("%s does not say %q", file, want)
			}
		}
	}
}
