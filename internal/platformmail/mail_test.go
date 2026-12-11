package platformmail

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
)

// signedAt is the instant the wire contract's example signature is made at,
// and contractNow the instant its example mail is queued at.
var (
	signedAt    = time.Unix(1764755400, 0).UTC()
	contractNow = time.Date(2026, 12, 3, 9, 50, 0, 0, time.UTC)
)

// exampleInvitation is the wire contract's example mail, with a placeholder
// host for the link.
func exampleInvitation() Invitation {
	return Invitation{ID: "01JEX3Q4M2T8V6N0B5R7K9C1D3", To: "ada@example.com", CompanyName: "Acme",
		InviterName: "Grace Hopper", Link: "https://acme.example.com/dashboard#/invite/7Yx2kQ",
		ExpiresAt: time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC), Role: RoleMember}
}

// exampleBody is the body the engine sends for exampleInvitation: the
// contract's members in its order, fields sorted, no space.
const exampleBody = `{"version":1,"idempotency_key":"inv-01JEX3Q4M2T8V6N0B5R7K9C1D3","template":"invitation",` +
	`"to":"ada@example.com","fields":{"company_name":"Acme","expires_at":"2026-12-10T09:00:00Z",` +
	`"inviter_name":"Grace Hopper","link":"https://acme.example.com/dashboard#/invite/7Yx2kQ","role":"member"}}`

// THE SIGNATURE IS THE CONTRACT'S, BYTE FOR BYTE: lowercase hex HMAC-SHA256
// over `<t>.<body>`, in `t=<t>,k=<key id>,v1=<hex>`. Each v1 below was
// computed outside Go (`openssl dgst -sha256 -mac HMAC`), so a change to the
// signing input (no dot, the body re-encoded, the time in milliseconds) fails
// here rather than at the hook as a 401 for every mail.
func TestTheSignatureMatchesTheContractsVectors(t *testing.T) {
	t.Parallel()
	const keyID = "6f1c0a9e2b7d4c3a8e5f1b2c3d4e5f60"
	sevens := bytes.Repeat([]byte{7}, 32)
	counting, err := base64.StdEncoding.DecodeString(
		"AAECAwQFBgcICQoLDA0ODxAREhMUFRYXGBkaGxwdHh8gISIjJCUmJygpKissLS4vMDEyMzQ1Njc4OTo7PD0+Pw==")
	if err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]struct {
		key  []byte
		body string
		want string
	}{
		"the contract's example, a 32-byte key": {sevens, exampleBody,
			"176faf786af7111bc5de8140f20401215bf79d4a473185eecffcc71d73a62713"},
		"the contract's example, a 64-byte key": {counting, exampleBody,
			"31156e47cca8fdba71feb68dd8d29e9121aab3a8290ad955e469d19cb011d326"},
		"an empty object": {sevens, `{}`,
			"772a248a690132fe2ed9176e5a5c7b559c70fddec821a080b6407ca13fec9edd"},
	} {
		t.Run(name, func(t *testing.T) {
			got := Sign(keyID, c.key, []byte(c.body), signedAt)
			if want := "t=1764755400,k=" + keyID + ",v1=" + c.want; got != want {
				t.Errorf("Sign = %s\nwant   %s", got, want)
			}
		})
	}
}

// THE BODY IS EXACTLY THE CONTRACT'S SHAPE: the version, the key, the
// template, the address and the template's fields, and nothing else, so the
// hook's strict decoder takes it and the bytes signed are the bytes sent.
func TestAnInvitationRendersOnlyItsTemplatesFields(t *testing.T) {
	t.Parallel()
	m, err := exampleInvitation().Mail(contractNow)
	if err != nil {
		t.Fatalf("the contract's example: %v", err)
	}
	body, err := m.Body()
	if err != nil {
		t.Fatal(err)
	}
	if string(body) != exampleBody {
		t.Errorf("body =\n%s\nwant\n%s", body, exampleBody)
	}
	var decoded map[string]json.RawMessage
	if err := json.Unmarshal(body, &decoded); err != nil {
		t.Fatal(err)
	}
	for member := range decoded {
		switch member {
		case "version", "idempotency_key", "template", "to", "fields":
		default:
			t.Errorf("the body carries %q, which the contract does not declare", member)
		}
	}
	var fields map[string]string
	if err := json.Unmarshal(decoded["fields"], &fields); err != nil {
		t.Fatal(err)
	}
	if len(fields) != 5 {
		t.Errorf("fields = %v; want exactly the invitation template's five", fields)
	}
}

// THE MAIL SAYS WHAT THE PERSON IS INVITED AS, so a hook can word it: `admin`
// or `member`, as the invitation confers it.
func TestAnInvitationsMailNamesItsRole(t *testing.T) {
	t.Parallel()
	for _, role := range []Role{RoleAdmin, RoleMember} {
		inv := exampleInvitation()
		inv.Role = role
		m, err := inv.Mail(contractNow)
		if err != nil {
			t.Fatalf("%s: %v", role, err)
		}
		body, err := m.Body()
		if err != nil {
			t.Fatal(err)
		}
		if want := `"role":"` + string(role) + `"`; !strings.Contains(string(body), want) {
			t.Errorf("the body %s carries no %s", body, want)
		}
	}
}

// A NAME OR A LINK THE HOOK WOULD REFUSE IS REFUSED BEFORE IT IS QUEUED, by
// the hook's own rules, so the person issuing the invitation is told while
// they are there instead of the mail being dropped later.
func TestAMailTheHookWouldRefuseIsRefusedHere(t *testing.T) {
	t.Parallel()
	for name, change := range map[string]func(*Invitation){
		"markup in a name":            func(i *Invitation) { i.CompanyName = "Acme <b>Labs</b>" },
		"a URL in a name":             func(i *Invitation) { i.InviterName = "see https://example.com" },
		"a line break in a name":      func(i *Invitation) { i.InviterName = "Grace\nHopper" },
		"a direction override":        func(i *Invitation) { i.CompanyName = "Acme\u202e" },
		"an empty name":               func(i *Invitation) { i.InviterName = "  " },
		"a name past 100 characters":  func(i *Invitation) { i.CompanyName = strings.Repeat("a", 101) },
		"an http link":                func(i *Invitation) { i.Link = "http://acme.example.com/dashboard#/invite/x" },
		"a link on another port":      func(i *Invitation) { i.Link = "https://acme.example.com:8443/dashboard" },
		"user information in a link":  func(i *Invitation) { i.Link = "https://ada@acme.example.com/dashboard" },
		"a space in a link":           func(i *Invitation) { i.Link = "https://acme.example.com/a b" },
		"a link past 2048 characters": func(i *Invitation) { i.Link = "https://acme.example.com/" + strings.Repeat("a", 2048) },
		"an expiry passed":            func(i *Invitation) { i.ExpiresAt = contractNow.Add(-time.Second) },
		"an expiry past 30 days":      func(i *Invitation) { i.ExpiresAt = contractNow.Add(31 * 24 * time.Hour) },
		"a display name in the address": func(i *Invitation) {
			i.To = "Ada <ada@example.com>"
		},
		"no address":    func(i *Invitation) { i.To = "" },
		"two addresses": func(i *Invitation) { i.To = "ada@example.com, grace@example.com" },
		"a key past the bound": func(i *Invitation) {
			i.ID = strings.Repeat("a", 125)
		},
		"an address sign in a name":          func(i *Invitation) { i.InviterName = "grace@acme" },
		"a domain in a name":                 func(i *Invitation) { i.CompanyName = "Acme example.com" },
		"a domain behind an ideographic dot": func(i *Invitation) { i.CompanyName = "Acme example\u3002com" },
		"www. in a name":                     func(i *Invitation) { i.CompanyName = "www.acme" },
		"a line separator in a name":         func(i *Invitation) { i.InviterName = "Grace\u2028Hopper" },
		"a paragraph separator in a name":    func(i *Invitation) { i.InviterName = "Grace\u2029Hopper" },
		"a private use character":            func(i *Invitation) { i.CompanyName = "Acme\ue000" },
		"an unassigned code point":           func(i *Invitation) { i.CompanyName = "Acme\u0378" },
		"a non-ASCII address":                func(i *Invitation) { i.To = "ad\u00e1@example.com" },
		"a next-line in the address":         func(i *Invitation) { i.To = "ada@example.com\u0085" },
		"a character no URI may hold":        func(i *Invitation) { i.Link = "https://acme.example.com/dashboard#/invite/\u00e9" },
		"a quote in a link":                  func(i *Invitation) { i.Link = `https://acme.example.com/"x"` },
		"no role":                            func(i *Invitation) { i.Role = "" },
		"a role no invitation confers":       func(i *Invitation) { i.Role = "owner" },
	} {
		t.Run(name, func(t *testing.T) {
			inv := exampleInvitation()
			change(&inv)
			if _, err := inv.Mail(contractNow); !errors.Is(err, ErrRefused) {
				t.Errorf("Mail = %v; want ErrRefused", err)
			}
		})
	}
	// WHAT READS AS A NAME STAYS ONE: an abbreviation's dots, initials and a
	// name in another script pass, as they do at the hook.
	for _, name := range []string{"Acme Inc.", "J. R. R. Tolkien", "Zoë Müller", "株式会社アクメ", "O'Neil & Sons"} {
		inv := exampleInvitation()
		inv.CompanyName = name
		if _, err := inv.Mail(contractNow); err != nil {
			t.Errorf("the name %q is refused: %v", name, err)
		}
	}
	// A name's own spaces are its own; only its ends are trimmed.
	inv := exampleInvitation()
	inv.InviterName = "  Grace Hopper "
	if m, err := inv.Mail(contractNow); err != nil || m.Fields[FieldInviterName] != "Grace Hopper" {
		t.Errorf("a name with spaces at its ends = %v, %v; want it trimmed and taken", m.Fields, err)
	}
}

// A FIELD THE TEMPLATE DOES NOT DECLARE NEVER LEAVES, nor a template the hook
// does not know: Check is the one gate every queued mail passes.
func TestAMailCarriesOnlyADeclaredTemplateAndItsFields(t *testing.T) {
	t.Parallel()
	base, err := exampleInvitation().Mail(contractNow)
	if err != nil {
		t.Fatal(err)
	}
	extra := base
	extra.Fields = map[string]string{"note": "hello"}
	for k, v := range base.Fields {
		extra.Fields[k] = v
	}
	missing := base
	missing.Fields = map[string]string{FieldCompanyName: "Acme", FieldInviterName: "Grace Hopper",
		FieldRole: string(RoleMember)}
	unknown := base
	unknown.Template = "password_reset"
	optional := base
	optional.Fields = map[string]string{FieldCompanyName: "Acme", FieldInviterName: "Grace Hopper",
		FieldLink: base.Fields[FieldLink], FieldRole: string(RoleAdmin)}

	for name, c := range map[string]struct {
		m    Mail
		want error
	}{
		"an undeclared field":        {extra, ErrRefused},
		"a required field absent":    {missing, ErrRefused},
		"an unknown template":        {unknown, ErrRefused},
		"the optional expiry absent": {optional, nil},
	} {
		if err := c.m.Check(contractNow); !errors.Is(err, c.want) {
			t.Errorf("%s: Check = %v, want %v", name, err, c.want)
		}
	}
}

// A READY EXPORT'S MAIL CARRIES EXACTLY ITS TEMPLATE'S FOUR FIELDS, keyed on
// the export so a retried mail is one mail, and a size that is no count of
// bytes is refused before it is queued.
func TestAnExportReadyMailCarriesItsFields(t *testing.T) {
	t.Parallel()
	e := ExportReady{ID: "0192f4c8-0000-7000-8000-000000000001", To: "ada@example.com", CompanyName: "Acme",
		Link: "https://acme.example.com/dashboard#/export/x.y", ExpiresAt: contractNow.Add(7 * 24 * time.Hour),
		SizeBytes: 1048576}
	m, err := e.Mail(contractNow)
	if err != nil {
		t.Fatal(err)
	}
	body, err := m.Body()
	if err != nil {
		t.Fatal(err)
	}
	const want = `{"version":1,"idempotency_key":"exp-0192f4c8-0000-7000-8000-000000000001",` +
		`"template":"export_ready","to":"ada@example.com","fields":{"company_name":"Acme",` +
		`"expires_at":"2026-12-10T09:50:00Z","link":"https://acme.example.com/dashboard#/export/x.y",` +
		`"size_bytes":"1048576"}}`
	if string(body) != want {
		t.Errorf("body =\n%s\nwant\n%s", body, want)
	}
	bad := m
	bad.Fields = map[string]string{FieldCompanyName: "Acme", FieldLink: e.Link,
		FieldExpiresAt: m.Fields[FieldExpiresAt], FieldSizeBytes: "-1"}
	if err := bad.Check(contractNow); !errors.Is(err, ErrRefused) {
		t.Errorf("a negative size = %v; want ErrRefused", err)
	}
	bad.Fields[FieldSizeBytes] = "01"
	if err := bad.Check(contractNow); !errors.Is(err, ErrRefused) {
		t.Errorf("a size with a leading zero = %v; want ErrRefused", err)
	}
	delete(bad.Fields, FieldSizeBytes)
	if err := bad.Check(contractNow); !errors.Is(err, ErrRefused) {
		t.Errorf("no size = %v; want ErrRefused", err)
	}
}
