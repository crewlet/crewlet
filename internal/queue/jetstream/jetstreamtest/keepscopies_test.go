package jetstreamtest

import (
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/jsprovision"
	js "github.com/crewlet/crewlet/internal/queue/jetstream"
)

// A CLUSTER KEEPS AS MANY COPIES OF A STREAM AS IT HAS SERVERS, asked for as many and for more, and holds no stream afterwards that it was asked with.
//
// Mutation: answer with what was asked for.
func TestAClusterKeepsAsManyCopiesAsItHasServers(t *testing.T) {
	const servers = 3
	broker := restoreMembers(t, StartCluster(t, servers, js.Config{}))[1]
	for _, most := range []int{servers, 5} {
		got, err := broker.KeepsCopies(t.Context(), most, 5*time.Second, nil)
		if err != nil || got.Copies != servers || got.Alone {
			t.Fatalf("asked for %d copies it keeps %+v, %v, want %d", most, got, err, servers)
		}
		if refused := got.More != nil; refused != (most > servers) || refused && !jsprovision.Unplaceable(got.More) {
			t.Errorf("asked for %d copies it says %v to more", most, got.More)
		}
	}
	names := broker.JetStream().StreamNames(t.Context())
	for name := range names.Name() {
		t.Errorf("the stream %s is left", name)
	}
	if err := names.Err(); err != nil {
		t.Fatal(err)
	}
}
