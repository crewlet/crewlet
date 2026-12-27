// Package mailserver opens what strangers send, and carries what the engine sends them, in
// processes that can reach nothing. A [Server] is the engine's side of these. Each is the
// engine's own binary started once more, as `crewlet email-worker`, behind the walls of
// internal/walled.
//
// There is a new process for each email and each delivery, so no two strangers meet in one:
//
//   - a proof says who wrote an email and what proves it ([Server.Prove]). It asks the DNS
//     through the engine.
//   - a reading says what stands in it ([Server.Read]).
//   - a delivery hands an email to another mail server, over a connection that the engine
//     opened ([Server.Deliver]), or only says hello there ([Server.Greet]).
//
// The engine opens no email itself, and believes nothing that such a process says. What
// could not be so ends the process. An email that ends its own is a [Broken] one, and any
// other error says nothing about the email.
package mailserver
