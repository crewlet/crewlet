package module

import (
	"cmp"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/crewlet/crewlet/internal/atlas"
)

// Jobs are the parts of the engine that the app is asked by, beside what an agent does
// there. What is decided is decided as at every other app: the program says how things
// are at its own.
type Jobs struct {
	// Chat is there for an app that people talk in. Each such app wakes the agents named in a
	// message there, and is the company's chat where the company names it for that.
	Chat *Chat

	// CodeHost is there for an app that hosts code (internal/codehost).
	CodeHost *CodeHost

	// Tracker is there for an app that keeps work, and Knowledge for one that keeps pages,
	// each where the company names it for that.
	Tracker   *Tracker
	Knowledge *Knowledge
}

// CodeHost is how the company's code is found at an app that hosts it. The program says
// what is there, as the agent it is asked for.
//
// THE ENGINE READS THE ADDRESSES ITSELF: every link in a chat and every task's is held to
// them, and a program is not started for each.
type CodeHost struct {
	// Called is what its people call a change to a repository: pull request.
	Called string

	// Repositories and Changes are the addresses of a repository's page and a change's. A
	// repository is `{owner}/{name}` where its path has two parts, `{repository}` where it
	// may have more, and a change is its `{number}`.
	Repositories Template
	Changes      Template

	// Issues and Commits are the addresses of an issue's page, by its `{number}`, and a
	// commit's, by its whole id in `{commit}`. Only links are drawn by them, so a file may
	// leave out either.
	Issues  Template
	Commits Template

	// Shown is how its people write a change, of `{repository}` and `{number}`.
	Shown Template

	// Under is whose repositories there are the company's.
	Under []Template

	// Files is that the program also hands over a repository's files, of which the atlas
	// reads those that say what runs where (internal/deployfiles).
	Files bool
}

// The places of a code host's addresses, beside the company's settings.
const (
	placeOwner      = "owner"
	placeName       = "name"
	placeRepository = "repository"
	placeNumber     = "number"
	placeCommit     = "commit"
)

const (
	maxUnder  = 12
	maxCalled = 40
)

func (a at) jobs() Jobs {
	var j Jobs
	known := keys{
		"chat":      func(v at) { j.Chat = v.chat() },
		"code_host": func(v at) { j.CodeHost = v.codeHost() },
		"tracker":   func(v at) { j.Tracker = v.tracker() },
		"knowledge": func(v at) { j.Knowledge = v.knowledge() },
	}
	for name, read := range known {
		known[name] = func(v at) { v.r.jobs = append(v.r.jobs, v); read(v) }
	}
	a.object(known)
	if j == (Jobs{}) {
		a.fail("names no job: write chat, code_host, tracker or knowledge, or leave it out")
	}
	return j
}

func (a at) codeHost() *CodeHost {
	h := &CodeHost{}
	a.object(keys{
		"by": func(v at) { oneOf(v, Bys) },
		"called": func(v at) {
			if h.Called = v.phrase(maxCalled); h.Called != strings.ToLower(h.Called) {
				v.fail("stands in the middle of a sentence, so in small letters: pull request")
			}
		},
		"repositories": func(v at) { h.Repositories = v.codeAddress(placeOwner, placeName, placeRepository) },
		"changes":      func(v at) { h.Changes = v.codeAddress(placeOwner, placeName, placeRepository, placeNumber) },
		"issues":       func(v at) { h.Issues = v.codeAddress(placeOwner, placeName, placeRepository, placeNumber) },
		"commits":      func(v at) { h.Commits = v.codeAddress(placeOwner, placeName, placeRepository, placeCommit) },
		"shown": func(v at) {
			own := []string{placeRepository, placeNumber}
			if h.Shown = v.template(maxLabel, spot{own: own}); !h.Shown.IsZero() && !slices.Equal(h.Shown.Places(), own) {
				v.fail("needs {%s} and then {%s}, such as {%[1]s}#{%[2]s}", placeRepository, placeNumber)
			}
		},
		"files": func(v at) { h.Files = v.flag() },
		"under": func(v at) {
			v.list(maxUnder, func(v at) {
				h.Under = append(h.Under, v.template(maxLabel, spot{half: companyHalf, alone: true, many: true}))
			})
		},
	}, "by", "called", "repositories", "changes", "shown", "under")
	for _, t := range []Template{h.Changes, h.Issues, h.Commits} {
		if !h.Repositories.IsZero() && !t.IsZero() && h.Repositories.nested() != t.nested() {
			a.fail("names a repository in two ways: write {%s}/{%s} in every address, or {%s}", placeOwner, placeName, placeRepository)
			break
		}
	}
	a.asks()
	a.r.codeHost = a
	// WHOSE EACH ACCOUNT IS decides what a report of a check is worth.
	a.r.accounts = append(a.r.accounts, a)
	return h
}

// codeAddress reads the address of a page at a code host, with these places in it: a
// repository's, and behind them the one of what the page shows there, if it shows a part.
func (a at) codeAddress(own ...string) Template {
	t := a.pageAddress(spot{half: companyHalf, own: own})
	if t.IsZero() {
		return t
	}
	stands := slices.DeleteFunc(t.Places(), func(p string) bool { return !slices.Contains(own, p) })
	two, more := []string{placeOwner, placeName}, []string{placeRepository}
	if part := own[len(two)+len(more):]; len(part) > 0 {
		two, more = append(two, part...), append(more, part...)
	}
	braced := func(places []string) string { return "{" + strings.Join(places, "}, {") + "}" }
	switch road := strings.Split(t.String(), "/"); {
	case strings.Contains(t.String(), "?"):
		a.fail("has a query, and only a path is read off an address")
	case !slices.Equal(stands, two) && !slices.Equal(stands, more):
		a.fail("needs %s in this order, or %s for repositories that are in groups", braced(two), braced(more))
	case slices.ContainsFunc(stands, func(p string) bool { return !slices.Contains(road, "{"+p+"}") }):
		a.fail("needs each of %s alone between two slashes", braced(stands))
	}
	return t
}

// nested reports an address whose repositories may have more than two parts.
func (t Template) nested() bool { return slices.Contains(t.Places(), placeRepository) }

// settleJobs holds each job to what else the file has.
func (r *reader) settleJobs(d *Definition) {
	for _, a := range r.jobs {
		if d.Agent == nil {
			a.fail("is done as one of the agents, and the module has nothing for an agent: add agent")
		}
	}
	if h := d.Jobs.CodeHost; h != nil && h.Files && !d.Atlas.claims(atlas.KindRepository) {
		r.codeHost.fail("has the atlas read files, and no part of atlas holds repository, which is what the files say something of")
	}
	r.settleChat(d)
	r.settleTracker(d)
	for _, a := range r.written {
		if d.Jobs.Knowledge == nil {
			a.fail("tells of a page, and the module keeps no pages for the company: add jobs.knowledge")
		}
	}
	for _, a := range r.told {
		if d.Jobs.CodeHost == nil {
			a.fail("tells of a change, and the module hosts no code: add jobs.code_host")
		}
	}
	for _, a := range r.timeless {
		if d.Webhook.At.IsZero() {
			a.fail("does not say when the change ended: add at, or webhook.at if every delivery says when it happened")
		}
	}
}

// Owners are whose repositories are the company's, in small letters and sorted. A setting
// nobody answered yet names nobody.
func (h *CodeHost) Owners(values Values) []string {
	var out []string
	for _, t := range h.Under {
		all, _ := Field{Value: t}.All(values) // What has no value is told as one that is missing.
		for _, owner := range all {
			if owner = strings.ToLower(strings.Trim(owner, "/ ")); owner != "" {
				out = append(out, owner)
			}
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// Repository is the path of the repository whose own page address is, with or without a
// `.git`, and false for any other address. A PAGE OF SOMETHING IN ONE IS NONE, though where
// there are groups it could be a repository with a longer path.
func (h *CodeHost) Repository(address string, values Values) (path string, ok bool) {
	for _, page := range []Template{h.Changes, h.Issues, h.Commits} {
		if _, is := page.read(address, values); is {
			return "", false
		}
	}
	read, ok := h.Repositories.read(address, values)
	return read.path(), ok
}

// Change is the change whose page address is, or a page below that one: the path of its
// repository and its number. False for any other address.
func (h *CodeHost) Change(address string, values Values) (path string, number int, ok bool) {
	read, ok := h.Changes.read(address, values)
	number, _ = strconv.Atoi(read[placeNumber]) // Zero is no number, and never read as one.
	return read.path(), number, ok
}

// Page is the address of the page of change number of the repository at path.
func (h *CodeHost) Page(path string, number int, values Values) (string, error) {
	return h.Changes.page(path, number, values)
}

// RepositoryPage is the address of that repository's own page.
func (h *CodeHost) RepositoryPage(path string, values Values) (string, error) {
	return h.Repositories.page(path, 0, values)
}

func (t Template) page(path string, number int, values Values) (string, error) {
	return t.placed(func(place string) string {
		owner, name, _ := strings.Cut(path, "/")
		switch place {
		case placeOwner:
			return url.PathEscape(owner)
		case placeName:
			return url.PathEscape(name)
		case placeNumber:
			return strconv.Itoa(number)
		}
		parts := strings.Split(path, "/")
		for i := range parts {
			parts[i] = url.PathEscape(parts[i])
		}
		return strings.Join(parts, "/")
	}).Address(values)
}

// Written is how the host's people write change number of the repository at path.
func (h *CodeHost) Written(path string, number int) string {
	said, _ := h.Shown.Fill(func(place string) (string, error) { // Both places have a value.
		if place == placeNumber {
			return strconv.Itoa(number), nil
		}
		return path, nil
	})
	return said
}

// Form is one kind of page at an app: its address, with a name in braces where it varies,
// and how its people write one, of the same names. Change is that it is a change's to a
// repository.
type Form struct {
	Address, Shown string
	Change         bool
}

// Forms are how links to the host's pages are drawn, and base is where its repositories
// are. None before the settings that the addresses name have their answers.
//
// AN ISSUE'S COME FIRST: where people write both an issue and a change as acme/web#42, the
// host leads from the issue's address to the change, and what is written says not which.
func (h *CodeHost) Forms(values Values) (base string, forms []Form) {
	for _, p := range []struct {
		page   Template
		shown  string
		change bool
	}{
		{page: h.Issues, shown: "{" + placeRepository + "}#{" + placeNumber + "}"},
		{page: h.Changes, shown: h.Shown.String(), change: true},
		{page: h.Commits, shown: "{" + placeRepository + "}@{" + placeCommit + "}"},
		{page: h.Repositories, shown: "{" + placeRepository + "}"},
	} {
		if p.page.IsZero() {
			continue
		}
		address, err := p.page.open(values)
		if err != nil {
			return "", nil
		}
		forms = append(forms, Form{Address: address, Shown: p.shown, Change: p.change})
		base, _, _ = strings.Cut(address, "{")
	}
	return strings.TrimRight(base, "/"), forms
}

// open is t as an address in which its own places are still open, in braces. NO VALUE THAT IS
// FILLED IN HAS A BRACE, which a path escapes.
func (t Template) open(values Values) (string, error) {
	return t.placed(func(place string) string { return "{" + place + "}" }).Address(values)
}

// placed is t with the places filled that a page is one for each of, each as it goes into
// a path.
func (t Template) placed(as func(place string) string) Template {
	out := Template{text: t.text, parts: slices.Clone(t.parts)}
	for i, p := range out.parts {
		if slices.Contains([]string{placeOwner, placeName, placeRepository, placeNumber, placeCommit, placeKey, placeSpace, placeID, placeRoom, placeMessage}, p.place) {
			out.parts[i] = part{words: as(p.place)}
		}
	}
	return out
}

// placesRead are the values of a code host's own places, as an address has them.
type placesRead map[string]string

// path is the repository's.
func (p placesRead) path() string {
	return cmp.Or(p[placeRepository], strings.Trim(p[placeOwner]+"/"+p[placeName], "/"))
}

// read is what address has at t's places, and false where it is no such address, as none is
// for a page that the file doesn't have. One of something in a repository may go on after
// it, and a repository's may end in `.git`.
func (t Template) read(address string, values Values) (placesRead, bool) {
	within := slices.Contains(t.Places(), placeNumber) || slices.Contains(t.Places(), placeCommit)
	u, err := url.Parse(strings.TrimSpace(address))
	if t.IsZero() || err != nil || u.User != nil || !within && (u.RawQuery != "" || u.Fragment != "") {
		return nil, false
	}
	filled, err := t.open(values)
	if err != nil {
		return nil, false // a setting it needs has no answer yet
	}
	scheme, rest, _ := strings.Cut(filled, "://")
	host, path, _ := strings.Cut(rest, "/")
	if originOf(&url.URL{Scheme: scheme, Host: host}) != originOf(u) {
		return nil, false
	}
	got := strings.Split(strings.TrimRight(strings.TrimPrefix(u.EscapedPath(), "/"), "/"), "/")
	for i := range got {
		if got[i], err = url.PathUnescape(got[i]); err != nil {
			return nil, false
		}
	}
	if last := len(got) - 1; !within {
		got[last] = strings.TrimSuffix(got[last], ".git")
	}
	read := placesRead{}
	return read, read.fit(strings.Split(path, "/"), got, within)
}

// fit reads the places of want off got, the parts of a path, and reports whether the rest of
// the two is the same. below says that got may go on.
func (p placesRead) fit(want, got []string, below bool) bool {
	switch {
	case len(want) == 0:
		return below || len(got) == 0
	case len(got) == 0:
		return false
	}
	switch place := strings.Trim(want[0], "{}"); want[0] {
	case "{" + placeRepository + "}":
		// THE FEWEST PARTS THAT FIT, two at the least: a group alone is no repository, and
		// what is below a change's page is that change's.
		for n := 2; n <= len(got) && !slices.ContainsFunc(got[:n], isNoName); n++ {
			if p.fit(want[1:], got[n:], below) {
				p[place] = strings.Join(got[:n], "/")
				return true
			}
		}
		return false
	case "{" + placeOwner + "}", "{" + placeName + "}":
		if isNoName(got[0]) {
			return false
		}
		p[place] = got[0]
	case "{" + placeNumber + "}":
		if n, err := strconv.Atoi(got[0]); err != nil || n < 1 {
			return false
		}
		p[place] = got[0]
	case "{" + placeCommit + "}":
		if !isCommit(got[0]) {
			return false
		}
		p[place] = got[0]
	default:
		if fixed, err := url.PathUnescape(want[0]); err != nil || !strings.EqualFold(fixed, got[0]) {
			return false
		}
	}
	return p.fit(want[1:], got[1:], below)
}

// IsRepository reports whether path can name a repository there: two names, or more where
// the host has groups.
func (h *CodeHost) IsRepository(path string) bool {
	parts := strings.Split(path, "/")
	return !slices.ContainsFunc(parts, isNoName) && (len(parts) == 2 || len(parts) > 2 && h.Repositories.nested())
}

// isCommit reports a commit's id, or the beginning of one that people write: seven
// hexadecimal digits at the least, and at the most the sixty-four of a whole SHA-256.
func isCommit(s string) bool {
	return len(s) >= 7 && len(s) <= 64 && strings.Trim(strings.ToLower(s), "0123456789abcdef") == ""
}

// isNoName reports a part of a path that names no repository and nothing one is in: a step,
// a dash by itself, which stands between a repository and its own pages where there are
// groups, or what would be two parts.
func isNoName(s string) bool {
	return s == "" || s == "." || s == ".." || s == "-" ||
		strings.ContainsFunc(s, func(r rune) bool { return r == '/' || r == '\\' || Unseen(r) })
}
