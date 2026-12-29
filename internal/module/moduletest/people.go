package moduletest

import (
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/config"
)

// Peopled is the desk as an app that a company's people have accounts at, by which an agent
// mentions them there.
func Peopled() string {
	return strings.Replace(Desk, "\nauth:\n", `
people:
  label: Desk member ID
  hint: Open your profile and copy the ID.
  mention: "@{id}"
auth:
`, 1)
}

// CompanyAtDesk is the company of doc, connected to the [Peopled] desk: for a test whose
// people have accounts there (`accounts: {desk: …}`). doc says nothing of modules or
// integrations itself.
func CompanyAtDesk(t testing.TB, doc string) *config.Company {
	t.Helper()
	c, err := config.ParseCompanyDocument([]byte(strings.TrimSpace(doc) + "\n" + Installed + "integrations: {desk: {}}\n"))
	if err == nil {
		err = c.JudgeModules(t.Context(), Packages{Digest: Peopled()}, (*config.Company).Validate)
	}
	if err != nil {
		t.Fatalf("a company with people at the desk: %v", err)
	}
	return c
}
