package config

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/mergepatch"
)

// nodeText is a node's file as somebody keeps one, with a credential in every place that can hold one.
const nodeText = `# The office's node. Ask Dana before you touch the ports.
node:
  id: 0123
  roles: [seats, workers, ingress, data]
  labels:
    zone: 1   # the rack
    tier: gold
  max_concurrent: 0x10

store:
  path: /srv/crewlet@prod/crewlet.db

stream:
  store_dir: /srv/crewlet@prod/stream

api:
  port: ${API_PORT}
  external_url: https://crewlet.example.com
  auth:
    admin: serve
    tokens:
      # Break glass.
      - id: ops
        token: 0f7c1a9b2d3e4f5061728394a5b6c7d8
        grants: [admin]
      - id: ci-pipeline
        token: ${CI_TOKEN}
        grants:
          - worklet

secrets:
  active_key_id: k1
  keys:
    - {id: k1, material: "${CREWLET_KEY}"}

logging:
  level: info
  stderr: yes
  file:
    path: /var/log/crewlet.log
`

func parsedNode(t *testing.T, text string) *NodeFile {
	t.Helper()
	file, err := ParseNodeFile([]byte(text))
	if err != nil {
		t.Fatalf("read the file: %v", err)
	}
	return file
}

func jsonObject(t *testing.T, text string) map[string]any {
	t.Helper()
	read := json.NewDecoder(strings.NewReader(text))
	read.UseNumber()
	var out map[string]any
	if err := read.Decode(&out); err != nil {
		t.Fatalf("decode %s: %v", text, err)
	}
	return out
}

// sameJSON fails t where got is not what want, a JSON object, says.
func sameJSON(t *testing.T, got any, want string) {
	t.Helper()
	is, err := mergepatch.Canonical(got)
	if err != nil {
		t.Fatal(err)
	}
	should, err := mergepatch.Canonical(jsonObject(t, want))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(is, should) {
		said, _ := json.MarshalIndent(got, "", "  ")
		t.Errorf("got %s\nwant %s", said, want)
	}
}

// A NODE'S FILE IS SHOWN AS IT IS WRITTEN, each value as its field takes it: a text that looks like a number
// is the text, a ${VAR} is its name, and a credential in the file is never there.
//
// Mutations: read a text as YAML types it; resolve a reference; show a token; leave out what isn't a string.
func TestANodesFileIsShownAsWritten(t *testing.T) {
	t.Parallel()
	sameJSON(t, parsedNode(t, nodeText).Shown(), `{
		"node": {"id": "0123", "roles": ["seats", "workers", "ingress", "data"],
			"labels": {"zone": "1", "tier": "gold"}, "max_concurrent": 16},
		"store": {"path": "/srv/crewlet@prod/crewlet.db"}, "stream": {"store_dir": "/srv/crewlet@prod/stream"},
		"api": {"port": "${API_PORT}", "external_url": "https://crewlet.example.com", "auth": {
			"admin": "serve",
			"tokens": [
				{"id": "ops", "token": "__redacted__", "grants": ["admin"]},
				{"id": "ci-pipeline", "token": "${CI_TOKEN}", "grants": ["worklet"]}]}},
		"secrets": {"active_key_id": "k1", "keys": [{"id": "k1", "material": "${CREWLET_KEY}"}]},
		"logging": {"level": "info", "stderr": true, "file": {"path": "/var/log/crewlet.log"}}}`)
	if shown := parsedNode(t, "# Nothing yet.\n").Shown(); len(shown) != 0 {
		t.Errorf("a file that gives nothing shows %v", shown)
	}
}

// WHAT REPEATS OR MERGES IN is shown where it stands for something, a name given beside a merge winning over
// it; a null gives nothing; and A FILE NO NODE CAN START WITH IS SHOWN TOO, what this build doesn't know masked,
// since that may be a credential under a name somebody mistyped.
func TestANodesFileIsShownWhateverItHolds(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct{ text, want string }{
		"repeated": {"logging:\n  level: &l debug\n  file: {level: *l, path: /var/log/crewlet.log}\n",
			`{"logging": {"level": "debug", "file": {"level": "debug", "path": "/var/log/crewlet.log"}}}`},
		"merged": {"api:\n  public: &p {host: 10.0.0.1, port: 8443}\n  artifacts:\n    <<: *p\n    port: 8444\n",
			`{"api": {"public": {"host": "10.0.0.1", "port": 8443}, "artifacts": {"host": "10.0.0.1", "port": 8444}}}`},
		"null": {"api:\n  host:\n  port: ~\nstore:\n", `{"api": {}}`},
		"a wrong kind": {"api: 8000\nnode: {max_concurrent: many, labels: [a]}\n",
			`{"api": "8000", "node": {"max_concurrent": "many", "labels": ["__redacted__"]}}`},
		"unknown": {"api: {prot: 80}\ntokn: hunter2\nextra:\n  - {pass: hunter2, by: \"${SOME_VAR}\"}\nempty:\n",
			`{"api": {"prot": "__redacted__"}, "tokn": "__redacted__",
				"extra": [{"pass": "__redacted__", "by": "${SOME_VAR}"}], "empty": null}`},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			sameJSON(t, parsedNode(t, tc.text).Shown(), tc.want)
		})
	}
}

// WHOSE FILE IT IS CAN BE READ WHERE NOTHING ELSE CAN: the node is the one that starts with it, in a file that says no
// more than that right as well.
//
// Mutations: go by the file alone, or by the variable alone; read the whole of it first.
func TestTheNodeOfAFileIsTheOneThatStartsWithIt(t *testing.T) {
	t.Parallel()
	named := strings.Replace(nodeText, "  id: 0123\n", "  id: ${OWN_NAME}\n", 1)
	unnamed := strings.Replace(nodeText, "  id: 0123\n", "", 1)
	env := nodeEnv(t).Ahead(MapSource{NodeIDEnvVar: "node-7", "OWN_NAME": "node-8"})
	for _, tc := range []struct {
		text string
		env  *Resolver
		want string
	}{{nodeText, env, "0123"}, {named, env, "node-8"}, {unnamed, env, "node-7"}, {unnamed, nodeEnv(t), DefaultNodeID}} {
		id, err := parsedNode(t, tc.text).NodeID(tc.env)
		b, wrong := ParseBootstrap([]byte(tc.text), tc.env)
		if err != nil || wrong != nil || id != tc.want {
			t.Errorf("the file is %q's (%v, %v), want %q's", id, err, wrong, tc.want)
			continue
		}
		if starts, err := ResolveNodeID(b, tc.env); err != nil || starts != id {
			t.Errorf("%q starts with the file of %q (%v)", starts, id, err)
		}
	}
	wrong := strings.Replace(nodeText, "max_concurrent: 0x10", "max_concurrent: -1", 1)
	if id, err := parsedNode(t, wrong).NodeID(env); err != nil || id != "0123" {
		t.Errorf("a file that nothing starts with is %q's (%v)", id, err)
	}
	if id, err := parsedNode(t, strings.Replace(nodeText, "0123", "no name", 1)).NodeID(env); err == nil {
		t.Errorf("a file whose node has no name is %q's", id)
	}
}

// A TEXT THAT IS NO DOCUMENT IS REFUSED, and one that would unfold without end is refused at once.
func TestATextThatIsNoFileIsRefused(t *testing.T) {
	t.Parallel()
	bomb := "a0: &a0 [x, x, x, x, x, x, x, x, x, x]\n"
	for i := range 9 {
		at, before := string(rune('1'+i)), string(rune('0'+i))
		bomb += "a" + at + ": &a" + at + " [" + strings.TrimSuffix(strings.Repeat("*a"+before+", ", 10), ", ") + "]\n"
	}
	for name, text := range map[string]string{
		"no YAML": "api: [", "a list": "- api\n", "a name given twice": "api: {port: 1}\napi: {port: 2}\n",
		"in itself": "api: &a\n  auth: *a\n", "a bomb": bomb,
	} {
		if file, err := ParseNodeFile([]byte(text)); err == nil {
			t.Errorf("%s was read as %v", name, file.Shown())
		} else if len(Problems(err)) == 0 {
			t.Errorf("%s was refused without a problem to show: %v", name, err)
		}
	}
}
