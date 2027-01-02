package engine

import (
	"errors"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/nodejoin"
)

// wants is what a machine wants its settings written for. It joins at another address of the dashboard's than the one that the company
// builds its links on.
var wants = nodejoin.Wants{Address: "http://10.0.0.4:8000", Dir: "/home/ada/.crewlet", Port: 8001}

// servesAll is the file of a node that has every role, with settings of each, and every one that the nodes are to have alike.
func servesAll(t *testing.T) *config.Bootstrap {
	t.Helper()
	b := testBootstrap(t)
	b.Node = config.Node{ID: "node-a", Labels: map[string]string{"zone": "eu"}, MaxConcurrent: 4}
	b.Store = config.Store{Path: "/var/lib/crewlet/crewlet.db", SnapshotDir: "/var/lib/crewlet/snapshots"}
	b.Stream = config.Stream{Type: config.StreamEmbedded, StoreDir: "/var/lib/crewlet/stream", Replicas: 3, EventRetentionHours: 72,
		Cluster:          config.StreamCluster{Name: "acme", Port: 6222, Peers: []string{"nats-route://node-b:6222", "nats-route://node-c:6222"}},
		TrackerRetention: config.TrackerRetention{MinAgeRaw: "48h", BackupMaxAgeRaw: "36h", BackupFloor: config.BackupFloorOperator}}
	b.Coordination.LeaseTTLSeconds = 30
	b.API = config.API{Host: "0.0.0.0", Port: 8000, ExternalURL: "https://crewlet.example.com",
		Public:    config.APIPublic{Host: "0.0.0.0", Port: 8443, ExternalURL: "https://hooks.example.com"},
		Artifacts: config.APIArtifacts{Port: 8444, ExternalURL: "https://{artifact}.artifacts.example.com"},
		Auth: config.APIAuth{Admin: iam.AdminServe, Tokens: []config.APIToken{{ID: "ci", Token: "a-token-that-is-long-enough-to-take",
			Grants: []iam.Grant{iam.GrantAdmin}}}}}
	b.Artifacts.Limits.CompanyBytes = 8 << 30
	b.PlatformMail = config.PlatformMail{URL: "https://mail.example.com", KeyID: "abcdefghijklmnop", Key: "a key"}
	return &b
}

// readsAs is settings as the machine reads them.
func readsAs(t *testing.T, of *config.Bootstrap) (*config.Bootstrap, nodejoin.Settings) {
	t.Helper()
	settings, err := settingsFor("box-1", of, wants)
	if err != nil {
		t.Fatalf("write its settings: %v", err)
	}
	b, err := config.ParseBootstrap([]byte(settings.File), config.EnvOnly())
	if err != nil {
		t.Fatalf("read its settings: %v\n%s", err, settings.File)
	}
	return b, settings
}

// A SERVER THAT JOINS RUNS AGENTS AND NOTHING ELSE: it reaches the company where it joined, with the company's keys, keeps nothing of its
// own, opens no port to another machine, and its file holds NO SETTING BEYOND THOSE, whatever the one that answered it has. One that is for
// another role would do nothing there, or ask the fleet for what it has decided.
//
// Mutations, each red: leave any one of them out; hand over who signs in, the broker's copies, or the node's own labels.
func TestTheFileOfAServerThatJoinsHoldsWhatItNeedsAndNoMore(t *testing.T) {
	t.Parallel()
	of := servesAll(t)
	got, settings := readsAs(t, of)
	want := config.DefaultBootstrap()
	want.Node = config.Node{ID: "box-1", Roles: []string{"seats"}}
	want.Store = config.Store{Path: "/home/ada/.crewlet/node.db", Scratch: true}
	want.Stream.Leaf.URLs = []string{wants.Address}
	want.Coordination.LeaseTTLSeconds = 30
	want.API = config.API{Host: "127.0.0.1", Port: 8001, ExternalURL: of.API.ExternalURL,
		Public: config.APIPublic{Port: 8443, ExternalURL: of.API.Public.ExternalURL}, Artifacts: of.API.Artifacts}
	want.Secrets = of.Secrets
	want.Artifacts.Limits = of.Artifacts.Limits
	if !reflect.DeepEqual(*got, want) {
		t.Errorf("it starts with\n%+v\nwant\n%+v", *got, want)
	}
	if len(settings.Beside) != 0 || !strings.HasPrefix(settings.File, "# ") {
		t.Errorf("beside its file are %v, which begins %.40q", slices.Collect(maps.Keys(settings.Beside)), settings.File)
	}
}

// EVERY SETTING THAT THE NODES ARE TO HAVE ALIKE IS HANDED OVER, or is another role's: a node that builds its links on another address, or
// holds the company's artifacts to another limit, is a fault that nobody sees until it does.
//
// Mutation: leave one of them out.
func TestWhatEveryNodeIsToHaveAlikeIsHandedOver(t *testing.T) {
	t.Parallel()
	// Why a node that runs agents and nothing else goes without.
	others := map[string]string{
		"api.auth.tokens":                         "who signs in is asked where the dashboard is served",
		"api.auth.oidc":                           "who signs in is asked where the dashboard is served",
		"api.auth.limits.max_issuer_grace":        "the one node that asks the issuer serves the dashboard",
		"platform_mail":                           "it is queued where somebody is invited, and sent by the workers",
		"stream.tracker_retention.min_age":        "the logs are trimmed by those that keep them",
		"stream.tracker_retention.backup_max_age": "the logs are trimmed by those that keep them",
		"stream.tracker_retention.backup_floor":   "the logs are trimmed by those that keep them",
	}
	of := servesAll(t)
	got, _ := readsAs(t, of)
	held := func(b *config.Bootstrap, path string) map[string]string {
		all, err := b.Settings()
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]string{}
		for _, s := range all {
			if s.Given && (s.Path == path || strings.HasPrefix(s.Path, path+".") || strings.HasPrefix(s.Path, path+"[")) {
				out[s.Path] = s.Held
			}
		}
		return out
	}
	alike := settingsAlike(reflect.TypeFor[config.Bootstrap](), "")
	for path := range others {
		if !slices.Contains(alike, path) {
			t.Errorf("%s is none of those that the nodes are to have alike: %v", path, alike)
		}
	}
	for _, path := range alike {
		has, given := held(of, path), held(got, path)
		if _, another := others[path]; another {
			if len(given) != 0 {
				t.Errorf("%s is handed over, which is another role's", path)
			}
			continue
		}
		if len(has) == 0 || !maps.Equal(has, given) {
			t.Errorf("%s is %v on the other nodes, and %v on the one that joins", path, has, given)
		}
	}
}

// settingsAlike is each setting, or block of them, below at that every node is to have alike.
func settingsAlike(of reflect.Type, at string) (out []string) {
	for i := range of.NumField() {
		field := of.Field(i)
		name, _, _ := strings.Cut(field.Tag.Get("json"), ",")
		if !field.IsExported() || name == "" || name == "-" {
			continue
		}
		path := strings.TrimPrefix(at+"."+name, ".")
		if config.FleetWide(path) {
			out = append(out, path)
		} else if field.Type.Kind() == reflect.Struct {
			out = append(out, settingsAlike(field.Type, path)...)
		}
	}
	return out
}

// A SERVER SIGNS IN TO THE COMPANY'S OWN BROKER AS THE OTHERS DO, with what their files hold of it, which it gets with its settings: the paths
// there are another machine's. What can't be had is said by the setting that names it.
//
// Mutations, each red: leave the paths as they are; leave a file out; take whatever size it has; go past one that can't be read.
func TestAServerSignsInToTheCompanysOwnBroker(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	put := func(name, holds string) string {
		at := filepath.Join(dir, name)
		if err := os.WriteFile(at, []byte(holds), 0o600); err != nil {
			t.Fatal(err)
		}
		return at
	}
	of := servesAll(t)
	of.Stream = config.Stream{Type: config.StreamNATS, URL: "tls://nats.example.com:4222", Token: "a-token",
		Credentials: put("crewlet.creds", "a sign-in"), TLS: config.NATSTLS{CA: put("ca.pem", "an authority"), Cert: put("tls.crt", "a certificate"),
			Key: put("tls.key", "its key")}}
	got, settings := readsAs(t, of)
	want := config.Stream{Type: config.StreamNATS, URL: of.Stream.URL, Token: "a-token", Credentials: "/home/ada/.crewlet/nats.creds", Replicas: 1,
		TLS: config.NATSTLS{CA: "/home/ada/.crewlet/nats-ca.pem", Cert: "/home/ada/.crewlet/nats-cert.pem", Key: "/home/ada/.crewlet/nats-key.pem"}}
	if !reflect.DeepEqual(got.Stream, want) || !got.Store.Scratch {
		t.Errorf("it dials with %+v, want %+v", got.Stream, want)
	}
	beside := map[string]string{}
	for name, holds := range settings.Beside {
		beside[name] = string(holds)
	}
	if want := map[string]string{"nats.creds": "a sign-in", "nats-ca.pem": "an authority", "nats-cert.pem": "a certificate",
		"nats-key.pem": "its key"}; !maps.Equal(beside, want) {
		t.Errorf("beside its file are %v, want %v", beside, want)
	}

	of.Stream.TLS.CA = put("roots.pem", strings.Repeat("r", nodejoin.MaxBesideBytes))
	if _, err := settingsFor("box-1", of, wants); !makesNone(err, "stream.tls.ca") {
		t.Errorf("with more than a machine can be given: %v", err)
	}
	of.Stream.TLS.CA = filepath.Join(dir, "gone.pem")
	if _, err := settingsFor("box-1", of, wants); !makesNone(err, "stream.tls.ca") || !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("with a file that isn't there: %v", err)
	}
}

// makesNone reports whether err is that no settings can be made, for a reason that names what.
func makesNone(err error, what string) bool {
	none, is := errors.AsType[*NoJoinSettings](err)
	return is && strings.Contains(none.Why.Error(), what)
}

// A SERVER READS THE COMPANY'S FILES WHERE THE OTHERS DO: a node whose own names another store refuses to start, and only the bucket's are
// named, since the broker keeps them where nobody says.
//
// Mutations, each red: leave the bucket out; ask for room in the broker.
func TestAServerReadsTheCompanysFilesWhereTheOthersDo(t *testing.T) {
	t.Parallel()
	of := servesAll(t)
	bucket := config.S3Bucket{Endpoint: "https://s3.example.com", Region: "auto", Bucket: "acme", Prefix: "crewlet/", PathStyle: true,
		AccessKeyID: "an-id", SecretAccessKey: "a-key"}
	of.Store.Objects = config.StoreObjects{Backend: config.ObjectBackendS3, S3: bucket}
	if got, _ := readsAs(t, of); got.Store.Objects != of.Store.Objects {
		t.Errorf("it reads them in %+v, want %+v", got.Store.Objects, of.Store.Objects)
	}
	of.Store.Objects = config.StoreObjects{Backend: config.ObjectBackendNATS, NatsMaxBytes: 2 << 30}
	if got, _ := readsAs(t, of); got.Store.Objects != (config.StoreObjects{}) {
		t.Errorf("of the broker's it is told %+v", got.Store.Objects)
	}
}

// A MACHINE IS GIVEN WHAT IT CAN START WITH OR NOTHING, and whoever made the code hears why: an address that no file can hold, or a value that
// it would read as a variable of its own, would be a node that never comes up, with the company's keys on its disk.
//
// Mutations, each red: hand over what its own start refuses; let a value name a variable.
func TestNoFileIsMadeThatAServerCannotStartWith(t *testing.T) {
	t.Parallel()
	of := servesAll(t)
	for what, c := range map[string]struct {
		change func(of *config.Bootstrap, want *nodejoin.Wants)
		says   string
	}{
		"an address that is none": {func(_ *config.Bootstrap, want *nodejoin.Wants) { want.Address = "crewlet.example.com" }, "stream.leaf.urls"},
		"a value of two variables": {func(of *config.Bootstrap, _ *nodejoin.Wants) {
			of.Stream = config.Stream{Type: config.StreamNATS, URL: "nats://nats.example.com:4222", Token: "a${HOME}b"}
		}, "${HOME}"},
		"a broker of this machine's": {func(of *config.Bootstrap, _ *nodejoin.Wants) {
			of.Stream = config.Stream{Type: config.StreamNATS, URL: "nats://localhost:4222, nats://[::1]:4223", Token: "a-token"}
		}, "stream.url"},
	} {
		b, want := *of, wants
		c.change(&b, &want)
		if settings, err := settingsFor("box-1", &b, want); !makesNone(err, c.says) || settings.File != "" {
			t.Errorf("with %s: %.60q, %v, want it refused and %q named", what, settings.File, err, c.says)
		}
	}
	of.Stream = config.Stream{Type: config.StreamNATS, URL: "nats://localhost:4222,nats://nats.example.com:4222", Token: "a-token"}
	if got, _ := readsAs(t, of); got.Stream.URL != of.Stream.URL {
		t.Errorf("with one broker of two within reach it dials %q", got.Stream.URL)
	}
}
