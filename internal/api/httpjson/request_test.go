package httpjson_test

import (
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/crewlet/crewlet/internal/api/httpjson"
)

// A VERSION IS READ OFF If-Match IN ONE WAY: as an ETag of ours carries it, with the
// quotes or without. Where the header wasn't sent the write is `428`, and where it is no
// version `400`, both `bad_if_match` in the route's own words: whoever wrote `*` is told
// that it is no version, never that they sent none. Mutation: answer both alike, let
// `"0"` pass for the version of something that is there, or read past what an int holds.
func TestAVersionIsReadOffIfMatchInOneWay(t *testing.T) {
	t.Parallel()
	for header, want := range map[string]struct {
		version uint64
		status  int
	}{
		`"7"`: {7, http.StatusOK}, "7": {7, http.StatusOK}, ` "7" `: {7, http.StatusOK},
		"": {0, http.StatusPreconditionRequired}, "*": {0, http.StatusBadRequest},
		`"0"`: {0, http.StatusBadRequest}, `""`: {0, http.StatusBadRequest}, `W/"7"`: {0, http.StatusBadRequest},
		`"7", "8"`: {0, http.StatusBadRequest}, `"-7"`: {0, http.StatusBadRequest},
		`"9223372036854775807"`: {math.MaxInt64, http.StatusOK}, `"9223372036854775808"`: {0, http.StatusBadRequest},
	} {
		r := httptest.NewRequest(http.MethodDelete, "/thing", nil)
		if header != "" {
			r.Header.Set("If-Match", header)
		}
		w := httptest.NewRecorder()
		version, ok := httpjson.IfMatch(w, r, "Send the thing's version.")
		if version != want.version || ok != (want.status == http.StatusOK) || w.Code != want.status {
			t.Errorf("If-Match: %s was read as %d, %t and answered %d, want %d and %d", header, version, ok, w.Code,
				want.version, want.status)
		}
		if ok {
			continue
		}
		var said map[string]string
		if err := json.Unmarshal(w.Body.Bytes(), &said); err != nil || said["error"] != "bad_if_match" ||
			said["detail"] != "Send the thing's version." {
			t.Errorf("If-Match: %s was answered %s (%v)", header, w.Body, err)
		}
	}
}
