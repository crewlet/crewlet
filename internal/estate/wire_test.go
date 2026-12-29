package estate

import (
	"context"
	"encoding"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"maps"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/chatlet"
	"github.com/crewlet/crewlet/internal/doclet"
	"github.com/crewlet/crewlet/internal/events/types"
	"github.com/crewlet/crewlet/internal/gitlet"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/signedask"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/worklet"
)

// carriedByServer is every field an operation's types hold that the wire does
// NOT carry, and why that is right: who supplies it on the far side, or why no
// value that crosses ever holds one.
//
// TWO-SIDED: a field found and not listed fails, and so does a listed field no
// operation carries any more.
var carriedByServer = map[string]string{
	"worklet.Query.Units":              "the serving node attaches its own chart (opTasks)",
	"worklet.ViewQuery.Units":          "the serving node attaches its own chart (opViews)",
	"worklet.ProjectQuery.Units":       "the serving node attaches its own chart (opProjects)",
	"worklet.ProjectDetailQuery.Units": "the serving node attaches its own chart (opProject)",
	"worklet.DetailWants.Units":        "the serving node attaches its own chart (opTask)",
	"worklet.WorkloadQuery.Units":      "the serving node attaches its own chart (opWorkload)",
	"worklet.EveryViewQuery.Units":     "the serving node attaches its own chart (opEveryView)",

	"worklet.TaskPatch.Watch":     "carried beside the patch, in updateTaskArgs",
	"worklet.TaskPatch.Relate":    "carried beside the patch, in updateTaskArgs",
	"worklet.TaskPatch.Depend":    "carried beside the patch, in updateTaskArgs",
	"worklet.TaskPatch.Checklist": "carried beside the patch, in updateTaskArgs",

	"worklet.DayClock.Zone":       "carried beside the wants by name, in taskArgs",
	"worklet.ViewQuery.Zone":      "carried beside the query by name, in viewsArgs",
	"worklet.EveryViewQuery.Zone": "carried beside the query by name, in everyViewArgs",

	"worklet.Total.instant": "decided when the total is compiled and spent by the scan; " +
		"an answer carries its result as At or Value",
	"worklet.Total.rank": "decided when the total is compiled and spent by the scan; " +
		"an answer carries its result as At or Value",
	"worklet.Total.ranked": "decided when the total is compiled and spent by the scan; " +
		"an answer carries its result as At or Value",
	"worklet.Total.value": "decided when the total is compiled and spent by the scan; " +
		"an answer carries its result as At or Value",
	"worklet.Total.rankArgs": "decided when the total is compiled and spent by the scan; " +
		"an answer carries its result as At or Value",

	"worklet.PlaceResult.Unplaced": "carried beside the result as a wire error, in placedTask",

	"worklet.Watch.WrittenFor": "for the watch duty alone, which reads its own node's rows " +
		"(engine.watchTickHere): an item's detail says nothing of it",

	"worklet.Provenance.Written": "the asking turn's own set: a holder that runs the write " +
		"answers what it committed to in reply.Written, and the router adds it there",

	"usage.measured.encoded": "a usage page's rows as Fill measured them: the serving node " +
		"writes them AS the page's Rows (usage.Page.AppendJSON), and the asker decodes Rows",

	"doclet.Summary.savedID": "named by the listing and spent by the same read (attachSaves); " +
		"an answer carries its result as SavedBy and SavedAt",

	"knowledge.Result.Refused": "set only by a module's wiki, whose search runs on the " +
		"asking node and never answers the estate's knowledge.search",
	"knowledge.Result.VendorStatus": "set only by the Confluence searcher, which runs on the " +
		"asking node; knowledge.search answers from Doclet's index, which refuses no credential",
	"knowledge.Result.VendorSelf": "set only by the Confluence searcher, which runs on the " +
		"asking node; knowledge.search answers from Doclet's index, which refuses no credential",

	"email.Arrival.Original": "the asking node stores the email itself, sealed, and names the " +
		"file beside the arrival, in emailTakeArgs",
}

// plainlyEncoded are the types an operation carries that decode themselves
// (jsonv2.UnmarshalerFrom, through the caller's decoder) only to state on
// arrival whom their writes are for (ADR-0109; gitlet's writtenfor.go) and to
// refuse a carrier's kind or app their build does not know, and that have no
// encoder: the actors and the six requests a code write forms. Their fields
// cross as a plain struct's, so the gates ([uncarried], wirerule_test.go's
// [inputTypes]) walk into them; TestAPlainlyEncodedTypeWritesItsPlainEncoding
// holds each to that, and
// TestATypeThatDecodesItselfAndWritesNoEncodingIsWalkedInto holds every such
// type an operation takes to this list.
var plainlyEncoded = map[reflect.Type]bool{
	reflect.TypeFor[Actor]():                    true,
	reflect.TypeFor[doclet.Actor]():             true,
	reflect.TypeFor[chatlet.Actor]():            true,
	reflect.TypeFor[gitlet.ChangeProposal]():    true,
	reflect.TypeFor[gitlet.ConversationWrite](): true,
	reflect.TypeFor[gitlet.EngineWrite]():       true,
	reflect.TypeFor[gitlet.QueueProposal]():     true,
	reflect.TypeFor[gitlet.MergeProposal]():     true,
	reflect.TypeFor[gitlet.Proposal]():          true,
}

// encodesItself reports a type the gates over what an operation takes stop at:
// one with a MarshalJSON, MarshalJSONTo, MarshalText or UnmarshalJSONFrom on the
// value or the pointer, so nothing inside it crosses as a struct's field does. Never one
// of [plainlyEncoded] or a pointer at one, which are walked into.
func encodesItself(ty reflect.Type) bool {
	if plainlyEncoded[ty] || (ty.Kind() == reflect.Pointer && plainlyEncoded[ty.Elem()]) {
		return false
	}
	for _, method := range []reflect.Type{reflect.TypeFor[json.Marshaler](), reflect.TypeFor[encoding.TextMarshaler](),
		reflect.TypeFor[jsonv2.MarshalerTo](), reflect.TypeFor[jsonv2.UnmarshalerFrom]()} {
		if ty.Implements(method) || reflect.PointerTo(ty).Implements(method) {
			return true
		}
	}
	return false
}

// extraField is the one field name every record type keeps a newer build's
// unknown fields in, listed once rather than per type: no value an operation
// carries sets it, since the tables have no column for it and a caller
// building a task or a patch has no unknown fields to set.
const extraField = "Extra"

// uncarried is every field reachable from an operation's types that the wire
// would not carry, as "<package>.<Type>.<Field>".
func uncarried(t *testing.T) map[string]string {
	t.Helper()
	found := map[string]string{}
	seen := map[reflect.Type]bool{}
	var walk func(reflect.Type)
	walk = func(ty reflect.Type) {
		for ty.Kind() == reflect.Pointer || ty.Kind() == reflect.Slice ||
			ty.Kind() == reflect.Array || ty.Kind() == reflect.Map {
			if ty.Kind() == reflect.Map {
				key := ty.Key()
				if key.Kind() != reflect.String &&
					!key.Implements(reflect.TypeFor[encoding.TextMarshaler]()) {
					found[ty.String()] = "a map keyed by " + key.String()
				}
			}
			ty = ty.Elem()
		}
		if ty.Kind() != reflect.Struct || seen[ty] {
			return
		}
		seen[ty] = true
		if encodesItself(ty) {
			return
		}
		for i := range ty.NumField() {
			f := ty.Field(i)
			name := ty.String() + "." + f.Name
			switch {
			case f.Anonymous && !f.IsExported():
				walk(f.Type)
			case !f.IsExported():
				found[name] = "unexported"
			case f.Tag.Get("json") == "-":
				if f.Name != extraField {
					found[name] = `json:"-"`
				}
			case f.Type.Kind() == reflect.Interface && f.Type.NumMethod() > 0:
				found[name] = "an interface"
			case f.Type.Kind() == reflect.Func || f.Type.Kind() == reflect.Chan:
				found[name] = "a " + f.Type.Kind().String()
			default:
				walk(f.Type)
			}
		}
	}
	for _, spec := range registry {
		walk(spec.args)
		walk(spec.result)
	}
	// And the envelope they all travel in, whose lost field loses every
	// operation's answer at once, and the actor, encoded as arguments are.
	for _, envelope := range []reflect.Type{reflect.TypeFor[request](), reflect.TypeFor[reply](),
		reflect.TypeFor[Actor]()} {
		walk(envelope)
	}
	return found
}

// NOTHING AN OPERATION CARRIES IS SILENTLY LEFT BEHIND. A field that does not
// arrive answers as its zero value on the far side, which is a filter that
// matches everything or a flag that was never set — and neither says so.
//
// Mutation: drop the actor from the walk's roots, and carriedByServer's
// worklet.Provenance.Written is named as carried by nothing.
func TestEveryFieldAnOperationCarriesArrives(t *testing.T) {
	t.Parallel()
	found := uncarried(t)
	for _, name := range slices.Sorted(maps.Keys(found)) {
		if _, listed := carriedByServer[name]; !listed {
			t.Errorf("%s is %s and would not cross the wire: carry it, or name "+
				"who supplies it in carriedByServer", name, found[name])
		}
	}
	for _, name := range slices.Sorted(maps.Keys(carriedByServer)) {
		if _, still := found[name]; !still {
			t.Errorf("carriedByServer lists %s, which no operation carries any more", name)
		}
	}
}

// A PLAINLY ENCODED TYPE WRITES ITS PLAIN ENCODING: each of [plainlyEncoded]
// encodes under [encodeInput] exactly as a struct of the same fields and no
// methods would, both fully set and at its zero but what it must carry (an
// actor's author, a request's asker, whom it is for stated nobody). That is the
// premise on which the gates walk into it despite its own decoder, so an
// encoder it gains later fails here rather than leave the gates reading fields
// that are no longer what crosses.
//
// Mutation: give an actor or a request a MarshalJSON over encoding/json's
// defaults, and its zero sample sends every field; a MarshalJSONTo that renames
// a key fails its full sample.
func TestAPlainlyEncodedTypeWritesItsPlainEncoding(t *testing.T) {
	t.Parallel()
	carrier := types.ForTurn(&types.WorkingFor{Kind: types.WorkingForCredential, Login: "token:ci",
		Apps: []iam.Grant{iam.GrantWorklet}})
	key := statelog.NewOpID(envelopeInstant, "page")
	at := statelog.Position{Stream: codeStream, Generation: 2, Seq: 41}
	seat := gitlet.Principal{Kind: gitlet.PrincipalAgent, Seat: "swe"}
	colleague := types.ForTurn(&types.WorkingFor{Kind: types.WorkingForSeat, Seat: "lead"})
	ceiling := &gitlet.WriteCeiling{Kind: gitlet.WriteCeilingSeat, Seat: "lead"}
	op := "019a0c2e-0000-7000-8000-0000000000d0.code_open_change"
	push := richProposal(repoID(1))
	push.Principal = gitlet.Principal{Kind: gitlet.PrincipalAgent, Seat: "swe", Run: gitlet.RunProvenance{
		TurnID: "019a0c2e-0000-7000-8000-00000000d00d", RunID: "019a0c2e-0000-7000-8000-00000000b0c5",
		Harness: "claude-code"}}
	push.WrittenFor = colleague
	samples := map[reflect.Type][]any{
		reflect.TypeFor[Actor](): {
			Actor{Handle: "swe", Kind: worklet.AuthorAgent, Records: true,
				Provenance: worklet.Provenance{OperatorID: "pat:1", TurnID: "run-1", Chain: []string{"cto"},
					Origin: &worklet.Origin{Surface: "slack", Conversation: "C1"},
					Apps:   []iam.Grant{iam.GrantWorklet}, WrittenFor: carrier}},
			Actor{Handle: "swe", Kind: worklet.AuthorAgent,
				Provenance: worklet.Provenance{WrittenFor: types.ForTurn(nil)}},
		},
		reflect.TypeFor[doclet.Actor](): {
			doclet.Actor{Handle: "swe", Kind: doclet.AuthorAgent, OperatorID: "pat:1", TurnID: "run-1",
				Chain: []string{"cto"}, Apps: []iam.Grant{iam.GrantDoclet}, WrittenFor: carrier, OpKey: key},
			doclet.Actor{Handle: "swe", Kind: doclet.AuthorAgent, WrittenFor: types.ForTurn(nil)},
		},
		reflect.TypeFor[chatlet.Actor](): {
			chatlet.Actor{Handle: "swe", Kind: chatlet.AuthorAgent, OperatorID: "pat:1", TurnID: "run-1",
				Chain: []string{"cto"}, WrittenFor: carrier, OpKey: key},
			chatlet.Actor{Handle: "swe", Kind: chatlet.AuthorAgent, WrittenFor: types.ForTurn(nil)},
		},
		reflect.TypeFor[gitlet.ChangeProposal](): {
			gitlet.ChangeProposal{OpID: op, Asker: seat, Seen: at, ExpectedVersion: 4, Ceiling: ceiling,
				WrittenFor: colleague, Edit: &gitlet.ChangeEdit{RepoID: repoID(1),
					ChangeID: "019a0c2e-0000-7000-8000-0000000000d1", Title: new("Retry twice")}},
			gitlet.ChangeProposal{Asker: seat, WrittenFor: types.ForTurn(nil)},
		},
		reflect.TypeFor[gitlet.ConversationWrite](): {
			gitlet.ConversationWrite{OpID: op, Asker: seat, Seen: at, Ceiling: ceiling, WrittenFor: colleague,
				Comment: &gitlet.Comment{RepoID: repoID(1), ChangeID: "019a0c2e-0000-7000-8000-0000000000d1",
					Body: "Why two retries?"}},
			gitlet.ConversationWrite{Asker: seat, WrittenFor: types.ForTurn(nil)},
		},
		reflect.TypeFor[gitlet.EngineWrite](): {
			largestWrite(t, gitlet.WriteCommitFiles),
			gitlet.EngineWrite{Principal: seat, WrittenFor: types.ForTurn(nil)},
		},
		reflect.TypeFor[gitlet.QueueProposal](): {
			gitlet.QueueProposal{OpID: op, Asker: seat, Seen: at, Ceiling: ceiling, WrittenFor: colleague,
				Dequeue: &gitlet.Dequeue{RepoID: repoID(1), EntryID: "019a0c2e-0000-7000-8000-0000000000f1"}},
			gitlet.QueueProposal{Asker: seat, WrittenFor: types.ForTurn(nil)},
		},
		reflect.TypeFor[gitlet.MergeProposal](): {
			gitlet.MergeProposal{OpID: op, Asker: seat, Seen: at, DropEpoch: 3, WrittenFor: colleague,
				Merge: gitlet.Merge{RepoID: repoID(1), MergeID: "019a0c2e-0000-7000-8000-0000000000f5",
					ChangeID: "019a0c2e-0000-7000-8000-0000000000d1", Method: gitlet.MergeMethodFastForward,
					TargetRef: "refs/heads/main", BaseOID: "6666666666666666666666666666666666666666",
					HeadOID: "7777777777777777777777777777777777777777", Node: "git-a", ReceivedAt: envelopeInstant}},
			gitlet.MergeProposal{Asker: seat, WrittenFor: types.ForTurn(nil)},
		},
		reflect.TypeFor[gitlet.Proposal](): {
			push,
			gitlet.Proposal{Principal: seat, WrittenFor: types.ForTurn(nil)},
		},
	}
	for ty := range plainlyEncoded {
		if len(samples[ty]) == 0 {
			t.Errorf("%s is listed as plainly encoded and has no sample here", ty)
			continue
		}
		// THE PLAIN ENCODING: the same fields in a struct with no methods.
		fields := make([]reflect.StructField, ty.NumField())
		for i := range fields {
			f := ty.Field(i)
			fields[i] = reflect.StructField{Name: f.Name, Type: f.Type, Tag: f.Tag}
		}
		plain := reflect.StructOf(fields)
		for _, sample := range samples[ty] {
			got, err := encodeInput(sample)
			if err != nil {
				t.Errorf("%s refused a value it admits: %v", ty, err)
				continue
			}
			want, err := encodeInput(reflect.ValueOf(sample).Convert(plain).Interface())
			if err != nil || string(got) != string(want) {
				t.Errorf("%s encodes as %s, want its plain encoding %s (%v)", ty, got, want, err)
			}
		}
	}
}

// A TYPE THAT DECODES ITSELF AND WRITES NO ENCODING IS WALKED INTO: every type
// an operation takes ([inputTypes]) with its own decoder (UnmarshalJSON or the
// v2 twin) and no encoder crosses as its fields' plain encoding, so it belongs
// in [plainlyEncoded]. Left off, [encodesItself] stops at it and everything
// beneath it drops out of every gate over what an operation takes, while those
// gates' count of the structs they read still passes. Today that is the three
// actors and the six code writes' requests.
//
// Mutation: leave gitlet.ChangeProposal out of plainlyEncoded, and the gate
// names it.
func TestATypeThatDecodesItselfAndWritesNoEncodingIsWalkedInto(t *testing.T) {
	t.Parallel()
	has := func(ty reflect.Type, methods ...reflect.Type) bool {
		for _, method := range methods {
			if ty.Implements(method) || reflect.PointerTo(ty).Implements(method) {
				return true
			}
		}
		return false
	}
	found := map[reflect.Type]bool{}
	for ty, from := range inputTypes() {
		if ty.Kind() != reflect.Struct ||
			!has(ty, reflect.TypeFor[json.Unmarshaler](), reflect.TypeFor[jsonv2.UnmarshalerFrom]()) ||
			has(ty, reflect.TypeFor[json.Marshaler](), reflect.TypeFor[jsonv2.MarshalerTo]()) {
			continue
		}
		found[ty] = true
		if !plainlyEncoded[ty] {
			t.Errorf("%s (from %s) decodes itself and writes no encoding of its own, so what crosses of it is "+
				"its plain encoding: list it in plainlyEncoded, so the gates walk into it", ty, from)
		}
	}
	for ty := range plainlyEncoded {
		if !found[ty] {
			t.Errorf("plainlyEncoded lists %s, which no operation takes as a type that decodes itself and "+
				"writes no encoding", ty)
		}
	}
	// A GATE THAT READ NOTHING PASSES — so it says what it read.
	if len(found) < 9 {
		t.Fatalf("the walk found %d types that decode themselves and write no encoding, want the three actors "+
			"and the six code writes' requests at least", len(found))
	}
}

// EVERY OPERATION ROUND-TRIPS ITS OWN ZERO VALUE, so a type the decoder
// cannot fill — an interface field, a map it cannot key — fails here rather
// than on the first request that carries one.
func TestEveryOperationsTypesDecode(t *testing.T) {
	t.Parallel()
	for _, name := range slices.Sorted(maps.Keys(registry)) {
		spec := registry[name]
		for _, ty := range []reflect.Type{spec.args, spec.result} {
			raw, err := json.Marshal(reflect.New(ty).Elem().Interface())
			if err != nil {
				t.Errorf("%s: encode a zero %s: %v", name, ty, err)
				continue
			}
			if err := json.Unmarshal(raw, reflect.New(ty).Interface()); err != nil {
				t.Errorf("%s: decode a zero %s: %v", name, ty, err)
			}
		}
		if !strings.Contains(name, ".") {
			t.Errorf("%s: an operation is named <half>.<verb>", name)
		}
	}
}

// floorless is every operation that carries no floor, and why: what it reads
// is not a log's rows at a position, so no floor could hold its answer to
// anything.
//
// TWO-SIDED, like [carriedByServer]: an unlisted operation with no floor fails
// (one that forgot its domain would silently read from before the asker's own
// writes), and so does a listed one that declares a floor.
var floorless = map[string]string{
	"tracker.search": "reads the search index, which each node maintains behind " +
		"its applier on its own schedule",
	"knowledge.search": "reads the search index, as tracker.search does",
	"knowledge.building": "asks whether the search index has caught up, which no " +
		"log position describes",
	"knowledge.linked_from": "reads the links the search index derives from the " +
		"bodies it has read, which no log position describes",
	"estate.ping": "asks whether the seat copy admits a seat, its own stricter " +
		"gate, not whether it has reached the asker's writes",
	"code.git_read": "reads a Gitlet node's cache, not a domain's copy (GitCopy): the asker's " +
		"floor travels in the query, as the cache's sync level, and an object id names " +
		"the same object at every position",
	"code.git_write": "builds over a Gitlet node's cache, not a domain's copy (GitCopy): the " +
		"asker's floor travels in the write, as the cache's sync level, and the push it " +
		"lands is decided by the repository's committer, whose proposal carries the floor " +
		"its builder read",
	"code.merge_preview": "merges two commits in a scratch beside a Gitlet node's cache, not a " +
		"domain's copy (GitCopy): the asker's floor travels in the query, as the cache's sync " +
		"level, and two object ids name the same two commits at every position",

	"usage.spend": "reads the usage domain, whose log no write of the asker's lands " +
		"on: every node publishes its own days, so there is no position to see",
	"usage.seat_turns":        "reads the usage domain, as usage.spend does",
	"usage.person_spend":      "reads the usage domain, as usage.spend does",
	"usage.seat_days":         "reads the usage domain, as usage.spend does",
	"usage.schedule_runs":     "reads the usage domain, as usage.spend does",
	"usage.schedule_history":  "reads the usage domain, as usage.spend does",
	"usage.schedule_skips":    "reads the usage domain, as usage.spend does",
	"usage.page_reads":        "reads the usage domain, as usage.spend does",
	"usage.reads_elided":      "reads the usage domain, as usage.spend does",
	"usage.server_tool_calls": "reads the usage domain, as usage.spend does",
	"usage.tools_elided":      "reads the usage domain, as usage.spend does",
	"usage.turn_ledger":       "reads the usage domain, as usage.spend does",
	"usage.meter_totals":      "reads the usage domain, as usage.spend does",
	"usage.repo_reads":        "reads the usage domain, as usage.spend does",
	"usage.repo_reads_elided": "reads the usage domain, as usage.spend does",
}

// EVERY OPERATION SAYS WHICH LOG ITS FLOORS ARE ON: one that carries a floor
// names a domain whose log a floor can be on, and waits on that domain's own
// log. One that waited on none would carry no floor at all, and one that named
// another domain's would wait on an applier it does not depend on ([ready]).
func TestEveryOperationSaysWhichLogItsFloorsAreOn(t *testing.T) {
	t.Parallel()
	logs := map[string]string{
		trackerDomain:      "CREWLET_TRACKER_LOG",
		pagesDomain:        "CREWLET_PAGES_LOG",
		codeDomain:         "CREWLET_CODE_LOG",
		identityDomain:     "CREWLET_IAM_LOG",
		artifactsDomain:    "CREWLET_ARTIFACTS_LOG",
		artifactDataDomain: "CREWLET_ARTIFACT_DATA_LOG",
		chatDomain:         "CREWLET_CHAT_LOG",
		executorDomain:     "CREWLET_EXECUTOR_LOG",
		accessDomain:       "CREWLET_ACCESS_LOG",
		atlasDomain:        "CREWLET_ATLAS_LOG",
		advisorDomain:      "CREWLET_ADVISOR_LOG",
		emailDomain:        "CREWLET_EMAIL_LOG",
	}
	for _, name := range slices.Sorted(maps.Keys(registry)) {
		spec := registry[name]
		_, listed := floorless[name]
		switch {
		case spec.floorStream == "" && !listed:
			t.Errorf("%s carries no floor: declare the domain whose log it reads, or "+
				"name why no floor holds it in floorless", name)
		case spec.floorStream != "" && listed:
			t.Errorf("floorless lists %s, which carries a floor on %s", name, spec.floorStream)
		case listed:
		case logs[spec.domain] == "":
			t.Errorf("%s carries a floor on the %q domain's log, want one of %v",
				name, spec.domain, slices.Sorted(maps.Keys(logs)))
		case spec.floorStream != logs[spec.domain]:
			t.Errorf("%s waits on %q, want its own domain's log %q",
				name, spec.floorStream, logs[spec.domain])
		}
	}
	for _, name := range slices.Sorted(maps.Keys(floorless)) {
		if _, known := registry[name]; !known {
			t.Errorf("floorless lists %s, which is no operation", name)
		}
	}
}

// seatCopyOps is every operation that asks about the copy a SEAT is served by
// ([SeatCopy]) rather than one domain's, and why.
//
// TWO-SIDED, like [floorless]: an unlisted operation naming the seat copy fails
// (no verdict would ask about the domain it reads), and so does a listed one
// that names a domain.
var seatCopyOps = map[string]string{
	"estate.ping": "asks whether the copy a seat is served by admits one — every " +
		"domain that gates seat admission, not one domain's",
}

// EVERY OPERATION NAMES THE COPY IT READS, the verdict the router and the
// server ask before running it: a domain's wrong copy runs none of that
// domain's operations and every other's (ADR-0079), so one naming no domain
// would run from a copy out of service, or be held to one it does not read.
// The one copy that is no domain's, a Gitlet node's git half ([GitCopy]), only
// a git operation (keyed on the Gitlet nodes, answered on a git lane) may name.
func TestEveryOperationNamesTheCopyItReads(t *testing.T) {
	t.Parallel()
	domains := []string{trackerDomain, pagesDomain, usageDomain, codeDomain,
		identityDomain, artifactsDomain, artifactDataDomain, chatDomain, executorDomain, accessDomain,
		atlasDomain, advisorDomain, emailDomain}
	for _, name := range slices.Sorted(maps.Keys(registry)) {
		spec := registry[name]
		_, seat := seatCopyOps[name]
		switch {
		case seat && spec.domain != SeatCopy:
			t.Errorf("seatCopyOps lists %s, which reads the %q domain's copy", name, spec.domain)
		case seat:
		case spec.domain == SeatCopy:
			t.Errorf("%s names the seat copy: declare the domain whose copy it reads, "+
				"or name why it asks about the seat's in seatCopyOps", name)
		case spec.domain == GitCopy && (!spec.git || !slices.Contains(gitLanes, spec.lane)):
			t.Errorf("%s names the git copy and is no git operation answered on a git lane: "+
				"declare it keyedOnGit and answeredOn the git lane, or name a domain", name)
		case spec.domain == GitCopy:
		case !slices.Contains(domains, spec.domain):
			t.Errorf("%s reads the %q domain's copy, want one of %v", name, spec.domain, domains)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(seatCopyOps)) {
		if _, known := registry[name]; !known {
			t.Errorf("seatCopyOps lists %s, which is no operation", name)
		}
	}
}

// readsSeveral is every operation that reads another domain's rows beside its
// own ([op.alsoReads]), with the domains it reads and why.
//
// TWO-SIDED, like [floorless]: an unlisted operation declaring a second domain
// fails, and so does a listed one no longer declaring what the list says. The
// copies an operation reads decide where it may run, and an undeclared one is
// one whose wrong copy it answers from.
var readsSeveral = map[string][]string{
	// The links come from both corpora's bodies, and a task names the page
	// as a linked page in the tracker's own relation rows.
	"knowledge.linked_from": {pagesDomain, trackerDomain},
}

// AN OPERATION THAT READS SEVERAL DOMAINS DECLARES EACH ONE, and is routed by
// all of them: a node whose copy of any is out of service runs none of it
// (ADR-0079), and the router's memory of where it stays is kept for that set
// of copies rather than for one domain's.
func TestAnOperationThatReadsSeveralDomainsDeclaresThem(t *testing.T) {
	t.Parallel()
	for _, name := range slices.Sorted(maps.Keys(registry)) {
		spec := registry[name]
		got := append([]string{spec.domain}, spec.alsoReads...)
		want, listed := readsSeveral[name]
		switch {
		case len(spec.alsoReads) > 0 && !listed:
			t.Errorf("%s reads %v: name it and why in readsSeveral", name, got)
		case listed && !slices.Equal(got, want):
			t.Errorf("%s reads %v, and readsSeveral says %v", name, got, want)
		case listed && spec.copies != strings.Join(want, "+"):
			t.Errorf("%s is routed by %q, want every copy it reads", name, spec.copies)
		case !listed && spec.copies != spec.domain:
			t.Errorf("%s is routed by %q, want its domain %q", name, spec.copies, spec.domain)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(readsSeveral)) {
		if _, known := registry[name]; !known {
			t.Errorf("readsSeveral lists %s, which is no operation", name)
		}
	}
}

// THE ENVELOPE IS PINNED, BYTE FOR BYTE, in each shape it takes. A field added,
// renamed or made to send its zero changes what every node of a fleet reads of
// every other, and shows here rather than in a router silently reading a field
// its peer stopped sending. Pinned is the BODY a signature covers
// ([Envelopes]); the frame around it is the state log's, pinned there.
//
// Mutation: drop OmitZeroStructFields from inputEncoding and both writes'
// actors are sent with every field at its zero.
func TestTheEnvelopeIsWhatThisBuildSends(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		value any
		want  string
	}{
		"a read request": {
			value: request{ID: "r-1", To: "data-a:boot-1", Op: opTasks.spec.name, Args: json.RawMessage(`{"Query":{}}`),
				Floors:   []statelog.Position{{Stream: trackerStream, Generation: 1, Seq: 7}},
				Deadline: envelopeInstant, BudgetMS: 15_000, From: "agent-1"},
			want: `{"id":"r-1","op":"tracker.tasks","to":"data-a:boot-1","args":{"Query":{}},` +
				`"floors":[{"stream":"CREWLET_TRACKER_LOG","generation":1,"seq":7}],` +
				`"deadline":"2026-10-04T12:00:00Z","budget_ms":15000,"from":"agent-1"}`,
		},
		"a read asked after a node refused it": {
			value: request{ID: "r-4", To: "data-a:boot-1", Op: opTasks.spec.name, Args: json.RawMessage(`{"Query":{}}`),
				Deadline: envelopeInstant,
				Spent: &statelog.Spent{
					Index:       []statelog.Position{{Stream: trackerStream, Generation: 1, Seq: 9}},
					Waited:      []statelog.Position{{Stream: trackerStream, Generation: 1, Seq: 9}},
					Unconfirmed: []string{pagesStream},
				}},
			want: `{"id":"r-4","op":"tracker.tasks","to":"data-a:boot-1","args":{"Query":{}},` +
				`"deadline":"2026-10-04T12:00:00Z","spent":{` +
				`"index":[{"stream":"CREWLET_TRACKER_LOG","generation":1,"seq":9}],` +
				`"waited":[{"stream":"CREWLET_TRACKER_LOG","generation":1,"seq":9}],` +
				`"unconfirmed":["CREWLET_PAGES_LOG"]}}`,
		},
		// THE ACTOR IS AN INPUT, under [encodeInput]: a field at its zero is
		// off the wire, so an older data node serves every write that does
		// not set a newer field. An agent stated for nobody sends an empty
		// provenance: being stated is no zero, and nothing of it crosses
		// (ADR-0109).
		"a write's last resort": {
			value: request{ID: "r-2", To: "data-a:boot-1", Op: opCreateTask.spec.name, Actor: mustInput(t, swe),
				Deadline: envelopeInstant, AcceptLagging: true},
			want: `{"id":"r-2","op":"tracker.create_task","to":"data-a:boot-1","actor":{"handle":"swe","kind":"agent","provenance":{}},` +
				`"deadline":"2026-10-04T12:00:00Z","accept_lagging":true}`,
		},
		// A CREDENTIAL'S WRITE CARRIES THE APPS IT USES, which hold the turn
		// the write wakes (ADR-0109); a write that carries none, as the
		// seat's above, sends no key for them at all.
		"a credential's write": {
			value: request{ID: "r-6", To: "data-a:boot-1", Op: opCreateTask.spec.name, Actor: mustInput(t, Actor{
				Handle: "token:ci", Kind: worklet.AuthorOperator,
				Provenance: worklet.Provenance{OperatorID: "token:ci", Apps: []iam.Grant{iam.GrantWorklet}},
			}), Deadline: envelopeInstant},
			want: `{"id":"r-6","op":"tracker.create_task","to":"data-a:boot-1","actor":{"handle":"token:ci","kind":"operator",` +
				`"provenance":{"OperatorID":"token:ci","Apps":["worklet"]}},"deadline":"2026-10-04T12:00:00Z"}`,
		},
		"admission's ping": {
			value: pingEnvelope,
			want: `{"id":"r-3","op":"estate.ping","to":"data-a:boot-1","args":{},` +
				`"deadline":"2026-10-04T12:00:00Z","budget_ms":5000,"from":"agent-1"}`,
		},
		"an answer": {
			value: reply{Node: "data-a", Request: "r-1", Result: json.RawMessage(`{"TotalHint":7}`)},
			want:  `{"node":"data-a","request":"r-1","result":{"TotalHint":7}}`,
		},
		// THE HALVES A COPY SERVES, as admission reads them off every data
		// node it asks: a half renamed here is a half every peer reads as
		// not served, and no seat of that company is admitted anywhere.
		"admission's answer": {
			value: reply{Node: "data-a", Request: "r-3",
				Result: mustJSON(t, Served{Tracker: true, Pages: true, Chat: true})},
			want: `{"node":"data-a","request":"r-3",` +
				`"result":{"Tracker":true,"Pages":true,"Chat":true}}`,
		},
		"a copy out of service": {
			value: reply{Node: "data-a", Request: "r-1", Unserved: unservedOutOfService, Detail: "wrong"},
			want:  `{"node":"data-a","request":"r-1","unserved":"out_of_service","detail":"wrong"}`,
		},
		"a node that restarted": {
			value: reply{Node: "data-a", Request: "r-1", Unserved: unservedRestarted, Detail: "restarted",
				Boot: "data-a:boot-2"},
			want: `{"node":"data-a","request":"r-1","unserved":"restarted","detail":"restarted","boot":"data-a:boot-2"}`,
		},
		"a Gitlet node that cannot answer": {
			value: reply{Node: "git-a", Request: "r-5", Unserved: unservedBehind, Detail: "syncing",
				Unready: gitlet.UnreadySyncing},
			want: `{"node":"git-a","request":"r-5","unserved":"behind","detail":"syncing","unready":"syncing"}`,
		},
	} {
		raw, err := json.Marshal(tc.value)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if string(raw) != tc.want {
			t.Errorf("%s encodes as\n%s\nwant\n%s", name, raw, tc.want)
		}
	}
}

// mustJSON is v encoded, for an envelope whose result is a type's own value.
func mustJSON(t *testing.T, v any) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// mustInput is v as a router encodes an operation's input — its arguments, or
// the actor it runs as ([encodeInput]).
func mustInput(t *testing.T, v any) json.RawMessage {
	t.Helper()
	raw, err := encodeInput(v)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// envelopeInstant is the deadline the pinned envelopes carry.
var envelopeInstant = time.Date(2026, 10, 4, 12, 0, 0, 0, time.UTC)

// pingEnvelope is admission's ping as the envelope golden pins it.
var pingEnvelope = request{ID: "r-3", To: "data-a:boot-1", Op: opPing.spec.name, Args: json.RawMessage(`{}`),
	Deadline: envelopeInstant, BudgetMS: 5_000, From: "agent-1"}

// WHAT THE ROUTER ACTUALLY SENDS FOR ADMISSION'S PING is the golden above, read
// off the wire: the envelope test pins a request spelled by hand, so only this
// one fails when [Router.Serves] sends anything beyond the empty object.
func TestAdmissionsPingIsTheOneTheEnvelopePins(t *testing.T) {
	t.Parallel()
	asker := &recordingAsker{answer: reply{Node: "data-a",
		Result: json.RawMessage(`{"Tracker":true,"Pages":true,"Chat":true}`)}}
	r, err := NewRouter(RouterOptions{
		Self: "agent-1", Queue: asker, Placement: &fakePlacement{nodes: []string{"data-a"}},
		Git: &fakePlacement{}, Session: NewSession(), Timing: Production(),
		Envelopes: fleetEnvelopes,
	})
	if err != nil {
		t.Fatal(err)
	}
	served, err := r.Serves(t.Context())
	if err != nil || served != (Served{Tracker: true, Pages: true, Chat: true}) {
		t.Fatalf("Serves = (%+v, %v), want every half the answer named served", served, err)
	}
	sent := asker.requests()
	if len(sent) != 1 {
		t.Fatalf("admission sent %d requests, want exactly one", len(sent))
	}
	if sent[0].subject != Subject("data-a") {
		t.Errorf("admission asked %q, want the data node's own subject %q",
			sent[0].subject, Subject("data-a"))
	}
	// ADDRESSED TO THE BOOT THE PLACEMENT NAMED: data-a's server, running as
	// bootOf("data-a"), admits it.
	admitted := fleetEnvelopes.admit(sent[0].payload, fleetEnvelopes.guard(), time.Now(),
		bootOf("data-a"))
	if admitted.Disposition != signedask.Admitted {
		t.Fatalf("the ping does not open as a request the fleet signed for data-a as it runs: %s (%s)",
			admitted.Disposition, admitted.Why)
	}
	req := admitted.Request
	// The id and the deadline move with every ask: each must be there, and
	// everything else is compared byte for byte.
	if req.ID == "" {
		t.Error("the ping carries no id, so its reply could be anybody's")
	}
	if req.Deadline.IsZero() {
		t.Error("the ping carries no deadline, so a data node keeps working on an " +
			"answer nobody is waiting for")
	}
	if req.BudgetMS <= 0 {
		t.Error("the ping carries no wait, so a data node bounds its answer by the asker's deadline on its " +
			"own clock")
	}
	req.ID, req.Deadline, req.BudgetMS = pingEnvelope.ID, pingEnvelope.Deadline, pingEnvelope.BudgetMS
	raw, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	want, err := json.Marshal(pingEnvelope)
	if err != nil {
		t.Fatal(err)
	}
	if string(raw) != string(want) {
		t.Errorf("the router's ping encodes as\n%s\nwant the envelope's\n%s", raw, want)
	}
}

// recordingAsker answers every request with one reply — signed by the fleet
// and bound to the request it answers — and keeps what it was sent, and where.
type recordingAsker struct {
	answer reply

	mu   sync.Mutex
	sent []sentRequest
}

// sentRequest is one request a [recordingAsker] was handed.
type sentRequest struct {
	subject string
	payload []byte
}

func (a *recordingAsker) Ask(ctx context.Context, subject string, payload []byte, _ int) ([][]byte, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.sent = append(a.sent, sentRequest{subject: subject, payload: slices.Clone(payload)})
	req := opened(payload)
	if req.ID == "" {
		return nil, errors.New("a request that does not open as the fleet's")
	}
	answer := a.answer
	answer.Request = req.ID
	return [][]byte{fleetEnvelopes.sealReply(answer)}, nil
}

func (a *recordingAsker) requests() []sentRequest {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Clone(a.sent)
}

// selfEncoded is an answer that holds its own encoding, as a usage page does.
type selfEncoded struct{ held string }

func (s selfEncoded) AppendJSON(dst []byte) ([]byte, error) {
	return append(dst, `{"held":"`+s.held+`"}`...), nil
}

// AN ANSWER THAT HOLDS ITS OWN ENCODING IS SENT AS IT IS: a usage page's rows
// are encoded once already, to cut the page at its budget, and json.Marshal
// would encode every row again. Everything else gets the ordinary encoding.
func TestAnAnswerThatHoldsItsOwnEncodingIsSentAsItIs(t *testing.T) {
	t.Parallel()
	got, err := encodeResult(opUsageSeatDays.spec, selfEncoded{held: "rows"})
	if err != nil || string(got) != `{"held":"rows"}` {
		t.Fatalf("an answer holding its encoding was sent as (%s, %v), want its own bytes", got, err)
	}
	got, err = encodeResult(opUsageScheduleRuns.spec, scheduleRunsPage{More: true})
	if err != nil || string(got) != `{"Runs":null,"More":true}` {
		t.Fatalf("an ordinary answer was sent as (%s, %v), want its json encoding", got, err)
	}
}
