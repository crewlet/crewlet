package main

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/crewlet/crewlet/internal/api"
	"github.com/crewlet/crewlet/internal/engine"
)

// aStoreNamed is a store as the fleet names it, which a shell takes as it stands, and aSpacedStore one that it doesn't.
const (
	aStoreNamed  = "s3:https://s3.example.com/files/"
	aSpacedStore = "s3:https://s3.example.com/files/our files/"
)

// fakeStores is a node that gives object stores up, with the ENGINE'S OWN shapes: what it comes to is an [engine.StoreGivenUp], where the files are an
// [engine.FilesSaid], and a refusal api.RenderGiveUpRefusal's.
type fakeStores struct {
	says   engine.StoreGivenUp
	files  *engine.FilesSaid
	refuse error
	silent bool // it takes the request, and nobody hears of it

	mu    sync.Mutex
	asked []string // each request
}

func (f *fakeStores) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.asked = append(f.asked, r.Method+" "+r.URL.RequestURI())
	switch {
	case r.Method == http.MethodGet:
		_ = json.NewEncoder(w).Encode(map[string]any{"settings": []any{}, "files": f.files})
	case f.silent:
		panic(http.ErrAbortHandler)
	case f.refuse != nil:
		api.RenderGiveUpRefusal(f.refuse).Write(w)
	default:
		w.WriteHeader(http.StatusAccepted)
		_ = json.NewEncoder(w).Encode(f.says)
	}
}

// goesOut is the node, served, and the configuration that names it.
func (f *fakeStores) goesOut(t *testing.T) (conf string) {
	t.Helper()
	server := httptest.NewServer(asEngine(f))
	t.Cleanup(server.Close)
	return bootstrapForURL(t, server.URL)
}

// A STORE IS LOOKED AT BEFORE IT IS GIVEN UP: until it is named twice the engine is only asked what becomes of the files, that is said, and the command
// fails, since nothing was done. Whoever is to repeat it can paste what the command says into a shell.
//
// Mutations: drop dry_run where nothing is confirmed, or end well then; take another store's name for this one's; say the store as no shell takes it; call
// one that was given up before a new one.
func TestAStoreIsLookedAtBeforeItIsGivenUp(t *testing.T) {
	t.Parallel()
	const files = "Not in the broker's own bucket yet: 1 file."
	node := &fakeStores{says: engine.StoreGivenUp{Store: aStoreNamed, Files: files}}
	conf := node.goesOut(t)
	for store, asks := range map[string]string{
		aStoreNamed:  "run this again with -confirm s3:https://s3.example.com/files/",
		aSpacedStore: "run this again with -confirm 's3:https://s3.example.com/files/our files/'",
	} {
		if out, _, err := cli(t, "objects", "give-up", store, conf); err == nil || !strings.HasSuffix(err.Error(), asks) || out != files+"\n" {
			t.Errorf("giving %s up without confirming it = %v, printed %q; want what it comes to, and %q", store, err, out, asks)
		}
	}
	node.mu.Lock()
	node.asked = nil
	node.mu.Unlock()
	if _, _, err := cli(t, "objects", "give-up", aStoreNamed, conf, "-confirm", "nats"); err == nil || !strings.Contains(err.Error(), "-confirm names nats") {
		t.Errorf("another store's name confirms this one's: %v", err)
	}
	out, _, err := cli(t, "objects", "give-up", aStoreNamed, conf, "-confirm", aStoreNamed)
	if want := "The company's files go on without " + aStoreNamed + ". " + files + "\n`crewlet fleet settings` says how far they are.\n"; err != nil || out != want {
		t.Errorf("giving it up = %v, printed %q, want %q", err, out, want)
	}
	const once, checks = "POST /objects/give-up?confirm=s3%3Ahttps%3A%2F%2Fs3.example.com%2Ffiles%2F", "&dry_run=true"
	const store = "&store=s3%3Ahttps%3A%2F%2Fs3.example.com%2Ffiles%2F"
	node.says.Again = true
	for _, confirm := range [][]string{nil, {"-confirm", aStoreNamed}} {
		if out, _, err = cli(t, append([]string{"objects", "give-up", aStoreNamed, conf}, confirm...)...); err != nil ||
			out != aStoreNamed+" was given up already. "+files+"\n" {
			t.Errorf("one that was given up before, %v = %v, printed %q", confirm, err, out)
		}
	}
	if want := []string{once + store, once + checks + store, once + store}; !slices.Equal(node.asked, want) {
		t.Errorf("it asked\n%q\nwant\n%q", node.asked, want)
	}
}

// WHOEVER NAMES NO STORE READS WHICH THERE ARE, each as a shell takes it, and nothing is done.
//
// Mutations: name the one that new files go into; leave out that one was given up; end well; say none where nobody can tell.
func TestTheStoresThereAreToGiveUpAreNamed(t *testing.T) {
	t.Parallel()
	node := &fakeStores{}
	conf := node.goesOut(t)
	for _, tc := range []struct {
		files         *engine.FilesSaid
		printed, says string
	}{
		{&engine.FilesSaid{In: "nats", Also: []string{aStoreNamed, aSpacedStore}, GivenUp: []string{aStoreNamed}},
			"The company's files are on their way out of:\n  s3:https://s3.example.com/files/ (given up already)\n" +
				"  's3:https://s3.example.com/files/our files/'\n", errUnnamedStore.Error()},
		{&engine.FilesSaid{In: "nats", Also: []string{}, GivenUp: []string{}}, "",
			"there is no store to give up: the company's files are all in the fleet's own NATS bucket (OBJ_crewlet_files)"},
		{&engine.FilesSaid{}, "", "where the company's files are can't be told now: ask again in a moment"},
		{nil, "", "where the company's files are can't be told now: ask again in a moment"},
	} {
		node.files = tc.files
		out, usage, err := cli(t, "objects", "give-up", "-config", conf)
		if err == nil || err.Error() != tc.says || out != tc.printed || !strings.Contains(usage, objectsGiveUpUsage) {
			t.Errorf("of %+v = %v, printed %q; want %q and %q", tc.files, err, out, tc.says, tc.printed)
		}
	}
	for _, asked := range node.asked {
		if asked != "GET /fleet/settings?class=fleet" {
			t.Errorf("it asked %s", asked)
		}
	}
}

// WHAT KEEPS A STORE FROM BEING GIVEN UP IS PASSED ON, and one whose request got no answer may have been given up all the same: whoever asked is told how to
// find out. A check that got none did nothing, whatever became of it.
//
// Mutations: swallow the reason; say nothing where no answer came, or as much of a check.
func TestAStoreThatIsntGivenUpSaysWhy(t *testing.T) {
	t.Parallel()
	node := &fakeStores{refuse: &engine.StoreNotLeft{Store: aStoreNamed, Why: "the company's new files go there"}}
	conf := node.goesOut(t)
	if out, _, err := cli(t, "objects", "give-up", aStoreNamed, conf, "-confirm", aStoreNamed); err == nil ||
		!strings.Contains(err.Error(), "The company's new files go there.") || out != "" {
		t.Errorf("one that new files go into = %v, printed %q", err, out)
	}
	node.silent = true
	for _, confirm := range [][]string{nil, {"-confirm", aStoreNamed}} {
		var lost noAnswer
		_, said, err := cli(t, append([]string{"objects", "give-up", aStoreNamed, conf}, confirm...)...)
		if !errors.As(err, &lost) || strings.Contains(said, "`crewlet fleet settings` says") != (len(confirm) > 0) {
			t.Errorf("without an answer, %v = %v, and said %q", confirm, err, said)
		}
	}
}
