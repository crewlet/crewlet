package e2e

import (
	"crypto/rand"
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"net/url"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/backup"
	"github.com/crewlet/crewlet/internal/config"
	"github.com/crewlet/crewlet/internal/engine"
	"github.com/crewlet/crewlet/internal/gitlet"
	"github.com/crewlet/crewlet/internal/gitlet/gitlettest"
	"github.com/crewlet/crewlet/internal/gitlet/gitproc/gittest"
	"github.com/crewlet/crewlet/internal/objstore/s3obj/s3fake"
	"github.com/crewlet/crewlet/internal/queue/jetstream/brokertest"
	"github.com/crewlet/crewlet/internal/queue/topics"
)

// A NODE RESTORED FROM A BACKUP by `crewlet restore` (docs/guides/backup.md,
// "Restoring"): its two store files put back, its stream snapshots restored
// into its own broker, and the backup's objects written into a NEW, EMPTY
// bucket under the configured prefix. ONE node, because a restore runs on a
// stopped node and one data node holds the company's whole state; what a
// three-member restore would add is the cold start of a quorum, which the
// fleet cases already make.

// restoreNodeID is the restored node's id, the same before and after: the
// runbook keeps node identity, because a clustered member's replicas are
// placed by it.
const restoreNodeID = "restore-node"

// restoreBucket and restorePrefix are where the restored company keeps its
// files. A PREFIX, so the objects land "under the configured prefix" rather
// than at the bucket's root by luck.
const (
	restoreBucket = "code"
	restorePrefix = "nimbus/"
)

// s3Objects is the store.objects block for an s3fake at endpoint: the s3
// backend, path-style as MinIO and most gateways need, with placeholder keys —
// the fake checks no signature.
func s3Objects(endpoint string) config.StoreObjects {
	return config.StoreObjects{Backend: config.ObjectBackendS3, S3: config.S3Bucket{
		Endpoint: endpoint, Region: "us-east-1", Bucket: restoreBucket, Prefix: restorePrefix,
		PathStyle: true, AccessKeyID: "AKIAEXAMPLE", SecretAccessKey: "example-secret",
	}}
}

// restoreBoot is the restored node's Tier A on its files under dir and its
// bucket at endpoint: coordination on the broker, as every fleet runs it, so
// the backup carries the coordination buckets — the activation pointer, the
// sealed secrets, the object store's record — and the restore has to put them
// back; the developer's token beside the fixture's; and ring, the backed-up
// node's keyring.
//
// THE SAME RING BEFORE AND AFTER, because the runbook restores a node onto the
// keyring it was backed up under: every record on the restored logs is signed
// under it and the sealed secrets are sealed with it, so a node booted onto a
// ring of its own — which [withServingTierA] mints afresh for every node —
// refuses what it restored. Held after the harness's own, so it wins.
func restoreBoot(endpoint, dir string, ring keyring) func(*config.Bootstrap) {
	return func(b *config.Bootstrap) {
		b.Node.ID = restoreNodeID
		b.Coordination.Type = config.CoordinationEmbeddedKV
		b.Store.Path = filepath.Join(dir, "crewlet.db")
		brokertest.StoreIn(&b.Stream, filepath.Join(dir, "stream"))
		brokertest.GitletCacheIn(&b.Gitlet)
		b.Store.Objects = s3Objects(endpoint)
		ring.hold(b)
		withDevCredential(b)
	}
}

// takeBackup asks n for a backup into dir through POST /backup, as an
// operator takes one, and answers its manifest.
func takeBackup(t *testing.T, n *node, dir string) backup.Manifest {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost,
		n.server.URL+"/backup?dir="+url.QueryEscape(dir), nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := n.server.Client().Do(present(req))
	if err != nil {
		t.Fatalf("POST /backup: %v", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read the backup's answer: %v", err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("POST /backup answered %d: %s", resp.StatusCode, body)
	}
	var m backup.Manifest
	if err := json.Unmarshal(body, &m); err != nil {
		t.Fatalf("the backup's manifest: %v\n%s", err, body)
	}
	return m
}

// A RESTORED NODE SERVES EVERY REF WHOLE.
//
// A node restored from `crewlet backup` by `crewlet restore` (its store files,
// stream snapshots and the objects written into a new, empty bucket) answers a
// clone with every branch and the tag as before, a 2 MiB blob in its own pack
// included. Its cache starts empty, so a backup that lost a pack's row or
// object, or a restore whose code log no longer matched its rows, fails here.
func TestARestoredNodeServesEveryRefWhole(t *testing.T) {
	t.Parallel()
	// Every node this case boots hosts code: its git, held to the node floor.
	gittest.RequireNode(t)
	const repo = "restored"

	ring := fleetRing(t)
	fakeA := s3fake.Start(t, restoreBucket)
	a := startNode(t, nodeSpec{company: withCode(repo), boot: restoreBoot(fakeA.URL, brokertest.TempDir(t), ring)})
	awaitRepo(t, repo, gitlet.RepoStatusActive, a)

	// FOUR PUSHES, SO FOUR PACKS — one object each: three commits on main,
	// one carrying an incompressible blob so one pack is not trivially
	// small, then a branch with a commit of its own and an annotated tag
	// pushed together.
	// BOUND BEFORE THE PUSHES, because a push is a person's own and a token
	// bound to nobody fetches only. The restored node is only read from below,
	// which needs no binding.
	bindDev(t, a)
	dev := gitlettest.PersonWithToken(t, e2eDevToken)
	work := dev.Init()
	push := func(refspecs ...string) {
		t.Helper()
		pushed := dev.Push(t.Context(), work, gitURL(a, repo), refspecs...)
		if pushed.Err != nil {
			t.Fatalf("git push %v: %s", refspecs, pushed)
		}
	}
	dev.Commit(work, map[string]string{"README.md": "# restored\n"}, "first")
	push("main")
	big := make([]byte, 2<<20)
	if _, err := rand.Read(big); err != nil {
		t.Fatal(err)
	}
	second := dev.Commit(work, map[string]string{"assets/big.bin": string(big)}, "a large file")
	blob := strings.TrimSpace(dev.Git().Run(t, work, "rev-parse", second+":assets/big.bin"))
	push("main")
	third := dev.Commit(work, map[string]string{"README.md": "# restored\n\nthird\n"}, "third")
	push("main")
	dev.Git().Run(t, work, "checkout", "--quiet", "-b", "topic")
	dev.Commit(work, map[string]string{"TOPIC.md": "a topic\n"}, "on topic")
	dev.Git().Run(t, work, "tag", "-a", "v1", "-m", "release one", third)
	push("refs/heads/topic", "refs/tags/v1")
	want := map[int]map[string]string{}
	for _, v := range []int{0, 2} {
		want[v] = dev.LsRemote(gitURL(a, repo), v)
	}
	if want[2]["refs/tags/v1^{}"] != third || want[2]["refs/heads/topic"] == "" {
		t.Fatalf("the node backed up advertises %v, without the topic branch or the tag's "+
			"peeled line — the history this case restores is not the one it pushed", want[2])
	}

	backupDir := filepath.Join(t.TempDir(), "backup")
	manifest := takeBackup(t, a, backupDir)
	if manifest.Objects == nil || manifest.Objects.Objects != 4 {
		t.Fatalf("the backup carries %+v, want the four objects its four pushes stored",
			manifest.Objects)
	}
	if !slices.ContainsFunc(manifest.Streams, func(s backup.StreamArtifact) bool {
		return s.Name == topics.CodeLogStream
	}) {
		t.Fatalf("the backup holds no snapshot of %s, the log the restored rows are keyed to",
			topics.CodeLogStream)
	}
	a.stop()
	oldBucket := fakeA.Requests()

	restored := brokertest.TempDir(t)
	fakeB := s3fake.Start(t, restoreBucket)
	target := config.DefaultBootstrap()
	restoreBoot(fakeB.URL, restored, ring)(&target)
	report, err := engine.Restore(t.Context(), &target, engine.RestoreOptions{From: backupDir})
	if err != nil {
		t.Fatalf("crewlet restore: %v", err)
	}
	if report.Objects.Put != manifest.Objects.Objects || report.Objects.Held != 0 {
		t.Fatalf("the restore wrote %d objects into the empty bucket and found %d there, "+
			"want the backup's %d written", report.Objects.Put, report.Objects.Held,
			manifest.Objects.Objects)
	}
	// THE OLD STORE'S RECORD CAME BACK WITH THE STREAMS, and the restore
	// pointed it at the new bucket: kept, every node would refuse to boot
	// against the new one, naming the old.
	if old := s3Objects(fakeA.URL).Identity(); report.MovedObjectStore != old {
		t.Fatalf("the restore moved the object store record from %q, want the backed-up "+
			"node's %q", report.MovedObjectStore, old)
	}
	restoreGets, restoreHeads := fakeB.RequestsOf("GetObject"), fakeB.RequestsOf("HeadObject")
	b := startNode(t, nodeSpec{company: withCode(repo), boot: restoreBoot(fakeB.URL, restored, ring)})

	serves := func(n *node) {
		t.Helper()
		for _, v := range []int{0, 2} {
			if got := dev.LsRemote(gitURL(n, repo), v); !maps.Equal(got, want[v]) {
				t.Errorf("the restored node advertises %v under protocol %d, and the node backed "+
					"up advertised %v", got, v, want[v])
			}
		}
		clone := dev.Clone(gitURL(n, repo))
		dev.Git().Run(t, clone, "fsck", "--full", "--strict")
		size := strings.TrimSpace(dev.Git().Run(t, clone, "cat-file", "-s", blob))
		if size != strconv.Itoa(len(big)) {
			t.Errorf("the clone's large file is %s bytes, want %d", size, len(big))
		}
	}
	serves(b)
	// EVERY BYTE FROM THE NEW BUCKET, EACH ONCE: the restored node's cache
	// began empty, so it read each pack the clone holds from the bucket it
	// was pointed at — ONE GET A BUNDLE, with no HEAD before it, and none of
	// the requests after the first full round (the second advertisement,
	// the clone) reading a pack that round installed — and the old bucket
	// was asked nothing after its node stopped. EXACT, because a cold sync
	// is bound by its GETs at S3's first byte: one that asked twice a bundle
	// would serve the same clone at half the rate with nothing else failing.
	if gets := fakeB.RequestsOf("GetObject") - restoreGets; gets != manifest.Objects.Objects {
		t.Errorf("the restored node sent its bucket %d GETs serving %d packs from an empty "+
			"cache, want one a bundle", gets, manifest.Objects.Objects)
	}
	if heads := fakeB.RequestsOf("HeadObject") - restoreHeads; heads != 0 {
		t.Errorf("the restored node sent its bucket %d HEADs serving its packs, want none: "+
			"a pack's row already says what its one GET holds", heads)
	}
	if asked := fakeA.Requests() - oldBucket; asked != 0 {
		t.Errorf("the old bucket was sent %d requests after its node stopped", asked)
	}
	b.stop()

	// AND ONTO A NODE THAT KEEPS ITS FILES ON ITS OWN BROKER, as one does whose
	// file says nothing of a store: the restore puts them there, and neither
	// bucket is asked for one again.
	buckets, again := fakeA.Requests()+fakeB.Requests(), brokertest.TempDir(t)
	onBroker := func(b *config.Bootstrap) {
		restoreBoot("", again, ring)(b)
		b.Store.Objects = config.StoreObjects{}
	}
	target = config.DefaultBootstrap()
	onBroker(&target)
	report, err = engine.Restore(t.Context(), &target, engine.RestoreOptions{From: backupDir})
	if err != nil || report.Objects.Put != manifest.Objects.Objects || report.MovedObjectStore != s3Objects(fakeA.URL).Identity() {
		t.Fatalf("a restore onto the node's own broker = %v, with %+v of the backup's %d objects from %q", err,
			report.Objects, manifest.Objects.Objects, report.MovedObjectStore)
	}
	serves(startNode(t, nodeSpec{company: withCode(repo), boot: onBroker}))
	if asked := fakeA.Requests() + fakeB.Requests() - buckets; asked != 0 {
		t.Errorf("the buckets were sent %d requests once the files were on the node's own broker", asked)
	}
}
