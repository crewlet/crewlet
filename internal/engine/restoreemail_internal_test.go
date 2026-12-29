package engine

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	natsjs "github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/backup"
	"github.com/crewlet/crewlet/internal/configplane"
	"github.com/crewlet/crewlet/internal/coord"
	coordmem "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/email"
	"github.com/crewlet/crewlet/internal/emaildomain"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/store"
)

// A RESTORED COMPANY SENDS NOTHING UNASKED. Its book is as old as the backup: an answer that
// arrived long ago is on its way again there, and an email that somebody had erased is back. So
// its email is stopped, whatever its settings say, until a person has looked, who is told why
// and what to do. That is so where the email stands on the log alone, which the node applies
// once it runs, and where the backup holds a person's stop: lifted as that one, it would say
// nothing of the restore. A company that never had an email is not told to lift anything, and one
// from before agents had any restores as every other does. What the restore took is answered with
// it, so a node that comes back with newer rows stops email for it no second time.
//
// Mutation: leave out the stop, leave the one that stood, look into the rows alone, stop every
// company, look for the log or the table of emails without asking whether there is one, or leave out
// what is answered.
func TestARestoredCompanySendsNothingUnasked(t *testing.T) {
	t.Parallel()
	ctx, e, company := t.Context(), mixedNode(t), directoryConfig(t)
	company.Email.Domain = "agents.example.com"
	if status, stages, err := e.Apply(ctx, company, time.Now()); err != nil || status != configplane.StatusOK {
		t.Fatalf("Apply = (%s, %v, %v), want ok", status, stages, err)
	}
	none, _ := backUp(t, e)
	in := emailToSWE(t, 1)
	in.To[0].Agent = "ceo"
	if s, err := takeEmail(t, emailBook(t, e), in); err != nil || s.State != email.StateAccepted {
		t.Fatalf("the premise: an email stands %+v, %v", s, err)
	}
	some, _ := backUp(t, e)
	onLog := copiedApart(t, none, some, func(stream string) bool { return stream == emaildomain.Domain{}.Stream().Name })
	if _, stopped, err := e.backends.Fleet.CreateEmailStop(ctx, omarsStop); err != nil || !stopped {
		t.Fatalf("stop email: %v, %v", stopped, err)
	}
	stopped, _ := backUp(t, e)
	boot := *e.boot
	e.Stop(context.Background())

	for name, c := range map[string]struct {
		from  string
		stops bool
	}{
		"a company with an email":              {some, true},
		"one whose email is on the log":        {onLog, true},
		"one whose email was stopped":          {stopped, true},
		"a company that never had email":       {none, false},
		"one from before agents had any email": {beforeEmail(t, none), false},
	} {
		t.Run(name, func(t *testing.T) {
			ctx, target := t.Context(), restoreTarget(t, boot)
			m, err := backup.ReadManifest(c.from)
			if err != nil {
				t.Fatal(err)
			}
			report, err := Restore(ctx, target, RestoreOptions{From: c.from})
			if err != nil {
				t.Fatalf("restore: %v", err)
			}
			restored, err := New(ctx, Options{Bootstrap: target, Company: directoryConfig(t)})
			if err != nil {
				t.Fatalf("boot the restored node: %v", err)
			}
			defer restored.Stop(context.WithoutCancel(ctx))
			waitUntil(t, 10*time.Second, "the node to read whether email is stopped", func() bool {
				_, known := restored.emailStopped()
				return known
			})
			stop, _ := restored.emailStopped()
			if (stop != nil) != c.stops || report.EmailStopped != c.stops {
				t.Fatalf("its email stands stopped by %+v, and the restore says %v; want %v", stop, report.EmailStopped, c.stops)
			}
			if stop != nil && (stop.By != restoreStopsAs || stop.ByKind != iam.ActorSystem ||
				!strings.Contains(stop.Reason, m.TakenAt.UTC().Format("2 January 2006")) ||
				!strings.Contains(stop.Reason, "hear there is none") ||
				strings.Contains(stop.Reason, omarsStop.By) != (c.from == stopped)) {
				t.Errorf("whoever asks is told: %+v", stop)
			}
			told, err := restored.backends.Fleet.EmailLosses(ctx)
			for at, want := range map[time.Time]bool{m.TakenAt: false, m.TakenAt.Add(time.Millisecond): c.stops, time.Now(): false} {
				if answered, stopped := told.Answered(at); err != nil || answered != want || stopped != want {
					t.Errorf("of what was lost at %s, with a backup of %s, it is written down that %+v is answered, %v", at, m.TakenAt, told, err)
				}
			}
		})
	}
}

// A RESTORE'S LOSS ENDS NOW BY THE BROKER'S CLOCK, whatever this machine's says: each record is stored by that one, and
// where the machine is ahead, what is lost between the two would pass for answered.
//
// Mutation: end it by the machine's.
func TestARestoresLossEndsByTheBrokersClock(t *testing.T) {
	t.Parallel()
	taken := time.Date(2026, time.December, 20, 9, 0, 0, 0, time.UTC)
	brokers := taken.Add(time.Hour)
	told := (coord.EmailLosses{}).With(restoresLoss(taken, &natsjs.StreamInfo{TimeStamp: brokers}))
	for at, want := range map[time.Time]bool{taken: false, brokers: true, brokers.Add(time.Second): false} {
		if answered, stopped := told.Answered(at); answered != want || stopped != want {
			t.Errorf("the loss of what was stored at %s passes for answered: %t, stopped: %t; want %t", at, answered, stopped, want)
		}
	}
}

// omarsStop is a person's stop of email.
var omarsStop = coord.EmailStop{By: "omar.ali", ByKind: iam.ActorHuman, Reason: "a customer complained",
	At: time.Date(2026, time.December, 20, 9, 0, 0, 0, time.UTC)}

// beforeEmail is the backup at dir as a Crewlet took it whose agents had no email: it names no log
// of emails, and its copy of the rows has no table for one.
func beforeEmail(t *testing.T, dir string) string {
	t.Helper()
	out, log := copyBackup(t, dir), emaildomain.Domain{}.Stream().Name
	m, err := backup.ReadManifest(out)
	if err != nil {
		t.Fatal(err)
	}
	at := slices.IndexFunc(m.Stores, func(s backup.StoreArtifact) bool { return s.Estate == store.EstateReplicated })
	copied := filepath.Join(out, m.Stores[at].File)
	db, err := store.OpenForeign(t.Context(), copied)
	if err != nil {
		t.Fatal(err)
	}
	do := func(statement string, args ...any) {
		t.Helper()
		if _, err := db.ExecContext(t.Context(), statement, args...); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	do("PRAGMA query_only = 0")
	rows, err := db.QueryContext(t.Context(), `SELECT name FROM sqlite_schema WHERE type = 'table' AND name LIKE 'email\_%' ESCAPE '\'`)
	if err != nil {
		t.Fatal(err)
	}
	var tables []string
	for rows.Next() {
		var table string
		if err := rows.Scan(&table); err != nil {
			t.Fatal(err)
		}
		tables = append(tables, table)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil || !slices.Contains(tables, emaildomain.ObjectReferences.Table) {
		t.Fatalf("the premise: the copy holds the tables %q, %v", tables, err)
	}
	for _, table := range tables {
		do("DROP TABLE " + table)
	}
	var migrations []string
	for _, name := range m.Stores[at].Migrations {
		body, err := os.ReadFile(filepath.Join("..", "store", "schema", "replicated", name))
		if err != nil {
			t.Fatal(err)
		}
		if slices.ContainsFunc(tables, func(table string) bool { return strings.Contains(string(body), table) }) {
			do("DELETE FROM schema_migrations WHERE version = ?", name)
		} else {
			migrations = append(migrations, name)
		}
	}
	do("PRAGMA wal_checkpoint(TRUNCATE)")
	if err := errors.Join(db.Close(), os.Remove(copied+"-wal")); err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	body, err := os.ReadFile(copied)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(body)
	editManifest(t, out, func(m map[string]any) {
		s := m["stores"].([]any)[at].(map[string]any)
		s["bytes"], s["sha256"], s["migrations"] = len(body), hex.EncodeToString(sum[:]), migrations
		delete(m["domains"].(map[string]any), log)
		m["streams"] = slices.DeleteFunc(m["streams"].([]any), func(s any) bool { return s.(map[string]any)["name"] == log })
	})
	return out
}

// A RESTORE'S STOP TAKES THE PLACE OF ANY OTHER, and names the person whose it was: whoever lifts
// it hears of the restore, and whom to ask besides. What that person wrote is their own, and a
// restore's reason goes into the log. It has room for the longest name.
//
// Mutation: leave a stop that stands, write its reason into the new one, or have the new one name a
// restore before it.
func TestARestoresStopTakesThePlaceOfAnother(t *testing.T) {
	t.Parallel()
	taken := time.Date(2026, time.December, 27, 15, 4, 0, 0, time.UTC)
	longest, system := omarsStop, omarsStop
	longest.By = strings.Repeat("o", coord.MaxActorBytes)
	system.By, system.ByKind = restoreStopsAs, iam.ActorSystem
	for name, c := range map[string]struct {
		stood coord.EmailStop
		names string // in the reason
	}{
		"none":               {},
		"a person's":         {omarsStop, "omar.ali"},
		"the longest name":   {longest, longest.By},
		"a restore's before": {system, ""},
	} {
		fleet := coordmem.NewFleet()
		if c.stood.By != "" {
			if _, made, err := fleet.CreateEmailStop(t.Context(), c.stood); err != nil || !made {
				t.Fatalf("%s: %v, %v", name, made, err)
			}
		}
		if _, err := stopEmailAnew(t.Context(), fleet, restoresStop(taken)); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		stop, _, err := fleet.EmailStop(t.Context())
		if err != nil || stop.By != restoreStopsAs || stop.ByKind != iam.ActorSystem ||
			!strings.Contains(stop.Reason, "27 December 2026, 15:04 UTC") || !strings.Contains(stop.Reason, "`crewlet email resume`") {
			t.Errorf("%s: whoever asks is told %+v, %v", name, stop, err)
		}
		if asks := "Ask " + c.names + " too, who had stopped it on 20 December 2026."; strings.Contains(stop.Reason, asks) != (c.names != "") ||
			strings.Contains(stop.Reason, "Ask") != (c.names != "") || strings.Contains(stop.Reason, omarsStop.Reason) {
			t.Errorf("%s: whoever asks is told: %s", name, stop.Reason)
		}
	}
}

// THE LOG SAYS WHY A RESTORE STOPPED EMAIL, AND NOT WHY A PERSON DID. After a restore every server
// writes down what to look at before the stop is lifted. A person's reason may be about somebody, and
// is for whoever asks for it.
//
// Mutation: leave the engine's own reason out in Engine.adoptEmailStop, or write anybody's.
func TestTheLogSaysWhyARestoreStoppedEmail(t *testing.T) {
	logs := captureLogs(t)
	restored := coord.EmailStop{By: restoreStopsAs, ByKind: iam.ActorSystem, Reason: "Look at them first.", At: time.Now(), Version: 1}
	persons := omarsStop
	persons.Version = 2
	e := &Engine{}
	for _, stop := range []*coord.EmailStop{&restored, &persons} {
		e.adoptEmailStop(t.Context(), stop)
	}
	var said []map[string]any
	for _, line := range logs.records(t) {
		if line["msg"] == "email_stopped" {
			said = append(said, line)
		}
	}
	if len(said) != 2 || said[0]["by"] != restoreStopsAs || said[1]["by"] != omarsStop.By {
		t.Fatalf("of two stops the log says %v", said)
	}
	if why, _ := said[0]["detail"].(string); !strings.Contains(why, restored.Reason) {
		t.Errorf("of a restore's stop the log says %q", why)
	}
	if line := fmt.Sprint(said[1]); strings.Contains(line, omarsStop.Reason) {
		t.Errorf("of a person's stop the log says %q", line)
	}
}
