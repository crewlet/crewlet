package main

import (
	"errors"
	"io/fs"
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
// assessed again) and a review date, past which Trivy stops applying it. The
// file stays when it accepts nothing (`vulnerabilities: []`): every scan names
// it by path, and trivy-action fails on a named file that is missing.
// Mutation, red: drop an entry's expired_at, its statement, or a purl's
// version, or delete the file.
func TestEveryAcceptedFindingNamesItsVersionsReasonAndReviewDate(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile(filepath.Join(sourcetree.Root(t), ".trivyignore.yaml"))
	if errors.Is(err, fs.ErrNotExist) {
		t.Fatal(".trivyignore.yaml is missing: every image scan names it, so keep it, as `vulnerabilities: []` when it accepts nothing")
	}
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
