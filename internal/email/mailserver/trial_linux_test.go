package mailserver

import (
	"testing"
)

func TestATrialEmailPassesAllFourJobs(t *testing.T) {
	s := opened(t, Options{Folder: t.TempDir()})
	if err := s.Try(t.Context()); err != nil {
		t.Error(err)
	}
}
