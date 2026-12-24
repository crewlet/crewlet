package webpush

import (
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/clientsource"
)

// workerReads matches the members the dashboard's service worker takes out of a
// message.
var workerReads = regexp.MustCompile(`const \{ ([^}]*) \} = read\(event\.data\);`)

// THE WORKER SHOWS EVERY MEMBER A MESSAGE CARRIES. A browser that knows the
// standard's form reads the message itself; any other hands it to the dashboard's
// worker, which shows the members it names and drops the rest without a word.
//
// Mutation: a member added to the message, or left out of the worker's list.
func TestTheWorkerShowsEveryMemberOfAMessage(t *testing.T) {
	t.Parallel()
	worker, err := os.ReadFile(filepath.Join(clientsource.Tree(t).Dir(), "app", "sw.js"))
	if err != nil {
		t.Fatal(err)
	}
	named := workerReads.FindSubmatch(worker)
	if named == nil {
		t.Fatalf("no line of the worker matches %s, so nothing says what it shows", workerReads)
	}
	shows := strings.Split(string(named[1]), ", ")
	slices.Sort(shows)

	whole, err := Notification{Title: "Ada asks for your approval", Body: "Deploy the site?",
		Open: "https://crewlet.example.com/dashboard#/inbox", Tag: "ask", Again: true, At: at}.Encode()
	if err != nil {
		t.Fatal(err)
	}
	var sent struct {
		Notification map[string]any `json:"notification"`
	}
	if err := json.Unmarshal(whole, &sent); err != nil {
		t.Fatal(err)
	}
	if carries := slices.Sorted(maps.Keys(sent.Notification)); !slices.Equal(shows, carries) {
		t.Errorf("the worker shows %v and a message carries %v", shows, carries)
	}
}
