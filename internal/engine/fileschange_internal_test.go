package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	coordmemory "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/objstore"
	"github.com/crewlet/crewlet/internal/objstore/s3obj/s3fake"
)

// filesInto is a change of the fleet's settings, of which nothing says who asks, that has the company's files be in o.
func filesInto(t *testing.T, o config.StoreObjects) string {
	t.Helper()
	text, err := json.Marshal(map[string]any{"store": map[string]any{"objects": o}})
	if err != nil {
		t.Fatal(err)
	}
	return string(text)
}

// NO FILE GOES WHERE FILES ARE THAT NONE OF THE COMPANY'S RECORDS NAME, which the engine would take for its own leftovers there and delete. They
// stay where they were for as long, and whoever told them on reads why, and what to do. Once those files are gone the company's go on by themselves,
// and they come back later to a bucket that has some of its own in it. One that some of them are still in is theirs, whatever else is there.
//
// Mutations: look into no bucket before new files go there; look into one that some are still in; go there all the same.
func TestTheFilesNeverGoAmongSomebodyElses(t *testing.T) {
	t.Parallel()
	boot, bucket := testBootstrap(t), bucketNamed("acme")
	synctest.Test(t, func(t *testing.T) {
		f := newFilesFleet(&boot, onBroker, bucket)
		e := f.runs(t, "node-a")
		file, theirs := f.keeps(t, e, "a file"), objstore.KeyAt(time.Now()).Name()
		if err := f.stores[1].Put(t.Context(), theirs, strings.NewReader("theirs"), objstore.PutMeta{}); err != nil {
			t.Fatal(err)
		}
		d := f.moves(t, e)
		d.start(t.Context())
		t.Cleanup(d.stop)
		of := f.wants(t, &bucket)
		time.Sleep(filesMoveLook + filesMoveLook/2)
		synctest.Wait()
		at, is := f.at(t)
		if at.Next == nil || is.Done || !strings.HasPrefix(is.Waits, "the bucket acme holds files that none of the company's records name") ||
			!strings.Contains(is.Waits, "store.objects.s3.prefix=") {
			t.Errorf("with somebody else's file in the bucket the company's are in %s, and it is said that %+v", storesNamed(at.Named()...), is)
		}
		another := f.keeps(t, e, "another file")
		if f.holds(t, bucket, file) || f.holds(t, bucket, another) {
			t.Error("a file of the company's is among somebody else's")
		}
		if err := f.stores[1].Delete(t.Context(), theirs); err != nil {
			t.Fatal(err)
		}
		if at, _ = filesCome(t, f, of); !f.holds(t, bucket, file) || storesNamed(at.Named()...) != bucket.Identity() {
			t.Errorf("with that one gone the files are in %s", storesNamed(at.Named()...))
		}
		for _, o := range []config.StoreObjects{onBroker, bucket} {
			if at, _ = filesCome(t, f, f.wants(t, &o)); storesNamed(at.Named()...) != o.Identity() {
				t.Errorf("told to be in %s again they are in %s", o.Identity(), storesNamed(at.Named()...))
			}
		}
		if err := errors.Join(f.stores[1].Delete(t.Context(), file.Key.Name()), f.stores[1].Delete(t.Context(), another.Key.Name()),
			f.stores[1].Put(t.Context(), theirs, strings.NewReader("of a file that was deleted"), objstore.PutMeta{})); err != nil {
			t.Fatal(err)
		}
		recordFiles(t, f.records, coord.ObjectBackends{In: toldEntry(t, onBroker), Also: []coord.ObjectBackend{toldEntry(t, bucket)}})
		if at, _ = filesCome(t, f, f.wants(t, &bucket)); storesNamed(at.Named()...) != bucket.Identity() {
			t.Errorf("turned back on their way out of the bucket they are in %s", storesNamed(at.Named()...))
		}
	})
}

// THE FILES GO INTO NO STORE THAT LIES INSIDE ONE THEY ARE COPIED FROM, or around it: no request for that is taken, and where one was, by another node or
// before they were there, no file goes. Into any other place in the same bucket they do.
//
// Mutations: refuse it nowhere, or not in a check; look at the store alone that new ones go into; let them go where they have been; refuse the whole bucket.
func TestNoStoreOfTheFilesLiesInsideAnother(t *testing.T) {
	t.Parallel()
	at := func(bucket, prefix string) config.StoreObjects {
		o := bucketNamed(bucket)
		o.S3.Prefix = prefix
		return o
	}
	in, before := at("acme", "now/files/here/"), at("acme-old", "then/")
	for name, tc := range map[string]struct {
		to     config.StoreObjects
		nested bool
	}{
		"inside the one they are in":        {to: at("acme", "now/files/here/files/"), nested: true},
		"around it":                         {to: at("acme", "now/"), nested: true},
		"inside one that some are still in": {to: at("acme-old", "then/files/again/"), nested: true},
		"beside them":                       {to: at("acme", "now/files/there/")},
		"where some still are":              {to: before},
		"where they are":                    {to: in},
	} {
		fleet, e := serversOf(t, []string{"node-a"})
		e.boot, e.backends.Objects = &config.Bootstrap{}, filesTold(t, coordmemory.NewFleet(), in, before)
		for _, anew := range []bool{true, false} {
			if says, err := e.filesHindered(t.Context(), noRows{}, toldEntry(t, tc.to), anew); err != nil ||
				strings.Contains(says, "lie one inside the other") != tc.nested {
				t.Errorf("%s: at the turn, with none there yet %v, the files are kept from it by %q (%v)", name, anew, says, err)
			}
		}
		if !tc.nested {
			continue // Whoever asks for that has the bucket tried, and there is none.
		}
		recordFiles(t, fleet.record, coord.ObjectBackends{In: toldEntry(t, in), Also: []coord.ObjectBackend{toldEntry(t, before)}})
		ask := fleetAsks(filesInto(t, tc.to))
		ask.Trusted = true
		for _, ask.Check = range []bool{true, false} {
			_, err := e.FleetSettings().Change(t.Context(), ask)
			if refused, is := errors.AsType[*SettingsInvalid](err); !is || refused.Problems[0].Path != "store.objects.s3.prefix" ||
				!strings.Contains(refused.Why(), "lie one inside the other") {
				t.Errorf("%s: with check %v the change ends with %v", name, ask.Check, err)
			}
		}
		if version, _, _ := fleet.kept(t); version != 0 {
			t.Errorf("%s: the refused change is on the record, at %d", name, version)
		}
	}
}

// WHOEVER HAS THE FILES MOVED READS BEFOREHAND WHAT BECOMES OF THEM, AND WHAT WOULD KEEP THEM: a bucket that this node can't use, one with somebody
// else's files, the place that it copies its backups to, too little room on the broker. None of it refuses the change, which waits for that instead,
// and nothing is written into the bucket to find it out.
//
// Mutations: try the bucket by writing into it, or by its settings alone; look for somebody else's files in a store that the company's were in, or name
// none; leave out what they count, where they go or where they stay, or what is deleted; ask how much a store takes that they are in already.
func TestAChangeOfWhereTheFilesAreSaysWhatBecomesOfThem(t *testing.T) {
	for name, value := range map[string]string{"FILES_ID": "AKIAEXAMPLE", "FILES_KEY": "example-secret", "OTHER_KEY": "another-secret"} {
		t.Setenv(name, value)
	}
	srv, boot := s3fake.Start(t, "files"), testBootstrap(t)
	srv.Put(objstore.KeyAt(time.Now()).Name(), []byte("theirs"))
	boot.Backup.Offsite = offsiteIn(srv)
	in := func(prefix, secret string) config.StoreObjects {
		o := bucketOn(srv)
		o.S3.Prefix, o.S3.AccessKeyID, o.S3.SecretAccessKey = prefix, "${FILES_ID}", "${"+secret+"}"
		return o
	}
	const ours = "ours/"
	f := newFilesFleet(&boot, onBroker, in(ours, "FILES_KEY"), in("", "FILES_KEY"))
	e := f.runs(t, "node-a")
	e.objects.mover = f.moves(t, e)
	e.backends.Queue, e.backends.Keys = aBroker{most: 1000}, fleetKeysOn(t, f.records, &boot)
	f.keeps(t, e, "a file")
	check := func(name, patch, files string, warns ...string) {
		t.Helper()
		ask := fleetAsks(patch)
		ask.Check, ask.Trusted = true, true
		out, err := e.FleetSettings().Change(t.Context(), ask)
		as := err == nil && out.Files == files && len(out.Warnings) == len(warns)
		for i := range warns {
			as = as && out.Warnings[i].Path == filesSetting && strings.Contains(out.Warnings[i].Message, warns[i])
		}
		if !as {
			t.Errorf("%s: it says %q and warns of %q (%v), want %q and %q", name, out.Files, warned(out.Warnings), err, files, warns)
		}
	}
	bucket, others := "the bucket files, under ours/, at "+srv.URL, "the bucket files, at "+srv.URL
	const broker, counted = "the broker's own bucket", " (1 file, 6 bytes)"
	goes := func(files, into, from string) string {
		leaves := "Nothing is deleted from " + from + ", where they are now."
		if from == broker {
			leaves = "What they leave in " + from + ", where they are now, is deleted a day after all of them are there."
		}
		return fmt.Sprintf("The company's files%s are copied into %s while the company works, and new ones go there once every node that runs can use "+
			"it. %s", files, into, leaves)
	}
	own := func(store string) string { // which nobody told the fleet of
		return " Each node reaches " + store + " by store.objects in its own file: leave that as it is until the files are all there."
	}

	check("before anybody counted them", filesInto(t, in(ours, "FILES_KEY")), goes("", bucket, broker))
	if err := f.records.RecordStorageCount(t.Context(), coord.StorageCount{Node: "node-a", Files: 1, Bytes: 6, CountedAt: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	check("into a part of their own", filesInto(t, in(ours, "FILES_KEY")), goes(counted, bucket, broker))
	check("among somebody else's", filesInto(t, in("", "FILES_KEY")), goes(counted, others, broker),
		"the bucket files holds files that none of the company's records name, such as another company's")
	check("by a secret that nobody keeps", filesInto(t, in(ours, "NOWHERE")), goes(counted, bucket, broker),
		"this node can't use "+bucket+": the company's files are reached with the secret NOWHERE")
	check("where this node copies its backups to", filesInto(t, in("crewlet/", "FILES_KEY")),
		goes(counted, "the bucket files, under crewlet/, at "+srv.URL, broker), "copies its backups to where the company's files are to be")
	srv.AllowOnly("another/")
	check("into one that takes nothing from this node", filesInto(t, in(ours, "FILES_KEY")), goes(counted, bucket, broker), "AccessDenied")
	srv.AllowOnly("")
	check("where they are", filesInto(t, onBroker), "The company's files stay in "+broker+".")

	recordFiles(t, f.records, coord.ObjectBackends{In: toldEntry(t, in("", "FILES_KEY"))})
	check("where they are, by another secret", filesInto(t, in("", "OTHER_KEY")), "The company's files stay in "+others+". Each node reaches it by these "+
		"settings once it could open it with them, and as before until then.")
	check("back where they don't fit", filesInto(t, onBroker), goes(counted, broker, others),
		"the company's files need about 1030 bytes in the broker's bucket, which takes 1000 bytes at most")
	inBucket := in("", "FILES_KEY")
	f.wants(t, &inBucket)
	check("nowhere that anybody says", `{"store":{"objects":{"backend":null}}}`,
		"The company's files stay in "+others+". Nobody says any more where they are to be.")
	filesMoveTo(t, e, f.records, in(ours, "FILES_KEY"), onBroker, in("", "FILES_KEY"))
	check("nowhere, on their way", `{"store":{"objects":{"backend":null}}}`,
		"The company's files stay in "+bucket+", and what is still elsewhere is copied there. Nobody says any more where they are to be."+own(others))
	check("where they are by now, on their way", filesInto(t, in(ours, "OTHER_KEY")), "The company's files stay in "+bucket+", and what is still "+
		"elsewhere is copied there. Each node reaches it by these settings once it could open it with them, and as before until then."+own(others))
	e.boxMemory.Store(&boxMemory{memory: nodeFloor(t, e.budgetNode(e.boot)), from: "/sys/fs/cgroup/memory.max"}) // Enough for these three alone.
	check("back to where they were", filesInto(t, in("", "OTHER_KEY")), goes(counted, others, bucket)+own(bucket))
	check("into a fourth", filesInto(t, in("fourth/", "FILES_KEY")), goes(counted, "the bucket files, under fourth/, at "+srv.URL, bucket)+own(bucket),
		"this node's memory can't keep its floors")

	for _, op := range []string{"PutObject", "DeleteObject", "DeleteObjects", "HeadBucket", "HeadObject", "GetObject"} {
		if n := srv.RequestsOf(op); n > 0 {
			t.Errorf("to find it out the bucket was asked %d times for %s", n, op)
		}
	}
	if len(srv.Keys()) != 1 || srv.RequestsOf("ListObjectsV2") == 0 {
		t.Errorf("it was listed %d times, and holds %q", srv.RequestsOf("ListObjectsV2"), srv.Keys())
	}
}

// ONE BUCKET BY TWO ADDRESSES IS TWO STORES TO THE RECORD, and whoever has the files moved from the one to the other hears beforehand that they are one,
// or they would delete the old bucket, and with it the new one. What shows it is a mark that the company's own collector left there, and nobody else's.
//
// Mutations: go by whatever mark is there; by one that was left in a store that the record doesn't have; say it of the store itself; look only where new
// ones go; take them for two where nobody can tell; ask for marks where the files never were in a bucket.
func TestABucketByTwoAddressesIsSaidToBeOne(t *testing.T) {
	t.Setenv("FILES_ID", "AKIAEXAMPLE")
	t.Setenv("FILES_KEY", "example-secret")
	srv, boot := s3fake.Start(t, "files"), testBootstrap(t)
	is := bucketOn(srv)
	is.S3.AccessKeyID, is.S3.SecretAccessKey = "${FILES_ID}", "${FILES_KEY}"
	by := is
	by.S3.Endpoint = strings.Replace(srv.URL, "http:", "HTTP:", 1)
	srv.Put("collector/"+uuid.NewString(), []byte("another company's"))
	const says = "by another address: the company's files are there already, and whoever deletes the one deletes both"
	for name, tc := range map[string]struct {
		left   bool                // whether the company's mark is in the bucket
		under  config.StoreObjects // the store that it was left in, as its collector knew it
		also   bool                // whether the files are only still there, and new ones go into the broker's
		never  bool                // whether they are in the broker's bucket alone
		unread bool                // whether nobody can tell which marks the company left
		to     config.StoreObjects
		want   string
	}{
		"before the first mark":  {under: is, to: by},
		"by a mark of its own":   {left: true, under: is, to: by, want: "the bucket files, at " + by.S3.Endpoint + " is the bucket files, at " + srv.URL + " " + says},
		"where some still are":   {left: true, under: is, also: true, to: by, want: says},
		"the one where they are": {left: true, under: is, to: is},
		"by a mark of long ago":  {left: true, under: bucketNamed("gone"), to: by},
		"where nobody can tell":  {left: true, under: is, to: by, unread: true, want: "can't be told: "},
		"from the broker's own":  {left: true, under: is, to: by, unread: true, never: true},
	} {
		fleet, mark := coordmemory.NewFleet(), uuid.New()
		if _, ok, err := fleet.SetCollectorMarks(t.Context(), coord.CollectorMarks{Store: tc.under.Identity(), Marks: []uuid.UUID{mark}}); err != nil || !ok {
			t.Fatalf("premise: (%v, %v)", ok, err)
		}
		if tc.left {
			srv.Put("collector/"+mark.String(), []byte("its own"))
		}
		record := coord.ObjectBackends{In: toldEntry(t, is)}
		switch {
		case tc.never:
			record = coord.ObjectBackends{In: toldEntry(t, onBroker)}
		case tc.also:
			record = coord.ObjectBackends{In: toldEntry(t, onBroker), Also: []coord.ObjectBackend{toldEntry(t, is)}}
		}
		e := &Engine{boot: &boot, backends: &Backends{Fleet: fleet, Keys: fleetKeysOn(t, fleet, &boot)}}
		if tc.unread {
			e.backends.Fleet = noMarks{fleet}
		}
		if got := e.bucketTried(t.Context(), tc.to, record, false); got != tc.want && (tc.want == "" || !strings.Contains(got, tc.want)) {
			t.Errorf("%s: it is said that %q, want %q", name, got, tc.want)
		}
	}
}

// noMarks is a fleet whose store doesn't say which marks its collectors left.
type noMarks struct{ sharedFleet }

func (noMarks) CollectorMarks(context.Context) ([]coord.CollectorMarks, error) {
	return nil, coord.ErrUnavailable
}

// THE FILES AND THE SIZE OF THE BUCKET THEY COME TO ARE ONE REQUEST: the size is judged by where they are to be, and whether they fit by the size that
// they are given with it. A size alone, for a bucket that they aren't in, stays refused.
//
// Mutations: judge the size by where they are; judge whether they fit by what the bucket takes now.
func TestTheFilesAndTheSizeOfTheirBucketAreOneRequest(t *testing.T) {
	t.Parallel()
	const gib = 1 << 30
	fleet, e := serversOf(t, []string{"node-a"})
	bucket := bucketNamed("acme")
	e.backends.Queue, e.boot = aBroker{EventQueue: e.backends.Queue, most: gib}, &config.Bootstrap{}
	e.backends.Objects = filesTold(t, coordmemory.NewFleet(), bucket)
	recordFiles(t, fleet.record, coord.ObjectBackends{In: toldEntry(t, bucket)})
	if err := fleet.record.RecordStorageCount(t.Context(), coord.StorageCount{Node: "node-a", Files: 3000, Bytes: 10 * gib,
		CountedAt: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	for patch, tc := range map[string]struct {
		warns string // of the files, "" for nothing
		fails bool
	}{
		`{"backend":"nats","nats_max_bytes":17179869184}`: {},
		`{"backend":"nats","nats_max_bytes":8589934592}`:  {warns: "in the broker's bucket, which takes 8 GiB at most"},
		`{"backend":"nats"}`:                              {warns: "in the broker's bucket, which takes 1 GiB at most"},
		`{"nats_max_bytes":8589934592}`:                   {fails: true},
	} {
		ask := fleetAsks(`{"store":{"objects":` + patch + `}}`)
		ask.Check, ask.Trusted = true, true
		out, err := e.FleetSettings().Change(t.Context(), ask)
		if refused, is := errors.AsType[*SettingsInvalid](err); is != tc.fails || is && refused.Problems[0].Path != bucketSize || !is && err != nil {
			t.Errorf("%s ends with %v, refused: %v", patch, err, tc.fails)
		}
		var of []string
		for _, w := range out.Warnings {
			if w.Path == filesSetting {
				of = append(of, w.Message)
			}
		}
		if (tc.warns != "") != (len(of) > 0) || !strings.Contains(strings.Join(of, " "), tc.warns) {
			t.Errorf("%s warns of %q, want %q", patch, of, tc.warns)
		}
	}
}

// WHERE THE COMPANY'S FILES ARE IS A PERSON'S TO SAY, whoever else may change what the whole fleet has: a check of that is refused as well, and so is all
// that a change has beside it. What is no change of it is nobody's in particular.
//
// Mutations: refuse none; let a check through; refuse the rest of the settings too, or what moves nothing; name what anybody may change.
func TestWhereTheFilesAreIsAPersonsToSay(t *testing.T) {
	t.Parallel()
	fleet, e := serversOf(t, []string{"node-a"})
	e.boot = &config.Bootstrap{}
	recordFiles(t, fleet.record, coord.ObjectBackends{In: toldEntry(t, onBroker)})
	both := fleetAsks(`{"store":{"objects":{"backend":"nats"}},"stream":{"event_retention_hours":24}}`)
	for _, check := range []bool{true, false} {
		both.Check = check
		out, err := e.FleetSettings().Change(t.Context(), both)
		refused, is := errors.AsType[*PersonOnly](err)
		if version, _, _ := fleet.kept(t); !is || len(refused.Moves) != 1 || refused.Moves[0].Path != filesSetting || len(out.Moves) > 0 || version != 0 {
			t.Errorf("by nobody in person, checked only: %v, it ends with (%+v, %v) and the record at %d", check, out, err, version)
		}
	}
	if _, err := e.FleetSettings().Change(t.Context(), fleetAsks(`{"stream":{"event_retention_hours":24}}`)); err != nil {
		t.Errorf("the rest of it ends with %v", err)
	}
	trusted := both
	trusted.Trusted = true
	if _, err := e.FleetSettings().Change(t.Context(), trusted); err != nil {
		t.Errorf("by a person it ends with %v", err)
	}
	set, _, _ := fleet.kept(t)
	if _, err := e.FleetSettings().Change(t.Context(), both); err != nil {
		t.Errorf("asked for once more, which moves nothing, it ends with %v", err)
	}
	if version, _, holds := fleet.kept(t); version != set || !strings.Contains(holds, `"backend":"nats"`) {
		t.Errorf("the record went from %d to %d and holds %s", set, version, holds)
	}
}

// nowhere is a fleet that doesn't answer where the files are.
type nowhere struct{ sharedFleet }

func (nowhere) ObjectBackends(context.Context) (coord.ObjectBackends, bool, error) {
	return coord.ObjectBackends{}, false, coord.ErrUnavailable
}

// WHAT BECOMES OF THE FILES IS SAID BY WHERE THEY ARE, and by nothing where nobody can tell: then the change isn't made. One that says nothing of them
// asks nobody.
//
// Mutations: take no answer, or no record, for files on the broker; ask with every change.
func TestNobodyMovesFilesWithoutKnowingWhereTheyAre(t *testing.T) {
	t.Parallel()
	for name, unread := range map[string]bool{"no answer": true, "no record": false} {
		fleet, e := serversOf(t, []string{"node-a"})
		if e.boot = (&config.Bootstrap{}); unread {
			e.backends.Fleet = nowhere{fleet.record}
		}
		files := fleetAsks(`{"store":{"objects":{"backend":"nats"}}}`)
		files.Trusted = true
		if _, err := e.FleetSettings().Change(t.Context(), files); !errors.Is(err, ErrFleetSettingsUnread) {
			t.Errorf("%s: moving them ends with %v", name, err)
		}
		out, err := e.FleetSettings().Change(t.Context(), fleetAsks(`{"stream":{"event_retention_hours":24}}`))
		if version, _, _ := fleet.kept(t); err != nil || out.Files != "" || version != 1 {
			t.Errorf("%s: another change ends with (%+v, %v) and the record at %d", name, out, err, version)
		}
	}
}

// WHERE THE FILES ARE IS SAID ONCE, FOR ALL THE SETTINGS OF THAT, with how far they have come by the word of the node that moves them, and each of the
// settings by what the store has that new files go into. What it wrote for settings that somebody has changed since says nothing of these; and files that
// nobody says anything of are where they are to be, as soon as they are in one store.
//
// Mutations: leave out where some still are, where they go next, which of those was given up, what they count, or what they left behind; take a word on
// earlier settings for one on these; call them there while one is on its way, or not there although nobody says where, or while what they left is still
// where it was; have a setting that nobody gave wait; say null for an empty list.
func TestWhereTheFilesAreIsSaidWithHowFarTheyHaveCome(t *testing.T) {
	t.Parallel()
	boot, bucket := testBootstrap(t), bucketNamed("acme")
	f := newFilesFleet(&boot, onBroker)
	e := &Engine{id: "node-a", boot: &boot, backends: &Backends{Fleet: f.records, Coord: f.leases}}
	const nobody, away = "no node has taken this up yet: one that runs `data` and `workers` does", "node-c is away"
	noon := time.Date(2030, 1, 7, 12, 0, 0, 0, time.UTC)
	// says holds what is said of the files to want, and each of rows, `value is met waits`, to what is said of the setting that ends so.
	says := func(name, want string, rows map[string]string) {
		t.Helper()
		out, err := e.FleetSettings().Said(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if got := inJSON(out.Files); got != want {
			t.Errorf("%s: it is said that\n%s, want\n%s", name, got, want)
		}
		for ends, row := range rows {
			is := out.Settings["store.objects."+ends]
			if got := fmt.Sprint(inJSON(is.Value), " ", string(is.Is), " ", is.Met, " ", is.Waits); got != row || is.Looked != f.recorded(t) {
				t.Errorf("%s: %s is said as %q, looked at: %v; want %q", name, ends, got, is.Looked, row)
			}
		}
	}
	moved := func(is coord.FilesMove) {
		t.Helper()
		was, _, err := f.records.FilesMove(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		is.Node, is.At, is.Version = "node-b", noon, was.Version
		if _, ok, err := f.records.SetFilesMove(t.Context(), is); err != nil || !ok {
			t.Fatalf("SetFilesMove = (%v, %v)", ok, err)
		}
	}
	says("before there is a record", `{"in":"","also":[],"next":"","given_up":[],"count":null,"met":true,"since":null,"waits":"","goes_by":false,"pass":null,"emptying":null}`,
		map[string]string{"backend": "null  true "})

	recordFiles(t, f.records, inStores(t, onBroker))
	if err := f.records.RecordStorageCount(t.Context(), coord.StorageCount{Node: "node-a", Files: 3, Bytes: 10, CountedAt: noon}); err != nil {
		t.Fatal(err)
	}
	const count = `"count":{"files":3,"bytes":10,"at":"2030-01-07T12:00:00Z"}`
	says("with nobody saying where", `{"in":"nats","also":[],"next":"","given_up":[],`+count+`,"met":true,"since":null,"waits":"","goes_by":false,"pass":null,"emptying":null}`,
		map[string]string{"backend": `null "nats" true `, "s3.bucket": "null  true "})

	of := f.wants(t, &bucket)
	says("told, and nobody has looked", `{"in":"nats","also":[],"next":"","given_up":[],`+count+`,"met":false,"since":null,"waits":"`+nobody+`","goes_by":false,"pass":null,"emptying":null}`,
		map[string]string{"backend": `"s3" "nats" false ` + nobody, "s3.bucket": `"acme"  false ` + nobody, "s3.prefix": "null  true "})

	next := toldEntry(t, bucket)
	version := recordFiles(t, f.records, coord.ObjectBackends{In: toldEntry(t, onBroker), Next: &next})
	moved(coord.FilesMove{Of: of, Record: version, Since: noon.Add(-time.Hour), Waits: away})
	says("with a node away", `{"in":"nats","also":[],"next":"s3:http://127.0.0.1:1/acme/","given_up":[],`+count+`,"met":false,"since":"2030-01-07T11:00:00Z","waits":"`+away+
		`","goes_by":false,"pass":null,"emptying":null}`, map[string]string{"backend": `"s3" "nats" false ` + away})

	version = recordFiles(t, f.records, coord.ObjectBackends{In: next, Also: []coord.ObjectBackend{toldEntry(t, onBroker)}})
	moved(coord.FilesMove{Of: of, Record: version, Since: noon, Waits: "2 uploads are still going where the files were", GoesBy: true,
		Pass: &coord.FilesPass{Record: version, Held: coord.FilesAmount{Files: 1, Bytes: 4}, Copied: coord.FilesAmount{Files: 1, Bytes: 3},
			Lost: coord.FilesFound{Count: 1, First: []string{"ENG/plan.md"}}, Ended: noon}})
	const none = `{"count":0,"first":[]}`
	onTheWay := `{"in":"s3:http://127.0.0.1:1/acme/","also":["nats"],"next":"","given_up":%s,` + count + `,"met":%v,"since":%s,"waits":"%s","goes_by":%v,` +
		`"pass":{"held":{"files":1,"bytes":4},"copied":{"files":1,"bytes":3},"damaged":` + none + `,"failed":` + none +
		`,"lost":{"count":1,"first":["ENG/plan.md"]},"ended":"2030-01-07T12:00:00Z"},"emptying":null}`
	says("on their way", fmt.Sprintf(onTheWay, "[]", false, `"2030-01-07T12:00:00Z"`, "2 uploads are still going where the files were", true),
		map[string]string{"backend": `"s3" "s3" false 2 uploads are still going where the files were`, "s3.bucket": `"acme" "acme" false 2 uploads are still ` +
			`going where the files were`, "s3.path_style": `true true false 2 uploads are still going where the files were`})

	gone := toldEntry(t, onBroker)
	gone.GivenUp = true
	recordFiles(t, f.records, coord.ObjectBackends{In: next, Also: []coord.ObjectBackend{gone}})
	says("on their way, and without what the one they come from doesn't give back",
		fmt.Sprintf(onTheWay, `["nats"]`, false, `"2030-01-07T12:00:00Z"`, "2 uploads are still going where the files were", true), nil)

	f.wants(t, nil)
	says("on their way, and nobody says any more where to", fmt.Sprintf(onTheWay, `["nats"]`, false, "null", nobody, false),
		map[string]string{"backend": `null "s3" true `})

	version = recordFiles(t, f.records, coord.ObjectBackends{In: next})
	says("where they are, and nobody says any more", strings.Replace(fmt.Sprintf(onTheWay, "[]", true, "null", "", false), `["nats"]`, "[]", 1), nil)
	moved(coord.FilesMove{Of: f.wants(t, &bucket), Record: version, Done: true})
	says("there", `{"in":"s3:http://127.0.0.1:1/acme/","also":[],"next":"","given_up":[],`+count+`,"met":true,"since":null,"waits":"","goes_by":false,"pass":null,"emptying":null}`,
		map[string]string{"backend": `"s3" "s3" true `, "s3.bucket": `"acme" "acme" true `})
	day := fleettime.New(func() time.Time { return noon }, nil).DeadlineIn(filesStayBehind)
	moved(coord.FilesMove{Of: f.wants(t, &bucket), Record: version, Done: true, Emptying: &coord.FilesEmptying{Bytes: 7, From: day, Waits: "an upload is still going"}})
	says("there, and what they left", `{"in":"s3:http://127.0.0.1:1/acme/","also":[],"next":"","given_up":[],`+count+`,"met":true,"since":null,"waits":"",`+
		`"goes_by":false,"pass":null,"emptying":{"bytes":7,"from":"2030-01-08T12:00:00Z","waits":"an upload is still going"}}`,
		map[string]string{"backend": `"s3" "s3" true `})
}

// recorded is whether the fleet has a record of where the files are.
func (f *filesFleet) recorded(t *testing.T) bool {
	t.Helper()
	_, found, err := f.records.ObjectBackends(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return found
}

// WHOEVER IS ABOUT TO REMOVE A SECRET HEARS THAT THE WHOLE FLEET NEEDS IT: for the bucket that the files are to be in, and for one that some of them
// are still in, which the settings needn't name any more. Where nobody can tell, they hear that.
//
// Mutations: say what the settings name alone, or the record; say one twice; take no answer for nothing; look into a record that nobody wrote yet.
func TestEachBucketThatTheFilesAreInNeedsItsSecrets(t *testing.T) {
	t.Parallel()
	keyed := func(name, under string) config.StoreObjects {
		o := bucketNamed(name)
		o.S3.AccessKeyID, o.S3.SecretAccessKey = "${"+under+"_ID}", "${"+under+"_KEY}"
		return o
	}
	was, is, next, fleet := keyed("was", "OLD"), keyed("is", "SAME"), keyed("next", "NEW"), coordmemory.NewFleet()
	reads := func(name string, of sharedFleet, unread error, want ...string) {
		t.Helper()
		e := &Engine{backends: &Backends{Fleet: of}}
		refs, err := e.FleetSettings().References(t.Context())
		var got []string
		for _, ref := range refs {
			got = append(got, ref.Path+" "+ref.Name)
		}
		if !slices.Equal(got, want) || !errors.Is(err, unread) {
			t.Errorf("%s, the fleet reads %q (%v), want %q (%v)", name, got, err, want, unread)
		}
	}
	const id, secret = "store.objects.s3.access_key_id ", "store.objects.s3.secret_access_key "
	reads("with nothing said yet", fleet, nil)
	recordFiles(t, fleet, coord.ObjectBackends{In: toldEntry(t, is), Also: []coord.ObjectBackend{toldEntry(t, was)}})
	reads("with nobody saying where the files are to be", fleet, nil, id+"OLD_ID", id+"SAME_ID", secret+"OLD_KEY", secret+"SAME_KEY")
	for _, tc := range []struct {
		name string
		to   config.StoreObjects
		want []string
	}{
		{"on their way to a third", next, []string{id + "NEW_ID", id + "OLD_ID", id + "SAME_ID", secret + "NEW_KEY", secret + "OLD_KEY", secret + "SAME_KEY"}},
		{"in the one they are to be in", is, []string{id + "OLD_ID", id + "SAME_ID", secret + "OLD_KEY", secret + "SAME_KEY"}},
	} {
		set, _, err := fleet.FleetSettings(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		set.Settings, set.By, set.ByKind, set.At = json.RawMessage(filesInto(t, tc.to)), "alice", iam.ActorHuman, time.Now().UTC()
		if _, ok, err := fleet.SetFleetSettings(t.Context(), set); err != nil || !ok {
			t.Fatalf("SetFleetSettings = (%v, %v)", ok, err)
		}
		reads(tc.name, fleet, nil, tc.want...)
	}
	reads("with no word on where they are", nowhere{fleet}, coord.ErrUnavailable)
	reads("with no word on what is set", &settingsStore{memoryFleet: fleet, unread: true}, errStoreDown)
}

// A RESTORED COMPANY'S FILES STAY WHERE THE RESTORE PUT THEM, whatever the settings that came back with it say: these named the bucket of the company
// that it is a copy of, which may still run. What its node's own file says as well stays, and so does every other setting.
//
// Mutations: leave it in; take it out where the node's file says the same; take the other settings with it; write what nothing changed.
func TestARestoredCompanysFilesAreToldNowhereElse(t *testing.T) {
	t.Parallel()
	bucket := bucketNamed("acme")
	for name, tc := range map[string]struct {
		told *config.StoreObjects
		own  config.StoreObjects
		took string
	}{
		"in another's bucket":      {&bucket, onBroker, bucket.Identity()},
		"in the bucket of its own": {&bucket, bucket, ""},
		"on the broker":            {&onBroker, bucket, onBroker.Identity()},
		"where nobody says":        {nil, bucket, ""},
	} {
		fleet, settings := coordmemory.NewFleet(), map[string]any{"stream": map[string]any{"replicas": 3}}
		if tc.told != nil {
			settings["store"] = map[string]any{"objects": tc.told}
		}
		text, err := json.Marshal(settings)
		if err != nil {
			t.Fatal(err)
		}
		was, ok, err := fleet.SetFleetSettings(t.Context(), coord.FleetSettings{Settings: text, By: "alice", ByKind: iam.ActorHuman, OperatorID: "op-1",
			At: time.Now().UTC().Add(-time.Hour)})
		if err != nil || !ok {
			t.Fatalf("SetFleetSettings = (%v, %v)", ok, err)
		}
		took, err := untellObjectStore(t.Context(), fleet, tc.own)
		if err != nil || took != tc.took {
			t.Errorf("%s: it takes out %q (%v), want %q", name, took, err, tc.took)
		}
		is, _, err := fleet.FleetSettings(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		given, err := config.ReadFleetSettings(is.Settings)
		if err != nil {
			t.Fatal(err)
		}
		if _, told, _ := given.Files(); told != (tc.told != nil && tc.took == "") || !strings.Contains(string(is.Settings), `"replicas":3`) {
			t.Errorf("%s: the settings are %s after it", name, is.Settings)
		}
		if tc.took == "" && is.Version != was.Version {
			t.Errorf("%s: it wrote what nothing changed", name)
		}
		if tc.took != "" && (is.By != "Crewlet" || is.ByKind != iam.ActorSystem || is.OperatorID != "" || is.At.Equal(was.At)) {
			t.Errorf("%s: the change is said to be of %s (%s, %q) at %s", name, is.By, is.ByKind, is.OperatorID, is.At)
		}
	}
	if _, err := untellObjectStore(t.Context(), &settingsStore{memoryFleet: coordmemory.NewFleet(), unread: true}, onBroker); !errors.Is(err, errStoreDown) {
		t.Errorf("a store that doesn't answer ends it with %v", err)
	}
}

// EVERY SETTING OF WHERE THE FILES ARE IS SAID, and none of another: they count together.
//
// Mutations: leave one out; take the size of the broker's bucket for one of them.
func TestEachSettingOfWhereTheFilesAreIsSaid(t *testing.T) {
	t.Parallel()
	want := []string{"store.objects.backend", "store.objects.s3.access_key_id", "store.objects.s3.bucket", "store.objects.s3.endpoint",
		"store.objects.s3.path_style", "store.objects.s3.prefix", "store.objects.s3.region", "store.objects.s3.secret_access_key"}
	if got := slices.Sorted(slices.Values(filesPaths())); !slices.Equal(got, want) {
		t.Errorf("they are %q, want %q", got, want)
	}
}
