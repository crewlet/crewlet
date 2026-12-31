package module

import (
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// The made-up meter hosting code: in repositories an account owns, and in groups of any
// depth at a server of the company's own.
const (
	owned = `
jobs:
  code_host:
    by: program
    called: pull request
    repositories: "https://code.example.com/{owner}/{name}"
    changes: "https://code.example.com/{owner}/{name}/pull/{number}"
    shown: "{repository}#{number}"
    under: ["{company.org}", "{company.groups}", acme-labs]
`
	grouped = `
jobs:
  code_host:
    by: program
    called: merge request
    repositories: "{company.own}/{repository}"
    changes: "{company.own}/{repository}/-/merge_requests/{number}"
    shown: "{repository}!{number}"
    under: ["{company.groups}"]
`
)

// coding is testdata/meter.yaml with a job behind it, whose agents have accounts, and with
// some passages replaced.
func coding(t *testing.T, job string, replace ...string) []byte {
	t.Helper()
	const own = "    own: {kind: url, label: Address of your own server, optional: true}\n"
	file := string(meter(t, own, "    own: {kind: url, label: Address of your own server}\n    groups: {kind: list, label: Groups, optional: true}\n",
		"    token: {kind: secret, label: Token}\n", "    token: {kind: secret, label: Token}\n  check: {by: program}\n")) + job
	for i := 0; i+1 < len(replace); i += 2 {
		if n := strings.Count(file, replace[i]); n != 1 {
			t.Fatalf("%q stands in the definition %d times, and a case replaces one place", replace[i], n)
		}
		file = strings.Replace(file, replace[i], replace[i+1], 1)
	}
	return []byte(file)
}

// companysCode is what the company says of the made-up host.
func companysCode(place string) (any, bool, error) {
	v, ok := map[string]any{"company.org": "Acme", "company.own": "https://git.example.org:8443/code",
		"company.groups": []any{"acme/platform/", "Beta", "ACME", " / "}}[place]
	return v, ok, nil
}

func codeHostOf(t *testing.T, job string, replace ...string) *CodeHost {
	t.Helper()
	d := mustParse(t, coding(t, job, replace...))
	if d.Jobs.CodeHost == nil {
		t.Fatal("the definition hosts no code")
	}
	return d.Jobs.CodeHost
}

// TestAnAddressAtACodeHostIsReadAsTheFileSays holds a link in a chat and a task's to the
// addresses the file has, and to nothing that only looks like one.
func TestAnAddressAtACodeHostIsReadAsTheFileSays(t *testing.T) {
	two, more := codeHostOf(t, owned), codeHostOf(t, grouped)
	plain := codeHostOf(t, grouped, "{repository}/-/merge_requests/{number}\"\n", "{repository}/changes/{number}\"\n"+
		"    issues: \"{company.own}/{repository}/issues/{number}\"\n    commits: \"{company.own}/{repository}/commits/{commit}\"\n")
	for name, c := range map[string]struct {
		host       *CodeHost
		address    string
		repository string // what it is the page of, both empty for neither
		change     string
	}{
		"a repository":                       {two, "https://code.example.com/Acme/site", "Acme/site", ""},
		"with a slash behind it":             {two, " https://code.example.com/acme/site/ ", "acme/site", ""},
		"as git clones it":                   {two, "https://code.example.com/acme/site.git", "acme/site", ""},
		"another case and port of the host":  {two, "https://CODE.example.com:443/acme/site", "acme/site", ""},
		"a name with dots":                   {two, "https://code.example.com/acme/site.github.io", "acme/site.github.io", ""},
		"a change":                           {two, "https://code.example.com/acme/site/pull/42", "", "acme/site 42"},
		"a page below a change":              {two, "https://code.example.com/acme/site/pull/42/files?w=1#diff-1", "", "acme/site 42"},
		"a change by another case":           {two, "https://code.example.com/acme/site/Pull/42", "", "acme/site 42"},
		"another page of a repository":       {two, "https://code.example.com/acme/site/issues/42", "", ""},
		"a repository with a query":          {two, "https://code.example.com/acme/site?tab=readme", "", ""},
		"an owner alone":                     {two, "https://code.example.com/acme", "", ""},
		"the host alone":                     {two, "https://code.example.com", "", ""},
		"a name that is only .git":           {two, "https://code.example.com/acme/.git", "", ""},
		"a change without a number":          {two, "https://code.example.com/acme/site/pull/new", "", ""},
		"a change number zero":               {two, "https://code.example.com/acme/site/pull/0", "", ""},
		"another host":                       {two, "https://code.example.org/acme/site/pull/42", "", ""},
		"another host that ends in this one": {two, "https://evilcode.example.com/acme/site/pull/42", "", ""},
		"another scheme":                     {two, "http://code.example.com/acme/site/pull/42", "", ""},
		"a sign-in in front of the host":     {two, "https://x@code.example.com/acme/site/pull/42", "", ""},
		"a slash inside a name":              {two, "https://code.example.com/acme/site%2Fpull/pull/42", "", ""},
		"a step up":                          {two, "https://code.example.com/acme/../pull/42", "", ""},
		"a line inside a name":               {two, "https://code.example.com/acme/si%0Ate/pull/42", "", ""},
		"a place in place of a name":         {two, "https://code.example.com/{owner}/{name}/pull/{number}", "", ""},
		"no address":                         {two, "acme/site#42", "", ""},

		"a repository in a group":      {more, "https://git.example.org:8443/code/acme/site", "acme/site", ""},
		"a repository in two groups":   {more, "https://git.example.org:8443/code/acme/web/site.git", "acme/web/site", ""},
		"a change there":               {more, "https://git.example.org:8443/code/acme/web/site/-/merge_requests/7/diffs", "", "acme/web/site 7"},
		"a page of it that is none":    {more, "https://git.example.org:8443/code/acme/web/site/-/issues/7", "", ""},
		"a group alone":                {more, "https://git.example.org:8443/code/acme", "", ""},
		"a change of a group's":        {more, "https://git.example.org:8443/code/acme/-/merge_requests/7", "", ""},
		"beside the server's folder":   {more, "https://git.example.org:8443/acme/site", "", ""},
		"the same host's other port":   {more, "https://git.example.org/code/acme/site", "", ""},
		"a change twice in one":        {more, "https://git.example.org:8443/code/a/b/-/merge_requests/7/-/merge_requests/8", "", "a/b 7"},
		"a repository behind a change": {more, "https://git.example.org:8443/code/a/b/-/merge_requests/7/c", "", "a/b 7"},
		"a change with no dash":        {plain, "https://git.example.org:8443/code/acme/web/site/changes/7", "", "acme/web/site 7"},
		"a page below that one":        {plain, "https://git.example.org:8443/code/acme/web/site/changes/7/files", "", "acme/web/site 7"},
		"an issue with no dash":        {plain, "https://git.example.org:8443/code/acme/web/site/issues/7", "", ""},
		"a commit with no dash":        {plain, "https://git.example.org:8443/code/acme/web/site/commits/0b8105039f", "", ""},
		"a commit in capitals":         {plain, "https://git.example.org:8443/code/acme/web/site/commits/0B8105039F", "", ""},
		"a whole one by SHA-256":       {plain, "https://git.example.org:8443/code/acme/web/site/commits/" + strings.Repeat("ab", 32), "", ""},
		"a page below a commit":        {plain, "https://git.example.org:8443/code/acme/web/site/commits/0b8105039f/files", "", ""},
		"a folder named as a commit's": {plain, "https://git.example.org:8443/code/acme/web/commits/tools", "acme/web/commits/tools", ""},
		"one with too few digits":      {plain, "https://git.example.org:8443/code/acme/web/commits/0b8105", "acme/web/commits/0b8105", ""},
		"one with too many digits": {plain, "https://git.example.org:8443/code/acme/web/commits/" + strings.Repeat("ab", 33),
			"acme/web/commits/" + strings.Repeat("ab", 33), ""},
	} {
		t.Run(name, func(t *testing.T) {
			path, ok := c.host.Repository(c.address, companysCode)
			if ok != (c.repository != "") || ok && path != c.repository {
				t.Errorf("as a repository it is %q, %v", path, ok)
			}
			path, number, ok := c.host.Change(c.address, companysCode)
			want, _, _ := strings.Cut(c.change, " ")
			if ok != (c.change != "") || ok && (path != want || c.change != want+" "+strconv.Itoa(number)) {
				t.Errorf("as a change it is %q %d, %v", path, number, ok)
			}
		})
	}
}

// TestAChangesPageIsWhereItIsReadFrom holds the address the engine writes to the one it
// reads: a task keeps a change under its page, and finds it by that again.
func TestAChangesPageIsWhereItIsReadFrom(t *testing.T) {
	for _, c := range []struct {
		host                 *CodeHost
		path, address, shown string
	}{
		{codeHostOf(t, owned), "Acme/a site", "https://code.example.com/Acme/a%20site/pull/42", "Acme/a site#42"},
		{codeHostOf(t, grouped), "acme/web/a site", "https://git.example.org:8443/code/acme/web/a%20site/-/merge_requests/42", "acme/web/a site!42"},
	} {
		address, err := c.host.Page(c.path, 42, companysCode)
		if err != nil || address != c.address {
			t.Errorf("the page of change 42 of %s is %q (%v), want %q", c.path, address, err, c.address)
		}
		if path, number, ok := c.host.Change(address, companysCode); !ok || path != c.path || number != 42 {
			t.Errorf("%s is read as change %d of %q, %v", address, number, path, ok)
		}
		if shown := c.host.Written(c.path, 42); shown != c.shown {
			t.Errorf("it is written %q, want %q", shown, c.shown)
		}
	}
}

// TestAHostsPagesAreLinkedAsTheFileSays holds how links to a host's pages are drawn to its
// addresses, with the company's own answers in them and whatever varies in braces.
func TestAHostsPagesAreLinkedAsTheFileSays(t *testing.T) {
	const changes = `    changes: "https://code.example.com/{owner}/{name}/pull/{number}"` + "\n"
	for name, c := range map[string]struct {
		host *CodeHost
		base string
		want []Form
	}{
		"every page there is": {codeHostOf(t, owned, changes, changes+`    issues: "https://code.example.com/{owner}/{name}/issues/{number}"
    commits: "https://code.example.com/{owner}/{name}/commit/{commit}"
`), "https://code.example.com", []Form{
			{Address: "https://code.example.com/{owner}/{name}/issues/{number}", Shown: "{repository}#{number}"},
			{Address: "https://code.example.com/{owner}/{name}/pull/{number}", Shown: "{repository}#{number}", Change: true},
			{Address: "https://code.example.com/{owner}/{name}/commit/{commit}", Shown: "{repository}@{commit}"},
			{Address: "https://code.example.com/{owner}/{name}", Shown: "{repository}"},
		}},
		"at the company's own server": {codeHostOf(t, grouped), "https://git.example.org:8443/code", []Form{
			{Address: "https://git.example.org:8443/code/{repository}/-/merge_requests/{number}", Shown: "{repository}!{number}", Change: true},
			{Address: "https://git.example.org:8443/code/{repository}", Shown: "{repository}"},
		}},
	} {
		if base, forms := c.host.Forms(companysCode); base != c.base || !slices.Equal(forms, c.want) {
			t.Errorf("%s: under %q\n%+v\nwant under %q\n%+v", name, base, forms, c.base, c.want)
		}
	}
}

// TestNothingIsReadBeforeTheAddressIsKnown holds a host whose server nobody has named yet to
// having no page at all, and no owner.
func TestNothingIsReadBeforeTheAddressIsKnown(t *testing.T) {
	h := codeHostOf(t, grouped)
	nothing := func(string) (any, bool, error) { return nil, false, nil }
	if path, ok := h.Repository("https:///acme/site", nothing); ok {
		t.Errorf("a repository is read as %q", path)
	}
	if _, _, ok := h.Change("https:///acme/site/-/merge_requests/7", nothing); ok {
		t.Error("a change is read")
	}
	if _, err := h.Page("acme/site", 7, nothing); err == nil {
		t.Error("a change has a page")
	}
	if owners := h.Owners(nothing); len(owners) != 0 {
		t.Errorf("the owners are %q", owners)
	}
	const under = "    under: [\"{company.org}\""
	beside := codeHostOf(t, owned, under, "    issues: \"{company.own}/{owner}/{name}/issues/{number}\"\n"+under)
	for which, h := range map[string]*CodeHost{"no page": h, "all but the issues": beside} {
		if base, forms := h.Forms(nothing); base != "" || len(forms) != 0 {
			t.Errorf("with %s known, links under %q are drawn as %+v", which, base, forms)
		}
	}
}

// TestTheCompanysOwnersAreWhatTheFileNames holds whose repositories are read to the
// settings the file names, each item of a list among them.
func TestTheCompanysOwnersAreWhatTheFileNames(t *testing.T) {
	want := []string{"acme", "acme-labs", "acme/platform", "beta"}
	if owners := codeHostOf(t, owned).Owners(companysCode); !slices.Equal(owners, want) {
		t.Errorf("the owners are %q, want %q", owners, want)
	}
	broken := func(string) (any, bool, error) { return nil, false, errors.New("unread") }
	if owners := codeHostOf(t, owned).Owners(broken); !slices.Equal(owners, []string{"acme-labs"}) {
		t.Errorf("without a value they are %q", owners)
	}
}

// TestAPathNamesARepositoryAsItsHostHasThem holds what a program and a rule call a
// repository to the parts one has there.
func TestAPathNamesARepositoryAsItsHostHasThem(t *testing.T) {
	two, more := codeHostOf(t, owned), codeHostOf(t, grouped)
	for path, want := range map[string][2]bool{
		"acme/site": {true, true}, "acme/web/site": {false, true}, "acme": {}, "": {}, "acme/": {}, "/site": {},
		"acme//site": {}, "acme/..": {}, "acme/./site": {}, "acme/-/site": {}, `acme/a\b`: {}, "acme/a\u200bb": {},
	} {
		if got := [2]bool{two.IsRepository(path), more.IsRepository(path)}; got != want {
			t.Errorf("%q names a repository: %v, want %v", path, got, want)
		}
	}
}

// TestAWrongJobIsRefusedWithItsLine names, for each rule about a job, one file that breaks it.
func TestAWrongJobIsRefusedWithItsLine(t *testing.T) {
	const (
		repositories = `"https://code.example.com/{owner}/{name}"`
		changes      = `"https://code.example.com/{owner}/{name}/pull/{number}"`
	)
	for name, c := range map[string]struct{ was, is, want string }{
		"no job":                        {owned, "\njobs: {}\n", "names no job"},
		"a job of no engine's":          {"  code_host:\n", "  coffee:\n", "jobs.coffee is not a key of the format here"},
		"by nobody":                     {"    by: program\n    called", "    called", `jobs.code_host needs "by"`},
		"by a word":                     {"    by: program\n    called", "    by: hand\n    called", `is "hand": choose "program"`},
		"no word for a change":          {"    called: pull request\n", "", `needs "called"`},
		"a word that begins a sentence": {"pull request", "Pull request", "so in small letters"},
		"no repositories":               {"    repositories: " + repositories + "\n", "", `needs "repositories"`},
		"no changes":                    {"    changes: " + changes + "\n", "", `needs "changes"`},
		"nobody's repositories":         {`    under: ["{company.org}", "{company.groups}", acme-labs]` + "\n", "", `needs "under"`},
		"no owner":                      {"/{owner}/{name}\"", "/{name}\"", "needs {owner}, {name} in this order, or {repository}"},
		"the parts the wrong way":       {"/{owner}/{name}\"", "/{name}/{owner}\"", "needs {owner}, {name} in this order"},
		"a part twice":                  {"/{owner}/{name}\"", "/{owner}/{owner}/{name}\"", "needs {owner}, {name} in this order"},
		"half a part of the path":       {"/{owner}/{name}\"", "/{owner}/repo-{name}\"", "alone between two slashes"},
		"two in one part":               {"/{owner}/{name}\"", "/{owner}.{name}\"", "alone between two slashes"},
		"a change without a number":     {"/pull/{number}", "/pull", "needs {owner}, {name}, {number} in this order"},
		"a number of a repository":      {"/{owner}/{name}\"", "/{owner}/{name}/{number}\"", "names {number}, which nothing here fills"},
		"a place in the host":           {repositories, `"https://{owner}.example.com/{owner}/{name}"`, "names {owner}, which nothing here fills"},
		"a query":                       {"/pull/{number}", "/pull?id={number}", "has a query"},
		"a secret in an address":        {changes, `"https://code.example.com/{company.admin_key}/{owner}/{name}/{number}"`, "a secret"},
		"an agent's own answer":         {changes, `"https://code.example.com/{agent.handle}/{owner}/{name}/{number}"`, "names {agent.handle}"},
		"two ways to name one":          {changes, `"https://code.example.com/{repository}/pull/{number}"`, "names a repository in two ways"},
		"two ways, in a commit's":       {changes, changes + "\n    commits: \"https://code.example.com/{repository}/commit/{commit}\"", "names a repository in two ways"},
		"a commit by a number":          {changes, changes + "\n    commits: \"https://code.example.com/{owner}/{name}/commit/{number}\"", "names {number}, which nothing here fills"},
		"a commit's page without it":    {changes, changes + "\n    commits: \"https://code.example.com/{owner}/{name}/commits\"", "needs {owner}, {name}, {commit} in this order"},
		"an issue without a number":     {changes, changes + "\n    issues: \"https://code.example.com/{owner}/{name}/issues\"", "needs {owner}, {name}, {number} in this order"},
		"a way to write it without it":  {`"{repository}#{number}"`, `"#{number}"`, "needs {repository} and then {number}, such as {repository}#{number}"},
		"files of nothing on the atlas": {changes, changes + "\n    files: true", "no part of atlas holds repository"},
		"an owner that is a secret":     {`"{company.org}",`, `"{company.admin_key}",`, "a secret"},
		"a list that is not alone":      {`"{company.groups}",`, `"x-{company.groups}",`, "which may have no value, where one is needed"},
		"nothing for an agent": {"agent:\n  settings:\n    token: {kind: secret, label: Token}\n  check: {by: program}\n", "",
			"has nothing for an agent"},
		"nobody says whose an account is": {"label: Token}\n  check: {by: program}\n", "label: Token}\n",
			"names an account, and nothing says which one is an agent's"},
	} {
		t.Run(name, func(t *testing.T) {
			file := coding(t, owned, c.was, c.is)
			_, err := Parse(file)
			if err == nil {
				t.Fatal("it was taken")
			}
			if !strings.Contains(err.Error(), c.want) || !strings.Contains(err.Error(), "line ") {
				t.Errorf("the refusal is\n%v\nwant %q with its line", err, c.want)
			}
		})
	}
}

// TestAHostHandsOverFilesWhereItsFileSaysSo holds the atlas's reading of a host's files to a
// module that says its program has them.
func TestAHostHandsOverFilesWhereItsFileSaysSo(t *testing.T) {
	const (
		under = "    under: [\"{company.org}\""
		holds = "holds: [{kind: service}, {kind: domain}"
	)
	with := codeHostOf(t, owned, under, "    files: true\n"+under, holds, holds+", {kind: repository}")
	if without := codeHostOf(t, owned); !with.Files || without.Files {
		t.Errorf("one that says so hands files over: %v, and one that does not: %v", with.Files, without.Files)
	}
}

// TestAnEventTellsOfAChangeThatEnded holds an event to what it says to the engine, with or
// without anybody it wakes.
func TestAnEventTellsOfAChangeThatEnded(t *testing.T) {
	const (
		events = "  events:\n"
		merged = "    - {when: {type: change.merged}, did: A pull request was merged, " +
			"tells: {change: {address: change.url, state: merged, at: change.merged_at}}}\n"
	)
	d := mustParse(t, coding(t, owned, events, events+merged))
	e := d.Webhook.Events[0]
	told := e.Tells.Change
	if told == nil || told.State != SettledMerged || told.Address.String() != "change.url" || told.At.String() != "change.merged_at" ||
		len(e.For) != 0 {
		t.Errorf("the event is %+v and tells %+v", e, told)
	}
	if d.Webhook.Events[1].Tells != (Tells{}) {
		t.Errorf("another event tells %+v", d.Webhook.Events[1].Tells)
	}
	mustParse(t, coding(t, owned, events, "  at: sent_at\n"+events+strings.Replace(merged, ", at: change.merged_at", "", 1)))
	for name, c := range map[string]struct {
		job, was, is, want string
	}{
		"of nothing":               {owned, "tells: {change: {address: change.url, state: merged, at: change.merged_at}}", "tells: {}", "tells nothing: write change or page"},
		"without an address":       {owned, "address: change.url, ", "", `needs "address"`},
		"without how it ended":     {owned, "state: merged, ", "", `needs "state"`},
		"of a change that is open": {owned, "state: merged", "state: open", `choose "merged" or "closed"`},
		"without when it ended":    {owned, ", at: change.merged_at", "", "does not say when the change ended: add at, or webhook.at"},
		"of another app's code":    {"", merged, merged, "the module hosts no code: add jobs.code_host"},
		"to somebody, without who acted": {owned, "tells: {change:", "for: {account: user}, about: change.id, tells: {change:",
			`needs "by"`},
		"of a commit, to nobody":   {owned, "tells: {change:", "commit: change.head, tells: {change:", "commit goes with for"},
		"without telling anything": {owned, ", tells: {change: {address: change.url, state: merged, at: change.merged_at}}", "", `needs "for"`},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := Parse(coding(t, c.job, events, events+merged, c.was, c.is))
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("the refusal is %v, want %q", err, c.want)
			}
		})
	}
}
