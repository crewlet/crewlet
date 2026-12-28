package config

import (
	"errors"
	"strings"
	"testing"
)

// statelessDoc is a node without `data`, on the embedded stream, as the
// satellite guide writes it.
const statelessDoc = "node:\n  roles: [seats]\nstore:\n  scratch: true\n" +
	"stream:\n  leaf:\n    urls: [\"nats-leaf://data-a.example.com:7422\"]\n" +
	"coordination:\n  type: embedded-kv\n"

// A NODE THAT HOLDS NOTHING, AND A MEMBER THAT LETS SUCH NODES IN, BOTH LOAD —
// the two sides of the leaf link as the guide writes them.
func TestBothSidesOfTheLeafLinkLoad(t *testing.T) {
	t.Parallel()
	for name, doc := range map[string]string{
		"stateless on the embedded stream": statelessDoc,
		"stateless on an external cluster": "node:\n  roles: [seats]\nstore:\n  scratch: true\n" +
			"stream:\n  type: nats\n  url: nats://nats.example.com:4222\n  credentials: /etc/crewlet/engine.creds\n" +
			"coordination:\n  type: embedded-kv\n",
		"a member with a leaf listener": "stream:\n  store_dir: /var/lib/crewlet/stream\n" +
			"  leaf:\n    port: 7422\ncoordination:\n  type: embedded-kv\n",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if _, err := ParseRunnableBootstrap([]byte(doc), EnvOnly()); err != nil {
				t.Fatalf("refused: %v", err)
			}
		})
	}
}

// EVERY WAY A NODE'S ROLES CONTRADICT ITS STORE OR ITS BROKER IS REFUSED,
// naming the field to change. Each of them is otherwise a node that boots and
// then either loses the company's history at its next restart or reads an
// estate it does not have.
func TestRolesThatContradictTheNodeAreRefused(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name, doc, path string
		kind            error
	}{
		{"a data node with a scratch store",
			"store:\n  scratch: true\n", "store.scratch", ErrConflict},
		{"a data node that joins as a leaf",
			"stream:\n  leaf:\n    urls: [\"nats-leaf://a.example.com:7422\"]\n" +
				"coordination:\n  type: embedded-kv\n",
			"stream.leaf.urls", ErrConflict},
		{"a stateless node without a scratch store",
			"node:\n  roles: [seats]\nstream:\n  leaf:\n    urls: [\"nats-leaf://a.example.com:7422\"]\n" +
				"coordination:\n  type: embedded-kv\n",
			"store.scratch", ErrMissing},
		{"a stateless node with no way into the fleet",
			"node:\n  roles: [seats]\nstore:\n  scratch: true\n",
			"stream.leaf.urls", ErrMissing},
		{"a stateless node running ingress",
			"node:\n  roles: [ingress, seats]\nstore:\n  scratch: true\n" +
				"stream:\n  leaf:\n    urls: [\"nats-leaf://a.example.com:7422\"]\n" +
				"coordination:\n  type: embedded-kv\n",
			"node.roles", ErrConflict},
		{"a stateless node running workers",
			"node:\n  roles: [workers]\nstore:\n  scratch: true\n" +
				"stream:\n  leaf:\n    urls: [\"nats-leaf://a.example.com:7422\"]\n" +
				"coordination:\n  type: embedded-kv\n",
			"node.roles", ErrConflict},
		{"a stateless node taking email",
			"node:\n  roles: [mail, seats]\nstore:\n  scratch: true\n" +
				"stream:\n  leaf:\n    urls: [\"nats-leaf://a.example.com:7422\"]\n" +
				"coordination:\n  type: embedded-kv\n",
			"node.roles", ErrConflict},
		{"a stateless node keeping a replicated estate",
			"node:\n  roles: [seats]\nstore:\n  scratch: true\n  replicated_path: /var/r.db\n" +
				"stream:\n  leaf:\n    urls: [\"nats-leaf://a.example.com:7422\"]\n" +
				"coordination:\n  type: embedded-kv\n",
			"store", ErrConflict},
		{"a stateless node opening a leaf listener",
			"node:\n  roles: [seats]\nstore:\n  scratch: true\n" +
				"stream:\n  leaf:\n    urls: [\"nats-leaf://a.example.com:7422\"]\n    port: 7422\n" +
				"coordination:\n  type: embedded-kv\n",
			"stream.leaf.port", ErrConflict},
		{"a leaf that is also a cluster member",
			"node:\n  roles: [seats]\nstore:\n  scratch: true\n" +
				"stream:\n  cluster:\n    name: c\n  leaf:\n    urls: [\"nats-leaf://a.example.com:7422\"]\n" +
				"coordination:\n  type: embedded-kv\n",
			"stream.cluster", ErrConflict},
		{"a leaf with a stream store",
			"node:\n  roles: [seats]\nstore:\n  scratch: true\n" +
				"stream:\n  store_dir: /var/js\n  leaf:\n    urls: [\"nats-leaf://a.example.com:7422\"]\n" +
				"coordination:\n  type: embedded-kv\n",
			"stream.store_dir", ErrConflict},
		{"a leaf url that is not a leaf listener",
			"node:\n  roles: [seats]\nstore:\n  scratch: true\n" +
				"stream:\n  leaf:\n    urls: [\"http://a.example.com\"]\n" +
				"coordination:\n  type: embedded-kv\n",
			"stream.leaf.urls[0]", ErrUnknownValue},
		{"a leaf block on an external cluster",
			"node:\n  roles: [seats]\nstore:\n  scratch: true\n" +
				"stream:\n  type: nats\n  url: nats://x:4222\n  credentials: /etc/crewlet/engine.creds\n  leaf:\n    urls: [\"nats-leaf://a.example.com:7422\"]\n" +
				"coordination:\n  type: embedded-kv\n",
			"stream.leaf", ErrConflict},
		{"a leaf listener's host with no port",
			"stream:\n  leaf:\n    host: 10.0.0.4\ncoordination:\n  type: embedded-kv\n",
			"stream.leaf.port", ErrMissing},
		// A MEMBER THAT LETS LEAVES IN IS IN A FLEET, peers or not: the
		// nodes that join it hold presence leases, and one kept in this
		// process is one they never see.
		{"a leaf listener on local coordination",
			"stream:\n  store_dir: /var/js\n  leaf:\n    port: 7422\n", "coordination.type", ErrConflict},
		// AND IT PERSISTS: the nodes that join it keep nothing, so it keeps
		// everything they do.
		{"a leaf listener on an in-memory stream",
			"stream:\n  leaf:\n    port: 7422\ncoordination:\n  type: embedded-kv\n",
			"stream.store_dir", ErrMissing},
		{"a stateless node on local coordination",
			"node:\n  roles: [seats]\nstore:\n  scratch: true\n" +
				"stream:\n  leaf:\n    urls: [\"nats-leaf://a.example.com:7422\"]\n",
			"coordination.type", ErrConflict},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := rejectsBootstrap(t, tc.doc, tc.path)
			if !errors.Is(err, tc.kind) {
				t.Fatalf("want %v, got %v", tc.kind, err)
			}
		})
	}
}

// A NODE WITHOUT DATA CARRIES THE OBJECTS BLOCK TOO: it uploads and downloads
// the company's files exactly as a data node does, through the same backend.
func TestAStatelessNodeNamesTheObjectBackend(t *testing.T) {
	t.Parallel()
	doc := "node:\n  roles: [seats]\nstore:\n  scratch: true\n" +
		"  objects:\n    backend: s3\n    s3:\n      bucket: files\n      region: us-east-1\n" +
		"stream:\n  leaf:\n    urls: [\"nats-leaf://a.example.com:7422\"]\n" +
		"coordination:\n  type: embedded-kv\n"
	b, err := ParseRunnableBootstrap([]byte(doc), EnvOnly())
	if err != nil {
		t.Fatalf("a stateless node naming the backend was refused: %v", err)
	}
	if b.Store.Objects.BackendOrDefault() != ObjectBackendS3 {
		t.Fatalf("backend %q", b.Store.Objects.BackendOrDefault())
	}
}

// GIT NEEDS INGRESS, whose listener its routes are served on: a Gitlet node
// without it would build a cache and a host no request reaches. The rule holds
// a data node too, an undeclared node has both (every role), and a node
// without data naming git and ingress is refused once — by the existing
// ingress-needs-data rule, never by a second sentence about git.
//
// Mutation: drop the gitlet rule, and the first case goes red.
func TestTheGitletRoleNeedsIngress(t *testing.T) {
	t.Parallel()
	err := rejectsBootstrap(t, "node:\n  roles: [data, gitlet]\n", "node.roles")
	if !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), `"gitlet" needs "ingress"`) {
		t.Fatalf("[data, gitlet] refused, but not as gitlet needing ingress: %v", err)
	}
	for name, doc := range map[string]string{
		"[data, gitlet, ingress]": "node:\n  roles: [data, gitlet, ingress]\n",
		"undeclared roles":        "",
	} {
		if _, err := ParseRunnableBootstrap([]byte(doc), EnvOnly()); err != nil {
			t.Errorf("%s refused: %v", name, err)
		}
	}
	leaf := "node:\n  roles: [gitlet, ingress]\nstore:\n  scratch: true\n" +
		"stream:\n  leaf:\n    urls: [\"nats-leaf://a.example.com:7422\"]\n" +
		"coordination:\n  type: embedded-kv\n"
	_, err = ParseRunnableBootstrap([]byte(leaf), EnvOnly())
	problems := Problems(err)
	if len(problems) != 1 || !strings.Contains(problems[0].Message, `"ingress" needs "data"`) {
		t.Fatalf("[gitlet, ingress] on a leaf: problems %+v, want the one ingress-needs-data refusal", problems)
	}
}
