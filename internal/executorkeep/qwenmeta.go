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
// its pending batch started, else, a fingerprint alone, by lastDreamAt, its UPPER
// BOUND: the dream that wrote it stamped that, and a later one may move it and
// leave the fingerprint (read: 0.30.9's runDream). A stale one kept so costs at
// most one capacity dream run again, never a note.
var qwenMetaGroups = []qwenMetaGroup{
	{fields: []string{"lastDreamAt", "lastDreamSessionId", "lastDreamTouchedTopics", "lastDreamStatus",
		"recentSessionIdsSinceDream", "batchRound"}, stamp: qwenStampOf("lastDreamAt")},
	{fields: []string{"lastExtractionAt", "lastExtractionSessionId", "lastExtractionTouchedTopics",
		"lastExtractionStatus"}, stamp: qwenStampOf("lastExtractionAt")},
	{fields: []string{"lastCapacityDream"}, stamp: func(fields map[string]string) time.Time {
		var capacity struct {
			CompletedAt string `json:"completedAt"`
			Pending     *struct {
				StartedAt string `json:"startedAt"`
			} `json:"pending"`
		}
		member, held := fields["lastCapacityDream"]
		if !held {
			return time.Time{}
		}
		_ = json.Unmarshal(qwenMetaValue(member), &capacity)
		if at := qwenTime(capacity.CompletedAt); !at.IsZero() {
			return at
		}
		if capacity.Pending != nil {
			return qwenTime(capacity.Pending.StartedAt)
		}
		return qwenStampOf("lastDreamAt")(fields)
	}},
}

// qwenMetaMutations is the user file's count of note writes since its dream,
// whose base value its merge reads ([qwenMemoryMeta.BaseValues]).
const qwenMetaMutations = "dirtyMutations"

// qwenMetaMember opens a top-level member: two spaces and the name's quote,
// where a nested line has four or more.
const qwenMetaMember = `  "`

func (qwenMemoryMeta) Name() string { return "qwen_memory_meta" }

// BaseValues implements [BaseValuer]: the count both sides add to needs the
// base's own ([qwenMerge.mutations]).
func (qwenMemoryMeta) BaseValues() []string { return []string{qwenMetaMutations} }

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
func (q qwenMemoryMeta) Resolve(stored, captured []Entry, base, values map[string]string) []Entry {
	m := qwenMerge{sides: [2]map[string]string{byKey(stored), byKey(captured)}, base: base, values: values,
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
		case k == qwenMetaMutations && (m.changed(qwenStored, k) && m.changed(qwenCaptured, k) || m.countsApart()):
			// Both counted, if to one number: each side's notes are its own,
			// and one that dreamt or started afresh may reach the base's.
			if text, ok := m.mutations(); ok {
				m.decided[k] = &text
				continue
			}
			m.take(m.updated, k)
		case !m.changed(qwenCaptured, k):
			m.take(qwenStored, k)
		case !m.both(k):
			m.take(qwenCaptured, k)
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
// base's digests and the members it kept whole, the side whose updatedAt is
// later, and each member decided, nil for one the merged file lacks.
type qwenMerge struct {
	sides   [2]map[string]string
	base    map[string]string
	values  map[string]string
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

// countsApart reports whether the two counts add as they stand, the base's
// notes in neither or in one that alone counts them: each side dreamt since the
// base, its lastDreamAt moved, or one started afresh, its createdAt not the
// base's. Qwen writes that only as it makes a missing or broken file anew,
// counting from 0 (read: both bundles' defaultUserMetadata), so it tells a fresh
// file even where the base never saw a dream, which a lost lastDreamAt would not.
func (m *qwenMerge) countsApart() bool {
	return m.changed(qwenStored, "createdAt") || m.changed(qwenCaptured, "createdAt") ||
		m.changed(qwenStored, "lastDreamAt") && m.changed(qwenCaptured, "lastDreamAt")
}

// mutations is the user file's count from both sides': their sum, less the
// base's unless they stand apart ([qwenMerge.countsApart]). A base that kept no
// text of it, launched by an older build, counts as 0: over by the base's once.
// Apart, the sum is over by the base's notes not reviewed by both dreams, which
// no count says: of a base of 10, dreams of 8 each, 6 the same, sum to 4 where 0
// is left. Over is the safe way: notes are dreamt over early, never missed.
// Never below 0, which Qwen reads as a broken file. False where a side's count
// is no count.
func (m *qwenMerge) mutations() (string, bool) {
	sn, okS := qwenCount(m.sides[qwenStored][qwenMetaMutations])
	cn, okC := qwenCount(m.sides[qwenCaptured][qwenMetaMutations])
	if !okS || !okC {
		return "", false
	}
	n := sn + cn
	if !m.countsApart() {
		was, _ := qwenCount(m.values[qwenMetaMutations])
		n -= was
	}
	return qwenMutationsText(max(0, n)), true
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
