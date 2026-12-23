package engine

import (
	"fmt"
	"io"
	"os"
	"strings"
	"syscall"

	"github.com/crewlet/crewlet/internal/config"
)

// migrationTargetMax is the largest file a migration takes as its target:
// 1 MiB, all a Kubernetes Secret holds, and a Secret is the largest thing a
// Tier A file is mounted from. A file of settings is a few KiB.
const migrationTargetMax = 1 << 20

// migrationTargetFaults is how many faults of a target a refusal names. The
// first few find the mistake; a file that isn't Tier A has one at every key.
const migrationTargetFaults = 5

// migrationTarget loads the Tier A file a migration names, or refuses it by
// its path. A link to a file is followed, as a mounted Secret's files are links.
//
// A RULE OF THE REQUEST, NOT OF [config.LoadBootstrap]: a command may be
// handed its file through a pipe on purpose.
func (e *Engine) migrationTarget(path string) (*config.Bootstrap, error) {
	data, err := readMigrationTarget(path)
	if err != nil {
		return nil, err
	}
	target, err := config.ParseBootstrap(data, config.NewResolver(e.environment()))
	if err != nil {
		return nil, migrationRefused("the target file %s does not load: %s. `crewlet validate %s`, run on "+
			"this node's host with its environment, says what to change", path, whereFaulty(err), path)
	}
	return target, nil
}

// readMigrationTarget reads a target whole: a regular file of 1 byte to
// [migrationTargetMax]. What is checked is the open file and never the path,
// so the file checked is the file read.
func readMigrationTarget(path string) ([]byte, error) {
	// O_NONBLOCK: a named pipe opens at once and is refused below, where a
	// plain open would wait for its writer. A regular file reads the same.
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, migrationRefused("the target file cannot be opened: %v", err)
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	switch {
	case err != nil:
		return nil, migrationRefused("the target file cannot be read: %v", err)
	case !info.Mode().IsRegular():
		return nil, migrationRefused("the target %s is not a regular file; name the Tier A file itself", path)
	case info.Size() == 0:
		// BEFORE THE READ: a file the kernel makes up as it is read, such as
		// one under /proc, has no size, and is no Tier A file.
		return nil, migrationRefused("the target file %s is empty", path)
	}
	// One byte past the bound tells a file at it from a larger one, whatever
	// its size was when it was opened.
	data, err := io.ReadAll(io.LimitReader(f, migrationTargetMax+1))
	switch {
	case err != nil:
		return nil, migrationRefused("the target file cannot be read: %v", err)
	case len(data) > migrationTargetMax:
		return nil, migrationRefused("the target file %s is larger than 1 MiB, the most a migration reads", path)
	}
	return data, nil
}

// whereFaulty says where a target fails its rules and how, by setting, kind
// and line. Never in the rules' own words: they quote the value they refuse,
// and a Tier A file's values include the node's credentials.
func whereFaulty(err error) string {
	problems := config.Problems(err)
	said := make([]string, 0, migrationTargetFaults+1)
	for i, p := range problems {
		if i == migrationTargetFaults {
			said = append(said, fmt.Sprintf("and %d more", len(problems)-i))
			break
		}
		at := p.Path
		if at == "" {
			at = "the document"
		}
		if p.Line > 0 {
			at += fmt.Sprintf(" on line %d", p.Line)
		}
		said = append(said, fmt.Sprintf("%s (%s)", at, p.Kind))
	}
	return strings.Join(said, ", ")
}
