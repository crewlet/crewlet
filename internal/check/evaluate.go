package check

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
)

// RouteReader reads one engine route with its caller's own authority: the
// person's in a plan, the agent's tool authority in a watch.
type RouteReader interface {
	// Get answers the body of a GET of path (escaped, without a query). An
	// error is the route's refusal or a failed read.
	Get(ctx context.Context, path string) ([]byte, error)
}

// Answer is a seat's typed answer to an agent check, as its item holds it.
type Answer struct {
	Outcome Outcome
	By      string
	At      time.Time
}

// AnswerReader reads the answer an agent check's item holds.
type AnswerReader interface {
	// Answer is item's answer, false while its seat has not answered.
	Answer(ctx context.Context, item string) (Answer, bool, error)
}

// Env is what an evaluation reads through, every part the caller's.
type Env struct {
	Routes  RouteReader
	Answers AnswerReader
	// Probes are the declared probes, Probers what runs each integration's.
	Probes  Probes
	Probers map[string]Prober
	// Fetch reads a public_url address; nil uses [GuardedFetch].
	Fetch Fetcher
	// Hosts are the company's public hosts, held again on every redirect.
	Hosts PublicHosts
	Now   func() time.Time
	// Words names a reading for a person; nil names it as the engine reads
	// it (a route's path and field, an integration's kind and field).
	Words Words
}

// Words names what a check reads in a person's words, built from the
// check's own fields and never from anyone's prose: a plan's card draws its
// result, while an agent acting on a watch reads the route itself.
type Words interface {
	// Reading is what s reads ("Ada's GitHub row").
	Reading(s Spec) string
	// Value is v, a value s compares or read, as a person reads it.
	Value(s Spec, v string) string
}

// RequirementRoute is the route a requirement check reads.
const RequirementRoute = "GET /setup/integrations/{kind}/requirements/{field}/check"

// Evaluate makes s once, s having passed [Spec.Validate]. A changed condition
// compares against baseline, the first reading; with none, the reading is
// kept as the baseline and the outcome is unknown. A probe's reading of
// something still in progress that does not pass is pending. The error is
// non-nil only when the check could not be made, and the result then says so.
func Evaluate(ctx context.Context, s Spec, env Env, baseline *Result) (Result, error) {
	now := time.Now
	if env.Now != nil {
		now = env.Now
	}
	var r Result
	var err error
	switch s.Kind {
	case KindEngineRead:
		r, err = engineRead(ctx, s, env)
	case KindRequirement:
		r, err = requirement(ctx, s, env)
	case KindVendorProbe:
		r, err = probe(ctx, s, env)
	case KindPublicURL:
		r, err = publicURL(ctx, s, env)
	case KindAgent:
		r, err = agentAnswer(ctx, s, env)
	default:
		r, err = Result{Outcome: OutcomeError, Said: "This check's kind is not one this engine knows."},
			fmt.Errorf("%w: kind %q", ErrInvalid, s.Kind)
	}
	r.At = now().UTC()
	// A PENDING READING IS NO CHANGE: it is compared once the vendor settles.
	if err == nil && s.Cond.Op == OpChanged && r.Outcome != OutcomePending {
		r = changed(r, baseline)
	}
	return r, err
}

// agentAnswer is the seat's answer on the check's item: unknown until it
// answers. Its evidence is the seat's words and never part of the result.
func agentAnswer(ctx context.Context, s Spec, env Env) (Result, error) {
	switch {
	case s.Item == "":
		return Result{Outcome: OutcomeUnknown, Said: s.Seat + " has not been asked yet."}, nil
	case env.Answers == nil:
		return errored("No answer reader was handed to the check."), errors.New("check: no answer reader")
	}
	a, answered, err := env.Answers.Answer(ctx, s.Item)
	switch {
	case err != nil:
		return errored("Reading " + s.Seat + "'s answer failed."), fmt.Errorf("check: read item %s: %w", s.Item, err)
	case !answered:
		return Result{Outcome: OutcomeUnknown, Said: "Waiting for " + s.Seat + "'s answer."}, nil
	case a.Outcome != OutcomePassed && a.Outcome != OutcomeFailed && a.Outcome != OutcomeUnknown:
		return errored(s.Seat + "'s answer is not one a seat may give."),
			fmt.Errorf("%w: item %s answers %q", ErrInvalid, s.Item, a.Outcome)
	}
	return Result{Outcome: a.Outcome, Said: s.Seat + " answered " + string(a.Outcome) + ".",
		Observed: string(a.Outcome), Digest: digest(string(a.Outcome))}, nil
}

// reading is one value a check read, before its condition, with the words
// its result is said in: its label, and how a value is spelled (quoted where
// word is nil).
type reading struct {
	present bool
	value   any // a JSON value: string, json.Number, bool, nil, map or slice
	label   string
	word    func(string) string
}

// readingOf is a reading named label as the engine reads it, or in env's
// Words where the caller handed some.
func readingOf(s Spec, env Env, label string, present bool, value any) reading {
	rd := reading{present: present, value: value, label: label}
	if env.Words != nil {
		rd.label = env.Words.Reading(s)
		rd.word = func(v string) string { return env.Words.Value(s, v) }
	}
	return rd
}

func engineRead(ctx context.Context, s Spec, env Env) (Result, error) {
	// A PERSON'S WORDS NAME NO PATH: every failure names the reading.
	failed := func(engine string) Result {
		if env.Words != nil {
			return errored(env.Words.Reading(s) + " could not be read.")
		}
		return errored(engine)
	}
	path, err := fillRoute(s.Route, s.Path)
	if err != nil {
		return failed("The route could not be read: " + err.Error()), err
	}
	if env.Routes == nil {
		return errored("No route reader was handed to the check."), errors.New("check: no route reader")
	}
	body, err := env.Routes.Get(ctx, path)
	if err != nil {
		return failed("Reading " + path + " was refused or failed."), fmt.Errorf("check: read %s: %w", path, err)
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	var doc any
	if err := dec.Decode(&doc); err != nil {
		return failed(path + " did not answer JSON."), fmt.Errorf("check: read %s: %w", path, err)
	}
	value, present := pointer(doc, s.Field)
	return decide(s.Cond, readingOf(s, env, path+" "+s.Field, present, value)), nil
}

// requirementAnswer is the requirement check route's answer, as setupapi
// writes it.
type requirementAnswer struct {
	Outcome string `json:"outcome"`
	Said    string `json:"said"`
}

func requirement(ctx context.Context, s Spec, env Env) (Result, error) {
	path, err := fillRoute(RequirementRoute, map[string]string{"kind": s.Integration, "field": s.Requirement})
	if err != nil {
		return errored(err.Error()), err
	}
	if env.Routes == nil {
		return errored("No route reader was handed to the check."), errors.New("check: no route reader")
	}
	body, err := env.Routes.Get(ctx, path)
	if err != nil {
		return errored("The requirement's check was refused or failed."),
			fmt.Errorf("check: read %s: %w", path, err)
	}
	var a requirementAnswer
	if err := json.Unmarshal(body, &a); err != nil {
		return errored("The requirement's check did not answer as expected."),
			fmt.Errorf("check: read %s: %w", path, err)
	}
	r := Result{Said: a.Said, Observed: a.Outcome, Digest: digest(a.Outcome)}
	switch a.Outcome {
	case "done":
		r.Outcome = OutcomePassed
	case "missing":
		r.Outcome = OutcomeFailed
	case "unchecked":
		r.Outcome = OutcomeUnknown
	case "unread":
		// A READ THAT DID NOT HAPPEN is no reading: an error, in the route's words.
		r.Outcome, r.Digest = OutcomeError, ""
		return r, fmt.Errorf("%w: %s", ErrUnread, path)
	default:
		return errored("The requirement's check answered an outcome this engine does not know."),
			fmt.Errorf("check: read %s: outcome %q", path, a.Outcome)
	}
	return r, nil
}

func probe(ctx context.Context, s Spec, env Env) (Result, error) {
	prober := env.Probers[s.Integration]
	if prober == nil {
		return errored("No reader for " + s.Integration + " was handed to the check."),
			fmt.Errorf("%w: no prober for %s", ErrNotBound, s.Integration)
	}
	obs, err := prober.Run(ctx, s.Probe, s.Target)
	if err != nil {
		return errored("The " + s.Integration + " read failed."),
			fmt.Errorf("check: probe %s.%s: %w", s.Integration, s.Probe, err)
	}
	field := s.Field
	if field == "" {
		p, ok := env.Probes.Lookup(s.Integration, s.Probe)
		if !ok {
			return errored(s.Integration + " declares no probe " + s.Probe + "."),
				fmt.Errorf("%w: %s declares no probe %q", ErrNotBound, s.Integration, s.Probe)
		}
		field = p.Fields[0]
	}
	value, present := obs.Values[field]
	named := s
	named.Field = field
	r := decide(s.Cond, readingOf(named, env, s.Integration+" "+field, present, value))
	switch {
	case obs.Pending && r.Outcome != OutcomePassed:
		// NOT SETTLED YET: what the condition wants may still come.
		r.Outcome, r.Said = OutcomePending, obs.Said
	case obs.Said != "":
		r.Said = obs.Said + " " + r.Said
	}
	return r, nil
}

// decide applies c to one reading.
func decide(c Condition, rd reading) Result {
	observed, typed := typedOf(rd)
	r := Result{Observed: observed, Digest: digestOf(rd)}
	// THE ENGINE'S OWN WORDS, unless the caller handed some: the compared
	// value quoted, the read one bare, as a watch has always said them.
	shown := observed
	if rd.word != nil {
		shown = rd.word(observed)
	} else {
		rd.word = strconv.Quote
	}
	if !typed {
		shown = "words, which a check does not show"
	}
	if !rd.present {
		shown = "absent"
	}
	pass := func(ok bool, yes, no string) Result {
		if ok {
			r.Outcome, r.Said = OutcomePassed, yes
		} else {
			r.Outcome, r.Said = OutcomeFailed, no
		}
		return r
	}
	switch c.Op {
	case OpExists:
		return pass(rd.present && rd.value != nil, rd.label+" is set.", rd.label+" is not set.")
	case OpAbsent:
		return pass(!rd.present || rd.value == nil, rd.label+" is not set.", rd.label+" is set.")
	case OpEquals, OpNotEquals:
		s, ok := scalar(rd)
		equal := ok && s == c.Value
		if c.Op == OpNotEquals {
			return pass(rd.present && !equal, rd.label+" is not "+rd.word(c.Value)+".",
				rd.label+" is "+rd.word(c.Value)+".")
		}
		return pass(equal, rd.label+" is "+rd.word(c.Value)+".",
			rd.label+" is "+shown+", not "+rd.word(c.Value)+".")
	case OpContains:
		return pass(contains(rd, c.Value), rd.label+" contains "+rd.word(c.Value)+".",
			rd.label+" does not contain "+rd.word(c.Value)+".")
	case OpAtLeast, OpAtMost:
		want, _ := number(c.Value)
		s, _ := scalar(rd)
		got, ok := number(s)
		if !ok {
			r.Outcome, r.Said = OutcomeFailed, rd.label+" is "+shown+", not a number."
			return r
		}
		if c.Op == OpAtLeast {
			return pass(got >= want, rd.label+" is "+s+", at least "+c.Value+".",
				rd.label+" is "+s+", less than "+c.Value+".")
		}
		return pass(got <= want, rd.label+" is "+s+", at most "+c.Value+".",
			rd.label+" is "+s+", more than "+c.Value+".")
	case OpChanged:
		r.Outcome, r.Said = OutcomeUnknown, rd.label+" is "+shown+"."
		return r
	}
	r.Outcome, r.Said = OutcomeError, "The condition's operator is not one this engine knows."
	return r
}

// changed decides a changed condition against baseline.
func changed(r Result, baseline *Result) Result {
	if r.Outcome == OutcomeError {
		return r
	}
	switch {
	case baseline == nil:
		r.Outcome, r.Said = OutcomeUnknown, "First reading, kept to compare with: "+r.Said
	case baseline.Digest != r.Digest:
		r.Outcome, r.Said = OutcomePassed, "Changed: "+r.Said
	default:
		r.Outcome, r.Said = OutcomeFailed, "Not changed: "+r.Said
	}
	return r
}

// scalar is rd's value as text, where it is a string, number, boolean or null.
func scalar(rd reading) (string, bool) {
	if !rd.present {
		return "", false
	}
	switch v := rd.value.(type) {
	case string:
		return v, true
	case json.Number:
		return v.String(), true
	case bool:
		return strconv.FormatBool(v), true
	case nil:
		return "null", true
	}
	return "", false
}

// typedOf is rd's value as Observed shows it: a scalar of a typed shape only.
func typedOf(rd reading) (string, bool) {
	s, ok := scalar(rd)
	if !ok {
		return "", false
	}
	if _, isString := rd.value.(string); isString && !Typed(s) {
		return "", false
	}
	return s, true
}

func contains(rd reading, literal string) bool {
	if !rd.present {
		return false
	}
	switch v := rd.value.(type) {
	case string:
		return strings.Contains(v, literal)
	case []any:
		return slices.ContainsFunc(v, func(e any) bool {
			s, ok := scalar(reading{present: true, value: e})
			return ok && s == literal
		})
	}
	return false
}

func number(s string) (float64, bool) {
	f, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
	return f, err == nil
}

func digestOf(rd reading) string {
	if !rd.present {
		return digest("\x00absent")
	}
	b, _ := json.Marshal(rd.value)
	return digest(string(b))
}

func digest(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:8])
}

// errored is the result of a check that could not be made.
func errored(said string) Result { return Result{Outcome: OutcomeError, Said: said} }

// pointer resolves an RFC 6901 pointer in doc.
func pointer(doc any, p string) (any, bool) {
	if p == "" {
		return doc, true
	}
	cur := doc
	for _, token := range strings.Split(p[1:], "/") {
		token = strings.ReplaceAll(strings.ReplaceAll(token, "~1", "/"), "~0", "~")
		switch v := cur.(type) {
		case map[string]any:
			next, ok := v[token]
			if !ok {
				return nil, false
			}
			cur = next
		case []any:
			i, err := strconv.Atoi(token)
			if err != nil || i < 0 || i >= len(v) || strconv.Itoa(i) != token {
				return nil, false
			}
			cur = v[i]
		default:
			return nil, false
		}
	}
	return cur, true
}

// fillRoute is route's path with its wildcards filled, each value escaped.
func fillRoute(route string, values map[string]string) (string, error) {
	_, template, ok := strings.Cut(route, " ")
	if !ok {
		return "", fmt.Errorf("%w: route %q has no method", ErrInvalid, route)
	}
	segs := strings.Split(template, "/")
	for i, seg := range segs {
		if !strings.HasPrefix(seg, "{") || !strings.HasSuffix(seg, "}") {
			continue
		}
		name := strings.Trim(seg, "{}")
		rest := strings.HasSuffix(name, "...")
		name = strings.TrimSuffix(name, "...")
		value := values[name]
		if value == "" {
			return "", fmt.Errorf("%w: %s needs {%s}", ErrInvalid, route, name)
		}
		parts := []string{value}
		if rest {
			parts = strings.Split(value, "/")
		}
		for j, part := range parts {
			if part == "" || part == "." || part == ".." {
				return "", fmt.Errorf("%w: {%s} holds %q, which names no resource", ErrInvalid, name, part)
			}
			parts[j] = url.PathEscape(part)
		}
		segs[i] = strings.Join(parts, "/")
	}
	return strings.Join(segs, "/"), nil
}
