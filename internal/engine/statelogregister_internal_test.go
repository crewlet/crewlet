package engine

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/accessdomain"
	"github.com/crewlet/crewlet/internal/advisordomain"
	"github.com/crewlet/crewlet/internal/artifactdata"
	"github.com/crewlet/crewlet/internal/artifactsdomain"
	"github.com/crewlet/crewlet/internal/assistantdomain"
	"github.com/crewlet/crewlet/internal/atlasdomain"
	"github.com/crewlet/crewlet/internal/changefeed"
	"github.com/crewlet/crewlet/internal/chatlet"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/doclet"
	"github.com/crewlet/crewlet/internal/emaildomain"
	"github.com/crewlet/crewlet/internal/executordomain"
	"github.com/crewlet/crewlet/internal/gitlet"
	"github.com/crewlet/crewlet/internal/iamdomain"
	"github.com/crewlet/crewlet/internal/queue/jetstream"
	"github.com/crewlet/crewlet/internal/recordseal"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/store"
	"github.com/crewlet/crewlet/internal/usage"
	"github.com/crewlet/crewlet/internal/worklet"
)

// The register is the one place a domain is declared: these tests hold every
// entry complete, every decision stated rather than inferred from an omission,
// and the written order the one every operator surface reports in. Each carries
// the control that makes it fail.

// TestEveryRegisteredDomainHasEveryConstructor is the walk itself: the
// register this build ships passes its own boot check.
func TestEveryRegisteredDomainHasEveryConstructor(t *testing.T) {
	if err := checkRegister(register()); err != nil {
		t.Fatalf("the register this build ships does not pass its own boot check: %v", err)
	}
	for _, entry := range register() {
		name := entry.Domain.Name()
		if entry.NewApplier == nil || entry.NewSeams == nil || entry.Ceiling == nil {
			t.Errorf("%s: an entry reached the walk with a nil constructor", name)
		}
	}
}

// TestANilApplierFailsTheBootCheck is that walk's control: the entry a domain
// would land with before its applier exists is refused, naming the domain, at
// the check rather than at the moment some switch happened to be consulted.
func TestANilApplierFailsTheBootCheck(t *testing.T) {
	entries := register()
	entries[0].NewApplier = nil
	err := checkRegister(entries)
	if err == nil {
		t.Fatal("a register entry with no applier passed the boot check, so a node would " +
			"consume that domain's records and produce no rows")
	}
	if !strings.Contains(err.Error(), entries[0].Domain.Name()) {
		t.Errorf("the refusal does not name the domain: %v", err)
	}
}

// TestACeilingWithNoFloorFailsTheBootCheck is the same control for the floor a
// ceiling's field accepts: without it, a boot the broker refuses cannot say how
// small a ceiling to set, and read as zero it would offer a smaller one for
// every log, the identity estate's at its floor included.
func TestACeilingWithNoFloorFailsTheBootCheck(t *testing.T) {
	entries := register()
	last := len(entries) - 1
	declared := entries[last].Ceiling
	entries[last].Ceiling = func(stream config.Stream, free int64) domainCeiling {
		ceiling := declared(stream, free)
		ceiling.Floor = 0
		return ceiling
	}
	err := checkRegister(entries)
	if err == nil {
		t.Fatal("a register entry whose ceiling declares no floor passed the boot check")
	}
	if !strings.Contains(err.Error(), entries[last].Domain.Name()) {
		t.Errorf("the refusal does not name the domain: %v", err)
	}
}

// TestNoWriteAuthorityFailsTheBootCheck is the same control for the seams.
func TestNoWriteAuthorityFailsTheBootCheck(t *testing.T) {
	entries := register()
	entries[1].NewSeams = nil
	err := checkRegister(entries)
	if err == nil {
		t.Fatal("a register entry with no write authority passed the boot check")
	}
	if !strings.Contains(err.Error(), "append") {
		t.Errorf("the refusal does not say what the missing seam costs: %v", err)
	}
}

// TestABarrierDecisionIsExplicit: granting no linearizable read (the usage log)
// is a legitimate declaration that must be told from an author who never
// decided, so stating neither is a boot failure, and so is stating both.
func TestABarrierDecisionIsExplicit(t *testing.T) {
	stated := map[string]bool{}
	for _, entry := range register() {
		if (entry.Barrier != nil) == entry.NoBarrier {
			t.Fatalf("%s states %s about its barrier", entry.Domain.Name(), statedBarrier(entry))
		}
		stated[entry.Domain.Name()] = entry.Barrier != nil
	}
	// The shipped answers for EVERY registered domain, so one silently losing
	// its read index fails here; docs/guides/consistency.md publishes them all.
	shipped := map[string]bool{
		worklet.Domain{}.Name():   true,
		doclet.Domain{}.Name():    true,
		iamdomain.Domain{}.Name(): true,
		usage.Domain{}.Name():     false,
		gitlet.Domain{}.Name():    true,

		artifactsdomain.Domain{}.Name(): true,
		artifactdata.Domain{}.Name():    true,
		// A BARRIER, as every identity-claiming log has: nothing in this
		// release reads the assistant's log at linearizable, and the
		// barrier is what the gate reserve is proved against there.
		assistantdomain.Domain{}.Name(): true,
		chatlet.Domain{}.Name():         true,
		// A BARRIER, because a seat reads a conversation's head at
		// linearizable: an end another node published must be applied
		// before the next turn reads it.
		executordomain.Domain{}.Name(): true,
		// A BARRIER, because a turn's dispatch reads its seat's baseline at
		// linearizable: a told record another node published must be applied
		// before the next turn diffs against it.
		accessdomain.Domain{}.Name(): true,
		// A BARRIER, for every strict log's reason: a read may ask for
		// linearizable, though none does today.
		atlasdomain.Domain{}.Name(): true,
		// A BARRIER, for every strict log's reason: a read may ask for
		// linearizable, though none does today.
		advisordomain.Domain{}.Name(): true,
		// A BARRIER: an email that this node's rows don't hold is asked for
		// again on rows that hold the whole log.
		emaildomain.Domain{}.Name(): true,
	}
	for name, want := range shipped {
		if got, held := stated[name]; !held || got != want {
			t.Errorf("%s: barrier declared %v, want %v (held %v)", name, got, want, held)
		}
	}
	for name := range stated {
		if _, pinned := shipped[name]; !pinned {
			t.Errorf("%s is registered and its barrier decision is pinned nowhere "+
				"— say here, and in docs/guides/consistency.md, whether it grants "+
				"linearizable", name)
		}
	}

	// CONTROL, both ways round: neither is refused, and so is both.
	neither := register()
	neither[0].Barrier, neither[0].NoBarrier = nil, false
	if err := checkRegister(neither); err == nil {
		t.Error("an entry that states neither a barrier nor NoBarrier passed the boot check, " +
			"so a domain could lose its linearizable read with nothing to read off the source")
	}
	both := register()
	both[slices.IndexFunc(both, func(r registration) bool { return r.NoBarrier })].Barrier = worklet.EncodeBarrier
	if err := checkRegister(both); err == nil {
		t.Error("an entry that states both a barrier and NoBarrier passed the boot check")
	}
}

// EVERY BARRIER DECLARES ITS READ MODEL, AND NOTHING ELSE DOES.
//
// A domain's read model is how many linearizable reads a day each agent seat
// puts on its own log: the census `census_drift` holds the log to, and a term
// in its ceiling. A boot refuses a barrier stated without one, a model stated
// beside NoBarrier, and a negative rate.
//
// The shipped figures are pinned AS LITERALS, so moving one is a change in this
// diff: 125 a seat a day on the tracker's, the knowledge base's, the artifacts',
// the artifact datastore's and Gitlet's logs, chat's 120, the executor log's 150
// (its launches' four reads a turn plus one executor read of the seat's
// sessions), and zero on the identity estate's and the Dashboard Assistant's.
func TestEveryBarrierDeclaresItsReadModel(t *testing.T) {
	shipped := map[string]*int{
		worklet.Domain{}.Name():   new(125),
		doclet.Domain{}.Name():    new(125),
		iamdomain.Domain{}.Name(): new(0),
		usage.Domain{}.Name():     nil,

		artifactsdomain.Domain{}.Name(): new(125),
		artifactdata.Domain{}.Name():    new(125),
		chatlet.Domain{}.Name():         new(120),
		assistantdomain.Domain{}.Name(): new(0),
		executordomain.Domain{}.Name():  new(150),
		// The tracker's figure: a seat's code tools read at linearizable.
		gitlet.Domain{}.Name(): new(125),
		// One read a turn, the dispatch's of what the seat was last told
		// (seatTold), at thirty turns a seat a day; a review of a seat's
		// access reads it only when that access changed.
		accessdomain.Domain{}.Name(): new(30),
		// One barrier a turn that reads the atlas, at thirty turns a seat a
		// day: an agent's atlas tools read at the seat surface's
		// linearizable, while a person's edit decides from the entry's
		// version in its own snapshot.
		atlasdomain.Domain{}.Name(): new(30),
		// No read takes a barrier: the duty decides each write in its own
		// snapshot and the page reads at session.
		advisordomain.Domain{}.Name(): new(0),
		// One for an email as a rule, where a call finds nothing to change, and
		// half of what a company receives in a day where it sets no budget.
		emaildomain.Domain{}.Name(): new(100),
	}
	for _, entry := range register() {
		name := entry.Domain.Name()
		want, pinned := shipped[name]
		if !pinned {
			t.Errorf("%s is registered and its read model is pinned nowhere — say "+
				"here how many linearizable reads a day each seat puts on its log", name)
			continue
		}
		switch {
		case want == nil && entry.Reads != nil:
			t.Errorf("%s declares a read model of %d a seat a day, want none", name,
				entry.Reads.PerSeatDay)
		case want != nil && entry.Reads == nil:
			t.Errorf("%s declares no read model, want %d a seat a day", name, *want)
		case want != nil && entry.Reads.PerSeatDay != *want:
			t.Errorf("%s declares %d linearizable reads a seat a day, want %d", name,
				entry.Reads.PerSeatDay, *want)
		}
	}
	if err := checkRegister(register()); err != nil {
		t.Fatalf("the shipped register fails its own boot check: %v", err)
	}

	for _, tc := range []struct {
		name  string
		bend  func(entries []registration)
		names string
	}{
		{name: "a barrier with no read model", names: worklet.Domain{}.Name(),
			bend: func(e []registration) { e[0].Reads = nil }},
		{name: "a read model beside NoBarrier", names: usageName,
			bend: func(e []registration) {
				for i := range e {
					if e[i].NoBarrier {
						e[i].Reads = &statelog.ReadModel{}
					}
				}
			}},
		{name: "a negative rate", names: worklet.Domain{}.Name(),
			bend: func(e []registration) { e[0].Reads = &statelog.ReadModel{PerSeatDay: -1} }},
	} {
		entries := register()
		tc.bend(entries)
		err := checkRegister(entries)
		if err == nil || !strings.Contains(err.Error(), tc.names) {
			t.Errorf("%s passed the boot check (%v), want a refusal naming %s",
				tc.name, err, tc.names)
		}
	}
}

// A REGISTERED DOMAIN WITH NO GENERATION RECORD FAILS THE BOOT CHECK.
//
// A reanchor opens a generation with the domain's own record, so without one a
// log a restored broker left behind could never be re-anchored. A domain that
// keeps none says so through its own encoder, as the usage log does.
func TestADomainWithNoGenerationRecordFailsTheBootCheck(t *testing.T) {
	for _, entry := range register() {
		if entry.Generation == nil {
			t.Errorf("%s declares no generation record, so its log could never "+
				"be re-anchored", entry.Domain.Name())
		}
	}
	entries := register()
	last := len(entries) - 1
	entries[last].Generation = nil
	err := checkRegister(entries)
	if err == nil {
		t.Fatal("a register entry with no generation record passed the boot check")
	}
	if !strings.Contains(err.Error(), entries[last].Domain.Name()) ||
		!strings.Contains(err.Error(), "re-anchored") {
		t.Errorf("the refusal does not name the domain and what it costs: %v", err)
	}
}

// EVERY IDENTITY-CLAIMING LOG CAN BE WRITTEN BY THE NODE GATE, AND NO OTHER.
//
// The trim counts nodes on a log that claims identity, so a log the gate could
// not write would keep an evicted node counted there for ever.
func TestEveryIdentityLogHasANodeGateWriter(t *testing.T) {
	claims := 0
	for _, entry := range register() {
		identity := entry.Domain.ClaimsIdentity()
		switch {
		case identity && entry.NewGate == nil:
			t.Errorf("%s claims identity and declares no node-gate writer", entry.Domain.Name())
		case !identity && entry.NewGate != nil:
			t.Errorf("%s claims no identity and declares a node-gate writer", entry.Domain.Name())
		}
		if identity {
			claims++
		}
	}
	if claims < 9 {
		t.Fatalf("the register holds %d identity-claiming domain(s), want the "+
			"tracker, the pages, the identity estate, the artifacts, the "+
			"artifact datastore, the assistant, chat, the executor log and the "+
			"code log", claims)
	}

	// CONTROL, both ways round.
	missing := register()
	for i := range missing {
		if missing[i].Domain.Name() == (iamdomain.Domain{}).Name() {
			missing[i].NewGate = nil
		}
	}
	if err := checkRegister(missing); err == nil ||
		!strings.Contains(err.Error(), iamdomain.Domain{}.Name()) {
		t.Errorf("an identity log with no gate writer answered %v, want a refusal naming it", err)
	}
	extra := register()
	for i := range extra {
		if extra[i].Domain.Name() == usageName {
			extra[i].NewGate = register()[0].NewGate
		}
	}
	if err := checkRegister(extra); err == nil ||
		!strings.Contains(err.Error(), usageName) {
		t.Errorf("a gate writer on a log that counts nobody answered %v, want a refusal", err)
	}
}

// A DOMAIN KEEPS A GENERATION RECORD EXACTLY WHERE IT CLAIMS IDENTITY, and
// the boot check refuses either mismatch naming the domain.
//
// The record a reanchor appends is the first-writer-wins between two operators
// re-anchoring one log at once, and the audit row of who opened which
// generation. An identity log keeping none could be opened at one generation by
// two nodes unreported; a log claiming no identity and keeping one writes an
// audit row nobody reads. Both surface only on a re-anchor, mid-incident.
//
// Mutation: drop either arm of the check in checkIdentityEntry and the matching
// control passes the boot check.
func TestAGenerationRecordIsKeptExactlyWhereIdentityIsClaimed(t *testing.T) {
	claims := 0
	for _, entry := range register() {
		_, keeps := entry.Generation.GenerationSubject(1)
		if identity := entry.Domain.ClaimsIdentity(); keeps != identity {
			t.Errorf("%s keeps a generation record = %v while claiming identity = %v",
				entry.Domain.Name(), keeps, identity)
		} else if identity {
			claims++
		}
	}
	if claims < 9 {
		t.Fatalf("the register holds %d identity-claiming domain(s) keeping a "+
			"generation record, want the tracker, the pages, the identity "+
			"estate, the artifacts, the artifact datastore, the assistant, chat, "+
			"the executor log and the code log", claims)
	}

	// CONTROL, both ways round.
	for _, c := range []struct {
		domain string
		record statelog.GenerationEncoder
		want   string
	}{
		{iamdomain.Domain{}.Name(), usage.GenerationRecord{}, "keeps no record"},
		{usageName, worklet.GenerationRecord{}, "keeps a generation record"},
	} {
		entries := register()
		for i := range entries {
			if entries[i].Domain.Name() == c.domain {
				entries[i].Generation = c.record
			}
		}
		err := checkRegister(entries)
		if err == nil || !strings.Contains(err.Error(), c.domain) ||
			!strings.Contains(err.Error(), c.want) {
			t.Errorf("%s with %T answered %v, want a refusal naming it and "+
				"saying %q", c.domain, c.record, err, c.want)
		}
	}
}

// EVERY GENERATION RECORD SAYS WHOSE ROWS IT DECIDED ABOUT: the generations its rows went
// through, 0 included, and whose the operator gave up. A log that loses either leaves those nodes
// waiting for a decision already made. A record without the first says so, and not 0.
func TestEveryGenerationRecordSaysWhoseRowsItDecidedAbout(t *testing.T) {
	t.Parallel()
	want := []statelog.GivenUp{
		{Node: "node-b", Generation: 0, Seq: 58, StoredAt: time.Date(2026, 9, 10, 12, 0, 0, 123_456_000, time.UTC)},
		{Node: "node-c", Generation: 0, Seq: 61, StoredAt: time.Date(2026, 9, 10, 12, 1, 0, 0, time.UTC)},
	}
	for _, entry := range register() {
		for i, given := range [][]statelog.GivenUp{nil, want} {
			through := []uint32{0, 1, 3}[:1+2*i]
			rec, keeps, err := entry.Generation.GenerationRecord(statelog.GenerationFacts{
				Generation: 4, Case: statelog.ReanchorRestored, By: "ops-1", Writer: "node-a", At: time.Now(), GivenUp: given,
				Inputs: statelog.ReanchorInputs{Stream: entry.Domain.Stream().Name, StreamCreatedAt: time.Now(), KeyedTo: time.Now(),
					Generation: 3, Through: through},
			})
			if err != nil || !keeps {
				if err != nil || entry.Domain.ClaimsIdentity() {
					t.Errorf("%s encodes no generation record: %v", entry.Domain.Name(), err)
				}
				continue
			}
			got, err := entry.Generation.GenerationDecided(rec.Payload)
			if err != nil || !slices.Equal(got.GivenUp, given) {
				t.Errorf("%s's record gives up %+v (%v), want %+v", entry.Domain.Name(), got.GivenUp, err, given)
			}
			if !slices.Equal(got.From, through) {
				t.Errorf("%s's record says its rows went through %v, want %v", entry.Domain.Name(), got.From, through)
			}
			said := []string{`,"from":[0]`, `,"from":[0,1,3]`}[i]
			if got, err = entry.Generation.GenerationDecided([]byte(strings.Replace(string(rec.Payload), said, "", 1))); err != nil ||
				got.From != nil || !strings.Contains(string(rec.Payload), said) {
				t.Errorf("%s's record without %s says %v (%v), want nothing", entry.Domain.Name(), said, got.From, err)
			}
		}
	}
}

// THE LAST NODE NEVER RUNS OUT OF ROOM FOR ITS RECORD, which names every reanchor its rows stand after:
// the list only starts again on a log built again. Three hundred of one log fit the smallest limit.
func TestAGenerationRecordHasRoomForEveryReanchorBefore(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 9, 10, 12, 0, 0, 123_456_789, time.UTC)
	held := statelog.HeldRecord{StreamCreatedAt: at, Generation: statelog.MaxGeneration, Seq: 1 << 40, StoredAt: at}
	rows := slices.Repeat([]statelog.ReanchoredRows{{Opened: statelog.MaxGeneration, From: statelog.MaxGeneration, Restored: true,
		Held: held, Lacked: 1 << 40, Seq: 1 << 40, StoredAt: at}}, 300)
	for _, entry := range register() {
		spec := entry.Domain.Stream()
		rec, keeps, err := entry.Generation.GenerationRecord(statelog.GenerationFacts{Generation: statelog.MaxGeneration,
			Case: statelog.ReanchorRestored, By: "ops-1", Writer: "node-a", At: at, Rows: rows,
			Inputs: statelog.ReanchorInputs{Stream: spec.Name, StreamCreatedAt: at, KeyedTo: at}})
		if err != nil || keeps && int64(len(rec.Payload)) > spec.MaxRecordBytes {
			t.Errorf("%s's record is %d bytes (%v), and its log takes %d", entry.Domain.Name(), len(rec.Payload), err, spec.MaxRecordBytes)
		}
	}
}

// A WAKE FEED THAT DISAGREES WITH ITS DOMAIN'S DECLARATION FAILS THE BOOT CHECK
// — on every node and before anything is provisioned, since a node that
// publishes nothing never starts a feed.
//
// The trim waits on the group a domain DECLARES, and the wakes advance the one
// its feed RUNS AS; each way of making the two disagree is a trim that silently
// waits for ever or for nothing.
func TestAFeedThatDisagreesWithItsDeclarationFailsTheBootCheck(t *testing.T) {
	trackerFeed := func() func(*Engine, domainFeed) (changefeed.Translator, changefeed.Opener) {
		for _, entry := range register() {
			if entry.Domain.Name() == (worklet.Domain{}).Name() {
				return entry.Feed
			}
		}
		t.Fatal("the register holds no tracker entry")
		return nil
	}()
	for _, c := range []struct {
		name   string
		domain string
		edit   func(*registration)
		names  string
	}{
		{"a declared feed nobody runs", doclet.Domain{}.Name(),
			func(r *registration) { r.Feed = nil }, "runs none"},
		{"a feed nobody declared", usageName,
			func(r *registration) { r.Feed = trackerFeed }, "declares no wake feed"},
		{"a feed under another domain's group", doclet.Domain{}.Name(),
			func(r *registration) { r.Feed = trackerFeed }, "its feed runs as"},
	} {
		t.Run(c.name, func(t *testing.T) {
			entries := register()
			for i := range entries {
				if entries[i].Domain.Name() == c.domain {
					c.edit(&entries[i])
				}
			}
			err := checkRegister(entries)
			if err == nil || !strings.Contains(err.Error(), c.names) ||
				!strings.Contains(err.Error(), c.domain) {
				t.Fatalf("%s answered %v, want a refusal naming %s and saying %q",
					c.name, err, c.domain, c.names)
			}
		})
	}
}

// AN IDENTITY-CLAIMING DOMAIN THAT CANNOT SAY WHO IS EVICTED ON IT FAILS THE
// BOOT CHECK, before anything is provisioned.
func TestAnIdentityDomainThatCannotSayWhoIsEvictedFailsTheBootCheck(t *testing.T) {
	for _, c := range []struct {
		name   string
		domain statelog.Domain
		names  string
	}{
		{"no eviction listing", identityWithoutListing{}, "list the evictions"},
		{"no log probe", identityWithoutProbe{}, "without applying it"},
	} {
		t.Run(c.name, func(t *testing.T) {
			entries := register()
			// THE FAKE KEEPS NO LEDGER, so the entry states no horizon for
			// one: the refusal under test is the identity one, not the
			// ledger's.
			entries[0].Domain = c.domain
			entries[0].OpsRetention, entries[0].OpsKindRetention = 0, nil
			err := checkRegister(entries)
			if err == nil || !strings.Contains(err.Error(), c.names) {
				t.Fatalf("an identity domain with %s answered %v, want a refusal "+
					"saying so (%q)", c.name, err, c.names)
			}
		})
	}
}

// identityWithoutListing is the tracker's declaration with no eviction
// listing: the method set of a domain that embeds nothing but the probe.
type identityWithoutListing struct{ unregisteredDomain }

func (identityWithoutListing) Name() string         { return "listless" }
func (identityWithoutListing) ClaimsIdentity() bool { return true }
func (identityWithoutListing) EvictionSubject(node string) statelog.Subject {
	return worklet.Domain{}.EvictionSubject(node)
}
func (identityWithoutListing) Evicts(payload []byte) (statelog.NodeGate, error) {
	return worklet.Domain{}.Evicts(payload)
}
func (identityWithoutListing) Generations() statelog.GenerationEncoder {
	return worklet.GenerationRecord{}
}
func (identityWithoutListing) SetEvictions(ctx context.Context, tx *sql.Tx, stream string, evicted []statelog.EvictionRow) error {
	return worklet.Domain{}.SetEvictions(ctx, tx, stream, evicted)
}

// identityWithoutProbe lists its evictions and cannot be asked of its log.
type identityWithoutProbe struct{ unregisteredDomain }

func (identityWithoutProbe) Name() string         { return "probeless" }
func (identityWithoutProbe) ClaimsIdentity() bool { return true }
func (identityWithoutProbe) Evictions(ctx context.Context, db store.ReplicatedReader) ([]statelog.EvictionRow, error) {
	return worklet.Domain{}.Evictions(ctx, db)
}

// TestEveryRegisteredDomainHasACeilingCase walks the ceiling the way the boot
// sizes it, through the same seam, so a domain added to the register with no
// Tier A ceiling cannot reach the broker.
func TestEveryRegisteredDomainHasACeilingCase(t *testing.T) {
	const free = 64 << 30
	for _, domain := range registeredDomains() {
		ceiling, err := tierACeiling(config.Stream{}, domain, free)
		if err != nil {
			t.Errorf("%s: %v", domain.Name(), err)
			continue
		}
		if ceiling.Bytes <= 0 {
			t.Errorf("%s: sized at %d bytes", domain.Name(), ceiling.Bytes)
		}
		if ceiling.Field == "" {
			t.Errorf("%s: names no Tier A field, so a refusal to reserve it could not "+
				"say what to change", domain.Name())
		}
	}

	// CONTROL: a domain that is not in the register has no ceiling case,
	// and the refusal names it.
	_, err := tierACeiling(config.Stream{}, unregisteredDomain{}, free)
	if err == nil {
		t.Fatal("a domain with no register entry was given a ceiling")
	}
	if !strings.Contains(err.Error(), "unregistered") {
		t.Errorf("the refusal does not name the domain: %v", err)
	}
}

// TestTheRegisteredOrderIsTheDeclaredOrder pins the order, which is
// load-bearing: it is the order streams are provisioned in, the order an
// offer's terms are compared in and the order every operator surface reports.
//
// AND THE SET: the org chart is part of the company document, applied with
// every revision, so the core runs exactly these logs.
func TestTheRegisteredOrderIsTheDeclaredOrder(t *testing.T) {
	want := []string{
		worklet.Domain{}.Name(),
		doclet.Domain{}.Name(),
		iamdomain.Domain{}.Name(),
		usage.Domain{}.Name(),
		artifactsdomain.Domain{}.Name(),
		artifactdata.Domain{}.Name(),
		assistantdomain.Domain{}.Name(),
		chatlet.Domain{}.Name(),
		executordomain.Domain{}.Name(),
		gitlet.Domain{}.Name(),
		accessdomain.Domain{}.Name(),
		atlasdomain.Domain{}.Name(),
		advisordomain.Domain{}.Name(),
		emaildomain.Domain{}.Name(),
	}
	got := []string{}
	for _, domain := range registeredDomains() {
		got = append(got, domain.Name())
	}
	if len(got) != len(want) {
		t.Fatalf("the register holds %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("the register holds %v, want %v", got, want)
		}
	}
}

// TestADomainDeclaredTwiceFailsTheBootCheck: which applier, write authority
// and ceiling such a node ran would depend on which entry a lookup reached.
func TestADomainDeclaredTwiceFailsTheBootCheck(t *testing.T) {
	entries := register()
	entries = append(entries, entries[0])
	if err := checkRegister(entries); err == nil {
		t.Fatal("a register declaring one domain twice passed the boot check")
	}
}

// TestRegistrationForAnUnknownDomainIsNotFound: the lookup every switch goes
// through answers not-found for a name the register does not hold, so every
// switch's default arm is that one answer.
func TestRegistrationForAnUnknownDomainIsNotFound(t *testing.T) {
	if _, found := registrationFor("no-such-domain"); found {
		t.Fatal("the register answered for a domain it does not hold")
	}
	for _, domain := range registeredDomains() {
		if _, found := registrationFor(domain.Name()); !found {
			t.Errorf("the register does not answer for %s, which it holds", domain.Name())
		}
	}
}

// unregisteredDomain is a domain no register entry names, for the controls.
type unregisteredDomain struct{}

func (unregisteredDomain) Name() string { return "unregistered" }

func (unregisteredDomain) Stream() statelog.StreamSpec {
	return statelog.StreamSpec{Name: "CREWLET_UNREGISTERED", Subjects: []string{"crewlet.unregistered.>"}}
}

func (unregisteredDomain) RecordFields() statelog.RecordFields { return nil }

func (unregisteredDomain) Envelope([]byte) (statelog.Envelope, error) {
	return statelog.Envelope{}, nil
}

func (unregisteredDomain) InstallsGate(statelog.Envelope) bool { return false }

func (unregisteredDomain) NodeGate(statelog.Envelope) bool { return false }

func (unregisteredDomain) FeedGroup() string { return "" }

func (unregisteredDomain) Tables() map[string]statelog.TableClass { return nil }

func (unregisteredDomain) DeferredTable() string { return "" }

func (unregisteredDomain) ScopeIndex() string { return "" }

func (unregisteredDomain) OpsTable() string { return "" }

func (unregisteredDomain) GatesSeatAdmission() bool { return false }

func (unregisteredDomain) ClaimsIdentity() bool { return false }

// EVERY REGISTERED DOMAIN'S WRITE AUTHORITY BUILDS, over a real store.
//
// [statelog.NewPublisher] refuses a nil Rows, Fence or Gates by name, but the
// boot reaches `NewSeams` one domain at a time, so a gap in the fifth entry is
// found only after four domains have started. So every entry is built HERE as
// [stateLog.start] builds it: over a migrated store (with none, a constructor
// that needs one looks broken), beside a real runner, through
// [stateLog.publisherFrom]. Each fence is ASKED: one over the wrong handle
// constructs fine and fails on the first append. A STRICT domain needs its
// eviction reader too: readiness asks it whether this node was evicted, and
// without it reads are served from rows the fleet abandoned. Only a compacted
// log, whose values a republish replaces, may omit it.
func TestEveryRegisteredDomainsSeamsAreComplete(t *testing.T) {
	t.Parallel()
	s := seamsStateLog(t)
	for _, entry := range register() {
		name := entry.Domain.Name()
		runner := seamsRunner(t, s, entry)
		seams, err := entry.NewSeams(s, seamsSpec(entry), nil, runner)
		if err != nil {
			t.Errorf("%s's write authority could not be built over a migrated "+
				"store: %v", name, err)
			continue
		}
		for field, absent := range map[string]bool{
			"Rows":  seams.Rows == nil,
			"Fence": seams.Fence == nil,
			"Gates": seams.Gates == nil,
		} {
			if absent {
				t.Errorf("%s's write authority has no %s — statelog.NewPublisher "+
					"refuses that by name, so this domain would fail the boot "+
					"after every domain before it had started", name, field)
			}
		}
		if seams.Fence != nil {
			if evicted, err := seams.Fence.Evicted(t.Context()); err != nil || evicted {
				t.Errorf("%s's fence over a fresh store answers evicted=%v (%v), "+
					"want a definite no", name, evicted, err)
			}
		}
		strict := entry.Domain.Stream().Replay == statelog.ReplayStrict
		if strict && seams.Evicted == nil {
			t.Errorf("%s is a strict log and declares no eviction reader, so "+
				"readiness never asks whether this node was evicted and its "+
				"reads go on serving rows the fleet has abandoned", name)
		}
		if _, _, err := s.publisherFrom(entry, seamsSpec(entry), noLog, nil, runner,
			seamsReserve(t, entry), nil); err != nil {
			t.Errorf("%s's write authority is refused at boot: %v", name, err)
		}
	}
}

// A REGISTER ENTRY SHORT OF A SEAM FAILS ITS DOMAIN'S START, BEFORE ANY APPEND.
//
// The register's own entries are complete, so they cannot reach this arm; an
// entry whose constructor drops one seam is handed to the same path a boot
// takes. The log it is given refuses every append, so a publisher that got far
// enough to append would fail rather than pass — the refusal has to come first.
func TestAnEntryShortOfASeamFailsItsDomainsStart(t *testing.T) {
	t.Parallel()
	s := seamsStateLog(t)
	entry, ok := registrationFor(worklet.Domain{}.Name())
	if !ok {
		t.Fatal("the register has no tracker domain")
	}
	for _, c := range []struct {
		field string
		drop  func(*writeSeams)
		names string
	}{
		{"Rows", func(w *writeSeams) { w.Rows = nil }, "no rows"},
		{"Fence", func(w *writeSeams) { w.Fence = nil }, "no fence"},
		{"Gates", func(w *writeSeams) { w.Gates = nil }, "no gates"},
	} {
		short := entry
		build := entry.NewSeams
		short.NewSeams = func(s *stateLog, spec statelog.StreamSpec,
			appendTo *jetstream.DomainLog, runner *statelog.Runner) (writeSeams, error) {

			seams, err := build(s, spec, appendTo, runner)
			c.drop(&seams)
			return seams, err
		}
		_, _, err := s.publisherFrom(short, seamsSpec(short), noLog, nil,
			seamsRunner(t, s, short), seamsReserve(t, short), nil)
		if err == nil || !strings.Contains(err.Error(), c.names) {
			t.Errorf("an entry whose seams have no %s starts as %v, want a refusal "+
				"naming it (%q)", c.field, err, c.names)
		}
	}
	// THE CONTROL: the same entry, unmodified, starts — so the refusals
	// above are about the dropped seam and not about the rig.
	if _, _, err := s.publisherFrom(entry, seamsSpec(entry), noLog, nil,
		seamsRunner(t, s, entry), seamsReserve(t, entry), nil); err != nil {
		t.Fatalf("the unmodified tracker entry is refused on this rig: %v", err)
	}
}

// seamsStateLog is a state log over a migrated store, holding what a domain's
// constructors read: this node's id, the store — its replicated estate open,
// as [holdEstate] opens it on a data node — and a keyring to sign under.
func seamsStateLog(t *testing.T) *stateLog {
	t.Helper()
	db, err := store.OpenNode(t.Context(), filepath.Join(t.TempDir(), "node.db"),
		store.Options{})
	if err != nil {
		t.Fatalf("open a store: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if _, err := db.OpenReplicated(t.Context(), estateLogs()); err != nil {
		t.Fatalf("open the replicated estate: %v", err)
	}
	return &stateLog{nodeID: "boot-check", db: db,
		ring: recordseal.OneKey("k1", "boot-check-material")}
}

// seamsSpec is the stream spec [stateLog.start] hands a domain's seams: the
// domain's own declaration, its ceiling being the one field a boot fills in
// from Tier A and the broker, which nothing these cases build reads.
func seamsSpec(entry registration) statelog.StreamSpec { return entry.Domain.Stream() }

// seamsRunner is the runner [stateLog.start] builds beside a domain's write
// authority, over the same estate, with a consumer that delivers nothing.
func seamsRunner(t *testing.T, s *stateLog, entry registration) *statelog.Runner {
	t.Helper()
	return runnerAt(t, s, entry, statelog.Position{Generation: 1}, time.Time{})
}

// runnerAt is that runner where this node's rows stand at at, on the log made at created.
func runnerAt(t *testing.T, s *stateLog, entry registration, at statelog.Position, created time.Time) *statelog.Runner {
	t.Helper()
	deps := seamsRunnerDeps(t, s, entry)
	deps.Checkpoint, deps.CheckpointKeyedTo, deps.StreamCreatedAt = at, created, created
	runner, err := statelog.NewRunner(deps)
	if err != nil {
		t.Fatalf("build %s's runner: %v", entry.Domain.Name(), err)
	}
	return runner
}

// seamsRunnerDeps is what [runnerAt] builds it from, but for where the rows stand.
func seamsRunnerDeps(t *testing.T, s *stateLog, entry registration) statelog.RunnerDeps {
	t.Helper()
	applier, err := entry.NewApplier(s)
	if err != nil {
		t.Fatalf("build %s's applier: %v", entry.Domain.Name(), err)
	}
	verifier, err := s.verifierFor(entry.Domain)
	if err != nil {
		t.Fatalf("build %s's verifier: %v", entry.Domain.Name(), err)
	}
	return statelog.RunnerDeps{
		Domain: entry.Domain, Spec: seamsSpec(entry), Applier: applier,
		Fetch: nothingToFetch{}, Log: nothingOnLog{}, Node: s.db,
		DB: s.estate(), Verifier: verifier,
	}
}

// seamsReserve is the gate reserve [stateLog.start] builds beside a domain's
// write authority — nil for a log that keeps none — over a log it never reads:
// the reserve asks the log for its usage only at an append, which these cases
// never make.
func seamsReserve(t *testing.T, entry registration) *statelog.Reserve {
	t.Helper()
	reserve, err := reserveFor(entry.Domain, seamsSpec(entry), nil)
	if err != nil {
		t.Fatalf("build %s's gate reserve: %v", entry.Domain.Name(), err)
	}
	return reserve
}

// noLog is the appender these cases hand a write authority: one no case
// appends through, so a publisher that got far enough to append would fail
// the case rather than pass it.
var noLog statelog.Appender = refusingAppender{}

type refusingAppender struct{}

func (refusingAppender) Append(context.Context, string, string, *uint64, []byte) (uint64, bool, error) {
	return 0, false, errors.New("this case appends nothing")
}

func (refusingAppender) LastSeq(context.Context, string) (uint64, bool, error) {
	return 0, false, errors.New("this case reads nothing")
}

// nothingOnLog is the log read by position, holding nothing: the runner is
// built, and never run.
type nothingOnLog struct{}

func (nothingOnLog) At(context.Context, uint64) (string, []byte, time.Time, bool, error) {
	return "", nil, time.Time{}, false, nil
}

func (nothingOnLog) Bounds(context.Context) (uint64, uint64, error) { return 0, 0, nil }

func (nothingOnLog) Since(context.Context, time.Time) (uint64, time.Time, bool, error) {
	return 0, time.Time{}, false, nil
}

// nothingToFetch is a consumer with nothing waiting: the runner is built, and
// never run.
type nothingToFetch struct{}

func (nothingToFetch) Fetch(context.Context, int, int, time.Duration) ([]statelog.Message, error) {
	return nil, nil
}

func (nothingToFetch) Pending(context.Context) (uint64, error) { return 0, nil }

func (nothingToFetch) ResumeAt(context.Context, uint64) error { return nil }

// THE IDENTITY LEDGER'S SESSION ROWS GO IN AN HOUR, and only a SHORTER kind
// horizon is a declaration the boot accepts.
//
// The identity entry declares its session subjects' own horizon, an hour (a
// resolve budget plus a margin); every other domain keeps one horizon for the
// whole ledger. The controls: a kind horizon at or past the domain's never
// sweeps a row, and one of zero sweeps a row before its writer could re-ask.
func TestTheIdentityLedgersSessionRowsGoInAnHour(t *testing.T) {
	for _, entry := range register() {
		name := entry.Domain.Name()
		if name != (iamdomain.Domain{}).Name() {
			if len(entry.OpsKindRetention) != 0 {
				t.Errorf("%s declares kind horizons %v, and no writer of it is "+
					"known to spare its op ids", name, entry.OpsKindRetention)
			}
			continue
		}
		got := entry.OpsKindRetention[string(iamdomain.KindSession)]
		if got != time.Hour {
			t.Errorf("the identity ledger keeps session rows for %s, want %s",
				got, time.Hour)
		}
	}
	for _, horizon := range []time.Duration{0, statelog.OpsRetention,
		2 * statelog.OpsRetention} {
		entries := register()
		for i := range entries {
			if entries[i].Domain.Name() == (iamdomain.Domain{}).Name() {
				entries[i].OpsKindRetention = map[string]time.Duration{
					string(iamdomain.KindSession): horizon,
				}
			}
		}
		if err := checkRegister(entries); err == nil {
			t.Errorf("a %s session horizon beside the domain's %s passed the "+
				"boot check", horizon, statelog.OpsRetention)
		}
	}
}

// A LEDGER HORIZON IS DECLARED EXACTLY WHERE A LEDGER IS KEPT.
//
// Every domain keeping an operation ledger states a horizon for it, and the
// compacted log, which keeps none, states none. A ledger with no horizon grows
// for ever; a horizon with no ledger sweeps a table that does not exist
// (`usage_ops`).
func TestALedgerHorizonIsDeclaredExactlyWhereALedgerIsKept(t *testing.T) {
	for _, entry := range register() {
		name, ledger := entry.Domain.Name(), entry.Domain.OpsTable()
		if ledger == "" && entry.OpsRetention != 0 {
			t.Errorf("%s keeps no ledger and declares a %s horizon for one",
				name, entry.OpsRetention)
		}
		if ledger != "" && entry.OpsRetention <= 0 {
			t.Errorf("%s keeps ledger %s and declares no horizon for it", name, ledger)
		}
	}

	ledgerless := func(entries []registration) int {
		for i := range entries {
			if entries[i].Domain.OpsTable() == "" {
				return i
			}
		}
		t.Fatal("the register holds no domain without a ledger to make the control with")
		return -1
	}
	entries := register()
	entries[ledgerless(entries)].OpsRetention = statelog.OpsRetention
	if err := checkRegister(entries); err == nil {
		t.Error("a horizon on a domain that keeps no ledger passed the boot check")
	}
	entries = register()
	entries[ledgerless(entries)].OpsKindRetention = map[string]time.Duration{"x": time.Hour}
	if err := checkRegister(entries); err == nil {
		t.Error("a kind horizon on a domain that keeps no ledger passed the boot check")
	}
	entries = register()
	entries[0].OpsRetention = 0
	if entries[0].Domain.OpsTable() == "" {
		t.Fatalf("%s was expected to keep a ledger", entries[0].Domain.Name())
	}
	if err := checkRegister(entries); err == nil {
		t.Error("a ledger with no horizon passed the boot check")
	}
}

// THE SWEEP IS HANDED A LEDGER ONLY WHERE ONE IS KEPT: the opsLedgers map and
// the register agree, so no node sweeps a table its domain never created.
func TestOnlyALedgeredDomainIsSwept(t *testing.T) {
	var runs []*runningLog
	for _, entry := range register() {
		runs = append(runs, &runningLog{domain: entry.Domain,
			spec: entry.Domain.Stream(), runner: &statelog.Runner{}})
	}
	s := &stateLog{logs: newLogSet(runs)}
	swept := s.opsLedgers()
	for _, entry := range register() {
		_, found := swept[entry.Domain.Name()]
		if keeps := entry.Domain.OpsTable() != ""; found != keeps {
			t.Errorf("%s: swept %v, keeps a ledger %v", entry.Domain.Name(), found, keeps)
		}
	}
}
