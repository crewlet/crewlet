package config_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/module/moduletest"
)

// A RULE IS TOLD THAT ITS CHECKS ARE NEVER READ where that is known: the company has no
// code host, or its own code is under other owners at each. An owner behind a ${VAR} is not
// known here, and neither is what a module does before it is read.
func TestARuleIsToldOfChecksThatAreNeverRead(t *testing.T) {
	t.Parallel()
	const none, outside = "Required checks without a code host", "Required checks outside your code"
	installed := strings.ReplaceAll(moduletest.Installed, "desk", "forge")
	forge := func(group string) string { return "  forge: {settings: {group: " + group + "}}\n" }
	const github = "  github: {enabled: true, webhook_secret: s, provisioning: {org: Acme}}\n"
	for name, c := range map[string]struct {
		installed, connected, repo string
		want                       string
	}{
		"no code host":                          {"", "", "acme/api", none},
		"a module nobody connected":             {installed, "", "acme/api", none},
		"a module that hosts no code":           {moduletest.Installed, "  desk: {}\n", "acme/api", none},
		"a module's":                            {installed, forge("Acme"), "acme/api", ""},
		"another owner's there":                 {installed, forge("Acme"), "other/api", outside},
		"an owner that only begins the same":    {installed, forge("Acme"), "acme-labs/api", outside},
		"in the group it names":                 {installed, forge("acme/platform"), "Acme/Platform/api", ""},
		"beside the group it names":             {installed, forge("acme/platform"), "acme/api", outside},
		"behind a variable":                     {installed, forge(`"${GROUP}"`), "other/api", ""},
		"in a group nobody named yet":           {installed, "  forge: {settings: {}}\n", "other/api", ""},
		"GitHub's":                              {"", github, "acme/api", ""},
		"outside GitHub, and there is a module": {installed, github + forge("other"), "other/api", ""},
		"outside both":                          {installed, github + forge("other"), "third/api", outside},
		"outside GitHub, behind a variable":     {installed, github + forge(`"${GROUP}"`), "other/api", ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			doc := strings.Replace(delegatedDoc(t, "    - {kinds: [pr_merge], delegates: [security-a], escalate_to: [ops-lead], "+
				"required_checks: [{repo: "+c.repo+", branch: main, checks: [test]}]}\n"), "integrations:\n", "integrations:\n"+c.connected, 1)
			company, err := config.ParseCompanyDocument([]byte(c.installed + doc))
			if err != nil {
				t.Fatal(err)
			}
			told := func() []string {
				var out []string
				for _, w := range company.Warnings() {
					if w.Item == c.repo {
						out = append(out, w.Title)
					}
				}
				return out
			}
			if c.connected != "" && c.installed != "" {
				if got := told(); len(got) != 0 {
					t.Errorf("before the module is read it is told %q", got)
				}
			}
			if c.installed != "" {
				definition := moduletest.Forge
				if c.installed == moduletest.Installed {
					definition = moduletest.Desk
				}
				if err := company.AttachModules(t.Context(), moduletest.Packages{moduletest.Digest: definition}); err != nil {
					t.Fatal(err)
				}
			}
			want := []string{c.want}
			if c.want == "" {
				want = nil
			}
			if got := told(); !slices.Equal(got, want) {
				t.Errorf("a rule for %s is told %q, want %q", c.repo, got, want)
			}
		})
	}
}
