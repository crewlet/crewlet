package static_test

import (
	"io/fs"
	"slices"
	"testing"

	"github.com/crewlet/crewlet/internal/artifactupload"
	"github.com/crewlet/crewlet/internal/clientsource"
	"github.com/crewlet/crewlet/static"
)

// shippedContracts is every page runtime contract this engine has served, oldest
// first. APPEND ONLY.
//
// A page keeps the contract it was published with, and is refused a frame by an
// engine that does not hold it (internal/artifactserve). The last one is what
// this source builds, so no commit carries it (dashboard/ignored.ts). Every
// earlier one is committed, because no build here writes it any more.
var shippedContracts = []string{
	"1.0.0",
}

// TestTheSourcesContractIsTheLedgersLast: moving RUNTIME_CONTRACT fails here
// until the ledger names the new contract, and then
// [TestEveryEarlierContractIsEmbedded] fails until the old one is committed. It
// reads the SOURCE, so it is red in a clean checkout, where no directory an
// earlier build left could say a contract is about to be lost.
func TestTheSourcesContractIsTheLedgersLast(t *testing.T) {
	t.Parallel()
	contract, err := clientsource.Scalar(clientsource.Tree(t), "RUNTIME_CONTRACT")
	if err != nil {
		t.Fatal(err)
	}
	if last := shippedContracts[len(shippedContracts)-1]; contract != last {
		t.Fatalf("the source builds page runtime contract %s and the ledger ends on %s.\n"+
			"Pages published on %s keep needing it, and nothing will build it again. Check out the "+
			"commit before the move, run `make dashboard`, and commit its static/artifacts/runtime/%s "+
			"here; then append %q to shippedContracts in static/runtime_test.go",
			contract, last, last, last, contract)
	}
}

// TestEveryEarlierContractIsEmbedded: each contract the source no longer builds
// is still in the binary, and the tree holds none the ledger does not name. The
// source's own is not asked for: a plain `go test` embeds no build.
func TestEveryEarlierContractIsEmbedded(t *testing.T) {
	t.Parallel()
	for _, contract := range shippedContracts[:len(shippedContracts)-1] {
		if _, err := fs.Stat(static.FS(), "artifacts/runtime/"+contract+"/runtime.js"); err != nil {
			t.Errorf("page runtime contract %s is in the ledger and the embed holds no runtime.js "+
				"for it: %v\nevery page published on it would be refused. Check out the last commit "+
				"whose RUNTIME_CONTRACT was %s, run `make dashboard`, and commit its "+
				"static/artifacts/runtime/%s", contract, err, contract, contract)
		}
	}
	tree, err := fs.Sub(static.FS(), "artifacts/runtime")
	if err != nil {
		t.Fatalf("the embedded runtime tree: %v", err)
	}
	runtimes, err := artifactupload.ReleasesIn(tree)
	if err != nil {
		t.Fatalf("reading the embedded runtime tree: %v", err)
	}
	for _, contract := range runtimes.Versions() {
		if !slices.Contains(shippedContracts, contract) {
			t.Errorf("artifacts/runtime/%s is embedded and not in shippedContracts; append it to "+
				"the ledger in static/runtime_test.go", contract)
		}
	}
}
