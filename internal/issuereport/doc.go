// Package issuereport finds the engine's own defects, records them for the company
// and, for one that opted in, sends each as an anonymous report (ADR-0101). The
// engine holds no GitHub credential: it posts a typed record to a relay, which
// files the issue.
//
// EVERY COMPANY IS TOLD OF ITS OWN ENGINE'S DEFECTS. Counting goes by no setting:
// the record is the company's, on its own store, and the Advisor reads it. The
// setting says one thing, whether the relay is told as well. A record of a report
// that was not sent says so ([coord.IssueReportUnsent]), and is sent at the defect's
// next occurrence once the company sends them.
//
// NOTHING CONFIDENTIAL CAN LEAVE, BY CONSTRUCTION AND NOT BY REDACTION. [Report]
// holds no plain string: each is a named type a validating constructor makes,
// an enum from the [Catalogue], a version matched by a strict pattern or a
// function or file of the engine's own public source. A signal's subject (a
// seat, a conversation) is hashed where it arrives, is counted in this node's
// memory and has no field on a report to reach. `TestAReportHoldsNoPlainString` holds
// the type, and `TestNoAdversarialValueReachesAReport` the path into it.
//
// ONLY A BUILD ANYBODY CAN READ SENDS: [Origin] holds the binary to a release tag,
// a stamp of `main` or a module pseudo-version, an unmodified tree and a commit its
// version agrees with, or a module checksum where `go install` records no commit.
// Any other binary sends nothing whatever the setting says. A development build's
// defect is often its developer's own unmerged change, and nothing about it belongs
// in a public issue.
//
// A CRASH IS THE NEXT PROCESS'S TO RECORD: [NextStart] has the runtime write it to a
// file beside this node's database as well as to its output, and the next start's
// first revision reads it and deletes it. A crash anybody outside could steer is
// held in the company's record, never sent, and its place stays held from then on.
//
// SO IS A NODE THAT ENDED ITSELF BECAUSE IT HUNG ([NextStart.Wedged]), which leaves
// the duty and where it stood, and is judged as a crash is. A host that starves or
// pauses the whole process leaves none, and a disk that hangs mostly takes the mark
// with it, since it cannot be written there.
//
// A class's shape is immutable once a reporting tag ships it
// (`schema/issue-report-history/`), and a site is a stable token a test maps to a
// live function, so an older release's reports keep validating at the relay.
//
// AN OUTAGE IS NOT A DEFECT: a signal an outage can cause counts nothing while an
// environment alarm (statelog's) stands anywhere in the fleet, and fails closed when the
// alarms cannot be read. A hand-back counts nothing while a node drains or the live
// nodes run more than one build. A panic is never shadowed. Sending is off until
// a revision turns it on, and one that turns it off cancels a send under way.
//
// WHO HAS TO AGREE: a defect's record is the whole company's, now, so it is one
// compare-and-set record per fingerprint in the coordination store
// ([coord.IssueReports]). Threshold counters are this node's alone: a seat that
// moves starts its count again, which delays a report and never doubles one.
package issuereport
