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
	"strings"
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
	// loginLeftWait is how long files beside a login that waits no more, which nobody here
	// may delete, are left alone and unsaid between two tries: a box's own [DefaultHostGrace].
	loginLeftWait = DefaultHostGrace
)

// errEarlierRefresh says that a box's login was not tried at once: an older box's refresh of
// it waits still, and the newest of them goes first.
var errEarlierRefresh = errors.New("another box's refresh of this login could not be written back yet, and the newest goes first")

// behind is [errEarlierRefresh] for a box whose login waits for the one box l holds.
func (l boxLayout) behind(login boxLogin) error {
	return fmt.Errorf("%w: box %s's, for %s, kept at %s", errEarlierRefresh, l.id,
		filepath.Join(login.dir, strings.Join(login.names(), ", ")), l.root)
}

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

// beforeLogin is what comes before the box at l is given a login: the place it would wait in
// is made, and what waits there tried once more.
//
// MADE NOW AND NOT AS A LOGIN IS KEPT, which a full disk is one reason for: a rename into a
// directory that is there needs no room, and a new directory does. Where it can't be made the
// box is made all the same, and that is said.
func (l boxLayout) beforeLogin(ctx context.Context) {
	if l.fixedHome == "" { // else [boxLayout.keepApart] keeps none
		if err := makeLoginsDir(ctx, filepath.Dir(l.apart().root)); err != nil {
			localLog.Warn("local_sandbox_credential_unkeepable", "sandbox_id", l.id, "error", err.Error(),
				"detail", "a login this box's run refreshes is lost where it can't be written back as the box ends: "+
					"free space in the box root, or give the engine's user write permission there")
		}
	}
	retryLogins(ctx, l)
}

// makeLoginsDir makes dir, a box root's logins/, and the lock beside it.
func makeLoginsDir(ctx context.Context, dir string) error {
	made, err := os.Stat(dir)
	if err == nil && made.IsDir() {
		if _, err = os.Stat(dir + ".lock"); err == nil {
			return nil
		}
	}
	if err = os.MkdirAll(dir, hostbox.DirMode); err != nil {
		return err
	}
	unlock, err := hostbox.LockFile(ctx, dir+".lock", 0, "")
	var held *hostbox.LockWaitError
	if errors.As(err, &held) {
		return nil // it is there, then
	} else if err != nil {
		return err
	}
	unlock()
	return nil
}

// refreshed is the logins of seeded a box holds a refresh of by held, its copies, or a file
// that does not read and may be one, each with all its files. Any other has nothing to be
// written back: idle, deleted, or at no place in the home.
func refreshed(seeded map[string]seededCredential, held map[string]boxCopy) map[string]seededCredential {
	out := map[string]seededCredential{}
	for _, login := range loginsOf(sourcesOf(seeded)) {
		for rel := range login.files {
			rec, c := seeded[rel], held[rel]
			if rec.Seed == "" || c.err == nil && (!c.present || seedDigest(rec.Rule, c.content) == rec.Seed) {
				continue
			}
			for rel := range login.files {
				out[rel] = seeded[rel]
			}
			break
		}
	}
	return out
}

// holdsRefresh reports whether the box at l, given seeded, has a login still to be written
// back. NOT WHERE ANOTHER END OF IT CAME FIRST, a kill beside a close: that one took the
// login along, kept or written back, and the box, or its home without it.
func (l boxLayout) holdsRefresh(seeded map[string]seededCredential) bool {
	held, err := l.copies(seeded, func(string, *unplacedLoginError) {})
	return err != nil || len(refreshed(seeded, held)) > 0
}

// removeEnded removes a box that ended, given seeded, unwritten being why a login its run
// refreshed was not written back ([collectCredentials]), nil for none: that login is kept
// first. An error is [removeBox]'s.
func (l boxLayout) removeEnded(ctx context.Context, seeded map[string]seededCredential, unwritten error) error {
	if unwritten == nil {
		return removeBox(l)
	}
	kept, err := l.keepApart(ctx)
	switch {
	case !kept && errors.Is(unwritten, errEarlierRefresh):
		return l.removeEnded(ctx, seeded, l.writeBack(ctx, seeded))
	case !kept && !l.holdsRefresh(seeded):
		return removeBox(l)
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
			_ = root.Chmod("home", hostbox.DirMode) // moving a directory writes in it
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

// moveLogins moves the box's copy of each file of seeded in beside the record. One that lies
// nowhere in the home is a link there, which says so ([boxLayout.apartCopies]): what waits
// beside it is not judged as if it were deleted. One that is two files' stays in the home, and
// so does that.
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
			if err := root.Symlink(".", name); err != nil {
				return fmt.Errorf("recording that %s leads to no place in the home: %w", rel, err)
			}
			continue
		case !c.present && c.err == nil:
			continue
		}
		from := filepath.Join("home", c.at)
		err := root.Rename(from, name)
		if err != nil { // its directory may be one nobody may write in, as [removeTree] meets them
			_ = root.Chmod(filepath.Dir(from), hostbox.DirMode)
			err = root.Rename(from, name)
		}
		if err != nil {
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
		if info, err := root.Lstat(name); err == nil && info.Mode()&os.ModeSymlink != 0 {
			held[rel] = boxCopy{nowhere: true}
			continue
		}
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
//
// THE HOMES GO ONCE THE LOCK IS FREE: a large one takes longer to delete than a launch beside
// this waits for it, which would then be given the login the refresh spent.
func retryLogins(ctx context.Context, like boxLayout) {
	homes, _ := retryLocked(ctx, like, nil) // another pass is at it, else
	for _, home := range homes {
		discardBox(home)
	}
}

// writeBackAmong writes back held, the refreshes of seeded's logins that the box at l, which
// lives on, has in home, as one of those that wait: IT TAKES ITS PLACE AMONG THEM, or an older
// one, tried before it, would be what the newest is then too late for. Nil says that each of its
// own is settled, whatever waits still; [errEarlierRefresh], that one it may not pass is stuck,
// or, as behind says it, that another pass is at them.
func (l boxLayout) writeBackAmong(ctx context.Context, home *os.Root, seeded map[string]seededCredential,
	held map[string]boxCopy, behind error) error {

	own := &loginApart{boxLayout: l, seeded: seeded, held: held}
	for _, c := range held {
		if info, err := home.Lstat(c.at); c.at != "" && err == nil && info.ModTime().After(own.written) {
			own.written = info.ModTime()
		}
	}
	homes, err := retryLocked(context.WithoutCancel(ctx), l, own)
	for _, home := range homes {
		discardBox(home)
	}
	if err != nil {
		return fmt.Errorf("%w: %w", behind, err)
	}
	return own.waits
}

// retryLocked is retryLogins, own being a box that is tried among those that wait, nil for
// none, and is nobody's to discard. It answers the homes it put back in boxes/ to be removed,
// and an error where another pass held the lock.
func retryLocked(ctx context.Context, like boxLayout, own *loginApart) (homes []boxLayout, err error) {
	dir := filepath.Dir(like.apart().root)
	if own == nil && len(apartIn(dir)) == 0 {
		return nil, nil
	}
	unlock, err := lockLogins(ctx, dir)
	if err != nil {
		return nil, err
	}
	defer unlock()
	var all []*loginApart
	by := map[string][]*loginApart{}
	for _, id := range apartIn(dir) {
		at, was := apartLayout(like, id)
		if leftAlone(at) {
			continue
		}
		b, back := openApart(at, was)
		if back {
			homes = append(homes, b.inBoxes())
		}
		all = append(all, b)
	}
	tried := all
	if own != nil {
		tried = append(slices.Clone(all), own)
	}
	for _, b := range tried {
		for _, login := range loginsOf(sourcesOf(refreshed(b.seeded, b.held))) {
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
		back, err := b.discard()
		if back {
			homes = append(homes, b.inBoxes())
		}
		if err != nil {
			saysUnremoved(b.boxLayout, err)
			now := time.Now()
			_ = os.Chtimes(b.root, now, now) // [leftAlone] from now
		}
	}
	return homes, nil
}

// leftAlone reports whether l, under logins/, is what a discard could not delete, tried less
// than [loginLeftWait] ago. ITS RECORD WENT FIRST, so without one nothing waits there.
func leftAlone(l boxLayout) bool {
	if _, err := os.Lstat(l.credentialsFile()); !absent(err) {
		return false
	}
	info, err := os.Stat(l.root)
	return err == nil && time.Since(info.ModTime()) < loginLeftWait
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

// apartLayout is where the login of box id waits, under like's box root, and its place in
// boxes/.
func apartLayout(like boxLayout, id string) (at boxLayout, was string) {
	was = filepath.Join(filepath.Dir(like.root), id)
	like.id, like.root = id, filepath.Join(filepath.Dir(like.apart().root), id)
	like.fixedHome, like.seenHome = "", resolvedPath(filepath.Join(was, "home"))
	if run, recorded, _ := recordedRun(like); recorded && run.Placement == Container {
		like.seenHome = DefaultHome
	}
	return like, was
}

// openApart reads what waits at l, was being its box's place in boxes/, and goes on with a move
// there that was cut short. True says that the home is back at was.
func openApart(l boxLayout, was string) (b *loginApart, back bool) {
	b = &loginApart{boxLayout: l, was: was, since: time.Now()}
	if info, err := os.Stat(l.credentialsFile()); err == nil {
		b.since = info.ModTime()
	}
	if b.seeded, b.waits = seededLogins(l); b.waits != nil {
		return b, false
	}
	back, _ = l.finishApart(was, b.seeded)
	b.held, b.written, b.waits = l.apartCopies(b.seeded)
	return b, back
}

// inBoxes is b's box at its place in boxes/.
func (b *loginApart) inBoxes() boxLayout {
	l := b.boxLayout
	l.root = b.was
	return l
}

// retryLogin writes back the login of the shared directory dir from boxes, newest first. A
// shared login that does not take one takes none of the older either, which would pass for
// newer than it at the next try.
func retryLogin(ctx context.Context, dir string, boxes []*loginApart) {
	newestFirst(dir, boxes)
	var stuck error
	for _, b := range boxes {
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
			continue
		}
		err = fmt.Errorf("writing back the login of %s: %w", dir, err)
		b.waits = errors.Join(b.waits, err)
		if !unreadIn(login, b.held) {
			stuck = fmt.Errorf("%w: %w", b.behind(login), err)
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

// waitsFor is [errEarlierRefresh] where a refresh of one of seeded's logins, by a box before
// this one, waits to be written back, nil where none does. ONE THAT DOES NOT READ WAITS FOR
// ITSELF ALONE, as in a pass ([retryLogin]). It takes no lock: a file moved as it reads is
// found where it went, the home being read before the records.
func (l boxLayout) waitsFor(seeded map[string]seededCredential) error {
	if len(seeded) == 0 {
		return nil
	}
	for _, id := range apartIn(filepath.Dir(l.apart().root)) {
		other, _ := apartLayout(l, id)
		theirs, err := seededLogins(other)
		if err != nil {
			continue
		}
		held, _, err := other.apartCopies(theirs)
		if err == nil {
			theirs = refreshed(theirs, held)
		}
		for _, login := range loginsOf(sourcesOf(seeded)) {
			if theirs := loginIn(theirs, login.dir); len(theirs.files) > 0 && !unreadIn(theirs, held) {
				return other.behind(theirs)
			}
		}
	}
	return nil
}

// discard deletes a login that waits no more. A HOME STILL BESIDE IT GOES BACK TO boxes/,
// which true says, without the records that would have it kept again: files this process may
// never delete are the orphan reaper's to try once a grace, and not every pass's.
func (b *loginApart) discard() (back bool, err error) {
	root, err := os.OpenRoot(filepath.Dir(b.root))
	if err != nil {
		return false, err
	}
	defer func() { _ = root.Close() }()
	_ = root.Remove(filepath.Join(b.id, "records", credentialsRecord)) // the first to go: [leftAlone]
	if err := removeTree(root, filepath.Join(b.id, "records")); err != nil {
		return false, err
	}
	if _, err := os.Lstat(b.home()); err == nil && os.Rename(b.root, b.was) == nil {
		b.loginStepped(loginLetGo)
		return true, nil
	}
	return false, removeTree(root, b.id)
}

// RetryKeptLogins tries once more every login kept past its box under the box root of stateDir
// ([BoxRoot]), whichever cells the company runs: one that moved off this host's, restarted,
// has no [Local] to try them, and each goes after [loginsApartMax] all the same.
func RetryKeptLogins(ctx context.Context, stateDir string) error {
	root, err := absBoxRoot(stateDir)
	if err != nil {
		return err
	}
	retryLogins(ctx, boxLayout{id: "pass", root: filepath.Join(root, "boxes", "pass")})
	return nil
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
