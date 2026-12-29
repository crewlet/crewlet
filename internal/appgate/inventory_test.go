package appgate

// stays are the names that are no integration's, by why the file has them.
var stays = map[string]map[string]string{
	"the word slack, for room that is left": {
		"cmd/crewlet/gitletimport.go":                         "slack",
		"dashboard/src/app/toastInset.tsx":                    "slack",
		"dashboard/src/components/PhaseCard.tsx":              "slack",
		"dashboard/src/lib/settled.ts":                        "slack",
		"dashboard/src/routes/live/browser/control/outbox.ts": "slack",
		"dashboard/src/routes/live/trace/Waterfall.tsx":       "slack",
		"dashboard/src/runtime/cropcopy.ts":                   "slack",
		"internal/config/company.go":                          "slack",
		"internal/engine/mcpcheck.go":                         "slack",
		"internal/estate/server.go":                           "slack",
		"internal/fleettime/stamp.go":                         "slack",
		"internal/gitlet/host/budget.go":                      "slack",
		"internal/iamdomain/sweeppublish.go":                  "slack",
		"internal/sandbox/executor/claudelinescan.go":         "slack",
		"internal/sandbox/executor/imagepass.go":              "slack",
		"internal/sandbox/executor/trim.go":                   "slack",
		"internal/sandbox/executor/trimwhole.go":              "slack",
		"internal/sandbox/supervised_unix.go":                 "slack",
		"internal/skipgate/skipgate.go":                       "slack",
		"internal/statelog/health.go":                         "slack",
		"internal/statelog/snapshot.go":                       "slack",
	},
	"GitHub Copilot, which is a harness, and what it asks GitHub for": {
		"dashboard/src/contract/harnesses.ts":                               "github",
		"dashboard/src/routes/settings/models/wizard/examples.ts":           "github",
		"dashboard/src/routes/settings/models/wizard/steps/HarnessStep.tsx": "github",
		"dashboard/src/routes/settings/models/wizard/steps/SignInStep.tsx":  "github",
		"internal/atlas/derive/settings.go":                                 "github",
		"internal/engine/agentrun.go":                                       "github",
		"internal/engine/githubmirrors.go":                                  "github",
		"internal/sandbox/executor/copilot.go":                              "github",
		"internal/sandbox/executor/copilotevents.go":                        "github",
		"internal/sandbox/executor/copilotmirror.go":                        "github",
		"internal/sandbox/executor/copilotrepo.go":                          "github",
		"internal/sandbox/executor/harnessmemory.go":                        "github",
		"internal/sandbox/launch.go":                                        "github",
		"internal/sandbox/protocol.go":                                      "github",
	},
	"the cloud that serves a harness its model": {
		"dashboard/src/routes/settings/models/wizard/draft.ts":         "aws",
		"internal/providers/llm/harness/harnessprofile/route.go":       "aws github googlecloud",
		"internal/providers/llm/harness/harnessprofile/signinroute.go": "aws",
		"internal/sandbox/executor/antigravity.go":                     "googlecloud",
		"internal/sandbox/executor/claudeaddress.go":                   "aws",
		"internal/sandbox/executor/claudecode.go":                      "aws googlecloud",
		"internal/sandbox/executor/claudestart.go":                     "aws",
		"internal/sandbox/executor/hermes.go":                          "aws googlecloud",
		"internal/sandbox/executor/opencode.go":                        "aws cloudflare gitlab googlecloud",
		"internal/sandbox/executor/pi.go":                              "aws cloudflare googlecloud",
	},
	"the object store's s3 backend, through AWS's own library": {
		"internal/objstore/s3obj/probe.go":     "aws",
		"internal/objstore/s3obj/readahead.go": "aws",
		"internal/objstore/s3obj/retry.go":     "aws",
		"internal/objstore/s3obj/s3obj.go":     "aws",
	},
	"the signature that any module's file can ask for": {
		"internal/sigv4/sigv4.go": "aws",
	},
	"a credential is known by its shape, whoever has the integration": {
		"internal/redact/growth.go": "aws",
		"internal/redact/redact.go": "aws digitalocean github gitlab slack",
		"internal/redact/stream.go": "aws",
	},
	"Crewlet's own repository, where a fault of the engine is reported": {
		"dashboard/src/components/IssueDraft.tsx":       "github",
		"dashboard/src/components/KeptReport.tsx":       "github",
		"dashboard/src/routes/settings/Diagnostics.tsx": "github",
		"internal/advisor/defects.go":                   "github",
		"internal/advisor/steps.go":                     "github",
		"internal/issuereport/relay.go":                 "github",
	},
	"what a repository's files say of what it uses": {
		"dashboard/src/contract/atlas.ts":      "aws cloudflare datadog digitalocean github gitlab googlecloud scaleway slack",
		"dashboard/src/routes/atlas/words.ts":  "aws cloudflare datadog digitalocean github gitlab googlecloud scaleway slack",
		"dashboard/src/routes/atlas/writes.ts": "cloudflare",
		"internal/atlas/codescan/tables.go":    "aws cloudflare datadog digitalocean github gitlab googlecloud scaleway slack",
		"internal/atlas/vendor.go":             "aws cloudflare datadog digitalocean github gitlab googlecloud scaleway slack",
		"internal/delegated/paths.go":          "gitlab",
	},
	"an address on the open web that is no integration": {
		"internal/artifactupload/lint/allowlist.go": "cloudflare",
		"internal/email/mailtext/owner.go":          "atlassian",
		"internal/providers/llm/harness/doctor.go":  "cloudflare",
	},
	"where Claude Code gets a plugin from": {
		"internal/notehelper/claudeplugins.go": "github",
		"internal/notehelper/claudestart.go":   "github",
	},
}

// named are the apps that each file named when the gate arrived, and still does. It only
// shrinks.
var named = map[string]string{
	// The vendors of the atlas.
	"dashboard/src/contract/atlas.ts":     "atlassian",
	"dashboard/src/routes/atlas/words.ts": "atlassian",
	"internal/atlas/vendor.go":            "atlassian",

	// The changes at a code host.
	"dashboard/src/routes/advisor/rows.tsx":   "github",
	"dashboard/src/routes/chatlet/Attach.tsx": "github",
	"internal/advisor/stalls.go":              "github",
	"internal/api/queries/advisorstalls.go":   "github",

	// The links in a text.
	"dashboard/src/lib/codeHosts.ts":    "github",
	"dashboard/src/lib/inlineTokens.ts": "atlassian confluence jira slack",

	// The curated tool servers.
	"internal/mcp/catalogue/curated.go": "atlassian cloudflare confluence datadog digitalocean expo github jira scaleway",
}
