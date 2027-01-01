package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/backup"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/queue/jetstream"
)

// saidCopies is a broker that somebody else runs, by what it says of its copies.
type saidCopies struct {
	one   bool // it is in no cluster
	kept  jetstream.CopiesKept
	fails error
	asked int // for how many
}

func (*saidCopies) Where() string     { return "the external broker" }
func (s *saidCopies) OneServer() bool { return s.one }
func (s *saidCopies) KeepsCopies(_ context.Context, most int, _ time.Duration, _ func()) (jetstream.CopiesKept, error) {
	s.asked = most
	return s.kept, s.fails
}

// backupInCopies is the manifest of a backup whose one stream was kept in so many copies, or that has none.
func backupInCopies(copies int) backup.Manifest {
	if copies == 0 {
		return backup.Manifest{}
	}
	return backup.Manifest{Streams: []backup.StreamArtifact{{Name: "EVENTS", Config: fmt.Appendf(nil, `{"num_replicas":%d}`, copies), State: []byte("{}")}}}
}

// EACH STREAM IS RESTORED IN AS MANY COPIES AS THE NODE'S FILE SAYS, OR WHERE THAT SAYS NO MORE THAN ONE AS THE BACKUP HAD, as far as there are
// servers for them: a fleet that was set to three while it ran has files that say nothing, and would keep each stream once. A broker that
// somebody else runs is asked before anything is deleted there, and never by a dry run, whose questions change nothing. A FILE THAT ASKS FOR MORE THAN
// THE BROKER KEEPS IS REFUSED; a backup that had more isn't, as the rest comes once there are servers.
//
// Mutations: go by the file always; by the backup always; past the cluster's servers; refuse what the backup had; keep what the file says beside a
// broker with fewer servers; ask in a dry run; take what can't be asked for an answer.
func TestARestoreKeepsAsManyCopiesAsTheFileSaysOrTheBackupHad(t *testing.T) {
	t.Parallel()
	tooFew, broken := errors.New("no suitable peers for placement"), errors.New("no route")
	keeps := func(copies int) *saidCopies {
		s := &saidCopies{kept: jetstream.CopiesKept{Copies: copies}}
		if copies < 3 {
			s.kept.More = tooFew
		}
		return s
	}
	alone := func() *saidCopies {
		return &saidCopies{one: true, kept: jetstream.CopiesKept{Copies: 1, More: errors.New("not clustered"), Alone: true}}
	}
	for name, tc := range map[string]struct {
		file, had int
		others    int         // servers of this node's own cluster
		external  *saidCopies // nil for a broker of this node's own
		dry       bool

		want, kept, asked int
		alone             bool
		says              string // or the refusal says
		refused           error
	}{
		"one server": {file: 1, had: 3, want: 1, kept: 1, alone: true, says: "kept in 1 copy, since the broker is one server: the backup had 3"},
		"a cluster, by its files": {file: 3, had: 1, others: 2, want: 3, kept: 3,
			says: "kept in 3 copies, as stream.replicas in this node's file says: the backup had 1"},
		"a cluster whose files say nothing": {file: 1, had: 3, others: 2, want: 3, kept: 3},
		"a cluster of fewer servers":        {file: 1, had: 5, others: 2, want: 3, kept: 3, says: "kept in 3 copies, one on each server of the cluster: the backup had 5"},
		"a cluster for what was one server": {file: 1, had: 1, others: 2, want: 1, kept: 1},

		"an external cluster": {file: 1, had: 3, external: keeps(3), want: 3, kept: 3, asked: 3},
		"an external cluster, by the file": {file: 3, had: 1, external: keeps(3), want: 3, kept: 3, asked: 3,
			says: "kept in 3 copies, as stream.replicas in this node's file says: the backup had 1"},
		"an external cluster with fewer servers": {file: 1, had: 3, external: keeps(2), want: 3, kept: 2, asked: 3,
			says: "kept in 2 copies for now, since the broker takes none in the 3 that the backup had (no suitable peers for placement)"},
		"an external cluster with fewer servers than the file says": {file: 3, had: 1, external: keeps(2), asked: 3,
			refused: ErrRestoreTarget, says: "or set it to 2: no suitable peers for placement"},
		"one external server":                                {file: 1, had: 3, external: alone(), want: 1, kept: 1, asked: 3, alone: true, says: "since the broker is one server"},
		"one external server, and a file that asks for more": {file: 3, had: 3, external: alone(), asked: 3, refused: ErrRestoreTarget, says: "Set it to 1"},
		"one external server for one copy":                   {file: 1, had: 1, external: alone(), want: 1, kept: 1, alone: true},
		"an external broker that can't be asked":             {file: 1, had: 3, external: &saidCopies{fails: broken}, asked: 3, refused: broken},
		"a backup without streams":                           {file: 3, external: keeps(2), want: 3, kept: 3},

		"a dry run":                        {file: 1, had: 3, external: keeps(2), dry: true, want: 3, kept: 3, says: "not checked: whether the external broker keeps each stream in 3 copies"},
		"a dry run on one external server": {file: 3, had: 3, external: alone(), dry: true, refused: ErrRestoreTarget, says: "Set it to 1"},
	} {
		b := testBootstrap(t)
		b.Stream.Replicas = tc.file
		if tc.others > 0 {
			b.Stream.Cluster = config.StreamCluster{Name: "acme", Port: 6222, Peers: []string{"nats://node-1.example:6222", "nats://node-2.example:6222"}[:tc.others]}
		}
		if tc.external != nil {
			b.Stream.URL = "nats://broker.example:4222"
		}
		var said []string
		progress := backup.Progress(func(line string) { said = append(said, line) })
		got, err := copiesFor(&b, backupInCopies(tc.had))
		if err == nil && tc.external != nil {
			got, err = got.on(t.Context(), tc.external, tc.dry, progress)
		}
		if asked := tc.external; asked != nil && asked.asked != tc.asked {
			t.Errorf("%s: the broker was asked for %d copies, want %d", name, asked.asked, tc.asked)
		}
		if tc.refused != nil {
			if !errors.Is(err, tc.refused) || !strings.Contains(err.Error(), tc.says) || errors.Is(tc.refused, broken) && errors.Is(err, ErrRestoreTarget) {
				t.Errorf("%s: %v, want it refused with %v and %q", name, err, tc.refused, tc.says)
			}
			continue
		}
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if got.want != tc.want || got.kept != tc.kept || got.alone != tc.alone || got.over(&b).Stream.Replicas != tc.kept {
			t.Errorf("%s: %+v, and its streams are made with %d, want %d and %d now, alone %t", name, got, got.over(&b).Stream.Replicas,
				tc.want, tc.kept, tc.alone)
		}
		got.says(progress)
		if all := strings.Join(said, "\n"); (all == "") != (tc.says == "") || !strings.Contains(all, tc.says) {
			t.Errorf("%s: it says %q, want %q", name, all, tc.says)
		}
	}
}

// WHAT THE FLEET WAS SET TO STANDS AFTER A RESTORE, whichever number its streams have by then. Not beside a file that says another, nor on one server,
// which would be waited for with an alarm for good. WHERE NOBODY EVER SET IT AND THE FILE SAYS LESS, it is set, or a stream that a node makes later
// would be kept once beside the others. Every other setting stays.
//
// Mutations: take every number out that isn't the restored one; leave it on one server; never set it; set it where the file says it.
func TestWhatTheFleetIsSetToStandsBesideTheRestoredCopies(t *testing.T) {
	t.Parallel()
	ctx, boot := t.Context(), testBootstrap(t)
	target := externalTarget(t, boot)
	broker, err := openRestoreBroker(ctx, target, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(broker.Close)
	fleet, err := openRestoredFleet(ctx, target, broker)
	if err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		c                      restoredCopies
		was, untold, told, now int
	}{
		"as its streams are":                           {c: restoredCopies{file: 1, want: 3, kept: 3}, was: 3, now: 3},
		"on their way to more":                         {c: restoredCopies{file: 1, want: 3, kept: 3}, was: 5, now: 5},
		"to more than there are servers for now":       {c: restoredCopies{file: 1, want: 3, kept: 2}, was: 3, now: 3},
		"to three, on a cluster, of what was one copy": {c: restoredCopies{file: 1, want: 1, kept: 1}, was: 3, now: 3},
		"to what the file says":                        {c: restoredCopies{file: 3, want: 3, kept: 3}, was: 3, now: 3},
		"to less than the file says":                   {c: restoredCopies{file: 3, want: 3, kept: 3}, was: 1, untold: 1},
		"to more than the file says":                   {c: restoredCopies{file: 3, want: 3, kept: 3}, was: 5, untold: 5},
		"to three, on one server":                      {c: restoredCopies{file: 1, want: 1, kept: 1, alone: true}, was: 3, untold: 3},
		"never, and the file says less":                {c: restoredCopies{file: 1, want: 3, kept: 3}, told: 3, now: 3},
		"never, and there are too few servers now":     {c: restoredCopies{file: 1, want: 3, kept: 2}, told: 3, now: 3},
		"never, and the file says it":                  {c: restoredCopies{file: 3, want: 3, kept: 3}},
		"never, and there is one copy":                 {c: restoredCopies{file: 1, want: 1, kept: 1}},
	} {
		set, _, err := fleet.FleetSettings(ctx)
		if err != nil {
			t.Fatal(err)
		}
		set.Settings = json.RawMessage(`{"stream":{"event_retention_hours":24}}`)
		if tc.was > 0 {
			set.Settings = fmt.Appendf(nil, `{"stream":{"event_retention_hours":24,"replicas":%d}}`, tc.was)
		}
		set.By, set.ByKind, set.At = "ada", iam.ActorHuman, time.Now().UTC()
		if _, ok, err := fleet.SetFleetSettings(ctx, set); err != nil || !ok {
			t.Fatalf("SetFleetSettings = (%v, %v)", ok, err)
		}
		untold, told, err := tc.c.settle(ctx, target, broker)
		if err != nil || untold != tc.untold || told != tc.told {
			t.Errorf("%s: it took out %d and set %d (%v), want %d and %d", name, untold, told, err, tc.untold, tc.told)
		}
		if set, _, err = fleet.FleetSettings(ctx); err != nil {
			t.Fatal(err)
		}
		given, err := config.ReadFleetSettings(set.Settings)
		if err != nil {
			t.Fatal(err)
		}
		is, err := given.Over(&config.Bootstrap{})
		if err != nil || is.Stream.Replicas != tc.now || is.Stream.EventRetentionHours != 24 {
			t.Errorf("%s: the fleet is set to %d copies and %v hours (%v), want %d and 24", name, is.Stream.Replicas, is.Stream.EventRetentionHours, err, tc.now)
		}
	}
}
