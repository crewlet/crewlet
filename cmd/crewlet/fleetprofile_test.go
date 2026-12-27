package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// WHAT A NODE'S ENGINE IS BUSY WITH IS PRINTED BY PLACES IN THE CODE: what took its processors, what others waited for, who
// waits, and what holds its memory, each with the sum that its places are part of.
//
// Mutations: leave out whose a place is, or what it was at; print a table of locks where nobody waited; say a limit that
// there is none of.
func TestWhatANodesEngineIsBusyWithIsPrinted(t *testing.T) {
	t.Parallel()
	var answer, asked string
	server := httptest.NewServer(asEngine(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked = r.URL.EscapedPath()
		_, _ = w.Write([]byte(answer))
	})))
	defer server.Close()
	conf := bootstrapForURL(t, server.URL)
	local := time.Date(2026, 4, 1, 9, 0, 0, 0, time.UTC).Local().Format(time.DateTime)
	for name, tc := range map[string]struct{ answer, printed string }{
		"all of it": {`{"node": "node-b", "at": "2026-04-01T09:00:00Z", "seconds": 5, "cores": 1.5, "cores_allowed": 4,
			"busy": [{"cores": 1.25, "path": ["tracker.(*Applier).run", "store.(*Tx).Exec"], "in": "database/sql.(*Tx).ExecContext"},
				{"cores": 0.05, "of": "net/http", "path": ["(*conn).serve"]}],
			"elsewhere_cores": 0.1, "collecting_cores": 0.1, "waited_to_run": {"half_ms": 0.02, "p99_ms": 12.5},
			"locks": {"waited_seconds": 4.5, "held": [{"waited_seconds": 4.2, "path": ["a.f"], "in": "sync.(*Mutex).Unlock"}]},
			"goroutines": {"count": 412, "states": {"select": 400}, "waiting": [
				{"count": 3, "state": "sync.Mutex.Lock", "longest_minutes": 90, "path": ["a.g"], "in": "sync.(*Mutex).Lock"},
				{"count": 300, "state": "select", "path": ["b.h"]}]},
			"memory": {"total_bytes": 1073741824, "live_bytes": 536870912, "collects_at_bytes": 805306368, "limit_bytes": 2147483648,
				"collections": 3, "allocated_bytes_per_second": 1048576, "holding": [{"bytes": 268435456, "path": ["c.i"]}]}}`,
			"node-b's engine over 5s until " + local + ": 1.50 of 4 processors busy\n" +
				"What was ready to run waited 0.02ms at most for a processor half of the time, and 12.5ms at most 99 times of 100.\n\n" +
				"CORES BUSY AT\n" +
				"1.250 tracker.(*Applier).run > store.(*Tx).Exec > database/sql.(*Tx).ExecContext\n" +
				"0.050 net/http: (*conn).serve\n" +
				"0.100 other places\n" +
				"0.100 collecting garbage\n\n" +
				"WAITED FOR A LOCK LET GO AT\n" +
				"4.200s a.f > sync.(*Mutex).Unlock\n" +
				"4.500s for every lock\n\n" +
				"GOROUTINES WAITING FOR LONGEST AT\n" +
				"3 sync.Mutex.Lock 1h 30m a.g > sync.(*Mutex).Lock\n" +
				"300 select - b.h\n" +
				"412 in all\n\n" +
				"MEMORY MADE AT\n" +
				"256.0 MiB c.i\n" +
				"512.0 MiB in all\n\n" +
				"The engine holds 1.0 GiB of the machine's memory and asked for 1.0 MiB a second. It collects garbage once 768.0 MiB are in use, " +
				"which it did 3 times meanwhile. It may take 2.0 GiB.\n"},
		"one that does nothing": {`{"node": "node-b", "at": "2026-04-01T09:00:00Z", "seconds": 5, "cores": 0, "cores_allowed": 4, "busy": [],
			"locks": {"waited_seconds": 0, "held": []}, "goroutines": {"count": 9, "waiting": []}, "memory": {"holding": []}}`,
			"node-b's engine over 5s until " + local + ": 0.00 of 4 processors busy\n\n" +
				"CORES BUSY AT\n0.000 other places\n0.000 collecting garbage\n\n" +
				"GOROUTINES WAITING FOR LONGEST AT\n9 in all\n\nMEMORY MADE AT\n0 B in all\n\n" +
				"The engine holds 0 B of the machine's memory and asked for 0 B a second. It collects garbage once 0 B are in use, " +
				"which it did 0 times meanwhile.\n"},
	} {
		answer = tc.answer
		out, stderr, err := cli(t, "fleet", "profile", "node b", conf)
		if fields(out) != fields(tc.printed) || err != nil || asked != "/fleet/profile/node%20b" {
			t.Errorf("%s, asked as %s, is printed as (%v):\n%s\nwant:\n%s\n%s", name, asked, err, out, tc.printed, stderr)
		}
	}
	answer = `{"node": "node-b", "new": [1]}`
	if out, _, err := cli(t, "fleet", "profile", "node-b", conf, "-json"); err != nil || !strings.Contains(out, `"new"`) {
		t.Errorf("a script is given %q (%v)", out, err)
	}
	asked = ""
	if _, _, err := cli(t, "fleet", "profile", "-config", conf); err == nil || asked != "" {
		t.Errorf("a command that names no node asks %q (%v)", asked, err)
	}
}
