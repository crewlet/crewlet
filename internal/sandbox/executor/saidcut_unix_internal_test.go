//go:build unix

package executor

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/sandbox"
)

// saidCuts is what each filter keeps of each text under argv, run by one script.
func saidCuts(t *testing.T, argv []string, texts []string, filters []string) []string {
	t.Helper()
	dir := t.TempDir()
	var script strings.Builder
	script.WriteString(saidShell)
	for i, text := range texts {
		if err := os.WriteFile(filepath.Join(dir, fmt.Sprint("in", i)), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(&script, "%s < in%d > out%d\n", filters[i], i, i)
	}
	cmd := exec.CommandContext(t.Context(), argv[0], append(argv[1:len(argv):len(argv)], "-c", script.String())...)
	cmd.Dir, cmd.Env = dir, append(os.Environ(), "LC_ALL=C.UTF-8") // a box's own may read characters
	if said, err := cmd.CombinedOutput(); err != nil || len(said) > 0 {
		t.Fatalf("the script ended with %v: %s", err, said)
	}
	kept := make([]string, len(texts))
	for i := range texts {
		raw, err := os.ReadFile(filepath.Join(dir, fmt.Sprint("out", i)))
		if err != nil {
			t.Fatal(err)
		}
		kept[i] = string(raw)
	}
	return kept
}

// A WORD THAT IS CUT IS LEFT OUT WHOLE, wherever in it the bound falls, from the end of
// a text and from its beginning, and every other word within the bound is kept as it
// was, in any bytes: under every shell a box may have and each one's tools.
//
// Mutations, each red: keep the bytes alone; drop a word at the end that is kept; drop
// one where the bound falls between two; read no byte past the bound.
func TestAWordThatIsCutIsLeftOutWhole(t *testing.T) {
	t.Parallel()
	const word = `{"at":"A/B-C_D.E~F*G[H]I?J\K%sL$M'N` + "\xff\xc3\xa9\xe2\x82" + `O"}`
	for _, space := range []string{" ", "\n", "\t", "\r\n"} {
		before, after := "-n caf\xc3\xa9 \xfe* first"+space, space+"then %d \\n [last] one\n"
		text := before + word + after
		var texts, filters, wants []string
		for n := 1; n < len(text); n++ {
			end, start := text[len(text)-n:], text[:n]
			if !strings.ContainsAny(text[len(text)-n-1:len(text)-n], " \n\t\r") {
				end = strings.TrimLeftFunc(end, func(r rune) bool { return !strings.ContainsRune(" \n\t\r", r) })
			}
			if !strings.ContainsAny(text[n:n+1], " \n\t\r") {
				start = start[:strings.LastIndexAny(start, " \n\t\r")+1]
			}
			for i, want := range []string{end, start} {
				if strings.Trim(want, " \n\t\r") == "" {
					want = fmt.Sprintf("(cut at %d bytes, with no whole word in them)\n", n)
				}
				texts, wants = append(texts, text), append(wants, want)
				filters = append(filters, []string{saidEnd(n), saidStart(n)}[i])
			}
		}
		t.Run(fmt.Sprintf("%q", space), func(t *testing.T) {
			t.Parallel()
			inEveryBoxShell(t, func(t *testing.T, argv []string) {
				for i, got := range saidCuts(t, argv, texts, filters) {
					if got != wants[i] {
						t.Fatalf("%s kept %q, want %q", filters[i], got, wants[i])
					}
				}
			})
		})
	}
}

// A TEXT WITHIN THE BOUND IS PASSED ON AS IT IS, its line ends and a last word that ends
// at the bound with it, less the NUL bytes no shell's variable holds. Of a longer one
// that has no whole word within the bound a line says so, whatever white space there is.
//
// Mutations, each red: drop the first word of a text as long as the bound; hold a text to
// a byte fewer; say nothing of the longer one.
func TestATextWithinTheBoundIsPassedOnAsItIs(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("x", 40)
	none := "(cut at 20 bytes, with no whole word in them)\n"
	type kept struct{ text, end, start string }
	cases := []kept{{long, none, none}, {long + "\n", none, none}, {"\n" + long, none, none}, {" " + long + " ", none, none},
		{long[:19] + "\n\n", none, long[:19] + "\n"}, {"\n\n" + long[:19], "\n" + long[:19], none},
		{strings.Repeat("\n", 30), none, none}, {"x\x00y\x00", "xy", "xy"}}
	for _, same := range []string{"", "\n", "one", "one\n\n\n", " \t one", "exactly twenty bytes", "nineteen and a line\n", "\xff\xfe\xe2\x82"} {
		cases = append(cases, kept{same, same, same})
	}
	var texts, filters, wants []string
	for _, c := range cases {
		texts, filters, wants = append(texts, c.text, c.text), append(filters, saidEnd(20), saidStart(20)), append(wants, c.end, c.start)
	}
	inEveryBoxShell(t, func(t *testing.T, argv []string) {
		for i, got := range saidCuts(t, argv, texts, filters) {
			if got != wants[i] {
				t.Errorf("%s kept %q of %q, want %q", filters[i], got, texts[i], wants[i])
			}
		}
	})
}

// errorCut is a cut by bytes of an error stream: one whose line writes to a script's own
// or reads another program's, or that reads a file a program's was sent to. shapesRead
// is the two that read an answer's shape and show nothing of it.
var (
	byteCut    = regexp.MustCompile("\\b(?:head -c|tail -c) *(?:[0-9]{2,}|%(?:\\[[0-9]+\\])?d|` *\\+)")
	shapesRead = []string{"listcursor()", `'{"data":[]'`}
	errorSent  = regexp.MustCompile(`(?:^|[^0-9&])2>>? *("\$[^"]+")`)
)

// NO SCRIPT CUTS AN ERROR STREAM BY BYTES ALONE: each goes through crsaid ([saidShell]),
// in every source file of a runner. The end of a text by bytes is an error's wherever
// it stands, but in shapesRead.
//
// Mutations, each red: cut any of the ten by bytes again.
func TestNoScriptCutsAnErrorStreamByBytesAlone(t *testing.T) {
	t.Parallel()
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	bounded := 0
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") || name == "saidcut.go" {
			continue
		}
		src, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		var sent [][]byte
		for _, m := range errorSent.FindAllSubmatch(src, -1) {
			sent = append(sent, m[1])
		}
		for i, line := range bytes.Split(src, []byte("\n")) {
			bounded += bytes.Count(line, []byte("saidEnd(")) + bytes.Count(line, []byte("saidStart("))
			cut := byteCut.Find(line)
			if cut == nil || slices.ContainsFunc(shapesRead, func(at string) bool { return bytes.Contains(line, []byte(at)) }) {
				continue
			}
			if bytes.HasPrefix(cut, []byte("tail")) || bytes.Contains(line, []byte(">&2")) || bytes.Contains(line, []byte("2>&1")) ||
				bytes.Contains(line, []byte("Error")) || slices.ContainsFunc(sent, func(at []byte) bool { return bytes.Contains(line, at) }) {
				t.Errorf("%s:%d cuts what a program said by bytes alone (%s): pass it through saidEnd or saidStart", name, i+1, cut)
			}
		}
	}
	if bounded < 10 {
		t.Errorf("%d cuts go through crsaid, want the ten there are", bounded)
	}
}

// A SCRIPT THAT CALLS crsaid HOLDS IT, once and ahead of its calls.
//
// Mutation: leave [saidShell] out of any runner's script, or of a question asked before a run.
func TestAScriptThatBoundsWhatAProgramSaidHoldsTheFunction(t *testing.T) {
	t.Parallel()
	p := Paths{Home: "/home/user"}
	scripts := map[string]string{}
	for _, h := range Registered() {
		req := sandbox.RunRequest{Brief: "x", Model: "m", MCPServers: valuedServers()}
		scripts[h.Name()] = h.Script(req, h.Session(req), p, "")
	}
	var err error
	if scripts["the question where a session is compacted"], err = copilotPointScript(t.Context(), p, sandbox.PointAsk{Model: "m"}, copilotPointWait); err != nil {
		t.Fatal(err)
	}
	if scripts["the question what a box is configured with"], err = copilotAskPrologue(t.Context(), sandbox.RunRequest{Model: "m"}, p); err != nil {
		t.Fatal(err)
	}
	scripts["the question what a box's OpenCode brings"] = openCodeAskedScript(p, p.OpenCodePoint(), openCodeQuestion{times: openCodeAskedTimes()})
	calls := 0
	for which, script := range scripts {
		first := min(cutAt(script, "crsaid end "), cutAt(script, "crsaid start "))
		if first == len(script) {
			continue
		}
		calls++
		if at := strings.Index(script, "crsaid() {"); at < 0 || at > first || strings.Count(script, "crsaid() {") != 1 {
			t.Errorf("%s calls crsaid at %d and defines it at %d, %d times", which, first, at, strings.Count(script, "crsaid() {"))
		}
	}
	if calls < 6 {
		t.Errorf("%d scripts call crsaid, want three runs' and three questions'", calls)
	}
}

// cutAt is where s holds what, and its length where it does not.
func cutAt(s, what string) int {
	if i := strings.Index(s, what); i >= 0 {
		return i
	}
	return len(s)
}
