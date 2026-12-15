package store_test

import (
	"database/sql"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/store"
)

func TestTimeEncodingRoundTrips(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		in   time.Time
	}{
		{"utc", time.Date(2026, 4, 1, 12, 0, 0, 123456000, time.UTC)},
		{"offset", time.Date(2026, 4, 1, 14, 0, 0, 0, time.FixedZone("CEST", 2*3600))},
		{"epoch", time.Unix(0, 0).UTC()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := store.DecodeTime(store.EncodeTime(tc.in))
			if !got.Equal(tc.in) {
				t.Fatalf("round trip: %v -> %v", tc.in, got)
			}
			if got.Location() != time.UTC {
				t.Fatalf("decoded in %v, want UTC", got.Location())
			}
		})
	}
}

// TestTimeEncodingOrdersAcrossZones is the reason the columns are integers.
// The same instant written with an explicit offset and written naive compares
// differently as text — which silently interleaves rows a reader is paging
// through — and identically as microseconds.
func TestTimeEncodingOrdersAcrossZones(t *testing.T) {
	t.Parallel()
	utc := time.Date(2026, 4, 1, 12, 0, 0, 0, time.UTC)
	sameInstantElsewhere := utc.In(time.FixedZone("UTC+2", 2*3600))
	if store.EncodeTime(utc) != store.EncodeTime(sameInstantElsewhere) {
		t.Fatal("one instant encoded two ways")
	}
	earlier := utc.Add(-time.Minute)
	if store.EncodeTime(earlier) >= store.EncodeTime(sameInstantElsewhere) {
		t.Fatal("encoding does not preserve order across zones")
	}
}

func TestNullBoundary(t *testing.T) {
	t.Parallel()
	if store.NullText("") != nil {
		t.Error(`NullText("") must send NULL: SQL treats NULLs as distinct, ` +
			`which is what makes an unconstrained row unconstrained`)
	}
	if store.NullText("k") != any("k") {
		t.Error("NullText passed a real value through wrong")
	}
	if got := store.Text(sql.NullString{}); got != "" {
		t.Errorf("Text(NULL) = %q, want the Go zero value", got)
	}
	if got := store.Text(sql.NullString{String: "k", Valid: true}); got != "k" {
		t.Errorf("Text = %q", got)
	}
	if store.NullTime(time.Time{}) != nil {
		t.Error("the zero time means never; it must not encode as year 1")
	}
	if !store.TimeAt(sql.NullInt64{}).IsZero() {
		t.Error("TimeAt(NULL) must be the zero time")
	}
	at := time.Date(2026, 4, 1, 12, 0, 0, 0, time.UTC)
	if got := store.TimeAt(sql.NullInt64{Int64: store.EncodeTime(at), Valid: true}); !got.Equal(at) {
		t.Errorf("TimeAt = %v, want %v", got, at)
	}
}
