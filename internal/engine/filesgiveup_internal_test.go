package engine

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord"
	"github.com/crewlet/crewlet/internal/objstore"
	"github.com/crewlet/crewlet/internal/objstore/collect"
	"github.com/crewlet/crewlet/internal/objstore/move"
	"github.com/crewlet/crewlet/internal/words"
)

// goneStore is a store that gives nobody an answer any more once it is gone, and none for each of silent before. One that hangs has whoever asks wait
// for as long as they do.
type goneStore struct {
	objstore.Backend
	gone   atomic.Bool
	hangs  bool
	silent []string
}

func (g *goneStore) Get(ctx context.Context, name string, off, n int64) (io.ReadCloser, error) {
	if g.gone.Load() || slices.Contains(g.silent, name) {
		return nil, errStoreDown
	}
	return g.Backend.Get(ctx, name, off, n)
}

func (g *goneStore) Stat(ctx context.Context, name string) (objstore.Info, error) {
	if g.gone.Load() || slices.Contains(g.silent, name) {
		return objstore.Info{}, errStoreDown
	}
	if g.hangs {
		<-ctx.Done()
		return objstore.Info{}, ctx.Err()
	}
	return g.Backend.Stat(ctx, name)
}

func (g *goneStore) List(ctx context.Context, visit func(objstore.Info) error) error {
	if g.gone.Load() {
		return errStoreDown
	}
	if g.hangs {
		<-ctx.Done()
		return ctx.Err()
	}
	return g.Backend.List(ctx, func(i objstore.Info) error {
		if slices.Contains(g.silent, i.Name) {
			return nil
		}
		return visit(i)
	})
}

// acmeAsked is what is said of the bucket acme where it is given up and files are lacking.
const acmeAsked = " s3:http://127.0.0.1:1/acme/ is asked for them 3 times all the same, 10m apart: what it gives back is copied, and the rest is lost."

// THE FILES GO ON WITHOUT A STORE THAT SOMEBODY GAVE UP, and wait for it until then: what they wait for says how, by the command as it is typed. Whoever
// asks hears beforehand what is lost by it, and only to hear that changes nothing. It is asked for that three times all the same, ten minutes apart, and
// what it didn't give back then is said to be lost, by its file.
//
// Mutations: leave out how it is given up, or say that of one that was; write where somebody only asks, or once more; say nothing of the files that are
// lost.
func TestTheFilesGoOnWithoutAStoreThatWasGivenUp(t *testing.T) {
	t.Parallel()
	boot, acme := testBootstrap(t), bucketNamed("acme")
	synctest.Test(t, func(t *testing.T) {
		f, old := newFilesFleet(&boot, acme, onBroker), &goneStore{}
		old.Backend, f.stores[0].Backend = f.stores[0].Backend, old
		e := f.runs(t, "node-a")
		d := f.moves(t, e)
		e.objects.mover = d
		there, lost := f.keeps(t, e, "there"), f.keeps(t, e, "lost")
		if err := f.stores[1].Put(t.Context(), there.Key.Name(), strings.NewReader("there"), objstore.PutMeta{}); err != nil {
			t.Fatal(err)
		}
		old.gone.Store(true)
		d.start(t.Context())
		t.Cleanup(d.stop)
		of := f.wants(t, &onBroker)
		time.Sleep(filesMoveLook + filesMoveLook/2)
		synctest.Wait()
		const name = "s3:http://127.0.0.1:1/acme/"
		at, is := f.at(t)
		if is.Done || len(at.Also) != 1 || !strings.HasSuffix(is.Waits, ". If "+name+" is gone for good, `crewlet objects give-up "+name+"` has them go on "+
			"without it") {
			t.Fatalf("with their bucket gone the files are in %s, and it is said that %+v", storesNamed(at.Named()...), is)
		}
		comes := StoreGivenUp{Store: name, Files: `Not in the broker's own bucket yet: 1 file that the company's records name, "ENG/lost" among them.` + acmeAsked}
		for i, check := range []bool{true, false, false, true} {
			was := at.Version
			out, err := e.FleetSettings().GiveUp(t.Context(), name, check)
			synctest.Wait()
			at, _ = f.at(t)
			comes.Again = i > 1
			if err != nil || out != comes || (at.Version != was) != (i == 1) || len(at.Also) != 1 || at.Also[0].GivenUp != (i > 0) {
				t.Errorf("call %d to give it up, with check %v, answers %+v (%v), with the record %+v, which was at %d", i, check, out, err, at, was)
			}
		}
		for left := move.Tries - 1; left > 0; left-- {
			time.Sleep(time.Minute)
			synctest.Wait()
			waits := fmt.Sprintf("%s, which was given up, is asked %s for what it hasn't given back", name, words.Count(left, "more time", "more times"))
			if _, is = f.at(t); is.Done || !strings.HasPrefix(is.Waits, waits) || strings.Contains(is.Waits, "gone for good") {
				t.Errorf("before it is asked %d more times it is said that %+v", left, is)
			}
			time.Sleep(move.Again)
			synctest.Wait()
		}
		at, is = f.at(t)
		if !is.Done || is.Of != of || storesNamed(at.Named()...) != onBroker.Identity() || is.Pass == nil || is.Pass.Lost.Count != 1 ||
			!slices.Equal(is.Pass.Lost.First, []string{"ENG/lost"}) {
			t.Errorf("after that the files are in %s, and it is said that %+v, with the pass %+v", storesNamed(at.Named()...), is, is.Pass)
		}
		if got, err := e.objects.store.ReadAt(t.Context(), there, 0, there.Size); err != nil || string(got) != "there" {
			t.Errorf("the file that was there already is read as %q, %v", got, err)
		}
		if _, err := e.objects.store.ReadAt(t.Context(), lost, 0, lost.Size); !errors.Is(err, objstore.ErrNotFound) {
			t.Errorf("the lost one is read with %v", err)
		}
	})
}

// ONLY A STORE THAT THE FILES ARE ON THEIR WAY OUT OF IS GIVEN UP. Of any other whoever asks hears why nothing waits for it, and what to do instead where
// there is something, and the record stays as it is; where nobody can tell where the files are they hear that.
//
// Mutations: give up the one that new files go into, or are to go into next; say of one that the record has that nobody knows it; take no answer for files
// that are nowhere.
func TestOnlyAStoreThatTheFilesAreLeavingIsGivenUp(t *testing.T) {
	t.Parallel()
	boot, acme, other := testBootstrap(t), bucketNamed("acme"), bucketNamed("other")
	next := toldEntry(t, acme)
	for name, tc := range map[string]struct {
		record coord.ObjectBackends
		store  string
		known  bool
		why    string
	}{
		"where new ones go": {inStores(t, acme, onBroker), acme.Identity(), true, "the company's new files go there. Say where they are to go instead " +
			"(`crewlet fleet set store.objects.…`): give it up once the files that are there are on their way out of it"},
		"where they go next": {coord.ObjectBackends{In: toldEntry(t, onBroker), Next: &next}, acme.Identity(), true,
			"no file went there yet. Say where they are to go instead (`crewlet fleet set store.objects.…`)"},
		"where none is": {inStores(t, onBroker), acme.Identity(), false, "the company's files are all in nats"},
		"by half its name": {inStores(t, onBroker, acme, other), "acme", false,
			"the company's files are on their way out of " + acme.Identity() + " and " + other.Identity()},
	} {
		f := newFilesFleet(&boot, onBroker)
		version := recordFiles(t, f.records, tc.record)
		e := &Engine{id: "node-a", boot: &boot, backends: &Backends{Fleet: f.records}}
		for _, check := range []bool{true, false} {
			out, err := e.FleetSettings().GiveUp(t.Context(), tc.store, check)
			var not *StoreNotLeft
			if !errors.As(err, &not) || not.Store != tc.store || not.Why != tc.why || (out.Store == tc.store) != tc.known || out.Again || out.Files != "" {
				t.Errorf("%s: it answers %+v, %v; want %q", name, out, err, tc.why)
			}
		}
		if at, _ := f.at(t); at.Version != version {
			t.Errorf("%s: the record is another by now: %+v", name, at)
		}
	}
	f := newFilesFleet(&boot, onBroker)
	e := &Engine{id: "node-a", boot: &boot, backends: &Backends{Fleet: nowhere{f.records}}}
	if _, err := e.FleetSettings().GiveUp(t.Context(), acme.Identity(), false); !errors.Is(err, ErrFleetSettingsUnread) {
		t.Errorf("where nobody can tell where the files are it answers %v", err)
	}
}

// WHAT IS LOST BY IT IS SAID BEFOREHAND, as far as this node can tell: how many files the store that new ones go into lacks, and one of them by its name.
// It says that it can't tell where it reads not every row, hasn't got that store open, or gets no answer of it in time, for all of them or for one, and
// never that none is lost by a guess.
//
// Mutations: say that none is lost where rows are unread, or where the store didn't answer for one; count that one; leave out that it is at least so many;
// wait for a store that hangs for longer than is said, or say what a context's end is called.
func TestWhatIsLostWithoutAStoreIsSaid(t *testing.T) {
	t.Parallel()
	const lacking, untold = "Not in the broker's own bucket yet: ", "How many files aren't in the broker's own bucket yet can't be told: "
	boot, acme := testBootstrap(t), bucketNamed("acme")
	for name, tc := range map[string]struct {
		lacks, silent             int // how many of the three files aren't in the broker's bucket, and for how many more it gives no answer
		unread, shut, gone, hangs bool
		says                      string // with … for what is somebody else's word
	}{
		"none":                     {says: "Every file that the company's records name is in the broker's own bucket already, so none is lost."},
		"one":                      {lacks: 1, says: lacking + "1 file that the company's records name, ONE among them." + acmeAsked},
		"two":                      {lacks: 2, says: lacking + "2 files that the company's records name, ONE among them." + acmeAsked},
		"two that it can read of":  {lacks: 2, unread: true, says: lacking + "at least 2 files that the company's records name, ONE among them." + acmeAsked},
		"none that it can read of": {unread: true, says: untold + "this node can't read every row that names a file." + acmeAsked},
		"with that one not open":   {shut: true, says: untold + "this node doesn't reach it." + acmeAsked},
		"with no answer of it":     {gone: true, says: untold + "…gave no answer that finished with any object." + acmeAsked},
		"with none in time":        {hangs: true, says: untold + "to find it out takes longer than 10s." + acmeAsked},
		"with none for one":        {silent: 1, says: untold + "it doesn't answer for ONE." + acmeAsked},
		"one, with none for two":   {lacks: 1, silent: 2, says: lacking + "at least 1 file that the company's records name, ONE among them." + acmeAsked},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				f, into := newFilesFleet(&boot, acme, onBroker), &goneStore{}
				into.Backend, f.stores[1].Backend = f.stores[1].Backend, into
				record, cant := inStores(t, onBroker, acme), []config.StoreObjects(nil)
				if tc.shut {
					cant = []config.StoreObjects{onBroker}
				} else {
					recordFiles(t, f.records, record)
				}
				e := f.engine(t, "node-a", cant)
				if !tc.shut {
					for _, content := range []string{"a", "b", "c"} {
						f.keeps(t, e, content)
					}
				}
				refs := collect.References{f.company}
				if tc.unread {
					refs = append(refs, &partly{})
				}
				d, err := e.filesMoveOver(refs, nil)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(d.mover.End)
				e.objects.mover = d
				lost, silent := f.company.files[:tc.lacks], f.company.files[tc.lacks:tc.lacks+tc.silent]
				for _, file := range lost {
					if err = into.Delete(t.Context(), file.Object.Key.Name()); err != nil {
						t.Fatal(err)
					}
				}
				for _, file := range silent {
					into.silent = append(into.silent, file.Object.Key.Name())
				}
				if tc.lacks == 0 {
					lost = silent
				}
				could := []string{tc.says} // by each file that it may name
				for _, file := range lost {
					could = append(could, strings.Replace(tc.says, "ONE", fmt.Sprintf("%q", file.NamedBy), 1))
				}
				if tc.shut {
					recordFiles(t, f.records, record)
				}
				into.gone.Store(tc.gone)
				into.hangs = tc.hangs
				began := time.Now()
				out, err := e.FleetSettings().GiveUp(t.Context(), acme.Identity(), true)
				if took := time.Since(began); took > filesCheckWait {
					t.Errorf("whoever asks waits %s for it, want %s at most", took, filesCheckWait)
				}
				if err != nil || !slices.ContainsFunc(could, func(says string) bool {
					before, after, open := strings.Cut(says, "…")
					return out.Files == says || open && strings.HasPrefix(out.Files, before) && strings.HasSuffix(out.Files, after)
				}) {
					t.Errorf("it says\n%s (%v), want\n%s", out.Files, err, tc.says)
				}
			})
		})
	}
}

// overtaken is a fleet in which somebody else's write of where the files are comes first, so many times, or which doesn't answer for one.
type overtaken struct {
	sharedFleet
	times int
	lost  error
}

func (o *overtaken) SetObjectBackends(ctx context.Context, b coord.ObjectBackends) (coord.ObjectBackends, bool, error) {
	if o.times > 0 {
		o.times--
		held, _, err := o.sharedFleet.ObjectBackends(ctx)
		held.Closed = true
		if err == nil {
			_, _, err = o.sharedFleet.SetObjectBackends(ctx, held)
		}
		if err != nil {
			return coord.ObjectBackends{}, false, err
		}
	}
	if o.lost != nil {
		return coord.ObjectBackends{}, false, o.lost
	}
	return o.sharedFleet.SetObjectBackends(ctx, b)
}

// WHAT SOMEBODY ELSE WROTE OF THE FILES MEANWHILE STANDS: the store is given up in the record as it is by then, for a few such writes, and after that
// whoever asked hears that it moved on. A write without an answer may have been made, and is said to be neither.
//
// Mutations: write over the other's; try once, or for ever; take no answer for done.
func TestAStoreIsGivenUpInTheRecordAsItIsByThen(t *testing.T) {
	t.Parallel()
	boot, acme := testBootstrap(t), bucketNamed("acme")
	for name, tc := range map[string]struct {
		times      int
		lost, ends error
	}{
		"nobody else writes":     {},
		"one came first":         {times: 1},
		"one comes first always": {times: recordTries, ends: ErrFleetSettingsMoved},
		"no answer":              {lost: coord.ErrUnavailable, ends: ErrFleetSettingsUnanswered},
	} {
		f := newFilesFleet(&boot, onBroker, acme)
		recordFiles(t, f.records, inStores(t, onBroker, acme))
		e := f.engine(t, "node-a", nil)
		e.backends.Fleet = &overtaken{f.records, tc.times, tc.lost}
		_, err := e.FleetSettings().GiveUp(t.Context(), acme.Identity(), false)
		if at, _ := f.at(t); !errors.Is(err, tc.ends) || at.Also[0].GivenUp != (tc.ends == nil) || at.Closed != (tc.times > 0) {
			t.Errorf("%s: it ends with %v, and the record is %+v", name, err, at)
		}
	}
}

// HOW A STORE IS GIVEN UP IS SAID WHOLE beside whatever the files wait for, however long that is or the store's name, as a command that a shell takes.
//
// Mutations: cut the end off; leave a name out that has the room; say it where no store is silent.
func TestHowAStoreIsGivenUpIsSaidWhole(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("why ", coord.MaxFilesMoveWaitsBytes)
	for _, tc := range []struct{ why, silent, ends string }{
		{"why", "", "why"},
		{long, "", "…"},
		{"why", "nats", "why. If nats is gone for good, `crewlet objects give-up nats` has them go on without it"},
		{long, "s3:https://a.example/b/", "…. If s3:https://a.example/b/ is gone for good, `crewlet objects give-up s3:https://a.example/b/` has them go on without it"},
		{long, "s3:https://a.example/b/c d/", "…. If s3:https://a.example/b/c d/ is gone for good, `crewlet objects give-up 's3:https://a.example/b/c d/'` " +
			"has them go on without it"},
		{long, "s3:https://a.example/b/" + strings.Repeat("c/", coord.MaxFilesMoveWaitsBytes/4), "…. If that store is gone for good, `crewlet objects " +
			"give-up` has them go on without it"},
	} {
		got := filesWait(move.Progress{Step: move.Step{Waits: tc.why, Silent: tc.silent}})
		if !strings.HasPrefix(got, "why") || !strings.HasSuffix(got, tc.ends) || coord.TextBytes(got) > coord.MaxFilesMoveWaitsBytes {
			t.Errorf("without %.40q it is said in %d bytes that %s", tc.silent, len(got), got)
		}
	}
}
