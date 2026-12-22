package boxhome

import "testing"

// A RECORD IS THE BOX'S WHERE ITS DIRECTORY LIES IN THE BOX'S HOME, by either of
// the home's paths and at a name's end alone: another box's home whose name goes
// on, or a directory beside the home, is not in it. Another box's is told by its
// place beside this one, and what is neither, or no clean absolute path, is
// unsaid.
//
// Mutations, each red: compare by the text alone; take the first path alone; take
// any path below the boxes for another box's; clean the path first.
func TestARecordIsWhoseHomeItsDirectoryLiesIn(t *testing.T) {
	t.Parallel()
	homes := Homes{"/srv/boxes/h1/home", "/data/boxes/h1/home"}
	for dir, want := range map[string]Whose{
		"/srv/boxes/h1/home":           Own,
		"/srv/boxes/h1/home/workspace": Own,
		"/data/boxes/h1/home/a/b":      Own,
		"/srv/boxes/h10/home":          Another,
		"/data/boxes/h2/home/work":     Another,
		"/srv/boxes/h1/home2":          Unsaid,
		"/srv/boxes/h2/home2/work":     Unsaid,
		"/srv/boxes/home":              Unsaid,
		"/srv/boxes/h2/tmp/home":       Unsaid,
		"/srv/boxes":                   Unsaid,
		"/tmp":                         Unsaid,
		"/":                            Unsaid,
		"":                             Unsaid,
		"srv/boxes/h1/home":            Unsaid,
		"/srv/boxes/h1/home/":          Unsaid,
		"/srv/boxes/h1/home/../../h2":  Unsaid,
		"/srv/boxes/h1//home":          Unsaid,
	} {
		if got := homes.Of(dir); got != want {
			t.Errorf("a record naming %q is %d, want %d", dir, got, want)
		}
	}
	// ONE HOME PATH IN EVERY BOX: its records are its reader's, the rest unsaid.
	pod := Homes{"/home/user"}
	for dir, want := range map[string]Whose{"/home/user/workspace": Own, "/home/other": Unsaid, "/work/user": Unsaid} {
		if got := pod.Of(dir); got != want {
			t.Errorf("in a box at /home/user a record naming %q is %d, want %d", dir, got, want)
		}
	}
}
