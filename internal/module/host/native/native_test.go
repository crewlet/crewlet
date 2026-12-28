package native_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/crewlet/crewlet/internal/module/host/native"
	"github.com/crewlet/crewlet/internal/module/host/protocol"
	"github.com/crewlet/crewlet/internal/prereqtest"
)

// TestMain plays the program of a case that needs none of a language's.
func TestMain(m *testing.M) {
	if len(os.Args) > 2 && os.Args[1] == "plays" {
		switch os.Args[2] {
		case "one that ends":
			fmt.Fprintln(os.Stderr, "no config")
			os.Exit(3)
		case "one that prints":
			fmt.Println("reading the accounts")
		case "one that waits":
			fmt.Println(`{"log":"waits"}`)
			select {}
		case "one that stays":
			fmt.Println(`{"answer":"stays"}`)
			select {}
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func plays(what string) *exec.Cmd { return exec.Command(os.Args[0], "plays", what) }

// vendor answers no request before as many have come as it is told to wait for, and
// holds a state.
type vendor struct {
	all  sync.WaitGroup
	fail bool

	mu    sync.Mutex
	state map[string]json.RawMessage
	logs  []string
	said  chan struct{}
}

func newVendor(requests int) *vendor {
	v := &vendor{state: map[string]json.RawMessage{"accounts": json.RawMessage(`7`)}, said: make(chan struct{}, 8)}
	v.all.Add(requests)
	return v
}

func (v *vendor) Send(_ context.Context, r protocol.Request) (protocol.Response, error) {
	v.all.Done()
	v.all.Wait()
	_, page, ok := strings.Cut(r.URL, "https://api.example.com/v1/accounts?page=")
	if !ok || r.Method != "GET" || r.As != "company" {
		return protocol.Response{}, protocol.Refusal("the definition names no such host")
	}
	if v.fail && page == "2" {
		return protocol.Response{Status: 503}, nil
	}
	body := fmt.Sprintf(`[{"id":1%s,"name":"ada-%s"},{"id":2%s,"name":"Šárka-%s"}]`, page, page, page, page)
	return protocol.Response{Status: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
}

func (v *vendor) Read(_ context.Context, key string) (json.RawMessage, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.state[key], nil
}

func (v *vendor) Write(_ context.Context, key string, value json.RawMessage) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.state[key] = value
	return nil
}

func (v *vendor) Log(_ context.Context, level slog.Level, line string) {
	v.mu.Lock()
	v.logs = append(v.logs, level.String()+" "+line)
	v.mu.Unlock()
	v.said <- struct{}{}
}

// ONE PROTOCOL FOR EVERY LANGUAGE: a program in TypeScript and one in Python, each with
// nothing but its language's own library, ask for twenty pages side by side, read and
// write the module's state, log a line and answer the same.
func TestAProgramInAnyLanguage(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ language, runs, file, remedy string }{
		{"TypeScript", "node", "tracker.ts", "install the current node, as ci.yml does: it runs TypeScript as it is"},
		{"Python", "python3", "tracker.py", "install python3"},
	} {
		t.Run(c.language, func(t *testing.T) {
			t.Parallel()
			runs := prereqtest.OnPath(t, c.runs, "a module's program in "+c.language+" runs under it", c.remedy)
			program := func(v *vendor) (json.RawMessage, error) {
				cmd := exec.Command(runs, "testdata/"+c.file)
				var said strings.Builder
				cmd.Stderr = &said
				defer func() {
					if said.Len() > 0 {
						t.Logf("it said: %s", said.String())
					}
				}()
				return native.Run(t.Context(), cmd, json.RawMessage(`{"pages":20}`), v)
			}

			v := newVendor(20)
			text, err := program(v)
			if err != nil {
				t.Fatal(err)
			}
			var got struct {
				Before int
				Names  []string
			}
			if err := json.Unmarshal(text, &got); err != nil {
				t.Fatal(err)
			}
			var want []string
			for page := range 20 {
				want = append(want, fmt.Sprintf("ada-%d", page), fmt.Sprintf("Šárka-%d", page))
			}
			if got.Before != 7 || !slices.Equal(got.Names, want) {
				t.Errorf("it answered %s, want 7 and %q", text, want)
			}
			if string(v.state["accounts"]) != "40" || !slices.Equal(v.logs, []string{"DEBUG read 40 accounts"}) {
				t.Errorf("it left the state %s and the log %q", v.state["accounts"], v.logs)
			}

			v = newVendor(20)
			v.fail = true
			var failed *protocol.Failed
			if _, err := program(v); !errors.As(err, &failed) || failed.Says != "page 2: 503" {
				t.Errorf("where the vendor is down it answered %v, want that page 2 had a 503", err)
			}
		})
	}
}

func TestHowARunWithoutAnAnswerEnds(t *testing.T) {
	t.Parallel()
	var said strings.Builder
	cmd := plays("one that ends")
	cmd.Stderr = &said
	_, err := native.Run(t.Context(), cmd, json.RawMessage(`{}`), newVendor(0))
	if ended := (*exec.ExitError)(nil); !errors.As(err, &ended) || ended.ExitCode() != 3 || said.String() != "no config\n" {
		t.Errorf("one that ends without a word: %v, and it said %q", err, said.String())
	}

	if _, err := native.Run(t.Context(), plays("one that says nothing"), json.RawMessage(`{}`), newVendor(0)); err == nil ||
		!strings.Contains(err.Error(), "ended without an answer") {
		t.Errorf("one that ends well and says nothing: %v", err)
	}

	var broken *protocol.Broken
	if _, err := native.Run(t.Context(), plays("one that prints"), json.RawMessage(`{}`), newVendor(0)); !errors.As(err, &broken) {
		t.Errorf("one that prints: %v, want that it broke the protocol", err)
	}
	if _, err := native.Run(t.Context(), exec.Command("/no/such/program"), json.RawMessage(`{}`), newVendor(0)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("one that is not there: %v", err)
	}

	ctx, giveUp := context.WithCancel(t.Context())
	v := newVendor(0)
	go func() { <-v.said; giveUp() }()
	if _, err := native.Run(ctx, plays("one that waits"), json.RawMessage(`{}`), v); !errors.Is(err, context.Canceled) {
		t.Errorf("one that is given up: %v, want %v", err, context.Canceled)
	}
}

// An answer is one also where its program does not end after it.
func TestAProgramThatStaysIsEnded(t *testing.T) {
	t.Parallel()
	cmd := plays("one that stays")
	answer, err := native.Run(t.Context(), cmd, json.RawMessage(`{}`), newVendor(0))
	if err != nil || string(answer) != `"stays"` {
		t.Errorf("it answered %s, %v", answer, err)
	}
	if cmd.ProcessState == nil {
		t.Error("its process is still there")
	}
}

// THE ENGINE RUNS NO MODULE THIS WAY: a process of its own holds nothing a module could
// not reach.
func TestTheEngineDoesNotImportIt(t *testing.T) {
	t.Parallel()
	out, err := exec.CommandContext(t.Context(), "go", "list", "-deps", "-f", "{{.ImportPath}}",
		"github.com/crewlet/crewlet/internal/engine").Output()
	if err != nil {
		t.Fatal(err)
	}
	links := strings.Fields(string(out))
	if !slices.Contains(links, "github.com/crewlet/crewlet/internal/engine") {
		t.Fatalf("go list named %d packages and not the engine among them", len(links))
	}
	if slices.Contains(links, "github.com/crewlet/crewlet/internal/module/host/native") {
		t.Error("internal/engine links internal/module/host/native, which runs a module's program with nothing to hold it")
	}
}
