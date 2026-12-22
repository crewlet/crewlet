package executor

import (
	"encoding/json"
	"fmt"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/shellword"
)

// QWEN CODE'S DREAM SEARCHES THE SEAT'S EARLIER SESSIONS. It rewrites a
// project's notes as a turn ends, once five chat files of other sessions were
// written since the last one, and is told to grep them; a fresh box holds none.
// So a run whose dream may be due is handed the seat's sessions kept since,
// each chat file whole under this box's key with the time it was kept as its
// file time, and they go again once the run and its dream are over
// (code-sandbox.md, "Qwen Code's dream finds the seat's earlier sessions").
//
// ITS GATE HAS NO SETTING: scheduleDream takes both numbers as parameters its
// one caller never passes (read, 0.31.0's bundle), measured on 0.28.4 and
// 0.31.0 (testdata/qwen/<release>/dream/earlier.json).
const (
	// qwenDreamEvery is DEFAULT_AUTO_DREAM_MIN_HOURS: no dream starts sooner
	// after the last one, or after the last capacity dream.
	qwenDreamEvery = 24 * time.Hour

	// qwenDreamSessions is DEFAULT_AUTO_DREAM_MIN_SESSIONS: the chat files newer
	// than the last dream one takes, the run's own not counted.
	qwenDreamSessions = 5
)

// qwenProjectMeta is the project dream's state in the seat's stored set.
const qwenProjectMeta = qwenProjects + "/" + memoryKeyToken + "/meta.json"

var _ sessionSearcher = QwenCode{}

// sessionSearch is the sessions kept since the project's last dream, as the
// memory the launch restores says when that was, and none where no dream can
// start: one ran within [qwenDreamEvery], or when one last ran is not known. A
// run that passes that mark while it works leaves the dream to the next.
func (QwenCode) sessionSearch(memory *sandbox.HarnessMemory, now time.Time) sandbox.SessionSearch {
	if memory == nil {
		return sandbox.SessionSearch{None: "the seat's memory was not read, so when Qwen Code's dream last ran is not known"}
	}
	var meta struct {
		LastDreamAt       time.Time `json:"lastDreamAt"`
		LastCapacityDream struct {
			CompletedAt time.Time `json:"completedAt"`
		} `json:"lastCapacityDream"`
	}
	at := slices.IndexFunc(memory.Files, func(f sandbox.HarnessMemoryFile) bool { return f.Path == qwenProjectMeta })
	if at >= 0 {
		// One that does not read is a project never dreamed about, as Qwen reads it.
		if err := json.Unmarshal([]byte(memory.Files[at].Content), &meta); err != nil {
			meta.LastDreamAt, meta.LastCapacityDream.CompletedAt = time.Time{}, time.Time{}
		}
	}
	for _, ran := range []time.Time{meta.LastDreamAt, meta.LastCapacityDream.CompletedAt} {
		if !ran.IsZero() && now.Sub(ran) < qwenDreamEvery {
			return sandbox.SessionSearch{None: fmt.Sprintf("Qwen Code's dream last ran at %s, and it runs at most once in %d hours",
				ran.UTC().Format(time.RFC3339), int(qwenDreamEvery/time.Hour))}
		}
	}
	return sandbox.SessionSearch{After: meta.LastDreamAt, Fewest: qwenDreamSessions}
}

// searchesWriter is true of every release: the dream greps a chat file as text
// and parses none, where a continued one is bound to [qwenRelease].
func (QwenCode) searchesWriter(string) bool { return true }

// qwenSearched is the part of a run's script, once the session gate has settled
// the run's own session, that files the chat of each archive handed
// ([Paths.SessionSearched]) where the dream looks, by the helper's `place`: each
// named in [Paths.QwenPlaced] before it is there, and never over a chat the box
// holds. Each one not filed is in srch, with why, for the run's record. A box
// with no tar files none.
func qwenSearched(paths Paths, searched []sandbox.SearchedSession) string {
	var b strings.Builder
	line := func(format string, args ...any) { fmt.Fprintf(&b, format+"\n", args...) }
	line(`srch=`)
	if len(searched) == 0 {
		return b.String()
	}
	q := shellword.Quote
	in := paths.SessionStaging() + "/searched"
	line(`rm -rf %s`, q(in))
	var words strings.Builder
	for i, s := range searched {
		at, to := q(paths.SessionSearched(i)), q(in+"/"+s.Archive.SessionID)
		line(`{ mkdir -p %[2]s && tar -xzf %[1]s -C %[2]s; } < /dev/null > /dev/null 2>&1 || rm -rf %[2]s; rm -f %[1]s`, at, to)
		words.WriteString(" " + q(s.Archive.SessionID+":"+strconv.FormatInt(s.Kept.UnixMilli(), 10)))
	}
	line(`srch=$(node %s place %s %s %s%s < /dev/null) || echo "crewlet: the seat's earlier sessions could not all be handed to Qwen Code's dream" >&2`,
		q(paths.QwenHelper()), q(paths.QwenHelperConfig()), q(paths.QwenPlaced()), q(in), words.String())
	line(`rm -rf %s`, q(in))
	return b.String()
}

// qwenUnplace is the shell removing the chats [Paths.QwenPlaced] names, and
// then that record: as the run ends, after its dream, and by the clear before
// the next run for one killed first ([QwenCode.homeRestore]). Only what this
// box's runs placed goes, by name, since `~/.qwen` may be a link other boxes
// and a person's own Qwen Code write through too; so none is ever continued as
// the box's own session or listed as a person's. A line that is no
// `<key>/<id>` is passed over: the record is the run's to rewrite.
func qwenUnplace(paths Paths) string {
	rec := shellword.Quote(paths.QwenPlaced())
	return `if [ -f ` + rec + ` ] && [ ! -L ` + rec + ` ]; then u=; while IFS= read -r x; do case "$x" in ` +
		`*[!A-Za-z0-9/-]*|*/*/*|/*|*/) ;; */*) d=` + shellword.Quote(path.Join(paths.QwenDir(), "projects")) + `/"${x%%/*}"/chats; ` +
		`[ ! -d "$d" ] || { rm -rf -- "$d/${x#*/}.jsonl" "$d/${x#*/}.jsonl.placing" 2> /dev/null || ` +
		`{ chmod u+rwx -- "$d" 2> /dev/null; rm -rf -- "$d/${x#*/}.jsonl" "$d/${x#*/}.jsonl.placing"; } || u=1; } ;; esac; done < ` +
		rec + `; [ -z "$u" ] && rm -f ` + rec + `; fi`
}
