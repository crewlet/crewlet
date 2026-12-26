package executor

import (
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/prereqtest"
	"github.com/crewlet/crewlet/internal/programtest"
	"github.com/crewlet/crewlet/internal/sandbox"
)

// WHERE AN OPENCODE BOX COMPACTS A CONTINUED SESSION'S FIRST REQUEST, decided
// from what the read brought back ([openCodePointOf]): each case hands it
// model.list's and config.get's answers as a box of the release would.

// pointModel is one model.list record of provider/model: its context and
// input limits (0 leaves one unset) and its release time.
type pointModel struct {
	provider, model string
	context, input  int64
	released        int64
	extra           string
}

// modelsAnswer is model.list's answer listing models.
func modelsAnswer(models ...pointModel) []byte {
	var records []string
	for _, m := range models {
		limit := fmt.Sprintf(`"context":%d,"output":32000`, m.context)
		if m.input > 0 {
			limit += fmt.Sprintf(`,"input":%d`, m.input)
		}
		records = append(records, fmt.Sprintf(`{"id":%q,"modelID":%q,"providerID":%q,"limit":{%s},`+
			`"time":{"released":%d},"cost":[]%s}`, m.model, m.model, m.provider, limit, m.released, m.extra))
	}
	return []byte(`{"location":"/box/models.json","data":[` + strings.Join(records, ",") + `]}`)
}

// configAnswer is config.get's answer holding documents, lowest first, each a
// document's info as JSON, and the box's configuration directory.
func configAnswer(documents ...string) []byte {
	entries := []string{`{"type":"directory","path":"/box/.config/opencode"}`}
	for i, info := range documents {
		entries = append(entries, fmt.Sprintf(`{"type":"document","path":"/box/doc-%d.json","info":%s}`, i, info))
	}
	return []byte("[" + strings.Join(entries, ",") + "]")
}

// listingOf is the script's lines of a read whose steps all ran, run in /w,
// with more after them.
func listingOf(more ...string) string {
	lines := append([]string{"status plugins 0", "status models 0", "status config 0", "dir /box/.config/opencode",
		"dir /w/.opencode", "dir /.opencode"}, more...)
	return strings.Join(lines, "\n") + "\n"
}

// stated is a document stating stub/m's limit at context, a model the
// catalog does not list.
func stated(context int64) string {
	return fmt.Sprintf(`{"providers":{"stub":{"models":{"m":{"limit":{"context":%d}}}}}}`, context)
}

// readPoint is the point a box of release decides for the launch's stub/m,
// the session written by release, from models, the documents and the lines.
func readPoint(release string, models []byte, config []byte, listing string) sandbox.BoxPoint {
	ask := sandbox.PointAsk{Model: "stub/m", Release: release, Writer: release}
	return openCodePointOf(ask, openCodeAnswers{release: release, models: models, config: config,
		listing: listing})
}

// A DEFAULTED LIMIT IS NO POINT. OpenCode holds a model nothing states the
// limit of to its default record's 200,000 tokens, which may not be its
// server's window. Stated, IN THIS ORDER: a document states its context or
// input limit; else the catalog listed it, which its record's release time
// says, unless a document set that time (`releaseDate`), which leaves the
// limit the default's. A document entry that sets only options on a catalog
// model leaves the catalog's limit stated.
//
// Mutation: read a release time above zero as stated whatever a document set,
// and the releaseDate case goes red.
func TestADefaultedLimitIsNoPoint(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		released int64
		document string
		want     sandbox.PointMark
	}{
		{name: "nothing states it", want: sandbox.PointDefaulted},
		{name: "a document sets its release date", released: 1793923200000,
			document: `{"providers":{"stub":{"models":{"m":{"releaseDate":"2026-11-01"}}}}}`,
			want:     sandbox.PointDefaulted},
		{name: "the catalog lists it", released: 1793923200000},
		{name: "a document sets options on a catalog model", released: 1793923200000,
			document: `{"providers":{"stub":{"models":{"m":{"options":{"temperature":0}}}}}}`},
		{name: "a document states it", document: stated(200000)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var docs []string
			if tc.document != "" {
				docs = append(docs, tc.document)
			}
			got := readPoint("2.3.2", modelsAnswer(pointModel{provider: "stub", model: "m", context: 200000,
				released: tc.released}), configAnswer(docs...), listingOf())
			if got.Mark != tc.want || (tc.want == "" && got.Tokens != 170000) {
				t.Errorf("the point is %+v, want mark %q (and 170,000 where none)", got, tc.want)
			}
		})
	}
}

// A ZERO LIMIT IS NO POINT WHERE COMPACTION IS ON. A catalog model with no
// limit is built with a limit of zero, and OpenCode's point function answers
// infinity for it, so only the provider's refusal compacts it, at a size
// nothing here knows; with compaction off it is sent whole as any model is.
//
// Mutation: read a zero limit as a point never reached, and this goes red.
func TestAZeroLimitIsNoPointWhereCompactionIsOn(t *testing.T) {
	t.Parallel()
	models := modelsAnswer(pointModel{provider: "stub", model: "m", released: 1793923200000})
	if got := readPoint("2.3.2", models, configAnswer(), listingOf()); got.Mark != sandbox.PointNoLimit ||
		got.Never {
		t.Errorf("a zero limit with compaction on reads %+v, want %q", got, sandbox.PointNoLimit)
	}
	off := configAnswer(`{"compaction":{"auto":false}}`)
	if got := readPoint("2.3.2", models, off, listingOf()); got.Mark != "" || !got.Never {
		t.Errorf("a zero limit with compaction off reads %+v, want never compacted", got)
	}
}

// COMPACTION OFF SENDS WHOLE WHATEVER THE COUNT. `compaction.auto: false`
// skips every reason but a manual one, the provider's refusal included, so
// the session is sent whole however long it is; the highest document that
// sets the key decides it.
//
// Mutation: read compaction off as a zero limit, or take the lowest
// document's word, and a case goes red.
func TestCompactionOffSendsWholeWhateverTheCount(t *testing.T) {
	t.Parallel()
	models := modelsAnswer(pointModel{provider: "stub", model: "m", context: 200000})
	off := readPoint("2.3.2", models, configAnswer(stated(200000), `{"compaction":{"auto":false}}`),
		listingOf())
	if off.Mark != "" || !off.Never || !off.SendsWhole(&sandbox.ResumedCount{Tokens: 900000}, "stub", "brief") {
		t.Errorf("compaction off reads %+v, want a session sent whole whatever its count", off)
	}
	on := readPoint("2.3.2", models, configAnswer(`{"compaction":{"auto":false}}`, stated(200000),
		`{"compaction":{"auto":true}}`), listingOf())
	if on.Never || on.Tokens != 170000 {
		t.Errorf("compaction turned on by the highest document reads %+v, want 170,000", on)
	}
}

// THE HIGHEST DOCUMENT'S BUFFER MOVES THE POINT. A buffer below the limit is
// held back from it; the highest document that sets one decides it; a
// `"N%"` takes that share of the limit, rounded half up; a buffer at or past
// the limit leaves the share.
//
// Mutation: take the lowest document's buffer, or apply a buffer past the
// limit, and a case goes red.
func TestTheHighestDocumentsBufferMovesThePoint(t *testing.T) {
	t.Parallel()
	models := modelsAnswer(pointModel{provider: "stub", model: "m", context: 200000})
	for _, tc := range []struct {
		name, release string
		documents     []string
		want          int64
		mark          sandbox.PointMark
	}{
		{name: "the highest of two", release: "2.3.2", want: 170000,
			documents: []string{`{"compaction":{"buffer":40000}}`, `{"compaction":{"buffer":30000}}`}},
		{name: "a share on 2.3.2", release: "2.3.2", want: 175000,
			documents: []string{`{"compaction":{"buffer":"12.5%"}}`}},
		{name: "a share rounded half up", release: "2.3.2", want: 200000 - 25001,
			documents: []string{`{"compaction":{"buffer":"12.5005%"}}`}},
		{name: "a share that is no number", release: "2.3.2", mark: sandbox.PointUnread,
			documents: []string{`{"compaction":{"buffer":"ten%"}}`}},
		{name: "past the limit on 2.3.2", release: "2.3.2", want: 170000,
			documents: []string{`{"compaction":{"buffer":250000}}`}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := readPoint(tc.release, models, configAnswer(append([]string{stated(200000)},
				tc.documents...)...), listingOf())
			if got.Mark != tc.mark || (tc.mark == "" && got.Tokens != tc.want) {
				t.Errorf("the point is %+v, want %d (mark %q)", got, tc.want, tc.mark)
			}
		})
	}
}

// THE SHARE. With no buffer, OpenCode holds back the larger of fifteen
// hundredths of the limit and 16,000 tokens once the limit is twice that
// (measured at its boundaries on 2.3.2); a limit under 32,000 holds back the
// share alone.
//
// Mutation: take a tenth, or hold back 16,000 under 32,000, and a case goes
// red.
func TestTheShareHoldsBackFifteenHundredths(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		release string
		limit   int64
		want    int64
	}{
		{"2.3.2", 200000, 170000}, {"2.3.2", 300000, 255000}, {"2.3.2", 100000, 84000},
		{"2.3.2", 20000, 17000},
	} {
		models := modelsAnswer(pointModel{provider: "stub", model: "m", context: tc.limit})
		got := readPoint(tc.release, models, configAnswer(stated(tc.limit)), listingOf())
		if got.Mark != "" || got.Tokens != tc.want {
			t.Errorf("OpenCode %s at a limit of %d reads %+v, want %d", tc.release, tc.limit, got, tc.want)
		}
	}
}

// THE LIMIT IS THE SMALLER OF INPUT AND CONTEXT. OpenCode takes the smaller of
// a model's input and context limits where both are set.
//
// Mutation: take the input limit where both are set, and this goes red.
func TestTheLimitIsTheSmallerOfInputAndContext(t *testing.T) {
	t.Parallel()
	models := modelsAnswer(pointModel{provider: "stub", model: "m", context: 200000, input: 300000})
	got := readPoint("2.3.2", models, configAnswer(stated(200000)), listingOf())
	if got.Mark != "" || got.Tokens != 170000 {
		t.Errorf("OpenCode 2.3.2 with input 300,000 and context 200,000 reads %+v, want 170,000", got)
	}
}

// A NATIVE COMPACTION OR CONTEXT MANAGEMENT IS NO POINT. A model whose
// compaction is its provider's own compacts by a rule nothing here reads, and
// a provider's contextManagement option edits the conversation server-side:
// set in a document on the launch's provider, or carried in the model's
// settings. Another provider's option is not the launch's.
//
// Mutation: ignore either, and a case goes red.
func TestANativeCompactionOrContextManagementIsNoPoint(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		model    pointModel
		document string
		want     sandbox.PointMark
	}{
		{name: "native compaction", model: pointModel{extra: `,"compaction":{"type":"native"}`},
			want: sandbox.PointNative},
		{name: "a document's option", want: sandbox.PointContextManagement,
			document: `{"providers":{"stub":{"settings":{"contextManagement":{"edits":[]}}}}}`},
		{name: "the model's settings", want: sandbox.PointContextManagement,
			model: pointModel{extra: `,"settings":{"contextManagement":{}}`}},
		{name: "another provider's option",
			document: `{"providers":{"other":{"settings":{"contextManagement":{}}}}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			m := tc.model
			m.provider, m.model, m.context = "stub", "m", 200000
			docs := []string{stated(200000)}
			if tc.document != "" {
				docs = append(docs, tc.document)
			}
			if got := readPoint("2.3.2", modelsAnswer(m), configAnswer(docs...), listingOf()); got.Mark != tc.want {
				t.Errorf("the point is %+v, want mark %q", got, tc.want)
			}
		})
	}
}

// A PLUGIN OTHER THAN THE ENGINE'S IS NO POINT. A plugin runs in the server and
// can compact the session or add to it before the first request, so a
// document's plugin, a plugin in a folder the read listed, and a
// configuration directory the read did not list for plugins are each no
// point; a document's removal of a plugin adds nothing.
//
// Mutation: leave the folders unread, or the unlisted directory, and a case
// goes red.
func TestAPluginOtherThanTheEnginesIsNoPoint(t *testing.T) {
	t.Parallel()
	models := modelsAnswer(pointModel{provider: "stub", model: "m", context: 200000})
	for _, tc := range []struct {
		name     string
		document string
		listing  string
		config   []byte
		want     sandbox.PointMark
	}{
		{name: "a document's plugin", document: `{"plugins":[{"package":"@acme/compactor","options":{"k":1}}]}`,
			want: sandbox.PointPlugin},
		{name: "a folder's plugin", listing: listingOf("plugin /w/.opencode/plugins/compactor"),
			want: sandbox.PointPlugin},
		{name: "a directory the read did not list", want: sandbox.PointPlugin,
			config: []byte(`[{"type":"directory","path":"/elsewhere/opencode"},` +
				`{"type":"document","path":"/d","info":` + stated(200000) + `}]`)},
		{name: "a removal", document: `{"plugins":["-@acme/compactor"]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			config := tc.config
			if config == nil {
				docs := []string{stated(200000)}
				if tc.document != "" {
					docs = append(docs, tc.document)
				}
				config = configAnswer(docs...)
			}
			listing := tc.listing
			if listing == "" {
				listing = listingOf()
			}
			if got := readPoint("2.3.2", models, config, listing); got.Mark != tc.want {
				t.Errorf("the point is %+v, want mark %q", got, tc.want)
			}
		})
	}
}

// A BOX'S POINT IS READ WHERE IT CONTINUES THE WRITER'S SESSION: its own, or one
// an older release wrote, the floor's and later. A box older than the writer, and
// a writer below the floor or not recorded, are no pair; a box below the floor is
// no point whoever wrote the session.
//
// Mutation: read a pair of one release alone, or drop the pair's check, and a
// case goes red.
func TestABoxsPointIsReadWhereItContinuesTheWritersSession(t *testing.T) {
	t.Parallel()
	models := modelsAnswer(pointModel{provider: "stub", model: "m", context: 200000})
	for _, tc := range []struct {
		box, writer string
		want        sandbox.PointMark
	}{
		{"2.3.2", "2.3.2", ""}, {"2.6.7", "2.6.7", ""}, {"2.6.7", "2.3.2", ""}, {"9.0.0", "2.6.7", ""},
		{"2.3.2", "2.6.7", sandbox.PointPair}, {"2.6.7", "2.3.1", sandbox.PointPair}, {"2.6.7", "", sandbox.PointPair},
		{"2.3.1", "2.3.1", sandbox.PointRelease}, {"", "2.3.2", sandbox.PointRelease},
	} {
		ask := sandbox.PointAsk{Model: "stub/m", Release: tc.box, Writer: tc.writer}
		got := openCodePointOf(ask, openCodeAnswers{release: tc.box, models: models,
			config: configAnswer(stated(200000)), listing: listingOf()})
		if got.Mark != tc.want {
			t.Errorf("a box of %q judging a session %q wrote reads %+v, want mark %q", tc.box, tc.writer, got,
				tc.want)
		}
	}
}

// THE READ KEEPS NO VALUE IT WAS HANDED. config.get answers a document's
// `{env:…}` and `{file:…}` references resolved, so a plugin's options and a
// provider's settings may hold a credential: the point keeps the plugins'
// packages alone, and no field of it holds a value it was answered.
//
// Mutation: keep a plugin's options, or the raw answer in Why, and this goes
// red.
func TestTheReadKeepsNoValueItWasHanded(t *testing.T) {
	t.Parallel()
	const secret = "sk-test-0000-resolved-from-a-file-reference"
	models := modelsAnswer(pointModel{provider: "stub", model: "m", context: 200000,
		extra: `,"settings":{"apiKey":"` + secret + `"}`})
	config := configAnswer(stated(200000),
		`{"providers":{"stub":{"settings":{"apiKey":"`+secret+`"}}},`+
			`"plugins":[{"package":"@acme/compactor","options":{"token":"`+secret+`"}}]}`)
	got := readPoint("2.3.2", models, config, listingOf())
	if got.Mark != sandbox.PointPlugin || len(got.Plugins) != 1 || got.Plugins[0] != "@acme/compactor" {
		t.Fatalf("the point is %+v, want the plugin named by its package", got)
	}
	if strings.Contains(fmt.Sprintf("%#v", got), secret) {
		t.Errorf("the point keeps a value it was answered: %#v", got)
	}
}

// PLUGINS THAT NEVER START ARE AN UNREAD POINT, never an absent model: the
// read gives up inside its own wait, asks the catalog nothing, stops the server
// it started, and says which step failed. On a clock that stands until
// plugin.list is asked a second time and is then past the wait, so a server slow
// to start costs none of it, and the first answer is read whole.
//
// Mutation: ask model.list whatever plugin.list answered, or drop "plugins"
// from the steps a read fails by, and this goes red.
func TestPluginsThatNeverStartLeaveThePointUnread(t *testing.T) {
	t.Parallel()
	p := Paths{Home: t.TempDir()}
	if err := os.MkdirAll(p.BinDir(), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := programtest.WriteFile(p.BinDir()+"/opencode", []byte(`#!/bin/sh
echo "$*" >> "$HOME/calls"
case "$1" in
serve) trap ': > "$HOME/stopped"; exit 0' TERM
  echo 'server listening on http://127.0.0.1:4242'; echo 'server password pw'
  i=0; while [ "$i" -lt 600 ]; do sleep 0.1; i=$((i+1)); done ;;
*) echo '{"data":[]}' ;;
esac
`), 0o755); err != nil {
		t.Fatal(err)
	}
	times := openCodePointTimes()
	times.clock = `n=$(grep -c plugin.list "$HOME/calls" 2> /dev/null); ` +
		`if [ "${n:-0}" -lt 2 ]; then echo 1000000; else echo 1003600; fi`
	sh := prereqtest.OnPath(t, "sh", "the case runs the box's script", "install a POSIX shell")
	cmd := exec.Command(sh, "-c", openCodePointScript(p, p.OpenCodePoint(), "", times))
	cmd.Dir, cmd.Env = p.Home, []string{"HOME=" + p.Home, "PATH=/usr/bin:/bin"}
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("the read failed: %v", err)
	}
	point := openCodePointOf(sandbox.PointAsk{Model: "stub/m", Writer: "2.6.7"},
		openCodeAnswers{release: "2.6.7", listing: string(out)})
	if point.Mark != sandbox.PointUnread || !strings.Contains(point.Why, "plugins") {
		t.Errorf("the point reads %+v, want it unread for its plugins", point)
	}
	calls, err := os.ReadFile(p.Home + "/calls")
	if err != nil || !strings.Contains(string(calls), "plugin.list") || strings.Contains(string(calls), "model.list") {
		t.Errorf("the server was asked %q (%v), want plugin.list and no model.list", calls, err)
	}
	if _, err = os.Stat(p.Home + "/stopped"); err != nil {
		t.Errorf("the read's server was not stopped: %v", err)
	}
}

// THE LAST LOOK AT THE PLUGINS ENDS WITH THE WAIT FOR THEM, however long a call
// may take otherwise: past it, the answers and the server's stop would run past
// the read's own bound. On a clock that moves a second a reading.
//
// Mutation: give plugin.list a call's whole bound, and this goes red.
func TestTheLastLookAtThePluginsEndsWithTheWait(t *testing.T) {
	t.Parallel()
	p := Paths{Home: t.TempDir()}
	if err := os.MkdirAll(p.BinDir(), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := programtest.WriteFile(p.BinDir()+"/opencode", []byte(`#!/bin/sh
case "$1" in
serve) echo 'server listening on http://127.0.0.1:4242'; echo 'server password pw' ;;
esac
exec sleep 1000
`), 0o755); err != nil {
		t.Fatal(err)
	}
	ticks := p.Home + "/ticks"
	times := openCodePointTimes()
	times.listen, times.call = 6*time.Second, 40*time.Second
	times.clock = "echo >> " + ticks + "; echo $((1000000 + $(wc -l < " + ticks + ")))"
	sh := prereqtest.OnPath(t, "sh", "the case runs the box's script", "install a POSIX shell")
	cmd := exec.Command(sh, "-c", openCodePointScript(p, p.OpenCodePoint(), "", times))
	cmd.Dir, cmd.Env = p.Home, []string{"HOME=" + p.Home, "PATH=/usr/bin:/bin"}
	out, err := cmd.Output()
	if err != nil || !strings.Contains(string(out), "status plugins 1\n") {
		t.Fatalf("the read said %q (%v), want its plugins never started", out, err)
	}
	read, err := os.ReadFile(ticks)
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(string(read), "\n"); n >= int(times.call/time.Second) {
		t.Errorf("the wait of %s for the plugins ended after %d s of its clock", times.listen, n)
	}
}
