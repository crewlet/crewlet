package config_test

import (
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/config"
)

// THE ADDRESS A VENDOR REACHES THIS DEPLOYMENT ON is refused here rather than
// discovered by the third-party app. Every webhook URL is built on it, so a
// value missing its scheme registers a hook the vendor reports as healthy and
// delivers nowhere, which is the exact failure this field exists to close.
//
// IT IS TIER A NOW. This used to be `integrations.public_base_url`, with the
// same shape rule and three more the tier forced: a whole `${VAR}` was legal
// there, the document stored it verbatim, and every caller had to read it
// through a resolver and decide what to do when nothing answered. Tier A
// expands before it decodes, so there is no such state and no such rule.
func TestAnExternalURLWithoutASchemeIsRefused(t *testing.T) {
	t.Parallel()
	for _, base := range []string{"crewlet.example.com", "//crewlet.example.com"} {
		t.Run(base, func(t *testing.T) {
			t.Parallel()
			b := config.RunnableBootstrap()
			b.API.Port = 8000
			b.API.ExternalURL = base
			err := b.Validate()
			if err == nil {
				t.Fatalf("external_url %q was accepted", base)
			}
			if !strings.Contains(err.Error(), "external_url") {
				t.Errorf("error %q does not name the field", err)
			}
		})
	}
}

// A TRAILING SLASH IS TRIMMED ONCE, here, rather than by each of the callers
// that build a URL on it. A base ending in "/" yields "…//webhooks/jira",
// which some vendors normalise, some reject, and some accept while signing the
// unnormalised form.
func TestTheExternalBaseIsTrimmed(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{
		"https://crewlet.example.com/":   "https://crewlet.example.com",
		"https://crewlet.example.com///": "https://crewlet.example.com",
		"  https://crewlet.example.com ": "https://crewlet.example.com",
		"":                               "",
	} {
		api := config.API{ExternalURL: in}
		if got := api.ExternalBase(); got != want {
			t.Errorf("ExternalBase() = %q, want %q", got, want)
		}
	}
}

// A CLOUD SITE GIVEN BY URL IS CLOUD, and is not asked for a signing secret
// it cannot use. Both validators used to decide "Cloud" from cloud_id alone,
// so https://acme.atlassian.net, which is how most companies write a Cloud
// site, was treated as Data Center and refused for lacking webhook_secret.
// Measured against a live Cloud site: the Jira hook there signs with the
// secret when given one, and the Confluence hooks carry a token instead, so
// neither is a field a Cloud config can be forced to hold.
func TestAnAtlassianCloudSiteByURLIsNotAskedForASigningSecret(t *testing.T) {
	t.Parallel()
	for _, block := range []string{"jira", "confluence"} {
		t.Run(block, func(t *testing.T) {
			t.Parallel()
			err := validateIntegrationDoc(t, block,
				"    url: https://acme.atlassian.net\n    token: t")
			if err != nil {
				t.Fatalf("a Cloud site by URL with no webhook_secret was refused: %v", err)
			}
		})
	}
}

// And a self-hosted address still is, because there the secret is the
// route's only credential.
func TestADataCenterURLStillNeedsASigningSecret(t *testing.T) {
	t.Parallel()
	for _, block := range []string{"jira", "confluence"} {
		t.Run(block, func(t *testing.T) {
			t.Parallel()
			err := validateIntegrationDoc(t, block,
				"    url: https://wiki.corp.example.com\n    token: t")
			if err == nil || !strings.Contains(err.Error(), "webhook_secret") {
				t.Fatalf("a Data Center site without webhook_secret was accepted: %v", err)
			}
		})
	}
}

// A URL WHOSE HOST IS A REFERENCE IS UNKNOWN, NOT DATA CENTER, in a company
// that declared nothing. Tier B keeps `${JIRA_URL}` verbatim, so validation
// sees no host at all; reading that as Data Center refused the guide's own
// example on the Forge relay for lacking a secret that route has no use for.
// A reference after a literal Cloud host is still Cloud, and one after a
// literal Data Center host is still asked (below).
func TestAReferencedAtlassianURLIsNotAskedForASigningSecret(t *testing.T) {
	t.Parallel()
	for _, block := range []string{"jira", "confluence"} {
		for _, url := range []string{`"${ATLASSIAN_URL}"`, `"https://acme.atlassian.net/${CONTEXT}"`} {
			t.Run(block+" "+url, func(t *testing.T) {
				t.Parallel()
				err := validateIntegrationDoc(t, block, "    url: "+url+"\n    token: t")
				if err != nil {
					t.Fatalf("a url whose deployment is unknown here was refused: %v", err)
				}
			})
		}
	}
}

// WHAT THE DOCUMENT SAYS IS NOT UNKNOWN. The branch that first exempted a
// referenced url exempted every url carrying a reference anywhere, so a Data
// Center company that said so in integrations.atlassian.deployment, or wrote
// its instance's host out and referenced only the context path, validated
// with no signing secret and was told nothing until the reconcile. The
// declaration decides what the host cannot, in both directions: Data Center
// is asked, and Cloud — an Isolated Cloud site at a base domain of its own
// included — is not. And a declaration of Data Center beside a host only
// Atlassian's Cloud answers on is refused, since no answer serves both.
func TestTheDeclaredDeploymentDecidesWhatTheURLCannot(t *testing.T) {
	t.Parallel()
	const (
		dataCenter = "    deployment: data_center"
		cloud      = "    deployment: cloud"
		// An organization block that says nothing about the deployment:
		// the form's default of Cloud is not a declaration, or every
		// company that wrote an organization id would have its
		// self-hosted Jira read as Cloud.
		silent = "    org_id: o-1"
	)
	for _, tc := range []struct {
		name, atlassian, url, wantErr string
	}{
		{"declared data center, referenced url", dataCenter, `"${ATLASSIAN_URL}"`, "webhook_secret"},
		{"nothing declared, referenced path", "", `"https://jira.corp.example.com/${CONTEXT}"`, "webhook_secret"},
		{"declared data center, referenced path", dataCenter, `"https://jira.corp.example.com/${CONTEXT}"`, "webhook_secret"},
		{"declared cloud, referenced url", cloud, `"${ATLASSIAN_URL}"`, ""},
		{"declared cloud, isolated cloud site", cloud, "https://acme.example-org.atlassian-isolated.net", ""},
		{"declared data center, cloud site", dataCenter, "https://acme.atlassian.net", "is an Atlassian Cloud address"},
		{"organization silent, self-hosted url", silent, "https://jira.corp.example.com", "webhook_secret"},
	} {
		for _, block := range []string{"jira", "confluence"} {
			t.Run(block+" "+tc.name, func(t *testing.T) {
				t.Parallel()
				body := "    url: " + tc.url + "\n    token: t"
				name := block
				if tc.atlassian != "" {
					// The organization block sits beside the product's.
					name = "atlassian"
					body = tc.atlassian + "\n  " + block + ":\n" + body
				}
				err := validateIntegrationDoc(t, name, body)
				switch {
				case tc.wantErr == "" && err != nil:
					t.Fatalf("refused: %v", err)
				case tc.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tc.wantErr)):
					t.Fatalf("want a refusal naming %q, got %v", tc.wantErr, err)
				}
			})
		}
	}
}
