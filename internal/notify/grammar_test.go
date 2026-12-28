package notify_test

import (
	"slices"
	"testing"

	"github.com/crewlet/crewlet/internal/notify"
)

// A mention is the WHOLE handle after an `@` that begins one.
func TestMentionsRespectWordBoundaries(t *testing.T) {
	cases := []struct {
		text string
		want []string
	}{
		{"hey @agent-swe can you look", []string{"agent-swe"}},
		// Trailing sentence punctuation still names the seat.
		{"thanks @agent-swe!", []string{"agent-swe"}},
		{"thanks @agent-swe.", []string{"agent-swe"}},
		{"(@agent-swe)", []string{"agent-swe"}},
		{"@agent-swe", []string{"agent-swe"}},
		{"@here.", []string{"here"}},
		// A PREFIX must not match: on a backend where a seat is
		// addressed by handle, that is one seat reading another's mail.
		// This is the case RE2's missing lookahead costs.
		{"hey @agent-swe2", []string{"agent-swe2"}},
		{"hey @agent-swerve", []string{"agent-swerve"}},
		{"hey @agent-swe.qa", []string{"agent-swe.qa"}},
		{"@channel-ops please", []string{"channel-ops"}},
		// An email address is not a mention — the missing lookBEHIND.
		{"mail agent-swe@example.com", nil},
		{"reach me at bo@agent-swe.com", nil},
		// A doubled @ is already consumed by the first.
		{"@@agent-swe", nil},
		// Lowercased, deduplicated, in the order they appear.
		{"hey @Agent-SWE", []string{"agent-swe"}},
		{"@ops and @agent-swe and @OPS", []string{"ops", "agent-swe"}},
		{"nothing here", nil},
		{"a bare @ sign", nil},
		{"@. and @-", nil},
	}
	for _, c := range cases {
		if got := notify.Mentions(c.text); !slices.Equal(got, c.want) {
			t.Errorf("Mentions(%q) = %q, want %q", c.text, got, c.want)
		}
	}
}

// A trailing '.' or '-' is punctuation, never part of the handle: a handle
// cannot end in either ([org.ValidHandle]).
func TestATrailingDotOrDashIsPunctuation(t *testing.T) {
	got := notify.Mentions("hey @jr. about that, @agent-swe--")
	if want := []string{"jr", "agent-swe"}; !slices.Equal(got, want) {
		t.Fatalf("Mentions = %q, want %q", got, want)
	}
}

// A multi-byte rune can only END a token, never appear inside one.
func TestNonASCIITextDoesNotConfuseTheScanner(t *testing.T) {
	if got := notify.Mentions("héllo @agent-swe — thanks"); !slices.Equal(got, []string{"agent-swe"}) {
		t.Fatalf("a mention among non-ASCII text read as %q", got)
	}
	if got := notify.Mentions("@agent-swé"); !slices.Equal(got, []string{"agent-sw"}) {
		t.Fatalf("a token ending in a multi-byte rune read as %q", got)
	}
}
