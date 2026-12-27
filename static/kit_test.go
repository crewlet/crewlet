package static_test

import (
	"io/fs"
	"slices"
	"testing"

	"github.com/crewlet/crewlet/internal/artifactupload"
	"github.com/crewlet/crewlet/static"
)

// shippedKits is every artifact kit version this engine has embedded, oldest
// first. APPEND ONLY.
//
// A page links the kit by an exact version (`/_crewlet/kit/0.18.0/kit.css`)
// and a published version's files are immutable, so a page keeps asking for
// its kit as long as the version exists. Dropping a directory would leave
// every such page unstyled, with nothing failing until a reader opened one.
// The runtime build never removes a kit directory it no longer writes
// (`dashboard/vite.runtime.config.ts`); this ledger holds that in review.
// A new @crewlethq/artifact-kit release adds its version at the end, after
// `make dashboard` has written the directory.
var shippedKits = []string{
	"0.18.0",
	"0.20.0",
	"0.23.0",
	"0.25.0",
	"0.26.0",
	"0.27.0",
	"0.27.1",
	"0.28.0",
	"0.29.0",
	"0.31.1",
	"0.32.0",
	"0.33.0",
	"0.34.1",
	"0.35.1",
	"0.36.0",
	"0.37.0",
	"0.37.1",
	"0.38.0",
	"0.39.0",
	"0.42.0",
	"0.43.0",
	"0.47.0",
	"0.48.3",
	"0.49.1",
	"0.50.0",
	"0.51.0",
	"0.54.0",
	"0.55.0",
	"0.56.0",
	"0.57.1",
	"0.57.2",
	"0.58.0",
	"0.60.0",
	"0.61.0",
	"0.63.0",
	"0.64.0",
	"0.66.0",
	"0.67.0",
	"0.68.0",
	"0.69.0",
	"0.70.0",
	"0.71.0",
	"0.72.0",
	"0.73.0",
	"0.74.0",
	"0.75.0",
	"0.75.1",
	"0.75.2",
	"0.75.3",
	"0.75.4",
	"0.76.0",
	"0.76.1",
	"0.77.0",
	"0.78.0",
	"0.79.0",
	"0.80.0",
	"0.81.0",
	"0.81.1",
	"0.82.0",
	"0.83.0",
	"0.84.0",
	"0.84.1",
	"0.84.2",
	"0.86.1",
	"0.89.0",
	"0.89.1",
	"0.90.0",
	"0.90.1",
	"0.91.0",
	"0.92.0",
	"0.94.0",
	"0.95.0",
	"0.96.0",
	"0.97.0",
	"0.98.0",
	"0.100.0",
	"0.100.1",
	"0.100.2",
	"0.101.0",
	"0.102.0",
	"0.102.1",
	"0.107.0",
	"0.112.0",
	"0.113.2",
	"0.114.0",
	"0.117.0",
	"0.119.2",
	"0.120.1",
	"0.121.0",
	"0.121.1",
	"0.122.0",
	"0.123.0",
	"0.124.0",
	"0.125.0",
	"0.126.0",
	"0.126.1",
	"0.126.2",
	"0.126.3",
	"0.127.0",
	"0.128.0",
	"0.128.1",
	"0.128.2",
	"0.129.0",
	"0.129.1",
	"0.130.1",
	"0.130.2",
	"0.131.0",
	"0.131.2",
	"0.132.0",
	"0.133.0",
	"0.134.0",
	"0.137.0",
	"0.144.0",
	"0.146.0",
	"0.147.0",
	"0.150.1",
	"0.151.0",
	"0.152.0",
	"0.153.0",
	"0.155.0",
	"0.156.0",
	"0.157.0",
	"0.158.0",
	"0.159.0",
	"0.159.2",
	"0.160.1",
	"0.161.0",
	"0.162.0",
	"0.163.1",
	"0.164.0",
	"0.166.0",
	"0.167.0",
	"0.168.2",
	"0.170.1",
	"0.171.0",
	"0.172.2",
	"0.173.0",
	"0.176.0",
	"0.179.0",
	"0.180.0",
	"0.183.0",
	"0.186.0",
	"0.186.1",
	"0.188.0",
	"0.188.1",
	"0.188.2",
	"0.189.0",
	"0.190.0",
	"0.190.2",
	"0.193.0",
	"0.194.0",
	"0.195.0",
	"0.196.0",
	"0.197.0",
	"0.198.0",
	"0.199.0",
	"0.200.0",
	"0.201.0",
	"0.202.0",
	"0.203.0",
	"0.204.0",
	"0.208.0",
	"0.227.0",
	"0.229.0",
}

// TestEveryShippedKitVersionStaysEmbedded: each version in the ledger is still
// in the binary with the three files a page links, and the tree holds no kit
// directory the ledger does not name, so a new version cannot arrive without
// joining the record of what pages may pin.
func TestEveryShippedKitVersionStaysEmbedded(t *testing.T) {
	t.Parallel()

	for _, version := range shippedKits {
		for _, file := range []string{"kit.css", "kit.js", "theme.js"} {
			if _, err := fs.Stat(static.FS(), "artifacts/kit/"+version+"/"+file); err != nil {
				t.Errorf("kit %s is in the ledger and the embed holds no %s for it: %v\n"+
					"a published page that links /_crewlet/kit/%s/ would lose its styles; "+
					"restore static/artifacts/kit/%s from history", version, file, err, version, version)
			}
		}
	}

	entries, err := fs.ReadDir(static.FS(), "artifacts/kit")
	if err != nil {
		t.Fatalf("reading the embedded kit tree: %v", err)
	}
	for _, entry := range entries {
		if !entry.IsDir() {
			t.Errorf("artifacts/kit/%s is a file; the tree holds one directory per kit version", entry.Name())
			continue
		}
		if !slices.Contains(shippedKits, entry.Name()) {
			t.Errorf("artifacts/kit/%s is embedded and not in shippedKits; "+
				"append it to the ledger in static/kit_test.go", entry.Name())
		}
	}
}

// TestTheNewestKitIsTheLedgersLast: the ledger ends on the newest kit this
// build embeds, ordered as the publish pipeline orders releases. That release
// is what the engine tells every seat to link (`${crewlet_kit_version}`, the
// embedded release set's newest) and what get_company_brand answers, so a kit
// appended anywhere but the end, or embedded without its ledger line, would
// leave the skill naming a release the record says is not the newest.
func TestTheNewestKitIsTheLedgersLast(t *testing.T) {
	t.Parallel()
	tree, err := fs.Sub(static.FS(), "artifacts/kit")
	if err != nil {
		t.Fatalf("the embedded kit tree: %v", err)
	}
	kits, err := artifactupload.ReleasesIn(tree)
	if err != nil {
		t.Fatalf("reading the embedded kit tree: %v", err)
	}
	if got, want := kits.Latest(), shippedKits[len(shippedKits)-1]; got != want {
		t.Fatalf("the newest embedded kit is %q and the ledger ends on %q: append each "+
			"new kit at the end of shippedKits, oldest first", got, want)
	}
	if got := kits.Versions(); !slices.Equal(got, shippedKits) {
		t.Fatalf("the embedded kits in release order are %v and the ledger reads %v: "+
			"keep the ledger in release order", got, shippedKits)
	}
}
