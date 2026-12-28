package deliver_test

import (
	"slices"
	"testing"

	"github.com/crewlet/crewlet/internal/module/deliver"
)

// AN AGENT'S ADDRESS TELLS THAT AGENT ALONE, since each of the others is sent a copy at one of
// its own. The company's tells everybody the event names, whoever has an address: it is there
// for what the agents' own are not sent.
func TestWhomACopyOfAnEventWakes(t *testing.T) {
	t.Parallel()
	w := tracker(t,
		"webhook:\n  steps:\n    - Under **Webhooks**, add the address with this secret.\n",
		"webhook:\n  address: [agent, company]\n  steps: {agent: [Add its address.], company: [Add the address.]}\n",
		"    secret: \"{company.signing_secret}\"\n", "    secret: {agent: \"{agent.hook}\", company: \"{company.signing_secret}\"}\n",
		"    token: {kind: secret, label: Personal token}\n",
		"    token: {kind: secret, label: Personal token}\n    hook: {kind: secret, label: Signing secret}\n",
		"  events:\n", "  events:\n    - when: {type: note}\n      did: A note\n      for: {addressee: true}\n      by: nobody\n      about: id\n").Webhook
	const (
		comment = `{"type": "comment", "action": "created", "comment": {"body": "@ana and @cleo, look"}}`
		orphan  = `{"type": "issue", "action": "opened", "issue": {"assignees": []}}`
		given   = `{"type": "issue", "action": "opened", "issue": {"assignees": [{"id": 101}]}}`
		note    = `{"type": "note"}`
	)
	for name, c := range map[string]struct {
		at, body string
		want     []string
	}{
		"named, at its own":                {"ana", comment, []string{"ana"}},
		"following, at its own":            {"ben", comment, []string{"ben"}},
		"at the company's":                 {"", comment, []string{"ana", "cleo", "ben", "dan"}},
		"not named, at its own":            {"ben", given, nil},
		"nobody owns it, at the company's": {"", orphan, []string{"cleo"}},
		"nobody owns it, at another's":     {"ana", orphan, nil},
		"nobody owns it, at its own":       {"cleo", orphan, []string{"cleo"}},
		"another owns it, at its own":      {"cleo", given, nil}, // though nobody is left once the others are taken out
		"whoever's address it is":          {"dan", note, []string{"dan"}},
		"nobody's address":                 {"", note, nil},
	} {
		company := crew
		company.Addressee, company.Followers = c.at, []deliver.Follower{{Handle: "ben"}, {Handle: "dan"}}
		var got []string
		for _, wake := range read(t, w, c.body).Wakes(company) {
			got = append(got, wake.Handle)
		}
		if !slices.Equal(got, c.want) {
			t.Errorf("%s: wakes %v, want %v", name, got, c.want)
		}
	}
}
