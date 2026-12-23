package executor_test

import (
	"maps"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/providers/llm/harness"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
)

// TWO HERMES ENTRIES THAT DIFFER ONLY IN WHERE THEIR CALLS GO ARE TWO SIGN-INS,
// AND NEITHER CONTINUES THE OTHER'S SESSION. One key serves both, so a limit
// one meets would sit the other out, and a session, which Hermes keeps on the
// route it froze, would go on calling the first one's endpoint. Each variable
// is written here with two values Hermes takes for it, read in its code or its
// SDKs' (1.0.8's), never taken from the runner's or the profile's own list.
//
// Mutations, each red on its own row: drop a variable from identity_env; hold a
// profile's, a project's or a provider's name to an address's rule.
func TestHermesEntriesOnTwoRoutesShareNoSignInAndNoSession(t *testing.T) {
	t.Parallel()
	plans := harness.FleetPlans(func(info string) []byte { return []byte("a fleet's/" + info) })
	hermes := executor.New(executor.Hermes{})
	const release = "0.23.3"
	for name, values := range map[string][2]string{
		"HERMES_CODEX_BASE_URL":            {"https://codex-a.example.com/v1", "https://codex-b.example.com/v1"},
		"CUSTOM_BASE_URL":                  {"https://llm-a.example.com/v1", "https://llm-b.example.com/v1"},
		"HERMES_INFERENCE_PROVIDER":        {"openrouter", "custom:local"},
		"AWS_REGION":                       {"us-east-1", "eu-west-1"},
		"AWS_DEFAULT_REGION":               {"us-east-1", "eu-west-1"},
		"AWS_PROFILE":                      {"Prod Team", "prod team"},
		"AWS_DEFAULT_PROFILE":              {"Prod Team", "prod team"},
		"AWS_CONFIG_FILE":                  {"/etc/aws/prod", "/etc/aws/prod team"},
		"AWS_ENDPOINT_URL":                 {"https://aws-a.example.com", "https://aws-b.example.com"},
		"AWS_ENDPOINT_URL_BEDROCK":         {"https://models-a.example.com", "https://models-b.example.com"},
		"AWS_ENDPOINT_URL_BEDROCK_RUNTIME": {"https://bedrock-a.example.com", "https://bedrock-b.example.com"},
		"VERTEX_PROJECT_ID":                {"acme-prod", "example.com:acme-prod"},
		"VERTEX_REGION":                    {"global", "us-east5"},
		"GOOGLE_CLOUD_PROJECT":             {"acme-prod", "example.com:acme-prod"},
		"GCLOUD_PROJECT":                   {"acme-prod", "acme-dr"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			entry := func(set map[string]string) *harness.Provider {
				t.Helper()
				env := map[string]string{"OPENROUTER_API_KEY": "a-placeholder-key"}
				maps.Copy(env, set)
				p, err := harness.New(harness.Config{Key: "herm", Harness: executor.HermesName, Model: "stub-model",
					StateDir: t.TempDir(), Timeout: time.Minute, Env: env, Plans: plans})
				if err != nil {
					t.Fatalf("an entry on %v was refused: %v", set, err)
				}
				return p
			}
			first := entry(map[string]string{name: values[0]})
			again := entry(map[string]string{name: values[0]})
			moved := entry(map[string]string{name: values[1]})
			if first.SignInID() == "" || first.SignInID() != again.SignInID() {
				t.Fatalf("one entry built twice signs in as %q and %q, want one sign-in", first.SignInID(), again.SignInID())
			}
			if first.SignInID() == moved.SignInID() {
				t.Errorf("entries on %s %q and %q share one sign-in", name, values[0], values[1])
			}
			session := sandbox.SessionArchive{Harness: executor.HermesName, SessionID: "s-1", Entry: first.EntryID(),
				Format: executor.Hermes{}.ArchiveFormat(), Version: release}
			if same := hermes.RestoresUnder(session, again.EntryID()); !same.Continues {
				t.Fatalf("a session is refused on the route it ran on: %s", same.Why)
			}
			if other := hermes.RestoresUnder(session, moved.EntryID()); other.Continues ||
				other.Loss != executorkeep.LossEntryChanged {
				t.Errorf("a session of %s %q under %q: %+v, want it refused as another entry's",
					name, values[0], values[1], other)
			}
		})
	}
}
