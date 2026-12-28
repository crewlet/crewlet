package googlegrowth

import (
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/googleauth"
	"github.com/crewlet/crewlet/internal/integration"
	"github.com/crewlet/crewlet/internal/outside"
	"github.com/crewlet/crewlet/internal/setup"
	"github.com/crewlet/crewlet/internal/vendortext"
)

// Enabled is a product's connect toggle, hidden and on: connecting a switched
// off integration is not a thing anybody means.
func Enabled(kind, name string, on bool) setup.Requirement {
	r := setup.Requirement{Field: "enabled", Label: "Let agents reach " + name, Kind: setup.KindToggle,
		ConfigPath: "integrations." + kind + ".enabled", Required: true, Hidden: true, Default: "true"}
	r.Present, r.Resolved, r.Stored = setup.Toggle(on)
	return r
}

// Reader is the step adding the company's reader at the vendor, at role in
// where; hint is drawn after the role ("Viewer: enough to read ..."). Nothing
// where the Google Cloud connection names no identity to make it in.
func Reader(c *config.Company, role setup.IdentityRole, where, hint vendortext.Text) []setup.Requirement {
	email := ReaderEmail(c)
	if email == "" {
		return nil
	}
	return []setup.Requirement{{
		Field: "reader", Label: "Company reader", Kind: setup.KindAddIdentity, Hint: hint,
		Identity: &setup.IdentityStep{Email: email, Role: role, Where: where, Level: "company", State: "unknown"},
	}}
}

// ReaderEmail is the company's reader's email, "" where the Google Cloud
// connection names no identity project.
func ReaderEmail(c *config.Company) string {
	if c == nil {
		return ""
	}
	identity, ok := c.Integrations.GoogleCloud.Identity()
	if !ok {
		return ""
	}
	return googleauth.AccountEmail(googleauth.ReaderAccountID(c.Name), identity)
}

// The Google pages a person makes and sets up the company's OAuth client on.
const (
	credentialsURL = outside.GoogleCloudCredentialURL
	audienceURL    = outside.GoogleCloudAudienceURL
	audienceDocURL = "https://support.google.com/cloud/answer/15549945"
)

// CloudSteps are the first steps of a product whose agents sign in as their
// own Google identities: Google Cloud connected, then the product turned on
// here, which has Crewlet turn on apis in the identity project and make the
// company reader. setupapi answers whether Google Cloud is connected
// ([setup.Step.Connected]).
func CloudSteps(name, apis string) []setup.Step {
	w, ui := vendortext.W, vendortext.UI
	return []setup.Step{
		{
			ID:    "connect-google-cloud-first",
			Title: "Connect Google Cloud first", Where: setup.Here, Needs: integration.KindGoogleCloud,
			Text: vendortext.Plain("Connect Google Cloud first; no project needs preparing for " + name + "."),
		},
		{
			ID:    "turn-on",
			Title: "Turn " + name + " on", Where: setup.Here, Asks: []string{"enabled"},
			Text: vendortext.Of(w("Press "), ui("Connect"), w(" here. Crewlet turns on "+apis+" in the "+
				"identity project and makes the company reader.")),
		},
	}
}

// AgentsOn is the step turning agents on, where each chooses its scope from
// scope, said in the product's words.
func AgentsOn(name, scope string) setup.Step {
	w, ui := vendortext.W, vendortext.UI
	return setup.Step{
		ID:    "turn-agents-on",
		Title: "Turn agents on", Where: setup.Here,
		Text: vendortext.Of(w("On the "), ui("Agents"), w(" tab, turn "), ui("On"), w(" each agent that should "+
			"use "+name+", choose its "), ui("Access"), w(" level and "), ui(scope), w(", then press "),
			ui("Review changes"), w(" and "), ui("Save and sync"), w(".")),
		Result: vendortext.Plain("The agent's row reads Getting ready for about a minute, then Needs you, and " +
			"shows its own account, which Crewlet made in the identity project."),
	}
}

// AdminSignIn is the optional admin sign-in a product with an API for adding
// identities offers (Play): the sign-in of who, an admin there, so
// Crewlet adds each agent's identity itself, made as the company's sign-in
// client ([SignInClient]). Nothing blocks without it: a person adds each
// identity by hand, and whether the sign-in is held is the pass's finding, never
// a value ([setup.Kind.AtVendor]).
func AdminSignIn(who string) []setup.Requirement {
	return []setup.Requirement{{Field: "google_sign_in", Label: "Admin sign-in", Kind: setup.KindConsent,
		Hint: vendortext.Plain("As " + who + "; Crewlet then adds each agent's identity for you.")}}
}

// SignInClient is the company's one OAuth client every Google sign-in is made
// as, asked on the Google page apart from the connection ([setup.GroupSignIn]):
// the redirect URI to register, which setupapi fills from the engine
// ([setup.FillRedirects]), and the client's ID and secret.
func SignInClient(gc *config.GoogleCloud, resolve func(string) (string, bool)) []setup.Requirement {
	var held config.GoogleOAuthClient
	if gc != nil && gc.SignInClient != nil {
		held = *gc.SignInClient
	}
	const base = "integrations.google_cloud.sign_in_client"
	redirect := setup.Requirement{Field: "redirect_uri", Label: "Authorized redirect URI", Kind: setup.KindRedirect,
		Group: setup.GroupSignIn,
		Hint: vendortext.Of(vendortext.W("Make a "), vendortext.UI("Web application"), vendortext.W(" client at "),
			vendortext.UI("Google Cloud", "Credentials").At(credentialsURL), vendortext.W(" with this redirect URI.")),
		More: vendortext.Of(vendortext.W("Leave "), vendortext.UI("Authorized JavaScript origins"),
			vendortext.W(" empty. In "), vendortext.UI("Google Auth Platform", "Audience").At(audienceURL),
			vendortext.W(", choose "), vendortext.UI("Internal"),
			vendortext.W(" if whoever signs in is in the project's organization. Otherwise choose "),
			vendortext.UI("External"), vendortext.W(" and press "), vendortext.UI("Publish app"),
			vendortext.W(", or add them as a test user: Google ends a "), vendortext.UI("Testing"),
			vendortext.W(" app's sign-in after 7 days ("), vendortext.W("Google's guide").At(audienceDocURL),
			vendortext.W(")."))}
	id := setup.Requirement{Field: "sign_in_client_id", Label: "OAuth client ID", Kind: setup.KindID,
		ConfigPath: base + ".client_id", Group: setup.GroupSignIn,
		Format: "<project number>-<id>.apps.googleusercontent.com",
		Hint: vendortext.Of(vendortext.W("The client every Google sign-in is made as, from "),
			vendortext.UI("Google Cloud", "Credentials").At(credentialsURL), vendortext.W(".")),
		More: vendortext.Plain("Google Play uses it to add agents for you. Its own oauth block overrides it.")}
	id.Present, id.Resolved, id.Stored = setup.Held(held.ClientID, resolve)
	secret := setup.Requirement{Field: "sign_in_client_secret", Label: "OAuth client secret", Kind: setup.KindSecret,
		ConfigPath: base + ".client_secret", Group: setup.GroupSignIn,
		Hint: vendortext.Of(vendortext.W("The same client's secret, from "),
			vendortext.UI("Google Cloud", "Credentials").At(credentialsURL), vendortext.W(".")),
		CheckNote: "The client is proven by the Google sign-in, once saved."}
	secret.Present, secret.Resolved, secret.Stored = setup.Held(held.ClientSecret, resolve)
	project := setup.Requirement{Field: "sign_in_client_project", Label: "Project ID", Kind: setup.KindID,
		ConfigPath: base + ".project", Group: setup.GroupSignIn, Shape: setup.ShapeGoogleProject,
		Hint: vendortext.Plain("The ID of the project the client was made in."),
		More: vendortext.Plain("Optional. With it, Ask Crewlet links that project's Credentials, Audience and " +
			"API pages.")}
	project.Present, project.Resolved, project.Stored = setup.Held(held.Project, resolve)
	return []setup.Requirement{redirect, id, project, secret}
}
