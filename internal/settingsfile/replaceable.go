package settingsfile

import (
	"errors"
	"fmt"
	"os"
	"os/user"
	"path/filepath"
	"slices"
	"strconv"
	"syscall"

	"golang.org/x/sys/unix"
)

// A SETTINGS FILE IS REPLACED, NEVER WRITTEN INTO: a new file is put beside it and takes its name,
// so that whoever reads it finds the one text or the other, and a full disk or a crash leaves the
// one that was there. So what counts is the folder, and that the new file is as the old one was: its
// owner's and its group's, or who could read or edit it before no longer can.

// Fixed is a settings file this process can't put another in the place of.
type Fixed struct {
	Path string
	// Why is what keeps it from that, in a sentence's words.
	Why string
}

func (f *Fixed) Error() string { return "settingsfile: " + f.Path + " can't be replaced: " + f.Why }

// Replaceable is nil where this process could put another file in the place of this one, and a
// [*Fixed] where it couldn't. Any other error is that this can't be told.
func (f *File) Replaceable() error {
	is, err := os.Stat(f.path)
	if err != nil {
		return fmt.Errorf("settingsfile: look at %s: %w", f.path, err)
	}
	owned, ok := is.Sys().(*syscall.Stat_t)
	if !ok {
		return fmt.Errorf("settingsfile: whose %s is can't be told on this system", f.path)
	}
	groups, err := os.Getgroups()
	if err != nil {
		return fmt.Errorf("settingsfile: which groups this process is in: %w", err)
	}
	dir := filepath.Dir(f.target)
	why := lying{
		file: is.Mode().IsRegular() && f.target != "", mounted: mountedAlone(f.target), dir: dir,
		closed: unix.Faccessat(unix.AT_FDCWD, dir, unix.W_OK|unix.X_OK, unix.AT_EACCESS),
		owner:  int(owned.Uid), group: int(owned.Gid),
		user: os.Geteuid(), groups: append(groups, os.Getegid()),
	}.why()
	if why == "" {
		return nil
	}
	return &Fixed{Path: f.path, Why: why}
}

// lying is how a settings file lies on its machine, and who would replace it.
type lying struct {
	// file is that it is one, and no pipe, and mounted that something was mounted right there.
	file, mounted bool
	// dir is its folder, and closed why that takes no other file, nil where it does.
	dir          string
	closed       error
	owner, group int
	// user is whom this process runs as, and groups which it is in.
	user   int
	groups []int
}

// why is what keeps the file from being replaced, empty where nothing does.
func (l lying) why() string {
	const root = 0
	switch {
	case !l.file:
		return "what is there is no file"
	case l.mounted:
		return "it is mounted by itself, and nothing takes the place of a mount: mount the folder it is in instead"
	case errors.Is(l.closed, unix.EROFS):
		return "its folder, " + l.dir + ", is mounted to be read only"
	case errors.Is(l.closed, unix.EACCES):
		return fmt.Sprintf("the engine runs as %s, who may not write to its folder, %s", userName(l.user), l.dir)
	case l.closed != nil:
		return fmt.Sprintf("its folder, %s, takes no other file: %v", l.dir, l.closed)
	case l.user == root:
		return ""
	case l.owner != l.user:
		return fmt.Sprintf("it is %s's, and the engine runs as %s, whose the new file would be", userName(l.owner),
			userName(l.user))
	case !slices.Contains(l.groups, l.group):
		return fmt.Sprintf("it is the group %s's, which %s isn't in and couldn't give the new file to",
			groupName(l.group), userName(l.user))
	}
	return ""
}

// sameAccess makes to whose as is, its group's, and open to whom that is.
func sameAccess(as, to *os.File) error {
	is, err := as.Stat()
	if err != nil {
		return err
	}
	made, err := to.Stat()
	if err != nil {
		return err
	}
	whose, ok := is.Sys().(*syscall.Stat_t)
	ours, known := made.Sys().(*syscall.Stat_t)
	if !ok || !known {
		return errors.New("whose they are can't be told on this system")
	}
	if whose.Uid != ours.Uid || whose.Gid != ours.Gid {
		if err = to.Chown(int(whose.Uid), int(whose.Gid)); err != nil {
			return err
		}
	}
	if err = sameAccessList(as, to); err != nil {
		return err
	}
	return to.Chmod(is.Mode().Perm()) // Last, because both of the others change it.
}

// userName is what the machine calls the user id is, and the number where it has no name for it.
func userName(id int) string {
	if known, err := user.LookupId(strconv.Itoa(id)); err == nil {
		return known.Username
	}
	return "user " + strconv.Itoa(id)
}

func groupName(id int) string {
	if known, err := user.LookupGroupId(strconv.Itoa(id)); err == nil {
		return known.Name
	}
	return strconv.Itoa(id)
}
