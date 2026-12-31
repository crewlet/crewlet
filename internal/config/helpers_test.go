package config

import (
	"context"
	"io"
	"log/slog"
	"os"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/module"
)

// testLogger writes structured lines into a buffer so a test can assert
// what a warning DOES and DOES NOT carry — the shadowed-secret warning's
// whole contract is that it names variables and never their values.
func testLogger(w io.Writer) *slog.Logger {
	return slog.New(slog.NewTextHandler(w, &slog.HandlerOptions{Level: slog.LevelDebug}))
}

// connectsChat is the part of a document that connects a company to a chat that is not the
// engine's own, the made-up one, whose module [parsed] reads; and onVendorChat one that has the
// company talk there.
const (
	connectsChat = "modules:\n  lounge: {source: ghcr.io/acme/crewlet-lounge, version: 1.0.0, digest: \"" +
		loungeDigest + "\"}\nintegrations:\n  lounge: {}\n"
	onVendorChat = "chat: {backend: lounge}\n" + connectsChat
)

const loungeDigest = "sha256:1111111111111111111111111111111111111111111111111111111111111111"

// loungePackage is the made-up chat's package, as a node has one: read off its own file,
// because [internal/module/moduletest] imports this package.
type loungePackage struct{}

func (loungePackage) Definition(context.Context, string, Module) (*module.Definition, error) {
	file, err := os.ReadFile("../module/moduletest/lounge.yaml")
	if err != nil {
		return nil, err
	}
	return module.Parse(file)
}

// parsed is [ParseCompany], with the module of a document that [connectsChat] read.
func parsed(t *testing.T, doc string) (*Company, error) {
	t.Helper()
	cfg, err := ParseCompanyDocument([]byte(doc))
	if err != nil {
		return nil, err
	}
	if strings.Contains(doc, loungeDigest) {
		if err := cfg.AttachModules(t.Context(), loungePackage{}); err != nil {
			t.Fatal(err)
		}
	}
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	return cfg, nil
}

// mustCompany parses a Tier B document that the test expects to be valid.
func mustCompany(t *testing.T, doc string) *Company {
	t.Helper()
	cfg, err := parsed(t, doc)
	if err != nil {
		t.Fatalf("expected a valid company config, got:\n%v", err)
	}
	return cfg
}

// rejects asserts that a document fails validation and that the message
// points at the field path an operator can search their file for. The path
// is the assertion that matters: "invalid value" with no location is the
// error this package exists to avoid producing.
func rejects(t *testing.T, doc, wantPath string) error {
	t.Helper()
	_, err := parsed(t, doc)
	if err == nil {
		t.Fatalf("expected %s to be rejected", wantPath)
	}
	if !strings.Contains(err.Error(), wantPath) {
		t.Fatalf("error must name %q; got:\n%v", wantPath, err)
	}
	return err
}

// rejectsBootstrap is [rejects] for Tier A, over a document carrying the
// keyring every node needs, so the refusal it finds is the one it names.
func rejectsBootstrap(t *testing.T, doc, wantPath string) error {
	t.Helper()
	_, err := ParseRunnableBootstrap([]byte(doc), EnvOnly())
	if err == nil {
		t.Fatalf("expected %s to be rejected", wantPath)
	}
	if !strings.Contains(err.Error(), wantPath) {
		t.Fatalf("error must name %q; got:\n%v", wantPath, err)
	}
	return err
}
