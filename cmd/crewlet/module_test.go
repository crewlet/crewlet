package main

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/crewlet/crewlet/internal/api/modulesapi"
	"github.com/crewlet/crewlet/internal/config"
	moduleasks "github.com/crewlet/crewlet/internal/module/asks"
	"github.com/crewlet/crewlet/internal/module/modulekeep"
	"github.com/crewlet/crewlet/internal/module/moduletest"
	"github.com/crewlet/crewlet/internal/module/pack"
	"github.com/crewlet/crewlet/internal/module/registry"
)

// moduleNode is a node that offers one module and records what it is asked.
type moduleNode struct {
	installed []modulesapi.Module
	offer     modulesapi.Offer

	looked  string
	handed  []byte
	patched string
	summary string

	// document is the company's settings, and matched the revision a change
	// says it was made to.
	document string
	matched  string
}

func (n *moduleNode) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	var answer any = struct{}{}
	switch r.Method + " " + r.URL.Path {
	case "GET /modules":
		answer = modulesapi.Installed{Modules: n.installed}
	case "POST /modules/look":
		n.looked, answer = string(body), n.offer
	case "POST /modules":
		n.handed, n.looked, answer = body, r.URL.RawQuery, n.offer
	case "GET /config":
		w.Header().Set("ETag", `"r7"`)
		answer = json.RawMessage(n.document)
	case "PATCH /config":
		n.patched, n.summary, n.matched = string(body), r.Header.Get("X-Summary"), r.Header.Get("If-Match")
	default:
		http.NotFound(w, r)
		return
	}
	_ = json.NewEncoder(w).Encode(answer)
}

// moduleCmd runs `crewlet module` against n, with what somebody types.
func moduleCmd(t *testing.T, n *moduleNode, typed string, args ...string) (string, error) {
	t.Helper()
	server := httptest.NewServer(asEngine(n))
	defer server.Close()
	var out, errs bytes.Buffer
	err := runModule(config.MapSource{apiTokenEnv: "t"}, append(args, "-api", server.URL), strings.NewReader(typed), &out, &errs)
	return out.String(), err
}

const trackerDigest = "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

func offeredTracker() modulesapi.Offer {
	a := moduleasks.Asks{Hosts: []string{"api.example.com", "<Site address>"}, Links: []string{"app.example.com"}, Secrets: []moduleasks.Secret{{Name: "key", Label: "API key"}, {Name: "token", Label: "Token", Agents: true, Optional: true}},
		SignIn: &moduleasks.SignIn{Label: "Sign in to Acme", Scopes: []string{"issues.read"}},
		Box:    []string{"TRACKER_TOKEN"}, Git: []string{"git.example.com"}, Events: []moduleasks.Event{{Did: "Somebody commented", Told: []string{"Answer the comment.", "You were named"}, Wakes: []string{"a"}}}, Servers: []string{"tracker"},
		Program: true, Accounts: true, AccountsChosen: true, Ends: true, Spend: &moduleasks.Spend{Label: "Ad account"}, Jobs: moduleasks.AllJobs, People: &moduleasks.People{Label: "Tracker user ID", Mention: "@[{id}]"},
		Trips: []moduleasks.Trip{{Name: "install", Label: "Install at Acme"}}, Runs: []moduleasks.Run{{Name: "anchor", Label: "Setup script"}, {Name: "key", Label: "Public key", Text: true}},
		Permissions: []moduleasks.Permission{{Name: "issues", Label: "Issues"}},
		Tools: []moduleasks.Tool{{Name: "comment", About: "Comment on an issue.", Writes: true}, {Name: "find", About: "Search."},
			{Name: "drop", About: "Delete a space.", Writes: true, Asks: moduleasks.AsksEach, From: "Admin"}},
		Checks: []moduleasks.Check{{Name: "issue_state", About: "The state of an issue."}},
		Atlas:  []moduleasks.AtlasPart{{Name: "sites", Label: "Sites", As: "acme"}}, Owns: []string{"domain"},
		Products: []moduleasks.Product{{Name: "tracker_forms", Title: "Acme Forms", Asks: moduleasks.Asks{Hosts: []string{"forms.example.com"},
			Tools: []moduleasks.Tool{{Name: "find", About: "Search the forms."}}}}}}
	by := "Acme"
	return modulesapi.Offer{New: a, Publisher: &by, Module: modulesapi.Module{Name: "tracker", Title: "Acme Tracker", Summary: "Tracks.",
		Version: "1.4.0", Source: "ghcr.io/acme/tracker", Digest: trackerDigest, Asks: a}}
}

// NOTHING IS INSTALLED BEFORE SOMEBODY SAW WHAT IT ASKS FOR AND SAID YES.
func TestAModuleIsInstalledOnlyOnAYes(t *testing.T) {
	t.Parallel()
	for _, typed := range []string{"", "\n", "n\n", "what\n"} {
		n := &moduleNode{offer: offeredTracker()}
		out, err := moduleCmd(t, n, typed, "add", "ghcr.io/acme/tracker")
		if err == nil || !strings.Contains(err.Error(), "nothing was changed") || n.patched != "" {
			t.Errorf("answering %q says %v and sends %q", typed, err, n.patched)
		}
		for _, want := range []string{"Made by Acme\n", "Sends requests to\n  api.example.com\n  the address you give as Site address\n", "Shows links to\n  app.example.com\n  Ask Crewlet may work on these sites in a person's browser",
			"API key, the company's\n", "Token, each agent's own. It can be left out.\n", "TRACKER_TOKEN",
			"Asks one person to sign in at Acme Tracker for the whole company\n  Sign in to Acme, which allows\n    issues.read\n  What is done there with it is done as that person.\n",
			"Gives access of its own at Acme Tracker to each agent you choose\n  The others work there with your company's account.\n  It turns that access off, or takes it away with the agent. Where you choose",
			"Signs each agent's git in to", "git.example.com",
			"comment: Comment on an issue.\n", "find: Search.\n",
			"drop: Delete a space. An administrator allows each call. Only from the access Admin up.\n",
			"issue_state: The state of an issue.", "Sites, as acme", "the deploy and dependency files of your repositories",
			"the company's own", "domain", "  Somebody commented. Answer the comment. You were named.\n",
			"Runs a program beside Crewlet, which can't read your files or secrets", "Cancels an agent's token at Acme Tracker once you turn the agent off or paste another",
			"Sends you to Acme Tracker to approve each agent", "Install at Acme", "Writes a script for you to run at Acme Tracker, which sets it up\n  Setup script\n  It runs with your own rights there.",
			"Gives you a text to paste at Acme Tracker, which sets it up\n  Public key\n  What you paste works there with your own rights. You see all of it first.",
			"Gives agents the tool sets\n  tracker\n  The tools there are their maker's, who can change them. With them an agent can make changes at Acme Tracker,", "Can be where your company's code lives", trackerDigest, "Lets agents ask to spend money at Acme Tracker\n  An administrator allows each call that does, within the two caps you set",
			"Can be your company's chat", "Reads threads for your agents", "Can be where your company's tasks are kept",
			"\nIf you also connect Acme Forms (tracker_forms)\n\nSends requests to\n  forms.example.com\n\nLets agents read with\n  find: Search the forms.\n",
			"Asks each of your people for\n  Tracker user ID\n  Agents name them there as @[{id}]\n", "Install Acme Tracker as tracker?"} {
			if !strings.Contains(out, want) {
				t.Errorf("it never shows %q:\n%s", want, out)
			}
		}
	}
	for _, args := range [][]string{{"add", "ghcr.io/acme/tracker"}, {"add", "ghcr.io/acme/tracker", "-yes"}} {
		n := &moduleNode{offer: offeredTracker()}
		out, err := moduleCmd(t, n, "y\n", args...)
		if err != nil || n.looked != `{"address":"ghcr.io/acme/tracker","as":""}` || n.summary != "Install Acme Tracker 1.4.0" ||
			n.patched != `{"modules":{"tracker":{"digest":"`+trackerDigest+`","source":"ghcr.io/acme/tracker","version":"1.4.0"}}}` {
			t.Errorf("%q: %v, looked at %s, sent %s as %q\n%s", args, err, n.looked, n.patched, n.summary, out)
		}
	}
}

func TestAnAddressToAddMayEndWithADigest(t *testing.T) {
	t.Parallel()
	const pinned = "ghcr.io/acme/tracker:1.4.0@" + trackerDigest
	n := &moduleNode{offer: offeredTracker()}
	if _, err := moduleCmd(t, n, "y\n", "add", pinned); err != nil || n.looked != `{"address":"`+pinned+`","as":""}` {
		t.Errorf("%v, looked at %s", err, n.looked)
	}
}

// ONE LINE FOR WHAT IS TRUE of it: whose account an agent works with, and whether somebody has
// to sign in, each said in other words where the answer is another.
func TestWhatIsAskedForIsSaidAsItIs(t *testing.T) {
	t.Parallel()
	const some, every, moves = "Gives access of its own at Acme to each agent you choose\n  The others work there with your company's account.",
		"Gives each agent you turn on access of its own at Acme\n  It turns", "Has agents work at Acme with your company's account until you give them access of their own\n  An agent"
	const asked, may = "Asks one person to sign in at Acme for the whole company\n  Sign in\n  What",
		"Lets one person sign in at Acme for the whole company\n  Sign in\n  Nobody has to. It does some of its work without.\n  What"
	all := []string{some, every, moves, asked, may}
	for want, now := range map[string]moduleasks.Asks{
		some:  {Accounts: true, AccountsChosen: true},
		every: {Accounts: true},
		moves: {AccountsChosen: true},
		asked: {SignIn: &moduleasks.SignIn{Label: "Sign in"}},
		may:   {SignIn: &moduleasks.SignIn{Label: "Sign in", Optional: true}},
	} {
		var out bytes.Buffer
		printAsks(&out, "Acme", now)
		for _, says := range all {
			if strings.Contains(out.String(), says) != (says == want) {
				t.Errorf("it says\n%s\nwant %q and none of the others", out.String(), want)
			}
		}
	}
}

func TestAPackageNobodyVouchesForSaysSo(t *testing.T) {
	t.Parallel()
	unlisted := ""
	for want, by := range map[string]*string{
		"It isn't in the catalog, so nobody says who made it.":             &unlisted,
		"The node can't read the catalog now, so nobody says who made it.": nil,
	} {
		var out bytes.Buffer
		if describe(&out, modulesapi.Offer{Publisher: by}, "tracker"); !strings.Contains(out.String(), want) {
			t.Errorf("it never says %q:\n%s", want, out.String())
		}
	}
}

// EVERYTHING A MODULE ASKS FOR IS PRINTED, each part by itself: one that is not would be
// agreed to unseen.
func TestEveryPartOfWhatAModuleAsksForIsPrinted(t *testing.T) {
	t.Parallel()
	whole := reflect.ValueOf(offeredTracker().New)
	var none bytes.Buffer
	describe(&none, modulesapi.Offer{}, "tracker")
	for i := range whole.NumField() {
		field := whole.Type().Field(i)
		if !field.IsExported() {
			continue
		}
		if whole.Field(i).IsZero() {
			t.Errorf("the offer that these tests print has no %s", field.Name)
			continue
		}
		var one moduleasks.Asks
		reflect.ValueOf(&one).Elem().Field(i).Set(whole.Field(i))
		var out bytes.Buffer
		describe(&out, modulesapi.Offer{New: one}, "tracker")
		if out.String() == none.String() {
			t.Errorf("what a module asks for as %s is never printed", field.Name)
		}
	}
}

// AN UPDATE SHOWS WHAT IT ADDS, and the same package again changes nothing.
func TestAnUpdateShowsWhatItAdds(t *testing.T) {
	t.Parallel()
	offer := offeredTracker()
	was := offer.Module
	was.Version, was.Digest = "1.3.0", "sha256:old"
	offer.Installed, offer.New = &was, moduleasks.Asks{Hosts: []string{"new.example.com"}}
	n := &moduleNode{offer: offer}
	out, err := moduleCmd(t, n, "yes\n", "add", "ghcr.io/acme/tracker:1.4.0")
	if err != nil || !strings.Contains(out, "Beyond what tracker 1.3.0 has") || !strings.Contains(out, "new.example.com") ||
		strings.Contains(out, "Search.") || n.summary != "Change tracker from 1.3.0 to 1.4.0" {
		t.Errorf("%v, %q\n%s", err, n.summary, out)
	}

	offer.New = moduleasks.Asks{}
	offer.Reworded = []moduleasks.Rewording{{Of: "find", Was: []string{"Look."}, Now: []string{"Search."}}}
	n = &moduleNode{offer: offer}
	if out, err = moduleCmd(t, n, "", "add", "ghcr.io/acme/tracker"); err != nil || n.patched == "" ||
		!strings.Contains(out, "It asks for nothing that tracker 1.3.0 doesn't have already") ||
		!strings.Contains(out, "was: Look.") || strings.Contains(out, "[y/N]") {
		t.Errorf("an update asking nothing new: %v, sent %q\n%s", err, n.patched, out)
	}

	elsewhere := was
	elsewhere.Source = "ghcr.io/other/tracker"
	offer.Installed = &elsewhere
	n = &moduleNode{offer: offer}
	if out, err = moduleCmd(t, n, "", "add", "ghcr.io/acme/tracker"); err == nil || n.patched != "" {
		t.Errorf("another publisher's, unasked: sent %q\n%s", n.patched, out)
	}

	offer.Installed = &offer.Module
	n = &moduleNode{offer: offer}
	if out, err = moduleCmd(t, n, "", "add", "ghcr.io/acme/tracker"); err != nil || n.patched != "" ||
		!strings.Contains(out, "already installed") {
		t.Errorf("the installed package again: %v, sent %q\n%s", err, n.patched, out)
	}
}

// UNDER ANOTHER NAME it is another installation, measured against what has that
// name now.
func TestAModuleIsInstalledUnderAnotherName(t *testing.T) {
	t.Parallel()
	offer := offeredTracker()
	other := offer.Module
	other.Name, other.Version, other.Digest = "second", "1.0.0", "sha256:old"
	offer.Module.Name, offer.Installed, offer.New = "second", &other, moduleasks.Asks{Box: []string{"SECOND"}}
	n := &moduleNode{offer: offer}
	out, err := moduleCmd(t, n, "y\n", "add", "ghcr.io/acme/tracker", "-name", "second")
	if err != nil || !strings.HasPrefix(n.patched, `{"modules":{"second":`) || n.looked != `{"address":"ghcr.io/acme/tracker","as":"second"}` ||
		!strings.Contains(out, "Change second from 1.0.0 to 1.4.0?") {
		t.Errorf("%v, sent %s\n%s", err, n.patched, out)
	}
}

// ONE WORD IS THE CATALOG'S.
func TestAModuleOfTheCatalogIsNamedInOneWord(t *testing.T) {
	t.Parallel()
	n := &moduleNode{offer: offeredTracker()}
	if _, err := moduleCmd(t, n, "y\n", "add", "tracker"); err != nil || n.looked != `{"as":"","name":"tracker"}` || n.patched == "" {
		t.Errorf("%v, looked at %s, sent %s", err, n.looked, n.patched)
	}
}

// A CATALOG'S FOLDER IS CHECKED WITHOUT ITS KEY, and nothing is published
// without it.
func TestACatalogIsPublishedOnlyWithItsKey(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	catalog := func(args ...string) error {
		return runModule(config.MapSource{}, append([]string{"catalog", dir}, args...), nil, io.Discard, io.Discard)
	}
	if err := catalog(); err != nil {
		t.Errorf("an empty catalog: %v", err)
	}
	list := filepath.Join(t.TempDir(), "list.json")
	if err := os.WriteFile(list, []byte(`{"format": 2, "modules": []}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := catalog("registry.example.com/acme/catalog", "-list", list); err == nil || !strings.Contains(err.Error(), catalogKeyEnv) {
		t.Errorf("without the key: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "tracker.yaml"), []byte("publisher: Acme\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := catalog(); err == nil || !strings.Contains(err.Error(), "tracker.yaml") {
		t.Errorf("an entry without an address: %v", err)
	}
}

// catalogShelf is a registry with files by their digests, and the list last published to it.
type catalogShelf struct {
	mu     sync.Mutex
	files  map[string][]byte
	list   []byte
	listed []string
	full   error
	login  registry.Login
	asked  int
}

func (s *catalogShelf) Fetch(_ context.Context, _ registry.Reference, digest string) ([]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.asked++
	if file, ok := s.files[digest]; ok {
		return file, nil
	}
	return nil, registry.ErrNotFound
}

func (s *catalogShelf) FetchWithin(ctx context.Context, r registry.Reference, digest string, _ int64) ([]byte, error) {
	return s.Fetch(ctx, r, digest)
}

func (s *catalogShelf) Find(context.Context, registry.Reference, string) error { return nil }

func (s *catalogShelf) Resolve(context.Context, registry.Reference) (string, error) {
	if s.list == nil {
		return "", registry.ErrNotFound
	}
	return pack.Digest(s.list), nil
}

func (s *catalogShelf) Replace(_ context.Context, _ registry.Reference, list []byte, login registry.Login) error {
	s.list, s.login, s.files[pack.Digest(list)] = list, login, list
	return nil
}

// ReplaceListed refuses what comes after the list, which names it.
func (s *catalogShelf) ReplaceListed(_ context.Context, r registry.Reference, details, logo []byte, _ registry.Login) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.list != nil {
		return errors.New("the list is out already")
	}
	s.files[pack.Digest(details)], s.files[pack.Digest(logo)] = details, logo
	s.listed = append(s.listed, r.String())
	return s.full
}

func (s *catalogShelf) Published(context.Context, registry.Reference, registry.Login) (string, error) {
	return pack.Digest(s.list), nil
}

// A LIST IS MADE WHERE NO KEY IS, AND SIGNED WHERE NO PACKAGE IS OPENED.
func TestAListIsMadeAndSignedApart(t *testing.T) {
	t.Parallel()
	const at = "registry.example.com/acme/catalog"
	archive, _, err := packed(trackerFolder(t))
	if err != nil {
		t.Fatal(err)
	}
	dir, file := t.TempDir(), filepath.Join(t.TempDir(), "list.json")
	entry := "publisher: Acme\nsource: registry.example.com/acme/tracker\nversions: {1.4.0: {published: 2026-12-14, digest: \"" + pack.Digest(archive) + "\"}}\n"
	if err := os.WriteFile(filepath.Join(dir, "tracker.yaml"), []byte(entry), 0o600); err != nil {
		t.Fatal(err)
	}
	public, private, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	key, err := x509.MarshalPKCS8PrivateKey(private)
	if err != nil {
		t.Fatal(err)
	}
	s := &catalogShelf{files: map[string][]byte{pack.Digest(archive): archive}}
	var list, said bytes.Buffer
	if err := runCatalog(config.MapSource{}, []string{dir, "-unsigned", "-since", at, "-all-of", "Acme"}, &list, &said, s); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"every version is read, since none can be taken over: ", "read tracker 1.4.0\n", "tracker: Acme Tracker, 1 versions"} {
		if !strings.Contains(said.String(), want) {
			t.Errorf("it does not say %q:\n%s", want, said.String())
		}
	}
	if err := os.WriteFile(file, list.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	s.asked = 0
	environ := config.MapSource{registryUserEnv: acme.User, registryTokenEnv: acme.Token,
		catalogKeyEnv: string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: key}))}
	// A version that the folder got since is named, and the list goes out without it.
	later := strings.Replace(entry, "versions: {", "versions: {1.5.0: {published: 2026-12-15, digest: \""+trackerDigest+"\"}, ", 1)
	if err := os.WriteFile(filepath.Join(dir, "tracker.yaml"), []byte(later), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := runCatalog(environ, []string{dir, at, "-list", file, "-all-of", "Acme"}, io.Discard, io.Discard, s); err == nil || s.list != nil {
		t.Errorf("a list without a version of Acme's: %v", err)
	}
	// No list goes out before every file that it names.
	s.full = errors.New("the registry is full")
	if err := runCatalog(environ, []string{dir, at, "-list", file}, io.Discard, io.Discard, s); !errors.Is(err, s.full) || s.list != nil {
		t.Errorf("without a module's files: %v", err)
	}
	s.full, s.listed = nil, nil
	// A module's files and the list can't have one name.
	if err := runCatalog(environ, []string{dir, at + ":tracker", "-list", file}, io.Discard, io.Discard, s); err == nil || !strings.Contains(err.Error(), "a module is named tracker") {
		t.Errorf("a list where a module's files go: %v", err)
	}
	said.Reset()
	if err := runCatalog(environ, []string{dir, at, "-list", file}, io.Discard, &said, s); err != nil || !strings.Contains(said.String(), "left out tracker 1.5.0: ") {
		t.Fatalf("%v, and says %q", err, said.String())
	}
	if s.asked != 0 {
		t.Errorf("signing fetched %d packages", s.asked)
	}
	if want := []string{at + ":tracker"}; !slices.Equal(s.listed, want) {
		t.Errorf("its files are at %q, want %q", s.listed, want)
	}
	index, err := published(t.Context(), at, []ed25519.PublicKey{public}, s, func(line string) { t.Error(line) })
	if err != nil || len(index.Modules) != 1 || index.Modules[0].Versions[0].Digest != pack.Digest(archive) || s.login != acme {
		t.Errorf("published %+v as %q: %v", index, s.login.User, err)
	}
}

func TestACatalogsFlagsThatDoNotGoTogetherAreRefused(t *testing.T) {
	t.Parallel()
	for args, says := range map[string]string{
		"":                              "name the folder",
		"dir example.com/a/b -unsigned": "-unsigned writes the list and publishes nothing",
		"dir -since example.com/a/b":    "-since goes with -unsigned",
		"dir -list list.json":           "an address and -list go together",
		"dir example.com/a/b":           "an address and -list go together",
		"dir -all-of Acme":              "-all-of goes with",
		"dir -list x example.com/a/b":   `"example.com/a/b" is one too many`,
		"dir example.com/a/b -list=":    "-list has an empty value",
		"dir -unsigned -all-of=":        "-all-of has an empty value",
	} {
		if err := runCatalog(config.MapSource{}, strings.Fields(args), io.Discard, io.Discard, &catalogShelf{}); err == nil || !strings.Contains(err.Error(), says) {
			t.Errorf("catalog %s says %v", args, err)
		}
	}
}

// WHAT THE NEW VERSION DOESN'T TAKE LEAVES WITH THE CHANGE, wherever the agent
// stands, and is asked about first, as is what stops the module from working.
func TestAnUpdateRemovesTheAnswersItNoLongerTakes(t *testing.T) {
	t.Parallel()
	offer := offeredTracker()
	was := offer.Module
	was.Version, was.Digest = "1.3.0", "sha256:old"
	offer.Installed, offer.New = &was, moduleasks.Asks{}
	offer.Stale = []modulesapi.Answer{{Connection: "tracker", Setting: "region", Label: "Region"},
		{Connection: "tracker", Agent: "ana", Setting: "nickname", Label: "Nickname"}}
	offer.Needed = []modulesapi.Answer{{Connection: "tracker", Setting: "plan", Label: "Plan"}}
	document := `{"roles":[{"handle":"rex","integrations":{"tracker":{"settings":{"nickname":"R"}}}}],"units":[{"id":"eng","children":[{"id":"web",` +
		`"roles":[{"handle":"ana","max":50000000,"integrations":{"tracker":{"enabled":true,"settings":{"nickname":"A","team":"x"}}}}]}]}]}`
	n := &moduleNode{offer: offer, document: document}
	out, err := moduleCmd(t, n, "n\n", "add", "ghcr.io/acme/tracker")
	if err == nil || n.patched != "" || !strings.Contains(out, "whose answers are removed\n  Region\n  Nickname, of ana\n") ||
		!strings.Contains(out, "until somebody fills these in\n  Plan\n") {
		t.Errorf("a no: %v, sent %q\n%s", err, n.patched, out)
	}
	want := `{"integrations":{"tracker":{"settings":{"region":null}}},"modules":{"tracker":{"digest":"` + trackerDigest +
		`","source":"ghcr.io/acme/tracker","version":"1.4.0"}},"units":[{"children":[{"id":"web","roles":[{"handle":"ana",` +
		`"integrations":{"tracker":{"enabled":true,"settings":{"team":"x"}}},"max":50000000}]}],"id":"eng"}]}`
	if out, err = moduleCmd(t, n, "y\n", "add", "ghcr.io/acme/tracker"); err != nil || n.patched != want || n.matched != `"r7"` {
		t.Errorf("a yes: %v, over %s sent\n%s\nwant\n%s\n%s", err, n.matched, n.patched, want, out)
	}

	// THE CONNECTION'S SPENDING CAPS stand beside its settings, and nothing else of either goes.
	caps := modulesapi.Answer{Connection: "tracker", Label: "Spending caps"}
	for want, stale := range map[string][]modulesapi.Answer{
		`{"integrations":{"tracker":{"settings":{"region":null},"spend":null}},"modules":`: {offer.Stale[0], caps},
		`{"integrations":{"tracker":{"spend":null}},"modules":`:                            {caps},
	} {
		spending := offer
		spending.Stale = stale
		n = &moduleNode{offer: spending}
		if out, err = moduleCmd(t, n, "y\n", "add", "ghcr.io/acme/tracker"); err != nil || !strings.HasPrefix(n.patched, want) || !strings.Contains(out, "\n  Spending caps\n") {
			t.Errorf("its spending caps: %v, sent\n%s\nwant\n%s\n%s", err, n.patched, want, out)
		}
	}

	// ONLY THE COMPANY'S OWN: no agent is sent, so none is written over.
	offer.Stale = offer.Stale[:1]
	n = &moduleNode{offer: offer}
	if _, err = moduleCmd(t, n, "y\n", "add", "ghcr.io/acme/tracker"); err != nil || strings.Contains(n.patched, "units") ||
		!strings.Contains(n.patched, `"region":null`) || n.matched != "" {
		t.Errorf("the company's alone: %v, over %q sent %s", err, n.matched, n.patched)
	}
}

func TestAModuleIsRemovedByName(t *testing.T) {
	t.Parallel()
	n := &moduleNode{installed: []modulesapi.Module{offeredTracker().Module}}
	if _, err := moduleCmd(t, n, "", "remove", "linear"); err == nil || n.patched != "" {
		t.Errorf("removing one nobody installed: %v, sent %q", err, n.patched)
	}
	if out, err := moduleCmd(t, n, "", "remove", "tracker"); err == nil || n.patched != "" {
		t.Errorf("removing without a yes: %v, sent %q\n%s", err, n.patched, out)
	}
	if out, err := moduleCmd(t, n, "y\n", "remove", "tracker"); err != nil || n.patched != `{"modules":{"tracker":null}}` ||
		n.summary != "Remove Acme Tracker 1.4.0" {
		t.Errorf("%v, sent %s as %q\n%s", err, n.patched, n.summary, out)
	}
	n = &moduleNode{installed: n.installed}
	n.installed[0].Connections = []string{"tracker", "tracker_eu"}
	if _, err := moduleCmd(t, n, "", "remove", "tracker", "-yes"); err == nil || n.patched != "" ||
		!strings.Contains(err.Error(), `"tracker" and "tracker_eu"`) {
		t.Errorf("removing a connected one: %v, sent %q", err, n.patched)
	}
	if out, err := moduleCmd(t, n, "", "list"); err != nil || !strings.Contains(out, "ghcr.io/acme/tracker") {
		t.Errorf("%v\n%s", err, out)
	}
}

// trackerFolder is a module as its author keeps it, a file of their own beside.
func trackerFolder(t *testing.T) string {
	t.Helper()
	definition, err := os.ReadFile("../../internal/module/testdata/tracker.yaml")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	for name, body := range map[string]string{pack.Definition: string(definition), pack.Logo: "<svg/>",
		pack.Readme: "# Tracker\n", pack.Licence: "MIT\n", "main.go": "package main\n"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestAPackedFolderIsWhatANodeTakes(t *testing.T) {
	t.Parallel()
	dir, to := trackerFolder(t), filepath.Join(t.TempDir(), "tracker.tar.gz")
	var out bytes.Buffer
	if err := runModule(config.MapSource{}, []string{"pack", dir, "-o", to}, nil, &out, io.Discard); err != nil {
		t.Fatal(err)
	}
	archive, err := os.ReadFile(to)
	if err != nil || !strings.Contains(out.String(), pack.Digest(archive)) {
		t.Fatalf("%v, printed %s", err, out.String())
	}
	for _, said := range []string{"What it asks a company for:\n\nSends requests to\n", "\n  mcp.tracker.example.com\n", "Holds these secrets\n  API key, the company's"} {
		if !strings.Contains(out.String(), said) {
			t.Errorf("its author isn't shown %q:\n%s", said, out.String())
		}
	}
	if _, d, _, err := (&modulekeep.Packages{Dir: t.TempDir()}).Add(archive); err != nil || d.Name != "tracker" {
		t.Errorf("a node reads it as %+v, %v", d, err)
	}

	offer := offeredTracker()
	offer.Module.Source = ""
	n := &moduleNode{offer: offer}
	if out, err := moduleCmd(t, n, "y\n", "add", to); err != nil || !bytes.Equal(n.handed, archive) ||
		!strings.Contains(n.patched, `"source":null`) {
		t.Errorf("%v, handed %d bytes, sent %s\n%s", err, len(n.handed), n.patched, out)
	}

	if err := os.WriteFile(to, []byte("no package"), 0o600); err != nil {
		t.Fatal(err)
	}
	n = &moduleNode{offer: offer}
	if _, err := moduleCmd(t, n, "y\n", "add", to); err == nil || n.handed != nil {
		t.Errorf("a file that is no package reached the node: %v", err)
	}
	if err := os.Remove(filepath.Join(dir, pack.Logo)); err != nil {
		t.Fatal(err)
	}
	if err := runModule(config.MapSource{}, []string{"pack", dir}, nil, io.Discard, io.Discard); err == nil ||
		!strings.Contains(err.Error(), pack.Logo) {
		t.Errorf("a folder with no logo: %v", err)
	}
}

// TestAPackedProgramIsOneThatANodeRuns holds whoever packs a module to what a node compiles
// before the first run, and shows the author what a company is asked.
func TestAPackedProgramIsOneThatANodeRuns(t *testing.T) {
	t.Parallel()
	dir := trackerFolder(t)
	for name, body := range map[string]string{pack.Definition: moduletest.Shelf, pack.Program: "\x00asm\x01\x00\x00\x00"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	to := filepath.Join(t.TempDir(), "shelf.tar.gz")
	err := runModule(config.MapSource{}, []string{"pack", dir, "-o", to}, nil, io.Discard, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "the program is a library: build it as a command") {
		t.Errorf("a program with nothing to start: %v", err)
	}
	if _, err := os.Stat(to); !os.IsNotExist(err) {
		t.Errorf("a package was written all the same: %v", err)
	}
}

// shelfOf is a registry where acme publishes, and which is open to everybody
// or to acme alone.
type shelfOf struct {
	open   bool
	stands map[string]string
	pushed int
}

var acme = registry.Login{User: "acme", Token: "t"}

func (s *shelfOf) Push(_ context.Context, r registry.Reference, archive []byte, login registry.Login) error {
	if login.Token == "" {
		return errors.New("the registry wants a sign-in to publish")
	}
	if login != acme {
		return errors.New("somebody else published")
	}
	s.stands[r.String()], s.pushed = pack.Digest(archive), s.pushed+1
	return nil
}

func (s *shelfOf) Published(_ context.Context, r registry.Reference, login registry.Login) (string, error) {
	if !s.open && login != acme {
		return "", nil
	}
	return s.stands[r.String()], nil
}

var acmesEnviron = config.MapSource{registryUserEnv: acme.User, registryTokenEnv: acme.Token}

// THE VERSION IS THE MODULE'S: an address that says another is refused before
// anything is sent.
func TestAModuleIsPublishedUnderItsOwnVersion(t *testing.T) {
	t.Parallel()
	s := &shelfOf{open: true, stands: map[string]string{}}
	push := func(address string, environ config.Source) error {
		return pushModule(environ, []string{trackerFolder(t), address}, io.Discard, io.Discard, s)
	}
	if err := push("registry.example.com/acme/tracker:9.9.9", acmesEnviron); err == nil || s.pushed != 0 {
		t.Errorf("another version: %v, published %q", err, s.stands)
	}
	if err := push("registry.example.com/acme/tracker", config.MapSource{}); err == nil ||
		!strings.Contains(err.Error(), registryTokenEnv) {
		t.Errorf("without a sign-in: %v", err)
	}
	if err := push("registry.example.com/acme/tracker", acmesEnviron); err != nil ||
		s.stands["registry.example.com/acme/tracker:1.4.0"] == "" {
		t.Errorf("%v, published %q", err, s.stands)
	}
}

// A MODULE NOBODY CAN FETCH IS NOT PUBLISHED for whoever wants to install it, so
// its author hears it from the command and not from them.
func TestAPublishNobodyCanFetchSaysSo(t *testing.T) {
	t.Parallel()
	s := &shelfOf{stands: map[string]string{}}
	push := func() (string, error) {
		var out bytes.Buffer
		err := pushModule(acmesEnviron, []string{trackerFolder(t), "registry.example.com/acme/tracker"}, &out, io.Discard, s)
		return out.String(), err
	}
	digest := func() string { return s.stands["registry.example.com/acme/tracker:1.4.0"] }
	if out, err := push(); err == nil || !strings.Contains(err.Error(), "make acme/tracker public") ||
		digest() == "" || !strings.Contains(out, digest()) {
		t.Errorf("kept to its owner: %v, printed %q", err, out)
	}
	s.open = true
	if out, err := push(); err != nil || !strings.Contains(out, digest()) {
		t.Errorf("open to everybody: %v, printed %q", err, out)
	}
}

// A CHANGE WITHOUT A NEW VERSION is found before it is merged: the look
// publishes nothing, whatever it finds.
func TestAVersionIsLookedAtBeforeItIsPublished(t *testing.T) {
	t.Parallel()
	const at = "registry.example.com/acme/tracker:1.4.0"
	s := &shelfOf{stands: map[string]string{}}
	dir := trackerFolder(t)
	look := func() (string, error) {
		var out bytes.Buffer
		err := pushModule(acmesEnviron, []string{dir, "registry.example.com/acme/tracker", "-check"}, &out, io.Discard, s)
		return out.String(), err
	}
	if out, err := look(); err != nil || !strings.Contains(out, "isn't published yet") {
		t.Errorf("a new version: %v, printed %q", err, out)
	}
	archive, _, err := packed(dir)
	if err != nil {
		t.Fatal(err)
	}
	s.stands[at] = pack.Digest(archive)
	if out, err := look(); err != nil || !strings.Contains(out, "is published already") {
		t.Errorf("the same bytes: %v, printed %q", err, out)
	}
	s.stands[at] = trackerDigest
	if out, err := look(); !errors.Is(err, registry.ErrPublished) || !strings.Contains(err.Error(), at) || out != "" {
		t.Errorf("other bytes: %v, printed %q", err, out)
	}
	if s.pushed != 0 {
		t.Error("the look published it")
	}
}

// A TOOL'S WORDS MAY HAVE LINES OF THEIR OWN in the file, and each tool is one line of the list.
func TestEachThingAModuleAsksForIsOneLine(t *testing.T) {
	t.Parallel()
	var out strings.Builder
	section(&out, "Lets agents read with", []string{"find: Search the notes.\nNewest first.\n\nAt most 50.\n Only from Read up.", "  a scope"})
	if want := "\nLets agents read with\n  find: Search the notes. Newest first. At most 50. Only from Read up.\n    a scope\n"; out.String() != want {
		t.Errorf("it prints %q, want %q", out.String(), want)
	}
}
