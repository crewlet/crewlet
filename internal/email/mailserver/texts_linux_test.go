package mailserver

import (
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

// A TEXT IS GONE WITH THE ENGINE, WHATEVER ENDS THAT, whole or half: nothing of a stranger's is
// left for whoever looks at the disk, and nobody has to look for it at the next start.
func TestATextIsGoneWithItsProcess(t *testing.T) {
	folder := t.TempDir()
	engine := exec.Command(os.Args[0], keeperCommand, folder)
	engine.Stderr = os.Stderr
	in, err := engine.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err := engine.StdoutPipe()
	if err == nil {
		err = engine.Start()
	}
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _, _ = engine.Process.Kill(), engine.Wait() }()
	said := make([]byte, len("whole and half"))
	_, err = io.WriteString(in, " and half")
	if err == nil {
		_, err = io.ReadFull(out, said)
	}
	if err != nil || string(said) != "whole and half" {
		t.Fatalf("it has %q, %v", said, err)
	}

	names := func() []os.DirEntry {
		t.Helper()
		all, err := os.ReadDir(folder)
		if err != nil {
			t.Fatal(err)
		}
		return all
	}
	if texts, all := textsOf(t, engine.Process.Pid, folder), names(); texts != 2 || len(all) > 0 {
		t.Errorf("while it has them there are %d texts in the folder, by the names %v", texts, all)
	}
	if err = engine.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = engine.Wait()
	if all := names(); len(all) > 0 {
		t.Errorf("once it was killed the folder has %v", all)
	}
}

// textsOf is how many files in a folder a process has open.
func textsOf(t *testing.T, pid int, folder string) (many int) {
	t.Helper()
	of := "/proc/" + strconv.Itoa(pid) + "/fd/"
	descriptors, err := os.ReadDir(of)
	if err != nil {
		t.Fatal(err)
	}
	for _, fd := range descriptors {
		if to, _ := os.Readlink(of + fd.Name()); strings.HasPrefix(to, folder+"/") {
			many++
		}
	}
	return many
}

// Nor can anybody in the engine give a text a name.
func TestATextGetsNoName(t *testing.T) {
	folder := t.TempDir()
	f, err := nameless(folder)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	if err = unix.Linkat(unix.AT_FDCWD, "/proc/self/fd/"+strconv.Itoa(int(f.Fd())), unix.AT_FDCWD, folder+"/name", unix.AT_SYMLINK_FOLLOW); err == nil {
		t.Error("it has one")
	}
}
