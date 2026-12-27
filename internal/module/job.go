package module

import (
	"cmp"
	"net/url"
	"slices"
	"strconv"
	"strings"
)

// Jobs are the parts of the engine that the app is asked by, beside what an agent does
// there. What is decided is decided as at every other app: the program says how things
// are at its own.
type Jobs struct {
	// CodeHost is there for an app that hosts code (internal/codehost).
	CodeHost *CodeHost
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

	// Shown is how its people write a change, of `{repository}` and `{number}`.
	Shown Template

	// Under is whose repositories there are the company's.
	Under []Template
}

// The places of a code host's addresses, beside the company's settings.
const (
	placeOwner      = "owner"
	placeName       = "name"
	placeRepository = "repository"
	placeNumber     = "number"
)

const (
	maxUnder  = 12
	maxCalled = 40
)

func (a at) jobs() Jobs {
	var j Jobs
	a.object(keys{"code_host": func(v at) { j.CodeHost = v.codeHost() }})
	if j == (Jobs{}) {
		a.fail("names no job: write code_host, or leave it out")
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
		"shown": func(v at) {
			own := []string{placeRepository, placeNumber}
			if h.Shown = v.template(maxLabel, spot{own: own}); !h.Shown.IsZero() && !slices.Equal(h.Shown.Places(), own) {
				v.fail("needs {%s} and then {%s}, such as {%[1]s}#{%[2]s}", placeRepository, placeNumber)
			}
		},
		"under": func(v at) {
			v.list(maxUnder, func(v at) {
				h.Under = append(h.Under, v.template(maxLabel, spot{half: companyHalf, alone: true, many: true}))
			})
		},
	}, "by", "called", "repositories", "changes", "shown", "under")
	if !h.Repositories.IsZero() && !h.Changes.IsZero() && h.Repositories.nested() != h.Changes.nested() {
		a.fail("names a repository in two ways: write {%s}/{%s} in both addresses, or {%s}", placeOwner, placeName, placeRepository)
	}
	a.asks()
	a.r.jobs = append(a.r.jobs, a)
	// WHOSE EACH ACCOUNT IS decides what a report of a check is worth.
	a.r.accounts = append(a.r.accounts, a)
	return h
}

// codeAddress reads the address of a page at a code host, with these places in it: the last
// is a change's number where there are four.
func (a at) codeAddress(own ...string) Template {
	t := a.pageAddress(spot{half: companyHalf, own: own})
	if t.IsZero() {
		return t
	}
	stands := slices.DeleteFunc(t.Places(), func(p string) bool { return !slices.Contains(own, p) })
	two, more := []string{placeOwner, placeName}, []string{placeRepository}
	if slices.Contains(own, placeNumber) {
		two, more = append(two, placeNumber), append(more, placeNumber)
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
// `.git`, and false for any other address. A CHANGE'S PAGE IS NONE, though where there are
// groups it could be one with a longer path.
func (h *CodeHost) Repository(address string, values Values) (path string, ok bool) {
	if _, _, change := h.Change(address, values); change {
		return "", false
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
	return h.Changes.placed(func(place string) string {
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

// placed is t with a code host's own places filled, each as it goes into a path.
func (t Template) placed(as func(place string) string) Template {
	out := Template{text: t.text, parts: slices.Clone(t.parts)}
	for i, p := range out.parts {
		if slices.Contains([]string{placeOwner, placeName, placeRepository, placeNumber}, p.place) {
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

// read is what address has at t's places, and false where it is no such address. A change's
// may go on after it, and a repository's may end in `.git`.
func (t Template) read(address string, values Values) (placesRead, bool) {
	change := slices.Contains(t.Places(), placeNumber)
	u, err := url.Parse(strings.TrimSpace(address))
	if err != nil || u.User != nil || !change && (u.RawQuery != "" || u.Fragment != "") {
		return nil, false
	}
	// AS THEY ARE WRITTEN: no value that is filled in has a brace, which a path escapes.
	filled, err := t.placed(func(place string) string { return "{" + place + "}" }).Address(values)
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
	if last := len(got) - 1; !change {
		got[last] = strings.TrimSuffix(got[last], ".git")
	}
	read := placesRead{}
	return read, read.fit(strings.Split(path, "/"), got, change)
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
		// a page below a change is that change's.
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

// isNoName reports a part of a path that names no repository and nothing one is in: a step,
// a dash by itself, which stands between a repository and its own pages where there are
// groups, or what would be two parts.
func isNoName(s string) bool {
	return s == "" || s == "." || s == ".." || s == "-" ||
		strings.ContainsFunc(s, func(r rune) bool { return r == '/' || r == '\\' || Unseen(r) })
}
