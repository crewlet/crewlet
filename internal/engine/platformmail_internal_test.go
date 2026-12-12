package engine

import (
	"bytes"
	"context"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/fleettime"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/platformmail"
	"github.com/crewlet/crewlet/internal/secrets"
)

const mailCompany = `
name: Acme
roles:
  - name: Grace Hopper
    handle: founder
    kind: human
  - name: Office Manager
    handle: office
    kind: human
`

// AN INVITATION'S MAIL NAMES THE COMPANY AND THE INVITER AS THE CHART DOES:
// the company by its name, a person by their seat's name, and an issuer
// acting as no seat (a Tier A token, a service account) as the company
// itself, since the person invited would not recognise its login.
//
// Mutation: name the inviter by login, or leave the machine's name empty,
// and this fails.
func TestAnInvitationsMailNamesTheCompanyAndTheInvitersSeat(t *testing.T) {
	t.Parallel()
	c, err := NewCompany(parseCompany(t, mailCompany))
	if err != nil {
		t.Fatalf("NewCompany: %v", err)
	}
	cipher, err := secrets.NewCipher(secrets.Keyring{ActiveID: "k1", Keys: map[string][]byte{"k1": bytes.Repeat([]byte{1}, 32)}})
	if err != nil {
		t.Fatal(err)
	}
	for name, c2 := range map[string]struct {
		inviter iam.Principal
		want    string
	}{
		"a person on their seat": {iam.Principal{Login: "grace.hopper", Kind: iam.KindPerson, Seat: "founder"}, "Grace Hopper"},
		"a Tier A token":         {iam.Principal{Login: "token:founder", Kind: iam.KindMachine}, "Acme"},
	} {
		fleet := memory.NewFleet()
		clock := fleettime.New(time.Now, nil)
		outbox, err := platformmail.New(platformmail.Options{Store: fleet, Clock: clock, Cipher: cipher,
			Hook: platformmail.NewHook("http://mail-hook.example.internal/v1/mail", "6f1c0a9e2b7d4c3a8e5f1b2c3d4e5f60",
				bytes.Repeat([]byte{7}, 32), nil)})
		if err != nil {
			t.Fatal(err)
		}
		e := &Engine{platformMail: outbox}
		e.epoch.current.Store(c)
		inv := platformmail.Invitation{ID: "0192f4c8-0000-7000-8000-000000000001", To: "ada@example.com",
			Link: "https://crewlet.example.com/dashboard#/invite/x.y", ExpiresAt: clock.DeadlineIn(time.Hour),
			Role: platformmail.RoleMember}
		if err := e.MailInvitation(context.Background(), inv, c2.inviter); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		queued, err := fleet.ListPlatformMail(context.Background())
		if err != nil || len(queued) != 1 {
			t.Fatalf("%s: queue = %+v, %v", name, queued, err)
		}
		opened, err := cipher.Decrypt(queued[0].Sealed, "platform_mail/inv-"+inv.ID)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if !bytes.Contains([]byte(opened), []byte(`"company_name":"Acme"`)) ||
			!bytes.Contains([]byte(opened), []byte(`"inviter_name":"`+c2.want+`"`)) {
			t.Errorf("%s: the mail names %s; want the company Acme and the inviter %q", name, opened, c2.want)
		}
	}
}
