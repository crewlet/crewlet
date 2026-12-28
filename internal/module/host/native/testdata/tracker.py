# A module's program in Python, as `python3 tracker.py` runs it: one question in, calls
# to the engine side by side, one answer out.
import json
import sys


def say(line):
    print(json.dumps(line), flush=True)


class Call:
    """A call to the engine, awaited like any other."""

    calls = 0
    waiting = {}

    def __init__(self, **what):
        Call.calls += 1
        self.id, self.result = Call.calls, None
        Call.waiting[self.id] = self
        say({"call": self.id, **what})

    def __await__(self):
        while self.result is None:
            yield
        return self.result


def together(*tasks):
    """Runs tasks side by side, and reads a result where none of them can go on."""
    results, live = [None] * len(tasks), dict(enumerate(tasks))
    while True:
        for i, task in list(live.items()):
            try:
                task.send(None)
            except StopIteration as end:
                results[i] = end.value
                del live[i]
        if not live:
            return results
        got = json.loads(sys.stdin.readline())
        Call.waiting.pop(got["result"]).result = got


async def page(n):
    got = await Call(send={"method": "GET", "url": f"https://api.example.com/v1/accounts?page={n}", "as": "company"})
    if got.get("status") != 200:
        raise RuntimeError(f"page {n}: {got.get('refused') or got.get('failed') or got.get('status')}")
    return [account["name"] for account in json.loads(got["body"])]


async def state(**what):
    return (await Call(**what)).get("value")


def answer(question):
    [before] = together(state(read="accounts"))
    names = [name for some in together(*(page(n) for n in range(question["pages"]))) for name in some]
    together(state(write={"key": "accounts", "value": len(names)}))
    say({"log": f"read {len(names)} accounts", "level": "debug"})
    return {"before": before, "names": names}


try:
    say({"answer": answer(json.loads(sys.stdin.readline())["question"])})
except RuntimeError as why:
    say({"failed": str(why)})
