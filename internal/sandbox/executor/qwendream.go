package executor

import (
	"encoding/json"
	"fmt"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/shellword"
)

// QWEN CODE'S DREAM SEARCHES THE SEAT'S EARLIER SESSIONS. It rewrites a
// project's notes as a turn ends, once five chat files of other sessions were
// written since the last one, and is told to grep them; a fresh box holds none.
// So a run whose dream may be due is handed the seat's sessions kept since the
// newest a dream was handed, each chat file whole under this box's key and a
// name of its own, dated when it was kept, and they go again once the run and
// its dream are over (code-sandbox.md, "Qwen Code's dream finds the seat's earlier sessions").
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

// qwenProjectMeta is the project dream's state in the seat's stored set, but
// with local memory on ([qwenLocalMeta]).
const qwenProjectMeta = qwenProjects + "/" + memoryKeyToken + "/meta.json"

// qwenDreamFile is Crewlet's own record of what the seat's dreams were handed
// ([qwenDream]), under the box's home: a scope of the memory's own, so the next
// launch reads it whichever box this one ran in, and outside Qwen Code's
// directories, so nothing of Qwen Code's reads it.
const qwenDreamFile = ".crewlet-qwen-dream.json"

// qwenDream is [qwenDreamFile]. NOT READ OFF THE DREAM'S OWN TIME: what other
// boxes kept between a run's launch and its dream was handed to nobody, and a
// dream that never comes leaves that time where it was.
type qwenDream struct {
	// Through is when the newest session a run that then dreamed was handed was
	// kept: every one kept later is still to be handed.
	Through time.Time `json:"through,omitzero"`

	// Handed is the last launch that handed any, until a dream follows it.
	Handed *qwenHanded `json:"handed,omitempty"`
}

// qwenHanded is one launch that handed its run sessions: when, when the newest
// of them was kept, the run's own session, and the project's last dream before
// it, which a dream since moves.
type qwenHanded struct {
	At      time.Time `json:"at"`
	Through time.Time `json:"through"`
	Session string    `json:"session"`
	Before  time.Time `json:"before,omitzero"`
}

// qwenDreamed is when the project's dream and capacity dream last ran, and the
// session each ran in, "" where Qwen Code named none.
type qwenDreamed struct {
	full, capacity     time.Time
	fullIn, capacityIn string
}

// in reports whether session is one of the two.
func (d qwenDreamed) in(session string) bool {
	return session != "" && (session == d.fullIn || session == d.capacityIn)
}

// qwenDreamState is what memory says of the seat's dreams, a file that does not
// read taken as none, as Qwen Code takes its own. Where a dream has run since
// the last launch that handed any, that launch is settled: what it handed was
// searched only if its own session is the one that dreamed. env says whether
// local memory is on, whose dreams keep a state of their own (measured on
// 0.28.4 and 0.31.0): a launch reads the one its run's dream will.
func qwenDreamState(memory *sandbox.HarnessMemory, env map[string]string) (qwenDreamed, qwenDream) {
	read := func(at string, into any) bool {
		i := slices.IndexFunc(memory.Files, func(f sandbox.HarnessMemoryFile) bool { return f.Path == at })
		return i >= 0 && json.Unmarshal([]byte(memory.Files[i].Content), into) == nil
	}
	var meta struct {
		LastDreamAt        time.Time `json:"lastDreamAt"`
		LastDreamSessionID string    `json:"lastDreamSessionId"`
		LastCapacityDream  struct {
			CompletedAt time.Time `json:"completedAt"`
			SessionID   string    `json:"sessionId"`
		} `json:"lastCapacityDream"`
	}
	var ran qwenDreamed
	at := qwenProjectMeta
	if qwenVariableOn(env, "QWEN_CODE_MEMORY_LOCAL") {
		at = qwenLocalMeta
	}
	if read(at, &meta) {
		ran = qwenDreamed{full: meta.LastDreamAt, capacity: meta.LastCapacityDream.CompletedAt,
			fullIn: meta.LastDreamSessionID, capacityIn: meta.LastCapacityDream.SessionID}
	}
	var state qwenDream
	if !read(qwenDreamFile, &state) {
		return ran, qwenDream{}
	}
	if h := state.Handed; h != nil && !ran.full.Equal(h.Before) {
		if h.Session != "" && meta.LastDreamSessionID == h.Session {
			state.Through = h.Through
		}
		state.Handed = nil
	}
	return ran, state
}

var _ sessionSearcher = QwenCode{}

// sessionSearch is the sessions kept since the newest one a dream was handed,
// and none where no dream can start or none would come: one ran within
// [qwenDreamEvery], the last launch that handed any within it brought none, when
// one last ran is not known, or the run goes on with the session that dreamed
// last, in which Qwen Code never dreams twice running (measured on 0.28.4 and
// 0.31.0). NOR WHERE IT WAITS FOR STRUCTURED RECALL ([qwenNotesWaiting]), unknown
// where a home's own settings turn that on: said first, with how many notes wait,
// since a number that stays the same is how one never rewritten is seen. In a
// checkout with local memory on, those counted are the seat's, which that box does
// not hold ([memoryLaunch.InCheckout]): it is told only once the box is made, and so
// is its home, a container's until then.
// Handed some anyway, a run holds them back a day from one whose dream can come.
func (QwenCode) sessionSearch(memory *sandbox.HarnessMemory, env map[string]string, continuing string,
	now time.Time) sandbox.SessionSearch {
	if memory == nil {
		return sandbox.SessionSearch{None: "the seat's memory was not read, so when Qwen Code's dream last ran is not known"}
	}
	if n := len(qwenNotesWaiting(memory, env, sandbox.DefaultHome).Project); n > 0 {
		return sandbox.SessionSearch{None: fmt.Sprintf("Qwen Code's structured recall is still to rewrite %d of the project's notes, "+
			"and its dream waits until none is left", n)}
	}
	const hours = int(qwenDreamEvery / time.Hour)
	ran, state := qwenDreamState(memory, env)
	for _, at := range []time.Time{ran.full, ran.capacity} {
		if !at.IsZero() && now.Sub(at) < qwenDreamEvery {
			return sandbox.SessionSearch{None: fmt.Sprintf("Qwen Code's dream last ran at %s, and it runs at most once in %d hours",
				at.UTC().Format(time.RFC3339), hours)}
		}
	}
	if ran.in(continuing) {
		return sandbox.SessionSearch{None: "the run continues the session Qwen Code's dream last ran in, and it runs in another next"}
	}
	// A time ahead of now is no launch's: the file is the run's to rewrite.
	if h := state.Handed; h != nil && !h.At.After(now) && now.Sub(h.At) < qwenDreamEvery {
		return sandbox.SessionSearch{None: fmt.Sprintf("the launch at %s handed Qwen Code's dream the seat's earlier sessions "+
			"and no dream followed, so none are handed for %d hours", h.At.UTC().Format(time.RFC3339), hours)}
	}
	if state.Through.After(now) {
		state.Through = time.Time{}
	}
	return sandbox.SessionSearch{Kept: executorkeep.SearchedKept{After: state.Through}, Fewest: qwenDreamSessions,
		ForLater: true}
}

// searchesWriter is true of every release: the dream greps a chat file as text
// and parses none, where a continued one is bound to [qwenRelease].
func (QwenCode) searchesWriter(string) bool { return true }

// qwenSearched is the part of a run's script, once the session gate has settled
// the run's own session, that files the chat of each archive handed
// ([Paths.SessionSearched]) where the dream looks, by the helper's `place`, and
// writes [qwenDreamFile]. Each one not filed is in srch, with why, for the
// run's record; where the helper fails, that is every one, and any it had filed
// goes again. A box with no tar files none.
//
// THE FILE TIME IS NEVER BEFORE THE LAST DREAM: the dream counts a file only
// past it, one dated a second later among them and one dated at it not (measured
// on 0.28.4 and 0.31.0), and one with a baseline is told to search only those
// (0.31.0), so a session kept before it that no dream was handed is dated just
// past it.
func qwenSearched(paths Paths, session Session, memory *sandbox.HarnessMemory, env map[string]string,
	searched []sandbox.SearchedSession) string {
	var b strings.Builder
	line := func(format string, args ...any) { fmt.Fprintf(&b, format+"\n", args...) }
	line(`srch=`)
	var ran qwenDreamed
	var state qwenDream
	if memory != nil {
		ran, state = qwenDreamState(memory, env)
	}
	if len(searched) == 0 {
		// THIS SESSION WAS HANDED SOME BY AN EARLIER RUN OF IT, and none now: a
		// dream it brings now searched none of them.
		if h := state.Handed; h != nil && session.Continues && h.Session == session.ID {
			h.Session = ""
			line(`if [ "$k" = yes ]; then %s; fi`, qwenDreamWrite(paths, state))
		}
		return b.String()
	}
	q := shellword.Quote
	in := paths.SessionStaging() + "/searched"
	line(`rm -rf %s`, q(in))
	var words, none strings.Builder
	var newest time.Time
	for i, s := range searched {
		at, to := q(paths.SessionSearched(i)), q(in+"/"+s.Archive.SessionID)
		line(`{ mkdir -p %[2]s && tar -xzf %[1]s -C %[2]s; } < /dev/null > /dev/null 2>&1 || rm -rf %[2]s; rm -f %[1]s`, at, to)
		if s.Kept.After(newest) {
			newest = s.Kept
		}
		dated := s.Kept
		if past := ran.full.Add(time.Second); !ran.full.IsZero() && dated.Before(past) {
			dated = past
		}
		words.WriteString(" " + q(s.Archive.SessionID+":"+strconv.FormatInt(dated.UnixMilli(), 10)))
		none.WriteString(s.Archive.SessionID + ":" + string(executorkeep.SearchedNotTaken) + " ")
	}
	line(`dh=$s; srch=$(node %s place %s %s %s%s < /dev/null) || { dh= srch=%s; %s; `+
		`echo "crewlet: the seat's earlier sessions could not be handed to Qwen Code's dream" >&2; }`,
		q(paths.QwenHelper()), q(paths.QwenHelperConfig()), q(paths.QwenPlaced()), q(in), words.String(),
		q(none.String()), qwenUnplace(paths))
	line(`rm -rf %s`, q(in))
	state.Handed = &qwenHanded{At: qwenDreamNow, Through: newest, Session: qwenDreamSession, Before: ran.full}
	line(`%s`, qwenDreamWrite(paths, state))
	return b.String()
}

// qwenDreamNow and qwenDreamSession stand in a written [qwenDream] for what
// only the run's script knows: the time, and the session it handed them to.
var qwenDreamNow = time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)

const qwenDreamSession = "@session@"

// qwenDreamWrite is the shell writing state to [qwenDreamFile], whole or not at
// all, [qwenDreamNow] the time and [qwenDreamSession] the script's dh. Best
// effort: without it the next launch hands the same sessions again.
func qwenDreamWrite(paths Paths, state qwenDream) string {
	body, err := json.Marshal(state)
	if err != nil {
		return ":" // a time past year 9999, which no log holds
	}
	word := shellword.Quote(string(body))
	word = strings.Replace(word, qwenDreamNow.Format(time.RFC3339), `'"$(date -u +%Y-%m-%dT%H:%M:%SZ)"'`, 1)
	word = strings.Replace(word, qwenDreamSession, `'"$dh"'`, 1)
	next, at := shellword.Quote(paths.QwenDreamNext()), shellword.Quote(paths.Home+"/"+qwenDreamFile)
	return `printf '%s\n' ` + word + ` 2> /dev/null > ` + next + ` && mv -f ` + next + ` ` + at + ` || rm -f ` + next
}

// qwenUnplace is the shell removing the chats [Paths.QwenPlaced] names, and
// then that record: as the run ends, after its dream, and by the clear before
// the next run for one killed first ([QwenCode.homeRestore]); a direct box
// reclaimed first is swept by its host ([sandbox.PlacedRecord]). Only what this
// box's runs placed goes, by name, since `~/.qwen` may be a link other boxes
// and a person's own Qwen Code write through too; the name is enough, a random
// uuid made for that one copy. A line that names no chat of the store is passed
// over: the record is the run's to rewrite. IT NEVER FAILS, and says what stays.
//
// THE RECORD GOES ONCE EVERY CHAT IS KNOWN GONE, removed or its directory gone from
// the home: behind a link, one not there now may be back, its chats in it.
func qwenUnplace(paths Paths) string {
	rec := shellword.Quote(paths.QwenPlaced())
	return homeInsideShell(paths.Home) + `if [ -f ` + rec + ` ] && [ ! -L ` + rec + ` ]; then u=; while read -r x f; do ` +
		`x=${f#.qwen/projects/}; x=${x%%/*}; y=${f##*/}; y=${y%.jsonl}; ` +
		`case "$x/$y" in *[!A-Za-z0-9/-]*|*/*/*|/*|*/) continue ;; esac; [ "$f" = ".qwen/projects/$x/chats/$y.jsonl" ] || continue; ` +
		`d=` + shellword.Quote(path.Join(paths.QwenDir(), "projects")) + `/$x/chats; ` +
		`if [ -d "$d" ] && [ -x "$d" ]; then rm -rf -- "$d/$y.jsonl" "$d/$y.jsonl.placing" 2> /dev/null && continue; ` +
		`elif [ ! -d "$d" ] && crinhome "$d"; then continue; fi; ` +
		`u=1; echo "crewlet: an earlier session of the seat placed for Qwen Code's dream could not be removed: $d/$y.jsonl" >&2; ` +
		`done < ` + rec + `; [ -n "$u" ] || rm -f ` + rec + ` || :; fi`
}
