package deliver_test

import (
	"errors"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/module"
	"github.com/crewlet/crewlet/internal/module/deliver"
)

// WHAT NO SECRET COULD PROVE IS TOLD WITHOUT ONE, and nothing else is: a proof that is all
// there is the secret's to judge, however old the recording is.
func TestAFaultIsToldWithoutTheSecret(t *testing.T) {
	t.Parallel()
	const at = "1767323045"
	proof := func(kind string) module.Proof {
		t.Helper()
		d, err := module.Parse([]byte(`format: 1
name: acme_hooks
version: 1.0.0
title: Acme Hooks
summary: Sends events.
category: other
hosts: [api.example.com]
company:
  settings: {secret: {kind: secret, label: Secret}}
agent:
  settings: {token: {kind: secret, label: Token}}
  check: {get: https://api.example.com/me, account: {id: id}}
auth:
  agent: {headers: {X-Key: "{agent.token}"}}
webhook:
  steps: [Add the address.]
  proof: {` + kind + `, secret: "{company.secret}"}
  id: id
  events: [{when: {a: b}, did: It happened, for: {account: to}, about: id, by: nobody}]
`))
		if err != nil {
			t.Fatal(err)
		}
		return d.Webhook.Proof
	}
	signed := `kind: hmac, header: X-Sig, hash: sha256, value: "{hex}", signs: "{address}{time}{body}", time: {header: X-Time, within: 5m}`
	for name, c := range map[string]struct {
		kind, header string
		fault        string
		timed        bool
	}{
		"a signature":             {signed, "X-Sig: 00ff|X-Time: " + at, "", true},
		"no signature":            {signed, "X-Time: " + at, "no signature in the header X-Sig", false},
		"one that is no hex":      {signed, "X-Sig: zz|X-Time: " + at, "is not written as {hex}", true},
		"no time":                 {signed, "X-Sig: 00ff", "when it was signed", false},
		"a token":                 {"kind: token, header: X-Token", "X-Token: any", "", false},
		"no token":                {"kind: token, header: X-Token", "X-Other: any", "no header X-Token", false},
		"a standard one":          {"kind: standard", "webhook-id: 1|webhook-timestamp: " + at + "|webhook-signature: v1,AAAA", "", true},
		"a standard one unsigned": {"kind: standard", "webhook-id: 1|webhook-timestamp: " + at, "no v1 signature", true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d := deliver.Delivery{Body: []byte("{}"), Header: http.Header{}, Query: url.Values{}}
			for line := range strings.SplitSeq(c.header, "|") {
				key, value, _ := strings.Cut(line, ": ")
				d.Header.Set(key, value)
			}
			got, err := deliver.Fault(proof(c.kind), d)
			if c.fault == "" && err != nil || c.fault != "" && (!errors.Is(err, deliver.ErrUnproven) || !strings.Contains(err.Error(), c.fault)) {
				t.Errorf("its fault is %v, want %q", err, c.fault)
			}
			if c.timed != got.At.Equal(time.Unix(1767323045, 0)) || c.timed != (got.Within == 5*time.Minute) {
				t.Errorf("it says it was signed %+v", got)
			}
		})
	}
}
