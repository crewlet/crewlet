package jetstream

import (
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"
)

// A STREAM THAT DECLARES NO DUPLICATE WINDOW RUNS THE SERVER'S DEFAULT, AND
// THAT IS NO DIFFERENCE; A DECLARED WINDOW THE RUNNING ONE DIFFERS FROM STILL IS.
//
// Every engine stream declaring no window ran with nats-server's default and
// was reported as differing from 0 on every open, so the one report an
// operator acts on (an events stream older than its window) drowned among
// them.
//
// Mutation: compare the running window with the declared one as it stands,
// and every engine stream declaring none is reported.
func TestAnUndeclaredDuplicatesWindowIsTheServersDefaultAndADeclaredOneStillDiffers(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	q := openForTest(t, Config{})
	running := func(name string) jetstream.StreamConfig {
		t.Helper()
		live, err := q.js.Stream(ctx, name)
		if err != nil {
			t.Fatalf("read the stream %s: %v", name, err)
		}
		return live.CachedInfo().Config
	}

	undeclared := 0
	for _, spec := range engineStreams(0) {
		if spec.duplicates == 0 {
			undeclared++
		}
		want := provisionedConfig(spec, q.storage(), 1, time.Now())
		if d := capacityDifferences(want, running(spec.name)); len(d) != 0 {
			t.Errorf("%s, running as this node provisioned it, is reported as differing: %v", spec.name, d)
		}
	}
	if undeclared == 0 {
		t.Fatal("every engine stream declares a window, so nothing here declares none")
	}

	// THE SERVER HOLDS ITS DEFAULT TO THE STREAM'S AGE, and so does the
	// reading of an undeclared window. Its sizes are declared unlimited as the
	// server spells it (-1), so only the window is left to differ.
	young := jetstream.StreamConfig{Name: "CREWLET_YOUNG", Subjects: []string{"crewlet.young.>"},
		Storage: q.storage(), MaxAge: time.Minute, MaxBytes: -1, MaxMsgSize: -1}
	if _, err := q.js.CreateStream(ctx, young); err != nil {
		t.Fatalf("create a stream younger than the default window: %v", err)
	}
	if d := capacityDifferences(young, running(young.Name)); len(d) != 0 {
		t.Errorf("a stream declaring no window and kept a minute is reported as differing: %v", d)
	}

	config := provisionedConfig(specNamed(t, streamConfig), q.storage(), 1, time.Now())
	events := provisionedConfig(specNamed(t, streamEvents), q.storage(), 1, time.Now())
	for name, tc := range map[string]struct {
		want    jetstream.StreamConfig
		running string
	}{
		"a declared window over a stream running the default": {
			want: withDuplicates(config, events.Duplicates), running: streamConfig},
		"no window over a stream running a declared one": {
			want: withDuplicates(events, 0), running: streamEvents},
	} {
		d := capacityDifferences(tc.want, running(tc.running))
		if len(d) != 1 || !strings.HasPrefix(d[0], "duplicates: ") {
			t.Errorf("%s: the differences reported are %v, want the window's", name, d)
		}
	}
}

// specNamed is the engine stream called name.
func specNamed(t *testing.T, name string) streamSpec {
	t.Helper()
	for _, spec := range engineStreams(0) {
		if spec.name == name {
			return spec
		}
	}
	t.Fatalf("the engine defines no stream %s", name)
	return streamSpec{}
}

// withDuplicates is c declaring the window d.
func withDuplicates(c jetstream.StreamConfig, d time.Duration) jetstream.StreamConfig {
	c.Duplicates = d
	return c
}
