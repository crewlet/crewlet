package config

import (
	"strings"
	"testing"
)

// A ROUTE VARIABLE WHOSE VALUE IS NO ROUTE IS REFUSED, NAMING IT AND NEVER ITS
// VALUE. An entry's identity as a session's entry is built from the variables
// its profile declares a route, each cleaned to its route
// (harnessprofile.Profile.RouteValue); a literal value that parses as no
// address and no plain name, or whose path holds a key, would put what may be
// a credential in it. A ${VAR} is held to the same rule once resolved, when
// the entry is built.
//
// Mutation: admit the value, report it in the problem, or judge a ${VAR} before
// it resolves, and a row goes red.
func TestARouteVariableWhoseValueIsNoRouteIsRefused(t *testing.T) {
	t.Parallel()
	for value, refused := range map[string]bool{
		`"user:planted-1@gateway.example.com"`:                                     true,
		`"https://user:p#planted-2@gateway.example.com"`:                           true,
		`"https://gateway.example.com/sk-planted4plantedplantedplantedplanted/v1"`: true,
		`"gateway.example.com/sk-planted-5/v1"`:                                    true,
		`"https://user:planted-3@gateway.example.com/v1"`:                          false,
		`"https://gateway.example.com/v1"`:                                         false,
		`"${GATEWAY_URL}"`:                                                         false,
	} {
		doc := harnessEntry("harness: claude-code", "env: {ANTHROPIC_BASE_URL: "+value+"}")
		cfg, err := ParseCompanyDocument([]byte(doc))
		if err != nil {
			t.Fatalf("parse: %v", err)
		}
		var found *Problem
		for _, p := range Problems(cfg.Validate()) {
			if p.Path == "providers.llm.sub.env.ANTHROPIC_BASE_URL" {
				found = &p
			}
		}
		switch {
		case refused && (found == nil || found.Kind != "shape"):
			t.Errorf("ANTHROPIC_BASE_URL %s: problem %+v, want it refused", value, found)
		case refused && strings.Contains(found.Message, "planted"):
			t.Errorf("the refusal echoes the value: %s", found.Message)
		case !refused && found != nil:
			t.Errorf("ANTHROPIC_BASE_URL %s refused: %v", value, found)
		}
	}
}

// A NAME SOMEBODY CHOSE IS TAKEN AS THEY SPELL IT, for every harness reading it
// as a route: an AWS profile with a space, a domain-scoped Google project, a
// provider Hermes's configuration defines. One shaped like a key is refused
// without it, and so is a region that is none.
//
// Mutation: judge the variable's value without its name, and a row goes red.
func TestANameSomebodyChoseIsNotRefusedForItsSpelling(t *testing.T) {
	t.Parallel()
	const key = "sk-planted4plantedplantedplantedplanted"
	for _, tc := range []struct {
		harness, variable, value string
		refused                  bool
	}{
		{"claude-code", "AWS_PROFILE", "Prod Team", false},
		{"claude-code", "ANTHROPIC_VERTEX_PROJECT_ID", "example.com:my-project", false},
		{"antigravity-cli", "GOOGLE_CLOUD_PROJECT", "example.com:my-project", false},
		{"hermes", "AWS_PROFILE", "Prod Team", false},
		{"hermes", "AWS_CONFIG_FILE", "/etc/aws/prod team", false},
		{"opencode", "AWS_CONFIG_FILE", "aws/config", false},
		{"hermes", "VERTEX_PROJECT_ID", "example.com:my-project", false},
		{"hermes", "HERMES_INFERENCE_PROVIDER", "custom:local", false},
		{"claude-code", "AWS_PROFILE", "team " + key, true},
		{"hermes", "HERMES_INFERENCE_PROVIDER", "custom:" + key, true},
		{"claude-code", "AWS_REGION", "us planted 1", true},
		{"hermes", "AWS_REGION", "us planted 1", true},
	} {
		doc := harnessEntry("harness: "+tc.harness, "env: {"+tc.variable+": \""+tc.value+"\"}")
		cfg, err := ParseCompanyDocument([]byte(doc))
		if err != nil {
			t.Fatalf("parse: %v", err)
		}
		var found *Problem
		for _, p := range Problems(cfg.Validate()) {
			if strings.Contains(p.Message, "planted") {
				t.Errorf("%s %s: a problem holds the value: %s", tc.harness, tc.variable, p.Message)
			}
			if p.Path == "providers.llm.sub.env."+tc.variable {
				found = &p
			}
		}
		if (found != nil) != tc.refused {
			t.Errorf("%s %s %q: problem %+v, want it refused: %v", tc.harness, tc.variable, tc.value, found, tc.refused)
		}
	}
}

// AN IDENTITY VARIABLE THAT IS A CREDENTIAL IS REFUSED, overrides included,
// naming the entry and the variable: an entry's identity is built from its
// profile's identity_env, so a credential there would put the key in it. A
// credential is what the profile signs in by (token_env, api_key_env, a
// credential of sign_in_env, any credential-named variable under env_sign_in),
// so an OAuth host stays an identity variable where only listed names sign in.
// Several variables named by how they begin are held to it too, and never to a
// bare *, which would take in the whole env.
//
// Mutation: drop the refusal, judge identity_env by its names' words, skip
// env_sign_in or admit a bare *, and a row goes red.
func TestAnIdentityVariableThatIsACredentialIsRefused(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		harness, name string
		refused       string // why, as it says so, or "" for not
	}{
		{"claude-code", "ANTHROPIC_AUTH_TOKEN", "a credential"},
		{"claude-code", "ANTHROPIC_API_KEY", "a credential"},
		{"claude-code", "KIMI_OAUTH_HOST", ""},
		{"opencode", "OPENROUTER_API_KEY", "a credential"},
		{"opencode", "OPENROUTER_REGION", ""},
		{"claude-code", "VERTEX_REGION_*", ""},
		{"opencode", "OPENROUTER_KEY_*", "a credential"},
		{"claude-code", "*", "not an environment variable name"},
		{"claude-code", "CLAUDE_CONFIG_*", "sets to isolate"},
	} {
		doc := harnessEntry("harness: "+tc.harness, `overrides: {identity_env: ["`+tc.name+`"]}`)
		cfg, err := ParseCompanyDocument([]byte(doc))
		if err != nil {
			t.Fatalf("parse: %v", err)
		}
		var found *Problem
		for _, p := range Problems(cfg.Validate()) {
			if strings.HasPrefix(p.Path, "providers.llm.sub.overrides") && strings.Contains(p.Message, tc.name) {
				found = &p
			}
		}
		switch {
		case tc.refused != "" && (found == nil || !strings.Contains(found.Message, tc.refused)):
			t.Errorf("%s overrides.identity_env [%s]: problem %+v, want it refused as %s", tc.harness, tc.name, found, tc.refused)
		case tc.refused == "" && found != nil:
			t.Errorf("%s overrides.identity_env [%s] was refused: %+v", tc.harness, tc.name, found)
		}
	}
}
