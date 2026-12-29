package config

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func problemPaths(err error) []string {
	var out []string
	for _, e := range unwrapAll(err) {
		var f *Fault
		if errors.As(e, &f) {
			out = append(out, f.Path.String())
		}
	}
	return out
}

func unwrapAll(err error) []error {
	if j, ok := err.(interface{ Unwrap() []error }); ok {
		var out []error
		for _, e := range j.Unwrap() {
			out = append(out, unwrapAll(e)...)
		}
		return out
	}
	if err == nil {
		return nil
	}
	return []error{err}
}

// Caps are amounts in a currency, each account once, per_change within daily,
// and a cap that does not parse is unset, which refuses spend.
//
// Mutation: parse an amount as a float, or read a bad amount as zero caps
// set, and spend passes on a cap nobody wrote.
func TestGrowthCapsAreAmountsInTheAccountsCurrency(t *testing.T) {
	t.Parallel()
	s := &GrowthSpend{Accounts: []GrowthCap{
		{Account: "act_1", Currency: "EUR", PerChange: "50.00", Daily: "200.00"},
		{Account: "act_1", Currency: "eur", PerChange: "300", Daily: "200"},
		{Account: "", Daily: "1e3"},
	}}
	var p problems
	s.validate(&p, field("integrations.ads.spend"))
	got := strings.Join(problemPaths(p.err()), " ")
	for _, want := range []string{"accounts[1].account", "accounts[1].currency", "accounts[1].per_change",
		"accounts[2].account", "accounts[2].daily"} {
		if !strings.Contains(got, want) {
			t.Errorf("%s was not refused: %s", want, got)
		}
	}
	caps := s.Accounts[0].caps()
	if caps.PerChangeMicros == nil || *caps.PerChangeMicros != 50_000_000 || *caps.DailyMicros != 200_000_000 {
		t.Errorf("caps read %+v", caps)
	}
	if c := s.Accounts[2].caps(); c.DailyMicros != nil {
		t.Error("a daily cap that does not parse reads as set")
	}
}

// EVERY DOCUMENT STORED TODAY STILL VALIDATES: the shipped example and every
// golden company pass the rules of what agents ask for, which add nothing to a
// document with no connection to a module.
//
// Mutation: make validateGrowth refuse a document with no approvers, and a stored
// company stops booting.
func TestTodaysStoredDocumentsStillValidate(t *testing.T) {
	t.Parallel()
	docs := map[string][]byte{"examples/nimbus.company.yaml": readRepoFile(t, "examples", "nimbus.company.yaml")}
	entries, err := os.ReadDir(filepath.Join("testdata", "derived"))
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".company.yaml") {
			data, err := os.ReadFile(filepath.Join("testdata", "derived", e.Name()))
			if err != nil {
				t.Fatal(err)
			}
			docs[e.Name()] = data
		}
	}
	for name, data := range docs {
		cfg, err := ParseCompany(data)
		if err != nil {
			t.Errorf("%s no longer validates: %v", name, err)
			continue
		}
		if err := cfg.validateGrowth(); err != nil {
			t.Errorf("%s is refused by the growth rules: %v", name, err)
		}
	}
}
