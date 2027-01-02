// Package nodeprogram is what a server that joins a company is given to run: the program that the node which answers it runs, the note helpers
// that go beside it, and the script that installs them and has systemd run Crewlet from then on (ADR-4776).
//
// THE PROGRAM IS THE ONE THAT RUNS HERE, even where another was installed in its place since. So a new server starts with the release that the
// company runs, whether that is a published one or not, and nobody has to find it. It can only be a machine of this one's system and processor.
//
// NOBODY HAS TO TRUST WHAT IS IN BETWEEN. The script holds the sum of each program ([Programs.Script]). Over https the script itself comes as the
// company's server sent it, and where the dashboard is opened over http the line holds the script's own sum ([Programs.Line]). Else whoever
// stands in between would have a program of theirs run on the new machine, and all that `crewlet join` proves (internal/nodejoin) would be for
// nothing.
//
// WHAT NEEDS ROOT IS IN THE SCRIPT, AND NOT IN A PROGRAM. It may be run as root, by a cloud provider's start-up script, and then makes the user
// that Crewlet runs as. What belongs to that user is never run or written by root, since the agents run as that user too.
package nodeprogram

import (
	"crypto/sha256"
	"debug/elf"
	_ "embed"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/crewlet/crewlet/internal/nodejoin"
	"github.com/crewlet/crewlet/internal/shellword"
)

// ScriptPath is where a new server gets the script.
const ScriptPath = "/join.sh"

// Self is the program that this process runs.
const Self = "/proc/self/exe"

// installed is what the program is called where the script puts it.
const installed = "crewlet"

//go:embed join.sh
var script string

// fillIn is the line of the script that its settings stand in the place of.
const fillIn = "#: what the server that gave it fills in\n"

// machines are the processors that there can be a line for, as `uname -m` says them.
var machines = map[elf.Machine]string{elf.EM_X86_64: "x86_64", elf.EM_AARCH64: "aarch64"}

// Programs are what this node gives.
type Programs struct {
	// Machine is the processor that they are for, as `uname -m` says it.
	Machine string

	loader string
	files  []file
}

// file is a program, KEPT OPEN: what was installed in its place since is another one, whose sum no script of this node's holds.
type file struct {
	name, sum string
	from      *os.File
	size      int64
}

// Open opens the program at self, which is a Linux one, and the files that go beside it, and sums each up.
func Open(self string, beside ...string) (_ *Programs, err error) {
	var p Programs
	defer func() {
		if err != nil {
			p.Close()
		}
	}()
	for i, path := range append([]string{self}, beside...) {
		name := filepath.Base(path)
		if i == 0 {
			name = installed
		}
		if err = p.add(name, path); err != nil {
			return nil, fmt.Errorf("nodeprogram: %w", err)
		}
	}
	// NOT CLOSED, which would close the file under it.
	of, err := elf.NewFile(p.files[0].from)
	if err != nil {
		return nil, fmt.Errorf("nodeprogram: read what machine %s is for: %w", self, err)
	}
	if p.Machine = machines[of.Machine]; p.Machine == "" {
		return nil, fmt.Errorf("nodeprogram: nothing is known of a machine for %s", of.Machine)
	}
	for _, part := range of.Progs {
		if part.Type != elf.PT_INTERP {
			continue
		}
		loader, err := io.ReadAll(part.Open())
		if err != nil {
			return nil, fmt.Errorf("nodeprogram: read what starts %s: %w", self, err)
		}
		p.loader = strings.TrimRight(string(loader), "\x00")
	}
	return &p, nil
}

func (p *Programs) add(name, path string) error {
	from, err := os.Open(path) //nolint:gosec // this process's own program, and what its install put beside it
	if err != nil {
		return err
	}
	p.files = append(p.files, file{name: name, from: from})
	is, sum := &p.files[len(p.files)-1], sha256.New()
	if is.size, err = io.Copy(sum, from); err != nil {
		return fmt.Errorf("read %s: %w", path, err)
	}
	is.sum = hex.EncodeToString(sum.Sum(nil))
	return nil
}

// Close closes the files.
func (p *Programs) Close() {
	for _, is := range p.files {
		_ = is.from.Close()
	}
}

// ErrNone is that this node has no program of that sum: it runs another release than the one that gave the script, or that one was replaced since.
var ErrNone = errors.New("nodeprogram: no program of this node's has that sum")

// Program is the one whose sum is sum, for one reader, and how many bytes it has.
func (p *Programs) Program(sum string) (io.Reader, int64, error) {
	for _, is := range p.files {
		if is.sum == sum {
			return io.NewSectionReader(is.from, 0, is.size), is.size, nil
		}
	}
	return nil, 0, ErrNone
}

// Script is what a new server runs to join the company whose dashboard is opened at address, with the code as its one argument. IT IS THE SAME
// EACH TIME, so that the sum in a line stays that of the script.
func (p *Programs) Script(address string) string {
	programs := make([]string, 0, len(p.files))
	for _, is := range p.files {
		programs = append(programs, is.name+" "+is.sum)
	}
	var set strings.Builder
	for _, one := range [][2]string{
		{"address", address},
		{"machine", p.Machine},
		{"loader", p.loader},
		{"given", nodejoin.SettingsMark},
		{"programs", strings.Join(programs, "\n")},
	} {
		fmt.Fprintf(&set, "%s=%s\n", one[0], shellword.Word(one[1]))
	}
	return strings.Replace(script, fillIn, set.String(), 1)
}

// Line is what somebody pastes on a new server for it to join with code.
func (p *Programs) Line(address, code string) string {
	at := shellword.Word(address + ScriptPath)
	if strings.HasPrefix(address, "https://") {
		return fmt.Sprintf("curl -fsS %s | sh -s -- %s", at, code)
	}
	sum := sha256.Sum256([]byte(p.Script(address)))
	return fmt.Sprintf("curl -fsSo join.sh %s && echo '%x  join.sh' | sha256sum -c && sh join.sh %s", at, sum, code)
}
