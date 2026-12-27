package walled

import (
	"os"
	"testing"
)

// standIns are what a case starts this binary as, by the word it is started with.
var standIns = map[string]func(){}

func TestMain(m *testing.M) {
	if len(os.Args) > 1 {
		if does := standIns[os.Args[1]]; does != nil {
			does()
			os.Exit(0)
		}
	}
	os.Exit(m.Run())
}
