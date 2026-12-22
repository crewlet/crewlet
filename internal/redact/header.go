package redact

import (
	"encoding/base64"
	"strings"
)

// minDerivedSecret is the shortest piece [HeaderSecrets] derives from a Basic
// credential (user:password, and the password), and [Lines] from a value: no vendor issues a shorter
// credential, and taking a shorter word (a user named git, a password of x) out
// of every line would make what it is taken out of unreadable.
const minDerivedSecret = 8

// HeaderSecrets is what a request's header of value carries that its server may
// repeat, for [Withhold] to take out of what the server said: the value whole;
// the credential after its scheme, which a server echoing it most likely prints;
// and what a Basic one encodes, user:password and the password alone, each at
// least [minDerivedSecret] long. Nothing for an empty value.
func HeaderSecrets(value string) []string {
	if value == "" {
		return nil
	}
	out := []string{value}
	scheme, credential, _ := strings.Cut(value, " ")
	if credential = strings.Trim(credential, " \t"); credential == "" {
		return out
	}
	out = append(out, credential)
	if !strings.EqualFold(scheme, "Basic") {
		return out
	}
	decoded, err := base64.StdEncoding.DecodeString(credential)
	if err != nil {
		return out
	}
	_, password, _ := strings.Cut(string(decoded), ":")
	for _, piece := range []string{string(decoded), password} {
		if len(piece) >= minDerivedSecret {
			out = append(out, piece)
		}
	}
	return out
}
