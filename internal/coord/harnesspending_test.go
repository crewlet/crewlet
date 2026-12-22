package coord_test

import (
	"context"
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/coord/coordtest"
	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/objstore"
	"github.com/crewlet/crewlet/internal/statelog"
)

// A WAITING CAPTURE HOLDS EVERYTHING A KEPT ONE MAY: its bounds on a name are
// the ones its parts are held to where they are made, so a capture the log
// would take is never refused by the record it waits in.
//
// Mutation: lower any of the four, and this is red.
func TestAWaitingCaptureHoldsEveryNameACaptureMayCarry(t *testing.T) {
	t.Parallel()
	for _, b := range []struct {
		what       string
		held, made int
	}{
		{"a harness's name", coord.MaxHarnessNameBytes, executorkeep.HarnessMaxBytes},
		{"a kept path", coord.MaxHarnessPathBytes, executorkeep.HarnessPathMaxBytes},
		{"an operation id", coord.MaxHarnessPendingIDBytes, statelog.MaxCallerOpIDBytes},
	} {
		if b.held != b.made {
			t.Errorf("a waiting capture holds %d bytes of %s, one may be %d", b.held, b.what, b.made)
		}
	}
	if coord.MaxHarnessPendingIDBytes < executorkeep.TurnIDMaxBytes {
		t.Errorf("a waiting capture holds %d bytes of a turn's id, one may be %d", coord.MaxHarnessPendingIDBytes,
			executorkeep.TurnIDMaxBytes)
	}
}

// THE WIDEST CAPTURE FITS ONE RECORD, AND THE RECORD ONE KEY. The set's bounds
// and what sealing makes of them are counted here, so a wider set, more files
// or a longer path is red where it is raised, not on the turn whose memory is
// then lost.
//
// Mutation: halve MaxHarnessPendingBytes, or double HarnessSetMaxBytes, and
// this is red.
func TestTheWidestCaptureFitsOneRecord(t *testing.T) {
	t.Parallel()
	const (
		nonceAndTag = 12 + 16
		envelope    = 64  // the envelope's prefix and its key's id
		change      = 256 // one change's fields, its digest and authorship
		baseEntry   = 256 // one base's key digest and text digest
	)
	base64Of := func(n int) int { return (n + 2) / 3 * 4 }
	// Each file is sealed on its own, so padding and envelope are per file.
	content := base64Of(executorkeep.HarnessSetMaxBytes) +
		executorkeep.HarnessSetMaxFiles*(base64Of(nonceAndTag)+4+envelope)
	changes := executorkeep.HarnessSetMaxEntries * (6*executorkeep.HarnessPathMaxBytes + change)
	bases := executorkeep.HarnessSetMaxEntries * (4 * baseEntry)
	widest := content + changes + bases + coord.MaxHarnessPendingHeadBytes
	if widest > coord.MaxHarnessPendingBytes {
		t.Errorf("the widest capture is %d bytes, past the %d one record holds", widest, coord.MaxHarnessPendingBytes)
	}
	if coord.MaxHarnessPendingBytes > coord.MaxValueBytes {
		t.Errorf("a record may be %d bytes, past the %d a key holds", coord.MaxHarnessPendingBytes, coord.MaxValueBytes)
	}
	if coord.MaxHarnessPendingSeatBytes < widest {
		t.Errorf("a seat's captures may store %d bytes, under one capture's %d", coord.MaxHarnessPendingSeatBytes,
			widest)
	}
	// The broker keeps every header of a message in 16 bits.
	if head, err := coord.EncodeHarnessPending(coordtest.WidestHarnessPending()); err != nil ||
		len(head) > coord.MaxHarnessPendingHeadBytes || coord.MaxHarnessPendingHeadBytes > 64<<10-4<<10 {
		t.Errorf("the widest head is %d bytes (%v), want at most %d, 4 KiB under a message's 64", len(head), err,
			coord.MaxHarnessPendingHeadBytes)
	}
}

// A NEWER BUILD'S HEAD READS BY THE FIELDS THIS ONE KNOWS, so its databases
// are kept from the collector and its run can be settled, while the body is
// left alone.
//
// Mutation: refuse a head whose version is newer, and this is red.
func TestANewerBuildsHeadStillNamesItsDatabases(t *testing.T) {
	t.Parallel()
	p := coordtest.WidestHarnessPending()
	raw, err := coord.EncodeHarnessPending(p)
	if err != nil {
		t.Fatal(err)
	}
	// RAW FIELDS, so the widest size crosses as written, never through a float.
	var fields map[string]json.RawMessage
	if err = json.Unmarshal([]byte(raw), &fields); err != nil {
		t.Fatal(err)
	}
	fields["v"] = json.RawMessage(strconv.Itoa(coord.HarnessPendingVersion + 1))
	fields["later"] = json.RawMessage(`"a field this build does not know"`)
	newer, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	head, err := coord.DecodeHarnessPendingHead(p.ID, string(newer), 7)
	if err != nil || head.Readable() || len(head.Databases) != len(p.Databases) || head.Turn != p.Turn ||
		head.Changes != p.Changes || head.Version != 7 {
		t.Errorf("a newer build's head reads as %d databases of turn %q (readable %v, %v)", len(head.Databases),
			head.Turn, head.Readable(), err)
	}
}

// AN ID IS ITS KEY'S AND NOTHING ELSE'S: read back from the key to the
// millisecond, and refused where a part could not be.
//
// Mutation: drop the zero padding of the instant or any bound of Validate,
// and this is red.
func TestAWaitingCapturesIDIsItsKeys(t *testing.T) {
	t.Parallel()
	id := coord.HarnessPendingID{Handle: "ada", Harness: "codex", TakenAt: time.UnixMilli(5).UTC(), OpID: "a.b/c=d"}
	key := coord.HarnessPendingKey(id)
	if got, ok := coord.HarnessPendingIDOf(key); !ok || got != id {
		t.Errorf("the id of %q = (%+v, %v), want %+v", key, got, ok, id)
	}
	if _, ok := coord.HarnessPendingIDOf(coord.DocumentKey(coord.HarnessPendingClass, "ada", "codex", "5", "op")); ok {
		t.Error("a key whose instant is not thirteen digits names a capture, want none")
	}
	for what, change := range map[string]func(*coord.HarnessPendingID){
		"no handle":      func(i *coord.HarnessPendingID) { i.Handle = "" },
		"no harness":     func(i *coord.HarnessPendingID) { i.Harness = "" },
		"a long harness": func(i *coord.HarnessPendingID) { i.Harness = strings.Repeat("h", 33) },
		"no instant":     func(i *coord.HarnessPendingID) { i.TakenAt = time.Time{} },
		"a far instant":  func(i *coord.HarnessPendingID) { i.TakenAt = time.UnixMilli(10_000_000_000_000) },
		"no operation":   func(i *coord.HarnessPendingID) { i.OpID = "" },
	} {
		bad := id
		change(&bad)
		if bad.Validate() == nil {
			t.Errorf("an id with %s is accepted, want it refused", what)
		}
	}
}

// NO CAPTURE IS FILED WITH A HEAD THAT WOULD NOT READ BACK, or that says less
// than its body: a refused head names no object the collector could lose.
//
// Mutation: drop any case's check from EncodeHarnessPending, and this is red.
func TestACaptureWhoseHeadSaysTooLittleIsNotFiled(t *testing.T) {
	t.Parallel()
	whole := func() coord.HarnessPending {
		p := coordtest.WidestHarnessPending()
		p.Databases, p.Body = p.Databases[:2], []byte("sealed")
		p.Databases[1] = coord.HarnessPendingDatabase{Path: "gone.sqlite", Removed: true}
		return p
	}
	if _, err := coord.EncodeHarnessPending(whole()); err != nil {
		t.Fatalf("a whole capture = %v, want it encoded", err)
	}
	for what, change := range map[string]func(*coord.HarnessPending){
		"another version":     func(p *coord.HarnessPending) { p.V++ },
		"no turn":             func(p *coord.HarnessPending) { p.Turn = "" },
		"no launch":           func(p *coord.HarnessPending) { p.Launch = "" },
		"no body":             func(p *coord.HarnessPending) { p.Body = nil },
		"fewer changes":       func(p *coord.HarnessPending) { p.Changes = 1 },
		"changes below none":  func(p *coord.HarnessPending) { p.Databases, p.Changes = nil, -1 },
		"no path":             func(p *coord.HarnessPending) { p.Databases[0].Path = "" },
		"a line in a path":    func(p *coord.HarnessPending) { p.Databases[0].Path = "a\nb" },
		"a path twice":        func(p *coord.HarnessPending) { p.Databases[1].Path = p.Databases[0].Path },
		"no object":           func(p *coord.HarnessPending) { p.Databases[0].Object = objstore.Key{} },
		"no digest":           func(p *coord.HarnessPending) { p.Databases[0].Digest = "" },
		"a removal's content": func(p *coord.HarnessPending) { p.Databases[1].Size = 1 },
		"too many databases": func(p *coord.HarnessPending) {
			p.Databases = append(coordtest.WidestHarnessPending().Databases, p.Databases[1])
		},
	} {
		p := whole()
		change(&p)
		if _, err := coord.EncodeHarnessPending(p); err == nil {
			t.Errorf("a capture with %s is encoded, want it refused", what)
		}
	}
}

// onePending is a store of one waiting capture, by its head.
type onePending struct {
	coord.HarnessPendings
	head coord.HarnessPendingHead
}

func (p onePending) HarnessPendingHeads(context.Context) ([]coord.HarnessPendingHead, error) {
	return []coord.HarnessPendingHead{p.head}, nil
}

// EVERY OBJECT A NEWER BUILD'S RECORD NAMES IS KEPT, one that is no database's
// included: this build knows no use for it, and the collector it runs would
// delete it a day after its key.
//
// Mutation: have HarnessPendingObjects read the databases' objects instead of
// the head's list, and this is red.
func TestEveryObjectANewerBuildsRecordNamesIsKept(t *testing.T) {
	t.Parallel()
	p := coordtest.WidestHarnessPending()
	p.Databases, p.Body = p.Databases[:1], []byte("sealed")
	raw, err := coord.EncodeHarnessPending(p)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err = json.Unmarshal([]byte(raw), &fields); err != nil {
		t.Fatal(err)
	}
	database, other := p.Databases[0].Object, objstore.KeyAt(p.ID.TakenAt)
	state := func(field string, value any) {
		t.Helper()
		if fields[field], err = json.Marshal(value); err != nil {
			t.Fatal(err)
		}
	}
	state("v", coord.HarnessPendingVersion+1)
	state("objects", []objstore.Key{database, other})
	state("later", "a field this build does not know")
	newer, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	head, err := coord.DecodeHarnessPendingHead(p.ID, string(newer), 1)
	if err != nil || head.Readable() {
		t.Fatalf("a newer build's head = (readable %v, %v), want it read and its body left alone", head.Readable(), err)
	}
	kept, err := coord.HarnessPendingObjects(t.Context(), onePending{head: head})
	if err != nil || !slices.Equal(kept, []objstore.Key{database, other}) {
		t.Errorf("the collector keeps %v (%v), want the database's object and the other, %v and %v", kept, err,
			database, other)
	}
}
