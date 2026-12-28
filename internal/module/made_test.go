package module_test

import (
	"os"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/clientca"
	"github.com/crewlet/crewlet/internal/es256"
	"github.com/crewlet/crewlet/internal/module"
)

func cloud(t *testing.T, replace ...string) (*module.Definition, error) {
	t.Helper()
	raw, err := os.ReadFile("testdata/cloud.yaml")
	if err != nil {
		t.Fatal(err)
	}
	file := string(raw)
	for i := 0; i < len(replace); i += 2 {
		if !strings.Contains(file, replace[i]) {
			t.Fatalf("the definition has no %q", replace[i])
		}
		file = strings.ReplaceAll(file, replace[i], replace[i+1])
	}
	return module.Parse([]byte(file))
}

func made(t *testing.T, m module.Make) string {
	t.Helper()
	secret, err := m.New(time.Now())
	if err != nil {
		t.Fatal(err)
	}
	return secret
}

// A KEY'S PUBLIC HALF IS READ AS ANY VALUE IS, by its own place, and is no secret. The
// private half is one, and no public half has it in it.
func TestAKeysPublicHalfIsAValueOfItsOwn(t *testing.T) {
	t.Parallel()
	d, err := cloud(t)
	if err != nil {
		t.Fatal(err)
	}
	held := map[string]any{"company.authority": made(t, module.MakeAuthority), "company.key": made(t, module.MakeES256)}
	read := func(place string) string {
		t.Helper()
		v, ok, err := d.Value(place, func(place string) (any, bool, error) { v, ok := held[place]; return v, ok, nil })
		text, isText := v.(string)
		if err != nil || !ok || !isText || strings.Contains(text, "PRIVATE") {
			t.Fatalf("{%s} is %v, %t, %v", place, v, ok, err)
		}
		if d.Secret(place) {
			t.Errorf("{%s} is taken for a secret", place)
		}
		return text
	}
	authority, err := clientca.Parse(held["company.authority"].(string))
	if err != nil {
		t.Fatal(err)
	}
	if got := read("company.authority.certificate"); got != authority.CertificatePEM() {
		t.Errorf("the authority shows %s", got)
	}
	key, err := es256.ParseKey(held["company.key"].(string))
	if err != nil {
		t.Fatal(err)
	}
	set, err := es256.KeySet(&key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	if got := read("company.key.jwks"); got != string(set) || !strings.Contains(got, `"kid":"`+read("company.key.id")+`"`) || strings.Contains(got, `"d":`) {
		t.Errorf("the key set is %s", got)
	}
	for _, place := range []string{"company.authority", "company.key"} {
		if !d.Secret(place) {
			t.Errorf("{%s} is taken for no secret", place)
		}
	}
	if v, ok, err := d.Value("company.key.jwks", func(string) (any, bool, error) { return nil, false, nil }); ok || err != nil {
		t.Errorf("before there is a key its set is %v, %v", v, err)
	}
	if _, ok, err := d.Value("company.key.jwks", func(string) (any, bool, error) { return "x", true, nil }); ok || err == nil || strings.Contains(err.Error(), "x\"") {
		t.Errorf("a set of what is no key: %t, %v", ok, err)
	}
}

// TWO AGENTS NEVER HAVE ONE SHORT NAME, though their handles begin alike, and it fits where few
// characters go.
func TestTwoAgentsNeverHaveOneShortName(t *testing.T) {
	t.Parallel()
	seen := map[string]string{}
	for _, handle := range []string{"sre", "senior-backend-engineer", "senior-backend-engineer-2", "senior-backend-engin", "Sre", "ünal", "日本"} {
		slug := module.Short(handle)
		if len(slug) > 27 || strings.Trim(slug, "abcdefghijklmnopqrstuvwxyz0123456789-") != "" || strings.Contains(slug, "--") {
			t.Errorf("%q is %q", handle, slug)
		}
		if other, twice := seen[slug]; twice {
			t.Errorf("%q and %q are both %q", handle, other, slug)
		}
		seen[slug] = handle
	}
	if got := module.Short("sre"); !strings.HasPrefix(got, "sre-") || got != module.Short("sre") {
		t.Errorf("sre is %q", got)
	}
	d, err := cloud(t)
	if err != nil {
		t.Fatal(err)
	}
	v, ok, err := d.Value("agent.short", func(place string) (any, bool, error) { return "sre", place == "agent.handle", nil })
	if v != module.Short("sre") || !ok || err != nil {
		t.Errorf("{agent.short} is %v, %t, %v", v, ok, err)
	}
}

// A TEXT'S PARTS ARE WHAT ITS PATTERN NAMES, and one that not every such text has may
// have no value.
func TestATextsPartsAreWhatItsPatternNames(t *testing.T) {
	t.Parallel()
	d, err := cloud(t)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ stored, place, want string }{
		{"acme:42:anchor/ab1/main", "company.anchor.account", "42"},
		{"acme:42:anchor/ab1/main", "company.anchor.id", "ab1"},
		{"acme:42:anchor/ab1/main", "company.anchor.profile", "main"},
		{"acme:42:anchor/ab1", "company.anchor.profile", ""},
		{"acme:42:anchor/ab1", "company.anchor", "acme:42:anchor/ab1"},
		{"another text", "company.anchor.account", ""},
	} {
		v, ok, err := d.Value(c.place, func(place string) (any, bool, error) { return c.stored, place == "company.anchor", nil })
		if text, _ := v.(string); err != nil || text != c.want || ok != (c.want != "") {
			t.Errorf("{%s} of %s is %v, %t, %v, want %q", c.place, c.stored, v, ok, err, c.want)
		}
	}
	if got := d.Company.Settings[2].Further(); strings.Join(got, " ") != "account id profile" {
		t.Errorf("a program is told the parts %q", got)
	}
	if _, err := cloud(t, "{company.anchor.account}/{agent.short}", "{company.anchor.profile}/{agent.short}"); err == nil || !strings.Contains(err.Error(), "{company.anchor.profile}, which may have no value") {
		t.Errorf("a part that may be missing among other words: %v", err)
	}
}

// WHO SIGNS IN IS NEVER ANYBODY ELSE'S TO SAY, and a key that signs is never sent. Each
// refusal says what to write.
func TestAKeyOnlySignsAndOnlyForWhomTheFileNames(t *testing.T) {
	t.Parallel()
	const (
		who  = `name: "acme-{company.slug}-seat-{agent.short}"`
		by   = `by: "{company.authority}"`
		kept = "    key: {secret: true, make: es256}\n"
		head = `headers: {X-Account: "{company.anchor.account}"}`
	)
	for name, c := range map[string]struct {
		replace []string
		want    string // empty for one that is fine
	}{
		"a name the company chose whole":      {[]string{who, `name: "{company.slug}"`}, ""},
		"a certificate shown":                 {[]string{head, `headers: {X-Key: "{company.key.id}"}`, "/{agent.short}", "/{agent.short}-{company.anchor.account}"}, ""},
		"a name that a vendor's answer has":   {[]string{who, `name: "{company.team}"`, kept, kept + "    team: {label: Team}\n", "  keeps:\n    auth", "  check: {get: \"https://tokens.cloud.example/me\", as: nobody, keeps: {team: team}}\n  keeps:\n    auth"}, "could be another agent"},
		"a name that an agent's form has":     {[]string{who, `name: "{agent.alias}"`, "agent:\n  keeps:", "agent:\n  settings: {alias: {kind: text, label: Alias}}\n  keeps:"}, "could be another agent"},
		"a name two agents may share":         {[]string{who, `name: "{agent.name}"`}, "could be another agent"},
		"a name that is a secret":             {[]string{who, `name: "{company.password}"`, "    anchor:\n", "    password: {kind: secret, label: Password}\n    anchor:\n"}, "a secret, where one may not stand"},
		"an authority that is a pasted text":  {[]string{by, `by: "{company.password}"`, "    anchor:\n", "    password: {kind: secret, label: Password}\n    anchor:\n"}, "which is no certificate authority: write make: authority"},
		"an authority that is another key":    {[]string{by, `by: "{company.key}"`}, "a key that only signs"},
		"an authority's public half":          {[]string{by, `by: "{company.authority.certificate}"`}, "which is no secret"},
		"an authority in a header":            {[]string{head, `headers: {X-Key: "{company.authority}"}`}, "{company.authority.certificate} is what may be shown"},
		"a key in a header":                   {[]string{head, `headers: {X-Key: "{company.key}"}`}, "it stands as the key of a jwt whose algorithm is ES256"},
		"a key of another algorithm":          {[]string{"algorithm: ES256", "algorithm: HS256"}, "it stands as the key of a jwt whose algorithm is ES256"},
		"a public half there is not":          {[]string{"{company.key.id}", "{company.key.name}"}, `names {company.key.name}, which nothing here fills`},
		"a certificate beside a key":          {[]string{"sigv4: {service: signin,", `sigv4: {service: signin, key_id: a, secret: "{agent.pass}",`}, "with a certificate or with a key, not both"},
		"neither":                             {[]string{`key_id: "{agent.broker.id}", `, ""}, "needs key_id and secret, or a certificate"},
		"a certificate for s3":                {[]string{"service: signin", "service: s3"}, "s3 takes the key that brings"},
		"a certificate that lives for a day":  {[]string{"lasts: 15m}}", "lasts: 24h}}"}, "lasts"},
		"a setting that is called short":      {[]string{"agent:\n  keeps:", "agent:\n  settings: {short: {kind: text, label: Short}}\n  keeps:"}, "is a name the engine fills itself"},
		"a header that the certificate is in": {[]string{head, `headers: {x-amz-x509: a}`}, "writes the X-Amz-X509 header twice"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, err := cloud(t, c.replace...)
			switch {
			case c.want == "" && err != nil:
				t.Errorf("was refused:\n%v", err)
			case c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want)):
				t.Errorf("says %v, want %q", err, c.want)
			}
		})
	}
}
