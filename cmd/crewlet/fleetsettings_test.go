package main

import (
	"encoding/json"
	"flag"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/settingsfile"
)

// settingLine is the fields of the line that out has of the setting at path, nil for none.
func settingLine(out, path string) []string {
	for line := range strings.Lines(out) {
		if fields := strings.Fields(line); len(fields) > 0 && fields[0] == path {
			return fields
		}
	}
	return nil
}

// A NODE SAYS WHAT IT RUNS WITH, WHAT GIVES IT, AND WHAT WOULD KEEP ITS FILE FROM BEING CHANGED, through its
// engine, and at its own address while that is stopped. An engine that runs hasn't read what was edited since;
// the next one does. Whichever of the two it is, another node of the machine that reads the file finds this one.
//
// Mutations: start the engine, or what stands in for it, without its file or without holding that; have a flag
// give nothing.
func TestANodeSaysWhatItRunsWith(t *testing.T) {
	node := runsNode(t)
	settings := func(flags ...string) string {
		t.Helper()
		said, err := node.told("settings", flags...)
		if err != nil {
			t.Fatal(err)
		}
		return said
	}
	beside, err := settingsfile.Read(node.cfg)
	if err != nil {
		t.Fatal(err)
	}
	seen := func(when string) {
		t.Helper()
		if others, err := beside.Others("another"); err != nil || !slices.Equal(others, []string{"cli-test"}) {
			t.Errorf("%s, another node that reads the file finds %q (%v), want this one", when, others, err)
		}
	}
	const edited, turns = "The file was edited since the node started", "node.max_concurrent"

	said := settings()
	if roles := settingLine(said, "node.roles"); !strings.HasPrefix(said, "cli-test reads "+node.cfg+" as it starts.\n") ||
		len(roles) != 3 || roles[1] != `["data","ingress","workers"]` || roles[2] != "-roles" ||
		!slices.Equal(settingLine(said, "node.id"), []string{"node.id", "cli-test", "the", "file"}) ||
		settingLine(said, turns) != nil || strings.Contains(said, "Crewlet can't change that file") {
		t.Errorf("a node that runs says:\n%s", said)
	}
	const copies = "stream.replicas"
	if all := settingLine(settings("-all"), copies); settingLine(said, copies) != nil ||
		!slices.Equal(all, []string{copies, "1", "default"}) {
		t.Errorf("asked for all of it, it says %q of a setting nobody gave", all)
	}
	seen("while it runs")

	written, err := os.ReadFile(node.cfg)
	if err != nil {
		t.Fatal(err)
	}
	now := strings.Replace(string(written), "node:\n", "node:\n  max_concurrent: 3\n", 1)
	if err = os.WriteFile(node.cfg, []byte(now), 0o600); err != nil {
		t.Fatal(err)
	}
	if said = settings(); settingLine(said, turns) != nil || !strings.Contains(said, edited) {
		t.Errorf("a node whose file was edited says:\n%s", said)
	}
	var answer struct {
		Settings struct{ Node map[string]any }
		Refusal  struct{ Error string }
	}
	if err = json.Unmarshal([]byte(settings("-json")), &answer); err != nil || answer.Settings.Node["max_concurrent"] != 3.0 ||
		answer.Refusal.Error != "node_settings_edited" {
		t.Errorf("it answers a script %+v (%v), want what the file says now, and that it was edited", answer, err)
	}

	if said, err := node.told("stop", "-force", "-wait"); err != nil {
		t.Fatalf("a node told to stop = %v, said %q", err, said)
	}
	if said = settings(); !slices.Equal(settingLine(said, turns), []string{turns, "3", "the", "file"}) ||
		len(settingLine(said, "node.roles")) != 3 || strings.Contains(said, edited) {
		t.Errorf("a stopped node says:\n%s", said)
	}
	seen("while it is stopped")
	node.ends("was asked what it runs with")
}

// WHAT THE NODE ANSWERS IS PRINTED FOR A PERSON: what keeps the file from being changed in the node's own words, one
// that nothing could start with as that, and what became of its last change.
//
// Mutations: leave the refusal out; print an empty table; ask for the defaults only somebody else wants; say of one
// change what is so of another, or leave out why one was put back; call what the whole fleet has the node's own.
func TestANodesSettingsArePrinted(t *testing.T) {
	t.Parallel()
	const roles = `{"path": "node.roles", "value": ["data"], "from": "flag", "by": "-roles"}`
	var answer string
	var asked []string
	server := httptest.NewServer(asEngine(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked = append(asked, r.Method+" "+r.URL.RequestURI())
		_, _ = w.Write([]byte(answer))
	})))
	defer server.Close()
	conf := bootstrapForURL(t, server.URL)
	for _, tc := range []struct {
		flags         []string
		answer        string
		asks, printed string
	}{
		{nil, `{"node": "node-b", "file": "/srv/b.yaml", "effective": [` + roles + `, {"path": "node.id", "value": "node-b",
			"from": "environment", "by": "CREWLET_NODE_ID"}, {"path": "stream.replicas", "value": 3, "from": "fleet"},
			{"path": "stream.store_max_bytes", "value": 17179869184, "from": "file"}],
			"refusal": null}`, "?defaults=false",
			"node-b reads /srv/b.yaml as it starts.\n\n" +
				"SETTING                 VALUE     FROM\n" +
				"node.roles              [\"data\"]  -roles\n" +
				"node.id                 node-b    CREWLET_NODE_ID\n" +
				"stream.replicas         3         the whole fleet\n" +
				"stream.store_max_bytes  16 GiB    the file\n\n" +
				"Every other setting is at its default, which -all lists.\n"},
		{[]string{"-all"}, `{"node": "node-b", "file": "/srv/b.yaml", "effective": [{"path": "node.managed_by", "value": "",
			"from": "somewhere new"}], "refusal": {"detail": "Ansible writes it.", "hint": "Ask Ansible."}}`, "",
			"node-b reads /srv/b.yaml as it starts.\n\n" +
				"SETTING          VALUE  FROM\n" +
				"node.managed_by  \"\"     somewhere new\n\n" +
				"Crewlet can't change that file for you. Ansible writes it. Ask Ansible.\n"},
		{nil, `{"node": "node-b", "file": "/srv/b.yaml", "effective": [], "refusal": null}`, "?defaults=false",
			"node-b reads /srv/b.yaml as it starts.\n\n" +
				"It can't start with what the file holds now: `crewlet validate` says why, there.\n"},
	} {
		answer = tc.answer
		out, stderr, err := cli(t, append([]string{"fleet", "settings", "node-b", conf}, tc.flags...)...)
		if err != nil || out != tc.printed {
			t.Errorf("%s is printed as (%v):\n%s\nwant:\n%s\n%s", tc.answer, err, out, tc.printed, stderr)
		}
		if got := asked[len(asked)-1]; got != "GET /fleet/settings/node-b"+tc.asks {
			t.Errorf("it asked %s, want ?%s", got, tc.asks)
		}
	}
	at := time.Date(2026, 4, 1, 9, 0, 0, 0, time.UTC)
	for _, tc := range []struct{ change, became string }{
		{`"untried"`, "The node's next start tries that."},
		{`"trying"`, "The node is starting with that, and goes back to what it had where it isn't at work within 10 minutes."},
		{`"trying", "keep_by": "2026-04-01T09:12:00Z"`, "The node is at work with that, and goes back to what it had at " +
			at.Add(12*time.Minute).Local().Format(time.TimeOnly) + " unless somebody has it keep that: crewlet fleet set node-b -keep"},
		{`"kept"`, "The node got to work with that, and keeps it."},
		{`"put_back", "why": "no such folder"`,
			"The node didn't keep that, so the file is as it was before. It says why: no such folder"},
		{`"overwritten"`, "Somebody edited the file before that was tried out, so it is as they left it."},
		{`"halved"`, "This build doesn't know what became of that: halved"},
	} {
		answer = `{"node": "node-b", "file": "/srv/b.yaml", "effective": [` + roles + `], "change": {"by": "ada",
			"at": "2026-04-01T09:00:00Z", "settings": ["api.port", "node.labels"], "state": ` + tc.change + `}, "refusal": null}`
		out, stderr, err := cli(t, "fleet", "settings", "node-b", conf)
		want := "\n\nada changed api.port and node.labels there through Crewlet at " + at.Local().Format(time.DateTime) + ". " +
			tc.became + "\n"
		if err != nil || !strings.HasSuffix(out, want) {
			t.Errorf("a change that is %s is printed as (%v):\n%s\nwant at its end:%s\n%s", tc.change, err, out, want, stderr)
		}
	}
}

// EVERY FLAG THAT LIES OVER THE NODE'S FILE IS SAID TO, with the value it gives: somebody who changes the file
// otherwise sees nothing come of it. One that gives no setting is named here, so a new one is decided on.
//
// Mutations: leave a flag out of the table, or name another setting; say what a flag that was overruled gives.
func TestEveryFlagThatGivesASettingIsSaidTo(t *testing.T) {
	t.Parallel()
	file, err := settingsfile.Read(bootstrapForURL(t, "http://127.0.0.1:1"))
	if err != nil {
		t.Fatal(err)
	}
	gives := func(args ...string) map[string]config.SettingInForce {
		t.Helper()
		flags, err := parseNodeFlags("run", append([]string{file.Path()}, args...), t.Output())
		if err != nil {
			t.Fatal(err)
		}
		s := flags.settingsFile(file, "", true)
		held, err := config.InForce(s.File.Text(), nil, s.Flags, s.Over)
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]config.SettingInForce{}
		for _, is := range held {
			if is.From == config.FromFlag {
				out[is.Path] = is
			}
		}
		return out
	}
	settings := map[string]struct {
		given, path string
		value       any
	}{
		"roles":      {"-roles=data,ingress", "node.roles", `["data","ingress"]`},
		"api-host":   {"-api-host=0.0.0.0", "api.host", `"0.0.0.0"`},
		"api-port":   {"-api-port=8123", "api.port", `8123`},
		"log-level":  {"-log-level=error", "logging.level", `"error"`},
		"log-format": {"-log-format=json", "logging.format", `"json"`},
		"log-file":   {"-log-file=/var/log/crewlet.log", "logging.file.path", `"/var/log/crewlet.log"`},
		"debug":      {"-debug", "logging.level", `"debug"`},
	}
	none := []string{"check", "company", "config", "dev-principal", "import-company", "mode"}
	flags, err := parseNodeFlags("run", nil, t.Output())
	if err != nil {
		t.Fatal(err)
	}
	flags.set.VisitAll(func(f *flag.Flag) {
		if _, over := settings[f.Name]; over == slices.Contains(none, f.Name) {
			t.Errorf("-%s: does it give a setting, and which?", f.Name)
		}
	})
	for name, tc := range settings {
		is := gives(tc.given)[tc.path]
		if value, _ := json.Marshal(is.Value); string(value) != tc.value || is.By != "-"+name {
			t.Errorf("%s: %s is %s, by %q", tc.given, tc.path, value, is.By)
		}
	}
	if is := gives("-debug", "-log-level=error"); len(is) != 1 || is["logging.level"].By != "-debug" {
		t.Errorf("of the two that give the level, -debug wins, and it says %+v", is)
	}
	for _, tc := range []struct {
		args []string
		want config.FlagSettings
	}{
		{[]string{"-debug=false", "-dev-principal=ada@example.com"}, nil}, // Which say nothing of any setting.
		{[]string{"-log-file", ""}, config.FlagSettings{"logging.file": "-log-file"}},
	} {
		flags, err := parseNodeFlags("run", tc.args, t.Output())
		if err != nil {
			t.Fatal(err)
		}
		if got := flags.gives(); !maps.Equal(got, tc.want) {
			t.Errorf("%q is said to give %v, want %v", tc.args, got, tc.want)
		}
	}
}
