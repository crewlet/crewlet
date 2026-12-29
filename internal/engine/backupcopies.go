package engine

import (
	"context"
	"fmt"
	"time"

	"github.com/crewlet/crewlet/internal/backup"
	"github.com/crewlet/crewlet/internal/backupschedule"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/events"
	"github.com/crewlet/crewlet/internal/objstore/s3obj"
)

// bucketConfig is how a client reaches the bucket s3 names.
func bucketConfig(s3 config.S3Bucket) s3obj.Config {
	return s3obj.Config{
		Endpoint: s3.Endpoint, Region: s3.Region, Bucket: s3.Bucket, Prefix: s3.Prefix,
		PathStyle: s3.PathStyle, AccessKeyID: s3.AccessKeyID, SecretAccessKey: s3.SecretAccessKey,
	}
}

// offsiteArea is the part of s3 that is nodeID's backups' alone, and the address it has
// in the provider's own tools.
func offsiteArea(s3 config.S3Bucket, nodeID string) (area config.S3Bucket, address string) {
	area = s3
	area.Prefix += nodeID + "/"
	return area, bucketAddress(area)
}

// bucketAddress is where what s3's client names is, as the provider's own tools say it.
func bucketAddress(s3 config.S3Bucket) string { return bucketScheme + s3.Bucket + "/" + s3.Prefix }

// startBackupCopies starts the loop that copies schedule's backups to the bucket this
// node's Tier A names, where it names one. NO BUCKET STOPS A START: one that cannot be
// reached is tried again and said on the node's record, while its backups go on.
func (e *Engine) startBackupCopies(ctx context.Context, schedule *backupschedule.Schedule) error {
	if !e.boot.Backup.Offsite.On() {
		return nil
	}
	set := e.backupCopies(schedule, time.Now)
	copier, err := backupschedule.NewCopier(set)
	if err != nil {
		return err
	}
	log.InfoContext(ctx, "backup_copies_on", "to", set.Where, "keep_last", set.Keep.Last,
		"keep_daily", set.Keep.Daily)
	e.ownCopies.Store(copier)
	e.copyLoop = startLoop(ctx, sleep, copier.Run)
	e.storeCopies.Go(e.copyLoop.wait)
	return nil
}

// backupCopies is how schedule's backups are copied as this node's Tier A sets it, on
// now's clock.
func (e *Engine) backupCopies(schedule *backupschedule.Schedule, now func() time.Time) backupschedule.CopierOptions {
	offsite := e.boot.Backup.Offsite
	area, address := offsiteArea(offsite.S3, e.Node().ID())
	return backupschedule.CopierOptions{
		Schedule: schedule,
		Where:    address,
		Apart:    e.copiesApart,
		Open: func(ctx context.Context) (backupschedule.Offsite, error) {
			// COUNTED NOWHERE: the node's figures of a bucket are of the one the
			// company's files are in.
			c := bucketConfig(area)
			c.OneUpload = true
			bucket, err := s3obj.Open(ctx, c)
			if err != nil {
				return nil, err
			}
			return backup.NewOffsite(bucket), nil
		},
		Keep: backupschedule.Keep{Last: offsite.Last(), Daily: offsite.Daily()},
		Now:  now,
		Log:  log,
	}
}

// copiesApart is what keeps this node from copying its backups to the bucket that its file names, nil for nothing: one of the stores that the
// fleet's record names is in the same place, or can't be told from it.
func (e *Engine) copiesApart() error {
	if e.backends == nil || e.backends.Objects == nil {
		return nil
	}
	for _, store := range e.backends.Objects.Record().Named() {
		files, err := storeObjectsOf(store)
		if err == nil {
			err = e.apartFromBackups(files)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// apartFromBackups is what keeps the company's files from being in files where this node's backups are copied to a bucket, nil for nothing: in
// the same place it would take them for its own and remove them ([config.BackupOffsite.Holds]).
func (e *Engine) apartFromBackups(files config.StoreObjects) error {
	if !e.boot.BacksUp() || !e.boot.Backup.Offsite.Holds(files) {
		return nil
	}
	return fmt.Errorf("this node copies its backups to where the company's files are to be (%s), and would remove those there. Give "+
		"backup.offsite.s3 in its own file a prefix beside the files', such as backups/, or better another bucket", files.Identity())
}

// copyStatus is where this node's copies stand, as its status record carries it, nil
// where none are made.
func (e *Engine) copyStatus() *coord.BackupCopies {
	copier := e.ownCopies.Load()
	if copier == nil {
		return nil
	}
	s := copier.Status()
	return &coord.BackupCopies{Where: s.Where, Kept: s.Kept, Newest: s.Newest, Copying: s.Copying,
		Since: s.Since, Failure: events.Diagnostic(s.Failure), Overdue: s.Overdue}
}
