// Package growth is the vocabulary of what agents do at an app beside reading it: ads,
// analytics, app stores, publishers. It is a leaf of types and rules; a module's tools
// (internal/module, agent/builtin), the access log (internal/accessdomain) and the spend
// guard (internal/spendguard) act on them.
//
// # Six classes
//
// Every such call is in exactly one [Class]:
//   - read reads, and nobody is asked;
//   - operate is a reversible change that neither starts or raises spend nor
//     publishes (a pause, a lowered budget or bid, a draft edit): nobody is
//     asked, the access log records it, and the Growth page lists it;
//   - public publishes to customers or the world, or retracts what was
//     published;
//   - spend starts or raises money going out;
//   - admin manages the app's account itself (users, access, keys, billing
//     setup, policies) and makes every irreversible change that is neither
//     spend nor public, such as deleting a campaign;
//   - never is not offered.
//
// Public, spend and admin are held calls (ADR-0171): the engine builds the
// exact request, checks it (and the spend guard for spend), and holds it for a
// person holding admin, at a fresh step-up, who answers Allow once or Deny.
// None is ever delegated ([delegated.NeverDelegated]). A raise and an enable
// are spend; a pause and a lower are operate, because a brake must not wait on
// a step-up and its undo is a decision.
//
// # Every step on the access log
//
// Each step of an act is one record on the access log ([Record], [Step],
// internal/accessdomain): a call made at once, made or failed, and a held
// call's ask, its one answer (allowed, denied or the engine's lapse) and its
// one outcome (applied, void where the target moved, or failed with a closed
// [Failure]). A record never holds a token, a credential, a person's data or
// published text, which travels as its SHA-256 and length. The credential such a call is made
// with stays in the engine, named at its own field alone (ADR-0170).
//
// # Money
//
// Money is int64 micros of the account's currency, never a float, and figures
// in two currencies are never summed. This package parses and formats decimal
// amounts ([ParseAmount], [FormatAmount]).
package growth
