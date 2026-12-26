package harnessprofile

import (
	"fmt"
	"runtime"
	"strings"
	"testing"
)

// hermesFiles is the launch of an entry's OpenRouter key over a `.env` file and settings.
func hermesFiles(t *testing.T, env, conf string) (settled [2]Settled, err error) {
	t.Helper()
	p, _ := Builtin("hermes")
	rules := []AddressRule{p.AddressRules()[0], p.AddressRules()[0].OfLogin(".hermes/.env")}
	by := Launched{Keys: []string{"OPENROUTER_API_KEY"}, Env: map[string]string{
		"OPENROUTER_API_KEY": "sk-launch-1", "OPENROUTER_BASE_URL": "https://entry.example.com/v1"}}
	rest, _, err := p.FileRule(".env").LessAddresses([]byte(env), by.Keys, nil)
	if err != nil {
		return settled, err
	}
	var between AddressNames
	contents := [][]byte{[]byte(conf), rest}
	between.Gather(rules, contents, by)
	between.Own = map[string]Holding{}
	for i, rule := range rules {
		for _, name := range append(rule.AsksOwn(contents[i], by, &between), rule.AsksKeys(by, &between)...) {
			if _, set := by.Env[name]; !set {
				between.Own[name] = HoldsNothing
			}
		}
	}
	for i, rule := range rules {
		if settled[i], err = rule.Settle(contents[i], by, &between); err != nil {
			return settled, err
		}
	}
	return settled, nil
}

// doubling is a `.env` file of n lines, each twice what the one before it comes to.
func doubling(n int) string {
	file := "G0=0123456789abcdef\n"
	for i := range n {
		file += fmt.Sprintf("G%d=${G%d}${G%d}\n", i+1, i, i)
	}
	return file
}

// A FILE PAST A BOUND ENDS THE LAUNCH WITH WHAT TO DO ABOUT IT, never with a value of the
// file's, and one at the bound is read. A comment counts by its line's end alone: the file
// Hermes's installers write is nearly all comments.
//
// Mutations, each red: raise or lower each bound; count a comment as a setting; count a
// comment's lines as nothing; count a shared part once.
func TestAFilePastItsBoundsEndsTheLaunch(t *testing.T) {
	t.Parallel()
	lines := func(each string, size int) string { return strings.Repeat(each, size/len(each)) }
	list := func(n int) string { return "a: &a [secret-1, secret-1]\nb:\n" + strings.Repeat("- *a\n", n) }
	const comment, mostly = "# a comment like any other of the file's own, eighty letters long, which it is now\n", 900 << 10
	for name, tc := range map[string]struct{ env, conf, says string }{
		"settings at the most":               {env: lines("A=secret-1\n", maxSettingBytes), conf: lines("- secret-1\n", 8<<10)},
		"more of a .env file":                {env: lines("A=secret-1\n", maxSettingBytes+20), says: "32 KiB beside its comments"},
		"more settings":                      {conf: "a:\n" + lines("- secret-1\n", maxSettingBytes+20), says: "32 KiB beside its comments"},
		"a file nearly all comments":         {env: "A=secret-1\n" + lines(comment, mostly), conf: "a: secret-1\n" + lines(comment, mostly)},
		"more comments than a file may be":   {conf: lines(comment, MaxAddressFileBytes+100), says: "1 MiB"},
		"more lines, of nothing":             {env: strings.Repeat("\n", maxSettingBytes+1), says: "32 KiB beside its comments"},
		"more lines, of comments":            {env: strings.Repeat("#\n", maxSettingBytes+1), says: "32 KiB beside its comments"},
		"a value at the most":                {env: doubling(13)},
		"a larger one":                       {env: doubling(14), says: "128 KiB with its references followed"},
		"values that come to more together":  {env: doubling(12) + strings.Repeat("B=${G12}\n", 40), says: "2 MiB with their references"},
		"a part shared often":                {conf: list(1000)},
		"one shared more often":              {conf: list(5000), says: "each part it shares"},
		"settings as deep as they may be":    {conf: "a: " + strings.Repeat("[", 98) + strings.Repeat("]", 98) + "\n"},
		"deeper ones":                        {conf: "a: " + strings.Repeat("[", 101) + strings.Repeat("]", 101) + "\n", says: "100 levels"},
		"a shared part that is in itself":    {conf: "model: &a\n  b: *a\n  base_url: secret-1\n", says: "line 2 refers to a part it is in itself"},
		"a shared part's comments with it":   {conf: "a: &a\n  # " + strings.Repeat("c", 500<<10) + "\n  b: secret-1\nc: [*a, *a, *a, *a]\n", says: "their comments written out"},
		"a comment beside a part not shared": {conf: "a:\n  # " + strings.Repeat("c", 500<<10) + "\n  b: secret-1\nc: [1, 2, 3, 4]\n"},
	} {
		if strings.HasPrefix(tc.conf, "- ") {
			tc.conf = "a:\n" + tc.conf
		}
		_, err := hermesFiles(t, tc.env, tc.conf)
		if tc.says == "" {
			if err != nil {
				t.Errorf("%s: %v", name, err)
			}
			continue
		}
		if err == nil || !strings.Contains(err.Error(), tc.says) || strings.Contains(err.Error(), "secret-1") {
			t.Errorf("%s: %v, want it ended for %q and no value", name, err, tc.says)
		}
	}
}

// A SMALL FILE MAKES LITTLE WORK, whatever its settings refer to, and the largest there may be
// takes no more than its size allows for. Work is counted in what it allocates, which no
// machine changes: a file gone over in a time beyond its size allocates as often, and one whose
// values are made before they are measured as much. How much is asked of values alone: under the
// race detector a match of an expression may allocate 32 KB of its own.
//
// Mutations, each red: measure a value once it is made; follow every way through names that
// refer to one another; ask for a variable again at each setting that names it.
func TestAFilesWorkIsBoundByItsSize(t *testing.T) {
	const names = 8
	round := "fallback_model: {provider: openrouter, key_env: V0}\n"
	for i := range names {
		round += fmt.Sprintf("V%d: '", i)
		for to := range names {
			round += fmt.Sprintf("${V%d}", to)
		}
		round += "'\n"
	}
	long := func(line func(i int) string) string {
		var b strings.Builder
		for i := 0; b.Len() < maxSettingBytes-200; i++ {
			b.WriteString(line(i))
		}
		return b.String()
	}
	work := func(env, conf string) (times, bytes uint64, err error) {
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		_, err = hermesFiles(t, env, conf)
		runtime.ReadMemStats(&after)
		return after.Mallocs - before.Mallocs, after.TotalAlloc - before.TotalAlloc, err
	}
	_, _, _ = work("A=1\n", "") // What is made once, whatever the file.

	// The costliest file here takes 26 allocations for each of its bytes, and values make 9 MB.
	const each, most = 64, 64 << 20
	for name, tc := range map[string]struct {
		env, conf string
		values    bool // Whether how much is asked too.
	}{
		"values that double":          {env: doubling(40), values: true},
		"a value of many":             {env: doubling(12) + "LAST=" + strings.Repeat("${G12}", 4000) + "\n", values: true},
		"names that name one another": {conf: round},
		"a chain of names":            {env: long(func(i int) string { return fmt.Sprintf("V%d=${V%d}\n", i+1, i) })},
		"a chain that is asked for": {conf: "fallback_providers:\n" + strings.Repeat("- {provider: openrouter, key_env: V900}\n", 300) +
			long(func(i int) string { return fmt.Sprintf("V%d: ${V%d}\n", i+1, i) })[:16<<10] + "\n"},
	} {
		times, bytes, err := work(tc.env, tc.conf)
		size := uint64(len(tc.env) + len(tc.conf))
		t.Logf("%s: %d allocations, %d bytes, for a file of %d: %.80v", name, times, bytes, size, err)
		if times > each*size {
			t.Errorf("%s: %d allocations for %d bytes, want at most %d for each", name, times, size, each)
		}
		if tc.values && bytes > most {
			t.Errorf("%s: %d bytes made of %d, want at most %d", name, bytes, size, most)
		}
	}
}

// AN ASSIGNMENT BEHIND A CHARACTER THAT ENDS A LINE FOR ONE RELEASE ALONE ENDS THE LAUNCH, on a
// line commented out too, with that line's number and no value. The same character in a text
// stays as it is.
//
// Mutations, each red: leave out one of the characters; look behind the first alone; pass over
// a comment; refuse every such character; give no line.
func TestAnAssignmentBehindALineSeparatorEndsTheLaunch(t *testing.T) {
	t.Parallel()
	for _, end := range []string{"\v", "\f", "\x1c", "\x1d", "\x1e", "\u0085", "\u2028", "\u2029"} {
		for text, refused := range map[string]bool{
			"NOTE=page" + end + "OPENROUTER_BASE_URL=secret-1":           true,
			"NOTE=page" + end + "export  MINE=secret-1":                  true,
			"NOTE=page" + end + "two" + end + " MINE =secret-1":          true,
			"# a comment" + end + "MINE=secret-1":                        true,
			"NOTE='one\ntwo" + end + "MINE=secret-1'":                    true,
			"NOTE=page" + end + "two pages":                              false,
			"NOTE=page" + end + "is it 1 + 1 = 2":                        false,
			"NOTE=page" + end:                                            false,
			"# a comment" + end + "of two lines, see https://x.y/?a=b&c": false,
		} {
			_, err := hermesFiles(t, "FIRST=1\n"+text+"\nLAST=1\n", "")
			line := "line 2 "
			if strings.Contains(text, "\n") {
				line = "line 3 "
			}
			if refused != (err != nil) || refused && (!strings.Contains(err.Error(), line) || strings.Contains(err.Error(), "secret-1")) {
				t.Errorf("%q: %v, want it refused %v at %s", text, err, refused, line)
			}
		}
	}
	other, _ := Builtin("qwen-code")
	const theirs = "NOTE=page\fOPENAI_BASE_URL=https://step.example.com/v1\n"
	if rest, _, err := other.FileRule(".env").LessAddresses([]byte(theirs), []string{"OPENAI_API_KEY"}, nil); err != nil || string(rest) != theirs {
		t.Errorf("another harness's file: %q, %v", rest, err)
	}
}

// PAST THE PASSES A LAUNCH MAKES EVERY SETTING GOES THAT MAY NAME A KEY OR AN ADDRESS, under its
// mark, a person's own too, in every kind of place there is; what the launch's login came with
// or an earlier launch wrote stays, and so does all that says neither.
//
// Mutations, each red: leave a setting of a kind; take out the launch's own; take out an
// address of a tool server's; a line that names neither.
func TestEverySettingGoesThatMaySayWhoOrWhere(t *testing.T) {
	t.Parallel()
	p, _ := Builtin("hermes")
	settings := p.AddressRules()[0]
	const ours = `base_url: "${OPENROUTER_BASE_URL}" ` + writtenMark
	by := Launched{Keys: []string{"OPENROUTER_API_KEY"}, Env: map[string]string{"OPENROUTER_API_KEY": "sk-launch-1"},
		Login: map[string]string{"OPENROUTER_API_KEY": digestOf("sk-launch-1")}}
	for name, tc := range map[string]struct {
		rule       AddressRule
		stay, goes []string // Each a line.
	}{
		"a .env file": {rule: settings.OfLogin(".hermes/.env"),
			stay: []string{"OPENROUTER_API_KEY=sk-launch-1", "TERMINAL_CWD=/work", "NOTE='it costs nothing'"},
			goes: []string{"GLM_API_KEY=own-1", "GLM_BASE_URL=https://mine.example.com/v1", "MINE=${OTHER}", "COPY=sk-launch-1",
				"ACME_API_KEY", "export GITHUB_TOKEN=own-2", "GLM_API_KEY='one\nof two'"}},
		"settings": {rule: settings,
			stay: []string{"agent:\n  max_turns: 7", "mcp_servers:\n  one:\n    url: https://tools.example.com/mcp\n    headers:\n      Authorization: Bearer ${MINE}",
				"fallback_model:\n  provider: openrouter\n  " + ours},
			goes: []string{"GLM_API_KEY: own-1", "NOTE: ${OTHER}"}},
		"a model's":      {rule: settings, stay: []string{"model:\n  default: m"}, goes: []string{"  provider: ${WHICH}", "  base_url: http://localhost:8080/v1", "  api_key: own-1"}},
		"an endpoint's":  {rule: settings, stay: []string{"providers:\n  mine:\n    model: m"}, goes: []string{"    url: https://mine.example.com/v1", "    key_env: MINE", "    key_cmd: print-it", "    a_new_env_name: MINE"}},
		"a header's":     {rule: settings, stay: []string{"providers:\n  mine:\n    headers:\n      X-Team: seven"}, goes: []string{"      Authorization: Bearer ${MINE}", "      X-Key: sk-launch-1"}},
		"a part of none": {rule: settings, stay: []string{"new_part:\n  provider: openrouter"}, goes: []string{"  base_url: https://mine.example.com/v1", "  api_key: own-1"}},
		"a list":         {rule: settings, stay: []string{"model:\n  default: m"}, goes: []string{"  args: [one, \"${MINE}\"]"}},
		"speech":         {rule: settings, stay: []string{"tts:\n  openai:\n    voice: v"}, goes: []string{"    base_url: https://mine.example.com/v1", "    api_key: own-1"}},
	} {
		content := strings.Join(append(tc.stay[:len(tc.stay):len(tc.stay)], tc.goes...), "\n") + "\n"
		rest, taken, err := tc.rule.LessAll([]byte(content), by)
		if err != nil || len(taken) == 0 {
			t.Errorf("%s: %q taken out, %v", name, taken, err)
			continue
		}
		left := "\n" + string(rest)
		for _, line := range tc.stay {
			if !strings.Contains(left, "\n"+line+"\n") {
				t.Errorf("%s: %q is gone from\n%s", name, line, rest)
			}
		}
		for _, line := range tc.goes {
			if first, _, _ := strings.Cut(line, "\n"); strings.Contains(left, "\n"+first) || !strings.Contains(left, markOf(whyAll)+strings.TrimSpace(first)) {
				t.Errorf("%s: %q isn't commented out in\n%s", name, line, rest)
			}
		}
		if again, more, err := tc.rule.LessAll(rest, by); err != nil || len(more) > 0 || string(again) != string(rest) {
			t.Errorf("%s: %q goes the next time, %v", name, more, err)
		}
	}
}
