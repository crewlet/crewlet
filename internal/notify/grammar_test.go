package notify_test

import (
	"regexp"
	"slices"
	"testing"

	"github.com/crewlet/crewlet/internal/notify"
)

// Slack's markup, declared the way a third-party app's package declares it.
var markup = notify.MarkupGrammar{
	Name:       "slack",
	User:       regexp.MustCompile(`<@([UW][A-Z0-9_]+)>`),
	Collective: regexp.MustCompile(`<!(?:channel|here)(?:\|[^>]*)?>`),
}

func TestMarkupMentionsAreExact(t *testing.T) {
	cases := []struct {
		text, self string
		want       notify.FollowReason
	}{
		{"hey <@U123> can you look", "U123", notify.FollowMention},
		{"hey <@U999> can you look", "U123", ""},
		// A mention of somebody else must not read as one of this seat,
		// which is what capturing the identity rather than searching for
		// a substring buys.
		{"cc <@U1234>", "U123", ""},
		{"<!channel> standup in five", "U123", notify.FollowCollective},
		{"<!here|here> anyone about?", "U123", notify.FollowCollective},
		// A personal mention outranks a collective in the same message.
		{"<!channel> and <@U123> specifically", "U123", notify.FollowMention},
		{"plain text with no mention", "U123", ""},
		// An unresolved identity falls through to the collective check
		// rather than matching everything: identities resolve against
		// the third-party app at connect, and every message before that would
		// otherwise read as a personal mention of every seat.
		{"hey <@U123>", "", ""},
		{"<!here> hey <@U123>", "", notify.FollowCollective},
	}
	for _, c := range cases {
		got, ok := markup.Detect(c.text, c.self)
		if c.want == "" {
			if ok {
				t.Errorf("Detect(%q, %q) = %q, want no trigger", c.text, c.self, got)
			}
			continue
		}
		if !ok || got != c.want {
			t.Errorf("Detect(%q, %q) = %q/%v, want %q", c.text, c.self, got, ok, c.want)
		}
	}
}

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

// An unresolved identity must fall through to the collective check rather
// than matching everything.
func TestAnUnresolvedIdentityMatchesNoOne(t *testing.T) {
	if _, ok := markup.Detect("hey <@U123>", ""); ok {
		t.Error("a personal mention matched with no identity")
	}
	if r, ok := markup.Detect("<!here> anyone?", ""); !ok || r != notify.FollowCollective {
		t.Errorf("a collective was missed with no identity: %q/%v", r, ok)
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

func TestEachGrammarNamesItsBackend(t *testing.T) {
	if markup.Backend() != "slack" {
		t.Fatalf("backend is %q", markup.Backend())
	}
}
