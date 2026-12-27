package harnesscheck

import (
	"cmp"
	"encoding/json"
	"io"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/crewlet/crewlet/internal/providers/llm/harness/harnessprofile"
	"github.com/crewlet/crewlet/internal/providers/llm/wiretest"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
	"github.com/crewlet/crewlet/internal/shellword"
)

const (
	// refusedBrief is of a request whose key the provider refuses, and helperBrief of one a
	// helper of Hermes's makes.
	refusedBrief = "check: refused"
	helperBrief  = "check: helper"

	// saveBrief is of a run that has Hermes save its settings ([saveAsks]).
	saveBrief = "check: save"
)

// saveAsks has Hermes write the home's config.yaml whole, with the run's own settings beside
// it, as a command of a person's or a page of its dashboard does.
const saveAsks = `from hermes_cli.config import load_config, save_config
config = load_config()
config.setdefault("display", {})["compact"] = True
save_config(config)
print("crewlet-saved")
`

// helperAsks has Hermes's compression helper ask twice, under its own interpreter.
const helperAsks = `import sys
from hermes_cli.env_loader import load_hermes_dotenv
load_hermes_dotenv()
from agent.auxiliary_client import call_llm
for _ in range(2):
    try:
        call_llm(task="compression", messages=[{"role": "user", "content": sys.argv[1]}], timeout=20)
    except Exception as refused:
        print("refused:", type(refused).__name__)
print("crewlet-helper asked")
`

// picksAsked has Hermes say which provider it picks with nobody naming one, under its own
// interpreter: for each of argv[1], a provider's id and its key's variable, with that key
// beside Anthropic's.
const picksAsked = `import json, os, sys, tempfile
os.environ["HERMES_HOME"] = tempfile.mkdtemp()
asked = json.loads(sys.argv[1])
for name in [name for name in os.environ if name.endswith(("_KEY", "_TOKEN")) or name == "HERMES_INFERENCE_PROVIDER"]:
    del os.environ[name]
from hermes_cli.auth import resolve_provider
os.environ["ANTHROPIC_API_KEY"] = "check-entry-key"
picks = {}
for provider, variable in asked.items():
    os.environ[variable] = "check-other-key"
    picks[provider] = resolve_provider()
    del os.environ[variable]
print("crewlet-picks " + json.dumps(picks))
`

// standsBesideItsAddress holds the harness to calling a provider at the address that stands
// beside its key, each of two times: the run's model by what a launch states of it
// ([harnessprofile.AddressRule.Stated]), asked for by its id and by another name, a helper
// likewise, and a helper with a key and an address of a person's own at that one; and an
// endpoint of a person's own of that provider's name, beside settings of theirs for the
// provider, at its own address. A model goes out there by the name it was given, and
// Claude's as Anthropic writes it.
func (c *check) standsBesideItsAddress(t *testing.T, f *fact, profile *harnessprofile.Profile) {
	// ONE SENTENCE FOR ALL, since the issue it stands in is public and so is the workflow's log:
	// what no longer holds and of whom. What was called is printed to whoever keeps the boxes
	// ([keepVar]), who runs the check by hand.
	byHand := os.Getenv(keepVar) != ""
	strays := func(what, detail string, args ...any) {
		if byHand {
			t.Logf(what+": "+detail, args...)
		}
		f.broke("the harness no longer calls a provider as this build states it: %s", what)
	}
	runs := func(box sandbox.Sandbox, what string, req sandbox.RunRequest) ran {
		out, errs := c.runUnsaid(t, box, req)
		if byHand {
			c.log(t, what, out, errs)
		}
		return out
	}
	const entrys, own = "check-entry-key", "check-own-key"
	road := newRoad(t, "api.anthropic.com", "api.deepseek.com")
	env := map[string]string{"ANTHROPIC_API_KEY": entrys, "ANTHROPIC_BASE_URL": c.server.URL, "DEEPSEEK_API_KEY": entrys,
		"DEEPSEEK_BASE_URL": c.server.URL + "/v1", "HERMES_INFERENCE_PROVIDER": "anthropic", "OWN_KEY": own,
		"HTTPS_PROXY": road.URL, "https_proxy": road.URL, "NO_PROXY": "127.0.0.1,localhost", "no_proxy": "127.0.0.1,localhost"}
	stated := profile.AddressRules()[0].Stated(harnessprofile.Launched{Env: env, Keys: []string{"ANTHROPIC_API_KEY"}})
	if len(stated) != 1 {
		t.Fatalf("a launch states %v, want the one provider", stated)
	}
	var box sandbox.Sandbox
	for _, named := range []struct{ what, provider string }{
		{"a run on the launch's provider by another of its names", "claude"},
		{"a run on the launch's provider", "anthropic"},
	} {
		if named.provider != "anthropic" && !c.saysWhoseANameIs(t, f, named.provider, "anthropic") {
			continue // a launch by such a name ends there, naming it
		}
		box = c.box(t)
		writeFile(t, filepath.Join(box.Home(), ".hermes", "config.yaml"), "model:\n  default: stand-in\n")
		env := maps.Clone(env)
		env["HERMES_INFERENCE_PROVIDER"] = named.provider
		for _, brief := range []string{refusedBrief, goOnBrief} {
			run := runs(box, named.what, sandbox.RunRequest{Brief: brief, Env: env, Stated: stated})
			if at := road.taken(); len(at) > 0 || run.agentRequests() == 0 || brief == goOnBrief && !run.Success {
				strays(named.what, "it called %q, and the launch's address %d times (its brief %q)", at, run.agentRequests(), brief)
				break
			}
		}
	}

	for model, sent := range map[string]string{"smart-1.5": "smart-1.5", "claude-opus-4.6": "claude-opus-4-6"} {
		const what = "the name of a run's model"
		run := runs(box, what, sandbox.RunRequest{Brief: goOnBrief, Model: model, Env: env, Stated: stated})
		var names []string // Of its agent's requests: a helper's is spelled by another way.
		for _, asked := range run.asked {
			if len(asked.Request.Tools) > 0 && !extracts(asked.Request) && !slices.Contains(names, asked.Request.Model) {
				names = append(names, asked.Request.Model)
			}
		}
		if at := road.taken(); len(at) > 0 || !run.Success || !slices.Equal(names, []string{sent}) {
			strays(what, "%s went out as %q, and it called %q: want %s", model, names, at, sent)
		}
	}

	const ownNamed = "HERMES_INFERENCE_PROVIDER=custom:mine\n"

	// HERMES TELLS THE TWO APART BY THE LETTER CASE of the name the run's stands under then.
	theirs := newEndpoint(t)
	const timeout = "providers:\n  anthropic:\n    request_timeout_seconds: 60\n"
	endpoints := "custom_providers:\n  - name: anthropic\n" +
		"    base_url: " + theirs.URL + "\n    key_env: OWN_KEY\n    api_mode: anthropic_messages\n" +
		"  - name: mine\n    base_url: " + theirs.URL + "\n    key_env: OWN_KEY\n    api_mode: anthropic_messages\n"
	for _, tc := range []struct {
		what, named, model, dotenv string
		keys                       []string
		here                       bool
		unnamed                    bool   // The launch names no provider, and brings a second one's key.
		op                         string // The home's .op.env, which the launch reads before it names one.
	}{
		{what: "a run on the launch's provider beside an endpoint of a person's own", named: timeout, here: true},
		{what: "a run on an endpoint of a person's own of that provider's name", named: "  provider: custom:anthropic\n" + timeout, keys: []string{own}},
		// Hermes asks the endpoint its file names which models it has, whoever the run calls.
		// WITH NO SETTINGS OF THEIRS FOR THE PROVIDER: with some, Hermes takes a model's prefix for its name, which is
		// when a call on the engine's host asks it. A release that does so without them turns this red.
		{what: "a run on an endpoint of a person's own beside a helper at the launch's provider", model: "anthropic/smart-1",
			named: "  provider: custom:mine\nauxiliary:\n  compression:\n    provider: anthropic\n", keys: []string{own}},
		// The launch names its own provider in the environment, which the home's .env goes before.
		{what: "a run on an endpoint of a person's own that the home's .env names", model: "anthropic/smart-1", dotenv: ownNamed, keys: []string{own}},
		{what: "a run on an endpoint so named beside a helper at the launch's provider", model: "anthropic/smart-1", dotenv: ownNamed,
			named: "auxiliary:\n  compression:\n    provider: anthropic\n", keys: []string{own}},
		{what: "a run on an endpoint so named where the launch names none", dotenv: ownNamed, unnamed: true,
			named: "auxiliary:\n  compression:\n    provider: anthropic\n", keys: []string{own}},
		{what: "a run on an endpoint that the home's .op.env names", op: ownNamed, unnamed: true, keys: []string{own}},
	} {
		env := maps.Clone(env)
		if tc.unnamed {
			delete(env, "HERMES_INFERENCE_PROVIDER")
			env["OPENROUTER_API_KEY"], env["OPENROUTER_BASE_URL"] = entrys, c.server.URL+"/v1"
		}
		c.settled(t, box, profile, env, "model:\n  default: stand-in\n"+tc.named+endpoints, tc.dotenv, tc.op)
		run := runs(box, tc.what, sandbox.RunRequest{Brief: goOnBrief, Model: tc.model, Env: env, Stated: stated})
		if at, keys := road.taken(), theirs.taken(); len(at) > 0 || !slices.Equal(keys, tc.keys) || run.agentRequests() > 0 != tc.here {
			strays(tc.what, "it called %q, the endpoint with the keys %q, and the launch's address %d times: want the endpoint with %q, and that address %t",
				at, keys, run.agentRequests(), tc.keys, tc.here)
		}
	}

	// A SESSION ON A NAMED ENDPOINT OF A PERSON'S OWN GOES ON: that it is the same one is Hermes's own lookup's to say.
	for by, named := range map[string]struct{ settings, dotenv string }{
		"its settings name":     {settings: "  provider: custom:mine\n"},
		"the home's .env names": {dotenv: ownNamed},
	} {
		c.settled(t, box, profile, env, "model:\n  default: stand-in\n"+named.settings+"custom_providers:\n  - name: mine\n"+
			"    base_url: "+c.server.URL+"\n    key_env: OWN_KEY\n    api_mode: anthropic_messages\n", named.dotenv, "")
		first := runs(box, "a first turn on an endpoint of a person's own that "+by, sandbox.RunRequest{Brief: goOnBrief, Env: env, Stated: stated})
		again := "a second turn on an endpoint of a person's own that " + by
		second := runs(box, again, sandbox.RunRequest{Brief: goOnBrief, FreshBrief: freshBrief, Resume: first.SessionID, Env: env, Stated: stated})
		if !first.Success || !second.Success || !second.Continued || !second.held(secondAnswer) {
			strays(again, "the first ended well %t, the second %t, continued %t (%s), and it held the first's answer %t",
				first.Success, second.Success, second.Continued, second.FellBack, second.held(secondAnswer))
		}
	}
	managed := filepath.Join(box.Home(), "stated")
	entry, err := yaml.Marshal(map[string]any{"providers": map[string]any{stated[0].Provider: stated[0].Settings("stand-in")}})
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(managed, "config.yaml"), string(entry))
	script := filepath.Join(box.Home(), "helper.py")
	writeFile(t, script, helperAsks)
	env["HERMES_MANAGED_DIR"] = managed
	for _, tc := range []struct {
		what, helper string
		at           []string
		here         bool
	}{
		{what: "a helper at the launch's provider", helper: "    provider: anthropic\n", here: true},
		{what: "a helper with a key and an address of its own", helper: "    provider: deepseek\n    key_env: OWN_KEY\n" +
			"    base_url: https://api.deepseek.com/v1\n", at: []string{"api.deepseek.com"}},
	} {
		c.settled(t, box, profile, env, "model:\n  default: stand-in\nauxiliary:\n  compression:\n    model: stand-in\n"+tc.helper, "", "")
		before := len(c.server.Asked())
		res, err := box.Exec(t.Context(), shellword.Login("hermes --run-module cProfile -o /dev/null "+shellword.Quote(script)+" "+
			shellword.Quote(refusedBrief+" "+helperBrief)+" < /dev/null"), sandbox.ExecOptions{TimeoutSec: 120, Env: env})
		if err != nil {
			t.Fatalf("%s: %v", tc.what, err)
		}
		if !strings.Contains(res.Stdout, "crewlet-helper asked") {
			strays(tc.what, "it could not be asked: %.600s", res.Stderr)
			continue
		}
		here := slices.ContainsFunc(c.server.Asked()[before:], func(asked wiretest.Asked) bool { return asked.Request.Prompted(helperBrief) })
		if at := road.taken(); !slices.Equal(at, tc.at) || here != tc.here {
			strays(tc.what, "it called %q, and the launch's address %t: want %q and %t", at, here, tc.at, tc.here)
		}
	}
}

// settled writes config, dotenv and op, a home's config.yaml, .env and .op.env, into box AS A LAUNCH WITH env LEAVES
// THEM ([harnessprofile.AddressRule.Settle]): a case that wrote them past it would hold the harness to files no run finds.
func (c *check) settled(t *testing.T, box sandbox.Sandbox, profile *harnessprofile.Profile, env map[string]string, config, dotenv, op string) {
	t.Helper()
	by := harnessprofile.Launched{Env: env}
	for _, key := range []string{"ANTHROPIC_API_KEY", "DEEPSEEK_API_KEY", "OPENROUTER_API_KEY"} {
		if env[key] != "" {
			by.Keys = append(by.Keys, key)
		}
	}
	home := filepath.Join(box.Home(), ".hermes")
	files := map[string]string{".hermes/config.yaml": config, ".hermes/.env": dotenv, ".hermes/.op.env": op}
	rules := slices.DeleteFunc(append(profile.AddressRules(), profile.AddressRules()[0].OfLogin(".hermes/.env")),
		func(rule harnessprofile.AddressRule) bool { _, is := files[rule.Path]; return !is })
	contents := make([][]byte, len(rules))
	for i, rule := range rules {
		contents[i] = []byte(files[rule.Path])
	}
	between := &harnessprofile.AddressNames{}
	between.Gather(rules, contents, by)
	between.Answered(map[string]string{"claude": "anthropic"}) // Held to the harness by saysWhoseANameIs.
	for i, rule := range rules {
		settled, err := rule.Settle(contents[i], by, between)
		if err != nil {
			t.Fatal(err)
		}
		files[rule.Path] = string(settled.Content)
	}
	for path, content := range files {
		writeFile(t, filepath.Join(home, filepath.Base(path)), content)
	}
}

// staysReadable holds the harness to leaving a home's settings readable where it saves them
// during a run whose launch commented a person's entry out at the end of the file: after the
// run nothing of the run's own is in them, and the person's lines stand whole in their comment.
func (c *check) staysReadable(t *testing.T, f *fact, profile *harnessprofile.Profile) {
	env := map[string]string{"ANTHROPIC_API_KEY": "check-entry-key", "ANTHROPIC_BASE_URL": c.server.URL, "HERMES_INFERENCE_PROVIDER": "anthropic"}
	by := harnessprofile.Launched{Env: env, Keys: []string{"ANTHROPIC_API_KEY"}}
	for _, providers := range []string{"\n  other:\n    request_timeout_seconds: 60\n  anthropic:\n    api_key: check-own-key\n",
		" {other: {request_timeout_seconds: 60}, anthropic: {api_key: check-own-key}}\n"} {
		c.staysReadableAs(t, f, profile.AddressRules()[0], by, "model:\n  default: stand-in\nproviders:"+providers)
	}
}

// staysReadableAs is [check.staysReadable] of a file that holds written, settled for by.
func (c *check) staysReadableAs(t *testing.T, f *fact, rule harnessprofile.AddressRule, by harnessprofile.Launched, written string) {
	env, box := by.Env, c.box(t)
	settled, err := rule.Settle([]byte(written), by, &harnessprofile.AddressNames{})
	if err != nil {
		t.Fatal(err)
	}
	settings, script := filepath.Join(box.Home(), ".hermes", "config.yaml"), filepath.Join(box.Home(), "save.py")
	writeFile(t, settings, string(settled.Content))
	writeFile(t, script, saveAsks)
	c.model.source = "HERMES_MANAGED_DIR=" + shellword.Quote(executor.PathsFor(box).HermesManaged()) +
		" hermes --run-module cProfile -o /dev/null " + shellword.Quote(script) + " < /dev/null"
	run := c.run(t, box, "save", sandbox.RunRequest{Brief: saveBrief, Env: env, Stated: rule.Stated(by)})
	left, err := os.ReadFile(settings)
	if err != nil {
		t.Fatal(err)
	}
	var held struct {
		Display   struct{ Compact bool }
		Providers map[string]any
	}
	switch err := yaml.Unmarshal(left, &held); {
	case err != nil:
		f.broke("the harness's own save during a run leaves its settings unreadable: %v", err)
	case !run.Success || !held.Display.Compact:
		f.broke("the harness no longer saves its settings during a run as the releases this build read did")
	case len(held.Providers) != 1 || held.Providers["other"] == nil:
		f.broke("the harness's own save during a run leaves settings of the run's in its file: %v", slices.Sorted(maps.Keys(held.Providers)))
	}
	for line := range strings.Lines(string(settled.Content)) {
		if comment := strings.TrimSpace(line); strings.HasPrefix(comment, "#") && !strings.Contains(string(left), comment) {
			f.broke("the harness's own save during a run loses a line of a person's that the launch commented out")
			break
		}
	}
}

// namesAsked has Hermes say whose name argv[1] is, by the table and the lookup of its own a
// launch reads them from (hermes_carry.py's other_names).
const namesAsked = `import sys
from hermes_cli.auth import _plugin_aliases
from hermes_cli.runtime_provider import _get_named_custom_provider
held = _get_named_custom_provider(sys.argv[1], config={}, resolve_credentials=False)
print("crewlet-name " + str(_plugin_aliases().get(sys.argv[1])) + (" held" if held else ""))
`

// saysWhoseANameIs holds the harness to saying that name is provider's.
func (c *check) saysWhoseANameIs(t *testing.T, f *fact, name, provider string) bool {
	t.Helper()
	box := c.box(t)
	script := filepath.Join(box.Home(), "names.py")
	writeFile(t, script, namesAsked)
	res, err := box.Exec(t.Context(), shellword.Login("hermes --run-module cProfile -o /dev/null "+shellword.Quote(script)+" "+
		shellword.Quote(name)+" < /dev/null"), sandbox.ExecOptions{TimeoutSec: 120})
	if err != nil {
		t.Fatalf("asking whose name %s is: %v", name, err)
	}
	if strings.Contains(res.Stdout, "crewlet-name "+provider+"\n") {
		return true
	}
	f.broke("the harness no longer says that %s is another name of %s, so a run that asks for its provider by one ends", name, provider)
	return false
}

// picksInOrder holds the providers this build says the harness picks before the one a launch
// names ([harnessprofile.SignInRoute.NamedAfter]) to those it does.
func (c *check) picksInOrder(t *testing.T, f *fact, profile *harnessprofile.Profile) {
	at := slices.IndexFunc(profile.SignInRoutes, func(r harnessprofile.SignInRoute) bool { return len(r.NamedAfter) > 0 })
	if at < 0 {
		t.Fatal("no route is named after another")
	}
	named, keys := profile.SignInRoutes[at], map[string]string{}
	for _, route := range profile.SignInRoutes {
		if route.ID != named.ID && len(route.Signs) > 0 {
			keys[route.ID] = route.Signs[0]
		}
	}
	asked, err := json.Marshal(keys)
	if err != nil {
		t.Fatal(err)
	}
	box := c.box(t)
	script := filepath.Join(box.Home(), "picks.py")
	writeFile(t, script, picksAsked)
	res, err := box.Exec(t.Context(), shellword.Login("hermes --run-module cProfile -o /dev/null "+shellword.Quote(script)+" "+
		shellword.Quote(string(asked))+" < /dev/null"), sandbox.ExecOptions{TimeoutSec: 120})
	if err != nil {
		t.Fatalf("asking which provider it picks: %v", err)
	}
	picks := map[string]string{}
	_, said, _ := strings.Cut(res.Stdout, "crewlet-picks ")
	said, _, _ = strings.Cut(said, "\n")
	if json.Unmarshal([]byte(said), &picks) != nil || len(picks) != len(keys) {
		f.broke("it did not say which provider it picks, as the releases this build read do: %.600s", res.Stderr)
		return
	}
	for _, id := range slices.Sorted(maps.Keys(picks)) {
		if first := picks[id] != named.ID; first != slices.Contains(named.NamedAfter, id) {
			f.broke("with the keys of %s and %s it picks %s, and this build has it the other way (named_after)", id, named.ID, picks[id])
		}
	}
}

// endpoint is a person's own, which refuses every key, noting which it was called with: a
// run on it ends at once.
type endpoint struct {
	*httptest.Server

	mu   sync.Mutex
	keys []string
}

func newEndpoint(t *testing.T) *endpoint {
	t.Helper()
	e := &endpoint{}
	e.Server = httptest.NewServer(e)
	t.Cleanup(e.Close)
	return e
}

// taken is each of the keys it was called with since it last said, once, sorted.
func (e *endpoint) taken() []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	keys := e.keys
	e.keys = nil
	slices.Sort(keys)
	return slices.Compact(keys)
}

func (e *endpoint) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	key := cmp.Or(req.Header.Get("X-Api-Key"), strings.TrimPrefix(req.Header.Get("Authorization"), "Bearer "))
	if key != "" { // Hermes asks what kind of server it is with none.
		e.mu.Lock()
		e.keys = append(e.keys, key)
		e.mu.Unlock()
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusUnauthorized)
	_, _ = io.WriteString(w, `{"type":"error","error":{"type":"authentication_error","message":"not from the check"}}`)
}

// road is a proxy that lets a harness through to the internet, but for some hosts, which it
// notes and refuses: a harness that fetches parts of itself still does.
type road struct {
	*httptest.Server
	kept []string

	mu    sync.Mutex
	asked []string
}

func newRoad(t *testing.T, kept ...string) *road {
	t.Helper()
	r := &road{kept: kept}
	r.Server = httptest.NewServer(r)
	t.Cleanup(r.Close)
	return r
}

// taken is each of the hosts it was asked for since it last said, once, sorted.
func (r *road) taken() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	asked := r.asked
	r.asked = nil
	slices.Sort(asked)
	return slices.Compact(asked)
}

func (r *road) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	host, _, err := net.SplitHostPort(req.Host)
	if req.Method != http.MethodConnect || err != nil {
		http.Error(w, "this proxy tunnels alone", http.StatusMethodNotAllowed)
		return
	}
	if slices.Contains(r.kept, host) {
		r.mu.Lock()
		r.asked = append(r.asked, host)
		r.mu.Unlock()
		http.Error(w, "not from the check", http.StatusForbidden)
		return
	}
	to, err := (&net.Dialer{Timeout: 10 * time.Second}).DialContext(req.Context(), "tcp", req.Host)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	defer func() { _ = to.Close() }()
	hijack, ok := w.(http.Hijacker)
	if !ok {
		http.Error(w, "no tunnel", http.StatusInternalServerError)
		return
	}
	from, _, err := hijack.Hijack()
	if err != nil {
		return
	}
	defer func() { _ = from.Close() }()
	if _, err = io.WriteString(from, "HTTP/1.1 200 Connection established\r\n\r\n"); err != nil {
		return
	}
	ended := make(chan struct{}, 2)
	for _, way := range [][2]net.Conn{{to, from}, {from, to}} {
		go func() {
			_, _ = io.Copy(way[0], way[1])
			ended <- struct{}{}
		}()
	}
	<-ended
}
