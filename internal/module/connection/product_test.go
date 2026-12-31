package connection_test

import (
	"context"
	"errors"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/httpx/httpxtest"
	"github.com/crewlet/crewlet/internal/module/ask"
	"github.com/crewlet/crewlet/internal/module/ask/asktest"
	"github.com/crewlet/crewlet/internal/module/call"
	"github.com/crewlet/crewlet/internal/module/connection"
	"github.com/crewlet/crewlet/internal/module/host"
	"github.com/crewlet/crewlet/internal/module/moduletest"
	"github.com/crewlet/crewlet/internal/seataccess"
	"github.com/crewlet/crewlet/internal/seataccess/seataccesstest"
	"github.com/crewlet/crewlet/internal/setup"
)

// suiteOf is a company with the made-up module with products installed, connected as
// document says.
func suiteOf(t *testing.T, definition, document string) *config.Company {
	t.Helper()
	c, err := config.ParseCompanyDocument([]byte("name: Acme\n" + moduletest.InstalledSuite + document))
	if err != nil {
		t.Fatal(err)
	}
	if err := c.AttachModules(t.Context(), moduletest.Packages{moduletest.Digest: definition}); err != nil {
		t.Fatal(err)
	}
	return c
}

const bothProducts = `integrations:
  suite: {settings: {account: "${ACCOUNT}", region: us, key: "${MODULE_SUITE__KEY}"}}
  suite_mail: {base: suite, settings: {domain: acme.example}}
  ads_eu: {base: suite, product: suite_ads}
roles:
  - {name: Ada, integrations: {suite_mail: {enabled: true, level: send}, ads_eu: {enabled: true}}}
`

var suitesKey = variables{"ACCOUNT": "acme", "MODULE_SUITE__KEY": "sk-1"}

// theSuites is one of that company's connections.
func theSuites(t *testing.T, definition, document, name string) *connection.Connection {
	t.Helper()
	c, err := connection.Of(suiteOf(t, definition, document), name)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// A PRODUCT IS CONNECTED ON TOP OF ITS MODULE: a connection of its own, with its own form,
// values and agents, that reads what the company gave the module.
func TestAProductsConnectionReadsItsModules(t *testing.T) {
	t.Parallel()
	c := theSuites(t, moduletest.Suite(), bothProducts, "ads_eu")
	if c.Installed != "suite" || c.Product != "suite_ads" || c.RestsOn() != "suite" || c.Module.Title != "Acme Ads" || c.Base.Module != c.Module.Base {
		t.Fatalf("it is to %+v, on %q", c.Ref, c.RestsOn())
	}
	for place, want := range map[string]any{
		"base.account": "acme", "base.key": "sk-1", "base.region": "us", "base.nothing": nil, "company.account": nil, "agent.token": "adas",
	} {
		sealed := variables{"PRODUCT_ADS_EU__SUITE__SUITE_ADS__TOKEN__ADA": "adas"}
		for name, v := range suitesKey {
			sealed[name] = v
		}
		if got, ok, err := c.Stored(sealed.read)(t.Context(), "ada", place); err != nil || ok != (want != nil) || ok && got != want {
			t.Errorf("%s is %v (%v, %v), want %v", place, got, ok, err, want)
		}
	}
	// ITS MODULE IS ANOTHER CONNECTION, whose form changes what this one reads.
	moved := theSuites(t, moduletest.Suite(), strings.Replace(bothProducts, "region: us", "region: eu", 1), "ads_eu")
	if same := theSuites(t, moduletest.Suite(), bothProducts, "ads_eu"); !c.Same(same) || c.Same(moved) || c.Same(c.Base) {
		t.Errorf("it is the same after a reading: %v, and after its module's answer changed: %v", c.Same(same), c.Same(moved))
	}
}

// ITS FORM SAYS WHAT IT IS OF, so the save that connects it makes the right connection.
func TestAProductsFormWritesWhatItRestsOn(t *testing.T) {
	t.Parallel()
	c := suiteOf(t, moduletest.Suite(), "integrations: {suite: {settings: {account: acme}}}\n")
	for name, conn := range map[string]config.Connection{"suite_ads": {Base: "suite"}, "ads_us": {Base: "suite", Product: "suite_ads"}} {
		made, err := connection.New(c, name, conn)
		if err != nil {
			t.Fatal(err)
		}
		form := asked(t, made, variables{}.read)
		for field, want := range map[string]string{connection.BaseField: "suite", connection.ProductField: "suite_ads"} {
			r := form[field]
			if r.Default != want || r.Present || !r.Connect || !r.Hidden || r.ConfigPath != "integrations."+name+"."+strings.TrimPrefix(field, "connection.") {
				t.Errorf("%s says %s as %+v", name, field, r)
			}
			if r.Judge("another") == "" || r.Judge(want) != "" {
				t.Errorf("%s takes another %s: %q", name, field, r.Judge("another"))
			}
		}
		if _, module := form[connection.ModuleField]; module || len(form) != 2 {
			t.Errorf("%s is asked %d questions, its module among them: %v", name, len(form), module)
		}
	}
	if form := asked(t, theSuites(t, moduletest.Suite(), bothProducts, "ads_eu"), suitesKey.read); !form[connection.BaseField].Present || form[connection.BaseField].Stored != "suite" {
		t.Errorf("a connection there is says it rests on %+v", form[connection.BaseField])
	}
	for name, conn := range map[string]config.Connection{
		"suite_ads": {Base: "suite", Product: "suite_sms"}, "ads": {Base: "suite"}, "suite_mail": {Base: "nothing"},
	} {
		if _, err := connection.New(c, name, conn); err == nil {
			t.Errorf("%s was made of %+v", name, conn)
		}
	}
}

// ITS TEST WAITS FOR NOTHING THAT ITS MODULE'S FORM ASKS, though each has an answer by the
// same name: what the module signs in with is typed there.
func TestAProductsTestIsMadeWithItsOwnAnswers(t *testing.T) {
	t.Parallel()
	const domain, posts = "    domain: {kind: text, label: Domain}\n  check: {by: program}\n", "    json: {account: \"{base.account}\", from: "
	definition := strings.NewReplacer(
		domain, "    domain: {kind: text, label: Domain}\n    account: {kind: text, label: Mailbox}\n"+
			"  check: {post: \"https://mail-{base.region.host}.suite.example.com/v1/search\", writes: false}\n",
		posts, "    json: {account: \"{company.account}\", from: ").Replace(moduletest.Suite())
	form := asked(t, theSuites(t, definition, bothProducts, "suite_mail"), suitesKey.read)
	if r, there := form["account"]; !there || r.Checkable || len(r.CheckWith) > 0 {
		t.Errorf("an answer the check isn't made with is tried with it (asked: %v): %+v", there, r)
	}
}

// ITS PAGES LEAD INTO THE MODULE'S ACCOUNT, and on the atlas it is an account of its own,
// called by its connection's name only where that is another.
func TestAProductsPagesAndItsAccount(t *testing.T) {
	t.Parallel()
	const category = "category: advertising\n"
	definition := strings.Replace(moduletest.Suite(), category, category+"pages:\n  home: {label: Overview, url: \"https://ads.suite.example.com/\"}\n"+
		"  costs: {label: Costs, url: \"https://ads.suite.example.com/{base.account}/costs\"}\n", 1)
	if got := theSuites(t, definition, bothProducts, "ads_eu").PageValues(suitesKey.read, nil); !reflect.DeepEqual(got, map[string][]string{"base.account": {"acme"}}) {
		t.Errorf("its pages are filled from %v", got)
	}
	for name, want := range map[string][2]string{"suite_ads": {"Acme Ads", ""}, "ads_eu": {"Acme Ads (ads_eu)", "ads_eu"}} {
		at := theSuites(t, moduletest.Suite(), strings.ReplaceAll(bothProducts, "ads_eu", name), name).AtlasAccount()
		if at.Vendor != "suite_ads" || [2]string{at.Title, at.Called} != want {
			t.Errorf("connected as %s it is %s, called %q, of %s; want %q", name, at.Title, at.Called, at.Vendor, want)
		}
	}
}

// A PRODUCT NOBODY CONNECTED ANSWERS BY ITS NAME, as an installed module does, and says first
// what it rests on. Mutation: leave out the step that sets the module up.
func TestAProductNobodyConnectedAnswersByItsName(t *testing.T) {
	t.Parallel()
	c := suiteOf(t, moduletest.Suite(), "integrations: {suite: {settings: {account: acme}}}\n")
	if got, want := connection.Names(c), []string{"suite", "suite_ads", "suite_mail"}; !slices.Equal(got, want) {
		t.Errorf("there is %q to connect, want %q", got, want)
	}
	ads, err := connection.Of(c, "suite_ads")
	if err != nil {
		t.Fatal(err)
	}
	if ads.Made || ads.RestsOn() != "suite" || ads.Product != "suite_ads" {
		t.Errorf("it is %+v, on %q (made: %v)", ads.Ref, ads.RestsOn(), ads.Made)
	}
	first := ads.Guide(nil).Prepare[0]
	if first.Needs != "suite" || first.Title != "Set up Acme Suite first" || first.Text.String() != "Acme Ads works with what Acme Suite is set up with." {
		t.Errorf("its guide begins with %+v", first)
	}
	if slices.ContainsFunc(ads.Base.Guide(nil).Prepare, func(s setup.Step) bool { return s.Needs != "" }) {
		t.Errorf("the module's own begins with %+v", ads.Base.Guide(nil).Prepare)
	}
	other := suiteOf(t, moduletest.Suite(), "integrations: {suite: {}, sms: {base: suite, product: suite_sms}}\n")
	if of, err := connection.Of(other, "sms"); !errors.Is(err, connection.ErrNone) {
		t.Errorf("a product the module doesn't have is %+v (%v)", of, err)
	}
	none := suiteOf(t, moduletest.Suite(), "")
	if _, err := connection.Of(none, "suite_ads"); !errors.Is(err, connection.ErrNone) || !slices.Equal(connection.Names(none), []string{"suite"}) {
		t.Errorf("without a connection to its module it answers %v, of %q", err, connection.Names(none))
	}
}

// A PRODUCT'S STEPS SAY WHAT THE COMPANY ANSWERED FOR ITS BASE, in a name to copy as much as
// among words: the product's own form has no such box, so nothing on the page could fill the
// place. Mutation: leave it to the form, as an answer of the product's is.
func TestAProductsStepsAreFilledFromItsBase(t *testing.T) {
	t.Parallel()
	definition := strings.Replace(moduletest.Suite(), "hosts: [ads.suite.example.com]\n", "hosts: [ads.suite.example.com]\n"+
		"company: {steps: [\"In {base.account}, invite **crewlet@{base.account}.example.com** at [Ads](https://ads.suite.example.com/{base.account}).\"]}\n", 1)
	for account, want := range map[string]string{
		"{account: acme}": "In acme, invite crewlet@acme.example.com at Ads. https://ads.suite.example.com/acme",
		"{}":              "In the account of Acme Suite, invite crewlet@the account of Acme Suite.example.com at Ads. ",
	} {
		ads, err := connection.Of(suiteOf(t, definition, "integrations: {suite: {settings: "+account+"}}\n"), "suite_ads")
		if err != nil {
			t.Fatal(err)
		}
		step := ads.Guide(variables{}.read).Prepare[1].Text
		if got := step.String() + " " + strings.Join(step.URLs(), " "); got != want {
			t.Errorf("with %s the step is %q, want %q", account, got, want)
		}
	}
}

// oneProduct is a look at mail, whose vendor and program are the test's.
func oneProduct(t *testing.T, definition, document string, sealed variables, h http.HandlerFunc, p asktest.Program) (*connection.Connection, connection.Pass) {
	t.Helper()
	return theProduct(t, "suite_mail", definition, document, sealed, h, p)
}

// theProduct is a look at the connection of that name, as oneProduct is at mail.
func theProduct(t *testing.T, name, definition, document string, sealed variables, h http.HandlerFunc, p asktest.Program) (*connection.Connection, connection.Pass) {
	t.Helper()
	c := theSuites(t, definition, document, name)
	vendor := httpxtest.InProcess(t, h)
	base, err := call.New(call.Options{Definition: c.Base.Module, Connection: "suite", Stored: c.Base.Stored(sealed.read), HTTP: vendor})
	if err != nil {
		t.Fatal(err)
	}
	sender, err := call.New(call.Options{Definition: c.Module, Connection: c.Name, Stored: c.Stored(sealed.read), Base: base, HTTP: vendor})
	if err != nil {
		t.Fatal(err)
	}
	pass := connection.Pass{Read: sealed.read, Sender: sender, Now: time.Now()}
	if p != nil {
		if pass.Asker, err = askerOf(p, c, sender, c.Stored(sealed.read)); err != nil {
			t.Fatal(err)
		}
	}
	return c, pass
}

// A PRODUCT'S CHECKS REST ON ITS MODULE'S SETUP TOO: with half of that its program is not
// asked, and none is offered.
func TestAProductsChecksWaitForItsModule(t *testing.T) {
	t.Parallel()
	checked := strings.Replace(moduletest.Suite(), "\ntools:\n  send:\n", `
checks:
  domain:
    about: Whether a domain takes mail.
    needs: Read domains
    args: {name: {from: {setting: domain}}}
    by: program
    fields: [ready]

tools:
  send:
`, 1)
	for name, c := range map[string]struct {
		sealed variables
		asked  int
	}{
		"all of it":                {suitesKey, 1},
		"without the module's key": {variables{"ACCOUNT": "acme"}, 0},
	} {
		asked := 0
		mail, pass := oneProduct(t, checked, bothProducts, c.sealed, answers(http.StatusOK, `{}`),
			asktest.Program{"company": func(context.Context, asktest.Question) (any, error) {
				asked++
				return map[string]any{}, nil
			}})
		ok, err := mail.Checks(pass.Sender, pass.Asker, pass.Read, nil).Prober.Holds(t.Context(), "domain")
		if err != nil || ok != (c.asked > 0) || asked != c.asked {
			t.Errorf("%s: it is offered: %v (%v), and the program was asked %d times", name, ok, err, asked)
		}
	}
}

// WHAT IS LEFT OR WRONG AT THE MODULE IS SAID ONCE, WITH ITS PLACE: nothing on the
// product's page puts it right, and nothing is asked of the vendor meanwhile.
func TestAProductPointsAtItsModule(t *testing.T) {
	t.Parallel()
	silent := func(http.ResponseWriter, *http.Request) { t.Error("the vendor was asked") }
	c, pass := oneProduct(t, moduletest.Suite(), bothProducts, variables{"ACCOUNT": "acme"}, silent,
		asktest.Program{"company": func(context.Context, asktest.Question) (any, error) {
			t.Error("the program was asked")
			return map[string]any{}, nil
		}})
	found, err := c.Converge(t.Context(), pass)
	if err != nil || len(found) != 1 || found[0].Subject != "integrations.suite" || found[0].Remedy != "Finish the setup of Acme Suite" {
		t.Errorf("without the module's key it says %+v (%v)", found, err)
	}

	// A CHECK OF THE FILE'S OWN, signed with what the vendor no longer gives.
	byFile := strings.Replace(moduletest.Suite(), "    domain: {kind: text, label: Domain}\n  check: {by: program}\n",
		"    domain: {kind: text, label: Domain}\n  check: {post: \"https://mail-{base.region.host}.suite.example.com/v1/search\", writes: false}\n", 1)
	c, pass = oneProduct(t, byFile, bothProducts, suitesKey, answers(http.StatusForbidden, "The account is closed."), nil)
	found, err = c.Converge(t.Context(), pass)
	if err != nil || len(found) != 1 || found[0].Subject != "integrations.suite" ||
		found[0].Title != "Crewlet can't sign in to Acme Suite" || !strings.HasSuffix(found[0].Detail, "It said: The account is closed") {
		t.Errorf("with a key that is not taken it says %+v (%v)", found, err)
	}
	// AND ONE THAT ITS OWN VENDOR SAYS NO TO is its own.
	c, pass = oneProduct(t, byFile, bothProducts, suitesKey, func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/sessions") {
			answers(http.StatusOK, `{"token": "session-1"}`)(w, r)
			return
		}
		answers(http.StatusForbidden, `{}`)(w, r)
	}, nil)
	if found, err = c.Converge(t.Context(), pass); err != nil || len(found) != 1 || found[0].Subject != "integrations.suite_mail" {
		t.Errorf("a no of the product's own says %+v (%v)", found, err)
	}
}

// WHAT RESTS ON THE COMPANY'S SETUP WAITS FOR THE MODULE'S TOO: a program can't tell half a
// form from one that doesn't work, wherever the half that is missing is asked.
func TestAProductIsNotFinishedBeforeItsModule(t *testing.T) {
	t.Parallel()
	const tools = "\ntools:\n  send:\n"
	definition := strings.Replace(moduletest.Suite(), tools, "\nchecks:\n  queue:\n    about: How many mails wait.\n    needs: Read mail\n"+
		"    args: {of: {from: {setting: domain}}}\n    get: https://mail-{base.region.host}.suite.example.com/v1/queues/{args.of}\n    fields: {waiting: waiting}\n    said: \"{waiting} mails wait.\"\n"+tools, 1)
	for name, tc := range map[string]struct {
		sealed variables
		holds  bool
	}{
		"without the module's key": {variables{"ACCOUNT": "acme"}, false}, "with it": {suitesKey, true},
	} {
		looked := 0
		c, pass := oneProduct(t, definition, bothProducts, tc.sealed, func(http.ResponseWriter, *http.Request) { t.Error("the vendor was asked") },
			asktest.Program{"company": func(context.Context, asktest.Question) (any, error) {
				looked++
				return ask.CompanyAnswer{}, nil
			}})
		holds, err := c.Checks(pass.Sender, pass.Asker, pass.Read, nil).Prober.Holds(t.Context(), "queue")
		if err != nil || holds != tc.holds || (looked > 0) != tc.holds {
			t.Errorf("%s its check may be made: %v (%v), and the program looked %d times", name, holds, err, looked)
		}
	}
}

// WHERE THE MODULE'S KEY IS REFUSED, THE AGENT'S OWN IS GOOD: its sync says whose setup to
// repair, and what the agent signs in with isn't taken for gone.
func TestAnAgentsLookSaysThatTheModulesKeyIsRefused(t *testing.T) {
	t.Parallel()
	const signs = "Authorization: \"Bearer {agent.token}\"}\n\ntools:\n  spent:"
	definition := strings.Replace(moduletest.Suite(), signs, "X-Session: \"{base.session}\", "+signs, 1)
	if definition == moduletest.Suite() {
		t.Fatal("the suite's ads sign in otherwise")
	}
	held := variables{"ACCOUNT": "acme", "MODULE_SUITE__KEY": "sk-1", "PRODUCT_ADS_EU__SUITE__SUITE_ADS__TOKEN__ADA": "adas"}
	c, pass := theProduct(t, "ads_eu", definition, bothProducts, held, func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/sessions") {
			t.Errorf("the vendor was asked for %s", r.URL)
		}
		answers(http.StatusUnauthorized, "The account is closed.")(w, r)
	}, nil)
	sealed, ledger := store{Sink: seataccesstest.NewSink()}, seataccesstest.NewLedger()
	for name, value := range held {
		if err := sealed.Record(t.Context(), name, value); err != nil {
			t.Fatal(err)
		}
	}
	company := suiteOf(t, definition, bothProducts)
	vendor, _ := seataccess.VendorOf(company, "ads_eu")
	if _, err := seataccess.Sync(t.Context(), seataccess.SyncInput{
		Vendor: vendor, Ledger: ledger, Sink: sealed, Pass: "test", By: "test", Fleet: fleettime.New(nil, nil),
		Open: seataccess.OpenInput{Config: company, Sink: sealed, Reads: connection.Reads{Connection: c.Name, Sender: pass.Sender, Read: sealed.Held}},
	}); err != nil {
		t.Fatal(err)
	}
	rec, _ := ledger.Record("ads_eu", "ada")
	last := rec.Lanes["ads_eu"].Sync
	if last.Error == nil || last.Error.Remedy != "Repair the company's own setup of Acme Suite first" ||
		!strings.Contains(last.Error.Said, "Acme Suite does not take what Crewlet signs in with") {
		t.Errorf("the sync says %+v", last.Error)
	}
}

// WHAT THE COMPANY GAVE THE MODULE IS NO AGENT'S AT A PRODUCT, whatever is pasted there.
func TestAnAgentSignsInToAProductAsItself(t *testing.T) {
	t.Parallel()
	c := theSuites(t, moduletest.Suite(), bothProducts, "ads_eu")
	verdict, err := c.Probe("ada", suitesKey.read, connection.Means{})(t.Context(), setup.Check{
		Field: "token", Value: func(field string) string { return map[string]string{"token": "sk-1"}[field] }})
	if err != nil || !strings.Contains(shown(verdict), "the company's own setup") {
		t.Errorf("the module's key pasted for an agent says %s (%v)", shown(verdict), err)
	}
	_, err = c.Probe("ada", variables{"ACCOUNT": ""}.read, connection.Means{})(t.Context(), setup.Check{
		Field: "token", Value: func(field string) string { return map[string]string{"token": "adas"}[field] }})
	if !errors.Is(err, setup.ErrUnusableInput) || err.Error() != "Finish the company's own setup of Acme Suite first." {
		t.Errorf("before the module has its account it says %v", err)
	}
}

// A PROGRAM IS TOLD WHERE ELSE ITS AGENT IS among the module's products, since they may
// share its account at the vendor: on there, or with an account it still has, or may have.
// What rests on another account of the company's is no part of that. Where nobody can say,
// the program isn't asked.
func TestAProgramIsToldWhereElseItsAgentIs(t *testing.T) {
	t.Parallel()
	const document = `integrations:
  suite: {settings: {account: acme, key: "${MODULE_SUITE__KEY}"}}
  suite_mail: {base: suite, settings: {domain: acme.example}}
  ads_eu: {base: suite, product: suite_ads}
  suite_us: {module: suite, settings: {account: acme-us, key: "${MODULE_SUITE__KEY}"}}
  ads_us: {base: suite_us, product: suite_ads}
roles:
  - {name: Ada, integrations: {suite: {enabled: true}, suite_mail: {enabled: true}, ads_eu: {enabled: true}}}
  - {name: Bob, integrations: {suite_mail: {enabled: true}, ads_eu: {enabled: false}, ads_us: {enabled: true}}}
  - {name: Cy, integrations: {suite_mail: {enabled: true}}}
  - {name: Dan, integrations: {suite_mail: {enabled: true}}}
`
	want := map[string][]ask.Beside{
		"ada": {{Name: "suite", On: true}, {Name: "suite_ads", On: true}}, "bob": {{Name: "suite_ads"}}, "cy": {{Name: "suite_ads"}}, "dan": nil,
	}
	const access = "  access:\n    by: program\n"
	definition := strings.Replace(moduletest.Suite(), access, access+"    trips: {approve: {by: program, label: Approve it}}\n", 1)
	told := map[string]map[string][]ask.Beside{"accounts": {}, "change": {}, "trip": {}}
	program := asktest.Program{
		"options": func(context.Context, asktest.Question) (any, error) { return ask.OptionsAnswer{}, nil },
		"accounts": func(_ context.Context, q asktest.Question) (any, error) {
			var asked ask.AccountsQuestion
			out := ask.AccountsAnswer{Agents: map[string]*ask.Seen{}}
			err := q.Into(&asked)
			for _, m := range asked.Agents {
				told["accounts"][m.Handle], out.Agents[m.Handle] = m.Beside, &ask.Seen{}
			}
			return out, err
		},
		"change": func(_ context.Context, q asktest.Question) (any, error) {
			var asked ask.ChangeQuestion
			err := q.Into(&asked)
			told["change"][asked.Agent.Handle] = asked.Agent.Beside
			return ask.ChangeAnswer{Refused: &ask.Refused{Said: "not today"}}, err
		},
		"trip": func(_ context.Context, q asktest.Question) (any, error) {
			var asked ask.TripQuestion
			err := q.Into(&asked)
			told["trip"][asked.Agent.Handle] = asked.Agent.Beside
			return ask.TripAnswer{Open: "https://mail-eu.suite.example.com/approve?state=" + asked.State}, err
		},
	}
	c, pass := oneProduct(t, definition, document, suitesKey, func(http.ResponseWriter, *http.Request) { t.Error("the vendor was asked") }, nil)
	asker, err := ask.New(ask.Options{Definition: c.Module, Connection: c.Name, Program: host.Program{Module: "suite"}, Runner: program,
		Sender: pass.Sender, Stored: c.Stored(suitesKey.read), Agents: func() ([]string, bool, error) { return nil, true, nil },
		Addresses: func(string) ask.Addresses { return ask.Addresses{Back: "https://crewlet.example.com/trips/suite_mail"} }})
	if err != nil {
		t.Fatal(err)
	}
	company := suiteOf(t, definition, document)
	vendor, _ := seataccess.VendorOf(company, "suite_mail")
	var down error
	reads := connection.Reads{Connection: c.Name, Sender: pass.Sender, Asker: asker, Read: suitesKey.read,
		Records: func(_ context.Context, at string) (map[string]seataccess.Record, error) {
			held := map[string]map[string]seataccess.Record{
				"ads_eu": {
					"bob": {Account: &seataccess.Account{ID: "acc-1"}}, "cy": {Tried: time.Now()},
					"dan": {Account: &seataccess.Account{ID: "acc-2", State: seataccess.AccountClosed}},
				},
				"ads_us": {"dan": {Account: &seataccess.Account{ID: "acc-3"}}},
			}
			return held[at], down
		}}
	sync := func() error {
		sealed := store{Sink: seataccesstest.NewSink()}
		_, err := seataccess.Sync(t.Context(), seataccess.SyncInput{
			Vendor: vendor, Ledger: seataccesstest.NewLedger(), Sink: sealed, Pass: "test", By: "test", Fleet: fleettime.New(nil, nil),
			Open: seataccess.OpenInput{Config: company, Sink: sealed, Reads: reads},
		})
		return err
	}
	if err := sync(); err != nil {
		t.Fatal(err)
	}
	for handle := range want {
		trip := connection.Trip{Name: "approve", Agent: seataccess.SeatRef{Handle: handle}, Fleet: fleettime.New(nil, nil)}
		if _, err := c.SetOut(t.Context(), reads, trip, tripState); err != nil {
			t.Fatal(err)
		}
	}
	for question, got := range told {
		if !reflect.DeepEqual(got, want) {
			t.Errorf("asked for %s, the program is told %+v, want %+v", question, got, want)
		}
	}

	down, told["accounts"] = errors.New("the store is away"), nil
	if err := sync(); !errors.Is(err, down) || told["accounts"] != nil {
		t.Errorf("with a ledger that nobody can read the sync ends with %v, and the program is told %+v", err, told["accounts"])
	}
	if _, err := c.SetOut(t.Context(), reads, connection.Trip{Name: "approve", Agent: seataccess.SeatRef{Handle: "ada"}, Fleet: fleettime.New(nil, nil)}, tripState); !errors.Is(err, down) {
		t.Errorf("then a trip begins with %v", err)
	}
	reads.Records = nil
	if err := sync(); err == nil || !strings.Contains(err.Error(), "nothing here reads the accounts at") || told["accounts"] != nil {
		t.Errorf("where nothing reads a ledger the sync ends with %v, and the program is told %+v", err, told["accounts"])
	}
}

// WHOSE KEYS GO TO AN ADDRESS is every agent's with a secret of its own stored, whether a person
// typed it or the engine keeps it, at the connection or at a product that rests on it.
//
// Mutations: count the agents that are on; look at what is typed alone, or at the base alone.
func TestWhoseKeysGoToAnAddress(t *testing.T) {
	t.Parallel()
	const agents = "roles:\n  - {name: Ada, integrations: {desk: {enabled: true}}}\n  - {name: Bob}\n"
	own := connected(t, strings.Replace(moduletest.Desk, "agent:\n", "agent:\n  keeps:\n    hook: {label: Hook, secret: true, make: token}\n", 1),
		"integrations:\n  desk: {settings: {url: \"https://desk.example.com\"}}\n"+agents)
	products := strings.Replace(moduletest.Clubs(), "auth:\n  company: {headers: {Authorization: \"Bearer {company.session}\"}}\n",
		`agent:
  settings: {token: {kind: secret, label: Token}}
  check: {get: "{base.url}/api/me", account: {id: id}}
auth:
  company: {headers: {Authorization: "Bearer {company.session}"}}
  agent: {headers: {Authorization: "Bearer {agent.token}"}}
`, 1)
	shop := clubOf(t, "club_shop", products, theClub+"roles:\n  - {name: Ada}\n  - {name: Bob}\n")
	for name, tc := range map[string]struct {
		c, at   *connection.Connection
		setting string
		held    string
		want    []string
	}{
		"nobody has one":           {own, own, "url", "", nil},
		"one that is typed":        {own, own, "url", own.SecretName("token", "ada"), []string{"ada"}},
		"one that is off":          {own, own, "url", own.SecretName("token", "bob"), []string{"bob"}},
		"one that the engine made": {own, own, "url", own.SecretName("hook", "ada"), []string{"ada"}},
		"no address":               {own, own, "country", own.SecretName("token", "ada"), nil},
		"at a product":             {shop, shop.Base, "url", shop.SecretName("token", "ada"), []string{"ada"}},
	} {
		if got := tc.c.KeysAt(tc.at, tc.setting, variables{tc.held: "stored"}.read); !slices.Equal(got, tc.want) {
			t.Errorf("%s: the keys of %q go there, want %q", name, got, tc.want)
		}
	}
}
