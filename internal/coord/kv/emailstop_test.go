package kv

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/iam"
)

// A STOP THIS BUILD CAN'T READ IS A STOP, to whoever reads the record and to every watch, since
// a later build may write one in another shape and has stopped email with it: read as a
// store that doesn't answer, it would leave email on wherever the older build runs. It takes
// no second stop, and whoever read it can lift it.
//
// Mutation: raise a record that doesn't decode, or leave out of it what did.
func TestAStopNobodyCanReadStopsEmail(t *testing.T) {
	t.Parallel()
	nc := embeddedNATS(t)
	for name, tc := range map[string]struct {
		value string
		by    string
	}{
		"a reason of another shape": {`{"by":"jane.doe","by_kind":"operator","reason":{"text":"the bill"},` +
			`"at":"2026-12-27T09:00:00Z"}`, "jane.doe"},
		"garbled": {`{not json`, ""},
		"empty":   {``, ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			store := openFleetForTest(t, nc, fmt.Sprintf("f%d", bucketSeq.Add(1)))
			heard, err := store.WatchEmailStop(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if u := <-heard; !u.Current || u.Stop != nil {
				t.Fatalf("an empty store's first answer = %+v, want the marker alone", u)
			}
			version, err := store.positions.Put(ctx, coord.EmailStopKey(), []byte(tc.value))
			if err != nil {
				t.Fatalf("plant the stop: %v", err)
			}
			later, err := store.WatchEmailStop(ctx)
			if err != nil {
				t.Fatalf("a watch opened while it stands: %v", err)
			}
			for when, updates := range map[string]<-chan coord.EmailStopUpdate{"before": heard, "after": later} {
				if u, open := <-updates; !open || u.Stop == nil || u.Stop.By != tc.by || u.Stop.Version != version {
					t.Errorf("a watch opened %s it was written heard %+v (open: %t), want the stop at version %d", when, u.Stop, open, version)
				}
			}
			if stop, found, err := store.EmailStop(ctx); err != nil || !found || stop.By != tc.by || stop.Version != version {
				t.Errorf("EmailStop = (%+v, %t, %v), want the stop as far as it reads", stop, found, err)
			}
			if _, stopped, err := store.CreateEmailStop(ctx, coord.EmailStop{By: "omar.ali", ByKind: iam.ActorOperator,
				Reason: "a customer complained", At: time.Now()}); err != nil || stopped {
				t.Errorf("a second stop = (%t, %v), want the first left as it stands", stopped, err)
			}
			if lifted, err := store.DeleteEmailStop(ctx, version); err != nil || !lifted {
				t.Errorf("lifting it = (%t, %v), want it lifted", lifted, err)
			}
			if u, open := <-heard; !open || u.Stop != nil {
				t.Errorf("after the lift the first watch heard %+v (open: %t), want that none stands", u.Stop, open)
			}
		})
	}
}

// THE STOP THAT A RESTORE BY HAND SETS IS ONE EVERY NODE READS, with who set it and why. The
// guide gives it as a command, and nobody tries that before the day it is needed.
//
// Mutation: change the record's key or one of its fields, and not the guide.
func TestTheStopOfARestoreByHandIsRead(t *testing.T) {
	t.Parallel()
	ctx, store := t.Context(), openFleetForTest(t, embeddedNATS(t), fmt.Sprintf("f%d", bucketSeq.Add(1)))
	guide, err := os.ReadFile(filepath.Join("..", "..", "..", "docs", "guides", "backup.md"))
	if err != nil {
		t.Fatal(err)
	}
	command := regexp.MustCompile(`nats kv put crewlet` + positionsSuffix + ` (\S+) "((?s:\\.|[^"\\])*)"`).FindStringSubmatch(string(guide))
	if command == nil || command[1] != coord.EmailStopKey() {
		t.Fatalf("docs/guides/backup.md puts no stop at %s: %q", coord.EmailStopKey(), command)
	}
	now := time.Now().UTC().Format("2006-01-02T15:04:05Z")
	value := strings.NewReplacer(`\"`, `"`, `$(date -u +%FT%TZ)`, now).Replace(command[2]) // as a shell hands it over
	if _, err := store.positions.Put(ctx, command[1], []byte(value)); err != nil {
		t.Fatal(err)
	}
	stop, found, err := store.EmailStop(ctx)
	if err != nil || !found || stop.ByKind != iam.ActorSystem || stop.At.Format(time.RFC3339) != now {
		t.Fatalf("the command's stop reads as %+v, %v, %v", stop, found, err)
	}
	if err := stop.Validate(); err != nil {
		t.Errorf("the command's stop lacks something: %v", err)
	}
}
