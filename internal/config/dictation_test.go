package config

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"
)

// THE ZERO BLOCK IS DICTATION ON, with no setup: that is the product.
func TestAnUnsetDictationBlockIsOn(t *testing.T) {
	var d Dictation
	if !d.On() || d.RecognizerDirFor(Store{}) != "" {
		t.Errorf("the zero block is on %v, recognizer dir %q", d.On(), d.RecognizerDirFor(Store{}))
	}
	if err := d.validate(field("dictation")); err != nil {
		t.Errorf("the zero block is refused: %v", err)
	}
	off := false
	if (Dictation{Enabled: &off}).On() {
		t.Error("enabled: false still serves dictation")
	}
}

// A DIRECTORY NO PATH CAN BE IS REFUSED, naming the field.
func TestAnEndlessRecognizerDirIsRefused(t *testing.T) {
	err := (&Dictation{RecognizerDir: strings.Repeat("x", 4097)}).validate(field("dictation"))
	if got := Problems(err); !errors.Is(err, ErrOutOfRange) || len(got) != 1 || got[0].Path != "dictation.recognizer_dir" {
		t.Errorf("%v does not refuse dictation.recognizer_dir alone", err)
	}
}

// A RELATIVE RECOGNIZER DIRECTORY IS THE STORE'S, as the snapshots' is: the same
// file applied to a container and a shell names one directory.
func TestARelativeRecognizerDirIsResolvedAgainstTheStore(t *testing.T) {
	store := Store{Path: filepath.Join("/var", "lib", "crewlet", "crewlet.db")}
	if got := (Dictation{RecognizerDir: "models"}).RecognizerDirFor(store); got != filepath.Join("/var", "lib", "crewlet", "models") {
		t.Errorf("relative recognizer_dir resolved to %s", got)
	}
	if got := (Dictation{RecognizerDir: "/opt/speech/"}).RecognizerDirFor(store); got != "/opt/speech" {
		t.Errorf("absolute recognizer_dir resolved to %s", got)
	}
}
