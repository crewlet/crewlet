// Package kubeapi is the engine's own client of the Kubernetes API, for the
// `kubernetes` cell alone (ADR-0192): plain HTTPS calls to the API server of
// the cluster the engine runs in, authenticated by the token the kubelet
// projects into the engine's pod, and the few object shapes the cell reads
// and writes (pods, their Secrets and one ConfigMap).
//
// # Why not client-go
//
// The cell needs a handful of calls on three kinds. client-go would bring a code
// generator's worth of types and a dependency tree larger than the engine's
// own into every build, for a surface the API server documents and keeps
// stable. These calls are the API's own JSON, so a reader checks them against
// the Kubernetes reference, not a library.
//
// # The token is read again for every call
//
// The kubelet replaces a projected token before it expires, so a token read
// once at start stops working within the hour. Reading the file per request
// costs one small read and never sends an expired token.
//
// # What leaves the client
//
// A refusal is a [*Status], the API server's own envelope, whose reason and
// code the caller acts on. Its message is the API server's sentence about the
// caller's own request (an exceeded quota names the quota and the amounts),
// never a credential, so it may be logged.
//
// # The names the cell writes
//
// [DNSLabel], [LabelValue] and [ImageByDigest] hold a configuration to what
// the API server and a pinned image accept, so a bad value is refused when the
// document is validated, not at the first box.
package kubeapi
