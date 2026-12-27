package harness

import (
	"errors"
	"reflect"
	"strings"
	"testing"
	"unicode/utf8"

	"gopkg.in/yaml.v3"

	"github.com/crewlet/crewlet/internal/providers/llm"
	"github.com/crewlet/crewlet/internal/providers/llm/harness/harnessprofile"
)

// The rules that read what a harness's own tools answered, in the shapes that the
// two measured harnesses record it in: Claude Code 2.1.358 gives each a block of a
// message, and Pi 1.12.0 a message of its own.

// answersInBlocks reads a stream as Claude Code's.
func answersInBlocks() map[string]any {
	return map[string]any{"events": []any{
		map[string]any{"match": []any{is([]any{"type"}, "start")}, "opens": true, "id": []any{"id"}},
		map[string]any{"match": []any{is([]any{"type"}, "delta")}, "delta": []any{"text"}},
		map[string]any{"match": []any{is([]any{"type"}, "assistant")}, "id": []any{"message", "id"}, "blocks": map[string]any{
			"path": []any{"message", "content"},
			"each": []any{map[string]any{"match": []any{is([]any{"type"}, "tool_use")},
				"call": map[string]any{"id": []any{"id"}, "name": []any{"name"}, "args": []any{"input"}}}},
		}},
		map[string]any{"match": []any{is([]any{"type"}, "user")}, "blocks": map[string]any{
			"path": []any{"message", "content"},
			"each": []any{map[string]any{"match": []any{is([]any{"type"}, "tool_result")},
				"answer": map[string]any{"id": []any{"tool_use_id"}, "text": []any{"content"}, "failed": []any{"is_error"}}}},
		}},
	}}
}

// A PHASE'S HOST IS TOLD THAT THE RECORD SHOWS THOSE ANSWERS, as it is asked to serve the
// run, and then each: it keeps such a call where it will learn how one ended. A seat's
// own profile reads none, whatever the harness records.
//
// Mutation: tell the host nothing of it, or read them for every profile.
func TestTheHostIsToldThatAnswersAreRecorded(t *testing.T) {
	t.Parallel()
	for name, reads := range map[string]bool{"a record read for them": true, "a seat's": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p := fakeClaude(t, fakeScript{Responses: []fakeResponse{
				{Calls: []fakeCall{{Name: "Bash", Args: map[string]any{"command": "make"}, Own: true, Answer: "built"}, {Name: "search"}}},
				{Text: "done"},
			}}, func(c *Config) {
				if !reads {
					return
				}
				shipped, _ := harnessprofile.Builtin("claude-code")
				raw, err := yaml.Marshal(shipped.Requests.Events)
				var events []any
				if err = errors.Join(err, yaml.Unmarshal(raw, &events)); err != nil {
					t.Fatal(err)
				}
				own := answersInBlocks()["events"].([]any)
				c.Overrides["requests"] = map[string]any{"events": append(events, own[len(own)-1])}
			})
			host := newTestHost(t, "search")
			if _, err := p.Complete(t.Context(), phase(host)); err != nil {
				t.Fatalf("Complete: %v", err)
			}
			host.mu.Lock()
			opts := host.opts[0]
			host.mu.Unlock()
			if opts.RecordsAnswers != reads {
				t.Errorf("the host was told that answers are recorded: %v, want %v", opts.RecordsAnswers, reads)
			}
			turns := host.latestTurns()
			if len(turns) != 2 || len(turns[0].Calls) != 2 || turns[0].Calls[1].Answer != nil {
				t.Fatalf("the host was told %+v, want two requests, and nothing of what its own tool answered", turns)
			}
			if got := turns[0].Calls[0].Answer; reads != (got != nil) || reads && (got.Text != "built" || got.Bytes != 5) {
				t.Errorf("the harness's own command is answered %+v", got)
			}
		})
	}
}

// calls is a response of request id that makes each call, by its id and its tool.
func calls(id string, made ...string) map[string]any {
	var blocks []any
	for i := 0; i < len(made); i += 2 {
		blocks = append(blocks, map[string]any{"type": "tool_use", "id": made[i], "name": made[i+1], "input": map[string]any{"n": i}})
	}
	return map[string]any{"type": "assistant", "message": map[string]any{"id": id, "content": blocks}}
}

// answered is a message that answers calls.
func answered(results ...map[string]any) map[string]any {
	blocks := make([]any, len(results))
	for i, r := range results {
		r["type"] = "tool_result"
		blocks[i] = r
	}
	return map[string]any{"type": "user", "message": map[string]any{"role": "user", "content": blocks}}
}

// WHAT A HARNESS'S OWN TOOL ANSWERED IS READ INTO THE CALL IT ANSWERS, and told as it
// is read: the request that asked for it is told again, with the instant that its
// model answered at, which is not when its call was answered. An answer to a call of
// the host's is its own already, and one to a call never shown is nobody's.
//
// Mutation: give the host's call its answer, tell nothing until the next request, or
// date the request by its call's answer.
func TestAnAnswerIsReadIntoItsCall(t *testing.T) {
	t.Parallel()
	r, host, _ := readerOver(t, answersInBlocks(), nil)
	feed(t, r, map[string]any{"type": "start", "id": "m1"}, calls("m1", "t1", "Bash", "t2", "mcp__crewlet__search", "t3", "Read"))
	asked := host.latestTurns()
	if len(asked) != 1 || len(asked[0].Calls) != 3 || asked[0].Calls[0].Answer != nil {
		t.Fatalf("the host was told %+v, want one request with its three calls unanswered", asked)
	}
	feed(t, r, answered(
		map[string]any{"tool_use_id": "t2", "content": "the engine's own"},
		map[string]any{"tool_use_id": "t1", "is_error": true, "content": []any{
			map[string]any{"type": "text", "text": "Exit code 2"}, map[string]any{"type": "image"},
			map[string]any{"type": "text", "text": "no rule to make"}}},
		map[string]any{"tool_use_id": "t9", "content": "to nobody"},
	))
	told := host.latestTurns()
	want := []*llm.CallAnswer{{Text: "Exit code 2\n[image]\nno rule to make", Bytes: 35, Failed: true}, nil, nil}
	for i, answer := range want {
		if got := told[0].Calls[i]; !reflect.DeepEqual(got.Answer, answer) {
			t.Errorf("%s is answered %+v, want %+v", got.Name, got.Answer, answer)
		}
	}
	if len(told) != 1 || !told[0].Seen.Equal(asked[0].Seen) {
		t.Errorf("the request is told as %+v, want it seen at %v still", told, asked[0].Seen)
	}
	if asked[0].Calls[0].Answer != nil {
		t.Error("what the host was told before has changed under it")
	}
}

// AN ANSWER MOVES NO REQUEST ON. One that comes while the next request is being
// written is read into its own, and what follows it is the next one's still.
//
// Mutation: make the request that an answer belongs to the current one.
func TestAnAnswerMovesNoRequestOn(t *testing.T) {
	t.Parallel()
	r, host, _ := readerOver(t, answersInBlocks(), nil)
	feed(t, r,
		map[string]any{"type": "start", "id": "m1"}, calls("m1", "t1", "Bash"),
		map[string]any{"type": "start", "id": "m2"}, map[string]any{"type": "delta", "text": "half of it"},
		answered(map[string]any{"tool_use_id": "t1", "content": "built"}),
		map[string]any{"type": "delta", "text": ", and the rest"},
	)
	r.finish()
	turns := host.latestTurns()
	if len(turns) != 2 || turns[0].Text != "" || turns[1].Text != "half of it, and the rest" {
		t.Fatalf("the host was told %+v, want the second request's prose whole and its own", turns)
	}
	if got := turns[0].Calls[0].Answer; got == nil || got.Text != "built" || got.Failed {
		t.Errorf("the first request's call is answered %+v", got)
	}
}

// AN ANSWER MAY BE A LINE OF ITS OWN, and what is kept of a long one is its opening,
// cut between two characters, with the size of the whole.
//
// Mutation: keep it whole, or say the size of what was kept.
func TestALongAnswerIsKeptAsItsOpening(t *testing.T) {
	t.Parallel()
	r, host, _ := readerOver(t, map[string]any{"events": []any{
		map[string]any{"match": []any{is([]any{"message", "role"}, "assistant")}, "id": []any{"id"},
			"call": map[string]any{"id": []any{"message", "call"}, "name": []any{"message", "tool"}}},
		map[string]any{"match": []any{is([]any{"message", "role"}, "toolResult")}, "answer": map[string]any{
			"id": []any{"message", "toolCallId"}, "text": []any{"message", "content"}, "failed": []any{"message", "isError"}}},
	}}, nil)
	long := strings.Repeat("é", answerKept)
	feed(t, r,
		map[string]any{"id": "1", "message": map[string]any{"role": "assistant", "call": "c1", "tool": "bash"}},
		map[string]any{"id": "2", "message": map[string]any{"role": "toolResult", "toolCallId": "c1", "isError": false,
			"content": []any{map[string]any{"type": "text", "text": long}}}},
	)
	turns := host.latestTurns()
	if len(turns) != 1 || turns[0].Calls[0].Answer == nil {
		t.Fatalf("the host was told %+v, want the one request with its call answered", turns)
	}
	got := turns[0].Calls[0].Answer
	if len(got.Text) > answerKept || len(got.Text) < answerKept-4 || !utf8.ValidString(got.Text) || !strings.HasSuffix(got.Text, "…") {
		t.Errorf("%d bytes of it are kept, ending %q, want the %d that a model reads and a mark", len(got.Text), got.Text[len(got.Text)-6:], answerKept)
	}
	if got.Bytes != len(long) || got.Failed {
		t.Errorf("it is said to be %d bytes, failed %v, want %d of a call that worked", got.Bytes, got.Failed, len(long))
	}
}
