package repoconfig

import (
	"errors"
	"fmt"
	"net/url"
	"strings"
	"unicode/utf8"
)

// RemotePrefix opens every key [RemoteKey] gives.
const RemotePrefix = "git:"

// ErrRemote is a remote [RemoteKey] cannot name.
var ErrRemote = errors.New("repoconfig: not a remote git fetches over the network")

// defaultPorts are the ports a URL of each scheme git dials over the network
// names by leaving its port out, so writing one out keys the same repository.
var defaultPorts = map[string]string{"https": "443", "http": "80", "ssh": "22", "git": "9418"}

// RemoteKey names the repository at the git remote raw (package doc): a URL
// of a network scheme or the scp form `[user@]host:path`, never a local path
// or file://. Its errors never quote raw, which may carry a credential.
func RemoteKey(raw string) (string, error) {
	if raw == "" || !oneWord(raw) {
		return "", remoteErr("a remote is one word of URL text: no space, control character or backslash")
	}
	var host, p string
	if strings.Contains(raw, "://") {
		u, err := url.Parse(raw)
		if err != nil {
			return "", remoteErr("the remote is not a URL; write it https://<host>/<path> or <user>@<host>:<path>")
		}
		def, network := defaultPorts[u.Scheme]
		switch {
		case !network:
			return "", remoteErr("the remote's scheme is not one git fetches over the network; a local path or file:// names no repository another machine shares")
		case u.Opaque != "" || u.Hostname() == "":
			return "", remoteErr("the remote names no host; write it https://<host>/<path>")
		case u.RawQuery != "" || u.ForceQuery || u.Fragment != "":
			return "", remoteErr("the remote has a query or a fragment, which names no repository")
		}
		host = strings.ToLower(u.Hostname())
		if strings.Contains(host, ":") {
			host = "[" + host + "]"
		}
		if !validHost(host) {
			return "", remoteErr("the remote's host is not a host name or an address")
		}
		if port := u.Port(); port != "" && port != def {
			host += ":" + port
		}
		p = u.Path
	} else {
		rest := raw
		if at := strings.IndexByte(rest, '@'); at >= 0 && at < strings.IndexAny(rest, ":/") {
			rest = rest[at+1:]
		}
		colon, end := strings.IndexByte(rest, ':'), strings.Index(rest, "]:")
		switch {
		case strings.HasPrefix(rest, "[") && end < 0:
			return "", remoteErr("the remote's bracketed host is not followed by ':' and a path")
		case strings.HasPrefix(rest, "["):
			host, p = "["+strings.ToLower(rest[1:end])+"]", rest[end+2:]
		case colon > 0 && !strings.Contains(rest[:colon], "/"):
			host, p = strings.ToLower(rest[:colon]), rest[colon+1:]
		default:
			return "", remoteErr("the remote is a local path; name the repository's https or ssh URL, or write it <user>@<host>:<path>")
		}
		if !validHost(host) {
			return "", remoteErr("the remote's host is not a host name or an address")
		}
	}
	p = strings.TrimRight(strings.TrimSuffix(strings.Trim(p, "/"), ".git"), "/")
	switch {
	case p == "":
		return "", remoteErr("the remote names a host but no repository on it")
	case !oneWord(p):
		return "", remoteErr("the remote's path, decoded, holds a space, control character or backslash")
	}
	for seg := range strings.SplitSeq(p, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return "", remoteErr("the remote's path holds an empty, '.' or '..' segment; write the repository's own path")
		}
	}
	return RemotePrefix + host + "/" + p, nil
}

// validHost reports whether a remote's host, lowercased, is a DNS name or an
// address (bracketed when IPv6), with no zone or other character a key
// should not carry.
func validHost(h string) bool {
	inner, bracketed := strings.CutPrefix(h, "[")
	if bracketed {
		inner = strings.TrimSuffix(inner, "]")
	}
	if inner == "" {
		return false
	}
	for _, c := range []byte(inner) {
		switch {
		case c >= 'a' && c <= 'z', c >= '0' && c <= '9', c == '.', c == '-', c == '_':
		case c == ':' && bracketed:
		default:
			return false
		}
	}
	return true
}

// remoteErr is [ErrRemote] saying why.
func remoteErr(why string) error { return fmt.Errorf("%w: %s", ErrRemote, why) }

// oneWord reports whether s is UTF-8 text with no space, control character or
// backslash, none of which a repository's name or a remote's spelling holds.
func oneWord(s string) bool {
	return utf8.ValidString(s) && !strings.ContainsFunc(s, func(r rune) bool { return r <= ' ' || r == 0x7f || r == '\\' })
}
