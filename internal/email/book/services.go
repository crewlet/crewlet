package book

import (
	"strings"
	"sync"

	"github.com/crewlet/crewlet/internal/email/mailtext"
)

// MailService is whether anybody can get an address at domain, as at Gmail. Two customers
// of one have no more to do with each other than two strangers, so nobody is known by such
// a domain, nothing is counted for all of it, and it is never shut out.
//
// domain is the one that somebody registered. The list is closed and kept by hand. One that
// is missing in it is taken for the domain of one owner, so its customers share a limit
// until an agent has answered the first of them.
func MailService(domain string) bool { return services()[domain] }

var (
	services = sync.OnceValue(func() map[string]bool { return set(serviceNames) })
	shared   = sync.OnceValue(func() map[string]bool { return set(sharedNames) })
)

func set(names string) map[string]bool {
	set := map[string]bool{}
	for _, name := range strings.Fields(names) {
		set[name] = true
	}
	return set
}

// owner is the domain that stands for everybody at domain: the one that somebody registered,
// or the name that one customer has below a domain that a service shares out.
func owner(domain string) string {
	own := mailtext.Registered(domain)
	for shared()[own] && own != domain {
		below := strings.TrimSuffix(domain, "."+own)
		own = below[strings.LastIndexByte(below, '.')+1:] + "." + own
	}
	return own
}

// sharedNames are the domains below which each customer of a service has a name that his
// email comes from, as far as the list at publicsuffix.org does not have them: of Microsoft
// 365, for a company without a domain of its own, of help desks and of other office programs.
// Without this list three stopped emails of three tenants would shut out all of them.
const sharedNames = `
onmicrosoft.com mail.onmicrosoft.com onmicrosoft.us onmschina.cn partner.onmschina.cn
zendesk.com freshdesk.com freshservice.com zohodesk.com zohodesk.eu zohodesk.in atlassian.net intercom-mail.com
odoo.com bitrix24.com bitrix24.eu bitrix24.de
`

// serviceNames are the large mail services of the world, those of internet providers that
// give each customer an address, and those that hand out addresses which lead elsewhere.
const serviceNames = `
gmail.com googlemail.com icloud.com me.com mac.com appleid.com aol.com aim.com aol.co.uk aol.de aol.fr
outlook.com outlook.at outlook.be outlook.cl outlook.co.id outlook.co.il outlook.co.th outlook.com.ar outlook.com.au
outlook.com.br outlook.com.gr outlook.com.pe outlook.com.tr outlook.com.vn outlook.cz outlook.de outlook.dk outlook.es
outlook.fr outlook.hu outlook.ie outlook.in outlook.it outlook.jp outlook.kr outlook.lv outlook.my outlook.ph outlook.pt
outlook.sa outlook.sg outlook.sk
hotmail.com hotmail.be hotmail.ca hotmail.ch hotmail.cl hotmail.co.id hotmail.co.il hotmail.co.jp hotmail.co.th
hotmail.co.uk hotmail.co.za hotmail.com.ar hotmail.com.au hotmail.com.br hotmail.com.tr hotmail.de hotmail.dk hotmail.es
hotmail.fi hotmail.fr hotmail.gr hotmail.hu hotmail.it hotmail.nl hotmail.no hotmail.se hotmail.sg
live.com live.at live.be live.ca live.cl live.cn live.co.uk live.co.za live.com.ar live.com.au live.com.mx live.com.pt
live.de live.dk live.fi live.fr live.hk live.ie live.in live.it live.jp live.nl live.no live.ru live.se msn.com
passport.com windowslive.com
yahoo.com yahoo.ca yahoo.cl yahoo.co.id yahoo.co.in yahoo.co.jp yahoo.co.kr yahoo.co.nz yahoo.co.th yahoo.co.uk
yahoo.co.za yahoo.com.ar yahoo.com.au yahoo.com.br yahoo.com.co yahoo.com.hk yahoo.com.mx yahoo.com.my yahoo.com.pe
yahoo.com.ph yahoo.com.sg yahoo.com.tr yahoo.com.tw yahoo.com.ve yahoo.com.vn yahoo.de yahoo.dk yahoo.es yahoo.fr
yahoo.gr yahoo.ie yahoo.in yahoo.it yahoo.nl yahoo.no yahoo.pl yahoo.ro yahoo.se ymail.com rocketmail.com myyahoo.com
proton.me protonmail.com protonmail.ch pm.me tuta.com tuta.io tutamail.com tutanota.com tutanota.de keemail.me
mailbox.org posteo.de posteo.net fastmail.com fastmail.fm hey.com hushmail.com mailfence.com runbox.com startmail.com
zoho.com zoho.eu zohomail.com zohomail.eu mail.com email.com post.com usa.com europe.com consultant.com engineer.com
duck.com mozmail.com passmail.net passinbox.com simplelogin.com slmail.me addy.io anonaddy.com anonaddy.me
gmx.net gmx.de gmx.at gmx.ch gmx.com gmx.eu gmx.fr gmx.info web.de email.de t-online.de freenet.de arcor.de
online.de vodafone.de kabelmail.de unity-mail.de a1.net aon.at chello.at bluewin.ch hispeed.ch sunrise.ch
orange.fr wanadoo.fr free.fr laposte.net sfr.fr neuf.fr bbox.fr numericable.fr club-internet.fr aliceadsl.fr
libero.it virgilio.it alice.it tim.it tin.it tiscali.it inwind.it iol.it email.it fastwebnet.it vodafone.it
telenet.be skynet.be proximus.be ziggo.nl kpnmail.nl planet.nl home.nl xs4all.nl hetnet.nl casema.nl chello.nl
btinternet.com btopenworld.com sky.com virginmedia.com ntlworld.com blueyonder.co.uk talktalk.net tiscali.co.uk eircom.net
telefonica.net terra.es movistar.es ono.com sapo.pt netcabo.pt clix.pt otenet.gr forthnet.gr
telia.com comhem.se bredband.net spray.se online.no getmail.no mail.dk stofanet.dk jubii.dk luukku.com kolumbus.fi
elisanet.fi inet.fi suomi24.fi
seznam.cz email.cz centrum.cz atlas.cz post.cz volny.cz azet.sk zoznam.sk centrum.sk wp.pl o2.pl onet.pl onet.eu
interia.pl interia.eu op.pl tlen.pl poczta.fm gazeta.pl freemail.hu citromail.hu indamail.hu abv.bg mail.bg dir.bg
yandex.ru yandex.com yandex.by yandex.kz yandex.ua yandex.com.tr ya.ru mail.ru inbox.ru list.ru bk.ru internet.ru
rambler.ru lenta.ru ro.ru ukr.net i.ua meta.ua bigmir.net mynet.com walla.co.il walla.com bezeqint.net netvision.net.il
comcast.net att.net sbcglobal.net bellsouth.net verizon.net cox.net charter.net earthlink.net juno.com netzero.net
optonline.net frontier.com windstream.net centurylink.net rr.com rogers.com shaw.ca sympatico.ca bell.net telus.net
videotron.ca bigpond.com bigpond.net.au optusnet.com.au iinet.net.au tpg.com.au xtra.co.nz
uol.com.br bol.com.br terra.com.br ig.com.br globo.com globomail.com r7.com zipmail.com.br prodigy.net.mx
fibertel.com.ar speedy.com.ar
qq.com foxmail.com 163.com 126.com yeah.net 188.com sina.com sina.cn sohu.com 139.com 189.cn wo.cn aliyun.com 21cn.com
naver.com daum.net hanmail.net nate.com kakao.com docomo.ne.jp ezweb.ne.jp au.com softbank.jp softbank.ne.jp nifty.com
biglobe.ne.jp so-net.ne.jp ocn.ne.jp rediffmail.com
`
