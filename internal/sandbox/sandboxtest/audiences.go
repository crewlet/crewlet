package sandboxtest

import (
	"context"
	"slices"
	"strings"

	"github.com/crewlet/crewlet/internal/sandbox"
)

// Audiences is a [sandbox.AudienceResolver] for a case whose subject is not how
// the chart resolves a label: each run's question is for the seats its label
// lists, split at commas. The word [ToAdministrators] among them puts it to every
// administrator as well, and [AsFallback] says they are not whom it named.
type Audiences struct {
	// Administrators are the seats whose holder is one.
	Administrators []string
	// Unreadable is what AudienceOf and Administers answer while it is set.
	Unreadable error
}

// The words of a label [Audiences] reads as other than a seat.
const (
	ToAdministrators = "administrators"
	AsFallback       = "fallback"
)

var _ sandbox.AudienceResolver = Audiences{}

// AudienceOf implements [sandbox.AudienceResolver].
func (a Audiences) AudienceOf(run sandbox.PendingRun) (sandbox.Audience, error) {
	if a.Unreadable != nil {
		return sandbox.Audience{}, a.Unreadable
	}
	var out sandbox.Audience
	if run.EngineAnswers() {
		return out, nil
	}
	for word := range strings.SplitSeq(run.Audience, ",") {
		switch word = strings.TrimSpace(word); word {
		case "":
		case ToAdministrators:
			out.Administrators = true
		case AsFallback:
			out.Fallback = true
		default:
			out.Handles = append(out.Handles, word)
		}
	}
	return out, nil
}

// Administers implements [sandbox.AudienceResolver].
func (a Audiences) Administers(_ context.Context, seat string) (bool, error) {
	return a.Unreadable == nil && slices.Contains(a.Administrators, seat), a.Unreadable
}

// MayAnswer implements [sandbox.AudienceResolver]: every seat's holder may.
func (a Audiences) MayAnswer(context.Context, sandbox.PendingRun, string) (bool, error) {
	return a.Unreadable == nil, a.Unreadable
}
