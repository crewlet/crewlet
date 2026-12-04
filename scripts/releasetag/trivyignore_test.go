package main

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/crewlet/crewlet/internal/sourcetree"
)

// EVERY ACCEPTED FINDING IS ASSESSED, NARROWLY AND FOR A WHILE: the image scan
// reads .trivyignore.yaml, so an entry is an exception to the release gate. It
// names its reason, the exact package versions assessed (a new build of one is
// assessed again) and a review date, past which Trivy stops applying it.
// Mutation, red: drop an entry's expired_at, its statement, or a purl's version.
func TestEveryAcceptedFindingNamesItsVersionsReasonAndReviewDate(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile(filepath.Join(sourcetree.Root(t), ".trivyignore.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	var ignores struct {
		Vulnerabilities []struct {
			ID        string   `yaml:"id"`
			Purls     []string `yaml:"purls"`
			Paths     []string `yaml:"paths"`
			Statement string   `yaml:"statement"`
			ExpiredAt string   `yaml:"expired_at"`
		} `yaml:"vulnerabilities"`
	}
	if err = yaml.Unmarshal(raw, &ignores); err != nil {
		t.Fatal(err)
	}
	if len(ignores.Vulnerabilities) == 0 {
		t.Fatal(".trivyignore.yaml lists no vulnerabilities: delete the file rather than empty it")
	}
	cve := regexp.MustCompile(`^CVE-\d{4}-\d+$`)
	for _, v := range ignores.Vulnerabilities {
		if !cve.MatchString(v.ID) {
			t.Errorf("%q is not a CVE id", v.ID)
		}
		if strings.TrimSpace(v.Statement) == "" {
			t.Errorf("%s gives no statement of why it is accepted", v.ID)
		}
		if _, err := time.Parse(time.DateOnly, v.ExpiredAt); err != nil {
			t.Errorf("%s has no review date (expired_at, YYYY-MM-DD): %q", v.ID, v.ExpiredAt)
		}
		if len(v.Paths) > 0 || len(v.Purls) == 0 {
			t.Errorf("%s must name the packages assessed by purl, and only by purl", v.ID)
		}
		for _, p := range v.Purls {
			if !strings.HasPrefix(p, "pkg:") || !strings.Contains(p, "@") {
				t.Errorf("%s: %q is not a purl with the exact version assessed", v.ID, p)
			}
		}
	}
}
