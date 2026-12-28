// Package googlegrowth is what a Google growth product takes on top of the
// growth framework (internal/growth; ADR-0170, ADR-0171): a vendor request
// built from a catalog operation, sent as a seat's own Google growth identity
// (internal/googleauth, ADR-0172), and recorded on the access log. The product
// keeps its catalog, its scope (the apps a seat names), its tool words, how it
// holds a write to its target's live state and how it shapes an answer.
//
// # A seat's own identity at the product
//
// A seat's identity at Play is its Google growth identity, its own by
// construction (ADR-0172), so the lane never takes the company's. What a person
// still does is add it at the product, at the role the seat's level needs
// ([Identity.Needs]), or the engine adds it with an admin's sign-in, a consent
// grant that signs no seat's call ([Admin]). The identity is standing
// ([seataccess.IdentitySpec.Standing]): every pass checks it, as the identity,
// reaching each entry the seat names and reading its role where the product
// shows it, and keeps it exactly while it passes, so the seat Needs you until
// it does. A role the product shows to nobody Crewlet signs in as is read from
// the first call it refuses.
//
// # A request addresses its operation's resource and nothing else
//
// [NewRequest] fills an operation's `{name}` path parameters by the product's
// rule and refuses one its path does not name, so a call can never reach
// another resource than the one its operation names, and the host is the
// catalog's, so a seat's token only goes to Google.
//
// # A change is read as Google reads it
//
// Google takes a field by its lowerCamel JSON name or its proto name, in the
// body and in the update mask (`updateMask` or `update_mask`), so
// [Request.Changes] reads a field's value in either spelling, while a card and
// a record show the request as written; a body naming one field in two
// spellings with two values is read as neither value. A `*` mask replaces the
// whole resource, so it changes every field the target holds as well as the
// body's.
//
// # A held call binds to what a person saw
//
// [Request.Digest] is the SHA-256 of the exact request and of its target's
// before-state. [Client.Allow] records the administrator's answer first, and
// the product acts only on the act's one answer. A write that went unanswered
// may have reached Google, so its outcome is unknown, never "unavailable"
// ([FailureOf]). A failure before the change left changed nothing: it is
// recorded timed out at a deadline and unavailable otherwise, never unknown
// ([StepFailure]).
//
// # Every act on the access log
//
// A call made at once is made, or failed with its reason; a call refused
// before Google is no act. A read records no change. A change to a field whose
// name says it holds somebody's words (a name, a description, an email, a
// URI), or whose value is structured, goes as its digest and length, never as
// itself; a field the log may not name is left out and counted
// ([RecordChange]).
package googlegrowth

import (
	"bytes"
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"net/url"
	"reflect"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"unicode"

	"github.com/crewlet/crewlet/internal/growth"
)

// Request is one vendor call as the engine will send it: the operation, its
// address with every path parameter filled, its query and body, and the
// app it acts in, as the access log names it.
type Request struct {
	Op      growth.Operation
	Address string
	Body    map[string]any
	Query   url.Values
	// Params are the path parameters the call gave, by name.
	Params map[string]string
	// Account is set by the product: an app's package; "" where the call acts in none, and the log then names its target.
	Account string
}

// pathParam is one `{name}` of an operation's path.
var pathParam = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`\{([A-Za-z]+)\}`) })

// idValue is an ID: letters, digits and `_ . : ~ -`.
var idValue = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`^[A-Za-z0-9_.:~-]{1,200}$`) })

// IDParam reports whether value is an ID, the shape most path parameters take.
func IDParam(_, value string) bool { return idValue().MatchString(value) }

// NewRequest builds op's request from a call's path parameters, query and
// body, with the product's own rule for what each path parameter may hold
// ([IDParam] for an ID). Every `{name}` must be given and is escaped into one
// path segment, and a value made only of dots is refused whatever the rule
// says, since a dot segment would address the resource above; a parameter the
// path does not name is refused, since a product reads where a call acts from
// its parameters. A refused request keeps its operation and body, for the
// record of it.
func NewRequest(op growth.Operation, path, query map[string]string, body map[string]any,
	valid func(name, value string) bool) (Request, error) {
	var missing []string
	named := map[string]bool{}
	address := pathParam().ReplaceAllStringFunc(op.Path, func(m string) string {
		name := m[1 : len(m)-1]
		named[name] = true
		v, ok := path[name]
		if !ok || growth.DotsOnly(v) || !valid(name, v) {
			missing = append(missing, name)
			return m
		}
		return url.PathEscape(v)
	})
	q := url.Values{}
	for k, v := range query {
		q.Set(k, v)
	}
	refused := Request{Op: op, Body: body, Query: q}
	if len(missing) > 0 {
		return refused, growth.Refuse(growth.RefusedInvalid, fmt.Sprintf("%s needs these path parameters, "+
			"each in its own form: %s. No vendor was reached.", op.ID, strings.Join(missing, ", ")))
	}
	var stray []string
	for name := range path {
		if !named[name] {
			stray = append(stray, name)
		}
	}
	if len(stray) > 0 {
		sort.Strings(stray)
		return refused, growth.Refuse(growth.RefusedInvalid, fmt.Sprintf("%s's path names no %s; give only "+
			"the path parameters its path names. No vendor was reached.", op.ID, strings.Join(stray, ", ")))
	}
	return Request{Op: op, Address: address, Body: body, Query: q, Params: path}, nil
}

// URL is the request's address with its query.
func (r Request) URL() string {
	if len(r.Query) == 0 {
		return r.Address
	}
	return r.Address + "?" + r.Query.Encode()
}

// Reads reports whether the request changes nothing.
func (r Request) Reads() bool { return r.Op.Class == growth.ClassRead }

// verb is the operation's custom verb, "" where its path ends in a resource.
func (r Request) verb() string {
	last := r.Op.Path[strings.LastIndex(r.Op.Path, "/")+1:]
	i := strings.LastIndex(last, ":")
	if i < 0 || strings.Contains(last[i:], "}") {
		return ""
	}
	return last[i+1:]
}

// Changes is what the request changes on before, field by field, each named
// and valued as the request writes it, so a card shows what Google receives:
// the fields its update masks name, every field the body sets where it names
// none, and for a `*` mask those and every field before holds. Values are
// read in either spelling Google takes (package doc).
func (r Request) Changes(before map[string]any) []growth.Change {
	fields, masked := r.masked()
	if !masked || slices.Contains(fields, "*") {
		fields = slices.Collect(maps.Keys(r.Body))
		if masked {
			// A `*` MASK REPLACES THE RESOURCE: a field the body leaves out is cleared.
			named := map[string]bool{}
			for _, f := range fields {
				named[LowerCamel(f)] = true
			}
			for k := range before {
				if !named[LowerCamel(k)] {
					fields = append(fields, k)
				}
			}
		}
	}
	sort.Strings(fields)
	fields = slices.Compact(fields)
	out := make([]growth.Change, 0, len(fields))
	for _, f := range fields {
		out = append(out, growth.Change{Field: f, Before: Lookup(before, f), After: Lookup(r.Body, f)})
	}
	return out
}

// masked is every path the request's update masks name, as written, and
// whether it names any: Google reads `updateMask` and `update_mask` alike.
func (r Request) masked() ([]string, bool) {
	var out []string
	for key, values := range r.Query {
		if k := LowerCamel(key); k != "updateMask" && !strings.HasPrefix(k, "updateMask.") {
			continue
		}
		for _, v := range values {
			for _, f := range strings.Split(v, ",") {
				if f = strings.TrimSpace(f); f != "" {
					out = append(out, f)
				}
			}
		}
	}
	return out, len(out) > 0
}

// LowerCamel is a dotted field path as Google's lowerCamel JSON names it:
// `daily_export_enabled` is `dailyExportEnabled`, and a lowerCamel path is
// itself.
func LowerCamel(path string) string {
	parts := strings.Split(path, ".")
	for i, part := range parts {
		var b strings.Builder
		upper := false
		for _, c := range part {
			switch {
			case c == '_' && b.Len() > 0:
				upper = true
			case upper:
				b.WriteRune(unicode.ToUpper(c))
				upper = false
			default:
				b.WriteRune(c)
			}
		}
		parts[i] = b.String()
	}
	return strings.Join(parts, ".")
}

// conflict is a field a body names in two spellings with two values. It is no
// string, number, boolean or list, so no rule reads it as a pause or a lower.
type conflict struct{}

// MarshalJSON says the field is named twice, for a card and a record.
func (conflict) MarshalJSON() ([]byte, error) { return []byte(`"(named twice, with two values)"`), nil }

// Lookup is a dotted field's value in a JSON object, each key on its path
// matched by its lowerCamel name and its value returned as written: a key
// named in two spellings with two values is a [conflict], and the keys inside
// the value (a map's own) are left as they are.
func Lookup(m map[string]any, field string) any {
	var cur any = m
	for _, part := range strings.Split(LowerCamel(field), ".") {
		obj, ok := cur.(map[string]any)
		if !ok {
			return nil
		}
		var found any
		seen := false
		for _, k := range slices.Sorted(maps.Keys(obj)) {
			if LowerCamel(k) != part {
				continue
			}
			if seen && !reflect.DeepEqual(found, obj[k]) {
				return conflict{}
			}
			found, seen = obj[k], true
		}
		cur = found
	}
	return cur
}

// Digest is the SHA-256 of the request as it will be sent and of the
// before-state it changes: what an approval binds to.
func (r Request) Digest(before []byte) string {
	body, _ := json.Marshal(r.Body)
	h := sha256.New()
	for _, part := range [][]byte{[]byte(r.Op.Method), []byte(r.URL()), body, before} {
		_, _ = fmt.Fprintf(h, "%d:", len(part))
		h.Write(part)
	}
	return hex.EncodeToString(h.Sum(nil))
}

// apiVersion is a path segment naming an API's version: v1, v1beta, v3alpha2.
var apiVersion = sync.OnceValue(func() *regexp.Regexp { return regexp.MustCompile(`^v[0-9]+([a-z]+[0-9]*)?$`) })

// Target is the resource a request names, as Google writes it: its path after
// the host and through the API's version, wherever that sits (`/v1beta/...`,
// `/webmasters/v3/...`).
func (r Request) Target() string {
	path := r.Address
	if u, err := url.Parse(r.Address); err == nil && u.Host != "" {
		path = u.EscapedPath()
	}
	segments := strings.Split(strings.TrimPrefix(path, "/"), "/")
	if i := slices.IndexFunc(segments, apiVersion().MatchString); i >= 0 && i < len(segments)-1 {
		segments = segments[i+1:]
	}
	path = strings.Join(segments, "/")
	if decoded, err := url.PathUnescape(path); err == nil {
		return decoded
	}
	return path
}

// AccountOrTarget is the account the access log names the request under.
func (r Request) AccountOrTarget() string {
	if r.Account != "" {
		return r.Account
	}
	return r.Target()
}

// Describe is what a request does, in a few words.
func (r Request) Describe() string {
	verb := cmp.Or(r.verb(), map[string]string{"POST": "create or run", "PATCH": "change", "PUT": "replace",
		"DELETE": "delete"}[r.Op.Method])
	return verb + " " + r.Op.Resource + " (" + r.Op.ID + ") on " + r.Target()
}

// Compact is JSON as one line, for an answer.
func Compact(raw []byte) string {
	var b bytes.Buffer
	if json.Compact(&b, raw) != nil {
		return string(raw)
	}
	return b.String()
}

// Words is a JSON value as a person reads it: "(none)" for absent.
func Words(v any) string {
	if v == nil {
		return "(none)"
	}
	if s, ok := v.(string); ok {
		return s
	}
	b, err := json.Marshal(v)
	if err != nil {
		return fmt.Sprint(v)
	}
	return string(b)
}
