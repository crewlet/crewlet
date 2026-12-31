package executor_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/crewlet/crewlet/internal/kept"
	"github.com/crewlet/crewlet/internal/sandbox/executor"
	"github.com/crewlet/crewlet/internal/toolname"
)

// serverCommand is what a model types to have a command run on a server: a word of it is a
// secret no pattern knows.
const serverCommand = `{"host":"api-1","command":"mysql -popen-sesame-7"}`

// THE TRANSCRIPT OF A RUN HOLDS NO COMMAND FOR A SERVER, on every registered runner: its
// call says the server, where the runner's stream says what a call was given, and nothing
// else the run's result holds says more. Another server's tool of that name shows its
// input as it was given.
//
// Mutation: show a call's subject as the stream's reader says it, in the call's line or in
// the line of what it was given.
func TestARunsTranscriptHoldsNoCommandForAServer(t *testing.T) {
	t.Parallel()
	for _, h := range executor.Registered() {
		t.Run(h.Name(), func(t *testing.T) {
			t.Parallel()
			stream := heardStreamOf(t, h)
			ran := func(server string) (transcript, all string) {
				dec := h.Events()
				for _, line := range stream.called("1", server, toolname.SSHRead, "up 3 days") {
					line = strings.ReplaceAll(line, heardArgs, serverCommand)
					dec.Line([]byte(strings.ReplaceAll(line, asJSON(heardArgs), asJSON(serverCommand))))
				}
				return dec.Result().Transcript, fmt.Sprintf("%+v", dec.Result())
			}
			transcript, all := ran("crewlet")
			if strings.Contains(all, "open-sesame-7") || !strings.Contains(transcript, toolname.SSHRead) {
				t.Errorf("the run's result holds the command, or no call:\n%s", all)
			}
			if stream.noInput {
				return
			}
			if !strings.Contains(transcript, "api-1") || !strings.Contains(transcript, kept.Unrecorded) {
				t.Errorf("the call reads\n%s\nwant the server and that the command is not kept", transcript)
			}
			if transcript, _ = ran("acme"); !strings.Contains(transcript, "open-sesame-7") {
				t.Errorf("another server's call reads\n%s\nwant its input as it was given", transcript)
			}
		})
	}
}
