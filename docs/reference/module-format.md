# Module Format

Every key of a module's file, `module.yaml`: what it holds, and what it is held to. [Writing an Integration](../guides/writing-an-integration.md) shows how the parts work together, and [Modules](../getting-started/configuration.md#modules) is for a company that installs one.

This is version 1 of the format. The engine reads the whole file when a module is packed, installed or loaded, and refuses one with anything wrong in it. It names each problem with its line, and a key it doesn't know is a problem.

**Every version [Crewlet's store](https://github.com/crewlet/integrations/tree/main/store) lists is held to each change of the engine**: before the change is merged, its checks read the version and compile its program. No release of Crewlet reads modules yet, so the format can still change on purpose. A version that both engines read is then listed first, and the old one leaves the list.

## How the file is written

- **One YAML document**, at most 256 KiB, without anchors or aliases.
- **A value with a brace goes in quotes** where it begins with one, stands inside `[…]`, or stands inside `{…}` with a comma in it: `"{company.key}"`.
- **A name** (of a setting, a tool, a check) is small letters, digits and single underscores. It begins with a letter and has at most 40 characters.
- **A length of time** is written `90s`, `5m` or `24h`. There is no unit for days.
- **One or a list**: where a table says so, a single value may stand in place of a list of one.

The tables mark a key that can't be left out with *needed*. Lengths are in characters.

### Places

A text may hold places in braces, which the engine fills: `Bearer {agent.token}`. Two braces stand for one that is meant as itself. What fills a place is never read as a text with places, so nobody outside gets a value by writing its name.

| Place | Is | Stands in |
|---|---|---|
| `{company.<name>}` | An answer or a kept value of the company's | Everywhere but in a product's file |
| `{agent.<name>}` | The same of the agent | What is done for one agent: its settings, box, servers, tools and its auth |
| `{base.<name>}` | The company's half of the module's own file | A [product's](#products) file |
| `{agent.handle}`, `{agent.name}`, `{agent.short}` | The agent's handle, its name, and its handle cut to 27 characters, which the engine fills | Where `{agent.<name>}` does |
| `{agent.scope}`, `{agent.scope.<group>}`, `{agent.scope.first}` | What the agent is narrowed to, as a list; the named group of the scope's pattern, of each entry; the entry a person named first, for a scope that is `required` | Requests |
| `{agent.permissions}` | What the agent holds one by one, as an object | A JSON body, alone |
| `{agent.level}`, `{agent.permissions}`, `{agent.never}` | The level's label, what to tick for it, and what never to | `agent.steps` |
| `{args.<name>}` | What the agent, the plan or the watch said | A tool's or a check's request |
| `{jwt}`, `{hmac}` | The token or the signature made for this request | An auth |
| `{request.<name>}`, `{host.<name>}` | What the program chose for the request, and for a label of its host | An auth |

- **A secret stands only in an `auth`, in a webhook's `proof` and in the agent's own `box`.** Everywhere else it is refused, so what a module does with a credential is read in three places.
- **A header, query value, form field or JSON key whose whole value is a place with nothing in it is left out** of what is sent. A place that may have no value can't stand beside other text.
- **A list stands alone**, in a query, a form or a JSON body.
- **An option's further value** is `{company.<setting>.<name>}`, in `hosts` and addresses too. For `plan: {kind: choice, options: [{value: free, label: Free, with: {host: api-free}}, …]}`, the host is `"{company.plan.host}.example.com"`. Every option needs that value. And one part of a credential of several values `{agent.<kept>.<part>}`.

### Paths

A path says where a value stands in a message, which is a delivery to the webhook or a vendor's answer.

| Written | Is |
|---|---|
| `a.b` | A key in an object |
| `a["x.y"]` | A key with other characters |
| `a[0]`, `a[]` | One item of a list, and all of them |
| `a[].id`, `[].id` | That key of each item, as a list. A message that is itself a list begins with `[]` |
| `header.X-Event`, `query.token` | A header or a query value of what carried the message |
| `body.header` | A key that the message itself calls `header` or `query` |
| `fetched.<name>` | What the program [looked up](#events) for the delivery |

A path has at most 16 steps. It begins with its first key, never with `$`.

### Values

Where a table says *value*, any of these may stand:

- a path: `issue.title`;
- a text whose places are paths: `"{repository.full_name}#{issue.number}"`;
- a list of up to six of either, of which the first that the message has counts.

A moment (`at`, `expires`) is read as RFC 3339, the common ways without a zone (then UTC), an HTTP date, or a number since 1970 in seconds or thousandths of one. `expires` also takes a number of seconds from now, and a date alone, which says nothing as an `at`.

### Conditions

A condition is a mapping of paths, all of which have to hold, at most 16.

| Written | Holds where |
|---|---|
| `{action: opened}` | The value is that one |
| `{action: [opened, reopened]}` | It is one of them, at most 64. `""` among them also takes a message with nothing there |
| `{action: {not: [closed]}}` | It is none of them |
| `{title: {has: urgent}}` | It contains one of them, whatever the case |
| `{changes.body: {present: true}}` | Something is there. `null`, an empty object and an empty list are nothing |

A test of one path takes one of `not`, `has` and `present`, and no two.

### Words for people

Where a table says *words*, the text may name what is on the vendor's screen as `**API keys**` or `**Settings > API keys**`, and link with `[words](https://…)`. Nothing else is markup. It may name an open answer of the form, such as `{company.account}`, inside a name in bold too; until that is answered, a person reads the setting's `example`, or what the setting is called. What a program says of the company or an agent, and what to do about it, may name what is on the screen in bold and nothing else. A *sentence* is plain text on one line.

## The definition

| Key | | What it holds |
|---|---|---|
| `format` | *needed* | `1` |
| `name` | *needed* | The module's name |
| `version` | *needed* | Three numbers, `1.4.0`, and a suffix after a dash for one that isn't final |
| `title` | *needed* | What the vendor calls itself, at most 40 |
| `summary` | *needed* | What the module does, at most 160. The store's search reads it: beside the title and what its category is looked for by (`tickets`, `wiki`, `dns`), write here what people look for this one by |
| `category` | *needed* | One of `chat`, `work`, `docs`, `code`, `alerts`, `cloud`, `mobile`, `design`, `support`, `sales`, `payments`, `advertising`, `analytics`, `ad_revenue`, `other` |
| `products` | | Names of the [products](#products) in the package, at most 12 |
| `hosts` | | Where requests go: [Hosts](#hosts) |
| `replaces` | | The vendor's own MCP servers that the module takes the place of: [Replaced servers](#replaced-servers) |
| `company`, `agent` | | What is asked, made and kept: [The two halves](#the-two-halves), [The agent](#the-agent) |
| `people` | | How the vendor knows a person: [People](#people) |
| `auth` | | How requests are signed: [Auth](#auth) |
| `answers` | | How the vendor says no: [Answers](#answers) |
| `webhook` | | What the vendor sends: [Webhook](#webhook) |
| `tools` | | What an agent can do there: [Tools](#tools) |
| `spend` | | What is limited before a tool spends money: [Spend](#spend) |
| `checks` | | What a plan or a watch may look at: [Checks](#checks) |
| `pages` | | Pages of the vendor's a person can be shown: [Pages](#pages) |
| `atlas` | | What the connection is on the [atlas](../concepts/atlas.md): [Atlas](#atlas) |
| `jobs` | | The parts of the engine the app takes: [Jobs](#jobs) |
| `retires` | | What this version calls that the vendor takes away on a day: [Retirements](#retirements) |
| `program` | | The program in the package: [Program](#program) |

### Hosts

`hosts` is a list of at most 32. A request goes nowhere else, and whoever installs the module is shown the list. An entry is one of:

- a host: `api.example.com`, with a port where it needs one;
- a setting of the kind `url`, alone: `"{company.url}"`. Only such an address may lie in the company's own network, and only one that the company gave: its `default` is shown with the hosts, and reached on the public internet;
- a host with a part that is a choice, or a text with a shape: `"{company.region}.example.com"`;
- a mapping, for a host of which the program chooses a part:

| Key | | What it holds |
|---|---|---|
| `host` | *needed* | The name, with a place for each part: `"{service}.{region}.example.com"` |
| `where` | *needed* | For each place, a list of at most 24 words or a pattern. At most 3 places, each all that stands between two dots |

An entry comes to at most 64 hosts by what is chosen in it.

### Replaced servers

`replaces` is a list of at most 8 MCP servers of the vendor's own that reach the same accounts. An agent with one of them gets around what the module asks an administrator for, and around its own level and scope. So a change that leaves both the connection and such a server in the company's `mcp_servers` is refused, with the server's title.

| Key | | What it holds |
|---|---|---|
| `title` | *needed* | What the refusal calls the server, at most 60: `Acme's Tracker MCP server` |
| `package` | | For a server that is launched: the name of its package alone, `tracker-mcp`, without its scope or version |
| `url` | | For a remote server: its host and the start of its path, `mcp.example.com/tracker`, without a scheme |

Each has one of `package` and `url`.

### Products

A module may hold several products that share one connection to the vendor. Each has a file of its own, `products/<name>.yaml`, with every key above but `format`, `name`, `version` and `products`. A company connects the module first, which is then the product's *base*, and each product it wants by itself.

- `{base.<name>}` reads the company's half of the module's own file. A product has its own `hosts` and `auth`, and keeps nothing in its base.
- `program` holds only `reads` and `looks_as` in a product's file.

### Retirements

`retires` is one entry, or a list of at most 4. From 90 days before the first of the days, a company's administrators have [a notice](../guides/advisor.md#platform-notices) that says to update the module. The version that calls something else leaves the entry out.

| Key | | What it holds |
|---|---|---|
| `what` | *needed* | What goes, in the vendor's words: `Google Ads API v26`. At most 60 |
| `day` | *needed* | The day, `2027-11-01` |

## The two halves

`company` is asked once for a connection, `agent` for each agent that is turned on. Both have:

| Key | | What it holds |
|---|---|---|
| `steps` | | What a person does at the vendor first: at most 12 *words* of 300. Where an agent's link one page alone, a Test whose key the vendor does not accept sends the person there for a new one |
| `settings` | | What a person fills in, by name, in the form's order. At most 40 |
| `keeps` | | What nobody types: made by the engine, or found in an answer. At most 24 |
| `check` | | The request that says whether the credentials work |

### Settings

| Key | | What it holds |
|---|---|---|
| `kind` | *needed* | `text`, `secret`, `url`, `email`, `choice`, `toggle`, `agent` (one of the company's) or `list` |
| `label` | *needed* | At most 60 |
| `hint` | | *Words* under the field, at most 160 |
| `more` | | *Words* behind "Learn more", at most 600 |
| `example` | | A made-up answer. Not for a secret |
| `default` | | The answer where nobody gives one. Not for a secret. A `url`'s begins with `https://` |
| `optional` | | `true` where nobody has to answer. Such a setting is folded away. Not beside a `default`, except for a toggle |
| `none` | | For the kind `agent` alone: the answer "nobody" in words, which the form offers first |
| `only` | | Another setting of the same half and the answer (one or a list) under which this one is asked: `{plan: team}` |
| `shape` | | What a text, a secret or each entry of a list looks like |
| `options` | | A choice's answers, at most 64 |
| `run` | | A text a person runs or pastes at the vendor, which then shows the answer. The company's alone |
| `units` | | For a list of the company's: `project` or `space`. While nobody fills it in, it is each one that the company's units and seats name |

A setting that nothing uses is refused, unless the module has a program, which is told every answer but the secrets.

A **shape** has both of:

| Key | | What it holds |
|---|---|---|
| `pattern` | *needed* | A regular expression (RE2) that the whole value has to match, at most 200 |
| `says` | *needed* | The same in words, at most 60, as they go on after "It has to be": `an app's Apple ID, which is digits alone` |

An **option** is a word, or:

| Key | | What it holds |
|---|---|---|
| `value` | *needed* | What is stored |
| `label` | *needed* | What the form shows |
| `note` | | What it means, at most 160 |
| `with` | | Further values the answer stands for, by name, such as the hosts of a region |

A **run** sets the vendor up to trust a key of the company's own. The person sees all of it before they run it, so it may hold no character that nobody sees, and no blank but a space, a tab and a line break.

| Key | | What it holds |
|---|---|---|
| `by` | *needed* | `program`, which writes the text as the form is filled in |
| `label` | *needed* | What the form calls it |
| `language` | *needed* | `sh` or `sql` for a script, whose last line is the answer; `json`, `yaml`, or `text` for none of them, for what is pasted as it stands. The question before an install says which of the two it is |
| `from` | *needed* | What the program is told: open settings, and at most one key the engine makes, each as `company.<name>` |
| `hint`, `more` | | *Words* on where to run it, and what else to know |

### Kept values

| Key | | What it holds |
|---|---|---|
| `label` | | What the page calls it. One that nothing uses needs it |
| `secret` | | `true` seals it. Needed with `make`, `issued` and `sign_in` |
| `make` | | The engine makes it, once: `token` (43 characters), `hex` (64 digits), `whsec` (a Standard Webhooks key), `es256` (a key that signs a [JWT](#jwt)) or `authority` (which signs a [certificate](#sigv4)) |
| `issued` | | A request that fetches it while an agent works |
| `sign_in` | | A person of the company signs in for it. The company's alone, and one for a connection |
| `by` | | `program`, where a request of the program's brings it |
| `pattern` | | What a value that the program brings looks like, for one that is no secret. Each named group of it is a value of its own: with `"https://(?P<workspace>[^/]+)\\.example\\.com/"` for `site`, `{agent.site.workspace}` is the front of the host's name. A value that doesn't fit has none of them |
| `once` | | The agent's alone: `true` for a secret the program brings and the vendor gives out a single time, so that turning the agent off doesn't forget it |

A value with none of these is filled by a `check` or a handshake. Of a key pair, the halves to show are `{company.<name>.<part>}`.

**`issued`** is a [request](#requests), and:

| Key | | What it holds |
|---|---|---|
| `value` | one of the two | The path to the credential |
| `parts` | | Paths by name, at most 8, for one that is several values |
| `expires` | one of the two | The path to when it ends |
| `lasts` | | How long it lives, `1m` to `24h`, where the answer never says |
| `next` | | For a request that uses up what it asks with, such as a refresh token that works once: the company's setting that holds it, and the path to the next one |

**`sign_in`** is OAuth's authorization code with PKCE:

| Key | | What it holds |
|---|---|---|
| `authorize` | *needed* | The page the person is sent to |
| `token` | *needed* | Where the engine trades the code |
| `client` | *needed* | `id`, the place of a text setting (*needed*); `secret`, the place of a secret one; `in`, `header` or `form`: where the vendor wants the secret. The last two go together |
| `scopes` | | What is asked for whatever the agents may do. With those of all levels, at most 50 |
| `separator` | | `","` for a vendor that wants commas between scopes |
| `query` | | What else the vendor's page wants. OAuth's own parameters are the engine's |
| `revoke` | | Where a sign-in is ended (RFC 7009) |
| `hint` | | *Words*: who should sign in |
| `optional` | | `true` where the module does some of its work without |
| `refused`, `by_hand` | | *Words*, at most 600: what else to say where the vendor no longer takes it, and how a person ends it there |

### Check

`check` is a [request](#requests) that only reads, and:

| Key | | What it holds |
|---|---|---|
| `keeps` | | Kept values to fill, each by a path into the answer |
| `expires` | | The path to when the credential ends. A person is told before |
| `account` | | The agent's alone: who the credential is at the vendor |
| `level` | | The agent's alone: the path to what the account may do, in the vendor's words. *Needed* where the agent has `levels` and a person makes the account |
| `by` | | `program`, in place of all of these. Beside it only `account: {shared: true}` may stand |

An **account** is what the engine knows an agent's own acts by, so a module that wakes agents needs it:

| Key | | What it holds |
|---|---|---|
| `id` | *needed* | The path to what the vendor's events call it |
| `name` | | The path to the name people see |
| `also` | | One or a list of at most 8 paths to other ids it acts under |
| `shared` | | `true` where several agents may have one account |

## The agent

`agent` has the keys above, and:

| Key | | What it holds |
|---|---|---|
| `access` | | What an agent may do, and who makes its account |
| `box` | | What enters its box |
| `servers` | | The vendor's own MCP servers |
| `leaves` | | A phrase, at most 160: what stays at the vendor of an agent that is turned off, where a person made its account |
| `revoke` | | A [request](#requests) that ends the credential a person pasted, once the agent is off or gets another |

### Access

| Key | | What it holds |
|---|---|---|
| `by` | | `program`, where it makes and changes the accounts. Left out, a person does |
| `company` | | Where an agent may also [work as the company](#working-as-the-company): `default`, where it does until somebody gives it an account of its own, or `allowed`, where it has its own until somebody chooses the company's. Needs `by: program` |
| `levels` | | At most 12, least first: an agent without one has the first. `program` for the vendor's own, which it lists. Where a person makes the account, they need [`check.level`](#check) |
| `permissions` | | In place of levels: what an agent is given one by one. Needs `by: program` |
| `always` | | What the vendor puts into every credential beside those: `{metadata: read}` |
| `scope` | | What an agent may be narrowed to |
| `grants` | | Single permissions beside the level, which the program lists |
| `never` | | Permissions, in the vendor's words, that an agent's credential is refused with. For a person who makes the account |
| `rotates` | | `true` where a person may ask for a new credential |
| `changes` | | The sentences of each change's steps |
| `trips` | | What a person is sent to the vendor for |

A **level**:

| Key | | What it holds |
|---|---|---|
| `value`, `label` | *needed* | Its name, and what a person reads |
| `note` | | What it allows, at most 160 |
| `administers` | | `true` for one that administers the account there: whoever gives it signs in again |
| `permissions` | | One or a list: what to tick at the vendor, beside what the level before it has. For a person who makes the account |
| `scopes` | | What the company's [sign-in](#kept-values) needs for it, all of it |
| `is` | | One or a list: what the vendor calls it, where `check.level` reads. Left out, its `value`. An account with a role that no level lists still works, and the agent's row says that its role is none of these |

A **permission** given one by one, under the name the vendor's API has for it:

| Key | | What it holds |
|---|---|---|
| `label` | *needed* | What the vendor's page calls it |
| `only` | | `write`, for one that isn't given for reading |
| `administers` | | `write`, where giving that takes a fresh sign-in |
| `needs`, `because` | | Other permissions it does nothing without, `{contents: write}`, and why. Both or neither |

A **scope**:

| Key | | What it holds |
|---|---|---|
| `label`, `one` | *needed* | What they are, and a single one: `Projects`, `project` |
| `empty` | or `required` | What an agent that names none reaches |
| `required` | | `true` where every agent has to name one before it can be turned on |
| `shape` | | What an entry looks like. Its pattern's named groups are places |

**Grants** have the words around them:

| Key | | What it holds |
|---|---|---|
| `whole`, `account` | *needed* | Where one that names no entry of the scope holds, and one for the whole connection |
| `permission`, `refusal` | | What an agent asks for one by, and how the vendor says that it lacks one |

**`changes`** has a list of at most 6 steps for any of `create`, `enable`, `level`, `scope`, `grants`, `mint`, `disable`, `revoke`, `remove`, `rotate` and `retire`. Where a person makes the account, only `level`, `scope` and `grants`, which the agent's form says too of a key that gives something else than turning the agent on does. A step is a sentence, or:

| Key | | What it holds |
|---|---|---|
| `say` | *needed* | The sentence, at most 160. It may name `{agent}`, `{account}`, `{level}` and `{scope}` |
| `note` | | What else to know |
| `verb` | | What it is drawn as: `create`, `grant`, `mint`, `enable`, `rerole`, `scope`, `disable`, `revoke`, `remove`, `rotate`, `restore` or `ungrant` |

A **trip**, by its name, has `by: program` and the `label` of its button. Both are *needed*.

#### Working as the company

With `access.company`, an administrator chooses for each agent whether it works with an account of its own or with the company's. The company document keeps the choice as the agent's `identity`, `own` or `company`. An agent for which nobody chose follows the file, so a version that turns `default` into `allowed`, or the other way round, moves every such agent. The question before that update says so.

- **On the company's**, an account the agent had is turned off and kept, as when the agent is turned off. Whatever names something of the agent's own, a setting or a kept value, is left out: a variable or file of its box, a server, and its git. So is a tool whose auth or request does, and a call of one is refused. `{agent.handle}`, `{agent.name}` and `{agent.short}` may stand anywhere. A program is told the agent's settings, and nothing that is kept for it. The engine holds the agent to its level as before. Its scope the program has to hold, since the company's account may reach more.
- **On its own**, the engine refuses each of the agent's calls until its account is there, and says what that waits for. It never makes them as the company meanwhile.
- **Not in every module**: `company` is refused beside `permissions`, `grants` or `levels: program`, which are an account's, in a module that is the company's chat or hosts its code, and beside `looks_as`.
- **The program** reads in `agent.as`, `own` or `company`, whom a call is for. Where it can't make accounts yet, it says why under `own` in its answer to `options`, and nobody can then choose one.

### Box

| Key | | What it holds |
|---|---|---|
| `env` | | Variables, at most 24, in capitals. Those the box itself runs on (`PATH`, `HOME`, `GIT_…`, proxies) are refused |
| `files` | | Files by their path in the module's own folder, at most 24 of 8000. A variable has to say where that is, with `{box.folder}`. In a `.json` file, what fills a place is escaped |
| `git` | | The host that git in the box is signed in to |

**`git`** has `host`, `user` and `password`, all *needed*, and `name` and `email`, both or neither: whom the agent's commits are by.

Only an agent's own secret enters a box, never the company's.

### Servers

By name, at most 12. Their tools reach an agent as `<connection>_<tool>`.

| Key | | What it holds |
|---|---|---|
| `url` | *needed* | Its address, at one of `hosts` |
| `as` | | The [auth](#auth), else `agent` |
| `meta` | | Fields added to the `_meta` of each message |
| `only` | | A setting and the answer under which agents have it: `{company.url: "https://example.com"}` |

## People

Each of the company's people may say once who they are at the vendor. From then on the engine knows who acted and who wrote. A [product](#products) that leaves `people` out goes by its module's, so a person's one account is for the module and for each such product.

| Key | | What it holds |
|---|---|---|
| `label` | *needed* | What the vendor calls such an account |
| `hint` | | *Words*: how a person finds theirs |
| `shape` | | What one looks like |
| `ignore_case` | | `true` where two that differ in case alone are one |
| `mention` | | How an agent names a person in what it writes: `"<@{id}>"` |

## Requests

A request has one address, under its method:

| Key | | What it holds |
|---|---|---|
| `get`, `head`, `post`, `put`, `patch`, `delete` | one *needed* | The address, `https://` and one of `hosts` |
| `as` | | The [auth](#auth) it goes out as. Left out: `company` for the company's half and a check, `agent` for the agent's half and a tool. `nobody` for no credential |
| `headers`, `query` | | Fields by name, at most 40 |
| `json`, `form`, `text` | | The body, one of the three. JSON is at most 12 deep |
| `writes` | | Whether it changes something at the vendor. Left out: false for GET and HEAD, true for the rest |

The engine writes `Host`, `User-Agent`, `Accept-Encoding` and `Content-Length` itself.

### Auth

By name, at most 12: what the engine adds to a request on its way out.

| Key | What it holds |
|---|---|
| `headers`, `query`, `form`, `json` | Fields added to those of the request |
| `basic` | `user` (*needed*) and `password` |
| `jwt` | A token signed for each request, which another field names as `{jwt}` |
| `hmac` | A signature made for each request, which another field names as `{hmac}` |
| `sigv4` | AWS's signature over all that is sent. Only `headers` and `query` may stand beside it |
| `where` | Words that a program says of each request, `{request.<name>}`: for each a list or a pattern, at most 3 |

#### JWT

| Key | | What it holds |
|---|---|---|
| `algorithm` | *needed* | `RS256`, `ES256` or `HS256` |
| `key` | *needed* | The secret. For `ES256` one with `make: es256` |
| `lasts` | *needed* | `1m` to `1h` |
| `key_id`, `issuer`, `subject`, `audience` | | The token's own fields |
| `claims` | | Further claims by name |
| `request` | | Binds the token to one request: `claim`, the claim that says which (*needed*), and `without`, query parameters the vendor leaves out of it |

#### HMAC

`hash` (`sha256`, `sha512` or `sha1`), `secret`, `signs` (the text it covers) and `value` (`"{hex}"` or `"{base64}"`, with what stands around it) are all *needed*.

#### SigV4

| Key | | What it holds |
|---|---|---|
| `service`, `region` | *needed* | What the signature is good for. `{host.<name>}` where the program chooses |
| `key_id`, `secret` | or `certificate` | Whose key signs |
| `token` | | What goes out beside a key that lives some hours |
| `certificate` | | One the engine makes for each request, for IAM Roles Anywhere: `by`, a kept value with `make: authority`; `name`, who signs in; `lasts`, `1m` to `1h`. All *needed* |

### Answers

How the vendor says something else than HTTP does: 401 is refused, 403 forbidden, 404 and 410 gone, 429 busy, any 5xx down, and any other 4xx wrong. The first two are not the same to a person: for *refused* they are asked for a new credential, and for *forbidden* to give the one there more rights. So write a rule where the vendor mixes them up.

| Key | What it holds |
|---|---|
| `ok` | A condition that a 2xx has to meet as well |
| `refused`, `forbidden`, `gone`, `busy`, `down` | One or a list of rules, read before what HTTP says. A rule has `status`, one or a list, `when`, a condition, or both |
| `says` | A *value*: the vendor's own sentence about its answer |
| `wait` | Beside `Retry-After`, one or a list of at most 4 headers that say how long to wait. Each is a name, or `header` and `when`, a condition, both *needed* |

## Webhook

| Key | | What it holds |
|---|---|---|
| `address` | | `company` (left out), `agent` where each agent's app has an address of its own, or both |
| `steps` | one of the two | What a person does with the address at the vendor. With two addresses, under the name of each |
| `register` | | `{by: program}` where the program gives the vendor every address that has no steps |
| `proof` | *needed* | How a delivery is proven |
| `handshakes` | | One or a list of at most 4: deliveries that only try the address |
| `id` | *needed* | A *value*: the vendor's id of the event, the same in every try of it and at every address |
| `at` | | A *value*: when it happened. Without it the arrival counts, and what an agent wrote in the app is held to [all that it worked on in the days before](../concepts/email.md#whose-words-came-with-the-work) |
| `events` | *needed* | At most 100. A delivery is the first of them whose `when` holds |
| `missed` | | How a delivery nobody took comes again |
| `gives_up` | | That the vendor stops sending after failures |

**`proof`**:

| Key | | What it holds |
|---|---|---|
| `kind` | *needed* | `hmac`, `token`, or `standard` for [Standard Webhooks](https://www.standardwebhooks.com), which needs nothing but the secret |
| `secret` | *needed* | The place of the secret. With two addresses, under the name of each |
| `header` | | Where the signature or the token stands |
| `query` | | Where a token stands instead |
| `part` | | One entry of a header written as a list, `t=…,v1=…`. Of several with that name, one that is right is enough |
| `hash`, `value`, `signs` | | As in an [HMAC](#hmac). `signs` names `{body}`, and may name `{time}`, `{address}` and `{header.<name>}` |
| `time` | | When it was signed: `header` or `part`, and `within`, how old one may be, `1m` to `1h` (*needed*). Goes with `{time}` in `signs` |

A **handshake** is answered and never read as an event:

| Key | | What it holds |
|---|---|---|
| `when` | *needed* | The condition that tells it |
| `echo` | *needed* | A *value*: what is sent back |
| `header`, `text`, `key` | | Where it is sent back: in that header, as the whole body (`text: true`), or as JSON under that key. Left out: JSON under the echo's own last key |
| `unsigned` | | `true` where it comes before the vendor has the secret |
| `keep` | | A kept secret that the vendor sends in it, taken once. Needs `unsigned: true` |

**`missed`** has `by: program` and `horizon`, how far back the vendor can send again (`1h` to `168h`), both *needed*, and `pace`, the least time between two (`1s`, which is what it is left out, to `1m`).

**`gives_up`** has `after`, how long the vendor bears failures (`1h` to `168h`), and `remedy`, what a person does then. Both are *needed*.

### Events

| Key | | What it holds |
|---|---|---|
| `when` | *needed* | The condition that tells it |
| `did` | *needed* | What happened, a sentence of the module's own, at most 200. No place may stand in it |
| `do` | | What to do about it, the same way, at most 600 |
| `for` | *needed* | Whom it wakes: one or a list of at most 12. An event that only `tells` has none |
| `by` | with `for` | A *value*: the account that acted, or `nobody`. Where an account is an id that says nothing to a reader, it is `account`, the same *value*, beside `name`, a *value* for what its owner goes by. An agent is told who acted: a colleague as the company knows them, and anybody else by that name, as somebody the company doesn't know. Where the message has nothing there, somebody unknown acted, and the event wakes all the same |
| `about` | with `for` | A *value*: what it belongs to. Events about one thing are handled together. Not beside `chat` |
| `title`, `link` | | *Values* |
| `text`, `writer` | | *Values*: what somebody wrote, and who. Of a text longer than a turn has room for an agent gets [the start and the end](../concepts/event-system.md#a-long-text-is-cut-and-the-agent-still-wakes). Only what whoever acted wrote can [order an email](../concepts/email.md#writing-first), and of an agent only a `comment` or a message in the `chat` |
| `whole` | | `true` where `text` is all the text of what the event is `about`, as a ticket's description is, which each event on it may bring again. An agent that reads several events at once is shown only the last one's, so never for a comment, nor for one that was changed or deleted. The `writer` stands only in the event that opened the thing, since anybody may have changed it by a later one: one named there counts only where they are who acted |
| `comment` | | `true` where somebody has just written `text` and nothing else happened, or what they wrote it on: `part`, a *value* such as `"{file}:{line}"`, and `unnamed`, a condition for one that is on a part the delivery doesn't name. A run at work gets a comment as its writer's own words, and any other event as something that happened. Whoever acted is the writer, so `writer` can be left out. One that another account wrote, or that has no words, is told as an event, with what it is on. Needs `for`, `text` and an account in `by`. Not beside `whole`, `commit` or `chat`, whose messages are comments already |
| `facts` | | Short pairs shown with it, a *value* by its label, at most 12: `{Priority: ticket.priority}`. Not beside `chat` |
| `commit` | | A *value*: the whole id of the commit it is about, such as the one that a failed check ran on. Of an agent's runs at work, the one that made that commit is told of the event. It is shown as the fact `Commit`. Only with `for`, and not beside `chat` |
| `work` | | The item it is about: `id` (*needed*), `key` and `project`, all *values* |
| `chat` | | Where a message stands in the company's chat: `channel` and `message` (*needed*), `thread`, all *values*, and `direct`, `true` for one only its readers see. Whoever acted is the `writer` where the event names none, so the event of a message that is only forwarded names one. Needs the job [`chat`](#jobs) |
| `answer` | | The module's tool that answers here: `with`, its name (*needed*), and `args`, *values* by name |
| `tell_author` | | `true` where it is news to the agent that acted too |
| `follows` | | For how long the agent that acted hears what else happens there: `1h` to `2160h`, which is what it is left out, or `false` |
| `tells` | | What it says to the engine, at least one of the two. `change`, for a [code host](#jobs): `address` and `state` (`merged` or `closed`), both *needed*, and `at`. `page`, for a [wiki](#jobs) whose page was written, moved or removed: `id` (*needed*) and `space`, its key |
| `fetch` | | `{by: program}`, which looks up what the delivery leaves out. The event reads it as `fetched.<name>`, but not in `when`, `tells` or the account in `by` |

An entry of **`for`** is a *value* that holds an account, or names agents in one of these ways:

| Key | Names |
|---|---|
| `account` | The agents with that account, one or many |
| `mention` | Whoever is mentioned in that text, written as `as` says: `"@{account}"` with the account's name, `"<@{id}>"` or `"agent:{handle}"` |
| `project`, `space` | The lead of the unit, or the seat, that has that project or page space |
| `followers` | `true`: agents named in this conversation before, or that acted in it |
| `addressee` | `true`: the agent whose own address it came to |
| `agent` | The agent in that setting: `"{company.owner}"` |

Beside one of them may stand:

| Key | What it holds |
|---|---|
| `except` | A path to who was named before, with `account` or `mention` |
| `because` | Why it reaches them, said to them |
| `waits` | `true` where somebody waits for this agent's answer |
| `otherwise` | `true` for an entry that counts only where none before it named anybody of the company: an agent, or a [person](#people) by their account. A person is not woken, and counts all the same |

## Tools

By name, at most 64. An agent calls one as `<connection>_<name>`, which may have at most 49 characters.

| Key | | What it holds |
|---|---|---|
| `about` | *needed* | What it does, for the agent, at most 800. It may run over lines |
| `args` | | What the agent says, by name |
| a [request](#requests) | or `by` | What is sent |
| `by` | | `program`, which answers in place of a request. `writes` is then *needed*, unless it `asks` |
| `answer` | | What the agent reads of the answer: paths by name. Left out, all of it. `{names: "items[].name", ids: "items[].id"}` gives two lists in one order, and `{items: items}` the items whole |
| `from` | | The least level that has it |
| `asks` | | That an administrator allows each call first |

An **argument**:

| Key | | What it holds |
|---|---|---|
| `about` | *needed* | At most 300. An argument that the request doesn't use is refused |
| `kind` | | `text` (left out), `number`, `toggle`, `list`, `file` or `files`. A file needs `by: program` and `asks` |
| `options` | | What a text may be, as a list of words |
| `optional` | | `true` where the agent may leave it out |

**`asks`**:

| Key | | What it holds |
|---|---|---|
| `for` | *needed* | Why somebody is asked: `public`, `spend` or `admin`. `public` is for what people outside the team read or see: a reply to a review, a page of the shop, a status update to those who follow an incident. With `by: program`, the most a call may come to, and only there `spend` |
| `to` | *needed* without a program | What a call does, as it stands in the middle of the question: `refund charge {args.charge}` |
| `final` | | `true` where nobody can undo it |

With `by: program` the program says of each call what it does and what would be sent. The engine adds an argument `reason` to a tool that asks.

Once a module has a tool that asks, the credentials of a connection to it stay under `integrations` in the company document: a change that names the variable of one anywhere else is refused ([Connecting an installed module](../getting-started/configuration.md#connecting-an-installed-module)).

### Spend

| Key | | What it holds |
|---|---|---|
| `account` | *needed* | What the vendor bills: `label` (*needed*), `hint`, `example` and `shape` |
| `note` | | How the vendor spends, for whoever allows a call |

## Checks

By name, at most 32: what a [plan or a watch](../concepts/checks.md) may look at, as the company. It only reads.

| Key | | What it holds |
|---|---|---|
| `about` | *needed* | What it reads |
| `needs` | *needed* | What the credential has to be allowed for it, in the vendor's words |
| `args` | *needed* | What the plan or the watch says. Each has `from` or `shape`, and may be `optional` |
| `fields` | *needed* | What it reads of the answer: paths by name, or a list of names with `by: program` |
| a [request](#requests) | or `by` | What is sent, or `program` |
| `said` | | The reading as a sentence of its arguments and fields, at most 200 |
| `pending` | | A condition on an answer that isn't settled yet |
| `holds` | | A request the vendor says yes to where the credential may make this one, or `{by: program}` |

`from` is where the company named what the argument may be: `setting`, one of its settings, `atlas`, a kind of entry there, or both. At least one argument that isn't optional has it.

## Pages

By name, at most 32. The engine builds the address and sends nothing there. The first has nothing but its host to fill in.

| Key | | What it holds |
|---|---|---|
| `label` | *needed* | The page in the vendor's words, one or a list of at most 4, outermost first |
| `url` | *needed* | Its address |
| `args` | | One name, with `from` as in a [check](#checks): what somebody picks one of |
| `paths` | | `true` where a path may follow |
| `except` | | Paths that may not, at most 24: `settings/*/export` |

## Atlas

| Key | What it holds |
|---|---|
| `vendor` | Whose account it is, else the module's name |
| `account` | The vendor's name for it, from the settings. Two connections with one account are one entry |
| `does` | One or a list of what the vendor does for the company: `chat`, `tracker`, `knowledge`, `code_hosting`, `ci`, `monitoring`, `alerting`, `dns`, `cdn`, `compute`, `object_storage`, `database`, `email`, `model_api`, `app_delivery`, `identity`, `analytics`, `monetization`, `advertising` |
| `parts` | What the program reads there, by name, at most 16 |
| `owns` | `domain`, `hostname` or both: names the vendor says are the company's own |

A **part** is one listing behind a permission of its own:

| Key | | What it holds |
|---|---|---|
| `by` | *needed* | `program` |
| `label`, `needs` | *needed* | What it is, and what the credential has to be allowed |
| `holds` | *needed* | One or a list of what an answer may be about |
| `optional` | | `true` where a company need not allow it |
| `does` | | As above, where the part has an entry |

An entry of **`holds`** is a `kind`, narrowed by `under` to keys that have it after the vendor's name, or a `relation` with `from`, and `to` if it matters, each one or a list of kinds. No two parts hold the same.

## Jobs

At least one of:

| Job | What it holds |
|---|---|
| `chat` | The app is the company's [chat](../getting-started/configuration.md#a-chat-from-a-module). `{}` is enough. `status` shows that an agent is at work: `every`, how often it is sent again, `3s` to `5m`, and `set`, a [request](#requests), both *needed*, and `clear`, one that takes it away. They may name `{args.channel}` and `{args.thread}`, and `set` also `{args.text}`. `thread: {by: program}` reads what stands before a message. `messages` is the address of a message, so that links to it are drawn: [below](#jobs) |
| `code_host` | The app keeps the company's code |
| `tracker` | The app can be where the company keeps its [work](../getting-started/configuration.md#tracker), if one of its [events](#events) says which item it is about (`work`) |
| `knowledge` | The app can be where the company keeps its [pages](../getting-started/configuration.md#knowledge) |

**`messages`** of a `chat` is an address such as `"https://{agent.site.workspace}.example.com/archives/{channel}/{message}"`. `{message}`, and `{channel}` where the address has it, stand alone between two slashes, something before them says which workspace it is, and there is no query. That may be a value that the program keeps for an agent. Of the host's name such a value is only the front, before a dot and an ending of two parts or more that the file writes: a link never leaves `.example.com`, and whoever installs the module is shown it with the hosts of the pages. A link to a message in the workspace of any agent of the connection is drawn as one ("Message in acme.example.com"). Every other address is its host and path, as all are until an agent has the value.

**`code_host`**:

| Key | | What it holds |
|---|---|---|
| `by` | *needed* | `program` |
| `called` | *needed* | What its people call a change, in small letters: `pull request` |
| `repositories`, `changes` | *needed* | The addresses of a repository's page and a change's, with `{owner}/{name}`, or `{repository}` where its path may be longer, and `{number}` |
| `issues`, `commits` | | The same with `{number}` and `{commit}` |
| `shown` | *needed* | How its people write a change: `"{repository}#{number}"` |
| `under` | *needed* | Whose repositories are the company's, at most 12 |
| `files` | | `true` where the program also hands over a repository's files, for the atlas |

**`tracker`**, at least one of:

| Key | | What it holds |
|---|---|---|
| `by` | | `program`, which says which projects there are |
| `items` | | The address of an item's page, so that links to it are drawn: `"{company.site}/browse/{key}"`. `{key}` stands alone between two slashes, a setting before it holds the company's own site or workspace, and there is no query |

**`knowledge`**:

| Key | | What it holds |
|---|---|---|
| `by` | *needed* | `program`, which searches the pages, reads and lists them |
| `pages` | | The address of a page, so that links to it are drawn: `"{company.site}/wiki/spaces/{space}/pages/{id}"`. As `items` above, with `{id}` in place of `{key}`, and `{space}` where the address has it |

## Program

The package's WebAssembly program, `module.wasm`: a command for WASI preview 1, which imports nothing else and exports `_start` and its memory. What it is asked stands where that is needed, as `by: program`, and the engine asks it nothing else. [The protocol](https://github.com/crewlet/integrations/blob/main/sdk/protocol.md) has each question and its answer.

| Key | | What it holds |
|---|---|---|
| `protocol` | *needed* | `1`. Not in a product's file |
| `reads` | | Requests that change nothing at the vendor though they are no GET, at most 64. A write doesn't belong here: it would go out without anybody being asked. Where the program may only look, it sends these, GET and HEAD |
| `looks_as` | | `agents`, at a vendor where the company has no account of its own: checks, the atlas and what may be offered are then read as the agents that are on, each once its account there can be used |

An entry of **`reads`** has an address under its method, without a query. `*` stands for any one part of the path, and `*:search` for any with that verb. Beside it may stand:

| Key | What it holds |
|---|---|
| `when` | What the request has to say: `query.<name>`, `form.<name>` or `json.<path>`, each with the values that pass |
| `body` | All that it sends, to the letter |
