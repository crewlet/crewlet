package config_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/module"
)

const (
	stripeDigest = "sha256:" + "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	otherDigest  = "sha256:" + "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
)

// packages is a place modules are read from, by digest.
type packages map[string]*module.Definition

func (p packages) Definition(_ context.Context, _ string, m config.Module) (*module.Definition, error) {
	if d, ok := p[m.Digest]; ok {
		return d, nil
	}
	return nil, errors.New("the registry did not answer")
}

// withModules is a company whose document says modules.
func withModules(t *testing.T, modules string) *config.Company {
	t.Helper()
	c, err := config.ParseCompanyDocument([]byte("name: Acme\nmodules:\n" + modules))
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// moduleFaults is the path of each problem in err, in order.
func moduleFaults(err error) []string {
	var out []string
	for _, p := range config.Problems(err) {
		out = append(out, p.Path)
	}
	return out
}

const stripe = `  stripe:
    source: ghcr.io/acme/crewlet-stripe
    version: 2.1.0
    digest: ` + stripeDigest + "\n"

// A COMPANY IS JUDGED WITH ITS MODULES OR NOT AT ALL: one whose module was not
// read is refused by both sets of rules, and said to be missing exactly once.
func TestAModuleThatWasNotReadRefusesTheCompany(t *testing.T) {
	t.Parallel()
	for name, rules := range map[string]func(*config.Company) error{
		"a write": (*config.Company).Validate, "an apply": (*config.Company).ValidateRunnable} {
		if got := moduleFaults(rules(withModules(t, stripe))); !slices.Equal(got, []string{"modules.stripe"}) {
			t.Errorf("%s of a company whose modules nobody read finds %q", name, got)
		}
		err := withModules(t, stripe).JudgeModules(t.Context(), packages{}, rules)
		if !errors.Is(err, config.ErrModuleUnavailable) || !strings.Contains(err.Error(), "the registry did not answer") ||
			len(moduleFaults(err)) != 1 {
			t.Errorf("%s of a company whose module can't be had says %v", name, err)
		}
		c := withModules(t, stripe)
		if err := c.JudgeModules(t.Context(), packages{stripeDigest: {Version: "2.1.0"}}, rules); err != nil {
			t.Errorf("%s of a company whose module was read: %v", name, err)
		}
		if d, ok := c.Module("stripe"); !ok || d.Version != "2.1.0" {
			t.Errorf("the module reads %+v (%v)", d, ok)
		}
	}
}

func TestEveryFaultOfAModuleIsNamedAtOnce(t *testing.T) {
	t.Parallel()
	c := withModules(t, stripe+`  datadog: {version: 1.0.0, digest: `+otherDigest+`}
  Bad-Name: {version: one, digest: `+otherDigest+`}
  empty: {}
  tagged: {source: "ghcr.io/acme/tagged:1.0.0", version: 1.0.0, digest: `+otherDigest+`}
  addressed: {source: "https://ghcr.io/acme/x", version: 1.0.0, digest: "sha256:12"}
`)
	err := c.JudgeModules(t.Context(), packages{stripeDigest: {Version: "2.0.0"}, otherDigest: {Version: "1.0.0"}},
		(*config.Company).Validate)
	got := moduleFaults(err)
	slices.Sort(got)
	want := []string{
		"modules.Bad-Name", "modules.Bad-Name.version", // the name, the version's shape
		"modules.Bad-Name.version", // and the version the package itself says
		"modules.addressed.digest", "modules.addressed.source",
		"modules.datadog",
		"modules.empty.digest", "modules.empty.version",
		"modules.stripe.version",
		"modules.tagged.source",
	}
	if !slices.Equal(got, want) {
		t.Errorf("found\n %q\nwant\n %q\nin %v", got, want, err)
	}
}

// A LATER BUILD'S OWN INTEGRATION never stops a company that connected a module
// under its name first: the name is judged when it is written, not when it runs.
// A page of the dashboard's own takes its name too.
func TestAModulesNameIsJudgedOnlyWhenItIsWritten(t *testing.T) {
	t.Parallel()
	c := withModules(t, `  datadog: {version: 1.0.0, digest: `+otherDigest+`}
  google: {version: 1.0.0, digest: `+otherDigest+`}
  store: {version: 1.0.0, digest: `+otherDigest+"}\n")
	if err := c.JudgeModules(t.Context(), packages{otherDigest: {Version: "1.0.0"}},
		(*config.Company).ValidateRunnable); err != nil {
		t.Errorf("a stored company does not run: %v", err)
	}
	if err := c.Validate(); !slices.Equal(moduleFaults(err), []string{"modules.datadog", "modules.google", "modules.store"}) {
		t.Errorf("a written one says %v", err)
	}
}

// A COMPANY NAMES AT MOST A HUNDRED MODULES, judged where they are written.
func TestACompanyNamesAHundredModulesAtMost(t *testing.T) {
	t.Parallel()
	var modules strings.Builder
	for i := range config.MaxModules {
		fmt.Fprintf(&modules, "  m%d: {version: 1.0.0, digest: %s}\n", i, otherDigest)
	}
	from := packages{otherDigest: {Version: "1.0.0"}}
	if err := withModules(t, modules.String()).JudgeModules(t.Context(), from, (*config.Company).Validate); err != nil {
		t.Errorf("%d modules are refused: %v", config.MaxModules, err)
	}
	fmt.Fprintf(&modules, "  more: {version: 1.0.0, digest: %s}\n", otherDigest)
	full := withModules(t, modules.String())
	if err := full.JudgeModules(t.Context(), from, (*config.Company).Validate); !slices.Equal(moduleFaults(err), []string{"modules"}) {
		t.Errorf("one more says %v", err)
	}
	if err := full.ValidateRunnable(); err != nil {
		t.Errorf("a stored company with one more does not run: %v", err)
	}
}

// THE DEFINITION IS THE DIGEST'S: a document whose digest moved after its
// modules were read reads as one whose modules were not.
func TestAMovedDigestLeavesTheOldDefinitionBehind(t *testing.T) {
	t.Parallel()
	c := withModules(t, stripe)
	if err := c.AttachModules(t.Context(), packages{stripeDigest: {Version: "2.1.0"}}); err != nil {
		t.Fatal(err)
	}
	if _, ok := c.Redact().Module("stripe"); !ok {
		t.Error("the redacted copy lost what was read")
	}
	m := c.Modules["stripe"]
	m.Digest = otherDigest
	c.Modules["stripe"] = m
	if d, ok := c.Module("stripe"); ok {
		t.Errorf("the new digest answers the old definition %+v", d)
	}
	if _, ok := c.Module("linear"); ok {
		t.Error("a module the company doesn't name was answered")
	}
	document, err := json.Marshal(c)
	if err != nil || strings.Contains(string(document), "attached") {
		t.Errorf("what was read is written into the document: %s, %v", document, err)
	}
}
