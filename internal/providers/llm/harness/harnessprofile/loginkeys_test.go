package harnessprofile

import (
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// testJWT is an unsigned JWT carrying claims, the shape a harness's token
// takes; nothing here checks a signature.
func testJWT(t *testing.T, claims map[string]any) string {
	t.Helper()
	raw, err := json.Marshal(claims)
	if err != nil {
		t.Fatal(err)
	}
	return "eyJhbGciOiJub25lIn0." + base64.RawURLEncoding.EncodeToString(raw) + ".c2ln"
}

// A LOGIN'S ACCOUNT IS READ AT ITS IDENTITY KEYS: two copies are one account
// only where each identity key holds alike in both, or is absent from both; a
// refresh that changes its tokens and keeps the account is one, a copy naming
// another account, dropping it or naming a key is not, a token whose subject
// claims name another account is not, and a copy that does not read in its
// format names none. `*` holds every entry, `//` lines are set aside, `.toml`
// is TOML. identity_keys refuses a file no credential path has, an empty list,
// an empty part and `@subject` anywhere but last.
//
// Mutation: compare the whole file, read only the first key, take an absent
// key for a match, read `*` or `@subject` as a literal key, compare a token
// whole rather than its subject, or read TOML as JSON.
func TestALoginsAccountIsReadAtItsIdentityKeys(t *testing.T) {
	t.Parallel()
	seat := testJWT(t, map[string]any{"sub": "u-seat", "iat": 1})
	seatAgain := testJWT(t, map[string]any{"sub": "u-seat", "iat": 2})
	other := testJWT(t, map[string]any{"sub": "u-other", "iat": 2})
	for name, tc := range map[string]struct {
		file        string
		keys        []string
		seed, other string
		want        bool
	}{
		"a refresh keeping the account": {"auth.json", []string{"tokens.account_id", "OPENAI_API_KEY"},
			`{"OPENAI_API_KEY":null,"tokens":{"account_id":"acct-A","access_token":"a1"}}`,
			`{"OPENAI_API_KEY":null,"tokens":{"account_id":"acct-A","access_token":"a2"}}`, true},
		"another account": {"auth.json", []string{"tokens.account_id"},
			`{"tokens":{"account_id":"acct-A"}}`, `{"tokens":{"account_id":"acct-B"}}`, false},
		"the account dropped": {"auth.json", []string{"tokens.account_id"},
			`{"tokens":{"account_id":"acct-A"}}`, `{"tokens":{}}`, false},
		"the second key changed": {"auth.json", []string{"tokens.account_id", "OPENAI_API_KEY"},
			`{"OPENAI_API_KEY":null,"tokens":{"account_id":"acct-A"}}`,
			`{"OPENAI_API_KEY":"sk-other","tokens":{"account_id":"acct-A"}}`, false},
		"no JSON":          {"auth.json", []string{"tokens.account_id"}, `{"tokens":{"account_id":"acct-A"}}`, `not json`, false},
		"no keys, no JSON": {"auth.json", nil, `{"tokens":{"account_id":"acct-A"}}`, `not json`, true},
		"a key named twice": {"auth.json", []string{"user"},
			`{"user":"seat"}`, `{"user":"seat","user":"other"}`, false},
		"every entry's account kept": {"auth.json", []string{"*.user_id"},
			`{"https://a.example::c":{"user_id":"u1","key":"k1"}}`,
			`{"https://a.example::c":{"user_id":"u1","key":"k2"}}`, true},
		"an entry added": {"auth.json", []string{"*.user_id"},
			`{"https://a.example::c":{"user_id":"u1"}}`,
			`{"https://a.example::c":{"user_id":"u1"},"https://b.example::c":{"user_id":"u2"}}`, false},
		"an entry's account dropped": {"auth.json", []string{"*.user_id"},
			`{"https://a.example::c":{"user_id":"u1"}}`, `{"https://a.example::c":{"key":"k2"}}`, false},
		"a token refreshed for its subject": {"auth.json", []string{"accessToken.@subject"},
			`{"accessToken":"` + seat + `"}`, `{"accessToken":"` + seatAgain + `"}`, true},
		"a token of another subject": {"auth.json", []string{"accessToken.@subject"},
			`{"accessToken":"` + seat + `"}`, `{"accessToken":"` + other + `"}`, false},
		"a token no longer a JWT": {"auth.json", []string{"accessToken.@subject"},
			`{"accessToken":"` + seat + `"}`, `{"accessToken":"opaque"}`, false},
		"opaque tokens alike": {"auth.json", []string{"accessToken.@subject"},
			`{"accessToken":"opaque-1"}`, `{"accessToken":"opaque-2"}`, true},
		"comment lines set aside": {"config.json", []string{"lastLoggedInUser"},
			"// managed\n{\"lastLoggedInUser\":{\"login\":\"seat\"}}\n",
			"// managed\n{\"lastLoggedInUser\":{\"login\":\"seat\"},\"firstLaunchAt\":\"x\"}\n", true},
		"a TOML table kept": {"config.toml", []string{"providers"},
			"[providers.p]\nbase_url = \"https://a.example\"\n",
			"[providers.p]\nbase_url = \"https://a.example\"\n\n[[hooks]]\nname = \"x\"\n", true},
		"a TOML table changed inline": {"config.toml", []string{"providers"},
			"[providers.p]\nbase_url = \"https://a.example\"\n", "providers = { p = { base_url = \"https://b.example\" } }\n", false},
	} {
		// config.json stands for Copilot's, the one file declared with comment lines.
		rule := FileRule{Name: tc.file, IdentityKeys: tc.keys, CommentLines: tc.file == "config.json"}
		if got := rule.SameAccount([]byte(tc.other), []byte(tc.seed)); got != tc.want {
			t.Errorf("%s: SameAccount = %v, want %v", name, got, tc.want)
		}
	}
	for name, tc := range map[string]struct {
		keys map[string]any
		says string
	}{
		"a file no credential path has": {map[string]any{"hosts.json": []any{"token"}}, `identity_keys names "hosts.json"`},
		"an empty list":                 {map[string]any{"auth.json": []any{}}, "identity_keys.auth.json is empty"},
		"an empty part":                 {map[string]any{"auth.json": []any{"tokens..account_id"}}, "is no key path"},
		"a subject not last":            {map[string]any{"auth.json": []any{"tokens.@subject.x"}}, "is no key path"},
	} {
		if _, err := Load("codex", map[string]any{"identity_keys": tc.keys}); err == nil ||
			!strings.Contains(err.Error(), tc.says) {
			t.Errorf("%s: err = %v, want one saying %q", name, err, tc.says)
		}
	}
}

// A REFRESH CARRIES AN ARRAY OF SCALARS WHOLE, AND NOTHING ELSE AS AN ARRAY:
// Claude Code rewrites its scopes with every refresh, so an array the shared
// copy holds takes the home's where both hold strings alone or numbers alone,
// emptied included. An array over a scalar, a scalar over an array, an array
// mixing kinds or holding an object carries nothing, so a home cannot plant an
// object or change a leaf's kind in the shared login.
//
// Mutation: carry an array leaf as a scalar is carried (never), carry any
// array over an array, or one over a scalar, and a row goes red.
func TestARefreshCarriesAnArrayOfScalarsWhole(t *testing.T) {
	t.Parallel()
	rule := FileRule{Name: "auth.json", RefreshKeys: []string{"scopes", "nums", "tag", "objs"}}
	shared := `{"nums":[1],"objs":[{"a":1}],"scopes":["a"],"tag":"x"}`
	for name, tc := range map[string]struct{ home, want string }{
		"strings over strings": {`{"nums":[1],"objs":[{"a":1}],"scopes":["a","b"],"tag":"x"}`,
			`{"nums":[1],"objs":[{"a":1}],"scopes":["a","b"],"tag":"x"}`},
		"numbers over numbers": {`{"nums":[1,2],"objs":[{"a":1}],"scopes":["a"],"tag":"x"}`,
			`{"nums":[1,2],"objs":[{"a":1}],"scopes":["a"],"tag":"x"}`},
		"emptied":                {`{"scopes":[]}`, `{"nums":[1],"objs":[{"a":1}],"scopes":[],"tag":"x"}`},
		"an array over a scalar": {`{"tag":["y"]}`, shared},
		"a scalar over an array": {`{"scopes":"a b"}`, shared},
		"strings over numbers":   {`{"nums":["2"]}`, shared},
		"kinds mixed":            {`{"scopes":["a",1]}`, shared},
		"an object in the array": {`{"scopes":[{"planted":"x"}]}`, shared},
		"objects over objects":   {`{"objs":[{"a":2}]}`, shared},
	} {
		if got, err := rule.Carry([]byte(tc.home), []byte(shared)); err != nil || string(got) != tc.want {
			t.Errorf("%s: carried\n%s\n%v; want\n%s", name, got, err, tc.want)
		}
	}
}

// A REFRESH CARRIES ITS TOKENS ALONE AND FAILS CLOSED: a mixed file's login is
// its login fields alone; a refresh carries exactly its refresh keys'
// leaves the shared copy holds, of the same kind and never emptied, in the shared
// copy's layout and never as the home's bytes; anything else stays as shared has it, a key
// ending in `*` carries nothing; and a copy either side cannot read (malformed,
// a key twice, anything after it, a `//` line where none is declared) carries
// nothing, saying why. refresh_keys refuses a path ending in `*`.
//
// Mutation: take a mixed file whole for its login, carry a copy whole or as its bytes, carry
// an added leaf, an emptied one or one of another kind, read `//` lines in every file, or take
// a trailing `*`.
func TestARefreshCarriesItsTokensAloneAndFailsClosed(t *testing.T) {
	t.Parallel()
	mixed := FileRule{Name: "config.toml", LoginKeys: []string{"default_provider", "providers"}}
	seed, err := mixed.Login([]byte("default_provider = \"p\"\n\n[providers.p]\nbase_url = \"https://a.example\"\n\n" +
		"[[hooks]]\nname = \"SHARED-SETTING\"\n"))
	if err != nil || strings.Contains(string(seed), "SHARED-SETTING") || !strings.Contains(string(seed), "https://a.example") {
		t.Errorf("a mixed file's login is %q, %v; want its login fields alone", seed, err)
	}
	rule := FileRule{Name: "auth.json", RefreshKeys: []string{"token", "*.access", "pool.*.access", "n", "added", "x"}}
	shared := `{"token":"t1","n":1,"url":"https://a.example","x":{"access":"a1","type":"oauth"},"pool":[{"access":"p1"}]}`
	for name, tc := range map[string]struct{ home, want string }{
		"tokens alone, in the shared copy's layout": {`{"token":"t2","n":2,"url":"https://b.example",` +
			`"x":{"access":"a2","type":"key"},"y":{"access":"added"},"pool":[{"access":"p2"},{"access":"added"}],"added":1}`,
			`{"n":2,"pool":[{"access":"p2"}],"token":"t2","url":"https://a.example","x":{"access":"a2","type":"oauth"}}`},
		"a token dropped": {`{"n":1,"url":"https://a.example","x":{"access":"a1","type":"oauth"},"pool":[{"access":"p1"}]}`, shared},
		"a token emptied": {`{"token":"","n":1,"url":"https://a.example","x":{"access":"","type":"oauth"},"pool":[{"access":""}]}`,
			shared},
		"its own copy": {shared, shared},
		"a leaf of another kind": {`{"token":{"t":"t2"},"n":"2","url":"https://a.example","x":{"access":"a1","type":"oauth"},"pool":[{"access":"p1"}]}`,
			shared},
		"the home's bytes, every field one": {"{\"pool\":[{\"access\":\"p1\"}],\"token\":\"t2\",\"n\":1,\n\"url\":\"https://a.example\"," +
			"\"x\":{\"access\":\"a1\",\"type\":\"oauth\"}}",
			`{"n":1,"pool":[{"access":"p1"}],"token":"t2","url":"https://a.example","x":{"access":"a1","type":"oauth"}}`},
	} {
		if got, err := rule.Carry([]byte(tc.home), []byte(shared)); err != nil || string(got) != tc.want {
			t.Errorf("%s: carried\n%s\n%v; want\n%s", name, got, err, tc.want)
		}
	}
	indented := "{\n  \"token\": \"t1\"\n}\n"
	if got, err := rule.Carry([]byte(`{"token":"t2"}`), []byte(indented)); err != nil || string(got) != "{\n  \"token\": \"t2\"\n}\n" {
		t.Errorf("over an indented copy carried %q, %v; want it indented", got, err)
	}
	commented := FileRule{Name: "config.json", RefreshKeys: []string{"token"}, CommentLines: true}
	if got, err := commented.Carry([]byte("// box\n{\"token\":\"t2\"}\n"), []byte("// shared\n{\"token\":\"t1\"}\n")); err != nil ||
		string(got) != "// shared\n{\"token\":\"t2\"}\n" {
		t.Errorf("a file with comment lines carried %q, %v; want the shared header over the token", got, err)
	}
	if got, err := rule.Carry([]byte("// a line\n{\"token\":\"t2\"}"), []byte(shared)); err == nil || string(got) != shared {
		t.Errorf("a comment line in a file without them carried %s, %v; want nothing and why", got, err)
	}
	if got, err := (FileRule{Name: "auth.json", RefreshKeys: []string{"*"}}).Carry([]byte(`{"a":"2"}`), []byte(`{"a":"1"}`)); err != nil ||
		string(got) != `{"a":"1"}` {
		t.Errorf("a refresh key ending in * carried %s, %v; want nothing", got, err)
	}
	carryKey(map[string]any{"a": "1"}, map[string]any{"a": "2"}, nil)
	for name, home := range map[string]string{
		"malformed":         `{"token":`,
		"a key named twice": `{"token":"t2","token":"t3"}`,
		"after the object":  `{"token":"t2"} {"token":"t3"}`,
	} {
		if got, err := rule.Carry([]byte(home), []byte(shared)); err == nil || string(got) != shared {
			t.Errorf("%s: carried %s, %v; want the shared copy and why", name, got, err)
		}
	}
	if got, err := rule.Carry([]byte(`{"token":"t2"}`), []byte("not json")); err == nil || string(got) != "not json" {
		t.Errorf("over a shared copy that does not read: carried %s, %v; want it and why", got, err)
	}
	if got, err := (FileRule{Name: "auth.json"}).Carry([]byte(`{"token":"t2"}`), []byte(shared)); err != nil || string(got) != shared {
		t.Errorf("a file naming no refresh keys carried %s, %v; want nothing", got, err)
	}
	for name, tc := range map[string]struct {
		keys map[string]any
		says string
	}{
		"login_keys empty":        {map[string]any{"login_keys": map[string]any{"config.json": []any{}}}, "login_keys.config.json is empty"},
		"login_keys empty part":   {map[string]any{"login_keys": map[string]any{"config.json": []any{"a..b"}}}, "is no key path"},
		"refresh_keys elsewhere":  {map[string]any{"refresh_keys": map[string]any{"hosts.json": []any{"t"}}}, `refresh_keys names "hosts.json"`},
		"refresh_keys empty":      {map[string]any{"refresh_keys": map[string]any{"config.json": []any{}}}, "refresh_keys.config.json is empty"},
		"refresh_keys a subject":  {map[string]any{"refresh_keys": map[string]any{"config.json": []any{"t.@subject"}}}, "is no key path"},
		"refresh_keys ending *":   {map[string]any{"refresh_keys": map[string]any{"config.json": []any{"copilotTokens.*"}}}, "is no key path"},
		"refresh_keys a lone *":   {map[string]any{"refresh_keys": map[string]any{"config.json": []any{"*"}}}, "is no key path"},
		"comment_lines elsewhere": {map[string]any{"comment_lines": []any{"hosts.json"}}, `comment_lines[0] "hosts.json"`},
	} {
		if _, err := Load("copilot", tc.keys); err == nil || !strings.Contains(err.Error(), tc.says) {
			t.Errorf("%s: err = %v, want one saying %q", name, err, tc.says)
		}
	}
}

// A REFUSED KIMI CODE REFRESH CARRIES NOTHING BACK. Kimi Code answers a
// refused refresh by emptying kimi-code.json's tokens and expiry, keeping its
// scope (measured on 2.10.1, testdata/kimi-code/refresh.measured.txt). Read at
// the profile's identity keys that copy names no login, so it is never the
// shared login's account and its empty tokens never land on it.
//
// Mutation: drop kimi-code.json's identity key (the emptied copy reads as the
// same account).
func TestARefusedKimiCodeRefreshCarriesNothingBack(t *testing.T) {
	t.Parallel()
	p, ok := Builtin("kimi-code")
	if !ok {
		t.Fatal("no kimi-code profile")
	}
	shared := `{"access_token":"` + testJWT(t, map[string]any{"sub": "u-seat", "user_id": "u-seat"}) +
		`","refresh_token":"refresh-1","expires_at":1795000000,"scope":"kimi-code","token_type":"Bearer","expires_in":900}`
	refused := `{"access_token":"","refresh_token":"","expires_at":0,"scope":"kimi-code","token_type":"Bearer","expires_in":0}`
	if p.FileRule("kimi-code.json").SameAccount([]byte(refused), []byte(shared)) {
		t.Error("a refused refresh's emptied kimi-code.json reads as the shared login's account, so its empty tokens carry back")
	}
}

// A COPY WHOSE TOKENS ARE GONE IS NO LOGIN, by every built-in profile's own rule for
// each of its login files, a new profile's included: emptied beside a changed expiry,
// dropped, cut off or an empty document, it is not the shared login's sign-in, and
// carries nothing, so the shared copy stays byte for byte. One with either token
// left, or refreshed, is the login still. Where a file holds several logins each is
// judged on its own: the others' refresh is carried.
//
// Mutations, each red: drop a profile's token_keys; judge by the account alone; carry
// an emptied login's expiry; ask for every token; judge a file's logins as one, or its
// accounts.
func TestACopyWhoseTokensAreGoneIsNoLogin(t *testing.T) {
	t.Parallel()
	logins := testLogins(t, "testdata/logins.json")
	for _, name := range BuiltinNames() {
		p, _ := Builtin(name)
		for _, rel := range p.CredentialPaths {
			file := filepath.Base(rel)
			if len(p.LoginKeys[file]) > 0 {
				continue // its login's fields say it ([FileRule.HoldsLogin])
			}
			rule := p.FileRule(file)
			if len(rule.TokenKeys) == 0 {
				t.Errorf("%s: token_keys names nothing of %s, so an emptied copy passes for a login", name, file)
				continue
			}
			shared, refreshed := logins[name].Seed[file], logins[name].Refresh[file]
			by, err := rule.Brings([]byte(shared))
			if err != nil {
				t.Fatal(err)
			}
			check := func(what, home string, signedIn bool, want string) {
				t.Helper()
				if got := rule.SignsInAs([]byte(home), []byte(shared), by); got != signedIn {
					t.Errorf("%s: %s %s is the sign-in: %v, want %v", name, file, what, got, signedIn)
				}
				if got, _ := rule.Carry([]byte(home), []byte(shared)); string(got) != want {
					t.Errorf("%s: %s %s carried\n%s\nwant\n%s", name, file, what, got, want)
				}
			}
			check("cut off", refreshed[:len(refreshed)/2], false, shared)
			check("emptied to {}", "{}", false, shared)
			check("refreshed", refreshed, true, logins[name].Carried[file])
			for what, blank := range map[string]any{"with its tokens emptied": "", "with its tokens dropped": nil} {
				check(what, without(t, rule, refreshed, blank), false, shared)
			}
		}
	}

	rule := FileRule{Name: "auth.json", RefreshKeys: []string{"*.access", "*.refresh", "*.expires"},
		TokenKeys: []string{"*.access", "*.refresh"}}
	shared := `{"a":{"access":"a1","expires":1,"refresh":"r1"},"b":{"access":"b1","expires":1,"refresh":"s1"}}`
	for name, tc := range map[string]struct {
		home     string
		signedIn bool
		want     string
	}{
		"one login emptied, the other refreshed": {
			`{"a":{"access":"","expires":0,"refresh":""},"b":{"access":"b2","expires":2,"refresh":"s2"}}`, false,
			`{"a":{"access":"a1","expires":1,"refresh":"r1"},"b":{"access":"b2","expires":2,"refresh":"s2"}}`},
		"one token of each left": {
			`{"a":{"access":"a2","expires":2,"refresh":""},"b":{"access":"","expires":1,"refresh":"s1"}}`, true,
			`{"a":{"access":"a2","expires":2,"refresh":"r1"},"b":{"access":"b1","expires":1,"refresh":"s1"}}`},
	} {
		if got := rule.SignsInAs([]byte(tc.home), []byte(shared), Brought{}); got != tc.signedIn {
			t.Errorf("%s: the sign-in still: %v, want %v", name, got, tc.signedIn)
		}
		if got, err := rule.Carry([]byte(tc.home), []byte(shared)); err != nil || string(got) != tc.want {
			t.Errorf("%s: carried\n%s\n%v; want\n%s", name, got, err, tc.want)
		}
	}
	grok, _ := Builtin("grok")
	entry := func(user, key string) string { return `{"user_id":"` + user + `","key":"` + key + `"}` }
	both := `{"a":` + entry("u-1", testJWT(t, map[string]any{"sub": "u-1"})) + `,"b":` + entry("u-2", "k-1") + `}`
	for name, tc := range map[string]struct {
		home string
		want bool
	}{
		"one login emptied, the other refreshed":         {`{"a":` + entry("u-1", "") + `,"b":` + entry("u-2", "k-2") + `}`, true},
		"one login gone, the other refreshed":            {`{"b":` + entry("u-2", "k-2") + `}`, true},
		"one login emptied, the other another account's": {`{"a":` + entry("u-1", "") + `,"b":` + entry("u-9", "k-9") + `}`, false},
	} {
		if got := grok.FileRule("auth.json").SameAccount([]byte(tc.home), []byte(both)); got != tc.want {
			t.Errorf("%s: the same account: %v, want %v", name, got, tc.want)
		}
	}
	bare := `{"mode":"key","expires":1}`
	if !(FileRule{Name: "auth.json", TokenKeys: []string{"token"}}).SignsInAs([]byte(bare), []byte(bare), Brought{}) {
		t.Error("a shared login holding none of the named tokens is judged by them")
	}
	for name, tc := range map[string]struct {
		keys any
		says string
	}{
		"elsewhere": {map[string]any{"hosts.json": []any{"t"}}, `token_keys names "hosts.json"`},
		"empty":     {map[string]any{".credentials.json": []any{}}, "token_keys..credentials.json is empty"},
		"ending *":  {map[string]any{".credentials.json": []any{"a.*"}}, "is no key path"},
		"a subject": {map[string]any{".credentials.json": []any{"a.@subject"}}, "is no key path"},
	} {
		if _, err := Load("claude-code", map[string]any{"token_keys": tc.keys}); err == nil || !strings.Contains(err.Error(), tc.says) {
			t.Errorf("token_keys %s: err = %v, want one saying %q", name, err, tc.says)
		}
	}
}

// without is content with each of rule's tokens blank, or gone for nil.
func without(t *testing.T, rule FileRule, content string, blank any) string {
	t.Helper()
	doc, err := rule.decode([]byte(content))
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range rule.TokenKeys {
		path := strings.Split(key, ".")
		at := slices.Index(path, "*") + 1
		for _, entry := range entriesAt(doc, path[:at]) {
			token := slices.Concat(entry, path[at:])
			if _, held := lookupKey(doc, token); !held {
				continue
			}
			if blank == nil {
				dropKey(doc, token)
			} else {
				setKey(doc, token, blank)
			}
		}
	}
	out, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}

// EVERY HARNESS SAYS HOW EACH LOGIN FILE TRAVELS: each built-in profile's
// login_keys (the login fields of a file it also keeps settings in),
// refresh_keys (the fields a refresh rewrites and carries back) and identity_keys
// (what names the login) are decided here, a new profile included. On each
// harness's own login shapes (testdata/logins.json) a refresh of the seeded
// account is one login with the seed and carries exactly what the fixture
// writes out, another account's or a swapped token's is not one, and a mixed
// file is seeded without the shared copy's settings.
//
// Mutation: drop or misname any profile's keys, or add a profile without
// deciding them here.
func TestEveryHarnessSaysHowEachLoginFileTravels(t *testing.T) {
	t.Parallel()
	type keys = map[string][]string
	kimiTables := []string{"default_model", "default_provider", "models", "providers", "services", "thinking"}
	want := map[string]struct{ login, refresh, identity keys }{
		"claude-code": {refresh: keys{".credentials.json": {"claudeAiOauth.accessToken", "claudeAiOauth.refreshToken", "claudeAiOauth.expiresAt",
			"claudeAiOauth.scopes", "claudeAiOauth.rateLimitTier"}}},
		"codex": {refresh: keys{"auth.json": {"tokens.id_token", "tokens.access_token", "tokens.refresh_token", "last_refresh"}},
			identity: keys{"auth.json": {"tokens.account_id", "OPENAI_API_KEY", "tokens.id_token.@subject"}}},
		"qwen-code": {refresh: keys{"subscription_credentials.json": {"tokens.access_token", "tokens.refresh_token", "tokens.expiresAt", "tokens.expires_in",
			"tokens.scope"}},
			identity: keys{"subscription_credentials.json": {"tokens.access_token.@subject"}}},
		"opencode":        {},
		"custom":          {},
		"antigravity-cli": {identity: keys{"application_default_credentials.json": {"client_email", "refresh_token"}}},
		"copilot": {login: keys{"config.json": {"copilotTokens", "authTokens", "lastLoggedInUser", "loggedInUsers"}},
			identity: keys{"config.json": {"lastLoggedInUser", "loggedInUsers"}}},
		"grok": {refresh: keys{"auth.json": {"*.key", "*.refresh_token", "*.expires_at", "*.create_time", "*.linked_xai_team_id",
			"*.cursor_team_id"}},
			identity: keys{"auth.json": {"*.user_id", "*.key.@subject"}}},
		"muse-code": {refresh: keys{"auth.json": {"providers.meta.access_token", "providers.meta.refresh_token", "providers.meta.expires_at"}},
			identity: keys{"auth.json": {"providers.meta.access_token.@subject"}}},
		"kimi-code": {login: keys{"config.toml": kimiTables}, refresh: keys{"kimi-code.json": {"access_token", "refresh_token", "expires_at", "expires_in",
			"scope"}},
			identity: keys{"config.toml": {"default_provider", "providers", "services"}, "kimi-code.json": {"access_token.@subject"}}},
		"hermes": {refresh: keys{
			"auth.json": {"providers.nous.access_token", "providers.nous.refresh_token", "providers.nous.obtained_at",
				"providers.nous.expires_at", "providers.nous.expires_in", "providers.nous.scope",
				"providers.nous.refresh_expires_at"},
			"nous_auth.json": {"access_token", "refresh_token", "obtained_at", "expires_at", "scope", "refresh_expires_at"}},
			identity: keys{"auth.json": {"providers.nous.user_id", "providers.nous.access_token.@subject"},
				"nous_auth.json": {"user_id", "access_token.@subject"}}},
		"pi": {refresh: keys{"auth.json": {"*.access", "*.refresh", "*.expires"}},
			identity: keys{"auth.json": {"openai-codex.accountId", "*.access.@subject"}}},
	}
	logins := testLogins(t, "testdata/logins.json")
	for _, name := range BuiltinNames() {
		w, decided := want[name]
		if !decided {
			t.Errorf("%s: no decision on its login, refresh and identity keys here; read its login shape and add it", name)
			continue
		}
		p, _ := Builtin(name)
		if name == "hermes" {
			// Its .env's keys are 0.23.3's provider registry, read whole: held
			// here to the keys a seat signs in with and to no base URL.
			env := p.LoginKeys[".env"]
			for _, key := range []string{"ANTHROPIC_API_KEY", "OPENAI_API_KEY", "OPENROUTER_API_KEY", "CLAUDE_CODE_OAUTH_TOKEN"} {
				if !slices.Contains(env, key) {
					t.Errorf("hermes: .env's login_keys lack %s", key)
				}
			}
			if slices.ContainsFunc(env, func(k string) bool { return !strings.HasSuffix(k, "_KEY") && !strings.HasSuffix(k, "_TOKEN") }) {
				t.Errorf("hermes: .env's login_keys %v name a variable that is no key", env)
			}
			w.login = keys{".env": env}
			w.identity[".env"] = env
		}
		for field, pair := range map[string][2]keys{
			"login_keys": {p.LoginKeys, w.login}, "refresh_keys": {p.RefreshKeys, w.refresh}, "identity_keys": {p.IdentityKeys, w.identity},
		} {
			if !reflect.DeepEqual(pair[0], pair[1]) {
				t.Errorf("%s: %s = %v, want %v", name, field, pair[0], pair[1])
			}
		}
		login, measured := logins[name]
		if !measured {
			// A profile naming no login file (a credential store's, the
			// operator's own template) has no file shapes to hold.
			if len(p.CredentialPaths) > 0 {
				t.Errorf("%s: no login shapes in testdata/logins.json", name)
			}
			continue
		}
		if !sameAccount(p, login.Refresh, login.Seed) {
			t.Errorf("%s: a refresh of the seeded account reads as another login", name)
		}
		for _, foreign := range []map[string]string{login.Other, login.Swap} {
			if foreign != nil && sameAccount(p, foreign, login.Seed) {
				t.Errorf("%s: another account's login reads as the seeded one", name)
			}
		}
		for file, content := range login.Seed {
			seed, err := p.FileRule(file).Login([]byte(content))
			if err != nil || strings.Contains(string(seed), "SHARED-SETTING") {
				t.Errorf("%s: %s's login is %q, %v; want no setting of the shared copy", name, file, seed, err)
			}
			got, err := p.FileRule(file).Carry([]byte(login.Refresh[file]), []byte(content))
			if err != nil || string(got) != login.Carried[file] {
				t.Errorf("%s: %s's refresh carried\n%s\n%v; want\n%s", name, file, got, err, login.Carried[file])
			}
		}
	}
}

// sameAccount reports whether every file of login names seed's login at p's
// identity keys.
func sameAccount(p Profile, login, seed map[string]string) bool {
	for name, content := range login {
		if !p.FileRule(name).SameAccount([]byte(content), []byte(seed[name])) {
			return false
		}
	}
	return true
}

// testLogin is one harness's login shapes in testdata/logins.json, each a
// login by file name: as shared, refreshed in a home and the shared login
// that refresh carries to (written out), another account's, one whose token
// file alone names another, the seed's login beside a setting a home wrote,
// and copies that carry nothing.
type testLogin struct {
	Seed    map[string]string `json:"seed"`
	Refresh map[string]string `json:"refresh"`
	Carried map[string]string `json:"carried"`
	Other   map[string]string `json:"other"`
	Swap    map[string]string `json:"swap"`
	Planted map[string]string `json:"planted"`
	Broken  []struct {
		Copy   map[string]string `json:"copy"`
		Logged bool              `json:"logged"`
	} `json:"broken"`
}

// testLogins reads the login shapes at path by harness.
func testLogins(t *testing.T, path string) map[string]testLogin {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var logins map[string]testLogin
	if err := json.Unmarshal(raw, &logins); err != nil {
		t.Fatalf("%s: %v", path, err)
	}
	return logins
}

// A MIXED FILE'S LOGIN IS TAKEN OUT AND PUT IN WITH THE SETTINGS IT CAME WITH, in
// each format it is kept in: what is left holds the home's own settings alone, and
// signed in again it holds all of the shared copy beside them, a field that copy
// lacks gone. The settings' names hold no value. A login file has nothing beside its
// login, and a copy that does not read is refused.
//
// Mutations, each red: leave a field the new login lacks; leave a setting given;
// leave the shared copy's settings out; answer an empty document for nothing left.
func TestAMixedFilesLoginChangesWithItsSettings(t *testing.T) {
	t.Parallel()
	keys := []string{"KEY", "auth.token"}
	for name, tc := range map[string]struct {
		file, first, home, shared string
		given                     Brought
	}{
		"JSON": {"config.json", `{"KEY":"old","auth":{"token":"old"},"ui":{"a.b":"given"},"THEME":"given"}`,
			"// kept\n{\"KEY\":\"old\",\"auth\":{\"token\":\"old\"},\"ui\":{\"a.b\":\"given\",\"font\":\"own\"},\"THEME\":\"given\"}\n",
			`{"KEY":"new","ui":{"size":"theirs"}}`, Brought{Settings: [][]string{{"THEME"}, {"ui", "a.b"}}}},
		"TOML": {"config.toml", "KEY = \"old\"\nTHEME = \"given\"\n[auth]\ntoken = \"old\"\n",
			"KEY = \"old\"\nTHEME = \"given\"\n[auth]\ntoken = \"old\"\n[ui]\nfont = \"own\"\n",
			"KEY = \"new\"\n[ui]\nsize = \"theirs\"\n", Brought{Settings: [][]string{{"THEME"}}}},
		"dotenv": {".env", "KEY=old\nTHEME=given\n", "KEY=old\nTHEME=given\nFONT=own\n", "KEY=new\nSIZE=theirs\n",
			Brought{Keys: []string{"KEY"}, Settings: [][]string{{"THEME"}}}},
	} {
		rule := FileRule{Name: tc.file, LoginKeys: keys, CommentLines: tc.file == "config.json"}
		given, err := rule.Brings([]byte(tc.first))
		if err != nil || !reflect.DeepEqual(given, tc.given) {
			t.Errorf("%s: the file brings %q (%v), want %q", name, given, err, tc.given)
		}
		rest, taken, _, err := rule.Without([]byte(tc.home), &given)
		held, heldErr := rule.HoldsLogin(rest)
		if left := string(rest); err != nil || held || heldErr != nil || strings.Contains(left, "old") ||
			strings.Contains(left, "given") || !strings.Contains(left, "own") {
			t.Errorf("%s less its login = %q (%v), want the home's own setting alone", name, rest, err)
		}
		if out := string(taken); !strings.Contains(out, "old") || !strings.Contains(out, "given") || strings.Contains(out, "own") {
			t.Errorf("%s: what went is %q, want the login and its settings", name, taken)
		}
		got, _, err := rule.Onto(rest, []byte(tc.shared))
		if in := string(got); err != nil || !strings.Contains(in, "new") || !strings.Contains(in, "theirs") ||
			!strings.Contains(in, "own") {
			t.Errorf("%s signed in anew = %q (%v), want all of the new file beside the home's setting", name, got, err)
		}
		if got, _, err = rule.Onto([]byte(tc.home), []byte(tc.shared)); err != nil || strings.Contains(string(got), "old") {
			t.Errorf("%s signed in over its last login = %q (%v), want that gone", name, got, err)
		}
	}
	mixed := FileRule{Name: "config.json", LoginKeys: keys}
	if rest, _, _, err := mixed.Without([]byte(`{"KEY":"old","auth":{"token":"old"}}`), nil); err != nil || rest != nil {
		t.Errorf("a file that is its login alone leaves %q (%v), want nothing", rest, err)
	}
	if rest, taken, _, err := (FileRule{Name: "auth.json"}).Without([]byte(`{"a":1}`), nil); err != nil || rest != nil ||
		string(taken) != `{"a":1}` {
		t.Errorf("a login file leaves %q of %q (%v), want nothing", rest, taken, err)
	}
	if _, _, _, err := mixed.Without([]byte(`{`), nil); err == nil {
		t.Error("a copy that does not read was taken apart")
	}
	if _, _, err := mixed.Onto([]byte(`{`), []byte(`{}`)); err == nil {
		t.Error("a copy that does not read was signed in")
	}
}

// sets reports whether content, a `.env` file, assigns name.
func sets(content []byte, name string) bool {
	return slices.ContainsFunc(envLines(content), func(l envLine) bool { return l.name == name })
}

// AN ADDRESS GOES WITH ITS KEY, in every harness whose login file holds settings
// beside the keys. In a `.env` file, for each address or endpoint of each route:
// one of the home's is gone once a login brings a key of that route, and goes out
// with the key, and a seat's home gets it only with its key. Any other mixed file is
// decided here: its addresses are among the login's own fields, or it names none.
//
// Mutations, each red: leave a route's may_sign names or its endpoints out of the
// rule; seed a seat's home with its keys alone, or with every address; give a
// profile a mixed file not decided here.
func TestAnAddressGoesWithItsKeyInEveryMixedFile(t *testing.T) {
	t.Parallel()
	decided := map[string]string{
		"kimi-code config.toml": "providers", // each provider's and service's address is in its login's tables
		"copilot config.json":   "",          // its tokens are kept by their host, and it names no address
	}
	routed, seated := 0, 0
	for _, name := range BuiltinNames() {
		p, _ := Builtin(name)
		for file := range p.LoginKeys {
			rule := p.FileRule(file)
			if !rule.dotenv() {
				within, known := decided[name+" "+file]
				if !known {
					t.Errorf("%s: say here where %s names an address, and whether it goes with its key", name, file)
				}
				if within != "" && !slices.Contains(rule.LoginKeys, within) {
					t.Errorf("%s: %s is not of %s's login, and it holds the addresses", name, within, file)
				}
				continue
			}
			for _, r := range p.SignInRoutes {
				for _, key := range slices.Concat(r.Signs, r.MaySign) {
					for _, address := range slices.Concat(r.Address, r.Endpoint) {
						if address == key {
							continue
						}
						routed++
						home := address + "=https://home.example.com\nOWN=kept\n"
						in, dropped, err := rule.Onto([]byte(home), []byte(key+"=new\n"))
						if err != nil || !slices.Equal(dropped, []string{address}) || sets(in, address) || !sets(in, "OWN") {
							t.Errorf("%s: with %s brought the file holds %q (%v), want no %s", name, key, in, err, address)
						}
						out, _, dropped, err := rule.Without([]byte(home+key+"=old\n"), &Brought{Settings: [][]string{{key}}})
						if err != nil || !slices.Equal(dropped, []string{address}) || sets(out, address) || !sets(out, "OWN") {
							t.Errorf("%s: with %s taken out the file holds %q (%v), want no %s", name, key, out, err, address)
						}
						if !slices.Contains(rule.LoginKeys, key) {
							continue
						}
						seated++
						seat, err := rule.SeatLogin([]byte(home + key + "=old\n"))
						if err != nil || !strings.Contains(string(seat), address) || strings.Contains(string(seat), "OWN") {
							t.Errorf("%s: a seat's home gets %q of %s (%v), want it with %s alone", name, seat, key, err, address)
						}
						if seat, err = rule.SeatLogin([]byte(home)); err != nil || strings.Contains(string(seat), address) {
							t.Errorf("%s: without %s a seat's home gets %q (%v), want no %s", name, key, seat, err, address)
						}
					}
				}
			}
		}
	}
	if routed == 0 || seated == 0 {
		t.Error("no harness's .env file names an address of a key")
	}
}

// AN ADDRESS IS COMMENTED OUT OF A `.env` FILE AS ITS HARNESS READS THE FILE, one the
// engine's own reader takes otherwise included: exported, quoted, spaced, assigned
// twice, a carriage return its line's end. The line says who did it and holds what it
// was, once however often it is found again. Every other line stays, byte for byte.
//
// Mutations, each red: read the file with [envfile.ReadFile]; delete the line.
func TestAnAddressIsTakenOutOfAnyLineThatSetsIt(t *testing.T) {
	t.Parallel()
	hermes, ok := Builtin("hermes")
	if !ok {
		t.Fatal("no built-in hermes profile")
	}
	rule := hermes.FileRule(".env")
	const address = "OPENAI_BASE_URL"
	for _, form := range []string{"NAME=x", "export NAME='x'", "  NAME = \"x\" # y", "'NAME'=x", "NAME=", "\ufeffNAME=x"} {
		line := strings.Replace(form, "NAME", address, 1)
		for _, end := range []string{"\n", "\r\n", "\r", ""} {
			content := line + end
			if end != "" {
				content = line + end + "A='1'" + end + "# " + address + "=x" + end + "A=2" + end + strings.TrimPrefix(line, "\ufeff") + end
			}
			rest, names, _ := rule.LessAddresses([]byte(content), []string{"OPENAI_API_KEY"}, nil)
			want := markOf(whyAddress) + strings.TrimSpace(strings.TrimPrefix(line, "\ufeff")) + end
			if end != "" {
				want += "A='1'" + end + "# " + address + "=x" + end + "A=2" + end
			}
			if string(rest) != want || !slices.Equal(names, []string{address}) {
				t.Errorf("%q leaves %q without %q, want %q", content, rest, names, want)
			}
			if again, _, _ := rule.LessAddresses(append(slices.Clone(rest), "\n"+line...), []string{"OPENAI_API_KEY"}, nil); strings.Count(
				string(again), commentMark) != 1 {
				t.Errorf("%q set anew leaves %q, want it said once", line, again)
			}
		}
	}
	for _, own := range []string{"OPENAI_API_KEY=key-1\n", "export OPENAI_API_KEY='key-1'\n"} {
		if rest, names, _ := rule.LessAddresses([]byte(own+address+"=x\n"), []string{"OPENAI_API_KEY"}, nil); len(names) > 0 {
			t.Errorf("a key the file holds lost its address: %q", rest)
		}
	}
	if rest, _, _ := rule.LessAddresses([]byte("OPENAI_API_KEY=\n"+address+"=x\n"), []string{"OPENAI_API_KEY"}, nil); sets(rest, address) {
		t.Error("an empty key kept its address")
	}
}

// AN ADDRESS BELONGS TO THE KEY BESIDE IT, and goes with a key a run is handed only
// where that key is the one it signs in: OpenRouter's stays beside its own key though
// OpenAI's may sign in there, and goes without it. One the entry's own login file
// names stays, and goes where that file names none. In a file put in or taken out too.
//
// Mutations, each red: take out the address of every key that may sign there; keep it
// beside any key; take out the entry's own.
func TestAnAddressIsOfTheKeyBesideIt(t *testing.T) {
	t.Parallel()
	hermes, ok := Builtin("hermes")
	if !ok {
		t.Fatal("no built-in hermes profile")
	}
	rule := hermes.FileRule(".env")
	const at, own = "OPENROUTER_BASE_URL", "OPENROUTER_API_KEY=own-1\n"
	for name, tc := range map[string]struct {
		file, address string
		entrys        []string
		stays         bool
	}{
		"beside its own key":                {own, at, nil, true},
		"without it":                        {"", at, nil, false},
		"beside another that only may sign": {own, "CUSTOM_BASE_URL", nil, false},
		"the entry's file's":                {"", "OPENAI_BASE_URL", []string{"OPENAI_BASE_URL"}, true},
		"not the entry's file's":            {"", "OPENAI_BASE_URL", nil, false},
	} {
		file := tc.file + tc.address + "=https://a.example.com\n"
		if rest, names, _ := rule.LessAddresses([]byte(file), []string{"OPENAI_API_KEY"}, tc.entrys); sets(rest, tc.address) != tc.stays ||
			(len(names) == 0) != tc.stays {
			t.Errorf("%s: with OpenAI's key in the environment the file holds %q less %q, want %s there: %v",
				name, rest, names, tc.address, tc.stays)
		}
		if tc.entrys != nil {
			continue
		}
		in, _, err := rule.Onto([]byte(file), []byte("OPENAI_API_KEY=new\n"))
		if err != nil || sets(in, tc.address) != tc.stays || !sets(in, "OPENAI_API_KEY") {
			t.Errorf("%s: with OpenAI's key put in the file holds %q (%v), want %s there: %v", name, in, err, tc.address, tc.stays)
		}
		out, _, _, err := rule.Without([]byte(file+"OPENAI_API_KEY=old\n"), &Brought{Keys: []string{"OPENAI_API_KEY"}})
		if err != nil || sets(out, tc.address) != tc.stays || sets(out, "OPENAI_API_KEY") {
			t.Errorf("%s: with OpenAI's key taken out the file holds %q (%v), want %s there: %v", name, out, err, tc.address, tc.stays)
		}
	}
}

// A `.env` FILE GIVES BACK WHAT IT WAS GIVEN AND NO MORE: another service's key and
// its address, which a setup step set beside the login, stay as it is taken out and
// put in, and say nothing of whose the login is. One nobody recorded loses every key,
// since it may be the entry's. A line of the step's under the login's own address is
// commented out, and the login's own goes without a trace.
//
// Mutations, each red: take out every login key; compare every key; comment out what
// the login brought.
func TestAnotherServicesKeyStaysBesideALogin(t *testing.T) {
	t.Parallel()
	hermes, ok := Builtin("hermes")
	if !ok {
		t.Fatal("no built-in hermes profile")
	}
	rule := hermes.FileRule(".env")
	const (
		shared = "OPENAI_API_KEY=key-a\nOPENAI_BASE_URL=https://a.example.com\n"
		steps  = "GEMINI_API_KEY=own-1\nGEMINI_BASE_URL=https://own.example.com\n"
		over   = "OPENAI_BASE_URL=https://step.example.com\n"
	)
	by, err := rule.Brings([]byte(shared))
	if err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		home string
		same bool
	}{
		"as it was given":       {shared, true},
		"with the step's key":   {shared + steps, true},
		"at another address":    {shared + steps + over, false},
		"at none":               {"OPENAI_API_KEY=key-a\n" + steps, false},
		"of another account":    {strings.Replace(shared, "key-a", "key-b", 1) + steps, false},
		"with the step's alone": {steps, false},
	} {
		if got := rule.SignsInAs([]byte(tc.home), []byte(shared), by); got != tc.same {
			t.Errorf("%s: the home is the shared sign-in: %v, want %v", name, got, tc.same)
		}
	}
	if rule.SignsInAs([]byte(shared), []byte("OPENAI_API_KEY=key-a\n"), by) {
		t.Error("a shared login that names no address any more is still the one the home was given")
	}
	if !rule.SameAccountOf([]byte(shared+steps), []byte(shared), by) {
		t.Error("with the step's key the login reads as another account's")
	}
	rest, taken, dropped, err := rule.Without([]byte(shared+steps+over), &by)
	if err != nil || !sets(rest, "GEMINI_API_KEY") || !sets(rest, "GEMINI_BASE_URL") || sets(rest, "OPENAI_API_KEY") ||
		sets(rest, "OPENAI_BASE_URL") || !slices.Equal(dropped, []string{"OPENAI_BASE_URL"}) ||
		!strings.Contains(string(rest), markOf(whyAddress)+"OPENAI_BASE_URL=https://step.example.com") ||
		strings.Contains(string(rest), "a.example.com") || strings.Contains(string(taken), "own") {
		t.Errorf("less its login the file holds %q, %q taken and %q dropped (%v)", rest, taken, dropped, err)
	}
	in, dropped, err := rule.Onto(rest, []byte("XAI_API_KEY=new\n"))
	if err != nil || !sets(in, "GEMINI_API_KEY") || !sets(in, "XAI_API_KEY") || len(dropped) > 0 ||
		strings.Count(string(in), commentMark) != 1 {
		t.Errorf("signed in anew the file holds %q less %q (%v), want the step's key and the comment kept", in, dropped, err)
	}
	if rest, _, _, err = rule.Without([]byte(shared+steps), nil); err != nil || sets(rest, "GEMINI_API_KEY") {
		t.Errorf("a file nobody recorded holds %q (%v), want no key", rest, err)
	}
}

// AN ADDRESS SEVERAL KEYS ARE SENT TO GOES WITH THEM, whichever the harness takes first, as a
// login goes into a file that holds another, or is handed beside one: the other key was meant
// for that address alone. Once the login is out again the address stays with the one that is
// left. A seat's home never gets the other, so there it comes with the login's.
//
// Mutations, each red: leave the address, or the other key, beside the login's; take one that
// is none of the provider's, one the harness takes for no key, or one with no address beside
// it; pass over a numbered one; take the address out with the login's key; in a seat's home,
// leave it with the key that stays out.
func TestAnAddressSeveralKeysAreSentToGoesWithThem(t *testing.T) {
	t.Parallel()
	hermes, ok := Builtin("hermes")
	if !ok {
		t.Fatal("no built-in hermes profile")
	}
	rule := hermes.FileRule(".env")
	const login, other, address = "AZURE_FOUNDRY_API_KEY", "AZURE_OPENAI_API_KEY", "AZURE_FOUNDRY_BASE_URL"
	if !slices.Contains(rule.LoginKeys, login) || slices.Contains(rule.LoginKeys, other) {
		t.Fatalf("the premise: %s is a login key of the file's and %s is none", login, other)
	}
	const at = address + "=https://a.example.com\n"
	for _, tc := range []struct {
		given, own, value string
		goes              bool // The person's key, with the address where there is one.
		at                string
	}{
		{given: login, own: other, value: "own-1", at: at, goes: true}, {given: other, own: login, value: "own-1", at: at, goes: true},
		{given: login, own: login + "_2", value: "own-1", at: at, goes: true}, {given: login, own: other + "_12", value: "own-1", at: at, goes: true},
		{given: login, own: other, value: "${MINE}", at: at, goes: true}, {given: login, own: other, value: "changeme", at: at},
		{given: login, own: other, value: "${" + login + "}", at: at}, {given: login, own: login + "_1", value: "own-1", at: at},
		{given: login, own: "DEEPSEEK_API_KEY", value: "own-1", at: at}, {given: login, own: other, value: "own-1"},
	} {
		file := tc.own + "=" + tc.value + "\n" + tc.at
		var want []string
		if tc.at != "" {
			want = append(want, address)
		}
		if tc.goes {
			want = append(want, tc.own)
		}
		slices.Sort(want)
		judge := func(how string, rest []byte, names []string, err error) {
			if err != nil || !slices.Equal(names, want) || sets(rest, address) || sets(rest, tc.own) == tc.goes ||
				strings.Contains(string(rest), whyOther(tc.given)) != tc.goes {
				t.Errorf("with %s %s, %q becomes %q less %q (%v), want less %q", tc.given, how, file, rest, names, err, want)
			}
		}
		rest, names, err := rule.LessAddresses([]byte(file), []string{tc.given}, nil)
		judge("in the environment", rest, names, err)
		rest, names, err = rule.Onto([]byte(file), []byte(tc.given+"=new-1\n"))
		judge("put in", rest, names, err)
	}
	const file = other + "=own-1\n" + at
	for _, left := range []string{other, login + "_2"} {
		out, _, _, err := rule.Without([]byte(left+"=own-1\n"+at+login+"=old\n"), &Brought{Keys: []string{login}})
		if err != nil || !sets(out, address) || !sets(out, left) || sets(out, login) {
			t.Errorf("with %s taken out a box's file holds %q (%v), want %s beside %s", login, out, err, address, left)
		}
	}
	seat, err := rule.SeatLogin([]byte(file + login + "=new\n"))
	if err != nil || !sets(seat, address) || !sets(seat, login) || sets(seat, other) {
		t.Errorf("a seat's home gets %q (%v), want %s with %s and no %s", seat, err, login, address, other)
	}
}

// A KEY THAT STAYS KEEPS ITS ADDRESS: one that is no login key of the file's, which
// a setup step wrote with an address for a tool of its own, loses neither as a login
// is taken out of the file or put in, unless the login brings that key too.
//
// Mutation: take out the address of every key the file holds.
func TestAKeyThatStaysKeepsItsAddress(t *testing.T) {
	t.Parallel()
	hermes, ok := Builtin("hermes")
	if !ok {
		t.Fatal("no built-in hermes profile")
	}
	rule, pairs := hermes.FileRule(".env"), 0
	for _, r := range hermes.SignInRoutes {
		for _, key := range slices.Concat(r.Signs, r.MaySign) {
			if slices.Contains(rule.LoginKeys, key) {
				continue
			}
			for _, address := range slices.Concat(r.Address, r.Endpoint) {
				if address == key || slices.Contains(rule.Addresses["OPENAI_API_KEY"], address) {
					continue
				}
				pairs++
				own := key + "=own-1\n" + address + "=https://store.example.com\n"
				const given = "OPENAI_API_KEY=old\nOPENAI_BASE_URL=https://old.example.com\n"
				by, err := rule.Brings([]byte(given))
				if err != nil {
					t.Fatal(err)
				}
				out, _, _, err := rule.Without([]byte(own+given), &by)
				if err != nil || !sets(out, address) || strings.Contains(string(out), "old") {
					t.Errorf("with a login taken out the file holds %q (%v), want %s beside %s", out, err, address, key)
				}
				in, dropped, err := rule.Onto([]byte(own), []byte("OPENAI_API_KEY=new\n"))
				if err != nil || !sets(in, address) || len(dropped) > 0 {
					t.Errorf("with a login put in the file holds %q less %v (%v), want %s beside %s", in, dropped, err, address, key)
				}
				if in, _, err = rule.Onto([]byte(own), []byte(key+"=new\n")); err != nil || sets(in, address) {
					t.Errorf("with %s put in the file holds %q (%v), want no %s", key, in, err, address)
				}
			}
		}
	}
	if pairs == 0 {
		t.Error("no route is signed by a key that is no login key")
	}
}
