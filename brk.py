import sys, importlib.util
rig, name = sys.argv[1:3]; sys.argv = ['x', '--none']
sp = importlib.util.spec_from_file_location('m', rig + '/runrb.py'); m = importlib.util.module_from_spec(sp); sp.loader.exec_module(m)
b = [b for b in m.BREAKS if b[0] == name]
assert len(b) == 1, name
_, f, old, new = b[0][:4]
s = open(f).read(); assert s.count(old) == 1, (s.count(old), old)
open(f, 'w').write(s.replace(old, new))
