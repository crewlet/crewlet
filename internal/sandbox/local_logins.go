package sandbox

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"time"

	"github.com/crewlet/crewlet/internal/hostbox"
)

// Logins kept past their box. A login a run refreshed that could not be written back
// ([writeBackLogin]) is the only good copy there is: the vendor spent the shared one's
// refresh token for it. THE BOX ENDS ALL THE SAME, since one that stays holds its seat and
// its checkout for as long as a disk is full: its directory is renamed out of boxes/, which
// needs no room and is the one step that counts, its home goes back there to be removed as
// any box's is ([boxLayout.finishApart]), and the login's files and their record wait under
// logins/ for the next try ([retryLogins]).

const (
	// loginsDir holds them, beside boxes/ in the box root.
	loginsDir = "logins"
	// loginsApartMax is how long one waits: as long as a sealed box is kept, a turn's
	// session. A sign-in ends most sooner, being newer than what waits; this is for a
	// directory that never takes a write and a copy that never reads.
	loginsApartMax = 7 * 24 * time.Hour
	// loginRetryWait bounds one try's wait for the shared login's lock, which every writer
	// holds for milliseconds: a launch may be waiting, and there is a next try.
	loginRetryWait = time.Second
	// loginsLockWait bounds the wait for another pass over logins/, which one stuck shared
	// login holds up by loginRetryWait.
	loginsLockWait = 2 * loginRetryWait
)

// errEarlierRefresh says that a box's login was not tried at once: an older box's refresh of
// it waits still, and the newest of them goes first.
var errEarlierRefresh = errors.New("an earlier box's refresh of this login could not be written back either")

// apart is where the box's login waits once the box ended without writing it back. Its
// home's links are read by the name the home had: one in it may name it whole.
func (l boxLayout) apart() boxLayout {
	if l.seenHome == "" {
		l.seenHome = resolvedPath(l.home())
	}
	l.root = filepath.Join(filepath.Dir(filepath.Dir(l.root)), loginsDir, l.id)
	l.fixedHome = ""
	return l
}

// removeEnded removes a box that ended, unwritten being why a login its run refreshed was not
// written back ([collectCredentials]), nil for none: that login is kept first. An error is
// [removeBox]'s.
func (l boxLayout) removeEnded(ctx context.Context, unwritten error) error {
	if unwritten == nil {
		return removeBox(l)
	}
	kept, err := l.keepApart(ctx)
	switch {
	case !kept && errors.Is(unwritten, errEarlierRefresh):
		return l.removeEnded(ctx, l.writeBack(ctx, readCredentialMap(l)))
	case !kept:
		localLog.Error("local_sandbox_credential_lost", "sandbox_id", l.id, "error", unwritten.Error(),
			"unkept", fmt.Sprint(err), "detail", "a login this box's run refreshed could be neither written back nor "+
				"kept, so the shared one may be spent: sign in to it again")
		return removeBox(l)
	case errors.Is(unwritten, errEarlierRefresh):
		retryLogins(context.WithoutCancel(ctx), l)
	}
	if _, statErr := os.Lstat(l.apart().root); statErr == nil {
		localLog.Warn("local_sandbox_credential_writeback_failed", "sandbox_id", l.id, "error", unwritten.Error(),
			"kept", l.apart().root, "kept_until", time.Now().Add(loginsApartMax).UTC().Format(time.RFC3339),
			"detail", "the login this box's run refreshed is kept and written back once its shared directory "+
				"takes it; until then other runs on it may fail to sign in")
	}
	if err != nil {
		localLog.Warn("local_sandbox_credential_home_left", "sandbox_id", l.id, "path", l.apart().root,
			"error", err.Error(), "detail", "the box's files stay beside the login it kept until the next try")
	}
	return removeBox(l)
}

// keepApart renames the box out of boxes/, from where on its login is kept, and clears
// what is not the login away. False is a box that is where it was.
func (l boxLayout) keepApart(ctx context.Context) (bool, error) {
	if l.fixedHome != "" {
		return false, errors.New("the box's home is not in its directory")
	}
	// ITS RECORD'S TIME SAYS SINCE WHEN, nothing writing it again.
	now := time.Now()
	if err := os.Chtimes(l.credentialsFile(), now, now); err != nil {
		return false, err
	}
	to := l.apart()
	if err := os.MkdirAll(filepath.Dir(to.root), hostbox.DirMode); err != nil {
		return false, err
	}
	if err := os.Rename(l.root, to.root); err != nil {
		return false, err
	}
	l.loginStepped(loginKeptApart)
	unlock, err := lockLogins(context.WithoutCancel(ctx), filepath.Dir(to.root))
	if err != nil {
		return true, err
	}
	defer unlock()
	seeded, err := seededLogins(to)
	if err != nil {
		return true, err
	}
	_, err = to.finishApart(l.root, seeded)
	return true, err
}

// lockLogins takes the one lock of logins/, dir, beside it.
func lockLogins(ctx context.Context, dir string) (func(), error) {
	return hostbox.LockFile(ctx, dir+".lock", loginsLockWait, "another pass over the logins that wait there")
}

// apartName is the i-th login file's name, by its path's order in the box's record, among
// the records of a box that is kept apart.
func apartName(i int) string { return "login." + strconv.Itoa(i) }

// finishApart leaves of the box at l, which is kept apart, its login's files and their record:
// each file moved in beside the record, by renames alone, and then the home back to was, its
// place in boxes/, for [removeBox] and, where something stays, the orphan reaper. EACH STEP
// LEAVES THE LOGIN READABLE ([boxLayout.apartCopies]), so one cut short goes on at the next
// try. An error leaves the home where it is; true says that it is back at was now.
func (l boxLayout) finishApart(was string, seeded map[string]seededCredential) (back bool, err error) {
	root, err := os.OpenRoot(l.root)
	if absent(err) {
		return false, nil // written back and gone, by another pass
	} else if err != nil {
		return false, err
	}
	defer func() { _ = root.Close() }()
	if _, err = root.Lstat("home"); err == nil {
		if err = l.moveLogins(root, seeded); err != nil {
			return false, err
		}
		l.loginStepped(loginMovedApart)
		if err = os.Mkdir(was, hostbox.DirMode); err == nil {
			err = os.Rename(l.home(), filepath.Join(was, "home"))
		}
		back = err == nil
		if !back { // no room for a directory: what goes makes some
			if err = removeTree(root, "home"); err != nil {
				return false, err
			}
		}
	} else if !absent(err) {
		return false, err
	}
	keep := map[string]bool{credentialsRecord: true}
	for i := range len(seeded) {
		keep[apartName(i)] = true
	}
	records, err := os.ReadDir(l.records())
	for _, e := range records {
		if !keep[e.Name()] {
			err = errors.Join(err, removeTree(root, filepath.Join("records", e.Name())))
		}
	}
	return back, err
}

// moveLogins moves the box's copy of each file of seeded in beside the record. One the
// engine cannot place, or that is two files' at once, stays in the home, and so does that.
func (l boxLayout) moveLogins(root *os.Root, seeded map[string]seededCredential) error {
	held, err := l.copies(seeded, func(string, *unplacedLoginError) {})
	if err != nil {
		return err
	}
	placed := map[string]bool{}
	for _, c := range held {
		if c.at != "" && placed[c.at] {
			return fmt.Errorf("two files of the login lie at %s", c.at)
		}
		placed[c.at] = c.at != ""
	}
	for i, rel := range slices.Sorted(maps.Keys(seeded)) {
		name := filepath.Join("records", apartName(i))
		if _, err := root.Lstat(name); err == nil {
			continue // by a pass before
		}
		c := held[rel]
		switch {
		case c.nowhere && seeded[rel].Seed != "":
			return fmt.Errorf("%s leads to no place in the home", rel)
		case !c.present && c.err == nil:
			continue
		}
		if err := root.Rename(filepath.Join("home", c.at), name); err != nil {
			return fmt.Errorf("moving %s: %w", rel, err)
		}
	}
	return nil
}

// apartCopies is [boxLayout.copies] of a box kept apart, whose files may be moved already,
// and when the newest of them was last written.
func (l boxLayout) apartCopies(seeded map[string]seededCredential) (map[string]boxCopy, time.Time, error) {
	held, err := l.copies(seeded, func(string, *unplacedLoginError) {})
	if err != nil {
		return nil, time.Time{}, err
	}
	if held == nil {
		held = map[string]boxCopy{}
	}
	root, err := os.OpenRoot(l.root)
	if err != nil {
		return nil, time.Time{}, err
	}
	defer func() { _ = root.Close() }()
	var written time.Time
	for i, rel := range slices.Sorted(maps.Keys(seeded)) {
		name := filepath.Join("records", apartName(i))
		content, present, err := readBoxFile(root, name)
		if present || err != nil {
			held[rel] = boxCopy{loginFile: loginFile{at: rel, content: content, present: present, err: err}}
		} else if name = filepath.Join("home", held[rel].at); held[rel].at == "" {
			continue
		}
		if info, err := root.Lstat(name); err == nil && info.ModTime().After(written) {
			written = info.ModTime()
		}
	}
	return held, written, nil
}

// loginApart is one box's login that waits.
type loginApart struct {
	boxLayout
	was     string // its place in boxes/
	seeded  map[string]seededCredential
	held    map[string]boxCopy
	written time.Time
	since   time.Time
	// waits is why it waits on, nil once each of its logins is settled.
	waits error
}

// retryLogins tries every login that waits under like's box root once more: before a box is
// given one, and with every pass of the node's waiter. Each is judged as at its box's end, so
// one signed in to again, or out of, since is let go. What fails is not said again, but for
// one that waited [loginsApartMax], which is given up.
//
// THE NEWEST OF ONE LOGIN FIRST ([newestFirst]): boxes seeded alike may each have refreshed
// it, and the first written back is what the others are then too late for.
func retryLogins(ctx context.Context, like boxLayout) {
	dir := filepath.Dir(like.apart().root)
	if len(apartIn(dir)) == 0 {
		return
	}
	unlock, err := lockLogins(ctx, dir)
	if err != nil {
		return // another pass is at it
	}
	defer unlock()
	var all []*loginApart
	by := map[string][]*loginApart{}
	for _, id := range apartIn(dir) {
		b := openApart(like, id)
		all = append(all, b)
		for _, login := range loginsOf(sourcesOf(b.seeded)) {
			by[login.dir] = append(by[login.dir], b)
		}
	}
	for _, shared := range slices.Sorted(maps.Keys(by)) {
		retryLogin(ctx, shared, by[shared])
	}
	for _, b := range all {
		switch {
		case b.waits == nil:
		case time.Since(b.since) > loginsApartMax:
			localLog.Error("local_sandbox_credential_abandoned", "sandbox_id", b.id, "error", b.waits.Error(),
				"kept_since", b.since.UTC().Format(time.RFC3339), "detail", "a login this box's run refreshed "+
					"could not be written back for 7 days and is deleted: sign in to it again")
		default:
			continue
		}
		if err := b.discard(); err != nil {
			saysUnremoved(b.boxLayout, err)
		}
	}
}

// apartIn names the boxes whose logins wait in dir.
func apartIn(dir string) []string {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var ids []string
	for _, e := range entries {
		if e.IsDir() {
			ids = append(ids, e.Name())
		}
	}
	return ids
}

// openApart reads what waits of box id, clearing the rest of it away where that was cut short.
func openApart(like boxLayout, id string) *loginApart {
	was := filepath.Join(filepath.Dir(like.root), id)
	like.id, like.root = id, filepath.Join(filepath.Dir(like.apart().root), id)
	like.fixedHome, like.seenHome = "", resolvedPath(filepath.Join(was, "home"))
	if run, recorded, _ := recordedRun(like); recorded && run.Placement == Container {
		like.seenHome = DefaultHome
	}
	b := &loginApart{boxLayout: like, was: was, since: time.Now()}
	if info, err := os.Stat(like.credentialsFile()); err == nil {
		b.since = info.ModTime()
	}
	if b.seeded, b.waits = seededLogins(like); b.waits != nil {
		return b
	}
	if back, _ := like.finishApart(was, b.seeded); back {
		home := like
		home.root = was
		discardBox(home)
	}
	b.held, b.written, b.waits = like.apartCopies(b.seeded)
	return b
}

// retryLogin writes back the login of the shared directory dir from boxes, newest first. A
// shared login that does not take one takes none of the older either, which would pass for
// newer than it at the next try.
func retryLogin(ctx context.Context, dir string, boxes []*loginApart) {
	newestFirst(dir, boxes)
	var stuck error
	for _, b := range boxes {
		if b.held == nil {
			continue // unread, and it waits for that
		}
		if stuck != nil {
			b.waits = errors.Join(b.waits, stuck)
			continue
		}
		login := loginIn(b.seeded, dir)
		bounded, cancel := context.WithTimeout(ctx, loginRetryWait)
		got, err := writeBackLogin(bounded, b.boxLayout, login, b.seeded, b.held, b.commit)
		cancel()
		if err == nil {
			b.saysWriteBack(b.seeded, got)
			b.waits = errors.Join(b.waits, unplacedIn(login, b, got))
			continue
		}
		err = fmt.Errorf("writing back the login of %s: %w", dir, err)
		b.waits = errors.Join(b.waits, err)
		if !unreadIn(login, b.held) {
			stuck = err
		}
	}
}

// loginIn is the login of seeded whose shared directory is dir.
func loginIn(seeded map[string]seededCredential, dir string) boxLogin {
	for _, login := range loginsOf(sourcesOf(seeded)) {
		if login.dir == dir {
			return login
		}
	}
	return boxLogin{dir: dir}
}

// unreadIn reports whether a copy of one of login's files did not read: the box's own fault,
// which says nothing of the shared login.
func unreadIn(login boxLogin, held map[string]boxCopy) bool {
	for rel := range login.files {
		if held[rel].err != nil {
			return true
		}
	}
	return false
}

// unplacedIn is why b's copy of login is not settled by got, nil where it is: the run
// refreshed none of the files the engine can place, and one lies nowhere it can.
func unplacedIn(login boxLogin, b *loginApart, got map[string]writeBack) error {
	for _, outcome := range got {
		if outcome != writeBackIdle {
			return nil
		}
	}
	for _, rel := range slices.Sorted(maps.Keys(login.files)) {
		if b.held[rel].nowhere && b.seeded[rel].Seed != "" {
			return fmt.Errorf("%s leads to no place in the home", rel)
		}
	}
	return nil
}

// newestFirst sorts boxes by when each refreshed the login of dir: as its files say
// ([harnessprofile.FileRule.RefreshedAt]) where every box's do, else as they were last
// written.
func newestFirst(dir string, boxes []*loginApart) {
	said := map[*loginApart]float64{}
	for _, b := range boxes {
		files := loginIn(b.seeded, dir).files
		for _, rel := range slices.Sorted(maps.Keys(files)) {
			if at, ok := b.seeded[rel].Rule.RefreshedAt(b.held[rel].content); ok {
				said[b] = at
				break
			}
		}
	}
	slices.SortStableFunc(boxes, func(a, b *loginApart) int {
		if len(said) == len(boxes) && said[a] != said[b] {
			return cmp.Compare(said[b], said[a])
		}
		return b.written.Compare(a.written)
	})
}

// waitsFor reports whether a refresh of one of seeded's logins, by a box before this one,
// waits to be written back.
func (l boxLayout) waitsFor(seeded map[string]seededCredential) bool {
	dir := filepath.Dir(l.apart().root)
	for _, id := range apartIn(dir) {
		other := l
		other.root = filepath.Join(dir, id)
		waiting, err := seededLogins(other)
		if err != nil {
			continue
		}
		for _, login := range loginsOf(sourcesOf(seeded)) {
			if len(loginIn(waiting, login.dir).files) > 0 {
				return true
			}
		}
	}
	return false
}

// discard deletes a login that waits no more. A HOME STILL BESIDE IT GOES BACK TO boxes/,
// without the records that would have it kept again: files this process may never delete are
// the orphan reaper's to try once a grace, and not every pass's.
func (b *loginApart) discard() error {
	root, err := os.OpenRoot(filepath.Dir(b.root))
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	if err := removeTree(root, filepath.Join(b.id, "records")); err != nil {
		return err
	}
	if _, err := os.Lstat(b.home()); err == nil && os.Rename(b.root, b.was) == nil {
		b.loginStepped(loginLetGo)
		home := b.boxLayout
		home.root = b.was
		discardBox(home)
		return nil
	}
	return removeTree(root, b.id)
}

// RetryLogins writes back the logins of boxes that ended without ([retryLogins]).
func (l *Local) RetryLogins(ctx context.Context) { retryLogins(ctx, l.layoutOf("pass")) }

// loginRetrier is a backend whose boxes' logins may wait to be written back.
type loginRetrier interface {
	RetryLogins(ctx context.Context)
}

// RetryLogins has every backend that keeps logins past their boxes try them again, retired
// cells' too: the local cells share a root, and what one settled the next finds gone.
func (m *Manager) RetryLogins(ctx context.Context) {
	for _, providers := range []map[Placement]Provider{m.providers, m.retired} {
		for _, placement := range slices.Sorted(maps.Keys(providers)) {
			if r, ok := providers[placement].(loginRetrier); ok {
				r.RetryLogins(ctx)
			}
		}
	}
}
