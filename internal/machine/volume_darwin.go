package machine

import "golang.org/x/sys/unix"

// blockOf is what st counts its blocks in, which macOS's f_bsize is.
func blockOf(st *unix.Statfs_t) int64 { return int64(st.Bsize) }

// mountedOn is where the volume st read is mounted.
func mountedOn(st *unix.Statfs_t) string { return unix.ByteSliceToString(st.Mntonname[:]) }
