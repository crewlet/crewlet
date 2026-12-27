package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// A NODE'S PROGRAMS ARE PRINTED WITH WHOSE THEY ARE and what each takes, beneath what its whole machine does, and with what it
// can't show. What wasn't measured is said to be that, never to be nothing.
//
// Mutations: print a figure that isn't there as 0; leave out the rest, or what isn't shown; name an agent's program by its box.
func TestANodesProgramsArePrinted(t *testing.T) {
	t.Parallel()
	var answer, asked string
	server := httptest.NewServer(asEngine(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked = r.URL.EscapedPath()
		_, _ = w.Write([]byte(answer))
	})))
	defer server.Close()
	conf := bootstrapForURL(t, server.URL)
	local := time.Date(2026, 4, 1, 9, 0, 0, 0, time.UTC).Local().Format(time.DateTime)
	const since = `"since": "2026-04-01T09:00:00Z"`
	for name, tc := range map[string]struct{ answer, printed string }{
		"all of it": {`{"node": "node-b", "at": "2026-04-01T09:00:00Z", "seconds": 2.1, "cpu": {"cores": 4, "used": 3.5},
			"memory": {"total_bytes": 8589934592, "used_bytes": 7516192768}, "pressure": {"cpu": 0.42, "memory": 0.001, "io": 0.1},
			"programs": [
				{"name": "cc1plus", "of": "box", "box": "b1", "agent": "dana", "turn_id": "t1", "count": 4, ` + since + `, "cores": 3.2,
					"memory_bytes": 6442450944, "swapped_bytes": 1024, "waiting_for_disk": 2, "read_bytes_per_second": 0, "written_bytes_per_second": 2048},
				{"name": "node", "of": "box", "box": "b2", "check": "lint", "count": 1, ` + since + `, "cores": 0.1, "memory_bytes": 5,
					"swapped_bytes": 0, "waiting_for_disk": 0},
				{"name": "sh", "of": "box", "box": "b3", "count": 1, ` + since + `, "cores": 0, "memory_bytes": 5},
				{"name": "crewlet", "of": "engine", "count": 2, ` + since + `, "cores": 0.05, "memory_bytes": 5},
				{"name": "kworker", "of": "kernel", "count": 90, ` + since + `, "cores": 0, "memory_bytes": 0},
				{"name": "postgres", "of": "other", "user": "pg", "count": 9, ` + since + `}],
			"rest": {"programs": 80, "count": 130, "cores": 0.1, "memory_bytes": 1048576},
			"unseen": ["boxes", "other_users", "outside_this_container", "the_moon"]}`,
			"node-b over 2.1s until " + local + ", 3.50 of 4 processors busy, 7.0 GiB of 8.0 GiB of memory in use\n" +
				"Of that time, some work stood waiting for a processor 42% and a disk 10%.\n\n" +
				"CORES  MEMORY   SWAPPED  READ/S  WRITTEN/S  DISK WAITS  COUNT  PROGRAM           WHOSE         SINCE\n" +
				"3.20   6.0 GiB  1.0 KiB  0 B     2.0 KiB    2           4      cc1plus           dana, turn t1  " + local + "\n" +
				"0.10   5 B      0 B      -       -          0           1      node              check lint    " + local + "\n" +
				"0.00   5 B      -        -       -          -           1      sh                box b3        " + local + "\n" +
				"0.05   5 B      -        -       -          -           2      crewlet           crewlet       " + local + "\n" +
				"0.00   0 B      -        -       -          -           90     kworker           the kernel    " + local + "\n" +
				"-      -        -        -       -          -           9      postgres          user pg       " + local + "\n" +
				"0.10   1.0 MiB                                          130    80 more programs\n\n" +
				"What runs in its agents' containers isn't shown, or is listed as another user's.\n" +
				"Other users' programs aren't shown: this machine hides them from the user that Crewlet runs as.\n" +
				"node-b runs in a container, and what runs outside that isn't shown.\n" +
				"Not shown: the_moon.\n"},
		"a machine that isn't measured": {`{"node": "node-b", "at": "2026-04-01T09:00:00Z", "seconds": 2, "programs": []}`,
			"node-b over 2s until " + local + "\n\n" +
				"CORES  MEMORY  SWAPPED  READ/S  WRITTEN/S  DISK WAITS  COUNT  PROGRAM  WHOSE  SINCE\n"},
	} {
		answer = tc.answer
		out, stderr, err := cli(t, "fleet", "programs", "node b", conf)
		if fields(out) != fields(tc.printed) || err != nil || asked != "/fleet/programs/node%20b" {
			t.Errorf("%s, asked as %s, is printed as (%v):\n%s\nwant:\n%s\n%s", name, asked, err, out, tc.printed, stderr)
		}
	}
	answer = `{"node": "node-b", "new": [1]}`
	if out, _, err := cli(t, "fleet", "programs", "node-b", conf, "-json"); err != nil || !strings.Contains(out, `"new"`) {
		t.Errorf("a script is given %q (%v)", out, err)
	}
	asked = ""
	if _, _, err := cli(t, "fleet", "programs", "-config", conf); err == nil || asked != "" {
		t.Errorf("a command that names no node asks %q (%v)", asked, err)
	}
}

// fields is text with each run of spaces as one, which is how wide a table's columns are.
func fields(text string) string {
	lines := strings.Split(text, "\n")
	for i, line := range lines {
		lines[i] = strings.Join(strings.Fields(line), " ")
	}
	return strings.Join(lines, "\n")
}
