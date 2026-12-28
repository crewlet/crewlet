package module_test

import (
	"net/url"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/module"
)

// A PROGRAM CHOOSES A PART OF A HOST'S NAME ONLY AS THE FILE ALLOWS, and never the end of
// it, which would be a name anybody can have.
func TestAProgramChoosesAPartOfAHostAsTheFileAllows(t *testing.T) {
	t.Parallel()
	d, err := cloud(t)
	if err != nil {
		t.Fatal(err)
	}
	for address, c := range map[string]struct{ of, service, region string }{
		"https://compute.eu-1.cloud.example/v1":          {"eu-1", "compute", "eu-1"},
		"https://queues.ap-3.cloud.example/v1?a=b":       {"eu-1", "queues", "ap-3"},
		"https://Compute.EU-1.cloud.example:443/":        {"eu-1", "compute", "eu-1"},
		"https://compute.ap-3.cloud.example.us/":         {"us-1", "compute", "ap-3"},
		"https://compute.ap-3.cloud.example.us/v1":       {"eu-1", "", ""},
		"https://compute.eu-1.cloud.example/v1/":         {"us-1", "", ""},
		"https://files.eu-1.cloud.example/":              {"eu-1", "", ""},
		"https://compute.europe.cloud.example/":          {"eu-1", "", ""},
		"https://compute.eu-1.evil.cloud.example/":       {"eu-1", "", ""},
		"https://evil.compute.eu-1.cloud.example/":       {"eu-1", "", ""},
		"https://compute.eu-1.cloud.example.evil.test/":  {"eu-1", "", ""},
		"https://compute.eu-1xcloud.example/":            {"eu-1", "", ""},
		"https://compute.eu-1.cloud.example:8443/":       {"eu-1", "", ""},
		"http://compute.eu-1.cloud.example/":             {"eu-1", "", ""},
		"https://compute.eu-1.cloud.example/a?b=c&d=e#f": {"", "", ""},
	} {
		u, err := url.Parse(address)
		if err != nil {
			t.Fatal(err)
		}
		values := func(place string) (any, bool, error) {
			return d.Value(place, func(string) (any, bool, error) { return c.of, c.of != "", nil })
		}
		reaches, given, err := d.Reaches(u, values)
		if err != nil || given || reaches != (c.service != "") {
			t.Errorf("%s with %q: reaches %v, given %v, %v", address, c.of, reaches, given, err)
		}
		at, err := d.AtHost(u, values)
		if err != nil {
			t.Fatal(err)
		}
		for place, want := range map[string]string{"host.service": c.service, "host.region": c.region, "host.else": ""} {
			if v, there, err := at(place); err != nil || there != (want != "") || there && v != want {
				t.Errorf("%s: {%s} is %v, %v, %v; want %q", address, place, v, there, err, want)
			}
		}
	}
}

func TestAHostWithAPartToChooseIsHeldToItsRules(t *testing.T) {
	t.Parallel()
	const (
		entry   = `  - {host: "{service}.{region}.{company.region.end}", where: {service: [compute, queues], region: "[a-z]{2}-[0-9]"}}`
		list    = "[compute, queues]"
		pattern = `"[a-z]{2}-[0-9]"`
		tool    = `get: "https://api.{company.region}.cloud.example/servers"`
	)
	for name, c := range map[string]struct {
		replace []string
		want    string
	}{
		"an end that is chosen":        {[]string{`{region}.{company.region.end}"`, `{region}.example"`}, "may end in a name that is anybody's"},
		"an end that is chosen by one": {[]string{"end: cloud.example}", "end: example}"}, "may end in a name that is anybody's"},
		"an end that is chosen later":  {[]string{"end: cloud.example.us}", "end: example}"}, "may end in a name that is anybody's"},
		"half a part":                  {[]string{"{service}.{region}.", "x-{service}.{region}."}, "all that stands between two dots"},
		"one that is not there":        {[]string{"{service}.{region}.", "{service}.eu."}, "must have {region} once"},
		"one twice":                    {[]string{"{service}.{region}.", "{service}.{region}.{region}."}, "must have {region} once"},
		"one nobody described":         {[]string{"{service}.{region}.", "{service}.{region}.{zone}."}, "names {zone}, which nothing here fills"},
		"no part":                      {[]string{list, "[a.b]"}, "is no part between two dots"},
		"no pattern":                   {[]string{pattern, `"[a-z"`}, "is no pattern"},
		"a service by a pattern":       {[]string{list, `"[a-z]+"`}, "a service is one of a list"},
		"a service signed another way": {[]string{list, "[compute, s3]"}, "without s3"},
		"a signature for another part": {[]string{`region: "{host.region}"`, `region: "{host.zone}"`}, `no entry of hosts has "zone"`},
		"a request of the file's":      {[]string{tool, tool + "\n    as: anywhere"}, "a program chooses that"},
		"a part in a header":           {[]string{`X-Account: "{company.anchor.account}"`, `X-Account: "{host.region}"`}, "names {host.region}, which nothing here fills"},
		"too many hosts":               {[]string{list, "[" + strings.TrimSuffix(strings.Repeat("a, ", 24), ", ") + "]", `"{service}.{region}.`, `"{service}.{region}.{more}.`, "where: {", "where: {more: [a, b, c], "}, "comes to more than 64 hosts"},
		"no where":                     {[]string{entry, `  - {host: "compute.eu-1.cloud.example"}`}, `needs "where"`},
	} {
		if _, err := cloud(t, c.replace...); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s says %v, want %q", name, err, c.want)
		}
	}
}

// WHAT SOME ANSWERS HAVE NO VALUE FOR IS SIGNED FOR ONLY WHERE THE REQUEST ISN'T THERE EITHER,
// so that no module works for one company and fails for the next.
func TestASignatureRestsOnWhatItsRequestsHostDoes(t *testing.T) {
	t.Parallel()
	replace := []string{
		"with: {tools: eu-1, end: cloud.example.us}", "with: {end: cloud.example.us}",
		`cloud.example/mcp", meta:`, `cloud.example/mcp", as: tools, meta:`,
		"  anywhere:\n", "  tools:\n    sigv4: {service: tools, region: \"{company.region.tools}\", key_id: \"{agent.broker.id}\", secret: \"{agent.broker.key}\"}\n  anywhere:\n",
	}
	if _, err := cloud(t, replace...); err != nil {
		t.Errorf("a server that is not there says %v", err)
	}
	const tool = `get: "https://api.{company.region}.cloud.example/servers"`
	want := "goes out as \"tools\", which signs for {company.region.tools}, and not every option has one"
	if _, err := cloud(t, append(replace, tool, tool+"\n    as: tools")...); err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("a request that is always there says %v, want %q", err, want)
	}
}

// WHAT A SIGNATURE IS FOR IS SAID BY A PROGRAM ONLY AS THE FILE ALLOWS: each word in its auth,
// none that says who signs in or what with, and no request of the file's, which has nobody
// to say one.
func TestWordsOfAnAuthAreHeldToTheirRules(t *testing.T) {
	t.Parallel()
	const (
		where  = `where: {project: "[a-z]{3}-[0-9]{4}", mode: [plain, "as team"]}`
		tool   = `get: "https://api.{company.region}.cloud.example/servers"`
		files  = `sigv4: {service: s3, region: "{company.region}", key_id: "{agent.broker.id}@{request.project}", secret: "{agent.broker.key}"`
		server = `cloud.example/mcp", meta:`
		issued = "as: certified"
	)
	for name, c := range map[string]struct {
		replace []string
		want    string
	}{
		"one that stands nowhere":     {[]string{`X-Mode: "{request.mode}"`, "X-Mode: plain"}, "name it in files as {request.mode}"},
		"one nobody described":        {[]string{`X-Mode: "{request.mode}"`, `X-Mode: "{request.mode} {request.kind}"`}, `the auth has no "kind" under where`},
		"another auth's":              {[]string{`X-Pass: "{agent.pass}"`, `X-Pass: "{request.mode}"`}, `the auth has no "mode" under where`},
		"none at all":                 {[]string{where + "\n", "\n"}, `the auth has no "project" under where`},
		"no pattern":                  {[]string{`"[a-z]{3}-[0-9]{4}"`, `"[a-z"`}, "is no pattern"},
		"what it is signed under":     {[]string{files, strings.Replace(files, "{agent.broker.key}", "{request.project}", 1)}, "is {request.project}, which is no secret"},
		"the service":                 {[]string{files, strings.Replace(files, "s3", `"{request.project}"`, 1)}, "names {request.project}, which nothing here fills"},
		"the name in a certificate":   {[]string{`certified:` + "\n", "certified:\n    where: {who: [ada, bo]}\n", `name: "acme-{company.slug}-seat-{agent.short}"`, `name: "acme-{company.slug}-seat-{request.who}"`}, "names {request.who}, and who signs in is said by"},
		"one in a request's own part": {[]string{`role: "{company.anchor.account}/{agent.short}"`, `role: "{request.project}"`}, "names {request.project}, which nothing here fills"},
		"a request of the file's":     {[]string{tool, tool + "\n    as: files"}, "only a request of the program's says what that is"},
		"a tool server":               {[]string{server, `cloud.example/mcp", as: files, meta:`}, "only a request of the program's says what that is"},
		"a credential that is issued": {[]string{issued, "as: files"}, "only a request of the program's says what that is"},
	} {
		if _, err := cloud(t, c.replace...); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s says %v, want %q", name, err, c.want)
		}
	}
}

// WHAT A PATTERN LETS THROUGH IS NOT ALL THAT IS SENT: nothing, something endless and what
// nobody can see are no words, whatever the file says. And no word is a value of the company's,
// so nobody is asked for one before the auth can be used.
func TestAWordOfARequestIsHeldToMoreThanItsPattern(t *testing.T) {
	t.Parallel()
	a := &module.Auth{Name: "files", Where: []module.Label{{Name: "project", Pattern: regexp.MustCompile(`(?s)^.*$`)}}}
	for word, taken := range map[string]bool{
		"a b": true, strings.Repeat("a", 256): true, "": false, strings.Repeat("a", 257): false, "a\nb": false, "a\x00": false,
	} {
		if err := a.Chosen(map[string]string{"project": word}); (err == nil) != taken {
			t.Errorf("%.20q comes to %v", word, err)
		}
	}
	d, err := cloud(t)
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(d.Auths, func(a module.Auth) bool { return a.Name == "files" })
	if got := d.Auths[i].Places(); len(got) == 0 || slices.ContainsFunc(got, func(p string) bool { return strings.HasPrefix(p, "request.") }) {
		t.Errorf("signing for the files takes %q of the company's", got)
	}
}
