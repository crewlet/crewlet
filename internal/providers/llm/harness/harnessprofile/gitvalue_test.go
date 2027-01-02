package harnessprofile

import (
	"encoding/base64"
	"maps"
	"slices"
	"strings"
	"testing"
)

// gitValueEnv is setting set to value, as git reads its configuration off the
// environment.
func gitValueEnv(setting, value string) map[string]string {
	return map[string]string{"GIT_CONFIG_COUNT": "1", "GIT_CONFIG_KEY_0": setting, "GIT_CONFIG_VALUE_0": value}
}

// A GIT SETTING'S VALUE IS JUDGED BY THE SETTING ITS KEY NAMES, and gives its secret as
// whatever reads the setting would print it: a header's credential, an address's
// password, a password whole. One whose key is missing is judged by its form.
//
// Mutation: read one of the settings as any other, or none for a value with no key → red.
func TestAGitSettingsValueIsJudgedByItsKey(t *testing.T) {
	t.Parallel()
	const secret = "made-up-secret"
	basic := base64.StdEncoding.EncodeToString([]byte("user:" + secret))
	for _, c := range []struct{ setting, value, want string }{
		{"http.extraHeader", "Authorization: Bearer " + secret, secret},
		{"HTTP.ExtraHeader", "PRIVATE-TOKEN:" + secret, secret},
		{"http.https://git.example.com/.extraHeader", "Authorization: Basic " + basic, secret},
		{"http.extraHeader", "X-Vendors-Own: " + secret, secret},
		{"http.proxy", "http://user:" + secret + "@proxy.example.com:3128", secret},
		{"http.proxy", "user:" + secret + "@proxy.example.com:3128", secret},
		{"remote.origin.proxy", "http://" + secret + "@proxy.example.com", secret},
		{"url.https://git.example.com/.insteadOf", "https://user:" + secret + "@old.example.com/", secret},
		{"remote.origin.url", "https://" + secret + "@git.example.com/a/b.git", secret},
		{"sendemail.smtpPass", secret, secret},
		{"sendemail.work.smtpPass", secret, secret},
		{"imap.pass", secret, secret},
		{"github.token", secret, secret},
		{"credential.helper", `!f() { printf 'password=%s\n' ` + secret + `; }; f`, ""},
		{"credential.https://git.example.com.helper", `!f() { test "$1" = get && echo "password=` + secret + `"; }; f`, ""},
		{"credential.helper", "!echo credential='" + secret + "'", ""},
		// No key that names its setting.
		{"", "Authorization: Bearer " + secret, secret},
		{"", "private-token: " + secret, secret},
		{"", "https://user:" + secret + "@git.example.com/", secret},
		{"", `!echo password=` + secret, ""},
		{"", `!f() { printf 'password=%s\n' ` + secret + `; }; f`, ""},
		{"", "!echo credential='" + secret + "'", ""},
	} {
		env := gitValueEnv(c.setting, c.value)
		if c.setting == "" {
			delete(env, "GIT_CONFIG_KEY_0")
		}
		want := c.want
		if want == "" {
			want = c.value
		}
		if got := GitValueSecrets(env, "GIT_CONFIG_VALUE_0"); !slices.Contains(got, want) {
			t.Errorf("%q = %q: its secrets are %q, want %q among them", c.setting, c.value, got, want)
		}
		if !CarriesCredential(env, "GIT_CONFIG_VALUE_0") {
			t.Errorf("%q = %q is said to carry none", c.setting, c.value)
		}
	}
}

// AN ORDINARY GIT SETTING HOLDS NO SECRET, AND A PROFILE MAY SET IT: git's own settings
// whose names come near a credential's among them, and a helper that reads its answer
// elsewhere.
//
// Mutation: take a user name over ssh, a helper that answers from a variable, every
// setting's value, or trailer.<name>.key for a secret → red.
func TestAnOrdinaryGitSettingIsNoCredential(t *testing.T) {
	t.Parallel()
	for _, c := range [][2]string{
		{"user.name", "The Operator"}, {"user.email", "operator@example.com"},
		{"user.signingKey", "key::ssh-ed25519 AAAAC3NzaC1lZDI1NTE5"}, {"user.signingKey", "3AA5C34371567BD2"},
		{"gpg.ssh.defaultKeyCommand", "ssh-add -L"}, {"gpg.ssh.allowedSignersFile", "~/.ssh/allowed"},
		{"core.sshCommand", "ssh -i ~/.ssh/deploy -o IdentitiesOnly=yes"}, {"core.askPass", "/usr/bin/ksshaskpass"},
		{"core.editor", "vim"}, {"core.abbrev", "12"}, {"core.gitProxy", "proxy-command for example.com"},
		{"credential.helper", ""}, {"credential.helper", "store --file=/run/secrets/git"},
		{"credential.helper", "cache --timeout=3600"}, {"credential.helper", "!gh auth git-credential"},
		{"credential.https://github.com.helper", "!/usr/bin/glab auth git-credential"},
		{"credential.helper", "!aws codecommit credential-helper $@"},
		{"credential.helper", `!f() { echo username=x; echo "password=$GITHUB_TOKEN"; }; f`},
		{"credential.helper", `!f() { printf 'password=%s\n' "${GH_TOKEN}"; }; f`},
		{"credential.helper", `!f() { echo "password=$(cat /run/secrets/git)"; }; f`},
		{"credential.helper", `!f() { printf password=; cat /run/secrets/git; }; f`},
		{"credential.helper", `!sed 's/^/password=/' /run/secrets/git`},
		{"credential.username", "operator"}, {"credential.useHttpPath", "true"},
		{"url.https://github.com/.insteadOf", "git@github.com:"},
		{"url.https://github.com/.insteadOf", "ssh://git@github.com/"},
		{"url.ssh://git.example.com/.pushInsteadOf", "ssh://deploy@git.example.com/"},
		{"remote.origin.url", "https://git@git.example.com/a/b.git"},
		{"remote.origin.fetch", "+refs/heads/*:refs/remotes/origin/*"},
		{"http.proxy", "http://proxy.example.com:3128"}, {"http.proxy", "proxy.example.com:3128"}, {"http.proxy", ""},
		{"http.sslVerify", "true"}, {"http.sslKey", "/etc/ssl/client.pem"}, {"http.sslKeyType", "PEM"},
		{"http.sslCertPasswordProtected", "true"}, {"http.cookieFile", "/run/cookies"}, {"http.saveCookies", "false"},
		{"http.emptyAuth", "true"}, {"http.proactiveAuth", "auto"}, {"http.proxyAuthMethod", "basic"},
		{"http.pinnedPubkey", "sha256//AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA="}, {"http.extraHeader", ""},
		{"http.userAgent", "git/2.55"}, {"imap.authMethod", "CRAM-MD5"}, {"transfer.credentialsInUrl", "die"},
		{"sendemail.smtpUser", "operator@example.com"}, {"trailer.sign.key", "Signed-off-by: "},
		{"format.headers", "Organization: Example"}, {"interactive.singleKey", "true"},
		{"alias.who", "log -1 --format=who:%an"}, {"alias.tree", "!git log --graph --format='%h %s'"},
		{"log.date", "format:%Y-%m-%d %H:%M"}, {"protocol.version", "2"},
		{"", "true"}, {"", "ssh://git@github.com/"}, {"", "X-Team: platform"}, {"", "!gh auth git-credential"},
	} {
		env := gitValueEnv(c[0], c[1])
		if c[0] == "" {
			delete(env, "GIT_CONFIG_KEY_0")
		}
		if got := GitValueSecrets(env, "GIT_CONFIG_VALUE_0"); len(got) > 0 {
			t.Errorf("%q = %q is taken to hold %q", c[0], c[1], got)
		}
		if p := (Profile{Env: env}); p.ValidateCredentials("own") != nil {
			t.Errorf("a profile may not set %q to %q: %v", c[0], c[1], p.ValidateCredentials("own"))
		}
	}
	env := map[string]string{"GIT_CONFIG_KEY_0": "http.extraHeader", "GIT_CONFIG_VALUE_": "Cookie: made-up-secret",
		"GIT_CONFIG_VALUE_A": "Cookie: made-up-secret", "MY_GIT_CONFIG_VALUE_0": "Cookie: made-up-secret"}
	for name := range env {
		if got := GitValueSecrets(env, name); got != nil {
			t.Errorf("%s, no value of git's, is taken to hold %q", name, got)
		}
	}
}

// A CREDENTIAL GIVEN TO A GIT SETTING IS REFUSED wherever a profile sets variables, which
// are stored and shown unredacted, each place judging the value beside its own key.
//
// Mutation: judge one of the places by the variable's name alone, or say of a variable that
// is none of git's that it gives a git setting one → red.
func TestACredentialGivenToAGitSettingIsRefused(t *testing.T) {
	t.Parallel()
	env := gitValueEnv("http.extraHeader", "Authorization: Bearer made-up-secret")
	for place, set := range map[string]func(p *Profile){
		"env":              func(p *Profile) { p.Env = env },
		"isolation_env":    func(p *Profile) { p.IsolationEnv = env },
		"subscription_env": func(p *Profile) { p.SubscriptionEnv = env },
		"mcp.env":          func(p *Profile) { p.MCP = &MCP{Env: env} },
	} {
		p, ok := Builtin("claude-code")
		if !ok {
			t.Fatal("no built-in claude-code profile")
		}
		set(&p)
		if err := p.ValidateCredentials("claude-code"); err == nil || !strings.Contains(err.Error(), place+" ") ||
			!strings.Contains(err.Error(), "GIT_CONFIG_VALUE_0") || strings.Contains(err.Error(), "made-up-secret") {
			t.Errorf("%s: err = %v, want it refused by the variable's name", place, err)
		}
	}
	// The profile's own token_env is refused whatever its name, as no setting of git's.
	p := Profile{TokenEnv: "VENDOR_LOGIN", IsolationEnv: map[string]string{"VENDOR_LOGIN": "x"}}
	if err := p.ValidateCredentials("own"); err == nil ||
		!strings.Contains(err.Error(), `isolation_env names "VENDOR_LOGIN", which is a credential variable`) {
		t.Errorf("a token_env in isolation_env: err = %v, want it named a credential variable", err)
	}
	var bad []string
	(&Profile{}).validateFence("model_read.fence", env, func(format string, _ ...any) { bad = append(bad, format) })
	if len(bad) != 1 {
		t.Errorf("a fence is refused %d times, want once", len(bad))
	}
	effort := map[string]any{"VENDOR_EFFORT": "{effort}"}
	for name, value := range maps.All(env) {
		effort[name] = value
	}
	_, err := Load("claude-code", map[string]any{"effort": map[string]any{"env": effort, "levels": []any{"high"}}})
	if err == nil || !strings.Contains(err.Error(), "effort.env sets GIT_CONFIG_VALUE_0") {
		t.Errorf("effort.env: err = %v, want it refused", err)
	}
}
