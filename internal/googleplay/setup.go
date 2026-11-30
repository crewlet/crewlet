package googleplay

import (
	"context"
	"net/http"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/googlegrowth"
	"github.com/crewlet/crewlet/internal/outside"
	"github.com/crewlet/crewlet/internal/setup"
	"github.com/crewlet/crewlet/internal/vendortext"
)

// usersURL is Play Console's users and permissions, where a person invites an
// identity.
const usersURL = outside.PlayUsersURL

// Requirements says what the company still needs for Google Play: the
// integration turned on, and the company's reader invited with View app
// information for every app (account-wide, which the reports bucket needs),
// which a person does in Play Console; and, optionally, a Play Console
// admin's sign-in, with which Crewlet adds each agent's identity itself. Each
// agent's own identity is the Agents tab's: its box shows the email to
// invite, the permissions its level needs, and its check.
func Requirements(c *config.Company) []setup.Requirement {
	var enabled bool
	if c != nil && c.Integrations.GooglePlay != nil {
		enabled = c.Integrations.GooglePlay.Enabled
	}
	out := append([]setup.Requirement{googlegrowth.Enabled(string(Kind), "Google Play", enabled)},
		googlegrowth.Reader(c, setup.IdentityRole{ID: permView + "_GLOBAL",
			Name: "View app information and download bulk reports (read-only)"},
			vendortext.Of(vendortext.UI("Users and permissions", "Invite new users", "Account permissions").At(usersURL)),
			vendortext.Plain("enough to read every app, vitals and the monthly reports bucket; it changes nothing."))...)
	out = append(out, consoleApp(c))
	return append(out, googlegrowth.AdminSignIn(string(Kind), "a Play Console admin")...)
}

// consoleApp asks for an app's Play Console address, whose two numbers every
// app page in Play Console is addressed by and Play's API never returns.
func consoleApp(c *config.Company) setup.Requirement {
	r := setup.Requirement{Field: "console_app", Label: "An app's Play Console address", Kind: setup.KindText,
		ConfigPath: "integrations.google_play.console_apps", Shape: setup.ShapePlayConsoleApp,
		Format: "com.acme.mobile https://play.google.com/console/u/0/developers/…/app/…/app-dashboard",
		Hint:   vendortext.Plain("The package name, a space, then the app's address in Play Console."),
		More: vendortext.Plain("Optional, one app at a time. Crewlet keeps the two numbers in the address, so " +
			"Ask Crewlet can link the app's own pages.")}
	if c != nil && c.Integrations.GooglePlay != nil && len(c.Integrations.GooglePlay.ConsoleApps) > 0 {
		r.Present = true
	}
	return r
}

// Guide is what the connect form says around its fields.
func Guide() setup.Guide {
	return setup.Guide{
		Summary: "Agents use Google Play apps as their own Google identity, with the permissions you give " +
			"it; what customers see is asked first. No token reaches an agent's box.",
		Prepare: append(googlegrowth.CloudSteps("Google Play", "the Google Play Android Developer and "+
			"Developer Reporting APIs"),
			setup.Step{
				ID:    "invite-the-company-reader",
				Title: "Invite the company reader", Where: "Play Console",
				Text: vendortext.Of(vendortext.W("Invite the company reader below in "),
					vendortext.UI("Play Console", "Users and permissions").At(usersURL), vendortext.W(" with "),
					vendortext.UI("View app information"), vendortext.W(" for all apps, and name each account's monthly "+
						"reports bucket ("), vendortext.UI("Download reports", "Copy Cloud Storage URI"), vendortext.W(")."))},
			googlegrowth.AgentsOn("Google Play", "Apps"),
			setup.Step{
				ID:    "invite-each-agents-account",
				Title: "Invite each agent's account", Where: "Play Console", Optional: true,
				Text: vendortext.Plain("Invite the account on the agent's row in Play Console with the app " +
					"permissions its level needs, or press Add it for me once a Play Console admin has signed in " +
					"below. Crewlet checks each agent's access on every pass."),
			},
		),
	}
}

// Probe answers the connect form's Test button, which has nothing to check:
// the form holds no credential, and the pass proves each app's access.
func Probe(*http.Client) setup.Probe {
	return func(_ context.Context, check setup.Check) (setup.Verdict, error) {
		return setup.Verdict{}, setup.NotCheckable("Google Play", check.Field)
	}
}
