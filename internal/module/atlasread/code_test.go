package atlasread_test

import (
	"context"
	"crypto/sha1" //nolint:gosec // a git object's id is a SHA-1 of its header and bytes, by which the made-up forge lists files
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"path"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/atlas"
	"github.com/crewlet/crewlet/internal/atlas/codescan"
	"github.com/crewlet/crewlet/internal/atlas/collect"
	"github.com/crewlet/crewlet/internal/atlas/collect/collecttest"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/deployfiles"
	"github.com/crewlet/crewlet/internal/httpx/httpxtest"
	"github.com/crewlet/crewlet/internal/module/ask"
	"github.com/crewlet/crewlet/internal/module/ask/asktest"
	"github.com/crewlet/crewlet/internal/module/atlasread"
	"github.com/crewlet/crewlet/internal/module/call"
	"github.com/crewlet/crewlet/internal/module/connection"
	"github.com/crewlet/crewlet/internal/module/deliver"
	"github.com/crewlet/crewlet/internal/module/host"
	"github.com/crewlet/crewlet/internal/module/moduletest"
)

// gitBlob is the id git gives a blob of body.
func gitBlob(body string) string {
	h := sha1.New() //nolint:gosec // see the import
	fmt.Fprintf(h, "blob %d\x00", len(body))
	h.Write([]byte(body))
	return hex.EncodeToString(h.Sum(nil))
}

// kept is a repository at the made-up forge, whose program names every file it is asked for.
type kept struct {
	path, branch, stamp, commit string
	archived, over              bool
	files                       map[string]string
}

// forgeRig is the made-up forge's program, and the pass that reads repositories through it.
type forgeRig struct {
	t      *testing.T
	source collect.Source
	log    *collecttest.Log
	store  *codescan.ForgeStore
	forges *codescan.Forges
	now    time.Time

	// covers is what each agent's account has, which dev's spells in small letters, refuses
	// the agents whose account gets no answer, by the question, and busy and broken are the
	// question that the host asks to wait at and the one the program fails at.
	covers       map[string][]*kept
	refuses      map[string]string
	busy, broken string

	mu    sync.Mutex
	asked []string
}

const twoAgents = `roles:
  - {name: Sre, integrations: {forge: {enabled: true}}}
  - {name: Dev, integrations: {forge: {enabled: true}}}
`

func newForgeRig(t *testing.T) *forgeRig {
	t.Helper()
	r := &forgeRig{t: t, log: collecttest.NewLog(), now: start, covers: map[string][]*kept{}, refuses: map[string]string{}}
	store, err := codescan.NewForgeStore(memory.NewFleet())
	if err != nil {
		t.Fatal(err)
	}
	r.store = store
	if r.forges, err = codescan.NewForges(codescan.ForgeOptions{Log: r.log, Store: store,
		Mirrored: func(context.Context) (map[string]bool, error) { return nil, nil }}); err != nil {
		t.Fatal(err)
	}
	company, err := config.ParseCompanyDocument([]byte("name: Acme\n" + strings.ReplaceAll(moduletest.Installed, "desk", "forge") +
		"integrations: {forge: {settings: {group: acme}}}\n" + twoAgents))
	if err != nil {
		t.Fatal(err)
	}
	if err := company.AttachModules(t.Context(), moduletest.Packages{moduletest.Digest: moduletest.Forge}); err != nil {
		t.Fatal(err)
	}
	c, err := connection.Of(company, "forge")
	if err != nil {
		t.Fatal(err)
	}
	read := func(name string) (string, bool) {
		token, ok := map[string]string{"MODULE_FORGE__TOKEN__SRE": "sre", "MODULE_FORGE__TOKEN__DEV": "dev"}[name]
		return token, ok
	}
	stored := c.Stored(read)
	sender, err := call.New(call.Options{Definition: c.Module, Connection: c.Name, Stored: stored,
		HTTP: httpxtest.InProcess(t, http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			if req.URL.Path == "/"+r.busy {
				w.Header().Set("Retry-After", "3600")
				w.WriteHeader(http.StatusTooManyRequests)
			}
		}))})
	if err != nil {
		t.Fatal(err)
	}
	program := asktest.Program{}
	for _, do := range []string{"code_repositories", "code_commit", "code_files", "code_file"} {
		program[do] = func(ctx context.Context, q asktest.Question) (any, error) { return r.answer(ctx, do, q) }
	}
	asker, err := ask.New(ask.Options{Definition: c.Module, Connection: c.Name, Sender: sender, Stored: stored,
		Program: host.Program{Module: "forge"}, Runner: program})
	if err != nil {
		t.Fatal(err)
	}
	r.source = atlasread.Source(c, asker, connection.NewCodeHost(c, connection.CodeHostOptions{Asker: asker, Read: read,
		Agents: func() ([]deliver.Agent, bool) {
			return []deliver.Agent{{Handle: "sre", IDs: []string{"acct-sre"}, On: true}, {Handle: "dev", IDs: []string{"acct-dev"}, On: true}}, true
		}}), nil)
	return r
}

// answer is the program: one request, as the agent it is asked as, and what that agent's
// account has.
func (r *forgeRig) answer(ctx context.Context, do string, q asktest.Question) (any, error) {
	var asked struct {
		Agent                          struct{ Handle string }
		Repository, Branch, Commit, ID string
		Names                          []string
	}
	if err := q.Into(&asked); err != nil {
		return nil, err
	}
	who := asked.Agent.Handle
	r.mu.Lock()
	r.asked = append(r.asked, strings.TrimSpace(do+" "+who+" "+asked.Repository))
	r.mu.Unlock()
	got, err := q.Get(ctx, "https://api.forge.example.com/"+do, "agent")
	switch {
	case err != nil || do == r.broken:
		return nil, errors.Join(errors.New("it has no answer"), err)
	case strings.Contains(r.refuses[do], who): // whatever the forge answered
		return map[string]any{"refused": map[string]string{"said": "The token has ended."}}, nil
	case got.Status != http.StatusOK:
		return nil, fmt.Errorf("the forge answered %d", got.Status)
	}
	if do == "code_repositories" {
		rows := []ask.CodeRepository{}
		for _, k := range r.covers[who] {
			row := ask.CodeRepository{Path: k.path, Branch: k.branch, Archived: k.archived, Stamp: k.stamp}
			if who == "dev" {
				row.Path = strings.ToLower(row.Path)
			}
			rows = append(rows, row)
		}
		return ask.CodeRepositoriesAnswer{Repositories: rows}, nil
	}
	i := slices.IndexFunc(r.covers[who], func(k *kept) bool { return strings.EqualFold(k.path, asked.Repository) })
	if i < 0 {
		return nil, fmt.Errorf("%s has no %s", who, asked.Repository)
	}
	k := r.covers[who][i]
	switch {
	case do == "code_commit" && asked.Branch == k.branch:
		return map[string]string{"commit": k.commit}, nil
	case do == "code_files" && asked.Commit == k.commit:
		files := []ask.CodeFile{}
		for _, at := range slices.Sorted(maps.Keys(k.files)) {
			if !slices.ContainsFunc(asked.Names, func(name string) bool { fits, _ := path.Match(name, path.Base(at)); return fits }) {
				continue
			}
			file := ask.CodeFile{Path: at, ID: gitBlob(k.files[at])}
			if size := int64(len(k.files[at])); path.Base(at) != "go.mod" { // whose size this host does not say
				file.Size = &size
			}
			files = append(files, file)
		}
		return map[string]any{"files": files, "over": k.over}, nil
	case do == "code_file":
		for _, body := range k.files {
			if gitBlob(body) == asked.ID {
				return map[string][]byte{"bytes": []byte(body)}, nil
			}
		}
	}
	return nil, fmt.Errorf("%s is asked about something else: %s", do, q.Raw)
}

// pass is one, an hour after the last, and what the program was asked in it.
func (r *forgeRig) pass() (codescan.ForgeStatus, []string) {
	r.t.Helper()
	r.now, r.asked = r.now.Add(time.Hour), nil
	r.forges.Pass(r.t.Context(), r.source.(collect.CodeHost), collect.Input{Now: r.now}, r.now)
	fs, _, err := r.store.Load(r.t.Context(), r.source.Kind())
	if err != nil {
		r.t.Fatal(err)
	}
	slices.Sort(r.asked)
	return fs, r.asked
}

func (r *forgeRig) declares(voice string) []string { return r.log.Entries(atlas.CodeSource(voice)) }

const (
	apiVoice, webVoice = "forge.example.com:acme:api", "forge.example.com:acme:web"
	secret             = "canary-of-a-value"
)

func (r *forgeRig) covered() (api, web *kept) {
	api = &kept{path: "Acme/API", branch: "main", stamp: "1", commit: strings.Repeat("1", 40), files: map[string]string{
		"compose.yaml": "services:\n  web:\n    build: .\n    environment: {KEY: " + secret + "}\n",
		"go.mod":       "module acme.example/api\n\nrequire github.com/stripe/stripe-go/v82 v82.0.0\n",
		"main.go":      "package main // " + secret, "k8s/.env": secret, "docs/go.mod.md": secret,
	}}
	web = &kept{path: "acme/web", branch: "main", commit: strings.Repeat("2", 40), files: map[string]string{
		"compose.yaml": "services:\n  site:\n    build: .\n", "Procfile": secret, // which counts by being there
	}}
	r.covers["sre"] = []*kept{api, {path: "acme/old", branch: "main", archived: true}, {path: "acme/new"}}
	r.covers["dev"] = []*kept{api, web}
	return api, web
}

// TestTheFilesOfAModulesRepositoriesAreReadByTheClosedList holds a whole pass through a
// module's program to what the built-in forges' are held to: which file is read is the
// engine's to say, each repository is read once, as an agent who has it, and one that
// nothing moved in costs no question.
func TestTheFilesOfAModulesRepositoriesAreReadByTheClosedList(t *testing.T) {
	t.Parallel()
	r := newForgeRig(t)
	api, web := r.covered()
	fs, asked := r.pass()
	if want := []string{"code_commit dev acme/web", "code_commit sre Acme/API", "code_file dev acme/web", "code_file sre Acme/API", "code_file sre Acme/API",
		"code_files dev acme/web", "code_files sre Acme/API", "code_repositories dev", "code_repositories sre"}; !slices.Equal(asked, want) {
		t.Errorf("the program is asked\n%q\nwant\n%q", asked, want)
	}
	if !fs.Completed || !fs.Whole || fs.Repositories != 2 || fs.Trees != 2 || fs.Reads != 3 || fs.Calls != len(asked) || fs.LastError != "" {
		t.Errorf("the pass is %+v", fs)
	}
	declared := r.declares(apiVoice)
	if !slices.Equal(declared, []string{"service:api-web", "vendor_account:other/stripe"}) || !slices.Equal(r.declares(webVoice), []string{"service:web", "service:web-site"}) {
		t.Errorf("their files declare %q and %q", declared, r.declares(webVoice))
	}
	for _, in := range r.log.Reads {
		if text := fmt.Sprintf("%+v", in); strings.Contains(text, secret) {
			t.Errorf("a value the atlas never reads reached it: %s", text)
		}
	}

	// One without a stamp is asked where its branch is. One whose stamp stands is not.
	quiet := []string{"code_commit dev acme/web", "code_repositories dev", "code_repositories sre"}
	if _, asked = r.pass(); !slices.Equal(asked, quiet) {
		t.Errorf("with nothing pushed the program is asked %q", asked)
	}
	api.branch = "trunk"
	if _, asked = r.pass(); !slices.Contains(asked, "code_commit sre Acme/API") {
		t.Errorf("with another default branch it is asked %q", asked)
	}
	web.commit, web.files["compose.yaml"] = strings.Repeat("3", 40), "services:\n  shop:\n    build: .\n"
	if _, asked = r.pass(); !slices.Contains(asked, "code_file dev acme/web") {
		t.Errorf("after a push it is asked %q", asked)
	}
	r.covers["dev"] = []*kept{api}
	if fs, _ = r.pass(); fs.Released != 1 || len(r.declares(webVoice)) != 0 || !slices.Equal(r.declares(apiVoice), declared) {
		t.Errorf("once dev has it no more: %+v, and it declares %q", fs, r.declares(webVoice))
	}
}

// TestARepositoryIsReadAsWhoeverMayReadItsCode holds an account that covers repositories and
// may not read their code to hiding none of them from the atlas, and to costing a pass one
// question.
func TestARepositoryIsReadAsWhoeverMayReadItsCode(t *testing.T) {
	t.Parallel()
	r := newForgeRig(t)
	api, web := r.covered()
	r.covers["sre"], r.refuses["code_commit"] = []*kept{api, web}, "sre"
	fs, asked := r.pass()
	if want := []string{"code_commit dev Acme/API", "code_commit dev acme/web", "code_commit sre Acme/API",
		"code_file dev Acme/API", "code_file dev Acme/API", "code_file dev acme/web", "code_files dev Acme/API", "code_files dev acme/web",
		"code_repositories dev", "code_repositories sre"}; !slices.Equal(asked, want) {
		t.Errorf("the program is asked\n%q\nwant\n%q", asked, want)
	}
	if fs.Refused != 0 || fs.LastError != "" || len(r.declares(apiVoice)) == 0 || len(r.declares(webVoice)) == 0 {
		t.Errorf("the pass is %+v, and their files declare %q and %q", fs, r.declares(apiVoice), r.declares(webVoice))
	}
}

// TestWhatAModuleDoesNotSayIsNeverReadAsEmpty holds every answer that is none to leaving
// what was read as it was, and a tree that is not listed whole to declaring nothing.
func TestWhatAModuleDoesNotSayIsNeverReadAsEmpty(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		then  func(r *forgeRig, api, web *kept)
		stays bool
		told  func(fs codescan.ForgeStatus) bool
	}{
		"an agent whose account gets no answer": {func(r *forgeRig, _, _ *kept) { r.refuses["code_repositories"] = "dev" }, true,
			func(fs codescan.ForgeStatus) bool { return !fs.Whole && fs.Released == 0 && fs.LastError == "" }},
		"nobody who may know where a branch is": {func(r *forgeRig, _, _ *kept) { r.refuses["code_commit"] = "sre dev" }, true,
			func(fs codescan.ForgeStatus) bool { return fs.Refused == 2 && fs.LastError == "" }},
		"nobody who may see a tree": {func(r *forgeRig, _, _ *kept) { r.refuses["code_files"] = "sre dev" }, true,
			func(fs codescan.ForgeStatus) bool { return fs.Refused == 1 && fs.LastError == "" }},
		"nobody who may read a file": {func(r *forgeRig, api, _ *kept) {
			r.refuses["code_file"], api.files["go.mod"] = "sre dev", "module acme.example/api\n"
		}, true,
			func(fs codescan.ForgeStatus) bool { return fs.Refused == 1 && fs.LastError == "" }},
		"a host that asks to wait": {func(r *forgeRig, _, _ *kept) { r.busy = "code_files" }, true,
			func(fs codescan.ForgeStatus) bool { return fs.Refused == 0 && fs.LastError != "" }},
		"a host that asks to wait, which the program takes for a no": {func(r *forgeRig, _, _ *kept) {
			r.busy, r.refuses["code_files"] = "code_files", "sre dev"
		}, true,
			func(fs codescan.ForgeStatus) bool { return fs.Refused == 0 && fs.LastError != "" }},
		"a program that fails": {func(r *forgeRig, _, _ *kept) { r.broken = "code_commit" }, true,
			func(fs codescan.ForgeStatus) bool { return fs.Refused == 0 && fs.LastError != "" }},
		"a program that fails to list": {func(r *forgeRig, _, _ *kept) { r.broken = "code_repositories" }, true,
			func(fs codescan.ForgeStatus) bool { return fs.Released == 0 && fs.LastError != "" }},
		"a tree with too much in it": {func(_ *forgeRig, api, _ *kept) { api.over = true }, false,
			func(fs codescan.ForgeStatus) bool { return fs.TooLarge == 1 && fs.LastError == "" }},
		"a branch without a commit": {func(_ *forgeRig, api, _ *kept) { api.commit = "" }, false,
			func(fs codescan.ForgeStatus) bool { return fs.LastError == "" }},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newForgeRig(t)
			api, web := r.covered()
			r.pass()
			before, others := r.declares(apiVoice), r.declares(webVoice)
			api.commit, api.stamp = strings.Repeat("4", 40), "2"
			c.then(r, api, web)
			fs, _ := r.pass()
			if after := r.declares(apiVoice); len(before) == 0 || c.stays && !slices.Equal(after, before) || !c.stays && len(after) != 0 {
				t.Errorf("its files declared %q and then %q", before, after)
			}
			if after := r.declares(webVoice); len(others) == 0 || !slices.Equal(after, others) {
				t.Errorf("the files of the other repository declared %q and then %q", others, after)
			}
			if !c.told(fs) {
				t.Errorf("the pass is %+v", fs)
			}
		})
	}
}

// TestAProgramIsToldWhichFilesAreWanted holds the names a program may leave every other file
// out by to the engine's own list, and that they are said with each question.
func TestAProgramIsToldWhichFilesAreWanted(t *testing.T) {
	t.Parallel()
	r := newForgeRig(t)
	api, _ := r.covered()
	session, err := r.source.(collect.CodeHost).OpenCode(t.Context(), collect.Input{})
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close(t.Context())
	repos, whole, err := session.Repositories(t.Context())
	if err != nil || !whole || len(repos) != 2 {
		t.Fatalf("it lists %+v, whole: %v (%v)", repos, whole, err)
	}
	files, err := session.Files(t.Context(), repos[0], api.commit)
	var got []string
	for _, f := range files {
		got = append(got, fmt.Sprint(f.Path, " ", f.Size))
		if _, listed := deployfiles.Classify(f.Path); !listed {
			t.Errorf("it hands over %s", f.Path)
		}
	}
	if want := []string{"compose.yaml " + fmt.Sprint(len(api.files["compose.yaml"])), "go.mod -1"}; err != nil || !slices.Equal(got, want) {
		t.Errorf("the files are %q (%v), want %q", got, err, want)
	}
}

// TestOnlyWhatHostsCodeIsAskedForFiles holds every other source to being none that hands files
// over, and one whose module has nothing for the atlas to being off.
func TestOnlyWhatHostsCodeIsAskedForFiles(t *testing.T) {
	t.Parallel()
	company := func(definition string) (*config.Company, *connection.Connection) {
		t.Helper()
		cfg, err := config.ParseCompanyDocument([]byte("name: Acme\n" + strings.ReplaceAll(moduletest.Installed, "desk", "forge") +
			"integrations: {forge: {settings: {group: acme}}}\n"))
		if err != nil {
			t.Fatal(err)
		}
		if err := cfg.AttachModules(t.Context(), moduletest.Packages{moduletest.Digest: definition}); err != nil {
			t.Fatal(err)
		}
		c, err := connection.Of(cfg, "forge")
		if err != nil {
			t.Fatal(err)
		}
		return cfg, c
	}
	quiet := strings.Replace(moduletest.Forge, "    files: true\n", "", 1)
	for name, tc := range map[string]struct {
		definition string
		hosts, on  bool
	}{
		"one that hands files over":      {moduletest.Forge, true, true},
		"one that does not":              {quiet, false, true},
		"one with nothing for the atlas": {quiet[:strings.Index(quiet, "\natlas:\n")], false, false},
	} {
		cfg, c := company(tc.definition)
		src := atlasread.Source(c, nil, connection.NewCodeHost(c, connection.CodeHostOptions{}), nil)
		if _, hosts := src.(collect.CodeHost); hosts != tc.hosts || collect.Connected(src, cfg) != tc.on {
			t.Errorf("%s: it hosts code: %v, and is read: %v", name, hosts, collect.Connected(src, cfg))
		}
	}
	cfg, c := company(moduletest.Forge)
	if _, hosts := atlasread.Source(c, nil, nil, nil).(collect.CodeHost); hosts || !collect.Connected(atlasread.Source(c, nil, nil, nil), cfg) {
		t.Error("one that is no code host of the company's hands files over")
	}
}
