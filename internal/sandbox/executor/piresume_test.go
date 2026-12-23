package executor_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/queue"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
)

// A SESSION FILE PI REFUSES IS A REFUSED RESUME, and nothing else is: pi exited
// on its own words for it having made no request, and the failure says so rather
// than blame the extension that never loaded. The refusal is what 1.6.0 and
// 1.11.0 print; a missing key, a refused one, a rate limit and an unreachable
// provider are told apart from it, as is a run that made a request or exited 0.
//
// Mutation: drop the declaration, its exit or its request check, or match the
// words anywhere in a line, and a case goes red.
func TestAPiSessionFileItsHarnessRefusesIsARefusedResume(t *testing.T) {
	t.Parallel()
	const (
		id      = "22222222-2222-4222-8222-222222222222"
		mark    = `{"type":"crewlet.extension"}` + "\n"
		opened  = mark + `{"type":"session","version":3,"id":"` + id + `","timestamp":"t","cwd":"/w"}` + "\n"
		refusal = "Error: Session file is not a valid pi session: /home/user/.pi/sessions/" + id + ".jsonl\n"
	)
	limited, err := os.ReadFile(filepath.Join("testdata", "pi", "1.6.0", "ratelimit.stream.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	refusedKey := strings.NewReplacer("429 ", "401 ", "rate_limit_error", "authentication_error").Replace(string(limited))
	for name, tc := range map[string]struct {
		stream, stderr, exit string
		want                 bool
	}{
		"the refusal":                   {mark, refusal, "1", true},
		"the refusal after a warning":   {mark, "a warning\n" + refusal, "1", true},
		"no key":                        {opened, "No API key found for stub.\n", "1", false},
		"a refused key":                 {mark + refusedKey, "", "0", false},
		"a rate limit":                  {mark + string(limited), "", "0", false},
		"an unreachable provider":       {mark + strings.ReplaceAll(string(limited), "429 ", "Connection error.: bad port "), "", "0", false},
		"the words after a request":     {mark + string(limited), refusal, "1", false},
		"the words of a run that ended": {mark, refusal, "0", false},
		"the words inside a line":       {mark, "an extension said: " + refusal, "1", false},
		"another session's absence":     {mark, "No session found matching '" + id + "'\n", "1", false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			runner := executor.NewPi()
			b := box(t, runner)
			p := paths(b)
			b.Put(executor.Pi{}.Output(p).Stdout, tc.stream)
			b.Put(p.Err(), tc.stderr)
			b.Put(p.ExitCode(), tc.exit)
			b.Put(p.SessionRecord(), "id "+id+"\ncontinued yes\nwhy \nunchecked \nrelease 1.6.0\n")
			res, err := runner.Collect(t.Context(), b, sandbox.RunHandle{}, queue.NewAnswerBudget(nil))
			if err != nil {
				t.Fatalf("Collect: %v", err)
			}
			if res.ResumeRefused != tc.want || res.Success || !res.Continued {
				t.Fatalf("resume refused %v, success %v, continued %v (%q); want refused %v of a failed run that continued",
					res.ResumeRefused, res.Success, res.Continued, res.Error, tc.want)
			}
			if tc.want && (!strings.Contains(res.Error, "pi refused to resume the session") ||
				strings.Contains(res.Error, "extension never ran")) {
				t.Errorf("the failure says %q, want pi's refusal and no word of the extension", res.Error)
			}
		})
	}
}
