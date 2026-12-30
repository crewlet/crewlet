package config_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/config"
)

// THE BLOCK IS VALIDATED WHERE IT WAS WRITTEN: an unknown backend, an s3
// backend with no bucket or region or with half a key, and a bucket named
// under a backend that would not use it are refused naming the field; the
// zero block is the nats backend, and a complete bucket is accepted.
func TestTheObjectsBlockIsValidated(t *testing.T) {
	t.Parallel()
	bucket := config.S3Bucket{Region: "us-east-1", Bucket: "files"}
	for name, tc := range map[string]struct {
		objects config.StoreObjects
		refuse  string // "" = accepted
	}{
		"the zero block": {config.StoreObjects{}, ""},
		"nats named":     {config.StoreObjects{Backend: config.ObjectBackendNATS}, ""},
		"a bucket":       {config.StoreObjects{Backend: config.ObjectBackendS3, S3: bucket}, ""},
		"a bucket with keys": {config.StoreObjects{Backend: config.ObjectBackendS3, S3: config.S3Bucket{
			Region: "auto", Bucket: "files", Endpoint: "https://example.com",
			AccessKeyID: "AKIAEXAMPLE", SecretAccessKey: "example"}}, ""},
		"an unknown backend": {config.StoreObjects{Backend: "disk"}, "store.objects.backend"},
		"s3 and no bucket": {config.StoreObjects{Backend: config.ObjectBackendS3,
			S3: config.S3Bucket{Region: "us-east-1"}}, "store.objects.s3.bucket"},
		"s3 and no region": {config.StoreObjects{Backend: config.ObjectBackendS3,
			S3: config.S3Bucket{Bucket: "files"}}, "store.objects.s3.region"},
		"half a key": {config.StoreObjects{Backend: config.ObjectBackendS3, S3: config.S3Bucket{
			Region: "us-east-1", Bucket: "files", AccessKeyID: "AKIAEXAMPLE"}}, "store.objects.s3"},
		"a bucket nats would ignore": {config.StoreObjects{S3: bucket}, "store.objects.s3"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			b := config.RunnableBootstrap()
			b.Stream.StoreDir = t.TempDir()
			b.Store.Objects = tc.objects
			err := b.Validate()
			if tc.refuse == "" {
				if err != nil {
					t.Fatalf("refused: %v", err)
				}
				return
			}
			if err == nil {
				t.Fatalf("accepted %+v", tc.objects)
			}
			if !strings.Contains(err.Error(), tc.refuse) {
				t.Errorf("refusal %q does not name %s", err, tc.refuse)
			}
		})
	}
}

// WHAT EVERY NODE IS TOLD OF NAMES ITS CREDENTIALS AND HOLDS NONE: one that is written out, on its own or beside a name, is refused, and the
// refusal doesn't quote it.
//
// Mutations: take what is written for a name; take a name with something around it; say which credential it was by quoting it.
func TestAStoreThatEveryNodeIsToldOfNamesItsCredentials(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		id, secret string // as written
		names      [2]string
		refuses    []string
	}{
		"two names": {"${FILES_ID}", "${FILES_KEY}", [2]string{"FILES_ID", "FILES_KEY"}, nil},
		"none":      {"", "", [2]string{}, nil},
		"both written out": {"AKIAEXAMPLE", "example-secret", [2]string{},
			[]string{"store.objects.s3.access_key_id", "store.objects.s3.secret_access_key"}},
		"a name within": {"${FILES_ID}", "example-${FILES_KEY}", [2]string{}, []string{"store.objects.s3.secret_access_key"}},
	} {
		id, secret, err := config.StoreObjects{Backend: config.ObjectBackendS3,
			S3: config.S3Bucket{AccessKeyID: tc.id, SecretAccessKey: tc.secret}}.KeyNames()
		if (err != nil) != (len(tc.refuses) > 0) {
			t.Errorf("%s: %v", name, err)
		}
		if err == nil {
			if got := [2]string{id, secret}; got != tc.names {
				t.Errorf("%s: they are kept as %q, want %q", name, got, tc.names)
			}
			continue
		}
		for _, field := range tc.refuses {
			if !strings.Contains(err.Error(), field) {
				t.Errorf("%s: the refusal doesn't name %s: %v", name, field, err)
			}
		}
		if strings.Contains(err.Error(), "example-") || strings.Contains(err.Error(), "AKIA") {
			t.Errorf("%s: the refusal holds the credential: %v", name, err)
		}
	}
}

// AN S3 ENDPOINT NO REQUEST CAN REACH IS REFUSED, naming the field, and every
// form the client reaches is accepted. Refused: a port outside 1 to 65535, an
// IPv6 zone holding `]`, `%` or a space, and an endpoint the client refuses at
// start (unparsable, no scheme or another, no host, a query). Accepted: a
// scheme's own port, a port with leading zeros or none after its colon, an
// upper-case scheme, a base path, an empty query, a non-ASCII host, a bracketed
// IPv6 with an interface's name or number as zone, an empty host beside a port.
//
// Mutation: drop the port range, zone characters, scheme or query and a refused
// case is accepted; refuse a port of none or leading zeros, an empty query or a
// numeric zone and an accepted case is refused.
func TestAnS3EndpointNoRequestCanReachIsRefused(t *testing.T) {
	t.Parallel()
	for endpoint, refused := range map[string]bool{
		"https://minio.storage.example":           false,
		"https://minio.storage.example:":          false,
		"http://127.0.0.1:9000":                   false,
		"http://127.0.0.1:09000":                  false,
		"http://127.0.0.1:1":                      false,
		"http://127.0.0.1:65535":                  false,
		"HTTP://127.0.0.1:9000":                   false,
		"http://127.0.0.1:9000/base":              false,
		"http://127.0.0.1:9000?":                  false,
		"https://bücher.example":                  false,
		"https://[::1]:9000":                      false,
		"https://[fe80::1%25eth0]:9000":           false,
		"https://[fe80::1%25eth0.100]:9000":       false,
		"https://[fe80::1%251]:9000":              false,
		"http://:9000":                            false,
		"http://127.0.0.1:0":                      true,
		"http://127.0.0.1:65536":                  true,
		"http://127.0.0.1:99999":                  true,
		"http://127.0.0.1:99999999999999999999":   true,
		"https://[fe80::1%25eth0]]:9000":          true,
		"https://[fe80::1%25eth0]]/":              true,
		"https://[fe80::1%25eth0%5D]:9000":        true,
		"https://[fe80::1%25e%20th0]:9000":        true,
		"https://[fe80::1%25%2525]:9000":          true,
		"https://minio.storage.example:9000:9000": true,
		"https://::1:9000":                        true,
		"https://x[::1]:9000":                     true,
		"minio.storage.example":                   true,
		"minio.storage.example:9000":              true,
		"//minio.storage.example":                 true,
		"ftp://minio.storage.example":             true,
		"http://":                                 true,
		"http://127.0.0.1:9000/?tenant=nimbus":    true,
		"https://minio.storage.example/a@b":       false,
		"https://ops:hunter2@minio.example:9000":  true,
		"https://ops@minio.example:9000":          true,
		"https://ops:hunter2/x@minio.example":     true,
		"https://ops:hunter2 @minio.example":      true,
	} {
		t.Run(endpoint, func(t *testing.T) {
			t.Parallel()
			b := config.RunnableBootstrap()
			b.Stream.StoreDir = t.TempDir()
			b.Store.Objects = config.StoreObjects{Backend: config.ObjectBackendS3,
				S3: config.S3Bucket{Endpoint: endpoint, Region: "us-east-1", Bucket: "files"}}
			err := b.Validate()
			switch {
			case !refused && err != nil:
				t.Fatalf("a form the client reaches was refused: %v", err)
			case refused && err == nil:
				t.Fatal("accepted an endpoint no request can reach")
			case refused && !strings.Contains(err.Error(), "store.objects.s3.endpoint"):
				t.Errorf("refusal %q does not name store.objects.s3.endpoint", err)
			case refused && strings.Contains(err.Error(), "hunter2"):
				t.Errorf("refusal %q quotes a password", err)
			}
		})
	}
}

// THE IDENTITY NAMES WHERE THE FILES ARE, and nothing else: two nodes reaching
// one bucket with different keys are one store, and two buckets — or one
// bucket under two prefixes — are two.
func TestTheObjectsIdentityNamesWhereTheFilesAre(t *testing.T) {
	t.Parallel()
	nats := config.StoreObjects{}
	if got := nats.Identity(); got != "nats" {
		t.Fatalf("the default identity is %q", got)
	}
	a := config.StoreObjects{Backend: config.ObjectBackendS3, S3: config.S3Bucket{
		Endpoint: "https://s3.example.com/", Region: "us-east-1", Bucket: "files", Prefix: "acme/",
		AccessKeyID: "one", SecretAccessKey: "x"}}
	b := a
	b.S3.AccessKeyID, b.S3.Endpoint = "another", "https://s3.example.com"
	if a.Identity() != b.Identity() {
		t.Errorf("one bucket reached with two keys is two identities: %q, %q", a.Identity(), b.Identity())
	}
	c := a
	c.S3.Prefix = "other/"
	d := a
	d.S3.Bucket = "files2"
	for _, other := range []config.StoreObjects{c, d, nats} {
		if other.Identity() == a.Identity() {
			t.Errorf("%q is the same identity as %q", other.Identity(), a.Identity())
		}
	}
}

// EVERY NODE IS TOLD OF A STORE ALL THAT OPENING IT TAKES: the names that its credentials are kept under too, and never a credential itself.
// How large the broker's bucket may get is no part of that. What wouldn't fit the fleet's record is refused, those names counted.
//
// Mutations: leave the names out; take a credential itself; tell of the size, or of the default as nothing; bound it without the names.
func TestWhatEveryNodeIsToldOfAStore(t *testing.T) {
	t.Parallel()
	bucket := config.S3Bucket{Endpoint: "https://s3.example.com", Region: "us-east-1", Bucket: "files", Prefix: "acme/", PathStyle: true,
		AccessKeyID: "${KEY_ID}", SecretAccessKey: "${KEY}"}
	plain, long := bucket, bucket
	plain.SecretAccessKey, long.SecretAccessKey = "example-secret", "${"+strings.Repeat("K", config.MaxRecordedStoreBytes)+"}"
	for name, tc := range map[string]struct {
		of, want config.StoreObjects
		refused  error
	}{
		"a bucket": {config.StoreObjects{Backend: config.ObjectBackendS3, S3: bucket, NatsMaxBytes: 2 << 30},
			config.StoreObjects{Backend: config.ObjectBackendS3, S3: bucket}, nil},
		"the broker's own":                       {config.StoreObjects{NatsMaxBytes: 2 << 30}, config.StoreObjects{Backend: config.ObjectBackendNATS}, nil},
		"a bucket by a credential itself":        {config.StoreObjects{Backend: config.ObjectBackendS3, S3: plain}, config.StoreObjects{}, config.ErrShape},
		"a bucket by a name longer than a store": {config.StoreObjects{Backend: config.ObjectBackendS3, S3: long}, config.StoreObjects{}, config.ErrOutOfRange},
	} {
		told, err := tc.of.Told()
		if !errors.Is(err, tc.refused) {
			t.Errorf("of %s every node is told %s (%v), want %v", name, told, err, tc.refused)
		}
		if tc.refused != nil || err != nil {
			continue
		}
		if got, err := config.RecordedStoreObjects(told); err != nil || got != tc.want {
			t.Errorf("of %s every node is told %s, which reads (%+v, %v); want %+v", name, told, got, err, tc.want)
		}
	}
}

// THE FLEET'S RECORD SAYS WHICH STORE IT IS AND NOTHING ELSE: no credential, nor the room the store takes on the
// broker. Read back, it names the same store.
//
// Mutations: record the keys; record the reservation; record the default as nothing.
func TestTheRecordSaysWhichStoreItIsAndNothingElse(t *testing.T) {
	t.Parallel()
	bucket := config.S3Bucket{Endpoint: "https://s3.example.com", Region: "us-east-1", Bucket: "files",
		Prefix: "acme/", PathStyle: true}
	keyed := bucket
	keyed.AccessKeyID, keyed.SecretAccessKey = "${KEY_ID}", "${KEY}"
	for name, tc := range map[string]struct{ of, want config.StoreObjects }{
		"a bucket": {config.StoreObjects{Backend: config.ObjectBackendS3, S3: keyed},
			config.StoreObjects{Backend: config.ObjectBackendS3, S3: bucket}},
		"the broker's own": {config.StoreObjects{NatsMaxBytes: 2 << 30},
			config.StoreObjects{Backend: config.ObjectBackendNATS}},
	} {
		recorded, err := tc.of.Recorded()
		if err != nil {
			t.Fatal(err)
		}
		if got, err := config.RecordedStoreObjects(recorded); err != nil || got != tc.want {
			t.Errorf("%s is recorded as %s, which reads (%+v, %v); want %+v", name, recorded, got, err, tc.want)
		}
	}
}

// STREAM REPLICAS ARE BOUNDED BY WHAT THE BROKER CAN KEEP: JetStream's ceiling
// of five everywhere, and on an embedded cluster the members it names — past
// either, every stream and bucket the node provisions is refused at boot.
func TestStreamReplicasAreBoundedByWhatTheBrokerCanKeep(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		replicas int
		peers    []string
		refuse   string
	}{
		"three on three members": {3, []string{"nats://b:6222", "nats://c:6222"}, ""},
		"five on five members": {5, []string{"nats://b:6222", "nats://c:6222",
			"nats://d:6222", "nats://e:6222"}, ""},
		"three on a two-peer list": {3, []string{"nats://b:6222", "nats://c:6222"}, ""},
		"four on three members":    {4, []string{"nats://b:6222", "nats://c:6222"}, "names 3"},
		"six on six members": {6, []string{"nats://b:6222", "nats://c:6222",
			"nats://d:6222", "nats://e:6222", "nats://f:6222"}, "1..5"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			b := fleetBootstrap(t)
			b.Stream.Replicas = tc.replicas
			b.Stream.Cluster.Peers = tc.peers
			err := b.Validate()
			if tc.refuse == "" {
				if err != nil {
					t.Fatalf("refused: %v", err)
				}
				return
			}
			if err == nil {
				t.Fatalf("%d replicas on %d members accepted", tc.replicas, len(tc.peers)+1)
			}
			if !strings.Contains(err.Error(), "stream.replicas") ||
				!strings.Contains(err.Error(), tc.refuse) {
				t.Errorf("refusal %q, want it to name stream.replicas and say %q", err, tc.refuse)
			}
		})
	}
}

// ONE STORE LIES INSIDE ANOTHER where its prefix begins where the other's files are in the same bucket, however that bucket's server is written, and then
// neither can be copied into the other. A prefix beside those files is as good as any.
//
// Mutations: look at one of the two alone; take a prefix that begins as the other does for one inside; compare the buckets by their servers alone, or by how
// their endpoints are written.
func TestOneStoreLiesInsideAnother(t *testing.T) {
	t.Parallel()
	of := func(endpoint, bucket, prefix string) config.StoreObjects {
		return config.StoreObjects{Backend: config.ObjectBackendS3, S3: config.S3Bucket{Endpoint: endpoint, Region: "us-east-1", Bucket: bucket, Prefix: prefix}}
	}
	const server = "https://s3.example.com"
	is := of(server, "files", "acme/")
	for name, tc := range map[string]struct {
		other config.StoreObjects
		want  bool
	}{
		"among its files":                {of(server, "files", "acme/files/"), true},
		"deeper among them":              {of(server, "files", "acme/files/2027/acme/"), true},
		"by another spelling of it":      {of("https://S3.Example.com:443/", "files", "acme/files/"), true},
		"beside them":                    {of(server, "files", "acme/new/"), false},
		"by a name that begins the same": {of(server, "files", "acme/files"), false},
		"the bucket's top":               {of(server, "files", ""), false},
		"itself":                         {is, false},
		"another bucket":                 {of(server, "others", "acme/files/"), false},
		"another server's":               {of("https://s3.example.net", "files", "acme/files/"), false},
		"the broker's":                   {config.StoreObjects{}, false},
	} {
		if one, turned := is.Nested(tc.other), tc.other.Nested(is); one != tc.want || turned != tc.want {
			t.Errorf("%s: nested %v, and asked the other way round %v, want %v", name, one, turned, tc.want)
		}
	}
}
