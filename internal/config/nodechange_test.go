package config

import (
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/secrets"
)

// repeatingText is [nodeText] with a value in it that another place repeats.
var repeatingText = strings.NewReplacer("level: info", "level: &l info", "    path: /var", "    level: *l\n    path: /var").Replace(nodeText)

// withStream is [nodeText] with block as what its stream block holds.
func withStream(block string) string {
	return strings.Replace(nodeText, "  store_dir: /srv/crewlet@prod/stream\n", block, 1)
}

// nodeEnv answers for what [nodeText] refers to, and for two variables more.
func nodeEnv(t *testing.T) *Resolver {
	t.Helper()
	key, err := secrets.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	return NewResolver(MapSource{"API_PORT": "8443", "CI_TOKEN": strings.Repeat("c1", 16), "CREWLET_KEY": secrets.EncodeKey(key),
		"OTHER": "warn", "OTHER_TOKEN": strings.Repeat("0t", 16)})
}

// changeOf is what patch makes of text, a change that is taken.
func changeOf(t *testing.T, text, patch string) *NodeChange {
	t.Helper()
	change, err := parsedNode(t, text).Change(jsonObject(t, patch), nodeEnv(t))
	if err != nil {
		t.Fatalf("%s: %v", patch, err)
	}
	return change
}

// linesChanged is each line text has and is has not, and the other way round, marked as a diff marks them.
func linesChanged(was, is string) []string {
	before, after := strings.Split(was, "\n"), strings.Split(is, "\n")
	var out []string
	for _, line := range before {
		if !slices.Contains(after, line) {
			out = append(out, "-"+line)
		}
	}
	for _, line := range after {
		if !slices.Contains(before, line) {
			out = append(out, "+"+line)
		}
	}
	return out
}

func movesSaid(moves []SettingMove) []string {
	out := []string{}
	for _, move := range moves {
		out = append(out, move.Path+" "+string(move.Class))
	}
	return out
}

// ONE SETTING CHANGES ON ITS OWN LINE, everything else in the file as it was, and the change says what moves, from
// what to what, and what the node would run on.
func TestAChangeIsOfTheSettingsItNames(t *testing.T) {
	t.Parallel()
	change := changeOf(t, nodeText, `{"node": {"max_concurrent": 4, "labels": {"tier": null}}, "logging": {"level": "debug"}}`)
	if got, want := linesChanged(nodeText, string(change.Text)), []string{"-    tier: gold", "-  max_concurrent: 0x10",
		"-  level: info", "+  max_concurrent: 4", "+  level: debug"}; !slices.Equal(got, want) {
		t.Errorf("the change of the text is %q, want %q", got, want)
	}
	if want := []SettingMove{
		{Path: "logging.level", SettingRule: SettingRule{Class: SettingOpen}, Before: "info", After: "debug"},
		{Path: "node.labels", SettingRule: SettingRule{Class: SettingOpen},
			Before: map[string]any{"zone": "1", "tier": "gold"}, After: map[string]any{"zone": "1"}},
		{Path: "node.max_concurrent", SettingRule: SettingRule{Class: SettingOpen}, Before: int64(16), After: int64(4)},
	}; !reflect.DeepEqual(change.Moves, want) {
		t.Errorf("the change moves %+v, want %+v", change.Moves, want)
	}
	if is := change.Is; change.ByHand != "" || is.Node.MaxConcurrent != 4 || is.Logging.Level != "debug" ||
		is.API.Port != 8443 || is.Node.ID != "0123" {
		t.Errorf("the node would run on %+v (%q), want the file with the change in it", is.Node, change.ByHand)
	}
}

// WHAT WAS SHOWN, SENT BACK WHOLE, CHANGES NOTHING: a person edits the answer they read, and every credential
// masked in it, every text shown shorter than it is, stays what the file holds.
func TestWhatWasShownSentBackChangesNothing(t *testing.T) {
	t.Parallel()
	for name, text := range map[string]string{
		"kept":     nodeText,
		"repeated": repeatingText,
		"brokers":  withStream("  type: nats\n  url: nats://crewlet:br0ker-passw0rd@b1.example.com:4222\n  replicas: 1\n"),
	} {
		file := parsedNode(t, text)
		change, err := file.Change(file.Shown(), nodeEnv(t))
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if string(change.Text) != text || len(change.Moves) > 0 || change.ByHand != "" {
			t.Errorf("%s: sent back as it was shown it moves %+v (%q)\n%s", name, change.Moves, change.ByHand, change.Text)
		}
	}
}

// AN ENTRY OF A LIST KEEPS ITS CREDENTIAL BY ITS ID, wherever in the list it comes to stand and whatever else of it
// changes; one that is new brings its own, by a ${VAR}.
//
// Mutations: match by position; restore a mask by the first entry; take the mask for a value.
func TestAMaskedCredentialStaysItsEntrys(t *testing.T) {
	t.Parallel()
	change := changeOf(t, nodeText, `{"api": {"auth": {"tokens": [
		{"id": "founder", "token": "${OTHER_TOKEN}", "grants": ["admin"]},
		{"id": "ci-pipeline", "token": "${CI_TOKEN}", "grants": ["worklet", "gitlet"]},
		{"id": "ops", "token": "__redacted__", "grants": ["admin"]}]}}}`)
	held := map[string]string{}
	for _, token := range change.Is.API.Auth.Tokens {
		held[token.ID] = token.Token
	}
	if want := map[string]string{"ops": "0f7c1a9b2d3e4f5061728394a5b6c7d8", "ci-pipeline": strings.Repeat("c1", 16),
		"founder": strings.Repeat("0t", 16)}; !reflect.DeepEqual(held, want) {
		t.Errorf("the tokens come to be %q, want %q", held, want)
	}
	if got := movesSaid(change.Moves); !slices.Equal(got, []string{"api.auth.tokens person"}) {
		t.Errorf("the change moves %q, want the tokens as one setting, a person's", got)
	}
	for _, said := range []any{change.Moves[0].Before, change.Moves[0].After} {
		tokens, _ := said.([]any)
		for _, token := range tokens {
			if fields, _ := token.(map[string]any); fields["id"] == "ops" && fields["token"] != Redacted {
				t.Errorf("the move shows a token: %v", fields)
			}
		}
	}
}

// A CREDENTIAL COMES INTO THE FILE BY A ${VAR} ALONE, one that something on the node answers for; and a mask with
// nothing it stands for is refused, never written.
//
// Mutations: drop each check; look at the text alone, and not at a number; judge an address by its name.
func TestNoCredentialComesInAsItself(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct{ patch, path, says string }{
		"a token": {`{"api": {"auth": {"tokens": [{"id": "new", "token": "hunter2hunter2hunter2hunter2hunter2", "grants": ["admin"]}]}}}`,
			"api.auth.tokens[0].token", "never the credential itself"},
		"a number for one": {`{"api": {"auth": {"tokens": [{"id": "new", "token": 12345678901234567890, "grants": ["admin"]}]}}}`,
			"api.auth.tokens[0].token", "never the credential itself"},
		"half of one": {`{"api": {"auth": {"tokens": [{"id": "new", "token": "sk-live-${CI_TOKEN}", "grants": ["admin"]}]}}}`,
			"api.auth.tokens[0].token", "never the credential itself"},
		"in an address": {`{"api": {"external_url": "https://u:hunter2@crewlet.example.com"}}`,
			"api.external_url", "never the credential itself"},
		"in a path": {`{"backup": {"dir": "/srv/xoxb-` + strings.Repeat("a1", 12) + `/backups"}}`,
			"backup.dir", "never the credential itself"},
		"a mask of a new entry": {`{"api": {"auth": {"tokens": [{"id": "operations", "token": "__redacted__", "grants": ["admin"]}]}}}`,
			"api.auth.tokens[0].token", "nothing says for which"},
		"nobody's variable": {`{"logging": {"level": "${NOBODYS}"}}`, "logging.level", "nothing on this node answers for ${NOBODYS}"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			change, err := parsedNode(t, nodeText).Change(jsonObject(t, tc.patch), nodeEnv(t))
			got := Problems(err)
			if err == nil || len(got) != 1 || got[0].Path != tc.path || !strings.Contains(got[0].Message, tc.says) {
				t.Fatalf("%s came to %+v, %v, want it refused at %s: %s", tc.patch, change, err, tc.path, tc.says)
			}
			if strings.Contains(err.Error(), "hunter2") || strings.Contains(err.Error(), "1234567890") {
				t.Errorf("the refusal says the credential: %v", err)
			}
		})
	}
	// A name to sign in with beside a ${VAR} for its password holds none, and a ${VAR} that stands
	// there already isn't asked for again.
	if writesCredential("platform_mail.url", "https://hook:${HOOK_PASSWORD}@mail.example.com") ||
		writesCredential("retention.backup_owner", "jane@example.com") || !writesCredential("stream.url", "t0ken@b1.example.com") {
		t.Error("an address is judged by its name, a bare name beside an e-mail's @, or a broker's token isn't one")
	}
	unanswered := strings.Replace(nodeText, "tier: gold", "tier: ${NOBODYS}", 1)
	change := changeOf(t, unanswered, `{"node": {"labels": {"tier": "${NOBODYS}-1"}}}`)
	if got := movesSaid(change.Moves); !slices.Equal(got, []string{"node.labels open"}) {
		t.Errorf("a ${VAR} that stands there already makes the change %q, want an open one", got)
	}
}

// A ${VAR} THAT COMES INTO A SETTING MAKES THE CHANGE A PERSON'S: it puts a value of the node's environment where
// the setting is shown and used, and the environment holds the node's credentials.
func TestAChangeThatBringsAVariableIsAPersons(t *testing.T) {
	t.Parallel()
	change := changeOf(t, nodeText, `{"logging": {"level": "${OTHER}"}, "node": {"max_concurrent": 2}}`)
	if got := movesSaid(change.Moves); !slices.Equal(got, []string{"logging.level person", "node.max_concurrent open"}) {
		t.Errorf("the change moves %q, want the setting that names a variable a person's, and that one alone", got)
	}
	if change.Is.Logging.Level != "warn" {
		t.Errorf("the node would log at %q, want what the variable holds", change.Is.Logging.Level)
	}
}

// A SETTING WITH A PROCEDURE OF ITS OWN IS REFUSED WITH WHERE THE PROCEDURE IS, each one there is and before anything
// else that is wrong; and so is giving a node the data role or taking it, where any other role is only a restart.
//
// Mutations: refuse the first alone; judge the values first; judge the roles by their list; keep the lease's rule on a
// node whose broker is its own, or open it on one whose broker isn't.
func TestAProcedureIsPointedTo(t *testing.T) {
	t.Parallel()
	fleet := withStream("  store_dir: /srv/crewlet/stream\n  cluster:\n    name: crewlet\n    port: 6222\n" +
		"    peers: [nats://b.example.com:6222, nats://c.example.com:6222]\n")
	for name, tc := range map[string]struct {
		text, patch string
		want        []string
	}{
		"more than one": {nodeText, `{"store": {"path": ""}, "stream": {"store_dir": "/new"}, "api": {"port": -1}}`,
			[]string{"store.path", "stream.store_dir"}},
		"before a credential": {nodeText, `{"secrets": {"keys": [{"id": "k2", "material": "hunter2"}]}}`, []string{"secrets.keys"}},
		"data taken away":     {nodeText, `{"node": {"roles": ["seats"]}}`, []string{"node.roles"}},
		"data given":          {strings.Replace(nodeText, "ingress, data]", "ingress]", 1), `{"node": {"roles": null}}`, []string{"node.roles"}},
		"a fleet's lease":     {fleet, `{"coordination": {"lease_ttl_seconds": 60}}`, []string{"coordination.lease_ttl_seconds"}},
		"a leaf's lease": {withStream("  leaf:\n    urls: [nats-leaf://a.example.com:7422]\n"),
			`{"coordination": {"lease_ttl_seconds": 60}}`, []string{"coordination.lease_ttl_seconds"}},
		"a lease on a broker of others": {withStream("  type: nats\n  url: nats://b1.example.com:4222\n"),
			`{"coordination": {"lease_ttl_seconds": 60}}`, []string{"coordination.lease_ttl_seconds"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, err := parsedNode(t, tc.text).Change(jsonObject(t, tc.patch), nodeEnv(t))
			var procedure *ProcedureError
			if !errors.As(err, &procedure) {
				t.Fatalf("%s: %v, want it refused for its procedure", tc.patch, err)
			}
			var got []string
			for _, move := range procedure.Moves {
				got = append(got, move.Path)
				if !strings.HasPrefix(move.How, "docs/") || !strings.Contains(err.Error(), move.How) {
					t.Errorf("%s is refused without where its steps are: %+v, %v", move.Path, move, err)
				}
			}
			if !slices.Equal(got, tc.want) {
				t.Errorf("%s is refused for %q, want %q", tc.patch, got, tc.want)
			}
		})
	}
	for patch, want := range map[string][]string{
		`{"node": {"roles": ["data", "seats"]}}`:       {"node.roles open"},
		`{"node": {"roles": null}}`:                    {"node.roles open"},
		`{"coordination": {"lease_ttl_seconds": 60}}`:  {"coordination.lease_ttl_seconds open"},
		`{"api": {"host": "10.0.0.1", "port": 8000}}`:  {"api.host person", "api.port open"},
		`{"dictation": {"recognizer_dir": "/srv/x"}}`:  {"dictation.recognizer_dir person"},
		`{"node": {"labels": null}, "backup": {}}`:     {"node.labels open"},
		`{"store": {"snapshot_dir": null}, "api": {}}`: {},
	} {
		if got := movesSaid(changeOf(t, nodeText, patch).Moves); !slices.Equal(got, want) {
			t.Errorf("%s moves %q, want %q", patch, got, want)
		}
	}
}

// THE ENGINE CARRIES A PROCEDURE OUT BY THE SAME CHANGE that is refused to anybody else, and the file is held to every other rule of a
// change: it starts with what comes of it.
//
// Mutations: refuse a procedure's settings here too; take what the node couldn't start with; take a credential as itself.
func TestTheEngineChangesWhatAProcedureIsFor(t *testing.T) {
	t.Parallel()
	const moves = `{"store": {"path": "/srv/new/node.db"}, "stream": {"store_dir": "/srv/new/streams"}}`
	node := parsedNode(t, nodeText)
	if _, err := node.Change(jsonObject(t, moves), nodeEnv(t)); err == nil {
		t.Fatal("somebody's change of where the data is was taken")
	}
	change, err := node.Becomes(jsonObject(t, moves), nodeEnv(t))
	if err != nil {
		t.Fatal(err)
	}
	if got := change.Is; got.Store.Path != "/srv/new/node.db" || got.Stream.StoreDir != "/srv/new/streams" {
		t.Errorf("the file becomes one with its data at %q and %q", got.Store.Path, got.Stream.StoreDir)
	}
	for _, patch := range []string{`{"store": {"path": "/srv/new/node.db"}, "api": {"port": -1}}`, `{"secrets": {"keys": [{"id": "k2", "material": "hunter2"}]}}`} {
		if _, err := node.Becomes(jsonObject(t, patch), nodeEnv(t)); err == nil {
			t.Errorf("%s was taken", patch)
		}
	}
}

// A CHANGE THE NODE COULDN'T START ON IS REFUSED, said by the setting it is about and not by a line of a text nobody
// was shown.
func TestAChangeIsHeldToTheRulesOfTheFile(t *testing.T) {
	t.Parallel()
	_, err := parsedNode(t, nodeText).Change(jsonObject(t, `{"api": {"port": 70000}, "logging": {"level": "loud"}, "node": {"max_concurent": 3}}`), nodeEnv(t))
	var at []string
	for _, p := range Problems(err) {
		at = append(at, p.Path)
		if p.Line != 0 || strings.Contains(p.Message, "(line ") {
			t.Errorf("a problem names a line: %+v", p)
		}
	}
	if !slices.Equal(at, []string{"node.max_concurent"}) {
		t.Errorf("the problems are at %q (%v), want the name nobody knows", at, err)
	}
	_, err = parsedNode(t, nodeText).Change(jsonObject(t, `{"api": {"port": 70000}, "logging": {"level": "loud"}}`), nodeEnv(t))
	at = nil
	for _, p := range Problems(err) {
		at = append(at, p.Path)
	}
	slices.Sort(at)
	if !slices.Equal(at, []string{"api.port", "logging.level"}) {
		t.Errorf("the problems are at %q (%v), want each of the two", at, err)
	}
}

// A FILE ITS NODE CAN'T START WITH IS MENDED BY A CHANGE TOO: the change is judged by what the file comes to, not by what
// it was.
func TestABrokenFileIsMendedByAChange(t *testing.T) {
	t.Parallel()
	broken := strings.Replace(strings.Replace(nodeText, "max_concurrent: 0x10", "max_concurrent: many", 1),
		"logging:", "tokn:\nlogging:", 1)
	if _, err := parsedNode(t, broken).Change(nil, nodeEnv(t)); err == nil {
		t.Fatal("control: the file starts a node")
	}
	change := changeOf(t, broken, `{"tokn": null, "node": {"max_concurrent": 16}}`)
	if got, want := movesSaid(change.Moves), []string{"node.max_concurrent open", "tokn person"}; !slices.Equal(got, want) {
		t.Errorf("the change moves %q, want %q", got, want)
	}
	if want := strings.Replace(nodeText, "0x10", "16", 1); string(change.Text) != want {
		t.Errorf("the file comes to be\n%s\nwant\n%s", change.Text, want)
	}
	// A block that somebody gave one value is emptied, and is a block again.
	change = changeOf(t, nodeText+"dictation: off\n", `{"dictation": {}}`)
	if got := movesSaid(change.Moves); !slices.Equal(got, []string{"dictation person"}) || !strings.HasSuffix(string(change.Text), "dictation: {}\n") {
		t.Errorf("the change moves %q, and the file ends in %q, want the block emptied, a person's", got, change.Text[len(change.Text)-20:])
	}
}

// WHERE THE TEXT CAN'T BE CHANGED FOR SURE THE CHANGE IS STILL JUDGED, and left to a person with why and with what to
// write: the settings it gives, and those it takes out.
func TestAChangeAPersonHasToMake(t *testing.T) {
	t.Parallel()
	const patch = `{"node": {"max_concurrent": 4, "labels": null}, "logging": {"level": "debug"}}`
	change := changeOf(t, repeatingText, patch)
	if change.Text != nil || !strings.Contains(change.ByHand, "&l") {
		t.Errorf("a file that names a part others repeat is changed to %q (%q)", change.Text, change.ByHand)
	}
	if got, want := movesSaid(change.Moves), []string{"logging.level open", "node.labels open", "node.max_concurrent open"}; !slices.Equal(got, want) {
		t.Errorf("the change moves %q, want %q", got, want)
	}
	if change.Is.Node.MaxConcurrent != 4 || change.Is.Logging.Level != "debug" || change.Is.Logging.File.Level != "info" {
		t.Errorf("the node would run on %+v, %+v, want the file with the change in it", change.Is.Node, change.Is.Logging)
	}
	if _, err := parsedNode(t, repeatingText).Change(jsonObject(t, `{"api": {"port": -1}}`), nodeEnv(t)); len(Problems(err)) != 1 {
		t.Errorf("a wrong change of it came to %v, want it refused", err)
	}
	hand, err := NewHandChange(jsonObject(t, patch))
	if err != nil {
		t.Fatal(err)
	}
	if want := (&HandChange{Give: "logging:\n  level: debug\nnode:\n  max_concurrent: 4\n", Remove: []string{"node.labels"}}); !reflect.DeepEqual(hand, want) {
		t.Errorf("a person is told to write %+v, want %+v", hand, want)
	}
}
