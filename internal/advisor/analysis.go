package advisor

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/org"
)

// THE ANALYST'S FINDINGS (ADR-0157): nothing a model submits is listed until every
// record and number it cites is one the run's own tools answered and the engine
// has built its fix. No model and no I/O here; internal/advisor/analyst runs it.

// SourceModel is a finding the Advisor's model submitted and the engine grounded.
const SourceModel Source = "model"

// ClassModel is every model finding's class: what it is about is its words,
// and its identity its [Fingerprint].
const ClassModel Class = "model.finding"

// PassStatus is how a model pass ended.
type PassStatus string

// The ways a pass ends.
const (
	// PassOff is a company that assigns the Advisor no model.
	PassOff PassStatus = "off"
	// PassDone read every tool it asked for and submitted, its findings checked.
	PassDone PassStatus = "done"
	// PassCeiling stopped at its token ceiling: what it grounded so far is listed.
	PassCeiling PassStatus = "ceiling"
	// PassDeclined is a model that declined, or answered outside the schema twice.
	PassDeclined PassStatus = "declined"
	// PassFailed could not run: no model answered, or the company's budget was spent.
	PassFailed PassStatus = "failed"
)

// Pass is how one model pass ended, as its run records it.
type Pass struct {
	Status PassStatus `json:"status"`
	// Model is the providers.llm entry the pass ran on, and Ceiling its token ceiling.
	Model   string `json:"model,omitempty"`
	Ceiling int    `json:"ceiling,omitempty"`
	// InputTokens and OutputTokens are what every round together spent.
	InputTokens  int `json:"input_tokens"`
	OutputTokens int `json:"output_tokens"`
	// Findings are the grounded ones, Listed how many, Dropped how many were not and why.
	Findings []Finding `json:"-"`
	// Explained are the explanations the engine checked, for the duty to write.
	Explained []Explained  `json:"-"`
	Listed    int          `json:"listed"`
	Dropped   map[Drop]int `json:"dropped"`
	// Repaired counts the findings listed after a repair, by the repair.
	Repaired map[Repair]int `json:"repaired,omitempty"`
	Unread   []string       `json:"unread"`
	Reason   string         `json:"reason,omitempty"`
}

// Drop is why a submitted finding was not listed.
type Drop string

// The reasons.
const (
	DropNoEvidence Drop = "no_evidence"
	DropUnread     Drop = "unread_record"
	DropWrongFact  Drop = "wrong_number"
	DropRepeat     Drop = "repeats_a_rule"
	DropFix        Drop = "fix_not_built"
	DropWords      Drop = "words"
	DropAnswered   Drop = "answered"
	// DropTooMany is a finding past the most one run lists.
	DropTooMany Drop = "too_many"
	// DropTokensUnsplit is an investigation's finding about a token total
	// that does not say how much of it was cache reads: a jump in tokens is
	// most often the cache, so the split is read before a seat is blamed.
	DropTokensUnsplit Drop = "tokens_unsplit"
)

// Submitted is one finding as the model submits it.
type Submitted struct {
	// Headline is one line leading with the finding's number; every number
	// it says must be one of its facts.
	Headline string       `json:"headline,omitempty"`
	Title    string       `json:"title"`
	Why      string       `json:"why"`
	Severity Severity     `json:"severity"`
	Subject  Subject      `json:"subject"`
	Item     string       `json:"item"`
	Facts    []CitedFact  `json:"facts"`
	Records  []Record     `json:"records"`
	Fix      SubmittedFix `json:"fix"`
	// Premise is the fact an investigation's finding rests on, re-checked
	// every hour; nil states none.
	Premise *SubmittedPremise `json:"premise,omitempty"`
}

// CitedFact is one number, what it counts in a few plain words, and where in
// the run's own tool answers it was read: a tool's name, then the path into
// its answer (open_work.blockers[0].blocks).
type CitedFact struct {
	Key   string `json:"key"`
	Label string `json:"label"`
	Value int64  `json:"value"`
	From  string `json:"from"`
	// Unit is what the number counts (tokens, turns, hours), one of [Units].
	Unit Unit `json:"unit,omitempty"`
	// WasFrom cites the same number over the range before, where it was read.
	WasFrom string `json:"was_from,omitempty"`
}

// FixBuilder names a change the engine builds for an analyst finding.
type FixBuilder string

// The builders: the advisor's own changes, and the pages a fix may open.
const (
	BuildRoundCap    FixBuilder = "round_cap"
	BuildTokenBudget FixBuilder = "token_budget"
	BuildOpenItem    FixBuilder = "open_item"
	BuildOpenSeat    FixBuilder = "open_seat"
	BuildNone        FixBuilder = "none"
)

// FixBuilders is every builder.
func FixBuilders() []FixBuilder {
	return []FixBuilder{BuildRoundCap, BuildTokenBudget, BuildOpenItem, BuildOpenSeat, BuildNone}
}

// SubmittedFix is the change the model asks the engine to build.
type SubmittedFix struct {
	Builder FixBuilder `json:"builder"`
	Seat    string     `json:"seat,omitempty"`
	Period  string     `json:"period,omitempty"`
	Value   int        `json:"value,omitempty"`
	Target  string     `json:"target,omitempty"`
}

// Served is everything the run's tools answered, by tool: what a cited record
// or number is checked against.
type Served struct {
	answers map[string]any
	records map[Record]bool
	// sources is the read each investigation's answer came from, by name.
	sources map[string]ReadSource
}

// NewServed is an empty record of what a run's tools answered.
func NewServed() *Served {
	return &Served{answers: map[string]any{}, records: map[Record]bool{}}
}

// Serve records one tool's answer and the records in it.
func (s *Served) Serve(tool string, answer any, records []Record) error {
	raw, err := json.Marshal(answer)
	if err != nil {
		return err
	}
	var decoded any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		return err
	}
	s.answers[tool] = decoded
	for _, r := range records {
		s.records[r] = true
	}
	return nil
}

// repository reports whether an answer names name as a repository. A page shows a subject as the
// engine's own word, and what a model calls a repository may be a host it read of anywhere.
func (s *Served) repository(name string) bool {
	return name != "" && slices.ContainsFunc(slices.Collect(maps.Values(s.answers)),
		func(answer any) bool { return holdsRepository(answer, name) })
}

// repositoryKeys are the keys the engine's answers name a repository under, or several, each by
// itself or with the branch a rule holds for behind an @.
var repositoryKeys = map[string]bool{"repo": true, "repo_name": true, "repository": true, "repos": true,
	"repositories": true, "repositories_with_required_checks": true}

// holdsRepository reports whether v, a value of an answer, or anything in it names name as a
// repository.
func holdsRepository(v any, name string) bool {
	switch v := v.(type) {
	case []any:
		return slices.ContainsFunc(v, func(each any) bool { return holdsRepository(each, name) })
	case map[string]any:
		if v["kind"] == string(SubjectRepository) && v["name"] == name {
			return true
		}
		for key, each := range v {
			if repositoryKeys[key] && isRepository(each, name) || holdsRepository(each, name) {
				return true
			}
		}
	}
	return false
}

// isRepository reports whether v, a value under one of [repositoryKeys], is name or a list with
// it.
func isRepository(v any, name string) bool {
	switch v := v.(type) {
	case string:
		repo, _, _ := strings.Cut(v, "@")
		return repo == name
	case []any:
		return slices.ContainsFunc(v, func(each any) bool { return isRepository(each, name) })
	}
	return false
}

// Number is the whole number at from in the answers (read_3.entries[0].hits),
// false where none is.
func (s *Served) Number(from string) (int64, bool) { return s.read(from) }

// Part is the part of an answer at from (read_3.entries[0], snapshot.stats),
// a whole answer where from names no path, false where there is none.
func (s *Served) Part(from string) (any, bool) {
	tool, path, _ := strings.Cut(from, ".")
	v, ok := s.answers[tool]
	if !ok {
		return nil, false
	}
	return partAt(v, path)
}

// Has reports whether name was served.
func (s *Served) Has(name string) bool {
	_, ok := s.answers[name]
	return ok
}

// read is the number at from in the answers, false where none is.
func (s *Served) read(from string) (int64, bool) {
	tool, path, _ := strings.Cut(from, ".")
	v, ok := s.answers[tool]
	if !ok {
		return 0, false
	}
	for path != "" {
		var step string
		step, path, _ = strings.Cut(path, ".")
		name, index, indexed := strings.Cut(strings.TrimSuffix(step, "]"), "[")
		if name != "" {
			var m map[string]any
			if m, ok = v.(map[string]any); !ok {
				return 0, false
			}
			if v, ok = m[name]; !ok {
				return 0, false
			}
		}
		if indexed {
			var list []any
			list, ok = v.([]any)
			i, err := strconv.Atoi(index)
			if !ok || err != nil || i < 0 || i >= len(list) {
				return 0, false
			}
			v = list[i]
		}
	}
	n, ok := v.(float64)
	if !ok || n != float64(int64(n)) {
		return 0, false
	}
	return int64(n), true
}

// Grounding is what a submitted finding is checked against beside the answers.
type Grounding struct {
	Company *config.Company
	// Rules are the rule-based findings of the same answer, which the analyst never repeats.
	Rules []Finding
	// DryRun is the entity route's own check of a change, in-process.
	DryRun func(Change) error
	// Answered are the fingerprints people answered wrong or already known, still in force.
	Answered map[string]bool
	// RecordsOptional lets a finding rest on cited numbers alone, for an
	// investigation whose reads name no item or turn (a model entry's hours).
	RecordsOptional bool
	// Units holds every cited number to saying what it counts, and
	// Headlines every number a headline says to one of its facts: an
	// investigation's rules. One that breaks them is mended (the unit read
	// off its path and label, the headline said from its first fact).
	Units, Headlines bool
}

// Grounded is what [Ground] listed, and how many of the rest it mended to list
// them, or dropped, and why.
type Grounded struct {
	Findings []Finding
	Dropped  map[Drop]int
	Repaired map[Repair]int
}

// Bounds of an analyst finding's words.
const (
	MaxAnalystTitle = 120
	MaxAnalystWhy   = 600
	// MaxAnalystFactLabel bounds what a cited number is said to count: a
	// label beside its number, as a rule's ("Hours work waited for a seat").
	MaxAnalystFactLabel = 60
	// MaxAnalystFindings is the most findings one run lists.
	MaxAnalystFindings = 10
)

// Ground is the submitted findings the served answers and g support, as
// findings, and how many of the rest were dropped and why.
func Ground(submitted []Submitted, served *Served, g Grounding) Grounded {
	out := Grounded{Findings: []Finding{}, Dropped: map[Drop]int{}, Repaired: map[Repair]int{}}
	listed := map[string]bool{}
	for _, s := range submitted {
		f, drop, repaired := ground(s, served, g)
		if drop == "" && listed[Fingerprint(f)] {
			drop = DropRepeat
		}
		switch {
		case drop != "":
			out.Dropped[drop]++
		case len(out.Findings) == MaxAnalystFindings:
			out.Dropped[DropTooMany]++
		default:
			listed[Fingerprint(f)] = true
			out.Findings = append(out.Findings, f)
			for _, r := range repaired {
				out.Repaired[r]++
			}
		}
	}
	sortFindings(out.Findings)
	return out
}

// ground is s as a finding, how it was mended to be listed, or why it was
// dropped. A NUMBER IS NEVER MENDED: one not in what was read, or a record not
// read, drops the finding; its words, its subject and its fix are.
func ground(s Submitted, served *Served, g Grounding) (Finding, Drop, []Repair) {
	var repaired []Repair
	mend := func(r Repair) {
		if !slices.Contains(repaired, r) {
			repaired = append(repaired, r)
		}
	}
	if (len(s.Records) == 0 && !g.RecordsOptional) || len(s.Facts) == 0 {
		return Finding{}, DropNoEvidence, nil
	}
	records := []Record{}
	for _, r := range s.Records {
		if !served.records[r] {
			return Finding{}, DropUnread, nil
		}
		if len(records) < MaxAnalystRecords && !slices.Contains(records, r) {
			records = append(records, r)
		}
	}
	facts, values := []Fact{}, []int64{}
	for _, c := range s.Facts {
		if got, ok := served.read(c.From); !ok || got != c.Value || c.Key == "" {
			return Finding{}, DropWrongFact, nil
		}
		fact := Fact{Key: c.Key, Value: c.Value}
		values = append(values, c.Value)
		if c.WasFrom != "" {
			was, ok := served.read(c.WasFrom)
			if !ok {
				return Finding{}, DropWrongFact, nil
			}
			fact.Was = &was
			values = append(values, was)
		}
		facts = append(facts, fact)
	}
	rule := g.Wording(values...)
	for i, c := range s.Facts {
		// A NUMBER IS SAID WHAT IT COUNTS: a model's key is its own, and
		// drawn as the label it read as "blocks 1" on the finding's page. A
		// label the rule refuses, or none, is said by the engine; a unit
		// missing or unknown is read off where the number was cited.
		label := strings.TrimSpace(c.Label)
		if label == "" || rule.Problem(label, MaxAnalystFactLabel) != "" {
			if label = rule.Said(label, MaxAnalystFactLabel); label == "" {
				label = rule.Said(labelOf(c.Key), MaxAnalystFactLabel)
			}
			mend(RepairEngineWords)
		}
		unit := c.Unit
		if (g.Units && unit == "") || (unit != "" && !unit.Valid()) {
			unit = unitOf(c)
			mend(RepairEngineWords)
		}
		facts[i].Label, facts[i].Unit = label, unit
	}
	said := func(text string, limit int) string {
		if rule.Problem(text, limit) == "" {
			return text
		}
		mend(RepairEngineWords)
		return rule.Said(text, limit)
	}
	headline, title, why, item := said(s.Headline, MaxAnalystTitle), said(s.Title, MaxAnalystTitle),
		said(s.Why, MaxAnalystWhy), said(s.Item, MaxAnalystTitle)
	if strings.TrimSpace(title) == "" {
		title = rule.headlineFrom(facts)
		mend(RepairEngineWords)
	}
	if g.Headlines && headline != "" {
		counted := make([]int64, 0, len(facts))
		for _, fact := range facts {
			counted = append(counted, fact.Value)
		}
		if !HeadlineGrounded(headline, counted) {
			headline = rule.headlineFrom(facts)
			mend(RepairEngineWords)
		}
	}
	severity := s.Severity
	if severity != SeverityCosts && severity != SeverityNote {
		severity = SeverityNote
		mend(RepairEngineWords)
	}
	subject, ok := subjectIn(g.Company, s.Subject, served)
	if !ok {
		subject = Subject{Kind: SubjectCompany}
		mend(RepairSubject)
	}
	// A FIX NOT BUILT LEAVES THE FINDING STANDING, with no change to send and a
	// plain line saying what a person would do.
	fix, ok := buildFix(s.Fix, served, g)
	if !ok {
		fix = Fix{Kind: FixNone, Options: []Option{}, Sentence: rule.fixWords(g.Company, s.Fix)}
		mend(RepairNoFix)
	}
	fix = costGate(g.Company, s, facts, fix)
	f := Finding{Class: ClassModel, Severity: severity, Actor: ActorOwner, Source: SourceModel,
		Area: AreaWork, Subject: subject, Title: title, Why: why, Item: item, Headline: headline,
		Evidence: facts, Records: records, Fix: fix}
	if s.Premise != nil {
		premise, ok := premiseOf(*s.Premise, served)
		if !ok {
			return Finding{}, DropWrongFact, nil
		}
		f.Premise = &premise
	}
	f.Focus = Fingerprint(f)
	if repeats(f, g.Rules) || slices.ContainsFunc(g.Rules, func(r Finding) bool { return Restates(f, r) }) {
		return Finding{}, DropRepeat, nil
	}
	if g.Answered[Fingerprint(f)] {
		return Finding{}, DropAnswered, nil
	}
	return f, "", repaired
}

// MaxAnalystRecords bounds the records one analyst finding names.
const MaxAnalystRecords = 5

// subjectIn is the submitted subject as the chart names it, false where it
// names a seat the chart does not hold, or a repository no answer named.
func subjectIn(c *config.Company, s Subject, served *Served) (Subject, bool) {
	switch s.Kind {
	case SubjectCompany:
		return Subject{Kind: SubjectCompany}, true
	case SubjectSeat:
		if role, _ := roleOf(c, s.Seat); role != nil {
			return Subject{Kind: SubjectSeat, Seat: s.Seat, Name: role.Name}, true
		}
	case SubjectRepository:
		if served.repository(s.Name) {
			return Subject{Kind: SubjectRepository, Name: s.Name}, true
		}
	}
	return Subject{}, false
}

// buildFix is the change the engine builds for f, checked as the entity
// route checks it; false where it cannot be built or does not check.
func buildFix(f SubmittedFix, served *Served, g Grounding) (Fix, bool) {
	none := Fix{Kind: FixNone, Options: []Option{}, Sentence: "Nothing to send: open the records to look."}
	switch f.Builder {
	case BuildNone, "":
		return none, true
	case BuildOpenItem:
		if !served.records[Record{Kind: RecordItem, ID: f.Target}] {
			return Fix{}, false
		}
		return Fix{Kind: FixOpenPage, Page: PageItem, Target: f.Target, Options: []Option{},
			Sentence: "Open the item."}, true
	case BuildOpenSeat:
		if role, _ := roleOf(g.Company, f.Target); role == nil || role.Kind == org.KindHuman {
			return Fix{}, false
		}
		return Fix{Kind: FixOpenPage, Page: PageSeat, Target: f.Target, Options: []Option{},
			Sentence: "Open the agent."}, true
	}
	role, _ := roleOf(g.Company, f.Seat)
	if role == nil || role.Kind == org.KindHuman {
		return Fix{}, false
	}
	var fix Fix
	switch f.Builder {
	case BuildRoundCap:
		if f.Value < 0 {
			return Fix{}, false
		}
		fix = Fix{Kind: FixConfigChange, Sentence: fmt.Sprintf("Change %s's round cap.", role.Name),
			Options: []Option{{Label: fmt.Sprintf("Set the cap to %d rounds", f.Value),
				Change: Change{Entity: EntityRoles, ID: f.Seat, Set: map[string]any{},
					Merge:   map[string]any{"sandbox": map[string]any{"max_turns": f.Value}},
					Summary: fmt.Sprintf("Set %s's round cap to %d", f.Seat, f.Value)}}}}
	case BuildTokenBudget:
		if f.Value <= 0 || !slices.Contains([]string{"day", "week", "month"}, f.Period) {
			return Fix{}, false
		}
		fix = Fix{Kind: FixConfigChange, Sentence: fmt.Sprintf("Change %s's %s budget.", role.Name, periodWord(f.Period)),
			Options: []Option{{Label: fmt.Sprintf("Set its %s budget to %s tokens", periodWord(f.Period), tokensSaid(int64(f.Value))),
				Change: Change{Entity: EntityRoles, ID: f.Seat, Set: map[string]any{},
					Merge:   map[string]any{"token_budget": map[string]any{f.Period: f.Value}},
					Summary: fmt.Sprintf("Set %s's %s token budget to %d", f.Seat, periodWord(f.Period), f.Value)}}}}
	default:
		return Fix{}, false
	}
	if g.DryRun == nil || g.DryRun(fix.Options[0].Change) != nil {
		return Fix{}, false
	}
	return fix, true
}

// repeats reports whether f says what a rule finding already says: every record
// it cites is cited by one rule finding about the same subject, or its change
// is one a rule finding offers.
func repeats(f Finding, rules []Finding) bool {
	for _, r := range rules {
		if r.Subject.Kind == f.Subject.Kind && r.Subject.Seat == f.Subject.Seat && r.Subject.Name == f.Subject.Name &&
			len(f.Records) > 0 && !slices.ContainsFunc(f.Records, func(x Record) bool { return !slices.Contains(r.Records, x) }) {
			return true
		}
		for _, o := range r.Fix.Options {
			for _, mine := range f.Fix.Options {
				if reflect.DeepEqual(o.Change.Merge, mine.Change.Merge) && reflect.DeepEqual(o.Change.Set, mine.Change.Set) &&
					o.Change.Entity == mine.Change.Entity && o.Change.ID == mine.Change.ID {
					return true
				}
			}
		}
	}
	return false
}

// Fingerprint names an analyst finding across runs: its subject, the records
// it cites and its kind of fix, never its words, which a model rephrases.
func Fingerprint(f Finding) string {
	ids := make([]string, 0, len(f.Records))
	for _, r := range f.Records {
		ids = append(ids, string(r.Kind)+":"+r.ID)
	}
	// A FINDING RESTING ON NUMBERS ALONE (an investigation's, about a model
	// entry's hours) is told apart by what it counts: the keys of its facts,
	// which stay the same however its numbers move.
	if len(ids) == 0 {
		for _, fact := range f.Evidence {
			ids = append(ids, "fact:"+fact.Key)
		}
	}
	slices.Sort(ids)
	sum := sha256.Sum256([]byte(strings.Join(append([]string{string(f.Subject.Kind), f.Subject.Seat,
		f.Subject.Name, string(f.Fix.Kind)}, ids...), "\x00")))
	return hex.EncodeToString(sum[:8])
}

// Verdict is why a person dismissed a model finding, as its next pass is told.
type Verdict string

// The two verdicts a pass is told: a finding that was wrong, and one already known.
const (
	VerdictWrong Verdict = "wrong"
	VerdictKnown Verdict = "known"
)

// AnswerState is one person's dismissal of one model finding, by fingerprint,
// with what it said so the next pass can be told.
type AnswerState struct {
	Fingerprint string    `json:"fingerprint"`
	Verdict     Verdict   `json:"verdict"`
	By          string    `json:"by"`
	At          time.Time `json:"at"`
	Title       string    `json:"title"`
	Subject     Subject   `json:"subject"`
}

// Answers is every dismissal a pass is told of.
type Answers []AnswerState

// Holding is the fingerprints a pass leaves off: every one dismissed as wrong
// or known, whose key [HoldFor] still holds.
func (a Answers) Holding(now time.Time) map[string]bool {
	out := map[string]bool{}
	for _, x := range a {
		reason := ReasonDismissedKnown
		if x.Verdict == VerdictWrong {
			reason = ReasonDismissedWrong
		}
		if span, forGood := HoldFor(reason); forGood || now.Sub(x.At) < span {
			out[x.Fingerprint] = true
		}
	}
	return out
}
