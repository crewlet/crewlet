package boxhelper_test

import (
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/browser/boxhelper/boxhelpertest"
)

// A PEER'S WORD REACHES A LOG CUT AT WORD_MAX: the method of a server's
// request the supervisor refuses, and of a notification it drops, is logged
// as its first WORD_MAX characters (common.mjs's, as the box's modules hold
// it), and so is the reason a supervisor refused a shim's hello, which the
// shim says on its stderr, the harness's log; so a broken or hostile peer
// writes no more of a word into either. Newest alone: the cut is the
// helper's.
//
// Mutations, each red: log either method whole; say the refusal's reason
// whole; cut any of the three at a number of its own.
func TestAPeersWordReachesALogCutAtWordMax(t *testing.T) {
	t.Parallel()
	box := boxhelpertest.Start(t, boxhelpertest.Newest(t), boxhelpertest.Options{Route: boxhelpertest.NoChromium})
	p := box.Probe(t)
	most := p.WordMax()
	word := strings.Repeat("w", most) + "_past"
	for _, tc := range []struct {
		kind    string
		message map[string]any
	}{
		{"request_refused", map[string]any{"jsonrpc": "2.0", "id": "s", "method": word, "params": map[string]any{}}},
		{"notification_dropped", map[string]any{"jsonrpc": "2.0", "method": word, "params": map[string]any{}}},
	} {
		got := edit(p, "server", tc.message)
		if n := len(got.Events); n == 0 || got.Events[n-1].Kind != tc.kind || got.Events[n-1].Method != word[:most] {
			t.Errorf("the server's %d-character method was logged as %+v, want %s with its first %d", len(word),
				got.Events, tc.kind, most)
		}
	}

	accept := listenAsSupervisor(t, box)
	shim := box.Shim(t, jobA)
	out := readLines(shim.Stdout)
	conn, in := accept()
	in.next(t, "the hello")
	say(t, conn, `{"crewlet":"browser-mcp","v":1,"ok":false,"refused":"`+word+`"}`)
	_ = conn.Close()
	out.end(t)
	if code, stderr := shim.Exited(t); code != 69 || !strings.Contains(stderr, "hello: "+word[:most]+"\n") {
		t.Errorf("a shim refused for a %d-character reason exited %d saying %q, want 69 saying its first %d",
			len(word), code, stderr, most)
	}
}
