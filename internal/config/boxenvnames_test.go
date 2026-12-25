package config_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/config"
)

// A NAME NO COMMAND IN A BOX COULD BE HANDED IS REFUSED ON SAVING, in every env a box
// is given, and a stored company that carries one is applied all the same and
// warned about it, by its seat and the variable: an update of the engine never
// takes a company down over one.
//
// Mutation: hold the rule on a company applied, or skip one of the envs.
func TestABoxsVariableNoCommandCouldBeHandedIsAnAdmissionRule(t *testing.T) {
	t.Parallel()
	const doc = `
name: Acme
providers:
  llm:
    main:
      harness: claude-code
      model: claude-sonnet-5
      env: {"ENTRY-VAR": x, FINE: y}
  sandbox:
    default_run_in: container
    local: {image: registry.example/box}
    setup:
      - name: tools
        env: {"COMPANY-VAR": x}
code:
  backend: gitlet
  checks:
    env: {SHLVL: x}
roles:
  - name: Dev
    sandbox:
      env: {"npm_config_//registry.example.com/:_authToken": x, FINE: y, USER_ID: z}
      setup:
        - name: keys
          env: {UID: x}
`
	if _, err := config.ParseCompany([]byte(doc)); err == nil {
		t.Fatal("a submitted company with names no command could be handed was accepted")
	}
	cfg, err := config.ParseCompanyDocument([]byte(doc))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if err := cfg.ValidateRunnable(); err != nil {
		t.Errorf("ValidateRunnable() = %v, want nil: a stored company goes on loading", err)
	}
	seats := map[string]string{}
	var named []string
	for _, w := range cfg.AdmissionWarnings() {
		if !strings.Contains(w.Message, "setup step's `files`") {
			continue
		}
		name, _ := w.Segments[len(w.Segments)-1].(string)
		named = append(named, name)
		seats[name] = w.Seat
		if !strings.Contains(w.Message, name) {
			t.Errorf("the warning at %s does not name the variable: %s", w.Path, w.Message)
		}
	}
	slices.Sort(named)
	want := []string{"COMPANY-VAR", "ENTRY-VAR", "SHLVL", "UID", "npm_config_//registry.example.com/:_authToken"}
	if !slices.Equal(named, want) {
		t.Errorf("warned of %q, want %q", named, want)
	}
	if seats["UID"] == "" || seats["npm_config_//registry.example.com/:_authToken"] == "" {
		t.Errorf("the seat's own variables are warned of without the seat: %v", seats)
	}
}
