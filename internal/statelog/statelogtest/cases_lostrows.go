package statelogtest

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/statelog"
)

// LostAnswer is what becomes of a record that finds what another one made missing.
type LostAnswer string

const (
	// LeftOut — the domain's [statelog.Builder] names the row, so the record is left out whole.
	LeftOut LostAnswer = "left out"

	// Applies — it applies without the row, to other rows than with it, and Why says that they are right.
	Applies LostAnswer = "applies"

	// WritesHalf — it applies, and writes rows that make sense only beside the missing one. No domain that
	// implements [statelog.Builder] may be left with one whose loss that interface can name.
	WritesHalf LostAnswer = "writes half"

	// NeedsNothing — no other record's loss changes what it writes.
	NeedsNothing LostAnswer = "needs nothing"
)

// Lost is the answer of one kind of record where another's effect is missing.
type Lost struct {
	// Record is the one that goes looking, and Without the one whose effect is gone, each as "<kind>/<op>".
	// Without may name several, and is empty for one that needs nothing.
	Record  string
	Without []string

	Answer LostAnswer
	Why    string

	// Read says that the answer was read off the applier: no record of the candidate's history shows it.
	Read bool
}

// NothingLost is the answer of records that need none.
func NothingLost(records ...string) (out []Lost) {
	for _, record := range records {
		out = append(out, Lost{Record: record, Answer: NeedsNothing})
	}
	return out
}

// LostFramework is the answer of the framework's own four records, which every domain with an identity has.
func LostFramework() []Lost {
	return NothingLost("eviction/eviction", "generation/generation", "barrier/barrier", "trimmed/trimmed")
}

// LostRead is one answer, read off the applier, of each of records where without is lost.
func LostRead(answer LostAnswer, why string, without []string, records ...string) (out []Lost) {
	for _, record := range records {
		out = append(out, Lost{Record: record, Without: without, Answer: answer, Why: why, Read: true})
	}
	return out
}

// runLostRows holds a domain to an answer for every record that may find a row missing, since a decided loss
// ([statelog.Builder]) leaves the log going on without it. AN ERROR IS NEVER AN ANSWER: the log would stop at
// that record on every node, and at each try again.
func runLostRows(t *testing.T, new Factory) {
	t.Helper()
	t.Run("every record has an answer for what may be lost before it", func(t *testing.T) {
		c := new(t)
		values := func(rt reflect.Type) []string { return declaredValues(t, rt) }
		for _, err := range LostRowAnswers(c, values) {
			t.Error(err)
		}
	})
	t.Run("a record that builds on a lost one is left out, or its rows are the ones stated", func(t *testing.T) {
		if err := LostRows(t, new); err != nil {
			t.Fatal(err)
		}
	})
}

// LostRowAnswers reports each kind of record with no answer, each answer for a record the domain has none of,
// and each that says too little.
func LostRowAnswers(c Candidate, values func(reflect.Type) []string) (out []error) {
	name := c.Domain.Name()
	has := map[string]bool{}
	record := reflect.TypeOf(c.Record)
	_, opType := opOf(record)
	_, kindType := kindOf(record)
	kinds, ops := values(kindType), values(opType)
	if len(kinds) == 0 {
		kinds = c.Kinds // a record whose kind is a bare string, so no source declares them
	}
	for _, kind := range kinds {
		if len(ops) == 0 {
			has[kind] = true
		}
		for _, op := range ops {
			if c.Payload != nil {
				if _, err := c.Payload(kind, op); err != nil {
					continue
				}
			}
			has[kind+"/"+op] = true
		}
	}
	if len(has) == 0 {
		return []error{fmt.Errorf("%s states no kind of record, so nothing says what it has to answer for", name)}
	}
	answered := map[string]bool{}
	for _, lost := range c.Lost {
		answered[lost.Record] = true
		for _, named := range append([]string{lost.Record}, lost.Without...) {
			if !has[named] {
				out = append(out, fmt.Errorf("%s answers for %q, and has no such record", name, named))
			}
		}
		if (len(lost.Without) == 0) != (lost.Answer == NeedsNothing) {
			out = append(out, fmt.Errorf("%s says that %s %s without %q: a record needs nothing, or says what it needs",
				name, lost.Record, lost.Answer, lost.Without))
		}
		if (lost.Answer == Applies || lost.Answer == WritesHalf) && lost.Why == "" {
			out = append(out, fmt.Errorf("%s says that %s %s without %q, and not why", name, lost.Record, lost.Answer,
				lost.Without))
		}
	}
	for _, named := range slices.Sorted(maps.Keys(has)) {
		if !answered[named] {
			out = append(out, fmt.Errorf("%s has no answer for %s: say in the candidate's Lost what it does where a "+
				"record it builds on was lost with a decided loss, or that it needs none", name, named))
		}
	}
	return out
}

// lostRecord is one record of the candidate's history.
type lostRecord struct {
	rec   statelog.Record
	named string
}

// LostRows applies the candidate's history once whole, and once without each of its records. Every record
// after the missing one is left out as [statelog.Builder] has it, or writes what it wrote in the whole
// history, or else the candidate has an answer for it.
func LostRows(t *testing.T, new Factory) error {
	t.Helper()
	c := new(t)
	builder, builds := c.Applier.(statelog.Builder)
	if c.History == nil {
		if builds {
			return fmt.Errorf("%s says what its records build on, and its candidate has no History that shows it",
				c.Domain.Name())
		}
		return nil
	}
	history, err := lostHistory(c)
	if err != nil {
		return err
	}
	db := openEstate(t, c)
	w, err := db.Writer(t.Context())
	if err != nil {
		t.Fatalf("pin a writer: %v", err)
	}
	defer func() { _ = w.Close() }()

	opts := statelog.ApplyOptions{Now: suiteInstant, StoredAt: suiteInstant, ArbitratedKinds: c.spec().ArbitratedKinds,
		MaxVariables: db.Caps().MaxVariables}
	var errs []error
	run := func(without int) (out []lostOutcome) {
		undone := errors.New("undone")
		if err := w.Tx(t.Context(), func(tx *sql.Tx) (err error) {
			if out, err = applyWithout(t.Context(), c, builder, tx, history, without, opts); err != nil {
				return err
			}
			return undone
		}); !errors.Is(err, undone) {
			errs = append(errs, err)
		}
		return out
	}
	whole := run(-1)
	if len(errs) > 0 {
		return fmt.Errorf("the whole history: %w", errors.Join(errs...))
	}
	for i, out := range whole {
		if out.leftOut {
			errs = append(errs, fmt.Errorf("%s at %d is left out of the whole history: nothing is lost there",
				history[i].named, i+1))
		}
	}
	shown := map[int]bool{}
	for without := range history {
		errs = append(errs, lostWithout(c, history, whole, run(without), without, shown)...)
	}
	for i, lost := range c.Lost {
		if !shown[i] && !lost.Read && lost.Answer != NeedsNothing {
			errs = append(errs, fmt.Errorf("%s says that %s %s without %q, and no record of its history shows it",
				c.Domain.Name(), lost.Record, lost.Answer, lost.Without))
		}
	}
	return errors.Join(errs...)
}

// suiteInstant is the one instant of everything this case applies.
var suiteInstant = time.Unix(1_700_000_000, 0).UTC()

// lostHistory is the candidate's history as records of its log.
func lostHistory(c Candidate) (out []lostRecord, err error) {
	bodies, err := c.History()
	if err != nil {
		return nil, fmt.Errorf("%s's history: %w", c.Domain.Name(), err)
	}
	for i, body := range bodies {
		env, err := c.Domain.Envelope(body)
		if err != nil {
			return nil, fmt.Errorf("%s's history at %d: %w", c.Domain.Name(), i+1, err)
		}
		named := env.Subject.Kind
		if env.Op != "" {
			named += "/" + env.Op
		}
		out = append(out, lostRecord{named: named, rec: statelog.Record{Envelope: env, Payload: body, StoredAt: suiteInstant,
			Position: statelog.Position{Stream: c.spec().Name, Generation: 1, Seq: uint64(i + 1)}}})
	}
	return out, nil
}

// EncodedHistory is records as the log holds them, and one of each of the framework's kinds after them.
func EncodedHistory[R any, K ~string](records []R, encode func(R) ([]byte, error),
	suite func(kind, id, op string, needs []string) ([]byte, error), kinds ...K) (out [][]byte, err error) {

	for i, rec := range records {
		body, err := encode(rec)
		if err != nil {
			return nil, fmt.Errorf("record %d: %w", i+1, err)
		}
		out = append(out, body)
	}
	for _, kind := range kinds {
		body, err := suite(string(kind), "suite-peer", "op-lost-"+string(kind), nil)
		if err != nil {
			return nil, fmt.Errorf("the %s: %w", kind, err)
		}
		out = append(out, body)
	}
	return out, nil
}

// lostOutcome is what became of one record: left out, or the rows it took away and wrote.
type lostOutcome struct {
	leftOut bool
	wrote   string
}

// applyWithout applies history but for the record at without, as a node does whose rows went on without it.
func applyWithout(ctx context.Context, c Candidate, builder statelog.Builder, tx *sql.Tx, history []lostRecord,
	without int, opts statelog.ApplyOptions) (out []lostOutcome, err error) {

	missing := ""
	if without >= 0 {
		missing = fmt.Sprintf(" without the %s at %d", history[without].named, without+1)
	}
	before, err := renderTables(ctx, tx, c.Domain.Tables())
	if err != nil {
		return nil, err
	}
	for i, h := range history {
		if i == without {
			out = append(out, lostOutcome{})
			continue
		}
		lacks, err := lacksRow(ctx, builder, tx, h.rec)
		if err != nil {
			return nil, fmt.Errorf("ask %s at %d%s: %w", h.named, i+1, missing, err)
		}
		if lacks {
			out = append(out, lostOutcome{leftOut: true})
			continue
		}
		if err := applyOne(ctx, c, tx, h.rec, opts); err != nil {
			return nil, fmt.Errorf("the log stops at %s at %d%s, and at each try again: %w", h.named, i+1, missing, err)
		}
		after, err := renderTables(ctx, tx, c.Domain.Tables())
		if err != nil {
			return nil, err
		}
		out = append(out, lostOutcome{wrote: rowsMoved(before, after)})
		before = after
	}
	return out, nil
}

// lacksRow asks as the framework does.
func lacksRow(ctx context.Context, builder statelog.Builder, tx *sql.Tx, rec statelog.Record) (bool, error) {
	if builder == nil {
		return false, nil
	}
	needs, err := builder.BuildsOn(rec)
	if err != nil {
		return false, err
	}
	for _, row := range needs {
		if held, err := builder.HoldsRow(ctx, tx, row); err != nil || !held {
			return !held && err == nil, err
		}
	}
	return false, nil
}

// lostWithout judges one run: each record whose outcome isn't the whole history's needs an answer for the
// record that is missing, or for one that this loss had left out or had changed before it.
func lostWithout(c Candidate, history []lostRecord, whole, now []lostOutcome, without int, shown map[int]bool) (errs []error) {
	moved := map[string]bool{history[without].named: true}
	for i := without + 1; i < len(now); i++ {
		if now[i] == whole[i] {
			continue
		}
		explained := false
		for at, lost := range c.Lost {
			if lost.Record != history[i].named || (lost.Answer == LeftOut) != now[i].leftOut || lost.Answer == NeedsNothing ||
				!slices.ContainsFunc(lost.Without, func(named string) bool { return moved[named] }) {
				continue
			}
			explained, shown[at] = true, true
		}
		if !explained {
			what := "writes other rows"
			if now[i].leftOut {
				what = "is left out"
			}
			errs = append(errs, fmt.Errorf("%s at %d %s once the %s at %d is lost, and the candidate has no answer that "+
				"says so:\n  with it:    %s\n  without it: %s", history[i].named, i+1, what, history[without].named, without+1,
				oneLine(whole[i].wrote), oneLine(now[i].wrote)))
		}
		moved[history[i].named] = true
	}
	return errs
}

// renderTables is every declared table's rows, by its name.
func renderTables(ctx context.Context, tx *sql.Tx, tables map[string]statelog.TableClass) (map[string]string, error) {
	out := map[string]string{}
	for name := range tables {
		rendered, err := renderTable(ctx, tx, name)
		if err != nil {
			return nil, fmt.Errorf("read %s: %w", name, err)
		}
		out[name] = rendered
	}
	return out, nil
}

// rowsMoved is each row that one record took away ("-") and wrote ("+"), in order.
func rowsMoved(before, after map[string]string) string {
	var out []string
	for name := range after {
		if before[name] == after[name] {
			continue
		}
		was, is := strings.Split(before[name], "\n"), strings.Split(after[name], "\n")
		for _, row := range was {
			if row != "" && !slices.Contains(is, row) {
				out = append(out, name+" - "+row)
			}
		}
		for _, row := range is {
			if row != "" && !slices.Contains(was, row) {
				out = append(out, name+" + "+row)
			}
		}
	}
	slices.Sort(out)
	return strings.Join(out, "\n")
}
