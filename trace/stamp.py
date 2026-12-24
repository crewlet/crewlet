"""Passes a stream on as it comes and keeps each piece with the time it came."""
import os, sys, time
out, began = open(sys.argv[1], "ab", 0), float(sys.argv[2])
while True:
    piece = os.read(0, 65536)
    if not piece:
        break
    os.write(1, piece)
    out.write(b"[%7.2f] " % (time.time() - began) + piece.rstrip(b"\n").replace(b"\n", b"\n          ") + b"\n")
