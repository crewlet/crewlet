package googlecloud

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"testing"

	"github.com/crewlet/crewlet/internal/googleauth"
)

// A WRITE MAY HAVE LANDED unless its answer rules it out: Google refused it
// with a 4xx, the request never left, or the provisioner could not be acted
// as at all. Anything else, no answer included, settles as a write made.
//
// Mutation: count only a success, or a 5xx as refused, and its row reads
// unwritten.
func TestAWriteMayHaveLandedUnlessItsAnswerRulesItOut(t *testing.T) {
	t.Parallel()
	refused := func(status int) error {
		return fmt.Errorf("set the policy: %w", &googleauth.APIError{Status: status})
	}
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{"a success", nil, true},
		{"a 500", refused(http.StatusInternalServerError), true},
		{"a 503", refused(http.StatusServiceUnavailable), true},
		{"no answer", fmt.Errorf("googleauth: POST x: %w: %w", googleauth.ErrUnreached, context.DeadlineExceeded), true},
		{"an answer it could not read", errors.New("googleauth: read POST x: unexpected EOF"), true},
		{"a 400", refused(http.StatusBadRequest), false},
		{"a 403", refused(http.StatusForbidden), false},
		{"a 404", refused(http.StatusNotFound), false},
		{"a 409", refused(http.StatusConflict), false},
		{"a 429", refused(http.StatusTooManyRequests), false},
		{"a request never sent", fmt.Errorf("googleauth: POST x: %w: %w", googleauth.ErrUnsent, context.Canceled), false},
		{"the provisioner not reached", &googleauth.StageError{Stage: googleauth.StageFederation,
			Err: &googleauth.APIError{Status: http.StatusServiceUnavailable}}, false},
	}
	for _, c := range cases {
		if got := mayHaveLanded(c.err); got != c.want {
			t.Errorf("%s: may have landed %t, want %t", c.name, got, c.want)
		}
	}
}
