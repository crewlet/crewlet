package engine

import (
	"context"
	"errors"
	"fmt"
	"time"

	natsjs "github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/backup"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/emaildomain"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/jsprovision"
	"github.com/crewlet/crewlet/internal/queue/jetstream"
	"github.com/crewlet/crewlet/internal/store"
)

// restoreStopsAs is whom a restore's stop of email names.
const restoreStopsAs = "crewlet restore"

// restoredEmailReason is why a restore of a backup taken then stops email, and what to do.
func restoredEmailReason(taken time.Time) string {
	return "The company was restored from a backup of " + taken.UTC().Format("2 January 2006, 15:04 UTC") +
		". What was on its way then may have arrived long ago and would go out once more. Whoever waited for an answer " +
		"then would be told that there is none, also if they got one since. What came in since is missing, and what " +
		"was erased since is back. Look with `crewlet email list` first. `crewlet email resume` then lifts the stop."
}

// stopRestoredEmail stops the company's email where the restored book holds any, and answers
// whether it did. THE BOOK IS AS OLD AS THE BACKUP, and what an email has done outside the
// company nobody takes back: sent again, it reaches people who have it. So a person looks first,
// whatever the settings say. A stop that was restored with the rest stands as it is.
func stopRestoredEmail(ctx context.Context, b *config.Bootstrap, broker *jetstream.Coordination, m backup.Manifest) (bool, error) {
	holds, err := emailRestored(ctx, b, broker, m)
	if err != nil || !holds {
		return false, err
	}
	fleet, err := openRestoredFleet(ctx, b, broker)
	if err != nil {
		return false, err
	}
	if _, _, err = fleet.CreateEmailStop(ctx, coord.EmailStop{By: restoreStopsAs, ByKind: iam.ActorSystem,
		Reason: restoredEmailReason(m.TakenAt), At: time.Now().UTC()}); err != nil {
		return false, fmt.Errorf("engine: stop the restored company's email: %w", err)
	}
	return true, nil
}

// emailRestored is whether the restored book holds anything: in the rows that were put into
// place, or in a record on the log behind them, which the node applies once it runs.
func emailRestored(ctx context.Context, b *config.Bootstrap, broker *jetstream.Coordination, m backup.Manifest) (bool, error) {
	db, err := store.OpenForeign(ctx, storePaths(b)[1])
	if err != nil {
		return false, fmt.Errorf("engine: open the restored emails: %w", err)
	}
	held, err := emaildomain.HeldIn(ctx, db)
	if err = errors.Join(err, db.Close()); err != nil || held {
		return held, err
	}
	stream, book := emaildomain.Domain{}.Stream().Name, emaildomain.BookSubject().Wire()
	if _, placed := m.Domains[stream]; !placed {
		return false, nil // of a Crewlet that had no emails
	}
	info, err := jsprovision.ReadWith(ctx, jsprovision.Clustered(clusteredStream(b)).Timing(),
		func(ctx context.Context) (*natsjs.StreamInfo, error) {
			log, err := broker.JetStream().Stream(ctx, stream)
			if err != nil {
				return nil, err
			}
			return log.Info(ctx, natsjs.WithSubjectFilter(book))
		}, nil)
	if err != nil {
		return false, fmt.Errorf("engine: read the restored log of emails: %w", err)
	}
	return info.State.Subjects[book] > 0, nil
}
