package httpjson

import "sync"

// goPackages is the name of every Go package in this module with non-test
// sources: what a leading "name: " in an error's text is ("statelog: node-4
// may not be evicted"). [Sentence] leaves such a prefix lowercase, because
// capitalising it names a package that does not exist.
//
// HELD TO THE TREE: internal/prefixgate reads this literal, and fails when a
// package is added, renamed or removed without it following.
//
// BUILT ON FIRST USE, NOT AT INIT: a package-level map literal is built by the
// init every process linking httpjson pays (every push's git hook), and
// cmd/crewlet's TestTheHookPaysLittleForTheEnginesInit holds init to a budget.
var goPackages = sync.OnceValue(func() map[string]bool {
	return map[string]bool{
		"accessdomain": true, "activityline": true, "accessreview": true, "adr": true, "alarmwake": true, "alloctest": true,
		"advisor": true, "advisordomain": true, "duty": true, "modelpass": true, "modulekeep": true, "modulesapi": true, "knowledgeapi": true, "publish": true, "api": true, "atlas": true, "atlasdomain": true, "derive": true, "keyring": true, "dictation": true, "gather": true, "codescan": true, "collecttest": true, "deployfiles": true,
		"argval": true, "toolargs": true, "toolschema": true, "toolschematest": true, "artifactdata": true, "artifactdataapi": true, "artifacts": true, "asks": true, "storeindex": true,
		"artifactrender": true, "artifactsapi": true, "artifactsdomain": true, "artifactserve": true,
		"artifactspike": true, "artifactupload": true,
		"approval": true, "approvaltest": true, "assistant": true, "assistantapi": true, "assistantdomain": true,
		"assistanttest": true, "capability": true, "cards": true, "catalog": true, "evals": true, "exec": true,
		"live": true, "proposal": true, "tabular": true, "wire": true, "wiretest": true,
		"appgate": true, "atlaswake": true, "auth": true, "authapi": true, "authtest": true,
		"authevents": true, "authz": true, "auxspend": true, "backoff": true,
		"backup": true, "backupschedule": true, "book": true, "booktest": true, "boxhelper": true, "boxhelpertest": true, "boxhome": true, "boxrun": true, "brandformat": true, "brokergate": true, "brokerleave": true, "brokerleavetest": true, "brokertest": true, "browser": true, "browserapi": true, "builtin": true, "cache": true, "cachetest": true, "chain": true, "changefeed": true, "childpipe": true, "childrun": true,
		"canon": true, "canvasformat": true, "catalogue": true, "caveat": true, "caveattest": true, "cdp": true, "chatlet": true, "check": true, "checkrun": true, "chromiumtest": true, "claudesettings": true, "commentanchor": true, "edits": true,
		"harness": true, "harnesscheck": true, "harnessprompt": true, "resumes": true, "clientca": true, "clientsource": true, "clocktest": true, "codehost": true, "codehosttest": true, "commentgate": true,
		"harnessprofile": true, "executor": true, "coalesce": true, "gitlet": true, "gitletcluster": true, "gitletfault": true, "codeindex": true, "codesearch": true, "gitlettest": true, "colleague": true, "collect": true,
		"compact": true, "config": true, "configapi": true, "configplane": true, "crewlet": true,
		"control": true, "coord": true, "copilottrust": true,
		"coordtest": true, "costlimit": true, "credential": true, "cron": true,
		"dashspec": true, "datasetsapi": true, "decision": true, "decltype": true, "delegated": true, "deliver": true,
		"docindex": true, "doclet": true, "door": true, "devtoolsgate": true, "docsgate": true, "e2e": true, "email": true, "emaildomain": true, "emailapi": true, "emailwake": true,
		"engine": true, "enginedocs": true, "engineparent": true, "enginesource": true, "envfile": true, "envref": true, "errorcount": true, "es256": true, "estate": true, "executordomain": true, "executordomaintest": true, "executorkeep": true, "executorread": true,
		"eventfan": true, "eventfantest": true, "events": true, "execstate": true,
		"externaltest": true, "fixedwait": true, "fleet": true, "fleetkeys": true, "fleetlink": true, "fleetsecrets": true, "fleettime": true, "flock": true,
		"foldername": true, "gitproc": true, "gitref": true, "gittest": true, "growth": true, "holderask": true, "home": true, "homecache": true, "homesettings": true, "host": true, "hostbox": true, "hostreach": true,
		"heldtest": true, "helperbuild": true, "helpersource": true, "hostboxtest": true, "httpjson": true, "httprelay": true, "httpx": true, "httpxtest": true, "iam": true,
		"iamapi": true, "iamdomain": true, "imagetest": true, "inbox": true, "incarnation": true, "insights": true, "integration": true, "notice": true, "issuercheck": true, "issuereport": true, "jobsupervisor": true,
		"integrationtest": true, "jetstream": true, "jetstreamtest": true,
		"jsapi": true, "jsapitest": true, "jsinflight": true, "jsoncarry": true, "jsonform": true, "jsonobject": true, "jsonscan": true, "jsonwhole": true,
		"jsprovision": true, "kept": true, "keylock": true, "keyset": true,
		"knowledge": true, "kubetest": true, "kubemsg": true, "kv": true, "kvtest": true, "lastwhole": true,
		"ledger": true, "ledgerstore": true,
		"livestate": true, "llm": true, "llmtest": true, "loggate": true, "logging": true, "machine": true, "mailcheck": true, "mailout": true, "mailread": true, "mailready": true, "mailproof": true, "mailserver": true, "mailtext": true, "maintenance": true,
		"lint": true, "linktest": true, "lru": true, "manifest": true, "mcprelay": true, "mediatype": true,
		"llmapi": true, "mcp": true, "mcpapi": true, "mcpbridge": true, "mcphttp": true, "mcpreview": true, "meet": true, "memobj": true, "nodememory": true, "nodebudget": true, "nodeshape": true, "modelcatalog": true, "modelnote": true, "module": true, "move": true,
		"ask": true, "asktest": true, "atlasread": true, "call": true, "connection": true, "moduletest": true,
		"memory": true, "mergepatch": true, "metaterm": true, "metrics": true, "mirror": true,
		"named": true, "native": true, "nativelib": true, "natsobj": true, "node": true, "nodejoin": true, "nodelog": true, "nodeprogram": true, "nodestart": true, "nodetls": true, "notify": true, "notifytest": true,
		"oauth": true, "objstore": true,
		"objstoretest": true, "observe": true, "oidc": true, "oidctest": true, "operator": true,
		"objectives": true, "query": true,
		"opkey": true, "org": true, "orgchart": true, "origin": true, "outside": true, "paced": true, "pack": true, "pagecharset": true, "pagepolicy": true, "pagetokens": true,
		"panics": true,
		"period": true, "personpush": true, "phase": true, "pickup": true, "placement": true,
		"plainjson": true, "platformmail": true, "prefetch": true, "procgroup": true,
		"procgrouptest": true, "procfs": true, "prompts": true, "protocol": true,
		"prefixgate": true, "prereqtest": true, "presence": true, "programtest": true, "provenance": true, "proxyline": true, "publishgate": true,
		"provision": true, "pushdevice": true, "pushduty": true, "queries": true, "queue": true, "queuetest": true, "raftpeer": true, "readaudit": true, "reads": true, "recordseal": true, "redeliver": true, "redelivertest": true,
		"redact": true, "registry": true, "repoconfigapi": true, "research": true, "redacttest": true, "references": true, "reference": true, "regexlit": true, "regexlittest": true, "repoconfig": true, "rendezvous": true, "replicated": true, "routing": true, "runner": true, "runanswer": true, "runstep": true, "runtoken": true,
		"s3fake": true, "s3obj": true, "sandbox": true, "sandboxtest": true, "boxscripttest": true, "scenario": true,
		"schedule": true, "scheduletest": true, "screen": true, "search": true, "seat": true,
		"seam": true, "seataccess": true, "seataccesstest": true, "secrets": true, "secretsapi": true, "selfprofile": true, "session": true, "settingsfile": true, "setup": true, "plan": true,
		"setupapi": true, "setuptest": true, "shellword": true, "shellwordtest": true, "signedask": true, "signedasktest": true, "shortcopy": true, "sigv4": true, "skillname": true, "skills": true,
		"skillsync": true, "ssh": true, "sshdtest": true, "slideformat": true, "smtptalk": true, "solo": true, "sockcount": true,
		"sourcetree": true, "speech": true, "spendguard": true, "spendguardtest": true, "sqlledger": true, "stacks": true,
		"standintest": true, "statelog": true, "statelogtest": true, "static": true, "steer": true, "stoppedwrites": true,
		"steersourcetest": true, "store": true, "storegate": true, "storetest": true, "stream": true, "structured": true,
		"svgsafe": true, "testbinary": true, "textcut": true, "textindex": true, "tokens": true,
		"tomltext": true, "toolloop": true, "toolname": true, "toolnametest": true, "tools": true,
		"toolsession": true, "toolsessiontest": true,
		"topics": true, "tracing": true, "turn": true, "turnctx": true, "types": true,
		"ticket": true, "trashreap": true, "treegate": true, "trips": true, "try": true,
		"unseen": true, "usage": true, "vendortext": true, "vaultkeyring": true, "vaultkeyringtest": true, "version": true, "walled": true, "watch": true, "webgate": true, "webhooks": true, "webpush": true, "webpushtest": true, "whereabouts": true, "whsec": true, "wiregate": true,
		"words": true, "wordsgate": true, "workapi": true, "workkey": true, "worklet": true,
		"yamledit": true,
	}
})
