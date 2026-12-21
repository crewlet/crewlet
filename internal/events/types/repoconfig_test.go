package types

import "testing"

// A TRUST'S RECORD SAYS WHOSE TRUST MOVED, IN WHAT, AND WHAT IT DROPPED: the
// trust itself keeps no history, so a digest the cap removed and a seat whose
// trust a person revoked are named here or nowhere. A seat acting on its own
// trust is not named twice.
//
// Mutation: drop the seat from a person's revoke, or the dropped digests from
// a trust, and its case fails.
func TestARepoConfigTrustRecordSaysWhoseTrustMovedAndWhatItDropped(t *testing.T) {
	t.Parallel()
	const digest = "3f2a9c1b7d04e5f60718293a4b5c6d7e8f90a1b2c3d4e5f60718293a4b5c6d7e"
	cases := []struct {
		name   string
		record RepoConfigTrustActed
		want   string
	}{{
		name: "a seat's own revoke",
		record: RepoConfigTrustActed{Action: RepoConfigRevoke, AgentHandle: "cto", Repo: "web",
			Harness: "antigravity-cli", Digest: digest, Outcome: AuditApplied},
		want: "cto revoked its trust in the antigravity-cli config of repository web (3f2a9c1b7d04)",
	}, {
		name: "a person's revoke names the seat",
		record: RepoConfigTrustActed{Action: RepoConfigRevoke, AgentHandle: "eng", Repo: "web",
			Harness: "antigravity-cli", Digest: digest, Outcome: AuditRefused, Refusal: "conflict"},
		want: "cto revoked seat eng's trust in the antigravity-cli config of repository web " +
			"(3f2a9c1b7d04): refused (conflict)",
	}, {
		name: "a trust past the cap names the digests it dropped",
		record: RepoConfigTrustActed{Action: RepoConfigTrust, AgentHandle: "cto", Repo: "web",
			Harness: "antigravity-cli", Digest: digest, Dropped: []string{"0a1b2c3d4e5f60718293"},
			Outcome: AuditApplied},
		want: "cto trusted the antigravity-cli config of repository web (3f2a9c1b7d04), " +
			"dropping the older 0a1b2c3d4e5f",
	}, {
		name: "a repository with no name is named by its key",
		record: RepoConfigTrustActed{Action: RepoConfigTrust, AgentHandle: "cto",
			RepoKey: "git:example.com/acme/web", Harness: "antigravity-cli", Digest: digest,
			Outcome: AuditFailed},
		want: "cto trusted the antigravity-cli config of repository git:example.com/acme/web " +
			"(3f2a9c1b7d04): failed",
	}}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := tc.record.SummaryFor("cto"); got != tc.want {
				t.Errorf("summary = %q, want %q", got, tc.want)
			}
		})
	}
}

// AN ACTION OFF THE WIRE THIS BUILD DOES NOT KNOW IS A VALUE, never one of
// the two it records.
func TestOnlyTrustAndRevokeAreRepoConfigTrustActions(t *testing.T) {
	t.Parallel()
	for _, a := range []RepoConfigTrustAction{RepoConfigTrust, RepoConfigRevoke} {
		if !a.Valid() {
			t.Errorf("%q is not valid", a)
		}
	}
	for _, a := range []RepoConfigTrustAction{"", "trusted", "renew"} {
		if a.Valid() {
			t.Errorf("%q is valid", a)
		}
	}
}
