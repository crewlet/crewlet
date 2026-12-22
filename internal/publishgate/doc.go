// Package publishgate holds the workflows that publish the engine's image,
// release.yml and main-image.yml, and the scripts they ask the registry with, to
// what a run of theirs cannot say itself: each is first met by a push to main or
// a release's tag, and what it gets wrong stays green.
//
// # The registry may not show what it has just taken
//
// GHCR can answer "not found" for a tag or a manifest it took a second before.
// So a step that reads what was just pushed runs through scripts/retry.sh, which
// runs it again on an error, and an answer is final where asking again would not
// change it: scripts/check-tag.sh fails at once on a tag that names another
// digest.
//
// # A signature can be lost with every step green
//
// GHCR has no referrers API, so cosign and actions/attest keep an image's
// signature and its provenance in one list, a tag each reads, adds to and writes
// back whole. Both take "not found" for "no list yet", so an attestation made
// while the registry does not show the list is written over the signature.
// Attesting first would only put the provenance at risk instead.
//
// `cosign verify` does not notice. It passes when any entry of the list was
// signed for the digest by the identity it is given, whatever the entry says,
// and one workflow writes both.
//
// So the release holds both to one read of that list (scripts/check-signed.sh),
// then runs the commands a user verifies them with, BEFORE ANY TAG NAMES THE
// IMAGE: a run that lost one ends red with an image nobody is pointed at.
// main-image.yml signs and does not attest, so its list has one writer and it
// checks its tag alone.
//
// # The scripts are run, not read
//
// Each case runs a script, or a workflow step's own text, with stand-ins for
// docker, cosign, gh and sleep (testdata/standin.sh). No case reaches a registry,
// so what GHCR and the tools themselves answer is met by the first real run.
//
// The three scripts are the same files in crewlet/crewlet-operator, whose
// publish.yml makes the same calls: a change to one is made in both.
package publishgate
