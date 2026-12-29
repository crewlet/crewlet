package config_test

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/email"
	"github.com/crewlet/crewlet/internal/sourcetree"
)

// emailCompany is a company with email on and everything it runs with, and nothing else.
const emailCompany = `name: Acme
email:
  enabled: true
  domain: agents.example.com
  server_name: mx.agents.example.com
  contact: https://example.com/contact
  postmaster: maya
  checks:
    model: big
    second_model: other
providers:
  llm:
    big: {model: sonnet}
    other: {harness: pi, model: maker/large}
  sandbox:
    default_run_in: container
    local: {image: ghcr.io/example/box:1}
roles:
  - {name: Maya, llm: big}
`

// notYet is the refusal of email itself, by a version that can't run it.
const notYet = "this version of Crewlet can't run email yet"

// emailProblems is what doc is refused for, but for the refusal of email itself, which
// has to be the last of a document that turns email on and of no other.
func emailProblems(t *testing.T, doc string) []config.Problem {
	t.Helper()
	company := parsed(t, doc)
	problems := config.Problems(company.Validate())
	at := slices.IndexFunc(problems, func(p config.Problem) bool { return strings.Contains(p.Message, notYet) })
	if !company.Email.Enabled || config.EmailRuns() {
		if at >= 0 {
			t.Errorf("a document that has email off is refused for having it on: %+v", problems[at])
		}
		return problems
	}
	if at < 0 || at != len(problems)-1 || problems[at].Path != "email.enabled" {
		t.Fatalf("problems = %+v, want the refusal of email itself at email.enabled, last", problems)
	}
	return problems[:at]
}

// oneProblem holds problems to being one, at path, of kind, saying says.
func oneProblem(t *testing.T, problems []config.Problem, path, kind, says string) {
	t.Helper()
	if len(problems) != 1 || problems[0].Path != path || problems[0].Kind != kind ||
		!strings.Contains(problems[0].Message, says) {
		t.Errorf("problems = %+v, want one %s at %s saying %q", problems, kind, path, says)
	}
}

// EACH SETTING OF AGENTS' EMAIL IS HELD TO WHAT IT NAMES, at its own field and whether or
// not email is on: names other mail servers can look up, a contact that a stranger can use
// and that is not the thing it stands in for, and an agent who reads for postmaster.
//
// Mutation: drop any one arm of config's validateNames, validateContact or
// validatePostmaster, and its case is admitted.
func TestAnEmailSettingIsRefusedAtItsOwnField(t *testing.T) {
	t.Parallel()
	const maya = "\nroles: [{name: Maya}, {name: Lee, kind: human}]"
	const login = "username: crewlet, password: '${RELAY_PASSWORD}'"
	relayed := func(parts ...string) string { return "{relay: {" + strings.Join(parts, ", ") + "}}" }
	for name, tc := range map[string]struct{ doc, path, kind, says string }{
		"a domain of one name": {"{domain: localhost}", "domain", "shape", "is not a name on the internet"},
		"a domain with its scheme": {"{domain: 'https://agents.example.com'}", "domain", "shape",
			"is not a name on the internet"},
		"an IP address":                {"{domain: 192.0.2.1}", "domain", "shape", "is not a name on the internet"},
		"a domain with a last dot":     {"{domain: agents.example.com.}", "domain", "shape", "is not a name on the internet"},
		"a domain in other letters":    {"{domain: agents.exämple.com}", "domain", "shape", "xn-- form"},
		"a variable for a domain":      {"{domain: '${MAIL_DOMAIN}'}", "domain", "shape", "is not a name on the internet"},
		"a domain nobody owns":         {"{domain: co.uk}", "domain", "unknown_value", "many owners' domains share"},
		"a host's shared domain":       {"{domain: GitHub.io}", "domain", "unknown_value", "many owners' domains share"},
		"a domain too long":            {"{domain: " + domainOf(email.MaxDomain+1) + "}", "domain", "out_of_range", "an agent whose handle has 64 letters would have no address"},
		"a server name of one name":    {"{server_name: mx}", "server_name", "shape", "is not a name on the internet"},
		"a server name nobody owns":    {"{server_name: co.uk}", "server_name", "unknown_value", "many owners' domains share"},
		"a domain for tests":           {"{domain: agents.test}", "domain", "unknown_value", "no other mail server can look"},
		"a domain that never is":       {"{domain: agents.invalid}", "domain", "unknown_value", "no other mail server can look"},
		"a domain of one's network":    {"{domain: agents.internal}", "domain", "unknown_value", "no other mail server can look"},
		"a server of one's network":    {"{server_name: mx.agents.local}", "server_name", "unknown_value", "no other mail server can look"},
		"the server called the same":   {"{domain: agents.example.com, server_name: Agents.Example.com}", "server_name", "conflict", "is the domain itself"},
		"an outgoing name of one name": {"{outgoing_name: out}", "outgoing_name", "shape", "is not a name on the internet"},
		"an outgoing name of one's network": {"{outgoing_name: out.agents.local}", "outgoing_name", "unknown_value",
			"no other mail server can look"},
		"the way out called like the server": {"{server_name: mx.agents.example.com, outgoing_name: MX.agents.example.com}",
			"outgoing_name", "conflict", "is `server_name`"},
		"the way out called like the domain": {"{domain: agents.example.com, outgoing_name: Agents.example.com}",
			"outgoing_name", "conflict", "such as out.agents.example.com"},
		"a contact not encrypted":    {"{contact: 'http://example.com/contact'}", "contact", "shape", "is neither an https address"},
		"a contact in one's network": {"{contact: 'https://localhost/contact'}", "contact", "shape", "is neither an https address"},
		"a contact with a password":  {"{contact: 'https://me:word@example.com/contact'}", "contact", "shape", "is neither an https address"},
		"a contact without a scheme": {"{contact: example.com/contact}", "contact", "shape", "is neither an https address"},
		"a telephone number":         {"{contact: '+49 30 1234567'}", "contact", "shape", "is neither an https address"},
		"a contact of two lines":     {`{contact: "https://example.com/contact\r\n250 ok"}`, "contact", "shape", "is neither an https address"},
		"a contact with a space":     {"{contact: 'https://example.com/con tact'}", "contact", "shape", "is neither an https address"},
		"a contact at no port":       {"{contact: 'https://example.com:0/contact'}", "contact", "shape", "is neither an https address"},
		"a contact past every port":  {"{contact: 'https://example.com:65536/contact'}", "contact", "shape", "is neither an https address"},
		"a page of one's network":    {"{contact: 'https://intranet.local/contact'}", "contact", "unknown_value", "nobody outside your network can reach"},
		"an address of one's network": {"{contact: help@mail.internal}", "contact", "unknown_value",
			"the ending of mail.internal is set aside"},
		"a contact too long": {"{contact: 'https://example.com/" + strings.Repeat("c", 235) + "'}", "contact", "out_of_range",
			"at most 254 fit"},
		"a contact at the agents' domain": {"{domain: agents.example.com, contact: help@Agents.example.com}", "contact",
			"conflict", "at the agents' own mail server"},
		"a contact at the mail server": {"{server_name: mx.agents.example.com, contact: help@mx.agents.example.com}",
			"contact", "conflict", "at the agents' own mail server"},
		"a contact at the way out": {"{outgoing_name: out.agents.example.com, contact: help@out.agents.example.com}",
			"contact", "conflict", "at the agents' own mail server"},
		"a relay that is the way out":   {"{outgoing_name: out.example.com, relay: {host: Out.example.com, " + login + "}}", "relay.host", "conflict", "can't be its own relay"},
		"a relay by its address":        {relayed("host: 192.0.2.9", login), "relay.host", "shape", "is not a server's name"},
		"a relay with its port":         {relayed("host: 'smtp.example.net:587'", login), "relay.host", "shape", "its port as `port`"},
		"a relay with a scheme":         {relayed("host: 'smtps://smtp.example.net'", login), "relay.host", "shape", "is not a server's name"},
		"a relay that is this server":   {"{server_name: mx.example.com, relay: {host: MX.example.com, " + login + "}}", "relay.host", "conflict", "can't be its own relay"},
		"a relay at the agents' domain": {"{domain: agents.example.com, relay: {host: agents.example.com, " + login + "}}", "relay.host", "conflict", "can't be its own relay"},
		"a relay without a name":        {"{relay: {" + login + "}}", "relay.host", "missing", "a relay needs its name"},
		"a relay without a user":        {"{relay: {host: smtp.example.net, password: '${RELAY_PASSWORD}'}}", "relay.username", "missing", "asks for no login"},
		"a relay without a password":    {"{relay: {host: smtp.example.net, username: crewlet}}", "relay.password", "missing", "keep its value in the secret store"},
		"a relay's user on two lines":   {`{relay: {host: smtp.example.net, username: "a\r\nb", password: x}}`, "relay.username", "shape", "write it on one line"},
		"a relay below every port":      {relayed("host: smtp.example.net, port: -1", login), "relay.port", "out_of_range", "-1 is no port"},
		"a relay past every port":       {relayed("host: smtp.example.net, port: 65536", login), "relay.port", "out_of_range", "65536 is no port"},
		"a postmaster in a company of none": {"{postmaster: maya}", "postmaster", "unknown_value",
			"This company has no agent yet"},
		"a postmaster nobody is called":   {"{postmaster: may}" + maya, "postmaster", "unknown_value", `The agents are "maya"`},
		"a postmaster by the seat's name": {"{postmaster: Maya}" + maya, "postmaster", "unknown_value", `The agents are "maya"`},
		"a person for postmaster":         {"{postmaster: lee}" + maya, "postmaster", "unknown_value", "is a person"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			oneProblem(t, emailProblems(t, "name: Acme\nemail: "+tc.doc), "email."+tc.path, tc.kind, tc.says)
		})
	}
}

// domainOf is a domain of n characters that nothing but its length is wrong with.
func domainOf(n int) string {
	const end = ".example.com"
	name := strings.Repeat("a.", (n-len(end))/2-1)
	return name + strings.Repeat("a", n-len(end)-len(name)) + end
}

// WHAT IS WRITTEN RIGHT IS ADMITTED while email is off, whatever is still missing, so the
// block can be prepared in steps.
//
// Mutation: hold an address at a domain below the agents' to being theirs, or ask a block
// that is off for all of it.
func TestAnEmailSettingWrittenRightIsAdmitted(t *testing.T) {
	t.Parallel()
	const maya = "\nroles: [{name: Maya}]\nunits: [{name: Ops, id: ops, roles: [{name: Watch, handle: watch-1}]}]"
	for _, doc := range []string{
		"{}", "{enabled: false}", "{domain: agents.example.com}", "{domain: Agents.Example.COM}",
		"{domain: xn--mller-kva.example}", "{domain: agents.github.io}",
		"{domain: " + domainOf(email.MaxDomain) + "}", "{server_name: mx.example.net}",
		"{domain: agents.example.com, server_name: mx.agents.example.com}",
		"{domain: agents.example.com, server_name: mx.agents.example.com, outgoing_name: Out.agents.example.com}",
		"{outgoing_name: gateway.example.net}",
		"{contact: 'https://example.com'}", "{contact: 'https://example.com:65535/contact?from=mail#form'}",
		"{contact: 'https://example.com/" + strings.Repeat("c", 234) + "'}",
		"{domain: agents.example.com, contact: help@example.com}",
		"{domain: agents.example.com, contact: help@support.agents.example.com}",
		"{domain: agents.example.com, contact: 'https://agents.example.com/contact'}",
		"{postmaster: maya}" + maya, "{postmaster: watch-1}" + maya,
		"{relay: {}}", "{relay: {host: smtp.example.net, username: '${RELAY_USER}', password: '${RELAY_PASSWORD}'}}",
		"{relay: {host: Relay.Corp.internal, port: 465, username: 'corp\\crewlet', password: x}}",
	} {
		if problems := emailProblems(t, "name: Acme\nemail: "+doc); len(problems) > 0 {
			t.Errorf("email: %s is refused: %+v", doc, problems)
		}
	}
}

// A MAIL SERVER SENDS UNDER THE NAME ITS CONNECTIONS LEAVE BY, and under the one others write to
// where nothing else is written.
//
// Mutation: have SendsAs be the server's name always.
func TestAMailServerSendsUnderItsOutgoingName(t *testing.T) {
	t.Parallel()
	e := config.Email{ServerName: "mx.agents.example.com"}
	if got := e.SendsAs(); got != "mx.agents.example.com" {
		t.Errorf("without an outgoing name it sends as %q", got)
	}
	e.OutgoingName = "out.agents.example.com"
	if got := e.SendsAs(); got != "out.agents.example.com" {
		t.Errorf("with an outgoing name it sends as %q", got)
	}
}

// A FOOTER IS WORDS THAT ANYBODY MAY READ AS THEY STAND, since every stranger an agent writes
// to gets them: at most 1,000 characters, however many bytes they take, no credential, which
// the refusal does not repeat, and no variable, which nothing looks up.
//
// Mutation: drop any one arm of config's validateFooter, or count bytes.
func TestAFooterIsWordsAnybodyMayRead(t *testing.T) {
	t.Parallel()
	refused := func(text string) []config.Problem {
		return emailProblems(t, "name: Acme\nemail:\n  footer: \""+text+"\"\n")
	}
	for _, text := range []string{strings.Repeat("ß", config.MaxFooter), `Example Ltd.\n1 Main Street, $5 a visit`} {
		if problems := refused(text); len(problems) > 0 {
			t.Errorf("the footer %.40q is refused: %+v", text, problems)
		}
	}
	oneProblem(t, refused(strings.Repeat("ß", config.MaxFooter+1)), "email.footer", "out_of_range",
		fmt.Sprintf("runs to %d characters; shorten it to at most %d", config.MaxFooter+1, config.MaxFooter))
	oneProblem(t, refused("Example Ltd., ${COMPANY_ADDRESS}"), "email.footer", "shape", "${COMPANY_ADDRESS} is not looked up here")
	secret := "ghp_" + strings.Repeat("a1B2", 9)
	problems := refused("Example Ltd., our key is " + secret)
	oneProblem(t, problems, "email.footer", "conflict", "looks like a credential")
	if strings.Contains(fmt.Sprint(problems), secret) {
		t.Error("the refusal repeats the credential")
	}
}

// EMAIL CAN'T BE ON WITHOUT WHAT IT RUNS WITH, each missing part named at its own field,
// all in one answer.
//
// Mutation: leave a row out of config's validateEmailComplete, or stop at the first.
func TestEmailOnAsksForEverythingItRunsWith(t *testing.T) {
	t.Parallel()
	needs := []string{"email.domain", "email.server_name", "email.contact", "email.postmaster",
		"email.checks.model", "email.checks.second_model"}
	var missing []string
	for _, p := range emailProblems(t, "name: Acme\nemail: {enabled: true}") {
		if p.Kind != "missing" {
			t.Errorf("an empty block that is on is refused for %+v, want only what is missing", p)
		}
		missing = append(missing, p.Path)
	}
	if !slices.Equal(missing, needs) {
		t.Errorf("an empty block that is on misses %q, want %q", missing, needs)
	}
	for _, need := range needs {
		key := need[strings.LastIndex(need, ".")+1:]
		var kept []string
		for line := range strings.Lines(emailCompany) {
			if !strings.HasPrefix(strings.TrimSpace(line), key+":") {
				kept = append(kept, line)
			}
		}
		oneProblem(t, emailProblems(t, strings.Join(kept, "")), need, "missing", "email can't be on without it")
	}
}

// THIS VERSION REFUSES EMAIL ITSELF, AND NOTHING ELSE OF A COMPANY THAT HAS ALL OF IT,
// after whatever else is wrong anywhere in the company, and says so wherever somebody
// reads about the switch: the refusal's words for a person, the setting's own, the docs,
// an example answer among them, and the package's doc. A revision that holds it all the
// same (a peer of another version wrote it) runs without email.
//
// Mutation: turn config's emailRuns on, and what still says that email can't run is
// named here; or judge email before another part of the company.
func TestThisVersionRefusesToTurnEmailOn(t *testing.T) {
	t.Parallel()
	if problems := emailProblems(t, emailCompany); len(problems) > 0 {
		t.Errorf("a company with all email needs is refused for more than having it on: %+v", problems)
	}
	oneProblem(t, emailProblems(t, emailCompany+"assistant: {model: ghost}\n"), "assistant.model", "unknown_value",
		`"ghost" is not a configured provider`)
	company := parsed(t, emailCompany)
	if company.EmailOn() != config.EmailRuns() {
		t.Errorf("email is on: %t, want %t", company.EmailOn(), config.EmailRuns())
	}
	if err := company.ValidateRunnable(); err != nil {
		t.Errorf("a stored revision with email on is not applied, which stops every seat: %v", err)
	}
	said := ""
	for _, p := range config.Problems(company.Validate()) {
		said += p.Said
	}
	field, _ := reflect.TypeFor[config.Email]().FieldByName("Enabled")
	texts := map[string]string{
		"the refusal's words for a person": said, "the setting's description": field.Tag.Get("desc"),
	}
	for _, page := range []string{
		"docs/concepts/email.md", "docs/getting-started/configuration.md", "docs/guides/email.md",
		"docs/reference/api-endpoints.md", "docs/index.md", "internal/email/email.go",
	} {
		raw, err := os.ReadFile(filepath.Join(sourcetree.Root(t), filepath.FromSlash(page)))
		if err != nil {
			t.Fatal(err)
		}
		// One line, since a sentence wraps where its page does, in Go behind slashes.
		texts[page] = strings.Join(strings.Fields(strings.ReplaceAll(string(raw), "\n//", "\n")), " ")
	}
	// In the middle of a line too, so without its first letter and its full stop.
	sentence := strings.TrimSuffix(config.EmailDoesNotRun, ".")[1:]
	for where, text := range texts {
		if says := strings.Contains(text, sentence); says == config.EmailRuns() {
			t.Errorf("%s says that email can't run: %t, and it can: %t", where, says, config.EmailRuns())
		}
	}
	if parsed(t, "name: Acme").EmailOn() {
		t.Error("a company that writes nothing of email has it on")
	}
}

// NO AGENT WITH EMAIL RUNS ITS COMMANDS ON THE ENGINE'S OWN MACHINE, by the default, by its
// model or by one it falls back to: a stranger's words are in front of it. Each place
// that would put one there is named, and it is refused wherever the company places a
// seat's box so ([config.Company.SeatPlacements]).
//
// Mutation: judge only the default, only the first model of a chain, or skip a fleet.
func TestEmailIsRefusedWhereAnAgentRunsOnTheEnginesMachine(t *testing.T) {
	t.Parallel()
	const (
		container = "    default_run_in: container\n    local: {image: ghcr.io/example/box:1}\n"
		direct    = "    default_run_in: direct\n    local: {}\n"
		double    = "    fake: true\n"
		def       = "providers.sandbox.default_run_in"
		big       = "providers.llm.big.run_in"
		small     = "providers.llm.small.run_in"
	)
	for name, tc := range map[string]struct {
		sandbox, models, chain string
		want                   []string
	}{
		"in a container": {container, entryIn("big", ""), "big", nil},
		"in a pod":       {kubeCatalogue(""), keyedEntry("big", "kubernetes"), "big", nil},
		"by the default": {direct, entryIn("big", ""), "big", []string{def}},
		"by its model":   {container, entryIn("big", "direct"), "big", []string{big}},
		"by both":        {direct, entryIn("big", "direct"), "big", []string{def, big}},
		"by a default no agent takes today": {strings.Replace(container, "in: container", "in: direct", 1),
			entryIn("big", "container"), "big", []string{def}},
		"by a model it falls back to": {container, entryIn("big", "") + entryIn("small", "direct"),
			"[big, small]", []string{small}},
		"by a model of its fleet": {container, entryIn("big", "") + entryIn("small", "direct") +
			"  llm_fleets:\n    crew: {name: Crew, members: [big, small]}\n", "fleet:crew", []string{small}},
		"on a model no agent runs on": {container, entryIn("big", "") + entryIn("small", "direct"), "big", nil},
		"on the double":               {double, entryIn("big", "direct"), "big", nil},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			head, _, _ := strings.Cut(emailCompany, "providers:")
			doc := head + "providers:\n  sandbox:\n" + tc.sandbox + "  llm:\n    other: {harness: pi, model: maker/large}\n" +
				tc.models + "roles:\n  - name: Maya\n    llm: " + tc.chain + "\n"
			var at []string
			for _, p := range emailProblems(t, doc) {
				if p.Kind != "conflict" || !strings.Contains(p.Message, "`direct` box") {
					t.Errorf("refused for %+v, want only where its agents run", p)
				}
				at = append(at, p.Path)
			}
			if !slices.Equal(at, tc.want) {
				t.Errorf("refused at %q, want %q", at, tc.want)
			}
			_, placed := parsed(t, doc).SeatPlacements()[config.PlacementDirect]
			if tc.sandbox != double && placed != (len(tc.want) > 0) {
				t.Errorf("a seat's box is placed on the engine's machine: %t, and email is refused at %q", placed, at)
			}
			off := strings.Replace(doc, "enabled: true", "enabled: false", 1)
			if problems := emailProblems(t, off); len(problems) > 0 {
				t.Errorf("with email off it is refused for %+v", problems)
			}
		})
	}
}

// NO AGENT'S CONTAINER SENDS EMAIL FROM THE MAIL SERVER'S OWN ADDRESS: one on the server's
// network is refused, however that is written, and one on a network of its own isn't.
//
// Mutation: read `network` alone, or refuse a network with a name.
func TestEmailIsRefusedWhereAnAgentSharesTheServersNetwork(t *testing.T) {
	t.Parallel()
	for written, refused := range map[string]bool{
		"network: host":                           true,
		"run_args: [--network, host]":             true,
		"run_args: [--cap-drop, ALL, --net=host]": true,
		"network: agents":                         false,
		"run_args: [--cap-drop, ALL]":             false,
	} {
		doc := strings.Replace(emailCompany, "box:1}", "box:1, "+written+"}", 1)
		problems := emailProblems(t, doc)
		if (len(problems) > 0) != refused {
			t.Fatalf("with %s it is refused for %+v", written, problems)
		}
		if refused && (len(problems) != 1 || problems[0].Path != "providers.sandbox.local" || !strings.Contains(problems[0].Message, "host")) {
			t.Errorf("with %s it is refused for %+v, want the setting that shares the network", written, problems)
		}
		if off := strings.Replace(doc, "enabled: true", "enabled: false", 1); len(emailProblems(t, off)) > 0 {
			t.Errorf("with email off, %s is refused", written)
		}
	}
}

// NO AGENT HAS A NAME THAT SAYS SOMETHING ELSE AT A MAIL DOMAIN while its company has
// email, whether its handle is written or comes from its name. A person has no address,
// so one may.
//
// Mutation: judge the seats at the root only, or a person's too.
func TestNoAgentIsCalledWhatAMailDomainMeansOtherwise(t *testing.T) {
	t.Parallel()
	refused := func(doc, at, name string) {
		oneProblem(t, emailProblems(t, doc), at, "conflict", strconv.Quote(name)+" can't be an agent's handle")
		if problems := emailProblems(t, strings.Replace(doc, "enabled: true", "enabled: false", 1)); len(problems) > 0 {
			t.Errorf("with email off, an agent called %s is refused: %+v", name, problems)
		}
	}
	for _, name := range email.ReservedNames {
		refused(emailCompany+"  - {name: Someone, handle: "+name+", llm: big}\n", "roles[1].handle", name)
		refused(emailCompany+"  - {name: "+strings.ToUpper(name)+", llm: big}\n", "roles[1].handle", name)
		refused(emailCompany+"units:\n  - {name: Ops, id: ops, roles: [{name: Someone, handle: "+name+", llm: big}]}\n",
			"units[0].roles[0].handle", name)
		person := emailCompany + "  - {name: Someone, handle: " + name + ", kind: human}\n"
		if problems := emailProblems(t, person); len(problems) > 0 {
			t.Errorf("a person called %s is refused: %+v", name, problems)
		}
	}
}

// A COMPANY THAT WRITES NOTHING OF EMAIL CHANGES IN NOTHING: it is stored to the byte as
// it was before there were settings for it, in both forms, admitted, and told nothing.
//
// Mutation: leave `omitzero` or `omitempty` off a setting of email's.
func TestACompanyWithoutEmailIsStoredAsBefore(t *testing.T) {
	t.Parallel()
	company := config.Company{Name: "Acme", Roles: []config.Role{{Name: "Maya", Handle: "maya"}}}
	stored, err := json.Marshal(company)
	if err != nil {
		t.Fatal(err)
	}
	written, err := yaml.Marshal(company)
	if err != nil {
		t.Fatal(err)
	}
	const wantStored = `{"name":"Acme","integrations":{},"tracker":{},"knowledge":{},"chat":{},"providers":{},` +
		`"turn_engine":{"conversation_session":{}},"scheduling":{},"roles":[{"name":"Maya","handle":"maya"}]}`
	const wantWritten = "name: Acme\nroles:\n    - name: Maya\n      handle: maya\n"
	if string(stored) != wantStored {
		t.Errorf("stored as\n%s\nwant\n%s", stored, wantStored)
	}
	if string(written) != wantWritten {
		t.Errorf("written as\n%s\nwant\n%s", written, wantWritten)
	}
	company = *parsed(t, "name: Acme\nroles: [{name: Maya}]\n")
	if problems := config.Problems(company.Validate()); len(problems) > 0 {
		t.Errorf("refused for %+v", problems)
	}
	for _, w := range company.Warnings() {
		if strings.Contains(w.Path, "email") {
			t.Errorf("told %+v", w)
		}
	}
}

// EVERY SETTING OF EMAIL SURVIVES EVERY FORM A REVISION TAKES: the read an administrator
// edits, the stored one, that one read again as a patch's is, which knows no other names
// than an author's, and the export.
//
// Mutation: give a setting one name in YAML and another in JSON, or none.
func TestEveryEmailSettingSurvivesTheStoreAndExport(t *testing.T) {
	t.Parallel()
	original := parsed(t, `name: Acme
email:
  enabled: true
  domain: agents.example.com
  server_name: mx.agents.example.com
  outgoing_name: out.agents.example.com
  contact: https://example.com/contact
  footer: |
    Example Ltd., 1 Main Street
    Managing directors: "Jane" Doe
  postmaster: maya
  checks:
    model: fleet:strong
    second_model: other
    token_budget: {day: 10000000}
    never_send: |
      Prices we have not published.
      What we pay: "gross" and net.
  budget: {received: {day: 200, month: 4000}, sent: {day: 1000}}
  seat_budget: {sent: {day: 100}}
  relay: {host: smtp.example.net, port: 2525, username: crewlet, password: "${RELAY_PASSWORD}"}
  systems:
    - {name: Bills, from: billing.example.net, agent: maya, task: 'File this bill and tell "Jane".'}
  signups: [tool.example.com]
`)
	if left := unset(reflect.ValueOf(original.Email)); len(left) > 0 {
		t.Errorf("the document here writes nothing of %q, so nothing shows that they survive", left)
	}
	stored, err := json.Marshal(original)
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := config.DecodeCompany(stored)
	if err != nil {
		t.Fatal(err)
	}
	exported, err := config.EncodeCompanyYAML(original)
	if err != nil {
		t.Fatal(err)
	}
	for form, got := range map[string]*config.Company{
		"redacted": original.Redact(), "stored": decoded, "patched": parsed(t, string(stored)),
		"exported": parsed(t, string(exported)),
	} {
		if !reflect.DeepEqual(got.Email, original.Email) {
			t.Errorf("%s it is\n%+v\nwant\n%+v", form, got.Email, original.Email)
		}
	}
}

// A NAME OF EMAIL'S SERVERS HAS ONE SPELLING, HOWEVER SOMEBODY WROTE IT AND WHICHEVER WAY IT IS READ:
// in a company's document, in the stored form, which an older version may have written, and in a part
// that is sent on its own. Nothing else that is written loses its capitals, and a text that is no name
// is refused as it was written.
//
// Mutation: drop DomainName's UnmarshalText, or have one of these settings be a string.
func TestANameOfEmailsServersHasOneSpelling(t *testing.T) {
	t.Parallel()
	const block = `{"domain": "Agents.Example.COM", "server_name": "MX.Agents.Example.com", "outgoing_name": "OUT.agents.example.com",
		"contact": "https://Example.com/Contact", "relay": {"host": "SMTP.Example.net", "username": "Crewlet", "password": "Word"},
		"systems": [{"name": "Bills", "from": "Billing.Example.NET", "agent": "maya", "task": "File this Bill."}],
		"signups": ["Tool.Example.com", "example.org"]}`
	want := config.Email{Domain: "agents.example.com", ServerName: "mx.agents.example.com", OutgoingName: "out.agents.example.com",
		Contact: "https://Example.com/Contact", Relay: config.EmailRelay{Host: "smtp.example.net", Username: "Crewlet", Password: "Word"},
		Systems: []config.EmailSystem{{Name: "Bills", From: "billing.example.net", Agent: "maya", Task: "File this Bill."}},
		Signups: []config.DomainName{"tool.example.com", "example.org"}}
	stored, err := config.DecodeCompany([]byte(`{"name": "Acme", "email": ` + block + `}`))
	if err != nil {
		t.Fatal(err)
	}
	var alone config.Email
	if err := config.ParseMember([]byte(block), &alone); err != nil {
		t.Fatal(err)
	}
	for read, got := range map[string]config.Email{
		"a document": parsed(t, "name: Acme\nemail: "+block).Email, "a stored revision": stored.Email, "a part on its own": alone,
	} {
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s is read as\n%+v\nwant\n%+v", read, got, want)
		}
	}
	for _, text := range []string{"https://Agents.Example.com", "${MAIL_DOMAIN}", "Agents.Example.com."} {
		oneProblem(t, emailProblems(t, "name: Acme\nemail: {domain: '"+text+"'}"), "email.domain", "shape", strconv.Quote(text))
	}
}

// unset is every setting that says nothing in v, email's block or the checks' or the relay's in it.
func unset(v reflect.Value) []string {
	var out []string
	for i := range v.NumField() {
		switch of := v.Field(i); {
		case of.IsZero():
			out = append(out, v.Type().Field(i).Name)
		case of.Type() == reflect.TypeFor[config.EmailChecks](), of.Type() == reflect.TypeFor[config.EmailRelay]():
			out = append(out, unset(of)...)
		}
	}
	return out
}

// THE SCHEMA'S LENGTHS ARE VALIDATION'S, so an editor and a write agree on them: a text as
// long as the schema takes is admitted, and one letter more is refused.
//
// Mutation: set a tag's maxlen to another figure than its rule's.
func TestEmailsLengthsInTheSchemaAreTheRules(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		block     reflect.Type
		field, at string
		of        func(n int) string
	}{
		{reflect.TypeFor[config.Email](), "Domain", "domain", domainOf},
		{reflect.TypeFor[config.Email](), "ServerName", "server_name", domainOf},
		{reflect.TypeFor[config.Email](), "Contact", "contact", func(n int) string {
			const page = "https://example.com/"
			return page + strings.Repeat("c", n-len(page))
		}},
		{reflect.TypeFor[config.Email](), "Footer", "footer", func(n int) string { return strings.Repeat("f", n) }},
		{reflect.TypeFor[config.EmailChecks](), "NeverSend", "checks.never_send", func(n int) string { return strings.Repeat("n", n) }},
	} {
		f, _ := tc.block.FieldByName(tc.field)
		longest, err := strconv.Atoi(strings.TrimPrefix(f.Tag.Get("js"), "maxlen="))
		if err != nil {
			t.Fatalf("%s's schema says %q, want its longest", tc.field, f.Tag.Get("js"))
		}
		for n, refused := range map[int]bool{longest: false, longest + 1: true} {
			// `checks.never_send: x` as `{checks: {never_send: x}}`.
			block, inside, nested := strings.Cut(tc.at, ".")
			doc := "{" + block + ": " + tc.of(n) + "}"
			if nested {
				doc = "{" + block + ": {" + inside + ": " + tc.of(n) + "}}"
			}
			problems := emailProblems(t, "name: Acme\nemail: "+doc)
			if at := len(problems) == 1 && problems[0].Path == "email."+tc.at; at != refused || !refused && len(problems) > 0 {
				t.Errorf("%s of %d characters: %+v, want it refused: %t", tc.at, n, problems, refused)
			}
		}
	}
}
