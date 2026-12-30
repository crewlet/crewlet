package e2e

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"testing"

	"github.com/crewlet/crewlet/internal/engine"
	"github.com/crewlet/crewlet/internal/iam"
	"github.com/crewlet/crewlet/internal/objstore/s3obj/s3fake"
	"github.com/crewlet/crewlet/internal/statelog"
)

// THE COMPANY'S FILES GO TO A BUCKET AND BACK while people go on giving it files, by one request each time at any node: no node's
// file is changed and none is started again. What was given reads whole at every node all the while, from wherever it is by then. The
// bucket has each file once they have come there, and is asked for none any more once they are back. What they leave in the broker's own bucket is to
// be deleted a day later, and not any more once they are to go back to it.
//
// Mutations: name the new store as the only one at once; have a pass copy nothing; read from the store alone that new files go into; or leave out that
// something was left.
func claimTheFilesGoToABucketAndBack(t *testing.T, c *cluster) {
	bucket := s3fake.Start(t, restoreBucket)
	who := alice
	who.grants = []iam.Grant{iam.GrantAdmin}
	admin := signedIn(t, c.nodes[0], who)
	if status, answer := admin.send(c.nodes[0], http.MethodPut, "/secrets", map[string]any{"values": map[string]string{
		"FILES_KEY_ID": "AKIAEXAMPLE", "FILES_KEY": "example-secret"}}); status != http.StatusOK {
		t.Fatalf("the bucket's credentials are answered with %d: %v", status, answer)
	}
	move := func(n *node, to map[string]any) {
		t.Helper()
		status, answer := admin.send(n, http.MethodPatch, "/fleet/settings", map[string]any{"settings": map[string]any{
			"store": map[string]any{"objects": to}}})
		if warned, _ := answer["warnings"].([]any); status != http.StatusAccepted || len(warned) > 0 {
			t.Fatalf("%s answers %d to the files going to %v: %v", n.id, status, to["backend"], answer)
		}
	}
	work := &giving{at: c.nodes, has: map[string][]byte{}}
	// come has people give the company files until all of them are where the fleet was told, as n says, and something is to be deleted where they were or
	// nothing is.
	come := func(what string, n *node, leaves bool) {
		t.Helper()
		var said engine.FilesSaid
		var err error
		waitFor(t, what, func() bool {
			work.look(t)
			said, err = filesOfTheFleet(t, n)
			return err == nil && said.Met && (said.Emptying != nil) == leaves
		}, func() string {
			raw, _ := json.Marshal(said)
			return fmt.Sprintf("the files are %s (%v), with %d given and %d sent again", raw, err, len(work.has), work.again)
		})
		if len(work.has) == 0 {
			t.Fatalf("nobody gave the company a file while it waited for %s", what)
		}
	}

	is := s3Objects(bucket.URL).S3
	move(c.nodes[1], map[string]any{"backend": "s3", "s3": map[string]any{"endpoint": is.Endpoint, "region": is.Region,
		"bucket": is.Bucket, "prefix": is.Prefix, "path_style": is.PathStyle,
		"access_key_id": "${FILES_KEY_ID}", "secret_access_key": "${FILES_KEY}"}})
	come("the files to be in the bucket", c.nodes[2], true)
	there := bucket.Keys()
	for _, path := range work.paths() {
		detail, err := c.nodes[0].engine.Tracker().File(t.Context(), "ENG", path, statelog.Freshness{Level: statelog.ReadLinearizable})
		if err != nil {
			t.Fatal(err)
		}
		if key := is.Prefix + detail.File.Object.Name(); !slices.Contains(there, key) {
			t.Errorf("the files are in the bucket, which lacks %s", path)
		}
	}
	work.isOn(t, c.nodes)

	move(c.nodes[2], map[string]any{"backend": "nats"})
	come("the files to be in the broker's own bucket again", c.nodes[0], false)
	asked := bucket.RequestsOf("GetObject")
	work.isOn(t, c.nodes)
	if now := bucket.RequestsOf("GetObject"); now != asked {
		t.Errorf("the files are back, and the bucket is asked for %d of them", now-asked)
	}
}

// giving is people who go on giving the company files, at each of some nodes in turn, while a claim waits for something else.
type giving struct {
	at    []*node
	looks int
	// has is what is in each file that the company said it has, by its path.
	has map[string][]byte
	// next is the one that the company couldn't take yet, which is sent again, and again how often one was.
	next  string
	again int
}

// look is one look of the claim's wait: at every tenth somebody gives the company a file at one node, and reads an earlier one at the
// next.
func (g *giving) look(t *testing.T) {
	t.Helper()
	if g.looks++; g.looks%10 != 0 {
		return
	}
	turn := g.looks / 10
	if g.next == "" {
		g.next = fmt.Sprintf("moves/%d.csv", turn)
	}
	content := bytes.Repeat([]byte(g.next+"\n"), 1+turn%7*4000) // From one line to more than one of the broker's messages.
	status, answer := upload(t, g.at[turn%len(g.at)], "ENG", g.next, content)
	switch status {
	case http.StatusOK, http.StatusAccepted:
		g.has[g.next], g.next = content, ""
	case http.StatusServiceUnavailable: // "Try again" is the answer to a file that came too late for a store, too.
		g.again++
	default:
		t.Fatalf("%s given at %s: %d %v", g.next, g.at[turn%len(g.at)].id, status, answer)
	}
	if paths := g.paths(); len(paths) > 0 {
		g.gives(t, g.at[(turn+1)%len(g.at)], paths[turn%len(paths)])
	}
}

// paths is the path of each file that the company has, in one order.
func (g *giving) paths() []string {
	paths := make([]string, 0, len(g.has))
	for path := range g.has {
		paths = append(paths, path)
	}
	slices.Sort(paths)
	return paths
}

// gives holds n to a file that the company has: its row, as new as the log, and then every byte. A node that is behind says so, and false
// is that.
func (g *giving) gives(t *testing.T, n *node, path string) bool {
	t.Helper()
	switch _, err := n.engine.Tracker().File(t.Context(), "ENG", path, statelog.Freshness{Level: statelog.ReadLinearizable}); {
	case errors.Is(err, statelog.ErrUnavailable):
		return false
	case err != nil:
		t.Fatalf("%s hasn't got %s: %v", n.id, path, err)
	}
	if status, got := download(t, n, "ENG", path); status != http.StatusOK || !bytes.Equal(got, g.has[path]) {
		t.Fatalf("%s gives %s back with %d and %d bytes, of %d", n.id, path, status, len(got), len(g.has[path]))
	}
	return true
}

// isOn holds each of nodes to every file that was given.
func (g *giving) isOn(t *testing.T, nodes []*node) {
	t.Helper()
	for _, n := range nodes {
		for _, path := range g.paths() {
			waitFor(t, n.id+" to give "+path+" back", func() bool { return g.gives(t, n, path) })
		}
	}
}

// filesOfTheFleet is what n answers of where the company's files are.
func filesOfTheFleet(t *testing.T, n *node) (engine.FilesSaid, error) {
	t.Helper()
	status, answer := tierA(t, n, http.MethodGet, "/fleet/settings?class=fleet", nil)
	var said *engine.FilesSaid
	raw, err := json.Marshal(answer["files"])
	if err == nil {
		err = json.Unmarshal(raw, &said)
	}
	if err != nil || said == nil {
		return engine.FilesSaid{}, fmt.Errorf("%s answers %d without where the files are: %v (%w)", n.id, status, answer["fleet_error"], err)
	}
	return *said, nil
}
