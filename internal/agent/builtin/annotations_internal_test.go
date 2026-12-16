package builtin

import (
	"testing"

	"github.com/crewlet/crewlet/internal/mcp"
)

// THE DEFAULT ARM IS NO READ, invisible from outside: every builtin is named
// in the switch, so the registry's table test never reaches it. A builtin
// forgotten in `annotationsFor` must never pass for a read, which would let
// the delivery check take a turn that called it for one that only read.
//
// Mutation: default the arm to ReadOnly Yes and this goes red.
func TestAnUnclassifiedBuiltinIsNeverARead(t *testing.T) {
	t.Parallel()
	if got := annotationsFor("a_builtin_nobody_has_written_yet"); got.ReadOnly == mcp.Yes {
		t.Errorf("an unnamed builtin classified as %+v, a read, which exempts it from the "+
			"delivery gate", got)
	}
}
