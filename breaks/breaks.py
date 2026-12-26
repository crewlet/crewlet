import subprocess,sys
H='internal/sandbox/executor/qwen_helper.mjs'; W='internal/providers/llm/wiretest/wiretest.go'
X='./internal/sandbox/executor'; WT='./internal/providers/llm/wiretest'
T='^TestAQwenRunWaitsForItsMemorysExtraction$|^TestAQwenRunWaitsForTheExtractionOf|^TestAStoppedQwenRunInItsPasses|^TestAfterQwensOwn429'
B=[
('agent start alone',H,'this.extracting = this.extractBound > 0 &&','this.extracting = false &&'),
('any record',H,'return Date.parse(one?.updatedAt) >= this.learnt','return Number.isFinite(Date.parse(one?.updatedAt))'),
('another session',H,"?? (all?.sessionId === this.config.session ? all : undefined)","?? all"),
('equal not taken',H,'return Date.parse(one?.updatedAt) >= this.learnt','return Date.parse(one?.updatedAt) > this.learnt'),
('newer form alone',H," ?? (all?.sessionId === this.config.session ? all : undefined)",""),
('one answered failed',H,'now.ended < was.ended + 2','now.ended < was.ended + 1'),
('failure while begun',H,"      this.requestsOut.add(id)\n      this.counts = null\n","      this.requestsOut.add(id)\n"),
('failure while out',H,'!learns || this.requestsOut.size > 0 ||','!learns ||'),
('failure beside note',H,' || this.notes.length > 0 ? null : this.countRequests()',' ? null : this.countRequests()'),
('no count',H,'if (now === null || this.counts === null) return false','return false'),
('no idle after failure',H,'if (Date.now() - this.failedAt < this.config.passIdleMs) return','if (false) return'),
('no limit',H,'const extracting = this.extracting ? from + this.extractBound - now : 0','const extracting = this.extracting ? Infinity : 0'),
('box limit unread',H,'  if (minutes === undefined) return config.memoryExtractMs\n  return minutes === 0 ? config.passBoundMs : Math.min(minutes * 60_000, config.passBoundMs)','  return config.memoryExtractMs'),
('agent to its limit',H,'  async extracted() {\n    if (this.extractor() || this.recorded()) return true','  async extracted() {\n    if (this.recorded()) return true'),
('cut unsaid',H,'if (this.notesCut || this.extractCut) this.out','if (this.notesCut) this.out'),
('cut pass done',H,'(this.notesCut || this.extractCut))','this.notesCut)'),
('marker for one over',H,'!this.extractor() && !this.recorded()','!this.extractor()'),
('marker late',H,"      this.markFinishing(code, deadline - Date.now())\n      if (this.extracting) this.extracting = !(await this.extracted())","      if (this.extracting) this.extracting = !(await this.extracted())\n      if (!this.extracting) this.markFinishing(code, deadline - Date.now())"),
('waits where it wrote',H,'if (this.saving.delete(id) && update.status === "completed") this.saved = true','this.saving.delete(id)'),
('failed write counts',H,'this.saving.delete(id) && update.status === "completed"','this.saving.delete(id)'),
('write elsewhere counts',H,' && this.places.holds(file)',''),
('subagent write counts',H,'typeof id !== "string" || meta?.parentToolCallId','typeof id !== "string"'),
('any action remembers',H,'input.action === "remember"','true'),
('memory off waits',H,'memoryOff(env) ? 0 : extractBoundMs','extractBoundMs'),
('newest however ended',H,'const learns = ended?.result?.stopReason === "end_turn" && !this.saved','const learns = !this.saved'),
('newest though it wrote',H,'if (learns) this.learnt = this.asked','if (ended?.result?.stopReason === "end_turn") this.learnt = this.saved ? 0 : this.asked'),
('the brief alone',H,'if (learns) this.learnt = this.asked','if (learns && this.learnt === 0) this.learnt = this.asked'),
('local memory unread',H,'env.QWEN_CODE_MEMORY_LOCAL === "1"','false'),
('stop exit',H,"if (this.stopping) code = stoppedExit\n    if (briefed","if (this.stopping) code = stoppedExit\n    if (briefed"),
('record looked for once',H,'const until = Date.now() + this.config.limitRecordMs','const until = Date.now()'),
('record without a bound',H,' || Date.now() >= until\n','\n'),
('record past a stop',H,'=== "" || this.stopping || this.outputClosed || Date','=== "" || Date'),
('record of any request',H,'ev.execution_id === this.failedRequest && ',''),
('lock over the wait',W,'	s.asked = append(s.asked, Asked{Request: r, Reply: reply})\n	s.mu.Unlock()\n	if reply.Late == 0 {\n','	s.asked = append(s.asked, Asked{Request: r, Reply: reply})\n	if reply.Late == 0 {\n		s.mu.Unlock()\n'),
('gone unsaid',W,'s.asked[n].Gone = true','_ = n'),
]
B=[b for b in B if b[0]!='stop exit']
def run(p):
    pk,t=(WT,'^TestALateReply') if p==W else (X,T)
    r=subprocess.run(['go','test','-vet=off','-count=1','-timeout','170s','-run',t,pk],capture_output=True,text=True)
    return r.returncode,r.stdout+r.stderr
if __name__=='__main__':
    lo,hi=map(int,sys.argv[1:3])
    for p in {b[1] for b in B[lo:hi]}:
        c,o=run(p)
        if c: print('UNBROKEN TREE IS RED, nothing broken:','\n'.join(l[:400] for l in o.split('\n') if 'FAIL' in l or '_test.go' in l or 'panic' in l)[:5000]); sys.exit(1)
    print('unbroken: green',flush=True)
    for name,p,a,b in B[lo:hi]:
        s=open(p).read()
        if s.count(a)!=1: print('BAD',name,s.count(a),flush=True); continue
        open(p,'w').write(s.replace(a,b)); c,o=run(p); open(p,'w').write(s)
        f=[l.strip()[:130] for l in o.split('\n') if '--- FAIL' in l and ('/' in l or 'Limit' in l or 'Late' in l) or 'panic: test timed' in l or '.go:' in l and '_test' not in l and 'level=' not in l][:8]
        print('GREEN!!' if c==0 else 'red' if '--- FAIL' in o or 'timed out' in o else 'BUILD',name,f,flush=True)
