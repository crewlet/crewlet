package harness

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/providers/llm"
	"github.com/crewlet/crewlet/internal/providers/llm/harness/harnessprofile"
	"github.com/crewlet/crewlet/internal/providers/llm/harness/webgate"
)

// envOf is one recorded call's environment by name.
func envOf(call recordedCall) map[string]string {
	out := map[string]string{}
	for _, line := range call.Env {
		name, value, _ := strings.Cut(line, "=")
		out[name] = value
	}
	return out
}

// proxied is a custom entry whose fetch a proxy holds, its own overrides over
// that.
func proxied(more map[string]any) map[string]any {
	out := map[string]any{"host_tools": map[string]any{"web": []any{"fetch"}, "fetch": "proxied"}}
	for name, value := range more {
		out[name] = value
	}
	return out
}

// A CALL WHOSE FETCH A PROXY HOLDS STARTS POINTED AT THE ENGINE'S, whatever proxy
// its entry names, with no address excepted; each call at one of its own, gone
// with it. No other call is pointed anywhere.
//
// Mutation: render the call's environment past the gate, let the entry's NO_PROXY
// through, or leave the gate open, and a case goes red.
func TestACallStartsBehindAProxyOfItsOwn(t *testing.T) {
	t.Parallel()
	entry := map[string]string{"HTTPS_PROXY": "http://proxy.example.com:3128", "NO_PROXY": "localhost,127.0.0.1",
		"ALL_PROXY": "socks5://proxy.example.com:1080"}
	for what, one := range map[string]struct {
		overrides map[string]any
		held      bool
	}{
		"held":         {proxied(nil), true},
		"refuses it":   {map[string]any{"host_tools": map[string]any{"web": []any{"fetch"}, "fetch": "refused"}}, false},
		"says nothing": {nil, false},
	} {
		t.Run(what, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			env := map[string]string{"FAKE_STDOUT": "ok", "FAKE_RECORD_ENV": dir}
			for name, value := range entry {
				env[name] = value
			}
			p := fakeProvider(t, env, one.overrides)
			for range 2 {
				if _, err := ask(t, p, llm.Request{}); err != nil {
					t.Fatal(err)
				}
			}
			var gates []string
			for _, call := range recordedEnv(t, dir) {
				got := envOf(call)
				if !one.held {
					for name, value := range entry {
						if got[name] != value {
							t.Errorf("%s = %q, want the entry's %q", name, got[name], value)
						}
					}
					continue
				}
				for _, name := range []string{"HTTPS_PROXY", "https_proxy", "HTTP_PROXY", "http_proxy"} {
					if !strings.HasPrefix(got[name], "http://crewlet:") || got[name] != got["HTTPS_PROXY"] {
						t.Errorf("%s = %q, want the engine's", name, got[name])
					}
				}
				for _, name := range []string{"NO_PROXY", "no_proxy", "ALL_PROXY", "all_proxy"} {
					if got[name] != "" {
						t.Errorf("%s = %q, want nothing", name, got[name])
					}
				}
				gates = append(gates, got["HTTPS_PROXY"])
			}
			if !one.held {
				return
			}
			if len(gates) != 2 || gates[0] == gates[1] {
				t.Fatalf("the two calls ran behind %v, want one each", gates)
			}
			for _, gate := range gates {
				if _, err := throughProxy(t, gate, "http://127.0.0.1:1/"); err == nil {
					t.Errorf("%s still answers after its call", gate)
				}
			}
		})
	}
}

// throughProxy asks address through the proxy at.
func throughProxy(t *testing.T, at, address string) (int, error) {
	t.Helper()
	proxy, err := url.Parse(at)
	if err != nil {
		t.Fatal(err)
	}
	tr := &http.Transport{Proxy: http.ProxyURL(proxy)}
	defer tr.CloseIdleConnections()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, address, nil)
	if err != nil {
		t.Fatal(err)
	}
	res, err := (&http.Client{Transport: tr}).Do(req)
	if err != nil {
		return 0, err
	}
	defer func() { _ = res.Body.Close() }()
	_, _ = io.Copy(io.Discard, res.Body)
	return res.StatusCode, nil
}

// WHAT AN ENTRY NAMES STAYS IN REACH, wherever it names it: its environment, its
// overrides' files and arguments, and the login its harness keeps an address in.
// The proxy variables are the operator's route, not an address of the entry's.
func TestAnEntrysOwnAddressesStayInReach(t *testing.T) {
	t.Parallel()
	p := fakeProvider(t, map[string]string{
		"MODEL_URL":                   "http://gateway.internal:8080/v1",
		"OTEL_EXPORTER_OTLP_ENDPOINT": "http://10.1.2.3:4318",
		"LIST":                        "https://a.example.com/x,https://b.example.com:8443",
		"HTTPS_PROXY":                 "http://proxy.example.com:3128",
		"NOTE":                        "no address here",
		"SIGNED_URL":                  "http://user:p,s;s'w@rd@signed.internal:4000/v1",
		"GCE_METADATA_HOST":           "metadata.example.internal",
		"GCE_METADATA_IP":             "10.1.2.4:8080",
		"BARE":                        "10.9.9.9:80",
	}, proxied(map[string]any{
		"complete_args": []any{"-test.run=TestFakeHarness", `-c=url="https://Args.example.com/v1"`},
		"seed_files":    []any{map[string]any{"path": "c.json", "content": `{"baseURL":"http://[fd00::1]:9000/v1"}`}},
	}))
	got, _ := p.reach(childEnv(p.profile, &Checkout{}, p.callEnv(), p.auth), []placed{{"login.json", `{"api_base_url":"http://login.internal"}`}})
	want := []string{"10.1.2.3:4318", "[fd00::1]:9000", "a.example.com:443", "Args.example.com:443", "b.example.com:8443",
		"gateway.internal:8080", "login.internal:80", "signed.internal:4000", "metadata.example.internal:80", "10.1.2.4:8080"}
	slices.Sort(want)
	if !slices.Equal(got.Addresses, want) {
		t.Errorf("in reach: %v, want %v", got.Addresses, want)
	}
}

// THE MACHINE'S OWN SETTINGS NAME ADDRESSES AS THE ENTRY DOES: beside the entry's
// own, since harnesses differ in which they call by, a later file's `env` over an
// earlier one's. A cloud switched on there is reached, and their other text is read
// where the profile says so.
//
// Mutation: leave the files unread, read every file whole, or let a variable of the
// files replace the entry's.
func TestTheMachinesSettingsNameWhatStaysInReach(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	writeFile(t, dir+"/managed.json", `{"env":{"MODEL_URL":"http:\/\/10.9.8.7:4000","PORT":8}, "hooks":["http://10.0.0.9/"]}`)
	writeFile(t, dir+"/managed.d/20.json", `{"env":{"OTEL":"http://10.9.8.8:4318","MODEL_URL":"http://last.internal"}}`)
	writeFile(t, dir+"/managed.d/10.json", `{"env":{"MODEL_URL":"http://first.internal"}}`)
	writeFile(t, dir+"/managed.d/30.json", `{"env": // no JSON`)
	files := []any{dir + "/managed.json", dir + "/managed.d/*.json", dir + "/none.json"}
	for _, one := range []struct {
		whole bool
		want  []string
	}{
		{false, []string{"10.9.8.8:4318", "entry.internal:80", "last.internal:80"}},
		{true, []string{"10.0.0.9:80", "10.9.8.7:4000", "10.9.8.8:4318", "entry.internal:80", "first.internal:80", "last.internal:80"}},
	} {
		p := fakeProvider(t, map[string]string{"MODEL_URL": "http://entry.internal"},
			proxied(map[string]any{"host_settings": map[string]any{"files": files, "whole": one.whole}}))
		got, _ := p.reach(childEnv(p.profile, &Checkout{}, p.callEnv(), p.auth), nil)
		if !slices.Equal(got.Addresses, one.want) {
			t.Errorf("read whole %t, in reach: %v, want %v", one.whole, got.Addresses, one.want)
		}
	}

	writeFile(t, dir+"/cloud.json", `{"env":{"CLAUDE_CODE_USE_VERTEX":"1"}}`)
	p := fakeClaude(t, fakeScript{}, func(c *Config) {
		c.Overrides["host_settings"] = map[string]any{"files": []any{dir + "/cloud.json"}}
	})
	got, _ := p.reach(childEnv(p.profile, &Checkout{}, p.callEnv(), p.auth), nil)
	if !slices.Contains(got.Hosts, "*-aiplatform.googleapis.com") || len(got.Metadata) != 1 {
		t.Errorf("a cloud the machine's settings switch on: reaches %v with %v", got.Hosts, got.Metadata)
	}
}

// A LOGIN'S ADDRESS IS READ FROM THE HOME ITS RUN READS IT IN.
func TestALoginsAddressIsReadFromItsHome(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	profile := harnessprofile.Profile{CredentialPaths: []string{".fake/creds.json", ".fake/none.json"}}
	writeFile(t, home+"/.fake/creds.json", `{"api_base_url":"http:\/\/login.internal:8000\/v1"}`)
	got := loginTexts(&profile, home)
	if len(got) != 1 || got[0].at != home+"/.fake/creds.json" || !slices.Equal(addressesIn(got[0].text), []string{"login.internal:8000"}) {
		t.Errorf("read %v", got)
	}
}

// AN ADDRESS THAT NAMES NO HOST FAILS NO CALL, wherever it stands: a placeholder in
// a file nobody reads twice would stop every call of the entry otherwise. The log
// says where it stands, once however many calls there are, and never what stands
// there.
//
// Mutation: have [webgate.Open] refuse it, tell of it at each call, or log the text.
func TestAnAddressThatNamesNoHostIsLeftOut(t *testing.T) {
	logs := captureLogs(t)
	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "ok") }))
	t.Cleanup(gateway.Close)
	home, settings := t.TempDir(), t.TempDir()+"/settings.json"
	writeFile(t, home+"/.fake/creds.json", `{"api_base_url":"https://.../v1?key=held"}`)
	writeFile(t, settings, `{"env":{"SET":"https://...?key=held"}}`)
	p := fakeProvider(t, map[string]string{"MODEL_URL": gateway.URL, "BASE_URL": "https://user:held@..."},
		proxied(map[string]any{"credential_paths": []any{".fake/creds.json"},
			"host_settings": map[string]any{"files": []any{settings}, "whole": true},
			"seed_files":    []any{map[string]any{"path": "c.json", "content": `{"baseURL":"https://..."}`}}}))
	for range 2 {
		gate, err := p.openGate(context.WithoutCancel(t.Context()), "dev", &Checkout{Home: home})
		if err != nil {
			t.Fatal(err)
		}
		env := map[string]string{}
		gate.gate.Point(env)
		if status, err := throughProxy(t, env["HTTP_PROXY"], gateway.URL); err != nil || status != http.StatusOK {
			t.Errorf("the entry's gateway answered %d, %v, want it reached", status, err)
		}
		gate.close()
	}
	told := logs.String()
	for _, at := range []string{"at=BASE_URL", "at=" + settings, "at=" + home + "/.fake/creds.json", `at="the profile's file c.json"`} {
		if n := strings.Count(told, at); n != 1 {
			t.Errorf("%s was logged %d times, want once:\n%s", at, n, told)
		}
	}
	if strings.Contains(told, "held") || strings.Contains(told, "...") || strings.Count(told, "harness_address_unread") != 4 {
		t.Errorf("logged:\n%s", told)
	}
}

// CLAUDE CODE'S CLOUDS ARE REACHED BY THEIR SERVICES' NAMES, and the metadata
// header is its own cloud's alone, by the switch that is on.
func TestAnEntrysCloudDecidesWhatItsRunReaches(t *testing.T) {
	t.Parallel()
	google, azure := webgate.Header{Name: "Metadata-Flavor", Value: "Google"}, webgate.Header{Name: "Metadata", Value: "true"}
	for what, one := range map[string]struct {
		env      map[string]string
		host     string
		metadata []webgate.Header
	}{
		"Anthropic's own": {nil, "api.anthropic.com", nil},
		"Bedrock":         {map[string]string{"CLAUDE_CODE_USE_BEDROCK": "1"}, "bedrock-runtime.*.amazonaws.com", nil},
		"Vertex":          {map[string]string{"CLAUDE_CODE_USE_VERTEX": "1"}, "*-aiplatform.googleapis.com", []webgate.Header{google}},
		"Foundry": {map[string]string{"CLAUDE_CODE_USE_FOUNDRY": "1", "ANTHROPIC_FOUNDRY_RESOURCE": "Mine"},
			"mine.services.ai.azure.com", []webgate.Header{azure}},
		"a switch off": {map[string]string{"CLAUDE_CODE_USE_VERTEX": "0"}, "api.anthropic.com", nil},
	} {
		p := fakeClaude(t, fakeScript{}, func(c *Config) {
			for name, value := range one.env {
				c.Env[name] = value
			}
		})
		got, _ := p.reach(childEnv(p.profile, &Checkout{}, p.callEnv(), p.auth), nil)
		if !slices.Contains(got.Hosts, one.host) || !slices.Equal(got.Metadata, one.metadata) {
			t.Errorf("%s reaches %v with %v, want %s with %v", what, got.Hosts, got.Metadata, one.host, one.metadata)
		}
	}
}

// THE THREE HARNESSES A PROXY HOLDS RUN BEHIND ONE, on a phase's call, and their
// instructions end on what a refused fetch means; the others are told nothing.
func TestTheHarnessesAProxyHolds(t *testing.T) {
	t.Parallel()
	for _, name := range harnessprofile.BuiltinNames() {
		profile, _ := harnessprofile.Builtin(name)
		want := name == "claude-code" || name == "qwen-code" || name == "muse-code"
		if got := profile.FetchesThroughProxy(); got != want {
			t.Errorf("%s runs behind the proxy: %t, want %t", name, got, want)
		}
		if got, want := profile.FetchesThroughEngine(), name == "opencode" || name == "kimi-code"; got != want {
			t.Errorf("%s is offered the engine's fetch: %t, want %t", name, got, want)
		}
	}
	denied, err := harnessprofile.Load("claude-code", map[string]any{"web_tools": "denied"})
	if err != nil || denied.FetchesThroughProxy() {
		t.Errorf("claude-code with its web off runs behind the proxy: %v", err)
	}
	req := llm.Request{Messages: []llm.Message{{Role: llm.RoleSystem, Content: "You are Dev."}, {Role: llm.RoleUser, Content: "go"}}}
	if got := withWebNote(req).Messages; got[0].Content != "You are Dev.\n\n"+webNote || got[1].Content != "go" {
		t.Errorf("the instructions became %+v", got)
	}
	if req.Messages[0].Content != "You are Dev." {
		t.Error("the caller's own request was changed")
	}
}

// A RUN ON A HELD HARNESS REACHES ITS GATEWAY AND NOT ITS NEIGHBOUR, through the
// environment it was started with.
func TestAHeldCallReachesItsGatewayAlone(t *testing.T) {
	t.Parallel()
	served := func() *httptest.Server {
		s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "ok") }))
		t.Cleanup(s.Close)
		return s
	}
	gateway, neighbour := served(), served()
	p := fakeProvider(t, map[string]string{"MODEL_URL": gateway.URL}, proxied(nil))
	gate, err := p.openGate(context.WithoutCancel(t.Context()), "dev", &Checkout{Home: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer gate.close()
	env := map[string]string{}
	gate.gate.Point(env)
	for address, want := range map[string]int{gateway.URL: http.StatusOK, neighbour.URL: http.StatusForbidden} {
		if status, err := throughProxy(t, env["HTTP_PROXY"], address); err != nil || status != want {
			t.Errorf("%s answered %d, %v, want %d", address, status, err, want)
		}
	}
}
