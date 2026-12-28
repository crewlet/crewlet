package harnesscheck

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/crewlet/crewlet/internal/sandbox"
)

// asksAtOnce has the agent leave a shell running, and holds the engine to being
// asked about it while it runs: a harness that waits for it first, or tells its
// agent anything before the engine does, asks late and of nothing. JUDGED BY WHAT
// THE FIRST REPORT LISTS, never by how long it took: the shell is over by the time
// a harness that waited reports.
//
// Mutation: have the runner leave its harness's own wait on, and it goes red on a
// release that has one.
func (f *fact) asksAtOnce(t *testing.T) {
	var mu sync.Mutex
	var first *int
	hold := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var report struct {
			Working bool              `json:"working"`
			Work    []json.RawMessage `json:"work"`
		}
		err := json.NewDecoder(r.Body).Decode(&report)
		mu.Lock()
		if err == nil && !report.Working && first == nil {
			first = new(len(report.Work))
		}
		mu.Unlock()
		_, _ = io.WriteString(w, `{"do":"end","why":"chosen"}`)
	}))
	defer hold.Close()
	c := f.check
	run := c.run(t, c.box(t), "held", sandbox.RunRequest{Brief: leaveBrief, Hold: hold.URL + "/mcp/check/hold"})
	f.ended(run, leaveAnswer)
	mu.Lock()
	defer mu.Unlock()
	switch asked := run.agentRequests(); {
	case first == nil:
		f.broke("a run that left a shell running never asked what becomes of it")
	case *first == 0:
		f.broke("a run that left a shell running first asked once that had ended: its harness waited for it itself")
	case asked != 2:
		f.broke("a run that left a shell running made %d requests before it ended, want the command and the answer", asked)
	}
}
