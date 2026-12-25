// Package brokergate holds the tree to what the broker's packages ask of their
// callers. Test-only.
//
//   - A SUBJECT IS BUILT BY internal/queue/topics: no literal spells one
//     (ADR-0001, ADR-0008), and no seat's mailbox or consumer group is composed
//     from the grammar's pieces.
//   - AN ANSWER IS COUNTED: every EventQueue.Serve registration acquires its
//     weight of the node's answer budget, or states the bound that keeps it
//     small.
//   - A TEST'S SERVER DECLARES ITSELF: every nats-server a test builds from
//     options states its size and keeps its store in a brokertest.TempDir, the
//     rules internal/queue/jetstream refuses an embedded broker by.
package brokergate
