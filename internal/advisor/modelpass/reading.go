package modelpass

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/crewlet/crewlet/internal/advisor"
	"github.com/crewlet/crewlet/internal/advisordomain"
	"github.com/crewlet/crewlet/internal/agent/toolloop"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/mcp"
	"github.com/crewlet/crewlet/internal/provenance"
	"github.com/crewlet/crewlet/internal/worklet"
)

// Reads is the engine's read questions as a run of the Advisor's model reads them.
type Reads interface {
	// Questions is every question the run may ask, with its parameters and
	// what it answers.
	Questions() []Question
	// Answer asks one, as the Advisor.
	Answer(ctx context.Context, name string, params map[string]any) (any, error)
}

// readSaid is what a run is told of asking one.
const readSaid = "Ask one read by name, with its parameters. The answer is kept whole as read_N, and a large one " +
	"comes as its outline: look into it rather than reading it again."

// Question is one read a run may ask. Words is what it reads as its step says it
// to the administrator ("token spend"); the model is not told it.
type Question struct {
	Name   string `json:"name"`
	Params string `json:"params"`
	About  string `json:"about"`
	Words  string `json:"-"`
}

// takes reports whether q declares the parameter k ("{seat, days: a number}").
func (q Question) takes(k string) bool {
	for _, before := range []string{"{", ", "} {
		for _, after := range []string{"}", ",", ":"} {
			if strings.Contains(q.Params, before+k+after) {
				return true
			}
		}
	}
	return false
}

// maxReadBytes is the most one read is kept whole: a larger answer is
// refused with how to narrow it, so what is cited is what was read.
const maxReadBytes = 256 << 10

// A RUN'S CONTEXT IS KEPT SMALL, since every round sends it again: an answer
// past outlineBytes reaches the model as its outline (each list's first
// outlineRows rows, objects to outlineDepth levels, each cut naming where the
// rest is) while the engine keeps it whole to cite and to look into.
const (
	outlineBytes = 6 << 10
	outlineRows  = 3
	outlineDepth = 4
	// lookRows is the rows a look shows of a list before it outlines.
	lookRows = 12
)

// reading is a run's use of the engine's read questions: each is asked once, kept
// whole, and told to the model as its outline where it is large. EVERY ANSWER REACHES IT AS
// WORDS THAT MAY BE ANYBODY'S: an item's title, an error's text and a page's all stand in
// answers beside the engine's numbers, and what another run of the model wrote does too.
type reading struct {
	from Reads
	// about is whose reads a step may say they are.
	about subjects
	// boundary is the run's own mark around each answer.
	boundary provenance.Boundary
	// step is told each read as it begins, and each that failed.
	step func(Progress)
	// after is told that one more is kept.
	after func()

	mu sync.Mutex
	// reads is how many were answered, and kept each of them, those of a run
	// taken over first; asked is each one asked, by its name and parameters, as
	// it is cited; failed is each name that could not be read.
	reads  int
	kept   []KeptRead
	asked  map[string]string
	failed map[string]bool

	// servedMu guards served, which calls side by side write and read.
	servedMu sync.Mutex
	served   *advisor.Served
}

// newReading is a run that has read nothing yet.
func newReading(from Reads, about subjects, step func(Progress), after func()) *reading {
	return &reading{from: from, about: about, boundary: provenance.NewBoundary(), step: step, after: after,
		kept: []KeptRead{}, asked: map[string]string{}, failed: map[string]bool{}, served: advisor.NewServed()}
}

// fenced is an answer as a model of the Advisor's is told it, marked within the run's own b as
// words anybody may have written.
func fenced(b provenance.Boundary, answer string) toolloop.ToolResult {
	return toolloop.ToolResult{Output: provenance.Fence(b, provenance.SourceAPIAnswer, provenance.TrustExternal, nil,
		answer)}
}

// resume goes on from a run taken over: its reads are kept first, and this run's are
// cited after them.
func (r *reading) resume(kept []KeptRead) {
	r.reads, r.kept = lastRead(kept), slices.Clone(kept)
}

// list answers what may be asked.
func (r *reading) list() (toolloop.ToolResult, error) {
	return answered(map[string]any{"reads": r.from.Questions()})
}

// answered is an answer nothing is cited from.
func answered(answer any) (toolloop.ToolResult, error) {
	raw, err := json.Marshal(answer)
	return toolloop.ToolResult{Output: string(raw)}, err
}

// ask asks one read, kept as read_N.
func (r *reading) ask(ctx context.Context, args map[string]any) (toolloop.ToolResult, error) {
	res, _, err := r.askWhole(ctx, args)
	return res, err
}

// askWhole is [reading.ask] with the answer whole beside what the model is told of it, nil
// where nothing was read.
func (r *reading) askWhole(ctx context.Context, args map[string]any) (toolloop.ToolResult, any, error) {
	name, _ := args["name"].(string)
	params, _ := args["params"].(map[string]any)
	if !slices.ContainsFunc(r.from.Questions(), func(q Question) bool { return q.Name == name }) {
		return toolloop.ToolResult{Failed: true, Cause: mcp.RefusalNotFound,
			Output: fmt.Sprintf("%q is not a read you may ask; list_reads lists them", name)}, nil, nil
	}
	asking := askedAs(name, params)
	r.mu.Lock()
	before, again := r.asked[asking]
	r.mu.Unlock()
	if again {
		return toolloop.ToolResult{Output: fmt.Sprintf("You read this already as %s: look at %s.<path> for any "+
			"part of it.", before, before)}, nil, nil
	}
	said := r.words(name, params)
	r.step(Progress{Step: advisordomain.ProgressRead, Text: "Reading " + said, Detail: asking})
	answer, err := r.from.Answer(ctx, name, params)
	if err != nil {
		r.mu.Lock()
		r.failed[name] = true
		r.mu.Unlock()
		r.step(Progress{Step: advisordomain.ProgressRead, Failed: true, Text: "Could not read " + said,
			Detail: asking, Why: err.Error()})
		return toolloop.ToolResult{Failed: true, Cause: mcp.RefusalInvalid,
			Output: fmt.Sprintf("%s could not be read: %v", name, err)}, nil, nil
	}
	raw, err := json.Marshal(answer)
	if err != nil {
		return toolloop.ToolResult{}, nil, err
	}
	if len(raw) > maxReadBytes {
		return toolloop.ToolResult{Failed: true, Cause: mcp.RefusalInvalid,
			Output: fmt.Sprintf("%s answered %d KB, past the %d KB one read takes: narrow it with its parameters "+
				"(a seat, a range, a limit)", name, len(raw)>>10, maxReadBytes>>10)}, nil, nil
	}
	r.mu.Lock()
	r.reads++
	as := fmt.Sprintf("read_%d", r.reads)
	r.asked[asking] = as
	r.kept = append(r.kept, KeptRead{As: as, Name: name, Params: params})
	r.mu.Unlock()
	r.after()
	r.servedMu.Lock()
	err = r.served.ServeRead(as, advisor.ReadSource{Read: name, Params: params}, answer, recordsIn(raw))
	whole, _ := r.served.Part(as)
	r.servedMu.Unlock()
	if err != nil {
		return toolloop.ToolResult{}, nil, err
	}
	res, err := r.shown(as, whole, len(raw))
	return res, whole, err
}

// hand keeps an answer the run did not ask for as as, and tells the model of it.
func (r *reading) hand(as string, answer any) (toolloop.ToolResult, error) {
	raw, err := json.Marshal(answer)
	if err != nil {
		return toolloop.ToolResult{}, err
	}
	r.servedMu.Lock()
	err = r.served.Serve(as, answer, recordsIn(raw))
	whole, _ := r.served.Part(as)
	r.servedMu.Unlock()
	if err != nil {
		return toolloop.ToolResult{}, err
	}
	return r.shown(as, whole, len(raw))
}

// again lets every read be asked again: what was read before something was done, or before a
// wait, says nothing of after it.
func (r *reading) again() {
	r.mu.Lock()
	defer r.mu.Unlock()
	clear(r.asked)
}

// has reports whether an answer is kept as as.
func (r *reading) has(as string) bool {
	r.servedMu.Lock()
	defer r.servedMu.Unlock()
	return r.served.Has(as)
}

// number is the whole number at from in what was read, false where none is.
func (r *reading) number(from string) (int64, bool) {
	r.servedMu.Lock()
	defer r.servedMu.Unlock()
	return r.served.Number(from)
}

// unread reports whether a read of name failed.
func (r *reading) unread(name string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.failed[name]
}

// keeps is every read kept so far.
func (r *reading) keeps() []KeptRead {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.kept)
}

// shown is an answer as the model is told it, cited as as: whole where it is
// small, else its outline and where the rest is.
func (r *reading) shown(as string, decoded any, size int) (toolloop.ToolResult, error) {
	if size <= outlineBytes {
		raw, err := json.Marshal(decoded)
		if err != nil {
			return toolloop.ToolResult{}, err
		}
		return fenced(r.boundary, fmt.Sprintf(`{"cite_as":%q,"answer":%s}`, as, raw)), nil
	}
	raw, err := json.Marshal(map[string]any{"cite_as": as, "kb": size >> 10,
		"note": fmt.Sprintf("This answer is kept whole as %s; what is cut here is there. Look at %s.<path> to see "+
			"a part, rather than reading it again.", as, as),
		"outline": outline(decoded, as, outlineDepth, outlineRows)})
	if err != nil {
		return toolloop.ToolResult{}, err
	}
	return fenced(r.boundary, string(raw)), nil
}

// look shows one part of an answer already read.
func (r *reading) look(args map[string]any) (toolloop.ToolResult, error) {
	at, _ := args["at"].(string)
	r.servedMu.Lock()
	part, ok := r.served.Part(strings.TrimSpace(at))
	r.servedMu.Unlock()
	if !ok {
		return toolloop.ToolResult{Failed: true, Cause: mcp.RefusalNotFound,
			Output: fmt.Sprintf("nothing you read is at %q: a path starts with snapshot or read_N", at)}, nil
	}
	raw, err := json.Marshal(part)
	if err != nil {
		return toolloop.ToolResult{}, err
	}
	if len(raw) > outlineBytes {
		for _, rows := range []int{lookRows, outlineRows} {
			if raw, err = json.Marshal(outline(part, at, outlineDepth, rows)); err != nil {
				return toolloop.ToolResult{}, err
			}
			if len(raw) <= outlineBytes {
				break
			}
		}
	}
	return fenced(r.boundary, fmt.Sprintf(`{"at":%q,"part":%s}`, at, raw)), nil
}

// outline is v cut so a reader finds the way in it: each list's first rows
// rows and a note naming where the rest is, each object to depth levels and
// past that a note naming where it is. Every path it shows is the answer's.
func outline(v any, at string, depth, rows int) any {
	switch x := v.(type) {
	case map[string]any:
		if depth == 0 {
			return fmt.Sprintf("(%d keys: look at %s)", len(x), at)
		}
		out := make(map[string]any, len(x))
		for k, child := range x {
			out[k] = outline(child, at+"."+k, depth-1, rows)
		}
		return out
	case []any:
		if depth == 0 {
			return fmt.Sprintf("(a list of %d: look at %s)", len(x), at)
		}
		n := min(len(x), rows)
		out := make([]any, 0, n+1)
		for i := range n {
			out = append(out, outline(x[i], fmt.Sprintf("%s[%d]", at, i), depth-1, rows))
		}
		if len(x) > n {
			out = append(out, fmt.Sprintf("(%d more: look at %s[%d] and on)", len(x)-n, at, n))
		}
		return out
	}
	return v
}

// askedAs is one read as the run keeps it asked: its name and its
// parameters in order ("work_items assignee=sre status_group=active").
func askedAs(name string, params map[string]any) string {
	parts := []string{name}
	for _, k := range slices.Sorted(maps.Keys(params)) {
		parts = append(parts, fmt.Sprintf("%s=%v", k, params[k]))
	}
	return strings.Join(parts, " ")
}

// subjects is what a read may be said to be about: the handles of the company's agents, the
// names of its schedules, and the ids of its servers.
type subjects struct{ seats, schedules, servers []string }

// subjectsOf is what a run over c, with servers, may say a read is about.
func subjectsOf(c *config.Company, servers []string) subjects {
	out := subjects{servers: servers}
	if c == nil {
		return out
	}
	for role := range c.EachRole() {
		out.seats = append(out.seats, role.Seat().Handle())
		for _, s := range role.Schedules {
			out.schedules = append(out.schedules, s.Name)
		}
	}
	for unit := range c.EachUnit() {
		for _, s := range unit.Schedules {
			out.schedules = append(out.schedules, s.Name)
		}
	}
	return out
}

// words is one read as its step says it: what it reads, then whose and
// over when where its parameters say ("token spend for sre, last 7 days").
// Paging, limits and ids say nothing to a reader and are left out, and so is any
// value the engine cannot tell for its own: the parameters are the model's, and a
// step is read as the engine's words.
func (r *reading) words(name string, params map[string]any) string {
	at := slices.IndexFunc(r.from.Questions(), func(q Question) bool { return q.Name == name })
	if at < 0 {
		return name
	}
	q := r.from.Questions()[at]
	words := cmp.Or(q.Words, q.Name)
	arg := func(k string, own func(v string) bool) string {
		v, given := params[k]
		if !given || v == nil || !q.takes(k) {
			return ""
		}
		if said := strings.TrimSpace(fmt.Sprint(v)); own(said) {
			return said
		}
		return ""
	}
	among := func(names []string) func(string) bool {
		return func(v string) bool { return slices.Contains(names, v) }
	}
	if whose := cmp.Or(arg("seat", among(r.about.seats)), arg("assignee", among(r.about.seats)),
		arg("name", among(r.about.schedules)), arg("node", among(r.about.servers))); whose != "" {
		words += " for " + whose
	}
	var scope []string
	if v := arg("status_group", func(v string) bool { return worklet.StatusGroup(v).Valid() }); v != "" {
		scope = append(scope, strings.ReplaceAll(v, "_", " "))
	}
	if v := arg("week", weekShaped().MatchString); v != "" {
		scope = append(scope, v)
	}
	days := strings.TrimSuffix(cmp.Or(arg("days", daysShaped().MatchString), arg("range", daysShaped().MatchString)), "d")
	switch span := spanSaid(arg("since", isInstant), arg("until", isInstant)); {
	case span != "":
		scope = append(scope, span)
	case days != "" && arg("previous", among([]string{"true"})) != "":
		scope = append(scope, "the "+days+" days before")
	case days != "":
		scope = append(scope, "last "+days+" days")
	}
	if len(scope) == 0 {
		return words
	}
	return words + ", " + strings.Join(scope, ", ")
}

// weekShaped is an ISO week, and daysShaped a number of days, or a range of them (30d).
// Compiled at first use.
var (
	weekShaped = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`^\d{4}-W\d{2}$`) })
	daysShaped = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`^\d{1,3}d?$`) })
)

// isInstant reports whether v is an instant as a question takes one.
func isInstant(v string) bool {
	_, err := time.Parse(time.RFC3339, v)
	return err == nil
}

// spanSaid is one instant to another as a person reads them, by day and minute; "" where
// either is none.
func spanSaid(since, until string) string {
	from, noSince := time.Parse(time.RFC3339, since)
	to, noUntil := time.Parse(time.RFC3339, until)
	if noSince != nil || noUntil != nil {
		return ""
	}
	const minute = "2 Jan 15:04"
	return from.UTC().Format(minute) + " to " + to.UTC().Format(minute) + " UTC"
}

// recordsIn is the records an answer names: each item key and turn id in it.
func recordsIn(raw []byte) []advisor.Record {
	var v any
	if json.Unmarshal(raw, &v) != nil {
		return nil
	}
	var out []advisor.Record
	var walk func(key string, v any)
	walk = func(key string, v any) {
		switch x := v.(type) {
		case map[string]any:
			for k, child := range x {
				walk(k, child)
			}
		case []any:
			for _, child := range x {
				walk(key, child)
			}
		case string:
			switch {
			case key == "turn_id" && x != "":
				out = append(out, advisor.Record{Kind: advisor.RecordTurn, ID: x})
			case (key == "key" || key == "keys" || key == "item") && itemKey().MatchString(x):
				out = append(out, advisor.Record{Kind: advisor.RecordItem, ID: x})
			}
		}
	}
	walk("", v)
	return out
}

// itemKey is a work item's key, PROJECT-123. Compiled at first use.
var itemKey = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`^[A-Z][A-Z0-9]*-\d+$`) })
