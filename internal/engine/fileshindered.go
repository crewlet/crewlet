package engine

import (
	"context"
	"fmt"
	"slices"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/objstore"
	"github.com/crewlet/crewlet/internal/objstore/move"
	"github.com/crewlet/crewlet/internal/objstore/natsobj"
	"github.com/crewlet/crewlet/internal/queue/jetstream"
	"github.com/crewlet/crewlet/internal/statelog"
)

// WHAT KEEPS THE COMPANY'S FILES FROM A STORE THAT EVERY NODE CAN USE: too little room in the broker's own bucket, somebody else's files in a
// provider's, and a place that can't be told from the one they are copied from. A move waits for each before a file goes there
// ([move.Config.Hinders]), and whoever asks for one hears of it beforehand ([FleetSettings.judgeFiles]).

// filesHindered is that of wish, in a sentence's words, "" for nothing. anew is whether none of the company's files went there yet, as far
// as the fleet's record tells, and rows what names them.
func (e *Engine) filesHindered(ctx context.Context, rows move.Rows, wish coord.ObjectBackend, anew bool) (string, error) {
	to, err := storeObjectsOf(wish)
	switch {
	case err != nil:
		return "", err
	case to.BackendOrDefault() == config.ObjectBackendNATS:
		lacks := e.brokerLacks(ctx, 0, false)
		if lacks == "" && anew {
			lacks = e.bucketCopyLacks(ctx)
		}
		return lacks, nil
	}
	if nested, unread := filesNested(e.backends.Objects.Record(), to); nested != "" || unread != nil || !anew {
		return nested, unread
	}
	store, open := e.backends.Objects.Reached(to.Identity())
	if !open {
		return fmt.Sprintf("what is in %s already isn't known yet", filesSaid(to)), nil
	}
	return bucketUnfit(ctx, store, rows, to, true), nil
}

// filesNested is that a store of record, which the files are copied from, and to lie one inside the other, "" where none does.
func filesNested(record coord.ObjectBackends, to config.StoreObjects) (string, error) {
	for _, b := range slices.Concat([]coord.ObjectBackend{record.In}, record.Also) {
		from, err := storeObjectsOf(b)
		if err != nil {
			return "", err
		}
		if to.Nested(from) {
			return fmt.Sprintf("%s and %s lie one inside the other, so that a copy can't be told from what is copied: name another prefix",
				filesSaid(to), filesSaid(from)), nil
		}
	}
	return "", nil
}

// bucketUnfit is why no file may go into the bucket that to says, which this node has open as store, "" for no reason: it can't be listed,
// or where none of the company's went there yet (anew), it holds somebody else's.
func bucketUnfit(ctx context.Context, store objstore.Backend, rows move.Rows, to config.StoreObjects, anew bool) string {
	ctx, cancel := context.WithTimeout(ctx, filesMoveAsk)
	defer cancel()
	held, err := move.Holds(ctx, store)
	switch {
	case err != nil:
		return fmt.Sprintf("this node can't use %s: %v", filesSaid(to), err)
	case !anew:
		return ""
	}
	where := "the bucket " + to.S3.Bucket
	if to.S3.Prefix != "" {
		where += " under " + to.S3.Prefix
	}
	others, err := move.Others(ctx, held, rows)
	switch {
	case err != nil:
		return fmt.Sprintf("whether %s holds another company's files can't be told: %v", where, err)
	case others:
		return fmt.Sprintf("%s holds files that none of the company's records name, such as another company's, and the engine would delete "+
			"them there as leftovers: give the company a prefix of its own (`crewlet fleet set store.objects.s3.prefix=…`), or empty it", where)
	}
	return ""
}

// noRows is what names the company's files on a node that holds none of its records: nobody can tell there.
type noRows struct{ move.Rows }

func (noRows) Named(context.Context, []objstore.Key, bool) (map[objstore.Key]objstore.Reference, bool, error) {
	return nil, false, nil
}

func (noRows) Lacking(context.Context, objstore.Backend, func(objstore.Reference, bool) error) (unread string, err error) {
	return "this node holds none of the company's records", nil
}

// filesNamed is what names the company's files, as this node holds it.
func (e *Engine) filesNamed() move.Rows {
	if e.objects == nil {
		return noRows{}
	}
	e.objects.collectorMu.Lock()
	defer e.objects.collectorMu.Unlock()
	if e.objects.mover == nil {
		return noRows{}
	}
	return e.objects.mover.rows
}

// fleetStream is the broker, as the room in its bucket is asked of it: satisfied by the JetStream queue.
type fleetStream interface {
	FleetStream(ctx context.Context, name string) (jetstream.FleetStream, error)
}

// brokerLacks is that the broker's own bucket has too little room for the company's files, or that nobody can say, "" for enough: it takes
// no more than it is given, and once it is full nobody uploads anything. given is what somebody gives it with the files, 0 for nothing, and
// ahead whether they are only to go there: until a node has opened it there may be none, and then it is as large as this one would make it. So is
// one that keeps no room while they are elsewhere: none of them goes there before it has some ([brokersBucket.Wake]).
//
// BY WHAT ALL THAT COMES ALONG TAKES AS IT WAS LAST COUNTED ([coord.StorageCount]), which is some files too few or too many.
func (e *Engine) brokerLacks(ctx context.Context, given int64, ahead bool) string {
	broker, is := e.backends.Queue.(fleetStream)
	if !is {
		return ""
	}
	bucket, there, err := bucketStream(ctx, broker)
	switch {
	case err != nil:
		return "how much the broker's bucket may take can't be told: " + err.Error()
	case atRest(bucket) && !ahead:
		return ""
	case !there && ahead, atRest(bucket):
		bucket.MaxBytes = uint64(e.newBucketTakes(ctx))
	case !there:
		return "the broker has no bucket for the files any more: have them stay where they are, and ask again, so that a node makes one"
	case bucket.Sealed:
		return "the broker's bucket is sealed, and takes no file ever again: have the files stay where they are"
	}
	if given > 0 {
		bucket.MaxBytes = uint64(given)
	}
	count, counted, err := askBriefly(ctx, e.backends.Fleet.StorageCount)
	switch {
	case err != nil:
		return "how much room the files need can't be told: " + err.Error()
	case !counted:
		return "how much room the files need isn't known yet: a node counts them each minute"
	}
	return bucketLacks(count, bucket.MaxBytes)
}

// bucketCopyLacks is a server of the broker's that runs and doesn't write its copy of the bucket, or doesn't say whether it does, with what to do
// about it, "" for none. One that refused the bucket its room is such a server from when it starts again: it doesn't open that copy.
//
// ASKED BEFORE THE FIRST FILE GOES THERE, AND NOT ONCE THEY WERE THERE, as on the way back from a store that nobody can use any more: a copy that is
// closed leads nothing, so that the others go on taking files without it. One whose server is away is waited for by nobody, and one that is still
// catching up isn't in the way. A bucket that keeps no room is given some first.
func (e *Engine) bucketCopyLacks(ctx context.Context) string {
	own := e.brokersOwn()
	if own == nil {
		return ""
	}
	bucket, _, err := bucketStream(ctx, own.broker) // One that isn't there any more has no server that lacks it.
	switch {
	case err != nil:
		return "which of the broker's servers write its bucket can't be told: " + err.Error()
	case atRest(bucket):
		return ""
	}
	servers, err := own.ask(ctx, []jetstream.FleetStream{bucket}, 0)
	if err != nil {
		return unheard(err)
	}
	_, lacking := servers.copiesOf(bucket)
	for _, c := range lacking {
		switch {
		case c.why == copyBehind:
		case c.help == "":
			return fmt.Sprintf("%s %s %s", c.node, c.why, bucket.Name)
		default:
			return fmt.Sprintf("%s %s %s: %s", c.node, c.why, bucket.Name, c.help)
		}
	}
	return ""
}

// bucketLacks is that the broker's bucket, which takes most at most, 0 for no such limit, is too small for all that was counted, "" where it
// isn't. IT KEEPS THE ROOM THAT ITS OWN ALARM TAKES FOR ENOUGH ([statelog.ObjectsHeadroomAlarmFraction]), as a size that somebody sets for it does
// ([fleetSizes]): what no row names comes along uncounted, such as an upload of the day before, and people go on adding files.
func bucketLacks(count coord.StorageCount, most uint64) string {
	needs := natsobj.RoomFor(count.Files+count.OtherFiles, count.Bytes+count.OtherBytes)
	if most == 0 || uint64(needs) <= allBut(statelog.ObjectsHeadroomAlarmFraction, most) {
		return ""
	}
	return fmt.Sprintf("the company's files need about %s in the broker's bucket, which takes %s at most and is to keep a fifth of that free: "+
		"`crewlet fleet set %s=%s` gives it more", objstore.SizeAbout(needs), objstore.SizeAbout(int64(most)), fleetBucketSize,
		sizeTyped(bucketOffered(needs)))
}

// bucketOffered is how large a bucket somebody is told to have for what needs so much now: half as much again, in whole GiB.
func bucketOffered(needs int64) int64 {
	const gib = 1 << 30
	return (needs + needs/2 + gib - 1) / gib * gib
}
