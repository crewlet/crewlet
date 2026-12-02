package boxproto_test

import (
	"testing"

	"github.com/crewlet/crewlet/internal/boxproto"
)

// THE SERVICE'S ADDRESS CARRIES THE ENGINE'S TOKEN AND EVERY RUN'S
// CREDENTIALS, so plain http is admitted to a loopback host alone.
func TestABoxServiceIsReachedOverTLSOffThisHost(t *testing.T) {
	t.Parallel()
	for raw, ok := range map[string]bool{
		"https://boxes.example.com":       true,
		"https://boxes.example.com/api/":  true,
		"http://127.0.0.1:8080":           true,
		"http://[::1]:8080":               true,
		"http://localhost:8080":           true,
		"http://boxes.example.com":        false,
		"boxes.example.com":               false,
		"ftp://boxes.example.com":         false,
		"https://boxes.example.com/?a=b":  false,
		"https://user@boxes.example.com/": false,
	} {
		if _, err := boxproto.ServiceURL(raw); (err == nil) != ok {
			t.Errorf("ServiceURL(%q) = %v, want admitted %v", raw, err, ok)
		}
	}
}
