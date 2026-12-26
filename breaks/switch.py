"""switch.py RUNFILE [name | package substring]...: runs a break list with ONE build a test package.

Every break goes into the tree at once, behind CREWLET_MUT (mutswitch.go beside this file, or
$MUTSWITCH); each test binary is built once, its tests run once with no break as a control, and
then each break's test with its break on. A break that can't be switched runs the old way, one
build each. Run it at the tree's root, in a container, never on the host.

Lines are those of the run*.py scripts: `MUTANT name: red|GREEN (weak)|BUILD|NO TESTS ...`.
"""
import importlib.util, json, os, re, subprocess, sys, time
T0=time.time(); END=T0+float(os.environ.get('MUT_SECONDS','1e9'))
GO=os.environ.get('MUTSWITCH',os.path.join(os.path.dirname(os.path.abspath(__file__)),'mutswitch.go'))
W='/tmp/sw'; os.makedirs(W,exist_ok=True)
spec=importlib.util.spec_from_file_location('runfile',sys.argv[1]); M=importlib.util.module_from_spec(spec); sys.argv=[sys.argv[0]]+sys.argv[1:]
_argv,sys.argv=sys.argv,[sys.argv[1],'--none']; spec.loader.exec_module(M); sys.argv=_argv
want=sys.argv[2:]
def chosen(b): return not want or b[0] in want or any('/' in w and w in b[4] for w in want)
none=[w for w in want if not any(b[0]==w or ('/' in w and w in b[4]) for b in M.BREAKS)]
if none: sys.exit(f'NO BREAK IS CHOSEN BY {none}: name a break, or a part of its package holding a slash (internal/sandbox)')
def say(s): print(f'[{time.time()-T0:5.0f}s] {s}',flush=True)
todo=[]; bad=0
for b in M.BREAKS:
    if not chosen(b): continue
    name,file,old,new,pkg,test=b[:6]
    s=open(file).read(); t=M.broken(s,old,new)
    if t is None or t==s: print(f'MUTANT {name} NOT APPLIED',flush=True); bad+=1; continue
    todo.append(dict(Name=name,File=file,Broken=t,pkg=pkg.split(),test=test))
was={b['File']:open(b['File']).read() for b in todo}
def restore():
    for f,s in was.items():
        open(f,'w').write(s)
        z=os.path.join(os.path.dirname(f),'zz_mut_switch.go')
        if os.path.exists(z): os.remove(z)
def kind(r,built=True):
    out=r.stdout+r.stderr
    k='red' if r.returncode else 'GREEN (weak)'
    if 'no tests to run' in out: k='NO TESTS'
    if '[build failed]' in out or 'setup failed' in out: k='BUILD'
    fails=sorted(set(re.findall(r'--- FAIL: (\S+)',out)))[:4]
    if k=='red' and not fails and 'panic:' not in out and 'fatal error' not in out: k='red, saying no test'
    return k,(' (hung)' if 'panic: test timed out' in out else ''),fails,out
def told(name,k,hung,fails,extra=''):
    global bad
    print(f'MUTANT {name}: {k}{hung} {" ".join(fails)} {extra}',flush=True); bad+=not k.startswith('red')
def switched(items):
    """Puts items into the tree; answers those in it, and those it can't take."""
    restore(); json.dump([{k:b[k] for k in ('Name','File','Broken')} for b in items],open(W+'/breaks.json','w'))
    r=subprocess.run(['go','run',GO,W+'/breaks.json'],capture_output=True,text=True)
    if r.returncode: print(r.stderr); restore(); sys.exit(2)
    left=json.loads(r.stdout)
    return [b for b in items if b['Name'] not in left],left
def culprit(where):
    """The break whose copy holds file:line of a build's complaint."""
    f,l=where; lines=open(f).read().split('\n')[:l]
    for x in reversed(lines):
        m=re.match(r'func .*?__mut_(\w+)\b',x)
        if m: return m[1]
        if x.startswith('func '): return None
alone={}
try:
    items,left=switched(todo); alone.update(left)
    pkgs=sorted({p for b in items for p in b['pkg']})
    bins={}
    for p in pkgs:
        binary=W+'/'+re.sub(r'\W+','_',p)+'.test'
        for attempt in range(6):
            r=subprocess.run(['go','test','-c','-vet=off','-o',binary,p],capture_output=True,text=True)
            if r.returncode==0: bins[p]=binary; break
            out=r.stdout+r.stderr
            names={culprit((f,int(l))) for f,l in re.findall(r'^([\w./-]+\.go):(\d+):',out,re.M) if os.path.exists(f)}-{None}
            gone=[b for b in items if re.sub(r'\W','_',b['Name']) in names]
            say(f'{p}: the build refused {[b["Name"] for b in gone]}'); print(out[:900],flush=True)
            if not gone: break
            for b in gone: alone[b['Name']]='its copy does not build'
            items,_=switched([b for b in items if b not in gone])
        say(f'{p}: built' if p in bins else f'{p}: NOT BUILT')
    for p,binary in bins.items():
        here=[b for b in items if p in b['pkg']]
        def test(tests,mut,limit):
            env=dict(os.environ); env.pop('CREWLET_MUT',None)
            if mut: env['CREWLET_MUT']=mut
            return subprocess.run([binary,'-test.count=1','-test.paniconexit0',f'-test.timeout={limit}s','-test.run','^('+tests+')$'],cwd=p,env=env,capture_output=True,text=True)
        # Each break's own pattern, one at a time: one that names a subtest does not join another with a bar.
        names=sorted({b['test'] for b in here})
        ctl=[(x,kind(test(x,None,600))) for x in names]
        unclean=[(x,c) for x,c in ctl if not c[0].startswith('GREEN')]
        say(f'{p}: with no break its {len(here)} tests are {"clean" if not unclean else "NOT CLEAN"}')
        # EVERY ONE THAT FAILS BY ITSELF, whose breaks' answers say nothing.
        for x,(k,hung,fails,out) in unclean:
            print(f'NOT CLEAN by itself: {k}{hung} '+' '.join(fails),flush=True)
            said=[l[:600] for l in out.splitlines() if re.search(r'_test\.go:\d+:|DATA RACE|^panic:',l)][:20]
            print('\n'.join(said) or out[-1500:],flush=True); bad+=1
        for b in here:
            if len(b['pkg'])>1 and b.get('red'): continue
            k,hung,fails,out=kind(test(b['test'],b['Name'],90)); b['red']=k.startswith('red')
            if len(b['pkg'])>1 and not b['red'] and p!=b['pkg'][-1]: continue
            told(b['Name'],k,hung,fails)
    done={b['Name'] for b in items if any(p in bins for p in b['pkg'])}
finally: restore()
for b in todo:
    if b['Name'] in done: continue
    if time.time()>END: print(f'MUTANT {b["Name"]} NOT RUN (out of time)',flush=True); bad+=1; continue
    open(b['File'],'w').write(b['Broken'])
    try: r=subprocess.run(['go','test','-count=1','-vet=off','-timeout','90s','-run','^('+b['test']+')$']+b['pkg'],capture_output=True,text=True)
    finally: open(b['File'],'w').write(was[b['File']])
    k,hung,fails,out=kind(r); told(b['Name'],k,hung,fails,f'(alone: {alone.get(b["Name"],"")[:90]}) '+(out[:500] if k=='BUILD' else ''))
say('restored'); print(f'MUTANTS done, {bad} not red',flush=True)
