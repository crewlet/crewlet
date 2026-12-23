package machine

import "golang.org/x/sys/unix"

// blockOf is what st counts its blocks in: f_frsize, as df reads it, which a
// few filesystems (some of FUSE's) give apart from f_bsize, the size they like
// to be read in. Zero is a kernel that fills only f_bsize.
func blockOf(st *unix.Statfs_t) int64 {
	if st.Frsize > 0 {
		return st.Frsize
	}
	return st.Bsize
}

// mountedOn is "": Linux's statfs does not say, and /proc/self/mountinfo does.
func mountedOn(*unix.Statfs_t) string { return "" }
