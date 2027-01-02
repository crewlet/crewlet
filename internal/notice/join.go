package notice

import (
	"time"

	"github.com/crewlet/crewlet/internal/advisor"
)

// ClassNodeJoinWaiting is a server that asks to join the fleet, which somebody has to let in or turn away. Its subject is a node, and Name
// the id of its JOIN: it has no name among the nodes until somebody lets it in under one.
const ClassNodeJoinWaiting = "node_join_waiting"

// WaitingServer is a server that asked to join and waits for somebody to decide.
type WaitingServer struct {
	// Join is the id of its join.
	Join string
	// Name is what it calls itself, empty where it doesn't, and Characters what its own screen shows.
	Name, Characters string
	Since            time.Time
}

// FromNodeJoins is one notice for each of waiting, which closes once somebody decides or it has waited too long.
func FromNodeJoins(waiting []WaitingServer) []Notice {
	out := make([]Notice, 0, len(waiting))
	for _, s := range waiting {
		title := "A server asks to join"
		if s.Name != "" {
			title += ": " + s.Name
		}
		out = append(out, Notice{Class: ClassNodeJoinWaiting, Since: s.Since, Title: title,
			Subject: advisor.Subject{Kind: advisor.SubjectNode, Name: s.Join},
			Person: "Its own screen shows " + s.Characters + ". Let it in under Settings › Nodes if that is the server you added, " +
				"and turn it away if nobody added one."})
	}
	return Merge(out)
}
