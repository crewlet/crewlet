package search

import (
	"fmt"
	"math"
	"slices"
	"strconv"

	"github.com/crewlet/crewlet/internal/statelog"
)

// THE INDEX'S OWN RECORDS on the vector log (ADR-0028). The centroids are the
// product of a training no node should repeat (a seeded k-means plus a recall
// measurement over the exact vectors). The embedding duty, the log's one writer,
// PUBLISHES them, so the applier that writes the indexed rows writes the index:
// every holder has the same one at the same position, and a snapshot carries it.

// The index's generation is the record's POSITION, never a counter: a counter
// the duty minted ("last plus one") can be minted twice by a publish of unknown
// outcome or a lease moving mid-training, and a replay would hold the second's
// centroids under the number every live node filed its rows against the first's.
// Its sequence is minted once by the broker, and the generation before it is each
// node's own ([indexName]): on every node two trainings are two positions, and a
// row filed under the earlier is stale, not wrong.

// The re-filing is records too: a node re-filing itself would do it at one log
// point live and another on replay, and a snapshot between would carry half of
// each. So the duty publishes [OpReassign] records, each naming one batch of the
// index's ROLLOUT, applied in log order, never the corpus in one transaction.
// The rollout's key ranges are cut ONCE, by the training, and carried in the
// centroids record ([IndexRecord] Rollout): cut afresh per publication, a
// re-publication after new ids shifted every boundary, and a compacted log
// holding a mix of two cuts no longer tiled the key space, leaving rows unfiled
// for ever unnoticed. With ranges a function of the index, every
// publication of batch n says the same thing, so any mix tiles.

// Each batch's subject names its INDEX ([indexName]) as well as its number, so a
// batch of one index never supersedes another's, even from a second publisher that
// had not seen its index replaced. A retired index's batches leave with the
// stream's age bound ([VectorLogMaxAge]) and apply as nothing meanwhile.
//
// Everything about an index NESTS under its centroids ([IndexScopePath]): a
// batch or measurement means something only against the index it names, so a
// node deferring a centroids record (one a newer build reshaped) retains those
// behind it and applies them after, not first as no-ops that never re-file the
// rows.

// IndexSource is the subject KIND every record about the index is filed under.
//
// NOT A SOURCE this build embeds — [Sources] does not list it — but the same
// field of the same subject on the wire, because the envelope's shape is fixed
// for every build ([RecordEnvelope]).
const IndexSource Source = "ivf"

// IndexCentroids is the one subject the installed index lives on, so the
// compacted log keeps exactly the current one.
var IndexCentroids = Subject{Source: IndexSource, ID: "centroids"}

// ReassignSubject is batch n of the rollout of the index named index ([indexName]).
//
// QUALIFIED BY THE INDEX: see the file's doc. The compaction keeps one record
// per (index, batch), which is exactly one statement of one range.
func ReassignSubject(index string, batch int) Subject {
	return Subject{Source: IndexSource, ID: "reassign." + index + "." + strconv.Itoa(batch)}
}

// MeasureSubject is where the measurements of one index are published: one
// subject per index, so the compaction keeps the newest measurement of each and
// none of one index can replace another's.
func MeasureSubject(index string) Subject {
	return Subject{Source: IndexSource, ID: "measure." + index}
}

// indexName names the index a centroids record installed, the same on every node:
// the record's sequence and the start of its centroids' digest.
//
// NEVER THE GENERATION. Each data node re-anchors its own copy of this log, so one
// record is applied under two generations in one fleet, and a batch named by the
// publisher's would re-file nothing on the other. The digest is what tells two
// indexes at one sequence apart, which a log restored from an older copy can hold.
func indexName(generation int64, digest string) string {
	return fmt.Sprintf("%d-%.12s", generation%statelog.GenerationStride, digest)
}

// IndexScopeRoot is the scope level every index record lives under.
//
// A ROOT OF ITS OWN, beside the documents' [ScopeRoot] rather than under it,
// because an index record writes no document: a deferred centroids record on
// an older build must not block — or be blocked by — a read or a write of any
// document, and a path under [ScopeRoot] would cover every one of them.
const IndexScopeRoot = "ivf"

// IndexScopePath is an index record's one scope path: the centroids record's
// own, and every other index record's BENEATH it — see the file's doc.
func IndexScopePath(subject Subject) string {
	centroids := IndexScopeRoot + statelog.ScopeSeparator + IndexCentroids.String()
	if subject == IndexCentroids {
		return centroids
	}
	return centroids + statelog.ScopeSeparator + subject.ID
}

// IndexRecord is the corpus's semantic index as the duty trained it — or
// the verdict that it has none.
type IndexRecord struct {
	// Log is the vector log the index was trained for, and Basis the
	// generation it replaces, as the trainer holds it — zero for the first. Seed is the training's
	// seed, [IVFSeed] of the two: carried so an operator, or a test, can
	// re-train it bit for bit.
	Log   string `json:"log"`
	Basis int64  `json:"basis"`
	Seed  uint64 `json:"seed"`

	// Lists is how many lists the index has. ZERO IS A VERDICT, not an
	// absence: the corpus has no index and every search scans, because it
	// is below [IVFMinCorpus] or because no probe count within
	// [IVFProbeCeiling] met the floor (Why says which).
	Lists int `json:"lists"`

	// Probes is how many lists a search reads: the smallest count whose
	// measured recall met the floor with no head miss ([ChooseProbes]).
	Probes int `json:"probes,omitempty"`

	// TrainedOn is how many sources the corpus held when it was
	// trained, which is what the retrain rule is read at.
	TrainedOn int `json:"trained_on"`

	// Largest is the most rows the training filed in any one list. The
	// imbalance rule judges a list's growth AGAINST THIS rather than against
	// the mean alone: a corpus with many identical codes — blank tasks, a
	// template copied a thousand times — piles into one list whatever the
	// seed, and an absolute rule retrained it every other tick for ever.
	Largest int `json:"largest,omitempty"`

	// Measurement is what the training measured against the exact scan —
	// at Probes, or at every list on a verdict that the index was not worth
	// installing. Nil when nothing was measured: a corpus retired for its
	// size is one nobody measured.
	Measurement *Measurement `json:"measurement,omitempty"`

	// Why is the verdict's reason, empty on an installed index.
	Why IndexVerdict `json:"why,omitempty"`

	// Centroids are [IVF.Bytes]: Lists codes of the record's width.
	Centroids []byte `json:"centroids,omitempty"`

	// Rollout is the index's re-filing, cut once by the training: batch n
	// re-files Rollout[n]. Together the ranges tile every listed source's
	// whole key space — see [RolloutRanges].
	Rollout []RolloutRange `json:"rollout,omitempty"`
}

// RolloutRange is one batch of a rollout: the ids of one source in [From, To),
// From empty meaning the source's start and To empty its end.
//
// A RANGE OF ONE SOURCE'S IDS, so the apply is a seek on the narrow table's
// primary key, `(source, source_id)`, rather than a comparison across two
// columns no index serves.
type RolloutRange struct {
	Source Source `json:"source"`
	From   string `json:"from,omitempty"`
	To     string `json:"to,omitempty"`
}

// Holds reports whether the range covers one source id.
func (r RolloutRange) Holds(source Source, id string) bool {
	return r.Source == source && id >= r.From && (r.To == "" || id < r.To)
}

// Measurement is what one measurement of an index found against the exact
// scan, summarised over every query shape it measured ([QueryShape]).
//
// THE WORST SHAPE'S RECALL AND FLOOR, and every shape's head misses: the
// index passed only if every shape met its own floor with no head miss, and
// the shape closest to failing is the one an operator needs named.
type Measurement struct {
	// Sources is how many sources the corpus held when it was measured.
	Sources int `json:"sources"`

	// Recall and Floor are the worst shape's: its mean recall, and the
	// floor [FloorAt] puts on the corpus that shape searches.
	Recall float64 `json:"recall"`
	Floor  float64 `json:"floor"`

	// Shape is which shape that was, and ShapeSource its source when the
	// shape names one.
	Shape       QueryShape `json:"shape"`
	ShapeSource Source     `json:"shape_source,omitempty"`

	// HeadMisses is how many documents of an exact top ten every shape's
	// queries lost, together.
	HeadMisses int `json:"head_misses,omitempty"`
}

// Passed reports whether every shape met its floor with no head miss.
//
// The worst shape's margin decides the first half and the total the second,
// which is the judgement [EvalReport.Passed] makes shape by shape.
func (m Measurement) Passed() bool { return m.Recall >= m.Floor && m.HeadMisses == 0 }

// validate refuses a measurement no measuring could have produced.
//
// STRUCTURE ONLY, for [IndexRecord.validate]'s reason: a shape this build has
// not heard of is a later build's report, and a report is not a rule.
func (m Measurement) validate() error {
	if m.Sources < 0 || m.HeadMisses < 0 {
		return fmt.Errorf("search: a measurement over %d sources with %d head "+
			"misses", m.Sources, m.HeadMisses)
	}
	for _, v := range []float64{m.Recall, m.Floor} {
		if math.IsNaN(v) || v < 0 || v > 1 {
			return fmt.Errorf("search: a measurement's recall %v or floor %v is "+
				"outside [0, 1]", m.Recall, m.Floor)
		}
	}
	if m.Shape == "" {
		return fmt.Errorf("search: a measurement names no shape")
	}
	return nil
}

// IndexVerdict is why the corpus has no index.
type IndexVerdict string

const (
	// VerdictTooSmall is a corpus below [IVFMinCorpus].
	VerdictTooSmall IndexVerdict = "below_min_corpus"

	// VerdictNotWorthwhile is an index whose recall needed more than
	// [IVFProbeCeiling] of its lists — or every list and still missed the
	// floor, which the recorded measurement says.
	VerdictNotWorthwhile IndexVerdict = "not_worthwhile"
)

// IndexVerdicts is every verdict this build writes.
var IndexVerdicts = []IndexVerdict{VerdictTooSmall, VerdictNotWorthwhile}

// Valid reports whether a verdict off the wire is one this build knows.
func (v IndexVerdict) Valid() bool { return slices.Contains(IndexVerdicts, v) }

// validate refuses an index record no training could have written.
//
// STRUCTURE ONLY — the shape of the bytes and the ranges, never a TUNING
// CONSTANT. A decoded record is a record another build wrote, and a check
// against this build's [IVFMaxLists] would refuse, as a writer fault, the
// index of a later build that raised the ceiling and wrote it at the same
// version because the record's shape did not change: every older node of the
// upgrade would fail the record on every redelivery. The ceilings are the
// trainer's to respect ([IVFLists]); a reader applies what the structure
// allows. The same goes for a verdict this build has not heard of: a record
// with no lists is "no index" whatever it calls the reason.
func (x IndexRecord) validate(model string, dim int) error {
	if model == "" || dim <= 0 {
		return fmt.Errorf("search: an index record names no embedding space — "+
			"an index trained in one space and probed with a query from another "+
			"ranks arithmetic on incompatible codes (model %q, width %d)", model, dim)
	}
	if !isToken(x.Log) {
		return fmt.Errorf("search: an index record names no vector log (%q) — "+
			"its training's seed is derived from it, so without it the index "+
			"cannot be trained again bit for bit", x.Log)
	}
	if x.Measurement != nil {
		if err := x.Measurement.validate(); err != nil {
			return err
		}
	}
	if x.TrainedOn < 0 || x.Largest < 0 {
		return fmt.Errorf("search: an index trained on %d sources with a largest "+
			"list of %d", x.TrainedOn, x.Largest)
	}
	if x.Lists == 0 {
		if x.Why == "" || len(x.Centroids) != 0 || len(x.Rollout) != 0 {
			return fmt.Errorf("search: an index record with no lists must say "+
				"why (%q) and carry no centroids (%d bytes) and no rollout (%d "+
				"batches)", x.Why, len(x.Centroids), len(x.Rollout))
		}
		return nil
	}
	if x.Why != "" {
		return fmt.Errorf("search: an installed index carries the verdict %q", x.Why)
	}
	if x.Lists < 0 || x.Probes < 1 || x.Probes > x.Lists {
		return fmt.Errorf("search: an index of %d lists probing %d — a probe "+
			"reads at least one list and at most every one", x.Lists, x.Probes)
	}
	if want := 8 * CodeWords(dim) * x.Lists; len(x.Centroids) != want {
		return fmt.Errorf("search: an index of %d lists at %d dimensions carries "+
			"%d centroid bytes, not %d", x.Lists, dim, len(x.Centroids), want)
	}
	return validateRollout(x.Rollout)
}

// validateRollout refuses ranges that do not tile their sources: grouped by
// source in ascending order, each source's ranges contiguous from its start to
// its end. A gap is a row no batch ever re-files; an overlap is one two
// batches do.
func validateRollout(rollout []RolloutRange) error {
	if len(rollout) == 0 {
		return fmt.Errorf("search: an installed index carries no rollout — its " +
			"older rows could never be re-filed under it")
	}
	for i, r := range rollout {
		if !isToken(string(r.Source)) {
			return fmt.Errorf("search: rollout batch %d names the source %q", i, r.Source)
		}
		first := i == 0 || rollout[i-1].Source != r.Source
		last := i == len(rollout)-1 || rollout[i+1].Source != r.Source
		switch {
		case first && i > 0 && rollout[i-1].Source > r.Source:
			return fmt.Errorf("search: rollout batch %d's source %q follows %q — "+
				"the batches are grouped by source in ascending order, so a "+
				"source cannot appear twice", i, r.Source, rollout[i-1].Source)
		case first && r.From != "":
			return fmt.Errorf("search: rollout batch %d opens %s at %q rather than "+
				"at its start", i, r.Source, r.From)
		case !first && r.From != rollout[i-1].To:
			return fmt.Errorf("search: rollout batch %d starts %s at %q and the "+
				"batch before it ends at %q", i, r.Source, r.From, rollout[i-1].To)
		case r.To != "" && r.To <= r.From:
			return fmt.Errorf("search: rollout batch %d's range [%q, %q) is empty",
				i, r.From, r.To)
		case last && r.To != "":
			return fmt.Errorf("search: rollout batch %d closes %s at %q rather "+
				"than at its end", i, r.Source, r.To)
		case !last && r.To == "":
			return fmt.Errorf("search: rollout batch %d runs %s to its end with "+
				"another batch of it after", i, r.Source)
		}
	}
	return nil
}

// ReassignRecord re-files one batch of an index's rollout.
//
// IT NAMES THE BATCH AND NOT THE RANGE: the range is the one the index's own
// centroids record fixed ([IndexRecord] Rollout), so no publication of a batch
// can say anything but what every other publication of it said.
type ReassignRecord struct {
	// Name is the index the rows are re-filed under ([IndexHead.Name]).
	// A batch naming any other applies nothing: its index has been replaced.
	Name string `json:"name"`

	// Batch is which range of the index's rollout this re-files, and
	// Batches how many the rollout has, for an operator reading the log.
	Batch   int `json:"batch"`
	Batches int `json:"batches"`
}

// validate refuses a batch that cannot re-file anything.
func (r ReassignRecord) validate(subject Subject) error {
	if !isToken(r.Name) {
		return fmt.Errorf("search: a reassign record names no index (%q)", r.Name)
	}
	if r.Batch < 0 || r.Batch >= r.Batches {
		return fmt.Errorf("search: reassign batch %d of %d", r.Batch, r.Batches)
	}
	if subject != ReassignSubject(r.Name, r.Batch) {
		return fmt.Errorf("search: reassign batch %d of index %s on subject %s — "+
			"each batch of each index has its own subject, %s, so the compaction "+
			"keeps one statement of each", r.Batch, r.Name, subject,
			ReassignSubject(r.Name, r.Batch))
	}
	return nil
}

// MeasureRecord is a later measurement of an installed index, against the
// corpus as it is now: the probe count that meets the floor today, and what it
// measured.
//
// A RECORD OF ITS OWN rather than a re-published centroids record, because a
// probe count is a fact about how the index is READ and changes no row: a new
// centroids record is a new generation, and every row of the corpus would
// be re-filed to change one number.
type MeasureRecord struct {
	// Name is the index measured ([IndexHead.Name]). Any other index's
	// measurement applies nothing.
	Name string `json:"name"`

	// Probes is the smallest probe count that met the floor with no head
	// miss, which searches read from the moment this applies.
	Probes int `json:"probes"`

	// Measurement is what that count measured.
	Measurement Measurement `json:"measurement"`
}

// validate refuses a measurement that could not have come from a measuring.
func (m MeasureRecord) validate(subject Subject) error {
	if !isToken(m.Name) || m.Probes < 1 {
		return fmt.Errorf("search: a measurement of index %q at %d probes", m.Name, m.Probes)
	}
	if subject != MeasureSubject(m.Name) {
		return fmt.Errorf("search: a measurement of index %s on subject %s — "+
			"each index's measurements have their own subject, %s", m.Name,
			subject, MeasureSubject(m.Name))
	}
	return m.Measurement.validate()
}
