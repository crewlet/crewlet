import sys, importlib.util
rig, name = sys.argv[1:3]; sys.argv = ['x', '--none']
sp = importlib.util.spec_from_file_location('m', rig + '/runrb.py'); m = importlib.util.module_from_spec(sp); sp.loader.exec_module(m)
b = [b for b in m.BREAKS if b[0] == name][0]
print(b[4] + '\t' + b[5])
