package executordomain_test

import (
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/executordomain"
	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/recordseal"
	"github.com/crewlet/crewlet/internal/statelog"
)

// notesModel is up to three jobs of one seat, their agents and a person over the shipped
// writer on two nodes. A NOTE IS A SET OF WORDS AND A MERGE THEIR UNION, so a word that is
// nowhere once every job ended was lost. The box's helper (internal/notehelper's
// claudememory.go) and the take's read of its state (internal/sandbox/executor's
// takeTexts) are written again here for notes no save leaves out: A CHANGE OF WHAT EITHER
// SAYS TO THE ENGINE NEEDS THE SAME CHANGE HERE.
type notesModel struct {
	t       *testing.T
	r       *rand.Rand
	nodes   []*writeNode
	writers []*executordomain.Writer
	jobs    []*modelJob
	step    int // each launch, save, end and delete, and each word
	trace   []string

	written map[string]bool
	alive   map[string]bool            // each word the seat keeps
	landed  map[string]bool            // each it ever kept
	excused map[string]string          // why a word may be gone
	at      map[string]map[string]bool // each path's words, beside the set or in it
	set     map[string]string
	deleted map[string]map[string]int // each path's words a person deleted, and when
	unlined map[string]bool           // each note whose line a cut left nowhere
	wrong   []string
}

type modelJob struct {
	name, turn string
	since      int // the step of its launch
	launched   int64
	base       map[string]executorkeep.FileBase
	box, sent  map[string]string
	texts      []modelText
	asked      map[string]int
	told       map[string]int // the step of the person's delete its agent knows of
	known      map[string]int64
	said       map[string]modelSaid
	stays      map[string]bool
	unkept     map[string]bool
	open       []string
	over       []executordomain.HarnessUnmergedText // each text it merged while a note of its waited
	had        map[string]int                       // when it first had a text of each path, or the seat one of its own
}

// first is that j had a text of the note at path at step, if it had none before.
func (j *modelJob) first(path string, step int) {
	if _, had := j.had[path]; !had {
		j.had[path] = step
	}
}

// hadBy reports whether j had the note at path before a person deleted it at step when.
func (j *modelJob) hadBy(path string, when int) bool {
	at, had := j.had[path]
	return had && at < when
}

// rewrote reports whether each note of was with the word w is j's own, or as its launch
// gave it, and no longer has it in j's box.
func (j *modelJob) rewrote(was map[string]string, w string) bool {
	own := false
	for p, s := range was {
		if wordsOf(s)[w] {
			if j.sent[p] != s || wordsOf(j.box[p])[w] {
				return false
			}
			own = true
		}
	}
	return own
}

// refused reports whether another's text stands in the place of j's note at path, and no
// save says that j merged it.
func (j *modelJob) refused(path string, done func(modelText) bool) bool {
	return slices.ContainsFunc(j.texts, func(t modelText) bool { return t.path == path && !t.kept && !done(t) })
}

type modelText struct {
	path, digest, content, wrote, was string
	kept, told, gone, lines           bool
	merged, atEnd, knows, over        bool
	before                            []string
	deleted                           int64
	since                             int // the step it was answered
}

// writes is t with digest for its note's own text, and drafts each of those a save says
// the note holds.
func (t modelText) writes(digest string) modelText {
	if t.wrote != "" && t.wrote != digest {
		t.before = append(slices.Clone(t.before), t.wrote)
	}
	t.wrote = digest
	return t
}

func (t modelText) drafts() []executordomain.HarnessUnmergedText {
	var out []executordomain.HarnessUnmergedText
	for _, digest := range append(slices.Clone(t.before), t.wrote) {
		if digest != "" && t.deleted == 0 {
			out = append(out, executordomain.HarnessUnmergedText{Path: t.path, Digest: digest})
		}
	}
	return out
}

const modelIndex = "MEMORY.md"

var modelNotes = []string{"a.md", "b.md", "c.md", "d.md"}

func wordsOf(s string) map[string]bool {
	out := map[string]bool{}
	for w := range strings.FieldsSeq(s) {
		out[w] = true
	}
	return out
}

// together is each word, or line, of a and b once.
func together(a, b, sep string) string {
	parts := slices.Concat(strings.Split(a, sep), strings.Split(b, sep))
	slices.Sort(parts)
	return strings.Trim(strings.Join(slices.Compact(parts), sep), sep)
}

func modelLine(note string) string {
	return "- [" + strings.TrimSuffix(note, ".md") + "](" + note + ")"
}

func withLine(index, note string) string { return together(index, modelLine(note), "\n") + "\n" }

func withoutLine(index, note string) string {
	return strings.Replace(index, modelLine(note)+"\n", "", 1)
}

func modelFormat(path string) executorkeep.Format {
	if path == modelIndex {
		return executorkeep.ClaudeMemoryIndex
	}
	return executorkeep.WholeFile
}

func modelChange(path string, base map[string]executorkeep.FileBase, box map[string]string) executorkeep.FileChange {
	var captured *string
	if s, held := box[path]; held {
		captured = &s
	}
	c := change(path, modelFormat(path), nil, captured)
	if b, had := base[path]; had {
		c.Base = &b
	}
	return c
}

func (m *notesModel) say(f string, a ...any) { m.trace = append(m.trace, fmt.Sprintf(f, a...)) }

// word is one nobody wrote yet.
func (m *notesModel) word() string {
	m.step++
	w := fmt.Sprintf("w%d", m.step)
	m.written[w] = true
	return w
}

func (m *notesModel) look() (map[string]string, map[string][]string) {
	set := map[string]string{}
	for _, f := range harnessSet(m.t, m.nodes[0]).Files {
		set[f.Path] = f.Content
	}
	return set, unmergedTexts(m.t, m.nodes[0])
}

// after judges what the last operation did, a job's own or a person's: which words the
// seat keeps no more, and which deleted one a job that did not know brought back.
func (m *notesModel) after(what string, by *modelJob) {
	m.nodes[0].drain()
	set, beside := m.look()
	at, alive := map[string]map[string]bool{}, map[string]bool{}
	for _, p := range modelNotes {
		at[p] = wordsOf(strings.Join(append(beside[p], set[p]), " "))
		maps.Copy(alive, at[p])
	}
	for _, p := range modelNotes {
		_, stands := set[p]
		if by == nil && !stands && len(beside[p]) == 0 {
			for w := range m.at[p] {
				if m.deleted[p] == nil {
					m.deleted[p] = map[string]int{}
				}
				m.deleted[p][w] = m.step
			}
		}
		for w := range at[p] {
			if when := m.deleted[p][w]; by != nil && by.hadBy(p, when) && !m.at[p][w] && when > max(by.since, by.told[p]) {
				m.wrong = append(m.wrong, fmt.Sprintf("%s, deleted by a person, is back in %s by [%s]", w, p, what))
			}
		}
	}
	for w := range m.alive {
		if by == nil && !alive[w] {
			m.excused[w] = "a person's delete"
		} else if !alive[w] && by.rewrote(m.set, w) {
			// ITS OWN SAVED NOTE WRITTEN ANEW, a word moved into one that is kept nowhere: no
			// engine tells that from a word its agent dropped, and to keep each text a note
			// ever had would bring back what an agent took out.
			m.excused[w] = "its agent's own edit"
		} else if !alive[w] {
			m.wrong = append(m.wrong, fmt.Sprintf("%s, which the seat kept, went by [%s]", w, what))
		}
	}
	maps.DeleteFunc(m.unlined, func(p string, _ bool) bool {
		_, stands := set[p]
		return !stands || strings.Contains(set[modelIndex], modelLine(p))
	})
	m.at, m.alive, m.set = at, alive, set
	maps.Copy(m.landed, alive)
	m.say("%s | set %q | beside %q", what, set, beside)
}

func (m *notesModel) launch() {
	at := readAt(m.t, m.nodes[0])
	set, _ := m.look()
	m.step++
	j := &modelJob{name: fmt.Sprintf("j%d", m.step), turn: newTurnID(), since: m.step,
		launched: at, base: map[string]executorkeep.FileBase{}, box: maps.Clone(set),
		sent: maps.Clone(set), asked: map[string]int{}, told: map[string]int{}, stays: map[string]bool{},
		known: map[string]int64{}, said: map[string]modelSaid{}, unkept: map[string]bool{},
		had: map[string]int{}}
	for p, s := range set {
		j.first(p, m.step)
		j.base[p] = executorkeep.BaseOf(modelFormat(p), s)
	}
	open, err := m.nodes[0].reader().HarnessOpen(m.t.Context(), "ana", "claude-code", stale)
	if err != nil {
		m.t.Fatal(err)
	}
	for _, u := range open.Texts {
		_, stands := set[u.Path]
		t := modelText{path: u.Path, digest: u.Digest, content: u.Content, kept: true, gone: !stands}
		j.first(u.Path, m.step)
		j.open = append(j.open, u.Path)
		if t.lines = u.Path == modelIndex; t.lines {
			if t.content = executorkeep.ClaudeMemoryIndex.LackedLines(set[u.Path], u.Content, func(note string) bool {
				_, there := set[note]
				return there
			}); t.content == "" {
				continue
			}
		}
		j.texts = append(j.texts, t)
	}
	m.jobs = append(m.jobs, j)
	m.say("%s launches over %q with %d open texts", j.name, set, len(j.texts))
}

// writes has j's agent put says in its note at path, and the note's line in its index.
func (m *notesModel) writes(j *modelJob, path, says string) {
	j.box[path], j.box[modelIndex] = says, withLine(j.box[modelIndex], path)
	m.say("%s writes %s: %s", j.name, path, says)
}

// work is one step of the agent's own: a word more in a note, or a note's text moved
// into another. A note it was told a person deleted it leaves alone.
func (m *notesModel) work(j *modelJob) {
	p, q := modelNotes[m.r.IntN(4)], modelNotes[m.r.IntN(4)]
	_, held := j.box[p]
	switch {
	case j.stays[p] || j.stays[q]:
	case held && q != p && m.r.IntN(4) == 0:
		m.writes(j, q, together(j.box[q], j.box[p], " "))
		delete(j.box, p)
		j.box[modelIndex] = withoutLine(j.box[modelIndex], p)
		m.say("%s removes %s", j.name, p)
	default:
		m.writes(j, p, together(j.box[p], m.word(), " "))
	}
}

// merge is the agent doing what it was told of each text, two times in three.
func (m *notesModel) merge(j *modelJob) {
	for i := range j.texts {
		t := &j.texts[i]
		if !t.told || t.merged || m.r.IntN(3) == 0 {
			continue
		}
		into := t.path
		if t.gone {
			into = modelNotes[m.r.IntN(4)] // what is missing goes where it belongs
		}
		switch {
		case t.digest == "" && t.deleted != 0:
			if m.r.IntN(3) == 0 && j.stays[t.path] { // somebody asks for it again
				delete(j.stays, t.path)
				m.writes(j, t.path, together(m.own(j, t.path), m.word(), " ")) // and nothing the person deleted
			} else if s, there := j.box[t.path]; there && s == t.was && m.r.IntN(2) == 0 {
				// What it moved there is written elsewhere, and its copy deleted.
				if to := modelNotes[m.r.IntN(4)]; to != t.path && !j.stays[to] {
					if own := m.own(j, t.path); own != "" {
						m.writes(j, to, together(j.box[to], own, " "))
					}
					delete(j.box, t.path)
					j.box[modelIndex] = withoutLine(j.box[modelIndex], t.path)
					m.say("%s moves what is its own of %s to %s, and deletes its copy", j.name, t.path, to)
				}
			}
			continue
		case t.digest == "": // another run's delete: what is missing elsewhere is written again
			if t.was == j.box[t.path] {
				m.writes(j, t.path, together(j.box[t.path], m.word(), " "))
			}
			continue
		case t.deleted != 0:
			kept := m.since(j.box[t.path], j.said[t.path].box)
			m.writes(j, t.path, together(t.content, kept, " "))
		case t.lines:
			j.box[t.path] = together(j.box[t.path], t.content, "\n") + "\n"
		case j.stays[into]:
			continue
		default:
			m.writes(j, into, together(j.box[into], t.content, " "))
		}
		t.merged = true
		m.say("%s merged the text %.6s of %s", j.name, t.digest, t.path)
	}
}

// own is what j's note at path says that no person deleted there.
func (m *notesModel) own(j *modelJob, path string) string {
	own := wordsOf(j.box[path])
	maps.DeleteFunc(own, func(w string, _ bool) bool { return m.deleted[path][w] != 0 })
	return strings.Join(slices.Sorted(maps.Keys(own)), " ")
}

// modelSaid is what a note said as its agent was first told of a person's delete of it.
type modelSaid struct {
	at  int64
	box string
}

// since is a word more, and each of box the agent wrote after it was told, the note then
// saying was: what is its own, and nobody deleted.
func (m *notesModel) since(box, was string) string {
	own := wordsOf(box)
	maps.DeleteFunc(own, func(w string, _ bool) bool { return wordsOf(was)[w] })
	own[m.word()] = true
	return strings.Join(slices.Collect(maps.Keys(own)), " ")
}

func (m *notesModel) apply(j *modelJob, what string, t executordomain.HarnessTurn) executordomain.HarnessResult {
	i := m.r.IntN(len(m.nodes))
	res, err := m.writers[i].ApplyHarnessTurn(m.t.Context(), engineCall(), t)
	if err != nil {
		m.t.Fatalf("%s %s: %v\n%s", j.name, what, err, strings.Join(m.trace, "\n"))
	}
	var says []string
	for _, f := range t.Files {
		if f.Removed() {
			says = append(says, f.Path+" removed")
		} else {
			says = append(says, fmt.Sprintf("%s: %q", f.Path, *f.Captured))
		}
	}
	for _, f := range res.LeftOut.Files {
		if f.Why == executorkeep.LeftUnmergedEvicted || f.Why == executorkeep.LeftChangedUnkept {
			m.t.Fatalf("%s %s: a text went for room, which this model has no word for: %+v", j.name, what, f)
		}
	}
	m.step++
	defer func() {
		for _, f := range t.Files {
			if !f.Removed() && slices.ContainsFunc(slices.Collect(maps.Keys(wordsOf(*f.Captured))),
				func(w string) bool { return m.at[f.Path][w] }) {
				j.first(f.Path, m.step)
			}
		}
	}()
	m.after(fmt.Sprintf("%s %s on node %d %q handed %v deleted %v past %v; left out %v, standing %+v", j.name, what, i,
		says, t.Job.Handed, t.Job.Deleted, t.Job.Past, res.LeftOut.Files, res.Standing), j)
	return res
}

// save is one firing of the helper: its look, request, settle, stand and tell.
func (m *notesModel) save(j *modelJob, main bool) {
	for i, t := range j.texts {
		if s, there := j.box[t.path]; t.deleted != 0 && t.told && (t.digest == "" || t.merged) && there && s != t.was {
			j.texts[i].knows, j.known[t.path] = true, t.deleted
		}
	}
	done := func(t modelText) bool {
		return t.told && !t.atEnd && t.digest != "" && t.merged && (t.deleted == 0 || t.knows)
	}
	changed, asIs := map[string]bool{}, false
	for _, p := range append(slices.Clone(modelNotes), modelIndex) {
		s, there := j.box[p]
		was, had := j.sent[p]
		changed[p] = s != was || there != had
	}
	waits := false
	for p := range j.unkept {
		_, there := j.box[p]
		waits = waits || there
	}
	maps.DeleteFunc(changed, func(p string, _ bool) bool {
		_, there := j.box[p]
		return waits && !there && p != modelIndex
	})
	past := false
	for i, t := range j.texts {
		if t.kept && (waits || j.refused(t.path, done)) {
			continue
		}
		j.texts[i].over = done(t)
		changed[t.path] = changed[t.path] || done(t) && !t.kept
		past = past || done(t)
	}
	for _, p := range modelNotes {
		if _, there := j.box[p]; there && changed[p] && !changed[modelIndex] && j.box[modelIndex] != "" {
			changed[modelIndex], asIs = true, true
		}
	}
	maps.DeleteFunc(changed, func(_ string, is bool) bool { return !is })
	past = past || !waits && slices.ContainsFunc(j.over, func(t executordomain.HarnessUnmergedText) bool {
		return !j.refused(t.Path, done)
	})
	if len(changed) > 0 || past {
		ht := m.request(j, changed, asIs, waits, done)
		m.settle(j, ht, m.apply(j, "saves", ht))
	}
	for i := range j.texts {
		t := &j.texts[i]
		if !main || t.told {
			continue
		}
		t.told, t.was = true, j.box[t.path]
		if t.deleted != 0 && j.said[t.path].at != t.deleted {
			j.said[t.path] = modelSaid{at: t.deleted, box: j.box[t.path]}
		}
		if t.deleted != 0 {
			j.told[t.path], j.stays[t.path] = t.since, t.digest == ""
		}
	}
}

func (m *notesModel) request(j *modelJob, changed map[string]bool, asIs, waits bool,
	done func(modelText) bool) executordomain.HarnessTurn {

	var files []executorkeep.FileChange
	last := func(p string) int {
		if _, there := j.box[p]; p != modelIndex && there {
			return 0
		}
		return 1
	}
	for _, p := range slices.SortedFunc(maps.Keys(changed), func(a, b string) int {
		return strings.Compare(fmt.Sprint(last(a), strings.ToLower(a)), fmt.Sprint(last(b), strings.ToLower(b)))
	}) {
		files = append(files, modelChange(p, j.base, j.box))
	}
	ht := savedBy(j.name, j.turn, true, files...)
	ht.SetAt, ht.Open, ht.Job.Handed = j.launched, j.open, map[string]executordomain.HandedText{}
	ht.Job.Deleted, ht.Job.Waits = j.known, waits
	for _, t := range j.texts {
		text := executordomain.HarnessUnmergedText{Path: t.path, Digest: t.digest}
		switch {
		case t.kept && t.over:
			ht.Job.Past = append(ht.Job.Past, text)
		case t.kept || !t.told || !changed[t.path] || t.path == modelIndex && asIs && !done(t) || t.deleted != 0 && !t.knows:
		default:
			ht.Job.Handed[t.path] = executordomain.HandedText{Digest: t.digest, Merged: done(t) || t.digest == ""}
			ht.Job.Past = append(ht.Job.Past, t.drafts()...)
		}
	}
	for _, t := range j.over {
		if !j.refused(t.Path, done) {
			ht.Job.Past = append(ht.Job.Past, t)
		}
	}
	if waits {
		ht.Job.Past = nil
	}
	return ht
}

func (m *notesModel) settle(j *modelJob, ht executordomain.HarnessTurn, res executordomain.HarnessResult) {
	var later []string
	for _, f := range res.LeftOut.Files {
		if f.Why == executorkeep.LeftRemovalHeld {
			later = append(later, f.Path)
		}
	}
	for _, f := range ht.Files {
		if s, held := j.box[f.Path]; slices.Contains(later, f.Path) {
			continue
		} else if held {
			j.sent[f.Path] = s
		} else {
			delete(j.sent, f.Path)
		}
	}
	for _, f := range ht.Files {
		if !slices.Contains(later, f.Path) {
			delete(j.unkept, f.Path)
		}
	}
	left := func(p string) bool {
		return slices.Contains(later, p) ||
			slices.ContainsFunc(res.Standing, func(s executordomain.HarnessStanding) bool { return s.Path == p })
	}
	held := ht.Job.Waits || len(later) > 0
	for _, s := range res.Standing {
		_, there := j.box[s.Path]
		held = held || s.Deleted != 0 && !s.Lines && there
	}
	j.over = slices.DeleteFunc(j.over, func(t executordomain.HarnessUnmergedText) bool {
		return !held && !left(t.Path) && slices.Contains(ht.Job.Past, t)
	})
	var texts []modelText
	for _, t := range j.texts {
		h, handed := ht.Job.Handed[t.path]
		again := slices.Contains(later, t.path) || len(later) > 0 && !handed
		switch over := slices.Contains(ht.Job.Past, executordomain.HarnessUnmergedText{Path: t.path, Digest: t.digest}); {
		case t.kept && over && !left(t.path) && !again, !t.kept && handed && h.Merged && !left(t.path):
			if held && t.digest != "" {
				j.over = append(append(j.over, executordomain.HarnessUnmergedText{Path: t.path, Digest: t.digest}), t.drafts()...)
			}
			continue
		case t.kept:
			t.atEnd = t.atEnd || over && left(t.path) && !again
		case handed && !left(t.path):
			if held {
				j.over = append(j.over, t.drafts()...)
			}
			t.kept, t.wrote, t.before = true, "", nil
		}
		texts = append(texts, t)
	}
	j.texts = texts
	for _, at := range res.Standing {
		m.stand(j, at)
	}
}

func (m *notesModel) stand(j *modelJob, at executordomain.HarnessStanding) {
	if at.Lines {
		at.Deleted = 0
	}
	if at.Deleted != 0 {
		j.unkept[at.Path] = true
		for w := range wordsOf(j.box[at.Path]) {
			if !m.landed[w] && slices.ContainsFunc(slices.Collect(maps.Values(m.deleted[at.Path])), func(when int) bool {
				return j.hadBy(at.Path, when)
			}) {
				m.excused[w] = "in a note it had that a person deleted, and its agent is told"
			}
		}
	}
	i := slices.IndexFunc(j.texts, func(t modelText) bool { return t.path == at.Path && !t.kept })
	if i >= 0 && j.texts[i].digest == at.Stored && j.texts[i].deleted == at.Deleted {
		j.texts[i] = j.texts[i].writes(at.Wrote)
		return
	}
	var was modelText
	if i >= 0 {
		was, j.texts = j.texts[i], slices.Delete(j.texts, i, i+1)
	}
	if at.Deleted == 0 && j.asked[at.Path] >= 3 {
		return
	}
	j.asked[at.Path]++
	nothing := at.Lines && at.Content == ""
	j.texts = append(j.texts, modelText{path: at.Path, digest: at.Stored, content: at.Content, wrote: was.wrote, before: was.before,
		lines: at.Lines, deleted: at.Deleted, was: j.box[at.Path], told: nothing, merged: nothing, since: m.step}.writes(at.Wrote))
}

// end is the job's take, of a run cut short where cut: the last line of its index is
// then half made.
func (m *notesModel) end(j *modelJob, cut bool) {
	saved, err := m.nodes[0].reader().HarnessSaved(m.t.Context(), "ana", "claude-code", j.name, stale)
	if err != nil {
		m.t.Fatal(err)
	}
	if lines := strings.SplitAfter(j.box[modelIndex], "\n"); cut && len(lines) > 2 {
		j.box[modelIndex] = strings.Join(lines[:len(lines)-2], "")
		set, _ := m.look()
		for _, p := range modelNotes {
			// A NOTE WRITTEN AGAIN WHERE THE SET HAS NONE, its line cut off: no copy of
			// the line is anywhere, so nothing can put it back.
			_, writes := j.box[p]
			_, stands := set[p]
			if line := modelLine(p); writes && !stands && !strings.Contains(j.box[modelIndex], line) {
				defer func() { m.lacksLine(p) }()
			}
		}
	}
	base := maps.Clone(j.base)
	for p, f := range saved.Files {
		if delete(base, p); f.Base != nil {
			base[p] = *f.Base
		}
	}
	var files []executorkeep.FileChange
	for _, p := range append(slices.Clone(modelNotes), modelIndex) {
		c, had := modelChange(p, base, j.box), base[p].Digest != ""
		beside := p == modelIndex && len(files) > 0 && len(saved.Files) > 0
		if c.Removed() && had || !c.Removed() && (c.Digest != base[p].Digest || beside) {
			files = append(files, c)
		}
	}
	ht := savedBy(j.name, j.turn, false, files...)
	ht.SetAt, ht.Open, ht.Job.Cut = j.launched, j.open, cut
	ht.Job.Handed, ht.Job.Deleted = map[string]executordomain.HandedText{}, j.known
	ht.Job.Past = slices.Clone(j.over)
	for _, t := range j.texts {
		merged := t.merged
		if t.deleted != 0 {
			merged = t.knows
		} else if t.digest == "" {
			merged = slices.ContainsFunc(files, func(f executorkeep.FileChange) bool {
				return f.Path == t.path && !f.Removed() && f.Digest != t.wrote
			})
		}
		text := executordomain.HarnessUnmergedText{Path: t.path, Digest: t.digest}
		switch {
		case !t.told:
		case t.kept && merged:
			ht.Job.Past = append(ht.Job.Past, text)
		case t.kept:
			ht.Job.Shown = append(ht.Job.Shown, text)
		case merged:
			ht.Job.Handed[t.path] = executordomain.HandedText{Digest: t.digest, Merged: true}
			ht.Job.Past = append(ht.Job.Past, t.drafts()...)
		}
	}
	m.apply(j, fmt.Sprintf("ends, cut %t,", cut), ht)
	for _, p := range modelNotes {
		since := false
		for _, when := range m.deleted[p] {
			since = since || when > j.since && j.hadBy(p, when)
		}
		for w := range wordsOf(j.box[p]) {
			if since && !m.landed[w] {
				m.excused[w] = "in a note it had that a person deleted"
			}
		}
	}
	m.jobs = slices.DeleteFunc(m.jobs, func(o *modelJob) bool { return o == j })
}

// lacksLine excuses that the note at path has no line, where the set has the note alone.
func (m *notesModel) lacksLine(path string) {
	set, _ := m.look()
	if _, stands := set[path]; stands && !strings.Contains(set[modelIndex], modelLine(path)) {
		m.unlined[path] = true
	}
}

// person deletes one note, or one text kept beside the set.
func (m *notesModel) person() {
	set, beside := m.look()
	var all [][2]string
	for _, p := range modelNotes {
		if _, held := set[p]; held {
			all = append(all, [2]string{p, ""})
		}
	}
	for _, u := range unmergedOf(m.t, m.nodes[0]) {
		if u.Path != modelIndex && len(beside[u.Path]) > 0 {
			all = append(all, [2]string{u.Path, u.Digest})
		}
	}
	if len(all) == 0 {
		return
	}
	at := all[m.r.IntN(len(all))]
	if m.step++; at[1] == "" {
		deletes(m.t, m.writers[0], at[0])
	} else if err := removeUnmerged(m.t, m.writers[0], at[0], at[1]); err != nil {
		m.t.Fatal(err)
	}
	m.after(fmt.Sprintf("a person deletes %s %.6s", at[0], at[1]), nil)
}

// run is a whole history: steps of it, then until the last job ended.
func (m *notesModel) run(steps int, persons, lostBoxes, cuts bool) {
	for i := 0; i < steps || len(m.jobs) > 0; i++ {
		if i < steps && len(m.jobs) < 3 && (len(m.jobs) == 0 || m.r.IntN(5) == 0) {
			m.launch()
			continue
		}
		j := m.jobs[m.r.IntN(len(m.jobs))]
		switch k := m.r.IntN(20); {
		case k < 7:
			m.work(j)
		case k < 13:
			m.save(j, m.r.IntN(5) != 0)
		case k < 16:
			m.merge(j)
		case k < 18 && (i > steps || m.r.IntN(3) == 0) && lostBoxes && m.r.IntN(3) == 0:
			for _, s := range j.box {
				for w := range wordsOf(s) {
					if !m.landed[w] {
						m.excused[w] = "never saved, its box lost"
					}
				}
			}
			m.say("%s's box is lost", j.name)
			m.jobs = slices.DeleteFunc(m.jobs, func(o *modelJob) bool { return o == j })
		case k < 18 && (i > steps || m.r.IntN(3) == 0):
			cut := cuts && m.r.IntN(3) == 0
			if !cut { // its finish saves, and its agent is told once more
				m.save(j, true)
				m.merge(j)
				m.save(j, true) // it finishes again
			}
			m.end(j, cut)
		case k == 18 && persons && i < steps:
			m.person()
		}
	}
}

// judge says what is wrong once every job ended: a word that is nowhere, a note with no
// line in the index, a line of no note.
func (m *notesModel) judge() {
	for _, n := range m.nodes {
		n.drain()
	}
	for _, w := range slices.Sorted(maps.Keys(m.written)) {
		if !m.alive[w] && m.excused[w] == "" {
			m.wrong = append(m.wrong, w+" is lost")
		}
	}
	set, _ := m.look()
	for _, p := range modelNotes {
		if _, held := set[p]; held != strings.Contains(set[modelIndex], modelLine(p)) && !m.unlined[p] {
			m.wrong = append(m.wrong, fmt.Sprintf("%s is in the set %t, and its line is not alike", p, held))
		}
	}
}

// harnessRows is every row n keeps of the seats' harness files, by table.
func harnessRows(t *testing.T, n *writeNode) map[string][]string {
	t.Helper()
	out := map[string][]string{}
	if err := n.db.Read(t.Context(), func(tx *sql.Tx) error {
		tables, err := scanRows(t, tx, "SELECT name FROM sqlite_master WHERE type = 'table' AND name LIKE 'executor_harness_%'")
		if err != nil {
			return err
		}
		for _, table := range tables {
			if out[table], err = scanRows(t, tx, "SELECT * FROM "+table); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if len(out["executor_harness_files"]) == 0 && len(out) < 5 {
		t.Fatalf("the node's harness tables are %v", slices.Collect(maps.Keys(out)))
	}
	return out
}

// scanRows is each row query answers, as text, in order.
func scanRows(t *testing.T, tx *sql.Tx, query string) (out []string, err error) {
	t.Helper()
	rows, err := tx.QueryContext(t.Context(), query)
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, rows.Close()) }()
	cols, err := rows.Columns()
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		row, at := make([]any, len(cols)), make([]any, len(cols))
		for i := range row {
			at[i] = &row[i]
		}
		if err := rows.Scan(at...); err != nil {
			return nil, err
		}
		out = append(out, strings.TrimSuffix(fmt.Sprintln(row...), "\n"))
	}
	slices.Sort(out)
	return out, rows.Err()
}

// replay applies the whole log to n, each record times over.
func replay(t *testing.T, n *writeNode, times int) {
	t.Helper()
	last, err := n.log.End(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for seq := uint64(1); seq <= last; seq++ {
		_, payload, at, ok, err := n.log.At(t.Context(), seq)
		if err != nil {
			t.Fatal(err)
		}
		if !ok {
			continue
		}
		body, verdict := n.verifier.Open(payload)
		if verdict != recordseal.Verified {
			t.Fatalf("record %d: %s", seq, verdict)
		}
		for range times {
			n.applyBody(executordomain.Domain{}.Stream(), seq, body, statelog.AppliedInstant(at))
		}
	}
}

// OF RUNS THAT SAVE THEIR NOTES SIDE BY SIDE NO WORD IS LOST, no word a person deleted is
// back by a run that did not know of the delete, each note has its line in the index and
// each line its note, and every node keeps the same rows, however it applied the log:
// over random histories, a seed each.
//
// Mutations, each red: hold no change for a person's delete; forget a delete once its
// file is written again; take a delete the agent knows of for any later one; keep what a
// delete holds back beside the set, or no refused text at all; give a note written again
// no line; take an index with a kept line for the set's.
func TestNoHistoryOfSavesLosesAWord(t *testing.T) {
	t.Parallel()
	const seeds, steps = 32, 90
	for seed := range seeds {
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			t.Parallel()
			log := openExecutorLog(t)
			objects, _ := sessionStore(t, "k1")
			m := &notesModel{t: t, r: rand.New(rand.NewPCG(uint64(seed), 3)), //nolint:gosec // a history told again by its seed
				written: map[string]bool{}, alive: map[string]bool{}, landed: map[string]bool{}, excused: map[string]string{},
				at: map[string]map[string]bool{}, deleted: map[string]map[string]int{}, unlined: map[string]bool{}}
			for _, name := range []string{"node-a", "node-b"} {
				n := newWriteNode(t, log, name)
				m.nodes, m.writers = append(m.nodes, n), append(m.writers, harnessWriter(t, n, objects))
			}
			m.run(steps, seed%3 != 0, seed%4 == 1, seed%4 == 2)
			m.judge()
			want := harnessRows(t, m.nodes[0])
			once, twice := newWriteNode(t, log, "node-c"), newWriteNode(t, log, "node-d")
			replay(t, once, 1)
			replay(t, twice, 2)
			for name, n := range map[string]*writeNode{"beside it": m.nodes[1], "record by record": once,
				"every record twice": twice} {
				if got := harnessRows(t, n); !maps.EqualFunc(got, want, slices.Equal) {
					m.wrong = append(m.wrong, fmt.Sprintf("the node that applied the log %s keeps %v, the first %v", name, got, want))
				}
			}
			if len(m.wrong) > 0 {
				t.Errorf("%s\n\nthe history:\n%s", strings.Join(m.wrong, "\n"), strings.Join(m.trace, "\n"))
			}
		})
	}
}
