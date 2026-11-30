package check

import (
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"sync"

	"github.com/crewlet/crewlet/internal/redact"
)

// Bounds are what a spec is validated against: the company's values and what
// the caller may read. The caller builds them from config and the records the
// engine holds; none is a value a model wrote.
type Bounds struct {
	// Route reports whether pattern is a GET route the API reference
	// documents and the caller may read.
	Route func(pattern string) bool
	// Requirements are each integration's requirement fields.
	Requirements map[string][]string
	// Probes are the declared probes whose credential holds their read.
	Probes Probes
	// Values are the company's values of each bound probe parameter, by
	// integration then parameter ("github" → "repo" → ["acme/web"]). A
	// Google Play listing reads "google_play" → "app".
	Values map[string]map[string][]string
	// Hosts are the company's public hosts ([PublicHosts]).
	Hosts PublicHosts
	// Seats are the seats an agent check may ask.
	Seats []string
}

// Validate reports every fault of s against b at once, each naming the field
// to change (ADR-0059).
func (s Spec) Validate(b Bounds) error {
	var faults []error
	fault := func(format string, args ...any) {
		faults = append(faults, fmt.Errorf("%w: "+format, append([]any{ErrInvalid}, args...)...))
	}
	unbound := func(format string, args ...any) {
		faults = append(faults, fmt.Errorf("%w: "+format, append([]any{ErrNotBound}, args...)...))
	}
	if !s.Kind.Valid() {
		fault("kind %q is not one of %s", s.Kind, strings.Join(kindNames(), ", "))
		return errors.Join(faults...)
	}
	set := s.setFields()
	for _, name := range set {
		if !slices.Contains(kindFields[s.Kind], name) {
			fault("%s takes no %s", s.Kind, name)
		}
	}
	switch s.Kind {
	case KindEngineRead:
		switch {
		case !strings.HasPrefix(s.Route, "GET /"):
			fault("route %q is not a GET route", s.Route)
		case b.Route == nil || !b.Route(s.Route):
			unbound("route %q is not a documented read the caller may make", s.Route)
		}
		if err := checkRoutePath(s.Route, s.Path); err != nil {
			fault("%v", err)
		}
		if err := checkPointer(s.Field); err != nil {
			fault("field: %v", err)
		}
		faults = append(faults, s.Cond.check(true)...)
	case KindRequirement:
		if !slices.Contains(b.Requirements[s.Integration], s.Requirement) {
			unbound("%s has no requirement %q", s.Integration, s.Requirement)
		}
		if s.Cond != (Condition{}) {
			fault("a requirement check is decided by its own outcome and takes no condition")
		}
	case KindVendorProbe:
		faults = append(faults, s.checkProbe(b)...)
	case KindPublicURL:
		faults = append(faults, s.checkURL(b)...)
		faults = append(faults, s.Cond.check(true)...)
	case KindAgent:
		if !slices.Contains(b.Seats, s.Seat) {
			unbound("seat %q is not one of the company's", s.Seat)
		}
		switch ask := strings.TrimSpace(s.Ask); {
		case ask == "":
			fault("ask says what the seat is to verify")
		case len(s.Ask) > MaxAskBytes || strings.ContainsAny(s.Ask, "\r\n"):
			fault("ask is one line of at most %d bytes", MaxAskBytes)
		case redact.Secrets(s.Ask) != s.Ask:
			fault("ask holds something shaped like a credential, which a check never asks for")
		}
		if s.Cond != (Condition{}) {
			fault("an agent check is decided by the seat's answer and takes no condition")
		}
	}
	return errors.Join(faults...)
}

// kindFields are the fields each kind takes, by JSON name.
var kindFields = map[Kind][]string{
	KindEngineRead:  {"route", "path", "field", "cond"},
	KindRequirement: {"integration", "requirement"},
	KindVendorProbe: {"integration", "probe", "target", "field", "cond"},
	KindPublicURL:   {"url", "cond"},
	KindAgent:       {"seat", "ask"},
}

// setFields are the JSON names of s's fields that hold something.
func (s Spec) setFields() []string {
	var out []string
	add := func(name string, set bool) {
		if set {
			out = append(out, name)
		}
	}
	add("route", s.Route != "")
	add("path", len(s.Path) > 0)
	add("field", s.Field != "")
	add("integration", s.Integration != "")
	add("requirement", s.Requirement != "")
	add("probe", s.Probe != "")
	add("target", len(s.Target) > 0)
	add("url", s.URL != nil)
	add("seat", s.Seat != "")
	add("ask", s.Ask != "")
	add("cond", s.Cond != (Condition{}))
	return out
}

func kindNames() []string {
	out := make([]string, len(Kinds))
	for i, k := range Kinds {
		out[i] = string(k)
	}
	return out
}

// check holds c to its operator; required is a kind whose condition decides it.
func (c Condition) check(required bool) []error {
	var faults []error
	fault := func(format string, args ...any) {
		faults = append(faults, fmt.Errorf("%w: "+format, append([]any{ErrInvalid}, args...)...))
	}
	switch {
	case c.Op == "" && required:
		fault("cond.op is one of %s", opNames())
	case c.Op != "" && !c.Op.Valid():
		fault("cond.op %q is not one of %s", c.Op, opNames())
	case c.Op.valued() && c.Value == "":
		fault("cond.op %s compares against cond.value, which is empty", c.Op)
	case !c.Op.valued() && c.Value != "":
		fault("cond.op %s takes no cond.value", c.Op)
	case len(c.Value) > MaxValueBytes:
		fault("cond.value is %d bytes; the most is %d", len(c.Value), MaxValueBytes)
	case redact.Secrets(c.Value) != c.Value:
		fault("cond.value is shaped like a credential, which a check never compares")
	}
	if (c.Op == OpAtLeast || c.Op == OpAtMost) && c.Value != "" {
		if _, ok := number(c.Value); !ok {
			fault("cond.op %s compares a number, and %q is not one", c.Op, c.Value)
		}
	}
	return faults
}

func opNames() string {
	out := make([]string, len(Ops))
	for i, o := range Ops {
		out[i] = string(o)
	}
	return strings.Join(out, ", ")
}

// checkProbe holds a vendor_probe spec to its declaration and the company's
// values.
func (s Spec) checkProbe(b Bounds) []error {
	var faults []error
	fault := func(err error, format string, args ...any) {
		faults = append(faults, fmt.Errorf("%w: "+format, append([]any{err}, args...)...))
	}
	p, ok := b.Probes.Lookup(s.Integration, s.Probe)
	if !ok {
		var offered []string
		for _, q := range b.Probes {
			if q.Integration == s.Integration {
				offered = append(offered, q.Name)
			}
		}
		fault(ErrNotBound, "%s offers no probe %q (offered: %s)", s.Integration, s.Probe,
			strings.Join(offered, ", "))
		return faults
	}
	declared := map[string]bool{}
	for _, param := range p.Params {
		declared[param.Name] = true
		value, given := s.Target[param.Name]
		switch {
		case !given && param.Optional:
			continue
		case !given || value == "":
			fault(ErrInvalid, "target.%s is required by %s.%s", param.Name, p.Integration, p.Name)
		case len(value) > MaxTargetValueBytes:
			fault(ErrInvalid, "target.%s is %d bytes; the most is %d", param.Name, len(value),
				MaxTargetValueBytes)
		case param.Bound && !slices.Contains(b.Values[p.Integration][param.Name], value):
			fault(ErrNotBound, "target.%s %q is not one the company holds", param.Name, value)
		case !param.Bound && !param.Pattern.MatchString(value):
			fault(ErrInvalid, "target.%s %q does not match %s", param.Name, value, param.Pattern)
		case redact.Secrets(value) != value:
			fault(ErrInvalid, "target.%s is shaped like a credential", param.Name)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(s.Target)) {
		if !declared[name] {
			fault(ErrInvalid, "%s.%s takes no target.%s", p.Integration, p.Name, name)
		}
	}
	if s.Field != "" && !slices.Contains(p.Fields, s.Field) {
		fault(ErrInvalid, "field %q is not one %s.%s observes (%s)", s.Field, p.Integration, p.Name,
			strings.Join(p.Fields, ", "))
	}
	return append(faults, s.Cond.check(true)...)
}

// checkURL holds a public_url spec's address to a company host and the tail
// grammar.
func (s Spec) checkURL(b Bounds) []error {
	var faults []error
	fault := func(err error, format string, args ...any) {
		faults = append(faults, fmt.Errorf("%w: "+format, append([]any{err}, args...)...))
	}
	u := s.URL
	switch {
	case u == nil:
		fault(ErrInvalid, "url names a company host and path, or a listing")
	case (u.Host == "") == (u.Listing == ""):
		fault(ErrInvalid, "url names a host or a listing, exactly one")
	case u.Listing != "":
		if u.Path != "" {
			fault(ErrInvalid, "a listing takes no path")
		}
		if !slices.Contains(b.Values["google_play"]["app"], u.Listing) {
			fault(ErrNotBound, "url.listing %q is not one of the company's Google Play apps", u.Listing)
		}
	default:
		if !b.Hosts.Holds(u.Host) {
			fault(ErrNotBound, "url.host %q is not one of the company's public hosts", u.Host)
		}
		if err := checkPath(u.Path); err != nil {
			fault(ErrInvalid, "url.path: %v", err)
		}
	}
	return faults
}

// The tail grammar a public_url path is held to, the one an outside link's
// path is (ADR-0061): RFC 3986's unreserved set, so nothing needs escaping.
const (
	MaxSegments  = 8
	MaxPathBytes = 160
)

var segment = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`^[A-Za-z0-9_~-][A-Za-z0-9._~-]{0,63}$`)
})

func checkPath(path string) error {
	if path == "" {
		return nil
	}
	if len(path) > MaxPathBytes {
		return fmt.Errorf("%d bytes is more than %d", len(path), MaxPathBytes)
	}
	parts := strings.Split(path, "/")
	if len(parts) > MaxSegments {
		return fmt.Errorf("%d segments is more than %d", len(parts), MaxSegments)
	}
	for _, s := range parts {
		switch {
		case !segment().MatchString(s):
			return fmt.Errorf("%q is not letters, digits and . _ ~ - (no query, fragment, escape or "+
				"dot segment)", s)
		case redact.Secrets(s) != s:
			return errors.New("a segment is shaped like a credential")
		}
	}
	return nil
}

// checkRoutePath holds an engine_read's path values to its route's wildcards.
func checkRoutePath(route string, path map[string]string) error {
	_, template, _ := strings.Cut(route, " ")
	want := map[string]bool{}
	for _, seg := range strings.Split(template, "/") {
		if strings.HasPrefix(seg, "{") && strings.HasSuffix(seg, "}") {
			want[strings.TrimSuffix(strings.Trim(seg, "{}"), "...")] = true
		}
	}
	for name := range want {
		if strings.TrimSpace(path[name]) == "" {
			return fmt.Errorf("path.%s is required by %s", name, route)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(path)) {
		value := path[name]
		switch {
		case !want[name]:
			return fmt.Errorf("%s has no {%s}", route, name)
		case value == "." || value == ".." || strings.ContainsAny(value, "?#"):
			return fmt.Errorf("path.%s %q names no resource", name, value)
		case redact.Secrets(value) != value:
			return fmt.Errorf("path.%s is shaped like a credential", name)
		}
	}
	return nil
}

// checkPointer holds a JSON pointer to RFC 6901 and its bound.
func checkPointer(p string) error {
	switch {
	case p == "":
		return errors.New("a JSON pointer into the answer is required (\"/state\")")
	case len(p) > MaxFieldBytes:
		return fmt.Errorf("%d bytes is more than %d", len(p), MaxFieldBytes)
	case !strings.HasPrefix(p, "/"):
		return fmt.Errorf("%q is not a JSON pointer: it starts with /", p)
	}
	for _, token := range strings.Split(p[1:], "/") {
		if strings.Contains(strings.ReplaceAll(strings.ReplaceAll(token, "~0", ""), "~1", ""), "~") {
			return fmt.Errorf("%q escapes ~ as ~0 and / as ~1", p)
		}
	}
	return nil
}
