package host_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/crewlet/crewlet/internal/httpx/httpxtest"
	"github.com/crewlet/crewlet/internal/module"
	"github.com/crewlet/crewlet/internal/module/ask"
	"github.com/crewlet/crewlet/internal/module/ask/asktest"
	"github.com/crewlet/crewlet/internal/module/call"
	"github.com/crewlet/crewlet/internal/module/host"
)

// meters is the vendor of ../testdata/meter.yaml, the module whose program is asked.
type meters struct {
	mu  sync.Mutex
	got []string

	// last is called with each request before it is answered.
	last func(*http.Request)
}

func (m *meters) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	m.mu.Lock()
	m.got = append(m.got, fmt.Sprintf("%s %s as %s", r.Method, r.URL.Path, r.Header.Get("X-Admin")))
	m.mu.Unlock()
	if m.last != nil {
		m.last(r)
	}
	fmt.Fprint(w, `{"most":7}`)
}

// asked has runner's program set ada's limit, and says what came of it and what the
// vendor got.
func asked(t *testing.T, runner ask.Runner, p host.Program, giveUp bool) string {
	t.Helper()
	file, err := os.ReadFile("../testdata/meter.yaml")
	if err != nil {
		t.Fatal(err)
	}
	d, err := module.Parse(file)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	vendor := &meters{}
	if giveUp {
		vendor.last = func(r *http.Request) {
			cancel()
			<-r.Context().Done()
		}
	}
	stored := func(_ context.Context, _, place string) (any, bool, error) {
		return "the-admin-key", place == "company.admin_key", nil
	}
	sender, err := call.New(call.Options{Definition: d, Connection: "meter", Stored: stored,
		HTTP: httpxtest.InProcess(t, vendor)})
	if err != nil {
		t.Fatal(err)
	}
	asker, err := ask.New(ask.Options{Definition: d, Connection: "meter", Program: p, Runner: runner,
		Sender: sender, Stored: stored})
	if err != nil {
		t.Fatal(err)
	}
	tool, ok := d.Tool("limit")
	if !ok {
		t.Fatal("the module has no tool limit")
	}
	answer, err := asker.Tool(ctx, "ada", tool, map[string]any{"most": 7})
	came := []string{}
	switch _, unfinished := errors.AsType[*ask.Unfinished](err); {
	case err == nil && answer.Refused != nil:
		came = append(came, "refused: "+answer.Refused.Said)
	case err == nil:
		came = append(came, "answered: "+answer.Text())
	case unfinished:
		came = append(came, "unfinished")
	}
	if run, ok := errors.AsType[*host.RunError](err); ok {
		came = append(came, fmt.Sprintf("%s: %s", run.Reason, run.Why))
	} else if err != nil {
		came = append(came, fmt.Sprintf("ended by its asker: %v", errors.Is(err, context.Canceled)))
	}
	vendor.mu.Lock()
	defer vendor.mu.Unlock()
	return strings.Join(append(came, vendor.got...), "\n")
}

// WHAT STANDS IN FOR A PROGRAM IN OTHER PACKAGES' TESTS IS ASKED AS ONE IS. Each case is a
// program and the function that does the same, and the engine's own asker asks both: they
// come to the same, and their vendor gets the same.
func TestAStandInIsAskedAsAProgramIs(t *testing.T) {
	t.Parallel()
	const (
		limits = "https://api.meter.example.com/v1/limits"
		read   = `{"call":1,"send":{"method":"GET","url":"` + limits + `","as":"company"}}`
		write  = `{"call":1,"send":{"method":"POST","url":"` + limits + `","as":"company"}}`
		other  = `{"call":1,"send":{"method":"POST","url":"https://elsewhere.example/","as":"company"}}`
	)
	node := host.New(host.Config{Dir: host.Programs()})
	t.Cleanup(node.Close)
	for name, c := range map[string]struct {
		program []host.Step
		standIn func(ctx context.Context, q asktest.Question) error
		answer  string // what both say in the end
		failed  string // or why they have no answer
		giveUp  bool   // the asker does, once the vendor has the request
		want    string
	}{
		"it answers": {
			program: []host.Step{host.Say(read), host.Hear(1)},
			standIn: func(ctx context.Context, q asktest.Question) error {
				_, err := q.Get(ctx, limits, "company")
				return err
			},
			answer: `{"output":{"most":7}}`,
			want:   "answered: {\"most\":7}\nGET /v1/limits as the-admin-key",
		},
		"it says no": {
			answer: `{"refused":{"said":"The month is over."}}`,
			want:   "refused: The month is over.",
		},
		"it has none": {
			program: []host.Step{host.Say(read), host.Hear(1)},
			standIn: func(ctx context.Context, q asktest.Question) error {
				_, err := q.Get(ctx, limits, "company")
				return err
			},
			failed: "The limit can't be read.",
			want:   "failed: The limit can't be read.\nGET /v1/limits as the-admin-key",
		},
		"it has none after a change": {
			program: []host.Step{host.Say(write), host.Hear(1)},
			standIn: func(ctx context.Context, q asktest.Question) error {
				_, err := q.Post(ctx, limits, "company", nil, nil)
				return err
			},
			failed: "The limit can't be read.",
			want:   "unfinished\nfailed: The limit can't be read.\nPOST /v1/limits as the-admin-key",
		},
		"a request of its is refused": {
			program: []host.Step{host.Say(other), host.Hear(1)},
			standIn: func(ctx context.Context, q asktest.Question) error {
				if _, err := q.Post(ctx, "https://elsewhere.example/", "company", nil, nil); err == nil {
					return errors.New("it was sent")
				}
				return nil
			},
			answer: `{"output":"none"}`,
			want:   "answered: none",
		},
		"its asker gives up": {
			program: []host.Step{host.Say(write), host.Hear(1)},
			standIn: func(ctx context.Context, q asktest.Question) error {
				_, err := q.Post(ctx, limits, "company", nil, nil)
				return err
			},
			giveUp: true, answer: `{}`,
			want: "unfinished\nended by its asker: true\nPOST /v1/limits as the-admin-key",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			last := fmt.Sprintf(`{"answer":%s}`, c.answer)
			if c.failed != "" {
				last = fmt.Sprintf(`{"failed":%q}`, c.failed)
			}
			steps := append([]host.Step{host.Hear(1)}, append(c.program, host.Say(last))...)
			if got := asked(t, node, host.Shipped("meter", host.Built(steps...)), c.giveUp); got != c.want {
				t.Errorf("of a program came\n%s\nand should have\n%s", got, c.want)
			}
			standIn := asktest.Program{"tool": func(ctx context.Context, q asktest.Question) (any, error) {
				if c.standIn != nil {
					if err := c.standIn(ctx, q); err != nil {
						return nil, err
					}
				}
				if c.failed != "" {
					return nil, errors.New(c.failed)
				}
				return json.RawMessage(c.answer), nil
			}}
			if got := asked(t, standIn, host.Program{Module: "meter"}, c.giveUp); got != c.want {
				t.Errorf("of what stands in for it came\n%s\nand should have\n%s", got, c.want)
			}
		})
	}
}
