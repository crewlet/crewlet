package main

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/api/httpjson"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/settingsfile"
)

// A SETTING IS SENT AS IT WAS TYPED: what reads as JSON as that, so that a number is one and null takes the setting out of
// the file, and anything else as the words it is. The node is named once at the terminal and twice in the request. What it
// makes of the change is printed: each setting that moves, only the warnings that the change brings, and what the node does.
//
// Mutations: send words for numbers, or the other way round; make a check a change; drop a flag; print a warning that was so
// before; say of a check, or of no change, that the node restarts.
func TestASettingIsSentAsItWasTyped(t *testing.T) {
	t.Parallel()
	var answer, asked, sent, media string
	server := httptest.NewServer(asEngine(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		asked, sent, media = r.Method+" "+r.URL.RequestURI(), string(body), r.Header.Get("Content-Type")
		_, _ = w.Write([]byte(answer))
	})))
	defer server.Close()
	conf := bootstrapForURL(t, server.URL)
	const moves = `"changed": true, "moves": [{"path": "node.labels", "class": "open", "after": {"zone":"eu"}},
		{"path": "node.max_concurrent", "class": "open", "before": 2, "after": 4},
		{"path": "node.owner", "class": "open", "before": "ada"}], "warnings": [{"path": "store.path", "message": "store.path: it was small before"},
		{"path": "node.max_concurrent", "message": "node.max_concurrent: the machine has two cores", "introduced": true}]`
	const table = "SETTING              WAS          IS\n" +
		"node.labels          its default  {\"zone\":\"eu\"}\n" +
		"node.max_concurrent  2            4\n" +
		"node.owner           ada          its default\n\n"
	for _, tc := range []struct {
		args        []string
		query, body string
		answer      string
		// says is how what is printed ends, after the table where a setting moves.
		says string
	}{
		{[]string{"node.max_concurrent=4", "node.labels.zone=eu", "node.owner=null", conf}, "",
			`{"settings":{"node":{"labels":{"zone":"eu"},"max_concurrent":4,"owner":null}}}`,
			`{"node": "node-b", ` + moves + `, "away": {"node": "node-b", "reason": "restart", "state": "draining", "in_flight": 2}}`,
			"node-b is restarting (2 still running). It keeps the change once it is at work with it, and otherwise goes back to " +
				"what it had.\n"},
		{[]string{conf, "node.max_concurrent=4", "-check"}, "&dry_run=true", `{"settings":{"node":{"max_concurrent":4}}}`,
			`{"node": "node-b", ` + moves + `, "away": null}`, "node-b would change that and restart.\n"},
		{[]string{`node.roles=["data","seats"]`, "logging.level=debug", "node.owner=", "api.external_url=https://a.example/?b=c",
			"-now", "-force", conf}, "&force=true&now=true",
			`{"settings":{"api":{"external_url":"https://a.example/?b=c"},"logging":{"level":"debug"},"node":{"owner":"","roles":["data","seats"]}}}`,
			`{"node": "node-b", "changed": false, "moves": [], "warnings": [], "away": null}`,
			"node-b has that already, so nothing changes.\n"},
	} {
		answer = tc.answer
		out, stderr, err := cli(t, append([]string{"fleet", "set", "node-b"}, tc.args...)...)
		if err != nil {
			t.Errorf("%q: %v\n%s", tc.args, err, stderr)
		}
		if asked != "PATCH /fleet/settings/node-b?confirm=node-b"+tc.query || sent != tc.body || !slices.Contains([]string{"application/json", httpjson.MergePatchType}, media) {
			t.Errorf("%q asked %s with %s as %s, want ?confirm=node-b%s with %s", tc.args, asked, sent, media, tc.query, tc.body)
		}
		want := tc.says
		if strings.Contains(tc.answer, `"changed": true`) {
			want = table + "warning: node.max_concurrent: the machine has two cores\n" + tc.says
		}
		if out != want {
			t.Errorf("%q printed\n%s\nwant\n%s", tc.args, out, want)
		}
	}
}

// A COMMAND THAT DOESN'T SAY WHAT TO CHANGE REACHES NO NODE, and says what it wants.
//
// Mutations: send what is left where a setting has no name, or the last where one is given twice; send none of them; ignore
// one that follows the flags.
func TestAChangeThatIsNoneReachesNoNode(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(asEngine(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		t.Errorf("it asked %s %s", r.Method, r.URL)
	})))
	defer server.Close()
	conf := bootstrapForURL(t, server.URL)
	for says, args := range map[string][]string{
		"name the node":                    {"node.max_concurrent=4", conf},
		"give at least one setting":        {"node-b", conf},
		"before the flags":                 {"node-b", "node.owner=ada", "-now", "node.max_concurrent=4", conf},
		"node.owner is given twice":        {"node-b", "node.owner=ada", "node.owner=bob", conf},
		"node.labels is given twice":       {"node-b", "node.labels={}", "node.labels.zone=eu", conf},
		"node.labels.zone is given twice":  {"node-b", "node.labels.zone=eu", "node.labels.zone.a=b", conf},
		"node is given twice":              {"node-b", "node.owner=ada", "node={}", conf},
		`"node..owner" names no setting`:   {"node-b", "node..owner=ada", conf},
		`"" names no setting`:              {"node-b", "=ada", conf},
		`"node.labels." names no setting`:  {"node-b", "node.labels.=ada", conf},
		"flag provided but not defined: -": {"node-b", "node.owner=ada", "-dry-run", conf},
	} {
		if _, stderr, err := cli(t, append([]string{"fleet", "set"}, args...)...); err == nil ||
			!strings.Contains(err.Error()+stderr, says) {
			t.Errorf("fleet set %q = %v, want %q\n%s", args, err, says, stderr)
		}
	}
}

// WHAT HAS TO BE CHANGED BY HAND IS HANDED OVER, to be put in the file, beside why the node doesn't do it. A node that gave
// no answer may be doing it, which a check never is.
//
// Mutations: leave out what to give, or what to take out; print either where there is none; say of a check that nobody
// knows what came of it.
func TestAChangeToMakeByHandIsHandedOver(t *testing.T) {
	t.Parallel()
	const why, unknown = "Ansible writes the file.", "whether node-b changes its settings is unknown"
	for name, tc := range map[string]struct {
		change    *config.HandChange
		silent    bool
		flags     []string
		out, says string
	}{
		"to give": {&config.HandChange{Give: "node:\n  max_concurrent: 4\n"}, false, nil,
			"Have the settings file of node-b hold this:\n\nnode:\n  max_concurrent: 4\n\n", why},
		"to take out": {&config.HandChange{Remove: []string{"node.owner", "logging.level"}}, false, nil,
			"Take out of the settings file of node-b: node.owner and logging.level.\n\n", why},
		"both": {&config.HandChange{Give: "node: {}\n", Remove: []string{"logging.level"}}, false, []string{"-check"},
			"Have the settings file of node-b hold this:\n\nnode: {}\n\nTake out of the settings file of node-b: logging.level.\n\n", why},
		"neither":              {nil, false, nil, "", why},
		"no answer":            {nil, true, nil, "", unknown},
		"no answer to a check": {nil, true, []string{"-check"}, "", ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			server := httptest.NewServer(asEngine(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				if tc.silent {
					panic(http.ErrAbortHandler)
				}
				fields := httpjson.Detail{"detail": why, "hint": "make the change where ansible takes the file from"}
				if tc.change != nil {
					fields["change"] = tc.change
				}
				httpjson.FailWithFields(w, http.StatusConflict, httpjson.CodeNodeSettingsManaged, fields)
			})))
			defer server.Close()
			out, stderr, err := cli(t, append([]string{"fleet", "set", "node-b", "node.max_concurrent=4",
				bootstrapForURL(t, server.URL)}, tc.flags...)...)
			if err == nil || out != tc.out || !strings.Contains(err.Error()+stderr, tc.says) ||
				strings.Contains(stderr, unknown) != (tc.says == unknown) {
				t.Errorf("it fails with %v, and prints\n%s\nwant\n%s\n%s", err, out, tc.out, stderr)
			}
		})
	}
}

// -wait FOLLOWS THE NODE UNTIL IT KNOWS WHAT CAME OF THE CHANGE, which it doesn't as the node is back: only one that it keeps
// is a success, and whatever else came of it is why the command fails.
//
// Mutations: end as the node is back; take a change that was put back, or that somebody wrote over, for made; ask a node that
// says nothing of it for good.
func TestWaitingForAChangeEndsAsItIsKeptOrNot(t *testing.T) {
	t.Parallel()
	trying := `{"state": "trying"}`
	for name, tc := range map[string]struct {
		says       []string
		out, fails string
	}{
		"kept":        {[]string{`{"state": "untried"}`, trying, "", trying, `{"state": "kept"}`}, "The node got to work with that.\n", ""},
		"put back":    {[]string{trying, `{"state": "put_back", "why": "no such folder"}`}, "", "It says why: no such folder"},
		"overwritten": {[]string{`{"state": "overwritten"}`}, "", "it is as they left it"},
		"forgotten":   {[]string{trying, "null"}, "", "node-b says nothing of the change any more"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var answered atomic.Int32 // An answer that is cut off orders nothing between two of these.
			server := httptest.NewServer(asEngine(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/fleet" {
					_, _ = w.Write([]byte(`{"nodes": [{"id": "node-b"}], "away": []}`))
					return
				}
				now := tc.says[min(int(answered.Add(1)), len(tc.says))-1]
				if now == "" {
					panic(http.ErrAbortHandler) // As a node leaves it that goes down.
				}
				_, _ = w.Write([]byte(`{"node": "node-b", "effective": [], "change": ` + now + `}`))
			})))
			defer server.Close()
			client, err := nodeClientFor(tokenEnviron(cliFixtureToken), []string{"-api", server.URL}, "test", t.Output(), nil)
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(t.Context(), drainProbeBudget)
			defer cancel()
			var out strings.Builder
			err = followChange(ctx, client, awayNodeView{Node: "node-b", Reason: "restart", State: "draining"}, time.Millisecond, &out)
			if (err != nil) != (tc.fails != "") || err != nil && !strings.Contains(err.Error(), tc.fails) {
				t.Errorf("it ends with %v, want %q", err, tc.fails)
			}
			if out.String() != "node-b is back.\n"+tc.out {
				t.Errorf("it says %q", out.String())
			}
		})
	}
}

// A NODE KEEPS WHAT IT GETS TO WORK WITH AND COMES BACK FROM WHAT IT DOESN'T, changed at the terminal, while the comments and
// everything else in its file stay as somebody wrote them. A check of a change leaves the file alone, and so does one that a
// procedure or a flag of the node stands in the way of, or that the installed program wouldn't start with. The mode that
// somebody has it run in is another's to end.
//
// Mutations: change the file for a check; restart the node for what it has already; answer before the node is at work; check
// the next start with the file as it is; have it start as its command line says.
func TestANodeIsChangedAtTheTerminal(t *testing.T) {
	// Which takes a node that nobody else reaches, and the program alone knows that.
	node := runsNode(t, "-dev-principal", "ada")
	holds := func() string {
		t.Helper()
		text, err := os.ReadFile(node.cfg)
		if err != nil {
			t.Fatal(err)
		}
		return string(text)
	}
	set := func(args ...string) (string, error) {
		t.Helper()
		return node.told("set", args...)
	}
	was := holds()
	if said, err := set("node.labels.disk=fast", "-check"); err != nil || !strings.HasSuffix(said, "cli-test would change that and restart.\n") {
		t.Errorf("a check = %v, said %q", err, said)
	}
	for refused, setting := range map[string]string{
		"docs/": "store.path=/srv/elsewhere.db",
		"-roles on this node's command line gives it": `node.roles=["data"]`,
		"node.max_concurrent":                         "node.max_concurrent=-1",
		"-dev-principal only works on loopback":       "api.host=0.0.0.0",
	} {
		if said, err := set(setting); err == nil || !strings.Contains(err.Error(), refused) {
			t.Errorf("%s = %v, said %q, want it refused for %q", setting, err, said, refused)
		}
	}
	if now := holds(); now != was {
		t.Fatalf("what was checked or refused leaves the file as\n%s", now)
	}

	said, err := set("node.labels.disk=fast", "-wait")
	if err != nil || !strings.HasSuffix(said, "cli-test is back.\nThe node got to work with that.\n") {
		t.Fatalf("a change = %v, said %q", err, said)
	}
	kept := holds()
	if kept != strings.Replace(was, "  id: cli-test\n", "  id: cli-test\n  labels:\n    disk: fast\n", 1) {
		t.Errorf("the file holds\n%s\nand held\n%s", kept, was)
	}
	if said, err := set("node.labels.disk=fast"); err != nil || said != "cli-test has that already, so nothing changes.\n" {
		t.Errorf("the same again = %v, said %q", err, said)
	}

	if said, err := node.told("restart", "-mode", "maintenance", "-wait"); err != nil || !strings.Contains(said, "cli-test is back.") {
		t.Fatalf("a restart in maintenance = %v, said %q", err, said)
	}
	// Right in itself, and nothing that a start gets past: another program has that port.
	taken, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer taken.Close()
	port := strconv.Itoa(taken.Addr().(*net.TCPAddr).Port)
	if said, err := set("api.port="+port, "-wait"); err == nil || !strings.Contains(err.Error(), "address already in use") {
		t.Errorf("a change it can't run with = %v, said %q", err, said)
	}
	if is, now := theChange(t, node.cfg); is.State != settingsfile.ChangePutBack || now != kept {
		t.Errorf("the change is %+v, and the file holds\n%s", is, now)
	}
	// The start it was told of, the one that failed at the change, and the one after that.
	if asked := strings.Count(node.out.String(), `"msg":"start_mode_asked"`); asked != 3 {
		t.Errorf("%d of its starts were asked to run in maintenance, want the three since somebody asked for it", asked)
	}
	node.ends("was changed at the terminal")
}
