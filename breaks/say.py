p='internal/sandbox/executor/qwen_helper.mjs'
s=open(p).read()
a="        const said = this.limitRecord(session)\n"
assert s.count(a)==1
s=s.replace(a,a+'''        const seen = (when) => {
          const chat = this.chatFile(session)
          for (const file of [chat.replace(/\\.jsonl$/, ".telemetry.json"), chat]) {
            let text = null
            try { text = fs.readFileSync(file, "utf8") } catch {}
            const ids = (text ?? "").split("\\n").filter((l) => l.includes("qwen-code.api_error")).map((l) => {
              const e = JSON.parse(l).systemPayload?.uiEvent; return [e?.execution_id, e?.status_code, String(e?.error_message).slice(0, 60)] })
            process.stderr.write("crewlet: SEEN " + when + " " + Date.now() + " failed=" + this.failedRequest + " " +
              path.extname(file) + " " + (text === null ? "none" : JSON.stringify(ids)) + "\\n")
          }
        }
        seen("at once")
        await new Promise((r) => setTimeout(r, 3000))
        seen("3 s on")
''')
a='        this.failedRequest = String(life.executionId ?? "")\n'
assert s.count(a)==1
s=s.replace(a,a+'''        process.stderr.write("crewlet: SEEN failed " + Date.now() + " " + JSON.stringify(life) + "\\n")\n''')
open(p,'w').write(s)
