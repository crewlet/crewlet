package mailtext

import (
	"strings"
	"sync"
)

// Owner is the domain that stands for everybody at domain: the one that somebody registered,
// or the name that one customer has below a domain that a service shares out ([IsShared]). domain
// is in lower case, as [Address.Domain] is.
func Owner(domain string) string {
	own := Registered(domain)
	for IsShared(own) && own != domain {
		below := strings.TrimSuffix(domain, "."+own)
		own = below[strings.LastIndexByte(below, '.')+1:] + "." + own
	}
	return own
}

// IsShared is whether a service shares domain out among its customers, so that each name below it
// is another owner's. domain is in lower case.
func IsShared(domain string) bool { return shared()[domain] }

var shared = sync.OnceValue(func() map[string]bool {
	set := map[string]bool{}
	for _, name := range strings.Fields(sharedNames) {
		set[name] = true
	}
	return set
})

// sharedNames are the domains below which each customer of a service has a name that his
// email comes from until he brings his own, where the list at publicsuffix.org lacks them:
// those of Microsoft 365, of help desks and of Jira. It is closed and kept by hand. One that is
// missing in it is taken for the domain of one owner, and all its customers for him.
const sharedNames = `
onmicrosoft.com mail.onmicrosoft.com onmicrosoft.us mail.onmicrosoft.us onmicrosoft.de onmschina.cn partner.onmschina.cn
zendesk.com freshdesk.com zohodesk.com intercom-mail.com atlassian.net
`

// IsWithin is whether domain is of, or a name below it.
func IsWithin(domain, of string) bool {
	return of != "" && strings.HasSuffix("."+strings.ToLower(domain), "."+strings.ToLower(of))
}
