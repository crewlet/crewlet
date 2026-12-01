package appstoreconnect

import (
	"bytes"
	"compress/gzip"
	"errors"
	"testing"

	"github.com/crewlet/crewlet/internal/growth"
)

// Every media type a read's shape gives is one the generic read reads, so a
// new type fails here, not at an agent. Mutation: drop one from mediaOf.
func TestEveryReadsMediaTypeIsRead(t *testing.T) {
	t.Parallel()
	for id, s := range readShapes() {
		if _, ok := mediaOf(s.accept); !ok {
			t.Errorf("%s answers %s, which the generic read does not read", id, s.accept)
		}
	}
}

// An answer no cut reads is shown only where its path names one app or owned
// resource, and only as its type. Mutation: show it on any path, or skip the
// type check, and a team-wide or unreadable answer reaches an agent.
func TestAnAnswerNoCutReadsIsShownOnlyForItsOwnResource(t *testing.T) {
	t.Parallel()
	for path, shown := range map[string]bool{
		"/v1/apps/111/perfPowerMetrics":                       true,
		"/v1/inAppPurchaseOfferCodeOneTimeUseCodes/C1/values": true,
		"/v1/perfPowerMetrics":                                false,
		"/v1/users/U1/perfPowerMetrics":                       false,
	} {
		m := made{op: growth.Operation{ID: "a_read"}, path: path}
		_, err := whole(m, mediaText, []byte("code\nA\n"))
		if (err == nil) != shown {
			t.Errorf("%s: whole answered %v, want shown %v", path, err, shown)
		}
	}
	if _, err := whole(made{path: "/v1/apps/111/perfPowerMetrics"}, mediaJSON, []byte("{")); err == nil {
		t.Error("an answer that is not JSON was shown as Apple's JSON")
	}
	if _, err := whole(made{path: "/v1/apps/111/perfPowerMetrics"}, mediaText, []byte{0xff, 0xfe}); err == nil {
		t.Error("an answer that is not text was shown as text")
	}
}

// A gzip bomb stops unzipping at the bound. Mutation: drop the bound, and the
// whole bomb is read into memory before its size is checked.
func TestAReportStopsUnzippingAtItsBound(t *testing.T) {
	t.Parallel()
	var member bytes.Buffer
	zw := gzip.NewWriter(&member)
	_, _ = zw.Write(make([]byte, 8<<20))
	_ = zw.Close()
	bomb := bytes.NewReader(bytes.Repeat(member.Bytes(), 2*maxReportBytes/(8<<20)))
	if _, err := unzipReport(bomb); !errors.Is(err, ErrReportTooLarge) {
		t.Fatalf("a report unzipping to twice the bound answered %v, want ErrReportTooLarge", err)
	}
	if bomb.Len() == 0 {
		t.Error("the bomb was unzipped whole before it was refused")
	}
}
