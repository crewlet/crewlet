package executor

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/shellword"
)

// A GROK BUILD RUN'S REQUESTS ARE COUNTED OFF ITS SESSION'S usage.json
// ([Grok.storeRequests]): 2.0.15's stream prints a zero `usage` line before
// each response's calls and one total a turn, so its lines count no requests.
// session.modelCalls does, a subagent's included, but is WRITTEN ONCE A TURN
// ENDS, 0.16 s after its last answer and never while it runs (measured,
// sampled every 50 ms): a live count shows a turn's requests once it ends, and
// Grok's own --max-turns holds the cap meanwhile. Added where the session
// keeps a trace: a new session's title request (none on a resume), and one
// request a compaction grok-session-tally counts (one made three, measured),
// so the count stays at or under what the run made. A turn SIGTERM ends
// records no call (measured: 0).

// grokRunStart is the part of a run's script that records where the run
// begins in its session, for its count ([Paths.GrokRunStart]): the session's
// id, its usage.json and grok-session-tally as they stand, and `new` where the
// run starts the session.
func grokRunStart(paths Paths) string {
	q := shellword.Quote
	start := q(paths.GrokRunStart())
	return `rm -rf ` + start + ` && mkdir -p ` + start + ` && { [ "$sf" = -r ] || echo new > ` + start + `/new; } && ` +
		`x=` + q(paths.GrokSessions()) + `/"$s" && { [ ! -f "$x/usage.json" ] || cp "$x/usage.json" ` + start + `/usage.json; } && ` +
		`{ [ ! -f "$x/grok-session-tally" ] || cp "$x/grok-session-tally" ` + start + `/tally.json; } && ` +
		`printf '%s\n' "$s" > ` + start + `/session || echo 'crewlet: where the run began in its session was not recorded, so its requests are counted at its end alone' >&2` + "\n"
}

// grokUsageFile is what the count reads of a session's usage.json.
type grokUsageFile struct {
	Session struct {
		ModelCalls int `json:"modelCalls"`
	} `json:"session"`
}

// grokTally is what the count reads of a session's grok-session-tally.
type grokTally struct {
	Compactions int `json:"compactions"`
}

// storeRequests implements [storeCounted]: the requests the run's session
// records past where the run began, as the note above says; ok is false until
// the script has recorded where it began. Reads of the box's files, no exec.
func (Grok) storeRequests(ctx context.Context, box sandbox.Sandbox, paths Paths) (int, bool, error) {
	start := paths.GrokRunStart()
	raw, err := box.ReadFile(ctx, start+"/session")
	if err != nil {
		return 0, false, fmt.Errorf("executor: reading where the run began in its Grok Build session: %w", err)
	}
	session := strings.TrimSpace(string(raw))
	if !sandbox.ValidSessionID(session) {
		return 0, false, nil
	}
	read := func(file string, into any) error {
		b, err := box.ReadFile(ctx, file)
		switch {
		case err != nil:
			return fmt.Errorf("executor: reading %s to count the run's requests: %w", file, err)
		case len(b) == 0:
			return nil
		}
		if err := json.Unmarshal(b, into); err != nil {
			return fmt.Errorf("executor: %s does not read as Grok Build 2.0.15 writes it: %w: %w", file, errStoreAnswer, err)
		}
		return nil
	}
	dir := paths.GrokSessions() + "/" + session
	var before, now grokUsageFile
	var tallied, tally grokTally
	for file, into := range map[string]any{start + "/usage.json": &before, dir + "/usage.json": &now,
		start + "/tally.json": &tallied, dir + "/grok-session-tally": &tally} {
		if err := read(file, into); err != nil {
			return 0, false, err
		}
	}
	n := max(now.Session.ModelCalls-before.Session.ModelCalls, 0)
	if n > 0 {
		fresh, err := box.ReadFile(ctx, start+"/new")
		if err != nil {
			return 0, false, fmt.Errorf("executor: reading whether the run started its Grok Build session: %w", err)
		}
		if len(fresh) > 0 {
			n++
		}
	}
	return n + max(tally.Compactions-tallied.Compactions, 0), true, nil
}

// grokMemoryWritten is the part of a run's script that marks its stream
// ([grokMemoryMark]) where the run wrote under ~/.grok/memory-v2 anyway:
// `--no-memory` keeps memory-v2 off unless a requirements.toml turns it on,
// and then its capture requests are in no count, so the run's figure is short
// ([grokEvents.spendGap]). A file newer than where the run began is the run's;
// where that was not recorded, any file is, since a figure said to be short
// when it is whole misleads less than the reverse. Before the main record's
// mark, after which every line is the record's.
func grokMemoryWritten(paths Paths) string {
	q := shellword.Quote
	return fmt.Sprintf(`gm=%[1]s/memory-v2; if [ -d "$gm" ]; then if [ -f %[2]s ]; then gf=$(find "$gm" -type f -newer %[2]s 2> /dev/null | head -n 1); else gf=$(find "$gm" -type f 2> /dev/null | head -n 1); fi; [ -z "$gf" ] || printf '\n%%s\n' %[3]s; fi
`, q(paths.GrokHome()), q(paths.GrokRunStart()+"/session"), q(`{"type":"`+grokMemoryMark+`"}`))
}
