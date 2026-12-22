package redact

import (
	"encoding/json"
	"maps"
	"slices"
)

// HandedValue is value, one a process was handed, as a scrub of what the process
// says takes it out: whole, then, where it is a JSON document, every string it
// holds ([DocumentStrings]), since either the file is printed or one string read
// out of it: an AWS session reaches a box as the document its credential_process
// prints, and its token printed bare matches no whole document and no shape. EVERY
// string, as only member names tell a credential from a setting and a secret under
// an unknown name would be kept, so a referenced key's project ID and client email
// go too; but for [googleConstants]. A short word is the caller's to leave out,
// whose bound holds for every value it looks for.
func HandedValue(value string) []string {
	strs, _ := DocumentStrings([]byte(value))
	return append([]string{value}, strs...)
}

// DocumentStrings is every string the JSON value doc holds — an object's members
// by name, an array's in order, depth first — and whether doc is one JSON value
// at all; of a Google credential file, every string but the values of the
// members its format fixes ([googleConstants]).
func DocumentStrings(doc []byte) ([]string, bool) {
	var tree any
	if err := json.Unmarshal(doc, &tree); err != nil {
		return nil, false
	}
	var out []string
	var walk func(any)
	walk = func(v any) {
		switch t := v.(type) {
		case string:
			out = append(out, t)
		case map[string]any:
			for _, key := range slices.Sorted(maps.Keys(t)) {
				walk(t[key])
			}
		case []any:
			for _, child := range t {
				walk(child)
			}
		}
	}
	members, isObject := tree.(map[string]any)
	typ, _ := members["type"].(string)
	constant := googleConstants(typ)
	if !isObject || constant == nil {
		walk(tree)
		return out, true
	}
	for _, key := range slices.Sorted(maps.Keys(members)) {
		if !slices.Contains(constant, key) {
			walk(members[key])
		}
	}
	return out, true
}

// googleConstants is, by the `type` a Google credential file declares itself
// by, the members whose values its format fixes: a service-account key's
// `type`, the endpoints its token is asked of and its certificates are read
// from, and its universe; an Application Default Credentials login's
// (`authorized_user`, Antigravity CLI's sign-in) `type`, token endpoint and
// universe. The same in every file of a universe, published, opening nothing;
// scrubbed, they would blank every googleapis.com URL the seat's tools print.
// One closed list per format the engine signs in with, decided on the declared
// `type` alone. The rest (a private key and its id, a client's email, id and
// secret, a refresh token, a project, a certificate URL naming the email) goes,
// as does every string of any other format, its `type` included. A function, so
// that a program which reads no document pays nothing at its start.
func googleConstants(typ string) []string {
	switch typ {
	case "service_account":
		return []string{"type", "auth_uri", "token_uri", "auth_provider_x509_cert_url", "universe_domain"}
	case "authorized_user":
		return []string{"type", "token_uri", "universe_domain"}
	}
	return nil
}
