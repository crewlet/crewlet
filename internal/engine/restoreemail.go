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

// restoredEmailReason is why a restore of a backup taken then stops email, and what to do. Where a
// person's stop had stood, they have to agree too: they are named, and their words are not, since
// the engine's own reasons go into the log.
func restoredEmailReason(taken time.Time, stood coord.EmailStop) string {
	return "The company was restored from a backup of " + taken.UTC().Format("2 January 2006, 15:04 UTC") +
		". What went out since would go out again, and whoever got an answer would hear there is none. " +
		"What came in since is missing, what was erased is back. Look with `crewlet email list` first. " + thenResume(stood)
}

// restoresStop is the stop of a restore of a backup taken then, over whatever stands ([stopEmailAnew]).
func restoresStop(taken time.Time) func(coord.EmailStop) coord.EmailStop {
	return func(stood coord.EmailStop) coord.EmailStop {
		return coord.EmailStop{By: restoreStopsAs, ByKind: iam.ActorSystem, Reason: restoredEmailReason(taken, stood)}
	}
}

// thenResume is how whoever looked lifts the engine's own stop, and whom they ask first where a person's had stood.
func thenResume(stood coord.EmailStop) string {
	then := "`crewlet email resume` lifts the stop."
	if stood.By != "" && stood.ByKind != iam.ActorSystem {
		return "Ask " + stood.By + " too, who had stopped it on " + stood.At.UTC().Format("2 January 2006") + ". " + then
	}
	return then
}

// stopRestoredEmail stops the company's email where the restored book holds any, and answers
// whether it did. THE BOOK IS AS OLD AS THE BACKUP, and what an email has done outside the
// company nobody takes back: sent again, it reaches people who have it. So a person looks first,
// whatever the settings say.
//
// A STOP THAT STANDS GIVES WAY TO THE RESTORE'S. Whoever lifts it, since its own reason is gone,
// would be told nothing of the restore.
func stopRestoredEmail(ctx context.Context, b *config.Bootstrap, broker *jetstream.Coordination, m backup.Manifest) (bool, error) {
	holds, err := emailRestored(ctx, b, broker, m)
	if err != nil || !holds {
		return false, err
	}
	fleet, err := openRestoredFleet(ctx, b, broker)
	if err != nil {
		return false, err
	}
	if _, err = stopEmailAnew(ctx, fleet, restoresStop(m.TakenAt)); err != nil {
		return false, fmt.Errorf("engine: stop the restored company's email: %w", err)
	}
	// ANSWERED FOR EVERY NODE, or one whose own rows are newer than the backup would stop email again for what the
	// restore took, once somebody has looked and lifted this stop. A clock that is behind the backup names nothing.
	if lost := (coord.EmailLoss{After: m.TakenAt, Upto: time.Now().UTC(), Stopped: true}); lost.Validate() == nil {
		err = tellEmailLoss(ctx, fleet, lost)
	}
	return true, err
}

// stopEmailAnew puts the stop that next answers where none stands, or in the place of the one that does, which next is
// told, and answers whether one did. One without a date is of now, one that next leaves as it stands is written by nobody,
// and one that somebody sets or lifts between the two steps is read again.
func stopEmailAnew(ctx context.Context, fleet coord.EmailStops, next func(stood coord.EmailStop) coord.EmailStop) (bool, error) {
	for {
		stood, stands, err := fleet.EmailStop(ctx)
		if err != nil {
			return false, err
		}
		stop := next(stood)
		if stands && stop == stood {
			return true, nil
		}
		if stop.At.IsZero() {
			stop.At = time.Now().UTC()
		}
		var made bool
		if stands {
			_, made, err = fleet.ReplaceEmailStop(ctx, stop, stood.Version)
		} else {
			_, made, err = fleet.CreateEmailStop(ctx, stop)
		}
		if made || err != nil {
			return stands, err
		}
	}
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
	if _, placed := m.Domains[emaildomain.Domain{}.Stream().Name]; !placed {
		return false, nil // of a Crewlet that had no emails
	}
	return emailOnRestoredLog(ctx, b, broker)
}

// emailOnRestoredLog is whether the restored log of emails has a record of the book.
func emailOnRestoredLog(ctx context.Context, b *config.Bootstrap, broker *jetstream.Coordination) (bool, error) {
	stream, book := emaildomain.Domain{}.Stream().Name, emaildomain.BookSubject().Wire()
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
