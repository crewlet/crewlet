package harness

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/crewlet/crewlet/internal/providers/llm"
	"github.com/crewlet/crewlet/internal/providers/llm/harness/harnessprofile"
	"github.com/crewlet/crewlet/internal/textcut"
)

// recordReader reads one run's record as the harness writes it — its stdout, line
// by line, or a file it keeps — and tells the tool host what the record shows:
// each model request in order ([llm.ToolHost.Observe]), what each cost as soon
// as it is read ([llm.ToolHost.Spent]), and the prose as it is written
// ([llm.Request.Send]).
//
// It reads as it goes because the host gates the run while it runs: rounds count
// requests and tokens are charged as each one's usage is read, so a refusal
// stops the run at the next call. No line of the record reaches a person (it
// carries every call's arguments and tool result): only the model's prose, its
// calls, what the harness's own tools answered ([harnessprofile.AnswerPaths]), its
// ids and counts, and a failed run's failure events ([harnessprofile.MCP.FailureEvents]).
type recordReader struct {
	p    harnessprofile.Profile
	rule *harnessprofile.Requests
	host llm.ToolHost
	req  llm.Request
	// sent is what the engine handed the harness, for the estimates a record
	// with no counts is charged.
	sent string
	// now is the provider's clock, read as each event is, for when the
	// record last showed each request ([llm.Turn.Seen]).
	now func() time.Time

	// streams says the profile streams prose apart from the requests'
	// text, so the text is not streamed a second time.
	streams bool
	// perRequestUsage says the record carries each request's counts, so no
	// request is estimated while the run goes.
	perRequestUsage bool
	// reopens says the record's rules close requests, so an event that
	// reads into the request open now begins the next one while none is
	// open ([harnessprofile.Requests]).
	reopens bool

	mu       sync.Mutex
	requests []*request
	current  *request
	// offered is the tools the harness offers its model, where its record says.
	offered []string
	// lines is how many lines were read, and kinds the discriminators of
	// the events among them, for a failure that has to say what the record
	// looked like without quoting it.
	lines int
	kinds []string
	// stdout is the extraction of a stdout record, shared with the batch
	// path — nil for a file source.
	stdout *streamExtractor
	// failures are the harness's own failure events, rendered by field.
	failures []string
	// capped is a line matching the profile's cap signature.
	capped bool
	// spent is everything reported through the host so far, and pending
	// the estimates made under the lock and not yet reported.
	spent   llm.Usage
	pending []llm.Usage
}

// request is one model request as the record shows it so far.
type request struct {
	id    string
	model string
	text  []string
	calls []llm.TurnCall
	stop  llm.StopReason
	// streamed is the prose streamed for it, which an estimate of its
	// output reads when the record never gave its count.
	streamed strings.Builder

	// figures are the record's raw counts, by figure — the last value read
	// for each — and has says which were read at all. inputHoldsCache is the
	// arithmetic of the rule that read them ([harnessprofile.UsagePaths]): a
	// record's counts need not be in the arithmetic of the harness's final report
	// (a chat record may hold each request's whole prompt where its final
	// report gives the prompt less the cached part).
	figures         map[string]int
	has             map[string]bool
	inputHoldsCache bool

	// settled says the record has moved past the request — a rule closed
	// it, or a later one began — so a record whose calls show only once
	// they have run ([harnessprofile.Requests.LateCalls]) shows all of its.
	settled bool

	// reported is what the host was told this request cost.
	reported llm.Usage
	// estimated says reported holds an estimate of its input, made when the
	// request was seen because the record carries no counts per request.
	estimatedIn, estimatedOut bool

	// seen is when the record last showed the request: the instant the
	// latest event that read into it was read. It dates the request's
	// answer however late the host is told of it ([llm.Turn.Seen]).
	seen time.Time

	observed bool
	dirty    bool
}

// Figure names, as [request.figures] keys them.
const (
	figInput      = "input"
	figOutput     = "output"
	figCacheRead  = "cache_read"
	figCacheWrite = "cache_write"
	figReasoning  = "reasoning"
)

func newRecordReader(p harnessprofile.Profile, req llm.Request, sent string, now func() time.Time) *recordReader {
	r := &recordReader{p: p, rule: p.Requests, host: req.Tools, req: req, sent: sent, now: now}
	if p.EffectiveOutput() == harnessprofile.OutputJSONL {
		r.stdout = &streamExtractor{p: p}
	}
	if r.rule != nil {
		for _, e := range r.rule.Events {
			if len(e.Delta) > 0 {
				r.streams = true
			}
			if usageDeclared(e.Usage) {
				r.perRequestUsage = true
			}
			if e.Closes {
				r.reopens = true
			}
		}
	}
	return r
}

func usageDeclared(u harnessprofile.UsagePaths) bool {
	return len(u.Input)+len(u.Output)+len(u.CacheRead)+len(u.CacheWrite)+
		len(u.Reasoning) > 0
}

// observes reports whether this reader reports requests at all — the
// [llm.ServeOptions.ObservesRequests] the host is told.
func (r *recordReader) observes() bool { return r.rule != nil }

// stdoutLine is one line of the run's stdout. Every line feeds the
// extraction a finished stdout would have; it is the record too where the
// profile reads its requests there.
func (r *recordReader) stdoutLine(line string) {
	doc, ok := decodeRecordLine(line)
	if !ok {
		return
	}
	r.mu.Lock()
	if r.stdout != nil {
		r.stdout.event(doc)
	}
	r.noteLocked(doc)
	r.mu.Unlock()
	if r.rule != nil && r.rule.Source == harnessprofile.SourceStdout {
		r.event(doc)
	}
}

// fileLine is one line of a file record.
func (r *recordReader) fileLine(line string) {
	if doc, ok := decodeRecordLine(line); ok {
		r.event(doc)
	}
}

// decodeRecordLine decodes one line THROUGH json.Number, so a call's arguments
// read from the record compare equal to the same call's as the server decoded
// them — a large id rounded through a float64 would not — and survive.
func decodeRecordLine(line string) (map[string]any, bool) {
	line = strings.TrimSpace(line)
	if line == "" || line[0] != '{' {
		return nil, false
	}
	dec := json.NewDecoder(strings.NewReader(line))
	dec.UseNumber()
	var doc map[string]any
	if err := dec.Decode(&doc); err != nil {
		return nil, false
	}
	return doc, true
}

// noteLocked keeps what a failure may say about a stdout line: its
// discriminator, whether it is one of the harness's own failure reports, and
// whether it is the cap's signature.
func (r *recordReader) noteLocked(doc map[string]any) {
	r.lines++
	if kind, ok := lookup(doc, r.p.EventTypePath); ok && len(r.p.EventTypePath) > 0 {
		if s, isString := kind.(string); isString && !slices.Contains(r.kinds, s) && len(r.kinds) < maxKinds {
			r.kinds = append(r.kinds, s)
		}
	}
	if r.p.Cap != nil && len(r.p.Cap.Match) > 0 && matches(doc, r.p.Cap.Match) {
		r.capped = true
	}
	event := failureEvent(r.p, doc)
	if event == nil {
		return
	}
	if rendered := renderFields(doc, event.Fields); rendered != "" {
		r.failures = append(r.failures, rendered)
		if len(r.failures) > maxFailureEvents {
			r.failures = r.failures[1:]
		}
	}
}

// failureEvent is which of the harness's own failure events doc is, by the
// profile's conditions, and nil where it is none.
func failureEvent(p harnessprofile.Profile, doc map[string]any) *harnessprofile.FailureEvent {
	if p.MCP == nil {
		return nil
	}
	for i := range p.MCP.FailureEvents {
		if event := &p.MCP.FailureEvents[i]; matches(doc, event.Match) {
			return event
		}
	}
	return nil
}

// maxKinds bounds the discriminators a drift message lists, and
// maxFailureEvents the failure events a failed run's error carries — the LAST
// ones, which say how the run ended. Enough to read a stream's shape and a
// failure's cause by; a stream that says more is saying it the same way.
const (
	maxKinds         = 16
	maxFailureEvents = 5
)

// renderFields renders the fields of a failure event that resolve, one
// `path=value` each.
func renderFields(doc map[string]any, fields []harnessprofile.Path) string {
	var parts []string
	for _, f := range fields {
		if text := fieldText(doc, f); text != "" {
			parts = append(parts, f.String()+"="+text)
		}
	}
	return strings.Join(parts, " ")
}

// fieldText is doc's field at path on one line, JSON-encoded where it is no
// string, and "" where it does not resolve or is blank.
func fieldText(doc map[string]any, path harnessprofile.Path) string {
	v, ok := lookup(doc, path)
	if !ok || v == nil {
		return ""
	}
	text, isString := v.(string)
	if !isString {
		raw, err := json.Marshal(v)
		if err != nil {
			return ""
		}
		text = string(raw)
	}
	return strings.Join(strings.Fields(text), " ")
}

// event applies every rule of the record to one event, then tells the host
// what changed.
func (r *recordReader) event(doc map[string]any) {
	r.mu.Lock()
	at := r.now()
	var deltas []llm.Delta
	touched := map[*request]bool{}
	for _, e := range r.rule.Events {
		if !matches(doc, e.Match) {
			continue
		}
		if e.ReadsAnswers() {
			for _, answered := range r.answersLocked(doc, e) {
				touched[answered] = true
			}
			continue
		}
		req := r.requestForLocked(doc, e)
		if req != nil {
			touched[req] = true
			req.seen = at
		}
		if len(e.Tools) > 0 {
			if v, ok := lookup(doc, e.Tools); ok {
				r.offered = stringsOf(v)
			}
		}
		if req == nil {
			continue
		}
		if len(e.Model) > 0 {
			if s, ok := stringAt(doc, e.Model); ok && s != "" {
				req.model, req.dirty = s, true
			}
		}
		if len(e.Stop) > 0 {
			if s, ok := stringAt(doc, e.Stop); ok {
				if stop := r.stopOf(s); stop != "" {
					req.stop, req.dirty = stop, true
				}
			}
		}
		if len(e.Delta) > 0 {
			if s, ok := stringAt(doc, e.Delta); ok && s != "" {
				req.streamed.WriteString(s)
				deltas = append(deltas, llm.Delta{Content: s, Request: req.id})
				// Its prose, where no text rule reads one ([request.prose]).
				req.dirty = req.dirty || len(req.text) == 0
			}
		}
		deltas = append(deltas, r.readLocked(doc, e, req)...)
		r.figuresLocked(doc, e.Usage, req)
		if e.Closes {
			r.closeLocked()
		}
	}
	turns, spends := r.flushLocked(touched, false)
	r.mu.Unlock()
	r.tell(deltas, turns, spends)
}

// readLocked reads an event's prose and calls into req, by the rule's text,
// call and blocks, and returns the prose to stream.
func (r *recordReader) readLocked(doc map[string]any, e harnessprofile.RequestEvent, req *request) []llm.Delta {
	var deltas []llm.Delta
	if len(e.Text) > 0 {
		if s, ok := stringAt(doc, e.Text); ok && s != "" {
			req.text, req.dirty = append(req.text, s), true
			if !r.streams {
				deltas = append(deltas, llm.Delta{Content: s, Request: req.id})
			}
		}
	}
	if e.Call != nil {
		req.calls, req.dirty = append(req.calls, r.callOf(doc, e.Call)), true
	}
	if e.Blocks != nil {
		deltas = append(deltas, r.blocksLocked(doc, e.Blocks, req)...)
	}
	return deltas
}

// closeLocked ends the request open now: the record has moved past it.
func (r *recordReader) closeLocked() {
	if r.current != nil {
		r.current.settled = true
	}
	r.current = nil
}

// requestForLocked is the request an event belongs to: a new one where the
// rule opens one; the one of its id, opened by it if none is; else the one
// open now — or, in a record whose rules close requests, a new one where none
// is open and the rule reads into one. Nil for an event that names none while
// none is open.
func (r *recordReader) requestForLocked(doc map[string]any, e harnessprofile.RequestEvent) *request {
	id := ""
	if len(e.ID) > 0 {
		id = idAt(doc, e.ID)
	}
	if id != "" {
		for _, req := range r.requests {
			if req.id == id {
				r.current = req
				return req
			}
		}
	} else if !e.Opens && (r.current != nil || !r.reopens || !e.ReadsRequest()) {
		return r.current
	}
	req := &request{id: id, figures: map[string]int{}, has: map[string]bool{}}
	if req.id == "" {
		// A request the record names no id for is still keyed apart from
		// every other: the host keys requests by id.
		req.id = fmt.Sprintf("request-%d", len(r.requests)+1)
	}
	// A REQUEST BEGINNING SETTLES EVERY ONE BEFORE IT: the harness asked its
	// model again, so the calls those asked for have all run.
	for _, earlier := range r.requests {
		earlier.settled = true
	}
	r.requests = append(r.requests, req)
	r.current = req
	if !r.perRequestUsage {
		r.estimateInputLocked(req)
	}
	return req
}

// estimateInputLocked charges a request the record gives no counts for its
// input, as it is seen: the prompt the engine sent, and everything the
// requests before it wrote — each request re-sends the conversation so far, so
// that is a floor under what it read. Its tool results are not in it (the
// record of most such harnesses does not carry them), so it is low rather than
// high; the harness's own total, where it reports one, settles the difference.
func (r *recordReader) estimateInputLocked(req *request) {
	var prior int
	for _, earlier := range r.requests {
		if earlier == req {
			break
		}
		written := r.writtenBy(earlier)
		prior += written
		if !earlier.estimatedOut && !earlier.has[figOutput] {
			// The request before this one is over: what it wrote is
			// charged now, as its output.
			earlier.reported.Output += written
			earlier.estimatedOut = true
			r.pending = append(r.pending, llm.Usage{Output: written, Estimated: true})
		}
	}
	est := EstimateTokens(r.sent) + prior
	req.reported.Input += est
	req.estimatedIn = true
	r.pending = append(r.pending, llm.Usage{Input: est, Estimated: true})
}

// prose is the request's prose: what its text rules read — or, for a record
// that never writes a response's prose whole and only streams it in fragments
// (Muse Code's run.output.delta, the pieces of Antigravity CLI's
// agent_response), what its deltas spelled, run together as they were streamed.
// Never the two together: a record that has both writes the same prose twice.
func (q *request) prose() string {
	if len(q.text) > 0 {
		return strings.TrimSpace(strings.Join(q.text, "\n"))
	}
	return strings.TrimSpace(q.streamed.String())
}

// writtenBy is the estimate of what a request wrote: its prose, and its calls'
// names and arguments.
func (r *recordReader) writtenBy(req *request) int {
	n := EstimateTokens(req.prose())
	for _, c := range req.calls {
		raw, _ := json.Marshal(c.Arguments)
		n += EstimateTokens(c.Name) + EstimateTokens(string(raw))
	}
	return n
}

// answersLocked reads what the harness's own tools answered, each answer into the
// call it answers, and returns the requests that asked for those. It moves no
// request on: when the model answered is not when its call was answered.
func (r *recordReader) answersLocked(doc map[string]any, e harnessprofile.RequestEvent) []*request {
	if e.Answer != nil {
		return r.answerLocked(doc, e.Answer)
	}
	var out []*request
	for _, block := range blocksAt(doc, e.Blocks.Path) {
		for _, rule := range e.Blocks.Each {
			if matches(block, rule.Match) {
				out = append(out, r.answerLocked(block, rule.Answer)...)
				break
			}
		}
	}
	return out
}

// answerKept is how much of an answer of the harness's own tools is kept: what a
// model reads of one of Ask Crewlet's tools, whose turn is what holds them. The
// harness's model read all of it; what is kept is for the turn's record and for a
// run that takes the turn on.
const answerKept = 16 << 10

// answerLocked reads one answer, nothing for one to a call of the host's, which
// gave it, or to a call the record never showed.
func (r *recordReader) answerLocked(doc map[string]any, paths *harnessprofile.AnswerPaths) []*request {
	id := idAt(doc, paths.ID)
	for _, req := range slices.Backward(r.requests) {
		for i := range req.calls {
			call := &req.calls[i]
			if id == "" || call.ID != id || call.Host {
				continue
			}
			v, _ := lookup(doc, paths.Text)
			failed, _ := lookup(doc, paths.Failed)
			text := answerText(v)
			call.Answer = &llm.CallAnswer{Text: textcut.Within(text, answerKept), Bytes: len(text), Failed: failed == true}
			req.dirty = true
			return []*request{req}
		}
	}
	return nil
}

// answerText is an answer as its model read it: a string, or its content blocks'
// texts, any other block named by its kind.
func answerText(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	items, _ := v.([]any)
	parts := make([]string, 0, len(items))
	for _, item := range items {
		block, _ := item.(map[string]any)
		if text, ok := block["text"].(string); ok {
			parts = append(parts, text)
		} else if kind, ok := block["type"].(string); ok {
			parts = append(parts, "["+kind+"]")
		}
	}
	return strings.Join(parts, "\n")
}

// blocksAt is the content blocks at path in doc.
func blocksAt(doc map[string]any, path harnessprofile.Path) []map[string]any {
	v, _ := lookup(doc, path)
	items, _ := v.([]any)
	out := make([]map[string]any, 0, len(items))
	for _, item := range items {
		if block, ok := item.(map[string]any); ok {
			out = append(out, block)
		}
	}
	return out
}

// blocksLocked reads an event's content blocks into a request, and returns
// the prose to stream.
func (r *recordReader) blocksLocked(doc map[string]any, b *harnessprofile.Blocks, req *request) []llm.Delta {
	var deltas []llm.Delta
	for _, block := range blocksAt(doc, b.Path) {
		for _, rule := range b.Each {
			if !matches(block, rule.Match) {
				continue
			}
			switch {
			case len(rule.Text) > 0:
				if s, ok := stringAt(block, rule.Text); ok && s != "" {
					req.text, req.dirty = append(req.text, s), true
					if !r.streams {
						deltas = append(deltas, llm.Delta{Content: s, Request: req.id})
					}
				}
			case rule.Call != nil:
				req.calls, req.dirty = append(req.calls, r.callOf(block, rule.Call)), true
			}
			break
		}
	}
	return deltas
}

// callOf reads one call. A tool filed in the host's namespace, or named with
// the host's prefix, is the host's, reported by the host's own name; any other
// is one of the harness's own.
func (r *recordReader) callOf(doc map[string]any, paths *harnessprofile.CallPaths) llm.TurnCall {
	var call llm.TurnCall
	if len(paths.ID) > 0 {
		call.ID, _ = stringAt(doc, paths.ID)
	}
	name, _ := stringAt(doc, paths.Name)
	name = strings.TrimPrefix(name, paths.NamePrefix)
	namespace := ""
	if len(paths.Namespace) > 0 {
		namespace, _ = stringAt(doc, paths.Namespace)
	}
	switch prefix := r.rule.HostPrefix; {
	case r.rule.HostNamespace != "" && namespace == r.rule.HostNamespace:
		call.Name, call.Host = name, true
	case prefix != "" && strings.HasPrefix(name, prefix):
		call.Name, call.Host = strings.TrimPrefix(name, prefix), true
	default:
		call.Name = name
	}
	call.Arguments = map[string]any{}
	if len(paths.Args) > 0 {
		if v, ok := lookup(doc, paths.Args); ok {
			call.Arguments, call.ArgumentsError = argumentsOf(v)
		}
	}
	return call
}

// argumentsOf is a call's arguments as the record carries them: an object, or
// an object encoded as a JSON string, as some harnesses record them; null or an
// empty string is no arguments. Anything else is arguments the model wrote
// that are not an object, and the second value says so.
//
// NOT NO ARGUMENTS, which is what this once read them as: a harness may hand its
// server an object the model never wrote in their place — Claude Code records
// the array its model wrote and calls the server with its elements as an
// object — and a record read as `{}` let the host run that call. Said, the
// host answers the call as one whose arguments did not parse, as it answers
// one whose server could not read them.
func argumentsOf(v any) (map[string]any, string) {
	switch a := v.(type) {
	case nil:
		return map[string]any{}, ""
	case map[string]any:
		return a, ""
	case string:
		if trimmed := strings.TrimSpace(a); trimmed == "" || trimmed == "null" {
			return map[string]any{}, ""
		}
		if doc, ok := decodeRecordLine(a); ok {
			return doc, ""
		}
		return map[string]any{}, "they are not one JSON object"
	}
	kind := "value"
	switch v.(type) {
	case []any:
		kind = "array"
	case bool:
		kind = "boolean"
	case float64, json.Number:
		kind = "number"
	}
	return map[string]any{}, "they are a JSON " + kind + ", not an object"
}

// figuresLocked reads an event's counts into a request: the last value read
// for each figure, never a lower one — a stream reports a running count, and
// a figure that went down is a later event counting something else.
func (r *recordReader) figuresLocked(doc map[string]any, u harnessprofile.UsagePaths, req *request) {
	for _, f := range []struct {
		name  string
		paths []harnessprofile.Path
	}{
		{figInput, u.Input}, {figOutput, u.Output}, {figCacheRead, u.CacheRead},
		{figCacheWrite, u.CacheWrite}, {figReasoning, u.Reasoning},
	} {
		if n, ok := firstInt(doc, f.paths); ok {
			if !req.has[f.name] || n > req.figures[f.name] {
				req.figures[f.name] = n
			}
			req.has[f.name] = true
			req.dirty = true
			if f.name == figInput {
				// What the input count holds is said by the rule that read it.
				req.inputHoldsCache = u.InputIncludesCache
			}
		}
	}
}

// usageOf is what the record says a request cost, on the contract's rule: the
// whole prompt as Input, by the arithmetic of the rule that read the counts.
func (r *recordReader) usageOf(req *request) llm.Usage {
	f := req.figures
	arithmetic := harnessprofile.UsagePaths{InputIncludesCache: req.inputHoldsCache}
	return llm.Usage{
		Input:      arithmetic.PromptTokens(f[figInput], f[figCacheRead], f[figCacheWrite]),
		Output:     f[figOutput] + f[figReasoning],
		CacheRead:  f[figCacheRead],
		CacheWrite: f[figCacheWrite],
	}
}

// stopOf maps the record's stop reason onto the engine's, or "" for one the
// profile does not name.
func (r *recordReader) stopOf(s string) llm.StopReason {
	switch r.rule.Stops[s] {
	case "end":
		return llm.StopEnd
	case "tool_use":
		return llm.StopToolUse
	default:
		return ""
	}
}

// flushLocked collects what the host must be told: each touched request worth
// observing — one with prose or calls, or every one when the run is over; in a
// record whose calls show late, each one the record has moved past — and the
// spend no report has carried yet.
func (r *recordReader) flushLocked(touched map[*request]bool, final bool) ([]llm.Turn, []llm.Usage) {
	var turns []llm.Turn
	spends := r.pending
	r.pending = nil
	late := r.rule.LateCalls
	for _, req := range r.requests {
		due := late && req.settled && !req.observed
		if !touched[req] && !final && !due {
			continue
		}
		// THE COUNTS FIRST: an increment over what was reported, figure by
		// figure, never a refund — as they are read, however late the
		// request itself is told.
		if got := r.usageOf(req); req.has[figInput] || req.has[figOutput] {
			inc := llm.Usage{
				Input:      max(0, got.Input-req.reported.Input),
				Output:     max(0, got.Output-req.reported.Output),
				CacheRead:  max(0, got.CacheRead-req.reported.CacheRead),
				CacheWrite: max(0, got.CacheWrite-req.reported.CacheWrite),
			}
			if inc != (llm.Usage{}) {
				req.reported = addUsage(req.reported, inc)
				spends = append(spends, inc)
			}
		}
		if late && !req.settled && !final {
			// ITS CALLS MAY NOT ALL HAVE SHOWN: told now, the host would
			// hold a call it is about to run for a request it was told
			// asked for none.
			continue
		}
		if !req.dirty && (!final || req.observed) {
			continue
		}
		if !final && len(req.text) == 0 && len(req.calls) == 0 && (!req.settled || req.streamed.Len() == 0) {
			// Seen, but with nothing in it yet, or its prose still streaming:
			// observed once it says something whole, once the record moves
			// past it, or when the run ends — so text streamed before it is
			// attributed to it rather than to the request after.
			continue
		}
		req.observed, req.dirty = true, false
		turns = append(turns, r.turnOf(req))
	}
	for _, s := range spends {
		r.spent = addUsage(r.spent, s)
	}
	return turns, spends
}

// turnOf is one request as the host is told it.
func (r *recordReader) turnOf(req *request) llm.Turn {
	t := llm.Turn{
		ID: req.id, Text: req.prose(),
		Calls: slices.Clone(req.calls), Model: req.model, Stop: req.stop, Seen: req.seen,
	}
	if req.has[figInput] || req.has[figOutput] {
		u := r.usageOf(req)
		t.Usage = &u
	}
	return t
}

// tell hands the host what one event changed, outside the reader's lock:
// the host may stop the run over a spend, and that must not wait on a reader
// that is waiting on it.
func (r *recordReader) tell(deltas []llm.Delta, turns []llm.Turn, spends []llm.Usage) {
	for _, d := range deltas {
		r.req.Send(d)
	}
	for _, u := range spends {
		r.host.Spent(u)
	}
	for _, t := range turns {
		r.host.Observe(t)
	}
}

// finish tells the host every request it has not been told of, now that the
// record is complete.
func (r *recordReader) finish() {
	if r.rule == nil {
		return
	}
	r.mu.Lock()
	turns, spends := r.flushLocked(nil, true)
	r.mu.Unlock()
	r.tell(nil, turns, spends)
}

// settle reports what the run cost that nothing has reported yet, on every
// outcome, and returns the run's whole cost. total is the harness's own count:
// the remainder is the difference per figure, never below what was charged.
// Without it, uncounted output is estimated, and with no request shown, one
// request of the prompt sent and the answer.
//
// THE REMAINDER IS A REQUEST'S where exactly one request of a per-request-counts
// record read none of its own and the harness gave its total: OpenCode drops a
// step's step_finish (13 and 12 of 20 runs), so that request recorded its round
// as free and is told again with the remainder. Two or more split nothing
// honestly, and an estimate is never a request's.
func (r *recordReader) settle(total *llm.Usage, answer string) llm.Usage {
	r.mu.Lock()
	var rem llm.Usage
	if total != nil {
		rem = llm.Usage{
			Input:      max(0, total.Input-r.spent.Input),
			Output:     max(0, total.Output-r.spent.Output),
			CacheRead:  max(0, total.CacheRead-r.spent.CacheRead),
			CacheWrite: max(0, total.CacheWrite-r.spent.CacheWrite),
		}
	} else {
		rem.Estimated = true
		if len(r.requests) == 0 {
			rem.Input = max(0, EstimateTokens(r.sent)-r.spent.Input)
			rem.Output = max(0, EstimateTokens(answer)-r.spent.Output)
		}
		for i, req := range r.requests {
			if !req.has[figInput] && !req.estimatedIn {
				prior := 0
				for _, earlier := range r.requests[:i] {
					prior += r.writtenBy(earlier)
				}
				rem.Input += EstimateTokens(r.sent) + prior
			}
			if !req.has[figOutput] && !req.estimatedOut {
				rem.Output += r.writtenBy(req)
				req.estimatedOut = true
			}
		}
	}
	if rem.Input > 0 || rem.Output > 0 || rem.CacheRead > 0 || rem.CacheWrite > 0 {
		r.spent = addUsage(r.spent, rem)
	} else {
		rem = llm.Usage{}
	}
	var retold *llm.Turn
	if req := r.countlessLocked(); req != nil && total != nil && rem != (llm.Usage{}) {
		req.reported = rem
		t := r.turnOf(req)
		t.Usage = &rem
		retold = &t
	}
	spent := r.spent
	r.mu.Unlock()
	if rem != (llm.Usage{}) {
		r.host.Spent(rem)
	}
	if retold != nil {
		r.host.Observe(*retold)
	}
	return spent
}

// countlessLocked is the one request that read no counts of its own, in a
// record whose rules carry each request's: nil where there is none, or more
// than one.
func (r *recordReader) countlessLocked() *request {
	if !r.perRequestUsage {
		return nil
	}
	var found *request
	for _, req := range r.requests {
		if req.has[figInput] || req.has[figOutput] {
			continue
		}
		if found != nil {
			return nil
		}
		found = req
	}
	return found
}

// last is the last request's prose and model, where the record showed any.
func (r *recordReader) last() (text, model string, ok bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.requests) == 0 {
		return "", "", false
	}
	req := r.requests[len(r.requests)-1]
	model = req.model
	for i := len(r.requests) - 1; i >= 0 && model == ""; i-- {
		model = r.requests[i].model
	}
	return req.prose(), model, true
}

// observed is how many requests the record showed.
func (r *recordReader) observed() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.requests)
}

// offeredTools is what the harness's record says it offered its model.
func (r *recordReader) offeredTools() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.offered)
}

// stdoutResult is the extraction of a stdout record, as [extract] would have
// read the whole of it, and whether there is one.
func (r *recordReader) stdoutResult() (extracted, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.stdout == nil {
		return extracted{}, false
	}
	return r.stdout.result(), true
}

// failureLines is the harness's own failure events, by field, one a line — what a
// failed run's limit and sign-in markers are read in beside stderr.
func (r *recordReader) failureLines() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return strings.Join(r.failures, "\n")
}

// failureDetail is what a failed run's error says beyond stderr: the harness's own
// failure events, by field.
func (r *recordReader) failureDetail() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.failures) == 0 {
		return ""
	}
	return "its failure events: " + strings.Join(r.failures, "; ")
}

// shape says what the record looked like, for a message that may not quote it.
func (r *recordReader) shape() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.kinds) == 0 {
		return fmt.Sprintf("%d lines of JSON", r.lines)
	}
	return fmt.Sprintf("%d lines of JSON, of the kinds %s", r.lines, strings.Join(r.kinds, ", "))
}

// hitCap reports whether the record carried the profile's cap signature.
func (r *recordReader) hitCap() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.capped
}

// matches reports whether every condition holds in doc.
func matches(doc map[string]any, conditions []harnessprofile.Match) bool {
	for _, c := range conditions {
		v, ok := lookup(doc, c.Path)
		if !ok {
			return false
		}
		if c.Prefix != "" {
			if s, ok := v.(string); !ok || !strings.HasPrefix(s, c.Prefix) {
				return false
			}
			continue
		}
		if len(c.OneOf) > 0 {
			if s, ok := v.(string); !ok || !slices.Contains(c.OneOf, s) {
				return false
			}
			continue
		}
		if !equalJSON(v, c.Equals) {
			return false
		}
	}
	return true
}

// equalJSON compares a decoded JSON value with a profile's scalar: a string
// with a string, a boolean with a boolean, a number with a number.
func equalJSON(v, want any) bool {
	switch w := want.(type) {
	case string:
		s, ok := v.(string)
		return ok && s == w
	case bool:
		b, ok := v.(bool)
		return ok && b == w
	}
	wn, ok := numberOf(want)
	if !ok {
		return false
	}
	vn, ok := numberOf(v)
	return ok && vn == wn
}

func numberOf(v any) (float64, bool) {
	switch n := v.(type) {
	case int:
		return float64(n), true
	case int64:
		return float64(n), true
	case uint64:
		return float64(n), true
	case float64:
		return n, true
	case json.Number:
		f, err := n.Float64()
		return f, err == nil
	}
	return 0, false
}

func stringAt(doc map[string]any, path harnessprofile.Path) (string, bool) {
	v, ok := lookup(doc, path)
	if !ok {
		return "", false
	}
	s, isString := v.(string)
	return s, isString
}

// idAt is an id a record writes as a string or as a number (Antigravity CLI's
// step_index), "" where it writes neither.
func idAt(doc map[string]any, path harnessprofile.Path) string {
	v, _ := lookup(doc, path)
	switch id := v.(type) {
	case string:
		return id
	case json.Number:
		return id.String()
	}
	return ""
}

// stringsOf is a list of strings, or of objects named by their `name`.
func stringsOf(v any) []string {
	items, ok := v.([]any)
	if !ok {
		return nil
	}
	var out []string
	for _, item := range items {
		switch it := item.(type) {
		case string:
			out = append(out, it)
		case map[string]any:
			if name, ok := it["name"].(string); ok {
				out = append(out, name)
			}
		}
	}
	return out
}

func addUsage(a, b llm.Usage) llm.Usage {
	return llm.Usage{
		Input: a.Input + b.Input, Output: a.Output + b.Output,
		CacheRead: a.CacheRead + b.CacheRead, CacheWrite: a.CacheWrite + b.CacheWrite,
		Estimated: a.Estimated || b.Estimated,
	}
}
