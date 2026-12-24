import re, sys
passed, kinds, seed, said = 0, [], None, []
lines = sys.stdin.read().split("\n")
for line in lines:
    if re.match(r"    --- PASS: TestAFleet", line): passed += 1
    if m := re.search(r"seed (\d+): the nodes disagree", line): seed, said = m[1], []
    elif seed is not None: said.append(line)
    if seed is not None and re.match(r"\s+--- (FAIL|PASS)|^=== |^FAIL", line):
        text = "\n".join(said)
        for bad in sorted({x.strip() for x in said if re.search(r"(!!|##) ", x)}):
            tail = text[text.rfind("ONLY "):]
            gone = "eviction wrong_stream" if "refused wrong_stream" in tail else "no wrong_stream"
            past = "past the end" if "past the log's end" in tail else "another record at its checkpoint" if "not the one it consumed" in tail else "elsewhere"
            log = "restored" if "RESTORED" in text else "never restored"
            built = "built again" if "BUILT AGAIN" in text else "never built again"
            short = re.sub(r"\d+", "N", bad)[:110]
            print("KIND", seed, "|", gone, "|", past, "|", log, "|", built, "|", short)
        seed = None
print("PASSED", passed, "from", sys.argv[1])
if re.search("^panic", "\n".join(lines), re.M): print("PANIC", sys.argv[1])
