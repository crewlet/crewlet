package module

import (
	"errors"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/atlas"
)

// meter is testdata/meter.yaml, with some passages replaced.
func meter(t *testing.T, replace ...string) []byte {
	t.Helper()
	return replaced(t, "testdata/meter.yaml", replace...)
}

// TestADefinitionSaysWhatItsProgramDoes holds that each `by: program` reaches the
// engine, and that a program takes nothing else off the file.
func TestADefinitionSaysWhatItsProgramDoes(t *testing.T) {
	d := mustParse(t, meter(t))
	if d.Program == nil || d.Program.Protocol != 1 || len(d.Program.Reads) != 5 {
		t.Fatalf("the program is %+v", d.Program)
	}
	usage, _ := d.Tool("usage")
	limit, _ := d.Tool("limit")
	if usage.By != ByProgram || usage.Request.Writes || limit.By != ByProgram || !limit.Request.Writes {
		t.Errorf("the tools are %+v and %+v", usage, limit)
	}
	if d.Company.Check == nil || d.Company.Check.By != ByProgram {
		t.Errorf("the company's check is %+v", d.Company.Check)
	}
	if _, org := d.Find("company.org"); org == nil || org.By != ByProgram || org.Secret {
		t.Errorf("the organization is brought by %+v", org)
	}
	if _, session := d.Find("company.session"); session == nil || session.By != ByProgram || !session.Secret {
		t.Errorf("the session is brought by %+v", session)
	}
	if d.Webhook == nil || d.Webhook.Register != ByProgram {
		t.Errorf("the webhook is %+v", d.Webhook)
	}
	if m := d.Webhook.Missed; m == nil || *m != (Missed{Horizon: 72 * time.Hour, Pace: 13 * time.Second}) {
		t.Errorf("what the vendor keeps is %+v", m)
	}
	if m := mustParse(t, meter(t, ", pace: 13s}", "}")).Webhook.Missed; m == nil || m.Pace != time.Second {
		t.Errorf("a file that names no pace has %+v", m)
	}
	// What registers the webhook brings the company's values too, its number at the vendor.
	alone := mustParse(t, meter(t, "  check: {by: program}\n", ""))
	if _, org := alone.Find("company.org"); alone.Company.Check != nil || org == nil || org.By != ByProgram {
		t.Errorf("with the webhook alone the organization is brought by %+v", org)
	}
	project := d.Checks[0]
	if project.By != ByProgram || project.HoldsBy != ByProgram || project.Holds != nil || project.Args[0].Atlas != atlas.KindService ||
		len(project.Fields) != 2 || project.Fields[1].Name != "used" {
		t.Errorf("the check is %+v", project)
	}
	if len(d.Atlas.Parts) != 2 || !d.Atlas.Parts[1].Optional || !slices.Equal(d.Atlas.Owns, []atlas.Kind{atlas.KindDomain}) {
		t.Errorf("the atlas is %+v", d.Atlas)
	}
	if d.Program.AsAgents || !mustParse(t, meter(t, "  protocol: 1\n", "  protocol: 1\n  looks_as: agents\n")).Program.AsAgents {
		t.Error("a program looks as the agents where the file does not say so, or not where it does")
	}
	if d := mustParse(t, tracker(t)); d.Program != nil || d.Webhook.Register != "" || d.Webhook.Missed != nil || d.Webhook.GivesUp != nil {
		t.Errorf("a file without a program has %+v, and %q registers its webhook, whose vendor keeps %+v",
			d.Program, d.Webhook.Register, d.Webhook.Missed)
	}
}

// AN APP THAT STOPS SENDING IS ONE THE FILE TELLS OF, with how long it bears failures and
// what a person does then, and it takes no program: nothing is asked of the app.
func TestAWebhookSaysWhenItsAppGivesUp(t *testing.T) {
	const steps = "    - Under **Webhooks**, add the address with this secret.\n"
	with := func(says string) []byte { return tracker(t, steps, steps+"  gives_up: "+says+"\n") }
	d := mustParse(t, with("{after: 36h, remedy: Open the webhook and press Enable.}"))
	if g := d.Webhook.GivesUp; g == nil || *g != (GivesUp{After: 36 * time.Hour, Remedy: "Open the webhook and press Enable."}) {
		t.Errorf("the app gives up %+v", g)
	}
	for says, want := range map[string]string{
		"{remedy: Switch it on.}":                         `webhook.gives_up needs "after"`,
		"{after: 1h}":                                     `webhook.gives_up needs "remedy"`,
		"{after: 59m, remedy: Switch it on.}":             "webhook.gives_up.after must be between 1h0m0s and 168h0m0s",
		"{after: 169h, remedy: Switch it on.}":            "webhook.gives_up.after must be between 1h0m0s and 168h0m0s",
		"{after: 1h, remedy: \"Switch it on\\nagain.\"}":  "webhook.gives_up.remedy must be one line",
		"{after: 1h, remedy: Switch it on., by: program}": "webhook.gives_up.by is not a key of the format here",
	} {
		if _, err := Parse(with(says)); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("gives_up: %s is refused with %v, want %q", says, err, want)
		}
	}
}

// TestWhatSendingAgainMayBring holds that a program may keep what it learns as it has an
// event sent again, a secret never: the company's where the event was for its address, and an
// agent's where it was for that agent's.
func TestWhatSendingAgainMayBring(t *testing.T) {
	const (
		made  = "    hook: {label: Webhook secret, secret: true, make: token}\n"
		woken = "    woken: {by: program}\n"
		token = "    fresh: {label: Token, secret: true, by: program}\n"

		none = ".by is brought by the program, and nothing it is asked keeps a "
	)
	for _, c := range []struct{ address, company, agent, refused string }{
		{"company", woken, "", ""},
		{"agent", "", woken, ""},
		{"company", "", woken, "agent.keeps.woken" + none + "value of an agent's"},
		{"agent", woken, "", "company.keeps.woken" + none + "value of the company's"},
		{"company", token, "", "company.keeps.fresh" + none + "secret of the company's"},
		{"agent", "", token, "agent.keeps.fresh" + none + "secret of an agent's"},
	} {
		_, err := Parse(meter(t,
			"  check: {by: program}\n", "",
			"  register: {by: program}\n", "  address: "+c.address+"\n  steps: [Add the address with this secret.]\n",
			"  session:\n    headers: {X-Session: \"{company.session}\"}\n", "",
			"    org: {label: Organization, by: program}\n    session: {secret: true, by: program}\n    hook_secret: {secret: true, make: token}\n", made+c.company,
			"\nagent:\n", "\nagent:\n  keeps:\n"+made+c.agent,
			"{company.hook_secret}", "{"+c.address+".hook}"))
		if (err == nil) != (c.refused == "") || err != nil && !strings.Contains(err.Error(), c.refused) {
			t.Errorf("at %s's address the company keeps %q and an agent %q: %v", c.address, c.company, c.agent, err)
		}
	}
}

// TestWhatRegisteringMayBring holds that a program may keep what it learns as it registers an
// address, with a secret that a request of its brings: the company's at its address, an agent's
// at that agent's, whoever made the account, and nothing at one that a person has steps for.
func TestWhatRegisteringMayBring(t *testing.T) {
	const (
		made     = "    hook: {label: Webhook secret, secret: true, make: token}\n"
		brings   = "    number: {by: program}\n    fresh: {label: Token, secret: true, by: program}\n"
		steps    = "  steps: [Add the address with this secret.]\n"
		register = "  register: {by: program}\n"
		both     = "[agent, company]"

		none = ".by is brought by the program, and nothing it is asked keeps a "
	)
	but := func(whose string) string {
		return register + "  steps: {" + whose + ": [Add the address with this secret.]}\n"
	}
	for _, c := range []struct{ address, how, company, agent, refused string }{
		{"company", register, brings, "", ""},
		{"agent", register, "", brings, ""},
		{"company", register, "", brings, "agent.keeps.number" + none + "value of an agent's"},
		{"agent", register, brings, "", "company.keeps.number" + none + "value of the company's"},
		{"company", steps, brings, "", "company.keeps.fresh" + none + "secret of the company's"},
		{"agent", steps, "", brings, "agent.keeps.fresh" + none + "secret of an agent's"},
		{both, register, brings, brings, ""},
		{both, but("company"), "", brings, ""},
		{both, but("company"), brings, "", "company.keeps.number" + none + "value of the company's"},
		{both, but("agent"), brings, "", ""},
		{both, but("agent"), "", brings, "agent.keeps.number" + none + "value of an agent's"},
	} {
		secret := `"{` + c.address + `.hook}"`
		if c.address == both {
			secret = `{agent: "{agent.hook}", company: "{company.hook}"}`
		}
		_, err := Parse(meter(t,
			"  check: {by: program}\n", "",
			"  missed: {by: program, horizon: 72h, pace: 13s}\n", "",
			register, "  address: "+c.address+"\n"+c.how,
			"  session:\n    headers: {X-Session: \"{company.session}\"}\n", "",
			"    org: {label: Organization, by: program}\n    session: {secret: true, by: program}\n    hook_secret: {secret: true, make: token}\n", made+c.company,
			"\nagent:\n", "\nagent:\n  keeps:\n"+made+c.agent,
			`"{company.hook_secret}"`, secret))
		if (err == nil) != (c.refused == "") || err != nil && !strings.Contains(err.Error(), c.refused) {
			t.Errorf("at %s's address, with\n%s\nthe company keeps %q and an agent %q: %v", c.address, c.how, c.company, c.agent, err)
		}
	}
}

// TestAWrongProgramIsRefusedWithItsLine names, for each rule about a program, one
// file that breaks it.
func TestAWrongProgramIsRefusedWithItsLine(t *testing.T) {
	const (
		first   = "    - {post: https://api.meter.example.com/graphql, when: {json.operationName: [Usage, Members]}}\n"
		check   = "  check: {by: program}\n"
		usage   = "    by: program\n    writes: false\n"
		limit   = "    by: program\n    writes: true\n"
		fields  = "    fields: [state, used]\n"
		request = "    post: https://api.meter.example.com/v1/limit\n    json: {most: \"{args.most}\"}\n"
		hook    = "  register: {by: program}\n"
		missed  = "  missed: {by: program, horizon: 72h, pace: 13s}\n"

		looks     = "  protocol: 1\n  looks_as: agents\n"
		token     = "    token: {kind: secret, label: Token}\n"
		ownAuth   = "  agent:\n    headers: {Authorization: \"Bearer {agent.token}\"}\n"
		byProgram = "    by: program\n" + fields
	)
	whole := string(meter(t))
	program := whole[strings.Index(whole, "program:\n"):strings.Index(whole, "company:\n")]
	reads := program[strings.Index(program, "  reads:\n"):]
	reading := whole[strings.Index(whole, "\nchecks:\n"):]
	for name, c := range map[string]struct {
		replace []string
		want    string
	}{
		"no protocol":           {[]string{"  protocol: 1\n", ""}, `needs "protocol"`},
		"a newer protocol":      {[]string{"protocol: 1", "protocol: 2"}, "program.protocol is 2, and this engine speaks 1"},
		"a word for a protocol": {[]string{"protocol: 1", "protocol: one"}, "program.protocol must be the protocol's number, 1"},
		"no protocol at all":    {[]string{"protocol: 1", "protocol: 0"}, "program.protocol must be the protocol's number, 1"},
		"an unknown key":        {[]string{"protocol: 1", "protocol: 1\n  hosts: []"}, "hosts is not a key of the format here"},
		"too many readings":     {[]string{first, strings.Repeat(first, maxReads)}, "and 64 is the most"},

		"no address":                 {[]string{first, "    - {when: {json.operationName: Usage}}\n"}, "needs an address under its method"},
		"two addresses":              {[]string{"{post: https://api.meter.example.com/graphql,", "{post: https://api.meter.example.com/graphql, put: https://api.meter.example.com/graphql,"}, "is a second address"},
		"a get":                      {[]string{"{post: https://api.meter.example.com/graphql", "{get: https://api.meter.example.com/graphql"}, "only reads already"},
		"a query in the address":     {[]string{"https://api.meter.example.com/graphql, when", `"https://api.meter.example.com/graphql?a=1", when`}, "has a query"},
		"half a part of the path":    {[]string{"/v1/*/search", "/v1/a*/search"}, "has a * beside other characters"},
		"a verb before the *":        {[]string{"/v1/*/search", "/v1/search:*"}, "has a * beside other characters"},
		"half a verb":                {[]string{"/v1/*/search", "/v1/*:se*"}, "has a * beside other characters"},
		"a * with an empty verb":     {[]string{"/v1/*/search", "/v1/*:"}, "has a * beside other characters"},
		"a host nobody listed":       {[]string{"https://api.meter.example.com/graphql", "https://elsewhere.example.com/graphql"}, "goes to elsewhere.example.com, which hosts does not list"},
		"an agent's own answer":      {[]string{"https://api.meter.example.com/v1/preview, when", `"https://api.meter.example.com/v1/{agent.handle}", when`}, "{agent.handle}"},
		"a test of a header":         {[]string{"query.dry_run", "header.X-Dry-Run"}, "header.X-Dry-Run, which is no place in a request"},
		"a test of the body's root":  {[]string{"json.operationName", "operationName"}, "operationName, which is no place in a request"},
		"a test of all of the body":  {[]string{"{json.operationName: [Usage, Members]}", "{json: a}"}, "json, which is no place in a request"},
		"a test that passes no word": {[]string{"[Usage, Members]", "{not: Delete}"}, "json.operationName to something else than its values"},
		"a body and a part of it":    {[]string{`body: "{}"`, `body: "{}", when: {json.a: b}`}, "has both body, all that is sent, and when, a part of it"},
		"a test of what is there":    {[]string{"[Usage, Members]", "{present: false}"}, "json.operationName to something else than its values"},
		"a test that nothing passes": {[]string{"[Usage, Members]", `["", Usage]`}, "json.operationName to an empty text, which passes a request that says nothing of it"},

		"a tool of no program":     {[]string{program, ""}, "tools.usage is done by the module's program, and the file has none"},
		"a value of no program":    {[]string{program, ""}, "company.keeps.org.by is done by the module's program, and the file has none"},
		"a check of no program":    {[]string{program, ""}, "company.check is done by the module's program, and the file has none"},
		"a webhook of no program":  {[]string{program, ""}, "webhook.register is done by the module's program, and the file has none"},
		"a webhook of nobody's":    {[]string{hook, "  register: {}\n"}, `webhook.register needs "by"`},
		"a webhook with steps":     {[]string{hook, hook + "  steps: [Add the address.]\n"}, "webhook.register is the program's to do, so nobody has steps to follow"},
		"a mention's lost name":    {[]string{`as: "agent:{handle}", because: The limit`, `as: "@{account}", because: The limit`}, "webhook.events[0].for names an account, and nothing says which one is an agent's"},
		"a mention's lost id":      {[]string{`as: "agent:{handle}", because: The limit`, `as: "<@{id}>", because: The limit`}, "webhook.events[0].for names an account, and nothing says which one is an agent's"},
		"a log of no program":      {[]string{program, ""}, "webhook.missed is done by the module's program, and the file has none"},
		"a log of nobody's":        {[]string{missed, "  missed: {horizon: 72h}\n"}, `webhook.missed needs "by"`},
		"a log of any length":      {[]string{missed, "  missed: {by: program}\n"}, `webhook.missed needs "horizon"`},
		"a log by the day":         {[]string{"horizon: 72h", "horizon: 3d"}, "webhook.missed.horizon must be a length of time such as"},
		"a log longer than ours":   {[]string{"horizon: 72h", "horizon: 169h"}, "webhook.missed.horizon must be between 1h0m0s and 168h0m0s"},
		"a pace of nobody's":       {[]string{"pace: 13s", "pace: 2m"}, "webhook.missed.pace must be between 1s and 1m0s"},
		"a program without a task": {[]string{usage, "    get: https://api.meter.example.com/v1/usage\n", limit, request, check, "", reading, "", hook, "", missed, "", "      fetch: {by: program}\n", ""}, "program is asked nothing"},
		"a value nobody may keep":  {[]string{check, "", hook, "", missed, ""}, "company.keeps.org.by is brought by the program, and nothing it is asked keeps a value of the company's"},
		"an agent's in a check":    {[]string{"\nagent:\n", "\nagent:\n  keeps:\n    id: {by: program}\n"}, "agent.keeps.id.by is brought by the program, and nothing it is asked keeps a value of an agent's"},
		"a check with a request":   {[]string{"check: {by: program}", "check: {by: program, get: https://api.meter.example.com/v1/me}"}, "company.check is the program's"},
		"a check that keeps":       {[]string{"check: {by: program}", "check: {by: program, keeps: {org: id}}"}, "company.check is the program's"},
		"a check that ends":        {[]string{"check: {by: program}", "check: {by: program, expires: ends}"}, "company.check is the program's"},
		"an agent's own request":   {[]string{"\nagent:\n", "\nagent:\n  check: {by: program, get: https://api.meter.example.com/v1/me}\n"}, "agent.check is the program's"},
		"a tool of nobody known":   {[]string{usage, "    by: engine\n    writes: false\n"}, `by is "engine"`},
		"a tool that keeps quiet":  {[]string{usage, "    by: program\n"}, "tools.usage needs writes: true or false"},
		"a tool with a request":    {[]string{usage, "    by: program\n    get: https://api.meter.example.com/v1/usage\n"}, "tools.usage has a request of its own"},
		"a tool with an answer":    {[]string{usage, usage + "    answer: {used: used}\n"}, "tools.usage picks parts of an answer"},
		"a value made and brought": {[]string{"session: {secret: true, by: program}", "session: {secret: true, make: token, by: program}"}, "company.keeps.session is brought by the program, so nothing makes it"},
		"an idle secret":           {[]string{`X-Admin: "{company.admin_key}"`, "X-Admin: none"}, "admin_key"},

		"a check with a request of its own": {[]string{fields, fields + "    get: https://api.meter.example.com/v1/p\n"}, "checks.project is the program's"},
		"a check that says pending":         {[]string{fields, fields + "    pending: {state: new}\n"}, "checks.project is the program's"},
		"a check with paths":                {[]string{fields, "    fields: {state: state}\n"}, "checks.project.fields must be a list"},
		"a field twice":                     {[]string{fields, "    fields: [state, used, state]\n"}, "checks.project.fields[2] is here twice"},
		"a field of no name":                {[]string{fields, "    fields: [state, used, In use]\n"}, "checks.project.fields[2] must be a name"},
		"a yes with a request":              {[]string{"holds: {by: program}", "holds: {by: program, get: https://api.meter.example.com/v1/p}"}, "checks.project.holds is the program's"},
		"an argument from nowhere":          {[]string{"{atlas: service}", "{}"}, "checks.project.args.project.from needs setting, atlas or both"},
		"an argument of no part":            {[]string{"{atlas: service}", "{atlas: bucket}"}, "no part of atlas.parts holds any"},
		"a part of nobody's":                {[]string{"    projects:\n      by: program\n", "    projects:\n"}, "atlas.parts.projects needs \"by\""},
		"a part that holds nothing":         {[]string{"      holds: [{kind: service}, {kind: domain}]\n", ""}, "atlas.parts.projects needs \"holds\""},
		"two parts, one kind":               {[]string{"{kind: monitor}", "{kind: service}"}, "atlas.parts.alerts.holds[0] holds service a second time"},
		"one part, one kind twice":          {[]string{"{kind: domain}]", "{kind: service}]"}, "atlas.parts.projects.holds[1] holds service a second time"},
		"two parts, one relation":           {[]string{"{kind: domain}]", "{kind: domain}, {relation: monitored_by, from: [host, service]}]"}, "atlas.parts.alerts.holds[1] holds monitored_by a second time"},
		"two parts, one relation to one":    {[]string{"{kind: domain}]", "{kind: domain}, {relation: monitored_by, from: service, to: [vendor_account, monitor]}]"}, "atlas.parts.alerts.holds[1] holds monitored_by a second time"},
		"a kind and where it goes":          {[]string{"{relation: monitored_by, from: service, to: monitor}", "{kind: host, to: monitor}"}, "not both"},
		"a target alone":                    {[]string{"{relation: monitored_by, from: service, to: monitor}", "{to: monitor}"}, "needs a relation together with what it is from"},
		"a relation from nothing":           {[]string{"{relation: monitored_by, from: service, to: monitor}", "{relation: monitored_by}"}, "needs a relation together with what it is from"},
		"a kind and a relation":             {[]string{"{relation: monitored_by, from: service, to: monitor}", "{kind: host, relation: monitored_by, from: service}"}, "not both"},
		"one kind, under and whole":         {[]string{"{kind: domain}]", "{kind: domain}, {kind: monitor, under: alert}]"}, "atlas.parts.alerts.holds[0] holds monitor a second time"},
		"one kind, under one name twice":    {[]string{"{kind: domain}]", "{kind: domain}, {kind: host, under: vm}, {kind: host, under: vm}]"}, "atlas.parts.projects.holds[3] holds host a second time"},
		"under two names":                   {[]string{"{kind: monitor}", "{kind: monitor, under: alert/eu}"}, "under must be the part of a key after the vendor's name"},
		"under, without a vendor's key":     {[]string{"{kind: domain}]", "{kind: domain, under: eu}]"}, "has an under, which only a pipeline can have, and a kind with the vendor's name in its key"},
		"a repository under a name":         {[]string{"{kind: domain}]", "{kind: repository, under: eu}]"}, "has an under, which only a pipeline can have"},
		"an account under a name":           {[]string{"{kind: domain}]", "{kind: vendor_account, under: eu}]"}, "has an under, which only a pipeline can have"},
		"a relation under a name":           {[]string{"from: service, to: monitor}", "from: service, under: alert}"}, "has an under, which only a pipeline can have"},
		"a pipeline under more than a word": {[]string{"{kind: domain}]", "{kind: pipeline, under: \"workflow:ci\"}]"}, "has an under with a colon"},
		"a part that does one thing twice":  {[]string{"      optional: true\n", "      optional: true\n      does: [monitoring, monitoring]\n"}, "atlas.parts.alerts.does[1] is here twice"},
		"a part that does what nobody does": {[]string{"      optional: true\n", "      optional: true\n      does: alarms\n"}, "atlas.parts.alerts.does is \"alarms\": choose"},
		"what the engine declares":          {[]string{"{kind: monitor}", "{kind: model_provider}"}, "is \"model_provider\": choose"},
		"a name nobody holds":               {[]string{"owns: domain", "owns: hostname"}, "atlas.owns has hostname, and no part holds any"},
		"a thing nobody owns by a name":     {[]string{"owns: domain", "owns: service"}, "atlas.owns is \"service\": choose"},

		"an address of no reading": {[]string{reads, "  reads: https://api.meter.example.com/graphql\n"}, "program.reads"},

		"looking as nobody known":     {[]string{"  protocol: 1\n", "  protocol: 1\n  looks_as: company\n"}, "program.looks_as is \"company\": choose"},
		"looking as agents of nobody": {[]string{"  protocol: 1\n", looks, "\nagent:\n  settings:\n    token: {kind: secret, label: Token}\n", "", ownAuth, ""}, "program.looks_as is with accounts that nobody has"},
		"looking at nothing":          {[]string{"  protocol: 1\n", looks, reading, ""}, "program.looks_as is how it looks at things for the atlas, for a check, for what an agent can be given, for the accounts to spend in, for a tracker's projects and for the company's pages, and it does none of these"},
		"looking for the levels too":  {[]string{"  protocol: 1\n", looks, token, token + "  access: {levels: program}\n"}, "program.looks_as can't be agents where the program lists the levels"},
		"a yes of the company's":      {[]string{"  protocol: 1\n", looks, "    holds: {by: program}\n", ""}, "checks.project is made by the program or has its holds by it, and the other is a request of the company's"},
		"a yes to the company's":      {[]string{"  protocol: 1\n", looks, byProgram, "    get: https://api.meter.example.com/v1/projects/{args.project}\n    fields: {state: state, used: used}\n"}, "checks.project is made by the program or has its holds by it"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := Parse(meter(t, c.replace...))
			invalid, ok := errors.AsType[*Invalid](err)
			if !ok {
				t.Fatalf("was not refused: %v", err)
			}
			at := slices.IndexFunc(invalid.Problems, func(p Problem) bool { return strings.Contains(p.String(), c.want) })
			if at < 0 {
				t.Fatalf("was refused with other words than %q:\n%v", c.want, err)
			}
			if invalid.Problems[at].Line == 0 {
				t.Errorf("names no line: %s", invalid.Problems[at])
			}
		})
	}
}

// TestASignatureOfTheProgramsAloneMayLackItsValue holds that a module can ask for a
// second key nobody has to give, where only its program signs with it: the program hears
// whether there is one. A request the file writes itself would go out without.
func TestASignatureOfTheProgramsAloneMayLackItsValue(t *testing.T) {
	const (
		key    = "    admin_key: {kind: secret, label: Admin key}\n"
		signer = "auth:\n"
		usage  = "    by: program\n    writes: false\n"
	)
	second := []string{
		key, key + "    read_key: {kind: secret, label: Read key, optional: true}\n",
		signer, signer + "  reader:\n    headers: {Authorization: \"Bearer {company.read_key}\"}\n",
	}
	mustParse(t, meter(t, second...))
	_, err := Parse(meter(t, append(second, usage, "    get: https://api.meter.example.com/v1/usage\n    as: reader\n")...))
	if want := "names {company.read_key}, which may have no value, where one is needed"; err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("a request of the file's own is refused with %v, want %q", err, want)
	}
}

// company answers a definition's places from what it holds.
func company(d *Definition, answers map[string]any) Values {
	return func(place string) (any, bool, error) {
		return d.Value(place, func(place string) (any, bool, error) { v, ok := answers[place]; return v, ok, nil })
	}
}

// TestARequestNobodyListedMayChangeSomething holds which of a program's requests
// the engine sends for a question that only looks. A mistake here lets a preview
// change a company's account.
func TestARequestNobodyListedMayChangeSomething(t *testing.T) {
	const api, eu = "https://api.meter.example.com", "https://eu.meter.example.com"
	d := mustParse(t, meter(t))
	for name, c := range map[string]struct {
		method, url, body string
		writes            bool
	}{
		"a get":                         {"GET", api + "/graphql", "", false},
		"a head":                        {"HEAD", api + "/anything", "", false},
		"a post":                        {"POST", api + "/v1/limits", "{}", true},
		"a delete":                      {"DELETE", api + "/graphql", `{"operationName":"Usage"}`, true},
		"a listed operation":            {"POST", api + "/graphql", `{"operationName":"Usage","query":"…"}`, false},
		"the other one":                 {"POST", api + "/graphql", `{"operationName":"Members"}`, false},
		"the usual port, written":       {"POST", "https://API.meter.example.com:443/graphql", `{"operationName":"Members"}`, false},
		"another operation":             {"POST", api + "/graphql", `{"operationName":"Remove"}`, true},
		"no operation":                  {"POST", api + "/graphql", `{"query":"mutation {…}"}`, true},
		"an operation told twice":       {"POST", api + "/graphql", `{"operationName":"Remove","operationName":"Usage"}`, true},
		"two bodies in one":             {"POST", api + "/graphql", `{"operationName":"Usage"}{"operationName":"Remove"}`, true},
		"another port":                  {"POST", api + ":8443/graphql", `{"operationName":"Usage"}`, true},
		"without TLS":                   {"POST", "http://api.meter.example.com/graphql", `{"operationName":"Usage"}`, true},
		"any one part of the path":      {"POST", eu + "/v1/projects/search", "", false},
		"two parts for the one":         {"POST", eu + "/v1/projects/7/search", "", true},
		"no part for the one":           {"POST", eu + "/v1//search", "", true},
		"a longer address":              {"POST", eu + "/v1/projects/search/7", "", true},
		"any one with the verb":         {"POST", eu + "/v1/meters/7:query", "", false},
		"another verb":                  {"POST", eu + "/v1/meters/7:delete", "", true},
		"a verb behind another":         {"POST", eu + "/v1/meters/7:delete:query", "", true},
		"no name before the verb":       {"POST", eu + "/v1/meters/:query", "", true},
		"more behind the verb":          {"POST", eu + "/v1/meters/7:query/all", "", true},
		"no verb":                       {"POST", eu + "/v1/meters/7", "", true},
		"the other region":              {"POST", "https://us.meter.example.com/v1/projects/search", "", true},
		"a listed query and form":       {"PUT", api + "/v1/preview?dry_run=true", "mode=plan", false},
		"without the query":             {"PUT", api + "/v1/preview", "mode=plan", true},
		"with the query twice":          {"PUT", api + "/v1/preview?dry_run=true&dry_run=false", "mode=plan", true},
		"with the form's field twice":   {"PUT", api + "/v1/preview?dry_run=true", "mode=plan&mode=apply", true},
		"with another form":             {"PUT", api + "/v1/preview?dry_run=true", "mode=apply", true},
		"the body to the letter":        {"DELETE", api + "/v1/projects/0", `{}`, false},
		"another body":                  {"DELETE", api + "/v1/projects/0", `{"force":true}`, true},
		"no body":                       {"DELETE", api + "/v1/projects/0", "", true},
		"that body elsewhere":           {"DELETE", api + "/v1/projects/7", `{}`, true},
		"with the form's field in JSON": {"PUT", api + "/v1/preview?dry_run=true", `{"mode":"plan"}`, true},
	} {
		t.Run(name, func(t *testing.T) {
			u, err := url.Parse(c.url)
			if err != nil {
				t.Fatal(err)
			}
			if got := d.Writes(Sent{Method: c.method, URL: u, Body: []byte(c.body)}, company(d, nil)); got != c.writes {
				t.Errorf("may change something: %v, want %v", got, c.writes)
			}
		})
	}
	at, _ := url.Parse(api)
	if d := mustParse(t, tracker(t)); !d.Writes(Sent{Method: "POST", URL: at}, company(d, nil)) {
		t.Error("a post is no write where the file has no program")
	}
}

// TestAProgramReachesTheDefinitionsHostsAlone holds that no request of a program's
// goes to a host the file doesn't list, and which client a listed one takes.
func TestAProgramReachesTheDefinitionsHostsAlone(t *testing.T) {
	d := mustParse(t, meter(t))
	answers := map[string]any{"company.own": "https://meter.internal:8443/api"}
	for address, want := range map[string]struct{ reaches, given bool }{
		"https://api.meter.example.com/any/thing?a=1": {true, false},
		"https://eu.meter.example.com/v1":             {true, false},
		"https://us.meter.example.com/v1":             {false, false},
		"https://meter.example.com/":                  {false, false},
		"https://api.meter.example.com.evil.example/": {false, false},
		"http://api.meter.example.com/":               {false, false},
		"https://api.meter.example.com:8443/":         {false, false},
		"https://meter.internal:8443/elsewhere":       {true, true},
		"https://meter.internal/elsewhere":            {false, false},
		"http://meter.internal:8443/api":              {false, false},
	} {
		u, err := url.Parse(address)
		if err != nil {
			t.Fatal(err)
		}
		reaches, given, err := d.Reaches(u, company(d, answers))
		if err != nil || reaches != want.reaches || given != want.given {
			t.Errorf("%s: reaches %v, given %v, %v; want %+v", address, reaches, given, err, want)
		}
		if reaches, given, err := d.Reaches(u, company(d, nil)); want.given && (reaches || given || err != nil) {
			t.Errorf("%s is reached before anybody gave it: %v, %v", address, reaches, err)
		}
	}
	// AN ANSWER IN A HOST'S NAME IS PART OF IT and never ends it.
	const own = "  - \"{company.own}\"\n"
	named := mustParse(t, meter(t, own, own+"  - \"{company.team}.meter.example.com\"\n",
		"    admin_key: {", "    team: {kind: text, label: Team, shape: {pattern: \".+\", says: a name}}\n    admin_key: {"))
	for team, reached := range map[string]bool{"acme": true, "evil.example/x": false, "evil.example?x": false, "evil.example:443/": false} {
		u, err := url.Parse("https://" + team + ".meter.example.com/v1")
		if err != nil {
			t.Fatal(err)
		}
		if reaches, _, err := named.Reaches(u, company(named, map[string]any{"company.team": team})); reaches != reached || (err == nil) != reached {
			t.Errorf("with the team %q a request to %s is let through: %t, %v", team, u.Host, reaches, err)
		}
	}
	away := errors.New("the store is away")
	u, _ := url.Parse("https://meter.internal:8443/api")
	if _, _, err := d.Reaches(u, func(string) (any, bool, error) { return nil, false, away }); !errors.Is(err, away) {
		t.Errorf("a store that gives no answer reads as %v", err)
	}
}

// TestADefaultIsTheAuthorsAddress holds that a setting's default is no address a person
// of the company gave, however it is written there, and that any other answer is.
func TestADefaultIsTheAuthorsAddress(t *testing.T) {
	d := mustParse(t, meter(t, "own server, optional: true}", "own server, default: \"https://site.example.com/meter\"}"))
	own := d.Hosts[slices.IndexFunc(d.Hosts, func(h Host) bool { return h.String() == "{company.own}" })]
	for answer, theirs := range map[string]bool{
		"": false, "https://site.example.com/meter": false, "https://Site.example.com/meter/": false,
		"https://site.internal/meter": true, "http://site.example.com/meter": true, "https://site.example.com:8443/meter": true,
	} {
		values := company(d, map[string]any{"company.own": answer})
		if got, err := d.Theirs(own.Template, values); err != nil || got != theirs {
			t.Errorf("the answer %q is theirs: %v, %v; want %v", answer, got, err, theirs)
		}
		address, err := own.Base(values)
		if err != nil {
			t.Fatal(err)
		}
		u, err := url.Parse(address + "/api")
		if err != nil {
			t.Fatal(err)
		}
		if reaches, given, err := d.Reaches(u, values); err != nil || !reaches || given != theirs {
			t.Errorf("%s: reaches %v, given %v, %v; want given %v", u, reaches, given, err, theirs)
		}
	}
	if _, err := d.Theirs(own.Template, company(d, map[string]any{"company.own": "site"})); err == nil {
		t.Error("an answer that is no address is somebody's")
	}
}

// TestPartsShareAKind holds that parts with one kind each hold the entries under their
// own name, and that nothing else of the kind is anybody's.
func TestPartsShareAKind(t *testing.T) {
	a := mustParse(t, meter(t, "{kind: domain}]", "{kind: domain}, {kind: workload, under: jobs}]", "{kind: monitor}", "{kind: monitor}, {kind: workload, under: sites}")).Atlas
	for key, want := range map[string]string{
		"meter/jobs/shop": "projects", "meter/jobs/eu/shop": "projects", "meter/sites/shop": "alerts",
		"meter/jobs": "", "meter/jobsite/shop": "", "meter/shop/jobs": "",
	} {
		got := ""
		if p := a.PartOf(atlas.Claim{Subject: atlas.MustRef(atlas.KindWorkload, key)}); p != nil {
			got = p.Name
		}
		if got != want {
			t.Errorf("%s is part %q's, want %q", key, got, want)
		}
	}
	// A pipeline has none either. What its name begins with is a word, or all of it.
	a = mustParse(t, meter(t, "{kind: domain}]", "{under: workflow, kind: pipeline}]", "{kind: monitor}", "{kind: monitor}, {kind: pipeline, under: pipeline}", "  owns: domain\n", "")).Atlas
	for key, want := range map[string]string{
		"github.com/acme/shop#workflow:ci.yml": "projects", "github.com/acme/shop#pipeline": "alerts", "github.com/acme/shop#pipeline:eu": "alerts",
		"github.com/acme/shop#workflows": "", "github.com/acme/workflow#ci": "",
	} {
		got := ""
		if p := a.PartOf(atlas.Claim{Subject: atlas.MustRef(atlas.KindPipeline, key)}); p != nil {
			got = p.Name
		}
		if got != want {
			t.Errorf("%s is part %q's, want %q", key, got, want)
		}
	}
	// A server that only its address names has no vendor in its key.
	a = mustParse(t, meter(t, "{kind: domain}]", "{kind: domain}, {kind: host, under: vm}]", "{kind: monitor}", "{kind: monitor}, {kind: host, under: addr}")).Atlas
	for key, want := range map[string]string{"meter/vm/7": "projects", "addr/192.0.2.7": "alerts"} {
		if p := a.PartOf(atlas.Claim{Subject: atlas.MustRef(atlas.KindHost, key)}); p == nil || p.Name != want {
			t.Errorf("%s is part %v's, want %q", key, p, want)
		}
	}
}

// TestAModuleTellsOfItsOwnAlone holds a program's entries to its vendor's: what has no
// vendor in its key is everybody's, and what the engine names is the engine's.
func TestAModuleTellsOfItsOwnAlone(t *testing.T) {
	d := mustParse(t, meter(t))
	for _, c := range []struct {
		kind   atlas.Kind
		key    string
		tells  bool
		called string
	}{
		{atlas.KindMonitor, "meter/alert/17", true, "17"},
		{atlas.KindBucket, "meter/logs", true, "logs"},
		{atlas.KindBucket, "s3/logs", true, "s3/logs"},
		{atlas.KindBucket, "crewlet/objects", false, ""},
		{atlas.KindQueue, "s3/logs", false, ""},
		{atlas.KindAccount, "meter/acme", true, "acme"},
		{atlas.KindDatastore, "meter/db/eu/main", true, "eu/main"},
		{atlas.KindMonitor, "datadog/monitor/17", false, ""},
		{atlas.KindAccount, "aws/123456789012", false, ""},
		{atlas.KindCertificate, "aws/c1", false, ""},
		{atlas.KindService, "shop", true, "shop"},
		{atlas.KindDomain, "example.com", true, "example.com"},
		{atlas.KindRepository, "github.com/acme/shop", true, "acme/shop"},
		{atlas.KindRepository, "gitlet/shop", false, ""},
		{atlas.KindHost, "addr/192.0.2.7", true, "addr/192.0.2.7"},
		{atlas.KindHost, "ssh/web", false, ""},
		{atlas.KindQueue, "crewlet/broker", false, ""},
		{atlas.KindModel, "llm/main", false, ""},
	} {
		r := atlas.MustRef(c.kind, c.key)
		if err := d.Tells(r); (err == nil) != c.tells {
			t.Errorf("%s: tells of it: %v, want %v", r, err, c.tells)
		} else if called := d.Called(r); c.tells && called != c.called {
			t.Errorf("%s is called %q, want %q", r, called, c.called)
		}
	}
}

// TestAPersonIsSentWhereTheDefinitionSays holds that a trip leads to a host the module
// sends requests to or to one of its pages', and nowhere else: whoever sets out signs in
// there as themselves.
func TestAPersonIsSentWhereTheDefinitionSays(t *testing.T) {
	d := mustParse(t, append(meter(t), metersPages...))
	answers := map[string]any{"company.own": "https://meter.internal:8443/api", "company.region": "eu"}
	for address, want := range map[string]bool{
		"https://api.meter.example.com/oauth/authorize?scope=a": true, // sends requests there
		"https://app.meter.example.com/apps/new":                true, // a page's
		"https://meter.internal:8443/admin/apps":                true, // what the company gave
		"https://app.meter.example.com.evil.example/":           false,
		"https://evil.example/app.meter.example.com":            false,
		"https://app.meter.example.com@evil.example/":           false,
		"http://app.meter.example.com/apps/new":                 false,
		"https://app.meter.example.com:8443/apps/new":           false,
	} {
		u, err := url.Parse(address)
		if err != nil {
			t.Fatal(err)
		}
		if leads, err := d.Leads(u, company(d, answers)); err != nil || leads != want {
			t.Errorf("a trip to %s is let through: %v, %v", address, leads, err)
		}
	}
	away := errors.New("the store is away")
	u, _ := url.Parse("https://meter.internal:8443/admin")
	if _, err := d.Leads(u, func(string) (any, bool, error) { return nil, false, away }); !errors.Is(err, away) {
		t.Errorf("a store that gives no answer reads as %v", err)
	}
}
