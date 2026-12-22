package advisor

import "time"

// GoneNode is a data node that is not there and is counted still. The engine tells which
// are (engine.GoneNodes).
type GoneNode struct {
	Node string
	// Silent is how long nothing has come from it.
	Silent time.Duration
	// Logs is how many of the company's logs still keep what it has not applied, zero for
	// a node evicted from every one.
	Logs int
	// Member reports that the message broker still counts its vote.
	Member bool
}
