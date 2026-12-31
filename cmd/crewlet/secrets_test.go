package main

import (
	"bytes"
	"encoding/base64"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	coordmem "github.com/crewlet/crewlet/internal/coord/memory"
	"github.com/crewlet/crewlet/internal/fleetsecrets"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/queue/jetstream/brokertest"
	"github.com/crewlet/crewlet/internal/secrets"
	"github.com/crewlet/crewlet/internal/sourcetree"
	"github.com/crewlet/crewlet/internal/store"
)

// bootstrapWithKeyring writes a Tier A config with a real keyring and a
// store path, and returns the config path.
func bootstrapWithKeyring(t *testing.T, keys ...string) string {
	t.Helper()
	dir := brokertest.TempDir(t)
	var b strings.Builder
	fmt.Fprintf(&b, "node:\n  id: cli-test\nstore:\n  path: %s\n%s",
		filepath.Join(dir, "index.db"), fixtureStream(dir))
	fmt.Fprintf(&b, "secrets:\n  active_key_id: %s\n  keys:\n", keys[0])
	for i, id := range keys {
		key := make([]byte, 32)
		key[0] = byte(i + 1)
		fmt.Fprintf(&b, "    - id: %s\n      material: %q\n",
			id, base64.StdEncoding.EncodeToString(key))
	}
	path := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(path, []byte(b.String()), 0o600); err != nil {
		t.Fatalf("write bootstrap: %v", err)
	}
	return path
}

// secretsCmd runs one `crewlet secrets` invocation.
func secretsCmd(t *testing.T, cfg string, args ...string) (string, string, error) {
	t.Helper()
	var out, errs bytes.Buffer
	full := append([]string{"secrets"}, args...)
	full = append(full, "-config", cfg)
	err := run(full, &out, &errs)
	return out.String(), errs.String(), err
}

// A SECRET ROUND TRIPS THROUGH THE CLI, which is the whole surface: set,
// list, get, unset.
func TestASecretRoundTripsThroughTheCLI(t *testing.T) {
	t.Parallel()
	cfg := bootstrapWithKeyring(t, "k1")

	if _, errs, err := secretsCmd(t, cfg, "set", "TOKEN", "-value", "sk-not-real"); err != nil {
		t.Fatalf("set: %v (%s)", err, errs)
	}
	out, errs, err := secretsCmd(t, cfg, "get", "TOKEN", "-reveal")
	if err != nil {
		t.Fatalf("get: %v (%s)", err, errs)
	}
	// NO TRAILING NEWLINE: this is piped into another command, where a
	// newline would be part of the token.
	if out != "sk-not-real" {
		t.Fatalf("get printed %q", out)
	}

	list, _, err := secretsCmd(t, cfg, "list")
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if !regexp.MustCompile(`(?m)^TOKEN +[0-9a-f]{12} `).MatchString(list) {
		t.Fatalf("list = %q, want TOKEN under a key of the fleet's own", list)
	}
	// A LISTING CARRIES NO VALUES. It is read to answer "is X set", and one
	// that printed plaintext would put a company's credentials in a
	// scrollback buffer.
	if strings.Contains(list, "sk-not-real") {
		t.Fatal("the listing printed a secret's value")
	}

	if out, _, err := secretsCmd(t, cfg, "unset", "TOKEN"); err != nil {
		t.Fatalf("unset: %v", err)
	} else if !strings.Contains(out, "removed") {
		t.Fatalf("unset said %q", out)
	}
	if _, _, err := secretsCmd(t, cfg, "get", "TOKEN", "-reveal"); err == nil {
		t.Fatal("a removed secret was still readable")
	}
}

// AN UNSET SAYS WHICH STORE IT REACHED, as a write does, and who stops
// resolving the value when.
//
// A removal is as invisible afterwards as a write: the engine resolves a
// `${VAR}` through the snapshot its last apply took, so an unset that said
// only "removed" left the reader to guess when the value stops being used. With the engine stopped the command reaches the
// fleet's store itself, names it, and gives the stopped engine's note; a name
// the store does not hold is reported against that store.
//
// Mutations, each red: the store line left out, and a running node's note
// given in place of the stopped engine's.
func TestAnUnsetSaysWhichStoreItReached(t *testing.T) {
	t.Parallel()
	cfg := bootstrapWithKeyring(t, "k1")
	if _, errs, err := secretsCmd(t, cfg, "set", "TOKEN", "-value", "sk-not-real"); err != nil {
		t.Fatalf("set: %v (%s)", err, errs)
	}
	out, errs, err := secretsCmd(t, cfg, "unset", "TOKEN")
	if err != nil {
		t.Fatalf("unset: %v (%s)", err, errs)
	}
	for _, want := range []string{"removed TOKEN\n",
		"written to the fleet's store, reached through ", "this node's engine is stopped",
		secretsStoppedRemovalNote} {
		if !strings.Contains(out, want) {
			t.Errorf("unset said %q, want it to carry %q", out, want)
		}
	}
	if strings.Contains(out, removalReloadNote(nil)) {
		t.Errorf("an unset with the engine stopped was told what a running node's "+
			"re-activation did: %q", out)
	}

	again, errs, err := secretsCmd(t, cfg, "unset", "TOKEN")
	if err != nil {
		t.Fatalf("second unset: %v (%s)", err, errs)
	}
	if !strings.Contains(again, "TOKEN was not set in the fleet's store, reached through ") {
		t.Errorf("an unset of a name the store does not hold said %q", again)
	}
}

// READ-BACK IS BREAK-GLASS. Neither node route that returns a value answers a
// request that did not ask for one on purpose, and this refuses without an
// explicit flag for the same reason: the common need is "is X set", which the
// listing answers without putting a credential into a terminal and a
// screen-share.
func TestGettingASecretNeedsTheRevealFlag(t *testing.T) {
	t.Parallel()
	cfg := bootstrapWithKeyring(t, "k1")
	if _, errs, err := secretsCmd(t, cfg, "set", "TOKEN", "-value", "sk-not-real"); err != nil {
		t.Fatalf("set: %v (%s)", err, errs)
	}
	out, _, err := secretsCmd(t, cfg, "get", "TOKEN")
	if err == nil {
		t.Fatalf("get printed %q without -reveal", out)
	}
	if strings.Contains(out, "sk-not-real") || strings.Contains(err.Error(), "sk-not-real") {
		t.Fatal("the refusal leaked the value it refused to print")
	}
	if !strings.Contains(err.Error(), "-reveal") {
		t.Errorf("the refusal %q does not say how to proceed", err)
	}
}

// AN EMPTY VALUE IS A VALUE — clearing a token without removing the row —
// so `-value ""` must be distinguishable from omitting the flag, which
// reads stdin.
func TestAnEmptyValueIsStoredRatherThanReadFromStdin(t *testing.T) {
	t.Parallel()
	cfg := bootstrapWithKeyring(t, "k1")
	if _, errs, err := secretsCmd(t, cfg, "set", "TOKEN", "-value", ""); err != nil {
		t.Fatalf("set: %v (%s)", err, errs)
	}
	out, _, err := secretsCmd(t, cfg, "get", "TOKEN", "-reveal")
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if out != "" {
		t.Fatalf("get printed %q, want the empty value that was set", out)
	}
}

// NO KEYRING IS AN ERROR THAT SAYS WHAT TO DO, not a store that silently
// stores plaintext.
func TestWithoutAKeyringTheCommandSaysHowToGetOne(t *testing.T) {
	t.Parallel()
	dir := brokertest.TempDir(t)
	path := filepath.Join(dir, "config.yaml")
	body := fmt.Sprintf("node:\n  id: cli-test\nstore:\n  path: %s\n",
		filepath.Join(dir, "index.db")) + fixtureStream(dir)
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatalf("write bootstrap: %v", err)
	}
	_, _, err := secretsCmd(t, path, "list")
	if err == nil {
		t.Fatal("a store with no keyring was opened")
	}
	if !strings.Contains(err.Error(), "keygen") {
		t.Errorf("error %q does not say how to get a keyring", err)
	}
}

// KEYGEN NEEDS NOTHING — no store, no keyring, not even a config. It is what
// an operator runs BEFORE any of this exists.
func TestKeygenEmitsAPasteableKey(t *testing.T) {
	t.Parallel()
	var out, errs bytes.Buffer
	if err := run([]string{"secrets", "keygen"}, &out, &errs); err != nil {
		t.Fatalf("keygen: %v (%s)", err, errs.String())
	}
	// THE KEY IS THE FIRST LINE, so `crewlet secrets keygen | head -1`
	// yields something pasteable; the snippet below it is guidance.
	first := strings.SplitN(out.String(), "\n", 2)[0]
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(first))
	if err != nil {
		t.Fatalf("keygen's first line %q is not base64: %v", first, err)
	}
	if len(raw) != 32 {
		t.Fatalf("keygen emitted %d bytes, want a 32-byte AES-256 key", len(raw))
	}

	// TWICE IS TWO KEYS. A generator that repeated itself would give every
	// deployment that ran it the same key.
	var again bytes.Buffer
	if err := run([]string{"secrets", "keygen"}, &again, &errs); err != nil {
		t.Fatalf("keygen: %v", err)
	}
	if strings.SplitN(again.String(), "\n", 2)[0] == first {
		t.Fatal("keygen emitted the same key twice")
	}
}

// A REKEY MOVES WHAT IS UNDER AN OLDER KEY OF THE FLEET'S AND NAMES IT. A dry run
// says the same beforehand and writes nothing, and a second pass finds nothing
// left, which is what makes the command safe to run again.
func TestARekeyNamesWhatItMoves(t *testing.T) {
	t.Parallel()
	fleet := coordmem.NewFleet()
	sealing := func(active string) fleetBackend {
		cipher, err := secrets.NewCipher(secrets.Keyring{ActiveID: active, Keys: map[string][]byte{
			"k1": bytes.Repeat([]byte{1}, 32), "k2": bytes.Repeat([]byte{2}, 32)}})
		if err != nil {
			t.Fatal(err)
		}
		return fleetBackend{fleetsecrets.New(fleet, cipher)}
	}
	for name, active := range map[string]string{"OLD": "k1", "NEW": "k2"} {
		if _, err := sealing(active).Set(t.Context(), name, "the-value", secrets.Author{Name: "sam", Kind: "operator"},
			secrets.SourceCLI, time.Now().UTC()); err != nil {
			t.Fatalf("set %s: %v", name, err)
		}
	}
	sv := &secretTarget{secretBackend: sealing("k2"), where: "the store"}
	for i, pass := range []struct {
		dryRun    bool
		says, not []string
	}{
		{true, []string{"OLD (sealed under k1)", "1 secrets", "would be re-sealed under k2"}, []string{"NEW", "the-value"}},
		{true, []string{"OLD (sealed under k1)"}, nil},
		{false, []string{"re-sealed 1 secrets under k2", "OLD"}, []string{"NEW", "the-value"}},
		{false, []string{"already sealed under k2"}, []string{"OLD"}},
		{true, []string{"already sealed under k2"}, []string{"OLD"}},
	} {
		var out strings.Builder
		if err := rekeySecrets(t.Context(), sv, pass.dryRun, &out); err != nil {
			t.Fatalf("pass %d: %v", i, err)
		}
		for _, want := range pass.says {
			if !strings.Contains(out.String(), want) {
				t.Errorf("pass %d said %q, want %q in it", i, out.String(), want)
			}
		}
		for _, never := range pass.not {
			if strings.Contains(out.String(), never) {
				t.Errorf("pass %d said %q, want no %q in it", i, out.String(), never)
			}
		}
	}
	if got, err := sv.Get(t.Context(), "OLD"); err != nil || got != "the-value" {
		t.Errorf("after the rekey OLD reads %q (%v), want its value", got, err)
	}
}

// A KEY OF THE FILE'S OPENS THE FLEET'S OWN AND SEALS NOTHING ELSE. So it is
// changed in three steps: another beside it, that one in use, the first taken
// out. A rekey has nothing to do in any of them, and what is stored opens
// throughout.
func TestAnotherKeyInTheFileMovesNoSecret(t *testing.T) {
	t.Parallel()
	first := bootstrapWithKeyring(t, "k1")
	if _, errs, err := secretsCmd(t, first, "set", "TOKEN", "-value", "v"); err != nil {
		t.Fatalf("set: %v (%s)", err, errs)
	}
	for _, step := range []struct {
		does   string
		active string
		others []string
	}{{"another beside it", "k1", []string{"k2"}}, {"that one in use", "k2", []string{"k1"}}, {"the first taken out", "k2", nil}} {
		cfg := rekeyedConfig(t, first, step.active, step.others...)
		if got, errs, err := secretsCmd(t, cfg, "get", "TOKEN", "-reveal"); err != nil || got != "v" {
			t.Fatalf("%s: get = %q, %v (%s)", step.does, got, err, errs)
		}
		if out, errs, err := secretsCmd(t, cfg, "rekey"); err != nil || !strings.Contains(out, "already sealed") {
			t.Errorf("%s: rekey said %q, %v (%s), want nothing to move", step.does, out, err, errs)
		}
	}
}

// rekeyedConfig rewrites a bootstrap to make another of its keys active,
// keeping the store path so the same rows are read.
func rekeyedConfig(t *testing.T, from, active string, others ...string) string {
	t.Helper()
	body, err := os.ReadFile(from)
	if err != nil {
		t.Fatalf("read %s: %v", from, err)
	}
	storePath := ""
	for line := range strings.SplitSeq(string(body), "\n") {
		if strings.Contains(line, "path:") {
			storePath = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(line), "path:"))
		}
	}
	if storePath == "" {
		t.Fatal("the source bootstrap named no store path")
	}

	var b strings.Builder
	fmt.Fprintf(&b, "node:\n  id: cli-test\nstore:\n  path: %s\n%s", storePath,
		fixtureStream(filepath.Dir(storePath)))
	fmt.Fprintf(&b, "secrets:\n  active_key_id: %s\n  keys:\n", active)
	// k1 keeps the material bootstrapWithKeyring gave it (index 0), so what
	// it sealed still opens; the new key is fresh.
	for _, id := range append([]string{active}, others...) {
		key := make([]byte, 32)
		if id == "k1" {
			key[0] = 1
		} else {
			key[0] = 9
		}
		fmt.Fprintf(&b, "    - id: %s\n      material: %q\n",
			id, base64.StdEncoding.EncodeToString(key))
	}
	path := filepath.Join(filepath.Dir(from), "rotated.yaml")
	if err := os.WriteFile(path, []byte(b.String()), 0o600); err != nil {
		t.Fatalf("write rotated bootstrap: %v", err)
	}
	return path
}

func TestTheSecretsSubcommandsAreChecked(t *testing.T) {
	t.Parallel()
	cfg := bootstrapWithKeyring(t, "k1")
	for _, tc := range []struct {
		name string
		args []string
	}{
		{"an unknown subcommand", []string{"nonesuch"}},
		{"set with no name", []string{"set", "-value", "v"}},
		{"get with no name", []string{"get"}},
		{"unset with no name", []string{"unset"}},
		{"two names at once", []string{"get", "A", "B"}},
	} {
		if _, _, err := secretsCmd(t, cfg, tc.args...); err == nil {
			t.Errorf("%s was accepted", tc.name)
		}
	}
}

// A PIPED SECRET LOSES ITS TRAILING NEWLINE and nothing else. `echo secret
// | crewlet secrets set X` is how this is used, and a token carrying a
// newline fails at the vendor with a 401 that names neither the newline nor
// this command. Stripping more would be wrong the other way: a secret may
// legitimately end in whitespace, and altering it silently is a failure
// nobody can see.
func TestAPipedSecretLosesExactlyOneTrailingNewline(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ in, want string }{
		{"sk-token\n", "sk-token"},
		{"sk-token", "sk-token"},
		{"sk-token\n\n", "sk-token\n"},
		{"sk-token \n", "sk-token "},
		{"line-one\nline-two\n", "line-one\nline-two"},
		{"\n", ""},
		{"", ""},
	} {
		got, err := secretFromReader(strings.NewReader(tc.in))
		if err != nil {
			t.Fatalf("secretFromReader(%q): %v", tc.in, err)
		}
		if got != tc.want {
			t.Errorf("secretFromReader(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

// THE SNIPPET REFERENCES A VARIABLE rather than inlining the key, because
// config.yaml is the file people commit — pasting a raw key into it is the
// single most likely way it ends up in a repository.
func TestKeygenHandsOverAPasteableSnippetThatDoesNotInlineTheKey(t *testing.T) {
	t.Parallel()
	var out, errs bytes.Buffer
	if err := run([]string{"secrets", "keygen", "-key-id", "prod-2"}, &out, &errs); err != nil {
		t.Fatalf("keygen: %v (%s)", err, errs.String())
	}
	body := out.String()
	for _, want := range []string{
		"active_key_id: prod-2",
		"id: prod-2",
		`material: "${CREWLET_SECRET_KEY_PROD_2}"`,
		"export CREWLET_SECRET_KEY_PROD_2=",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("the snippet does not contain %q:\n%s", want, body)
		}
	}
	// The key appears on its own line and in the export, never inside the
	// YAML — which is the whole point of the reference form.
	key := strings.TrimSpace(strings.SplitN(body, "\n", 2)[0])
	yaml := body[strings.Index(body, "secrets:"):strings.Index(body, "  export")]
	if strings.Contains(yaml, key) {
		t.Fatal("the generated key was inlined into the config snippet")
	}
}

func TestKeygenNeedsAKeyID(t *testing.T) {
	t.Parallel()
	var out, errs bytes.Buffer
	if err := run([]string{"secrets", "keygen", "-key-id", "  "}, &out, &errs); err == nil {
		t.Fatal("a blank key id was accepted")
	}
	if err := run([]string{"secrets", "keygen", "extra"}, &out, &errs); err == nil {
		t.Fatal("a positional argument was accepted")
	}
}

// PROVENANCE IS RECORDED, so "where did this credential come from" has an
// answer months later — and it is the command's own, never a word its caller
// picked. `-source` once stamped whatever it was given, so a row could claim
// any path; the flag is gone, and a write made directly, with the engine
// stopped, records `cli`.
// Mutation: stamp another word in setSecret and the row's source fails.
func TestTheProvenanceOfAWriteIsRecorded(t *testing.T) {
	cfg := bootstrapWithKeyring(t, "k1")
	t.Setenv("CREWLET_OPERATOR", "sam")
	if _, _, err := secretsCmd(t, cfg, "set", "TOKEN",
		"-value", "v", "-source", "setup"); err == nil ||
		!strings.Contains(err.Error(), "-source") {
		t.Fatalf("set -source answered %v, want the flag refused as one the "+
			"command does not take", err)
	}
	if _, errs, err := secretsCmd(t, cfg, "set", "TOKEN", "-value", "v"); err != nil {
		t.Fatalf("set: %v (%s)", err, errs)
	}
	list, _, err := secretsCmd(t, cfg, "list")
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	var row []string
	for _, line := range strings.Split(list, "\n") {
		if fields := strings.Fields(line); len(fields) > 0 && fields[0] == "TOKEN" {
			row = fields
		}
	}
	if len(row) == 0 || !slices.Contains(row, "sam") ||
		row[len(row)-1] != string(secrets.SourceCLI) {
		t.Fatalf("listing = %q, want TOKEN's row to name sam and end in the "+
			"source %q", list, secrets.SourceCLI)
	}
}

// AN AUTHOR NO RECORD KEEPS IS REFUSED, NAMING ITS VARIABLE: written with the
// engine stopped, a row records this host's account, and past a login's width
// it would carry a value at its bound past the record's (ADR-0175). Both of
// the direct paths refuse before anything is written, a set of several values
// included. Mutation: drop hostAuthorFits from fleetBackend, and a value is
// written, or the refusal names the store and not the variable.
func TestAnAuthorNoRecordKeepsIsRefusedNamingItsVariable(t *testing.T) {
	cfg := bootstrapWithKeyring(t, "k1")
	t.Setenv("CREWLET_OPERATOR", strings.Repeat("o", iam.MaxLogin+1))
	_, _, err := secretsCmd(t, cfg, "set", "TOKEN", "-value", "v")
	if !errors.Is(err, fleetsecrets.ErrInvalidAuthor) || !strings.Contains(err.Error(), "$CREWLET_OPERATOR") {
		t.Fatalf("set as a %d-byte operator = %v, want it refused naming $CREWLET_OPERATOR",
			iam.MaxLogin+1, err)
	}
	if list, _, err := secretsCmd(t, cfg, "list"); err != nil || strings.Contains(list, "TOKEN") {
		t.Fatalf("listing after the refusal = %q, %v, want TOKEN unwritten", list, err)
	}

	sum := make([]byte, 32)
	cipher, err := secrets.NewCipher(secrets.Keyring{ActiveID: "k1", Keys: map[string][]byte{"k1": sum}})
	if err != nil {
		t.Fatal(err)
	}
	fleet := coordmem.NewFleet()
	direct := fleetBackend{fleetsecrets.New(fleet, cipher)}
	_, err = direct.SetMany(t.Context(), map[string]string{"A": "1", "B": "2"}, hostAuthor(),
		secrets.SourceCLI, time.Now().UTC())
	if !errors.Is(err, fleetsecrets.ErrInvalidAuthor) || !strings.Contains(err.Error(), "$CREWLET_OPERATOR") {
		t.Fatalf("a set of several = %v, want it refused naming $CREWLET_OPERATOR", err)
	}
	if rows, err := fleet.SecretValues(t.Context()); err != nil || len(rows) != 0 {
		t.Fatalf("the store after the refusal holds %d rows (%v), want none", len(rows), err)
	}
}

// A LOCKED STORE IS ROUTED THROUGH THE RUNNING NODE, not refused.
//
// internal/store proves the exclusion itself, across a real process boundary
// — it has to, since a second PROCESS is the whole property and a Go test
// shares one. What this side owns is what the lock MEANS here: the engine is
// up, so the fleet's store is reachable through its API, and that is the only
// route that puts a value on every node.
func TestALockedStoreIsRoutedThroughTheRunningNode(t *testing.T) {
	t.Parallel()
	// THE CREDENTIAL IS THE OPERATOR'S OWN, which is what routing through
	// a node now needs: the command no longer helps itself to the first
	// entry of the Tier A list it just parsed.
	operator := tokenEnviron("ops-token")
	boot := bootWithAPI(t, "127.0.0.1", 8000, "ops-token")
	locked := fmt.Errorf("open store: %w: /var/lib/crewlet/index.db is held by "+
		"pid 41 on host-a since 2026-01-01T00:00:00Z", store.ErrLocked)

	target, err := secretsThroughTheRunningNode(operator, boot, "crewlet.yaml",
		storeRun{command: "crewlet secrets set", offline: true}, locked)
	if err != nil {
		t.Fatalf("a locked store was refused instead of routed: %v", err)
	}
	if !target.throughNode {
		t.Fatal("the target is not marked as a running node's, so `secrets set` " +
			"would tell an operator their rotation waits for this engine's start")
	}
	if !strings.Contains(target.where, "127.0.0.1:8000") {
		t.Errorf("where = %q, want the node it writes through", target.where)
	}
	if !errors.Is(target.locked, store.ErrLocked) {
		t.Errorf("the target forgot why it went through the node: %v", target.locked)
	}
}

// AND WHEN THE NODE CANNOT BE REACHED, both facts are in the refusal, and the way
// past it is the run's own.
//
// The lock alone reads as "blocked, no way forward"; the API's complaint alone as
// though nothing held the store. What next depends on the run: a `crewlet secrets`
// command is offered stopping the engine (stopped, it reaches the fleet's store
// itself); a run reading the company for a login is not (a node taken
// down to read a value is an outage to save a token). None is told the environment
// will stand in (the store outranks it in the resolver). All are sent to a node
// whose api.auth.admin is serve: each /secrets route is admin's. Mutation: name the
// admin posture only for a run that reveals, and the write, the listing and the
// unset go red; offer stopping the engine to every run, and the login's does.
func TestARoutedStoreThatCannotReachTheNodeSaysBothWhy(t *testing.T) {
	t.Parallel()
	// api.port 0 is a node that serves no HTTP at all, which is the one
	// shape where a running engine genuinely cannot be written through.
	boot := bootWithAPI(t, "127.0.0.1", 0, "ops-token")
	locked := fmt.Errorf("%w: held by pid 41", store.ErrLocked)

	for _, tc := range []struct {
		run      storeRun
		wantStop bool
		alsoWant []string
	}{
		{run: storeRun{command: "crewlet secrets set", offline: true},
			wantStop: true, alsoWant: []string{"reaches the fleet's store itself",
				"member of a cluster"}},
		{run: storeRun{command: "crewlet secrets unset", offline: true}, wantStop: true},
		{run: storeRun{command: "crewlet llm login", reveals: true}},
	} {
		t.Run(tc.run.command, func(t *testing.T) {
			t.Parallel()
			_, err := secretsThroughTheRunningNode(noEnviron, boot, "crewlet.yaml", tc.run, locked)
			if err == nil {
				t.Fatal("a node with no HTTP surface was accepted as a write target")
			}
			if !errors.Is(err, store.ErrLocked) {
				t.Fatalf("the sentinel was lost, so a caller can no longer tell "+
					"this from any other failure: %v", err)
			}
			for _, want := range append([]string{
				"pid 41",       // the original, still there to act on
				"crewlet.yaml", // which node
				"api.port",     // why the route around it failed
				tc.run.command, // which run could not get through
				// the way past it every run has: every /secrets route is
				// admin's, which a node with api.auth.admin: refuse serves
				// to no token
				"-api URL naming a node of this company whose api.auth.admin is serve",
			}, tc.alsoWant...) {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("the refusal omits %q, so an operator is told "+
						"they are blocked and not what to do: %v", want, err)
				}
			}
			if stop := strings.Contains(err.Error(), "or stop `crewlet run`"); stop != tc.wantStop {
				t.Errorf("stopping the engine offered = %v, want %v: %v",
					stop, tc.wantStop, err)
			}
			if strings.Contains(err.Error(), "environment") {
				t.Errorf("the refusal offers the environment, which the store "+
					"outranks and a routed read never falls back to: %v", err)
			}
		})
	}
}

// A RUN THAT REVEALS ASKS FOR THE ONE BEARER THE REVEAL TAKES.
//
// Every value `crewlet llm` reads is the node's break-glass read, which refuses a
// machine token from `crewlet iam token` on every arm. "An API token or an access token" —
// right for a write — sent an operator to mint one, and then to a 403.
func TestARunThatRevealsAsksForATierAToken(t *testing.T) {
	t.Parallel()
	boot := bootWithAPI(t, "127.0.0.1", 8000, "ops-token")
	locked := fmt.Errorf("%w: held by pid 41", store.ErrLocked)

	_, err := secretsThroughTheRunningNode(noEnviron, boot, "crewlet.yaml",
		storeRun{command: "crewlet llm list", reveals: true}, locked)
	if err == nil {
		t.Fatal("a run with no bearer was routed through the node")
	}
	for _, want := range []string{apiTokenEnv, "Tier A", "machine token", "-api"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the refusal omits %q: %v", want, err)
		}
	}
	if strings.Contains(err.Error(), "access token") {
		t.Errorf("a run that reveals was offered an access token: %v", err)
	}

	_, err = secretsThroughTheRunningNode(noEnviron, boot, "crewlet.yaml",
		storeRun{command: "crewlet secrets set", offline: true}, locked)
	if err == nil || !strings.Contains(err.Error(), "access token") {
		t.Errorf("a write was not offered the machine token it may use: %v", err)
	}
	if err != nil && strings.Contains(err.Error(), "refused a reveal") {
		t.Errorf("a write, which reveals nothing, was told of the token a reveal takes: %v", err)
	}
}

// EVERY OTHER FAILURE KEEPS ITS OWN MESSAGE AND IS NOT ROUTED. Telling an
// operator to reach the API when the real problem is a missing keyring or an
// unreadable path replaces an accurate message with a connection refused.
func TestOnlyALockedStoreIsRoutedThroughTheAPI(t *testing.T) {
	t.Parallel()
	boot := bootWithAPI(t, "127.0.0.1", 8000, "ops-token")
	other := errors.New("the keyring cannot open this store")

	target, err := secretsThroughTheRunningNode(noEnviron, boot, "crewlet.yaml",
		storeRun{command: "crewlet secrets list"}, other)
	if target != nil {
		t.Fatal("an unrelated failure was answered with an API client, so a " +
			"broken node would report a connection error instead of its fault")
	}
	if !errors.Is(err, other) {
		t.Fatalf("the original error was replaced: %v", err)
	}
	if strings.Contains(err.Error(), "crewlet run") {
		t.Fatalf("an unrelated failure was answered with the lock's "+
			"remediation: %v", err)
	}
}

// THE ONE ROUTE EVERY RUN TAKES ROUTES A LOCKED STORE.
//
// `crewlet secrets` and every command that reads the company's values go the
// way routeSecretStore decides, so a locked file answered there is answered
// for all of them — and a path that returned store.ErrLocked raw there would
// be the symptom this replaced: a rotation, a sign-in or a listing an
// operator is told to stop the engine for, when the engine is exactly what
// should have carried it. The lock itself is driven across a real process
// boundary in companystore_test.go; this holds the source to the route.
func TestRoutingTheSecretStoreAlwaysRoutesALockedOne(t *testing.T) {
	t.Parallel()
	const file = "secrets.go"
	fset := token.NewFileSet()
	parsed, err := parser.ParseFile(fset, file, nil, 0)
	if err != nil {
		t.Fatalf("parse %s: %v", file, err)
	}

	var checked bool
	for _, decl := range parsed.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Name.Name != "routeSecretStore" {
			continue
		}
		checked = true
		if !calls(fn, "secretsThroughTheRunningNode") {
			t.Errorf("routeSecretStore returns the store's error without "+
				"secretsThroughTheRunningNode at %s — a locked store would be "+
				"reported with no route to the fleet", fset.Position(fn.Pos()))
		}
	}
	if !checked {
		t.Fatal("routeSecretStore is gone from secrets.go, so this guard is " +
			"asserting nothing — point it at whatever replaced it")
	}
}

// EVERY COMMAND THAT OPENS THE STORE ANSWERS A LOCKED ONE WITH ITS OWN WAY
// OUT.
//
// `secrets` routes through the API, `config import` points at PUT /config, and
// `migrate` has no route around it because a schema change under a live engine
// is precisely what the lock exists to prevent. Three different remedies, so a
// shared "the file is locked" message would be wrong for at least two of them —
// which is why this asserts the wrapper carries the caller's own text rather
// than a fixed one.
func TestALockedStoreIsAnsweredInEachCommandsOwnTerms(t *testing.T) {
	t.Parallel()
	locked := fmt.Errorf("%w: /var/lib/crewlet/index.db is held by pid 41",
		store.ErrLocked)

	got := engineHoldsTheStore(locked, "crewlet.yaml", "Do the specific thing.")
	if !errors.Is(got, store.ErrLocked) {
		t.Fatalf("the sentinel was lost: %v", got)
	}
	for _, want := range []string{
		"pid 41",                 // the original, still there to act on
		"crewlet.yaml",           // which node
		"Do the specific thing.", // the caller's own remedy
	} {
		if !strings.Contains(got.Error(), want) {
			t.Errorf("the refusal omits %q: %v", want, got)
		}
	}
}

// AND EVERY OTHER FAILURE KEEPS ITS OWN MESSAGE. Telling an operator the
// engine is holding the file when the real problem is an unreadable path
// sends them to fix something that is not broken.
func TestOnlyALockedStoreGetsARemediation(t *testing.T) {
	t.Parallel()
	other := errors.New("permission denied")
	got := engineHoldsTheStore(other, "crewlet.yaml", "Do the specific thing.")
	if !errors.Is(got, other) {
		t.Fatalf("the original error was replaced: %v", got)
	}
	if strings.Contains(got.Error(), "Do the specific thing.") {
		t.Fatalf("an unrelated failure was answered with the lock's "+
			"remediation: %v", got)
	}
}

// EVERY STORE OPENER IN THE CLI ROUTES OR EXPLAINS A LOCKED STORE.
//
// Derived from the source in BOTH directions, because a hand-kept list names the
// function a command opened its store in, so an open that moved (as the secret
// store's moved into routeSecretStore) left it asserting about a function that
// opens nothing, and a new opener appeared in no list. Every function here that
// calls one of the store's openers (every exported function of internal/store
// taking a database path, the lock's probe among them) must be declared below,
// with the functions that answer its lock, and each of those must route it
// (throughTheRunningNode) or explain it (engineHoldsTheStore). A new opener fails
// until somebody decides what a running engine means to it; a declared one that
// no longer opens fails too.
func TestEveryStoreOpenerAnswersALockedStore(t *testing.T) {
	t.Parallel()
	answeredBy := map[string][]string{
		// The fleet's store, reached with the engine stopped, asks the node
		// database's lock first and hands a held one back as it came: the
		// one route every secret-store run takes ROUTES it through the node
		// (TestRoutingTheSecretStoreAlwaysRoutesALockedOne).
		"openFleetStore":  {"secretsThroughTheRunningNode"},
		"openConfigStore": {"openConfigStore"},
		// A login's stamp asks the lock to learn whether the engine runs,
		// and stamps a held one through that node.
		"probeNodeStore": {"loginStamp"},
		// The boot's claim ([store.Hold]) is taken while the handle
		// openConfigStore opened still holds the file, so the lock it could
		// meet is the one that open already answered.
		"storeAt":    {"openConfigStore"},
		"runMigrate": {"runMigrate"},
	}
	handlers := []string{"throughTheRunningNode", "engineHoldsTheStore"}

	openers := storeOpeners(t)
	if len(openers) == 0 {
		t.Fatal("internal/store exports no function taking a database path, so " +
			"this guard asserts nothing — the walk below no longer finds them")
	}
	decls := map[string]*ast.FuncDecl{}
	found := map[string]token.Position{}
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	for _, file := range files {
		if strings.HasSuffix(file, "_test.go") {
			continue
		}
		parsed, err := parser.ParseFile(fset, file, nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", file, err)
		}
		pkg := importName(parsed, "github.com/crewlet/crewlet/internal/store")
		for _, decl := range parsed.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok {
				continue
			}
			name := funcName(fn)
			decls[name] = fn
			if pkg == "" {
				continue
			}
			ast.Inspect(fn, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				sel, ok := call.Fun.(*ast.SelectorExpr)
				if !ok {
					return true
				}
				if id, ok := sel.X.(*ast.Ident); ok && id.Name == pkg && openers[sel.Sel.Name] {
					found[name] = fset.Position(call.Pos())
				}
				return true
			})
		}
	}

	for name, at := range found {
		if _, declared := answeredBy[name]; !declared {
			t.Errorf("%s opens a store at %s and nothing here says what answers "+
				"a running engine's lock on it — route it or explain it, and "+
				"declare which function does", name, at)
		}
	}
	for name, answerers := range answeredBy {
		if _, opens := found[name]; !opens {
			t.Errorf("%s is declared as a store opener and opens none, so this "+
				"guard asserts nothing about it — point it at what replaced it", name)
		}
		for _, answerer := range answerers {
			fn, ok := decls[answerer]
			if !ok {
				t.Errorf("%s, which answers %s's lock, is gone", answerer, name)
				continue
			}
			if !slices.ContainsFunc(handlers, func(h string) bool { return calls(fn, h) }) {
				t.Errorf("%s answers %s's lock without %v: a locked store "+
					"would be reported with no way forward", answerer, name, handlers)
			}
		}
	}
}

// storeOpeners is every exported function of internal/store that takes a
// database path — the functions that take the file's lock, or ask it
// ([store.Probe], whose path is its dbPath).
func storeOpeners(t *testing.T) map[string]bool {
	t.Helper()
	dir := filepath.Join(sourcetree.Root(t), "internal", "store")
	files, err := filepath.Glob(filepath.Join(dir, "*.go"))
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]bool{}
	fset := token.NewFileSet()
	for _, file := range files {
		if strings.HasSuffix(file, "_test.go") {
			continue
		}
		parsed, err := parser.ParseFile(fset, file, nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", file, err)
		}
		for _, decl := range parsed.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Recv != nil || !fn.Name.IsExported() {
				continue
			}
			for _, field := range fn.Type.Params.List {
				typ, ok := field.Type.(*ast.Ident)
				if !ok || typ.Name != "string" {
					continue
				}
				for _, param := range field.Names {
					if param.Name == "path" || param.Name == "dbPath" {
						out[fn.Name.Name] = true
					}
				}
			}
		}
	}
	return out
}

// importName is the name file refers to the package at path by, or "" where
// it does not import it.
func importName(file *ast.File, path string) string {
	for _, spec := range file.Imports {
		if strings.Trim(spec.Path.Value, `"`) != path {
			continue
		}
		if spec.Name != nil {
			return spec.Name.Name
		}
		return filepath.Base(path)
	}
	return ""
}

// funcName names a declaration the way the table above does: a method as
// (*Recv).name or (Recv).name, a function by its name.
func funcName(fn *ast.FuncDecl) string {
	if fn.Recv == nil || len(fn.Recv.List) == 0 {
		return fn.Name.Name
	}
	switch recv := fn.Recv.List[0].Type.(type) {
	case *ast.StarExpr:
		if id, ok := recv.X.(*ast.Ident); ok {
			return "(*" + id.Name + ")." + fn.Name.Name
		}
	case *ast.Ident:
		return "(" + recv.Name + ")." + fn.Name.Name
	}
	return fn.Name.Name
}

// calls reports whether fn calls the package-level function named name.
func calls(fn *ast.FuncDecl, name string) bool {
	var found bool
	ast.Inspect(fn, func(n ast.Node) bool {
		if call, ok := n.(*ast.CallExpr); ok {
			if id, ok := call.Fun.(*ast.Ident); ok && id.Name == name {
				found = true
			}
		}
		return !found
	})
	return found
}

// A WRITE WITH THE ENGINE STOPPED PAST THE SIZE EVERY STORE KEEPS IS REFUSED,
// and the fleet's store holds nothing under its name.
//
// The direct write has no node's route in front of it, and so none of the
// route's bound on a body: the fleet's store would take a value of any size,
// where a value past the limit can be longer, in the characters JSON escapes
// longest, than any answer a reader through a node takes — a credential stored
// and possibly unreadable through the node. So the store holds every write to
// the limit itself ([secrets.CheckValue]).
//
// Mutation: drop the store's own check, and the value is stored.
func TestAWriteWithTheEngineStoppedPastTheSizeEveryStoreKeepsIsRefused(t *testing.T) {
	t.Parallel()
	cfg := bootstrapWithKeyring(t, "k1")
	_, _, err := secretsCmd(t, cfg, "set", "BIG", "-value",
		strings.Repeat("&", secrets.MaxValueBytes+1))
	if !errors.Is(err, secrets.ErrValueTooLarge) {
		t.Fatalf("a set a byte past the limit with the engine stopped answered %v, "+
			"want ErrValueTooLarge", err)
	}
	if _, held := fleetRowsOf(t, cfg)["BIG"]; held {
		t.Error("the refused value was stored on the fleet's store")
	}
}

// endlessReader is a pipe that never ends, counting what was read from it.
//
// Past [endlessGuard] bytes it answers an error rather than more, so a reader
// that has lost its bound fails the case as a read it did not expect to fail,
// instead of taking the test process's memory with it.
type endlessReader struct{ read int }

// endlessGuard is where an [endlessReader] stops: far past every bound a
// command reads a pipe to, so no bounded reader ever meets it.
const endlessGuard = 64 * secrets.MaxValueBytes

func (r *endlessReader) Read(p []byte) (int, error) {
	if r.read >= endlessGuard {
		return 0, fmt.Errorf("endlessReader: %d bytes read, past any bound a command reads a pipe to",
			r.read)
	}
	for i := range p {
		p[i] = 'a'
	}
	r.read += len(p)
	return len(p), nil
}

// A PIPED VALUE LONGER THAN ANY STORE KEEPS IS REFUSED BEFORE IT IS READ
// WHOLE.
//
// `crewlet secrets set X < backup.tar` read the whole file into memory only for
// a store to refuse it — and a stream that never ends was never refused at
// all. The value at the limit, with the newline a pipe adds, is still a value.
func TestAPipedValueLongerThanAnyStoreKeepsIsRefusedBeforeItIsReadWhole(t *testing.T) {
	t.Parallel()
	atLimit := strings.Repeat("a", secrets.MaxValueBytes)
	if got, err := secretFromReader(strings.NewReader(atLimit + "\n")); err != nil || got != atLimit {
		t.Fatalf("the value at the limit and its newline read as %d bytes, %v", len(got), err)
	}
	for _, in := range []string{atLimit + "a", atLimit + "a\n", atLimit + "\n\n"} {
		if _, err := secretFromReader(strings.NewReader(in)); !errors.Is(err, secrets.ErrValueTooLarge) {
			t.Errorf("%d piped bytes answered %v, want ErrValueTooLarge", len(in), err)
		}
	}
	endless := &endlessReader{}
	if _, err := secretFromReader(endless); !errors.Is(err, secrets.ErrValueTooLarge) {
		t.Fatalf("a stream that never ends answered %v, want ErrValueTooLarge", err)
	}
	// THE VALUE, ITS NEWLINE AND ONE BYTE TO SAY THERE IS MORE: what tells a
	// value at the limit from one past it, and not a byte beyond.
	if most := secrets.MaxValueBytes + 2; endless.read > most {
		t.Errorf("read %d bytes of a stream to refuse it, want at most %d", endless.read, most)
	}
}
