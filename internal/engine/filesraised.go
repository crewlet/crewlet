package engine

import (
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/shellword"
	"github.com/crewlet/crewlet/internal/statelog"
)

// WHAT THE ALARMS SAY OF WHERE THE COMPANY'S FILES ARE TO BE: that they don't come any nearer, or that what they left behind can't be deleted, by
// the node that moves them, and by each node that its own file names another store than the one they are in, which moves nothing.

// filesSetting is the setting that those words are about, the first of those that say where the files are ([config.OfFiles]).
const filesSetting = "store.objects.backend"

// filesRaised is how far the company's files have come, the store that they are to be in, and whether all that keeps what they left behind is that
// somebody looks at it once more.
type filesRaised struct {
	is    coord.FilesMove
	wish  coord.ObjectBackend
	looks bool
}

// files keeps how far they have come as this node sees it, nil once another moves them.
func (r *fleetSettingsRaises) files(is *filesRaised) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.moving = is
}

// waits is what the alarm goes by at now ([statelog.KindFleetSettingWaits]). What is over by itself is nobody's to see to. Nil-safe.
func (r *filesRaised) waits(now time.Time) []statelog.FleetSettingWaits {
	if r == nil || r.is.Done || r.is.GoesBy {
		return nil
	}
	to, err := storeObjectsOf(r.wish)
	if err != nil {
		return nil // A look answers that error, which the log has.
	}
	return []statelog.FleetSettingWaits{{Path: filesSetting, Want: filesSaid(to), Files: true, For: max(now.Sub(r.is.Since), 0),
		Waits: r.is.Waits}}
}

// left is what the other alarm goes by at c ([statelog.KindFilesLeftBehind]): how long past its time what the files left behind is still there.
//
// NOTHING WHILE FILES ARE ON THEIR WAY: it waits for them then, and that they come no nearer is what [filesRaised.waits] says. NOR WHILE NOTHING
// KEEPS IT THERE that a person could see to: a fleet that wasn't running, or whose files went on elsewhere, is late with it too. Nil-safe.
func (r *filesRaised) left(c fleettime.Clock, out *statelog.Reading) {
	if r == nil || !r.is.Done || r.is.Emptying == nil || r.is.Emptying.Waits == "" || r.looks {
		return
	}
	is := r.is.Emptying
	out.FilesLeftFor, out.FilesLeftBytes, out.FilesLeftWaits = is.From.Past(c), is.Bytes, is.Waits
}

// filesNotSet is the store that own, a node's file, names for the company's files while they are in in and nobody has said for the whole
// fleet where they are to be, as set has it. A file that names none asks for nothing.
func filesNotSet(own config.StoreObjects, in *coord.ObjectBackend, set config.FleetSettings) []statelog.FleetSettingNotSet {
	if own.Backend == "" || in == nil {
		return nil
	}
	is, err := storeObjectsOf(*in)
	if _, told, unread := set.Files(); told || unread != nil || err != nil || is.Identity() == own.Identity() {
		return nil
	}
	return []statelog.FleetSettingNotSet{{Path: filesSetting, File: filesSaid(own), Has: filesSaid(is), Files: true, Set: filesTyped(own)}}
}

// filesSaid is o in a sentence's words.
func filesSaid(o config.StoreObjects) string {
	if o.BackendOrDefault() != config.ObjectBackendS3 {
		return "the broker's own bucket"
	}
	out := "the bucket " + o.S3.Bucket
	if o.S3.Prefix != "" {
		out += ", under " + o.S3.Prefix
	}
	if o.S3.Endpoint != "" {
		out += ", at " + o.S3.Endpoint
	}
	return out
}

// filesTyped is how `crewlet fleet set` takes o.
//
// A CREDENTIAL AS A NAME FOR IT, never as it is: a node has its file's with what its environment gave for them, and an alarm is read by many.
func filesTyped(o config.StoreObjects) string {
	args := []string{filesSetting + "=" + string(o.BackendOrDefault())}
	add := func(name, value string) {
		if value != "" {
			args = append(args, "store.objects.s3."+name+"="+shellword.Word(value))
		}
	}
	add("endpoint", o.S3.Endpoint)
	add("region", o.S3.Region)
	add("bucket", o.S3.Bucket)
	add("prefix", o.S3.Prefix)
	if o.S3.PathStyle {
		add("path_style", "true")
	}
	if o.S3.AccessKeyID != "" || o.S3.SecretAccessKey != "" {
		add("access_key_id", "${S3_ACCESS_KEY_ID}")
		add("secret_access_key", "${S3_SECRET_ACCESS_KEY}")
	}
	return strings.Join(args, " ")
}
