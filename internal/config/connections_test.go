package config_test

import (
	"encoding/json"
	"fmt"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/module"
	"github.com/crewlet/crewlet/internal/providers/llm/harness/harnessprofile"
)

// stripeDefinition is a module with a secret and something that is none in both
// halves of its form.
func stripeDefinition() *module.Definition {
	return &module.Definition{
		Name: "stripe", Version: "2.1.0", Title: "Stripe",
		Company: module.Party{Settings: []module.Setting{
			{Name: "account", Kind: module.SettingText, Label: "Account"},
			{Name: "secret_key", Kind: module.SettingSecret, Label: "Secret key"},
			{Name: "live", Kind: module.SettingToggle, Label: "Live mode"},
			{Name: "regions", Kind: module.SettingList, Label: "Regions", Optional: true},
			{Name: "owner", Kind: module.SettingAgent, Label: "Who hears of a dispute", Optional: true},
		}},
		Agent: &module.Agent{Party: module.Party{Settings: []module.Setting{
			{Name: "nickname", Kind: module.SettingText, Label: "Nickname"},
			{Name: "token", Kind: module.SettingSecret, Label: "Restricted key"},
			{Name: "deputy", Kind: module.SettingAgent, Label: "Who stands in"},
		}}},
	}
}

// connected is a company with Stripe installed, whose document says the rest,
// and with the definition read where read says so.
func connected(t *testing.T, rest string, read bool) *config.Company {
	t.Helper()
	c := withModules(t, stripe+rest)
	if read {
		if err := c.AttachModules(t.Context(), packages{stripeDigest: stripeDefinition()}); err != nil {
			t.Fatal(err)
		}
	}
	return c
}

const twoConnections = `integrations:
  check_interval_seconds: 900
  stripe:
    settings: {account: acme, secret_key: "${STRIPE_KEY}", live: true, regions: [eu, us], owner: ada}
  stripe_eu:
    module: stripe
    settings: {account: acme-eu, secret_key: literal-key}
roles:
  - name: Ada
    integrations:
      stripe: {enabled: true, settings: {nickname: ada-bot}}
  - name: Bob
    integrations:
      stripe_eu: {enabled: false}
`

// A CONNECTION STANDS BESIDE THE ENGINE'S OWN INTEGRATIONS in both encodings,
// and what one writes the other reads.
func TestAConnectionReadsTheSameInBothEncodings(t *testing.T) {
	t.Parallel()
	c := connected(t, twoConnections, true)
	if got := c.Connections(); !slices.Equal(got, []string{"stripe", "stripe_eu"}) {
		t.Fatalf("the company is connected to %q", got)
	}
	for _, name := range c.Connections() {
		if d, ok := c.Connected(name); !ok || d.Title != "Stripe" {
			t.Errorf("%s is of %+v (%v)", name, d, ok)
		}
	}
	if err := c.Validate(); err != nil {
		t.Errorf("the company is refused: %v", err)
	}
	encoded, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`"integrations":{"check_interval_seconds":900,"stripe":{"settings":{`,
		`"stripe_eu":{"module":"stripe","settings":{"account":"acme-eu"`,
		`"integrations":{"stripe":{"enabled":true,"settings":{"nickname":"ada-bot"}}}`,
	} {
		if !strings.Contains(string(encoded), want) {
			t.Errorf("the stored document has no %s:\n%s", want, encoded)
		}
	}
	stored, err := config.DecodeCompany(encoded)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(stored.Integrations.Connections, c.Integrations.Connections) {
		t.Errorf("the stored company is connected to\n%+v\nand the written one to\n%+v",
			stored.Integrations.Connections, c.Integrations.Connections)
	}
	if again, _ := json.Marshal(stored); string(again) != string(encoded) {
		t.Errorf("stored twice it is\n%s\nand not\n%s", again, encoded)
	}
}

// EVERY WRONG ANSWER IS NAMED AT ITS PLACE, and a name that is neither an
// integration of the engine's nor an installed module's. One that says where its
// value is kept is not wrong: the value is judged when it is read.
func TestAConnectionIsHeldToItsModulesForm(t *testing.T) {
	t.Parallel()
	c := connected(t, `integrations:
  github_typo: {}
  Stripe: {module: stripe}
  gone: {module: linear}
  stripe:
    settings: {account: 12, regions: [eu, 7], owner: carol, acount: x}
  stripe_eu:
    module: stripe
    settings: {account: "${STRIPE_EU}", owner: "${STRIPE_EU_OWNER}"}
roles:
  - name: Ada
    integrations:
      stripe: {enabled: true, settings: {token: sk_1, nick: x}}
  - name: Bob
    integrations:
      gone: {}
      nowhere: {enabled: true}
      off: {enabled: false, settings: {left: over}}
  - name: Carol
    kind: human
    integrations:
      stripe: {enabled: true}
`, true)
	got := moduleFaults(c.Validate())
	slices.Sort(got)
	want := []string{
		"integrations.Stripe",
		"integrations.github_typo",
		"integrations.gone.module",
		"integrations.stripe.settings.account",
		"integrations.stripe.settings.acount",
		"integrations.stripe.settings.owner",
		"integrations.stripe.settings.regions",
		"roles[0].integrations.stripe.settings.nick",
		"roles[0].integrations.stripe.settings.token",
		"roles[1].integrations.gone.enabled",
		"roles[1].integrations.nowhere.enabled",
		"roles[2].integrations.stripe",
	}
	if !slices.Equal(got, want) {
		t.Errorf("found\n %q\nwant\n %q\nin %v", got, want, c.Validate())
	}
	// AN OLDER PEER RUNS WHAT A NEWER ONE ADMITTED: none of it stops a node.
	if err := c.ValidateRunnable(); err != nil {
		t.Errorf("a stored company does not run: %v", err)
	}
}

// WHOM A MODULE'S CALL IS PUT TO FIRST ARE PEOPLE, each named once, in both encodings.
func TestAConnectionsApproversArePeople(t *testing.T) {
	t.Parallel()
	company := func(approvers string) *config.Company {
		return connected(t, `integrations:
  stripe: {approvers: [`+approvers+`], settings: {account: acme, secret_key: "${STRIPE_KEY}", live: true}}
roles:
  - {name: Ada}
  - {name: Carol, kind: human}
`, true)
	}
	wrong := company("carol, ada, nobody, carol")
	want := []string{"integrations.stripe.approvers[1]", "integrations.stripe.approvers[2]", "integrations.stripe.approvers[3]"}
	if got := moduleFaults(wrong.Validate()); !slices.Equal(got, want) {
		t.Errorf("found %q, want %q", got, want)
	}
	if err := wrong.ValidateRunnable(); err != nil {
		t.Errorf("a stored company does not run: %v", err)
	}
	c := company("carol")
	if err := c.Validate(); err != nil {
		t.Errorf("a person is refused: %v", err)
	}
	encoded, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	stored, err := config.DecodeCompany(encoded)
	if err != nil {
		t.Fatal(err)
	}
	if got := stored.Integrations.Connections["stripe"].Approvers; !slices.Equal(got, []string{"carol"}) {
		t.Errorf("stored, they are %q", got)
	}
}

// AN AGENT IS TURNED ON WHERE THERE IS SOMETHING FOR IT, a form of its own or a
// tool. One that is off may stand anywhere: an update that takes both away
// leaves it so.
func TestAnAgentIsOnWhereAModuleHasSomethingForIt(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		form, tool, on bool
		want           []string
	}{
		"a form":                 {form: true, on: true},
		"a tool":                 {tool: true, on: true},
		"nothing":                {on: true, want: []string{"roles[0].integrations.stripe"}},
		"nothing, and it is off": {},
	} {
		d := stripeDefinition()
		if !tc.form {
			d.Agent = nil
		}
		if tc.tool {
			d.Tools = []module.Tool{{Name: "refund"}}
		}
		c := withModules(t, stripe+fmt.Sprintf("integrations: {stripe: {}}\nroles: [{name: Ada, integrations: {stripe: {enabled: %t}}}]\n", tc.on))
		if err := c.AttachModules(t.Context(), packages{stripeDigest: d}); err != nil {
			t.Fatal(err)
		}
		if got := moduleFaults(c.Validate()); !slices.Equal(got, tc.want) {
			t.Errorf("with %s for it the agent is refused at %q, want %q", name, got, tc.want)
		}
	}
}

// AN INTEGRATION OF THE ENGINE'S OWN IS NEVER A CONNECTION, however its name is
// written: none is read as one, and none is written in its place.
func TestAnIntegrationOfTheEnginesOwnIsNoConnection(t *testing.T) {
	t.Parallel()
	var c config.Integrations
	if err := json.Unmarshal([]byte(`{"Ssh": {}, "stripe": {}}`), &c); err != nil {
		t.Fatal(err)
	}
	if len(c.Connections) != 1 || c.SSH == nil {
		t.Errorf("it reads as %+v", c)
	}
	c.Connections["ssh"] = config.Connection{}
	if out, err := json.Marshal(c); err == nil || !strings.Contains(err.Error(), "ssh") {
		t.Errorf("a connection is written over SSH: %s (%v)", out, err)
	}
}

// A NAME CREWLET DOESN'T HAVE IS TAKEN FOR A MODULE'S, so what is wrong with a
// misspelt one is its name, and the key beneath it is only where that shows.
func TestAMisspeltIntegrationIsToldByItsName(t *testing.T) {
	t.Parallel()
	for _, doc := range []string{
		"name: Acme\nintegrations:\n  gihub: {token: x}\n",
		"name: Acme\nroles:\n  - name: Ada\n    integrations: {githubb: {level: viewer}}\n",
		"name: Acme\nroles:\n  - name: Ada\n    integrations: {githubb: {enabled: true, level: viewer}}\n",
		"name: Acme\nroles:\n  - name: Ada\n    integrations: {githubb: {scope: [x]}}\n",
	} {
		_, err := config.ParseCompany([]byte(doc))
		if err == nil || !strings.Contains(err.Error(), "the spelling of the integration's name") {
			t.Errorf("%q says %v", doc, err)
		}
	}
}

// AN ANSWER THAT IS ONLY MISSING LEAVES THE SETUP UNFINISHED, as it does for
// the engine's own integrations, and the document says which.
func TestAMissingAnswerIsToldAndNotRefused(t *testing.T) {
	t.Parallel()
	c := connected(t, `integrations:
  stripe: {settings: {account: acme}}
roles:
  - {name: Ada, integrations: {stripe: {enabled: true, settings: {deputy: bob}}}}
  - {name: Bob, integrations: {stripe: {enabled: false}}}
`, true)
	if err := c.Validate(); err != nil {
		t.Errorf("an unfinished connection is refused: %v", err)
	}
	var told []string
	for _, w := range c.AdvisoryWarnings() {
		if strings.Contains(w.Path, "stripe") {
			told = append(told, w.Path+" ("+w.Item+"): "+w.Message)
		}
	}
	if len(told) != 2 || !strings.HasPrefix(told[0], "integrations.stripe.settings.secret_key (Secret key): ") ||
		!strings.HasPrefix(told[1], "roles[0].integrations.stripe.settings.nickname (Nickname): ") {
		t.Errorf("what is missing is told as %q", told)
	}
}

// AN UPDATE SAYS WHAT IT DOES TO THE ANSWERS THERE ARE: which the new version
// doesn't take, at the company's half and at every agent's, and which it is the
// first to need. What was missing before it is no news of the update.
func TestAnUpdateSaysWhatBecomesOfTheAnswers(t *testing.T) {
	t.Parallel()
	next := stripeDefinition()
	next.Company.Settings[0].Kind, next.Company.Settings[0].Options = module.SettingChoice, []module.Option{{Value: "acme"}}
	next.Company.Settings = append(next.Company.Settings[:2], module.Setting{Name: "plan", Kind: module.SettingText, Label: "Plan"})
	next.Agent.Settings = []module.Setting{{Name: "team", Kind: module.SettingText, Label: "Team"}, {Name: "key", Kind: module.SettingSecret, Label: "Key"}}
	for _, read := range []bool{true, false} {
		c := connected(t, twoConnections, read)
		listed := func(all []config.Answer) (out []string) {
			for _, a := range all {
				out = append(out, a.Path.String()+" "+a.Connection+" "+a.Agent+" "+a.Label)
			}
			return out
		}
		stale, needed := c.Refit("stripe", next)
		// The old names of the settings, where the old form can still be read.
		label := map[bool]func(name, said string) string{true: func(_, said string) string { return said },
			false: func(name, _ string) string { return name }}[read]
		if got, want := listed(stale), []string{
			"integrations.stripe.settings.live stripe  " + label("live", "Live mode"),
			"integrations.stripe.settings.owner stripe  " + label("owner", "Who hears of a dispute"),
			"integrations.stripe.settings.regions stripe  " + label("regions", "Regions"),
			"integrations.stripe_eu.settings.account stripe_eu  Account",
			"roles[0].integrations.stripe.settings.nickname stripe ada " + label("nickname", "Nickname"),
		}; !slices.Equal(got, want) {
			t.Errorf("read %v: these answers go:\n %q\nwant\n %q", read, got, want)
		}
		if got, want := listed(needed), []string{
			"integrations.stripe.settings.plan stripe  Plan",
			"integrations.stripe_eu.settings.plan stripe_eu  Plan",
			"roles[0].integrations.stripe.settings.team stripe ada Team",
		}; !slices.Equal(got, want) {
			t.Errorf("read %v: it needs:\n %q\nwant\n %q", read, got, want)
		}
		if stale, needed = c.Refit("linear", next); len(stale)+len(needed) > 0 {
			t.Errorf("another module's update changes %q and %q", stale, needed)
		}
	}
	unfinished := connected(t, "integrations: {stripe: {settings: {account: acme}}}\n", true)
	if _, needed := unfinished.Refit("stripe", stripeDefinition()); len(needed) > 0 {
		t.Errorf("a version that asks the same is said to need %+v", needed)
	}
}

// spendingStripe is the module with a tool that spends, on an account the company limits.
func spendingStripe() *module.Definition {
	d := stripeDefinition()
	d.Spend = &module.Spend{Account: module.SpendAccount{Label: "Ad account",
		Shape: &module.Shape{Pattern: regexp.MustCompile(`^(?:act_[0-9]{1,20})$`), Says: "act_ and a number"}}}
	return d
}

// WHAT A CONNECTION'S AGENTS MAY SPEND IS CAPPED PER ACCOUNT, as an integration of the engine's
// own is, and the guard reads the caps by the connection's name.
func TestAConnectionsSpendingIsCappedPerAccount(t *testing.T) {
	t.Parallel()
	const written = `integrations:
  stripe:
    settings: {account: acme}
    spend:
      accounts:
        - {account: act_12, currency: EUR, per_change: "50.00", daily: "200.00"}
        - {account: " act_13 ", currency: EUR, daily: "200.00"}
  stripe_eu: {module: stripe}
`
	c := withModules(t, stripe+written)
	if err := c.AttachModules(t.Context(), packages{stripeDigest: spendingStripe()}); err != nil {
		t.Fatal(err)
	}
	if err := c.Validate(); err != nil {
		t.Errorf("the company is refused: %v", err)
	}
	encoded, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	stored, err := config.DecodeCompany(encoded)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []*config.Company{c, stored} {
		caps, named := c.Integrations.GrowthCaps("stripe", "act_12")
		if !named || caps.Currency != "EUR" || caps.PerChangeMicros == nil || *caps.PerChangeMicros != 50_000_000 || caps.DailyMicros == nil ||
			*caps.DailyMicros != 200_000_000 {
			t.Errorf("act_12 has the caps %+v", caps)
		}
		if caps, named = c.Integrations.GrowthCaps("stripe", "act_13"); !named || caps.PerChangeMicros != nil || caps.DailyMicros == nil {
			t.Errorf("act_13 has the caps %+v", caps)
		}
		for connection, account := range map[string]string{"stripe": "act_14", "stripe_eu": "act_12", "nowhere": "act_12"} {
			if caps, named = c.Integrations.GrowthCaps(connection, account); named || caps.PerChangeMicros != nil || caps.DailyMicros != nil {
				t.Errorf("%s has the caps %+v for %s, which nobody set", connection, caps, account)
			}
		}
	}
	if _, named := (*config.Integrations)(nil).GrowthCaps("stripe", "act_12"); named {
		t.Error("a company without integrations has caps")
	}
}

// ONLY WHAT CAN BE HELD TO THEM IS CAPPED: an account as the module has one, amounts that are
// some, and nothing at a module that spends nothing.
func TestAConnectionsCapsAreHeldToItsModule(t *testing.T) {
	t.Parallel()
	const written = `integrations:
  stripe:
    settings: {account: acme}
    spend:
      accounts:
        - {account: "12", currency: EUR, per_change: "50.00", daily: "200.00"}
        - {account: act_12, currency: euro, per_change: "5e1", daily: "200.00"}
        - {account: act_12}
        - {currency: EUR}
        - {account: act_14, currency: EUR, per_change: "300", daily: "200"}
`
	at := "integrations.stripe.spend"
	amounts := []string{at + ".accounts[1].currency", at + ".accounts[1].per_change", at + ".accounts[2].account", at + ".accounts[3].account",
		at + ".accounts[4].per_change"}
	for name, c := range map[string]struct {
		of   *module.Definition
		want []string
		says string
	}{
		"one that spends":  {spendingStripe(), append([]string{at + ".accounts[0].account"}, amounts...), `"12" is no Ad account: act_ and a number`},
		"one that doesn't": {stripeDefinition(), append([]string{at}, amounts...), "Stripe has no tool that spends, so leave spend out"},
		"one nobody read":  {nil, append([]string{"modules.stripe"}, amounts...), "one change could never pass"},
	} {
		company := withModules(t, stripe+written)
		if c.of != nil {
			if err := company.AttachModules(t.Context(), packages{stripeDigest: c.of}); err != nil {
				t.Fatal(err)
			}
		}
		err := company.Validate()
		got := moduleFaults(err)
		slices.Sort(got)
		if slices.Sort(c.want); !slices.Equal(got, c.want) || !strings.Contains(fmt.Sprint(err), c.says) {
			t.Errorf("%s: it is refused at\n %q\nwant\n %q\n%v", name, got, c.want, err)
		}
	}
}

// CAPS NOBODY IS HELD TO ANY MORE GO WITH THE UPDATE that has no tool that spends, and stay
// with every other.
func TestAnUpdateThatSpendsNothingTakesTheCapsOut(t *testing.T) {
	t.Parallel()
	const written = `integrations:
  stripe: {settings: {account: acme}, spend: {accounts: [{account: act_12}]}}
  stripe_eu: {module: stripe, settings: {account: acme-eu}}
roles:
  - name: Ada
    integrations: {stripe: {enabled: true}}
`
	c := withModules(t, stripe+written)
	if err := c.AttachModules(t.Context(), packages{stripeDigest: spendingStripe()}); err != nil {
		t.Fatal(err)
	}
	stale, _ := c.Refit("stripe", stripeDefinition())
	if len(stale) != 1 || stale[0].Path.String() != "integrations.stripe.spend" {
		t.Fatalf("these answers go: %+v", stale)
	}
	if got := stale[0]; got.Connection != "stripe" || got.Label != "Spending caps" || got.Agent != "" || got.Setting != "" {
		t.Errorf("the caps go as %+v", got)
	}
	if stale, _ = c.Refit("stripe", spendingStripe()); len(stale) != 0 {
		t.Errorf("one that spends takes %+v out", stale)
	}
}

// A MODULE'S SECRET IS MASKED, AND NOTHING ELSE OF ITS FORM, by its own
// definition; with that unread nobody can say which answer is a key, so every
// one is.
func TestAModulesSecretIsMasked(t *testing.T) {
	t.Parallel()
	for _, read := range []bool{true, false} {
		c := connected(t, twoConnections, read)
		masked := c.Redact()
		first, second := masked.Integrations.Connections["stripe"].Settings, masked.Integrations.Connections["stripe_eu"].Settings
		if second["secret_key"] != config.Redacted {
			t.Errorf("read %v: a key written out reads %v", read, second["secret_key"])
		}
		// A reference says where a value is kept, and is none itself.
		if first["secret_key"] != "${STRIPE_KEY}" {
			t.Errorf("read %v: a reference reads %v", read, first["secret_key"])
		}
		account, regions := any("acme"), any([]any{"eu", "us"})
		if !read {
			account, regions = config.Redacted, []any{config.Redacted, config.Redacted}
		}
		if first["account"] != account || !reflect.DeepEqual(first["regions"], regions) || first["live"] != true {
			t.Errorf("read %v: the rest reads %v", read, first)
		}
		if part := masked.Roles[0].Integrations.Connections["stripe"]; part.Settings["nickname"] != "ada-bot" {
			t.Errorf("read %v: the agent's part reads %+v", read, part)
		}

		// What was masked comes back, and the company never changed.
		first["regions"].([]any)[0] = "asia"
		if c.Integrations.Connections["stripe"].Settings["regions"].([]any)[0] != "eu" {
			t.Error("the masked copy shares its lists with the company")
		}
		if read {
			first["regions"].([]any)[0] = "eu"
		} else {
			first["regions"].([]any)[0] = config.Redacted
		}
		if at := masked.UnresolvedMasks(); len(at) == 0 {
			t.Errorf("read %v: no mask is found in the masked company", read)
		}
		masked.RestoreRedacted(c)
		if !reflect.DeepEqual(masked.Integrations.Connections, c.Integrations.Connections) {
			t.Errorf("read %v: it comes back as\n%+v\nand was\n%+v", read, masked.Integrations.Connections, c.Integrations.Connections)
		}
	}
}

// WHOEVER MAY TURN AN INTEGRATION ON FOR AN AGENT may turn a module on, and
// nobody else: a change of an answer gives it more, for all the engine knows.
func TestAModuleTurnedOnForAnAgentIsARaise(t *testing.T) {
	t.Parallel()
	part := func(on bool, settings map[string]any) *config.Role {
		return &config.Role{Integrations: config.RoleIntegrations{
			Connections: map[string]config.RoleConnection{"stripe": {Enabled: &on, Settings: settings}}}}
	}
	ada, eve := map[string]any{"nickname": "ada"}, map[string]any{"nickname": "eve"}
	for name, c := range map[string]struct {
		was, is *config.Role
		raises  bool
	}{
		"turned on":                      {nil, part(true, nil), true},
		"turned on, off before":          {part(false, ada), part(true, ada), true},
		"as it was":                      {part(true, ada), part(true, ada), false},
		"an answer changed":              {part(true, ada), part(true, eve), true},
		"an answer taken out":            {part(true, ada), part(true, nil), true},
		"turned off":                     {part(true, ada), part(false, ada), false},
		"turned off and an answer added": {part(true, nil), part(false, ada), true},
		"off and emptied":                {part(false, ada), part(false, nil), false},
		"taken out":                      {part(true, ada), &config.Role{}, false},
	} {
		if got := config.RaisesSeatAccess(&config.Company{}, c.was, c.is, "stripe"); got != c.raises {
			t.Errorf("%s: it is a raise: %v, want %v", name, got, c.raises)
		}
	}
}

// levelled is Stripe with levels for an agent, and Ada at the one level says,
// which is none where it is empty.
func levelled(t *testing.T, level string, on, read bool) *config.Company {
	t.Helper()
	c := withModules(t, stripe+fmt.Sprintf(`integrations: {stripe: {}}
roles: [{name: Ada, integrations: {stripe: {enabled: %t, level: %q}}}]
`, on, level))
	if read {
		d := stripeDefinition()
		d.Agent.Access = &module.Access{Levels: []module.Level{
			{Value: "read", Label: "Read"}, {Value: "refund", Label: "Refund"}, {Value: "admin", Label: "Admin", Administers: true}}}
		if err := c.AttachModules(t.Context(), packages{stripeDigest: d}); err != nil {
			t.Fatal(err)
		}
	}
	return c
}

// A LATER LEVEL IS MORE and an earlier one less, by the order the module has them
// in. One that nobody can place is more, whichever way it goes.
func TestALaterLevelOfAModuleIsARaise(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		was, is    string
		on, unread bool
		raises     bool
	}{
		{was: "read", is: "refund", on: true, raises: true},
		{was: "", is: "refund", on: true, raises: true},
		{was: "refund", is: "admin", on: true, raises: true},
		{was: "admin", is: "refund", on: true},
		{was: "admin", is: "", on: true},
		{was: "", is: "read", on: true},
		{was: "refund", is: "refund", on: true},
		{was: "read", is: "owner", on: true, raises: true},
		{was: "owner", is: "read", on: true, raises: true},
		{was: "read", is: "admin", on: false, raises: true},
		{was: "admin", is: "read", on: false},
		{was: "admin", is: "read", on: true, unread: true, raises: true},
	} {
		was, is := levelled(t, c.was, c.on, !c.unread), levelled(t, c.is, c.on, !c.unread)
		raised := config.DiffOrg(was, is).Raised
		if (len(raised) > 0) != c.raises {
			t.Errorf("from %q to %q (on: %v, read: %v) raises %+v", c.was, c.is, c.on, !c.unread, raised)
		}
		for _, r := range raised {
			if r.Kind != config.RaiseLevel || r.Field() != "integrations.stripe.level" {
				t.Errorf("from %q to %q raises %+v", c.was, c.is, r)
			}
		}
	}
}

// AN AGENT HAS A LEVEL ITS MODULE HAS, and one of a module without any has none.
func TestAnAgentsLevelIsOneOfItsModules(t *testing.T) {
	t.Parallel()
	for level, want := range map[string]string{
		"": "", "read": "", "admin": "", "owner": `"owner" is no level of Stripe: write "read", "refund" or "admin"`,
	} {
		err := levelled(t, level, true, true).ValidateAdmission()
		if want == "" && err != nil || want != "" && (err == nil || !strings.Contains(err.Error(), want)) {
			t.Errorf("at %q it is refused with %v, want %q", level, err, want)
		}
	}
	none := connected(t, `integrations: {stripe: {settings: {account: a, secret_key: "${K}", live: true}}}
roles: [{name: Ada, integrations: {stripe: {enabled: true, level: read}}}]
`, true)
	if err := none.ValidateAdmission(); err == nil || !strings.Contains(err.Error(), "Stripe has no levels") {
		t.Errorf("at a module without levels it is refused with %v", err)
	}
}

// sharing is Stripe whose program makes each agent an account, or lets it work as the company
// as use says, and Ada there with this identity.
func sharing(t *testing.T, use module.CompanyUse, read bool, identity string) *config.Company {
	t.Helper()
	c := withModules(t, stripe+fmt.Sprintf(`integrations: {stripe: {settings: {account: a, secret_key: "${K}", live: true}}}
roles: [{name: Ada, integrations: {stripe: {enabled: true, identity: %q}}}]
`, identity))
	if read {
		d := stripeDefinition()
		d.Agent.Access = &module.Access{By: module.ByProgram, Company: use}
		if err := c.AttachModules(t.Context(), packages{stripeDigest: d}); err != nil {
			t.Fatal(err)
		}
	}
	return c
}

// WHO AN AGENT WORKS AS IS SAID ONLY WHERE A COMPANY CHOOSES IT, and in one of two words.
func TestAnAgentsIdentityIsItsModulesToOffer(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		use      module.CompanyUse
		identity string
		want     string
	}{
		"unsaid":          {module.CompanyAllowed, "", ""},
		"its own":         {module.CompanyDefault, "own", ""},
		"the company's":   {module.CompanyAllowed, "company", ""},
		"neither":         {module.CompanyAllowed, "mine", `"mine" is not an identity`},
		"no choice there": {"", "company", "has an account of its own at Stripe"},
	} {
		err := sharing(t, c.use, true, c.identity).ValidateAdmission()
		if c.want == "" && err != nil || c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want)) {
			t.Errorf("%s: it is refused with %v, want %q", name, err, c.want)
		}
	}
}

// ANOTHER IDENTITY IS ANOTHER'S REACH, whichever way it goes: the same one in words is none.
func TestAnotherIdentityIsARaise(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		use     module.CompanyUse
		read    bool
		was, is string
		raises  bool
	}{
		"to the company's":              {module.CompanyAllowed, true, "own", "company", true},
		"to its own":                    {module.CompanyAllowed, true, "company", "own", true},
		"unsaid, and what that is":      {module.CompanyDefault, true, "", "company", false},
		"unsaid, and what that is not":  {module.CompanyDefault, true, "", "own", true},
		"of a module nobody could read": {module.CompanyDefault, false, "", "company", true},
	} {
		was, is := sharing(t, c.use, c.read, c.was), sharing(t, c.use, c.read, c.is)
		if got := config.RaisesSeatAccess(is, &was.Roles[0], &is.Roles[0], "stripe"); got != c.raises {
			t.Errorf("%s: it is a raise: %v, want %v", name, got, c.raises)
		}
	}
}

// reaching is Stripe with a scope and permissions beside a level, and Ada there as
// part says.
func reaching(t *testing.T, scope *module.Scope, read bool, part string) *config.Company {
	t.Helper()
	c := withModules(t, stripe+`integrations: {stripe: {settings: {account: a, secret_key: "${K}", live: true}}}
roles: [{name: Ada, integrations: {stripe: {enabled: true, `+part+`}}}]
`)
	if read {
		d := stripeDefinition()
		d.Agent.Access = &module.Access{Listed: true, Scope: scope, Grants: &module.Grants{Whole: "every account", Account: "all of it"}}
		if err := c.AttachModules(t.Context(), packages{stripeDigest: d}); err != nil {
			t.Fatal(err)
		}
	}
	return c
}

// A WIDER SCOPE IS MORE, by what the module says one without an entry reaches, and so is
// a permission the agent did not have. Where a program lists the levels nobody here can
// order them, so another one is more.
func TestAWiderScopeOfAModuleIsARaise(t *testing.T) {
	t.Parallel()
	open, closed := &module.Scope{Label: "Accounts", One: "account", Empty: "every account"}, &module.Scope{Label: "Accounts", One: "account", Required: true}
	grant := `grants: [{id: gabcdefghij, permission: refunds, reason: r}]`
	for _, c := range []struct {
		scope   *module.Scope
		was, is string
		unread  bool
		raises  config.OrgRaiseKind
	}{
		{scope: open, was: "scope: [eu]", is: "scope: [eu, us]", raises: config.RaiseScope},
		{scope: open, was: "scope: [eu, us]", is: "scope: [us]"},
		{scope: open, was: "scope: [eu]", is: "scope: [us]", raises: config.RaiseScope},
		{scope: open, was: "scope: [eu]", is: "scope: []", raises: config.RaiseScope},
		{scope: open, was: "scope: []", is: "scope: [eu]"},
		{scope: closed, was: "scope: [eu]", is: "scope: []"},
		{scope: closed, was: "scope: []", is: "scope: [eu]", raises: config.RaiseScope},
		{unread: true, was: "scope: [eu, us]", is: "scope: [us]", raises: config.RaiseScope},
		{unread: true, was: "scope: [eu]", is: "scope: [eu]"},
		{scope: open, was: "scope: []", is: grant, raises: config.RaiseGrant},
		{scope: open, was: grant, is: "scope: []"},
		{scope: open, was: "level: one", is: "level: two", raises: config.RaiseLevel},
	} {
		raised := config.DiffOrg(reaching(t, c.scope, !c.unread, c.was), reaching(t, c.scope, !c.unread, c.is)).Raised
		if (len(raised) > 0) != (c.raises != "") || len(raised) > 0 && raised[0].Kind != c.raises {
			t.Errorf("from %s to %s (read: %v) raises %+v, want %q", c.was, c.is, !c.unread, raised, c.raises)
		}
	}
}

// WHOEVER CHOSE IT ON THE AGENTS TAB WROTE NO DOCUMENT, so what is wrong with an agent's
// access is told them by the app's name, the thing itself and what it has to be, with no path.
//
// Mutation: report any of them with [problems.add].
func TestAPersonReadsWhatIsWrongWithAnAgentsAccess(t *testing.T) {
	t.Parallel()
	open := &module.Scope{Label: "Accounts", One: "account", Empty: "every account",
		Shape: &module.Shape{Pattern: regexp.MustCompile("^[a-z]+$"), Says: "small letters"}}
	many := make([]string, 501)
	for i := range many {
		many[i] = "a" + strings.Repeat("a", i%200) + strings.Repeat("b", i/200)
	}
	for part, want := range map[string]string{
		"scope: [EU]":  `"EU" is no account at Stripe: it has to be small letters.`,
		`scope: [" "]`: "Each entry chosen at Stripe names one account, in at most 256 characters.",
		"scope: [" + strings.Join(many, ", ") + "]": "501 are chosen for one agent at Stripe, and the most is 500. Take some out.",
	} {
		problems := config.Problems(reaching(t, open, true, part).ValidateAdmission())
		if len(problems) != 1 || problems[0].Said != want {
			t.Errorf("a person reads %+v, want %q", problems, want)
		}
	}
	problems := config.Problems(permitted(t, true, "contents: read, workflows: write").ValidateAdmission())
	if want := "Workflows needs Contents at Read and write: a changed workflow is a push."; len(problems) != 1 || problems[0].Said != want {
		t.Errorf("a person reads %+v, want %q", problems, want)
	}
}

// AN AGENT IS NARROWED TO WHAT ITS MODULE HAS, each once and as the file says they look.
func TestAnAgentsScopeAndGrantsAreItsModules(t *testing.T) {
	t.Parallel()
	open := &module.Scope{Label: "Accounts", One: "account", Empty: "every account",
		Shape: &module.Shape{Pattern: regexp.MustCompile("^[a-z]+$"), Says: "small letters"}}
	for part, want := range map[string]string{
		"scope: [eu, us]": "",
		"level: anything": "",
		"scope: [eu, eu]": `"eu" is here twice`,
		"scope: [EU]":     `"EU" is no account: small letters`,
		`scope: [" "]`:    "must name one account, in at most 256 characters",
		"grants: [{id: gabcdefghij, permission: refunds, granted_by: Boss, granted_at: 2026-12-01T00:00:00Z, reason: asked}]": "",
	} {
		err := reaching(t, open, true, part).ValidateAdmission()
		if want == "" && err != nil || want != "" && (err == nil || !strings.Contains(err.Error(), want)) {
			t.Errorf("%s is refused with %v, want %q", part, err, want)
		}
	}
	if err := reaching(t, &module.Scope{Label: "Accounts", One: "account", Required: true}, true, "level: a").ValidateAdmission(); err == nil ||
		!strings.Contains(err.Error(), "integrations.stripe.scope") {
		t.Errorf("an agent on without the scope it needs is refused with %v", err)
	}
	for part, want := range map[string]string{
		"scope: [eu]": "Stripe has no scope", "grants: [{id: gabcdefghij, permission: refunds, reason: r}]": "Stripe gives an agent nothing beside its level",
	} {
		none := connected(t, `integrations: {stripe: {settings: {account: a, secret_key: "${K}", live: true}}}
roles: [{name: Ada, integrations: {stripe: {enabled: true, `+part+`}}}]
`, true)
		if err := none.ValidateAdmission(); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("at a module without it %s is refused with %v", part, err)
		}
	}
}

// WHAT THE ENGINE KEEPS FOR A CONNECTION IS READ, though the document names none
// of it: an index of the names written alone calls such a secret unused, and
// whoever clears it out signs the agent out.
func TestAConnectionsKeptValuesAreRead(t *testing.T) {
	t.Parallel()
	d := stripeDefinition()
	d.Company.Keeps = []module.Keep{
		{Name: "signing_secret", Secret: true, Make: module.MakeWhsec}, {Name: "access", Secret: true, Issued: &module.Issued{}},
	}
	c := withModules(t, stripe+twoConnections)
	if err := c.AttachModules(t.Context(), packages{stripeDigest: d}); err != nil {
		t.Fatal(err)
	}
	kept := func(r config.Reference) bool {
		return strings.HasPrefix(r.Name, "MODULE_") || strings.HasPrefix(r.Name, "CONNECTION_")
	}
	read := func() []string {
		var out []string
		for _, r := range c.VariablesRead() {
			if kept(r) {
				out = append(out, r.Path+" "+r.Name)
			}
		}
		return out
	}
	want := []string{
		"integrations.stripe MODULE_STRIPE__SIGNING_SECRET",
		"integrations.stripe_eu CONNECTION_STRIPE_EU__STRIPE__SIGNING_SECRET",
		"roles[0].integrations.stripe MODULE_STRIPE__TOKEN__ADA",
		"roles[1].integrations.stripe_eu CONNECTION_STRIPE_EU__STRIPE__TOKEN__BOB",
	}
	if got := read(); !slices.Equal(got, want) {
		t.Errorf("the company reads\n%q\nwant\n%q", got, want)
	}
	// Unread, a definition names nothing, and the names the document itself
	// writes are there as ever.
	unread := connected(t, twoConnections, false)
	names := unread.VariablesRead()
	if !slices.ContainsFunc(names, func(r config.Reference) bool { return r.Name == "STRIPE_KEY" }) ||
		slices.ContainsFunc(names, kept) {
		t.Errorf("with the module unread the company reads %+v", names)
	}
}

// A DISCONNECT TURNS ITS AGENTS OFF, as for the engine's own integrations, and
// keeps what each answered.
func TestADisconnectedModuleIsOffForEveryAgent(t *testing.T) {
	t.Parallel()
	before, after := connected(t, twoConnections, true), connected(t, twoConnections, true)
	delete(after.Integrations.Connections, "stripe")
	if off := after.TurnOffDisconnected(before); !slices.Equal(off, []string{"ada"}) {
		t.Errorf("turned off %q", off)
	}
	part := after.Roles[0].Integrations.Connections["stripe"]
	if after.Roles[0].SeatAccessEnabled("stripe") || part.Settings["nickname"] != "ada-bot" {
		t.Errorf("the agent's part is %+v", part)
	}
	if err := after.Validate(); err != nil {
		t.Errorf("the company is refused after a disconnect: %v", err)
	}
}

// A LIMIT HOLDS A CONNECTION'S TOOLS BACK as it does a server's: lifting one for
// an agent that is on there is an administrator's to do, and a disconnect takes
// each with it, or the company would be refused for it.
func TestALimitOnAConnectionHoldsAndGoesWithIt(t *testing.T) {
	t.Parallel()
	const limited = twoConnections + `units:
  - {name: Money, id: money, mcp_limits: {stripe: {tools: {refund: approve}}, stripe_eu: {enabled: false}},
     roles: [{name: Cleo, integrations: {stripe: {enabled: true}}, mcp_limits: {stripe: {tools: {charge: blocked}}}},
             {name: Dana, integrations: {stripe: {enabled: false}}, mcp_limits: {stripe: {tools: {charge: blocked}}}}]}
`
	before, lifted, after := connected(t, limited, true), connected(t, limited, true), connected(t, limited, true)
	if err := before.Validate(); err != nil {
		t.Fatalf("a limit on a connection is refused: %v", err)
	}
	for _, r := range lifted.Units[0].Roles {
		delete(r.MCPLimits, "stripe")
	}
	delete(lifted.Units[0].MCPLimits, "stripe")
	var widened []string
	for _, w := range config.DiffOrg(before, lifted).Widened {
		widened = append(widened, w.Seat+" "+w.Field())
	}
	if want := []string{"cleo mcp_limits.stripe.tools.charge", "cleo mcp_limits.stripe.tools.refund"}; !slices.Equal(widened, want) {
		t.Errorf("lifted for everybody, the change widens %q, want %q", widened, want)
	}

	delete(after.Integrations.Connections, "stripe")
	after.TurnOffDisconnected(before)
	seats, units := after.DropDisconnectedLimits(before)
	if !slices.Equal(seats, []string{"cleo", "dana"}) || !slices.Equal(units, []string{"money"}) {
		t.Errorf("the disconnect took limits from the seats %q and the units %q", seats, units)
	}
	if left := after.Units[0].MCPLimits; len(left) != 1 || !left["stripe_eu"].Enabled.IsSet() {
		t.Errorf("the other connection's limit is %+v", left)
	}
	if err := after.Validate(); err != nil {
		t.Errorf("the company is refused after a disconnect: %v", err)
	}
}

// A LATER BUILD'S OWN INTEGRATION never stops an older node that shares the
// company, and a write there keeps it: what is no connection is carried like
// any other key.
func TestALaterIntegrationIsRunWithoutAndKept(t *testing.T) {
	t.Parallel()
	const stored = `{"name": "Acme", "integrations": {"check_interval_seconds": 900, "later": {"settings": ["a"], "on": 1},
		"flag": true, "stripe": {"settings": {"account": "acme"}, "future": 1}, "gone": {"settings": {"a": "b"}}}}`
	c, err := config.DecodeCompany([]byte(stored))
	if err != nil {
		t.Fatalf("an older node can't read the company: %v", err)
	}
	if got := c.Connections(); !slices.Equal(got, []string{"gone", "stripe"}) {
		t.Errorf("it reads %q as connections", got)
	}
	delete(c.Integrations.Connections, "gone")
	written, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	into := tree(t, string(written))
	config.CarryUnknown(tree(t, stored), into)
	want := map[string]any{"check_interval_seconds": 900.0, "later": map[string]any{"settings": []any{"a"}, "on": 1.0},
		"flag": true, "stripe": map[string]any{"settings": map[string]any{"account": "acme"}, "future": 1.0}}
	raw, _ := json.Marshal(into["integrations"])
	var got map[string]any
	if err := json.Unmarshal(raw, &got); err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("a write there leaves\n%v\nwant\n%v (%v)", got, want, err)
	}
}

// A KEY'S NAME IS FOUND WHERE IT IS WRITTEN, so what signs a module's requests
// is listed beside every other credential and counted as the company's.
func TestAModulesReferencesAreFound(t *testing.T) {
	t.Parallel()
	c := connected(t, twoConnections, true)
	if at := config.References(c); !slices.Contains(at, config.Reference{
		Path: "integrations.stripe.settings.secret_key", Name: "STRIPE_KEY"}) {
		t.Errorf("the key is not found where it stands: %+v", at)
	}
	counted, err := c.References()
	if err != nil || counted.Integrations["STRIPE_KEY"] != 1 {
		t.Errorf("the company's integrations name %v (%v)", counted.Integrations, err)
	}
}

// AN AGENT CALLS A CONNECTION'S TOOLS BY ITS NAME AND THEIRS, which every harness
// has to take and which has to be nobody else's.
func TestAConnectionsNameHasToSuitItsTools(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("r", 42) // with stripe_ the most any harness takes
	const linearDigest = "sha256:" + "cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc"
	c := withModules(t, stripe+"  linear: {source: ghcr.io/acme/crewlet-linear, version: 2.1.0, digest: "+linearDigest+"}\n"+
		"integrations: {stripe: {}}\n"+
		"mcp_servers: [{name: ledger, url: \"https://ledger.example.com/mcp\"}]\n")
	if err := c.AttachModules(t.Context(), packages{
		stripeDigest: {Name: "stripe", Version: "2.1.0", Title: "Stripe", Tools: []module.Tool{{Name: "report"}, {Name: "eu_refund"}, {Name: long}}},
		linearDigest: {Name: "linear", Version: "2.1.0", Title: "Linear", Tools: []module.Tool{{Name: "refund"}}},
	}); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, installed, says string }{
		{"linear", "linear", ""},
		{"stripe_us", "linear", ""},
		{"stripe_eu", "linear", "stripe_eu and stripe would both give an agent a tool called stripe_eu_refund"},
		{"ledger", "linear", "ledger is an MCP server too"},
		{"crewlet", "linear", "a name the engine gives tools of its own"},
		{"container", "linear", "a name the engine gives tools of its own"},
		{"browser", "linear", "a name the engine gives tools of its own"},
		{"stripey", "stripe", "Take a name of at most 6 characters"},
	} {
		var says string
		for _, p := range config.Problems(c.CanConnect(tc.name, config.Connection{Module: tc.installed})) {
			says += p.Path + ": " + p.Message
		}
		if !strings.Contains(says, tc.says) || (says == "") != (tc.says == "") {
			t.Errorf("connecting %s as %s says %q, want %q", tc.installed, tc.name, says, tc.says)
		}
	}
	if err := c.ValidateAdmission(); err != nil {
		t.Errorf("the connection whose longest tool just fits is refused: %v", err)
	}
	// THE BOUND IS THE HARNESSES': under either server a harness may list the
	// tool on, the longest connection's name fits, and one longer does not.
	fits := func(connection, tool string) bool {
		called := module.ToolName(connection, tool)
		return harnessprofile.BridgeToolName(called) &&
			len("mcp__"+connection+"__"+called) < harnessprofile.ModelToolNameMax
	}
	for _, tool := range []string{"a", "find", "refund_a_charge", strings.Repeat("t", 40), long, strings.Repeat("t", 45)} {
		if most := module.MaxConnectionName(tool); !fits(strings.Repeat("c", most), tool) || fits(strings.Repeat("c", most+1), tool) {
			t.Errorf("beside a tool of %d characters a connection's name may have %d, which is not the most a harness takes", len(tool), most)
		}
	}
}

// A PERSON CHOOSES A CONNECTION'S NAME, and is told what is wrong with it before
// they fill in a form that no save would take.
func TestAConnectionsNameIsJudgedBeforeItsForm(t *testing.T) {
	t.Parallel()
	c := connected(t, "  linear: {source: ghcr.io/acme/crewlet-linear, version: 2.1.0, digest: "+stripeDigest+"}\n"+
		"integrations: {stripe_eu: {module: stripe}}\n", true)
	long := strings.Repeat("s", 41)
	for _, tc := range []struct{ name, installed, at, says string }{
		{"stripe_us", "stripe", "", ""},
		{long[1:], "stripe", "", ""},
		{"stripe", "stripe", "", ""},
		{"stripe_eu", "stripe", "integrations.stripe_eu", "taken already"},
		{"ssh", "stripe", "integrations.ssh", "taken already"},
		{"check_interval_seconds", "stripe", "integrations.check_interval_seconds", "taken already"},
		{"linear", "stripe", "integrations.linear", "is an installed module"},
		{"stripe-us", "stripe", "integrations.stripe-us", "small letters, digits and single underscores"},
		{long, "stripe", "integrations." + long, "at most 40 characters"},
		{"catalog", "stripe", "integrations.catalog", "call this connection something else"},
		{"stripe_us", "stirpe", "integrations.stripe_us.module", "no module is installed under modules.stirpe"},
	} {
		var at, says string
		for _, p := range config.Problems(c.CanConnect(tc.name, config.Connection{Module: tc.installed})) {
			at, says = at+p.Path, says+p.Message
		}
		if at != tc.at || !strings.Contains(says, tc.says) || (says == "") != (tc.says == "") {
			t.Errorf("connecting %s as %s is refused at %q: %q, want %q: %q", tc.installed, tc.name, at, says, tc.at, tc.says)
		}
	}
}

// A CONNECTION'S NAME IS NO OTHER PAGE'S: one a company could connect a module
// under, so none of the engine's own integrations' and nothing that is no name.
func TestAConnectionsNameIsNoOtherPages(t *testing.T) {
	t.Parallel()
	c := connected(t, "", true)
	for name, want := range map[string]bool{"stripe": true, "stripe_eu": true, "ssh": false, "atlassian": true, "google_cloud": true,
		"check_interval_seconds": false, "google": true, "catalog": false, "stripe-eu": false, "Stripe": false, "../secrets": false, "": false,
		"work": false, "native": false, "email": false, "worklet": false, "doclet": false, "none": false, "work_eu": true, "email_eu": true} {
		if got := config.IsConnectionName(name); got != want {
			t.Errorf("%q is a connection's name: %v, want %v", name, got, want)
		}
		if err := c.CanConnect(name, config.Connection{Module: "stripe"}); (err == nil) != want {
			t.Errorf("a module is connected as %q: %v, want that to be %v", name, err, want)
		}
	}
}

// A CONNECTION COSTS EVERY NODE A PASS, so a company has only so many, as it has
// modules.
func TestACompanyHasAHundredConnectionsAtMost(t *testing.T) {
	t.Parallel()
	c := connected(t, "integrations:\n  stripe: {}\n", true)
	for i := range config.MaxConnections - 1 {
		c.Integrations.Connections[fmt.Sprintf("stripe_%d", i)] = config.Connection{Module: "stripe"}
	}
	if err := c.Validate(); err != nil {
		t.Errorf("%d connections are refused: %v", len(c.Connections()), err)
	}
	c.Integrations.Connections["stripe_more"] = config.Connection{Module: "stripe"}
	if got := moduleFaults(c.Validate()); !slices.Equal(got, []string{"integrations"}) {
		t.Errorf("%d connections are refused at %q", len(c.Connections()), got)
	}
	if err := c.ValidateRunnable(); err != nil {
		t.Errorf("a node refuses to run what a newer build let in: %v", err)
	}
}

// WHAT AN AGENT SIGNED IN WITH BEFORE IS NOBODY'S. It works until its vendor has ended it, and
// is kept for that alone.
func TestWhatWaitsToBeEndedIsHandedToNobody(t *testing.T) {
	t.Parallel()
	const old = "MODULE_STRIPE__RETIRED__ADA"
	for ends, faults := range map[bool][2][]string{true: {{"roles[0]"}, {"roles[1]"}}, false: {nil, nil}} {
		d := stripeDefinition()
		if ends {
			d.Agent.Revoke = &module.Request{Method: "POST"}
		}
		for role, want := range faults {
			c := withModules(t, stripe+twoConnections)
			if err := c.AttachModules(t.Context(), packages{stripeDigest: d}); err != nil {
				t.Fatal(err)
			}
			c.Roles[role].Sandbox = &config.RoleSandbox{Env: map[string]string{"OLD": "${" + old + "}"}}
			err := c.Validate()
			if got := moduleFaults(err); !slices.Equal(got, want) || want != nil && !strings.Contains(err.Error(), old) {
				t.Errorf("a module that ends one: %v. In the box of %s the company is refused at %q: %v", ends, c.Roles[role].Name, got, err)
			}
		}
	}
}

// WHAT AN AGENT SIGNS IN WITH AT A MODULE IS ITS OWN, as at every integration of
// the engine's: nothing hands it to another agent, and the access page answers
// for the module as for them.
func TestAnAgentsSecretAtAModuleIsItsOwn(t *testing.T) {
	t.Parallel()
	c := connected(t, twoConnections, true)
	const atStripe, atStripeEU = "MODULE_STRIPE__TOKEN__ADA", "CONNECTION_STRIPE_EU__STRIPE__TOKEN__ADA"
	if got := c.SeatCredentialVariables("ada"); got[atStripe] != "stripe" || got[atStripeEU] != "stripe_eu" {
		t.Errorf("Ada's credentials are %v", got)
	}
	if got := c.SeatCredentialVariables("bob"); got[atStripe] != "" || got[atStripeEU] != "" {
		t.Errorf("Bob's credentials are %v", got)
	}
	for _, name := range []string{atStripe, atStripeEU} {
		c.Roles[1].Sandbox = &config.RoleSandbox{Env: map[string]string{"THEIRS": "${" + name + "}"}}
		err := c.Validate()
		if got := moduleFaults(err); !slices.Equal(got, []string{"roles[1]"}) || !strings.Contains(err.Error(), "seat ada's own credential") {
			t.Errorf("with %s in Bob's box the company is refused at %q: %v", name, got, err)
		}
	}
	c.Roles[1].Sandbox = nil

	// NOR DOES IT SIGN THE AGENT'S OWN MODEL CALLS IN, as no integration's does:
	// what gives an agent a module is the module's tools.
	signing := connected(t, `integrations: {stripe: {settings: {account: acme, secret_key: "${STRIPE_KEY}"}}}
providers:
  sandbox: {local: {}, default_run_in: direct}
  llm:
    oc:
      harness: opencode
      model: digitalocean/llama3.3-70b-instruct
      auth: {mode: env}
      env: {DIGITALOCEAN_ACCESS_TOKEN: "${DO_MODEL_ACCESS_KEY}"}
roles:
  - name: Ada
    llm: oc
    integrations: {stripe: {enabled: true, settings: {nickname: ada-bot}}}
    sandbox: {env: {DIGITALOCEAN_ACCESS_TOKEN: "${`+atStripe+`}"}}
`, true)
	if err := signing.Validate(); !slices.Equal(moduleFaults(err), []string{"roles[0].sandbox.env.DIGITALOCEAN_ACCESS_TOKEN"}) ||
		!strings.Contains(err.Error(), "its own stripe credential") || !strings.Contains(err.Error(), "Give this agent the stripe tools instead") {
		t.Errorf("a harness signed in with Ada's token is refused at %q: %v", moduleFaults(err), err)
	}

	for _, kind := range []string{"stripe", "stripe_eu"} {
		if !c.SeatAccessConnected(kind) || !c.SeatAccessProvisioned(kind) {
			t.Errorf("%s is connected %v and set up by the engine %v", kind, c.SeatAccessConnected(kind), c.SeatAccessProvisioned(kind))
		}
	}
	if c.SeatAccessConnected("stripe_us") {
		t.Error("a connection nobody made is one")
	}
}

// THE CONNECTION WHOSE CREDENTIAL AN AGENT'S SERVER READS IS NAMED, so that a wait for
// it sends a person there: for the agent's own instance alone.
//
// Mutation: answer for a shared server, or for whichever agent holds the credential.
func TestAServersCredentialIsItsConnections(t *testing.T) {
	t.Parallel()
	c := connected(t, strings.Replace(twoConnections, "  - name: Ada\n",
		"  - name: Ada\n    mcp_env: {ledger: {TOKEN: \"${MODULE_STRIPE__TOKEN__ADA}\"}}\n", 1)+`mcp_servers:
  - {name: ledger, shared: false, command: ledger-mcp}
  - {name: books, shared: false, command: books-mcp}
  - {name: prices, command: prices-mcp, env: {TOKEN: "${MODULE_STRIPE__TOKEN__ADA}"}}
`, true)
	for _, of := range []struct{ server, seat, want string }{
		{"ledger", "ada", "stripe"}, {"ledger", "bob", ""}, {"books", "ada", ""}, {"prices", "ada", ""}, {"gone", "ada", ""},
	} {
		if got := c.MCPCredentialIssuer(of.server, of.seat); got != of.want {
			t.Errorf("what %s reads for %s is %q's, want %q", of.server, of.seat, got, of.want)
		}
	}
}

// WHAT A VENDOR ISSUES FOR AN AGENT IS THE AGENT'S AS WELL, so no other agent names
// it. Nothing keeps it, so it is not among the secrets the company reads.
func TestWhatIsIssuedForAnAgentIsItsOwn(t *testing.T) {
	t.Parallel()
	d := stripeDefinition()
	d.Agent.Keeps = []module.Keep{{Name: "access", Secret: true, Issued: &module.Issued{}}}
	c := withModules(t, stripe+twoConnections)
	if err := c.AttachModules(t.Context(), packages{stripeDigest: d}); err != nil {
		t.Fatal(err)
	}
	const access = "CONNECTION_STRIPE_EU__STRIPE__ACCESS__ADA"
	if ada, bob := c.SeatCredentialVariables("ada"), c.SeatCredentialVariables("bob"); ada[access] != "stripe_eu" || bob[access] != "" {
		t.Errorf("Ada's credentials are %v, and Bob's %v", ada, bob)
	}
	if slices.ContainsFunc(c.VariablesRead(), func(r config.Reference) bool { return strings.Contains(r.Name, "__ACCESS__") }) {
		t.Errorf("a value nothing keeps is among those the company reads: %v", c.VariablesRead())
	}
	c.Roles[0].Sandbox = &config.RoleSandbox{Env: map[string]string{"OWN": "${" + access + "}"}}
	if err := c.Validate(); err != nil {
		t.Errorf("Ada's own box may not name it: %v", err)
	}
	c.Roles[1].Sandbox = &config.RoleSandbox{Env: map[string]string{"THEIRS": "${" + access + "}"}}
	if err := c.Validate(); !slices.Equal(moduleFaults(err), []string{"roles[1]"}) || !strings.Contains(err.Error(), "seat ada's own credential") {
		t.Errorf("with it in Bob's box the company is refused at %q: %v", moduleFaults(err), err)
	}
}

// permitted is Stripe with permissions given one by one, and Ada on with those said.
func permitted(t *testing.T, on bool, said string) *config.Company {
	t.Helper()
	c := withModules(t, stripe+fmt.Sprintf(`integrations: {stripe: {}}
roles: [{name: Ada, integrations: {stripe: {enabled: %t, permissions: {%s}}}}]
`, on, said))
	d := stripeDefinition()
	d.Agent.Access = &module.Access{By: module.ByProgram, Permissions: []module.Permission{
		{Key: "contents", Label: "Contents", Administers: true}, {Key: "issues", Label: "Issues"},
		{Key: "workflows", Label: "Workflows", WriteOnly: true, Because: "a changed workflow is a push",
			Needs: []module.PermissionNeed{{Key: "contents", Level: module.PermissionWrite}}},
	}}
	if err := c.AttachModules(t.Context(), packages{stripeDigest: d}); err != nil {
		t.Fatal(err)
	}
	return c
}

// A PERMISSION THAT IS NEW OR HIGHER IS MORE ACCESS, and nothing else about them is.
func TestAPermissionOfAModuleIsARaise(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		was, is string
		on      bool
		raises  bool
	}{
		{"", "issues: read", true, true},
		{"issues: read", "issues: write", true, true},
		{"issues: write", "issues: read, contents: read", true, true},
		{"issues: write", "issues: read", true, false},
		{"issues: write, contents: read", "contents: read", true, false},
		{"contents: read", "contents: read", true, false},
		{"contents: read", "contents: admin", true, true},
		{"", "issues: read", false, true},
	} {
		raised := config.DiffOrg(permitted(t, c.on, c.was), permitted(t, c.on, c.is)).Raised
		if (len(raised) > 0) != c.raises {
			t.Errorf("from {%s} to {%s} (on: %v) raises %+v", c.was, c.is, c.on, raised)
		}
		for _, r := range raised {
			if r.Kind != config.RaisePermission || r.Field() != "integrations.stripe.permissions" {
				t.Errorf("from {%s} to {%s} raises %+v", c.was, c.is, r)
			}
		}
	}
}

// AN AGENT HOLDS PERMISSIONS ITS MODULE HAS, each at a level it has and with what it
// needs, and none of a module that has none.
func TestAnAgentsPermissionsAreItsModules(t *testing.T) {
	t.Parallel()
	refused := func(c *config.Company, want string) {
		t.Helper()
		err := c.ValidateAdmission()
		if want == "" && err != nil || want != "" && (err == nil || !strings.Contains(err.Error(), want)) {
			t.Errorf("admission says %v, want %q", err, want)
		}
	}
	for said, want := range map[string]string{
		"":                                  "",
		"contents: write, workflows: write": "",
		"pages: read":                       `"pages" is no permission of Stripe: write one of "contents", "issues" or "workflows"`,
		"issues: admin":                     `"admin" is no level of a permission: write read or write`,
		"contents: write, workflows: read":  "Stripe gives Workflows as write or not at all",
		"contents: read, workflows: write":  "Workflows needs Contents at Read and write: a changed workflow is a push",
	} {
		refused(permitted(t, true, said), want)
	}
	plain := withModules(t, stripe+`integrations: {stripe: {}}
roles: [{name: Ada, integrations: {stripe: {enabled: true, permissions: {issues: read}}}}]
`)
	if err := plain.AttachModules(t.Context(), packages{stripeDigest: stripeDefinition()}); err != nil {
		t.Fatal(err)
	}
	refused(plain, "Stripe has no permissions to give one by one")
}

// A LIST LEFT TO THE UNITS IS ANSWERED ONCE ONE OF THEM NAMES SOMETHING, and stays empty in
// the document, or a later unit's would never be in it.
func TestAListThatTheUnitsFillIsAnswered(t *testing.T) {
	t.Parallel()
	definition := stripeDefinition()
	for i := range definition.Company.Settings {
		if s := &definition.Company.Settings[i]; s.Name == "regions" {
			s.Optional, s.Units = false, module.UnitsSpace
		}
	}
	const rest = "integrations: {stripe: {settings: {account: acme, secret_key: key, live: true}}}\n"
	for units, answered := range map[string]bool{"": false, "units: [{name: Web, project: WEB}]\n": false, "units: [{name: Web, space: DOCS}]\n": true} {
		c := withModules(t, stripe+rest+units)
		if err := c.AttachModules(t.Context(), packages{stripeDigest: definition}); err != nil {
			t.Fatal(err)
		}
		warned := slices.ContainsFunc(c.Warnings(), func(w config.Warning) bool { return strings.Contains(w.Message, "Regions") })
		if warned == answered {
			t.Errorf("with %q the warnings are %+v", units, c.Warnings())
		}
		if _, there := c.Integrations.Connections["stripe"].Settings["regions"]; there {
			t.Errorf("with %q the document has the list", units)
		}
	}
}

// WHAT MAKES A CONNECTION THE SAME ONE is what it is to: another module under its name, another
// product or another connection beneath it is another, and other answers are not.
func TestAConnectionIsTheSameOneByWhatItIsTo(t *testing.T) {
	t.Parallel()
	of := func(conns map[string]config.Connection) *config.Company {
		c := &config.Company{Modules: map[string]config.Module{"suite": {}, "desk": {}}}
		c.Integrations.Connections = conns
		return c
	}
	was := of(map[string]config.Connection{"work": {Module: "suite"}, "ads": {Base: "work"}, "other": {Module: "suite"}})
	for name, tc := range map[string]struct {
		now  *config.Company
		of   string
		same bool
	}{
		"as it was":      {was, "work", true},
		"other answers":  {of(map[string]config.Connection{"work": {Module: "suite", Settings: map[string]any{"key": "k"}}}), "work", true},
		"another module": {of(map[string]config.Connection{"work": {Module: "desk"}}), "work", false},
		"another base":   {of(map[string]config.Connection{"other": {Module: "suite"}, "ads": {Base: "other"}}), "ads", false},
		"gone":           {of(nil), "work", false},
		"a new one":      {of(map[string]config.Connection{"more": {Module: "suite"}}), "more", false},
	} {
		if got := tc.now.Continues(was, tc.of); got != tc.same {
			t.Errorf("%s: the same one: %t, want %t", name, got, tc.same)
		}
	}
	if was.Continues(nil, "work") {
		t.Error("the first company's connection goes on from none")
	}
}
