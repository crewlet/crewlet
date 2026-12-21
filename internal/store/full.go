package store

import turso "turso.tech/database/tursogo"

// ErrFull is a statement the driver refused because the database could not
// grow: SQLite's SQLITE_FULL, which by its contract means the disk is full or
// max_page_count is reached. This driver marks the second alone (measured): a
// write the disk refuses for room reaches the caller as its I/O error, "no
// storage space", unmarked and with no errno
// (TestTheFullMarkIsAFileAtItsPageLimitNeverAFullDisk), which this package
// marks [syscall.ENOSPC] by its StorageFull kind ([volumeMark]). A store's
// rebuild, the one caller that sets max_page_count, names its page limit by
// it.
var ErrFull = turso.ErrTursoDatabaseFull
