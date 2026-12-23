package harness

import (
	"context"
	"maps"
	"os"
	"path/filepath"
	"testing"

	"github.com/crewlet/crewlet/internal/envfile"
	"github.com/crewlet/crewlet/internal/providers/llm/harness/harnessprofile"
)

// A SEAT'S HOME GETS A LOGIN WITH THE ADDRESS IT IS FOR: of Hermes Agent's .env,
// each provider key with the address its route names. Not an address whose key the
// file does not hold, nor any other setting: nothing sandboxes a home on the
// engine host. A key that is none of the login's stays out, and its address still
// comes with the login's key that signs in there too.
//
// Mutations, each red: seed the keys alone, every address, or the file whole; leave
// an address with a key that stays out.
func TestAHermesSeatHomeIsSeededWithEachKeysAddress(t *testing.T) {
	t.Parallel()
	profile, ok := harnessprofile.Builtin("hermes")
	if !ok {
		t.Fatal("no built-in hermes profile")
	}
	dir := t.TempDir()
	t.Cleanup(func() { forgetWorkspace(dir) })
	ws, err := Shared(dir, "hermes", profile)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.MkdirAll(ws.CredentialsDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	shared := "OPENAI_API_KEY=key-a\nOPENAI_BASE_URL=https://a.example.com/v1\n" +
		"AZURE_FOUNDRY_API_KEY=key-b\nAZURE_OPENAI_API_KEY=other\nAZURE_FOUNDRY_BASE_URL=https://b.example.com\n" +
		"GLM_BASE_URL=https://unused.example.com\nTERMINAL_ENV=ssh\nTELEGRAM_BOT_TOKEN=bot-a\n"
	if err = os.WriteFile(filepath.Join(ws.CredentialsDir(), ".env"), []byte(shared), 0o600); err != nil {
		t.Fatal(err)
	}
	co, err := ws.Acquire(t.Context(), "pm", "call-1", nil)
	if err != nil {
		t.Fatalf("Acquire: %v", err)
	}
	t.Cleanup(func() { _ = co.Release(context.WithoutCancel(t.Context())) })
	content, err := os.ReadFile(filepath.Join(co.Home, ".hermes", ".env"))
	if err != nil {
		t.Fatal(err)
	}
	got, err := envfile.ReadFile(content)
	if err != nil {
		t.Fatal(err)
	}
	if want := map[string]string{"OPENAI_API_KEY": "key-a", "OPENAI_BASE_URL": "https://a.example.com/v1",
		"AZURE_FOUNDRY_API_KEY": "key-b", "AZURE_FOUNDRY_BASE_URL": "https://b.example.com"}; !maps.Equal(got, want) {
		t.Errorf("the seat home's .env sets %v, want each key of the login and its address: %v", got, want)
	}
}
