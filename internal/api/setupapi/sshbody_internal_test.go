package setupapi

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/iotest"

	"github.com/crewlet/crewlet/internal/api/httpjson"
)

// signedOut is what a body ends in where whoever sent it was signed out meanwhile
// (internal/api/auth).
type signedOut struct{}

func (signedOut) Error() string { return "signed out" }

func (signedOut) Answer(w http.ResponseWriter) {
	httpjson.Fail(w, http.StatusUnauthorized, httpjson.CodeInvalidToken)
}

// WHOEVER WAS SIGNED OUT WHILE THEY SENT A SERVER'S FIELDS IS TOLD SO, as with every other
// request.
//
// Mutation: answer it as a body that can't be read.
func TestWhoeverIsSignedOutWhileTheySendAServerIsToldSo(t *testing.T) {
	t.Parallel()
	rec := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodPost, "/", iotest.ErrReader(signedOut{}))
	if readSSHBody(rec, r, &struct{}{}) || rec.Code != http.StatusUnauthorized {
		t.Errorf("answered %d %s, want 401", rec.Code, rec.Body)
	}
}
