package main

import (
	"cmp"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// backupNode is a node that answers POST /backup, recording what it was
// asked for.
type backupNode struct {
	server *httptest.Server
	asked  bool
	dir    string
	token  string
	answer map[string]any
	status int
}

func newBackupNode(t *testing.T) *backupNode {
	t.Helper()
	n := &backupNode{status: http.StatusOK}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /backup", func(w http.ResponseWriter, r *http.Request) {
		n.asked, n.dir = true, r.URL.Query().Get("dir")
		n.token = r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(n.status)
		body := n.answer
		if body == nil {
			body = map[string]any{
				"dir":         cmp.Or(n.dir, "/var/lib/crewlet/backups/node-0/one"),
				"taken_at":    "2026-08-30T12:00:00Z",
				"finished_at": "2026-08-30T12:00:02Z",
				"node_id":     "node-0",
				"stores": []map[string]any{
					{"estate": "node", "file": "store.db", "source": "/data/company.db",
						"bytes": 262144, "migrations": []string{"0001_events.sql"}},
					{"estate": "replicated", "file": "store-replicated.db",
						"source": "/data/crewlet-replicated.db", "bytes": 131072,
						"migrations": []string{"0001_tracker.sql", "0002_pages.sql"}},
				},
				"objects": map[string]any{"dir": "objects", "objects": 40, "bytes": 41943040,
					"lost": []map[string]any{{"object": "019a0000-0000-7000-8000-000000000001",
						"named_by": "ENG/reports/q3.csv"}}},
				"positions_unread": []string{"node-3"},
				"streams": []map[string]any{
					{"name": "CREWLET_AGENT", "file": "streams/CREWLET_AGENT.snapshot",
						"bytes": 4096, "messages": 12},
					{"name": "KV_crewlet_token_windows", "file": "streams/KV_crewlet_token_windows.snapshot",
						"bytes": 512, "messages": 3},
				},
			}
		}
		raw, err := json.Marshal(body)
		if err != nil {
			t.Errorf("marshal: %v", err)
		}
		_, _ = w.Write(raw)
	})
	n.server = httptest.NewServer(mux)
	t.Cleanup(n.server.Close)
	return n
}

// The destination has to reach the node, and it has to reach it as the
// operator typed it: this is a path on the ENGINE'S host, so a command that
// quietly rewrote it would write the company's state somewhere nobody named.
func TestBackupSendsTheDestinationAndReportsWhatWasCaptured(t *testing.T) {
	t.Parallel()
	node := newBackupNode(t)
	stdout, _, err := cli(t, "backup", bootstrapForURL(t, node.server.URL), "-dir", "/var/backups/tonight")
	if err != nil {
		t.Fatalf("backup: %v", err)
	}
	if node.dir != "/var/backups/tonight" {
		t.Errorf("the node was asked for %q", node.dir)
	}
	if node.token != "Bearer "+cliFixtureToken {
		t.Errorf("the configured token did not reach the node: %q", node.token)
	}
	// Both estates named, so an operator can see what they actually got
	// rather than inferring it from an exit code.
	for _, want := range []string{"/var/backups/tonight", "store (node)", "store (replicated)",
		"2 migrations", "objects", "40 objects", "CREWLET_AGENT", "12 messages",
		// A FILE THE BACKUP COULD NOT CARRY IS SAID, by the file.
		"1 file(s) could not be carried", "ENG/reports/q3.csv",
		// SO IS A NODE WHOSE ROW COULD NOT BE READ.
		"row of node-3 can't be read"} {
		if !strings.Contains(stdout, want) {
			t.Errorf("the report never mentions %q:\n%s", want, stdout)
		}
	}
	// A KV bucket is reported as a bucket, not as the KV_ stream it
	// happens to be stored as — the operator configured buckets.
	if !strings.Contains(stdout, "bucket crewlet_token_windows") {
		t.Errorf("the coordination bucket is not named as one:\n%s", stdout)
	}
	if strings.Contains(stdout, "scheduled backups") {
		t.Errorf("a backup into a directory of its own is said to go as the scheduled ones do:\n%s", stdout)
	}
}

// LEFT OUT, THE DIRECTORY IS THE NODE'S, and the report says where that was and
// that the backup will not stay: an operator reading only "written" would count
// on a file that is gone within days.
//
// Mutation: print the flag rather than the node's answer, and it says nowhere.
func TestABackupWithNoDirectorySaysWhereTheNodePutIt(t *testing.T) {
	t.Parallel()
	node := newBackupNode(t)
	stdout, _, err := cli(t, "backup", bootstrapForURL(t, node.server.URL))
	if err != nil {
		t.Fatalf("backup: %v", err)
	}
	if !node.asked || node.dir != "" {
		t.Errorf("the node was asked %v, for %q; want asked, naming no directory", node.asked, node.dir)
	}
	for _, want := range []string{"/var/lib/crewlet/backups/node-0/one", "scheduled backups", "Copy it elsewhere"} {
		if !strings.Contains(stdout, want) {
			t.Errorf("the report never says %q:\n%s", want, stdout)
		}
	}
}

// A BACKUP WHOSE OBJECTS RIDE THE BROKER'S OWN BUCKET NAMES THE STREAM they
// are in. It printed "objects / 0 B N chunks" — a directory that does not
// exist and a size of nothing — for every backup on the default backend.
func TestABackupOfObjectsInAStreamReportsTheStream(t *testing.T) {
	t.Parallel()
	node := newBackupNode(t)
	node.answer = map[string]any{
		"taken_at": "2026-08-30T12:00:00Z", "finished_at": "2026-08-30T12:00:02Z",
		"node_id": "node-0",
		"objects": map[string]any{"stream": "OBJ_crewlet_files", "objects": 7, "bytes": 9000},
		"streams": []map[string]any{{"name": "OBJ_crewlet_files",
			"file": "streams/OBJ_crewlet_files.snapshot", "bytes": 9500, "messages": 20}},
	}
	stdout, _, err := cli(t, "backup", bootstrapForURL(t, node.server.URL), "-dir", "/var/backups/tonight")
	if err != nil {
		t.Fatalf("backup: %v", err)
	}
	if !strings.Contains(stdout, "in OBJ_crewlet_files") || !strings.Contains(stdout, "7 objects") {
		t.Errorf("the report does not name the stream the objects are in:\n%s", stdout)
	}
	if strings.Contains(stdout, "objects/") || strings.Contains(stdout, "could not be carried") {
		t.Errorf("the report names a directory, or a loss, the backup does not have:\n%s", stdout)
	}
}

// AN EMPTY -dir IS REFUSED BEFORE ANYTHING IS SENT, where leaving it out is not: a
// script whose variable is unset meant a disk of its own, and would find its
// backups gone.
//
// Mutation: read the two alike, and the node takes one.
func TestABackupIntoAnEmptyDirIsRefused(t *testing.T) {
	t.Parallel()
	for _, dir := range []string{"", "  "} {
		node := newBackupNode(t)
		_, _, err := cli(t, "backup", bootstrapForURL(t, node.server.URL), "-dir", dir)
		if err == nil || !strings.Contains(err.Error(), "leave -dir out") {
			t.Errorf("-dir %q: %v, want a refusal saying it may be left out", dir, err)
		}
		if node.asked {
			t.Errorf("-dir %q: the node was asked for a backup", dir)
		}
	}
}

// A NODE THAT RUNS NO SCHEDULE HAS NOWHERE OF ITS OWN, and its answer says to name
// a directory.
func TestABackupOfANodeWithNoScheduleSaysToNameADirectory(t *testing.T) {
	t.Parallel()
	node := newBackupNode(t)
	node.status = http.StatusBadRequest
	node.answer = map[string]any{"error": "no_destination",
		"detail": "this node takes no backups on a schedule to put one beside; name an absolute directory"}
	_, _, err := cli(t, "backup", bootstrapForURL(t, node.server.URL))
	if err == nil || !strings.Contains(err.Error(), "name an absolute directory") {
		t.Errorf("backup = %v, want the node's own word on what to do", err)
	}
}

// A relative path is refused HERE, with the reason, rather than being sent
// for the node to reject: the operator needs to know it would have been
// resolved on another host, which an HTTP error cannot convey as well.
func TestBackupRefusesARelativeDestinationLocally(t *testing.T) {
	t.Parallel()
	node := newBackupNode(t)
	_, _, err := cli(t, "backup", bootstrapForURL(t, node.server.URL), "-dir", "backups/tonight")
	if err == nil {
		t.Fatal("a relative destination was accepted")
	}
	if !strings.Contains(err.Error(), "engine's host") {
		t.Errorf("the refusal does not explain why: %v", err)
	}
	if node.dir != "" {
		t.Error("the node was contacted with a path it would have resolved itself")
	}
}

// A node whose broker is somebody else's produces something that is NOT a
// restorable backup on its own, and the command has to say so: the manifest
// alone shows a dash that reads as "nothing to back up" rather than "the rest
// of this lives on the cluster".
func TestBackupSaysWhenTheStreamEstateIsNotInTheCopy(t *testing.T) {
	t.Parallel()
	node := newBackupNode(t)
	node.answer = map[string]any{
		"taken_at": "2026-08-30T12:00:00Z", "finished_at": "2026-08-30T12:00:01Z",
		"node_id": "node-1",
		"stores": []map[string]any{
			{"estate": "node", "file": "store.db", "bytes": 2048, "migrations": []string{"0001"}},
		},
	}
	stdout, _, err := cli(t, "backup", bootstrapForURL(t, node.server.URL), "-dir", "/tmp/partial")
	if err != nil {
		t.Fatalf("backup: %v", err)
	}
	if !strings.Contains(stdout, "only part of the deployment's state") {
		t.Errorf("a partial backup was reported as a whole one:\n%s", stdout)
	}
	if !strings.Contains(stdout, "nats account backup") {
		t.Errorf("the note does not say where the rest of the state is:\n%s", stdout)
	}
}

// The node refusing is reported as the node's answer, not swallowed.
func TestBackupReportsANodeThatCannotTakeOne(t *testing.T) {
	t.Parallel()
	node := newBackupNode(t)
	node.status = http.StatusServiceUnavailable
	node.answer = map[string]any{"error": "backup_failed"}
	_, _, err := cli(t, "backup", bootstrapForURL(t, node.server.URL), "-dir", "/tmp/x")
	if err == nil {
		t.Fatal("a 503 was reported as a successful backup")
	}
	if !strings.Contains(err.Error(), "backup_failed") {
		t.Errorf("the node's reason was lost: %v", err)
	}
}

// THE FILES WRITTEN WHILE THE BACKUP RAN ARE SAID: a backup carries every
// object a record its restore replays names, and those are the files a backup
// of its copy's rows alone used to miss — so the report counts them apart.
func TestABackupSaysHowManyFilesWereWrittenDuringTheCopy(t *testing.T) {
	t.Parallel()
	node := newBackupNode(t)
	node.answer = map[string]any{
		"taken_at": "2026-08-30T12:00:00Z", "finished_at": "2026-08-30T12:00:02Z",
		"node_id": "node-0",
		"objects": map[string]any{"dir": "objects", "objects": 9, "replayed": 2, "bytes": 9000},
	}
	stdout, _, err := cli(t, "backup", bootstrapForURL(t, node.server.URL), "-dir", "/var/backups/tonight")
	if err != nil {
		t.Fatalf("backup: %v", err)
	}
	if !strings.Contains(stdout, "9 objects (2 written during the copy)") {
		t.Errorf("the report does not count the files written during the copy:\n%s", stdout)
	}
}

// A BACKUP ALREADY RUNNING ON THE NODE IS SAID, with the node's own hint:
// nothing failed and nothing was written, and the remedy is to wait for the one
// that is running.
func TestABackupWhileOneRunsSaysSo(t *testing.T) {
	t.Parallel()
	node := newBackupNode(t)
	node.status = http.StatusConflict
	node.answer = map[string]any{"error": "backup_running",
		"hint": "a backup is already running on this node; take this one when it finishes"}
	_, _, err := cli(t, "backup", bootstrapForURL(t, node.server.URL), "-dir", "/var/backups/tonight")
	if err == nil || !strings.Contains(err.Error(), "already running") {
		t.Fatalf("backup = %v; want the refusal saying a backup is already running", err)
	}
}
