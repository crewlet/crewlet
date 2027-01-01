package engine

import (
	"context"
	"fmt"
	"time"

	"github.com/crewlet/crewlet/internal/backup"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/jsprovision"
	"github.com/crewlet/crewlet/internal/queue/jetstream"
	"github.com/crewlet/crewlet/internal/words"
)

// restoredCopies is in how many copies a restore keeps each stream.
//
// AS MANY AS THE NODE'S FILE SAYS, WHERE THAT IS MORE THAN ONE. A file says one that says nothing, and so do those of a fleet that was given its
// copies while it ran (`crewlet fleet set stream.replicas=3`). So one is taken for no wish: it is as many as the backup had then, as far as the
// broker has the servers. Where somebody wanted fewer, a command gives them up later. What a server takes with it that had the only copy is gone.
type restoredCopies struct {
	had  int // of the backup's streams, 0 where it has none
	file int // stream.replicas of the node's file
	want int // which the restored company is to have
	kept int // which the broker keeps now, want at most

	alone bool  // whether the broker is one server in no cluster, which never keeps two
	more  error // what it said to more than kept
}

// copiesFor is that of a restore of m onto b, as far as it is known without asking a broker.
func copiesFor(b *config.Bootstrap, m backup.Manifest) (restoredCopies, error) {
	had, err := m.StreamsCopies()
	if err != nil {
		return restoredCopies{}, err
	}
	c := restoredCopies{had: had, file: max(b.Stream.Replicas, 1)}
	switch {
	case c.file > 1 || had == 0:
		c.want = c.file
	case b.Stream.URL != "":
		c.want = had
	case ontoCluster(b):
		c.want = min(had, b.Stream.Cluster.OtherMembers()+1)
	default:
		c.want, c.alone = 1, true
	}
	c.kept = c.want
	return c, nil
}

// copiesBroker is what a restore asks of a broker that somebody else runs.
type copiesBroker interface {
	Where() string
	OneServer() bool
	KeepsCopies(ctx context.Context, most int, wait time.Duration, waiting func()) (jetstream.CopiesKept, error)
}

// on is c on broker, which somebody else runs, and refuses a file that asks for more copies than that one keeps, before anything there is
// deleted for them. A DRY RUN KNOWS ONE SERVER FROM A CLUSTER, and no more: the rest is found out by making a stream.
func (c restoredCopies) on(ctx context.Context, broker copiesBroker, dryRun bool, progress backup.Progress) (restoredCopies, error) {
	kept := jetstream.CopiesKept{Copies: c.want}
	switch {
	case c.had == 0:
		return c, nil
	case dryRun || c.want == 1:
		if kept.Alone = broker.OneServer(); kept.Alone {
			kept.Copies = 1
		} else if c.want > 1 {
			progress.Say("not checked: whether %s keeps each stream in %d copies. A restore finds out before it changes anything there",
				broker.Where(), c.want)
		}
	default:
		wait := jsprovision.Clustered(true).Budget()
		var err error
		if kept, err = broker.KeepsCopies(ctx, c.want, wait, func() {
			progress.Say("waiting until %s has the servers for %d copies of a stream, for %s at most", broker.Where(), c.want, wait)
		}); err != nil {
			return c, fmt.Errorf("engine: ask %s in how many copies it keeps a stream: %w", broker.Where(), err)
		}
	}
	switch {
	case kept.Copies == c.want:
	case c.file > 1 && kept.Alone:
		return c, fmt.Errorf("%w: stream.replicas is %d in this node's file, and %s is one server, which keeps one copy of a stream. "+
			"Set it to 1", ErrRestoreTarget, c.file, broker.Where())
	case c.file > 1:
		return c, fmt.Errorf("%w: stream.replicas is %d in this node's file, and %s keeps a stream in %s now. Have more of its servers run, "+
			"or set it to %d: %w", ErrRestoreTarget, c.file, broker.Where(), words.Count(kept.Copies, "copy", "copies"), kept.Copies, kept.More)
	case kept.Alone:
		c.want = 1
	}
	c.kept, c.alone, c.more = kept.Copies, kept.Alone, kept.More
	return c, nil
}

// over is b, which makes each stream in as many copies: a bucket that the restore makes itself is one too.
func (c restoredCopies) over(b *config.Bootstrap) *config.Bootstrap {
	if b.Stream.Replicas == c.kept {
		return b
	}
	out := *b
	out.Stream.Replicas = c.kept
	return &out
}

// says tells of a number that isn't the backup's, and why.
func (c restoredCopies) says(progress backup.Progress) {
	keeps := "each stream is to be kept in " + words.Count(c.kept, "copy", "copies")
	switch {
	case c.kept == c.had || c.had == 0:
	case c.file > 1:
		progress.Say("%s, as stream.replicas in this node's file says: the backup had %d", keeps, c.had)
	case c.alone:
		progress.Say("%s, since the broker is one server: the backup had %d", keeps, c.had)
	case c.kept < c.want:
		progress.Say("%s for now, since the broker takes none in the %d that the backup had (%v). A node there makes the others once it does. "+
			"Where it is to stay so, say `crewlet fleet set stream.replicas=%d` then", keeps, c.had, c.more, c.kept)
	default:
		progress.Say("%s, one on each server of the cluster: the backup had %d", keeps, c.had)
	}
}

// settle has the restored settings of the whole fleet, by which its nodes go before their own files, stand beside c. It answers the number of
// copies that it took out of them, and the one that it set there, 0 for neither.
//
// WHAT THE FLEET WAS SET TO STANDS, whichever number its streams have by then: they may have been on their way there. NOT BESIDE A FILE THAT SAYS
// ANOTHER, which is somebody's newer word, nor on one server, which would be asked for more for good. Where nobody ever set it, a stream that a
// node makes later has as many copies as its file says, so the fleet is set to what the others have.
func (c restoredCopies) settle(ctx context.Context, b *config.Bootstrap, broker *jetstream.Coordination) (untold, told int, err error) {
	fleet, err := openRestoredFleet(ctx, b, broker)
	if err != nil {
		return 0, 0, err
	}
	set, _, err := fleet.FleetSettings(ctx)
	if err != nil {
		return 0, 0, fmt.Errorf("engine: read the restored settings of the whole fleet: %w", err)
	}
	given, err := config.ReadFleetSettings(set.Settings)
	if err != nil {
		return 0, 0, err
	}
	over, err := given.Over(&config.Bootstrap{})
	if err != nil {
		return 0, 0, err
	}
	was, stated := over.Stream.Replicas, c.file > 1 || c.alone
	var to any
	switch {
	case stated && was != 0 && was != c.want:
		untold = was
	case !stated && was == 0 && c.want > 1:
		told, to = c.want, c.want
	default:
		return 0, 0, nil
	}
	if err = changeSettings(ctx, fleet, set, given, map[string]any{"stream": map[string]any{"replicas": to}}); err != nil {
		return 0, 0, fmt.Errorf("engine: change the number of copies in the restored settings of the whole fleet: %w", err)
	}
	return untold, told, nil
}
