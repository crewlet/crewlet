package executor

import (
	"maps"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/crewlet/crewlet/internal/executorkeep"
	"github.com/crewlet/crewlet/internal/sandbox"
	"github.com/crewlet/crewlet/internal/shellword"
)

// A PACKAGE is a directory right below a harness's folder ([memoryFolder.Packages]) that the harness
// fetched whole, with a record of where it had it from. THE SEAT KEEPS WHERE IT IS FROM, never its files,
// as a person's settings keep a plugin: they are another's, may be more than a set holds, and a copy of
// them would grow old. So a listing reads the record of one and nothing else, a take keeps of it what names
// the source, and a launch puts that into a new box, whose harness fetches the rest.
//
// IN A KEPT BOX one from the source the seat has stands as it is, with the record its harness wrote, and one
// the seat has no more goes whole, as does one in the place of what the box's setup left.

// packages is how a harness marks such a directory.
type packages struct {
	// Record is the name of the file in each that says where it is from.
	Record string

	// Fetched is a line the record of one the harness fetched holds, as `grep -E` and Go read it alike. A
	// directory whose record has none, or that has no record, is the run's own and kept with its files.
	Fetched string

	// Source is what a record says of where its package is from, always written alike, "" for none.
	Source func(record string) string
}

// packageDir is the directory p, a stored path, lies in that is right below a folder of row's with packages, and
// how they are marked there; "" for one in none.
func (row memoryStore) packageDir(p string) (string, *packages) {
	for _, s := range row.Scopes {
		if s.Folder == nil || s.Folder.Packages == nil || !within(p, s.stored()) {
			continue
		}
		if name, _, below := strings.Cut(s.below(p), "/"); below {
			return path.Join(s.stored(), name), s.Folder.Packages
		}
	}
	return "", nil
}

// recordAt is the packages of row's whose record p, a stored path, would be, nil for none.
func (row memoryStore) recordAt(p string) *packages {
	if dir, of := row.packageDir(p); of != nil && p == path.Join(dir, of.Record) {
		return of
	}
	return nil
}

// packagesIn is each directory of files, a text by its stored path, that is a package.
func (row memoryStore) packagesIn(files map[string]string) map[string]bool {
	out := map[string]bool{}
	for p, text := range files {
		// A NUL ENDS A LINE for a grep, which reads a file that holds one all the same.
		if of := row.recordAt(p); of != nil &&
			regexp.MustCompile("(?m)"+of.Fetched).MatchString(strings.ReplaceAll(text, "\x00", "\n")) {
			out[path.Dir(p)] = true
		}
	}
	return out
}

// packageRecords is the name of each record of row's packages.
func (row memoryStore) packageRecords() []string {
	var out []string
	for _, s := range row.Scopes {
		if s.Folder != nil && s.Folder.Packages != nil {
			out = append(out, s.Folder.Packages.Record)
		}
	}
	return out
}

// passPackages has m hold of each package its record alone, whatever else the listing read of it: the
// shell passes over the rest only to keep it from the bounds of the seat's ([packagesPassed]).
func (m *memoryRead) passPackages(row memoryStore) {
	if m.packages = row.packagesIn(m.files); len(m.packages) == 0 {
		return
	}
	rest := func(p string) bool {
		dir, _ := row.packageDir(p)
		return m.packages[dir] && row.recordAt(p) == nil
	}
	maps.DeleteFunc(m.files, func(p, _ string) bool { return rest(p) })
	maps.DeleteFunc(m.misnamed, func(p, _ string) bool { return rest(p) })
	maps.DeleteFunc(m.executable, func(p string, _ bool) bool { return rest(p) })
	for _, named := range []*[]string{&m.tooLarge, &m.unread, &m.links, &m.never} {
		*named = slices.DeleteFunc(*named, rest)
	}
}

// packagesPassed is the shell that has a listing's find pass over what the packages in dir hold beside
// their records, by words added to "$@", with tmp a directory of the listing's own. ONE PROGRAM FOR THEM
// ALL. At most as many as a set holds files, so that find is handed no more than it takes.
func packagesPassed(dir, tmp string, of *packages) string {
	q := shellword.Quote
	return strings.NewReplacer("DIR", q(dir), "RECORD", q(of.Record), "LITERAL", q(findLiteral(of.Record)), "FETCHED", q(of.Fetched),
		"MOST", strconv.Itoa(executorkeep.HarnessSetMaxFiles), "FOUND", q(path.Join(tmp, "packages"))).Replace(
		`( set --; for crp in DIR/*/RECORD DIR/.[!.]*/RECORD DIR/..?*/RECORD; do case $crp in *'
'*) continue ;; esac; [ ! -f "$crp" ] || [ -L "$crp" ] || set -- "$@" "$crp"; done
[ "$#" = 0 ] || grep -lE -e FETCHED -- "$@" 2> /dev/null | head -n MOST | sed 's/[][*?\\]/\\&/g' ) > FOUND
while IFS= read -r crp; do crp=${crp%/*}; set -- "$@" -path "$crp/*" ! -path "$crp/"LITERAL -prune -o; done < FOUND; `)
}

// fromSource reports whether the package whose record lies at p, in the box read lists, is from the source
// that stored, the seat's record of it, names.
func (row memoryStore) fromSource(paths Paths, read memoryRead, p, stored string) bool {
	of := row.recordAt(p)
	return of != nil && stored != "" && read.packages[path.Dir(p)] && paths.kept(of.Source(read.files[p])) == stored
}

// packagesGone is each directory a clear removes whole for a package: one whose record is none of kept, and one
// the clear puts something of the setup's back into (putBack) that is a package or was the setup's. What is put
// back of a package is its record, and the harness fetches the rest: half of two would be neither.
func (row memoryStore) packagesGone(paths Paths, read memoryRead, kept map[string]bool, setup map[string]setupFile,
	putBack []string) []string {

	gone := map[string]bool{}
	for dir := range read.packages {
		gone[dir] = !slices.ContainsFunc(row.packageRecords(), func(record string) bool { return kept[path.Join(dir, record)] })
	}
	for _, f := range putBack {
		p := strings.TrimPrefix(path.Join(paths.Home, f), row.Root(paths)+"/")
		dir, _ := row.packageDir(p)
		if dir == "" {
			continue
		}
		alone := true // the setup's listing held of it the record alone, as it does of a package
		for other := range setup {
			alone = alone && (other == f || !within(other, row.homeRel(paths, dir)))
		}
		gone[dir] = gone[dir] || read.packages[dir] || alone && row.recordAt(p) != nil
	}
	maps.DeleteFunc(gone, func(_ string, goes bool) bool { return !goes })
	return slices.Sorted(maps.Keys(gone))
}

// blockPackages adds to blocked ([memoryStore.blocked]) each of files that lies where the seat (seats) or the
// box's setup (setups) has a package, and anything of the setup's (delivered) stands: that one's it is.
func (row memoryStore) blockPackages(blocked, seats, setups map[string]bool, delivered map[string]string,
	files []sandbox.HarnessMemoryFile) {

	taken := map[string]bool{}
	for p := range delivered {
		if dir, _ := row.packageDir(p); seats[dir] || setups[dir] {
			taken[dir] = true
		}
	}
	for _, f := range files {
		if dir, _ := row.packageDir(f.Path); taken[dir] {
			blocked[f.Path] = true
		}
	}
}
