package executor

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/crewlet/crewlet/internal/sandbox"
)

// A REPLY QWEN CODE ASKS FOR AGAIN IS STARTED OVER OR CONTINUED, and its stream
// tells neither apart: one cut at its length limit is asked for afresh under a
// higher one, once, and from then on continued, and one whose stream ended with
// no word of why is asked for afresh (recorded on 0.32.0). Its words streamed by
// then stay in the stream, so joining them all said a reply started over twice.
//
// THE PROMPT'S SIZE TELLS THEM APART, which the chat file states of each reply
// ([QwenCode.askedAgain]): the same question again is as large as it was, and a
// continuation carries the words so far, so it is larger. Never the count of
// tries or a limit, which differ by model and release. Recorded against a
// stand-in that counts what it is sent; no real model was asked.

// qwenReply is one assistant record of the chat file: its words, its request's
// whole prompt in tokens, 0 where none is stated, and whether it makes a call.
type qwenReply struct {
	text   string
	prompt int64
	calls  bool
}

// qwenLastStep is the replies recorded since the last thing the model was given,
// a message, a call's result or a compaction: what the answer is made of. unread
// is why the step is unknown, "" where it is not: a line there that did not
// read, or a compaction with replies of the same step before it.
type qwenLastStep struct {
	replies []qwenReply
	unread  string
}

// line reads one record. A call's reply ends its step, as its result follows it.
func (s *qwenLastStep) line(line []byte) {
	var rec struct {
		Type    string `json:"type"`
		Subtype string `json:"subtype"`
		Message struct {
			Parts []struct {
				Text    string          `json:"text"`
				Thought bool            `json:"thought"`
				Call    json.RawMessage `json:"functionCall"`
			} `json:"parts"`
		} `json:"message"`
		Usage struct {
			Prompt int64 `json:"promptTokenCount"`
		} `json:"usageMetadata"`
	}
	if len(strings.TrimSpace(string(line))) == 0 {
		return
	}
	if json.Unmarshal(line, &rec) != nil {
		s.unread = "a record that does not read"
		return
	}
	switch {
	case rec.Type == "assistant":
		reply := qwenReply{prompt: rec.Usage.Prompt}
		for _, part := range rec.Message.Parts {
			reply.calls = reply.calls || wireObject(part.Call)
			if !part.Thought {
				reply.text += part.Text
			}
		}
		s.replies = append(s.replies, reply)
	case rec.Type == "user", rec.Type == "tool_result":
		*s = qwenLastStep{}
	case rec.Type == "system" && rec.Subtype == "chat_compression" && len(s.replies) > 0:
		*s = qwenLastStep{unread: "a compaction"}
	}
}

// said is the step's words with each reply that was started over left out: one
// that makes no call and whose prompt is as large as the next one's.
func (s *qwenLastStep) said() string {
	var b strings.Builder
	for i, r := range s.replies {
		if i+1 < len(s.replies) && !r.calls && r.prompt > 0 && r.prompt == s.replies[i+1].prompt {
			continue
		}
		b.WriteString(r.text)
	}
	return b.String()
}

// keptReplies is which of streamed, the words of each request in order, the
// record's words are made of: whole pieces, the last among them. ok is false
// where they are not, so nothing is taken out that the record does not show.
func keptReplies(streamed []string, recorded string) (kept []string, ok bool) {
	rest := recorded
	first := len(streamed)
	keep := make([]bool, len(streamed))
	for i := len(streamed) - 1; i >= 0 && rest != ""; i-- {
		if head, fits := strings.CutSuffix(rest, streamed[i]); fits {
			rest, keep[i], first = head, true, i
		} else if first == len(streamed) {
			return nil, false
		}
	}
	if rest != "" || first == len(streamed) {
		return nil, false
	}
	for i, k := range keep {
		if k {
			kept = append(kept, streamed[i])
		}
	}
	return kept, true
}

// askedAgain implements [replyRecorder] off session's chat file.
func (QwenCode) askedAgain(ctx context.Context, box sandbox.Sandbox, session string, streamed []string) ([]string,
	error) {

	if !sandbox.ValidSessionID(session) {
		return nil, fmt.Errorf("%q is no session id Qwen Code is created under", session)
	}
	file, err := qwenChatFile(ctx, box, session)
	if err != nil {
		return nil, err
	}
	if file == "" {
		return nil, errChatFile
	}
	r, err := box.OpenFile(ctx, file)
	if err != nil {
		return nil, fmt.Errorf("opening %s: %w", file, err)
	}
	defer r.Close()
	var step qwenLastStep
	err = readLines(bufio.NewReaderSize(r, lineChunkBytes), maxLineBytes, func(line []byte) error {
		step.line(line)
		return nil
	}, func(int64) error {
		step.unread = "a record past what one line is read to"
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("reading %s: %w", file, err)
	}
	if step.unread != "" {
		return nil, fmt.Errorf("%s holds %s among the last reply's records", file, step.unread)
	}
	kept, ok := keptReplies(streamed, step.said())
	if !ok {
		return nil, fmt.Errorf("the last reply %s holds is not made of the replies the run streamed", file)
	}
	return kept, nil
}
