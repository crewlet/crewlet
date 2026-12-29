package backupschedule

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/backup"
	"github.com/crewlet/crewlet/internal/objstore"
	"github.com/crewlet/crewlet/internal/objstore/memobj"
)

// finishWith leaves a finished backup in dir that a bucket takes: a database, and these
// of the company's files.
func (n *node) finishWith(dir string, company map[objstore.Key]string) {
	n.t.Helper()
	zeros := make([]byte, 10)
	m := backup.Manifest{NodeID: "node-0", Stores: []backup.StoreArtifact{{File: "store.db", Bytes: 10,
		SHA256: string(objstore.HashOf(zeros))}}}
	if len(company) > 0 {
		var index strings.Builder
		for key, body := range company {
			n.put(filepath.Join(dir, backup.ObjectsDirName, key.Name()), []byte(body))
			fmt.Fprintf(&index, "%s  %s\n", objstore.HashOf([]byte(body)), key.Name())
		}
		n.put(filepath.Join(dir, backup.ObjectsDirName, backup.ObjectIndexName), []byte(index.String()))
		m.Objects = &backup.ObjectArtifact{Dir: backup.ObjectsDirName, Objects: len(company),
			IndexSHA256: string(objstore.HashOf([]byte(index.String())))}
	}
	body, err := json.Marshal(m)
	if err != nil {
		n.t.Fatal(err)
	}
	n.put(filepath.Join(dir, backup.ManifestName), body)
}

// link is the way to a bucket: one that counts what is asked of it, can refuse what is
// sent, lets a case do something while a file is on its way, and loses the bucket's
// answer to the next one named lose. Files go several at a time, so what a request does
// to it is done under mu; a case sets its fields while nothing is sent.
type link struct {
	*memobj.Backend
	mu     sync.Mutex
	asked  int
	refuse error
	during func(name string)
	lose   string
}

func (l *link) Put(ctx context.Context, name string, r io.Reader, m objstore.PutMeta) error {
	if err := l.sent(name); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := l.Backend.Put(ctx, name, r, m); err != nil {
		return err
	}
	return l.answered(name)
}

// sent is a file on its way: what the case does meanwhile, and its refusal.
func (l *link) sent(name string) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.asked++
	if l.during != nil {
		l.during(name)
	}
	return l.refuse
}

// answered is the bucket's answer to a file it has, lost where that is the one named.
func (l *link) answered(name string) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.lose == "" || !strings.HasSuffix(name, "/"+l.lose) {
		return nil
	}
	l.lose = ""
	return errors.New("connection reset")
}

func (l *link) count() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.asked++
}

func (l *link) ListRange(ctx context.Context, after, through string, visit func(objstore.Info) error) error {
	l.count()
	return l.Backend.ListRange(ctx, after, through, visit)
}

func (l *link) Delete(ctx context.Context, name string) error {
	l.count()
	return l.Backend.Delete(ctx, name)
}

func (l *link) DeleteBatch(ctx context.Context, names []string) error {
	l.count()
	return l.Backend.DeleteBatch(ctx, names)
}

// sender is a node whose backups are copied to a bucket.
type sender struct {
	*node
	link *link
	keep Keep
	c    *Copier

	// where is the bucket's name, closed why it cannot be opened, and shared why the
	// company's own files could be among the copies.
	where          string
	closed, shared error
}

func newSender(t *testing.T) *sender {
	t.Helper()
	n := newNode(t)
	n.company = map[objstore.Key]string{}
	o := &sender{node: n, link: &link{Backend: memobj.New()}, keep: Keep{Last: 4, Daily: 14},
		where: "s3://acme-backups/node-0"}
	o.restart()
	return o
}

// restart is the node starting again, over whatever its disk and its bucket hold.
func (o *sender) restart() {
	o.t.Helper()
	o.start()
	c, err := NewCopier(CopierOptions{Schedule: o.s, Where: o.where, Keep: o.keep, Now: o.now, Log: o.opts.Log,
		Apart: func() error { return o.shared },
		Open: func(context.Context) (Offsite, error) {
			if o.closed != nil {
				return nil, o.closed
			}
			return backup.NewOffsite(o.link), nil
		}})
	if err != nil {
		o.t.Fatal(err)
	}
	o.c = c
}

// lives runs the schedule and the copier beside it for that long.
func (o *sender) lives(until time.Duration) {
	o.t.Helper()
	for end := o.past + until; o.past < end; o.past += Every {
		o.s.Run(o.t.Context())
		if wait := o.c.Run(o.t.Context()); wait <= 0 || wait > Every {
			o.t.Fatalf("a Run asks for a wait of %s, want one of at most %s", wait, Every)
		}
	}
}

// next is the next backup taken and copied, an interval on.
func (o *sender) next() {
	o.t.Helper()
	o.past += o.opts.Interval
	o.lives(2 * Every)
}

// name is the n-th backup's, as it was taken.
func (o *sender) name(n int) string { return filepath.Base(o.taken[n]) }

// there is every finished copy in the bucket, oldest first, each of which a restore
// would find whole: every file its index lists is there. files is what of the company's
// is.
func (o *sender) there() (copies []string, files map[string]bool) {
	o.t.Helper()
	ctx, cancel := context.WithTimeout(o.t.Context(), time.Minute)
	defer cancel()
	files = map[string]bool{}
	if err := o.link.List(ctx, func(i objstore.Info) error {
		if name, ok := strings.CutSuffix(i.Name, "/"+backup.ManifestName); ok {
			copies = append(copies, name)
		}
		if name, ok := strings.CutPrefix(i.Name, backup.ObjectsDirName+"/"); ok {
			files[name] = true
		}
		return nil
	}); err != nil {
		o.t.Fatal(err)
	}
	slices.Sort(copies)
	for _, name := range copies {
		r, err := o.link.Get(ctx, name+"/"+backup.ObjectsDirName+"/"+backup.ObjectIndexName, 0, -1)
		if errors.Is(err, objstore.ErrNotFound) {
			continue
		}
		if err != nil {
			o.t.Fatal(err)
		}
		index, err := io.ReadAll(r)
		if err != nil {
			o.t.Fatal(err)
		}
		for line := range strings.Lines(string(index)) {
			if _, file, _ := strings.Cut(strings.TrimSpace(line), "  "); !files[file] {
				o.t.Fatalf("the copy %s holds %s, which is not in the bucket", name, file)
			}
		}
	}
	return copies, files
}

// EACH NEWEST BACKUP IS OFF ITS NODE MINUTES AFTER IT IS FINISHED, and the bucket keeps
// what it was asked to keep of them, which is more than the node does.
//
// Mutations: let the bucket keep what the node does; copy the oldest there is.
func TestEachNewestBackupIsCopiedOffItsNode(t *testing.T) {
	t.Parallel()
	o := newSender(t)
	o.lives(FirstAfter + Spread + Every)
	if got, _ := o.there(); len(o.taken) != 1 || !slices.Equal(got, []string{o.name(0)}) {
		t.Fatalf("the bucket holds %q of the backups %q, want the first", got, o.taken)
	}
	for range 4 * 20 {
		o.next()
		got, _ := o.there()
		if newest := o.name(len(o.taken) - 1); got[len(got)-1] != newest {
			t.Fatalf("the newest copy is %s, want %s", got[len(got)-1], newest)
		}
	}
	// THE LAST FOUR, and the last of each of the newest fourteen days that have one.
	var stamps []time.Time
	for n := range o.taken {
		at, err := time.Parse(Layout, o.name(n))
		if err != nil {
			t.Fatal(err)
		}
		stamps = append(stamps, at)
	}
	drops := o.keep.drops(stamps)
	var want []string
	for _, at := range stamps {
		if !slices.ContainsFunc(drops, at.Equal) {
			want = append(want, at.Format(Layout))
		}
	}
	// Which of the last four are the last of a day too: today's, and yesterday's.
	if got, _ := o.there(); !slices.Equal(got, want) || len(want) != 4+14-2 {
		t.Errorf("after twenty days the bucket holds\n%q\nwant\n%q", got, want)
	}
	if s := o.c.Status(); s.Kept != len(want) || s.Newest.Format(Layout) != o.name(len(o.taken)-1) ||
		s.Where != o.where || !s.Since.IsZero() || s.Overdue || !s.Copying.IsZero() || s.Failure != "" {
		t.Errorf("the copier says %+v", s)
	}
}

// NO COPY LOSES A FILE, AND NO FILE OUTLIVES ITS COPIES: through a company that adds,
// removes and brings back files, a node that restarts, and one whose memory of the bucket
// is gone or a week old.
//
// Mutations: forget which older copies may hold a file; note a file as spare that the
// new copy holds; trust a memory that does not know every copy there.
func TestNoCopyLosesAFileAndNoFileOutlivesItsCopies(t *testing.T) {
	t.Parallel()
	for seed := range uint64(6) {
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			t.Parallel()
			o := newSender(t)
			o.keep = Keep{Last: 2, Daily: 3}
			o.restart()
			random := rand.New(rand.NewPCG(seed, 11))
			var keys []objstore.Key
			for day := range 12 {
				keys = append(keys, objstore.KeyAt(noon.AddDate(0, 0, -day)))
			}
			var old []byte
			o.lives(FirstAfter + Spread + Every)
			for step := range 60 {
				for range 1 + random.IntN(3) {
					if key := keys[random.IntN(len(keys))]; o.company[key] == "" {
						o.company[key] = "a file"
					} else {
						delete(o.company, key)
					}
				}
				at := filepath.Join(o.opts.Dir, copiesFile)
				switch random.IntN(12) {
				case 0:
					o.restart()
				case 1:
					if err := os.Remove(at); err != nil {
						t.Fatal(err)
					}
					o.restart()
				case 2:
					// A DISK PUT BACK TO AN EARLIER DAY, the bucket as it is.
					if old != nil {
						o.put(at, old)
					}
					o.restart()
				case 3:
					var err error
					if old, err = os.ReadFile(at); err != nil {
						t.Fatal(err)
					}
				}
				o.next()
				if got, _ := o.there(); !slices.Contains(got, o.name(len(o.taken)-1)) {
					t.Fatalf("step %d: the newest backup is not among %q", step, got)
				}
			}
			for range 4 * 5 {
				o.next()
			}
			_, files := o.there()
			want := map[string]bool{}
			for key := range o.company {
				want[key.Name()] = true
			}
			if !maps.Equal(files, want) {
				t.Errorf("five days after the last change the bucket holds the files %v, want %v", files, want)
			}
		})
	}
}

// A NODE THAT DIES AS ITS COPY IS DONE TAKES NO FILE FROM IT: one the copy before did
// not hold, and an older one did, goes with that one unless this one is known to hold it.
//
// Mutation: note what is spare once the copy is finished.
func TestANodeThatDiesAsACopyIsDoneLosesNoFile(t *testing.T) {
	t.Parallel()
	o := newSender(t)
	o.keep = Keep{Last: 2}
	o.restart()
	key := objstore.KeyAt(noon)
	o.company[key] = "a file"
	o.lives(FirstAfter + Spread + Every)
	delete(o.company, key)
	o.next()
	o.company[key] = "a file"
	o.link.lose = backup.ManifestName
	o.next()
	o.restart()
	o.lives(2 * Every)
	if got, files := o.there(); !slices.Equal(got, []string{o.name(1), o.name(2)}) || !files[key.Name()] {
		t.Errorf("the bucket holds %q and the files %v, want the last two and the file", got, files)
	}
}

// A COPY THAT OUTLASTS THE NEXT BACKUPS IS FINISHED, and the newest of them copied after
// it: the node's own rule does not take from under a slow link what is on its way, nor
// does the link have to carry them all.
//
// Mutations: let Keep take the one on its way; copy each in turn.
func TestASlowCopyIsFinishedAndTheNewestTakenAfterIt(t *testing.T) {
	t.Parallel()
	o := newSender(t)
	o.opts.Keep = Keep{Last: 3}
	o.restart()
	o.company[objstore.KeyAt(noon)] = "a file"
	var beside []string
	o.link.during = func(string) {
		// ONE DAY PASSES while its first file is on its way.
		o.link.during = nil
		for range 4 {
			o.past += o.opts.Interval
			o.s.Run(t.Context())
		}
		beside = o.held()
		if s := o.c.Status(); !s.Copying.Equal(o.taken0()) || !s.Overdue {
			t.Errorf("a day into its copy the copier says %+v", s)
		}
	}
	o.lives(FirstAfter + Spread + Every)
	if len(o.taken) != 5 || !slices.Equal(beside, []string{o.name(0), o.name(2), o.name(3), o.name(4)}) {
		t.Fatalf("beside the copy the node holds %q of the %d backups it took, want the one on its way and the "+
			"newest three", beside, len(o.taken))
	}
	o.lives(2 * Every)
	if got, _ := o.there(); !slices.Equal(got, []string{o.name(0), o.name(4)}) {
		t.Errorf("the bucket holds %q, want the first and the newest", got)
	}
	o.next()
	if got := o.held(); !slices.Equal(got, []string{o.name(3), o.name(4), o.name(5)}) {
		t.Errorf("once it was copied the node holds %q, want the newest three", got)
	}
}

// taken0 is when the first backup began.
func (o *sender) taken0() time.Time {
	at, err := time.Parse(Layout, o.name(0))
	if err != nil {
		o.t.Fatal(err)
	}
	return at
}

// A DISK THAT IS SHORT COMES FIRST: it takes even the backup on its way, which is then
// no failure of the bucket's, and the next is copied in its place with nothing of it left
// there.
//
// Mutation: note the copy as failed, and the next waits.
func TestABackupThatGivesWayIsNoFailedCopy(t *testing.T) {
	t.Parallel()
	o := newSender(t)
	o.company[objstore.KeyAt(noon)] = "a file"
	o.link.during = func(string) {
		o.link.during = nil
		o.past += o.opts.Interval
		o.s.Run(t.Context())
		o.room = backup.Room{Free: 0, Leaves: 5}
		o.s.Run(t.Context())
		o.room = backup.Room{Free: 100}
	}
	o.lives(FirstAfter + Spread + Every)
	if s := o.c.Status(); s.Failure != "" || strings.Contains(o.logs.String(), "backup_copy_failed") {
		t.Errorf("a backup that gave way is told as a failure: %+v\n%s", s, o.logs.String())
	}
	o.lives(2 * Every)
	if got, _ := o.there(); len(o.taken) != 2 || !slices.Equal(got, []string{o.name(1)}) {
		t.Errorf("the bucket holds %q of %q, want the second alone", got, o.taken)
	}
	left := map[string]bool{}
	if err := o.link.List(t.Context(), func(i objstore.Info) error {
		first, _, _ := strings.Cut(i.Name, "/")
		left[first] = true
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if want := map[string]bool{o.name(1): true, backup.ObjectsDirName: true}; !maps.Equal(left, want) {
		t.Errorf("the bucket has %v, want nothing of the one that gave way", left)
	}
}

// A BUCKET THAT DOES NOT TAKE THEM IS TRIED AGAIN, further and further apart up to an
// hour, SAYS WHY, and is overdue a day after a backup first waited for it, however often
// the node restarts meanwhile and though it has let that one go. What it says ends with
// the first copy that arrives.
//
// Mutations: retry at every look; count the day from each start, or from the oldest
// backup the node still has; keep the failure once one has arrived.
func TestABucketThatTakesNothingIsOverdueInADay(t *testing.T) {
	t.Parallel()
	for name, broken := range map[string]func(o *sender, err error){
		"cannot be opened": func(o *sender, err error) { o.closed = err },
		"refuses a file":   func(o *sender, err error) { o.link.refuse = err },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			o := newSender(t)
			broken(o, errors.New("access denied"))
			o.lives(FirstAfter + Spread + Every)
			first := strings.Count(o.logs.String(), "backup_copy_failed")
			if s := o.c.Status(); first != 1 || !strings.Contains(s.Failure, "access denied") || s.Since.IsZero() || s.Overdue {
				t.Fatalf("after %d failures the copier says %+v", first, s)
			}
			// IT BEGAN TO WAIT in the half hour before here.
			since, day := o.c.Status().Since, o.past+CopyWithin
			o.lives(3 * time.Hour)
			// 5, 15, 35 and 75 minutes after the first, and 60 more after each.
			if n := strings.Count(o.logs.String(), "backup_copy_failed"); n != 6 {
				t.Errorf("%d tries in the three hours since it first failed, want six in all", n)
			}
			for o.past < day-time.Hour {
				o.lives(time.Hour)
				o.restart()
			}
			o.lives(Every)
			if s := o.c.Status(); s.Overdue || !s.Since.Equal(since) {
				t.Errorf("within a day of a backup's first waiting the copier says %+v", s)
			}
			o.lives(time.Hour)
			if s := o.c.Status(); !s.Overdue {
				t.Errorf("a day after a backup first waited none is overdue: %+v", s)
			}
			broken(o, nil)
			o.lives(time.Hour)
			if s := o.c.Status(); s.Overdue || s.Failure != "" || !s.Since.IsZero() || s.Kept != 1 {
				t.Errorf("once the bucket took one the copier says %+v", s)
			}
		})
	}
}

// ONLY A BACKUP THAT WAITED IS OVERDUE: not one of a node that was off for days, whose
// next is minutes old, nor those of a node that has just been told of its bucket.
//
// Mutations: count from the last copy to arrive; count from when the newest backup began.
func TestOnlyABackupThatWaitedIsOverdue(t *testing.T) {
	t.Parallel()
	off := newSender(t)
	off.lives(FirstAfter + Spread + Every)
	off.past += 72 * time.Hour
	off.closed = errors.New("no route")
	off.restart()
	off.lives(FirstAfter + Spread + Every)
	if s := off.c.Status(); s.Since.IsZero() || s.Overdue {
		t.Errorf("a node just back from three days off says %+v", s)
	}

	told := newSender(t)
	for ago := range 3 {
		told.hold(time.Duration(ago+1) * 24 * time.Hour)
	}
	told.closed = errors.New("no route")
	told.lives(2 * Every)
	if s := told.c.Status(); s.Since.IsZero() || s.Overdue {
		t.Errorf("a node with backups three days old, told of its bucket now, says %+v", s)
	}
}

// NOTHING IS ASKED OF THE BUCKET while it has the newest backup, by a node that restarts
// too: every request is billed.
//
// Mutation: list the bucket at each look.
func TestTheBucketIsAskedOnlyWhereThereIsSomethingToCopy(t *testing.T) {
	t.Parallel()
	o := newSender(t)
	o.lives(FirstAfter + Spread + Every)
	o.link.asked = 0
	o.lives(time.Hour)
	o.restart()
	o.lives(time.Hour)
	if o.link.asked != 0 {
		t.Errorf("%d requests in two hours with nothing to copy", o.link.asked)
	}
	if s := o.c.Status(); s.Kept != 1 || !s.Newest.Equal(o.taken0()) {
		t.Errorf("a node that has restarted says %+v of its bucket", s)
	}
}

// ANOTHER BUCKET STARTS AFRESH, and what somebody else put in this one stays.
//
// Mutations: keep what is known of the last one; remove what this package did not name.
func TestAnotherBucketStartsAfresh(t *testing.T) {
	t.Parallel()
	o := newSender(t)
	o.lives(FirstAfter + Spread + Every)
	o.link.Backend, o.where = memobj.New(), "s3://acme-elsewhere/node-0"
	for _, name := range []string{"2026 plans/notes.txt", "README"} {
		if err := o.link.Backend.Put(t.Context(), name, strings.NewReader("theirs"), objstore.PutMeta{}); err != nil {
			t.Fatal(err)
		}
	}
	o.restart()
	o.lives(2 * Every)
	if got, _ := o.there(); !slices.Equal(got, []string{o.name(0)}) {
		t.Errorf("the other bucket holds %q, want the backup there is", got)
	}
	for range 4 * 16 {
		o.next()
	}
	for _, name := range []string{"2026 plans/notes.txt", "README"} {
		if _, err := o.link.Stat(t.Context(), name); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// A NEWER BUILD'S BACKUP IS LEFT TO IT, as after a rollback: no failure, and this build's
// next is copied.
//
// Mutation: note it as failed.
func TestANewerBuildsBackupIsLeftUncopied(t *testing.T) {
	t.Parallel()
	o := newSender(t)
	newer := o.hold(time.Hour)
	o.put(filepath.Join(o.opts.Dir, newer, backup.ManifestName), []byte(`{"invented_later": true}`))
	o.lives(time.Hour)
	if s := o.c.Status(); s.Failure != "" || s.Kept != 0 {
		t.Errorf("a backup this build cannot read has the copier say %+v", s)
	}
	o.next()
	if got, _ := o.there(); len(o.taken) != 1 || !slices.Equal(got, []string{o.name(0)}) {
		t.Errorf("the bucket holds %q, want this build's own %q", got, o.taken)
	}
}

// A STOP ENDS A COPY WITH NOTHING SAID OF IT, and what it left goes with the next.
func TestACopyCutShortByAStopGoesWithTheNext(t *testing.T) {
	t.Parallel()
	o := newSender(t)
	o.s.Run(t.Context())
	o.past = FirstAfter + Spread
	o.s.Run(t.Context())
	ctx, stop := context.WithCancel(t.Context())
	o.link.during = func(name string) {
		if strings.HasSuffix(name, backup.ManifestName) {
			stop()
		}
	}
	if wait := o.c.Run(ctx); wait != 0 {
		t.Errorf("a copy a stop ended asks for a wait of %s", wait)
	}
	if s := o.c.Status(); s.Failure != "" {
		t.Errorf("a copy a stop ended is told as a failure: %+v", s)
	}
	o.link.during = nil
	o.past += o.opts.Interval
	o.restart()
	// THE NEXT IS THERE before the copier looks again.
	o.past += FirstAfter + Spread
	o.s.Run(t.Context())
	o.lives(2 * Every)
	if got, err := backup.NewOffsite(o.link).Copies(t.Context()); err != nil || len(got) != 1 || got[0].Name != o.name(1) {
		t.Errorf("the bucket has %+v (%v), want the second backup and nothing of the first", got, err)
	}
}

// A COPY WHOSE LAST ANSWER WAS LOST IS THERE ALL THE SAME: the next try finds it, and
// sends none of it again.
//
// Mutation: send what the memory does not know.
func TestACopyWhoseAnswerWasLostIsNotMadeAgain(t *testing.T) {
	t.Parallel()
	o := newSender(t)
	o.company[objstore.KeyAt(noon)] = "a file"
	o.link.lose = backup.ManifestName
	o.lives(FirstAfter + Spread + Every)
	if s := o.c.Status(); !strings.Contains(s.Failure, "connection reset") || s.Kept != 0 || s.Since.IsZero() {
		t.Fatalf("with its answer lost the copier says %+v", s)
	}
	var again []string
	o.link.during = func(name string) { again = append(again, name) }
	o.lives(time.Hour)
	if s := o.c.Status(); s.Failure != "" || s.Kept != 1 || !s.Since.IsZero() || len(again) > 0 {
		t.Errorf("an hour on the copier says %+v, having sent %q again", s, again)
	}
}

// NOTHING IS COPIED OR REMOVED WHERE THE COMPANY'S OWN FILES COULD BE: a bucket that was the node's alone as it was
// opened may not be by its next backup, or by the end of a copy. The node says why, and goes on once it is its own again.
//
// Mutations: ask once, as the bucket is opened; let the older ones go without asking again.
func TestNothingIsCopiedOrRemovedAmongTheCompanysFiles(t *testing.T) {
	t.Parallel()
	o := newSender(t)
	o.keep = Keep{Last: 1}
	o.restart()
	o.lives(FirstAfter + Spread + Every)
	const why = "the company's files are to go there"
	o.shared = errors.New(why)
	asked := o.link.asked
	o.next()
	if got, _ := o.there(); !slices.Equal(got, []string{o.name(0)}) || o.link.asked != asked || o.c.Status().Failure != why {
		t.Errorf("with the company's files there the bucket holds %q, was asked %d times more, and the copier says %+v", got,
			o.link.asked-asked, o.c.Status())
	}
	o.shared = nil
	o.link.during = func(string) { o.shared = errors.New(why) }
	o.lives(time.Hour)
	if got, _ := o.there(); !slices.Equal(got, []string{o.name(0), o.name(1)}) || o.c.Status().Failure != why {
		t.Errorf("with them there by the end of a copy the bucket holds %q, and the copier says %+v", got, o.c.Status())
	}
	o.shared, o.link.during = nil, nil
	o.lives(3 * time.Hour)
	if got, _ := o.there(); !slices.Equal(got, []string{o.name(1)}) || o.c.Status().Failure != "" {
		t.Errorf("with the bucket its own again it holds %q, and the copier says %+v", got, o.c.Status())
	}
}

// A COPIER WITH A PIECE MISSING IS REFUSED, rather than one that never copies.
func TestACopierNeedsEveryOption(t *testing.T) {
	t.Parallel()
	whole := CopierOptions{Schedule: newNode(t).s, Where: "s3://acme-backups/node-0", Keep: Keep{Last: 1},
		Open:  func(context.Context) (Offsite, error) { return nil, nil },
		Apart: func() error { return nil }, Now: time.Now, Log: slog.Default()}
	if _, err := NewCopier(whole); err != nil {
		t.Fatalf("a whole one: %v", err)
	}
	for name, spoil := range map[string]func(*CopierOptions){
		"no schedule": func(o *CopierOptions) { o.Schedule = nil }, "no bucket": func(o *CopierOptions) { o.Open = nil },
		"no name": func(o *CopierOptions) { o.Where = "" }, "keeping none": func(o *CopierOptions) { o.Keep = Keep{} },
		"no company": func(o *CopierOptions) { o.Apart = nil },
		"no clock":   func(o *CopierOptions) { o.Now = nil }, "no log": func(o *CopierOptions) { o.Log = nil },
	} {
		o := whole
		spoil(&o)
		if _, err := NewCopier(o); err == nil {
			t.Errorf("%s: taken", name)
		}
	}
}
