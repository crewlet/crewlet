package modulecatalog_test

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"testing/synctest"
	"time"

	"github.com/crewlet/crewlet/internal/module/modulecatalog"
	"github.com/crewlet/crewlet/internal/module/pack"
	"github.com/crewlet/crewlet/internal/module/registry"
)

var tuesday = monday.AddDate(0, 0, 1)

// lastList is the catalog of folder from the day before: made, published and read again.
func lastList(t *testing.T, s *shelf, folder fstest.MapFS) *modulecatalog.Index {
	t.Helper()
	index, err := modulecatalog.Build(t.Context(), folder, s, programs{}, monday, modulecatalog.Options{})
	if err != nil {
		t.Fatal(err)
	}
	public, private := newKey(t)
	s.keeps(t, index, private)
	last, err := reader(t, s, public).Index(t.Context(), func(line string) { t.Error(line) })
	if err != nil || !reflect.DeepEqual(last, index) {
		t.Fatalf("it reads as\n%+v\nand was made as\n%+v: %v", last, index, err)
	}
	return last
}

// twoFaced is a registry that says with find whether it has a package, and answers the
// first fetches with fetch, one after another, before it has what the shelf has.
type twoFaced struct {
	*shelf
	find  error
	fetch []error
}

func (f *twoFaced) Find(ctx context.Context, r registry.Reference, digest string) error {
	return cmp.Or(f.find, f.shelf.Find(ctx, r, digest))
}

func (f *twoFaced) Fetch(ctx context.Context, r registry.Reference, digest string) ([]byte, error) {
	if len(f.fetch) > 0 {
		no := f.fetch[0]
		if f.fetch = f.fetch[1:]; no != nil {
			return nil, no
		}
	}
	return f.shelf.Fetch(ctx, r, digest)
}

// told keeps what a build says it did, a line each.
type told []string

func (l *told) log(line string) { *l = append(*l, line) }

// versions are those the list has of its one module, in its order.
func versions(x *modulecatalog.Index) (all []string) {
	for _, e := range x.Modules {
		for _, v := range e.Versions {
			all = append(all, v.Version)
		}
	}
	return all
}

// WHAT THE LAST LIST SAYS OF A VERSION STANDS, and the list is the one that reading every
// package again makes, whatever became of the newest.
func TestOnlyWhatIsNewIsRead(t *testing.T) {
	t.Parallel()
	s := newShelf()
	old, now, next := s.published(t, "1.4.0", "title: Acme Tracker", "title: Old Tracker"), s.published(t, "1.5.0"),
		s.published(t, "1.6.0", "title: Acme Tracker", "title: New Tracker")
	moved := strings.Repeat("0", 64)
	last := lastList(t, s, catalog("1.4.0", old, "1.5.0", now))
	for name, c := range map[string]struct {
		listed []string
		gone   string
		read   told
	}{
		"nothing changed":     {[]string{"1.4.0", old, "1.5.0", now}, "", nil},
		"a new version":       {[]string{"1.4.0", old, "1.5.0", now, "1.6.0", next}, "", told{"read tracker 1.6.0"}},
		"the newest delisted": {[]string{"1.4.0", old}, "", told{"read tracker 1.4.0"}},
		"an older delisted":   {[]string{"1.5.0", now}, "", nil},
		"the newest gone": {[]string{"1.4.0", old, "1.5.0", now}, now,
			told{"read tracker 1.4.0", "left out tracker 1.5.0: " + registry.ErrNotFound.Error() + " with the digest " + now}},
		"the new one gone": {[]string{"1.4.0", old, "1.5.0", now, "1.6.0", "sha256:" + moved}, "",
			told{"left out tracker 1.6.0: " + registry.ErrNotFound.Error() + " with the digest sha256:" + moved}},
		"all of them gone": {[]string{"1.6.0", "sha256:" + moved}, "",
			told{"left out tracker 1.6.0: " + registry.ErrNotFound.Error() + " with the digest sha256:" + moved}},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				from := &shelf{files: map[string][]byte{}}
				for digest, file := range s.files {
					if digest != c.gone {
						from.files[digest] = file
					}
				}
				var all, some told
				whole, err := modulecatalog.Build(t.Context(), catalog(c.listed...), from, programs{}, tuesday,
					modulecatalog.Options{LeaveOut: true, Log: all.log})
				if err != nil {
					t.Fatal(err)
				}
				from.fetched = 0
				index, err := modulecatalog.Build(t.Context(), catalog(c.listed...), from, programs{}, tuesday,
					modulecatalog.Options{Last: last, LeaveOut: true, Log: some.log})
				if err != nil {
					t.Fatal(err)
				}
				if !reflect.DeepEqual(index, whole) {
					t.Errorf("the list is\n%+v\nand read anew\n%+v", index, whole)
				}
				slices.Sort(some)
				want := slices.Sorted(slices.Values(c.read))
				if !slices.Equal(some, want) {
					t.Errorf("it says %q, want %q", some, want)
				}
				if c.read == nil && from.fetched != 0 {
					t.Errorf("it fetched %d packages", from.fetched)
				}
			})
		})
	}
}

// A FILE CHANGES ONLY WITH WHAT IT SAYS, whenever and however the list was made, so that a
// catalog sends no more than what is new.
func TestTheSameModuleIsTheSameFiles(t *testing.T) {
	t.Parallel()
	s := newShelf()
	_, private := newKey(t)
	folder := catalog("1.5.0", s.published(t, "1.5.0"), "1.4.0", s.published(t, "1.4.0"))
	last := lastList(t, s, folder)
	index, err := modulecatalog.Build(t.Context(), folder, s, programs{}, tuesday, modulecatalog.Options{Last: last})
	if err != nil {
		t.Fatal(err)
	}
	was, is := apart(t, last, private), apart(t, index, private)
	if !reflect.DeepEqual(was.Files, is.Files) || slices.Equal(was.List, is.List) {
		t.Errorf("a day later the files are\n%s\nand were\n%s", is.Files, was.Files)
	}
}

// ONE MODULE WHOSE FILES CAN'T BE READ is read from its packages again, and no other is.
func TestAModuleWithoutItsFilesIsReadAnew(t *testing.T) {
	t.Parallel()
	s := newShelf()
	public, private := newKey(t)
	folder := catalog("1.5.0", s.published(t, "1.5.0"))
	index, err := modulecatalog.Build(t.Context(), folder, s, programs{}, monday, modulecatalog.Options{})
	if err != nil {
		t.Fatal(err)
	}
	s.keeps(t, index, private)
	delete(s.files, pack.Digest(apart(t, index, private).Files[0].Details))
	var said told
	last, err := reader(t, s, public).Index(t.Context(), said.log)
	if err != nil || len(last.Modules) != 0 || len(said) != 1 || !strings.HasPrefix(said[0], "nothing is taken over of tracker: ") {
		t.Fatalf("%v, %+v, and says %q", err, last, said)
	}
	again, err := modulecatalog.Build(t.Context(), folder, s, programs{}, monday, modulecatalog.Options{Last: last, Log: said.log})
	if err != nil || !reflect.DeepEqual(again, index) || said[len(said)-1] != "read tracker 1.5.0" {
		t.Errorf("%v, %+v, and says %q", err, again, said)
	}
}

// A VERSION UNDER ANOTHER DIGEST is another package, which the last list has no word on.
func TestAnotherDigestIsReadAnew(t *testing.T) {
	t.Parallel()
	s := newShelf()
	old, now := s.published(t, "1.4.0"), s.published(t, "1.5.0")
	last := lastList(t, s, catalog("1.4.0", old, "1.5.0", now))
	_, err := modulecatalog.Build(t.Context(), catalog("1.5.0", now, "1.4.0", now), s, programs{}, tuesday, modulecatalog.Options{Last: last, LeaveOut: true})
	if err == nil || !strings.Contains(err.Error(), "version 1.4.0: the package says it is tracker 1.5.0") {
		t.Errorf("it says %v", err)
	}
}

// A LIST WITHOUT WHAT IS GONE: one that is gone for good is waited for once, and takes
// nothing from one that the registry had lost for a moment.
func TestWhatIsGoneKeepsNothingElseFromTheList(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s := newShelf()
		folder := catalog("1.6.0", "sha256:"+strings.Repeat("0", 64), "1.5.0", s.published(t, "1.5.0"), "1.4.0", s.published(t, "1.4.0"))
		from, began := &flaky{shelf: s, says: registry.ErrNotFound, away: 5}, time.Now()
		index, err := modulecatalog.Build(t.Context(), folder, from, programs{}, monday, modulecatalog.Options{LeaveOut: true})
		if err != nil {
			t.Fatal(err)
		}
		if got := versions(index); !slices.Equal(got, []string{"1.5.0", "1.4.0"}) {
			t.Errorf("the list has %q", got)
		}
		if waited := time.Since(began); waited != time.Minute {
			t.Errorf("it waited %s", waited)
		}
	})
}

// NO ANSWER IS NO WORD ON A PACKAGE: what the last list says of it stands.
func TestARegistryThatIsAwayTakesNothingOffTheList(t *testing.T) {
	t.Parallel()
	s := newShelf()
	folder := catalog("1.5.0", s.published(t, "1.5.0"), "1.4.0", s.published(t, "1.4.0"))
	last, down := lastList(t, s, folder), errors.New("the registry answered 503")
	s.away = down
	for name, from := range map[string]modulecatalog.Packages{
		"to every question":       s,
		"after it said not found": &twoFaced{shelf: s, find: registry.ErrNotFound},
	} {
		synctest.Test(t, func(t *testing.T) {
			index, err := modulecatalog.Build(t.Context(), folder, from, programs{}, tuesday, modulecatalog.Options{Last: last, LeaveOut: true})
			if err != nil || !reflect.DeepEqual(index.Modules, last.Modules) {
				t.Errorf("away %s: it says %v, and lists %+v", name, err, index)
			}
		})
	}
}

// THE NEXT ONE DOWN IS ASKED FOR AGAIN TOO, where the newest is gone and a page needs its
// words: a moment's not found takes no module off the list.
func TestAMomentTakesNothingOffTheList(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s := newShelf()
		newest := s.published(t, "1.5.0")
		folder := catalog("1.5.0", newest, "1.4.0", s.published(t, "1.4.0"))
		last := lastList(t, s, folder)
		delete(s.files, newest)
		not := registry.ErrNotFound
		from := &twoFaced{shelf: s, fetch: []error{not, not, not, not, not}}
		index, err := modulecatalog.Build(t.Context(), folder, from, programs{}, tuesday, modulecatalog.Options{Last: last, LeaveOut: true})
		if err != nil || !slices.Equal(versions(index), []string{"1.4.0"}) {
			t.Errorf("it says %v, and lists %+v", err, index)
		}
	})
}

// A BUILD THAT WAS CUT OFF makes no list, and least of all one without what it had no time for.
func TestABuildThatIsCutOffMakesNoList(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s := newShelf()
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		folder := catalog("1.5.0", "sha256:"+strings.Repeat("0", 64), "1.4.0", s.published(t, "1.4.0"))
		if index, err := modulecatalog.Build(ctx, folder, s, programs{}, monday, modulecatalog.Options{LeaveOut: true}); !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("it says %v, and lists %+v", err, index)
		}
	})
}

// WHOEVER SIGNS A LIST OPENS NO PACKAGE, and takes from the file only what the folder has
// too. When the list was made is the signer's to say.
func TestAListIsSignedOnlyAsTheFolderHasIt(t *testing.T) {
	t.Parallel()
	s := newShelf()
	folder := catalog("1.5.0", s.published(t, "1.5.0"), "1.4.0", s.published(t, "1.4.0"))
	index, err := modulecatalog.Build(t.Context(), folder, s, programs{}, monday.AddDate(99, 0, 0), modulecatalog.Options{})
	if err != nil {
		t.Fatal(err)
	}
	file, err := json.Marshal(index)
	if err != nil {
		t.Fatal(err)
	}
	got, err := modulecatalog.Unsigned(file, folder, tuesday)
	if err != nil {
		t.Fatal(err)
	}
	if !got.IssuedAt.Equal(tuesday) || !reflect.DeepEqual(got.Modules, index.Modules) {
		t.Errorf("it is\n%+v\nof %s, and was made as\n%+v", got.Modules, got.IssuedAt, index.Modules)
	}
	for says, spoil := range map[string]func(*modulecatalog.Index){
		`lists no module named "notes"`:         func(x *modulecatalog.Index) { x.Modules[0].Name = "notes" },
		`its publisher is "Acme", and "Evil"`:   func(x *modulecatalog.Index) { x.Modules[0].Publisher = "Evil" },
		`it doesn't list "1.5.0" of 2026-12-14`: func(x *modulecatalog.Index) { x.Modules[0].Versions[0].Digest = x.Modules[0].Versions[1].Digest },
		`at "registry.example.com/evil/tracker"`: func(x *modulecatalog.Index) {
			x.Modules[0].Versions[0].Source = "registry.example.com/evil/tracker"
		},
		`it doesn't list "1.5.0" of 2026-12-15`: func(x *modulecatalog.Index) {
			x.Modules[0].Versions[0].Published = x.Modules[0].Versions[0].Published.AddDate(0, 0, 1)
		},
		`it doesn't list "9.9.9"`:     func(x *modulecatalog.Index) { x.Modules[0].Versions[0].Version = "9.9.9" },
		"is in format 99 on the list": func(x *modulecatalog.Index) { x.Modules[0].Versions[0].Format = 99 },
		"is not one line":             func(x *modulecatalog.Index) { x.Modules[0].Title = "x\n::error::forged" },
		"the list is empty":           func(x *modulecatalog.Index) { x.Modules = nil },
		"in another order":            func(x *modulecatalog.Index) { slices.Reverse(x.Modules[0].Versions) },
		"to be listed once": func(x *modulecatalog.Index) {
			x.Modules[0].Versions = append(x.Modules[0].Versions[:1:1], x.Modules[0].Versions...)
		},
		`is offered asks for, and no other's: "1.5.0"`: func(x *modulecatalog.Index) { x.Modules[0].Versions[0].Asks = nil },
		`is offered asks for, and no other's: "1.4.0"`: func(x *modulecatalog.Index) {
			x.Modules[0].Versions[1].Asks = x.Modules[0].Versions[0].Asks
		},
		"listed twice":              func(x *modulecatalog.Index) { x.Modules = append(x.Modules, x.Modules[0]) },
		"needs a name, a title":     func(x *modulecatalog.Index) { x.Modules[0].Title = "" },
		"the list needs its format": func(x *modulecatalog.Index) { x.Format++ },
		"is not on the list, which ha": func(x *modulecatalog.Index) {
			had := x.Modules[0].Versions
			had[1].Asks, x.Modules[0].Versions = had[0].Asks, had[1:]
		},
	} {
		var spoiled modulecatalog.Index
		if err := json.Unmarshal(file, &spoiled); err != nil {
			t.Fatal(err)
		}
		spoil(&spoiled)
		changed, err := json.Marshal(spoiled)
		if err != nil {
			t.Fatal(err)
		}
		got, err := modulecatalog.Unsigned(changed, folder, tuesday)
		if err == nil {
			err = got.Whole(folder, "Acme")
		}
		if err == nil || !strings.Contains(err.Error(), says) {
			t.Errorf("a list changed so that it should say %q says %v", says, err)
		}
	}
	// The same day said from elsewhere is signed as the folder says it.
	elsewhere := strings.ReplaceAll(string(file), "2026-12-14T00:00:00Z", "2026-12-13T12:00:00-12:00")
	if got, err := modulecatalog.Unsigned([]byte(elsewhere), folder, tuesday); err != nil || elsewhere == string(file) || !reflect.DeepEqual(got.Modules, index.Modules) {
		t.Errorf("a day said from elsewhere: %v, %+v", err, got)
	}
	for says, file := range map[string]string{
		"something follows it": string(file) + "{}",
		"unknown field":        strings.Replace(string(file), `"format"`, `"flavour":1,"format"`, 1),
		"is no list":           "",
	} {
		if _, err := modulecatalog.Unsigned([]byte(file), folder, tuesday); err == nil || !strings.Contains(err.Error(), says) {
			t.Errorf("a file that should say %q says %v", says, err)
		}
	}
}

// WHAT THE CHECK OF A PACKAGE LETS THROUGH, SIGNING DOES TOO: a licence is its author's file,
// and whatever its first line holds may not keep the list from everybody.
func TestALicenceOfAnyFirstLineIsSigned(t *testing.T) {
	t.Parallel()
	definition, err := os.ReadFile("../testdata/tracker.yaml")
	if err != nil {
		t.Fatal(err)
	}
	for licence, named := range map[string]string{
		"\n  Apache License\tVersion 2.0\r\nmore": "Apache License Version 2.0",
		"MIT\rCopyright\rmore":                    "MIT",
		"\x1b[1mMIT\u0085License\n":               "[1mMIT License",
	} {
		s := newShelf()
		folder := catalog("1.4.0", s.packed(t, "1.4.0", pack.Files{Definition: definition, Licence: []byte(licence)}))
		index, err := modulecatalog.Build(t.Context(), folder, s, programs{}, monday, modulecatalog.Options{})
		if err != nil {
			t.Fatal(err)
		}
		file, err := json.Marshal(index)
		if err != nil {
			t.Fatal(err)
		}
		if got, err := modulecatalog.Unsigned(file, folder, tuesday); err != nil || got.Modules[0].Licence != named {
			t.Errorf("%q: %v, signed as %+v, want %q", licence, err, got, named)
		}
	}
}

// A LIST NO ENGINE COULD FETCH takes no other's place: signing writes some letters longer
// than they were.
func TestAListPastWhatAnEngineFetchesIsNotSigned(t *testing.T) {
	t.Parallel()
	s := newShelf()
	_, private := newKey(t)
	index := lastList(t, s, catalog("1.4.0", s.published(t, "1.4.0")))
	index.Modules[0].Readme = strings.Repeat("<", pack.MaxArchive/6)
	if _, err := modulecatalog.Seal(index, private); err == nil || !strings.Contains(err.Error(), "32768 KB is the most an engine fetches") {
		t.Errorf("signing says %v", err)
	}
}

func TestAListIsWholeWithEveryVersionOfThePublishers(t *testing.T) {
	t.Parallel()
	s := newShelf()
	folder := catalog("1.5.0", s.published(t, "1.5.0"), "1.4.0", s.published(t, "1.4.0"))
	index, err := modulecatalog.Build(t.Context(), folder, s, programs{}, monday, modulecatalog.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if err := index.Whole(folder, "Acme"); err != nil {
		t.Errorf("a whole list: %v", err)
	}
	if err := index.Whole(folder, "Acmee"); err == nil || !strings.Contains(err.Error(), `lists nothing of "Acmee"`) {
		t.Errorf("a publisher nobody knows: %v", err)
	}
	index.Modules = nil
	if err := index.Whole(folder, "Acme"); err == nil || strings.Count(err.Error(), "is not on the list") != 2 {
		t.Errorf("an empty list: %v", err)
	}
}
