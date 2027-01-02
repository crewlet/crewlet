package config

import (
	"cmp"
	"iter"
	"maps"
	"slices"
	"strings"

	"github.com/crewlet/crewlet/internal/seat/placement"
)

// SettingClass is what the engine asks of a change of a node's own file that reaches it through the
// engine: its API, its command line, Ask Crewlet. Whoever can edit the file on the node asks nobody.
type SettingClass string

const (
	// SettingOpen is changed by whoever may operate the node, and by Ask Crewlet once a person has
	// said yes to it.
	SettingOpen SettingClass = "open"

	// SettingPerson says who gets in and at what address, what the engine trusts, loads into itself or
	// writes over, or where a credential or the company's data goes on another machine. A person signed
	// in as themselves changes it, never Ask Crewlet.
	SettingPerson SettingClass = "person"

	// SettingProcedure takes more than a new value and a restart of this node: files have to move with
	// it, other nodes have to change at once, or it was settled when a stream or a bucket was made. The
	// engine doesn't change it, and says where the steps are ([SettingRule.How]).
	SettingProcedure SettingClass = "procedure"

	// SettingFleet has one value for the whole fleet, which an administrator changes once while every
	// node works ([FleetSettings]). What a node's own file gives is what it starts with before anybody has
	// set it, so a change of one node's file is no way to change it.
	SettingFleet SettingClass = "fleet"
)

// SettingClasses is every class there is.
func SettingClasses() []SettingClass {
	return []SettingClass{SettingOpen, SettingPerson, SettingProcedure, SettingFleet}
}

// Valid reports whether c is one of this build's classes.
func (c SettingClass) Valid() bool { return slices.Contains(SettingClasses(), c) }

// SettingRule is what a change of one setting is held to.
type SettingRule struct {
	Class SettingClass `json:"class"`
	// How is where a [SettingProcedure]'s steps are, or how a [SettingFleet] is changed, a page and its
	// heading's anchor: "docs/guides/node-settings.md#moving-a-nodes-files". Empty for the other classes.
	How string `json:"how,omitempty"`
	// Person is whether only a person signed in as themselves changes it, never Ask Crewlet: each
	// [SettingPerson], and those of a [SettingFleet] that say where the company's data goes.
	Person bool `json:"person"`
}

// personRule is that of a [SettingPerson].
var personRule = SettingRule{Class: SettingPerson, Person: true}

// A SETTING is a path of fields down to a value that is no struct, so a list or a map is ONE setting:
// `api.auth.tokens` and `node.labels` are, as `store.path` is.
//
// ONE TABLE, not a tag on each field: `store.objects.s3` and `backup.offsite.s3` are one Go type and two
// rules, and who may change what is one policy, read and reviewed in one place. A rule for a block holds
// for all that is under it, but an open rule names no block: what is added to one is a person's until
// somebody decides otherwise. TestEverySettingHasARule holds the table to the fields, both ways.

// openSettings are put in force by a restart of this node, for this node alone.
var openSettings = []string{
	"api.port", "api.public.port", "api.artifacts.port",
	"artifacts.limits.artifacts", "artifacts.limits.company_bytes", "artifacts.limits.data_bytes",
	"artifacts.limits.data_store_bytes", "artifacts.limits.pending_bytes",
	"backup.enabled", "backup.dir", "backup.interval", "backup.keep_last", "backup.keep_daily",
	"backup.offsite.keep_last", "backup.offsite.keep_daily",
	"dictation.enabled", "dictation.max_concurrent", "dictation.session_seconds", "dictation.idle_seconds",
	"gitlet.cache_dir", "gitlet.cache_max_bytes",
	"gitlet.max_checks", "gitlet.max_processes", "gitlet.max_transfers",
	"logging.level", "logging.format", "logging.stderr",
	"logging.file.level", "logging.file.format", "logging.file.max_size_mb", "logging.file.max_backups",
	"mail.port",
	"node.roles", "node.labels", "node.max_concurrent", "node.boxes.max_cores", "node.boxes.max_memory_mib",
	"retention.backup_owner",
	"store.max_open_conns", "store.busy_timeout_seconds", "store.snapshot_dir",
	"stream.debug", "stream.sync", "stream.store_max_bytes",
	"stream.tracker_retention.min_age", "stream.tracker_retention.backup_max_age",
	"stream.tracker_retention.backup_floor", "stream.tracker_retention.snapshot_interval",
	"stream.tracker_retention.rejoin_window",
}

// personSettings are a person's, for what [SettingPerson] says.
var personSettings = []string{
	// Who gets in, and at what address.
	"api.auth", "operate", "api.trusted_proxies", "mail.trusted_proxies",
	"api.host", "api.public.host", "api.artifacts.host", "mail.host",
	"api.external_url", "api.public.external_url", "api.artifacts.external_url",
	// Where a credential or the company's data goes on another machine.
	"stream.credentials", "stream.token", "stream.tls",
	"backup.offsite.s3", "platform_mail", "artifacts.render.browser_url", "gitlet.import_allow_private",
	// A library the engine loads, and a file it appends to and renames, whatever that file is.
	"dictation.recognizer_dir", "logging.file.path",
	// Whose list of integrations people pick from, and where the node asks for it.
	"modules.catalog",
	// Whether the engine leaves the file to a tool.
	"node.managed_by",
}

// fleetSettings are the settings of [FleetSettings], each with what carries it out in the engine's duty for it
// (internal/engine/fleetsettings.go, and filesmove.go for those that say where the company's files are).
var fleetSettings = []string{
	"store.objects.backend", "store.objects.s3.endpoint", "store.objects.s3.region", "store.objects.s3.bucket",
	"store.objects.s3.prefix", "store.objects.s3.path_style", "store.objects.s3.access_key_id",
	"store.objects.s3.secret_access_key",
	"store.objects.nats_max_bytes", "stream.event_retention_hours", "stream.replicas",
	"stream.access_log_max_bytes", "stream.advisor_log_max_bytes", "stream.artifact_data_log_max_bytes",
	"stream.artifacts_log_max_bytes", "stream.assistant_log_max_bytes", "stream.atlas_log_max_bytes",
	"stream.chat_log_max_bytes", "stream.code_log_max_bytes", "stream.email_log_max_bytes",
	"stream.executor_log_max_bytes", "stream.iam_log_max_bytes", "stream.pages_log_max_bytes",
	"stream.tracker_log_max_bytes", "stream.usage_log_max_bytes",
}

// dataRole is `node.roles` where a change gives the node the data role or takes it away, the one role that
// is a promise about the disk ([placement.RoleData]).
const dataRole = "node.roles[data]"

// procedureSettings are the settings each procedure is for, by where its steps are.
var procedureSettings = map[string][]string{
	"docs/concepts/coordination.md#the-lease-ttl-bounds-seats-and-presence-only": {"coordination.lease_ttl_seconds"},
	"docs/concepts/secret-store.md#keeping-the-keyring-in-vault":                 {"secrets.vault"},
	"docs/concepts/secret-store.md#changing-the-key-in-the-file":                 {"secrets"},
	"docs/guides/deployment.md#an-external-nats-server":                          {"stream.type", "stream.url"},
	"docs/guides/deployment.md#every-node-embeds-a-member-of-one-cluster":        {"stream.cluster"},
	"docs/guides/fleet.md#nodes-that-hold-no-data":                               {"store.scratch", dataRole},
	"docs/guides/fleet.md#the-broker-members-and-leaves":                         {"stream.leaf"},
	"docs/guides/node-settings.md#moving-a-nodes-files":                          {"store.path", "store.replicated_path", "stream.store_dir"},
	"docs/guides/node-settings.md#giving-a-node-another-id":                      {"node.id"},
}

// settingRules is every rule, by the setting or the block it is for.
var settingRules = func() map[string]SettingRule {
	out := map[string]SettingRule{}
	for _, path := range openSettings {
		out[path] = SettingRule{Class: SettingOpen}
	}
	for _, path := range personSettings {
		out[path] = personRule
	}
	for _, path := range fleetSettings {
		out[path] = SettingRule{Class: SettingFleet, How: "docs/guides/node-settings.md#settings-of-the-whole-fleet",
			Person: OfFiles(path)}
	}
	for how, paths := range procedureSettings {
		for _, path := range paths {
			out[path] = SettingRule{Class: SettingProcedure, How: how}
		}
	}
	return out
}()

// fleetWide are the settings and blocks that every node is to have alike: what they say holds for the company, and whichever
// node a request or a duty of the fleet falls to goes by its own. What a procedure is for isn't among them: its steps say
// what else of the fleet changes. Nor is what the fleet has one value of ([SettingFleet]), which no node goes by its own of.
var fleetWide = func() map[string]bool {
	out := map[string]bool{}
	for _, path := range []string{
		"api.external_url", "api.public.external_url", "api.artifacts.external_url", // What each node builds links on.
		"api.auth.tokens", "api.auth.oidc", // Who signs in, on whichever node they reach.
		"api.auth.limits.max_issuer_grace", // By the one node that asks the issuer.
		"artifacts.limits",                 // The company's, by whichever node takes the write.
		"platform_mail",                    // Queued by the node that invites somebody, and sent by any that runs workers.
		// When a log is trimmed, by whichever data node does.
		"stream.tracker_retention.min_age", "stream.tracker_retention.backup_max_age",
		"stream.tracker_retention.backup_floor",
	} {
		out[path] = true
	}
	return out
}()

// FleetWide reports whether the setting at path is one that every node is to have alike.
func FleetWide(path string) bool {
	is, _ := nearest(fleetWide, path)
	return is
}

// entrances are the settings and blocks that say who gets in to a node, and where. A change of one can leave the node at work
// and everybody outside, which the node can't tell.
var entrances = map[string]bool{"api.auth": true, "api.external_url": true, "api.host": true, "api.port": true,
	"api.trusted_proxies": true}

// Entrance reports whether the setting at path says who gets in to its node, or where.
func Entrance(path string) bool {
	is, _ := nearest(entrances, path)
	return is
}

// SettingRules is every rule with the setting or the block it is for, in no order.
func SettingRules() iter.Seq2[string, SettingRule] { return maps.All(settingRules) }

// RuleOf is what a change of the setting at path is held to: its own rule, or that of the nearest block
// above it. WHERE THERE IS NONE, for a name this build doesn't know, it is a person's.
func RuleOf(path string) SettingRule {
	if rule, ok := nearest(settingRules, path); ok {
		return rule
	}
	return personRule
}

// nearest is what said has for path, or else for the nearest block above it.
func nearest[V any](said map[string]V, path string) (V, bool) {
	for {
		if v, ok := said[path]; ok {
			return v, true
		}
		above := strings.LastIndexByte(path, '.')
		if above < 0 {
			var none V
			return none, false
		}
		path = path[:above]
	}
}

// ruleBetween is [RuleOf] for a change of what a node's file gives from was to is, for the two settings
// whose rule goes by their values.
func ruleBetween(path string, was, is map[string]any, r *Resolver) SettingRule {
	switch {
	case path == "node.roles" && givesData(was, r) != givesData(is, r):
		return RuleOf(dataRole)
	case path == "coordination.lease_ttl_seconds" && ownBroker(is, r):
		// A node gives the leases their time at each start where the broker that keeps them is its own.
		// In a fleet it was settled when their bucket was made (internal/coord/kv's Open).
		return SettingRule{Class: SettingOpen}
	}
	return RuleOf(path)
}

// givesData is whether given gives a node the data role: naming no role gives every one.
func givesData(given map[string]any, r *Resolver) bool {
	node, _ := given["node"].(map[string]any)
	roles, _ := node["roles"].([]any)
	return len(roles) == 0 || slices.ContainsFunc(roles, func(role any) bool {
		return placement.NodeRole(textFrom(role, r)) == placement.RoleData
	})
}

// ownBroker is whether given has a node embed its broker, as a member of no cluster.
func ownBroker(given map[string]any, r *Resolver) bool {
	stream, _ := given["stream"].(map[string]any)
	cluster, _ := stream["cluster"].(map[string]any)
	leaf, _ := stream["leaf"].(map[string]any)
	joins, _ := leaf["urls"].([]any)
	kind := cmp.Or(StreamType(textFrom(stream["type"], r)), DefaultBootstrap().Stream.Type)
	return kind == StreamEmbedded && textFrom(cluster["name"], r) == "" && len(joins) == 0
}

// textFrom is a text a file gives as [ParseBootstrap] reads it.
func textFrom(given any, r *Resolver) string {
	text, _ := given.(string)
	return strings.TrimSpace(r.Value(text))
}
