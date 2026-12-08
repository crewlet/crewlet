package auth_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/api/auth"
	"github.com/crewlet/crewlet/internal/api/httpjson"
	"github.com/crewlet/crewlet/internal/iam/session"
)

// A GET THAT RECORDS ITS READER REFUSES A COOKIE THAT NAMES NONE.
//
// A seat's browser stream is a GET recorded in its reader's name, and the
// session cookie rides every request to this origin, a navigation, a link or
// an image from a page elsewhere included, none of which sets a header. So it
// is refused `403 csrf_origin` unless it names its reader in the header, as
// the dashboard does, under either spelling of the cookie: a handshake's
// reader parameter may refuse a request, never admit one. A bearer is sent
// only by a client holding it, and no credential is the guard's to answer.
// Mutations: read the bearer as a cookie, read one spelling of the cookie, or
// take a handshake's parameter as its reader, and a request is answered as
// the other kind.
func TestAGETThatRecordsItsReaderRefusesACookieThatNamesNone(t *testing.T) {
	t.Parallel()
	c := csrfFixture(t)
	handshake := map[string]string{"Upgrade": "websocket", "Connection": "Upgrade"}
	for _, tc := range []struct {
		name    string
		cookie  string
		query   string
		headers map[string]string
		refused bool
	}{
		{"the session cookie, naming no reader", session.CookieBaseName, "", nil, true},
		{"the https cookie, naming no reader", session.HostCookieName, "", nil, true},
		{"the session cookie, naming its reader", session.CookieBaseName, "",
			map[string]string{httpjson.ReaderHeader: uuid.NewString()}, false},
		{"the session cookie on a handshake naming its reader in its URL alone", session.CookieBaseName,
			"?" + auth.ReaderParam + "=" + uuid.NewString(), handshake, true},
		{"a bearer, naming no reader", "", "", map[string]string{"Authorization": "Bearer crw_x"}, false},
		{"no credential", "", "", nil, false},
	} {
		req := httptest.NewRequest(http.MethodGet, "/executors/t1/browser/frames"+tc.query, nil)
		for k, v := range tc.headers {
			req.Header.Set(k, v)
		}
		if tc.cookie != "" {
			req.AddCookie(&http.Cookie{Name: tc.cookie, Value: "s"})
		}
		rec := httptest.NewRecorder()
		refused := c.RefuseUnnamedReader(rec, req)
		var body map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &body)
		switch {
		case refused != tc.refused:
			t.Errorf("%s: refused %v, want %v", tc.name, refused, tc.refused)
		case refused && (rec.Code != http.StatusForbidden || body["error"] != string(httpjson.CodeCSRFOrigin)):
			t.Errorf("%s: answered %d %v, want 403 csrf_origin", tc.name, rec.Code, body)
		case !refused && rec.Body.Len() != 0:
			t.Errorf("%s: passed and wrote %q", tc.name, rec.Body.String())
		}
	}
}
