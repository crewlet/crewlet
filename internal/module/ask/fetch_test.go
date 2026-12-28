package ask

import (
	"errors"
	"net/http"
	"net/url"
	"reflect"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/module/deliver"
	"github.com/crewlet/crewlet/internal/module/host"
)

func noted() deliver.Delivery {
	return deliver.Delivery{
		Body:   []byte(`{"type":"note.added","note":{"id":12345678901234567890}}`),
		Header: http.Header{"X-Meter-Token": {"the-secret-of-the-hook"}, "X-Meter-Region": {"eu"}, "X-Other": {"1"}},
		Query:  url.Values{"try": {"2"}},
	}
}

// WHAT AN EVENT LEAVES OUT IS ASKED FOR WITH THE DELIVERY, as the vendor sent it but for what
// proved it, and the answer is read as the delivery is.
func TestAnEventsWordsAreFetched(t *testing.T) {
	b, asked := newBench(t), ""
	b.answering(DoFetch, `{"fetched":{"note":{"text":"Hello","lines":[{"count":12345678901234567890}]}}}`, func(q string) { asked = q })
	got, err := b.Fetch(t.Context(), 1, noted())
	if err != nil {
		t.Fatal(err)
	}
	const want = `"event":1,"delivery":{"headers":{"X-Meter-Region":"eu"},"query":{"try":"2"},"body":{"note":{"id":12345678901234567890},"type":"note.added"}}}`
	if !strings.HasPrefix(asked, `{"do":"fetch"`) || !strings.HasSuffix(asked, want) {
		t.Errorf("the question is\n%s\nand should end with\n%s", asked, want)
	}
	if read, _ := got.(map[string]any); !reflect.DeepEqual(read["note"].(map[string]any)["text"], "Hello") {
		t.Errorf("it fetched %v", got)
	}

	b.answering(DoFetch, `{"refused":{"said":"The space is closed to this account."}}`, nil)
	_, err = b.Fetch(t.Context(), 1, noted())
	if no, ok := errors.AsType[*Refused](err); !ok || no.Said != "The space is closed to this account." {
		t.Errorf("a vendor that won't tell is told apart by %v", err)
	}
	for name, event := range map[string]int{"the event that has all its words": 0, "one that the file does not have": 2} {
		if _, err := b.Fetch(t.Context(), event, noted()); err == nil || !strings.Contains(err.Error(), "looks anything up for") {
			t.Errorf("%s is asked about: %v", name, err)
		}
	}
}

// TestWhatIsNothingFetchedIsRefused names one answer for each rule about one, and holds that
// the question changes nothing at the vendor.
func TestWhatIsNothingFetchedIsRefused(t *testing.T) {
	for name, c := range map[string]struct{ said, want string }{
		"nothing at all":      {`{}`, "neither fetched, an object, nor refused"},
		"a list":              {`{"fetched":[]}`, "neither fetched, an object, nor refused"},
		"more than is read":   {`{"fetched":{"text":"` + strings.Repeat("a", MostFetched) + `"}}`, "more than 65536 bytes"},
		"a no without a word": {`{"refused":{"said":""}}`, "refuses without a word"},
		"something else":      {`{"fetched":{},"wakes":["ada"]}`, "not in the shape of one"},
	} {
		t.Run(name, func(t *testing.T) {
			b := newBench(t)
			b.answering(DoFetch, c.said, nil)
			_, err := b.Fetch(t.Context(), 1, noted())
			if no := failed(t, err); no.Reason != host.Broke || !strings.Contains(no.Why, c.want) {
				t.Errorf("it is %s: %s, want %q", no.Reason, no.Why, c.want)
			}
		})
	}
	b := newBench(t)
	var write error
	b.program["fetch"] = answering(&write, map[string]any{"fetched": map[string]any{}})
	if got, err := b.Fetch(t.Context(), 1, noted()); err != nil || got == nil || write == nil || b.requests() != "" {
		t.Errorf("an empty object is %v (%v), and a write is %v: %q", got, err, write, b.requests())
	}
}
