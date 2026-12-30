package config_test

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/config"
)

// THE RELAY'S PASSWORD IS SHOWN NOWHERE: a read of the settings, the refusal of one that breaks a
// rule beside it and a merge patch's document have none of it, and what a read shows can be written
// back without the password being lost.
//
// Mutation: take `secret:"true"` off EmailRelay.Password, or repeat it in a refusal.
func TestTheRelaysPasswordIsShownNowhere(t *testing.T) {
	t.Parallel()
	const password = "correct-horse-battery"
	company := parsed(t, "name: Acme\nemail:\n  relay: {host: smtp.example.net, username: crewlet, password: "+password+"}\n")
	shown, err := json.Marshal(company.Redact())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(shown), password) || !strings.Contains(string(shown), "crewlet") {
		t.Errorf("a read shows %s, want the user name and no password", shown)
	}
	broken := parsed(t, "name: Acme\nemail:\n  relay: {host: smtp, port: 70000, username: \"a\\nb\", password: "+password+"}\n")
	if problems := fmt.Sprintf("%+v", config.Problems(broken.Validate())); strings.Contains(problems, password) {
		t.Errorf("the refusal repeats the password: %s", problems)
	}
	back := parsed(t, string(shown))
	back.RestoreRedacted(company)
	if back.Email.Relay != company.Email.Relay {
		t.Errorf("written back it is %+v", back.Email.Relay)
	}
}

// THE RELAY IS REACHED WHERE A MAIL SERVER TAKES EMAIL FROM ITS CUSTOMERS unless a port is written.
//
// Mutation: have 25 be the default.
func TestARelayWithoutAPortIsReachedAt587(t *testing.T) {
	t.Parallel()
	for port, want := range map[int]int{0: 587, 465: 465, 2525: 2525} {
		if got := (config.EmailRelay{Host: "smtp.example.net", Port: port}).Dialled(); got != want {
			t.Errorf("with port %d it is reached at %d, want %d", port, got, want)
		}
	}
}
