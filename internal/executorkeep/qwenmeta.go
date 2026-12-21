package executorkeep

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
)

// QwenMemoryMeta is Qwen Code's memory metadata, each project's
// `projects/<key>/meta.json` and the memory base's `user-memory-meta.json`:
// one JSON object written as JSON.stringify(value, null, 2) and a newline
// (read: 0.28.4's and 0.30.9's bundles, updateProjectMemoryMetadata,
// mutateUserMetadata), an entry per top-level member, keyed by its name. Two
// takes of one file are the rule, so it decides by field against the take's
// base ([Resolver]; the package doc's "Qwen Code's memory metadata"). A copy
// not in that layout merges whole, the later take's file standing.
var QwenMemoryMeta Format = qwenMemoryMeta{}

type qwenMemoryMeta struct{}

// qwenMetaGroup is fields Qwen writes together, decided as a unit by stamp.
type qwenMetaGroup struct {
	fields []string
	stamp  func(fields map[string]string) time.Time
}

// qwenMetaGroups are the fields 0.28.4 and 0.30.9 write together (read: their
// bundles): the dream's (updateDreamMetadataResult and the dream's completion,
// 0.30.9's user dream adding batchRound), the extraction's (bumpMetadata) and
// 0.30.9's capacity dream's one object, timed by when it completed, else when
// its pending batch started.
var qwenMetaGroups = []qwenMetaGroup{
	{fields: []string{"lastDreamAt", "lastDreamSessionId", "lastDreamTouchedTopics", "lastDreamStatus",
		"recentSessionIdsSinceDream", "batchRound"}, stamp: qwenStampOf("lastDreamAt")},
	{fields: []string{"lastExtractionAt", "lastExtractionSessionId", "lastExtractionTouchedTopics",
		"lastExtractionStatus"}, stamp: qwenStampOf("lastExtractionAt")},
	{fields: []string{"lastCapacityDream"}, stamp: func(fields map[string]string) time.Time {
		var capacity struct {
			CompletedAt string `json:"completedAt"`
			Pending     struct {
				StartedAt string `json:"startedAt"`
			} `json:"pending"`
		}
		_ = json.Unmarshal(qwenMetaValue(fields["lastCapacityDream"]), &capacity)
		if at := qwenTime(capacity.CompletedAt); !at.IsZero() {
			return at
		}
		return qwenTime(capacity.Pending.StartedAt)
	}},
}

// qwenMetaMutations is the user file's count of note writes since its dream.
const qwenMetaMutations = "dirtyMutations"

// qwenMetaMutationsSearch bounds the counts below the smaller side's a merge
// tries for the base's, whose digest alone crosses ([FileBase]): each note a
// job writes adds one, so a job's own increments stay far below it, while a
// count a box made up costs a writer no more than this many digests.
const qwenMetaMutationsSearch = 4096

// qwenMetaMember opens a top-level member: two spaces and the name's quote,
// where a nested line has four or more.
const qwenMetaMember = `  "`

func (qwenMemoryMeta) Name() string { return "qwen_memory_meta" }

func (q qwenMemoryMeta) Split(content string) ([]Entry, error) {
	var top map[string]json.RawMessage
	if err := json.Unmarshal([]byte(content), &top); err != nil || top == nil {
		return nil, errors.New("not one JSON object")
	}
	if content == "{}\n" {
		return nil, nil
	}
	body, opened := strings.CutPrefix(content, "{\n")
	body, closed := strings.CutSuffix(body, "\n}\n")
	if !opened || !closed {
		return nil, errors.New("not JSON.stringify's indented layout and its newline")
	}
	var out []Entry
	for _, line := range strings.Split(body, "\n") {
		if !strings.HasPrefix(line, qwenMetaMember) {
			if len(out) == 0 {
				return nil, errors.New("a line before the first member")
			}
			out[len(out)-1].Text += "\n" + line
			continue
		}
		if n := len(out); n > 0 {
			prev, ok := strings.CutSuffix(out[n-1].Text, ",")
			if !ok {
				return nil, errors.New("a member not separated from the one before it")
			}
			out[n-1].Text = prev
		}
		var key string
		if err := json.NewDecoder(strings.NewReader(line[2:])).Decode(&key); err != nil {
			return nil, fmt.Errorf("a member whose name is unread: %w", err)
		}
		if key == "" || !ValidEntryKey(key) || !strings.HasPrefix(line, qwenMetaMember+key+`": `) {
			return nil, fmt.Errorf("a member named %q, which no entry key spells", key)
		}
		out = append(out, Entry{Key: key, Text: line})
	}
	// A nested line at a member's indent reads as more members than the object
	// holds, and a name twice as fewer.
	if len(out) != len(top) || q.Join(out) != content {
		return nil, errors.New("members that do not make the object back")
	}
	return out, nil
}

// Join is the members as one object, in Qwen's layout.
func (qwenMemoryMeta) Join(entries []Entry) string {
	if len(entries) == 0 {
		return "{}\n"
	}
	texts := make([]string, len(entries))
	for i, e := range entries {
		texts[i] = e.Text
	}
	return "{\n" + strings.Join(texts, ",\n") + "\n}\n"
}

// Resolve implements [Resolver] by the package doc's rule.
func (q qwenMemoryMeta) Resolve(stored, captured []Entry, base map[string]string) []Entry {
	m := qwenMerge{sides: [2]map[string]string{byKey(stored), byKey(captured)}, base: base,
		decided: map[string]*string{}}
	m.updated = m.later(qwenStampOf("updatedAt"), qwenCaptured)
	for _, g := range qwenMetaGroups {
		if !slices.ContainsFunc(g.fields, m.both) {
			continue
		}
		w := m.later(g.stamp, m.updated)
		for _, k := range g.fields {
			m.take(w, k)
		}
	}
	keys := map[string]bool{}
	for _, side := range []map[string]string{m.sides[0], m.sides[1], base} {
		for k := range side {
			keys[k] = true
		}
	}
	for k := range keys {
		if _, done := m.decided[k]; done {
			continue
		}
		switch {
		case !m.changed(qwenCaptured, k):
			m.take(qwenStored, k)
		case !m.both(k):
			m.take(qwenCaptured, k)
		case k == qwenMetaMutations:
			if text, ok := m.mutations(); ok {
				m.decided[k] = &text
				continue
			}
			m.take(m.updated, k)
		default: // updatedAt itself among them: the later of the two
			m.take(m.updated, k)
		}
	}
	return qwenMetaOrder(stored, captured, m.decided)
}

// The two sides of a merge: what is kept now, and the turn's capture.
const (
	qwenStored   = 0
	qwenCaptured = 1
)

// qwenMerge is one [qwenMemoryMeta.Resolve]: each side's members by name, the
// base's digests, the side whose updatedAt is later, and each member decided,
// nil for one the merged file lacks.
type qwenMerge struct {
	sides   [2]map[string]string
	base    map[string]string
	updated int
	decided map[string]*string
}

// changed reports whether side's member k is not the base's, gone or added.
func (m *qwenMerge) changed(side int, k string) bool {
	text, has := m.sides[side][k]
	d, had := m.base[k]
	return has != had || has && d != FileDigest(text)
}

// both reports whether each side changed k, and to something else.
func (m *qwenMerge) both(k string) bool {
	a, inS := m.sides[qwenStored][k]
	b, inC := m.sides[qwenCaptured][k]
	return m.changed(qwenStored, k) && m.changed(qwenCaptured, k) && (inS != inC || a != b)
}

// later is the side whose time at is later, tie where they are equal.
func (m *qwenMerge) later(at func(map[string]string) time.Time, tie int) int {
	s, c := at(m.sides[qwenStored]), at(m.sides[qwenCaptured])
	switch {
	case s.After(c):
		return qwenStored
	case c.After(s):
		return qwenCaptured
	}
	return tie
}

// take decides k as side holds it, gone where it holds none.
func (m *qwenMerge) take(side int, k string) {
	if t, ok := m.sides[side][k]; ok {
		m.decided[k] = &t
		return
	}
	m.decided[k] = nil
}

// mutations is the user file's count where both sides changed it: a side that
// dreamt since the base, its lastDreamAt moved, keeps its own count (the later
// dream's where both did); else the base's count plus each side's increment,
// the base's found by its digest among the counts it can be, the larger
// side's where none matches. False where a side's count is no count.
func (m *qwenMerge) mutations() (string, bool) {
	sDreamt, cDreamt := m.changed(qwenStored, "lastDreamAt"), m.changed(qwenCaptured, "lastDreamAt")
	switch {
	case sDreamt && cDreamt:
		return m.sides[m.later(qwenStampOf("lastDreamAt"), m.updated)][qwenMetaMutations], true
	case sDreamt:
		return m.sides[qwenStored][qwenMetaMutations], true
	case cDreamt:
		return m.sides[qwenCaptured][qwenMetaMutations], true
	}
	sn, okS := qwenCount(m.sides[qwenStored][qwenMetaMutations])
	cn, okC := qwenCount(m.sides[qwenCaptured][qwenMetaMutations])
	if !okS || !okC {
		return "", false
	}
	was, had := m.base[qwenMetaMutations]
	if !had {
		return qwenMutationsText(sn + cn), true
	}
	low := min(sn, cn)
	for n := low; n >= 0 && n > low-qwenMetaMutationsSearch; n-- {
		if FileDigest(qwenMutationsText(n)) == was {
			return qwenMutationsText(sn + cn - n), true
		}
	}
	return qwenMutationsText(max(sn, cn)), true
}

// qwenMetaOrder is decided's present members in stored's order, each one only
// captured holds placed after the member captured had before it ([placeNew]).
func qwenMetaOrder(stored, captured []Entry, decided map[string]*string) []Entry {
	out := make([]Entry, 0, len(decided))
	inStored := map[string]bool{}
	for _, e := range stored {
		inStored[e.Key] = true
		if t := decided[e.Key]; t != nil {
			out = append(out, Entry{Key: e.Key, Text: *t})
		}
	}
	added := map[string]bool{}
	in := make([]Entry, 0, len(captured))
	for _, e := range captured {
		if t := decided[e.Key]; t != nil {
			e.Text = *t
			added[e.Key] = !inStored[e.Key]
		}
		in = append(in, e)
	}
	return placeNew(out, in, added)
}

// qwenStampOf is the time a side's member k holds, zero where none reads.
func qwenStampOf(k string) func(map[string]string) time.Time {
	return func(fields map[string]string) time.Time {
		var at string
		_ = json.Unmarshal(qwenMetaValue(fields[k]), &at)
		return qwenTime(at)
	}
}

// qwenTime is at as Qwen writes a time (Date.toISOString), zero for none.
func qwenTime(at string) time.Time {
	t, err := time.Parse(time.RFC3339Nano, at)
	if err != nil {
		return time.Time{}
	}
	return t
}

// qwenMetaValue is a member's value, nil for none.
func qwenMetaValue(member string) json.RawMessage {
	_, value, ok := strings.Cut(member, `": `)
	if !ok {
		return nil
	}
	return json.RawMessage(value)
}

// qwenCount is a member's value as a count, false for none: a non-negative
// safe integer, as Qwen holds it (Number.isSafeInteger).
func qwenCount(member string) (int64, bool) {
	n, err := strconv.ParseInt(string(qwenMetaValue(member)), 10, 64)
	return n, err == nil && n >= 0 && n <= 1<<53-1
}

// qwenMutationsText is the count member as Qwen writes it.
func qwenMutationsText(n int64) string {
	return qwenMetaMember + qwenMetaMutations + `": ` + strconv.FormatInt(n, 10)
}
