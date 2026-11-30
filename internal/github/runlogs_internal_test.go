package github

import (
	"archive/zip"
	"bytes"
	"errors"
	"strings"
	"testing"
)

// The text a log archive unpacks to is bounded across its files, which is
// what stops a zip bomb: a search that reaches the bound without finding the
// literal is refused, never answered "not found", and an empty literal, which
// every log holds, is refused too.
func TestALogSearchStopsAtItsTextBound(t *testing.T) {
	t.Parallel()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, f := range []struct{ name, body string }{
		{"1_Set up job.txt", strings.Repeat("a", 100)},
		{"2_Build.txt", strings.Repeat("b", 100) + "needle"},
	} {
		w, err := zw.Create(f.name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(f.body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		text  string
		limit int64
		found bool
		err   error
	}{
		{"needle", 206, true, nil},
		{"needle", 204, false, ErrLogsTooLarge},
		{"absent", 206, false, nil},
		{"absent", 205, false, ErrLogsTooLarge},
	} {
		found, err := logsContain(buf.Bytes(), c.text, c.limit)
		if found != c.found || !errors.Is(err, c.err) {
			t.Errorf("logsContain(%q, %d) = %v, %v; want %v, %v", c.text, c.limit, found, err, c.found, c.err)
		}
	}
	if found, err := logsContain(buf.Bytes(), "", 1000); found || err == nil {
		t.Errorf("an empty literal = %v, %v; want refused", found, err)
	}
}
