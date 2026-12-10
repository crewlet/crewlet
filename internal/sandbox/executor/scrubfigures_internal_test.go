package executor

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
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

// THE SCRUB'S MEMORY IS STATED AS IT IS COUNTED: what code-sandbox.md, the
// package doc and ADR-0073 say a take's scrub holds at its bound, of what, and
// what the large slot counts past the take's base, are the figures
// scrubHeldBytes, its terms and largeReadHeldBytes add up, so a term that
// moves (a redaction's stream, a payload's hold) moves every page stating it.
//
// Mutation: count a term otherwise, or state a figure by hand, and a figure
// goes red.
func TestTheScrubsStatedMemoryIsWhatItCounts(t *testing.T) {
	t.Parallel()
	root := sourcetree.Root(t)
	scrub := mebibytes(scrubHeldBytes(scrubPlainMax, scrubLongestMax))
	line := mebibytes(int64(threadLineMax-collectionBaseLineCharge) * 5 / 4)
	count := mebibytes(geminiCountLargeHeldBytes - meterBaseHeldBytes)
	copies := float64(textCopyMaxBytes()) / (1 << 20)
	for file, wants := range map[string][]string{
		filepath.Join("docs", "concepts", "code-sandbox.md"): {
			fmt.Sprintf("holds at most about %d MiB while it does", scrub),
			fmt.Sprintf("the scrub's %d MiB less its %d MiB base, beside the most a meter holds past its own base "+
				"(a Gemini CLI count of 65,536 ids, %d MiB; a Claude Code meter's line, %d MiB), %d MiB,", scrub,
				mebibytes(scrubBaseHeldBytes), count, line, mebibytes(largeReadHeldBytes())),
		},
		filepath.Join("adr", "0073-a-seats-executor-session-is-a-sealed-object-its-turns-row-names.md"): {
			fmt.Sprintf("(`redact.StreamTextBytes`, %.1f MiB)", copies),
			fmt.Sprintf("the room and the copies, %.1f MiB.", float64(termFigure(t, "payloads", 0, 0))/(1<<20)),
			fmt.Sprintf("unit: %d KiB at the plaintext bound.", termFigure(t, "runs", scrubPlainMax, 0)>>10),
		},
		filepath.Join("internal", "sandbox", "executor", "scrubtextmedia.go"): {
			fmt.Sprintf("(redact.StreamTextBytes), %.1f MiB at today's table.", copies),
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

// grouped is n with its thousands set apart by commas, as ADR-0073 writes one.
func grouped(n int64) string {
	s := strconv.FormatInt(n, 10)
	for at := len(s) - 3; at > 0; at -= 3 {
		s = s[:at] + "," + s[at:]
	}
	return s
}

// ratio is g in its lowest terms, as a page states one: a whole number where
// it is one, num/den otherwise.
func ratio(g fraction) string {
	a, b := g.num, g.den
	for b != 0 {
		a, b = b, a%b
	}
	if g.den/a == 1 {
		return strconv.FormatInt(g.num/a, 10)
	}
	return fmt.Sprintf("%d/%d", g.num/a, g.den/a)
}

// THE WHOLE ARCHIVE'S ROOM IS STATED AS IT IS DERIVED: the scrub's growth, the
// text room a trimmer's whole archive must fit ([wholeTextRoom]) and the
// plaintext that fills it at that growth are what ADR-0073 and
// code-sandbox.md say, so a marker, a rule or a member that moves them moves
// the pages too.
//
// Mutation: state a figure by hand, or derive the room otherwise.
func TestTheWholeArchivesRoomIsStatedAsItIsDerived(t *testing.T) {
	t.Parallel()
	root := sourcetree.Root(t)
	g := scrubGrowth()
	plain := float64(wholeTextRoom()*g.den/g.num) / (1 << 20)
	for file, wants := range map[string][]string{
		filepath.Join("adr", "0073-a-seats-executor-session-is-a-sealed-object-its-turns-row-names.md"): {
			fmt.Sprintf("the most the scrub makes of what it reads, %s (`redact.GrowthBound`", ratio(g)),
			fmt.Sprintf("The room is `wholeTextRoom`, %s bytes, so U is kept only where its text is about "+
				"%.1f MiB of plaintext or less.", grouped(wholeTextRoom()), plain),
		},
		filepath.Join("docs", "concepts", "code-sandbox.md"): {
			fmt.Sprintf("times the most the scrub makes of a text (%s, ", ratio(g)),
			fmt.Sprintf("A session's text must then be about %.1f MiB of plaintext or less", plain),
		},
	} {
		raw, err := os.ReadFile(filepath.Join(root, file))
		if err != nil {
			t.Fatal(err)
		}
		for _, want := range wants {
			if !strings.Contains(pageWords(string(raw)), want) {
				t.Errorf("%s does not say %q", file, want)
			}
		}
	}
}
