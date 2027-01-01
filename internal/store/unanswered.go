package store

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"

	turso "turso.tech/database/tursogo"
)

// Unanswered is whether err, of a read, is a store that gave no answer, so that the same read may succeed later: its file isn't
// open, its lock or a connection wasn't to be had, the caller's time was up, or the driver refused it for anything but a damaged
// file. THE DRIVER'S GENERIC ERROR IS ONE: it is what has no kind of its own, a passing fault of the disk among it. ANY OTHER
// FAILURE IS AN ANSWER about what the file holds, a value that doesn't decode or a file that is [Broken], and a caller may send
// somebody to replace the file for that one alone.
func Unanswered(err error) bool {
	if err == nil || Broken(err) {
		return false
	}
	for _, silent := range []error{ErrNoEstate, ErrBusy, turso.ErrTursoBusy, turso.ErrTursoInterrupt, turso.ErrTursoGeneric,
		turso.ErrTursoMisuse, turso.ErrTursoConstraint, turso.ErrTursoReadOnly, turso.ErrTursoDatabaseFull, sql.ErrConnDone,
		driver.ErrBadConn, context.Canceled, context.DeadlineExceeded} {
		if errors.Is(err, silent) {
			return true
		}
	}
	return classify(err) != causeFatal
}

// Broken is whether err, of a read, is the driver finding the file itself damaged: a page that is none, a file that is no database.
// A VALUE THAT DOESN'T DECODE IS NOT, since that fails above the driver, over a page it read. NOTHING MAY BE WRITTEN TO A BROKEN
// FILE: a write that meets such a page can end the whole process inside the driver.
func Broken(err error) bool {
	return errors.Is(err, turso.ErrTursoCorrupt) || errors.Is(err, turso.ErrTursoNotADb)
}
