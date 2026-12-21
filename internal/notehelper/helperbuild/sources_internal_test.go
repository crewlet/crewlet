package helperbuild

import (
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/notehelper/helpersource"
)

// THE DIGEST COVERS HELPERSOURCE TOO: the stamp lives in a variable, not in the
// package's source, so nothing in that package is exempt from the source the
// engine and the helper agree on; leaving it out would let a change to the
// stamps' format pass as the same source. The listing is this module's own
// packages, the helper's included. Mutations, red: skip helpersource in the
// listing; list a package outside the module.
func TestTheSourceDigestCoversEveryModulePackageTheHelperLinks(t *testing.T) {
	t.Parallel()
	dirs, err := sourcePackages(t.Context(), GoCommand())
	if err != nil {
		t.Fatal(err)
	}
	module, _, _ := strings.Cut(pkg, "/internal/")
	stamped := helpersource.DigestVar[:strings.LastIndex(helpersource.DigestVar, ".")]
	for _, want := range []string{pkg, stamped} {
		if dirs[want] == "" {
			t.Errorf("the digest's packages leave out %s: %v", want, dirs)
		}
	}
	for path := range dirs {
		if !strings.HasPrefix(path, module+"/") {
			t.Errorf("the digest's packages include %s, outside %s", path, module)
		}
	}
}
