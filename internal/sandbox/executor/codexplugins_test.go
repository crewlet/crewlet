package executor_test

import (
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
)

// A CODEX RUN HAS THE PLUGINS ITS SETTINGS SWITCH ON BEFORE ITS CODEX STARTS, THROUGH A WHOLE RUN: each comes by
// Codex's own commands, before the server that is asked for the box's hooks, a plugin's among them, and before the
// run's; the one that doesn't come is named in the run's transcript, and ends nothing. The box's own settings are as
// they were, nothing of the step is left, and the run's thread is found past what the step said. So it goes at each
// launch, and a run that switches none on asks for none. Only the questions a launch asks its Codex are asked with
// plugins off, since each would begin to fetch them.
//
// Mutations, each red: bring them after the hooks are asked for, or beside the run; read the thread off the stream's
// first two lines; hand the run the question's flag, or leave it out of the question; say nothing in the stream.
func TestACodexRunHasItsPluginsBeforeItsCodexStarts(t *testing.T) {
	t.Parallel()
	runner, box, record := codexBox(t, "0.180.0")
	home := executor.PathsFor(box).CodexHome()
	const (
		settings = "[marketplaces.m]\nsource_type = \"git\"\nsource = \"https://example.com/m.git\"\n\n" +
			"[plugins.\"p@m\"]\nenabled = true\n\n[plugins.\"gone@m\"]\nenabled = true\n"
		off = "features.plugins=false"
	)
	plantFile(t, filepath.Join(home, "config.toml"), settings)
	answer := func(on string) string {
		return `{"id":2,"result":{"config":{},"layers":[` +
			`{"name":{"type":"sessionFlags"},"config":{"features":{"plugins":false}}},` +
			`{"name":{"type":"user","file":"/asked/config.toml"},"config":{` +
			`"marketplaces":{"m":{"source_type":"git","source":"https://example.com/m.git"}},` +
			`"plugins":{"p@m":{"enabled":` + on + `},"gone@m":{"enabled":` + on + `}}}}]}}`
	}
	plantFile(t, filepath.Join(record, "config-read"), answer("true"))
	plantFile(t, filepath.Join(record, "plugin"), `for f in server-argv hooks-argv; do
	[ ! -e "$rec/$f" ] || echo "$f" >> "$rec/before-plugins"
done
case "$*" in
"plugin marketplace upgrade --json -- m") mkdir -p "$CODEX_HOME/plugins/cache/m/p/1.0.0" "$CODEX_HOME/.tmp/marketplaces/m"
	cp "$CODEX_HOME/config.toml" "$rec/plugin-config";;
"plugin add --json -- gone@m") echo 'Error: plugin `+"`gone` was not found in marketplace `m`"+`' >&2; exit 1;;
*) exit 2;;
esac
`)
	req := sandbox.RunRequest{Brief: "go", MCPServers: loadsBridge}
	res := codexHooksRun(t, runner, box, req)
	if !res.Success || res.Text != "done" || res.SessionID != codexStandInThread {
		t.Errorf("the run ends with success %v, %q (%s) and the session %q, want its answer on Codex's thread",
			res.Success, res.Text, res.Error, res.SessionID)
	}
	asks := []string{"plugin marketplace upgrade --json -- m", "plugin add --json -- gone@m"}
	if got := recorded(t, record, "plugins-asked"); !slices.Equal(got, asks) {
		t.Errorf("Codex is asked for the plugins by %q, want %q", got, asks)
	}
	if raw, err := os.ReadFile(filepath.Join(record, "before-plugins")); err == nil { //nolint:gosec // the case's own file
		t.Errorf("before its plugins came the run had started what writes\n%s", raw)
	}
	set := recordedFile(t, record, "plugin-config")
	if !strings.Contains(set, "https://example.com/m.git") || !strings.Contains(set, "[analytics]\nenabled = false") {
		t.Errorf("Codex's commands go by\n%s\nwant the marketplace's settings, and no reports", set)
	}
	if _, err := os.Stat(filepath.Join(home, "plugins", "cache", "m", "p", "1.0.0")); err != nil {
		t.Errorf("the plugin is not the box's: %v", err)
	}
	if now := boxFile(t, box, home+"/config.toml"); now != settings {
		t.Errorf("the box's own settings are now\n%s", now)
	}
	if left, err := filepath.Glob(executor.PathsFor(box).CodexRepo() + "/plugins"); err != nil || len(left) != 0 {
		t.Errorf("the step left %q (%v)", left, err)
	}
	decoder := executor.Codex{}.Events()
	for line := range strings.Lines(boxFile(t, box, executor.Codex{}.Output(executor.PathsFor(box)).Stdout)) {
		decoder.Line([]byte(line))
	}
	const note = "[note] the plugin gone@m, which ~/.codex/config.toml switches on, was not there as the run began: " +
		"plugin `gone` was not found in marketplace `m`"
	if said := strings.Join(decoder.Entries(true), "\n"); strings.Count(said, note) != 1 {
		t.Errorf("the run's transcript is\n%s\nwant it to say once\n%s", said, note)
	}
	for argv, asked := range map[string]bool{"guard-argv": true, "hooks-argv": false, "server-argv": false} {
		if got := recorded(t, record, argv); slices.Contains(got, off) != asked {
			t.Errorf("%s holds %q: %t, want %t", argv, off, !asked, asked)
		}
	}

	if res = codexHooksRun(t, runner, box, req); !res.Success {
		t.Fatalf("the next run failed: %s", res.Error)
	}
	if got, want := recorded(t, record, "plugins-asked"), slices.Repeat(asks, 2); !slices.Equal(got, want) {
		t.Errorf("by the next launch in the box Codex was asked for the plugins by %q, want %q", got, want)
	}
	plantFile(t, filepath.Join(record, "config-read"), answer("false"))
	if res = codexHooksRun(t, runner, box, req); !res.Success {
		t.Fatalf("a run with no plugin on failed: %s", res.Error)
	}
	if got := recorded(t, record, "plugins-asked"); len(got) != 2*len(asks) {
		t.Errorf("a run with no plugin on had Codex asked by %q", got[2*len(asks):])
	}
}

// WHAT IS NOT THERE OF A CODEX RUN'S PLUGINS IS SAID ONCE, by the file that switches each on and why, a marketplace
// that could not be fetched by its name, and a tool server the run goes without by its plugin's. Codex's own word,
// as it starts, that it could not update a marketplace is none of the run's where the launch just did, and is said
// of any other. A run whose Codex printed nothing is said to have, whatever stands in its stream before it.
//
// Mutations, each red: say it for each plugin apart; leave out the marketplace, or the servers; put no bound on the
// notes; leave Codex's word out of every marketplace, or of none; take the script's line for Codex's.
func TestACodexRunsTranscriptSaysWhichPluginsAreNotThere(t *testing.T) {
	t.Parallel()
	const (
		by         = `"by":"~/.codex/config.toml"`
		switchedOn = ", which ~/.codex/config.toml switches on, "
		unfetched  = "Codex could not update marketplace `m`: git ls-remote marketplace source failed"
		farFailed  = `,"market":"far","why":"fatal: unable to access"`
		another    = "the model m is unknown"
	)
	event := func(fetched string, missing ...string) string {
		return `{"type":"crewlet.codex_plugins","fetched":[` + fetched + `],"missing":[` + strings.Join(missing, ",") + `]}`
	}
	missing := func(plugin, more string) string { return `{"plugin":"` + plugin + `",` + by + more + `}` }
	codexSays := func(words string) string {
		return `{"type":"item.completed","item":{"id":"item_0","type":"error","message":"` + words + `"}}`
	}
	var many, few []string
	for i := range 7 {
		n := strconv.Itoa(i)
		many = append(many, `{"plugin":"p@m`+n+`","by":"/etc/`+n+`","why":"w"}`)
		if i < 5 {
			few = append(few, "the plugin p@m"+n+", which /etc/"+n+" switches on, was not there as the run began: w")
		}
	}
	for name, tc := range map[string]struct {
		stream []string
		want   []string
	}{
		"all there": {stream: []string{event(`"m"`)}},
		"one that isn't": {stream: []string{event(`"m"`, missing("gone@m", `,"why":"plugin gone was not found"`))},
			want: []string{"the plugin gone@m" + switchedOn + "was not there as the run began: plugin gone was not found"}},
		"a marketplace that failed": {
			stream: []string{event("", missing("a@far", farFailed), missing("b@far", farFailed), missing("c@near", `,"why":"x"`))},
			want: []string{"the plugins a@far and b@far" + switchedOn + "were not there as the run began: " +
				"the marketplace far could not be fetched: fatal: unable to access",
				"the plugin c@near" + switchedOn + "was not there as the run began: x"}},
		"a server the run goes without": {
			stream: []string{`{"type":"crewlet.codex_plugins","without":[` +
				missing("p@m", `,"server":"s","why":"it asks for a sign-in"`) + `]}`},
			want: []string{"the plugin p@m" + switchedOn + "is without its tool server s in this run: it asks for a sign-in"}},
		"more than a transcript names": {stream: []string{event("", many...)},
			want: append(few, "2 more notes like these left out here")},
		"Codex's word of one just fetched": {stream: []string{event(`"far","m"`), codexSays(unfetched)}},
		"Codex's word of one that was not": {stream: []string{event(`"far"`), codexSays(unfetched)}, want: []string{unfetched}},
		"Codex's word of anything else":    {stream: []string{event(`"m"`), codexSays(another)}, want: []string{another}},
		"Codex's word with no step before": {stream: []string{codexSays(unfetched)}, want: []string{unfetched}},
		"a line of another shape": {stream: []string{`{"type":"crewlet.codex_plugins","fetched":"m","missing":5}`,
			codexSays(unfetched)}, want: []string{unfetched}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			decoder := executor.Codex{}.Events()
			for _, line := range tc.stream {
				decoder.Line([]byte(line))
			}
			want := make([]string, 0, len(tc.want))
			for _, note := range tc.want {
				want = append(want, "[note] "+note)
			}
			if got := decoder.Entries(true); !slices.Equal(got, want) {
				t.Errorf("the transcript says %q, want %q", got, want)
			}
		})
	}
	silent := executor.Codex{}
	if res, want := silent.Parse([]byte(event(`"m"`)+"\n")), silent.Parse(nil); res.Success || res.Error != want.Error {
		t.Errorf("a run whose Codex printed nothing ended %t with %q, want %q", res.Success, res.Error, want.Error)
	}
}
