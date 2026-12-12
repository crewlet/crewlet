package httpjson_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/api/httpjson"
	"github.com/crewlet/crewlet/internal/logging"
)

// EVERY REQUEST IS ANSWERED THE ID ITS LINES CARRY: the caller's where it is
// one token, a minted UUID for none or for anything else, and the handler's
// context holds the same id the header answers. Mutation: echo the sent header
// unchecked, and the forged rows answer it back.
func TestEveryRequestIsAnsweredTheIDItsLinesCarry(t *testing.T) {
	t.Parallel()
	var bound string
	h := httpjson.RequestIDs(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		bound = logging.RequestIDFrom(r.Context())
	}))
	for sent, kept := range map[string]bool{
		"0192f1a4-9b2d-7c03-a4e1-5f3b9d0c7a12": true,
		"edge.k3f9a1c0+/=":                     true,
		"":                                     false,
		"two words":                            false,
		"line\nlevel=ERROR msg=forged":         false,
	} {
		req := httptest.NewRequest(http.MethodGet, "/health", nil)
		if sent != "" {
			req.Header[httpjson.RequestIDHeader] = []string{sent}
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		answered := rec.Header().Get(httpjson.RequestIDHeader)
		if answered != bound {
			t.Errorf("%q: answered %q and bound %q", sent, answered, bound)
		}
		if kept && answered != sent {
			t.Errorf("%q: answered %q, want the caller's own", sent, answered)
		}
		if _, err := uuid.Parse(answered); !kept && err != nil {
			t.Errorf("%q: answered %q, want a minted UUID", sent, answered)
		}
	}
}
