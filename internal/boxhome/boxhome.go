// Package boxhome tells whose a record is that a harness keeps in a directory
// out of its box's home, by the directory the record names: the engine's reading
// and the note helper's alike.
//
// SUCH A DIRECTORY MAY HOLD OTHER RUNS' RECORDS: another box's whose home links
// there too, or the person's own harness's. In the home every record is the
// box's, a harness the run's own shell started among them, and nothing here is
// asked. Outside it a record is the box's where it names a directory in the
// box's home, another box's where it names one in that box's home, and else
// nobody's to say: it may be the run's own, started elsewhere, or not, so its
// reader marks the run short and never leaves it out in silence.
//
// ONLY A DIRECT BOX HAS A HOME PATH OF ITS OWN. In a container or a pod every
// record names the one path, so what an operator's `run_args` mounts into
// several is charged to each that reads it.
//
// The note helper shares it, so it imports nothing outside the standard
// library, and the helper's builds stay small.
package boxhome

import (
	"path"
	"strings"
)

// Whose is whose a record is.
type Whose int

// What [Homes.Of] answers.
const (
	Unsaid  Whose = iota // names a directory in neither this box's home nor another's
	Own                  // the box's: the run's, or a harness's its shell started
	Another              // another box's
)

// Homes is one box's home under each path it has: as spelled, and with its links
// resolved, as a harness names the directory it started in.
type Homes []string

// Of is whose a record naming dir is, dir's own links resolved by the harness
// that wrote it. Another box's home is this one's with another box's name in it,
// `<boxes>/<box>/<home>`; a path that is not absolute and clean names nothing.
func (h Homes) Of(dir string) Whose {
	if !path.IsAbs(dir) || path.Clean(dir) != dir {
		return Unsaid
	}
	whose := Unsaid
	for _, home := range h {
		if dir == home || strings.HasPrefix(dir, home+"/") {
			return Own
		}
		boxes := path.Dir(path.Dir(home))
		rest, below := strings.CutPrefix(dir, boxes+"/")
		_, rest, named := strings.Cut(rest, "/")
		if boxes != "/" && below && named && strings.HasPrefix(rest+"/", path.Base(home)+"/") {
			whose = Another
		}
	}
	return whose
}
