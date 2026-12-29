package setup_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/integration"
	"github.com/crewlet/crewlet/internal/setup"
	"github.com/crewlet/crewlet/internal/setup/setuptest"
)

// THE OUTCOMES ARE A CLOSED SET, so an answer off a probe a newer build wrote
// is told apart from one this build means.
func TestVerifyOutcomesAreAClosedSet(t *testing.T) {
	t.Parallel()
	for _, o := range setup.VerifyOutcomes {
		if !o.Valid() {
			t.Errorf("%q is listed and not valid", o)
		}
	}
	for _, o := range []setup.VerifyOutcome{"", "ok", "Works", "maybe"} {
		if o.Valid() {
			t.Errorf("%q is valid and not listed", o)
		}
	}
}

// A VENDOR THAT GAVE NO ANSWER REFUSED NOTHING, and the verdict says why none came
// in words a person can act on: reported as a refusal, it sends them to rotate a
// key that works.
func TestAVendorThatGaveNoAnswerRefusedNothing(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		err  error
		says string
	}{
		"a refused connection": {&net.OpError{Op: "dial", Net: "tcp", Err: errors.New("connection refused")},
			"the connection was refused or timed out"},
		"a name that does not resolve": {&net.DNSError{Err: "no such host", Name: "x.example", IsNotFound: true},
			"the address does not resolve"},
		"a timeout":         {context.DeadlineExceeded, "Acme did not answer within 10s. Nothing was saved. Try again."},
		"a connection lost": {io.ErrUnexpectedEOF, "the connection failed"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got := setup.Unanswered("Acme", fmt.Errorf("desk: GET /me: %w", c.err))
			said := spoken(got)
			if got.Outcome != setup.VerifyUnreachable {
				t.Errorf("outcome = %s, want %s (%s)", got.Outcome, setup.VerifyUnreachable, said)
			}
			if !strings.Contains(said, c.says) {
				t.Errorf("verdict %q does not say %q", said, c.says)
			}
			answer, saved := strings.CutSuffix(got.Summary, setup.NothingSaved)
			if !saved {
				t.Errorf("a person is not told that nothing was saved: %q", said)
			}
			// THE ANSWER FIRST, in one sentence, and everything else after it.
			if strings.Count(answer, ". ") > 0 || !strings.HasSuffix(answer, ".") {
				t.Errorf("the summary is not one sentence: %q", got.Summary)
			}
			if strings.Contains(said, "\u2014") {
				t.Errorf("the verdict carries an em dash: %q", said)
			}
		})
	}
}

// spoken is a verdict as one string, for a case asserting on what is read.
func spoken(v setup.Verdict) string { return setuptest.Spoken(v) }

// A VERDICT SORTS WHAT IT SAYS INTO FACTS AND WARNINGS, keeps only what has
// something to say, and an unreachable one's summary always ends on what a check
// never does, save anything, and on what to do.
func TestAVerdictSortsItsDetailsAndKeepsOnlyWhatItHas(t *testing.T) {
	t.Parallel()
	fact := setup.Fact{Label: "Account", Value: "acme"}
	warning := setup.Warning{Title: "It is broad.", Action: "Narrow it."}
	got := setup.Works(" Works. ", warning, setup.Fact{Label: "Empty", Value: "  "}, fact, setup.Warning{})
	if got.Summary != "Works." || !slices.Equal(got.Facts, []setup.Fact{fact}) ||
		!slices.Equal(got.Warnings, []setup.Warning{warning}) {
		t.Errorf("Works = %#v", got)
	}
	if got := setup.Refused("Refused.", warning); got.Outcome != setup.VerifyRefused || len(got.Warnings) != 1 {
		t.Errorf("Refused = %#v", got)
	}
	got = setup.Unreachable("Acme did not answer.", fact)
	if got.Summary != "Acme did not answer. Nothing was saved. Try again." || !slices.Equal(got.Facts, []setup.Fact{fact}) {
		t.Errorf("Unreachable = %#v", got)
	}
	if got := setup.Unchecked("Proved later."); got.Outcome != setup.VerifyUnchecked || got.Facts != nil || got.Warnings != nil {
		t.Errorf("Unchecked = %#v", got)
	}
}

// A WARNING WITH NO ACTION IS KEPT, so the shared rules fail the probe that
// wrote it rather than the verdict quietly saying less.
func TestAWarningWithNoActionReachesTheRules(t *testing.T) {
	t.Parallel()
	got := setup.Works("Works.", setup.Warning{Title: "It is broad."})
	if len(got.Warnings) != 1 {
		t.Fatalf("the warning was dropped: %#v", got)
	}
	if problem := setuptest.VerdictProblem(got); problem == "" {
		t.Error("a warning with no action passed the rules")
	}
}

// AN EXPIRY IS SAID ONE WAY FOR EVERY VENDOR: the date or Never, with a warning
// only inside the window every reconcile pass warns in, or past the date.
func TestAnExpiryIsAFactWithAWarningWhenItIsNear(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 6, 12, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		name       string
		at         time.Time
		value      string
		warned     string
		actionWith string
	}{
		{"none", time.Time{}, "Never", "", ""},
		{"far off", now.AddDate(1, 0, 0), "2027-11-06", "", ""},
		{"inside the window", now.Add(integration.ExpiryWarning - time.Hour), "2026-11-20", "It expires soon.", "before 2026-11-20"},
		{"past", now.Add(-time.Hour), "2026-11-06", "Its expiry date has passed.", "now"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			got := setup.Works("Works.", setup.Expiry(c.at, now)...)
			if want := []setup.Fact{{Label: "Expires", Value: c.value}}; !slices.Equal(got.Facts, want) {
				t.Errorf("facts = %v, want %v", got.Facts, want)
			}
			if c.warned == "" {
				if got.Warnings != nil {
					t.Errorf("warned on an expiry that is not near: %v", got.Warnings)
				}
				return
			}
			if len(got.Warnings) != 1 || got.Warnings[0].Title != c.warned ||
				!strings.Contains(got.Warnings[0].Action, c.actionWith) {
				t.Errorf("warnings = %v, want %q with %q", got.Warnings, c.warned, c.actionWith)
			}
			if problem := setuptest.VerdictProblem(got); problem != "" {
				t.Error(problem)
			}
		})
	}
}

// A REASON IS REPEATED ONLY WHEN IT IS A REASON: short, on one line, and quoting
// none of the credentials that were checked, whichever field is under check. A
// vendor echoing a submitted token into its error is rare and the one way a check
// would put a credential back on a screen.
func TestAReasonIsHeldAgainstEveryCredential(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ reason, want string }{
		{"key fake-a is unknown", ""},
		{"key fake-b is unknown", ""},
		{`{"key":"fake\/c\u0026d"} is unknown`, ""},
		{strings.Repeat("word ", 60), ""},
		{"  Forbidden\n ", "Forbidden"},
		{"  Invalid\n API key. ", "Invalid API key"},
	} {
		if got := setup.SaidBy("Acme", c.reason, "fake-a", " fake-b ", "fake/c&d", "").Value; got != c.want {
			t.Errorf("SaidBy(%q) = %q, want %q", c.reason, got, c.want)
		}
	}
}

// AN UNUSABLE INPUT IS AN ErrUnusableInput carrying the sentence alone, which
// is what the surface answers as the request's fault.
func TestUnusableCarriesItsSentenceAndItsClass(t *testing.T) {
	t.Parallel()
	err := setup.Unusable("Enter both keys.")
	if !errors.Is(err, setup.ErrUnusableInput) || err.Error() != "Enter both keys." {
		t.Errorf("Unusable = %v (is %v)", err, errors.Is(err, setup.ErrUnusableInput))
	}
	wrapped := fmt.Errorf("probe: %w", err)
	if !errors.Is(wrapped, setup.ErrUnusableInput) {
		t.Error("a wrapped unusable input lost its class")
	}
	if !errors.Is(setup.NotCheckable("Acme", "secret"), setup.ErrNotCheckable) {
		t.Error("NotCheckable is not an ErrNotCheckable")
	}
	if errors.Is(setup.NotCheckable("Acme", "secret"), setup.ErrUnusableInput) {
		t.Error("a wiring fault reads as the request's fault")
	}
}
