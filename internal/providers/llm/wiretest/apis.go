package wiretest

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"regexp"
	"strings"
)

// ServeHTTP answers a harness: a model request over the API its path names, the
// list of models, or a count of tokens.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, object{"error": object{"message": err.Error()}})
		return
	}
	path := strings.TrimSuffix(r.URL.Path, "/")
	switch {
	case r.Method == http.MethodGet && strings.Contains(path, "/models"):
		writeJSON(w, http.StatusOK, s.models())
	case r.Method != http.MethodPost:
		s.refuse(w, r)
	case strings.HasSuffix(path, "/messages/count_tokens"):
		writeJSON(w, http.StatusOK, object{"input_tokens": countedTokens})
	case strings.HasSuffix(path, ":countTokens"):
		writeJSON(w, http.StatusOK, object{"totalTokens": countedTokens})
	case strings.HasSuffix(path, "/messages"):
		s.serve(w, r, body, readMessages, s.writeMessages)
	case strings.HasSuffix(path, "/responses"):
		s.serve(w, r, body, readResponses, s.writeResponses)
	case strings.HasSuffix(path, "/chat/completions"):
		s.serve(w, r, body, readCompletions, s.writeCompletions)
	case strings.HasSuffix(path, ":generateContent"), strings.HasSuffix(path, ":streamGenerateContent"):
		// Its path names the model and whether it streams, never its body.
		name, _, _ := strings.Cut(path[strings.LastIndex(path, "/")+1:], ":")
		stream := strings.HasSuffix(path, ":streamGenerateContent")
		s.serve(w, r, body, func(raw []byte) (Request, error) {
			req, err := readGemini(raw)
			req.Model = name
			return req, err
		}, func(req Request, _ bool, reply Reply) written {
			return writeGemini(req, stream, reply)
		})
	default:
		s.refuse(w, r)
	}
}

// countedTokens is what the server counts any text at: a harness asks a count
// to choose what to send, never to charge.
const countedTokens = 100

// models is the server's one model in each vendor's shape of the list, which
// share no key but the list's own.
func (s *Server) models() object {
	return object{"object": "list", "has_more": false,
		"data": []object{{"id": s.model, "object": "model", "type": "model", "display_name": s.model}},
		"models": []object{{"name": "models/" + s.model, "displayName": s.model, "inputTokenLimit": 1 << 20,
			"outputTokenLimit": 1 << 16, "supportedGenerationMethods": []string{"generateContent", "streamGenerateContent"}}},
	}
}

// written is a reply as its API sends it: one document, or a stream's events in
// order, each a name (none on an API that names none) and its document.
type written struct {
	document object
	events   []event
	// done closes a stream whose API says so in a line of its own.
	done string
}

type event struct {
	name string
	data object
}

// serve reads a request with read, asks the model and writes its reply with
// write, as a stream where the request asks for one.
func (s *Server) serve(w http.ResponseWriter, r *http.Request, body []byte, read func([]byte) (Request, error),
	write func(Request, bool, Reply) written) {

	req, err := read(body)
	var asks struct {
		Stream bool `json:"stream"`
	}
	if err == nil {
		err = json.Unmarshal(body, &asks)
	}
	if err != nil {
		writeJSON(w, http.StatusBadRequest, object{"error": object{"type": "invalid_request_error",
			"message": "the stand-in could not read the request: " + err.Error()}})
		return
	}
	req.Body = body
	reply, there := s.answer(r.Context(), req)
	if !there {
		return
	}
	if no := reply.Refused; no.Status != 0 {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Should-Retry", "false")
		w.WriteHeader(no.Status)
		_, _ = io.WriteString(w, no.Body)
		return
	}
	out := write(req, asks.Stream, reply)
	if reply.Broken {
		breakOff(w, out)
	}
	if out.document != nil {
		writeJSON(w, http.StatusOK, out.document)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	for _, e := range out.events {
		writeEvent(w, e)
	}
	_, _ = io.WriteString(w, out.done)
}

func writeEvent(w io.Writer, e event) {
	data, err := json.Marshal(e.data)
	if err != nil {
		panic(fmt.Sprintf("wiretest: a reply that is no JSON: %v", err))
	}
	if e.name != "" {
		_, _ = fmt.Fprintf(w, "event: %s\n", e.name)
	}
	_, _ = fmt.Fprintf(w, "data: %s\n\n", data)
}

// breakOff sends out's first event, or a document's head, and drops the connection
// ([Reply.Broken]). It does not return. EVERY API'S STREAM HAS ITS COUNT PAST ITS
// FIRST EVENT, and the event is whole: half a one is a broken provider to a client,
// which then does not ask again.
func breakOff(w http.ResponseWriter, out written) {
	contentType, begun := "application/json", []byte("{")
	if len(out.events) > 0 {
		var first bytes.Buffer
		writeEvent(&first, out.events[0])
		contentType, begun = "text/event-stream", first.Bytes()
	}
	w.Header().Set("Content-Type", contentType)
	_, _ = w.Write(begun)
	_ = http.NewResponseController(w).Flush()
	panic(http.ErrAbortHandler)
}

// words is a text an API writes as a string or as a list of parts, joined: a part Codex
// marks as sealed by its provider too, which nothing here seals.
type words string

func (t *words) UnmarshalJSON(raw []byte) error {
	var text string
	if json.Unmarshal(raw, &text) == nil {
		*t = words(text)
		return nil
	}
	var parts []struct {
		Text   string `json:"text"`
		Sealed string `json:"encrypted_content"`
	}
	if err := json.Unmarshal(raw, &parts); err != nil {
		return err
	}
	for _, part := range parts {
		*t += words(part.Text + part.Sealed)
	}
	return nil
}

// add appends text to list where it says something.
func add(list *[]string, text string) {
	if text != "" {
		*list = append(*list, text)
	}
}

// say files text under who said it.
func (r *Request) say(role, text string) {
	switch role {
	case "system", "developer":
		r.System += text
	case "assistant", "model":
		add(&r.Answers, text)
	case "tool":
		r.Results = append(r.Results, text) // one that brought nothing is a call answered
	default:
		if text != "" {
			r.worked = append(r.worked, len(r.Results))
		}
		add(&r.Prompts, text)
	}
}

// arguments is a call's arguments as one JSON text.
func (c Call) arguments() string {
	args := c.Args
	if args == nil {
		args = map[string]any{}
	}
	raw, err := json.Marshal(args)
	if err != nil {
		panic(fmt.Sprintf("wiretest: arguments that are no JSON: %v", err))
	}
	return string(raw)
}

func readMessages(body []byte) (Request, error) {
	var in struct {
		Model    string `json:"model"`
		System   words  `json:"system"`
		Messages []struct {
			Role    string          `json:"role"`
			Content json.RawMessage `json:"content"`
		} `json:"messages"`
		Tools []struct {
			Name   string `json:"name"`
			Schema Schema `json:"input_schema"`
		} `json:"tools"`
	}
	if err := json.Unmarshal(body, &in); err != nil {
		return Request{}, err
	}
	req := Request{API: Messages, Model: in.Model, System: string(in.System)}
	for _, m := range in.Messages {
		var text string
		if json.Unmarshal(m.Content, &text) == nil {
			req.say(m.Role, text)
			continue
		}
		var blocks []struct {
			Type    string `json:"type"`
			Text    string `json:"text"`
			Content words  `json:"content"`
			IsError bool   `json:"is_error"`
		}
		if err := json.Unmarshal(m.Content, &blocks); err != nil {
			return Request{}, err
		}
		for _, b := range blocks {
			if b.Type == "tool_result" {
				req.say("tool", string(b.Content))
				if b.IsError {
					req.Failed++
				}
				continue
			}
			req.say(m.Role, b.Text)
		}
	}
	for _, t := range in.Tools {
		req.Tools = append(req.Tools, Tool{Name: t.Name, Schema: t.Schema})
	}
	return req, nil
}

func (s *Server) writeMessages(req Request, stream bool, reply Reply) written {
	var blocks []object
	for _, c := range reply.Calls {
		blocks = append(blocks, object{"type": "tool_use", "id": fmt.Sprintf("toolu_%06d", s.nextCall()),
			"name": c.Tool.Name, "input": json.RawMessage(c.arguments())})
	}
	stop := "tool_use"
	if len(blocks) == 0 {
		stop, blocks = "end_turn", []object{{"type": "text", "text": reply.Text}}
	}
	if reply.Cut {
		stop = "max_tokens"
	}
	usage := object{"input_tokens": reply.In, "output_tokens": reply.Out, "cache_read_input_tokens": 0,
		"cache_creation_input_tokens": 0}
	message := object{"id": fmt.Sprintf("msg_%06d", s.nextCall()), "type": "message", "role": "assistant",
		"model": req.Model, "content": blocks, "stop_reason": stop, "stop_sequence": nil, "usage": usage}
	if !stream {
		return written{document: message}
	}
	// A stream opens on one token of its answer, whatever it comes to: how much
	// it wrote is in the event that ends it.
	begun := maps.Clone(usage)
	begun["output_tokens"] = 1
	started := object{"id": message["id"], "type": "message", "role": "assistant", "model": req.Model,
		"content": []object{}, "stop_reason": nil, "stop_sequence": nil, "usage": begun}
	out := written{events: []event{{"message_start", object{"type": "message_start", "message": started}}}}
	for i, b := range blocks {
		opened, delta := object{"type": "text", "text": ""}, object{"type": "text_delta", "text": b["text"]}
		if b["type"] == "tool_use" {
			opened = object{"type": "tool_use", "id": b["id"], "name": b["name"], "input": object{}}
			delta = object{"type": "input_json_delta", "partial_json": reply.Calls[i].arguments()}
		}
		out.events = append(out.events,
			event{"content_block_start", object{"type": "content_block_start", "index": i, "content_block": opened}},
			event{"content_block_delta", object{"type": "content_block_delta", "index": i, "delta": delta}},
			event{"content_block_stop", object{"type": "content_block_stop", "index": i}})
	}
	out.events = append(out.events,
		event{"message_delta", object{"type": "message_delta", "delta": object{"stop_reason": stop, "stop_sequence": nil},
			"usage": object{"output_tokens": reply.Out}}},
		event{"message_stop", object{"type": "message_stop"}})
	return out
}

func readCompletions(body []byte) (Request, error) {
	var in struct {
		Model    string `json:"model"`
		Messages []struct {
			Role    string `json:"role"`
			Content words  `json:"content"`
		} `json:"messages"`
		Tools []struct {
			Function struct {
				Name       string `json:"name"`
				Parameters Schema `json:"parameters"`
			} `json:"function"`
		} `json:"tools"`
	}
	if err := json.Unmarshal(body, &in); err != nil {
		return Request{}, err
	}
	req := Request{API: Completions, Model: in.Model}
	for _, m := range in.Messages {
		req.say(m.Role, string(m.Content))
	}
	for _, t := range in.Tools {
		req.Tools = append(req.Tools, Tool{Name: t.Function.Name, Schema: t.Function.Parameters})
	}
	return req, nil
}

func (s *Server) writeCompletions(req Request, stream bool, reply Reply) written {
	var calls []object
	for i, c := range reply.Calls {
		calls = append(calls, object{"index": i, "id": fmt.Sprintf("call_%06d", s.nextCall()), "type": "function",
			"function": object{"name": c.Tool.Name, "arguments": c.arguments()}})
	}
	message, stop := object{"role": "assistant", "content": reply.Text}, "stop"
	if len(calls) > 0 {
		message, stop = object{"role": "assistant", "content": nil, "tool_calls": calls}, "tool_calls"
	}
	if reply.Cut {
		stop = "length"
	}
	usage := object{"prompt_tokens": reply.In, "completion_tokens": reply.Out, "total_tokens": reply.In + reply.Out}
	id := fmt.Sprintf("chatcmpl-%06d", s.nextCall())
	if !stream {
		return written{document: object{"id": id, "object": "chat.completion", "created": 1, "model": req.Model,
			"choices": []object{{"index": 0, "message": message, "finish_reason": stop}}, "usage": usage}}
	}
	chunk := func(choices []object, usage any) event {
		return event{data: object{"id": id, "object": "chat.completion.chunk", "created": 1, "model": req.Model,
			"choices": choices, "usage": usage}}
	}
	return written{done: "data: [DONE]\n\n", events: []event{
		chunk([]object{{"index": 0, "delta": message, "finish_reason": nil}}, nil),
		chunk([]object{{"index": 0, "delta": object{}, "finish_reason": stop}}, nil),
		chunk([]object{}, usage),
	}}
}

// responsesTool is a tool of a Responses request: one of its own, or a group of
// them (`namespace`), as Codex offers an MCP server's.
type responsesTool struct {
	Type        string          `json:"type"`
	Name        string          `json:"name"`
	Description string          `json:"description"`
	Parameters  Schema          `json:"parameters"`
	Tools       []responsesTool `json:"tools"`
}

// ownGroup is the group a request that groups them all has its own tools in,
// which a call of one leaves out.
const ownGroup = "functions"

// offers is what t hands a model: itself, each of its group's, and each that its
// code may call.
func (t responsesTool) offers() []Tool {
	switch t.Type {
	case "namespace":
		var out []Tool
		for _, member := range t.Tools {
			for _, one := range member.offers() {
				if t.Name != ownGroup {
					one.Namespace = t.Name
				}
				out = append(out, one)
			}
		}
		return out
	case "custom":
		out := []Tool{{Name: t.Name}}
		for _, inside := range declaration.FindAllStringSubmatch(t.Description, -1) {
			out = append(out, Tool{Name: inside[1], Schema: declared(inside[2]), Through: t.Name})
		}
		return out
	}
	if t.Name == "" {
		return nil // a tool of the provider's own, which nothing here calls
	}
	return []Tool{{Name: t.Name, Schema: t.Parameters}}
}

// What the description of a tool that runs code declares, in TypeScript, of each
// tool the code may call: its name and its arguments' type. In that type, what
// says nothing of an argument is its comments and what is inside another type.
var (
	declaration = regexp.MustCompile(`(?s)declare const tools: \{ (\w+)\(args: (.*?)\): Promise<`)
	comment     = regexp.MustCompile(`(?m)^\s*//.*$`)
	inner       = regexp.MustCompile(`\{[^{}]*\}`)
	argument    = regexp.MustCompile(`^\s*(\w+)(\??): (?:"([^"]*)"|(\w+))`)
)

// declared is the schema of the arguments such a type states.
func declared(kind string) Schema {
	kind = strings.TrimSuffix(strings.TrimPrefix(comment.ReplaceAllString(kind, ""), "{"), "}")
	for inner.MatchString(kind) {
		kind = inner.ReplaceAllString(kind, "object")
	}
	out := Schema{Properties: map[string]Property{}}
	for one := range strings.SplitSeq(kind, ";") {
		said := argument.FindStringSubmatch(one)
		if said == nil {
			continue
		}
		name, optional, first, plainly := said[1], said[2], said[3], said[4]
		out.Properties[name] = Property{Type: strings.ToLower(plainly)}
		if plainly == "" {
			out.Properties[name] = Property{Enum: []any{first}}
		}
		if optional == "" {
			out.Required = append(out.Required, name)
		}
	}
	return out
}

func readResponses(body []byte) (Request, error) {
	var in struct {
		Model        string          `json:"model"`
		Instructions string          `json:"instructions"`
		Input        json.RawMessage `json:"input"`
		Tools        []responsesTool `json:"tools"`
	}
	if err := json.Unmarshal(body, &in); err != nil {
		return Request{}, err
	}
	req := Request{API: Responses, Model: in.Model, System: in.Instructions}
	var text string
	if json.Unmarshal(in.Input, &text) == nil {
		req.say("user", text)
	} else {
		var items []struct {
			Type    string          `json:"type"`
			Role    string          `json:"role"`
			Content words           `json:"content"`
			Output  words           `json:"output"`
			Tools   []responsesTool `json:"tools"`
		}
		if err := json.Unmarshal(in.Input, &items); err != nil {
			return Request{}, err
		}
		for _, item := range items {
			switch item.Type {
			case "", "message":
				req.say(item.Role, string(item.Content))
			case "function_call_output", "custom_tool_call_output":
				req.say("tool", string(item.Output))
			case "agent_message": // another agent's: the work it hands on, or what came of it
				req.say("user", string(item.Content))
			case "additional_tools": // beside the conversation, as Codex sends its own models'
				in.Tools = append(in.Tools, item.Tools...)
			}
		}
	}
	for _, t := range in.Tools {
		req.Tools = append(req.Tools, t.offers()...)
	}
	return req, nil
}

func (s *Server) writeResponses(req Request, stream bool, reply Reply) written {
	var items []object
	var events []event
	say := func(kind string, data object) {
		data["type"], data["sequence_number"] = kind, len(events)
		events = append(events, event{kind, data})
	}
	id := fmt.Sprintf("resp_%06d", s.nextCall())
	begun := object{"id": id, "object": "response", "model": req.Model, "status": "in_progress", "output": []object{}}
	say("response.created", object{"response": begun})
	say("response.in_progress", object{"response": begun})
	for i, c := range reply.Calls {
		n := s.nextCall()
		// A tool's arguments, or the code a call of one inside another is written in.
		kind, is, name, key, said := "function_call", "fc", c.Tool.Name, "arguments", c.arguments()
		if c.Tool.Through != "" {
			kind, is, name, key = "custom_tool_call", "ctc", c.Tool.Through, "input"
			said = fmt.Sprintf("text(await tools.%s(%s));", c.Tool.Name, c.arguments())
		}
		item := object{"type": kind, "id": fmt.Sprintf("%s_%06d", is, n), "call_id": fmt.Sprintf("call_%06d", n),
			"name": name, key: said, "status": "completed"}
		if c.Tool.Namespace != "" {
			item["namespace"] = c.Tool.Namespace
		}
		opened := maps.Clone(item)
		opened[key], opened["status"] = "", "in_progress"
		say("response.output_item.added", object{"output_index": i, "item": opened})
		say("response."+kind+"_"+key+".delta", object{"output_index": i, "item_id": item["id"], "delta": said})
		say("response."+kind+"_"+key+".done", object{"output_index": i, "item_id": item["id"], key: said})
		say("response.output_item.done", object{"output_index": i, "item": item})
		items = append(items, item)
	}
	if len(items) == 0 {
		item := object{"type": "message", "id": fmt.Sprintf("msg_%06d", s.nextCall()), "role": "assistant",
			"status": "completed", "content": []object{{"type": "output_text", "text": reply.Text, "annotations": []any{}}}}
		say("response.output_item.added", object{"output_index": 0, "item": object{"type": "message", "id": item["id"],
			"role": "assistant", "status": "in_progress", "content": []object{}}})
		say("response.output_text.delta", object{"output_index": 0, "item_id": item["id"], "content_index": 0,
			"delta": reply.Text})
		say("response.output_item.done", object{"output_index": 0, "item": item})
		items = append(items, item)
	}
	done := object{"id": id, "object": "response", "model": req.Model, "status": "completed", "output": items,
		"usage": object{"input_tokens": reply.In, "input_tokens_details": object{"cached_tokens": 0},
			"output_tokens": reply.Out, "output_tokens_details": object{"reasoning_tokens": 0},
			"total_tokens": reply.In + reply.Out}}
	ended := "response.completed"
	if reply.Cut {
		ended, done["status"] = "response.incomplete", "incomplete"
		done["incomplete_details"] = object{"reason": "max_output_tokens"}
	}
	if !stream {
		return written{document: done}
	}
	say(ended, object{"response": done})
	return written{events: events}
}

func readGemini(body []byte) (Request, error) {
	type part struct {
		Text     string `json:"text"`
		Response *struct {
			Response json.RawMessage `json:"response"`
		} `json:"functionResponse"`
	}
	var in struct {
		System struct {
			Parts words `json:"parts"`
		} `json:"systemInstruction"`
		Contents []struct {
			Role  string `json:"role"`
			Parts []part `json:"parts"`
		} `json:"contents"`
		Tools []struct {
			Functions []struct {
				Name       string `json:"name"`
				Parameters Schema `json:"parameters"`
				Schema     Schema `json:"parametersJsonSchema"`
			} `json:"functionDeclarations"`
		} `json:"tools"`
	}
	if err := json.Unmarshal(body, &in); err != nil {
		return Request{}, err
	}
	req := Request{API: Gemini, System: string(in.System.Parts)}
	for _, c := range in.Contents {
		for _, p := range c.Parts {
			if p.Response != nil {
				req.say("tool", string(p.Response.Response))
				continue
			}
			req.say(c.Role, p.Text)
		}
	}
	for _, t := range in.Tools {
		for _, f := range t.Functions {
			if f.Schema.Properties == nil {
				f.Schema = f.Parameters
			}
			req.Tools = append(req.Tools, Tool{Name: f.Name, Schema: f.Schema})
		}
	}
	return req, nil
}

func writeGemini(req Request, stream bool, reply Reply) written {
	var parts []object
	for _, c := range reply.Calls {
		parts = append(parts, object{"functionCall": object{"name": c.Tool.Name, "args": json.RawMessage(c.arguments())}})
	}
	if len(parts) == 0 {
		parts = []object{{"text": reply.Text}}
	}
	stop := "STOP"
	if reply.Cut {
		stop = "MAX_TOKENS"
	}
	usage := object{"promptTokenCount": reply.In, "candidatesTokenCount": reply.Out, "totalTokenCount": reply.In + reply.Out}
	chunk := func(parts []object, end object) object {
		candidate := object{"content": object{"role": "model", "parts": parts}, "index": 0}
		out := object{"candidates": []object{candidate}, "modelVersion": req.Model}
		if end != nil {
			candidate["finishReason"], out["usageMetadata"] = stop, end
		}
		return out
	}
	if !stream {
		return written{document: chunk(parts, usage)}
	}
	// A stream's count and its end come in its last event, as the vendor sends them.
	return written{events: []event{{data: chunk(parts, nil)}, {data: chunk([]object{{"text": ""}}, usage)}}}
}
