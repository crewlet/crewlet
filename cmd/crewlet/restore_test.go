package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nats-io/nats.go"
	natsjs "github.com/nats-io/nats.go/jetstream"

	"github.com/crewlet/crewlet/internal/backup"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/doclet"
	"github.com/crewlet/crewlet/internal/email"
	"github.com/crewlet/crewlet/internal/engine"
	"github.com/crewlet/crewlet/internal/objstore/s3obj"
	"github.com/crewlet/crewlet/internal/objstore/s3obj/s3fake"
	"github.com/crewlet/crewlet/internal/queue/jetstream"
	"github.com/crewlet/crewlet/internal/queue/jetstream/brokertest"
	"github.com/crewlet/crewlet/internal/statelog"
	"github.com/crewlet/crewlet/internal/store"
)

// takeTestBackup boots a node, takes a backup of it into a new directory under
// root, stops the node, and answers the directory, its manifest and the node's
// Tier A.
func takeTestBackup(t *testing.T, root string) (string, backup.Manifest, *config.Bootstrap) {
	t.Helper()
	boot := bootstrapFor(t, 0)
	dir, m := backUpAndStop(t, testEngineWith(t, engine.Options{Bootstrap: boot}), root)
	return dir, m, boot
}

// backUpAndStop takes a backup of e into a new directory under root and stops e.
func backUpAndStop(t *testing.T, e *engine.Engine, root string) (string, backup.Manifest) {
	t.Helper()
	dir := filepath.Join(root, "nightly")
	m, err := e.Backups().Take(t.Context(), dir)
	if err != nil {
		t.Fatalf("take a backup: %v", err)
	}
	e.Stop(context.Background())
	return dir, m
}

// freshNodeConfig writes the Tier A of a node that has never run, named nodeID
// and holding from's keyring: its store and broker directories name nothing yet.
func freshNodeConfig(t *testing.T, nodeID string, from *config.Bootstrap) (path, storePath string) {
	t.Helper()
	dir := brokertest.TempDir(t)
	storePath = filepath.Join(dir, "crewlet.db")
	var keys strings.Builder
	fmt.Fprintf(&keys, "secrets:\n  active_key_id: %s\n  keys:\n", from.Secrets.ActiveKeyID)
	for _, k := range from.Secrets.Keys {
		fmt.Fprintf(&keys, "    - {id: %s, material: %q}\n", k.ID, k.Material)
	}
	body := fmt.Sprintf("node:\n  id: %s\nstore:\n  path: %s\n", nodeID, storePath) +
		fixtureStream(dir) + keys.String()
	path = filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatalf("write the config: %v", err)
	}
	return path, storePath
}

// `crewlet restore` NAMES WHAT IT NEEDS: the backup to restore, or that the ones in the
// bucket are to be listed, which restores nothing and so takes none of its flags.
func TestRestoreNeedsTheBackupDirectory(t *testing.T) {
	t.Parallel()
	cfg, _ := freshNodeConfig(t, "restored", bootstrapFor(t, 0))
	_, stderr, err := cli(t, "restore", cfg)
	if err == nil || !strings.Contains(err.Error(), "-from") || !strings.Contains(stderr, "usage:") {
		t.Fatalf("restore with no backup = %v (%q), want a refusal naming -from", err, stderr)
	}
	for _, args := range [][]string{{"-list", "-from", "/var/backups/one"}, {"-list", "-force"},
		{"-from", "/var/backups/one", "-node", "node-a"}} {
		if _, _, err := cli(t, append([]string{"restore", cfg}, args...)...); err == nil ||
			!strings.Contains(err.Error(), "-list") {
			t.Errorf("restore %v = %v, want it refused, naming -list", args, err)
		}
	}
	for _, args := range [][]string{{"-from", "/var/backups/one"}, {"-list"}, {"-node", "node-a"}, {"-dry-run"}, {"-force"}, {"-rename-node"}} {
		if _, _, err := cli(t, append([]string{"restore", cfg, "-serve"}, args...)...); err == nil || !strings.Contains(err.Error(), "-serve goes with nothing else") {
			t.Errorf("restore -serve %v = %v, want it refused, naming -serve", args, err)
		}
	}
	if _, _, err := cli(t, "restore", cfg, "-list"); !errors.Is(err, engine.ErrNoCopy) ||
		!strings.Contains(err.Error(), "backup.offsite.s3") {
		t.Errorf("restore -list on a node with no bucket = %v, want it to name the setting", err)
	}
}

// A NODE IS PUT BACK FROM ITS BUCKET with its configuration and its keyring alone: the
// copies there are listed by the address that restores one, and what is fetched is gone
// once the node is restored, and named while it is not.
func TestRestoreFromABucketByTheAddressItLists(t *testing.T) {
	t.Parallel()
	dir, m, boot := takeTestBackup(t, t.TempDir())
	srv := s3fake.Start(t, "acme-backups")
	bucket, err := s3obj.Open(t.Context(), s3obj.Config{Endpoint: srv.URL, Region: "us-east-1", Bucket: srv.Bucket(),
		Prefix: "crewlet/" + m.NodeID + "/", PathStyle: true, AccessKeyID: "AKIAEXAMPLE",
		SecretAccessKey: "example-secret"})
	if err != nil {
		t.Fatal(err)
	}
	const name = "20261201T060000.000000000Z"
	offsite := backup.NewOffsite(bucket)
	sent, err := offsite.Send(t.Context(), dir, name)
	if err == nil {
		err = offsite.Finish(t.Context(), sent)
	}
	if err != nil {
		t.Fatal(err)
	}
	cfg, storePath := freshNodeConfig(t, m.NodeID, boot)
	body, err := os.ReadFile(cfg)
	if err != nil {
		t.Fatal(err)
	}
	body = fmt.Appendf(body, "backup:\n  offsite:\n    s3: {endpoint: %q, region: us-east-1, bucket: %s, "+
		"prefix: crewlet/, path_style: true, access_key_id: AKIAEXAMPLE, secret_access_key: example-secret}\n",
		srv.URL, srv.Bucket())
	if err := os.WriteFile(cfg, body, 0o600); err != nil {
		t.Fatal(err)
	}

	address := "s3://acme-backups/crewlet/" + m.NodeID + "/" + name
	for _, args := range [][]string{{"-list"}, {"-list", "-node", m.NodeID}} {
		stdout, _, err := cli(t, append([]string{"restore", cfg}, args...)...)
		if err != nil || !strings.Contains(stdout, address) || !strings.Contains(stdout, "2026-12-01T06:00:00Z") {
			t.Errorf("restore %v prints %q (%v), want %s and when it was taken", args, stdout, err, address)
		}
	}
	if stdout, _, err := cli(t, "restore", cfg, "-list", "-node", "node-z"); err != nil ||
		!strings.Contains(stdout, "no finished backup") {
		t.Errorf("the list of a node with none prints %q (%v)", stdout, err)
	}

	fetched := filepath.Join(filepath.Dir(storePath), "restoring", m.NodeID+"-"+name)
	stdout, _, err := cli(t, "restore", cfg, "-from", address, "-dry-run")
	if err != nil || !strings.Contains(stdout, "The backup verifies") || !strings.Contains(stdout, fetched) {
		t.Fatalf("the dry run prints %q (%v), want it to verify and to name %s", stdout, err, fetched)
	}
	if _, err := os.Stat(storePath); !os.IsNotExist(err) {
		t.Fatalf("the dry run wrote %s (%v)", storePath, err)
	}
	if stdout, _, err = cli(t, "restore", cfg, "-from", address); err != nil ||
		!strings.Contains(stdout, "Restored "+address) || strings.Contains(stdout, "crewlet email") {
		t.Fatalf("the restore of a company without an email prints %q (%v)", stdout, err)
	}
	if _, err := os.Stat(storePath); err != nil {
		t.Errorf("the restore put no store file at %s: %v", storePath, err)
	}
	if _, err := os.Stat(fetched); !os.IsNotExist(err) {
		t.Errorf("what was fetched is still at %s (%v)", fetched, err)
	}
}

// takeEmail has e's book take a, and asks again while the node can't for now, as
// whoever brings an email does. On a busy machine what it asks first may not
// answer in time, and a heartbeat that could not look at the log of emails has
// it refuse them all for up to half a minute. Any other answer is the case's to
// judge.
func takeEmail(t *testing.T, e *engine.Engine, a email.Arrival) (s email.Standing, err error) {
	t.Helper()
	book, err := e.EmailBook()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), drainProbeBudget)
	defer cancel()
	if never := awaitUntil(ctx, "the node never took the email", func(ctx context.Context) (bool, string) {
		s, err = book.Take(ctx, a)
		write, unwritten := errors.AsType[*statelog.Unavailable](err)
		read, unread := errors.AsType[*statelog.Refused](err)
		later := unwritten && write.Reason.Retryable() || unread && read.Code.Retryable() ||
			errors.Is(err, context.DeadlineExceeded)
		return !later, fmt.Sprint(err)
	}, func() string { return "nothing" }); never != nil {
		t.Fatal(never)
	}
	return s, err
}

// `crewlet restore` VERIFIES, THEN RESTORES, THEN REFUSES TO RESTORE AGAIN: the
// dry run reports and writes nothing, the restore puts the store back and says
// what to do next, of the agents' email too where the backup holds any, and a
// second restore onto the node it filled is refused, naming -force.
func TestRestoreDryRunsRestoresAndRefusesANodeThatHoldsACompany(t *testing.T) {
	t.Parallel()
	company, err := config.ParseCompany([]byte(companyYAML + "\nemail: {domain: agents.example.com}\n"))
	if err != nil {
		t.Fatal(err)
	}
	boot := bootstrapFor(t, 0)
	e := testEngineWith(t, engine.Options{Bootstrap: boot, Company: company})
	if s, err := takeEmail(t, e, email.Arrival{Kind: email.KindMail, Rule: "blocked",
		To: []email.Target{{Agent: "ceo"}}}); err != nil || s.State != email.StateRefused {
		t.Fatalf("the premise: an email stands %+v, %v", s, err)
	}
	dir, m := backUpAndStop(t, e, t.TempDir())
	cfg, storePath := freshNodeConfig(t, m.NodeID, boot)

	stdout, _, err := cli(t, "restore", cfg, "-from", dir, "-dry-run")
	if err != nil {
		t.Fatalf("restore -dry-run: %v", err)
	}
	for _, want := range []string{"verified store (node)", "verified store (replicated)",
		fmt.Sprintf("verified %d stream snapshots", len(m.Streams)), "The backup verifies"} {
		if !strings.Contains(stdout, want) {
			t.Errorf("the dry run never says %q:\n%s", want, stdout)
		}
	}
	if _, err := os.Stat(storePath); !os.IsNotExist(err) {
		t.Fatalf("the dry run wrote %s (%v)", storePath, err)
	}

	stdout, _, err = cli(t, "restore", cfg, "-from", dir)
	if err != nil {
		t.Fatalf("restore: %v", err)
	}
	for _, want := range []string{"restored store (node)", "restored stream", "Restored",
		"crewlet iam invalidate-all", "stopped the company's email", "`crewlet email status` says why"} {
		if !strings.Contains(stdout, want) {
			t.Errorf("the restore never says %q:\n%s", want, stdout)
		}
	}
	if _, err := os.Stat(storePath); err != nil {
		t.Fatalf("the restore put no store file at %s: %v", storePath, err)
	}

	_, _, err = cli(t, "restore", cfg, "-from", dir)
	if err == nil || !strings.Contains(err.Error(), "-force") {
		t.Fatalf("a second restore onto the node = %v, want a refusal naming -force", err)
	}
}

// `crewlet restore` REFUSES A NODE IT DOES NOT FIT, before writing anything: one
// named otherwise than the backed-up node (unless -rename-node), one whose
// keyring lacks a key the backed-up node held, and one holding other material
// under that key's id.
func TestRestoreRefusesAnotherNodeIdAndAMissingKey(t *testing.T) {
	t.Parallel()
	dir, m, boot := takeTestBackup(t, t.TempDir())

	renamed, storePath := freshNodeConfig(t, "another-node", boot)
	_, _, err := cli(t, "restore", renamed, "-from", dir)
	if !errors.Is(err, engine.ErrNodeRenamed) || !strings.Contains(err.Error(), "-rename-node") {
		t.Fatalf("restore onto another node id = %v, want ErrNodeRenamed naming -rename-node", err)
	}
	if _, statErr := os.Stat(filepath.Dir(storePath)); statErr != nil {
		t.Fatal(statErr)
	}
	if _, statErr := os.Stat(storePath); !os.IsNotExist(statErr) {
		t.Fatalf("a refused restore wrote %s", storePath)
	}
	if _, _, err = cli(t, "restore", renamed, "-from", dir, "-rename-node"); err != nil {
		t.Fatalf("restore -rename-node: %v", err)
	}

	other := bootstrapFor(t, 0)
	other.Secrets.ActiveKeyID = "other"
	other.Secrets.Keys[0].ID = "other"
	otherKeys, _ := freshNodeConfig(t, m.NodeID, other)
	if len(m.Keys) == 0 {
		t.Fatal("the manifest names no key, so this case shows nothing")
	}
	_, _, err = cli(t, "restore", otherKeys, "-from", dir, "-dry-run")
	if !errors.Is(err, engine.ErrKeyMissing) {
		t.Fatalf("a dry run onto a node lacking the backup's key = %v, want ErrKeyMissing", err)
	}

	// THE SAME ID OVER OTHER MATERIAL: the fingerprints differ.
	sameID, _ := freshNodeConfig(t, m.NodeID, bootstrapFor(t, 0))
	_, _, err = cli(t, "restore", sameID, "-from", dir, "-dry-run")
	if !errors.Is(err, engine.ErrKeyMissing) || !strings.Contains(err.Error(), "fingerprints differ") {
		t.Fatalf("a dry run onto a node holding other material under the backup's key id = %v, "+
			"want ErrKeyMissing saying the fingerprints differ", err)
	}
}

// THE DRY RUN LISTS A STREAM THE BACKUP DOES NOT NAME ONCE, saying what -force
// does with it: on the node's own broker, deletes it.
func TestRestoreDryRunListsALeftoverStreamOnce(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	dir, m, boot := takeTestBackup(t, t.TempDir())
	cfg, storePath := freshNodeConfig(t, m.NodeID, boot)
	if _, _, err := cli(t, "restore", cfg, "-from", dir); err != nil {
		t.Fatalf("restore: %v", err)
	}
	broker, err := jetstream.OpenCoordination(ctx, jetstream.Config{
		StoreDir: filepath.Join(filepath.Dir(storePath), "stream"), StoreMaxBytes: brokertest.StoreMaxBytes,
		ServerName: m.NodeID, Replicas: 1,
	})
	if err != nil {
		t.Fatalf("start the node's broker: %v", err)
	}
	_, err = broker.JetStream().CreateStream(ctx, natsjs.StreamConfig{Name: "ACME_STALE", Subjects: []string{"acme.stale.>"}})
	broker.Close()
	if err != nil {
		t.Fatalf("create a stream the backup does not name: %v", err)
	}

	stdout, _, err := cli(t, "restore", cfg, "-from", dir, "-dry-run", "-force")
	if err != nil {
		t.Fatalf("restore -dry-run -force: %v", err)
	}
	if want := "the backup does not name the stream ACME_STALE; -force deletes it"; strings.Count(stdout, want) != 1 ||
		strings.Count(stdout, "ACME_STALE") != 1 {
		t.Errorf("the dry run does not list ACME_STALE once as %q:\n%s", want, stdout)
	}
	if !strings.Contains(stdout, "replacing the stream "+m.Streams[0].Name) {
		t.Errorf("the dry run does not say it replaces the backup's streams:\n%s", stdout)
	}
}

// A NODE ALONE GETS ITS ROWS BACK FROM THE DATABASE OF ITS BACKUP, and from its logs what was written
// since, though they were trimmed to the backup (docs/guides/backup.md, "Putting back the database
// alone"). WHERE THEY WERE TRIMMED PAST IT THE NODE SAYS SO AND TAKES ON NO AGENT: records are missing
// between the two, whatever the log holds after them.
//
// Mutation: start without the backup's file, or read on over the gap.
func TestTheDatabaseOfABackupIsPutBackAlone(t *testing.T) {
	t.Parallel()
	t.Run("the logs begin right after it", func(t *testing.T) {
		t.Parallel()
		e := onTheBackupsDatabase(t, 1)
		writesPage(t, e, "Since") // It has caught up once it takes this one.
		listed, err := e.Pages().List(t.Context(), doclet.Filter{Container: "HOME"},
			statelog.Freshness{Level: statelog.ReadLinearizable})
		if err != nil {
			t.Fatal(err)
		}
		for _, want := range []string{"Before", "After", "Later", "Since"} {
			if !slices.ContainsFunc(listed.Pages, func(p doclet.Summary) bool { return p.Title == want }) {
				t.Errorf("the page %q is missing from %d", want, len(listed.Pages))
			}
		}
	})
	t.Run("a record between them is gone", func(t *testing.T) {
		t.Parallel()
		e := onTheBackupsDatabase(t, 2)
		eventually(t, "the node to say that the log was trimmed past its rows", testLives, func() bool {
			if e.StateLogHydrated(t.Context()) {
				t.Fatal("it takes on agents over rows that lack a record")
			}
			report, _ := e.RetentionReport(t.Context())
			return slices.ContainsFunc(report.Domains, func(d statelog.DomainReport) bool {
				return d.Domain == doclet.Domain{}.Name() && d.NotReady != nil &&
					d.NotReady.Code == string(statelog.RefuseBelowFloor) && strings.Contains(d.NotReady.Detail, "retention reanchor")
			})
		})
		var refused *statelog.Unavailable
		if _, err := e.PagesStore().Create(t.Context(), jane, doclet.NewPage{Container: "HOME", Title: "Since", Body: "a"}); !errors.As(err, &refused) ||
			refused.Reason != statelog.ReasonBelowFloor {
			t.Errorf("a page written over the gap = %v, want %s", err, statelog.ReasonBelowFloor)
		}
	})
}

// testLives says that a node which runs in the test itself is alive: it is while the test is.
func testLives() bool { return true }

// jane is a person who writes pages.
var jane = doclet.Actor{Handle: "jane", Kind: doclet.AuthorHuman}

// onTheBackupsDatabase is a node that was started again on the replicated database of its backup alone,
// its own put aside. Two pages were written since the backup, and the pages' log was trimmed to begin
// so many records after it.
func onTheBackupsDatabase(t *testing.T, after uint64) *engine.Engine {
	t.Helper()
	boot := bootstrapFor(t, 0)
	e := testEngineWith(t, engine.Options{Bootstrap: boot})
	writesPage(t, e, "Before")
	dir := filepath.Join(t.TempDir(), "nightly")
	if _, err := e.Backups().Take(t.Context(), dir); err != nil {
		t.Fatalf("take a backup: %v", err)
	}
	js, err := natsjs.New(e.Backends().Queue.(interface{ Conn() *nats.Conn }).Conn())
	if err != nil {
		t.Fatal(err)
	}
	stream, err := js.Stream(t.Context(), doclet.Domain{}.Stream().Name)
	if err != nil {
		t.Fatal(err)
	}
	first := stream.CachedInfo().State.LastSeq + after
	writesPage(t, e, "After")
	writesPage(t, e, "Later")
	if err = stream.Purge(t.Context(), natsjs.WithPurgeSequence(first)); err != nil {
		t.Fatal(err)
	}
	if now, err := stream.Info(t.Context()); err != nil || now.State.FirstSeq != first {
		t.Fatalf("the premise: the log = %+v, %v, want it to begin at %d", now, err, first)
	}
	e.Stop(context.Background())

	rows := store.ReplicatedPath(boot.Store.Path, boot.Store.ReplicatedPath)
	for _, beside := range []string{"", "-wal"} {
		if err := os.Rename(rows+beside, rows+".aside"+beside); err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
	}
	kept, err := os.ReadFile(filepath.Join(dir, "store-replicated.db"))
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(rows, kept, 0o600); err != nil {
		t.Fatal(err)
	}
	company, err := config.ParseCompany([]byte(companyYAML))
	if err != nil {
		t.Fatal(err)
	}
	again, err := engine.New(t.Context(), engine.Options{Bootstrap: boot, Company: company})
	if err != nil {
		t.Fatalf("start on the backup's database: %v", err)
	}
	t.Cleanup(func() { again.Stop(context.Background()) })
	return again
}

// writesPage writes a page titled title, once e takes one.
func writesPage(t *testing.T, e *engine.Engine, title string) {
	t.Helper()
	eventually(t, "a page to be written", testLives, func() bool {
		_, err := e.PagesStore().Create(t.Context(), jane, doclet.NewPage{Container: "HOME", Title: title, Body: "a"})
		return err == nil
	})
}

// ON A CLUSTER THAT SOMEBODY ELSE RUNS the restore doesn't know whether every copy is whole, and says so with what tells: nothing where each stream
// went in once, or none did.
//
// Mutation: say it of one copy.
func TestARestoreSaysWhichCopiesItDidNotSee(t *testing.T) {
	t.Parallel()
	for copies, want := range map[int]bool{0: false, 1: false, 2: true, 3: true} {
		if says := copiesElsewhere(copies); strings.Contains(says, "nats server request jetstream --all") != want {
			t.Errorf("of streams in %d copies it says %q, want how to compare them: %t", copies, says, want)
		}
	}
}

// THE SERVERS THAT A RESTORE LEAVES OUT ARE NAMED, and that they mustn't start as they are; nothing is said where there are none.
//
// Mutations: say it never; say it always.
func TestARestoreSaysWhichServersMustNotStartAgain(t *testing.T) {
	t.Parallel()
	if says := notToStart(nil); says != "" {
		t.Errorf("of a restore that leaves nobody out it says %q", says)
	}
	if says := notToStart([]string{"node-1", "node-2"}); !strings.Contains(says, `"node-1" and "node-2". Don't start any of these`) {
		t.Errorf("of two that are left out it says %q, want both by name and not to start them", says)
	}
}

// WHAT THE BACKUP DOESN'T LIST IS SAID TO BE UNCHECKED, by the name of its stream, and nothing where it lists everything.
//
// Mutations: say it never; say it always.
func TestARestoreSaysWhichMessagesItCouldNotCheck(t *testing.T) {
	t.Parallel()
	if says := unreadUnchecked(nil); says != "" {
		t.Errorf("of a backup that lists its messages it says %q", says)
	}
	if says := unreadUnchecked([]string{"CREWLET_AGENT"}); !strings.Contains(says, "Not checked") || !strings.Contains(says, "CREWLET_AGENT") {
		t.Errorf("of one that doesn't it says %q, want the stream and that it wasn't checked", says)
	}
}

// WITH ONE SERVER SILENT THE OTHERS START, AND WITH TWO NONE DOES: a stream may have two of its three copies there, and nothing is lost by
// doing the restore again as long as nobody has written.
//
// Mutations: start the others beside two that are silent; hold them back for one; don't name them.
func TestAfterARestoreTwoSilentServersKeepTheOthersFromStarting(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		silent []string
		start  bool
		says   []string
		not    string
	}{
		"none":  {start: true, says: []string{"Start each server's engine"}, not: "didn't say"},
		"one":   {silent: []string{"node-3"}, start: true, says: []string{`"node-3" didn't say`, "Start the engines of the others"}, not: "-force"},
		"two":   {silent: []string{"node-3", "node-4"}, says: []string{`"node-3" and "node-4" didn't say`, "Start no engine", "-serve", "-force"}, not: "Start each server's engine"},
		"three": {silent: []string{"a", "b", "c"}, says: []string{`"a", "b" and "c" didn't say`, "Start no engine"}, not: "Start each server's engine"},
	} {
		next, start := afterOnCluster(tc.silent)
		if start != tc.start || strings.Contains(next, tc.not) || !strings.HasSuffix(next, ".\n") {
			t.Errorf("%s: engines start: %t, want %t; it says %q, want nothing of %q", name, start, tc.start, next, tc.not)
		}
		for _, says := range tc.says {
			if !strings.Contains(next, says) {
				t.Errorf("%s: it says %q, want %q in it", name, next, says)
			}
		}
	}
}
