package gitlab

import (
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/integration"
	"github.com/crewlet/crewlet/internal/outside"
	"github.com/crewlet/crewlet/internal/setup"
	"github.com/crewlet/crewlet/internal/vendortext"
)

// What an operator has to supply before GitLab events reach a seat, and
// before this engine can create the accounts those seats act as.
//
// # This is the first third-party app whose pass CREATES something a person owns
//
// A GitHub pass registers a hook. A GitLab pass creates a service account per
// agent, mints a token on each, adds them to a group and registers a webhook.
// Everything it creates is visible to the whole group and outlives the run,
// and so does the credential that authorises it: see [AdminCredential] for
// why it is held rather than asked for each time, and what holding it buys.

// Requirements says what this company still needs for GitLab.
func Requirements(in *config.GitLab, resolve func(string) (string, bool)) []setup.Requirement {
	var url, signing, group, routing string
	var enabled bool
	if in != nil {
		enabled, url, signing, routing = in.Enabled, in.URL, in.SigningSecret, in.Token
		if p := in.Provisioning; p != nil {
			group = p.Group
		}
	}

	reqs := []setup.Requirement{
		{
			Field:      "enabled",
			Label:      "Accept GitLab deliveries",
			Kind:       setup.KindToggle,
			ConfigPath: "integrations.gitlab.enabled",
			Required:   true,
			Hidden:     true,
			Default:    "true",
		},
		{
			Field:      "url",
			Connect:    true,
			Label:      "GitLab instance",
			Kind:       setup.KindURL,
			ConfigPath: "integrations.gitlab.url",
			Required:   true,
			Default:    "https://gitlab.com",
			Hint:       vendortext.Plain("Leave as `https://gitlab.com` unless you host GitLab."),
			Format:     "https://gitlab.example.com",
			// AN ADDRESS IS NOT A CREDENTIAL. It claimed
			// credential_missing, so a row reporting a group token
			// this engine could not resolve offered the instance URL
			// as the field that clears it.
			Blocks: integration.FindingIngressBlocked,
		},
		{
			Field:      "signing_secret",
			Label:      "Webhook signing secret",
			Kind:       setup.KindSecret,
			ConfigPath: "integrations.gitlab.signing_secret",
			SecretName: "GITLAB_SIGNING_SECRET",
			Required:   true,
			// MINTABLE, and it has a SHAPE the engine must produce: GitLab
			// signs with the decoded 32 bytes, so a value that is not
			// whsec_ over base64 of exactly that cannot be the key for any
			// delivery, however non-empty. A person typing one would get
			// it wrong.
			Mintable: true,
			// AND IT IS THE ONE FIELD WITH A SHAPE. GitLab accepts this
			// in exactly one form and computes its HMAC over the decoded
			// bytes, so a plain token here is a secret that cannot match
			// any delivery: see [setup.ShapeSigningKey].
			Shape: setup.ShapeSigningKey,
			Hint:  vendortext.Plain("Signs every delivery, in the shape GitLab needs, so Crewlet generates it."),
			// PROVED BY THE FIRST DELIVERY: GitLab never presents the
			// secret, it signs with it.
			CheckNote: "GitLab proves it with the first delivery it signs.",
			Format:    "whsec_ then standard base64 of a 32-byte key",
			Blocks:    integration.FindingCredentialMissing,
		},
		{
			Field:      "provisioning.group",
			Connect:    true,
			Label:      "Top-level group",
			Kind:       setup.KindID,
			ConfigPath: "integrations.gitlab.provisioning.group",
			Required:   true,
			// THE LINK IS IN THE WORDS, on the phrase it is about. A
			// trailing "Open GitLab" makes a reader work out which of
			// several pages the form meant.
			Hint: vendortext.Of(vendortext.W("Your "), vendortext.W("top-level group").At(groupsURL),
				vendortext.W(". Each agent joins it as a service account.")),
			Blocks: integration.FindingIngressBlocked,
		},
		{
			Field:      "token",
			Label:      "Read-only routing token",
			Kind:       setup.KindSecret,
			ConfigPath: "integrations.gitlab.token",
			SecretName: "GITLAB_ROUTING_TOKEN",
			Checkable:  true,
			// OPTIONAL, AND ITS ABSENCE IS A DOCUMENTED DEGRADATION
			// rather than a fault: without it a comment reaches whoever
			// the payload named — the assignees — instead of everyone
			// taking part. Directed events are untouched.
			Required: false,
			// AND NOTHING MINTS IT, which is why it has to be asked for
			// here. The engine warns `gitlab_has_no_routing_token` when it
			// does not resolve, and this form declared no field for it at
			// all — so an operator was told a credential was missing,
			// with no way to supply one and nothing anywhere naming which
			// variable to set. The docs claimed a pass provisioned a
			// `crewlet-engine` account and minted a read_api token into
			// it; `integrations.gitlab.token` is read by no reconcile
			// path in this package, and no such account is ever created.
			Hint: vendortext.Of(vendortext.W("A read-only token with "), vendortext.UI(scopeReadAPI),
				vendortext.W(", for thread activity.")),
			More: vendortext.Of(vendortext.W("Create a "),
				vendortext.W("personal access token").At(outside.GitLabTokensURL),
				vendortext.W(". Without it, thread activity reaches only the people a payload names.")),
			Format: "glpat-…",
		},
	}

	reqs[0].Present, reqs[0].Resolved, reqs[0].Stored = setup.Toggle(enabled)
	reqs[1].Present, reqs[1].Resolved, reqs[1].Stored = setup.Plain(url)
	reqs[2].Present, reqs[2].Resolved, reqs[2].Stored = setup.Held(signing, resolve)
	reqs[3].Present, reqs[3].Resolved, reqs[3].Stored = setup.Plain(group)
	reqs[4].Present, reqs[4].Resolved, reqs[4].Stored = setup.Held(routing, resolve)
	// The administrator credential, appended rather than declared inline
	// with the rest because it is the one whose value this function has to
	// resolve through the same seam every other secret uses.
	admin := AdminCredential()
	var adminToken string
	if in != nil && in.Provisioning != nil {
		adminToken = in.Provisioning.AdminToken
	}
	// THROUGH Held ON BOTH BRANCHES. An absent provisioning block and an
	// empty token are the same answer here — nothing is stored, and
	// Resolved stays nil rather than claiming a value was looked up — so
	// there is no second path to keep in step with this one.
	admin.Present, admin.Resolved, admin.Stored = setup.Held(adminToken, resolve)
	reqs = append(reqs, admin)
	return reqs
}

// AdminCredential is the group Owner token this third-party app's provisioning and its
// teardown both authenticate with.
//
// HELD, not transient, though a token that can create service accounts is a
// standing power once kept: a DISCONNECT needs the authority that created an
// account, so with nothing held every service account would outlive the
// integration that made it.
//
// Sealed like every other credential (the fleet's secret store, a ${VAR} in
// the document) and named in the orphaned list on disconnect, so an operator
// knows what to revoke afterwards.
func AdminCredential() setup.Requirement {
	return setup.Requirement{
		Field:      "admin_token",
		Connect:    true,
		Label:      "Access token",
		Kind:       setup.KindSecret,
		ConfigPath: "integrations.gitlab.provisioning.admin_token",
		Required:   true,
		Checkable:  true,
		// BLOCKS THE FINDING THIS FIELD ACTUALLY CLEARS. It declared
		// none, and `url` and `team` (or `signing_secret`) claimed
		// credential_missing instead — none of which is the credential.
		// [setup.Requirement.Blocks] is the join a status row uses to
		// offer "the fields whose Blocks says they clear it", so a row
		// reporting a missing group credential offered everything but
		// the token that supplies one.
		Blocks: integration.FindingCredentialMissing,
		// The link opens the form that makes a LEGACY personal access token,
		// which the settings index leaves a reader to find.
		Hint: vendortext.Of(vendortext.W("A "), vendortext.W("legacy personal access token").At(legacyTokenURL),
			vendortext.W(" with the "), vendortext.UI(scopeAPI), vendortext.W(" scope, from a group owner.")),
	}
}

// The pages a person opens at gitlab.com: their groups, and the form that
// makes a legacy personal access token.
const (
	groupsURL      = outside.GitLabGroupsURL
	legacyTokenURL = outside.GitLabLegacyToken
)

// Guide is what the connect form says around its fields.
func Guide() setup.Guide {
	return setup.Guide{
		Summary: "Each agent gets its own service account in your group, so it owns what it builds. " +
			"The token is kept so the accounts can be removed later.",
		Prepare: []setup.Step{
			{ID: "find-your-top-level-group", Text: vendortext.Of(vendortext.W("Find your "), vendortext.W("top-level group").At(groupsURL),
				vendortext.W(".")), Yields: "provisioning.group"},
			{
				ID: "as-a-group-owner-create",
				Text: vendortext.Of(vendortext.W("As a group owner, create a "),
					vendortext.W("legacy personal access token").At(legacyTokenURL), vendortext.W(" with:")),
				Grants: []string{scopeAPI}, Yields: "admin_token",
			},
			{ID: "paste-it-here-and-test", Text: vendortext.Plain("Paste it here and test it.")},
		},
	}
}
