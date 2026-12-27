package config

import (
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/secrets"
)

// settingsBy is b's settings by path.
func settingsBy(t *testing.T, b *Bootstrap) map[string]NodeSetting {
	t.Helper()
	settings, err := b.Settings()
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]NodeSetting{}
	for _, s := range settings {
		if _, twice := out[s.Path]; twice {
			t.Errorf("%s is listed twice", s.Path)
		}
		out[s.Path] = s
	}
	return out
}

// EVERY VALUE IS LISTED WITH WHETHER THE FILE GIVES IT: one that is this build's default
// is not the file's, written out or not, since the next build may move it; and a default
// the file empties is, holding nothing.
//
// Mutations: call a default given; leave out an emptied one; drop every `false`, which
// a pointer gives as a setting.
func TestANodesSettingsSayWhichItsFileGives(t *testing.T) {
	t.Parallel()
	b := DefaultBootstrap()
	b.Store.Path = DefaultStorePath
	unset := settingsBy(t, &b)
	for path, s := range unset {
		if s.Given {
			t.Errorf("a file that gives nothing gives %s: %+v", path, s)
		}
	}
	if s := unset["store.path"]; s.Held != DefaultStorePath {
		t.Errorf("the default path is listed as %+v, want %s", s, DefaultStorePath)
	}
	off, days := false, 0
	b.Store.Path, b.API.Host, b.API.Port = "/srv/crewlet/crewlet.db", "", 8443
	b.Backup.Enabled, b.Backup.KeepDaily = &off, &days
	b.API.Auth.Tokens = []APIToken{{ID: "ops", TokenSHA256: strings.Repeat("a", 64), Grants: []iam.Grant{iam.GrantAdmin, iam.GrantWorklet}}}
	want := map[string]string{
		"store.path": "/srv/crewlet/crewlet.db", "api.port": "8443", "api.host": "",
		"backup.enabled": "false", "backup.keep_daily": "0",
		"api.auth.tokens[0].id": "ops", "api.auth.tokens[0].token_sha256": strings.Repeat("a", 64),
		"api.auth.tokens[0].grants[0]": "admin", "api.auth.tokens[0].grants[1]": "worklet",
	}
	got := settingsBy(t, &b)
	for path, value := range want {
		if got[path] != (NodeSetting{Path: path, Shown: value, Held: value, Given: true}) {
			t.Errorf("%s is listed as %+v, want %q, given", path, got[path], value)
		}
	}
	for path, s := range got {
		if _, ours := want[path]; !ours && (s.Given || s != unset[path]) {
			t.Errorf("%s is listed as %+v, which the file does not give", path, s)
		}
	}
}

// A CREDENTIAL IS HELD TO COMPARE BY AND NEVER SHOWN, in a field that declares one and
// in an address that carries one alike, with a scheme or without; and nothing of a key's
// material is held at all.
//
// Mutations: show what is held; show an address as it is given; look at the first of a
// list alone; leave the patterns out of what is shown; leave the material in.
func TestANodesSettingsShowNoCredential(t *testing.T) {
	t.Parallel()
	key, err := secrets.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	const token, password = "ops-token-9f27c1d40b6e", "br0ker-passw0rd"
	pasted := "xoxb-" + strings.Repeat("a1", 12)
	b := DefaultBootstrap()
	b.Secrets = Secrets{ActiveKeyID: "k2", Keys: []SecretKey{{ID: "k2", Material: secrets.EncodeKey(key)}}}
	b.API.Auth.Tokens = []APIToken{{ID: "ops", Token: token}}
	b.Stream = Stream{Type: StreamNATS,
		URL: "nats://crewlet:" + password + "@broker.example.com:4222,crewlet:" + password + "@broker-2.example.com:4222"}
	b.Store.Path = "/srv/" + pasted + "/crewlet.db"
	got := settingsBy(t, &b)
	for path, held := range map[string]string{"api.auth.tokens[0].token": token, "stream.url": b.Stream.URL,
		"store.path": b.Store.Path} {
		if s := got[path]; s.Held != held || s.Shown == held || s.Shown == "" {
			t.Errorf("%s is listed as %+v, want its value held and masked", path, s)
		}
	}
	if s := got["stream.url"]; s.Shown != "nats://broker.example.com:4222,broker-2.example.com:4222" {
		t.Errorf("the addresses read %q, want everything but what they sign in with", s.Shown)
	}
	for _, s := range got {
		if strings.Contains(s.Shown, token) || strings.Contains(s.Shown, password) || strings.Contains(s.Shown, pasted) {
			t.Errorf("%s shows a credential: %q", s.Path, s.Shown)
		}
		if strings.Contains(s.Held, b.Secrets.Keys[0].Material) {
			t.Errorf("%s holds a key's material", s.Path)
		}
	}
	if b.Secrets.Keys[0].Material != secrets.EncodeKey(key) {
		t.Error("listing the settings took the material out of the node's own keyring")
	}
	if ids := []string{got["secrets.active_key_id"].Shown, got["secrets.keys[0].id"].Shown}; !slices.Equal(ids, []string{"k2", "k2"}) {
		t.Errorf("the keyring is listed by the ids %q, want k2 twice: they say a rotation", ids)
	}
}

// AN ADDRESS IS SHOWN WITHOUT WHAT IT SIGNS IN WITH, and only an address: an e-mail address and a path with an
// @ in it are shown whole. A bare name before the @ is a credential in a broker's address alone.
//
// Mutations: cut at every @; leave a bare token in a broker's address; read the first of a list alone.
func TestOnlyASignInIsCutFromWhatIsShown(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ setting, given, shown string }{
		{"retention.backup_owner", "jane@example.com", "jane@example.com"},
		{"retention.backup_owner", "Jane <jane@example.com>, ops@example.com", "Jane <jane@example.com>, ops@example.com"},
		{"store.path", "/srv/crewlet@prod/crewlet.db", "/srv/crewlet@prod/crewlet.db"},
		{"platform_mail.url", "https://hook:s3cret@mail.example.com/in", "https://mail.example.com/in"},
		{"platform_mail.url", "hook:s3cret@mail.example.com", "mail.example.com"},
		{"stream.url", "s3cret@b1.example.com:4222,nats://u:p@b2.example.com", "b1.example.com:4222,nats://b2.example.com"},
		{"stream.cluster.peers", "nats://s3cret@b1.example.com:6222", "nats://b1.example.com:6222"},
	} {
		if got := shownText(tc.setting, tc.given); got != tc.shown {
			t.Errorf("%s: %q is shown as %q, want %q", tc.setting, tc.given, got, tc.shown)
		}
	}
	b := DefaultBootstrap()
	b.Retention.BackupOwner = "jane@example.com"
	b.Stream.Leaf.URLs = []string{"b1.example.com:7422", "s3cret@b2.example.com:7422"}
	got := settingsBy(t, &b)
	var shown []string
	for _, path := range []string{"retention.backup_owner", "stream.leaf.urls[0]", "stream.leaf.urls[1]"} {
		shown = append(shown, got[path].Shown)
	}
	if want := []string{"jane@example.com", "b1.example.com:7422", "b2.example.com:7422"}; !slices.Equal(shown, want) {
		t.Errorf("a node says its settings are %q, want %q", shown, want)
	}
}
