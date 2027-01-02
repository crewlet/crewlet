package engine

import (
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/crewlet/crewlet/internal/nodeprogram"
)

// THE LINE INSTALLS CREWLET WHERE THIS NODE HAS IT TO GIVE, and who has a code gets each program that the script names, for as long as the code lasts
// and no longer.
//
// Mutations, each red: show the line of a machine that has Crewlet; name no processor; give a program for an id that nobody made, or whose time is
// over; say of another release's program that the code is over.
func TestALineInstallsWhatThisNodeRuns(t *testing.T) {
	t.Parallel()
	f := joiningFleet(t)
	programs, err := nodeprogram.Open(nodeprogram.Self)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(programs.Close)
	f.joinPrograms = func() (*nodeprogram.Programs, error) { return programs, nil }
	joins := f.NodeJoins()
	made, err := joins.Start(t.Context(), ada)
	if err != nil || made.Command != "curl -fsS "+f.boot.API.ExternalURL+"/join.sh | sh -s -- "+made.Code || made.Installs != programs.Machine {
		t.Fatalf("a code is %+v, %v", made, err)
	}
	script, err := joins.Script()
	if err != nil || strings.Contains(script, made.Code) {
		t.Fatalf("the script is\n%s\n%v", script, err)
	}
	_, sum, _ := strings.Cut(script, "programs='crewlet ")
	sum, _, _ = strings.Cut(sum, "'")
	from, size, err := joins.Program(t.Context(), made.Join.ID, sum)
	if err != nil {
		t.Fatalf("the program of the script: %v", err)
	}
	if got, err := io.Copy(io.Discard, from); err != nil || got != size || size == 0 {
		t.Errorf("it is %d bytes of %d, %v", got, size, err)
	}
	if _, _, err := joins.Program(t.Context(), made.Join.ID, "abc"); !errors.Is(err, nodeprogram.ErrNone) {
		t.Errorf("another release's program: %v", err)
	}
	if _, _, err := joins.Program(t.Context(), "00000000", sum); !errors.Is(err, ErrNoJoin) {
		t.Errorf("without a code: %v", err)
	}
	f.passes(joinOpens + time.Second)
	if _, _, err := joins.Program(t.Context(), made.Join.ID, sum); !errors.Is(err, ErrNoJoin) {
		t.Errorf("once the code is over: %v", err)
	}
}
