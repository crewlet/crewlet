package redact

import (
	"strings"
	"testing"
)

// A FILE THAT ONLY SAYS WHERE ITS PASSWORD IS STANDS AS WRITTEN, one line of it alone and all
// of them together: these are the lines a stored script no longer runs without. Every form is
// taken from public code. `§` stands for a back quote.
//
// Mutations, each red: hand [rule.applyBut] no keep; drop any form of [references], [lookup],
// [addressed], [shellDefault] or [shellUsed]; judge no expression ([bareExpr]).
func TestAFileThatOnlyNamesItsPasswordStandsAsWritten(t *testing.T) {
	t.Parallel()
	for name, lines := range namesItsPassword() {
		for _, line := range append(lines, strings.Join(lines, "\n")) {
			if got := Written(name, line); got != line {
				t.Errorf("%s:\n%s\nis kept as\n%s", name, line, got)
			}
		}
	}
}

// THE PASSWORD ITSELF IS HIDDEN IN A FILE AS ANYWHERE, a literal in each place a reference may
// stand in as well, and whatever line stands before it or after: which of the two a value is, it
// says itself.
//
// Mutations, each red: judge a run's first key alone; take a default, a quoted word, a number
// or a hash's text for a reference; let a reference end anywhere.
func TestAPasswordInAFileIsHidden(t *testing.T) {
	t.Parallel()
	kept := namesItsPassword()
	for name, lines := range holdsItsPassword() {
		for _, line := range lines {
			line, secret, _ := strings.Cut(line, "¦")
			if secret == "" {
				secret = "hunter2"
			}
			hidden := Written(name, line)
			if strings.Contains(hidden, secret) || !strings.Contains(hidden, passwordMarker) && !strings.Contains(hidden, addressMarker) {
				t.Errorf("%s: %s\nis kept as\n%s", name, line, hidden)
			}
			for _, beside := range kept[name] {
				for text, want := range map[string]string{line + "\n" + beside: hidden + "\n" + beside, beside + "\n" + line: beside + "\n" + hidden} {
					if got := Written(name, text); got != want {
						t.Errorf("%s:\n%s\nis kept as\n%s\nwant\n%s", name, text, got, want)
					}
				}
			}
		}
	}
}

// namesItsPassword is, by the name of a file, lines that hold a password's key and no password.
func namesItsPassword() map[string][]string {
	return fileLines(map[string]string{
		"x.sh": `
git clone "https://x-access-token:$TOKEN@git.example.com/o/r"
git clone https://$USER:${TOKEN}@git.example.com/o/r
export DATABASE_URL=postgres://app:${DB_PASS:?set it}@db.example.com/x
export DATABASE_URL="postgres://$DB_USER:${DB_PASS:-}@db.example.com/x"
export DATABASE_URL="postgres://app:${DB_PASSWORD:-}@db.example.com/x"
export DATABASE_URL="postgres://app:${POSTGRES_PASSWORD:?}@db.example.com/x"
export DATABASE_URL="postgres://app:${POSTGRES_PASSWORD:?set it}@db.example.com/x"
export DATABASE_URL="postgres://app:${POSTGRES_PASSWORD:-$PGPASSWORD}@db.example.com/x"
export DATABASE_URL="postgres://${DB_USER:-app}:${DB_PASSWORD:-}@db.example.com/x"
git clone "https://x:${TOKEN:-${GH_TOKEN:-}}@git.example.com/o/r"
sh -c 'git clone https://$USER:$TOKEN@git.example.com/o/r'
ssh host "git clone 'https://$USER:$TOKEN@git.example.com/o/r'"
jq -r '"https://\(.user):\(.password)@\(.host)/x"' db.json
curl -x "http://$PROXY_USER:$(pass)@proxy.example.com:3128" https://example.com
sed -E 's|://[^:]+:[^@]+@|://***:***@|' urls.txt
sed 's|://.*:.*@|://|' urls.txt
sed -E 's|(https?://)([^:]+):[^@]+@|\1\2:***@|' urls.txt
npm config set registry http://localhost:4873
curl "http://localhost:$PORT/@vite/client"
grep -E '://.+:[^/@]+@' urls.txt
export PASSWORD=$REPORT_PASSWORD
PGPASSWORD="$DB_PASS" psql -h db
PASSWORD="$(cat "$HOME/.pw")"
PASSWORD=$(vault read -field=password secret/db)
read -rsp "Password: " password
PASSWORD="${PASSWORD:?set it}"
: "${DB_PASSWORD:?DB_PASSWORD is required}"
if [ -z "${DB_PASSWORD:-}" ]; then
PASSWORD=${PASSWORD:-$OTHER}
PASSWORD="${PASSWORD:-$(cat x)}"
curl --password="$PW" x
password=$1
password="${1}"
PASSWORD=${A}${B}
PASSWORD=
PASSWORD=""
PASSWORD="$USER:$PW"
USERPWD="$U:$P"
pwd=$(pwd)
PWD="$HOME/work"
curl -d "username=$USER&password=$PASSWORD&grant_type=password" https://example.com
curl -d "{\"user\": \"bot\", \"password\": \"$PW\"}" https://example.com
curl -d "{\"password\":\"$PW\",\"user\":\"bot\"}" https://example.com
curl -d '{"password":"'"$PW"'","user":"bot"}' https://example.com
curl -d '{"password":"'$PW'"}' https://example.com
curl -d password='"$PW"' https://example.com
jq -n --arg p "$PW" '{password: $p}'
jq '{password: .data.password}'
jq '{user: .user, password: .password}'
echo -e "user=bot\npassword=$PW\nhost=x"
helm install --set auth.password=$PW,auth.user=bot x
helm install --set auth.password="$PW",auth.user=bot x
kubectl create secret generic db --from-literal=password="$PW"
echo "Password: not set"
echo "password: ${PW:0:4}..."
echo "password: ${PW%x}"
echo "${PASSWORD:0:2}..."
echo "${PASSWORD:2}"
PASSWORD=${ARR[0]}
PASSWORD=${!NAME}
psql "host=x password=$PW user=bot"
sshpass -e ssh x # password: from SSHPASS
docker run -v $PWD:/work -w /work node
docker run -v "$PWD":/work -w /work node
docker run -v "$PWD:/work" node
docker run -v §pwd§:/work node
PASSWORD="${1:?usage: x.sh PASSWORD}"
PASSWORD="${1:-}"
PASSWORD="${1:-$DB_PASSWORD}"
PASSWORD= # set below
grep ^DB_PASSWORD= .env | cut -d= -f2-
grep '^DB_PASSWORD=' .env | cut -d= -f2-
grep DB_PASSWORD= config/prod.env.local
grep -oP 'PASSWORD=\K.*' .env
sed -n 's/^PASSWORD=//p' .env
sed -n 's/^PASSWORD=\(.*\)/\1/p' .env
sed -i '/^PASSWORD=/d' .env
sed -i "s|^PASSWORD=.*|PASSWORD=$NEW|" .env
sed -E "s/(PASSWORD=).*/\1$NEW/" .env
sed 's/PASSWORD=[^ ]*/PASSWORD=***/g' .env
sed '/^PASSWORD=/!d; s/^PASSWORD=//;s/"//g' .env
printf 'PASSWORD=%s\n' "$PW" > .env
awk -F= '/^PASSWORD=/{print $2}' .env
PASSWORD=${line#PASSWORD=}
[[ "$PASSWORD" =~ ^.{8,}$ ]] || exit 1
case "$1" in --password=*) PASSWORD="${1#*=}" ;; esac
`,
		"x.py": `
url = f"postgres://{user}:{password}@{host}/x"
url = f"postgres://{user}:{quote_plus(password)}@{host}/x"
url = "postgres://%s:%s@%s/x" % (user, password, host)
url = "postgres://{}:{}@{}/x".format(user, password, host)
url = "postgres://%(user)s:%(password)s@%(host)s/x" % given
url = re.sub(r"://\S+:\S+@", "://", url)
url = "https://user:password@example.com"
url = "https://user:<password>@example.com"
password = os.environ["SMTP_PASSWORD"]
password = os.environ.get("SMTP_PASSWORD", "")
password = os.environ.get("SMTP_PASSWORD","")
s.login(user=u, password=os.getenv("SMTP_PASSWORD"), x=1)
password=password
password=password,
password = args.password
self.password = password
def connect(user: str, password: str):
def connect(user: str, password: str | None = None) -> None:
def connect(user, password=None):
password = getpass.getpass("Password: ")
password = input("Enter the password: ")
password = keyring.get_password("service", "user")
password = subprocess.check_output(["op", "read", ref])
password = subprocess.check_output(["op","read","op://x/y"])
password = open("/run/secrets/db").read().strip()
password = open(os.path.expanduser("~/.pw")).read()
password = Path("/run/secrets/db").read_text().strip()
password = json.load(open("/x"))["password"]
password = str(os.environ["X"])
password = quote(os.environ["X"])
password = urllib.parse.quote(password)
password=password.encode("utf-8")
password = cfg.get("db", "password")
password = cfg["db"]["password"]
password = cfg.get("db","password")
password = secrets.token_urlsafe(16)
password = conf("DB_PW")
password = conf("db-password")
schema = {"password": {'type': 'string'}}
password = ''.join(random.choice(chars) for _ in range(16))
password = ""
password = b""
password = f"{base}"
data = f"username={user}&password={password}"
data = f"grant_type=password&username={u}&password={quote(p)}&x=1"
data = "user=%s&password=%s" % (u, p)
data = "user=%s&password=%s"%(u,p)
data = "user=%(user)s&password=%(password)s" % given
data = "user={}&password={}".format(u, p)
data = "user={0}&password={1}".format(u, p)
data = "password=" + pw
data = "password="+pw
return {"user": u, "password": p}
return {"password":p,"user":"bot"}
return {"password": os.environ["PW"], "user": u}
return {"password": os.environ["PW"]}
print("Password: not set")
parser.add_argument("--password", default=os.environ.get("PW"), help="x")
if password == "":
password: str = Field(...)
password = config.db.password
user, password = auth.split(":")
user, password = auth.split(":", 1)
user, password = auth.split(":",1)
password = resp.read().decode("utf-8").rstrip("\n")
password = await store.get("x")
password = 0
cur.execute("ALTER ROLE x PASSWORD = :password", {"password": pw})
conn = connect(f"host={h} password={p[0]} user={u}")
if not password: sys.exit("set it")
password = self.ui.config(b"smtp", b"password")
password = auth.get(b"username")
password = (self.password.encode("utf-8"))
password = password[1:-1]
m = re.search(r"password=(\S+)", text)
m = re.search(r'password:\s*(\S+)', text)
m = re.search(r"password=[A-Za-z0-9]{8,64}", text)
text = re.sub(r"password=\S+", "password=***", text)
if line.startswith("PASSWORD="):
password = line.split("PASSWORD=")[1].strip()
password = line[len("PASSWORD="):]
raise TypeError("password: expected text")
`,
		"x.js": `
const url = §https://${user}:${encodeURIComponent(password)}@${host}/x§;
const url = §https://${process.env.X_USER}:${process.env.X_PASS}@example.com§;
const password = process.env.DB_PASSWORD;
  password: process.env.DB_PASSWORD,
  password: process.env.DB_PASSWORD ?? "",
  password: process.env.DB_PASSWORD!,
const password = await ask("Password: ");
const password = core.getInput("db-password");
const password = fs.readFileSync("/run/secrets/db", "utf8").trim();
const password = fs.readFileSync("/run/secrets/db","utf8").trim();
const password = execSync("op read op://x/y").toString();
const body = §user=${user}&password=${password}§;
const body = §password=${encodeURIComponent(password)}&x=1§;
const body = "password=" + encodeURIComponent(pw);
this.password = password;
form.password = document.getElementById("password").value;
const pwd = process.cwd();
password: z.string().min(8),
const { data } = await x({ password });
fetch(u, { body: JSON.stringify({ user, password: pw }) });
  case "password": return ask("it");
`,
		"x.ts": `
  password: string;
  password: string | undefined;
constructor(private password: string) {}
type A = { password: Secret<string> };
`,
		"x.go": `
password := os.Getenv("DB_PASSWORD")
cfg := Config{Password: os.Getenv("DB_PASSWORD"), User: "bot"}
password := flag.String("password", "", "the password")
if password == "" {
return Config{Password: password}, nil
password, err := read()
Password string §json:"password"§
`,
		"x.json": `
{"password": "${DB_PASSWORD}"}
{"password":"${DB_PASSWORD}","user":"bot"}
  "password": "env:DB_PASSWORD",
  "password": "{env:DB_PASSWORD}",
  "password": null,
  "password": true,
  "password": "",
  "password": {"type":"string","format":"password"},
  "password": {
  "password": "string",
  "command": "export PASSWORD=$PW && run",
  "command": "PASSWORD=\"$PW\" run",
  "PASSWORD": "$PW",
  "password": "op://vault/item/password",
{"env":{"DATABASE_URL":"postgres://app:${DB_PASSWORD:-}@db.example.com/x"},"command":"mcp-db"}
  "url": "postgres://{env:DB_USER}:{env:DB_PASS}@db.example.com/x",
  "url": "postgres://${env:DB_USER}:${env:DB_PASS}@db.example.com/x",
  "url": "postgres://app:${input:db_pass}@db.example.com/x",
  "url": "postgres://app:{file:db-pass}@db.example.com/x",
`,
		"x.yaml": `
url: postgres://app:${DB_PASSWORD}@db.example.com/x
url: postgres://app:${DB_PASSWORD:-}@db.example.com/x
url: postgres://app:${POSTGRES_PASSWORD:?set it}@db.example.com/x
url: 'postgres://app:$DB_PASS@db.example.com/x'
url: "postgres://app:{{db_password}}@db.example.com/x"
url: https://${{ secrets.USER }}:${{ secrets.TOKEN }}@git.example.com/o/r
url: postgres://app:DB_PASSWORD@db.example.com/x
image: docker://alpine:3.19@sha256:0123456789abcdef
password: ${{ secrets.DB_PASSWORD }}
password: <%= ENV["DB_PASSWORD"] %>
password: '${DB_PASSWORD}'
password: SMTP_PASSWORD
password: awssm://prod/db
password: {type: string, format: password}
password: "{{ vault_password }}"
password: {{ .Values.password }}
password: $PW
password: "${PW}"
password: ''
password: null
password: !secret db_password
password: *db_password
password: file:/run/secrets/db
password: /run/secrets/db
password: /var/run/secrets/db/password
`,
		"x.md": `
Password: <your password>
Password: <password>
Password: ask the founder
- §password§: the user's password
- **Password:** set by §DB_PASSWORD§
| Password: | $PW |
password: YOUR_PASSWORD
password: DB_PASSWORD_HERE
password: your_db_password
- §DB_PASSWORD§: specifies the user's
Password: lives in 1Password
`,
		"x.rb": `
password = ENV["DB_PASSWORD"]
password = ENV.fetch("DB_PASSWORD")
self.password = password
password: password,
puts "password=#{password}"
`,
		"x.php": `
$dsn = "mysql://$user:$pass@$host/x";
$dsn = "mysql://{$user}:{$pass}@{$host}/x";
$password = $_ENV['DB_PASSWORD'];
$password = getenv('DB_PASSWORD');
$this->password = $password;
$password = $config['db']['password'];
$password = $this->password;
$password = $config->get("db_pw");
$password = $request?->input('pw');
`,
		"x.ps1": `
$Password = $env:DB_PASSWORD
`,
		"x.pl": `
my $password = $ENV{DB_PASSWORD};
my $password = $self->{password};
`,
		"x.cmd": `
set PASSWORD=%DB_PASSWORD%
`,
		"x.java": `
String password = System.getenv("DB_PASSWORD");
String password = System.getenv().get(KEY).trim();
this.password = password;
this.password = other.password;
`,
		"x.rs": `
    password: &'r str,
    password: &'static str,
let password = std::env::var("DB_PW")?;
`,
		"x.tsx": `
const password = process.env.DB_PW;
`,
	})
}

// holdsItsPassword is, by the name of a file, lines that hold a password, after a `¦` where it
// is another word than hunter2.
func holdsItsPassword() map[string][]string {
	return fileLines(map[string]string{
		"x.sh": `
git clone https://tom:hunter2@git.example.com/o/r
git clone https://tom:hunter2/xY9zz@git.example.com/o/r
export DATABASE_URL="postgres://app:hunter2@db.example.com/x"
export DATABASE_URL=postgres://app:${DB_PASS:-hunter2}@db.example.com/x
export DATABASE_URL=postgres://app:${DB_PASSWORD:-hunter2}@db.example.com/x
git clone "https://x:${TOKEN:-${GH_TOKEN:-hunter2}}@git.example.com/o/r"
git clone "https://${GH_USER:-git}:hunter2@git.example.com/o/r"
git clone 'https://tom:$ecret1@git.example.com/o/r'¦$ecret1
psql 'jdbc:postgresql://tom:$ecret1@db.example.com/x'¦$ecret1
curl https://tom:пароль@example.com¦пароль
curl https://tom:密码密码@example.com¦密码密码
curl https://tom:٣٤٥٦@example.com¦٣٤٥٦
curl https://$USER:hunter2@example.com
curl https://tom:$A-hunter2@example.com
curl https://tom:x${A}@example.com¦x${A}
curl https://tom:mypassword@example.com¦mypassword
curl https://admin:vault@example.com¦:vault
PASSWORD=hunter2
PASSWORD="hunter2" run
password='$ecret1'¦$ecret1
PASSWORD=x$A¦x$A
PASSWORD=$A-hunter2
PASSWORD="$A"hunter2
PASSWORD=${PASSWORD:-hunter2}
PASSWORD="${PASSWORD:-hunter2}"
: "${PASSWORD:=hunter2}"
PASSWORD=$'hunter2'
USERPWD=$USER:hunter2
curl -d "password=$PW&confirm_password=hunter2" x
curl -d "{\"password\":\"$PW\",\"old_password\":\"hunter2\"}" x
curl -d '{"password":"hunter2"}' x
PWD={hunter2}
PASSWORD=correct¦correct
PASSWORD='correct horse'¦'correct
PASSWORD=Tr0ub4dor&3¦Tr0ub4dor&3
password=12345678¦12345678
PASSWORD=mypassword¦mypassword
PASSWORD=test-password¦test-password
PASSWORD=my_password¦my_password
PASSWORD="mypassword"¦mypassword
PASSWORD=P@ssw0rd¦P@ssw0rd
PASSWORD=password1¦password1
pwd=/home/bot¦/home/bot
PASSWORD=$PW:hunter2
openssl rsa -passin password:hunter2
echo "PASSWORD= hunter2"
sed -i 's/^PASSWORD=.*/PASSWORD=hunter2/' .env
sed -E 's/(PASSWORD=).*/\1hunter2/' .env
PASSWORD=[hunter2]
PASSWORD=.*hunter2
`,
		"x.py": `
url = f"postgres://{user}:hunter2@{host}/x"
url = "postgres://postgres:hunter2@localhost:5432/x"
password = "hunter2"
password="hunter2",
password = 'hunter2 x'
password = b"hunter2"
password = f"hunter2{x}"
password = os.environ.get("X","hunter2")
password = SecretStr("hunter2")
password = b64decode("aHVudGVyMg==")¦aHVudGVyMg
password = get_password_hash("hunter2")
password = hash("mypassword")¦mypassword
password = 12345678¦12345678
password = ["hunter2","x"]
data = "password=hunter2&x=1"
data = "password="+"hunter2"
# password: hunter2
x = {"password":"hunter2","user":"bot"}
password=foo(a,"hunter2")
password = foo("1234567")¦1234567
`,
		"x.js": `
const password = process.env.DB_PASSWORD||"hunter2";
const password = "hunter2";
  password: 'hunter2',
const u = §password=hunter2§;
const u = §password=${x||"hunter2"}§;
`,
		"x.go": `
Password: "hunter2",
password := []byte("hunter2")
`,
		"x.json": `
{"password": "hunter2"}
{"password":"$PW","old_password":"hunter2"}
{"env":{"DATABASE_URL":"postgres://app:${DB_PASSWORD:-hunter2}@db.example.com/x"}}
  "url": "postgres://app:{env:DB_PASS:-hunter2}@db.example.com/x",
  "password": 12345678,¦12345678
`,
		"x.yaml": `
url: postgres://app:hunter2@db.example.com/x
password: hunter2
password: "hunter2"
password: supersecret¦supersecret
password: ["admin:hunter2"]
password: 12345¦12345
`,
		"x.md": `
Password: hunter2
Password: swordfish¦swordfish
`,
	})
}

// fileLines is each file's lines, a back quote for each `§`.
func fileLines(files map[string]string) map[string][]string {
	lines := make(map[string][]string, len(files))
	for name, text := range files {
		lines[name] = strings.Split(strings.Trim(strings.ReplaceAll(text, "§", "`"), "\n"), "\n")
	}
	return lines
}

// A KEY WHOSE LINE ENDS AFTER ITS SEPARATOR takes no other line for its value: not the
// environment's next variable, a condition's statement or a document's fence. A value that does
// stand below its key is judged like one beside it.
//
// Mutations, each red: hold the rule to no bound of the file's ([judged.names]); drop a block's
// word, a shell's lines, an assignment or a statement from it; end a block within brackets or
// after another colon; take a comment or a string's text for code, or lose where one ends; keep
// a value longer than is read of it.
func TestAKeyTakesNoOtherLineOfAFileForItsValue(t *testing.T) {
	t.Parallel()
	for _, file := range [][2]string{
		{".env.example", "DB_PASSWORD=\nDB_HOST=localhost\nDB_USER=\n"},
		{"config/.env.example", "DB_PASSWORD=\nexport DB_HOST=localhost\n"},
		{"x.env", "DB_PASSWORD=\n\n# where it is\nDB_HOST=localhost\n"},
		{"x.sh", "PASSWORD=\nwhile true; do\n"},
		{"x.sh", "export PASSWORD=$DB_PASSWORD\n: \"${HOST:=localhost}\"\n"},
		{"x.sh", "f() {\n  PASSWORD=   \n  shift\n}\n"},
		{"login", "#!/usr/bin/env bash\nPASSWORD=\nread -r PASSWORD\n"},
		{"x.sh", "cat > .env <<EOF\nPASSWORD=$PW\nHOST=x\nEOF\n"},
		{"x.py", "if not password:\n    raise ValueError(\"set it\")\n"},
		{"x.py", "def f():\n    if password:\n        print(\"ok\")\n        log(\"then\")\n    return\n"},
		{"x.py", "if password:\n    log(\"set\")\nelif key == \"password\":\n    log(\"asked\")\n"},
		{"x.py", "while not password:\n    log(\"none\")\n    password = input(\"Password: \")\n"},
		{"x.py", "for c in password:\n    log(\"one\")\n"},
		{"x.py", "with ask() as password:\n    log(\"got\")\n"},
		{"x.py", "async with ask() as password:\n    log(\"got\")\n"},
		{"x.py", "try:\n    login()\nexcept BadPassword:\n    log(\"again\")\n"},
		{"x.py", "match password:\n    case Password:\n        log(\"it\")\n"},
		{"x.py", "class Password:\n    \"\"\"One.\"\"\"\n"},
		{"x.py", "password = (\n    os.environ[\"X\"]\n)\n"},
		{"login", "#!/usr/bin/python3\nif not password: sys.exit(\"set it\")\n"},
		{"x.js", "const password =\n  process.env.X;\n"},
		{"x.js", "switch (key) {\n  case \"password\":\n    log(\"it\");\n    break;\n}\n"},
		{"login", "#!/usr/bin/env node\nconst password =\n  process.env.X;\n"},
		{"x.go", "switch key {\ncase \"password\":\n\tt.Fatal(\"none\")\n}\n"},
		{"x.py", "\"\"\"It's here.\"\"\"\nlogin(password=chosen)\n"},
		{"x.py", "say(\"a \\\"quote\"); login(password=chosen)\n"},
		{"x.js", "/* don't */ login({password: chosen});\n"},
		{"x.js", "const quote = /[\"']/;\nlogin({password: chosen});\n"},
		{"x.yaml", "password:\n  valueFrom:\n    secretKeyRef:\n      name: x\n"},
		{"x.yaml", "password:\nuser: bot\n"},
		{"x.md", "Then type the password:\n\n```sh\n./login.sh\n```\n"},
		{"x.md", "Rules for a password:\n\n- at least twelve signs\n- no name\n"},
		{"x.md", "Setting the password:\n1. run login.sh\n2. type it\n"},
		{"x.md", "> Setting the password:\n> * run login.sh\n"},
		{"x.md", "```python\nif not password:\n    raise SystemExit(\"set it\")\n```\n"},
		{"x.md", "```sh\nDB_PASSWORD=\nDB_HOST=localhost\n```\n"},
	} {
		if got := Written(file[0], file[1]); got != file[1] {
			t.Errorf("%s:\n%s\nis kept as\n%s", file[0], file[1], got)
		}
	}
	for _, file := range [][2]string{
		{".env", "DB_PASSWORD=\nMYSQL_PWD=hunter2\n"},
		{"x.sh", "PASSWORD=\\\nhunter2\n"},
		{"x.py", "x = {\n    \"password\":\n        \"hunter2\",\n}\n"},
		{"x.py", "password = \\\n    \"hunter2\"\n"},
		{"x.py", "if f({\"password\":\n      \"hunter2\"},\n     x):\n    pass\n"},
		{"x.py", "if f(lambda password:\n     \"hunter2\",\n     x):\n    pass\n"},
		{"x.py", "\"\"\"\npassword: hunter2\n\"\"\"\n"},
		{"x.py", "'''\npassword: hunter2\n'''\n"},
		{"x.js", "// password: hunter2\n"},
		{"x.js", "/*\n * password: hunter2\n */\n"},
		{"x.js", "const s = `\npassword: hunter2\n`;\n"},
		{"x.py", "if not password:\n    password = \"hunter2\"\n"},
		{"x.py", "if not password: password = \"hunter2\"\n"},
		{"x.py", "if ok: d = {\"password\": \"hunter2\"}\n"},
		{"x.py", "if ok: connect(password=\"hunter2\")\n"},
		{"x.py", "if ok: ask = lambda password: \"hunter2\"\n"},
		{"x.py", "password = a" + strings.Repeat(".a", maxJudgedBytes) + "+\"hunter2\"\n"},
		{"x.sh", "PASSWORD=$A" + strings.Repeat(".", maxJudgedBytes) + "hunter2\n"},
		{"x.js", "const password =\n  \"hunter2\";\n"},
		{"x.js", "const p = given ? password : \"hunter2\";\n"},
		{"x.yaml", "password:\n  hunter2\n"},
		{"x.yaml", "password: |\n  hunter2\n"},
		{"x.yaml", "password:\n  - hunter2\n"},
		{"x.yaml", "password:\n  - $PW\n  - hunter2\n"},
		{"x.md", "Password:\nhunter2\n"},
		{"x.md", "Password:\n\n- hunter2\n"},
		{"x.md", "Password:\n1. hunter2\n"},
		{"x.md", "Password:\n\nhunter2=x9\n"},
		{"x.md", "password=\nhunter2k0Zm9vYmFy=\n"},
		{"x.md", "if not password:\n    password = \"hunter2\"\n"},
		{"x.md", "if not password:\n    db_password = \"hunter2\"\n"},
		{"x.sh", "PASSWORD=$PW&DB_PASSWORD= hunter2\n"},
		{"x.sh", "curl https://tom:$hunter2" + strings.Repeat(".", maxJudgedBytes) + "@example.com\n"},
	} {
		if got := Written(file[0], file[1]); strings.Contains(got, "hunter2") {
			t.Errorf("%s:\n%s\nis kept as\n%s", file[0], file[1], got)
		}
	}
}

// A PASSWORD WRITTEN AFTER ITS TYPE is one all the same, and what only says where one is
// stands there too, in a program and in a document that shows one.
//
// Mutations, each red: read a typed key's value where its type is; take any words before a `=`
// for a type, a comparison for one, a list, or what follows the brackets the key stands in; end
// one within its own brackets or a string.
func TestAPasswordBehindItsTypeIsJudged(t *testing.T) {
	t.Parallel()
	for name, lines := range fileLines(map[string]string{
		"x.py": `
password: str = "hunter2"
password: str="hunter2"
password: Optional[str] = "hunter2"
password: Annotated[str, Field(min_length=8)] = "hunter2"
password: Annotated[str, typer.Option(help="the user's, or a new one")] = "hunter2"
login = lambda {password: pw = "hunter2"}: pw
password: str | None = "hunter2"
def connect(host: str, password: str = "hunter2", port: int = 5432) -> None:
if ok: password: str = "hunter2"
say("password: str = hunter2")
`,
		"x.ts": `
let password: string = "hunter2";
private password: string | undefined = 'hunter2';
const password: Secret<string> = "hunter2";
function f(password: string = "hunter2") {}
`,
		"x.md": `
password: str = "hunter2"
    password: Optional[str] = "hunter2"
let password: string | undefined = "hunter2";
password: hunter2 user = bob
Password: hunter2 = the old one
`,
		"x.rs": `
let password: &str = "hunter2";
const PASSWORD: &'static str = "hunter2";
let password: String = "hunter2".into();
`,
		"x.kt": `
val password: String? = "hunter2"
val password: kotlin.String = "hunter2"
`,
	}) {
		for _, line := range lines {
			if got := Written(name, line+"\n"); strings.Contains(got, "hunter2") {
				t.Errorf("%s: %s\nis kept as\n%s", name, line, got)
			}
		}
	}
	for name, lines := range fileLines(map[string]string{
		"x.py": `
password: str = os.environ["DB_PASSWORD"]
password: Optional[str] = None
def connect(host: str, password: str = "", port: int = 5432) -> None:
def connect(password: str, user: str = "bot") -> None:
password: Annotated[str, typer.Option(help="the user's, or a new one")] = None
ask = {"password": given == "x", "user": "bot"}
ask = {"password": given != "x", "user": "bot"}
d = {"password": given}; user = "bot"
if key == "password": user = "bot"
`,
		"x.ts": `
let password: string = process.env.DB_PASSWORD;
function f(password: string = "") {}
const f = ({ password }: { password: string }, { user = "bot" }) => {};
const f = { password: (x) => "of " + x };
  case "password": user = "bot"; break;
`,
		"x.md": `
password: str = os.environ["DB_PASSWORD"]
let password: string = process.env.DB_PASSWORD;
`,
		"x.rs": `
let password: &str = &config.password;
pub password: String,
password: &'static str,
`,
	}) {
		for _, line := range lines {
			if got := Written(name, line+"\n"); got != line+"\n" {
				t.Errorf("%s: %s\nis kept as\n%s", name, line, got)
			}
		}
	}
}

// WHAT A FILE IS KEPT AS CHANGES NO MORE: kept again it is the same text, and a reader is shown
// of it what one is of the file itself. Every other secret in it goes as [Secrets] has it go,
// one written as a password too.
//
// Mutations, each red: write no key's marker; run the password's rule before the others.
func TestAKeptFileIsReadLikeItself(t *testing.T) {
	t.Parallel()
	token := "sk-" + "ant-" + strings.Repeat("a1B2", 24)
	secrets := "token " + token + "\nPASSWORD=" + token + "\n-----BEGIN PRIVATE KEY-----\n" +
		strings.Repeat("Ab12cdEF34gh", 5) + "\n-----END PRIVATE KEY-----\n"
	for _, files := range []map[string][]string{namesItsPassword(), holdsItsPassword()} {
		for name, lines := range files {
			for _, line := range lines {
				line, _, _ = strings.Cut(line, "¦")
				kept := Written(name, line)
				if again := Written(name, kept); again != kept {
					t.Errorf("%s: %s\nkept again is\n%s", name, kept, again)
				}
				if got, want := Secrets(kept), Secrets(line); got != want {
					t.Errorf("%s: %s\nis shown as\n%s\nwant\n%s", name, line, got, want)
				}
				if got, want := Written(name, secrets+line), Secrets(secrets)+kept; got != want {
					t.Errorf("%s: below other secrets\n%s\nis kept as\n%s\nwant\n%s", name, line, got, want)
				}
			}
		}
	}
}

// A PROGRAM'S TEXT IS READ ONCE, however many values in it are asked about: each is told by what
// was read before it and what stands since.
//
// Mutation, red: read it from its start for every value.
func TestAProgramsTextIsReadOnce(t *testing.T) {
	t.Parallel()
	const text = `a = "b" + pwd`
	c := codeReader{text: text, opens: python.opens}
	if c.at(len(`a = "b`)) || !c.at(len(`a = "b" + `)) {
		t.Fatal("a string's text is read as code, or what follows it as a string")
	}
	c.text = `"""` + text[len(`"""`):] // what it has read, no longer there
	if !c.at(len(text)) {
		t.Error("the text before the last value asked about was read again")
	}
}

// A FILE OF MANY PASSWORDS' KEYS COSTS WHAT ITS BYTES COST, however long its lines: judging
// reads a bounded stretch about each key ([maxJudgedBytes]) and goes through each value once.
//
// Mutation, red: judge a value's keys each by a pass of its own.
func TestAFileOfManyPasswordKeysIsLinear(t *testing.T) {
	t.Parallel()
	for name, unit := range map[string]string{"x.sh": "pwd=$A&", "x.py": "pwd=a&", "x.js": "pwd:a,"} {
		of := func(lineBytes int) string {
			line := strings.Repeat(unit, lineBytes/len(unit)-1) + "\n"
			return strings.Repeat(line, (16<<10)/len(line))
		}
		if ok, short, long := withinFactor(func(text string) { Written(name, text) }, of(1<<10), of(16<<10), 3); !ok {
			t.Errorf("%s: %v on a line of 16 KiB against %v on lines of one", name, long, short)
		}
	}
}
