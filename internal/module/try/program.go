package try

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"

	"github.com/crewlet/crewlet/internal/module/ask"
	"github.com/crewlet/crewlet/internal/module/call"
	"github.com/crewlet/crewlet/internal/module/host"
	"github.com/crewlet/crewlet/internal/module/host/protocol"
	"github.com/crewlet/crewlet/internal/words"
)

// Program is a module's program, and what its author recorded for it.
type Program struct {
	host.Program
	Runner ask.Runner

	// Answers are the app's.
	Answers []Answer
}

// Answer is a recorded answer of the app's to one request: the request's method and address
// in the first line, where * is any text, and then what [Call.Answer] is.
type Answer struct {
	Name string // the file's
	Raw  []byte
}

// played is an [Answer] once it is read.
type played struct {
	name, method string
	address      *url.URL
	said         *recorded
	used         bool     // in this run
	of           []string // the requests it answered, in any run
}

// line is a's first line.
func (a *played) line() string { return a.method + " " + a.address.String() }

// answers reads the answer to a request.
func (a *played) answers(method string, to *url.URL) bool {
	if a.method != method || a.address.Scheme != to.Scheme || !strings.EqualFold(a.address.Host, to.Host) || !fits(a.address.Path, to.Path) {
		return false
	}
	want, has := a.address.Query(), to.Query()
	if len(want) != len(has) {
		return false
	}
	for name, values := range want {
		if !slices.EqualFunc(values, has[name], fits) {
			return false
		}
	}
	return true
}

// fits reports that text is what pattern says, where each * is any text.
func fits(pattern, text string) bool {
	parts := strings.Split(pattern, "*")
	if len(parts) == 1 {
		return pattern == text
	}
	text, ok := strings.CutPrefix(text, parts[0])
	last := parts[len(parts)-1]
	for _, part := range parts[1 : len(parts)-1] {
		if ok {
			_, text, ok = strings.Cut(text, part)
		}
	}
	return ok && strings.HasSuffix(text, last)
}

// unanswered is a request that no file answers.
type unanswered struct {
	line string
	of   []string // the first lines there are
}

func (u *unanswered) Error() string {
	text := fmt.Sprintf("no recorded answer is for this request of the program's:\n  %s\n"+
		"Write the app's answer to a file of the folder that -answers names, with that line as its first and the answer under it", u.line)
	if len(u.of) > 0 {
		text += ". The files there are for:\n  " + strings.Join(u.of, "\n  ")
	}
	return text
}

// player stands in for the app: it runs the program, and answers its requests from the
// recording. NOTHING IS SIGNED. What a request may be is judged by the connection's own caller.
type player struct {
	Program
	caller *call.Caller

	mu      sync.Mutex
	answers []*played
	asked   []string // each request of the last run's, and which file answered it
	lacks   *unanswered
	failed  *host.RunError
	end     context.CancelFunc // of the run there is
}

var _ interface {
	ask.Runner
	ask.Sender
} = (*player)(nil)

func newPlayer(of *Program, caller *call.Caller) (*player, error) {
	p := &player{Program: *of, caller: caller, end: func() {}}
	for _, a := range of.Answers {
		first, rest, _ := bytes.Cut(a.Raw, []byte("\n"))
		m := requestLine().FindStringSubmatch(strings.TrimRight(string(first), "\r"))
		if m == nil {
			return nil, fmt.Errorf("%s: its first line is no request: write its method and its address, such as GET https://api.example.com/v1/me", a.Name)
		}
		address, err := url.Parse(m[2])
		if err != nil || address.Host == "" {
			return nil, fmt.Errorf("%s: its first line has no whole address, such as https://api.example.com/v1/me", a.Name)
		}
		said, err := answerOf(rest)
		if err != nil {
			return nil, fmt.Errorf("%s: under its first line: %w", a.Name, err)
		}
		p.answers = append(p.answers, &played{name: a.Name, method: m[1], address: address, said: said})
	}
	slices.SortStableFunc(p.answers, func(a, b *played) int { return strings.Compare(a.name, b.name) })
	return p, nil
}

// Run runs the program once, against the whole recording again. A REQUEST THAT NO FILE ANSWERS
// ENDS IT, since whatever the program made of that would be of no app's.
func (p *player) Run(ctx context.Context, of host.Program, question json.RawMessage, calls protocol.Calls) (json.RawMessage, error) {
	ctx, end := context.WithCancel(ctx)
	defer end()
	p.mu.Lock()
	p.asked, p.lacks, p.failed, p.end = nil, nil, nil, end
	for _, a := range p.answers {
		a.used = false
	}
	p.mu.Unlock()
	said, err := p.Runner.Run(ctx, of, question, calls)
	p.mu.Lock()
	defer p.mu.Unlock()
	p.end = func() {}
	p.failed, _ = errors.AsType[*host.RunError](err)
	return said, err
}

// Prepare gets the program ready, as on a node.
func (p *player) Prepare(ctx context.Context, of host.Program) error {
	return p.Runner.Prepare(ctx, of)
}

// Pass answers a request that the program makes while it runs.
func (p *player) Pass(ctx context.Context, r call.Passed) (*call.Answer, error) {
	return p.caller.PassRecorded(ctx, r, p.find)
}

// Show draws a request of the program's plan.
func (p *player) Show(ctx context.Context, r call.Passed) (*call.Drawn, error) {
	return p.caller.Show(ctx, r)
}

// Make answers a request of the program's plan.
func (p *player) Make(ctx context.Context, r call.Passed) (*call.Answer, error) {
	return p.caller.MakeRecorded(ctx, r, p.find)
}

func (p *player) SignsForAgent(as string) bool { return p.caller.SignsForAgent(as) }

// SignedIn is nobody: a person signs in to a company's connection, and there is none.
func (p *player) SignedIn(context.Context, string) (*call.SignIn, error) { return nil, nil }

// find is the recorded answer to a request. Of several for one request each answers once, in
// the order of their names, and the last of them from then on.
func (p *player) find(d call.Drawn) (*http.Response, error) {
	to, err := url.Parse(d.Address)
	if err != nil {
		return nil, err
	}
	line := d.Method + " " + d.Address
	p.mu.Lock()
	defer p.mu.Unlock()
	var found *played
	for _, a := range p.answers {
		if a.answers(d.Method, to) {
			if found = a; !a.used {
				break
			}
		}
	}
	if found == nil {
		if p.lacks == nil {
			p.lacks = &unanswered{line: line}
			for _, a := range p.answers {
				p.lacks.of = append(p.lacks.of, a.line())
			}
		}
		p.end()
		return nil, p.lacks
	}
	if found.used = true; !slices.Contains(found.of, line) {
		found.of = append(found.of, line)
	}
	p.asked = append(p.asked, fmt.Sprintf("%s\n    as %s, answered with %d by %s", line, d.As, found.said.status, found.name))
	return &http.Response{StatusCode: found.said.status, Header: found.said.header.Clone(), Body: io.NopCloser(bytes.NewReader(found.said.body))}, nil
}

// wrong is why what was shown of the program would be of no use, and nil where it is some.
func (p *player) wrong(err error) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.lacks != nil {
		return p.lacks
	}
	no, broke := errors.AsType[*host.RunError](err)
	if !broke {
		return nil
	}
	text := fmt.Sprintf("the program has no answer (%s): %s", no.Reason, no.Why)
	if p.failed != nil && p.failed.Said != "" {
		text += "\nIt wrote:\n  " + strings.ReplaceAll(strings.TrimSpace(p.failed.Said), "\n", "\n  ")
	}
	return errors.New(text)
}

// writeAsked writes what the program's last run asked the app.
func (p *player) writeAsked(w io.Writer) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.asked) == 0 {
		fmt.Fprintln(w, "The program asks the app nothing")
		return
	}
	fmt.Fprintln(w, "The program asks the app:")
	for _, one := range p.asked {
		fmt.Fprintf(w, "  %s\n", one)
	}
}

// writeFiles writes what may be wrong with the recording: a file that no request asked for, as
// one whose first line has a slip, and one whose * let it answer two requests that are not the
// same.
func (p *player) writeFiles(w io.Writer) {
	p.mu.Lock()
	defer p.mu.Unlock()
	var unasked []string
	for _, a := range p.answers {
		if len(a.of) == 0 {
			unasked = append(unasked, a.name)
		}
		if len(a.of) > 1 {
			fmt.Fprintf(w, "%s answered several requests, by its first line, %s:\n  %s\n", a.name, a.line(), strings.Join(a.of, "\n  "))
		}
	}
	if len(unasked) > 0 {
		fmt.Fprintf(w, "No request asked for %s\n", words.And(said(unasked)))
	}
}

// asker asks of's program about the one agent there is, who has the access called level.
func (s *Settings) asker(of *Program, caller *call.Caller, level string) (*ask.Asker, *player, error) {
	p, err := newPlayer(of, caller)
	if err != nil {
		return nil, nil, err
	}
	may := ask.Access{Level: level}
	if levels := s.of.Levels(); level == "" && len(levels) > 0 {
		may.Level = levels[0].Value
	}
	var as ask.As
	if s.of.CompanyOr() != "" {
		as = ask.AsOwn
	}
	asker, err := ask.New(ask.Options{Definition: s.of, Connection: s.of.Name, Program: of.Program, Runner: p, Sender: p, Stored: s.told,
		Agents: func() ([]string, bool, error) { return []string{someone}, true, nil },
		Access: func(string) (ask.As, ask.Access, error) { return as, may, nil },
		Files:  func(context.Context, string, string) (*ask.File, error) { return nil, errNoFiles },
	})
	return asker, p, err
}

// errNoFiles is of a tool that takes a file, which [Call.Show] has refused.
var errNoFiles = errors.New("there are no files here")

// told is [Settings.stored] for the program, which reads of a secret only whether there is one:
// THERE IS, as in a company that is connected, and no text stands for it. A key that the engine
// makes is left out, since what it shows of itself is made of it.
func (s *Settings) told(_ context.Context, agent, place string) (any, bool, error) {
	of, name := s.of, place
	if strings.HasPrefix(place, "base.") {
		of, name = cmp.Or(s.of.Base, s.of), own(place)
	}
	if of.Secret(name) {
		setting, kept := of.Find(name)
		there := kept != nil && !kept.Make.Pair() || setting != nil && !setting.Optional
		return true, there, nil
	}
	v, ok := s.held(agent, place)
	if !ok && !slices.Contains(s.untold, place) {
		s.untold = append(s.untold, place)
	}
	return v, ok, nil
}

// writeUntold writes what a company would have an answer to, and the program was told nothing
// of: it may do another thing with it.
func (s *Settings) writeUntold(w io.Writer) {
	if places := s.wanted(s.untold); len(places) > 0 {
		fmt.Fprintf(w, "The program isn't told %s, which have no value here. Give one with -set NAME=VALUE\n", words.And(said(places)))
	}
}
