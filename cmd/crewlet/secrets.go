package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"os"
	"slices"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/crewlet/crewlet/internal/accessdomain"
	"github.com/crewlet/crewlet/internal/api/configapi"
	"github.com/crewlet/crewlet/internal/api/secretsapi"
	"github.com/crewlet/crewlet/internal/assistantdomain"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/executordomain"
	"github.com/crewlet/crewlet/internal/fleetsecrets"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/iam/credential"
	"github.com/crewlet/crewlet/internal/iamdomain"
	"github.com/crewlet/crewlet/internal/logging"
	"github.com/crewlet/crewlet/internal/secrets"
	"github.com/crewlet/crewlet/internal/store"
)

// `crewlet secrets` — the operator's window onto the encrypted secret store.
//
// Keyed by var name: a secret in the config is archived for ever in its immutable
// revisions, so rotation is an UPDATE of one row, and a token with two readers
// stays one row. The engine resolves ${VAR} through the STORE FIRST and the
// environment behind it, so a rotated value beats a stale exported `.env`; without
// that order a rotation changes nothing. While the engine RUNS the command goes
// through its authenticated /secrets surface; while it is STOPPED it reaches the
// same store itself ([routeSecretStore]), saying which after every write. The
// store holds only ciphertext and the keyring is Tier A, so a machine with no Tier
// A file runs every subcommand through a node `-api` names but `rekey`
// ([secretsBootstrap]).

const secretsUsage = `crewlet secrets: read and rotate the encrypted secret store

Usage:
  crewlet secrets list                     What is set, and when it was last written
  crewlet secrets set NAME [-value V]      Store or rotate one secret (reads stdin without -value)
  crewlet secrets set NAME NAME...         Store several as one write, read as NAME=value lines on stdin
  crewlet secrets get NAME -reveal         Print one secret to stdout (break-glass; logged)
  crewlet secrets unset NAME               Remove one secret
  crewlet secrets keygen [-key-id ID]      A fresh keyring key, with the config snippet to install it
  crewlet secrets rekey [-dry-run]         Re-seal every row, and every person's values, under the active key
  crewlet secrets vault-login              Log in to Vault and hand the token to the engine's next start
                                           (secrets.vault.handoff_file), as an init container does
  crewlet secrets vault-check -against F   Prove the keyring -config keeps in Vault opens, as the engine's
                                           role, to exactly the keys F holds in the file; exits 3 if not

Flags:
  -config PATH   Tier A config carrying the keyring (default %q)
  -api URL       A running node to go through; default is this node's own
                 engine when it runs, and the fleet's store itself when it is
                 stopped

The company's secrets live in the fleet's store, which every node reads. While
this node's engine runs, these commands go through its authenticated /secrets
surface; while it is stopped, they reach the store through this node's own
broker, or the external one it dials. Through a node, export CREWLET_API_TOKEN
to authenticate. It is the only source: the Tier A api.auth.tokens list is
what the node ACCEPTS, not a wallet this command helps itself from.

Through -api, a machine with no Tier A file at -config runs every command
but rekey, which reads the key it re-seals under from -config.
`

func runSecrets(environ config.Source, args []string, stdout, stderr io.Writer) error {
	sub, rest := splitSubject(args)
	if sub == "" || sub == "help" {
		fmt.Fprintf(stdout, secretsUsage, defaultBootstrapPath)
		return flag.ErrHelp
	}

	// AND THE NAME, for the same reason the subcommand came off first:
	// `secrets get TOKEN -config path` is the natural spelling, and Go's
	// flag package stops at the first non-flag argument — so parsing
	// before peeling would leave every flag after the name unparsed and
	// silently defaulted.
	name, rest := splitSubject(rest)

	fs := flag.NewFlagSet("secrets "+sub, flag.ContinueOnError)
	fs.SetOutput(stderr)
	bootstrapPath := fs.String("config", defaultBootstrapPath,
		"Tier A config: this node's store and its secret keyring")
	value := fs.String("value", "",
		"the secret's value; omitted reads it from stdin (set only)")
	reveal := fs.Bool("reveal", false,
		"actually print the secret (get only); the access is logged by name")
	keyID := fs.String("key-id", defaultKeyID,
		"the id the generated key is installed under (keygen only)")
	dryRun := fs.Bool("dry-run", false,
		"report what would be re-sealed without writing (rekey only)")
	against := fs.String("against", "",
		"the Tier A whose keyring, held in the file, the one -config keeps in Vault must equal (vault-check only)")
	apiURL := nodeAPIFlag(fs,
		"a running node to go through; default is this node's engine at the "+
			"api.host:port in -config when it runs, and the fleet's store "+
			"itself when it is stopped")
	if err := fs.Parse(rest); err != nil {
		return err
	}

	// KEYGEN NEEDS NOTHING — no store, no keyring, not even a config. It
	// is what an operator runs BEFORE any of this exists, so requiring the
	// config it is about to be written into would be a chicken and egg.
	if sub == "keygen" {
		// BOTH tails: `keygen extra` puts the stray word in the peeled
		// name, `keygen -key-id x extra` leaves it in the flag tail, and
		// a check on one of them lets the other through silently.
		return generateKey(*keyID, append(nonEmpty(name), fs.Args()...), stdout, stderr)
	}
	// Nor does vault-login need a store: it runs before the engine, in a
	// container that holds the service account token the engine's does not.
	if sub == "vault-login" {
		return vaultLogin(*bootstrapPath, append(nonEmpty(name), fs.Args()...), stdout)
	}
	// vault-check reaches Vault and reads two Tier A files, and no store.
	if sub == "vault-check" {
		return vaultCheck(*bootstrapPath, *against, append(nonEmpty(name), fs.Args()...), stdout)
	}

	// The trailing form — `secrets get -config path TOKEN` — leaves the
	// name here instead. Anything beyond one is an error rather than a
	// silently ignored argument.
	// SET TAKES SEVERAL, as one write: a rotation of every credential one
	// model or integration reads lands as one activation, never as a
	// company signing in with a mix of the old and the new values.
	names := append(nonEmpty(name), fs.Args()...)
	name, given := onePositional(fs, name)
	if given > 1 && sub != "set" {
		return fmt.Errorf("secrets %s takes one name, got %d", sub, given)
	}
	// THE ENGINE'S OWN KEYS ARE REFUSED BEFORE ANYTHING OPENS, whichever
	// way this would reach the store: the node refuses them, and so does the
	// store itself, so there is no route on which asking could do anything
	// but fail later and less clearly.
	for _, asked := range append(names, name) {
		if secrets.Reserved(asked) {
			return fmt.Errorf("%w: %s\n\nThe address index's key belongs to the "+
				"identity estate. `crewlet secrets rekey` moves it with everything "+
				"else and counts it", secrets.ErrReservedName, asked)
		}
	}

	ctx := context.Background()
	// boot is the run's Tier A, read once the command line is known to be
	// good ([secretsBootstrap]), which never leaves it nil for a rekey.
	var boot *config.Bootstrap
	commands := map[string]func(sv *secretTarget) error{
		"list": func(sv *secretTarget) error { return listSecrets(ctx, sv, stdout) },
		"set": func(sv *secretTarget) error {
			if len(names) > 1 {
				return setSecrets(ctx, sv, names, os.Stdin, stdout, stderr)
			}
			return setSecret(ctx, sv, name, *value, isFlagSet(fs, "value"), stdout, stderr)
		},
		"get":   func(sv *secretTarget) error { return getSecret(ctx, sv, name, stdout) },
		"unset": func(sv *secretTarget) error { return unsetSecret(ctx, sv, name, stdout) },
		"rekey": func(sv *secretTarget) error {
			return rekeySecrets(ctx, sv, boot.Secrets.ActiveKeyID, *dryRun, stdout)
		},
	}
	// EVERY USAGE ERROR BEFORE A ROUTE IS DECIDED. A route may refuse — a
	// cluster member with its engine stopped is sent to a running one
	// ([fleetStoreRemedy]), a running node whose API cannot be used is
	// answered with the ways round it ([storeRun.unreachable]) — and a
	// mistyped subcommand, a missing name or a `get` without -reveal
	// answered with advice to start the engine or name a node sends an
	// operator to fix what is not broken. And a route with the engine
	// stopped starts this node's broker, which a command line that was
	// never going to run has no business doing.
	command, known := commands[sub]
	if !known {
		fmt.Fprintf(stderr, secretsUsage, defaultBootstrapPath)
		return fmt.Errorf("unknown secrets command %q", sub)
	}
	if err := secretsCallError(sub, name, *reveal); err != nil {
		return err
	}
	if len(names) > 1 && isFlagSet(fs, "value") {
		return errors.New("secrets set -value stores one name; several names read " +
			"their values from stdin, one NAME=value line each, so no value lands " +
			"in shell history")
	}

	run := storeRun{command: "crewlet secrets " + sub, reveals: sub == "get", offline: true}
	boot, err := secretsBootstrap(*bootstrapPath, *apiURL, run.command, sub == "rekey")
	if err != nil {
		return err
	}
	sv, closeStore, err := routeSecretStore(ctx, environ, boot, *bootstrapPath, *apiURL, run)
	if err != nil {
		return err
	}
	defer closeStore()
	return command(sv)
}

// secretsCallError is what is wrong with how a known subcommand was called —
// a name it needs and was not given, a `get` without -reveal — or nil. Each is
// an answer about the command line alone, so it is given before a store is
// routed ([runSecrets]).
func secretsCallError(sub, name string, reveal bool) error {
	switch {
	case name == "" && (sub == "set" || sub == "get" || sub == "unset"):
		return fmt.Errorf("secrets %s needs a name", sub)
	case sub == "get" && !reveal:
		// REFUSED WITHOUT AN EXPLICIT FLAG: see [getSecret].
		return fmt.Errorf(
			"refusing to print %s: pass -reveal to read a secret back, and "+
				"note the access is logged. `crewlet secrets list` shows "+
				"whether it is set without revealing it", name)
	}
	return nil
}

// isFlagSet reports whether a flag was named on the command line.
//
// Needed because an EMPTY secret is a legitimate value — clearing a token
// without removing the row — and `-value ""` must be distinguishable from
// omitting the flag, which reads stdin instead.
func isFlagSet(fs *flag.FlagSet, name string) bool {
	seen := false
	fs.Visit(func(f *flag.Flag) {
		if f.Name == name {
			seen = true
		}
	})
	return seen
}

// secretBackend is the operations this command performs, on whichever store
// it turns out to be talking to.
//
// AN INTERFACE DEFINED BY THE CALLER, and a small one, because there are two
// ways to the one store, and they differ in who stands in between: a running
// node's API, which authenticates, stamps and logs each request, and the
// store reached directly while this node's engine is stopped. Every
// subcommand below is written against this and none of them branches on
// which it got — the places the difference is visible are what a write's
// reader is told happens next and what a rekey reached, which are
// [secretTarget]'s.
type secretBackend interface {
	List(ctx context.Context) ([]secrets.Record, error)

	// Set stores one value and reports the author the row RECORDS, which
	// is not always the one offered: through a node, the node stamps the
	// party its own guard authenticated, and this command printed the
	// shell's user as the author of a row that named the API token instead.
	// The source is offered the same way, and only a write made directly
	// keeps it: the node stamps its route's own word, whatever the command.
	//
	// Through a node it also reports what the write did to the running
	// company: the paths that read the name and the re-activation the node
	// made (ADR-0070), which a write made directly does not make.
	Set(ctx context.Context, name, value string, by secrets.Author,
		source secrets.Source, now time.Time) (storedSecret, error)

	// SetMany stores several values as ONE write: through a node, `PUT
	// /secrets`, which re-activates the revision that reads any of them
	// once (or, with deferReload, re-activates nothing, for a writer whose
	// last write re-activates for every value it sealed: a provisioning
	// run); directly, each row in turn, since nothing is running to
	// re-activate.
	SetMany(ctx context.Context, values map[string]string, by secrets.Author,
		source secrets.Source, now time.Time, deferReload bool) (storedSecret, error)
	Get(ctx context.Context, name string) (string, error)

	// Values reads the values held under the names asked for, and no
	// other: a name nothing holds is absent from the answer. It is how a
	// run reads the variables a command resolves ([companyStore]), and
	// through a node it is a request per batch of names rather than one per
	// name.
	Values(ctx context.Context, names []string) (map[string]string, error)

	Unset(ctx context.Context, name string) (removedSecret, error)
	Rekey(ctx context.Context, activeKeyID string) (rotation, error)

	// Inventory reads, in ONE PASS of the store, every operator's row and
	// what the keyring seals that no command names, counted per keyring key
	// ([engineHeld]): what a rotation has to see moved before the old key
	// can go. One pass because each carries every sealed value across the
	// node's link, and two could answer the names and the count from
	// different states of the store.
	Inventory(ctx context.Context) (heldSecrets, error)
}

// heldSecrets is a store's whole holding, read in one pass: the operator's
// rows, and what no command names, counted.
type heldSecrets struct {
	Rows []secrets.Record
	Held engineHeld
}

// storedSecret is what a write did: the author the row records, and (through
// a running node) the paths of the active revision that read each name and
// the re-activation the node made, nil where nothing reads any of them or the
// store was written directly.
type storedSecret struct {
	Author secrets.Author
	ReadBy map[string][]string
	Reload *configapi.Reloaded
}

// removedSecret is what an unset did: whether the name was there, and
// (through a running node) the re-activation the node made of the revision
// that read it (ADR-0070), nil where nothing reads it or the store was reached
// directly.
type removedSecret struct {
	Removed bool
	Reload  *configapi.Reloaded
}

// rotation is what one rekey moved: the store's rows, and the identity
// estate's personal values, counted.
//
// IDENTITY IS NIL WHERE NOTHING MOVED IT, which is a different answer from
// "nothing to move": the store reached directly holds no identity estate —
// the engine holding the estate re-seals it — and a node that answered
// `identity: null` was reached without one.
type rotation struct {
	fleetsecrets.Rekeyed
	Identity *secretsapi.IdentityResealed
	// Access is the access log's SSH commands, counted; nil where nothing
	// moved them, as Identity is.
	Access *secretsapi.AccessResealed
}

// engineHeld is what the keyring seals that no command names: the engine's own
// keys in the store, and — where the backend holds one — the identity estate's
// values, both counted per keyring key.
type engineHeld struct {
	Keys     secrets.EngineKeys
	Identity *iamdomain.SealedCount
	// Assistant is the Dashboard Assistant's sealed values, which a
	// rotation waits out rather than moves; nil where the backend holds none.
	Assistant *assistantdomain.SealedCount

	// Executor is the seats' sealed executor sessions, waited out the same
	// way; nil where the backend holds none.
	Executor *executordomain.SealedCount

	// Access is the access log's sealed SSH commands, which a rekey moves;
	// nil where the backend holds none.
	Access *accessdomain.SealedCount
}

// secretTarget is the backend plus what to tell the operator about it.
type secretTarget struct {
	secretBackend

	// throughNode reports a store reached through a running node's API,
	// rather than directly while this node's engine is stopped: whether a
	// write's reader is told the running fleet reads it at its next apply or
	// this engine at its start, and whether a rekey had the identity estate
	// to reach.
	throughNode bool

	// where names the way in, for the line printed after a write. Said
	// EVERY TIME: an operator who cannot tell whether a rotation went
	// through the running node they meant, or straight to the store of a
	// node they thought was up, finds out by watching a vendor accept or
	// reject a credential.
	where string

	// node is the address a target reached through a running node goes
	// through, for the line a run that reads through it prints; empty on the
	// store reached directly.
	node string

	// locked is the node database's own refusal where the run was sent
	// through the node because the engine holds that database — which a
	// failed read through it names beside its own failure — and nil where
	// -api named the node, or the store was reached directly.
	locked error
}

// secretsBootstrap is the Tier A document a `crewlet secrets` run is routed under
// ([routeSecretStore]): the file at bootstrapPath, or nil where apiURL names the
// node to go through. command names the run for a refusal; needsKeyID is whether
// it needs `secrets.active_key_id`, which `rekey` does.
//
// NO KEYRING CHECK OF ITS OWN: Tier A refuses a file without one. A file that
// exists and does not load fails the run, -api or not ([companyBootstrap]), so a
// configured node never has the run quietly go elsewhere. With no -api the file is
// the only way to the store, and unlike a company read ([companyStore.route]) there
// is no fallback, so it is refused. A rekey needs the file through -api too: it
// sends the active key id, and the node's refusal of a rotation onto a key it does
// not seal with keeps a rekey from reporting one the fleet did not make.
func secretsBootstrap(bootstrapPath, apiURL, command string, needsKeyID bool) (*config.Bootstrap, error) {
	if strings.TrimSpace(apiURL) == "" {
		boot, err := loadBootstrapForStore(bootstrapPath)
		if errors.Is(err, os.ErrNotExist) {
			remedy := "Point -config at it, or pass -api URL naming a running node"
			if needsKeyID {
				remedy = "Point -config at it: a rekey needs the file even through " +
					"-api, since it judges the rows against the secrets.active_key_id " +
					"the file names"
			}
			return nil, fmt.Errorf("%s: %w\n\nThat file names this node, the way to "+
				"the fleet's store from it, and the keyring that store is sealed "+
				"under. %s", command, err, remedy)
		}
		return boot, err
	}
	boot, err := companyBootstrap(bootstrapPath)
	if err != nil || boot != nil || !needsKeyID {
		return boot, err
	}
	return nil, fmt.Errorf("%s: there is no Tier A file at %s, and a rekey reads from "+
		"it the key it re-seals under (secrets.active_key_id): the rows are judged "+
		"against that key, -dry-run's included, and the pass sends it for the node to "+
		"check against the key it seals with. Point -config at a crewlet.yaml carrying "+
		"the fleet's keyring; -api still names the node to go through", command, bootstrapPath)
}

// storeRun is one command's use of the company's secret store, which is what a
// refusal to reach the store has to answer in that command's own terms.
//
// THE WAY PAST A REFUSAL DEPENDS ON WHAT THE RUN DOES WITH THE STORE, and one
// sentence written for `crewlet secrets` sent every other caller somewhere
// wrong: a provisioner was told it could take its node down to read a value;
// it was offered "an access token", which the node's reveal refuses; and it
// was told the value could come from the environment, which a routed read
// never falls back to by design. That last one was wrong for `crewlet secrets`
// too: the store outranks the environment in the engine's resolver, so an
// exported value never replaces one the store holds — which a rotation's
// always does.
type storeRun struct {
	// command is the command line that was run, which a refusal names.
	command string

	// reveals reports whether the run reads values back through a node —
	// the values a command resolves, a seat credential a provisioning sink
	// reads back, `crewlet secrets get -reveal`. That is the node's
	// break-glass read, `secrets.reveal`: admin, a recent proof and a person
	// present, which refuses a machine token from `crewlet iam token` on
	// every arm — so the bearer such a run needs is one of the node's own
	// Tier A tokens.
	reveals bool

	// offline reports whether stopping this node's engine is offered as a
	// way round a running node whose API the run cannot use: with the
	// engine stopped, the command reaches the fleet's store itself
	// ([openFleetStore]). Offered to the `crewlet secrets` commands, whose
	// whole subject is the store. NOT to a run that reads the company to act
	// on a vendor or a login — a provisioner, `crewlet llm` — where a node
	// taken down to read a value is an outage to save a token.
	offline bool
}

// token is the bearer the run presents to the node, or the refusal naming the
// one it needs.
func (r storeRun) token(environ config.Source) (string, error) {
	if !r.reveals {
		return nodeAPIToken(environ, "/secrets")
	}
	if token := nodeTokenOrEmpty(environ); token != "" {
		return token, nil
	}
	return "", fmt.Errorf("no token to reach this node's /secrets API, which %s "+
		"reads the company's stored values through.%s", r.command, revealTakesATierAToken)
}

// unreachable is what the run is told to do where the engine holds this
// node's database and its API cannot be used.
//
// A NODE THAT SERVES ADMIN, WHATEVER THE RUN DOES: every /secrets route — the
// listing, a write, a reveal — is admin's, and a node whose api.auth.admin is
// refuse clamps admin away from every token it is shown, so it serves none of
// them. Which token the run needs there is the token's own refusal to say
// ([storeRun.token]): a reveal's alone takes one of Tier A's.
//
// STOPPING THE ENGINE IS NAMED WITH ITS LIMIT: a member of a cluster started
// alone cannot reach the quorum the store needs, so with its engine stopped
// it is sent to a running member instead ([fleetStoreRemedy]).
func (r storeRun) unreachable() string {
	node := "pass -api URL naming a node of this company whose api.auth.admin is serve"
	if r.offline {
		return "Otherwise either fix that, " + node + ", or stop `crewlet run` on " +
			"this node and re-run: with its engine stopped, the command reaches " +
			"the fleet's store itself, unless the node is a member of a cluster, " +
			"which is sent to a running member"
	}
	return "Otherwise fix that, or " + node
}

// revealTakesATierAToken is what a read through a node that was refused, or
// has no token to send, tells the operator to change: reading a value is a
// reveal, which the authority table gives admin with a person present, so a
// machine token — which acts for its owner with nobody there — is refused it
// whatever it carries, and the token that reads is one of Tier A's.
const revealTakesATierAToken = "\n\nEach value is read with a reveal, which takes admin and " +
	"a person present: " + apiTokenEnv + " must hold one of Tier A's api.auth " +
	"tokens, since a machine token is refused a reveal whatever it carries"

// routeSecretStore picks the way to the fleet's store a run can take: the running
// node's API, or the store itself while the engine is stopped.
//
// The NODE DATABASE'S LOCK tells the two apart as a fact, not a guess: the engine
// holds an OS advisory lock on it from the read its start decides on, before its
// broker starts ([bootEngine]), so [store.ErrLocked] means the engine is up or coming up. Only
// -import-company holds the store directory before the database, and a run in
// that stretch meets its broker ([fleetStoreRemedy]). The lock is only asked
// ([store.Probe]); the run's own broker holds the store directory against an
// engine starting beneath it ([jetstream.StoreDirLock]). Probing the API instead
// would confuse "stopped" with "up, HTTP port bound elsewhere".
func routeSecretStore(ctx context.Context, environ config.Source, boot *config.Bootstrap,
	bootstrapPath, apiURL string, run storeRun) (*secretTarget, func(), error) {

	// AN EXPLICIT -api SKIPS THE PROBE ENTIRELY. Naming a node is an
	// instruction to go through it, and it is also how a run works from a
	// machine that is not the node at all — where nothing in the Tier A file,
	// if there is one, is this machine's to open.
	if strings.TrimSpace(apiURL) != "" {
		client, err := newSecretsClient(environ, boot, apiURL, run)
		if err != nil {
			return nil, nil, err
		}
		return &secretTarget{secretBackend: client, throughNode: true,
			where: client.Describe(), node: client.base}, func() {}, nil
	}
	if err := refuseScratchStore(boot, run.command,
		"Pass -api URL naming a running node that holds data: its /secrets "+
			"surface reads and writes the company's credential store, which "+
			"every node reads."); err != nil {
		return nil, nil, err
	}
	fs, closeFleet, err := openFleetStore(ctx, boot, bootstrapPath)
	if err != nil {
		target, rerr := throughTheRunningNode(environ, boot, bootstrapPath, run, err)
		if rerr != nil {
			return nil, nil, rerr
		}
		return target, func() {}, nil
	}
	values, err := fleetSecrets(fs, boot)
	if err != nil {
		closeFleet()
		return nil, nil, err
	}
	return &secretTarget{secretBackend: fleetBackend{values},
		where: reachedDirectly(fs)}, closeFleet, nil
}

// throughTheRunningNode answers a locked store with a client for the node
// that is holding it.
//
// [store.ErrLocked] is the ONLY error routed this way, and the distinction
// matters: a locked file means the engine is up — or another `crewlet` command
// is working on the node, which the holder's stamp names and the refusal says
// how to tell — which is precisely when its API is the way in. Every other failure — a missing keyring, an unreadable
// path, a driver that will not load — is a broken node, and answering one of
// those by silently trying HTTP would replace an accurate message with a
// connection refused.
//
// The way past a node the run cannot use is the run's own ([storeRun]).
func throughTheRunningNode(environ config.Source, boot *config.Bootstrap, bootstrapPath string,
	run storeRun, err error) (*secretTarget, error) {

	if !errors.Is(err, store.ErrLocked) {
		return nil, err
	}
	client, cerr := newSecretsClient(environ, boot, "", run)
	if cerr != nil {
		// BOTH FACTS, because either alone is misleading. "The engine
		// holds the database" without "and here is why I could not go
		// through its API" reads as a refusal with no way forward, and
		// the API's own complaint without the lock reads as though nothing
		// were holding the store.
		return nil, fmt.Errorf("%w\n\n%s's database is held by the process "+
			"named above. While that is its engine, %s has to go through its "+
			"API, and it cannot: %w%s\n\n%s", err, bootstrapPath, run.command,
			cerr, heldByACommand, run.unreachable())
	}
	return &secretTarget{secretBackend: client, throughNode: true,
		where: client.Describe(), node: client.base, locked: err}, nil
}

// engineHoldsTheStore turns the store's lock refusal into a remediation.
//
// [store.ErrLocked] already says which file and which pid. What it cannot say
// is what an operator of THIS command should do about it, because the store
// does not know which command opened it second. So the sentinel is caught at
// each call site and answered in that command's own terms — `remedy` is the
// route around the lock, and every caller has a different one.
//
// A REFUSAL RATHER THAN A WARNING, which is the whole reason the lock exists:
// before it, these commands printed a caution and opened the file anyway, so
// an operator who did not read it corrupted the database.
func engineHoldsTheStore(err error, bootstrapPath, remedy string) error {
	if !errors.Is(err, store.ErrLocked) {
		return err
	}
	return fmt.Errorf("%w\n\n%s's database is held by the process named "+
		"above, and the driver allows only one process on a file.%s %s",
		err, bootstrapPath, heldByACommand, remedy)
}

// heldByACommand is what a refusal over the node database's lock says of the
// holder it cannot tell from the engine: since a `crewlet` command holds that
// lock for as long as it works on the database itself — an offline import, a
// migration — the process named in the lock's stamp may be one of those rather
// than `crewlet run`, and then the way round is to wait for it rather than to
// go through the engine. (A command reaching the fleet's store with the engine
// stopped only asks the lock, and holds the store directory instead.)
const heldByACommand = "\n\nIf the holder is another crewlet command rather " +
	"than `crewlet run`, re-run once it has finished."

// loadBootstrapForStore reads the Tier A document that names the store.
func loadBootstrapForStore(bootstrapPath string) (*config.Bootstrap, error) {
	// TIER A RESOLVES FROM THE ENVIRONMENT ALONE, and that is structural
	// rather than a default: this file carries the store's address and the
	// keys that open it, so a resolver reaching the store would have Tier A
	// reading from the thing it describes.
	return config.LoadBootstrap(bootstrapPath, config.EnvOnly())
}

func listSecrets(ctx context.Context, sv *secretTarget, stdout io.Writer) error {
	inventory, err := sv.Inventory(ctx)
	if err != nil {
		return err
	}
	rows, held := inventory.Rows, inventory.Held
	if len(rows) == 0 {
		fmt.Fprintf(stdout, "no secrets are stored in %s\n", sv.where)
	} else {
		// WHICH WAY IN, above the table: a listing that did not say which
		// node it went through, or that it reached the store of a node whose
		// engine was stopped, is one an operator can read as the fleet they
		// meant when it was not.
		fmt.Fprintf(stdout, "%s\n\n", sv.where)
		// NO VALUES, ever. This is what an operator reads to answer "is X
		// set", and a listing that printed plaintext would put a company's
		// whole credential set on one screen — and into one scrollback
		// buffer.
		w := tabwriter.NewWriter(stdout, 0, 0, 2, ' ', 0)
		fmt.Fprintln(w, "NAME\tKEY\tUPDATED\tBY\tSOURCE")
		for _, r := range rows {
			// THE AUTHOR, AND THE CREDENTIAL BESIDE IT where one made the
			// write: a row a person wrote through their machine token is
			// theirs, and saying which token is what tells it from one
			// they wrote themselves.
			source := string(r.Source)
			if r.WriteOnly {
				source += " (write-only)"
			}
			fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\n", r.Name, r.KeyID,
				r.UpdatedAt.Format(time.RFC3339),
				describeAuthor(r.UpdatedBy, r.OperatorID), source)
		}
		if err = w.Flush(); err != nil {
			return err
		}
	}
	if held.Keys.Total > 0 {
		// COUNTED, NEVER NAMED, and said at all because a rotation has to
		// move them: a listing that stayed silent about them would read
		// as a store holding nothing else.
		fmt.Fprintf(stdout, "\nand %d of the engine's own keys (the identity "+
			"estate's), which no command reads or writes and a rekey moves\n",
			held.Keys.Total)
	}
	if held.Identity != nil {
		if values := total(held.Identity.People); values > 0 {
			fmt.Fprintf(stdout, "and %d personal values in the identity estate "+
				"(names, addresses, second factors), sealed under the same "+
				"keyring, which a rekey re-seals\n", values)
		}
	}
	return nil
}

// total sums a per-key count.
func total(byKey map[string]int) int {
	n := 0
	for _, count := range byKey {
		n += count
	}
	return n
}

func setSecret(ctx context.Context, sv *secretTarget, name, value string,
	valueGiven bool, stdout, stderr io.Writer,
) error {
	if !valueGiven {
		// STDIN IS THE DEFAULT, not the fallback: a secret passed as an
		// argument is in the shell history, in `ps` output, and in any
		// process listing a colleague runs while it is executing.
		fmt.Fprintf(stderr, "reading %s from stdin...\n", name)
		read, err := secretFromReader(os.Stdin)
		if err != nil {
			return fmt.Errorf("read %s from stdin: %w", name, err)
		}
		value = read
	}
	// THIS COMMAND'S OWN WORD, and no flag offers another: written directly
	// the row records `cli`, and a running node records its route's `api`.
	written, err := sv.Set(ctx, name, value, hostAuthor(), secrets.SourceCLI,
		time.Now().UTC())
	if err != nil {
		return err
	}
	// The NAME and nothing else. Confirming the value would undo the whole
	// reason it was read from stdin. The author is the one the ROW records,
	// and the credential beside it where one made the write.
	fmt.Fprintf(stdout, "stored %s (%d bytes) as %s\n", name, len(value),
		describeAuthor(written.Author.Name, written.Author.OperatorID))
	// SAID EVERY TIME, because which way it went is invisible afterwards and
	// decides who reads it when: an operator who cannot tell finds out when a
	// vendor rejects a credential a node has not picked up yet.
	fmt.Fprintf(stdout, "written to %s\n", sv.where)
	fmt.Fprintln(stdout, sv.writtenNote(written))
	return nil
}

// setSecrets stores several values as one write ([secretBackend.SetMany]),
// each read from in as a `NAME=value` line.
//
// FROM STDIN, AS NAMED LINES, never as arguments and never in the order the
// names were given: a value on argv lands in shell history, and a list read by
// position swaps two credentials silently when the order is wrong. Every name
// given has to arrive exactly once and nothing else may, so a file meant for
// another rotation is refused rather than half-applied. A value that holds a
// newline (a PEM key) is stored on its own, with `crewlet secrets set NAME`.
func setSecrets(ctx context.Context, sv *secretTarget, names []string, in io.Reader,
	stdout, stderr io.Writer) error {

	fmt.Fprintf(stderr, "reading %s from stdin, one NAME=value line each...\n",
		strings.Join(names, ", "))
	values, err := namedValuesFrom(in, names)
	if err != nil {
		return err
	}
	written, err := sv.SetMany(ctx, values, hostAuthor(), secrets.SourceCLI, time.Now().UTC(), false)
	if err != nil {
		return err
	}
	for _, name := range slices.Sorted(maps.Keys(values)) {
		fmt.Fprintf(stdout, "stored %s (%d bytes)\n", name, len(values[name]))
	}
	fmt.Fprintf(stdout, "written to %s\n", sv.where)
	fmt.Fprintln(stdout, sv.writtenNote(written))
	return nil
}

// namedValuesFrom reads one `NAME=value` line per name in names from r, and
// refuses anything else: a name given twice or not at all, a line naming one
// not asked for, a line with no `=`. Blank lines are skipped. Bounded as a
// single value is ([readPipedValue]), by every name's value at its longest.
func namedValuesFrom(r io.Reader, names []string) (map[string]string, error) {
	asked := map[string]bool{}
	for _, name := range names {
		if asked[name] {
			return nil, fmt.Errorf("secrets set names %s twice", name)
		}
		if err := secrets.CheckName(name); err != nil {
			return nil, err
		}
		asked[name] = true
	}
	most := int64(len(names)) * (secrets.MaxValueBytes + 1<<10)
	body, err := io.ReadAll(io.LimitReader(r, most+1))
	if err != nil {
		return nil, err
	}
	if int64(len(body)) > most {
		return nil, fmt.Errorf("%w: more than %d bytes arrived for %d names, so the rest "+
			"was not read", secrets.ErrValueTooLarge, most, len(names))
	}
	values := map[string]string{}
	for line := range strings.Lines(string(body)) {
		line = strings.TrimSuffix(line, "\n")
		if strings.TrimSpace(line) == "" {
			continue
		}
		name, value, ok := strings.Cut(line, "=")
		switch {
		case !ok:
			return nil, errors.New("a line on stdin is not NAME=value; nothing was stored")
		case !asked[name]:
			return nil, fmt.Errorf("stdin carries %s, which the command line does not "+
				"name; nothing was stored", name)
		}
		if _, twice := values[name]; twice {
			return nil, fmt.Errorf("stdin carries %s twice; nothing was stored", name)
		}
		if err := secrets.CheckValue(value); err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
		values[name] = value
	}
	for _, name := range names {
		if _, ok := values[name]; !ok {
			return nil, fmt.Errorf("stdin carries no %s=value line; nothing was stored", name)
		}
	}
	return values, nil
}

// writtenNote is who reads a value written this way, and when, said after
// every write of a value a running engine reads: through a node, what the
// node's re-activation did ([reloadNote]); on the store reached directly,
// [secretsStoppedNote].
//
// ONE ANSWER FOR EVERY COMMAND THAT WRITES ONE, because each of them leaves
// the same gap: `crewlet llm login -capture-token` and `-token-stdin`, and
// `crewlet llm export -secret-store`, once said only where the value went, and
// a running fleet kept signing in without the new token until something
// applied the company.
func (t *secretTarget) writtenNote(written storedSecret) string {
	if t.throughNode {
		return reloadNote(written.Reload)
	}
	return secretsStoppedNote
}

// removalNote is [secretTarget.writtenNote] for an unset: who stops resolving
// the removed value, and when. Through a node, what the node's re-activation
// did ([removalReloadNote]); on the store reached directly,
// [secretsStoppedRemovalNote].
func (t *secretTarget) removalNote(removed removedSecret) string {
	if t.throughNode {
		return removalReloadNote(removed.Reload)
	}
	return secretsStoppedRemovalNote
}

// secretsStoppedRemovalNote is [secretsStoppedNote] for an unset.
const secretsStoppedRemovalNote = "This node's engine starts without it; a node " +
	"already running on the same store stops resolving it at its next configuration " +
	"apply, and POST /config/reload to it re-activates the current revision now."

// secretsUnreadNote is a write through a node of a value nothing the running
// company reads: nothing was re-activated, because nothing that runs changes.
const secretsUnreadNote = "Nothing the running company reads names it, so nothing " +
	"was re-activated; a revision that names it reads it when that revision applies."

// reloadNote is what a node's re-activation after a write did, as an operator
// reads it (ADR-0070): the revision and epoch the running fleet reads the value
// at, or why it was not re-activated and the gesture that does it once that is
// fixed. The value is sealed in every case.
func reloadNote(reload *configapi.Reloaded) string {
	switch {
	case reload == nil:
		return secretsUnreadNote
	case reload.Deferred:
		return "It is stored and not active yet: the running company reads it at the " +
			"next re-activation."
	case reload.Error == "":
		return fmt.Sprintf("The running fleet reads it now: the node re-activated the "+
			"company as revision %s, epoch %d.", reload.RevisionID, reload.Epoch)
	default:
		return fmt.Sprintf("It is stored and was NOT re-activated (%s): %s. POST "+
			"/config/reload to a node re-activates the current revision once that is fixed.",
			reload.Error, strings.TrimSuffix(reload.Detail, "."))
	}
}

// secretsUnreadRemovalNote is [secretsUnreadNote] for an unset: nothing the
// running company reads named the value, so nothing that runs changes, and a
// revision that names it resolves it from the environment.
const secretsUnreadRemovalNote = "Nothing the running company reads names it, so " +
	"nothing was re-activated; a revision that names it reads it from the environment " +
	"when that revision applies."

// removalReloadNote is [reloadNote] for an unset, which re-activates the
// revision that reads the name as a write does (ADR-0070): the revision and
// epoch the running fleet stopped resolving the value at, or why it was not
// re-activated, which leaves the running fleet resolving the removed value
// until a re-activation succeeds. The row is gone in every case.
func removalReloadNote(reload *configapi.Reloaded) string {
	switch {
	case reload == nil:
		return secretsUnreadRemovalNote
	case reload.Deferred:
		return "It is removed, and the running company goes on resolving it until the " +
			"next re-activation."
	case reload.Error == "":
		return fmt.Sprintf("The running fleet stopped resolving it: the node "+
			"re-activated the company as revision %s, epoch %d.", reload.RevisionID,
			reload.Epoch)
	default:
		return fmt.Sprintf("It is removed and was NOT re-activated (%s): %s. The "+
			"running fleet goes on resolving it until a re-activation succeeds; POST "+
			"/config/reload to a node re-activates the current revision once that is fixed.",
			reload.Error, strings.TrimSuffix(reload.Detail, "."))
	}
}

// secretsStoppedNote is who reads a value written while this node's engine was
// stopped, and when.
//
// The store is the fleet's, so the value is there for every node at once —
// but each reads it through the snapshot it takes at an apply: this node's
// engine when it starts, and a node already running on the same store (an
// external broker's fleet) at its next apply. Said, because an operator who
// rotated a key and saw a running peer go on using the old one would
// conclude the write failed.
const secretsStoppedNote = "This node's engine reads it when it starts; a node " +
	"already running on the same store reads it at its next configuration " +
	"apply, and POST /config/reload to it re-activates the current revision now."

// getSecret is the ONLY command that prints a value, and it is break-glass.
//
// It is refused without an explicit flag, before any store is routed
// ([secretsCallError]), because the common need is "is X set and when did it
// change", which the listing answers without putting a credential into a terminal,
// scrollback and screen-share. The node route it reads through is gated the same
// way by ?reveal=true; its other value route, POST /secrets/reveal, is a POST no
// crawl can make.
//
// The access is LOGGED BY NAME, here and in a running node, against the operator
// its guard authenticated: a break-glass read with no trace is indistinguishable
// from exfiltration, and logging the value would be the leak.
func getSecret(ctx context.Context, sv *secretTarget, name string, stdout io.Writer) error {
	value, err := sv.Get(ctx, name)
	if err != nil {
		return err
	}
	logging.Get("cli").Warn("secret_revealed", "name", name, "operator", currentOperator())
	// NO TRAILING NEWLINE and no decoration: this is what gets piped into
	// another command, and a newline would be part of the token.
	_, err = io.WriteString(stdout, value)
	return err
}

// unsetSecret removes a secret, and says which store it reached and who stops
// resolving the value when: the two lines a write prints ([setSecret]),
// because a removal is as invisible afterwards. The engine resolves a `${VAR}`
// through the snapshot its last apply took, so a value removed from a running
// fleet goes on being used until the next apply, and an unset that said only
// "removed" read as one that failed.
func unsetSecret(ctx context.Context, sv *secretTarget, name string, stdout io.Writer) error {
	removed, err := sv.Unset(ctx, name)
	if err != nil {
		return err
	}
	if !removed.Removed {
		fmt.Fprintf(stdout, "%s was not set in %s\n", name, sv.where)
		return nil
	}
	fmt.Fprintf(stdout, "removed %s\n", name)
	fmt.Fprintf(stdout, "written to %s\n", sv.where)
	fmt.Fprintln(stdout, sv.removalNote(removed))
	return nil
}

// rekeySecrets re-seals what sv holds under active, the run's Tier A
// `secrets.active_key_id` ([secretsBootstrap]), or with dryRun reports what it
// would re-seal.
func rekeySecrets(ctx context.Context, sv *secretTarget, active string,
	dryRun bool, stdout io.Writer,
) error {
	if dryRun {
		// LISTED FROM THE KEY ID COLUMN, which is denormalised out of the
		// envelope for exactly this: reporting what a rekey would touch
		// must not decrypt anything, or the dry run is a bigger exposure
		// than the pass it is previewing.
		inventory, err := sv.Inventory(ctx)
		if err != nil {
			return err
		}
		held := inventory.Held
		stale := 0
		for _, r := range inventory.Rows {
			if r.KeyID == active {
				continue
			}
			stale++
			fmt.Fprintf(stdout, "  %s (sealed under %s)\n", r.Name, r.KeyID)
		}
		// AND WHAT NO COMMAND NAMES, counted: a dry run that said "nothing
		// to do" while the address index's key or every person's name was
		// still under the old key would be the reading an operator retires
		// that key on.
		engineStale := held.Keys.StaleUnder(active)
		if engineStale > 0 {
			fmt.Fprintf(stdout, "  %d of the engine's own keys (sealed under "+
				"another key)\n", engineStale)
		}
		identityStale := 0
		if held.Identity != nil {
			identityStale = held.Identity.Outside(active)
			if identityStale > 0 {
				fmt.Fprintf(stdout, "  %d personal values in the identity estate "+
					"(sealed under another key)\n", identityStale)
			}
		}
		accessStale := 0
		if held.Access != nil {
			accessStale = held.Access.Outside(active)
			if accessStale > 0 {
				fmt.Fprintf(stdout, "  %d recorded SSH commands (sealed under another key)\n", accessStale)
			}
		}
		waitOut(stdout, held, active)
		if stale == 0 && engineStale == 0 && identityStale == 0 && accessStale == 0 {
			fmt.Fprintf(stdout, "every secret is already sealed under %s\n", active)
			noIdentityHere(stdout, sv, held.Identity == nil)
			return nil
		}
		fmt.Fprintf(stdout, "%d secrets, %d engine keys, %d personal values and %d SSH commands "+
			"would be re-sealed under %s\n", stale, engineStale, identityStale, accessStale, active)
		noIdentityHere(stdout, sv, held.Identity == nil)
		return nil
	}
	rekeyed, err := sv.Rekey(ctx, active)
	if err != nil {
		return err
	}
	identityMoved, accessMoved := 0, 0
	if rekeyed.Identity != nil {
		identityMoved = rekeyed.Identity.Values
	}
	if rekeyed.Access != nil {
		accessMoved = rekeyed.Access.Commands
	}
	if len(rekeyed.Moved) == 0 && rekeyed.EngineKeys == 0 && identityMoved == 0 && accessMoved == 0 {
		fmt.Fprintf(stdout, "every secret is already sealed under %s\n", active)
	} else {
		// THE NAMES, not a count: a pass that moved 12 of 13 rows raises
		// a question a number cannot answer, and this is the last chance
		// to see which rows are now safe to retire the old key over. The
		// engine's own keys and the identity estate's values are the
		// exception, counted for the listing's reason.
		fmt.Fprintf(stdout, "re-sealed %d secrets under %s:\n", len(rekeyed.Moved), active)
		for _, name := range rekeyed.Moved {
			fmt.Fprintf(stdout, "  %s\n", name)
		}
		if rekeyed.EngineKeys > 0 {
			fmt.Fprintf(stdout, "and %d of the engine's own keys\n", rekeyed.EngineKeys)
		}
		if identityMoved > 0 {
			fmt.Fprintf(stdout, "and %d personal values of %d people in the "+
				"identity estate\n", identityMoved, rekeyed.Identity.People)
		}
		if accessMoved > 0 {
			fmt.Fprintf(stdout, "and %d recorded SSH commands\n", accessMoved)
		}
	}
	noIdentityHere(stdout, sv, rekeyed.Identity == nil)
	// AND WHAT A REKEY CANNOT MOVE, read after it: the answer the operator
	// drops the old key on has to include it.
	inventory, err := sv.Inventory(ctx)
	if err != nil {
		return err
	}
	waitOut(stdout, inventory.Held, active)
	return nil
}

// waitOut says what is still sealed under another key that no rekey moves,
// and so keeps the old key on the ring until it is gone: live invitations,
// because only a re-issue could carry the address again and its own claim
// refuses one while the invitation is open, the Dashboard Assistant's
// conversations, which leave only with their retention, and the seats'
// executor sessions, which leave with their rows.
func waitOut(stdout io.Writer, held engineHeld, active string) {
	if held.Assistant != nil {
		if n := held.Assistant.Outside(active); n > 0 {
			fmt.Fprintf(stdout, "%d values in Ask Crewlet conversations are "+
				"sealed under another key and are not re-sealed: keep that key on the "+
				"ring until none is left (a conversation leaves once it is untouched "+
				"for 30 days, or when its owner clears it)\n", n)
		}
	}
	if held.Executor != nil {
		if n := held.Executor.Outside(active); n > 0 {
			fmt.Fprintf(stdout, "%d executor sessions are sealed under another key "+
				"and are not re-sealed: keep that key on the ring until none is left "+
				"(a session leaves when a later turn of its conversation ends, when "+
				"its seat's budget releases it, or once it is untouched for "+
				"turn_engine.conversation_session.retention_days); dropped sooner, "+
				"each reads as no session and its next turn starts fresh\n", n)
		}
	}
	if held.Identity == nil {
		return
	}
	if n := held.Identity.InvitationsOutside(active); n > 0 {
		fmt.Fprintf(stdout, "%d outstanding invitations are sealed under another "+
			"key and are not re-sealed: keep that key on the ring until each is "+
			"redeemed or expires (at most %s after it was issued)\n",
			n, credential.EnrolmentLinkLifetime)
	}
}

// noIdentityHere says that a rotation through this backend did not reach the
// identity estate, where it could not: the store reached directly holds none —
// the estate's values are re-sealed by the engine that holds it, through its
// own log — and a running node answering `identity: null` served its /secrets
// without one, which is never a node `crewlet run` builds (it holds the estate
// from boot, company or none) but an answer the wire can carry. SAID, because
// the silence reads as an estate with nothing to move.
func noIdentityHere(stdout io.Writer, sv *secretTarget, absent bool) {
	if !absent {
		return
	}
	if sv.throughNode {
		fmt.Fprintln(stdout, "the node answered with no identity estate, so no "+
			"person's values were counted or re-sealed through it")
		return
	}
	fmt.Fprintln(stdout, "the identity estate's values are re-sealed by the "+
		"engine that holds the estate, and this node's is stopped: run the "+
		"rekey again through a running node to re-seal every person's values")
}

// vaultLogin is `crewlet secrets vault-login`: it logs in as the keyring's
// role with token_file and leaves the Vault token in handoff_file for the
// engine's next start, printing where and for how long, never the token.
func vaultLogin(bootstrapPath string, stray []string, stdout io.Writer) error {
	if len(stray) > 0 {
		return errors.New("secrets vault-login takes no positional arguments")
	}
	boot, err := loadBootstrapForStore(bootstrapPath)
	if err != nil {
		return err
	}
	lease, err := boot.Secrets.HandOffVaultToken(context.Background())
	if err != nil {
		return err
	}
	v := boot.Secrets.Vault
	fmt.Fprintf(stdout, "handed a Vault token for role %q over at %s, living %s: the engine's next start takes it\n",
		v.Role, v.HandoffFile, lease)
	return nil
}

// exitKeyringDiffers ends a vault-check whose wrapped keyring opened and does
// not hold the keys it is to replace: a verdict, told apart from a check that
// could not run (status 1), which may pass once Vault answers.
const exitKeyringDiffers = 3

// vaultCheck is `crewlet secrets vault-check`: the keyring nextPath keeps in
// Vault must open to exactly the keys againstPath holds in the file
// ([config.Secrets.CheckVaultAgainst]). It prints no key, token or ciphertext.
func vaultCheck(nextPath, againstPath string, stray []string, stdout io.Writer) error {
	if len(stray) > 0 {
		return errors.New("secrets vault-check takes no positional arguments")
	}
	if againstPath == "" {
		return errors.New("secrets vault-check needs -against: the Tier A holding the keyring the one in Vault replaces")
	}
	next, err := loadBootstrapForStore(nextPath)
	if err != nil {
		return err
	}
	held, err := loadBootstrapForStore(againstPath)
	if err != nil {
		return fmt.Errorf("-against: %w", err)
	}
	matched, err := next.Secrets.CheckVaultAgainst(context.Background(), &held.Secrets)
	if errors.Is(err, config.ErrKeyringDiffers) {
		return &exitError{code: exitKeyringDiffers, err: err}
	}
	if err != nil {
		return err
	}
	fmt.Fprintf(stdout, "the keyring %s keeps in Vault opens as role %q to the same %d key(s) %s holds, %q active: "+
		"the engine can start from it\n", nextPath, next.Secrets.Vault.Role, matched, againstPath, next.Secrets.ActiveKeyID)
	return nil
}

// generateKey prints one fresh keyring key.
//
// BASE64 of 32 raw bytes, which is the form the config's `material` field
// takes — so the output is pasteable rather than something to convert.
func generateKey(keyID string, rest []string, stdout, stderr io.Writer) error {
	if len(rest) > 0 {
		fmt.Fprintln(stderr, "usage: crewlet secrets keygen [-key-id ID]")
		return errors.New("secrets keygen takes no positional arguments")
	}
	if strings.TrimSpace(keyID) == "" {
		return errors.New("secrets keygen needs a key id")
	}
	key, err := secrets.GenerateKey()
	if err != nil {
		return fmt.Errorf("generate key: %w", err)
	}
	material := secrets.EncodeKey(key)
	// THE SNIPPET REFERENCES A VARIABLE rather than inlining the key,
	// because config.yaml is the file people commit. Pasting a raw key
	// into it is the single most likely way this key ends up in a
	// repository, and the shape that avoids it should be the one handed
	// over rather than one an operator has to know to write.
	fmt.Fprintf(stdout, `%s

Add this to your Tier A config, and export the key rather than inlining it:

secrets:
  active_key_id: %s
  keys:
    - id: %s
      material: "${%s}"

  export %s=%s

Key generation is always explicit: a silently generated key that nobody
captured makes every encrypted row unrecoverable. Keep the id stable across
restarts: it is stamped into every envelope this key seals, and only a
rotation should introduce a new one.
`, material, keyID, keyID, keyEnvVar(keyID), keyEnvVar(keyID), material)
	return nil
}

// defaultKeyID is the id a generated key is installed under.
//
// A NAME, not a timestamp or a uuid: it is stamped into every envelope the
// key seals and an operator reads it in a listing to see which rows are
// stale, so it has to be something a person recognises.
const defaultKeyID = "key-1"

// keyEnvVar is the variable the generated snippet reads the key from.
//
// CREWLET_SECRET_KEY_<ID>, the name every document and example uses for a
// keyring key. The snippet printed CREWLET_SECRET_<ID> while the docs told an
// operator to export CREWLET_SECRET_KEY_<ID>, so following the page beside the
// command's own output exported a variable the pasted config never read, and
// the node refused to open its sealed revision naming a variable that was
// "set".
func keyEnvVar(keyID string) string {
	upper := strings.ToUpper(keyID)
	upper = strings.ReplaceAll(upper, "-", "_")
	upper = strings.ReplaceAll(upper, ".", "_")
	return "CREWLET_SECRET_KEY_" + upper
}

// hostAuthor is who a command run on this host records as a row's author: the
// shell's account, of the operator kind, and NO credential — none made the
// write. A write through a running node is attributed by the node instead.
func hostAuthor() secrets.Author {
	return secrets.Author{Name: currentOperator(), Kind: string(iam.ActorOperator)}
}

// hostAuthorFits refuses an author a written-directly row could not keep
// ([fleetsecrets.CheckAuthor]), naming the variable it was read from: the
// store's own refusal names neither the variable nor its remedy.
func hostAuthorFits(by secrets.Author) error {
	err := fleetsecrets.CheckAuthor(by)
	if err == nil {
		return nil
	}
	_, from := hostOperator()
	return fmt.Errorf("%w\n\nWritten with the engine stopped, a row records this host's "+
		"account as its author, read here from $%s: set CREWLET_OPERATOR to a name "+
		"of at most %d bytes and re-run", err, from, iam.MaxLogin)
}

// hostActor is [hostAuthor] for a configuration revision.
func hostActor() iam.Actor {
	return iam.Actor{Name: currentOperator(), Kind: iam.ActorOperator}
}

// describeAuthor renders a recorded author for a line an operator reads: the
// name, and the credential beside it when one made the write and it is not
// the name itself — a Tier A token's is.
func describeAuthor(name, operatorID string) string {
	if operatorID == "" || operatorID == name {
		return name
	}
	return name + " (through " + operatorID + ")"
}

// currentOperator names who wrote a row, for the provenance column.
//
// Best effort by design: it answers "where did this credential come from"
// months later, and an unattributed row is far better than refusing the
// write because the environment named nobody.
func currentOperator() string {
	name, _ := hostOperator()
	return name
}

// hostOperator is [currentOperator] and the variable it was read from, empty
// for the "unknown" no variable named.
func hostOperator() (name, from string) {
	for _, key := range []string{"CREWLET_OPERATOR", "USER", "LOGNAME"} {
		if v := strings.TrimSpace(os.Getenv(key)); v != "" {
			return v, key
		}
	}
	return "unknown", ""
}

// secretFromReader reads a piped secret.
//
// ONE trailing newline is stripped and no more, because `echo secret | ...`
// is how this is used: a token carrying a newline fails at the vendor with a
// 401 that names neither the newline nor this command. Stripping MORE would
// be wrong in the other direction — a secret may legitimately end in
// whitespace, and silently altering it is a failure nobody can see.
//
// A VALUE LONGER THAN ANY STORE KEEPS is refused here, before the rest of it
// is read: see [readPipedValue].
func secretFromReader(r io.Reader) (string, error) {
	body, err := readPipedValue(r)
	if err != nil {
		return "", err
	}
	value := strings.TrimSuffix(body, "\n")
	if err := secrets.CheckValue(value); err != nil {
		return "", err
	}
	return value, nil
}

// readPipedValue reads a value piped to a command to be stored, and refuses —
// without reading the rest — one longer than [secrets.MaxValueBytes] and the
// one trailing newline a pipe adds.
//
// BOUNDED, because what arrives on a pipe is whatever the operator pointed at
// it: `crewlet secrets set X < backup.tar` would otherwise be read whole into
// memory only for the store to refuse it, and a stream that never ends would
// never be refused at all. Every store refuses such a value anyway
// ([secrets.CheckValue]); this is where the command that read it stops.
func readPipedValue(r io.Reader) (string, error) {
	const most = secrets.MaxValueBytes + 1
	body, err := io.ReadAll(io.LimitReader(r, most+1))
	if err != nil {
		return "", err
	}
	if len(body) > most {
		return "", fmt.Errorf("%w: more than %d bytes arrived, so the rest was "+
			"not read; a value is at most %d (%d KiB)", secrets.ErrValueTooLarge,
			most, secrets.MaxValueBytes, secrets.MaxValueBytes>>10)
	}
	return string(body), nil
}

// nonEmpty wraps a peeled positional as a slice, empty when there was none.
func nonEmpty(s string) []string {
	if s == "" {
		return nil
	}
	return []string{s}
}
