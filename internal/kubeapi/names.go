package kubeapi

import (
	"fmt"
	"regexp"
	"strings"
)

var (
	dnsLabel      = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`)
	labelValue    = regexp.MustCompile(`^([A-Za-z0-9]([-A-Za-z0-9_.]*[A-Za-z0-9])?)?$`)
	labelName     = regexp.MustCompile(`^[A-Za-z0-9]([-A-Za-z0-9_.]*[A-Za-z0-9])?$`)
	digestPinning = regexp.MustCompile(`@sha256:[0-9a-f]{64}$`)
)

// DNSLabel is why s cannot name a namespace or a RuntimeClass segment (RFC
// 1123 label: at most 63 lowercase letters, digits and '-', starting and
// ending alphanumeric), or nil.
func DNSLabel(s string) error {
	if len(s) > 63 || !dnsLabel.MatchString(s) {
		return fmt.Errorf("%q is not a DNS label: at most 63 lowercase letters, digits and '-', "+
			"starting and ending with a letter or digit", s)
	}
	return nil
}

// Finalizer is why s cannot be a finalizer the engine sets: a qualified name
// with its own prefix (example.com/name), so it is no other party's, or nil.
func Finalizer(s string) error {
	prefix, name, ok := strings.Cut(s, "/")
	if !ok || DNSSubdomain(prefix) != nil || len(name) > 63 || !qualifiedName.MatchString(name) {
		return fmt.Errorf("%q is not a finalizer: a DNS subdomain, '/', and a name of at most 63 letters, "+
			"digits, '-', '_' and '.', starting and ending with a letter or digit", s)
	}
	return nil
}

var qualifiedName = regexp.MustCompile(`^[A-Za-z0-9]([-A-Za-z0-9_.]*[A-Za-z0-9])?$`)

// DNSSubdomain is why s cannot name a RuntimeClass (RFC 1123 subdomain: DNS
// labels joined by '.', at most 253 characters), or nil.
func DNSSubdomain(s string) error {
	if s == "" || len(s) > 253 {
		return fmt.Errorf("%q is not a DNS subdomain: 1 to 253 characters", s)
	}
	for _, label := range strings.Split(s, ".") {
		if !dnsLabel.MatchString(label) || len(label) > 63 {
			return fmt.Errorf("%q is not a DNS subdomain: DNS labels joined by '.'", s)
		}
	}
	return nil
}

// LabelKey is why s cannot be a label key (an optional DNS subdomain prefix
// and '/', then a name of at most 63 alphanumerics, '-', '_' and '.'), or nil.
func LabelKey(s string) error {
	prefix, name, prefixed := strings.Cut(s, "/")
	if !prefixed {
		name, prefix = prefix, ""
	}
	if prefixed && DNSSubdomain(prefix) != nil {
		return fmt.Errorf("%q is not a label key: its prefix before '/' must be a DNS subdomain", s)
	}
	if len(name) > 63 || !labelName.MatchString(name) {
		return fmt.Errorf("%q is not a label key: its name is at most 63 letters, digits, '-', '_' and '.', "+
			"starting and ending with a letter or digit", s)
	}
	return nil
}

// LabelValue is why s cannot be a label value (at most 63 alphanumerics, '-',
// '_' and '.', starting and ending alphanumeric, or empty), or nil.
func LabelValue(s string) error {
	if len(s) > 63 || !labelValue.MatchString(s) {
		return fmt.Errorf("%q is not a label value: at most 63 letters, digits, '-', '_' and '.', "+
			"starting and ending with a letter or digit", s)
	}
	return nil
}

// ImageByDigest is why image is not an image reference pinned by its sha256
// digest, or nil. A tag can be moved to other bytes after the document is
// applied; a digest names exactly the image that was reviewed.
func ImageByDigest(image string) error {
	switch {
	case strings.TrimSpace(image) != image || image == "" || strings.ContainsAny(image, " \t\n"):
		return fmt.Errorf("%q is not an image reference", image)
	case !digestPinning.MatchString(image):
		return fmt.Errorf("%q is not pinned by digest: write it as name@sha256:<64 hex digits>, "+
			"so every box runs exactly the image that was reviewed", image)
	}
	return nil
}
