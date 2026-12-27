package mailserver

import (
	"os"
	"testing"
)

func TestMain(m *testing.M) {
	DispatchIfWorker()
	os.Exit(m.Run())
}
