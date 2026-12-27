package executor

import (
	"fmt"
	"io"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/sandbox"
)

// A COLLECTED REQUEST RECORD STANDS FOR ONE VERSION OF ITS FILE: a Qwen Code
// chat file read short of the size its open found, or cut, or written over in
// place while the collection counted it, counts nothing, and under a cap says
// the cap went unheld, never a number that may join two versions of it. Grown
// in place, it is the start of a file its harness only appends to, and counts.
//
// Mutations, each red: leave out the check of the file after the read; accept a
// read short of the size; take an append for a change.
func TestACollectedRequestRecordStandsForOneVersionOfItsFile(t *testing.T) {
	t.Parallel()
	const requests, turnCap = 200, 500
	var record strings.Builder
	for i := range requests {
		fmt.Fprintf(&record, `{"uuid":"t%[1]d","type":"system","subtype":"ui_telemetry","systemPayload":`+
			`{"uiEvent":{"event.name":"qwen-code.api_response","response_id":"c%[1]d","subagent_task_name":"look"}}}`+"\n", i)
	}
	for _, c := range []struct {
		name    string
		during  func(b *sandbox.FakeSandbox, path string)
		short   bool
		changed bool
	}{
		{"read whole", nil, false, false},
		{"grown in place", func(b *sandbox.FakeSandbox, path string) {
			b.AppendInPlace(path, []byte(`{"type":"assistant"}`+"\n"))
		}, false, false},
		{"read short of its size", nil, true, true},
		{"cut while read", func(b *sandbox.FakeSandbox, path string) { b.TruncateInPlace(path, 100) }, false, true},
		{"written over in place", func(b *sandbox.FakeSandbox, path string) {
			b.RewriteInPlace(path, []byte(strings.Repeat(" ", 64)))
		}, false, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			b := sandbox.NewFakeSandbox("box-1")
			p := PathsFor(b)
			chat := p.QwenDir() + "/projects/proj/chats/9a8b7c6d-0000-4000-8000-000000000002.jsonl"
			b.Put(chat, record.String())
			b.Put(p.CountRecord(), chat+"\n0\n")
			b.Streams = func(path string, r io.Reader) io.Reader {
				if path != chat {
					return r
				}
				if c.short {
					return io.LimitReader(r, int64(record.Len()/2))
				}
				return &firstRead{r: r, then: func() {
					if c.during != nil {
						c.during(b, chat)
					}
				}}
			}
			got, err := New(QwenCode{}).collectedRecords(t.Context(), b, sandbox.RequestCount{}, turnCap)
			count, unheld, changed := got.count, got.unheld, got.unread == sandbox.WithheldChanged
			switch {
			case err != nil:
				t.Fatal(err)
			case changed != c.changed:
				t.Errorf("the collection said the record changed = %v, want %v (count %+v)", changed, c.changed, count)
			case c.changed && (count.Requests != 0 || !strings.Contains(unheld, "changed while it was counted")):
				t.Errorf("a record that changed while it was read counts %+v and says %q; want nothing counted and "+
					"the cap unheld", count, unheld)
			case !c.changed && (count.Requests != requests || unheld != ""):
				t.Errorf("a record read as one version counts %+v and says %q; want its %d requests", count, unheld,
					requests)
			}
		})
	}
}
