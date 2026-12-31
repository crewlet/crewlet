package config

import (
	"bytes"
	"encoding/base64"
	"errors"
	"strings"
	"testing"
)

// mailKey is a key the hook would take: 32 bytes, standard base64.
var mailKey = base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{7}, 32))

func mailBlock() PlatformMail {
	return PlatformMail{URL: "http://mail-hook.example.internal/v1/mail",
		KeyID: "6f1c0a9e2b7d4c3a8e5f1b2c3d4e5f60", Key: mailKey}
}

// UNSET IS OFF, and off is valid: the engine mails nobody a link.
func TestAnUnsetPlatformMailBlockIsOff(t *testing.T) {
	t.Parallel()
	var m PlatformMail
	if m.On() {
		t.Error("the zero block hands mail to a hook")
	}
	if err := m.validate(field("platform_mail"), "https://crewlet.example.com"); err != nil {
		t.Errorf("the zero block is refused: %v", err)
	}
	b := serving()
	if err := b.Validate(); err != nil {
		t.Errorf("a node with no platform_mail is refused: %v", err)
	}
}

// A WHOLE BLOCK IS ON, its key decoded, with an https external_url on the
// default port, whose links are the only kind the hook takes.
func TestAWholePlatformMailBlockIsOn(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, url, external string
		key                 []byte
	}{
		{"http, 32-byte key", "http://mail-hook.example.internal/v1/mail", "https://crewlet.example.com", bytes.Repeat([]byte{7}, 32)},
		{"https, 64-byte key", "https://mail.example.com/v1/mail", "https://crewlet.example.com:443/", bytes.Repeat([]byte{9}, 64)},
		{"no external_url on this node", "https://mail.example.com/v1/mail", "", bytes.Repeat([]byte{7}, 32)},
	} {
		m := mailBlock()
		m.URL, m.Key = c.url, base64.StdEncoding.EncodeToString(c.key)
		if err := m.validate(field("platform_mail"), c.external); err != nil {
			t.Errorf("%s: refused: %v", c.name, err)
			continue
		}
		if key, err := m.SigningKey(); err != nil || !bytes.Equal(key, c.key) || !m.On() {
			t.Errorf("%s: on %v, key %x, %v", c.name, m.On(), key, err)
		}
	}
	b := serving()
	b.PlatformMail = mailBlock()
	if err := b.Validate(); err != nil {
		t.Errorf("a serving node with platform_mail is refused: %v", err)
	}
}

// EVERY WRONG BLOCK IS REFUSED NAMING THE FIELD TO CHANGE, and never echoing
// the key: a refusal is printed and logged.
func TestAWrongPlatformMailBlockIsRefusedNamingItsField(t *testing.T) {
	t.Parallel()
	short := base64.StdEncoding.EncodeToString([]byte("sixteen-byte-key"))
	long := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{1}, 65))
	for name, c := range map[string]struct {
		change   func(*PlatformMail)
		external string
		field    string
		want     error
	}{
		"key and id without url": {func(m *PlatformMail) { m.URL = "" }, "", "platform_mail.url", ErrMissing},
		"another scheme":         {func(m *PlatformMail) { m.URL = "ftp://mail.example.com/v1/mail" }, "", "platform_mail.url", ErrShape},
		"a relative url":         {func(m *PlatformMail) { m.URL = "/v1/mail" }, "", "platform_mail.url", ErrShape},
		"user information":       {func(m *PlatformMail) { m.URL = "https://ada:pw@mail.example.com/v1/mail" }, "", "platform_mail.url", ErrShape},
		"a query":                {func(m *PlatformMail) { m.URL = "https://mail.example.com/v1/mail?k=1" }, "", "platform_mail.url", ErrShape},
		"a url past 2048":        {func(m *PlatformMail) { m.URL = "https://mail.example.com/" + strings.Repeat("a", 2048) }, "", "platform_mail.url", ErrShape},
		"an uppercase key id":    {func(m *PlatformMail) { m.KeyID = "6F1C0A9E2B7D4C3A8E5F1B2C3D4E5F60" }, "", "platform_mail.key_id", ErrShape},
		"a short key id":         {func(m *PlatformMail) { m.KeyID = "6f1c0a9e" }, "", "platform_mail.key_id", ErrShape},
		"no key":                 {func(m *PlatformMail) { m.Key = "" }, "", "platform_mail.key", ErrMissing},
		"a key not base64":       {func(m *PlatformMail) { m.Key = "not base64!" }, "", "platform_mail.key", ErrShape},
		"a 16-byte key":          {func(m *PlatformMail) { m.Key = short }, "", "platform_mail.key", ErrOutOfRange},
		"a 65-byte key":          {func(m *PlatformMail) { m.Key = long }, "", "platform_mail.key", ErrOutOfRange},
		"links over http":        {func(*PlatformMail) {}, "http://crewlet.example.com", "api.external_url", ErrConflict},
		"links on another port":  {func(*PlatformMail) {}, "https://crewlet.example.com:8443", "api.external_url", ErrConflict},
	} {
		m := mailBlock()
		c.change(&m)
		err := m.validate(field("platform_mail"), c.external)
		if !errors.Is(err, c.want) {
			t.Errorf("%s: %v, want %v", name, err, c.want)
			continue
		}
		if got := Problems(err); len(got) != 1 || got[0].Path != c.field {
			t.Errorf("%s: %v does not name %s alone", name, err, c.field)
		}
		for _, key := range []string{mailKey, short, long} {
			if strings.Contains(err.Error(), key) {
				t.Errorf("%s: the refusal echoes the key: %v", name, err)
			}
		}
	}
}

// THE KEY IS A CREDENTIAL POSITION: marked secret, so the schema marks it,
// every redaction masks it, and an operator writes it as a ${VAR}, which
// Tier A resolves before decoding.
func TestThePlatformMailKeyIsACredentialPosition(t *testing.T) {
	t.Setenv("CREWLET_TEST_MAIL_KEY", mailKey)
	b, err := ParseBootstrap([]byte(`
platform_mail:
  url: http://mail-hook.example.internal/v1/mail
  key_id: 6f1c0a9e2b7d4c3a8e5f1b2c3d4e5f60
  key: "${CREWLET_TEST_MAIL_KEY}"
stream:
  store_dir: /var/lib/crewlet/stream
secrets:
  active_key_id: k1
  keys:
    - id: k1
      material: "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA="
`), EnvOnly())
	if err != nil {
		t.Fatalf("a block whose key is a reference: %v", err)
	}
	if key, err := b.PlatformMail.SigningKey(); err != nil || !bytes.Equal(key, bytes.Repeat([]byte{7}, 32)) {
		t.Errorf("the reference resolved to %x, %v", key, err)
	}
	defs, _ := schemaDoc(t, TierBootstrap)["$defs"].(map[string]any)
	block, _ := defs["PlatformMail"].(map[string]any)
	props, _ := block["properties"].(map[string]any)
	key, _ := props["key"].(map[string]any)
	if key[secretKeyword] != true {
		t.Errorf("the schema does not mark platform_mail.key %s: %v", secretKeyword, key)
	}
	if id, _ := props["key_id"].(map[string]any); id[secretKeyword] != nil {
		t.Errorf("the schema marks platform_mail.key_id a credential, which it is not: %v", id)
	}
}
