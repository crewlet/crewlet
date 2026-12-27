package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/crewlet/crewlet/internal/assistant/cards"
	"github.com/crewlet/crewlet/internal/assistant/catalog"
	"github.com/crewlet/crewlet/internal/assistant/exec"
	"github.com/crewlet/crewlet/internal/assistant/plan"
	"github.com/crewlet/crewlet/internal/assistant/wire"
	"github.com/crewlet/crewlet/internal/check"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/integration"
	"github.com/crewlet/crewlet/internal/redact"
	"github.com/crewlet/crewlet/internal/seataccess"
	"github.com/crewlet/crewlet/internal/textcut"
)

// CheckReads are what a plan's checks read with as the person, built by the
// engine as a watch's are (internal/check/reads): the bounds, their probes
// asked of each prober where held, and the probers. nil binds nothing.
type CheckReads func(ctx context.Context, held bool) (check.Bounds, map[string]check.Prober, error)

// routeReader reads an engine route as the person, through the turn's or the
// plan route's grant.
type routeReader struct {
	dispatcher exec.Dispatcher
	read       exec.Grant
}

// Get implements [check.RouteReader].
func (r routeReader) Get(ctx context.Context, path string) ([]byte, error) {
	resp, err := r.dispatcher.Do(ctx, r.read, exec.Request{Method: http.MethodGet, Path: path})
	switch {
	case err != nil:
		return nil, err
	case !cards.Permitted(resp.Status):
		return nil, fmt.Errorf("the route answered %d", resp.Status)
	}
	return resp.Body, nil
}

// specOf decodes a plan step's check, every field one its kind takes.
func specOf(raw map[string]any) (check.Spec, error) {
	b, err := json.Marshal(raw)
	if err != nil {
		return check.Spec{}, err
	}
	var s check.Spec
	dec := json.NewDecoder(strings.NewReader(string(b)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&s); err != nil {
		return check.Spec{}, fmt.Errorf("%w: %w", check.ErrInvalid, err)
	}
	return s, nil
}

// canonical is s as a step stores it.
func canonical(s check.Spec) map[string]any {
	b, _ := json.Marshal(s)
	var out map[string]any
	_ = json.Unmarshal(b, &out)
	return out
}

// Check implements [plan.Binder]: a check of one of the kinds a plan runs as
// the person, held to the routes the API documents, the integration's
// requirements, the probes the company's credentials hold, its values and its
// public hosts.
func (b *binder) Check(ctx context.Context, raw map[string]any) (map[string]any, error) {
	s, err := specOf(raw)
	if err != nil {
		return nil, err
	}
	switch {
	case s.Kind == check.KindAgent:
		return nil, fmt.Errorf("an agent's check is asked on a work item; say in verify who " +
			"will confirm it")
	case s.Cond.Op == check.OpChanged:
		return nil, fmt.Errorf("a change is watched, not checked once; check what it should become")
	}
	kind := s.Integration
	if s.URL != nil && s.URL.Listing != "" {
		kind = string(integration.KindGooglePlay) // a listing's app is a Google Play value
	}
	bounds, err := b.s.t.svc.checkBounds(ctx, b.s.t.read, kind)
	if err != nil {
		return nil, err
	}
	if err := s.Validate(bounds); err != nil {
		return nil, err
	}
	return canonical(s), nil
}

// checkBounds hold a plan's check for the person reading through read: the
// documented routes, the company's hosts, and kind's requirements, probes and
// values where the person may read kind's setup.
func (s *Service) checkBounds(ctx context.Context, read exec.Grant, kind string) (check.Bounds, error) {
	b := check.Bounds{Route: s.documentedRead, Requirements: map[string][]string{},
		Values: map[string]map[string][]string{}}
	var held check.Bounds
	if s.checks != nil {
		var err error
		if held, _, err = s.checks(ctx, true); err != nil {
			return check.Bounds{}, err
		}
	}
	b.Hosts = held.Hosts
	if kind == "" {
		return b, nil
	}
	// THE PERSON'S OWN SETUP READ gates kind's probes and values, as it gates
	// the integration's pages ([catalog.PlacesRead]).
	resp, err := s.dispatcher.Do(ctx, read, catalog.SetupRead(kind))
	switch {
	case err != nil:
		return check.Bounds{}, fmt.Errorf("read %s's setup: %w", kind, err)
	case resp.Status != http.StatusOK:
		return b, nil
	}
	var setup plan.Setup
	if json.Unmarshal(resp.Body, &setup) == nil {
		for _, r := range setup.Requirements {
			b.Requirements[kind] = append(b.Requirements[kind], r.Field)
		}
	}
	for _, p := range held.Probes {
		if p.Integration == kind {
			b.Probes = append(b.Probes, p)
		}
	}
	if v := held.Values[kind]; v != nil {
		b.Values[kind] = v
	}
	return b, nil
}

// documentedRead reports whether pattern is a GET route of the API's table.
func (s *Service) documentedRead(pattern string) bool {
	t, ok := s.catalogue.(interface{ Table() *catalog.RouteTable })
	if !ok || t.Table() == nil {
		return false
	}
	r, found := t.Table().Lookup(pattern)
	return found && r.Method() == http.MethodGet
}

// runCheck makes a plan step's check once as the person reading through
// read, answered in the plan's words.
func (s *Service) runCheck(ctx context.Context, read exec.Grant, step wire.PlanStep) (wire.PlanCheck, error) {
	spec, err := specOf(step.CheckSpec)
	if err != nil {
		return wire.PlanCheck{}, err
	}
	env := check.Env{Routes: routeReader{dispatcher: s.dispatcher, read: read}, Now: s.now}
	if s.checks != nil {
		var held check.Bounds
		if held, env.Probers, err = s.checks(ctx, false); err != nil {
			return wire.PlanCheck{}, err
		}
		env.Probes, env.Hosts = held.Probes, held.Hosts
	}
	env.Words = s.planWords(env.Probes)
	result, err := check.Evaluate(ctx, spec, env, nil)
	if err != nil && result.Outcome == "" {
		return wire.PlanCheck{}, err
	}
	outcome := map[check.Outcome]wire.PlanCheckOutcome{check.OutcomePassed: wire.PlanCheckDone,
		check.OutcomeFailed: wire.PlanCheckMissing, check.OutcomePending: wire.PlanCheckPending}[result.Outcome]
	switch {
	case errors.Is(err, check.ErrUnread):
		outcome = wire.PlanCheckUnread
	case outcome == "":
		outcome = wire.PlanCheckUnchecked
	}
	return wire.PlanCheck{Outcome: outcome, Said: result.Said, At: s.now().UTC().Format(time.RFC3339)}, nil
}

// checkWordMax bounds one value or name a check's words carry: a status, a
// handle or a field reads whole, and a value the model wrote longer is cut.
const checkWordMax = 60

// planWords names a plan check's reading for the person who reads the card:
// an agent's row at an integration by the agent and the vendor, with its
// status in the Agents tab's word; any other read by what its path reaches
// and its field. Built from the check's own fields, never from a step's
// title or verify, so a plan written after outside text cannot relabel the
// check that decides it. A name the model wrote becomes words only where the
// engine knows it (a lane, an integration, a field its answer or probe
// declares), and is quoted otherwise.
type planWords struct {
	// seat is a handle's seat name, "" for none the company has.
	seat func(handle string) string
	// company is the one that runs, which its modules' names are read from;
	// nil where none does.
	company *config.Company
	// probes are the declared vendor probes, whose fields a probe's check
	// says in words.
	probes check.Probes
}

func (s *Service) planWords(probes check.Probes) planWords {
	running, _ := s.company()
	return planWords{probes: probes, company: running, seat: func(handle string) string {
		if _, o := s.company(); o != nil {
			if seat := o.SeatByHandle(handle); seat != nil {
				return seat.Name
			}
		}
		return ""
	}}
}

// Reading names what spec reads.
func (w planWords) Reading(spec check.Spec) string {
	row, onRow := rowOf(spec)
	switch {
	case onRow:
		name := w.seat(row["handle"])
		if name == "" {
			name = nameWord(row["handle"])
		}
		named := name + "'s " + w.lane(row["lane"]) + " row"
		if spec.Field == statusField {
			return named
		}
		return named + "'s " + fieldWords(spec.Field, rowFields())
	case spec.Kind == check.KindEngineRead:
		values := make(map[string]string, len(spec.Path))
		for k, v := range spec.Path {
			values[k] = nameWord(v)
		}
		return "The " + fieldWords(spec.Field, nil) + " of " + catalog.RequestTitle(spec.Route, values)
	}
	var declared map[string]bool
	if p, ok := w.probes.Lookup(spec.Integration, spec.Probe); ok {
		declared = map[string]bool{}
		for _, f := range p.Fields {
			declared[f] = true
		}
	}
	return w.integration(spec.Integration) + "'s " + fieldWords(spec.Field, declared)
}

// Value is v as the card says it: an agent's row status in the Agents tab's
// word, any other value quoted, within [checkWordMax].
func (w planWords) Value(spec check.Spec, v string) string {
	if row, onRow := rowOf(spec); onRow && spec.Field == statusField {
		if st := seataccess.LaneStatus(v); st.Valid() {
			return st.Label(w.lane(row["lane"]))
		}
	}
	return quotedWord(v)
}

// rowOf is the access route's values (kind, handle, lane) where spec reads
// an agent's row at an integration, however its route names or fills them.
func rowOf(spec check.Spec) (map[string]string, bool) {
	if spec.Kind != check.KindEngineRead || !catalog.Covers(catalog.AccessSeatRoute, spec.Route) {
		return nil, false
	}
	_, want, _ := strings.Cut(catalog.AccessSeatRoute, " ")
	_, got, _ := strings.Cut(strings.TrimSpace(spec.Route), " ")
	wants, gots := strings.Split(want, "/"), strings.Split(got, "/")
	out := map[string]string{}
	for i, w := range wants {
		name, wild := strings.CutPrefix(w, "{")
		if !wild || i >= len(gots) {
			continue
		}
		value := gots[i]
		if inner, ok := strings.CutPrefix(value, "{"); ok {
			value = spec.Path[strings.TrimSuffix(inner, "}")]
		}
		out[strings.TrimSuffix(name, "}")] = value
	}
	return out, true
}

// statusField is an agent's row's own status, as the access route answers it.
const statusField = "/status"

// lane is a lane in the lane catalog by its vendor's own name, one of a
// connection to a module by what that is called, and any other quoted.
func (w planWords) lane(lane string) string {
	if l := seataccess.Lane(lane); l.Valid() || w.connected(lane) {
		return seataccess.LaneNameIn(w.company, l)
	}
	return quotedWord(lane)
}

// integration is an integration the engine knows by its vendor's name, or its
// kind in words, a connection to a module likewise, and any other quoted.
func (w planWords) integration(kind string) string {
	if seataccess.Lane(kind).Valid() || !integration.Kind(kind).Valid() {
		return w.lane(kind)
	}
	return cards.Humanise(kind)
}

// connected reports whether name is a connection of the company's to a module.
func (w planWords) connected(name string) bool {
	if w.company == nil {
		return false
	}
	_, ok := w.company.Connected(name)
	return ok
}

// fieldWords is a JSON pointer as words where known holds every key it names
// ("/tool" is "tool"), an index left out; any other pointer its keys quoted;
// "answer" for the whole answer.
func fieldWords(pointer string, known map[string]bool) string {
	var keys []string
	for _, token := range strings.Split(strings.TrimPrefix(pointer, "/"), "/") {
		token = strings.NewReplacer("~1", "/", "~0", "~").Replace(token)
		if token != "" && strings.Trim(token, "0123456789") != "" {
			keys = append(keys, token)
		}
	}
	if len(keys) == 0 {
		return "answer"
	}
	if slices.ContainsFunc(keys, func(k string) bool { return !known[k] }) {
		return quotedWord(strings.Join(keys, " "))
	}
	words := make([]string, len(keys))
	for i, k := range keys {
		words[i] = strings.ToLower(cards.Humanise(k))
	}
	return strings.Join(words, " ")
}

// rowFields are the keys an agent's row answers with on the access route,
// read off its answer type ([seataccess.LaneView]) and the types it nests,
// so a row's check names in words only a field the engine itself answers.
var rowFields = sync.OnceValue(func() map[string]bool {
	known := map[string]bool{}
	seen := map[reflect.Type]bool{}
	var walk func(reflect.Type)
	walk = func(t reflect.Type) {
		for t.Kind() == reflect.Pointer || t.Kind() == reflect.Slice || t.Kind() == reflect.Map {
			t = t.Elem()
		}
		if t.Kind() != reflect.Struct || seen[t] {
			return
		}
		seen[t] = true
		for i := range t.NumField() {
			f := t.Field(i)
			name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
			if !f.IsExported() || name == "-" {
				continue
			}
			if name != "" {
				known[name] = true
			}
			walk(f.Type)
		}
	}
	walk(reflect.TypeFor[seataccess.LaneView]())
	return known
})

// checkWord is one value a check names, on one line, redacted and within
// [checkWordMax], holding only letters (never a modifier letter such as
// U+02EE, which draws as a quote), marks, digits, spaces and the punctuation
// of a key or an address ([wordPunctuation]): an allowlist, so no quote or
// lookalike can close the quotes the card draws around it, and no character
// that draws nothing can hide words or reorder the text.
func checkWord(v string) string {
	return clipAtWord(allowedText(v, wordPunctuation), checkWordMax)
}

// allowedText is v redacted and on one line, holding only what [checkWord]
// holds, with punct as its punctuation.
func allowedText(v, punct string) string {
	v = strings.Map(func(r rune) rune {
		switch {
		case unicode.IsSpace(r):
			return ' ' // folded to one by oneLine
		case unicode.In(r, unicode.Other_Default_Ignorable_Code_Point, unicode.Variation_Selector):
			return -1
		case unicode.In(r, unicode.Lu, unicode.Ll, unicode.Lt, unicode.Lo, unicode.M, unicode.Nd),
			strings.ContainsRune(punct, r):
			return r
		}
		return -1
	}, redact.Secrets(v))
	return oneLine(v)
}

// wordPunctuation is the punctuation a value a check names keeps: a key's, a
// path's and an address's.
const wordPunctuation = "-_./:@#+"

// quotedWord is a value the model wrote, as [checkWord] between one pair of
// quotes, cut to read whole as a request title's value.
func quotedWord(v string) string {
	return "“" + textcut.Within(checkWord(v), catalog.TitleValueBytes-len("“”")) + "”"
}

// nameWord is a handle or key the model wrote: bare where it reads as one
// ([keyLike]), else quoted, so no name reads as words of the sentence.
func nameWord(v string) string {
	if keyLike(v) {
		return v
	}
	return quotedWord(v)
}

// keyLike reports whether v reads as a key: ASCII letters and digits, `-`,
// `_` and `.`, within [checkWordMax], and nothing [redact.Secrets] would hide.
// ASCII alone, since a letter of another script may draw nothing (U+3164).
func keyLike(v string) bool {
	return v != "" && len(v) <= checkWordMax && redact.Secrets(v) == v &&
		!strings.ContainsFunc(v, func(r rune) bool {
			return (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9') &&
				!strings.ContainsRune("-_.", r)
		})
}
