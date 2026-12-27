package book

import (
	"github.com/google/uuid"

	"github.com/crewlet/crewlet/internal/email"
)

// Where is the column that finds what f names among the fewest others, and the key in it.
// A store reads the rows there, and [Picks] says which of them f names. A filter that names
// no email, thread, address or agent has none.
func Where(v View, f email.Filter) (Column, string) {
	switch {
	case f.ID != uuid.Nil:
		return ColumnID, idKey(f.ID)
	case f.Ref != "":
		return ColumnRef, f.Ref
	case f.Thread != uuid.Nil:
		return ColumnThread, idKey(f.Thread)
	case !f.Address.IsZero():
		return ColumnAddress, keyOf(v, ColumnAddress, f.Address.Key())
	case f.Agent != "":
		return ColumnAgent, f.Agent
	}
	return "", ""
}
