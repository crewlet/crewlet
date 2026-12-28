package harnessprofile

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
)

// A `.env` FILE IS READ AS HERMES'S OWN LOADER READS IT, statement by statement: what each
// variable is left at, whether every release leaves it there, and what one release alone
// reads line by line, which is told too. The rows are what python-dotenv 1.2.4 answers.
//
// Mutations, each red: end a quoted value at its line; take a statement that doesn't parse;
// follow a reference to a later line's value; go by the first of two; pass a bare name over;
// read a comment into a value; keep a quoted name's quotes; pass a line within a value over.
func TestAnEnvFileIsReadAsItsLoaderReadsIt(t *testing.T) {
	t.Parallel()
	env := map[string]string{"HELD": "held", "EMPTY": ""}
	sure := func(values ...string) setTo { return setTo{values: values, sure: true} }
	may := func(values ...string) setTo { return setTo{values: values} }
	for content, want := range map[string]map[string]setTo{
		"A=1\nA=2\n":                            {"A": sure("2")},
		"\ufeffA=1\r\nB=2\rC=3":                 {"A": sure("1"), "B": sure("2"), "C": sure("3")},
		"export A=1\nexport\tB=2\n":             {"A": sure("1"), "B": sure("2")},
		"export=1\n":                            {"export": sure("1")},
		"'A B'=1\n'C' = 2\n":                    {"A B": sure("1"), "C": sure("2")},
		"A=b # c\nB=b#c\nC= # c\nD=#c\n":        {"A": sure("b"), "B": sure("b#c"), "C": sure(""), "D": sure("#c")},
		"A='b' # c\nB=\"b\"# c\n":               {"A": sure("b"), "B": sure("b")},
		"A=\"x\nB=2\ny\"\nC=3\n":                {"A": sure("x\nB=2\ny", "\"x"), "B": may("2"), "C": sure("3")},
		"A='x\nB=2'\n":                          {"A": sure("x\nB=2", "'x"), "B": may("2'")},
		"B=1\nA='x\nB=2\n'\n":                   {"A": sure("x\nB=2\n", "'x"), "B": {values: []string{"1", "2"}, sure: true}},
		"A='x\nB=2\n'\nB=1\n":                   {"A": sure("x\nB=2\n", "'x"), "B": sure("1")},
		"A=\"b\" c\nB=2\n":                      {"A": may("\"b\" c"), "B": sure("2")},
		"A=\"b\nB=2\n":                          {"A": may("\"b"), "B": sure("2")},
		"A=\"b\\\"\n":                           {"A": may("b\\")},
		`A="a\"b\\c\nd\q" ` + "\n":              {"A": sure("a\"b\\c\nd\\q")},
		`A='a\'b\\c\nd'` + "\n":                 {"A": sure(`a'b\c\nd`)},
		"A=1\nA\nB\n":                           {"A": may("1"), "B": may()},
		"A B=1\nC=2\n":                          {"C": sure("2")},
		"=1\n# A=1\n#B=2\nC=2\n":                {"C": sure("2")},
		"A=1\nB=${A}2\nA=3\n":                   {"A": sure("3"), "B": sure("12")},
		"B=${A}\nA=3\n":                         {"A": sure("3"), "B": sure("${A}")},
		"B=${HELD}\nC='${HELD}'\n":              {"B": sure("held"), "C": sure("held")},
		"B=${HELD}\nHELD=own\nC=${HELD}\n":      {"B": sure("held", "${HELD}"), "HELD": sure("own"), "C": sure("own")},
		"A=${NONE:-d}\nB=${EMPTY:-d}\n":         {"A": sure("${NONE:-d}"), "B": sure("")},
		"A=$HELD\nB=${env:HELD}\n":              {"A": sure("$HELD"), "B": sure("${env:HELD}")},
		"A\u00a0=\u00a0b\u00a0\nB=c\u2003# d\n": {"A": sure("b"), "B": sure("c")},
		"A=1\n'A'=2\nexport\tA=3\n":             {"A": sure("3", "1")},
		"":                                      {}, "\n \n": {}, "A": {"A": may()}, "'": {}, "'A": {}, "A='": {"A": may("'")}, "\\": {"\\": may()},
	} {
		read, err := readEnv([]byte(content))
		if err != nil {
			t.Errorf("%q: %v", content, err)
			continue
		}
		got := read.resolve(func(name string) (string, bool) { value, set := env[name]; return value, set }, true, noneGone).ends(noneGone)
		if !maps.EqualFunc(got, want, func(a, b setTo) bool { return a.sure == b.sure && slices.Equal(a.values, b.values) }) {
			t.Errorf("%q\nis read as %+v\nwant       %+v", content, got, want)
		}
	}
	filled, err := readEnv([]byte("HELD=own\nB=${HELD}\nA=1\nC=${A}\n"))
	if err != nil {
		t.Fatal(err)
	}
	ends := filled.resolve(func(name string) (string, bool) { value, set := env[name]; return value, set }, false, noneGone).ends(noneGone)
	if got := fmt.Sprint(ends["B"].values, ends["C"].values); got != "[held own] [1]" {
		t.Errorf("a file that only fills in refers to %s, want the environment's before its own", got)
	}
}

// A LINE GOES WITH ALL OF ITS VALUE, and one within another's value alone: what is around it
// is read as before, and a second time nothing changes.
//
// Mutations, each red: comment out a value's first line alone; end the value the line is in;
// say one twice; leave the line one release alone reads.
func TestALineThatGoesLeavesTheRestAsItIsRead(t *testing.T) {
	t.Parallel()
	m := markOf(whyAddress)
	for content, want := range map[string]string{
		"A=1\nGO=2\nB=3\n":                    "A=1\n" + m + "GO=2\nB=3\n",
		"A=1\nGO=\"x\n\nB=own\n\"\nC=3":       "A=1\n" + m + "GO=\"x\n\n" + m + "B=own\n" + m + "\"\nC=3",
		"A='x\nGO=2\nB=own\n'\nC=3\n":         "A='x\n" + m + "GO=2\nB=own\n'\nC=3\n",
		"A=\"x\n  GO=2\"\nC=3\n":              "A=\"x\n" + m + "GO=2\"\nC=3\n",
		m + "GO=2\r\nA=1\r\nGO=2\r\n":         m + "GO=2\r\nA=1\r\n",
		"GO=2\nGO=2\nGO=3\n":                  m + "GO=2\n" + m + "GO=3\n",
		m + "GO='a\n" + m + "b'\nGO='a\nb'\n": m + "GO='a\n" + m + "b'\n",
		"GO\nA=1\n":                           "GO\nA=1\n",
	} {
		less := func(content string) string {
			read, err := readEnv([]byte(content))
			if err != nil {
				t.Fatal(err)
			}
			rest, names := read.resolve(noEnv, true, noneGone).less([]byte(content), nil, func(set envSet) string {
				if set.name == "GO" && !set.bare {
					return whyAddress
				}
				return ""
			})
			if (len(names) > 0) != (string(rest) != content) || len(names) > 1 {
				t.Errorf("%q: %q taken out, and the file changed %v", content, names, string(rest) != content)
			}
			return string(rest)
		}
		got := less(content)
		if got != want {
			t.Errorf("%q\nis left as %q\nwant       %q", content, got, want)
		}
		if again := less(got); again != got {
			t.Errorf("%q: a second launch leaves %q", got, again)
		}
		was, is := lastSets([]byte(content)), lastSets([]byte(got))
		for _, name := range []string{"B", "C"} {
			if !strings.Contains(content, "GO=\"") && (was[name].sure != is[name].sure || !slices.Equal(was[name].values, is[name].values)) {
				t.Errorf("%q: %s is read as %+v, and was as %+v", content, name, is[name], was[name])
			}
		}
	}
}

// A LINE THAT GIVES ONE RELEASE A PERSON'S KEY AND ANOTHER THE LAUNCH'S GOES, so that every
// release signs in by the same one: within a value of several lines, in a quote nothing
// closes, a name with no "=" below its value, or one in quotes. What the rest of the file sets decides
// whose, and a second launch leaves the file as it is.
//
// Mutations, each red: leave such a line; take it whoever's the key is in every reading; take
// one a later line sets over; look at the launch's own keys alone; take a bare one for none,
// or a name in quotes for one that every release reads; stop at the first; count one that goes
// for another reason.
func TestALineTheReleasesReadDifferentlyGoes(t *testing.T) {
	t.Parallel()
	p, _ := Builtin("hermes")
	settings := p.AddressRules()[0]
	login := settings.OfLogin(".hermes/.env")
	m := markOf(whyUnalike)
	for name, tc := range map[string]struct {
		key, file, want string // no want for a file that stays
		theirs          bool   // The key that signs in is a person's.
		unsaid          bool   // The launch doesn't know its key's value.
	}{
		"within a value":              {file: "NOTE=\"a\nOPENROUTER_API_KEY=own\nb\"\n", want: "NOTE=\"a\n" + m + "OPENROUTER_API_KEY=own\nb\"\n"},
		"at its end":                  {file: "NOTE='a\nOPENROUTER_API_KEY=own'\nA=1\n", want: "NOTE='a\n" + m + "OPENROUTER_API_KEY=own'\nA=1\n"},
		"a quote nothing closes":      {file: "OPENROUTER_API_KEY=\"own\nA=1\n", want: m + "OPENROUTER_API_KEY=\"own\nA=1\n"},
		"words behind the quote":      {file: "OPENROUTER_API_KEY=\"own\" mine\n", want: m + "OPENROUTER_API_KEY=\"own\" mine\n"},
		"no sign, below its value":    {file: "OPENROUTER_API_KEY=own\nOPENROUTER_API_KEY\n", want: "OPENROUTER_API_KEY=own\n" + m + "OPENROUTER_API_KEY\n", theirs: true},
		"theirs, the launch's in it":  {file: "OPENROUTER_API_KEY=own\nNOTE='\nOPENROUTER_API_KEY=sk-launch-1\n'\n", want: "OPENROUTER_API_KEY=own\nNOTE='\n" + m + "OPENROUTER_API_KEY=sk-launch-1\n'\n", theirs: true},
		"the launch's, theirs in it":  {file: "OPENROUTER_API_KEY=sk-launch-1\nNOTE='\nOPENROUTER_API_KEY=own\n'\n", want: "OPENROUTER_API_KEY=sk-launch-1\nNOTE='\n" + m + "OPENROUTER_API_KEY=own\n'\n"},
		"another of the route's":      {key: "ANTHROPIC_API_KEY", file: "NOTE='\nANTHROPIC_TOKEN=own\n'\n", want: "NOTE='\n" + m + "ANTHROPIC_TOKEN=own\n'\n"},
		"a name in quotes below it":   {file: "OPENROUTER_API_KEY=own\n'OPENROUTER_API_KEY'=sk-launch-1\n", want: "OPENROUTER_API_KEY=own\n" + m + "'OPENROUTER_API_KEY'=sk-launch-1\n", theirs: true},
		"a tab behind export":         {file: "OPENROUTER_API_KEY=sk-launch-1\nexport\tOPENROUTER_API_KEY=own\n", want: "OPENROUTER_API_KEY=sk-launch-1\n" + m + "export\tOPENROUTER_API_KEY=own\n"},
		"a name in quotes alone":      {file: "'OPENROUTER_API_KEY'=own\n", theirs: true},
		"in quotes, below an open":    {file: "OPENROUTER_API_KEY='own\n'OPENROUTER_API_KEY'=${OPENROUTER_API_KEY}\n", want: m + "OPENROUTER_API_KEY='own\n'OPENROUTER_API_KEY'=${OPENROUTER_API_KEY}\n"},
		"a quoted name in a value":    {file: "NOTE=\"\n'OPENROUTER_API_KEY'=own\n\"\n"},
		"a key of several lines":      {file: "OPENROUTER_API_KEY=\"own\nsk-launch-1\"\nA=1\n", want: m + "OPENROUTER_API_KEY=\"own\n" + m + "sk-launch-1\"\nA=1\n"},
		"each that is read so":        {file: "OPENROUTER_API_KEY=own\nOPENROUTER_API_KEY\n'OPENROUTER_API_KEY'=sk-launch-1\n", want: "OPENROUTER_API_KEY=own\n" + m + "OPENROUTER_API_KEY\n" + m + "'OPENROUTER_API_KEY'=sk-launch-1\n", theirs: true},
		"what refers to one":          {file: "'OPENROUTER_API_KEY'=own\nNOTE='\nOPENROUTER_API_KEY=sk-launch-1\n'\nA=${OPENROUTER_API_KEY}\n", want: "'OPENROUTER_API_KEY'=own\nNOTE='\n" + m + "OPENROUTER_API_KEY=sk-launch-1\n'\nA=${OPENROUTER_API_KEY}\n", theirs: true},
		"above one that is lent":      {file: "OPENAI_BASE_URL=https://step.example.com/v1\nOPENAI_API_KEY=own\nOPENAI_API_KEY\nOPENAI_API_KEY=sk-launch-1\n", want: "OPENAI_BASE_URL=https://step.example.com/v1\nOPENAI_API_KEY=own\n" + m + "OPENAI_API_KEY\n" + markOf(whyLent) + "OPENAI_API_KEY=sk-launch-1\n"},
		"between two that are lent":   {file: "OPENAI_BASE_URL=https://step.example.com/v1\nNOTE='\nOPENAI_API_KEY=own\n'\nOPENAI_API_KEY=sk-launch-1\nB='\nexport OPENAI_API_KEY=sk-launch-1\n'\n", want: "OPENAI_BASE_URL=https://step.example.com/v1\nNOTE='\n" + m + "OPENAI_API_KEY=own\n'\n" + markOf(whyLent) + "OPENAI_API_KEY=sk-launch-1\nB='\n" + markOf(whyLent) + "export OPENAI_API_KEY=sk-launch-1\n'\n"},
		"the launch's under another":  {file: "NOTE='\nOPENAI_API_KEY=sk-launch-1\n'\n", want: "NOTE='\n" + m + "OPENAI_API_KEY=sk-launch-1\n'\n"},
		"lent, and theirs in a value": {file: "OPENAI_API_KEY=sk-launch-1\nNOTE='\nOPENAI_API_KEY=own\n'\n", want: "OPENAI_API_KEY=sk-launch-1\nNOTE='\n" + m + "OPENAI_API_KEY=own\n'\n"},
		"a reference with no braces":  {file: "NOTE='\nOPENROUTER_API_KEY=$OPENROUTER_API_KEY\n'\n", want: "NOTE='\n" + m + "OPENROUTER_API_KEY=$OPENROUTER_API_KEY\n'\n"},
		"no braces, below theirs":     {file: "OPENROUTER_API_KEY=own\nOPENROUTER_API_KEY=$OPENROUTER_API_KEY\n", theirs: true},
		"theirs, with its name in it": {file: "OPENROUTER_API_KEY=\"a\nOPENROUTER_API_KEY=own\n\"\n", theirs: true},
		"one to what stands below it": {file: "NOTE='\nOPENROUTER_API_KEY=own\n'\n'OPENROUTER_API_KEY'=${MINE}\nMINE=${OPENROUTER_API_KEY}\n", want: "NOTE='\n" + m + "OPENROUTER_API_KEY=own\n'\n" + m + "'OPENROUTER_API_KEY'=${MINE}\nMINE=${OPENROUTER_API_KEY}\n"},
		"a reference to the launch's": {file: "NOTE='\nOPENROUTER_API_KEY=${OPENROUTER_API_KEY}\n'\n", unsaid: true},
		"emptied, the launch's in it": {file: "OPENROUTER_API_KEY=\nNOTE='\nOPENROUTER_API_KEY=sk-launch-1\n'\n", want: "OPENROUTER_API_KEY=\nNOTE='\n" + m + "OPENROUTER_API_KEY=sk-launch-1\n'\n", theirs: true},
		"emptied in both":             {file: "OPENROUTER_API_KEY=\nNOTE='\nOPENROUTER_API_KEY=\n'\n", theirs: true},
		"theirs in both":              {file: "OPENROUTER_API_KEY=own\nNOTE='\nOPENROUTER_API_KEY=own-2\n'\n", theirs: true},
		"the launch's in both":        {file: "NOTE='\nOPENROUTER_API_KEY=sk-launch-1\n'\n"},
		"set below it":                {file: "NOTE='\nOPENROUTER_API_KEY=sk-launch-1\n'\nOPENROUTER_API_KEY=own\n", theirs: true},
		"no sign, no value":           {file: "OPENROUTER_API_KEY\n"},
		"another provider's":          {file: "NOTE='\nXAI_API_KEY=own\n'\n"},
	} {
		key := cmp.Or(tc.key, "OPENROUTER_API_KEY")
		by := Launched{Keys: []string{key}, Env: map[string]string{key: "sk-launch-1"}}
		if tc.unsaid {
			by.Env = nil
		}
		content := []byte(tc.file)
		for launch := range 2 {
			var between AddressNames
			between.Gather([]AddressRule{settings, login}, [][]byte{nil, content}, by)
			settled, err := login.Settle(content, by, &between)
			if want := cmp.Or(tc.want, tc.file); err != nil || string(settled.Content) != want || (len(settled.TakenOut) > 0) != (launch == 0 && tc.want != "") {
				t.Errorf("%s, launch %d: %q, %q taken out, %v; want %q", name, launch+1, settled.Content, settled.TakenOut, err, want)
			}
			if carried := len(settings.Knowing(by, &between).carries(key)) > 0; carried == tc.theirs {
				t.Errorf("%s, launch %d: the key is the launch's: %v", name, launch+1, carried)
			}
			content = settled.Content
		}
	}
}
