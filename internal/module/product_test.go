package module_test

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/module"
	"github.com/crewlet/crewlet/internal/module/moduletest"
)

// suite is the made-up module with products, its files changed by pairs of an old text and
// a new one, each beside the file it is in: "" for the module's own.
func suite(t *testing.T, changes ...[3]string) (*module.Definition, error) {
	t.Helper()
	file, products := moduletest.Unbundled(moduletest.Suite())
	own := string(file)
	for _, c := range changes {
		text := own
		if c[0] != "" {
			text = string(products[c[0]])
		}
		if c[1] != "" && strings.Count(text, c[1]) != 1 {
			t.Fatalf("%q stands %d times in %q", c[1], strings.Count(text, c[1]), c[0])
		}
		now := strings.Replace(text, c[1], c[2], 1)
		switch {
		case c[1] == "" && c[2] == "":
			delete(products, c[0])
		case c[0] == "":
			own = now
		default:
			products[c[0]] = []byte(now)
		}
	}
	return module.ParseAll([]byte(own), products)
}

// A PRODUCT IS A DEFINITION LIKE ANY OTHER, of the module's version and program, whose
// places reach what the company gave the module.
func TestAProductIsReadWithItsModule(t *testing.T) {
	t.Parallel()
	d, err := suite(t)
	if err != nil {
		t.Fatal(err)
	}
	mail, ads := d.Product("suite_mail"), d.Product("suite_ads")
	if len(d.Products) != 2 || d.Products[0] != mail || d.Products[1] != ads || d.Product("suite") != nil || d.Product("") != nil {
		t.Fatalf("the products are %v", d.Products)
	}
	if mail.Name != "suite_mail" || mail.Title != "Acme Mail" || mail.Version != d.Version || mail.Module() != d || d.Module() != d {
		t.Errorf("a product is %s %s, %q, of %s", mail.Name, mail.Version, mail.Title, mail.Module().Name)
	}
	if of, own := mail.Ref(), d.Ref(); of != (module.Ref{Installed: "suite", Product: "suite_mail"}) || own != (module.Ref{Installed: "suite"}) {
		t.Errorf("a connection to a product is to %+v, one to its module to %+v", of, own)
	}
	if mail.Program == nil || mail.Program.Protocol != d.Program.Protocol || len(mail.Program.Reads) != 1 || len(d.Program.Reads) != 0 {
		t.Errorf("a product's part of the program is %+v", mail.Program)
	}
	if ads.Program != nil {
		t.Errorf("a product that nothing is asked for has a program: %+v", ads.Program)
	}
	if issued, all, _ := mail.Issued("base.session"); issued == nil || all != "base.session" || !mail.Secret("base.session") {
		t.Error("the company's session is no credential to a product")
	}
	if s, _ := d.Find("base.account"); s != nil {
		t.Error("the module's own file has a base")
	}
	answers := func(of map[string]any) module.Values {
		return func(place string) (any, bool, error) {
			v, ok := of[place]
			return v, ok, nil
		}
	}
	for region, want := range map[string]string{"": "https://mail-eu.suite.example.com", "us": "https://mail-us.suite.example.com"} {
		stored := map[string]any{}
		if region != "" {
			stored["base.region"] = region
		}
		values := module.Values(func(place string) (any, bool, error) { return mail.Value(place, answers(stored)) })
		if address, err := mail.Hosts[0].Base(values); err != nil || address != want {
			t.Errorf("with the region %q a product goes to %q, %v; want %s", region, address, err, want)
		}
	}
}

// A PRODUCT THAT SAYS NOTHING OF PEOPLE GOES BY ITS MODULE'S, whose account a person has
// once for all of them, and one that says so has its own. A module's own people are of use
// where a product's events name them.
//
// Mutations: give the product none; ask only the module's own events.
func TestAProductGoesByItsModulesPeople(t *testing.T) {
	t.Parallel()
	const (
		program = "program:\n  protocol: 1\n"
		theirs  = "people: {label: Acme ID}\n"
		title   = "title: Acme Mail\n"
		says    = "  mention: \"@{id}\"\n"
		hook    = "webhook:\n  steps: [Add the address.]\n  proof: {kind: token, header: X-Token, secret: \"{company.hook}\"}\n" +
			"  id: id\n  events:\n    - {when: {type: mail}, did: Somebody wrote, do: Answer., for: {account: to, because: It is to you}, about: to, by: from}\n"
	)
	keeps := [3]string{"suite_mail", "\ncompany:\n", "\ncompany:\n  keeps: {hook: {secret: true, make: token}}\n"}
	d, err := suite(t, [3]string{"", program, program + theirs}, [3]string{"suite_mail", title, title + hook}, keeps)
	if err != nil {
		t.Fatalf("people whom a product's events name: %v", err)
	}
	mail := d.Product("suite_mail")
	if mail.People != nil || mail.KnowsPeople() != d.People || d.KnowsPeople() != d.People || d.People.Label != "Acme ID" {
		t.Errorf("the product knows people as %+v, and its module as %+v", mail.KnowsPeople(), d.KnowsPeople())
	}
	d, err = suite(t, [3]string{"", program, program + "people:\n  label: Acme ID\n" + says},
		[3]string{"suite_mail", title, title + "people:\n  label: Mailbox\n" + says})
	if err != nil {
		t.Fatal(err)
	}
	if mail, ads := d.Product("suite_mail"), d.Product("suite_ads"); mail.KnowsPeople().Label != "Mailbox" || ads.KnowsPeople().Label != "Acme ID" {
		t.Errorf("mail knows people by %+v, and ads by %+v", mail.KnowsPeople(), ads.KnowsPeople())
	}
	for name, own := range map[string]string{"nobody names them": "", "a product names its own": "people: {label: Mailbox}\n" + hook} {
		changes := [][3]string{{"", program, program + theirs}}
		if own != "" {
			changes = append(changes, [3]string{"suite_mail", title, title + own}, keeps)
		}
		if _, err := suite(t, changes...); err == nil || !strings.Contains(err.Error(), "people asks each person for an account, and nothing uses it") {
			t.Errorf("%s: %v", name, err)
		}
	}
	if none, err := suite(t); err != nil || none.Product("suite_mail").KnowsPeople() != nil {
		t.Errorf("where neither says anything, a product knows people as %+v (%v)", none.Product("suite_mail").KnowsPeople(), err)
	}
}

// WHAT IS WRONG IS SAID WITH ITS FILE, since a module's author has several open.
func TestAWrongProductIsRefusedWhereItStands(t *testing.T) {
	t.Parallel()
	const (
		mail, ads = "suite_mail", "suite_ads"
		products  = "products: [suite_mail, suite_ads]"
		theirs    = "    headers: {X-Account: \"{base.account}\", Authorization: \"Bearer {agent.token}\"}\n"
		program   = "program:\n  protocol: 1\n"
		reads     = "program:\n  reads:\n    - {post: \"https://mail-{base.region.host}.suite.example.com/v1/search\"}\n"
	)
	for name, c := range map[string]struct {
		changes [][3]string
		want    []string
	}{
		"no file":            {[][3]string{{mail, "", ""}}, []string{"line 9: products[0] is a product, and the package holds no products/suite_mail.yaml"}},
		"a file of nobody's": {[][3]string{{"", products, "products: [suite_mail]"}}, []string{`lists no product "suite_ads", and the package holds products/suite_ads.yaml`}},
		"its module's name":  {[][3]string{{"", products, "products: [suite, suite_mail, suite_ads]"}}, []string{"line 9: products[0] is the module's own name"}},
		"a file by that name too": {[][3]string{{"", products, "products: [suite, suite_mail, suite_ads]"}, {"suite", "", "title: Acme\n"}}, []string{
			"line 9: products[0] is the module's own name"}},
		"a product twice":       {[][3]string{{"", products, "products: [suite_mail, suite_ads, suite_mail]"}}, []string{"line 9: products[2] is a product already"}},
		"no name":               {[][3]string{{"", products, "products: [suite-mail, suite_mail, suite_ads]"}}, []string{"line 9: products[0] must be small letters"}},
		"no products":           {[][3]string{{"", products, "products: []"}}, []string{"line 9: products is an empty list", `lists no product "suite_ads"`, `lists no product "suite_mail"`}},
		"no YAML":               {[][3]string{{ads, "title: Acme Ads", "title: [Acme Ads"}}, []string{"products/suite_ads.yaml: "}},
		"a version of its own":  {[][3]string{{ads, "title: Acme Ads\n", "title: Acme Ads\nversion: 2.0.0\n"}}, []string{"products/suite_ads.yaml: line 4: version is not a key of the format here"}},
		"a protocol of its own": {[][3]string{{mail, "program:\n", "program:\n  protocol: 1\n"}}, []string{"products/suite_mail.yaml: line 9: program.protocol is not a key of the format here"}},
		"no title":              {[][3]string{{ads, "title: Acme Ads\n", ""}}, []string{`products/suite_ads.yaml: line 3: needs "title"`}},
		"a program nobody has": {[][3]string{{"", program, ""}}, []string{
			"products/suite_mail.yaml: line 9: program is of the module's program, and it has none: add program to module.yaml"}},
		"what a program does that nobody has": {[][3]string{{"", program, ""}, {mail, reads, ""}}, []string{"company.check", "agent.keeps.token",
			"is done by the module's program, and it has none: add program to module.yaml, with its protocol"}},
		"an answer nobody uses": {[][3]string{{ads, "\nagent:\n", "\ncompany:\n  settings: {customer: {kind: text, label: Customer}}\n\nagent:\n"}}, []string{
			"products/suite_ads.yaml: line 9: company.settings.customer is asked for, and nothing uses it"}},
		"a base in the module's own file": {[][3]string{{"", "accounts/{company.account}", "accounts/{base.account}"}}, []string{"names {base.account}"}},
		"nothing the module has":          {[][3]string{{ads, theirs, "    headers: {X-Account: \"{base.acount}\", Authorization: \"Bearer {agent.token}\"}\n"}}, []string{"products/suite_ads.yaml: line 17: auth.agent.headers.X-Account names {base.acount}, which nothing here fills"}},
		"an agent of the module's":        {[][3]string{{ads, "costs/{args.month}", "costs/{args.month}/{base.agent}"}}, []string{"products/suite_ads.yaml: line 23: tools.spent.get names {base.agent}, which nothing here fills"}},
		"its key in an address":           {[][3]string{{ads, "costs/{args.month}", "costs/{args.month}/{base.key}"}}, []string{"holds {base.key}, a secret, where one may not stand"}},
		"its key in an agent's box":       {[][3]string{{ads, "\nagent:\n", "\nagent:\n  box: {env: {ADS_KEY: \"{base.key}\"}}\n"}}, []string{"puts {base.key} in an agent's box"}},
		"the module's host": {[][3]string{{ads, "https://ads.suite.example.com/v1/me", "https://api.suite.example.com/v1/me"}}, []string{
			"products/suite_ads.yaml: line 12: agent.check goes to api.suite.example.com, which hosts does not list"}},
		"a secret nobody uses": {[][3]string{{mail, "Bearer {base.session}", "Bearer {base.key}"}}, []string{"company.keeps.session is kept, and nothing uses it"}},
		"a server that rests on nothing": {[][3]string{{ads, "\nagent:\n", "\nagent:\n  servers: {ads: {url: \"https://ads.suite.example.com/mcp\", only: {base.acount: x}}}\n"}}, []string{
			"or the module's own as base.<name>"}},
	} {
		_, err := suite(t, c.changes...)
		for _, want := range c.want {
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Errorf("%s: want %q in\n%v", name, want, err)
			}
		}
		if err != nil && len(strings.Split(err.Error(), "\n")) > len(c.want)+1 {
			t.Errorf("%s says more than what is wrong:\n%v", name, err)
		}
	}
	var many []string
	all := map[string][]byte{}
	_, files := moduletest.Unbundled(moduletest.Suite())
	for i := range module.MaxProducts + 1 {
		many = append(many, fmt.Sprintf("p%d", i))
		all[many[i]] = files[ads]
	}
	own, _ := moduletest.Unbundled(moduletest.Suite())
	list := func(n int) []byte {
		return []byte(strings.NewReplacer(products, "products: ["+strings.Join(many[:n], ", ")+"]", "    session:\n", "    other: {label: Other}\n    session:\n").Replace(string(own)))
	}
	if _, err := module.ParseAll(list(module.MaxProducts+1), all); err == nil || !strings.Contains(err.Error(), "is the most") {
		t.Errorf("%d products: %v", module.MaxProducts+1, err)
	}
	if got := slices.Sorted(maps.Keys(files)); !slices.Equal(got, []string{ads, mail}) {
		t.Errorf("the suite's products are %v", got)
	}
}
