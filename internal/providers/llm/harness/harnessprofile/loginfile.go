package harnessprofile

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/BurntSushi/toml"

	"github.com/crewlet/crewlet/internal/envfile"
)

// FileRule is how one credential file travels between the shared login and a
// home, a seat's or a box's, both ways: which of it is the login
// ([FileRule.Login]), what a refresh carries back ([FileRule.Carry]), and
// whether a copy is the seeded login's account ([FileRule.SameAccount]).
//
// A box is seeded with a file whole, a MIXED one's settings with its login, as
// a person's own home holds it; a seat home on the engine host, which nothing
// sandboxes, with its login and where that goes ([FileRule.SeatLogin]). A refresh
// carries back the fields it rewrites alone (RefreshKeys); every other byte, an
// endpoint, a provider choice or a setting, stays as the shared copy holds it.
// A zero FileRule's login is the whole file, and it carries nothing back.
type FileRule struct {
	// Name is the file's name in the shared directory, which says its format
	// (TOML for a `.toml` name, a `.env` file's variables for a `.env` one, else
	// JSON) and whether it is a [CredentialStore]'s document
	// ([CredentialStoreDocument]), which a refresh holds to the logins it was
	// handed ([KeepHandedCredentials]).
	Name string `json:"name"`

	// CommentLines is whether the harness writes lines opening with `//` into
	// this JSON file, which are then read set aside ([Profile.CommentLines]);
	// in any other JSON file such a line does not read.
	CommentLines bool `json:"comment_lines,omitempty"`

	// LoginKeys are the key paths that are the login, for a mixed file
	// ([Profile.LoginKeys]); none for a login file.
	LoginKeys []string `json:"login_keys,omitempty"`

	// RefreshKeys are the key paths a refresh carries back from a home's copy
	// ([Profile.RefreshKeys]): its tokens, their expiry and what the harness
	// rewrites with them, such as a scope set.
	RefreshKeys []string `json:"refresh_keys,omitempty"`

	// TokenKeys are the key paths of what signs the harness in from a login file
	// ([Profile.TokenKeys]): a copy whose own are gone is no login any more.
	TokenKeys []string `json:"token_keys,omitempty"`

	// IdentityKeys are the key paths saying which login the file is: whose
	// account, at which provider ([Profile.IdentityKeys]).
	IdentityKeys []string `json:"identity_keys,omitempty"`

	// Addresses are, for a `.env` file, the variables that say where each key goes,
	// by the key ([Profile.SignInRoutes]): AN ADDRESS BELONGS TO ITS KEY, so a home's
	// goes wherever its key is taken out or put in.
	Addresses map[string][]string `json:"addresses,omitempty"`

	// MaySign are those of Addresses a key signs in at only where the route's own
	// key is not set: beside that one, the address is not this key's.
	MaySign map[string][]string `json:"may_sign,omitempty"`

	// ByHost are, for a `.env` file, the addresses whose calls the key their host is
	// named for signs in too ([SignInRoute.ByHost]).
	ByHost []string `json:"by_host,omitempty"`

	// Pool is, for a `.env` file of a harness with [AddressFile]s, the keys that sign the
	// calls to each of Addresses in: IT TAKES THEM IN TURN, so each that holds one ([HoldsKey])
	// may be sent there. Nil for a harness of which that isn't read.
	Pool map[string][]string `json:"pool,omitempty"`
}

// FileRule is the rule of the credential file named name.
func (p *Profile) FileRule(name string) FileRule {
	rule := FileRule{
		Name:         name,
		LoginKeys:    slices.Clone(p.LoginKeys[name]),
		RefreshKeys:  slices.Clone(p.RefreshKeys[name]),
		TokenKeys:    slices.Clone(p.TokenKeys[name]),
		IdentityKeys: slices.Clone(p.IdentityKeys[name]),
		CommentLines: slices.Contains(p.CommentLines, name),
	}
	if rule.dotenv() {
		rule.Addresses, rule.MaySign = p.addressesByKey()
		if len(p.AddressFiles) > 0 {
			rule.Pool = map[string][]string{}
			for _, r := range p.SignInRoutes {
				for _, name := range r.addresses() {
					rule.Pool[name] = append(rule.Pool[name], r.Signs...)
				}
			}
		}
		for _, r := range p.SignInRoutes {
			if r.ByHost {
				rule.ByHost = append(rule.ByHost, r.Address...)
			}
		}
	}
	return rule
}

// addressesByKey is, by each variable that signs a route of the harness's in, the
// addresses and endpoints of every such route, sorted, and those of them it only
// may sign in at. Not a route's places, which leave a call with its cloud.
func (p *Profile) addressesByKey() (by, may map[string][]string) {
	by, may = map[string][]string{}, map[string][]string{}
	for _, r := range p.SignInRoutes {
		where := slices.Concat(r.Address, r.Endpoint)
		if len(where) == 0 {
			continue
		}
		for _, key := range slices.Concat(r.Signs, r.MaySign) {
			by[key] = append(by[key], where...)
		}
		for _, key := range r.MaySign {
			may[key] = append(may[key], where...)
		}
	}
	for _, names := range []map[string][]string{by, may} {
		for key := range names {
			slices.Sort(names[key])
			names[key] = slices.Compact(names[key])
		}
	}
	return by, may
}

// Mixed reports whether the file keeps settings beside its login.
func (r FileRule) Mixed() bool { return len(r.LoginKeys) > 0 }

// Login is the login content holds, a copy of the file: a login file whole, a
// mixed one only its login's fields (content as it stands where it holds
// nothing else). A box is seeded with the copy whole and held to its login alone,
// so two copies whose login is one are one seed whatever settings beside it
// differ. A mixed file that does not read in its format is refused: its login
// cannot be told apart.
func (r FileRule) Login(content []byte) ([]byte, error) {
	return r.login(content, false)
}

// SeatLogin is what a seat home on the engine host is seeded with of content, a
// copy of the file: its login ([FileRule.Login]) with each address of a key it so
// takes, since a key without its address goes to its vendor's own. No other
// setting: nothing sandboxes that home.
func (r FileRule) SeatLogin(content []byte) ([]byte, error) {
	return r.login(content, true)
}

func (r FileRule) login(content []byte, addressed bool) ([]byte, error) {
	if !r.Mixed() {
		return content, nil
	}
	doc, err := r.decode(content)
	if err != nil {
		return nil, fmt.Errorf("reading %s for its login: %w", r.Name, err)
	}
	login := map[string]any{}
	for _, key := range r.LoginKeys {
		path := strings.Split(key, ".")
		if v, held := lookupKey(doc, path); held {
			setKey(login, path, v)
		}
	}
	if addressed {
		// BY THE KEYS TAKEN ALONE: another of the file's that signs in there too stays
		// out, and would keep the address from the one that goes.
		keys := maps.Clone(login)
		for name, value := range doc {
			beside := maps.Clone(keys)
			beside[name] = value
			if r.goesWith(name, keys, beside) {
				login[name] = value
			}
		}
	}
	if reflect.DeepEqual(login, doc) {
		// THE LOGIN ALONE, byte for byte, so its digest is the whole copy's.
		return content, nil
	}
	return r.encode(login, nil)
}

// loginPaths is LoginKeys, each as its parts.
func (r FileRule) loginPaths() [][]string {
	paths := make([][]string, 0, len(r.LoginKeys))
	for _, key := range r.LoginKeys {
		paths = append(paths, strings.Split(key, "."))
	}
	return paths
}

// Carry is what a refresh writes of home, a home's copy, over shared, the
// shared copy: shared with each of its refresh keys as home holds it, a key home
// lacks or emptied left as shared holds it, each entry home is signed out of
// ([FileRule.signedOut]) left whole, its expiry too, and a store's document held to
// the logins shared holds ([KeepHandedCredentials]). Where the result means what shared
// does it is shared, byte for byte; else it is written in shared's layout,
// never as the home's bytes. A copy either side cannot read carries nothing:
// shared, and the reason.
func (r FileRule) Carry(home, shared []byte) ([]byte, error) {
	if r.Name == CredentialStoreDocument {
		return KeepHandedCredentials(home, shared), nil
	}
	if len(r.RefreshKeys) == 0 {
		return shared, nil
	}
	h, err := r.decode(home)
	if err != nil {
		return shared, fmt.Errorf("reading the home's %s: %w", r.Name, err)
	}
	s, err := r.decode(shared)
	if err != nil {
		return shared, fmt.Errorf("reading the shared %s: %w", r.Name, err)
	}
	was, _ := r.decode(shared)
	for _, entry := range r.signedOut(h, s) {
		if len(entry) == 0 {
			return shared, nil
		}
		dropKey(h, entry)
	}
	for _, key := range r.RefreshKeys {
		carryKey(s, h, strings.Split(key, "."))
	}
	if reflect.DeepEqual(s, was) {
		return shared, nil
	}
	out, err := r.encode(s, shared)
	if err != nil {
		return shared, err
	}
	return out, nil
}

// signedOut is each entry of shared's login that home is signed out of: every token
// shared holds there ([FileRule.TokenKeys]) is gone from home or emptied, as a
// harness leaves the tokens of a refused refresh. An entry is what a token key's
// last `*` stands for, and the whole file, the empty path, for a key with none. One
// shared holds no token of says nothing.
func (r FileRule) signedOut(home, shared map[string]any) [][]string {
	type entry struct {
		at   []string
		held bool
	}
	entries := map[string]*entry{}
	for _, key := range r.TokenKeys {
		path := strings.Split(key, ".")
		each := len(path)
		for each > 0 && path[each-1] != "*" {
			each--
		}
		for _, at := range entriesAt(shared, path[:each]) {
			token := slices.Concat(at, path[each:])
			if v, held := lookupKey(shared, token); !held || !heldValue(v) {
				continue
			}
			id := strings.Join(at, "\x00")
			if entries[id] == nil {
				entries[id] = &entry{at: at}
			}
			v, held := lookupKey(home, token)
			entries[id].held = entries[id].held || held && heldValue(v)
		}
	}
	var out [][]string
	for _, id := range slices.Sorted(maps.Keys(entries)) {
		if !entries[id].held {
			out = append(out, entries[id].at)
		}
	}
	return out
}

// SameAccount reports whether home and shared, two copies of the file, are
// one login at each identity key: each key's value alike in both, or absent
// from both. A `*` part stands for every key of the object there, so
// `*.user_id` holds each entry's user_id and the set of entries alike. A copy
// that does not read in its format names no login it can be held to, so it is
// the same only where the rule names no identity key. Where the file holds several
// logins, one home is signed out of ([FileRule.signedOut]) is left out of both: a
// refresh carries nothing of it, and its emptied token names nobody. A file that is
// one login has no other to judge, so its emptied copy is no account of shared's.
func (r FileRule) SameAccount(home, shared []byte) bool {
	if len(r.IdentityKeys) == 0 {
		return true
	}
	h, err := r.decode(home)
	if err != nil {
		return false
	}
	s, err := r.decode(shared)
	if err != nil {
		return false
	}
	for _, entry := range r.signedOut(h, s) {
		if len(entry) > 0 {
			dropKey(h, entry)
			dropKey(s, entry)
		}
	}
	for _, key := range r.IdentityKeys {
		path := strings.Split(key, ".")
		hv, inHome := identityAt(h, path)
		sv, inShared := identityAt(s, path)
		if inHome != inShared || !reflect.DeepEqual(hv, sv) {
			return false
		}
	}
	return true
}

// SameTokens reports whether a and b, two copies of the file, hold the same value
// at each refresh key, one held at least: a refresh of one is in the other already.
func (r FileRule) SameTokens(a, b []byte) bool {
	of, errOf := r.decode(a)
	in, errIn := r.decode(b)
	if errOf != nil || errIn != nil {
		return false
	}
	held := false
	for _, key := range r.RefreshKeys {
		path := strings.Split(key, ".")
		av, inA := identityAt(of, path)
		bv, inB := identityAt(in, path)
		if inA != inB || !reflect.DeepEqual(av, bv) {
			return false
		}
		held = held || inA
	}
	return held
}

// refreshedKeys are the names, last on a refresh key's path, under which harnesses keep when
// a token was minted or ends: either grows with each refresh.
var refreshedKeys = []string{"last_refresh", "obtained_at", "create_time", "expiresAt", "expires_at", "expires"}

// RefreshedAt is when content's login was last refreshed, as the first of its refresh keys
// that says it does, the latest where that stands for several entries. FOR ORDER ALONE,
// between copies of one file: a harness's own unit, and an expiry as good as a mint. False
// for a file that does not say.
func (r FileRule) RefreshedAt(content []byte) (float64, bool) {
	doc, err := r.decode(content)
	if err != nil {
		return 0, false
	}
	for _, key := range r.RefreshKeys {
		path := strings.Split(key, ".")
		last := path[len(path)-1]
		if !slices.Contains(refreshedKeys, last) {
			continue
		}
		latest, said := 0.0, false
		if len(path) == 1 {
			latest, said = momentOf(doc[last])
		}
		for _, at := range entriesAt(doc, path[:len(path)-1]) {
			v, _ := lookupKey(doc, slices.Concat(at, path[len(path)-1:]))
			if t, ok := momentOf(v); ok {
				latest, said = max(latest, t), true
			}
		}
		if said {
			return latest, true
		}
	}
	return 0, false
}

// momentOf is the moment a login file's value names: a number, or an RFC 3339 time.
func momentOf(v any) (float64, bool) {
	switch v := v.(type) {
	case float64:
		return v, true
	case json.Number:
		f, err := v.Float64()
		return f, err == nil
	case string:
		t, err := time.Parse(time.RFC3339, v)
		return float64(t.UnixMicro()), err == nil
	}
	return 0, false
}

// toml reports whether the file is TOML.
func (r FileRule) toml() bool { return strings.HasSuffix(r.Name, ".toml") }

// dotenv reports whether the file is a `.env` file ([envfile.ReadFile]).
func (r FileRule) dotenv() bool { return strings.HasSuffix(r.Name, ".env") }

// decode reads content as the file's format into an object; empty content is
// an empty object.
func (r FileRule) decode(content []byte) (map[string]any, error) {
	if r.dotenv() {
		vars, err := envfile.ReadFile(content)
		if err != nil {
			return nil, err
		}
		doc := map[string]any{}
		for key, value := range vars {
			doc[key] = value
		}
		return doc, nil
	}
	if r.toml() {
		doc := map[string]any{}
		if _, err := toml.Decode(string(content), &doc); err != nil {
			return nil, fmt.Errorf("not TOML%s", TOMLFault(err))
		}
		return doc, nil
	}
	body := content
	if r.CommentLines {
		body = withoutCommentLines(content)
	}
	if len(bytes.TrimSpace(body)) == 0 {
		return map[string]any{}, nil
	}
	return jsonObject(body)
}

// TOMLFault is where err, a person's file refused as TOML, says the fault is:
// ` (line 3, at the key "model")`, empty where it does not say. NEVER THE
// PARSER'S OWN WORDS, which quote what it tripped on: a credential whose
// quotes were forgotten.
func TOMLFault(err error) string {
	var at toml.ParseError
	if !errors.As(err, &at) {
		return ""
	}
	if at.LastKey == "" {
		return fmt.Sprintf(" (line %d)", at.Position.Line)
	}
	return fmt.Sprintf(" (line %d, at the key %q)", at.Position.Line, at.LastKey)
}

// encode writes doc in the file's format and in like's layout, like being the
// copy it replaces (nil for none): a JSON file's `//` header where its rule has
// one, indented unless like is one line, and a last newline only where like
// ends in one.
func (r FileRule) encode(doc map[string]any, like []byte) ([]byte, error) {
	var out []byte
	switch {
	case r.dotenv():
		var err error
		if out, err = r.encodeEnv(doc); err != nil {
			return nil, err
		}
	case r.toml():
		var buf bytes.Buffer
		if err := toml.NewEncoder(&buf).Encode(doc); err != nil {
			return nil, fmt.Errorf("writing %s: %w", r.Name, err)
		}
		out = buf.Bytes()
	default:
		var header []byte
		if r.CommentLines {
			header = commentHeader(like)
		}
		return encodeJSON(doc, like, header)
	}
	return lastNewlineLike(out, like), nil
}

// encodeJSON writes v as JSON in like's layout, like being the copy it
// replaces (nil for none): header first, indented unless like is one line, a
// last newline only where like ends in one, and HTML left unescaped.
func encodeJSON(v any, like, header []byte) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if like == nil || bytes.Contains(bytes.TrimSpace(like[len(header):]), []byte("\n")) {
		enc.SetIndent("", "  ")
	}
	if err := enc.Encode(v); err != nil {
		return nil, fmt.Errorf("writing JSON: %w", err)
	}
	return lastNewlineLike(append(slices.Clone(header), buf.Bytes()...), like), nil
}

// lastNewlineLike is out ending in a newline only where like, the copy it
// replaces, does (always, where there is none).
func lastNewlineLike(out, like []byte) []byte {
	if like != nil && !bytes.HasSuffix(like, []byte("\n")) {
		return bytes.TrimRight(out, "\n")
	}
	return out
}

// encodeEnv writes doc a variable a line, sorted, each as [envfile.FormatAssignment]
// writes it; a value no line can carry is refused.
func (r FileRule) encodeEnv(doc map[string]any) ([]byte, error) {
	var out bytes.Buffer
	for _, name := range slices.Sorted(maps.Keys(doc)) {
		line, err := envfile.FormatAssignment(name, fmt.Sprint(doc[name]))
		if err != nil {
			return nil, fmt.Errorf("writing %s: %w", r.Name, err)
		}
		out.WriteString(line)
		out.WriteByte('\n')
	}
	return out.Bytes(), nil
}

// commentHeader is content's leading lines that open with `//`.
func commentHeader(content []byte) []byte {
	var out []byte
	for line := range bytes.Lines(content) {
		if !bytes.HasPrefix(bytes.TrimSpace(line), []byte("//")) {
			break
		}
		out = append(out, line...)
	}
	return out
}

// HoldsLogin reports whether the credential file named name, holding content,
// is a login: a login file always, a mixed one ([Profile.LoginKeys]) once any
// of its login's fields holds something other than null or an empty string,
// object or array. A mixed file that does not read in its format IS taken for
// a login: guessing harder means parsing a vendor's format, and the opposite
// wrong guess is a login the engine would not carry, export or keep.
func (p *Profile) HoldsLogin(name string, content []byte) bool {
	held, err := p.FileRule(name).HoldsLogin(content)
	return held || err != nil
}

// HoldsLogin is [Profile.HoldsLogin] of r's file, one that does not read in its
// format the error: whether that is a login is then its caller's to say.
func (r FileRule) HoldsLogin(content []byte) (bool, error) {
	if !r.Mixed() {
		return true, nil
	}
	doc, err := r.decode(content)
	if err != nil {
		return false, err
	}
	for _, key := range r.LoginKeys {
		if v, held := lookupKey(doc, strings.Split(key, ".")); held && heldValue(v) {
			return true, nil
		}
	}
	return false, nil
}

// heldValue reports whether value, one value of a login file, holds
// something: not null, or an empty string, object or array.
func heldValue(value any) bool {
	switch v := value.(type) {
	case nil:
		return false
	case string:
		return v != ""
	case []any:
		return len(v) > 0
	case []map[string]any:
		return len(v) > 0
	case map[string]any:
		return len(v) > 0
	}
	return true
}
