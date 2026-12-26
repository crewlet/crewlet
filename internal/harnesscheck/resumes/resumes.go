// Package resumes is TEST-ONLY: sessions of Claude Code's, one per shape its
// resume decides by, with what the engine's model of that resume answers of each
// record and what the first request of each measured release's resume held of it.
//
// EVERY SESSION IS MADE UP, by the model's own suite, but for a few cut from runs
// of the harness on a scripted stand-in (executor/testdata/claude). None is a
// person's.
//
// TWO TESTS HOLD ONE FILE. The model's own suite holds its answers to the ones
// recorded (internal/sandbox/executor), and the daily check resumes each session
// on the newest release and holds its request to both: to the answers, since a
// record said to be sent and left out is words a relaunched run is never told
// (internal/harnesscheck); and to the newest release recorded, since one that
// leaves out what that sent has changed in a way the answers may not name.
//
// # When the daily check is red here
//
// Its line says which part it is ([Session.Differs]). THE MODEL IS WRONG: a run
// may not be told what its session no longer shows it, so it is urgent. Find what
// the release makes of the record, then restate the model
// (internal/sandbox/executor, threadChain) or answer the shape "cannot tell", and
// change the session's answers to those the model's suite prints. CHANGED SINCE a
// release: read whether the change costs a run anything, answer the shape as
// above, then record the release:
//
//	CREWLET_CHECK_HARNESS=claude-code CREWLET_CHECK_RECORD=/tmp/sessions.jsonl \
//	  go test -count=1 -v -run TheHarnessOnPath ./internal/harnesscheck
//
// with `claude` on PATH writes this file with that release's requests in it, none
// of an older one's taken out. Read the difference, then commit it as
// sessions.jsonl: the check never does.
//
// TO ADD A SESSION, add its line with the answers the model's suite prints and no
// requests, and record it as above. A record's words are its own ("mark3end"), so
// a request shows which it holds. Never a session of a person's.
package resumes

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

//go:embed sessions.jsonl
var recorded []byte

// Session is one session, its records numbered from 1 by line.
type Session struct {
	Name  string   `json:"name"`
	ID    string   `json:"id"`
	Lines []string `json:"lines"`
	// Answers is the model's answer of each line, one byte each: [Sent],
	// [NotSent] or [CannotTell], and [NoRecord] for a line that is none it reads.
	Answers string `json:"answers"`
	// Requests is what each release's first request held, a release and a set of
	// flags each, those alike together.
	Requests []Request `json:"requests,omitempty"`
}

// Resumes reports whether a resume of s is known to make a request: a session it
// finds no conversation in makes none, which is recorded as none of either.
func (s Session) Resumes() bool { return len(s.Requests) > 0 || strings.ContainsRune(s.Answers, Sent) }

// Request is what the first requests of By, each "<release> <flags>", held of
// each line, one byte each: [Held], [Left], [Part] or [Unseen].
type Request struct {
	By   []string `json:"by"`
	Held string   `json:"held"`
}

// The bytes of [Session.Answers] and of [Request.Held].
const (
	Sent       = 's'
	NotSent    = 'n'
	CannotTell = '?'
	NoRecord   = '-'

	Held   = 'h'
	Left   = 'l'
	Part   = 'p' // some of its words and not the others
	Unseen = '.' // a record that holds no words of its own
)

// Flags is every set of the flags its vendor's servers may set that a session is
// resumed under, by name: none set, each on, and each off.
var Flags = map[string]map[string]bool{
	"default": nil,
	"on":      {"tengu_foamy_spring": true, "tengu_warm_mochi": true, "tengu_sorted_metcalfe": true},
	"off":     {"tengu_foamy_spring": false, "tengu_warm_mochi": false, "tengu_sorted_metcalfe": false},
}

// Sessions is every session of the file.
func Sessions() ([]Session, error) {
	var out []Session
	lines := json.NewDecoder(bytes.NewReader(recorded))
	for {
		var s Session
		switch err := lines.Decode(&s); {
		case errors.Is(err, io.EOF):
			return out, nil
		case err != nil:
			return nil, fmt.Errorf("sessions.jsonl, session %d: %w", len(out)+1, err)
		}
		out = append(out, s)
	}
}

var marks = regexp.MustCompile(`mark\d+end`)

// sign is what a request would show of a record: words, or a block naming a call.
type sign struct{ kind, value string }

type block struct {
	Type      string          `json:"type"`
	Text      string          `json:"text"`
	ID        string          `json:"id"`
	ToolUseID string          `json:"tool_use_id"`
	Content   json.RawMessage `json:"content"`
}

// plainWords is the fewest bytes of an unmarked text taken for a record's own.
const plainWords = 13

// signs is what a request would show of line.
func signs(line string) []sign {
	var out []sign
	marked := marks.FindAllString(line, -1)
	for _, mark := range marked {
		out = append(out, sign{"words", mark})
	}
	var record struct {
		Message struct {
			Content json.RawMessage `json:"content"`
		} `json:"message"`
		Attachment struct {
			Type    string          `json:"type"`
			Content json.RawMessage `json:"content"`
		} `json:"attachment"`
	}
	if json.Unmarshal([]byte(line), &record) != nil {
		return nil
	}
	words := func(text string) {
		if len(marked) == 0 && len(text) >= plainWords {
			out = append(out, sign{"words", quoted(text)})
		}
	}
	var (
		text   string
		blocks []block
	)
	switch {
	case json.Unmarshal(record.Message.Content, &text) == nil:
		words(text)
	case json.Unmarshal(record.Message.Content, &blocks) == nil:
		for _, b := range blocks {
			switch b.Type {
			case "tool_use":
				out = append(out, sign{b.Type, b.ID})
			case "tool_result":
				// BY ITS WORDS where it has any: a request that leaves the result
				// out may hold one of the harness's own under the call's id.
				before := len(out)
				for _, said := range textsOf(b.Content) {
					words(said)
				}
				if len(marked) == 0 && len(out) == before {
					out = append(out, sign{b.Type, b.ToolUseID})
				}
			case "text":
				words(b.Text)
			}
		}
	}
	var added []string
	if record.Attachment.Type == "hook_additional_context" && json.Unmarshal(record.Attachment.Content, &added) == nil {
		for _, text := range added {
			words(text)
		}
	}
	slices.SortFunc(out, func(a, b sign) int { return strings.Compare(a.kind+a.value, b.kind+b.value) })
	return slices.Compact(out)
}

// textsOf is the texts of content, a string or a list of blocks.
func textsOf(content json.RawMessage) []string {
	var (
		text   string
		blocks []block
		out    []string
	)
	if json.Unmarshal(content, &text) == nil {
		return []string{text}
	}
	if json.Unmarshal(content, &blocks) == nil {
		for _, b := range blocks {
			out = append(out, b.Text)
		}
	}
	return out
}

// quoted is text as a JSON string holds it, its quotes left off, HTML unescaped.
func quoted(text string) string {
	var b bytes.Buffer
	e := json.NewEncoder(&b)
	e.SetEscapeHTML(false)
	_ = e.Encode(text) // a string always encodes
	return strings.TrimSuffix(strings.TrimPrefix(strings.TrimSpace(b.String()), `"`), `"`)
}

// HeldBy is what body, a request of the Messages API, holds of each line of s, as
// [Request.Held] states it.
func (s Session) HeldBy(body []byte) (string, error) {
	var request struct {
		Messages []struct {
			Content json.RawMessage `json:"content"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(body, &request); err != nil {
		return "", fmt.Errorf("a request is not one of the Messages API: %w", err)
	}
	// WRITTEN ANEW, so the words a request escapes another way read alike.
	var said strings.Builder
	calls := map[sign]bool{}
	for _, m := range request.Messages {
		var content any
		if err := json.Unmarshal(m.Content, &content); err != nil {
			return "", fmt.Errorf("a message's content: %w", err)
		}
		e := json.NewEncoder(&said)
		e.SetEscapeHTML(false)
		if err := e.Encode(content); err != nil {
			return "", fmt.Errorf("a message's content, written anew: %w", err)
		}
		var blocks []block
		if json.Unmarshal(m.Content, &blocks) != nil {
			continue // a message of one text
		}
		for _, b := range blocks {
			switch b.Type {
			case "tool_use":
				calls[sign{b.Type, b.ID}] = true
			case "tool_result":
				calls[sign{b.Type, b.ToolUseID}] = true
			}
		}
	}
	own, times := make([][]sign, len(s.Lines)), map[sign]int{}
	for i, line := range s.Lines {
		own[i] = signs(line)
		for _, sg := range own[i] {
			times[sg]++
		}
	}
	out := make([]byte, len(s.Lines))
	for i := range s.Lines {
		held, left := false, false
		for _, sg := range own[i] {
			if times[sg] > 1 {
				continue // another record's too: a request holding it shows neither
			}
			if calls[sg] || sg.kind == "words" && strings.Contains(said.String(), sg.value) {
				held = true
			} else {
				left = true
			}
		}
		switch {
		case held && left:
			out[i] = Part
		case held:
			out[i] = Held
		case left:
			out[i] = Left
		default:
			out[i] = Unseen
		}
	}
	return string(out), nil
}

// Differs is what a request that held held, made under flags, does otherwise than
// s says, each in one of two parts:
//
//   - THE MODEL IS WRONG: a record it answers sent is not in the request, whatever
//     any recording says.
//   - CHANGED SINCE the newest release recorded under those flags: a record that
//     one sent is left out, or one answered not sent is held. The newest alone,
//     since an older one's request may hold what every later one leaves out.
//
// THE CHECK NEVER MOVES A RECORDING: a newer one comes in by a commit somebody
// read (the package doc), or a slow drift would pass one release at a time.
func (s Session) Differs(flags, held string) []string {
	if len(held) != len(s.Lines) || len(s.Answers) != len(s.Lines) {
		return []string{fmt.Sprintf("%d lines, %d answers and %d records read of the request", len(s.Lines),
			len(s.Answers), len(held))}
	}
	var out []string
	by, before := s.newest(flags)
	for i := range s.Lines {
		was := byte(Unseen)
		if i < len(before) {
			was = before[i]
		}
		switch answer, got := s.Answers[i], held[i]; {
		case answer == Sent && (got == Left || got == Part):
			out = append(out, fmt.Sprintf("the model is wrong: record %d is said to be sent, "+
				"and the request leaves it out", i+1))
		case answer == NotSent && (got == Held || got == Part) && by == "":
			out = append(out, fmt.Sprintf("the model is wrong: record %d is said not to be sent, "+
				"and the request holds it", i+1))
		case answer == NotSent && (got == Held || got == Part) && was == Left:
			out = append(out, fmt.Sprintf("changed since %s: record %d was left out, "+
				"and the request holds it", by, i+1))
		case was == Held && got != Held:
			out = append(out, fmt.Sprintf("changed since %s: record %d was sent, "+
				"and the request leaves it out", by, i+1))
		}
	}
	return out
}

// newest is the newest release whose request under flags is recorded, and what
// that held; "" for none.
func (s Session) newest(flags string) (release, held string) {
	var at []int
	for _, r := range s.Requests {
		for _, by := range r.By {
			name, under, _ := strings.Cut(by, " ")
			if under != flags {
				continue
			}
			var numbers []int
			for part := range strings.SplitSeq(name, ".") {
				n, _ := strconv.Atoi(part) // the file's own releases, three numbers each
				numbers = append(numbers, n)
			}
			if release == "" || slices.Compare(numbers, at) > 0 {
				release, held, at = name, r.Held, numbers
			}
		}
	}
	return release, held
}

// Record files held, what the request of "<release> <flags>" held of each line,
// in place of what it was recorded to hold before.
func (s *Session) Record(by, held string) {
	var kept []Request
	filed := false
	for _, r := range s.Requests {
		r.By = slices.DeleteFunc(slices.Clone(r.By), func(b string) bool { return b == by })
		if r.Held == held {
			r.By, filed = append(r.By, by), true
		}
		if len(r.By) > 0 {
			kept = append(kept, r)
		}
	}
	if !filed {
		kept = append(kept, Request{By: []string{by}, Held: held})
	}
	for _, r := range kept {
		slices.Sort(r.By)
	}
	slices.SortFunc(kept, func(a, b Request) int { return strings.Compare(a.By[0], b.By[0]) })
	s.Requests = kept
}

// Write writes sessions as the file holds them.
func Write(w io.Writer, sessions []Session) error {
	e := json.NewEncoder(w)
	e.SetEscapeHTML(false)
	for _, s := range sessions {
		if err := e.Encode(s); err != nil {
			return fmt.Errorf("writing session %q: %w", s.Name, err)
		}
	}
	return nil
}
