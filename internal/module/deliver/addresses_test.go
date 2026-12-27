package deliver_test

import (
	"slices"
	"testing"

	"github.com/crewlet/crewlet/internal/module"
	"github.com/crewlet/crewlet/internal/module/deliver"
	"github.com/crewlet/crewlet/internal/module/moduletest"
)

// both is the tracker with an address of each agent's beside the company's, and one more
// passage of its file replaced for each pair.
func both(t *testing.T, replace ...string) *module.Webhook {
	t.Helper()
	return tracker(t, append([]string{
		"webhook:\n  steps:\n    - Under **Webhooks**, add the address with this secret.\n",
		"webhook:\n  address: [agent, company]\n  steps: {agent: [Add its address.], company: [Add the address.]}\n",
		"    secret: \"{company.signing_secret}\"\n", "    secret: {agent: \"{agent.hook}\", company: \"{company.signing_secret}\"}\n",
		"    token: {kind: secret, label: Personal token}\n",
		"    token: {kind: secret, label: Personal token}\n    hook: {kind: secret, label: Signing secret}\n",
	}, replace...)...).Webhook
}

// woken is whom the event in body wakes that came to agent's address, or to the company's.
func woken(t *testing.T, w *module.Webhook, agent, body string, company deliver.Company) []string {
	t.Helper()
	r, ok := deliver.Read(w, agent, doc(t, w, body))
	if !ok {
		return []string{"no event"}
	}
	var out []string
	for _, wake := range r.Wakes(company) {
		out = append(out, wake.Handle)
	}
	return out
}

// A VENDOR SENDS A COPY OF ONE EVENT TO EACH ADDRESS. The agent whose address it came to is
// woken by that copy alone, and the company's wakes those who have no address there: so
// everybody it names is woken once, and nobody it does not name.
func TestEachCopyWakesWhomNoOtherDoes(t *testing.T) {
	t.Parallel()
	w := both(t, "  events:\n", "  events:\n    - when: {type: note}\n      did: A note\n      for: {addressee: true}\n      by: nobody\n      about: id\n")
	company := crew
	company.HasAddress = func(handle string) bool { return handle == "ana" || handle == "ben" }
	company.Followers = []deliver.Follower{{Handle: "ben"}, {Handle: "dan"}}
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
		"named, at its own":                   {"ana", comment, []string{"ana"}},
		"following, at its own":               {"ben", comment, []string{"ben"}},
		"named, at the company's":             {"", comment, []string{"cleo", "dan"}},
		"not named, at its own":               {"ben", given, nil},
		"nobody owns it, at the company's":    {"", orphan, []string{"cleo"}},
		"nobody owns it, at another's":        {"ana", orphan, nil},
		"one with an address of its own does": {"", given, nil}, // and so nobody else has to
		"whoever's address it is":             {"dan", note, []string{"dan"}},
		"nobody's address":                    {"", note, nil},
	} {
		if got := woken(t, w, c.at, c.body, company); !slices.Equal(got, c.want) {
			t.Errorf("%s: wakes %v, want %v", name, got, c.want)
		}
	}
	company.HasAddress = nil
	if got := woken(t, w, "", comment, company); !slices.Equal(got, []string{"ana", "cleo", "ben", "dan"}) {
		t.Errorf("where nobody has an address of its own the company's wakes %v", got)
	}
}

// WHAT NO AGENT'S ADDRESS IS SENT wakes everybody it names at the company's, and is read
// nowhere else.
func TestAnEventOfOneAddressIsReadThereAlone(t *testing.T) {
	t.Parallel()
	d, err := module.Parse([]byte(moduletest.Apps()))
	if err != nil {
		t.Fatal(err)
	}
	company := deliver.Company{Agents: crew.Agents, HasAddress: func(string) bool { return true }}
	const run = `{"type": "run", "for": [101, "102"]}`
	if got := woken(t, d.Webhook, "", run, company); !slices.Equal(got, []string{"ana", "ben"}) {
		t.Errorf("a failed run wakes %v", got)
	}
	if got := woken(t, d.Webhook, "ana", run, company); !slices.Equal(got, []string{"no event"}) {
		t.Errorf("at an agent's address a failed run wakes %v", got)
	}
}

// TestAHandshakeIsAnsweredWhereItComesTo holds a handshake of one address to that one, and
// what may be decoded unproven at the other to nothing.
func TestAHandshakeIsAnsweredWhereItComesTo(t *testing.T) {
	t.Parallel()
	const was = "  handshakes: {when: {type: ping}, echo: challenge}\n"
	anywhere := both(t)
	agents := both(t, was, "  handshakes: {when: {type: ping}, address: agent, echo: challenge, unsigned: true}\n")
	none := func(string) bool { return false }
	for name, c := range map[string]struct {
		w    *module.Webhook
		at   string
		want bool
	}{
		"any, at an agent's": {anywhere, "ana", true}, "any, at the company's": {anywhere, "", true},
		"an agent's, there": {agents, "ana", true}, "an agent's, at the company's": {agents, "", false},
	} {
		if _, ok := deliver.Handshake(c.w, c.at, doc(t, c.w, `{"type": "ping", "challenge": "c-1"}`), true, none); ok != c.want {
			t.Errorf("%s: it is answered=%v", name, ok)
		}
	}
	if !deliver.TriesUnsigned(agents, "ana") || deliver.TriesUnsigned(agents, "") {
		t.Error("a caller is told wrongly at which address it may decode before the proof")
	}
}
