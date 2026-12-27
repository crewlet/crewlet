package catalog

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/crewlet/crewlet/internal/assistant/cards"
	"github.com/crewlet/crewlet/internal/assistant/exec"
	"github.com/crewlet/crewlet/internal/assistant/wire"
	"github.com/crewlet/crewlet/internal/integration"
	"github.com/crewlet/crewlet/internal/provenance"
	"github.com/crewlet/crewlet/internal/redact"
	"github.com/crewlet/crewlet/internal/seataccess"
)

// Result is one read's answer shaped twice: the cards the person sees and the
// text the model reads.
type Result struct {
	// Cards are what the person is shown, built from the route's own JSON.
	Cards []wire.Card
	// Model is what the model is handed: a compact summary of the cards, or
	// a fact the engine states about the call (a refusal, a read too large
	// to show, a body-less answer), fenced where the tool reads text
	// somebody wrote and defused where it does not ([modelText]), at most
	// [cards.ModelBytes] with the fence. EVERY PRODUCER GOES THROUGH THE ONE
	// PIPELINE: [fitModel], [fitAnswer], [emptyModel] or [modelFact], each
	// ending in [modelText] and the bound (TestEveryModelTextGoesThroughThePipeline).
	Model string
	// Refusal is the route's refusal, when the answer was one.
	Refusal *wire.Refusal
	// Trust is the label the model's text was fenced under: the tool's,
	// or what its TrustOf made of this answer. A refusal carries none.
	Trust provenance.Trust
	// Source is the surface the answer's text came from: what its TrustOf
	// found, else the tool's own Source. A turn tainted by this answer names
	// it on the proposals it makes after (D25).
	Source provenance.Source
	// Empty is an answer that held nothing: no card is drawn, and the
	// model is told what was asked and that nothing matched.
	Empty bool
	// Whole is the file that Model names with all of the answer in it, "" for none
	// ([cards.Options.Whole]).
	Whole string
}

// Failed reports a read the route refused or could not answer.
func (r Result) Failed() bool { return r.Refusal != nil }

// trusted is what t's TrustOf makes of a call and its answer: the trust, and
// the surface its outside text came from, the tool's own where it names none.
func (t Tool) trusted(args Args, answer any) (provenance.Trust, provenance.Source) {
	got := t.TrustOf(args, answer)
	if got.Source == "" {
		return got.Trust, t.Source
	}
	return got.Trust, got.Source
}

// unread is [Tool.trusted] of a call whose answer holds nothing to judge it by, so that a
// read of a route outside the company still marks the turn: a cut read of the event log is
// a read of it, and so is one that answers in no JSON.
func (t Tool) unread(args Args) (provenance.Trust, provenance.Source) {
	if t.TrustOf == nil {
		return t.Trust, t.Source
	}
	return t.trusted(args, nil)
}

// Shape is a read's answer as the person and the model receive it, in order:
//
//  1. A refusal is an error card in the engine's words; the model reads it.
//  2. One past what a step reads is never carded as whole: the person gets an oversize
//     card, the model none of it ([oversize], ADR-0061) or a file's name ([pastAStep]).
//  3. Every string passes redact.Secrets before a card, the log or the model.
//  4. The card is built by the tool's spec; AN EMPTY ANSWER DRAWS NO CARD
//     (cards.Built.Empty, [cards.EmptySummary]). The title carries the call's
//     scope ([Tool.Scope]), so reads differing in arguments differ.
//  5. The model's summary is the card's, fenced under the turn's boundary when
//     the tool reads text others wrote (ADR-0040), else with fence markers
//     defused, so no answer can open or close a fence.
func Shape(t Tool, args Args, resp exec.Response, b provenance.Boundary, now time.Time,
	o cards.Options) (Result, error) {
	if !cards.Permitted(resp.Status) {
		refusal := exec.RefusalOf(resp)
		refusal.Message = redact.Secrets(refusal.Message)
		refusal.Hint = redact.Secrets(refusal.Hint)
		refusal.Detail = redact.Secrets(refusal.Detail)
		refusal.Integration = integrationNamed(args)
		// THE MODEL READS THE ROUTE'S WHOLE ACCOUNT, the person the engine's
		// sentence for its kind (cards.PersonRefusal).
		// Each of the route's sentences is held to [refusalTextBytes], so
		// the refusal is told whole within the bound however long a detail
		// the route wrote.
		model, err := modelFact(t, t.Trust, b, map[string]any{"refused": map[string]any{
			"code": refusal.Code, "message": clipText(refusal.ForModel(), refusalTextBytes),
			"hint": clipText(refusal.Hint, refusalTextBytes), "grants": refusal.Grants,
		}})
		if err != nil {
			return Result{}, err
		}
		// A REFUSAL OF WHAT THE CALL ITSELF NAMED DRAWS NO CARD: its step says
		// it, and the model, holding the detail, corrects the call or says so.
		shown := cards.AskedRefusal(refusal, resp.Status)
		var drawn []wire.Card
		if !shown.OwnCall {
			drawn = []wire.Card{cards.Error(shown, t.Phrase, cards.Retryable(resp.Status))}
		}
		return Result{Cards: drawn, Model: model, Refusal: &refusal}, nil
	}
	if resp.Truncated {
		// A cut answer is as long as the bound that cut it.
		return oversize(t, args, b, o, max(exec.MaxResponseBytes, len(resp.Body)))
	}
	if t.Infer {
		return shapeAnswer(t, args, resp, b, now, o)
	}
	spec, ok := t.CardFor(args)
	if !ok {
		return Result{}, fmt.Errorf("catalog: %s cards no answer of its kind", t.Name)
	}
	body, err := redacted(resp.Body)
	if err != nil {
		return Result{}, err
	}
	trust, source := t.Trust, t.Source
	if t.TrustOf != nil {
		answer, decodeErr := cards.Decode(body)
		if decodeErr != nil {
			return Result{}, fmt.Errorf("catalog: read %s's answer: %w", t.Name, decodeErr)
		}
		trust, source = t.trusted(args, answer)
	}
	if len(resp.Body) > exec.MaxResponseBytes {
		return pastAStep(t, args, string(body), trust, source, b, o)
	}
	built, err := cards.BuildWith(scoped(spec, t.ScopeOf(args, o)), body, now, o)
	if err != nil {
		return Result{}, fmt.Errorf("catalog: card %s's answer: %w", t.Name, err)
	}
	if built.Empty {
		model, emptyErr := emptyModel(t, trust, args, built.Note, b)
		if emptyErr != nil {
			return Result{}, emptyErr
		}
		return Result{Model: model, Trust: trust, Source: source, Empty: true}, nil
	}
	whole := ""
	if len(body) > cards.ModelBytes-fenceBytes {
		whole = asFile(body, o)
	}
	model, err := fitModel(t, trust, built, b, whole)
	if err != nil {
		return Result{}, err
	}
	return Result{Cards: []wire.Card{built.Card}, Model: model, Trust: trust, Source: source, Whole: whole}, nil
}

// asFile hands the redacted answer over as a file, where something takes one, and says
// where it lies: BY LINES, since a shell's tools and a harness's own read a file by them,
// and the API answers in one.
func asFile(answer []byte, o cards.Options) (at string) {
	if o.Whole == nil {
		return ""
	}
	var lines bytes.Buffer
	if json.Indent(&lines, answer, "", " ") != nil {
		return o.Whole("txt", answer)
	}
	lines.WriteByte('\n')
	return o.Whole("json", lines.Bytes())
}

// scoped is spec with its table's title carrying scope, the one spelling a
// step's label shares ([withScope]). An entity names its own record.
func scoped(spec cards.Spec, scope string) cards.Spec {
	if spec.Table == nil || scope == "" {
		return spec
	}
	table := *spec.Table
	table.Title = withScope(table.Title, scope)
	spec.Table = &table
	return spec
}

// modelText is a summary as the model reads it: fenced whole, with the envelope that
// labels it, for a tool that reads somebody's text; defused for one that does not. whole
// is the file with all of the answer ([asFile]), "" for none: named outside the fence.
//
// ONE FENCE PER RESULT, labelled with the tool's Source and Trust. A route's answer is
// the company's own rows, written by its people and its agents, and does not name each
// field's writer the way a builtin read does; so the label is the least it can vouch for
// that is still true of every writer, and a model told it is a colleague's weighs a
// request in it as one.
//
// THE MODEL CUT INCLUDES THE FENCE: the summary is built to [cards.ModelBytes] less
// [fenceBytes], so what the model is handed never passes the bound.
func modelText(t Tool, trust provenance.Trust, b provenance.Boundary, summary []byte, whole string) (string, error) {
	if whole != "" {
		whole = "The whole answer is in your box, in the file " + whole + "."
	}
	if !t.Fence {
		text := provenance.Neutralise(b, string(summary))
		if whole != "" {
			text += "\n" + whole
		}
		return text, nil
	}
	fenced := map[string]any{
		"provenance": provenance.NewEnvelope(trust, nil),
		"answer":     provenance.Fence(b, t.Source, trust, nil, string(summary)),
	}
	if whole != "" {
		fenced["whole"] = whole
	}
	out, err := json.Marshal(fenced)
	if err != nil {
		return "", fmt.Errorf("catalog: encode a fenced result: %w", err)
	}
	return string(out), nil
}

// shapeAnswer is a generic read's answer ([Tool.Infer]): the card drawn from
// the answer's own shape where a table can show it, and for the model the
// answer itself rather than a card's summary, because a generic read is how
// the model reaches what no card was designed for, nested fields included.
// The same steps every read takes, in the same order: every string through
// redact.Secrets, the whole fenced under the turn's boundary with the tool's
// Source and the call's trust, and cut, fence included, to [cards.ModelBytes].
// An answer that is not JSON (an export, a file's bytes) is its text, redacted
// and fenced the same way, with no card. An answer with no body is its status
// and the headers that describe the resource. A call naming select reads only
// the fields it names ([Select]), which are then what one step reads: past its
// bound they are what a whole answer is there ([pastAStep]).
func shapeAnswer(t Tool, args Args, resp exec.Response, b provenance.Boundary,
	now time.Time, o cards.Options) (Result, error) {

	trust, source := t.unread(args)
	if len(bytes.TrimSpace(resp.Body)) == 0 {
		described := map[string]any{"status": resp.Status}
		headers := map[string]string{}
		for _, h := range describingHeaders {
			if v := resp.Header.Get(h); v != "" {
				headers[h] = redact.Secrets(v)
			}
		}
		if len(headers) > 0 {
			described["headers"] = headers
		}
		model, err := modelFact(t, trust, b, described)
		if err != nil {
			return Result{}, err
		}
		return Result{Model: model, Trust: trust, Source: source, Empty: true}, nil
	}
	body, err := redacted(resp.Body)
	past := len(resp.Body) > exec.MaxResponseBytes
	if err != nil {
		text := redact.Secrets(string(bytes.ToValidUTF8(resp.Body, nil)))
		if past {
			return pastAStep(t, args, text, trust, source, b, o)
		}
		model, whole, fitErr := fitAnswer(t, trust, b, text, o)
		return Result{Model: model, Trust: trust, Source: source, Whole: whole}, fitErr
	}
	doc, err := cards.Decode(body)
	if err != nil {
		return Result{}, fmt.Errorf("catalog: read %s's answer: %w", t.Name, err)
	}
	// TRUST IS READ OFF THE WHOLE ANSWER, before any selection, so a field
	// a call leaves out cannot lift what the answer is fenced as.
	if t.TrustOf != nil {
		trust, source = t.trusted(args, doc)
	}
	paths, err := Selection(args)
	if err != nil {
		return Result{}, err
	}
	answer := string(body)
	if len(paths) > 0 {
		picked, found := Select(doc, paths)
		if !found {
			model, factErr := modelFact(t, trust, b, map[string]any{
				"selected_nothing": "no field the select paths name is in this answer",
				"fields":           topFields(doc),
			})
			return Result{Model: model, Trust: trust, Source: source, Empty: true}, factErr
		}
		encoded, encodeErr := json.Marshal(picked)
		if encodeErr != nil {
			return Result{}, fmt.Errorf("catalog: encode %s's selection: %w", t.Name, encodeErr)
		}
		answer, doc, past = string(encoded), picked, len(encoded) > exec.MaxResponseBytes
	}
	if past {
		return pastAStep(t, args, answer, trust, source, b, o)
	}
	model, whole, err := fitAnswer(t, trust, b, answer, o)
	if err != nil {
		return Result{}, err
	}
	out := Result{Model: model, Trust: trust, Source: source, Whole: whole}
	title := callTitle(args)
	if t.Title != nil {
		title = t.Title(args)
	}
	if spec, rows, ok := cards.Infer(doc, title, readRecord(args.String("route"))); ok {
		encoded, err := json.Marshal(rows)
		if err != nil {
			return Result{}, fmt.Errorf("catalog: encode %s's rows: %w", t.Name, err)
		}
		built, err := cards.Build(spec, encoded, now)
		if err != nil {
			return Result{}, fmt.Errorf("catalog: card %s's answer: %w", t.Name, err)
		}
		// AN ANSWER THAT HOLDS NOTHING DRAWS NO CARD, the rule every read
		// takes (step 4 of [Shape]), and its step says so.
		if built.Empty {
			out.Empty = true
		} else {
			out.Cards = []wire.Card{built.Card}
		}
	}
	return out, nil
}

// describingHeaders are the headers a body-less answer is described by.
var describingHeaders = []string{"Content-Type", "Content-Length", "ETag", "Last-Modified"}

// fitAnswer is an answer's text as the model reads it, fenced, within
// [cards.ModelBytes] fence included: cut on a character, saying it was cut and
// how to ask for less, or the file that holds it whole ([asFile]).
func fitAnswer(t Tool, trust provenance.Trust, b provenance.Boundary, answer string,
	o cards.Options) (model, whole string, err error) {

	cutNote, cut := " [cut here: the answer goes on; narrow it with the route's own "+
		"filters or paging]", false
	budget := cards.ModelBytes - fenceBytes
	for budget > len(cutNote) {
		text := answer
		if len(text) > budget {
			if !cut {
				cut, whole = true, asFile([]byte(answer), o)
			}
			if whole != "" {
				cutNote = " [cut here: the answer goes on]"
			}
			text = strings.ToValidUTF8(text[:budget-len(cutNote)], "") + cutNote
		}
		if model, err = modelText(t, trust, b, []byte(text), whole); err != nil {
			return "", "", err
		}
		over := len(model) - cards.ModelBytes
		if over <= 0 {
			return model, whole, nil
		}
		budget -= over + over/4 + 64
	}
	return "", "", fmt.Errorf("catalog: %s's answer does not fit the %d bytes a model is handed",
		t.Name, cards.ModelBytes)
}

// narrowingQuery are the query parameters that narrow a read to less of what
// it reads: a search's words, a filter that keeps only matching rows, a
// window's bounds. THE ONE LIST, explicit rather than everything but a few:
// a parameter that widens (`show_closed`, `archived`, `removed`, `snoozed`,
// `history`, `previous`, `include_*`), pages (`limit`, `cursor`, `before_*`),
// orders, groups or picks a view is left out, and so is any parameter the
// list does not name. A generic read is offered the ones the API reference
// documents for its route (TestEveryNarrowingArgumentNarrows).
var narrowingQuery = map[string]bool{
	"q": true, "seat": true, "actor": true, "agent": true, "type": true, "source": true,
	"category": true, "trace_id": true, "channel_id": true, "turn_id": true,
	"work_key": true, "work_item": true, "failed": true, "feed_only": true, "since": true,
	"until": true, "days": true, "model": true, "status": true, "status_group": true,
	"assignee": true, "reporter": true, "watcher": true, "collaborator": true, "tag": true,
	"priority": true, "project": true, "container": true, "unit": true, "kind": true,
	"kinds": true, "task": true, "unread": true, "primary_only": true, "folder": true,
	"label": true, "title": true, "asked_of": true, "asked_by": true, "has_open_asks": true,
	"collection": true, "field": true, "due": true, "author": true,
	"lane": true, "vendor": true, "confidence": true, "health": true,
	// THE IDENTITY TRAIL's: whom its entries are about, and one kind of entry.
	"person": true, "event": true,
}

// narrowWords are the arguments a person reads by other words than their
// name.
var narrowWords = map[string]string{"q": "the search words", "handle": "the seat"}

// narrowing is what would narrow a generic read ([Tool.Infer]), in the words a
// person reads them in: the query parameters the API reference documents for
// the route it read that [narrowingQuery] holds, sorted. Every name is the
// engine's own (the reference's), never the answer's.
func narrowing(t Tool, route string) []string {
	var names []string
	if t.Infer {
		for _, name := range slices.Sorted(slices.Values(queryParams(route))) {
			if narrowingQuery[name] {
				names = append(names, name)
			}
		}
	}
	out := make([]string, 0, len(names))
	for _, name := range names {
		if words, ok := narrowWords[name]; ok {
			out = append(out, words)
			continue
		}
		out = append(out, strings.ReplaceAll(name, "_", " "))
	}
	return out
}

// cutNote is what the model is told of a read past what one step reads.
const cutNote = "None of this answer reached you or the person: it is larger than one " +
	"step reads, so do not answer as though you read it. Read it again narrowed: with " +
	"narrow_by, a smaller page, select naming only the fields you need, or the route's " +
	"own filters, paging or a flag that leaves out the large field its documentation " +
	"names. Or tell the person it is too large to show here, and that its screen shows " +
	"all of it."

// pastAStep is an answer longer than what one step reads ([exec.MaxResponseBytes]), which
// is asked for where a file may take it: the model has its beginning and where all of it
// lies, and the person what a read too large to show is. Where no file took it the model
// is told nothing of it ([oversize]): it would answer from the beginning as though that
// were all.
func pastAStep(t Tool, args Args, answer string, trust provenance.Trust, source provenance.Source,
	b provenance.Boundary, o cards.Options) (Result, error) {

	model, whole, err := fitAnswer(t, trust, b, answer, o)
	if err != nil {
		return Result{}, err
	}
	if whole == "" {
		return oversize(t, args, b, o, exec.MaxResponseBytes)
	}
	card, _ := oversizeCard(t, args, o)
	return Result{Cards: []wire.Card{card}, Model: model, Trust: trust, Source: source, Whole: whole}, nil
}

// oversize is the result of a read whose answer was past what it reads, limit: the
// oversize card for the person, and for the model what the read was, that none of it
// was read and what narrows it.
//
// THE MODEL IS TOLD ONLY WHAT THE ENGINE KNOWS: the tool's name, the route
// pattern it read (the catalogue's own, matched from the request the tool
// built), the bound and the arguments the tool documents as narrowing it.
// Never the cut answer's bytes, keys or values: a payload's field names are
// written by whoever wrote the payload, and a cut read is otherwise unfenced
// text nobody vouched for. The fact goes through [modelFact], fenced or
// defused as every result of the tool is, held to the same bound and labelled
// with the trust the call earns.
func oversize(t Tool, args Args, b provenance.Boundary, o cards.Options, limit int) (Result, error) {
	card, narrow := oversizeCard(t, args, o)
	cut := map[string]any{"tool": t.Name, "shown": false, "limit_bytes": limit,
		"narrow_by": narrow, "note": cutNote}
	if route := readRoute(t, args); route != "" {
		cut["route"] = route
	}
	trust, source := t.unread(args)
	model, err := modelFact(t, trust, b, map[string]any{"cut": cut})
	if err != nil {
		return Result{}, err
	}
	return Result{Cards: []wire.Card{card}, Model: model, Trust: trust, Source: source}, nil
}

// oversizeCard is a read too large to show as the person sees it, and what would narrow it.
func oversizeCard(t Tool, args Args, o cards.Options) (card wire.Card, narrow []string) {
	title := t.StepLabel(args, o)
	var open *wire.Link
	if spec, ok := t.CardFor(args); ok {
		switch {
		case spec.Table != nil:
			title = withScope(spec.Table.Title, t.ScopeOf(args, o))
			open = cards.OpenFor(spec.Table.Open, args)
		case spec.Entity != nil:
			open = cards.OpenFor(spec.Entity.Open, args)
		}
	}
	narrow = narrowing(t, readRoute(t, args))
	return cards.Oversize(title, open, narrow), narrow
}

// readRoute is the route pattern a read's call was sent to, as the engine
// knows it: a dedicated tool's Routes entry the request matched, or the route
// a generic read named, which its request was only built for because the
// route table holds it. Empty where neither is known.
func readRoute(t Tool, args Args) string {
	req, err := t.Request(args)
	if err != nil {
		return ""
	}
	if t.Infer {
		// THE TABLE'S PATTERN, never free text: Request built the call only
		// because the route table holds this key.
		return strings.TrimSpace(args.String("route"))
	}
	route, _ := t.RouteOf(req)
	return route
}

// refusalTextBytes is the most of each of a refusal's sentences the model is
// told: a route's refusal is a sentence or two, and one that runs on is cut
// so the refusal still fits the bound whole.
const refusalTextBytes = 2 << 10

// clipText is s cut to at most n bytes on a character, saying it was cut.
func clipText(s string, n int) string {
	const cut = " [cut]"
	if len(s) <= n {
		return s
	}
	return strings.ToValidUTF8(s[:n-len(cut)], "") + cut
}

// modelFact is a fact the engine states about a call (a refusal, a read too
// large to show, a body-less answer) as the model reads it: encoded, then
// through [modelText] as every summary of the tool is, held to
// [cards.ModelBytes]. A fact is small by construction, so one past the bound
// is the engine's defect and fails the step rather than reaching the model
// cut.
func modelFact(t Tool, trust provenance.Trust, b provenance.Boundary, fact any) (string, error) {
	encoded, err := json.Marshal(fact)
	if err != nil {
		return "", fmt.Errorf("catalog: encode %s's result: %w", t.Name, err)
	}
	model, err := modelText(t, trust, b, encoded, "")
	if err != nil {
		return "", err
	}
	if len(model) > cards.ModelBytes {
		return "", fmt.Errorf("catalog: %s's result does not fit the %d bytes a model is handed",
			t.Name, cards.ModelBytes)
	}
	return model, nil
}

// fenceBytes is a first guess at what the fence and its envelope add to a
// summary: two marker lines, the envelope's note, and the escaping a JSON
// string adds to a summary of JSON. [fitModel] measures rather than trusts it.
const fenceBytes = 2 << 10

// fitModel is the card's summary as the model reads it, at most
// [cards.ModelBytes] with the fence included: the summary is built to the
// bound less the fence's guess, and built again smaller by what the result
// went past it, whole rows still, until it fits.
func fitModel(t Tool, trust provenance.Trust, built cards.Built, b provenance.Boundary, whole string) (string, error) {
	budget := cards.ModelBytes - fenceBytes
	for budget > 0 {
		summary, err := cards.SummaryOf(built, budget)
		if err != nil {
			return "", fmt.Errorf("catalog: summarise %s's answer: %w", t.Name, err)
		}
		model, err := modelText(t, trust, b, summary, whole)
		if err != nil {
			return "", err
		}
		over := len(model) - cards.ModelBytes
		if over <= 0 {
			return model, nil
		}
		budget -= over + over/4 + 64
	}
	return "", fmt.Errorf("catalog: %s's answer does not fit the %d bytes a model is handed",
		t.Name, cards.ModelBytes)
}

// emptyModel is an empty answer as the model reads it: [cards.EmptySummary] of
// the call's arguments (each string through redact.Secrets, as an answer's
// are) and the answer's note, fenced or defused as any summary of the tool
// is, within [cards.ModelBytes].
func emptyModel(t Tool, trust provenance.Trust, args Args, note string,
	b provenance.Boundary) (string, error) {

	var asked map[string]any
	if len(args) > 0 {
		encoded, err := json.Marshal(map[string]any(args))
		if err != nil {
			return "", fmt.Errorf("catalog: encode %s's arguments: %w", t.Name, err)
		}
		if encoded, err = redacted(encoded); err != nil {
			return "", err
		}
		if err = json.Unmarshal(encoded, &asked); err != nil {
			return "", fmt.Errorf("catalog: read %s's arguments back: %w", t.Name, err)
		}
	}
	summary, err := cards.EmptySummary(t.Phrase, asked, note, cards.ModelBytes-fenceBytes)
	if err != nil {
		return "", fmt.Errorf("catalog: summarise %s's empty answer: %w", t.Name, err)
	}
	model, err := modelText(t, trust, b, summary, "")
	if err != nil {
		return "", err
	}
	if len(model) > cards.ModelBytes {
		return "", fmt.Errorf("catalog: %s's empty answer does not fit the %d bytes a "+
			"model is handed", t.Name, cards.ModelBytes)
	}
	return model, nil
}

// redacted is body with redact.Secrets applied to every string it holds, keys
// and values alike, re-encoded. Redacting the encoded text instead could
// split a marker across a JSON escape, and a credential is a value wherever it
// sits.
func redacted(body []byte) ([]byte, error) {
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	var doc any
	if err := dec.Decode(&doc); err != nil {
		return nil, fmt.Errorf("%w: %w", cards.ErrNotJSON, err)
	}
	out, err := json.Marshal(scrub(doc))
	if err != nil {
		return nil, fmt.Errorf("catalog: re-encode a redacted answer: %w", err)
	}
	return out, nil
}

func scrub(v any) any {
	switch t := v.(type) {
	case string:
		return redact.Secrets(t)
	case []any:
		for i := range t {
			t[i] = scrub(t[i])
		}
		return t
	case map[string]any:
		out := make(map[string]any, len(t))
		for k, val := range t {
			out[redact.Secrets(k)] = scrub(val)
		}
		return out
	}
	return v
}

// integrationNamed is the integration a call's path names by its kind, by its
// own name, or "" where it names none with agents' access.
func integrationNamed(args Args) string {
	path, _ := pathValues(args["path"])
	kind := integration.Kind(strings.TrimSpace(path["kind"]))
	if !slices.Contains(seataccess.Kinds(), kind) || seataccess.KindName(kind) == string(kind) {
		return ""
	}
	return seataccess.KindName(kind)
}
