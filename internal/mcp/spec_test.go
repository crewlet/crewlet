package mcp

import (
	"errors"
	"testing"
	"time"
)

func TestSpecValidate(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		spec Spec
		ok   bool
	}{
		{"stdio with a command", Spec{Name: "a", Command: "uvx"}, true},
		{"transport defaults to stdio", Spec{Name: "a", Transport: "", Command: "uvx"}, true},
		{"http with a url", Spec{Name: "a", Transport: TransportHTTP, URL: "https://x/mcp"}, true},
		// The name keys the client index, the per-role instance prefix, and
		// the server name the model is shown. An empty one propagates
		// silently through all three.
		{"an empty name is refused", Spec{Command: "uvx"}, false},
		{"stdio with no command is refused", Spec{Name: "a"}, false},
		{"http with no url is refused", Spec{Name: "a", Transport: TransportHTTP}, false},
		{"an unknown transport is refused", Spec{Name: "a", Transport: "carrier-pigeon"}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := tc.spec.validate()
			if tc.ok && err != nil {
				t.Fatalf("validate = %v, want nil", err)
			}
			if !tc.ok {
				if err == nil {
					t.Fatal("validate accepted a spec the engine cannot act on")
				}
				if !errors.Is(err, ErrInvalidSpec) {
					t.Fatalf("err = %v, want ErrInvalidSpec so a caller can tell bad config from a failed start", err)
				}
			}
		})
	}
}

func TestSpecDefaults(t *testing.T) {
	t.Parallel()
	// The two headline deadlines, pinned literally. Comparing a zero Spec
	// against the constants only proves the plumbing; these numbers are the
	// contract, and their provenance is in timeouts.go.
	if DefaultStartupTimeout != 120*time.Second {
		t.Fatalf("DefaultStartupTimeout = %s: sized for a cold uvx/npx fetch on a "+
			"modest link — re-derive it in timeouts.go before moving it", DefaultStartupTimeout)
	}
	if DefaultRequestTimeout != 300*time.Second {
		t.Fatalf("DefaultRequestTimeout = %s: one tool must not have two ceilings "+
			"depending on a transport the agent cannot see", DefaultRequestTimeout)
	}
	var s Spec
	if s.startupTimeout() != DefaultStartupTimeout || s.requestTimeout() != DefaultRequestTimeout {
		t.Fatalf("zero Spec did not take the package defaults: %s / %s",
			s.startupTimeout(), s.requestTimeout())
	}
	s.StartupTimeout, s.RequestTimeout = time.Second, 2*time.Second
	if s.startupTimeout() != time.Second || s.requestTimeout() != 2*time.Second {
		t.Fatal("per-server overrides did not reach the client")
	}
}

func TestOnlyWhatTheProcessRunsFromIsTheProcess(t *testing.T) {
	t.Parallel()
	base := Spec{
		Name: "github", Transport: TransportHTTP,
		URL: "https://api.example/mcp", Headers: map[string]string{"Authorization": "Bearer a"},
		ToolPrefix: "gh_", Levels: Levels{Tools: map[string]Level{"noisy": LevelBlocked}},
		AnnotationOverrides: map[string]Annotations{"gh_create_pr": {ReadOnly: No}},
	}

	same := base
	same.Headers = map[string]string{"Authorization": "Bearer a"}
	same.Levels = Levels{Tools: map[string]Level{"noisy": LevelBlocked}}
	same.AnnotationOverrides = map[string]Annotations{"gh_create_pr": {ReadOnly: No}}
	if !base.sameProcess(same) || !base.equal(same) {
		t.Fatal("an identically-valued copy compared as different")
	}
	// AN UNSET DEFAULT IS NOT ALLOW: it leaves each tool at the level its
	// hints start it at, most at approve, so writing allow changes the
	// catalogue.
	allowing := same
	allowing.Levels = Levels{Default: LevelAllow, Tools: map[string]Level{"noisy": LevelBlocked}}
	if base.equal(allowing) {
		t.Fatal("a default of allow compared as the same catalogue as no default")
	}

	// The HTTP incident: a diff that compares only the stdio fields matches
	// a rotated remote token as "unchanged", and the stale connection goes
	// on serving with the credential the operator has just revoked.
	rotated := same
	rotated.Headers = map[string]string{"Authorization": "Bearer b"}
	if base.sameProcess(rotated) {
		t.Fatal("a changed Authorization header compared as the same process")
	}
	movedURL := same
	movedURL.URL = "https://elsewhere.example/mcp"
	if base.sameProcess(movedURL) {
		t.Fatal("a changed url compared as the same process")
	}

	// The annotations incident: these change nothing about the child and
	// everything about whether a call is read as a delivery. Same process,
	// different catalogue.
	reannotated := same
	reannotated.AnnotationOverrides = map[string]Annotations{"gh_create_pr": {ReadOnly: Yes}}
	if !base.sameProcess(reannotated) {
		t.Fatal("an annotation override is not a property of the process")
	}
	if base.equal(reannotated) {
		t.Fatal("a changed annotation override compared as the same catalogue: the edit would silently do nothing")
	}

	reprefixed := same
	reprefixed.ToolPrefix = "github_"
	if !reprefixed.sameProcess(base) || base.equal(reprefixed) {
		t.Fatal("a prefix renames every tool without touching the child")
	}
	reblocked := same
	reblocked.Levels = Levels{}
	if !reblocked.sameProcess(base) || base.equal(reblocked) {
		t.Fatal("a tool's level changes the catalogue, not the child")
	}
	blockedByDefault := same
	blockedByDefault.Levels = Levels{Default: LevelBlocked, Tools: map[string]Level{"noisy": LevelBlocked}}
	if !blockedByDefault.sameProcess(base) || base.equal(blockedByDefault) {
		t.Fatal("a default level changes the catalogue, not the child")
	}
	// A NEW SIGNER IS A NEW PROCESS, as a new grant is: the comparison is
	// every field but the filing ones, so no field is forgotten.
	signed := same
	signed.Signer = &fakeSigner{}
	if base.sameProcess(signed) {
		t.Fatal("a changed request signer compared as the same process")
	}
}

func TestSpecServerStripsTheRoleSuffix(t *testing.T) {
	t.Parallel()
	s := Spec{Name: InstanceName("atlassian", "Product Manager"), Command: "uvx"}
	if got := s.Server(); got != "atlassian" {
		t.Fatalf("Server() = %q, want atlassian", got)
	}
}
