package config

import (
	"encoding/json"
	"errors"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// fleetSettingsOf is what the fleet has by text, as the coordination store hands it over.
func fleetSettingsOf(t *testing.T, text string) FleetSettings {
	t.Helper()
	f, err := ReadFleetSettings(json.RawMessage(text))
	if err != nil {
		t.Fatalf("%s isn't read: %v", text, err)
	}
	return f
}

// fleetMove is the move of the fleet's setting at path.
func fleetMove(path string, before, after any) SettingMove {
	return SettingMove{Path: path, SettingRule: RuleOf(path), Before: before, After: after}
}

// inBucket is a fleet that keeps the company's files in a bucket, and aBucket all that can be said of one but for what a node's
// file may leave out, as a change has it.
const (
	inBucket = `{"store":{"objects":{"backend":"s3","s3":{"bucket":"files","region":"auto"}}}}`
	aBucket  = `{"backend": "s3", "s3": {"bucket": "files", "region": "eu-west-1", "path_style": true, "access_key_id": "${KEY_ID}", ` +
		`"secret_access_key": "${KEY}"}}`
)

// WHAT THE FLEET HAS IS WHAT SOMEBODY SET FOR IT, and what nobody set, or has any more, isn't in it: a stream is then left as
// it is. What a change moves is said by path, with what it was.
//
// Mutations: keep a block that gives nothing; leave the null out of the patch; say a move that is none.
func TestTheFleetHasWhatSomebodySetForIt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, was, patch, is string
		values               map[string]any
		moves                []SettingMove
	}{
		{"the first", "", `{"stream": {"replicas": 3}}`, `{"stream":{"replicas":3}}`,
			map[string]any{"stream.replicas": int64(3)}, []SettingMove{fleetMove("stream.replicas", nil, int64(3))}},
		{"one beside another", `{"stream":{"replicas":3}}`, `{"stream": {"event_retention_hours": 720.5}}`,
			`{"stream":{"event_retention_hours":720.5,"replicas":3}}`,
			map[string]any{"stream.replicas": int64(3), "stream.event_retention_hours": 720.5},
			[]SettingMove{fleetMove("stream.event_retention_hours", nil, 720.5)}},
		{"another value, a whole number written as a fraction", `{"stream":{"replicas":3}}`, `{"stream": {"replicas": 5.0}}`,
			`{"stream":{"replicas":5}}`, map[string]any{"stream.replicas": int64(5)},
			[]SettingMove{fleetMove("stream.replicas", int64(3), int64(5))}},
		{"the one it has", `{"stream":{"replicas":3}}`, `{"stream": {"replicas": 3}}`, `{"stream":{"replicas":3}}`,
			map[string]any{"stream.replicas": int64(3)}, nil},
		{"nobody sets it any more", `{"stream":{"event_retention_hours":24,"replicas":3}}`, `{"stream": {"replicas": null}}`,
			`{"stream":{"event_retention_hours":24}}`, map[string]any{"stream.event_retention_hours": int64(24)},
			[]SettingMove{fleetMove("stream.replicas", int64(3), nil)}},
		{"nor the last one", `{"stream":{"replicas":3}}`, `{"stream": {"replicas": null}}`, `{}`, map[string]any{},
			[]SettingMove{fleetMove("stream.replicas", int64(3), nil)}},
		{"nothing", "", `{}`, `{}`, map[string]any{}, nil},
		{"the store of the files", `{"store":{"objects":{"nats_max_bytes":1073741824}}}`, `{"store": {"objects": ` + aBucket + `}}`,
			`{"store":{"objects":{"backend":"s3","nats_max_bytes":1073741824,"s3":{"access_key_id":"${KEY_ID}","bucket":"files",` +
				`"path_style":true,"region":"eu-west-1","secret_access_key":"${KEY}"}}}}`,
			map[string]any{"store.objects.backend": "s3", "store.objects.nats_max_bytes": int64(1 << 30),
				"store.objects.s3.access_key_id": "${KEY_ID}", "store.objects.s3.bucket": "files", "store.objects.s3.path_style": true,
				"store.objects.s3.region": "eu-west-1", "store.objects.s3.secret_access_key": "${KEY}"},
			[]SettingMove{fleetMove("store.objects.backend", nil, "s3"), fleetMove("store.objects.s3.access_key_id", nil, "${KEY_ID}"),
				fleetMove("store.objects.s3.bucket", nil, "files"), fleetMove("store.objects.s3.path_style", nil, true),
				fleetMove("store.objects.s3.region", nil, "eu-west-1"),
				fleetMove("store.objects.s3.secret_access_key", nil, "${KEY}")}},
		{"another bucket there", inBucket, `{"store": {"objects": {"s3": {"bucket": "more"}}}}`,
			`{"store":{"objects":{"backend":"s3","s3":{"bucket":"more","region":"auto"}}}}`,
			map[string]any{"store.objects.backend": "s3", "store.objects.s3.bucket": "more", "store.objects.s3.region": "auto"},
			[]SettingMove{fleetMove("store.objects.s3.bucket", "files", "more")}},
		{"the broker's own, which has no bucket to name", inBucket, `{"store": {"objects": {"backend": "nats"}}}`,
			`{"store":{"objects":{"backend":"nats"}}}`, map[string]any{"store.objects.backend": "nats"},
			[]SettingMove{fleetMove("store.objects.backend", "s3", "nats"), fleetMove("store.objects.s3.bucket", "files", nil),
				fleetMove("store.objects.s3.region", "auto", nil)}},
		{"nobody says where the files are any more", inBucket, `{"store": {"objects": {"backend": null, "s3": {"region": null}}}}`,
			`{}`, map[string]any{}, []SettingMove{fleetMove("store.objects.backend", "s3", nil),
				fleetMove("store.objects.s3.bucket", "files", nil), fleetMove("store.objects.s3.region", "auto", nil)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			change, err := fleetSettingsOf(t, tc.was).Change(jsonObject(t, tc.patch))
			if err != nil {
				t.Fatalf("%s is refused: %v", tc.patch, err)
			}
			text, err := change.Is.Text()
			if err != nil || string(text) != tc.is {
				t.Errorf("%s makes %s of %q (%v), want %s", tc.patch, text, tc.was, err, tc.is)
			}
			if got := fleetSettingsOf(t, string(text)).Values(); !reflect.DeepEqual(got, tc.values) {
				t.Errorf("the fleet has %v by %s, want %v", got, text, tc.values)
			}
			if !reflect.DeepEqual(change.Moves, tc.moves) {
				t.Errorf("%s moves %+v, want %+v", tc.patch, change.Moves, tc.moves)
			}
		})
	}
}

// inFiles is a change of the settings that say where the files are.
func inFiles(says string) string { return `{"store": {"objects": {` + says + `}}}` }

// A VALUE THAT NO STREAM COULD HAVE IS REFUSED, by its setting and with what it may be, and with every other one in the
// change. None is one: a zero, by which a node's file leaves a setting to somebody else, is null here. A size is a number of
// bytes, and said as somebody reads one.
//
// SO IS HALF A PLACE FOR THE FILES, and a credential itself, which whoever reads the settings would read.
//
// Mutations: let a zero in; take the fraction for a number of copies; drop a bound; stop at the first; say a size in bytes, or
// not that it is one; judge each setting of a bucket by itself; take a credential, or a name that each node has its own of.
func TestWhatNoFleetCanHaveIsRefused(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		patch string
		want  []string // The path, the kind and words of each refusal.
	}{
		{`{"stream": {"replicas": 0}}`, []string{"stream.replicas|out_of_range|give null"}},
		{`{"stream": {"replicas": -1}}`, []string{"stream.replicas|out_of_range|more than 0"}},
		{`{"stream": {"replicas": 6}}`, []string{"stream.replicas|out_of_range|at most 5"}},
		{`{"stream": {"replicas": 2.5}}`, []string{"stream.replicas|shape|a whole number"}},
		{`{"stream": {"replicas": "3"}}`, []string{"stream.replicas|shape|a number"}},
		{`{"stream": {"replicas": "${COPIES}"}}`, []string{"stream.replicas|shape|a number"}},
		{`{"stream": {"replicas": {"a": 1}}}`, []string{"stream.replicas|shape|a number"}},
		{`{"stream": {"event_retention_hours": 0}}`, []string{"stream.event_retention_hours|out_of_range|give null"}},
		{`{"stream": {"event_retention_hours": 0.2}}`, []string{"stream.event_retention_hours|out_of_range|at least 0.25"}},
		{`{"stream": {"event_retention_hours": 1e12}}`, []string{"stream.event_retention_hours|out_of_range|at most 87600"}},
		{`{"stream": {"usage_log_max_bytes": 5}}`, []string{"stream.usage_log_max_bytes|out_of_range|must be 64 MiB to 64 GiB, got 5 bytes"}},
		{`{"stream": {"usage_log_max_bytes": 137438953472}}`, []string{"stream.usage_log_max_bytes|out_of_range|to 64 GiB, got 128 GiB"}},
		{`{"stream": {"usage_log_max_bytes": "16GiB"}}`, []string{"stream.usage_log_max_bytes|shape|a number of bytes"}},
		{`{"stream": 3}`, []string{"stream|shape|a block of settings"}},
		{`{"stream": null}`, []string{"stream|shape|a block of settings"}},
		{`{"stream": {"copies": 3}}`, []string{"stream.copies|unknown_field|crewlet fleet settings"}},
		{`{"replicas": 3}`, []string{"replicas|unknown_field|crewlet fleet settings"}},
		{`{"stream": {"replicas": 9, "event_retention_hours": 0.1}}`, []string{
			"stream.event_retention_hours|out_of_range|at least 0.25", "stream.replicas|out_of_range|at most 5"}},
		{inFiles(`"backend": 3`), []string{"store.objects.backend|shape|give null"}},
		{inFiles(`"backend": " "`), []string{"store.objects.backend|shape|give null"}},
		{inFiles(`"backend": "gcs"`), []string{`store.objects.backend|unknown_value|got "gcs"`}},
		{inFiles(`"backend": "s3"`), []string{"store.objects.s3.bucket|missing|name it", "store.objects.s3.region|missing|name the bucket's"}},
		{inFiles(`"s3": {"bucket": "files", "region": "auto"}`), []string{"store.objects.s3|conflict|set backend: s3"}},
		{inFiles(`"backend": "nats", "s3": {"bucket": "files"}`), []string{"store.objects.s3|conflict|set backend: s3"}},
		{inFiles(`"backend": "s3", "s3": {"bucket": "${FILES}", "region": "auto"}`), []string{"store.objects.s3.bucket|shape|the value itself"}},
		{inFiles(`"backend": "s3", "s3": {"bucket": "files", "region": "auto", "path_style": "yes"}`),
			[]string{"store.objects.s3.path_style|shape|true or false"}},
		{inFiles(`"backend": "s3", "s3": {"bucket": "files", "region": "auto", "access_key_id": "${KEY_ID}"}`),
			[]string{"store.objects.s3|conflict|given together"}},
		{inFiles(`"backend": "s3", "s3": {"bucket": "files", "region": "auto", "access_key_id": "AKIAEXAMPLE", "secret_access_key": "x-${KEY}"}`),
			[]string{"store.objects.s3.access_key_id|shape|crewlet secrets set NAME", "store.objects.s3.secret_access_key|shape|crewlet secrets set NAME"}},
		{inFiles(`"backend": "s3", "s3": {"bucket": "files", "region": "auto", "prefix": "` + strings.Repeat("é", 1024) +
			`", "endpoint": "https://` + strings.Repeat("e", 2000) + `", "access_key_id": "${` + strings.Repeat("K", 1200) + `}", "secret_access_key": "${KEY}"}`),
			[]string{"store.objects.s3|out_of_range|the names of the credentials"}},
	} {
		t.Run(tc.patch, func(t *testing.T) {
			t.Parallel()
			change, err := fleetSettingsOf(t, `{"stream":{"replicas":3}}`).Change(jsonObject(t, tc.patch))
			if err == nil {
				t.Fatalf("%s is taken: %+v", tc.patch, change)
			}
			said := Problems(err)
			if len(said) != len(tc.want) {
				t.Fatalf("%s is refused by %+v, want %d refusals", tc.patch, said, len(tc.want))
			}
			for i, want := range tc.want {
				parts := strings.Split(want, "|")
				if said[i].Path != parts[0] || said[i].Kind != parts[1] || !strings.Contains(said[i].Message, parts[2]) {
					t.Errorf("%s is refused by %+v, want %s", tc.patch, said[i], want)
				}
				if strings.Contains(said[i].Message, "AKIAEXAMPLE") || strings.Contains(said[i].Message, "x-${KEY}") {
					t.Errorf("the refusal repeats a credential: %s", said[i].Message)
				}
			}
		})
	}
}

// A NODE'S OWN SETTING ISN'T SET FOR THE FLEET, whatever else is wrong with the change, and each is named with the command
// that changes it on a node.
//
// Mutations: judge the values first; let another class in.
func TestANodesOwnSettingIsNotSetForTheFleet(t *testing.T) {
	t.Parallel()
	_, err := FleetSettings{}.Change(jsonObject(t,
		`{"node": {"max_concurrent": 4}, "api": {"port": 1}, "stream": {"replicas": 77}}`))
	own, ok := errors.AsType[*NodeSettingError](err)
	if !ok || !slices.Equal(own.Paths, []string{"api.port", "node.max_concurrent"}) {
		t.Fatalf("a change of two settings of a node is refused by %v", err)
	}
	if !strings.Contains(err.Error(), "crewlet fleet set NODE node.max_concurrent=VALUE") {
		t.Errorf("the refusal doesn't say how it is changed: %v", err)
	}
}

// WHAT A LATER BUILD SET STAYS while the fleet's nodes are of two builds: a setting this one doesn't know, and a value that
// it couldn't take, are kept by a change of another and gone by for none.
//
// Mutations: refuse what isn't known; go by a value past this build's bounds; write what this build knows alone.
func TestWhatALaterBuildSetForTheFleetStays(t *testing.T) {
	t.Parallel()
	const later = `{"broker":{"new":{"a":[]}},"stream":{"event_retention_hours":"forever","new_one":1,"replicas":7}}`
	if got := fleetSettingsOf(t, later).Values(); len(got) != 0 {
		t.Errorf("this build goes by %v", got)
	}
	change, err := fleetSettingsOf(t, later).Change(jsonObject(t, `{"stream": {"replicas": 3}}`))
	if err != nil {
		t.Fatal(err)
	}
	text, err := change.Is.Text()
	const want = `{"broker":{"new":{"a":[]}},"stream":{"event_retention_hours":"forever","new_one":1,"replicas":3}}`
	if err != nil || string(text) != want {
		t.Errorf("a change of one makes %s (%v), want %s", text, err, want)
	}
	// WHERE THE FILES ARE is known whole or not at all: what this build can't read of it may be what says which store it is.
	inLater := fleetSettingsOf(t, `{"store":{"objects":{"backend":"s3","nats_max_bytes":2147483648,"s3":{"bucket":"files","region":"auto","vault":"b"}}}}`)
	if got, want := inLater.Values(), map[string]any{"store.objects.nats_max_bytes": int64(2 << 30)}; !reflect.DeepEqual(got, want) {
		t.Errorf("of a store that a later build says more of, this one goes by %v, want %v", got, want)
	}
	if files, told, unread := inLater.Files(); !told || unread == nil {
		t.Errorf("a store that a later build says more of reads as %+v, %v, %v", files, told, unread)
	}
	if _, err := ReadFleetSettings(json.RawMessage(`[1]`)); err == nil {
		t.Error("a list is read as the fleet's settings")
	}
}

// WHAT THE FLEET HAS GOES BEFORE WHAT A NODE'S OWN FILE GIVES, and what nobody set for it leaves the file's. The file's
// configuration stays as it was read, which is what the node's own settings are shown from.
//
// Mutations: lay the file over the fleet; write into the file's own; lose a setting beside it; have a node go by a store that
// the files aren't in yet; take the size of the broker's bucket for a store.
func TestTheFleetsSettingsGoBeforeANodesOwn(t *testing.T) {
	t.Parallel()
	own := DefaultBootstrap()
	own.Stream.Replicas, own.Stream.EventRetentionHours, own.Stream.StoreMaxBytes = 1, 48, 1<<30
	before := own.Stream
	set := fleetSettingsOf(t, `{"store":{"objects":{"backend":"s3","s3":{"bucket":"files","region":"auto"}}},"stream":{"replicas":3}}`)
	is, err := set.Over(&own)
	if err != nil {
		t.Fatal(err)
	}
	// THE FILES MAY STILL BE ON THEIR WAY there, so it is the fleet's record of them that a node goes by.
	if is.Store.Objects != own.Store.Objects {
		t.Errorf("this node goes by files in %s, want what it had, %s", is.Store.Objects.Identity(), own.Store.Objects.Identity())
	}
	want := StoreObjects{Backend: ObjectBackendS3, S3: S3Bucket{Bucket: "files", Region: "auto"}}
	if files, told, unread := set.Files(); files != want || !told || unread != nil {
		t.Errorf("the fleet's files are to be in %+v, %v, %v; want %+v", files, told, unread, want)
	}
	if files, told, unread := fleetSettingsOf(t, `{"store":{"objects":{"nats_max_bytes":2147483648}}}`).Files(); told || unread != nil {
		t.Errorf("how large the bucket may get says that the files are to be in %+v, %v", files, unread)
	}
	if s := is.Stream; s.Replicas != 3 || s.EventRetentionHours != 48 || s.StoreMaxBytes != 1<<30 {
		t.Errorf("this node goes by %d copies, %v hours and %d bytes, want the fleet's 3 and its own 48 and %d",
			s.Replicas, s.EventRetentionHours, s.StoreMaxBytes, 1<<30)
	}
	if !reflect.DeepEqual(own.Stream, before) {
		t.Errorf("the node's own came to be %+v", own.Stream)
	}
	if is, err = (FleetSettings{}).Over(&own); err != nil || !reflect.DeepEqual(*is, own) {
		t.Errorf("a fleet nobody set anything for changes the node's own: %+v, %v", is, err)
	}
}

// ONE NODE'S FILE DOESN'T CHANGE WHAT THE WHOLE FLEET HAS: the change is refused with the command that does, and only after a
// setting with a procedure of its own, whose steps come first.
//
// Mutations: let it through; judge the file's faults first; name the procedure's setting among the fleet's.
func TestANodesFileDoesNotChangeWhatTheFleetHas(t *testing.T) {
	t.Parallel()
	refusal := func(patch string) error {
		_, err := parsedNode(t, nodeText).Change(jsonObject(t, patch), nodeEnv(t))
		return err
	}
	err := refusal(`{"stream": {"replicas": 3, "event_retention_hours": -2}, "node": {"max_concurrent": -1}}`)
	fleets, ok := errors.AsType[*FleetSettingError](err)
	if !ok || !slices.Equal(movesSaid(fleets.Moves), []string{"stream.event_retention_hours fleet", "stream.replicas fleet"}) {
		t.Fatalf("a change of what the fleet has is refused by %v", err)
	}
	if !strings.Contains(err.Error(), "crewlet fleet set stream.replicas=VALUE") {
		t.Errorf("the refusal doesn't say how it is changed: %v", err)
	}
	err = refusal(`{"stream": {"replicas": 3}, "store": {"path": "/elsewhere"}}`)
	if steps, ok := errors.AsType[*ProcedureError](err); !ok || !slices.Equal(movesSaid(steps.Moves), []string{"store.path procedure"}) {
		t.Errorf("a change with a procedure in it is refused by %v", err)
	}
}

// EVERY SETTING OF THE FLEET IS A NUMBER WITH A BOUND OR SAYS WHERE THE FILES ARE, which is all that a change of them is
// judged for: a new one of another kind needs its words first, or any value would do. And only a person says where the files
// are.
//
// Mutations: give the class to another setting that is a text; let Ask Crewlet name a bucket.
func TestEverySettingOfTheFleetIsJudged(t *testing.T) {
	t.Parallel()
	seen := map[string]bool{}
	for _, s := range Settings() {
		if s.Class != SettingFleet {
			continue
		}
		seen[s.Path] = true
		number := s.Type == SettingInteger || s.Type == SettingNumber
		if number == OfFiles(s.Path) || number && (s.Minimum == nil && s.Maximum == nil || s.Secret) {
			t.Errorf("%s is %s, from %v to %v", s.Path, s.Type, s.Minimum, s.Maximum)
		}
		if s.Person != OfFiles(s.Path) {
			t.Errorf("%s: only a person changes it is %v", s.Path, s.Person)
		}
	}
	if got, want := slices.Sorted(maps.Keys(seen)), slices.Sorted(slices.Values(fleetSettings)); !slices.Equal(got, want) {
		t.Errorf("the fleet has one value of %q, by the rules of %q", got, want)
	}
}

// WHOEVER IS ABOUT TO REMOVE A SECRET HEARS OF EACH SETTING OF THE FLEET THAT NAMES IT, of one that only a later build knows too.
//
// Mutation: name what this build goes by alone.
func TestWhatTheFleetsSettingsReadIsSaid(t *testing.T) {
	t.Parallel()
	const later = `{"store":{"objects":{"backend":"s3","s3":{"bucket":"files","region":"auto","vault":{"key":"${LATER}"}}}}}`
	for set, want := range map[string][]Reference{
		`{"store": {"objects": ` + aBucket + `}}`: {{Path: "store.objects.s3.access_key_id", Name: "KEY_ID"},
			{Path: "store.objects.s3.secret_access_key", Name: "KEY"}},
		later:                       {{Path: "store.objects.s3.vault.key", Name: "LATER"}},
		`{"stream":{"replicas":3}}`: nil,
	} {
		if got := fleetSettingsOf(t, set).References(); !slices.Equal(got, want) {
			t.Errorf("%s reads %+v, want %+v", set, got, want)
		}
	}
}

// WHAT SOMEBODY SET FOR THE FLEET STANDS IN THE PLACE OF WHAT A NODE GIVES, of those settings alone, and in its place among them
// where the node says nothing of one.
//
// Mutations: keep what the node gives beside it; leave out what the node says nothing of; put it at the end.
func TestWhatTheFleetHasSetIsInForceOnEveryNode(t *testing.T) {
	t.Parallel()
	own := []SettingInForce{{Path: "node.id", Value: "node-a", From: FromFile},
		{Path: "stream.replicas", Value: int64(1), From: FromFlag, By: "-replicas"},
		{Path: "stream.sync", Value: "always", From: FromDefault}}
	set, err := ReadFleetSettings([]byte(`{"stream": {"replicas": 3, "event_retention_hours": 24}, "later": 1}`))
	if err != nil {
		t.Fatal(err)
	}
	want := []SettingInForce{own[0], {Path: "stream.event_retention_hours", Value: int64(24), From: FromFleet},
		{Path: "stream.replicas", Value: int64(3), From: FromFleet}, own[2]}
	if got := set.InForce(own); !reflect.DeepEqual(got, want) {
		t.Errorf("in force is %+v, want %+v", got, want)
	}
	// A STORE OF THE FLEET'S TAKES THE PLACE OF THE NODE'S WHOLE, of whose bucket nothing is in force any more.
	own = []SettingInForce{{Path: "store.objects.backend", Value: "s3", From: FromFile},
		{Path: "store.objects.nats_max_bytes", Value: int64(1 << 30), From: FromFile},
		{Path: "store.objects.s3.bucket", Value: "files", From: FromFile}}
	want = []SettingInForce{{Path: "store.objects.backend", Value: "nats", From: FromFleet}, own[1]}
	if got := fleetSettingsOf(t, `{"store":{"objects":{"backend":"nats"}}}`).InForce(own); !reflect.DeepEqual(got, want) {
		t.Errorf("with the files on the broker for the whole fleet, in force is %+v, want %+v", got, want)
	}
	if got := (FleetSettings{}).InForce(own); !reflect.DeepEqual(got, own) {
		t.Errorf("with nothing set for the fleet, in force is %+v, want %+v", got, own)
	}
}
