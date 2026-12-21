package store

import turso "turso.tech/database/tursogo"

// ErrConstraint is a statement the driver refused for a constraint: a UNIQUE,
// CHECK, NOT NULL or other one, all under this one mark (measured), so the
// kind is in the words after it alone ("UNIQUE constraint failed: t.c"). A
// caller reads the words only behind the mark, so text a store's own values
// put in another error never reads as a constraint.
var ErrConstraint = turso.ErrTursoConstraint
