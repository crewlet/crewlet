package executor

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/sandbox"
)

// chatCountHarness is how the differential counts one harness's chat file: a
// fresh count on the walk and its whole-line oracle, its fixtures and
// variants, the archive member its take names, and its release; twices, none
// for a count that takes a key's last value as its harness's own read does;
// and lines holding media of n bytes in every place it writes it, a figure of
// it none's (media) or the medium's own (sized).
type chatCountHarness struct {
	name             string
	walk             func() chatCounter
	whole            func() countWhole
	fixtures         []chatFixture
	base             string
	variants, twices []string
	media, sized     func(n int) []string
	member           func(string) bool
	memberName       string
	release          string
}

// chatCountHarnesses is Qwen Code's and Copilot CLI's.
func chatCountHarnesses(t *testing.T) []chatCountHarness {
	t.Helper()
	return []chatCountHarness{
		{name: "qwen", walk: func() chatCounter { return new(qwenCounting) },
			whole:    func() countWhole { return new(qwenCountingWhole) },
			fixtures: chatFixtures(t, "qwen/0.28.4", "chat-*.jsonl"), base: qwenCountBase,
			variants: qwenCountVariants(), twices: qwenCountTwices(),
			media: qwenMediaLines, sized: qwenCountMediaLines, member: qwenChatMember,
			memberName: qwenMember.Name, release: qwenRelease()},
		{name: "copilot", walk: func() chatCounter { return newCopilotCounting(nil) },
			whole:    func() countWhole { return new(copilotCountingWhole) },
			fixtures: chatFixtures(t, "copilot/1.0.129", "*.events*.jsonl"), base: copilotCountBase,
			variants: copilotCountVariants(), media: copilotMediaLines, sized: func(int) []string { return nil },
			member:     func(name string) bool { return copilotJournal(copilotCountSession, name) },
			memberName: copilotSessionState + "/" + copilotCountSession + "/events.jsonl", release: "1.0.129"},
	}
}

// chatCountHarnessOf is the harness of [chatCountHarnesses] named name.
func chatCountHarnessOf(t *testing.T, name string) chatCountHarness {
	t.Helper()
	i := slices.IndexFunc(chatCountHarnesses(t), func(h chatCountHarness) bool { return h.name == name })
	if i < 0 {
		t.Fatalf("no count harness %q", name)
	}
	return chatCountHarnesses(t)[i]
}

// qwenCountBase is a Qwen Code reply that anchors a count.
const qwenCountBase = `{"uuid":"a0","type":"assistant","message":{"role":"model","parts":[{"text":"ok"}]},` +
	`"usageMetadata":{"promptTokenCount":1000,"candidatesTokenCount":10,"totalTokenCount":1010}}`

// qwenCountVariants is a line of every shape Qwen Code's count reads, each
// member in every shape its whole-line decode took or refused.
func qwenCountVariants() []string {
	long, past := strings.Repeat("i", 300), strings.Repeat("r", sandbox.RestartIDMaxBytes+1)
	at := strings.Repeat("r", sandbox.RestartIDMaxBytes)
	msg := func(kind, message string) string {
		return `{"uuid":"u1","type":"` + kind + `","message":` + message + `}`
	}
	var out []string
	for _, m := range []string{`null`, `"words"`, `5`, `[1,{"parts":[]}]`, `true`, `{}`, `{"parts":null}`,
		`{"parts":[]}`, `{"parts":"x"}`, `{"parts":[1]}`, `{"parts":[null]}`, `{"role":"user","parts":[{"text":"hi é 😀 \u0001"}]}`,
		` { "role" : "user" , "parts" : [ { "text" : "spaced" } ] } `,
		`{"parts":[{"inlineData":{"mimeType":"image/png","data":"AA=="}}]}`,
		`{"parts":[{"fileData":{"fileUri":"f"}},{"inlineData":null},{"inlineData":{},"fileData":{}}]}`,
		`{"parts":[{"functionCall":{"id":"c1","name":"n","args":{"a":1}}}]}`,
		`{"parts":[{"functionCall":{"id":"c2"}},{"functionCall":{"id":"c3"}}]}`,
		`{"parts":[{"functionResponse":{"id":"c1","name":"n","response":{"output":"o"}}}]}`,
		`{"parts":[{"functionResponse":{"id":"c2","parts":[{"inlineData":{}},null,{"fileData":{}}]}}]}`,
		`{"parts":[{"functionResponse":{"id":"c3","parts":null}}]}`,
		`{"parts":[{"functionResponse":{"id":"c3","parts":"x"}}]}`,
		// Images to the compaction's, which count, and as many beside a part
		// that does not read, which do not.
		`{"parts":[` + strings.Repeat(`{"inlineData":{}},`, qwenImageCompaction-1) + `{"fileData":{}}]}`,
		`{"parts":[` + strings.Repeat(`{"inlineData":{}},`, qwenImageCompaction) +
			`{"functionResponse":{"id":"c3","parts":"x"}}]}`,
		`{"parts":[{"functionResponse":{"id":"c3","parts":[1]}}]}`,
		`{"parts":[{"functionResponse":"an answer of words"},{"functionCall":{"id":"c9"}}]}`,
		`{"parts":[{"functionResponse":[1,2]}]}`, `{"parts":[{"functionResponse":5}]}`,
		`{"parts":[{"functionResponse":null},{"functionCall":null}]}`,
		`{"parts":[{"functionCall":{"id":5}}]}`, `{"parts":[{"functionCall":{}}]}`, `{"parts":[{"functionCall":"x"}]}`,
		`{"parts":[{"functionResponse":{"id":5}},{"inlineData":{}}]}`,
		`{"parts":[{"functionCall":{"id":"c4"},"functionResponse":{"id":"c4"}}]}`,
		`{"parts":[{"functionCall":{"id":"` + long + `"}}]}`,
		`{"parts":[{"functionResponse":{"id":"` + long + `","response":{}}}]}`,
		`{"parts":[{"functionResponse":{"id":"c1","response":{"output":"a \"quoted\" \\ ☃ answer"}},"text":"t"}]}`,
	} {
		for _, kind := range []string{"user", "assistant", "tool_result"} {
			out = append(out, msg(kind, m))
		}
	}
	for _, usage := range []string{`null`, `"x"`, `{}`, `{"promptTokenCount":null}`, `{"promptTokenCount":1.5}`,
		`{"promptTokenCount":"1"}`, `{"promptTokenCount":0,"totalTokenCount":500}`, `{"totalTokenCount":500}`,
		`{"promptTokenCount":100,"candidatesTokenCount":-5,"thoughtsTokenCount":3,"totalTokenCount":50}`,
		`{"promptTokenCount":100,"totalTokenCount":5000}`, `{"promptTokenCount":1e2}`, `5`,
		`{"promptTokenCount":-1,"totalTokenCount":9}`, `{"totalTokenCount":null}`, `{"promptTokenCount":200,"x":"y"}`} {
		out = append(out, `{"type":"assistant","message":{"parts":[{"text":"r"}]},"usageMetadata":`+usage+`}`,
			`{"usageMetadata":`+usage+`,"message":{"parts":[]},"type":"assistant"}`)
	}
	history := `[{"role":"user","parts":[{"text":"<state_snapshot>s</state_snapshot>"}]},` +
		`{"role":"model","parts":[{"functionCall":{"id":"h1"}},{"inlineData":{}}]},` +
		`{"role":"user","parts":[{"functionResponse":{"id":"h1","response":{"o":"x"},"parts":[{"inlineData":{}}]}}]},` +
		`null,"a string",7,{"parts":"bad"}]`
	for _, payload := range []string{``, `null`, `"x"`, `{}`, `{"info":null,"compressedHistory":[]}`,
		`{"info":{"newTokenCount":500},"compressedHistory":` + history + `}`,
		`{"compressedHistory":` + history + `,"info":{"newTokenCount":500,"originalTokenCount":9}}`,
		`{"info":"x","compressedHistory":[]}`, `{"info":{"newTokenCount":1.5},"compressedHistory":[]}`,
		`{"info":{"newTokenCount":0},"compressedHistory":[]}`, `{"info":{"newTokenCount":null},"compressedHistory":[]}`,
		`{"info":{"newTokenCount":-3},"compressedHistory":[]}`,
		`{"info":{"newTokenCount":500},"compressedHistory":"x"}`, `{"info":{"newTokenCount":500},"compressedHistory":null}`,
		`{"info":{"newTokenCount":500}}`} {
		member := ``
		if payload != `` {
			member = `,"systemPayload":` + payload
		}
		for _, uuid := range []string{`"c0"`, `"` + at + `"`, `"` + past + `"`, `"` + long + `"`, `5`, `null`} {
			out = append(out, `{"uuid":`+uuid+`,"type":"system","subtype":"chat_compression"`+member+`}`)
		}
		out = append(out, `{"subtype":"chat_compression"`+member+`,"uuid":"c1","type":"system"}`)
	}
	out = append(out, append(qwenMediaLines(chatMediaKB), qwenCountMediaLines(chatMediaKB)...)...)
	return append(out, `{"uuid":"u","message":{"parts":[{"text":"no type"}]}}`,
		`{"type":null,"message":{"parts":[]}}`, `{"type":5}`, `{"type":"`+long+`"}`, `{"type":"system","subtype":5}`,
		`{"type":"system","subtype":"slash_command","message":{"parts":[{"text":"not counted"}]}}`,
		`{"type":"info","message":{"parts":[{"functionCall":{"id":"z"}}]}}`,
		`{"message":{"parts":[{"functionCall":{"id":"late"}}]},"type":"assistant"}`,
		`{"type":"user","Message":{"parts":[{"text":"another key"}]}}`)
}

// copilotCountSession is the session whose journal the differential packs, and
// copilotCountBase names its model, its tools' size and then its own.
const (
	copilotCountSession = "55555555-5555-4555-8555-555555555555"
	copilotCountBase    = `{"type":"session.start","data":{"selectedModel":"a-model","contextTier":"default"},"id":"s0"}` + "\n" +
		`{"type":"session.usage_record","data":{"usage":{"interactionType":"conversation-agent",` +
		`"toolTokenCount":7594}},"id":"b0"}` + "\n" +
		`{"type":"session.shutdown","data":{"systemTokens":4807,"conversationTokens":130},"id":"b1"}`
)

// copilotMediaLines are the journal lines that hold media of n bytes: the one
// place 1.0.129 writes an image, which the lines showing it name.
func copilotMediaLines(n int) []string {
	return []string{`{"type":"session.binary_asset","data":{"assetId":"sha256:0a","type":"image","mimeType":"image/png",` +
		`"data":"` + strings.Repeat("A", n) + `","byteLength":7},"id":"m1"}`}
}

// copilotCountVariants is a line of every shape Copilot's count reads, each
// member in every shape its whole-line decode takes or refuses.
func copilotCountVariants() []string {
	at, past := strings.Repeat("r", sandbox.RestartIDMaxBytes), strings.Repeat("r", sandbox.RestartIDMaxBytes+1)
	long := strings.Repeat("i", transcriptNameMaxBytes+1)
	object := func(members ...string) string {
		return "{" + strings.Join(slices.DeleteFunc(members, func(m string) bool { return m == "" }), ",") + "}"
	}
	event := func(kind, data string) string {
		return `{"type":"` + kind + `","data":` + data + `,"id":"e1","timestamp":"2026-12-19T22:12:30.134Z","parentId":null}`
	}
	ids := []string{`"a0"`, `"` + at + `"`, `"` + past + `"`, `"` + long + `"`, `""`, `5`, `null`, `["a"]`}
	var out []string
	for _, figures := range []string{``, `"systemTokens":5,"conversationTokens":6`, `"systemTokens":5`,
		`"conversationTokens":6`, `"systemTokens":0,"conversationTokens":6`, `"systemTokens":5,"conversationTokens":0`,
		`"systemTokens":-5,"conversationTokens":6`, `"systemTokens":5.5,"conversationTokens":6`,
		`"systemTokens":"5","conversationTokens":6`, `"systemTokens":null,"conversationTokens":6`,
		`"systemTokens":5e1,"conversationTokens":6`, `"systemTokens":99999999999999999999,"conversationTokens":6`,
		`"systemTokens":[5],"conversationTokens":{"n":6}`} {
		out = append(out, event("session.shutdown", object(figures)))
		for _, success := range []string{``, `"success":true`, `"success":false`, `"success":null`, `"success":"false"`} {
			out = append(out, event("session.compaction_complete", object(success, `"compactionAttemptId":"c0"`, figures)))
		}
	}
	for _, id := range ids {
		out = append(out, event("session.compaction_complete", object(`"compactionAttemptId":`+id,
			`"systemTokens":5,"conversationTokens":6`, `"summaryContent":"<overview>é 😀</overview>"`)))
		for _, kind := range []string{"session.context_cleared", "session.truncation", "session.snapshot_rewind", "user.message"} {
			out = append(out, `{"id":`+id+`,"type":"`+kind+`","data":{"messagesCleared":7}}`,
				`{"type":"`+kind+`","data":{"content":"w"},"agentId":`+id+`,"id":"e2"}`)
		}
	}
	for _, word := range append(ids, `"vendor/a model"`, `"a \"quoted\" model"`, `"é"`) {
		out = append(out, event("session.start", object(`"selectedModel":`+word, `"contextTier":null`)),
			event("session.resume", object(`"contextTier":`+word, `"selectedModel":"another"`)),
			event("session.model_change", object(`"previousModel":"a-model"`, `"newModel":`+word, `"contextTier":"long_context"`)),
			`{"type":"session.model_change","agentId":"a1","data":{"newModel":`+word+`}}`)
	}
	for _, usage := range []string{`null`, `"x"`, `[]`, `{}`, `{"toolTokenCount":9000}`,
		`{"interactionType":"conversation-agent","toolTokenCount":9000}`, `{"interactionType":"conversation-agent"}`,
		`{"toolTokenCount":9000,"interactionType":"conversation-agent","inputTokens":5}`,
		`{"interactionType":"conversation-agent","toolTokenCount":100}`,
		`{"interactionType":"conversation-agent","toolTokenCount":9000.5}`,
		`{"interactionType":"conversation-agent","toolTokenCount":"9000"}`,
		`{"interactionType":"conversation-subagent","toolTokenCount":9000}`, `{"interactionType":5,"toolTokenCount":9000}`,
		`{"interactionType":null,"toolTokenCount":9000}`} {
		out = append(out, event("session.usage_record", object(`"usage":`+usage)))
	}
	out = append(out, `{"type":"session.usage_record","agentId":"a1","data":{"usage":{"interactionType":`+
		`"conversation-agent","toolTokenCount":9000}}}`)
	for _, list := range []string{`null`, `"x"`, `{}`, `[]`, `[{"toolCallId":"c1"}]`, `[1,null,"x",[2,3]]`} {
		out = append(out, event("assistant.message", object(`"content":"w"`, `"toolRequests":`+list)),
			event("user.message", object(`"content":"w"`, `"attachments":`+list)),
			event("tool.execution_complete", object(`"toolCallId":"c1"`, `"result":{"content":"o","binaryResultsForLlm":`+list+`}`)),
			event("tool.execution_complete", object(`"success":false`, `"result":`+list)))
	}
	for _, data := range []string{`null`, `"x"`, `[1]`, `7`, `{}`, `{"content":"w"}`, `{"clientTurnId":5}`, `{"clientTurnId":"t"}`,
		`{"delivery":true}`, `{"delivery":null}`, `{"retainedInputMessages":3}`, `{"data":"AA=="}`, `{"data":{"a":1}}`,
		`{"hookInvocationId":"h","hookType":"agentStop","success":true}`,
		`{"hookInvocationId":"h","hookType":"agentStop","success":true,"output":{"a":"b"}}`} {
		for _, kind := range []string{"hook.end", "hook.start", "user.message", "system.message", "session.binary_asset",
			"session.info", "session.start", "session.tool_baseline", "assistant.turn_end", "tool.execution_start",
			"session.kind_of_a_later_release"} {
			out = append(out, event(kind, data))
		}
	}
	out = append(out, copilotMediaLines(chatMediaKB)...)
	return append(out, `{"data":{"content":"no type"}}`, `{"type":null,"data":{}}`, `{"type":5}`, `{"type":""}`,
		`{"type":"`+long+`","data":{}}`, `{"type":"hook.end"}`, `{"type":"user.message"}`,
		`{"type":"user.message","timestamp":5}`, `{"type":"user.message","Data":{"clientTurnId":5}}`,
		`{"data":{"systemTokens":5,"conversationTokens":6},"id":"late","type":"session.shutdown"}`,
		`{"data":{"assetId":"sha256:0a","data":"AAAA"},"type":"session.binary_asset"}`,
		` { "type" : "user.message" , "data" : { "content" : "spaced \u0001 \"quoted\" ☃" } } `)
}

// qwenCountTwices is a line of every member Qwen Code's count reads written
// twice ([twice]).
func qwenCountTwices() []string {
	return []string{
		`{"type":"user","type":"user","message":{"parts":[]}}`,
		`{"uuid":"a","uuid":"b","type":"system","subtype":"chat_compression","systemPayload":{}}`,
		`{"type":"system","subtype":"x","subtype":"chat_compression","systemPayload":{}}`,
		`{"type":"user","message":{"parts":[]},"message":{"parts":[{"text":"x"}]}}`,
		`{"type":"assistant","usageMetadata":{},"usageMetadata":{"promptTokenCount":5}}`,
		`{"type":"assistant","usageMetadata":{"promptTokenCount":5,"promptTokenCount":9}}`,
		`{"type":"system","subtype":"chat_compression","systemPayload":{},"systemPayload":{"info":{}}}`,
		`{"type":"system","subtype":"chat_compression","systemPayload":{"info":{"newTokenCount":5},"info":{}}}`,
		`{"type":"system","subtype":"chat_compression","systemPayload":{"info":{"newTokenCount":5,"newTokenCount":6},` +
			`"compressedHistory":[]}}`,
		`{"type":"system","subtype":"chat_compression","systemPayload":{"compressedHistory":[],"compressedHistory":[]}}`,
		`{"type":"user","message":{"parts":[],"parts":[]}}`,
		`{"type":"user","message":{"parts":[{"inlineData":{},"inlineData":null}]}}`,
		`{"type":"user","message":{"parts":[{"fileData":{},"fileData":null}]}}`,
		`{"type":"user","message":{"parts":[{"functionCall":{"id":"a"},"functionCall":{}}]}}`,
		`{"type":"user","message":{"parts":[{"functionCall":{"id":"a","id":"b"}}]}}`,
		`{"type":"user","message":{"parts":[{"functionResponse":{},"functionResponse":{"id":"a"}}]}}`,
		`{"type":"user","message":{"parts":[{"functionResponse":{"id":"a","id":"b"}}]}}`,
		`{"type":"user","message":{"parts":[{"functionResponse":{"parts":[],"parts":[]}}]}}`,
		`{"type":"user","message":{"parts":[{"functionResponse":{"parts":[{"inlineData":{},"inlineData":{}}]}}]}}`,
		`{"type":"user","message":{"parts":[{"functionResponse":{"parts":[{"fileData":{},"fileData":{}}]}}]}}`,
	}
}

// eachChatCountRecord hands each every chat file the differential counts for
// h, one at a time: each recording whole, each variant alone after the base,
// torn, and after each count recording, every variant at once after the base,
// and lines at and past the bound. Each record is its own subtest of t, run
// beside the others, and built only once its subtest runs: every subtest waits
// for t to return, and records built before held thousands of them, most of a
// mebibyte each, at once (#2432).
func eachChatCountRecord(t *testing.T, h chatCountHarness, check func(t *testing.T, name, record string)) {
	each := func(name string, record func() string) {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			check(t, name, record())
		})
	}
	var replayed []chatFixture
	for _, f := range h.fixtures {
		each(f.name, func() string { return strings.Join(f.lines, "\n") + "\n" })
		if strings.Contains(f.name, "/count/") {
			replayed = append(replayed, f)
		}
	}
	for i, v := range append(h.variants, boundedLines()...) {
		each(fmt.Sprintf("line %d %.80q", i, v), func() string { return h.base + "\n" + v + "\n" + h.base + "\n" })
		each(fmt.Sprintf("torn line %d", i), func() string { return h.base + "\n" + v })
		for _, f := range replayed {
			each(fmt.Sprintf("line %d after %s", i, f.name), func() string {
				return strings.Join(f.lines, "\n") + "\n" + v + "\n"
			})
		}
	}
	every := strings.Join(h.variants, "\n") + "\n"
	each("every line", func() string { return h.base + "\n" + every })
	pad := func(n int) string {
		line := h.base[strings.LastIndexByte(h.base, '\n')+1:]
		return line[:len(line)-1] + `,"pad":"` + strings.Repeat("x", n-len(line)-len(`,"pad":""`)) + `"}`
	}
	each("a line at the bound", func() string { return h.base + "\n" + pad(codexRolloutLineMaxBytes) + "\n" + h.base + "\n" })
	each("a line past the bound", func() string {
		return h.base + "\n" + pad(codexRolloutLineMaxBytes+1) + "\n" + h.base + "\n"
	})
	each("a last line past the bound, torn", func() string { return h.base + "\n" + pad(codexRolloutLineMaxBytes+1) })
}

// A CHAT COUNT ON THE WALK IS ITS WHOLE-LINE READ (chatcountwhole_internal_test.go):
// Qwen Code's and Copilot CLI's, over every recorded file and a line of every
// shape each reads, alone, torn, after each count recording and all at once, at
// and past the line bound, with what a take's scrub took out and without; and the
// meter reads the same in 17-byte pieces. A COUNT BELOW ITS ORACLE'S would hand a
// call a held telling never owed: no case may differ.
//
// Mutation: a Qwen Code message a byte short; a part's answer, a call or a
// compression's summary dropped; or images counted in parts that do not read. A
// Copilot line's break left out, a torn one that is whole dropped, or a subagent's
// model taken for the session's.
func TestAChatCountOnTheWalkIsItsWholeLineRead(t *testing.T) {
	t.Parallel()
	for _, h := range chatCountHarnesses(t) {
		eachChatCountRecord(t, h, func(t *testing.T, name, record string) {
			walk := h.walk()
			marks, err := countChat(h.release, h.release, func() error {
				return chatFileLines(t.Context(), strings.NewReader(record), walk, new(passBudget))
			})
			whole := h.whole()
			wantMarks, wantErr := countWholeOf(t.Context(), whole, []byte(record), h.release, h.release)
			// A RECORDING HOLDING A KEY TWICE (round.key-twice, a record's type)
			// is unread on the walk, whatever its oracle reads ([twice]).
			twiced := strings.Contains(name, "key-twice")
			for _, taken := range []int64{0, 7, 1 << 20} {
				got, want := walk.count(marks, taken), whole.count(wantMarks, taken)
				if twiced && got.Mark == sandbox.CountUnread {
					continue
				}
				if fmt.Sprint(err) != fmt.Sprint(wantErr) || !sameCount(got, want) {
					t.Errorf("%s %s, %d taken: counts %s (%v), want %s (%v)", h.name, name, taken, countString(got),
						err, countString(want), wantErr)
				}
			}
			// WHAT IT WAS MADE UNDER, of a harness whose count is made under one.
			type anchored interface{ anchor() string }
			if whole, ok := whole.(anchored); ok {
				if got := walk.(anchored).anchor(); got != whole.anchor() {
					t.Errorf("%s %s: made under %q, want %q", h.name, name, got, whole.anchor())
				}
			}
			read, err := chatMeter(t.Context(), h.walk(), &exportPieces{r: bytes.NewReader(tarGzOf(t, h.memberName,
				[]byte(record))), n: 17}, h.member, h.release, h.release, new(passBudget))
			if want := whole.count(wantMarks, 0); (!twiced || read.count.Mark != sandbox.CountUnread) &&
				(fmt.Sprint(err) != fmt.Sprint(wantErr) || !sameCount(read.count, want)) {
				t.Errorf("%s %s in pieces: the meter counts %s (%v), want %s (%v)", h.name, name,
					countString(read.count), err, countString(want), wantErr)
			}
		})
	}
}

// A CHAT COUNT'S KEY WRITTEN TWICE LEAVES IT UNREAD: the whole-line decode
// merged an object written twice where the walk keeps the last, so neither
// reading is the one a harness's JSON.parse makes; no harness writes one, and
// a count that cannot say which is no bound. Every member Qwen Code's count
// reads is written twice, after an anchor; Copilot's keeps the last throughout.
//
// Mutation: drop the twice check of any one member: its row goes red.
func TestAChatCountsKeyWrittenTwiceLeavesItUnread(t *testing.T) {
	t.Parallel()
	for _, h := range chatCountHarnesses(t) {
		for _, line := range h.twices {
			walk := h.walk()
			if err := chatFileLines(t.Context(), strings.NewReader(h.base+"\n"+line+"\n"), walk, new(passBudget)); err != nil {
				t.Fatalf("%s %s: %v", h.name, line, err)
			}
			if got := walk.count(0, 0); got.Mark != sandbox.CountUnread {
				t.Errorf("%s %s: counts %s, want unread", h.name, line, countString(got))
			}
		}
	}
}

// A CHAT COUNT PAST ITS CALLS' BOUND IS UNREAD: a Qwen Code message of more
// than [qwenCountIDs] calls, or more left open, is unread rather than held;
// one at the bound is counted as its whole-line read counts it.
//
// Mutation: lift the bound, or count one more toward it: a case fails.
func TestAChatCountPastItsCallsBoundIsUnread(t *testing.T) {
	t.Parallel()
	calls := func(n int, part func(i int) string) string {
		parts := make([]string, n)
		for i := range parts {
			parts[i] = part(i)
		}
		return strings.Join(parts, ",")
	}
	qwenOpen := func(from, n int) string {
		return `{"type":"assistant","message":{"parts":[` + calls(n, func(i int) string {
			return fmt.Sprintf(`{"functionCall":{"id":"c%d"}}`, from+i)
		}) + `]}}`
	}
	for _, c := range []struct {
		name   string
		line   string
		unread bool
	}{
		{"a qwen message at the bound", qwenOpen(0, qwenCountIDs), false},
		{"a qwen message past it", qwenOpen(0, qwenCountIDs+1), true},
		{"qwen calls open past it", qwenOpen(0, qwenCountIDs) + "\n" + qwenOpen(qwenCountIDs, 1), true},
	} {
		h := chatCountHarnessOf(t, "qwen")
		record := h.base + "\n" + c.line + "\n"
		walk := h.walk()
		if err := chatFileLines(t.Context(), strings.NewReader(record), walk, new(passBudget)); err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		got := walk.count(0, 0)
		whole := h.whole()
		marks, _ := countWholeOf(t.Context(), whole, []byte(record), h.release, h.release)
		want := whole.count(marks, 0)
		switch {
		case c.unread && got.Mark != sandbox.CountUnread:
			t.Errorf("%s: counts %s, want unread", c.name, countString(got))
		case !c.unread && (got.Mark == sandbox.CountUnread || !sameCount(got, want)):
			t.Errorf("%s: counts %s, want %s", c.name, countString(got), countString(want))
		}
	}
}

// A CHAT COUNT'S RESTART NO COUNT CARRIES LEAVES IT UNREAD: a Qwen Code
// compression's uuid past [sandbox.RestartIDMaxBytes] or past the walk's word
// bound names no restart a record carries, so the count is unread as it is
// read; one at the bound is its restart.
//
// Mutation: drop the length check from the count: a case fails.
func TestAChatCountsRestartNoCountCarriesLeavesItUnread(t *testing.T) {
	t.Parallel()
	h := chatCountHarnessOf(t, "qwen")
	for _, n := range []int{sandbox.RestartIDMaxBytes, sandbox.RestartIDMaxBytes + 1, 300} {
		id := strings.Repeat("r", n)
		record := `{"uuid":"` + id + `","type":"system","subtype":"chat_compression","systemPayload":` +
			`{"info":{"newTokenCount":500},"compressedHistory":[]}}` + "\n"
		walk := h.walk()
		if err := chatFileLines(t.Context(), strings.NewReader(record), walk, new(passBudget)); err != nil {
			t.Fatal(err)
		}
		got := walk.count(0, 0)
		restart, named := got.Restarted()
		switch {
		case n <= sandbox.RestartIDMaxBytes && (got.Mark != "" || restart != id):
			t.Errorf("an id of %d: counts %s, want a bound restarted at it", n, countString(got))
		case n > sandbox.RestartIDMaxBytes && (got.Mark != sandbox.CountUnread || named):
			t.Errorf("an id of %d: counts %s, want unread", n, countString(got))
		}
	}
}

// sameCount reports whether two counts are the same.
func sameCount(a, b *sandbox.ResumedCount) bool { return countString(a) == countString(b) }

// countString is a count as the differential compares it.
func countString(c *sandbox.ResumedCount) string {
	if c == nil {
		return "none"
	}
	restart := "<none>"
	if c.Restart != nil {
		restart = fmt.Sprintf("%q", *c.Restart)
	}
	return fmt.Sprintf("{tokens %d mark %q restart %s}", c.Tokens, c.Mark, restart)
}

// tarGzOf is a gzipped tar of one regular member, name, holding body.
func tarGzOf(t testing.TB, name string, body []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(zw)
	if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o600, Size: int64(len(body)),
		Typeflag: tar.TypeReg}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write(body); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}
