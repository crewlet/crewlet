package module_test

import (
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/module"
	"github.com/crewlet/crewlet/internal/module/moduletest"
)

// loungeLinks is [moduletest.LoungeLinked] with messages at another address.
func loungeLinks(address string) []byte {
	return []byte(strings.Replace(moduletest.LoungeLinked(), moduletest.LoungeMessages, address, 1))
}

// A LINK TO A MESSAGE GOES WHERE THE FILE WRITES, whatever the program keeps: it says what
// stands in front of the host's end and nothing else, and what is no part of a name gives no
// link at all.
//
// Mutations: take the kept value as it is; give a form out without it.
func TestALinkToAMessageStaysAtTheHostTheFileWrites(t *testing.T) {
	t.Parallel()
	d, err := module.Parse([]byte(moduletest.LoungeLinked()))
	if err != nil {
		t.Fatal(err)
	}
	for kept, want := range map[string]string{
		"https://acme-team.lounge.example.com/": "acme-team.lounge.example.com",
		"https://Acme.Team.lounge.example.com/": "acme.team.lounge.example.com",
		"":                                      "",
		"acme-team":                             "",
		"https://evil.example.net/":             "",
		"http://acme.lounge.example.com/":       "",
		"https://acme.lounge.example.com.evil.example.net/": "",
		"https://acme.lounge.example.com/evil":              "",
		"https://.lounge.example.com/":                      "",
		"https://acme..team.lounge.example.com/":            "",
		"https://.acme.lounge.example.com/":                 "",
		"https://-acme.lounge.example.com/":                 "",
		"https://evil.example.net#.lounge.example.com/":     "",
		"https://evil.example.net?.lounge.example.com/":     "",
		"https://ada@evil.example.net.lounge.example.com/":  "",
		`https://evil.example.net\.lounge.example.com/`:     "",
		"https://evil.example.net:443.lounge.example.com/":  "",
		"https://{key}.lounge.example.com/":                 "",
	} {
		base, forms := d.Jobs.Chat.Forms(func(place string) (any, bool, error) {
			return d.Value(place, func(place string) (any, bool, error) { return kept, place == "agent.site" && kept != "", nil })
		})
		if want == "" {
			if base != "" || len(forms) != 0 {
				t.Errorf("with %q kept, links go to %q %+v", kept, base, forms)
			}
			continue
		}
		at := "https://" + want + "/archives"
		if form := (module.Form{Address: at + "/{channel}/{message}", Shown: "Message in " + want}); base != at || len(forms) != 1 || forms[0] != form {
			t.Errorf("with %q kept, links are %q %+v, want %+v", kept, base, forms, form)
		}
	}
	if d, err = module.Parse([]byte(moduletest.Lounge)); err != nil {
		t.Fatal(err)
	}
	if base, forms := d.Jobs.Chat.Forms(nil); base != "" || forms != nil {
		t.Errorf("a chat that says nothing of its messages' addresses has %q %+v", base, forms)
	}
}

// TestWhereMessagesMayBe names, for each rule about their address, one that keeps to it and
// one that breaks it.
func TestWhereMessagesMayBe(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct{ address, want string }{
		"without its channel":       {"https://{agent.site.workspace}.lounge.example.com/{message}", ""},
		"by a part of the path":     {"https://app.lounge.example.com/{agent.site.workspace}/{message}", ""},
		"a whole host":              {"https://{agent.site.workspace}/archives/{message}", "which nobody of the company reads"},
		"a whole address":           {"{agent.site.workspace}/archives/{message}", "which nobody of the company reads"},
		"no more than an ending":    {"https://{agent.site.workspace}.com/archives/{message}", "which nobody of the company reads"},
		"the end of a name":         {"https://lounge.{agent.site.workspace}/archives/{message}", "which nobody of the company reads"},
		"half a part of a name":     {"https://{agent.site.workspace}lounge.example.com/{message}", "which nobody of the company reads"},
		"a secret":                  {"https://{agent.token}.lounge.example.com/{message}", "a secret"},
		"which agent it is":         {"https://{agent.handle}.lounge.example.com/{message}", "names {agent.handle}, which nothing here fills"},
		"everybody's":               {"https://app.lounge.example.com/{channel}/{message}", "is the same for every customer"},
		"no message":                {"https://{agent.site.workspace}.lounge.example.com/{channel}", "needs {message} once, alone between two slashes"},
		"a channel among the words": {"https://{agent.site.workspace}.lounge.example.com/c-{channel}/{message}", "needs {channel} once, alone between two slashes"},
		"a query":                   {"https://{agent.site.workspace}.lounge.example.com/{message}?in={channel}", "has a query"},
	} {
		_, err := module.Parse(loungeLinks(c.address))
		switch {
		case c.want == "" && err != nil:
			t.Errorf("%s: it is refused:\n%v", name, err)
		case c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want) || !strings.Contains(err.Error(), "jobs.chat.messages")):
			t.Errorf("%s: the refusal is\n%v\nwant %q", name, err, c.want)
		}
	}
}

// TestAKeptValuesPattern names, for each rule about one, a file that breaks it.
func TestAKeptValuesPattern(t *testing.T) {
	t.Parallel()
	const right = `by: program, pattern: "https://(?P<workspace>[^/]+)\\.lounge\\.example\\.com/"}`
	for name, c := range map[string]struct{ is, want string }{
		"no part in it":                 {`by: program, pattern: "https://.*"}`, "names no part of the value"},
		"no pattern":                    {`by: program, pattern: "("}`, "is no pattern"},
		"another part":                  {`by: program, pattern: "https://(?P<team>.*)"}`, "names {agent.site.workspace}, which nothing here fills"},
		"no pattern at all, and a part": {`by: program}`, "names {agent.site.workspace}, which nothing here fills"},
		"a part that may be empty":      {`by: program, pattern: "https://(?P<workspace>.*)/"}`, "which may have no value, where one is needed"},
		"a secret":                      {`secret: true, by: program, pattern: "(?P<workspace>.*)"}`, "is no secret"},
		"one the engine makes":          {`secret: true, make: token, pattern: "(?P<workspace>.*)"}`, "is for a value that the program brings"},
	} {
		file := moduletest.LoungeLinked()
		if strings.Count(file, right) != 1 {
			t.Fatal("the made-up chat keeps its workspace another way now")
		}
		if _, err := module.Parse([]byte(strings.Replace(file, right, c.is, 1))); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: the refusal is\n%v\nwant %q", name, err, c.want)
		}
	}
}
