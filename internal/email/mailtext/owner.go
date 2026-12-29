package mailtext

import (
	"slices"
	"strings"
)

// Owner is the domain that stands for everybody at domain: the one that somebody registered,
// or the name that one customer has below a domain that a service shares out ([IsShared]), which
// may lie deeper than what the service registered. domain is in lower case, as [Address.Domain] is.
func Owner(domain string) string {
	own := Registered(domain)
	for name := domain; name != own; {
		_, above, _ := strings.Cut(name, ".")
		if IsShared(above) {
			return name
		}
		name = above
	}
	return own
}

// IsShared is whether a service shares domain out among its customers, so that each name below it
// is another owner's. domain is in lower case.
func IsShared(domain string) bool { return slices.Contains(sharedNames, domain) }

// sharedNames are the domains below which each customer of a service has a name that his email
// comes from, where the list at publicsuffix.org lacks them. It is closed and kept by hand. One that
// is missing in it is taken for the domain of one owner, and all its customers for him. ONE WHOSE
// NAMES BELOW IT ARE SHARED BY A WHOLE REGION, such as rr.com, has no place in it.
var sharedNames = []string{
	// Microsoft 365, until a customer brings a domain of his own.
	"onmicrosoft.com", "mail.onmicrosoft.com", "onmicrosoft.us", "mail.onmicrosoft.us", "onmicrosoft.de",
	"onmschina.cn", "partner.onmschina.cn",
	// Help desks, and Jira.
	"zendesk.com", "freshdesk.com", "zohodesk.com", "intercom-mail.com", "atlassian.net",
	// Mail services, each with its own page that says so.
	"fastmail.com", "fastmail.fm", // www.fastmail.com/help/articles/360060591053
	"hush.com",                                    // Hushmail: www.hushmail.com/faq
	"plus.com", "force9.co.uk", "free-online.net", // www.plus.net/help/email-guides/how-to-use-plusnet-email
	"bizml.ru",                      // Mail.ru: workspace.vk.ru/docs/saas/get-started/register-bizml-domain
	"comcastbiz.net",                // forums.businesshelp.comcast.com, which gives none to new customers
	"e.telefonica.net",              // Movistar: comunidad.movistar.es/kb/correo_movistar, article 3904521
	"biz.au.com", "biz.ezweb.ne.jp", // www.au.com/mobile/service/mail/attention/specification/ip-address
}

// IsWithin is whether domain is of, or a name below it. Both are in lower case.
func IsWithin(domain, of string) bool {
	return of != "" && strings.HasSuffix("."+domain, "."+of)
}
