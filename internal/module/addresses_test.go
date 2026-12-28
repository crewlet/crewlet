package module_test

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/module"
	"github.com/crewlet/crewlet/internal/module/moduletest"
)

const (
	bothAddresses = "  address: [agent, company]\n"
	registered    = "  register: {by: program}\n"
	bothSecrets   = "    secret: {agent: \"{agent.hook}\", company: \"{company.hook}\"}\n"
	robotsHook    = "    hook: {label: Webhook secret, secret: true, by: program}\n"
	companyHook   = "    hook: {secret: true, make: token}\n"
	ownSteps      = "  steps: {agent: [Add its address.]}\n"
	companySteps  = "  steps: {company: [Add its address.]}\n"
	commentWakes  = "      for: {mention: text, as: \"@{account}\", because: You were named, waits: true}\n"
)

// apps is the service whose robots have webhooks of their own beside the company's, with
// each pair's first text put in the place of its second.
func apps(t *testing.T, pairs ...string) string {
	t.Helper()
	file := moduletest.Apps()
	for pair := range slices.Chunk(pairs, 2) {
		if strings.Count(file, pair[0]) != 1 {
			t.Fatalf("the service does not have this once:\n%s", pair[0])
		}
		file = strings.Replace(file, pair[0], pair[1], 1)
	}
	return file
}

func parsed(t *testing.T, file string) *module.Definition {
	t.Helper()
	d, err := module.Parse([]byte(file))
	if err != nil {
		t.Fatal(err)
	}
	return d
}

// EACH ADDRESS IS PROVEN WITH A SECRET OF ITS OWN.
func TestAWebhookMayHaveBothAddresses(t *testing.T) {
	t.Parallel()
	hook := parsed(t, apps(t)).Webhook
	if !hook.Has(module.AddressAgent) || !hook.Has(module.AddressCompany) || len(hook.Addresses) != 2 {
		t.Errorf("the webhook has the addresses %v", hook.Addresses)
	}
	if s := hook.Proof.Secret; s[module.AddressAgent] != "agent.hook" || s[module.AddressCompany] != "company.hook" {
		t.Errorf("they are proven with %v", s)
	}
	if none := parsed(t, moduletest.Robots).Webhook; none.Has(module.AddressCompany) || none.Has(module.AddressAgent) {
		t.Error("a module without a webhook has an address")
	}
	if module.AddressOf("") != module.AddressCompany || module.AddressOf("ana") != module.AddressAgent {
		t.Error("whose address it is does not follow from who it is")
	}
}

// NOBODY IS SENT TO PASTE WHAT THE PROGRAM GIVES THE VENDOR: each address without steps where
// it registers the webhook, and an agent's that comes with the account it makes.
func TestWhoGivesTheVendorAnAddress(t *testing.T) {
	t.Parallel()
	const steps = "    - Under **Webhooks**, add the address with the signing secret.\n"
	const desksHook = "\nwebhook:\n  steps:\n" + steps
	const own = "    token: {kind: secret, label: Personal token}\n"
	const company, agent = module.AddressCompany, module.AddressAgent
	for name, c := range map[string]struct {
		file              string
		pasted, registers []module.Address
	}{
		"registered": {apps(t), nil, []module.Address{agent, company}},
		"registered, with an account's only secret": {apps(t, robotsHook, strings.Replace(robotsHook, "program", "program, once: true", 1)),
			nil, []module.Address{agent, company}},
		"registered, with the engine's own": {apps(t, robotsHook, companyHook), nil, []module.Address{agent, company}},
		"an agent's alone, registered": {apps(t, "  keeps:\n"+companyHook, "", bothAddresses, "  address: agent\n",
			bothSecrets, "    secret: \"{agent.hook}\"\n"), nil, []module.Address{agent}},
		"written down for a person": {apps(t, registered,
			"  steps: {agent: [Add its address.], company: [Add the company's.]}\n"), []module.Address{agent, company}, nil},
		"an agent's written down":                             {apps(t, registered, registered+ownSteps), []module.Address{agent}, []module.Address{company}},
		"an agent's written down, the engine's own":           {apps(t, registered, registered+ownSteps, robotsHook, companyHook), []module.Address{agent}, []module.Address{company}},
		"the company's written down":                          {apps(t, registered, registered+companySteps), []module.Address{company}, []module.Address{agent}},
		"the company's written down, the engine's own":        {apps(t, registered, registered+companySteps, robotsHook, companyHook), []module.Address{company}, []module.Address{agent}},
		"with the account, and nothing said of the company's": {apps(t, registered, ""), []module.Address{company}, nil},
		"a person's company address":                          {moduletest.Desk, []module.Address{company}, nil},
		"a person's account and address": {strings.NewReplacer(desksHook, "\nwebhook:\n  address: agent\n", own,
			own+"    signing_secret: {kind: secret, label: Signing secret}\n", "    signing_secret: {secret: true, make: token}\n", "",
			"{company.signing_secret}", "{agent.signing_secret}").Replace(moduletest.Desk), []module.Address{agent}, nil},
		"no webhook": {moduletest.Robots, nil, nil},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d := parsed(t, c.file)
			var pasted, registers []module.Address
			for _, whose := range []module.Address{agent, company} {
				if d.Pasted(whose) {
					pasted = append(pasted, whose)
				}
				if d.Webhook.Registers(whose) {
					registers = append(registers, whose)
				}
			}
			if !slices.Equal(pasted, c.pasted) || !slices.Equal(registers, c.registers) {
				t.Errorf("a person gives it %q and the program %q, want %q and %q", pasted, registers, c.pasted, c.registers)
			}
		})
	}
}

// TestAWrongAddressIsRefused names, for each rule about a webhook's addresses, one file that
// breaks it.
func TestAWrongAddressIsRefused(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		replace []string
		want    string
	}{
		"nobody's address":        {[]string{bothAddresses, "  address: [agent, person]\n"}, `webhook.address[1] is "person"`},
		"one address twice":       {[]string{bothAddresses, "  address: [company, company]\n"}, "webhook.address[1] is there twice"},
		"one secret for two":      {[]string{bothSecrets, "    secret: \"{company.hook}\"\n"}, "webhook.proof.secret is not the same for both addresses: write one under \"agent\" and \"company\""},
		"no secret for one":       {[]string{bothSecrets, "    secret: {company: \"{company.hook}\"}\n"}, `webhook.proof.secret needs "agent"`},
		"a secret for neither":    {[]string{bothAddresses, "  address: company\n"}, "webhook.proof.secret.agent is for an address that the webhook does not have"},
		"a secret of the other's": {[]string{"{agent: \"{agent.hook}\"", "{agent: \"{company.hook}\""}, "is proven with {company.hook}, and an address per agent with a secret of the agent's own"},
		"two secrets for one":     {[]string{"{agent: \"{agent.hook}\"", "{agent: \"{agent.hook}{agent.token}\""}, "webhook.proof.secret.agent is not the place of one secret"},
		"no id to know a copy by": {[]string{"  id: header.X-Robots-Delivery\n", ""}, `webhook needs "id"`},
		"the engine's, with the account": {[]string{registered, companySteps, robotsHook, companyHook},
			"is proven with {agent.hook}, which the engine makes"},
		"the engine's, with the account and no other address": {[]string{companyHook, "    hook: {label: Hook}\n", robotsHook, companyHook,
			bothAddresses, "  address: agent\n", registered, "", bothSecrets, "    secret: \"{agent.hook}\"\n"},
			"is proven with {agent.hook}, which the engine makes"},

		"steps for each registered one": {[]string{registered, registered + "  steps: {company: [Add it.], agent: [Add its own.]}\n"},
			"webhook.register is the program's to do, so nobody has steps to follow: write one of the two for each address"},
		"the same steps for both": {[]string{registered, "  steps: [Add it.]\n"}, "webhook.steps is not the same for both addresses"},

		"an addressee without address": {[]string{commentWakes, "      for: {addressee: true}\n", bothAddresses, "  address: company\n",
			bothSecrets, "    secret: \"{company.hook}\"\n"}, "needs an address per agent: write address: agent"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, err := module.Parse([]byte(apps(t, c.replace...)))
			invalid, ok := errors.AsType[*module.Invalid](err)
			if !ok {
				t.Fatalf("was not refused: %v", err)
			}
			if !slices.ContainsFunc(invalid.Problems, func(p module.Problem) bool { return strings.Contains(p.String(), c.want) && p.Line > 0 }) {
				t.Errorf("was refused with other words than %q:\n%v", c.want, err)
			}
		})
	}
}

// WHAT A HANDSHAKE BRINGS IS KEPT WITH WHOEVER'S ADDRESS IT CAME TO, so with both addresses
// each half has a place for it.
func TestAHandshakeKeepsAValueWhereItComesTo(t *testing.T) {
	t.Parallel()
	const label = "    hook: {label: Hook, secret: true}\n"
	for name, c := range map[string]struct{ agent, company, want string }{
		"kept in both":            {label, label, ""},
		"kept in the agent's":     {label, companyHook, `fills "hook", which is made, issued or signed in for already`},
		"brought twice":           {robotsHook, label, `agent.keeps.hook is brought by 2 things: "hook" can come from one`},
		"no place in the agent's": {"", label, `fills "hook", which agent.keeps does not have`},
	} {
		_, err := module.Parse([]byte(apps(t, robotsHook, c.agent, companyHook, c.company,
			"  events:\n", "  handshakes:\n    - {when: {type: ping}, echo: challenge, unsigned: true, keep: hook}\n  events:\n")))
		if c.want == "" && err != nil || c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want)) {
			t.Errorf("%s: it is refused with %v, want %q", name, err, c.want)
		}
	}
}
