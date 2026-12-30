package mcphttp

import (
	"encoding/base64"
	"encoding/json"
	"math"
	"net/http"
	"slices"
	"strconv"
	"strings"
)

// binding is an argument of a tool that the server wants as a header too
// (`x-mcp-header` in the tool's input schema), by where it is in the arguments.
type binding struct {
	path   []string
	header string
}

// repeat states in header what the newest revision has a request say of itself
// there, for what stands between a client and a server and reads no body: its
// method, the name it is about, and the arguments the tool's schema asks for.
// r.mu is held.
func (r *Relay) repeat(header http.Header, m message) {
	if m.Method == "" {
		return
	}
	header.Set("Mcp-Method", m.Method)
	switch m.Method {
	case "tools/call", "prompts/get":
		header.Set("Mcp-Name", inHeader(m.Params.Name))
	case "resources/read":
		header.Set("Mcp-Name", inHeader(m.Params.URI))
	}
	if m.Method != "tools/call" {
		return
	}
	for _, b := range r.bound[m.Params.Name] {
		if value, ok := argument(m.Params.Arguments, b.path); ok {
			header.Set("Mcp-Param-"+b.header, inHeader(value))
		}
	}
}

// schema is what of a tool's input schema says which arguments are headers too.
type schema struct {
	header     string
	properties map[string]schema
}

// UnmarshalJSON reads what it can: a schema may be a bare true or false, and
// what isn't a header's name names none.
func (s *schema) UnmarshalJSON(text []byte) error {
	var fields struct {
		Header     json.RawMessage            `json:"x-mcp-header"`
		Properties map[string]json.RawMessage `json:"properties"`
	}
	_ = json.Unmarshal(text, &fields)
	_ = json.Unmarshal(fields.Header, &s.header)
	s.properties = map[string]schema{}
	for name, one := range fields.Properties {
		var inner schema
		_ = json.Unmarshal(one, &inner)
		s.properties[name] = inner
	}
	return nil
}

// bind keeps in bound what the tools of result, a page of a `tools/list`, want as headers.
func bind(bound map[string][]binding, result json.RawMessage) {
	var list struct {
		Tools []struct {
			Name  string `json:"name"`
			Input schema `json:"inputSchema"`
		} `json:"tools"`
	}
	_ = json.Unmarshal(result, &list)
	for _, tool := range list.Tools {
		delete(bound, tool.Name)
		var walk func(s schema, path []string)
		walk = func(s schema, path []string) {
			for name, inner := range s.properties {
				at := slices.Concat(path, []string{name})
				if token(inner.header) {
					bound[tool.Name] = append(bound[tool.Name], binding{path: at, header: inner.header})
				}
				walk(inner, at)
			}
		}
		walk(tool.Input, nil)
	}
}

// argument is the text, whole number or truth value at path in arguments, as a
// header has it; false for none, and for a value that no header holds.
func argument(arguments map[string]json.RawMessage, path []string) (string, bool) {
	value := arguments[path[0]]
	for _, name := range path[1:] {
		var inner map[string]json.RawMessage
		_ = json.Unmarshal(value, &inner)
		value = inner[name]
	}
	var v any
	if json.Unmarshal(value, &v) != nil {
		return "", false
	}
	switch v := v.(type) {
	case string:
		return v, true
	case bool:
		return strconv.FormatBool(v), true
	case float64:
		const exact = 1<<53 - 1 // the whole numbers every reader of JSON has alike
		return strconv.FormatFloat(v, 'f', 0, 64), v == math.Trunc(v) && math.Abs(v) <= exact
	default:
		return "", false
	}
}

// inHeader is value as a header holds it: as it is, or in the protocol's base64
// form where a header would change it or it would read as that form.
func inHeader(value string) string {
	const opening, closing = "=?base64?", "?="
	safe := strings.Trim(value, " \t") == value &&
		(!strings.HasPrefix(value, opening) || !strings.HasSuffix(value, closing))
	for _, c := range []byte(value) {
		safe = safe && c >= ' ' && c <= '~'
	}
	if safe {
		return value
	}
	return opening + base64.StdEncoding.EncodeToString([]byte(value)) + closing
}

// token reports whether name can be part of a header's name.
func token(name string) bool {
	for _, c := range []byte(name) {
		if (c < 'a' || c > 'z') && (c < 'A' || c > 'Z') && (c < '0' || c > '9') && !strings.ContainsRune("!#$%&'*+-.^_`|~", rune(c)) {
			return false
		}
	}
	return name != ""
}
