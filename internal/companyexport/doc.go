// Package companyexport exports a company as one archive: its document with
// every credential masked, each agent seat's block and instructions, its
// pages and project files, its work items, the chat rooms every seat may read,
// each agent's turns and its artifacts, in a zip whose manifest (written last) says
// what it holds and what it leaves out and why. Whatever runs the engine asks
// for one through the operate grant; the archive's link is mailed to the
// person who asked, through the platform mail hook, and opens nothing else.
//
// # Where it lives
//
// The archive is cut into parts of at most [PartBytes] in the fleet's object
// store, each named on the export's record in the coordination store
// (coord.CompanyExport) as it lands, so any node serves the link and the node
// that built it may go. The object collector keeps what a record names and
// collects it once the record is forgotten (ADR-0206). A part is named only
// within objstore.RecordWithin of its key's minting, and a build is bounded by
// [BuildWithin] from the ask, so no record names a part the collector judged.
// No export starts until the collector's last pass ran on a build that reads
// the records: during a rolling upgrade an older build's collector would
// delete the parts.
//
// # One at a time, and a bounded number
//
// A start creates the record one past the newest by compare-and-set, refused
// while the newest is building ([ErrRunning]); past [Kept] the oldest ended
// export is forgotten. Ended exports live [Lifetime], then the sweep forgets
// them once the longest read of a part has passed, and the collector takes
// their parts.
//
// # A build survives its node or fails visibly
//
// A node that builds claims the record for [ClaimHold] and renews the claim;
// a node that stops loses it, and a node with workers takes the build up again
// from the start, at most [MaxAttempts] builds, then the export fails as
// node_lost. One nobody can build fails as timed_out at [BuildWithin]. Every
// failure says why in one word on the record, which the status read answers.
//
// # Room
//
// An export never counts against the company's storage limit, so a company at
// its limit can still take its data out. On a store with a byte reservation
// (the default `nats` bucket) a part that would take the bucket past
// [RoomShare] fails the export as no_room rather than fill the bucket every
// upload needs. A store move leaves the parts behind; the link then fails the
// export as lost rather than serve part of an archive.
//
// # The link
//
// `<api.external_url>/dashboard#/export/<id>.<secret>`: the secret in the
// fragment, sent on by the dashboard in a header or a form field
// (internal/api/exportlink), never a URL. The record keeps the secret sealed
// under the keyring, for the mail, and a verifier bound to the company and the
// export, so a link opens only its own company's archive.
//
// # Agents' turns are whole
//
// Each phase record is exported with its payload (prompts, responses, tool
// calls), which holds what the agent read and wrote, in the private rooms,
// groups and direct conversations it took part in too: an administrator reads
// the same records in the company's trail (authz.ActionAuditRead), so the
// archive holds no more than one already reads. The manifest says so; the
// rooms themselves are exported only where every seat may read them.
package companyexport
