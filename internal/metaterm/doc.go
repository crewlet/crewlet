// Package metaterm is the gate that keeps a JetStream METADATA REQUEST from
// waiting the client's request term. Its suite type-checks every package of
// the module and fails on a metadata request in non-test code that is neither
// asked through a term's helper nor marked with its bound, beyond the
// inventory in allowed.go. Nothing imports it: its own suite is the gate.
//
// # Why
//
// Every JetStream client the engine builds waits jsapi.RequestTerm, five
// seconds, for a request whose caller set no deadline. That is a publish's
// acknowledgement's term: a raft commit, milliseconds, never answered if not
// by then. A metadata request is file-store work instead (a stream's or
// consumer's create, update, delete or purge, or its info), and a loaded
// member takes seconds over it: CI's members log API handlers at 3.8 to 8.7
// s. Held to five seconds it fails as an outage while the member is still at
// it (#2468). The engine's rule for one is internal/jsprovision's: a write
// waits jsprovision.AskTerm per ask under jsprovision.Budget, a read
// jsprovision.ReadTerm per ask up to jsprovision.LookupBudget. The gate
// holds every request to that rule, or to a bound its line says is the real
// one, so the next caller cannot inherit the five seconds by writing a call.
//
// # The class
//
// A call or method value of a method the class lists, told by the TYPE that
// declares it, never its name: every request of jetstream's StreamManager,
// StreamConsumerManager, ConsumerManager, KeyValueManager and
// ObjectStoreManager, JetStream's AccountInfo, a Stream's Info and Purge, a
// Consumer's Info, a KeyValue's watches, key listings, History, PurgeDeletes
// and Status, an ObjectStore's Seal, Watch, List, Status and Delete; the
// legacy context's subscribes and its manager's stream, consumer and account
// requests, and a Subscription's ConsumerInfo; and jsapi.API.Subject, which
// addresses every request this module sends on the wire. A message's own read
// or write is not one (a publish, a key's Get or Put, a stream's GetMsg or
// DeleteMsg, a consumer's fetch): each has its own bound.
//
// Test code is outside the class: a `_test.go` file, and every file of a
// package whose directory name ends in "test" (kvtest, brokertest), whose
// requests serve a test the test bounds.
//
// # What is not counted
//
//   - A request lexically inside a function literal handed to a function or
//     method of internal/jsprovision, in a parameter that is a function of a
//     context: the request the helper asks under its term. A callback beside
//     it (a lost request's count) is not one, nor is a named function value,
//     whose body is judged where it is written.
//
//   - The same, handed to a RUNNER: a function that hands one of its function
//     parameters whole to a helper, or to another runner, in such a place,
//     and uses it nowhere else. A runner is found from its body, never its
//     name, in its own package and every package checked after it.
//
//   - A request on a line a marker names:
//
//     //metaterm:bound <why its bound is its real one>
//
//     Trailing code it covers that code's line; alone, the line under it.
//     The reason is required, a marker covering no request is refused, and a
//     second for one line is refused. A marker is for a request whose bound
//     the gate cannot see and is right: a caller's own deadline tied to what
//     it waits for, a push context whose wait is the ask term
//     (jsapi.API.Push), a subscription a pull's own bound holds.
//
// # The inventory
//
// allowed.go holds, by file, the requests #2482's series has not yet given a
// verdict. Each file's count must match its entry exactly: a request above it
// is refused with every site of the file, and a file below its entry or with
// none is told to lower or delete it. So the inventory only shrinks, and a
// new request cannot take a fixed one's place.
package metaterm
