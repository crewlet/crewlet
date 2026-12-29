package executor

import "slices"

// backgroundShells is the shells a run left in the background, off its
// harness's own records, and those still running as the run ended, stopped with
// it, for the next turn to be told of. A decoder embeds it.
type backgroundShells struct {
	running []backgroundShell
	stopped []backgroundShell
}

// backgroundShell is one, by the harness's id for it and the command it runs.
type backgroundShell struct{ id, command string }

// shellStarted says the shell id runs command, "" where the harness named none.
func (s *backgroundShells) shellStarted(id, command string) {
	if id != "" && len(s.running) < maxPendingCalls {
		s.running = append(s.running, backgroundShell{id: id, command: command})
	}
}

// shellEnded says the shell id ended by itself, or the model stopped it.
func (s *backgroundShells) shellEnded(id string) {
	s.running = slices.DeleteFunc(s.running, func(sh backgroundShell) bool { return sh.id == id })
}

// shellStopped says the shell id ran until the run's end, known by command
// where nothing said it started: once, though two records may say so, the run's
// script's and its harness's.
func (s *backgroundShells) shellStopped(id, command string) {
	if slices.ContainsFunc(s.stopped, func(sh backgroundShell) bool { return sh.id == id }) {
		return
	}
	for _, sh := range s.running {
		if sh.id == id {
			command = firstNonBlank(sh.command, command)
		}
	}
	s.shellEnded(id)
	if len(s.stopped) < maxPendingCalls {
		s.stopped = append(s.stopped, backgroundShell{id: id, command: command})
	}
}

// shellsNamed says every shell that ran until the run's end was named: another ended
// by itself.
func (s *backgroundShells) shellsNamed() { s.running = nil }

// shellsLeft says the run ended with every shell that runs.
func (s *backgroundShells) shellsLeft() {
	for len(s.running) > 0 {
		s.shellStopped(s.running[0].id, "")
	}
}

// shellsStopped implements [shellsStopper].
func (s *backgroundShells) shellsStopped() []string {
	var names []string
	for _, sh := range s.stopped {
		names = append(names, firstNonBlank(sh.command, sh.id))
	}
	return names
}

// shellsStopper is a decoder that knows which background shells a run that
// ended on its own was still running, which its end stopped: each one's command,
// else its id.
type shellsStopper interface{ shellsStopped() []string }

// shellRuns is whether the shell id runs.
func (s *backgroundShells) shellRuns(id string) bool {
	return slices.ContainsFunc(s.running, func(sh backgroundShell) bool { return sh.id == id })
}
