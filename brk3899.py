import subprocess,sys
R='internal/coord/kv/restoredclaims.go'; K='internal/coord/kv/positions.go'; E='internal/engine/restoreclaims.go'
eng=['./internal/engine/','TestARestoredCompanyCountsNo|TestARestoreBesideACluster']
kv=['./internal/coord/kv/','TestHoldingTheStore|TestARestoredRegisterSays']
B=[
('k1-fail-undecodable',R,'if json.Unmarshal(value, &mark) != nil {\n\t\t\t\treturn nil','if json.Unmarshal(value, &mark) != nil {\n\t\t\t\treturn errors.New("x")',kv),
('k2-mark-at-zero-stays',R,'mark.Floor > 0)','true)',kv),
('k3-unread-removed',K,'case !slices.Contains(unread, node):','default:',kv),
('k4-written-again-stays',K,'\t\t\tcase err == nil:\n\t\t\t\theld[node] = row.At','\t\t\tcase err == nil && slices.Contains(unread, node):\n\t\t\tcase err == nil:\n\t\t\t\theld[node] = row.At',kv),
('k5-unread-unnamed',K,'unread = append(unread, nodeOf(key))','_ = nodeOf(key)',kv),
('b1-manifest-names-none','internal/backup/backup.go','make(map[string]coord.NodePositions, len(rows)), unread','make(map[string]coord.NodePositions, len(rows)), nil',['./internal/backup/','WhereEveryNode']),
('c1-command-silent','cmd/crewlet/backup.go','if len(manifest.Unread) > 0','if len(manifest.Unread) > 99',['./cmd/crewlet/','TestBackupSends']),
('e1-marks-stay',R,'held := reach(at)\n\t\t\tif held','held := at\n\t\t\tif held',eng),
('e2-points-stay',R,'held := reach(at)\n\t\t\t\t\tmoved','held := at\n\t\t\t\t\tmoved',eng),
('e3-cursors-stay',R,'held := chat(at); held','held := at; held',eng),
('e4-by-number-alone',E,'if r.ours {','if false {',eng),
('e5-ours-alone',E,'\ttiming := jsprovision','\tif len(m.Streams) == 0 {\n\t\treturn 0, nil\n\t}\n\ttiming := jsprovision',eng),
('e6-every-generation-back',E,'if r.ours {','if true {',eng),
('e7-opener-unread',E,'end.Generation = max(end.Generation, uint32(n))','_ = n',eng),
('g1-listing-not-held','internal/engine/floorread_internal_test.go','([]coord.NodePositions, []string, error) {\n\tif err := f.hold(ctx); err != nil {\n\t\treturn nil, nil, err\n\t}\n','([]coord.NodePositions, []string, error) {\n',['./internal/engine/','TestListingsHeldHolds']),
]
want=sys.argv[1:]
for name,p,a,b,(pkg,run) in B:
    if want and not any(name.startswith(w) for w in want): continue
    s=open(p).read()
    if s.count(a)!=1: print('@@',name,'NOT APPLIED',s.count(a),flush=True); continue
    if '--check' in want: continue
    open(p,'w').write(s.replace(a,b))
    r=subprocess.run(['go','test','-count=1','-vet=off','-run',run,pkg],capture_output=True,text=True)
    out=r.stdout+r.stderr
    built='build failed' in out
    print('@@',name,'BUILD FAILED' if built else 'red' if r.returncode else 'GREEN, UNNOTICED',flush=True)
    for l in [l for l in out.split('\n') if l.startswith('--- FAIL') or '_test.go:' in l or '.go:' in l and built][:3]: print('   ',l[:260],flush=True)
    open(p,'w').write(s)
