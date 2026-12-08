package aws

import (
	"strings"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/integration"
	"github.com/crewlet/crewlet/internal/org"
	"github.com/crewlet/crewlet/internal/outside"
	"github.com/crewlet/crewlet/internal/setup"
	"github.com/crewlet/crewlet/internal/vendortext"
)

// AtlasRoleLabel is how the atlas's role is named to a person: the name it
// carries in the account, with the company's short name in it.
const AtlasRoleLabel = "crewlet-<name>-atlas"

// CertificateAuthoritySecret is the name the engine seals the company's
// certificate authority under.
const CertificateAuthoritySecret = "AWS_CERTIFICATE_AUTHORITY"

// homeRegions is every Region IAM Roles Anywhere has an endpoint in, as
// AWS's endpoint table names it: the home Region must be one.
var homeRegions = [][2]string{
	{"us-east-1", "US East (N. Virginia)"}, {"us-east-2", "US East (Ohio)"},
	{"us-west-1", "US West (N. California)"}, {"us-west-2", "US West (Oregon)"},
	{"af-south-1", "Africa (Cape Town)"}, {"ap-east-1", "Asia Pacific (Hong Kong)"},
	{"ap-east-2", "Asia Pacific (Taipei)"}, {"ap-south-1", "Asia Pacific (Mumbai)"},
	{"ap-south-2", "Asia Pacific (Hyderabad)"}, {"ap-southeast-1", "Asia Pacific (Singapore)"},
	{"ap-southeast-2", "Asia Pacific (Sydney)"}, {"ap-southeast-3", "Asia Pacific (Jakarta)"},
	{"ap-southeast-4", "Asia Pacific (Melbourne)"}, {"ap-southeast-5", "Asia Pacific (Malaysia)"},
	{"ap-southeast-6", "Asia Pacific (New Zealand)"}, {"ap-southeast-7", "Asia Pacific (Thailand)"},
	{"ap-northeast-1", "Asia Pacific (Tokyo)"}, {"ap-northeast-2", "Asia Pacific (Seoul)"},
	{"ap-northeast-3", "Asia Pacific (Osaka)"}, {"ca-central-1", "Canada (Central)"},
	{"ca-west-1", "Canada West (Calgary)"}, {"eu-central-1", "Europe (Frankfurt)"},
	{"eu-central-2", "Europe (Zurich)"}, {"eu-west-1", "Europe (Ireland)"}, {"eu-west-2", "Europe (London)"},
	{"eu-west-3", "Europe (Paris)"}, {"eu-south-1", "Europe (Milan)"}, {"eu-south-2", "Europe (Spain)"},
	{"eu-north-1", "Europe (Stockholm)"}, {"il-central-1", "Israel (Tel Aviv)"},
	{"me-central-1", "Middle East (UAE)"}, {"me-south-1", "Middle East (Bahrain)"},
	{"mx-central-1", "Mexico (Central)"}, {"sa-east-1", "South America (São Paulo)"},
	{"us-gov-east-1", "AWS GovCloud (US-East)"}, {"us-gov-west-1", "AWS GovCloud (US-West)"},
}

// DefaultSlug is the slug a company is offered: its name as a slug, cut to
// what every derived name can carry.
func DefaultSlug(company string) string {
	s := org.Slugify(company)
	if len(s) > 20 {
		s = strings.TrimRight(s[:20], "-")
	}
	if !config.AWSSlug(s) {
		return ""
	}
	return s
}

// Requirements says what this company still needs for AWS. A nil block
// answers every field absent, so the form still renders.
//
// ONE PASS, IN ORDER: the slug and the home Region are entered and saved,
// which mints the certificate authority; the CloudShell block creates the
// stack holding its certificate and prints the stack output; the output is
// pasted and tested. So the output is printed by the authority's row.
func Requirements(in *config.AWS, company string, resolve func(string) (string, bool)) []setup.Requirement {
	var prov config.AWSProvisioning
	var enabled bool
	if in != nil {
		enabled = in.Enabled
		if in.Provisioning != nil {
			prov = *in.Provisioning
		}
	}
	caPresent, caResolved := setup.Resolution(prov.CertificateAuthority, resolve)
	caHeld := caPresent && caResolved != nil && *caResolved
	choices := make([]setup.Choice, 0, len(homeRegions))
	for _, r := range homeRegions {
		choices = append(choices, setup.Choice{Value: r[0], Label: r[1] + " " + r[0]})
	}
	reqs := []setup.Requirement{
		{
			Field: "slug", Label: slugLabel, Kind: setup.KindID,
			ConfigPath: "integrations.aws.provisioning.slug", Required: true, Connect: true,
			Default: DefaultSlug(company), Format: "up to 20 lowercase letters, digits and hyphens",
			Hint:   vendortext.Plain("Names the stack and every role Crewlet creates. It cannot change later."),
			More:   vendortext.Plain("The stack is named crewlet-<name>, and its roles and policies follow it."),
			Blocks: integration.FindingCredentialMissing,
		},
		{
			Field: "home_region", Label: regionLabel, Kind: setup.KindChoice,
			ConfigPath: "integrations.aws.provisioning.home_region", Required: true, Connect: true,
			Choices: choices,
			Hint:    vendortext.Plain("Where the Crewlet stack and its sign-in live."),
			More:    regionsMore(prov),
			Blocks:  integration.FindingCredentialMissing,
		},
		{
			Field: "certificate_authority", Label: certificateLabel, Kind: setup.KindSecret,
			ConfigPath: "integrations.aws.provisioning.certificate_authority",
			SecretName: CertificateAuthoritySecret, Required: true, Connect: true,
			// MINTABLE, because AWS needs only its certificate: the engine
			// makes the authority, seals its key, and nobody downloads a
			// credential at all.
			Mintable: true, Shape: setup.ShapeCertificateAuthority,
			Hint: vendortext.Of(vendortext.W("Run this block in "),
				vendortext.W("CloudShell in the home Region").At(CloudShellURL), vendortext.W(".")),
			More: vendortext.Plain("Copy it with its Copy button, as a hand selection can drop a line. Crewlet made " +
				"this certificate authority when you saved, and sealed it as " +
				CertificateAuthoritySecret + ". The stack trusts only its certificate; its key is never shown " +
				"or exported."),
			CheckNote: "It is tested with the stack output.",
			Blocks:    integration.FindingCredentialMissing,
		},
		{
			Field: "connection", Label: outputLabel, Kind: setup.KindID,
			ConfigPath: "integrations.aws.provisioning.connection", Required: true, Connect: true,
			PrintedBy: "certificate_authority",
			Checkable: true, CheckWith: []string{"slug", "home_region", "certificate_authority", "atlas_read"},
			Format: outputFormat,
			Hint:   vendortext.Plain("The last line the CloudShell block prints."),
			More: vendortext.Of(vendortext.W("It is also the "+config.AWSConnectionOutput+" value on the stack's "),
				vendortext.UI("Outputs"), vendortext.W(" tab, in your "),
				vendortext.UI("CloudFormation", "Stacks").At(stacksURL),
				vendortext.W(". Test checks the sign-in, every Crewlet policy, the identity split and the role quota. "+
					"Paste it again after the block changes what the stack holds.")),
			Blocks: integration.FindingApprovalRequired,
		},
		{
			Field: "iam_read", Label: "Let agents read IAM", Kind: setup.KindToggle,
			ConfigPath: "integrations.aws.provisioning.iam_read", Default: "false",
			Hint: vendortext.Plain("Lets agents read IAM users, groups, roles and policies."),
			More: vendortext.Plain("It shows the people in your account, so it is off unless you turn it on."),
		},
		{
			// OPTIONAL, AND NEVER IN THE WAY: off changes nothing an agent
			// does, and on only adds a role the atlas alone signs in as.
			Field: "atlas_read", Label: "See more in Atlas", Kind: setup.KindToggle,
			ConfigPath: "integrations.aws.provisioning.atlas_read", Default: "false",
			Hint: vendortext.Plain("Adds a read-only role for Atlas, which lists what the account runs."),
			More: vendortext.Plain("Atlas then shows the Regions in use, instances, databases, load balancers, DNS zones, queues " +
				"and bucket names, read hourly as " + AtlasRoleLabel + ", never as an agent. It reads no function, " +
				"no user data, no parameter and no object. One step: turn this on and save, run the CloudShell " +
				"block again, and paste its last line. To undo it, turn this off, save and run the block again, " +
				"which deletes the role."),
		},
		{
			// Hidden and on: connecting a switched-off integration is not a
			// thing anybody means.
			Field: "enabled", Label: "Manage agent roles", Kind: setup.KindToggle,
			ConfigPath: "integrations.aws.enabled", Required: true, Hidden: true, Default: "true",
		},
	}
	for i := range reqs {
		switch reqs[i].Field {
		case "slug":
			reqs[i].Present, reqs[i].Resolved, reqs[i].Stored = setup.Plain(prov.Slug)
		case "home_region":
			reqs[i].Present, reqs[i].Resolved, reqs[i].Stored = setup.Plain(prov.HomeRegion)
		case "certificate_authority":
			reqs[i].Present, reqs[i].Resolved, reqs[i].Stored = setup.Held(prov.CertificateAuthority, resolve)
			if caHeld {
				// THE VALUE THE REFERENCE NAMES: the resolver takes a name,
				// and handed the whole `${NAME}` it found nothing to render.
				reqs[i].Public = cloudShellView(prov, setup.Deref(prov.CertificateAuthority, resolve))
			}
		case "connection":
			reqs[i].Present, reqs[i].Resolved, reqs[i].Stored = setup.Plain(prov.Connection)
		case "iam_read":
			reqs[i].Present, reqs[i].Resolved, reqs[i].Stored = setup.Toggle(prov.IAMRead)
		case "atlas_read":
			reqs[i].Present, reqs[i].Resolved, reqs[i].Stored = setup.Toggle(prov.AtlasRead)
		case "enabled":
			reqs[i].Present, reqs[i].Resolved, reqs[i].Stored = setup.Toggle(enabled)
		}
	}
	return reqs
}

// regionsMore says the Regions agents work in: once the home Region is saved,
// the list the company document sets, shown here.
func regionsMore(prov config.AWSProvisioning) vendortext.Text {
	if !config.AWSRegion(strings.TrimSpace(prov.HomeRegion)) {
		return vendortext.Plain("Agents work in this Region and us-east-1, unless the company document lists other Regions.")
	}
	return vendortext.Plain("Agents work in " + strings.Join(prov.RegionsOrDefault(), ", ") + ", as " +
		"integrations.aws.provisioning.regions sets them. Changing them changes the CloudShell block.")
}

// CloudShellURL is CloudShell in the home Region; the form fills {home_region}.
const CloudShellURL = "https://{home_region}.console.aws.amazon.com/cloudshell/home?region={home_region}"

// stacksURL is CloudFormation's stack list.
const stacksURL = outside.AWSStacksURL

// cloudShellView is the CloudShell block for the held certificate authority:
// the stack rendered with its certificate, never its key, for the slug, home
// Region and Regions saved. Nil until the slug and the home Region are. A
// stack that cannot be rendered says why in the block's place.
func cloudShellView(prov config.AWSProvisioning, bundle string) *setup.PublicView {
	company, home := Company(strings.TrimSpace(prov.Slug)), strings.TrimSpace(prov.HomeRegion)
	if !company.Valid() || !config.AWSRegion(home) {
		return nil
	}
	text, err := cloudShellText(company, home, prov.RegionsOrDefault(), prov.AtlasRead, bundle)
	if err != nil {
		text = "# Crewlet cannot render the stack: " + strings.TrimPrefix(err.Error(), "aws: ") + "\n"
	}
	view, err := setup.PublicOf(bundle, text, "sh")
	if err != nil {
		return nil
	}
	view.DrawnFrom = []string{"slug", "home_region", "atlas_read"}
	return view
}

func cloudShellText(company Company, home string, regions []string, atlas bool, bundle string) (string, error) {
	ca, err := ParseCA(bundle)
	if err != nil {
		return "", err
	}
	tpl, err := RenderStack(StackParams{Company: company, CAPEM: ca.CertificatePEM(),
		IssuerCN: ca.Cert.Subject.CommonName, Regions: regions, Atlas: atlas})
	if err != nil {
		return "", err
	}
	note := "# Agents may work in " + strings.Join(regions, ", ") + " (integrations.aws.provisioning.regions).\n"
	if atlas {
		note += "# The stack holds Atlas's read-only role (integrations.aws.provisioning.atlas_read).\n"
	}
	return note + CloudShellBlock(tpl, home, company), nil
}

// The form's labels and the output's format, which the steps say as the form does.
const (
	slugLabel        = "Short name"
	regionLabel      = "Home Region"
	certificateLabel = "Sign-in certificate"
	outputLabel      = "Stack output"
	outputFormat     = "five ARNs joined by commas, or seven with the Atlas reader"
)

// shellPlace is where the block runs.
const shellPlace = "CloudShell"

// Guide is what the connect form says around its fields: one pass, in order,
// from the name and Region that mint the certificate authority to an agent
// turned on, each step's place, what shows it worked, and what people hit.
func Guide() setup.Guide {
	w, ui := vendortext.W, vendortext.UI
	return setup.Guide{
		Summary: "Crewlet gives each agent its own IAM role in your account and signs it in for 15 minutes at " +
			"a time. No access key is stored.",
		Prepare: []setup.Step{
			{
				ID:    "name-the-stack-and-its-region",
				Title: "Name the stack and its Region", Where: setup.Here,
				Text: vendortext.Of(w("Enter a "), ui(slugLabel), w(", choose the "), ui(regionLabel),
					w(", then press "), ui("Connect"), w(".")),
				Result: vendortext.Of(w("Crewlet makes its certificate authority, and "), ui(certificateLabel),
					w(" shows the CloudShell block with a "), ui("Copy"), w(" button.")),
				Yields: "home_region",
			},
			{
				ID:    "run-the-block-in-cloudshell",
				Title: "Run the block in CloudShell", Where: shellPlace,
				Text: vendortext.Of(w("Copy the block whole with that button, sign in to the account agents will "+
					"work in as an administrator, open "), w("CloudShell in the home Region").At(CloudShellURL),
					w(", paste it and press Enter. It is safe to run again.")),
				Result: vendortext.Plain("It creates the stack crewlet-<name> and prints its output last: " +
					outputFormat + "."),
				Trouble: []setup.Trouble{
					{
						Sign: vendortext.Plain("It prints `Failed to create/update the stack`."),
						Fix: vendortext.Of(w("The stack's "), ui("Events"), w(" tab in "),
							ui("CloudFormation", "Stacks").At(stacksURL), w(" says why. Fix that and run the block "+
								"again, deleting a stack left in ROLLBACK_COMPLETE first.")),
					},
					{
						Sign: vendortext.Plain("You ran it in the wrong account."),
						Fix: vendortext.Of(w("Delete the crewlet-<name> stack there in "),
							ui("CloudFormation", "Stacks").At(stacksURL), w(", which removes all it made.")),
					},
				},
			},
			{
				ID:    "paste-the-stack-output",
				Title: "Paste the stack output", Where: setup.Here,
				Text: vendortext.Of(w("Paste that last line into "), ui(outputLabel), w(", press "),
					ui("Test connection"), w(", then press "), ui("Save"), w(".")),
				Result: vendortext.Of(w("The form closes, and within about a minute the status goes to "),
					ui("Connected"), w(".")),
				Trouble: []setup.Trouble{{
					Sign: vendortext.Plain("Crewlet says it is not a Crewlet stack output."),
					Fix: vendortext.Plain("Paste the whole last line. After the block changes the stack, paste " +
						"its new last line."),
				}},
				Yields: "connection",
			},
			{
				ID:    "turn-agents-on",
				Title: "Turn agents on", Where: setup.Here,
				Text: vendortext.Of(w("On the "), ui("Agents"), w(" tab, turn "), ui("On"), w(" each agent that "+
					"should use AWS, choose its "), ui("Access"), w(" level, then press "), ui("Review changes"),
					w(" and "), ui("Save and sync"), w(".")),
				Result: vendortext.Plain("Crewlet creates each agent's IAM role, limited by the Crewlet boundary. " +
					"An agent you do not turn on has no access."),
			},
		},
	}
}
