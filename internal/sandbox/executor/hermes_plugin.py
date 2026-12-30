"""Crewlet's runner plugin for Hermes Agent 0.23.3 (internal/sandbox/executor's hermesconfig.go).

Loaded in the run's gateway, it does these things for the run its settings file names
(CREWLET_HERMES_PLUGIN: paths and digests, no secret):

- records every response the model gives, one JSON line in the settings' record: its usage, model,
  stop and window, and every auxiliary call's (a compression's summary, a title, a side question), which
  Hermes reports apart from its loop's and the runner reads back as the run's spend;
- records how each command ended whose answer is longer than the run's stream shows, where neither its exit code
  nor what it last printed is;
- marks in that record each request Hermes lost and sends again, its subagents' too, which no hook fires for;
- says in the settings' waits file that Hermes waits for an address on the way to a model, and that it goes on, which
  the run's script shows (_Waits);
- keeps in the settings' open file a mark while a request, a subagent's too, has no answer, so a run ended then,
  killed outright included, says so;
- reports each load of one of the run's skills to the skill route, judged by the digest of the file
  as the runner installed it, so a file the model rewrote never counts;
- takes the run's notes: while a turn runs it polls the notes route and steers each note into that
  turn through Hermes's own gateway client (session.steer), on the endpoint Hermes's discovery names,
  so it never starts a gateway. The engine confirms a note from the session's own record;
- where the run asks the engine as its agent rests, says in its state file what the agent left running, for the
  note helper's hermes-hold (_Held), records each turn Hermes opened of its own, which no client streams, and keeps
  Hermes's word of a command's end from the agent, which the engine tells;
- hands a checkout cloned below the run's start directory during a turn its instructions and skills,
  in the result of the main loop's next tool call (transform_tool_result): the note helper names the
  checkouts it may claim, Hermes's own code renders each (the carry script's checkout_gate), and the
  helper claims and copies them, answering within what the result has room for before Hermes would
  spill it to a file. Hermes keeps the first plugin answer that rewrites a result, so where another plugin
  rewrites the same one (security guidance on a risky write), that clone's instructions are not handed during
  the run; the plugin never orders itself ahead of another, which would drop that plugin's words.

What it reads of Hermes's own code is listed in the carry script. CHECKOUT_INTERNALS is what its checkout_gate
reads, by the part of a hand each is for, checked at every launch: a part a release moved is left out, said, and the
others are handed; the hand is marked off (nested-off) where nothing or no later clone can be.
PLUGIN_INTERNALS is the rest, its hooks and gateway calls too, each with what the run loses, which the launch says.

A HOOK CAN GO UNHEARD: where Hermes loads its plugins again it empties its hooks first, and one it fires before this
plugin is back reaches nobody. What that costs the run, and what makes up for it:
- pre_llm_call: nothing. The next hook of the run's session starts the turn, and a later one of a held run's script is
  started by its first request heard. Of a later one Hermes opened itself nothing is heard, since its requests look as a
  background review's do: it is not on the run's record, and the run may end under it.
- post_llm_call, on_session_end: nothing. A held run's script says that its client has left, and of a turn Hermes opened
  itself the gateway is asked (_Held); a run that is not held says that its last request had no answer where that went
  unheard too. Hermes refuses a note steered past a turn's end, and the note waits for the run's review.
- pre_api_request: a run ended during that request does not say it had no answer.
- post_api_request: nothing of the spend, which the run's script books from Hermes's own session_model_usage, nor of the
  steps a held run has left (_Held.asked), unless the turn's last request goes unheard whole. Its request is marked open
  until the session's next one or the turn's end, as after an api_request_error.
- post_auxiliary_call: nothing, by the same table.
- post_tool_call: how that command ended where the stream cut its answer, or that load of a skill, is not recorded.
- transform_tool_result: a checkout waits for the main loop's next result, and where none comes the run says it was not
  handed.

The routes carry the job's token, so each is read from its file at each use and never logged.
"""

import asyncio
import contextlib
import fcntl
import functools
import hashlib
import importlib.util
import json
import logging
import os
import re
import sqlite3
import subprocess
import sys
import threading
import time
import types
import urllib.error
import urllib.parse
import urllib.request

logger = logging.getLogger("crewlet")

# How long the steps before a note's steer may take (finding the gateway, connecting, session.resume), which a
# retry repeats harmlessly. Measured on 0.23.3 (two cores): 0.3 s idle, 1.0 s with both cores busy, 2.3 s with
# three busy loops a core (session.resume 1.9 s of it). Half the notes route's 10 s hold: a gateway that accepts
# and never answers costs a note at most this and the steer's bound below.
_REACH_SECONDS = 5.0
# How long session.steer itself may take, which no retry may repeat. Measured on 0.23.3: 0.003 to 0.028 s idle,
# 0.005 to 0.055 s with both cores busy, 0.006 to 0.015 s with three busy loops a core. Past it the steer's
# outcome is unknown and the session's record decides (a note that landed late is held; one that did not is
# served again), so waiting longer buys nothing but a later note's delay; 10 s is some 180 times the worst.
_STEER_SECONDS = 10.0
# How much of a tool's answer the run's stream shows, in characters (hermes_cli/stream_json.py's _TOOL_OUTPUT_CAP on
# 0.23.3), and how much of each end of what a failed command printed the record keeps: as the runner holds of
# another harness's (printed.go's endHeld).
_STREAM_SHOWS = 5000
_END_KEPT = 1024

# The smallest result Hermes 0.23.3 keeps whole on any model (its budget's _MIN_RESULT_SIZE_CHARS, _room):
# a nested hand's room where Hermes's own budget cannot be read, so its answer never makes a result spill.
_FLOOR_RESULT_CHARS = 8_000

# The record's line for a request Hermes lost and sends again (requestlost.go's lostRequestMark), and the warnings
# that say so, the main loop's or a subagent's, on either logger or one below it: a reply dropped part-way, WHATEVER
# HERMES CALLS THE DROP ("drop", "drop mid tool-call"; "exhausted" comes on the last attempt alone), and a failed
# call whose error is its connection's, each with an attempt left (measured on 0.23.3). A status error's is of
# another type: a 429 or a 500 bills nothing. One whose connection was never made was not sent; a refused port reads
# as any other APIConnectionError, so it is marked.
_REQUEST_LOST = '{"type":"crewlet.request_lost"}'
# The record's lines for a run whose losses the plugin hears, and for one where that ceased (requestlost.go's
# lostHeardMark and lostUnreadMark): with neither, or the second, the run's spend is marked as not read for them.
_LOSSES_HEARD = '{"type":"crewlet.request_lost_heard"}'
_LOSSES_UNHEARD = '{"type":"crewlet.request_lost_unread"}'
# The open file's one line while a request has no answer (requestended.go's unansweredMark).
_REQUEST_UNANSWERED = '{"type":"crewlet.request_unanswered"}'
# And its one line until the run's first turn or request (requestended.go's noneSentMark).
_NONE_SENT = '{"type":"crewlet.no_request_sent"}'
_LOST_LOGGERS = ("agent.stream_diag", "agent.conversation_loop")
_LOST_WARNING = re.compile(
    r"^Stream .{1,80}? on attempt (\d+)/(?!\1\b)\d+|^API call failed \(attempt (\d+)/(?!\2\))\d+\) error_type="
    r"(?!Connect(?:Timeout|Error)\b|PoolTimeout\b)\w*(?:Connection|Timeout|Protocol|Read|Network)\w*"
)

# How Hermes warns, on the second of _LOST_LOGGERS, that a turn waits for an address that takes no connection, and that
# it is over, each before its arguments are put in: the turn's prefix, the host, the port, then the seconds left to wait
# or waited (agent/turn_recovery_autorecover.py, the same in 1.0.8, 1.1.0 and 1.1.1).
_WAITS = "%sNetwork unreachable (%s:%s) \u2014 waiting for connectivity, budget "
_BACK = "%sNetwork back (%s:%s) after "

_lock = threading.Lock()
_turn = {"running": False, "session": None, "window": None, "calls": 0}
_wake = threading.Event()


class _LostRequests(logging.Handler):
    """Writes _REQUEST_LOST in record for each warning that says a request was lost, and none of its words. ONE LOST
    WHILE HERMES LOADS ITS PLUGINS AGAIN IS MARKED TOO: a reload empties Hermes's hooks, not Python's loggers, which
    this hangs on once a process (register)."""

    def __init__(self, record):
        super().__init__(logging.WARNING)
        self.record = record
        self.said = None

    def emit(self, entry):
        try:
            if not _LOST_WARNING.match(entry.getMessage()):
                return
            with _lock, open(self.record, "a", encoding="utf-8") as f:
                f.write(_REQUEST_LOST + "\n")
        except Exception as err:  # a warning of Hermes's never fails its request, nor is printed
            sys.stderr.write("crewlet: a model request Hermes lost could not be marked: %s\n" % type(err).__name__)

    def hears(self):
        """Whether a request Hermes loses now would be marked, ASKED OF THE HERMES THAT RUNS, NEVER OF ITS RELEASE: the
        two functions that warn of one still hold the words _LOST_WARNING reads, and the logger each writes to lets a
        warning through to this handler. What cannot be looked up is not heard."""
        try:
            from agent.stream_diag import log_stream_retry
            from agent.turn_recovery import log_api_error_attempt
            return (self._reaches(log_stream_retry, "Stream %s on attempt %s/%s") and
                    self._reaches(log_api_error_attempt, "API call failed (%s) error_type=%s", "attempt "))
        except Exception:
            return False

    def _reaches(self, warns, *words):
        held = [text for text in warns.__code__.co_consts if isinstance(text, str)]
        if not all(any(text.startswith(word) for text in held) for word in words):
            return False
        log = warns.__globals__["logger"]
        if log.filters or not log.isEnabledFor(logging.WARNING):
            return False
        while log and self not in log.handlers:
            log = log.parent if log.propagate else None
        return log is not None

    def say(self, **_):
        """Writes in record, before the run's first request, whether its losses are heard, and once that ceases: a no is
        for good, since one may have gone unheard."""
        heard = self.hears()
        with _lock:
            if self.said is False or self.said == heard:
                return
            self.said = heard
            with open(self.record, "a", encoding="utf-8") as f:
                f.write((_LOSSES_HEARD if heard else _LOSSES_UNHEARD) + "\n")


class _Waits(logging.Handler):
    """Writes in path that Hermes begins to wait for an address, and that the wait is over (hermeswait.go), ONCE FOR AN
    ADDRESS however many turns wait for it, and anew once any request was answered since: a turn that a note redirected
    as it waited says no end, and the answer after it names the model's address where a proxy's was waited for. BY
    HERMES'S OWN WARNING: api_request_error comes for a request sent again at once too, and on a release that never
    waits, and names the model's address there as well."""

    def __init__(self, path):
        super().__init__(logging.WARNING)
        self.path, self.since = path, {}  # when the wait for each address began
        self.stale = set()  # those of them said before the last answer

    def emit(self, entry):
        try:
            said, args = entry.msg, entry.args
            if not isinstance(said, str) or not isinstance(args, tuple):
                return
            if said.startswith(_WAITS):
                at, now = _address(args[1], args[2]), time.time()
                with _lock:
                    if at not in self.since or at in self.stale:
                        self._say("wait", at=at, since=int(now), minutes=max(1, round(float(args[3]) / 60)))
                        self.since[at] = now
                        self.stale.discard(at)
            elif said.startswith(_BACK):
                self._over(_address(args[1], args[2]))
        except Exception as err:  # a warning of Hermes's never fails its request, nor is printed
            sys.stderr.write("crewlet: that Hermes waits for a model's address could not be shown: %s\n" % type(err).__name__)

    def answered(self, **kw):
        """A request that was answered, which ends the wait for its own address."""
        if not self.since:
            return
        with _lock:
            self.stale.update(self.since)
        url = urllib.parse.urlsplit(str(kw.get("base_url") or ""))
        self._over(_address(url.hostname, url.port or (80 if url.scheme == "http" else 443)))

    def _over(self, at):
        with _lock:
            if at in self.since:
                self._say("back", at=at, seconds=max(0, round(time.time() - self.since[at])))
                del self.since[at]

    def _say(self, kind, **line):
        with open(self.path, "a", encoding="utf-8") as f:
            f.write(json.dumps({"type": "crewlet.model_" + kind, "line": line}, separators=(",", ":")) + "\n")


def _address(host, port):
    return ("[%s]:%s" if ":" in str(host) else "%s:%s") % (host, port)


class _OpenRequests:
    """Holds path to _REQUEST_UNANSWERED while any request has been sent and neither answered nor refused, and empty
    otherwise. Hermes fires pre_api_request before each attempt, the main loop's or a subagent's, then one
    post_api_request once it is answered or one api_request_error for each failure (measured on 0.23.3); an attempt
    its client sends again itself keeps its id open. A session sends one at a time, so its next one or its turn's end
    says the last is over, where the hook that would have went unheard (_hook_up's missed).

    IT HOLDS _NONE_SENT FROM THE PLUGIN'S LOAD UNTIL THE FIRST OF THESE HOOKS: Hermes ends a run it refused to begin
    and one whose provider refused it on the same words (0.23.3 and 1.1.1). A run this plugin never loaded in says
    neither. Never over what another process of the run's wrote."""

    def __init__(self, path):
        self.path, self.open = path, {}  # each session's open request
        self.none_sent = True
        try:
            with open(path, "x", encoding="utf-8") as f:
                f.write(_NONE_SENT + "\n")
        except OSError:  # there already, or not to be written: the run then says nothing of it
            pass

    def sent(self, **kw):
        self._put(kw.get("session_id"), kw.get("api_request_id"))

    def over(self, **kw):
        self._put(kw.get("session_id"), None, kw.get("api_request_id"))

    def _put(self, session, request, ended=None):
        try:
            with _lock:
                was = bool(self.open)
                # By its id too: a compaction can move the session on before its answer is said.
                self.open = {s: r for s, r in self.open.items() if s != session and (ended is None or r != ended)}
                if request is not None:
                    self.open[session] = request
                if self.none_sent or was != bool(self.open):
                    with open(self.path, "w", encoding="utf-8") as f:
                        f.write(_REQUEST_UNANSWERED + "\n" if self.open else "")
                    self.none_sent = False  # once the file says so: a write that failed is made up by the next hook
        except Exception as err:  # a file of the engine's never fails a request
            sys.stderr.write("crewlet: an open model request could not be marked: %s\n" % type(err).__name__)


class _NoRedirect(urllib.request.HTTPRedirectHandler):
    """A route never redirects, and one followed would carry the token's path elsewhere."""

    def redirect_request(self, *args, **kwargs):
        return None


_opener = urllib.request.build_opener(_NoRedirect)


def _settings():
    path = os.environ.get("CREWLET_HERMES_PLUGIN")
    if not path:
        return None
    try:
        with open(path, encoding="utf-8") as f:
            return json.load(f)
    except (OSError, ValueError):
        logger.warning("crewlet: the run's plugin settings could not be read; the plugin does nothing")
        return None


def _route(path):
    try:
        with open(path, encoding="utf-8") as f:
            return f.read().strip().rstrip("/")
    except OSError:
        return ""


def _status(err):
    return err.code if isinstance(err, urllib.error.HTTPError) else None


def _delegated(calls):
    """The ids of the calls that delegate to sub-agents, so the engine knows the response after them."""
    ids = []
    for call in calls:
        made = call if isinstance(call, dict) else vars(call)
        function = made.get("function") or {}
        name = function.get("name") if isinstance(function, dict) else getattr(function, "name", None)
        if (name or made.get("name")) == "delegate_task" and made.get("id"):
            ids.append(made["id"])
    return ids


def _stored(session):
    """The session's row in Hermes's store: its parent, its source, its model config and why it ended; None where it
    has none. The store is read, never written; one that cannot be is none."""
    home = os.environ.get("HERMES_HOME")
    if not home:
        return None
    try:
        db = sqlite3.connect("file:%s?mode=ro" % os.path.join(home, "state.db"), uri=True)
        try:
            row = db.execute("select parent_session_id, source, model_config, end_reason from sessions where id = ?",
                             (session,)).fetchone()
        finally:
            db.close()
        config = json.loads(row[2]) if row and row[2] else {}
    except (sqlite3.Error, ValueError):
        return None
    return row and (row[0], row[1], config if isinstance(config, dict) else {}, row[3])


def _continues(session, pinned):
    """Whether session is pinned's compaction continuation in the store, as 0.23.3's lineage.is_compression_child
    reads it (the carry script's continues): pinned ended "compression", session names it and is no tool's, and no
    branch, delegation or reset marker names it."""
    child, before = _stored(session), _stored(pinned)
    if not child or not before:
        return False
    parent, source, config, _ = child
    markers = {config.get(k) for k in ("_branched_from", "_delegate_from", "_reset_from")}
    return parent == pinned and before[3] == "compression" and source != "tool" and pinned not in markers


def _leads(session):
    """Whether session is one the gateway turns for, not a subagent's: in the store it has no parent, or it continues
    one a compaction ended."""
    row = _stored(session)
    return bool(row) and row[1] != "tool" and (not row[0] or _continues(session, row[0]))


# Where a process keeps the hooks this plugin first registered in it: a module of its own, since Hermes drops the
# plugin's from sys.modules as it reloads it.
_KEPT = "crewlet_runner_hooks"


class _Hooks:
    """The hooks of one registration, in order, each a (name, callback)."""

    def __init__(self):
        self.all = []

    def register_hook(self, name, callback):
        self.all.append((name, callback))


# How often what runs is read while a run may hold: one list of a few entries, and a shell's end is told as late.
_HELD_LOOK_SECONDS = 0.5
# How long a turn Hermes had queued as the agent came to rest is waited for: it opens at once (measured), so two looks.
_OPENS_SECONDS = 1.0
# What follows a shell's id in a message that does not tell of its end: Hermes's own words for a heartbeat, a match and
# watch patterns it disabled, and the engine's for one that still runs (holdMessage).
_TELLS_OF_AN_END = r"(?! heartbeat #| matched watch pattern | — | \(shell\))"
# Hermes's tool for a background command, whose answer says how the one it names stands.
_READS_A_COMMAND = "process_manage"
# That tool's statuses for a command that is over; the second answers a kill, or a write to its input.
_SAYS_IT_ENDED = ("exited", "already_exited")
# How long nothing was heard of a turn of Hermes's own before the gateway is asked whether it is over: an unsaid end
# follows the last thing heard at once. Each ask after that waits twice as long, for a turn at work may be silent for
# as long as a command runs and each ask carries the history; the longest wait is as late as an end can be told.
_REST_ASK_SECONDS, _REST_ASK_MOST_SECONDS = 5.0, 60.0
# How much of a prompt's start names the turn it opened (_Held): Hermes may add to its end.
_PROMPT_TOLD = 200
# What the run's script names in the place of an open prompt once the client that gave it has left (hermeshold.go's
# hermesClientLeft).
_CLIENT_LEFT = "left"


@functools.cache
def _registry():
    """Hermes's registry of background commands, which moved between releases, or None where neither place has it."""
    try:
        from terminal_backends.process_registry import process_registry
    except ImportError:
        try:
            from tools.process_registry import process_registry
        except ImportError:
            return None
    return process_registry


def _wait_for_no_command():
    """Has Hermes end a turn whose commands still run as soon as it is answered. 1.1.1 keeps the last turn of a one-shot
    client open for a command it is to tell the agent of, ten minutes by default, and then tells the agent that the
    result will not reach it (measured; 0.23.3 does neither), which is untrue of a held run: the engine waits in its
    place, and asks first. SET IN THE GATEWAY'S OWN PROCESS: Hermes reads terminal.oneshot_completion_wait_seconds from
    the home's config.yaml as written, never from the run's overlay (read in 1.1.1), and that file is the person's.
    Returns what the run goes without on a release that asks its wait of something else, which then waits as it does, or
    nothing."""
    registry = _registry()
    if registry is None:
        return ""  # said by what reads it (_Held._say)
    if not hasattr(registry, "_oneshot_completion_wait_seconds"):
        return "this Hermes Agent may wait for its background commands itself before the run asks what becomes of them"
    type(registry)._oneshot_completion_wait_seconds = staticmethod(lambda: 0.0)
    return ""


def _rests():
    """Whether the gateway says the run's session has no turn; not where it cannot be asked."""
    with _lock:
        session = _turn["session"]
    try:
        return bool(session) and asyncio.run(_rests_async(session))
    except Exception as err:
        logger.warning("crewlet: whether Hermes's own turn is over could not be asked (%s)", type(err).__name__)
        return False


class _Held:
    """What the run's agent left running, said in settings["state"] whenever it changes (the note helper's hermesState),
    under a lock on the file beside it that says the gateway, whose process this is, lives. A RECORD LOCK (lockf),
    which belongs to the process: flock's would go on with a shell that inherited the descriptor. Any close of the file
    in this process would let it go, so it is opened here once and kept.

    AS THE AGENT RESTS, THE ENGINE ALONE TELLS IT OF A COMMAND'S END: Hermes would open a turn for it that no client
    streams, so the end of each command that runs is marked as read, a private field of the registry's (the same in
    0.23.3 to 1.1.1). So is that of each that ended before the rest with the agent still to be told, as it asked
    (notify_on_complete): Hermes looks every five seconds, and the run could be over first. Those are "ended" in the
    state until a turn opens with a message that names them, the engine's note or one Hermes had queued. ONE THAT ENDS
    IN THE REST IS JUDGED AS THE NEXT TURN OPENS (_unmark): the message tells of its end, or it is "ended" too, for the
    next rest to tell of, unless the agent reads it in that turn (_read). What still runs then loses its mark: in a
    turn Hermes tells of an end as it always does.
    Where a release has no such field, the agent may be told twice, and the state says so. ONE THE AGENT POLLED ONCE
    IT HAD ENDED IS TOLD OF BY NOBODY (_poll_observed, of the registry's too): another turn would only put its answer
    in place of the one with the result. A release that keeps no polls tells of it.

    WHAT ELSE THE AGENT ASKED HERMES FOR IS LEFT TO IT: a matched line waits for the next turn, and a heartbeat, or a
    command whose end Hermes saw during the turn, has 0.23.3 open a turn of its own (measured). No client streams it, so
    it is written in settings["own"] as the client would have streamed it, for the run's script to add to the stream,
    between a line that says what opened it and one with its answer.

    A TURN IS THE RUN'S WHERE THE SCRIPT HAS A PROMPT OPEN (settings["prompt"], which names the prompt's file and which
    the turn takes) and its message holds that prompt; every other is Hermes's own. Never by its words alone: a
    message of Hermes's own carries a command's output, which can hold any. IT IS OVER ONCE ITS CLIENT HAS LEFT, which
    the script says in the same file: Hermes's own word of it can go unheard, and the run would be held for good for an
    agent at work."""

    def __init__(self, settings):
        self.path, self.own_path, self.prompt = settings["state"], settings["own"], settings["prompt"]
        self.lock, self.guard = None, threading.Lock()
        self.running, self.held, self.own = False, False, False
        self.steps, self.waiting = {}, {}  # by a turn's id: how many requests it made, and the id of one it has out
        self.over = lambda **_: None  # says that a request is over (_OpenRequests)
        self.said, self.untold, self.waits = None, "", ""  # the last two, what the run's log says it goes without
        self.unheard, self.marked, self.rested = [], set(), 0.0
        self.opened, self.started_in = 0, {}  # when the turn under way opened, and the turn each command was started in
        self.turn = None  # Hermes's id of the turn under way
        self.heard, self.asks = 0.0, 0  # when a turn of Hermes's own was last heard of, and the asks since

    def started(self, message, turn):
        with self.guard:
            if self.lock is None:
                lock = open(self.path + ".lock", "a", encoding="utf-8")
                fcntl.lockf(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
                self.lock = lock
                threading.Thread(target=self._look, name="crewlet-held", daemon=True).start()
            given = self._given(message)
            if self.running and (given or self.own or turn != self.turn):
                self._end("")  # nobody was told that it is over (_unsaid, _left), and the next turn is here
            if self.running:
                return
            self.running, self.held, self.own, self.turn = True, False, not given, turn
            self.opened = int(time.time() * 1000)
            self._hears()
            named = message if isinstance(message, str) else json.dumps(message, default=str)
            self._unmark()
            self.unheard = [s for s in self.unheard if not re.search(re.escape(s) + _TELLS_OF_AN_END, named)]
            if self.own:
                self._tell("crewlet.own_turn", text=named[:_STREAM_SHOWS])
            self.waits = _wait_for_no_command()
            self._say()

    def awaits(self, message):
        """Whether the script still has open the prompt a model request answers: the start of its turn went unheard."""
        return isinstance(message, str) and self._opens(message)

    def _opens(self, message):
        """Whether message is the prompt the script has open."""
        opened = _route(self.prompt)
        text = _route(opened) if opened and opened != _CLIENT_LEFT else ""
        return bool(text) and (not isinstance(message, str) or text[:_PROMPT_TOLD] in message)

    def _given(self, message):
        """Whether the turn message opens is the prompt the script has open, which it then takes. guard held."""
        if not self._opens(message):
            return False
        os.unlink(self.prompt)
        return True

    def _left(self):
        """Ends the script's turn whose client has left, where nothing told of its end. guard held."""
        if self.running and not self.own and _route(self.prompt) == _CLIENT_LEFT:
            self._end("")

    def called(self, kw):
        with self.guard:
            name, call, args = kw.get("tool_name"), kw.get("tool_call_id"), kw.get("args")
            if name == _READS_A_COMMAND and isinstance(args, dict):
                self._read(args.get("session_id"), kw.get("result"))
            if not self.own or not self.running:
                return
            self._hears()
            output = str(kw.get("result") or "")
            self._tell("tool_use", name=name, tool_call_id=call, input=args if isinstance(args, dict) else {})
            self._tell("tool_result", name=name, tool_call_id=call, is_error=kw.get("status") == "error",
                       output=output if len(output) <= _STREAM_SHOWS else output[:_STREAM_SHOWS] + "...")

    def _read(self, shell, result):
        """The agent read how shell stands: one that is over is told of. BY THE TOOL'S ANSWER, not by Hermes's own mark
        of a read, which the plugin set itself as the agent rested. That mark stays, or Hermes would tell of the end
        too. guard held."""
        if not isinstance(result, str):
            return
        try:
            said, _ = json.JSONDecoder().raw_decode(result)
        except ValueError:
            return
        if isinstance(said, dict) and said.get("status") in _SAYS_IT_ENDED:
            self.unheard = [s for s in self.unheard if s != shell]

    def ended(self, answer):
        with self.guard:
            self._end(answer)

    def _end(self, answer):
        """The turn is over; one of Hermes's own with its answer, empty where it had none. guard held."""
        if self.lock is None:
            return
        if self.own and self.running:
            answer = answer if isinstance(answer, str) else ""
            if answer.strip():
                self._tell("text", text=answer)
            self._tell("crewlet.own_answer", text=answer)
        if self.running:
            with _lock:
                _turn["running"] = False  # which stops the notes' poll: Hermes takes none at rest
            self.running, self.rested = False, time.monotonic()
            for turn, request in self.waiting.items():
                self.steps[turn] += 1
                if turn == self.turn:  # never another's, which may still be out
                    self.over(api_request_id=request)
            self.waiting = {}
            self.held = bool(self._say())

    def asked(self, kw, made, waits):
        """A request that was sent (it waits), answered (one more made) or refused. COUNTED BY HERMES'S NUMBER OF IT IN
        ITS TURN, never by the answers heard: those before it are over, and as the agent rests so is the last (_end)."""
        with self.guard:
            turn, nth = kw.get("turn_id"), kw.get("api_call_count")
            before = self.steps.get(turn, 0)
            self.steps[turn] = max(before, (nth - 1 if isinstance(nth, int) else before) + made)
            self.waiting.pop(turn, None)
            if waits:
                self.waiting[turn] = kw.get("api_request_id")
            self._hears()

    def _hears(self):
        self.heard, self.asks = time.monotonic(), 0

    def _unsaid(self):
        """Ends a turn of Hermes's own that is over and was not said to be. HERMES ANNOUNCES ONLY AN END ITS LOOP
        COMES TO: none where a request failed for good, or its answers were cut at the length limit until it gave up
        (measured on 0.23.3), nor by its other early ways out (read). A client's exit tells the script of the run's
        own turns; of these nothing does, so the gateway is asked once nothing was heard for a while. IT ENDS ONLY WHERE
        BOTH ITS ANSWERS SAY SO: no turn runs, and none is listed as started (_rests_async)."""
        with self.guard:
            heard, asks = self.heard, self.asks
            wait = min(_REST_ASK_SECONDS * 2 ** min(asks, 10), _REST_ASK_MOST_SECONDS)
            if not self.own or not self.running or time.monotonic() - heard < wait:
                return
        rests = _rests()
        with self.guard:
            if self.heard != heard or not self.running:
                return  # something was heard of it, or of the next, while the gateway was asked
            self.asks += 1
            if rests:
                self._end("")

    def _tell(self, kind, **line):
        """One line of a turn of Hermes's own. guard held."""
        with open(self.own_path, "a", encoding="utf-8") as f:
            f.write(json.dumps({"type": kind, **line}, default=str, separators=(",", ":")) + "\n")

    def _look(self):
        while True:
            time.sleep(_HELD_LOOK_SECONDS)
            try:
                self._unsaid()
                with self.guard:
                    self._left()
                    self._say()
            except Exception as err:  # the last state stands; the next look tries again
                logger.warning("crewlet: what the run left running could not be read (%s)", type(err).__name__)

    def _say(self):
        """Marks what runs where the agent rests, writes the state where it changed, and is what runs. guard held."""
        registry = _registry()
        work = []
        if registry is None:
            self.untold = "this Hermes Agent has no registry of background commands"
        else:
            shells = registry.list_sessions()
            work = [{"id": p["session_id"], "command": p.get("command") or ""} for p in shells
                    if p.get("status") == "running"]
            # EACH TURN'S END LOOKS, so a command new to a look was started in the turn under way.
            self.started_in = {w["id"]: self.started_in.get(w["id"], self.opened) for w in work}
            work = [{**w, "turn_opened_ms": self.started_in[w["id"]]} for w in work]
            if not self.running:
                over = [p["session_id"] for p in shells if p.get("status") != "running" and p.get("notify_on_complete")]
                self._mark(registry, [w["id"] for w in work], over)
                polled = getattr(registry, "_poll_observed", ())
                self.unheard = [s for s in self.unheard if s not in polled]
        # NOTHING IS ASKED UNTIL A TURN HERMES HAD QUEUED FOR ONE OF THEM WOULD HAVE OPENED: the engine would tell of
        # it too.
        opens = not self.running and bool(self.unheard) and time.monotonic() - self.rested < _OPENS_SECONDS
        state = {"running": self.running, "opens": opens, "held": self.held or bool(work and not self.running),
                 "steps": sum(self.steps.values()), "work": work, "ended": self.unheard,
                 "untold": "; ".join(filter(None, (self.untold, self.waits)))}
        if state != self.said:
            with open(self.path + ".next", "w", encoding="utf-8") as f:
                json.dump(state, f)
            os.replace(self.path + ".next", self.path)
            self.said = state
        return work

    def _mark(self, registry, runs, over):
        """Marks the end of each of runs, and of each of over nobody told the agent of, which is then told as ended."""
        try:
            for shell in runs + over:
                if registry.is_completion_consumed(shell):
                    continue
                registry._completion_consumed.add(shell)
                if not registry.is_completion_consumed(shell):
                    raise AttributeError("_completion_consumed")
                if shell in over:
                    self.unheard = [*self.unheard, shell]
                else:
                    self.marked.add(shell)
        except AttributeError:
            self.untold = "this Hermes Agent tells its agent of a command's end itself, which cannot be kept back"

    def _unmark(self):
        """Takes back the marks of what ran as the agent rested and still runs. What ended since keeps its mark, so
        Hermes stays silent on it, and is unheard where the agent asked to be told. guard held."""
        registry, marked, self.marked = _registry(), self.marked, set()
        if registry is not None and marked:
            for p in registry.list_sessions():
                if p["session_id"] not in marked:
                    continue
                if p.get("status") == "running":
                    registry._completion_consumed.discard(p["session_id"])
                elif p.get("notify_on_complete"):
                    self.unheard = [*self.unheard, p["session_id"]]


def register(ctx):
    """Registers the run's hooks: THE SAME ONES EACH TIME HERMES LOADS THE PLUGIN IN A PROCESS. Hermes unloads and
    loads every plugin of a running gateway again where one is installed, as its own default plugins are in the
    background of a new home's first run (measured on 1.1.0: once before the turn and once inside it). Hooks made
    anew would know nothing of the turn, so no later checkout is handed in it, and beside what the earlier loads
    left running a lost request is marked once a load and a note is steered again in the gateway's next turn.
    UNDER A LOCK OF THE PROCESS'S OWN: Hermes loads under its plugin manager's, and a gateway can have a manager for
    each profile."""
    fresh = types.ModuleType(_KEPT)
    fresh.lock = threading.Lock()
    kept = sys.modules.setdefault(_KEPT, fresh)
    with kept.lock:
        if not hasattr(kept, "hooks"):
            settings = _settings()
            if not settings:
                return
            hooks = _Hooks()
            _hook_up(hooks, settings)
            kept.hooks = hooks.all
    for name, callback in kept.hooks:
        ctx.register_hook(name, callback)


def _hook_up(ctx, settings):
    """The run's hooks, registered with ctx, and what works beside them: the lost requests' log handler and the
    notes' poll."""
    record = settings.get("record")
    skills = settings.get("skills") or {}
    skills_file = settings.get("skills_url_file")
    notes_file = settings.get("notes_url_file")
    reporting = {"on": bool(skills and skills_file)}
    held = _Held(settings["held"]) if settings.get("held") else None

    def holding(step, *said):
        """A step of the run's held work, which never costs the turn: without it the run's end asks nothing."""
        if not held:
            return
        try:
            step(held, *said)
        except Exception as err:
            logger.warning("crewlet: what the run leaves running cannot be told (%s)", type(err).__name__)
    if record:
        lost = _LostRequests(record)
        for name in _LOST_LOGGERS:
            logging.getLogger(name).addHandler(lost)
        for asks in ("pre_api_request", "post_llm_call"):
            ctx.register_hook(asks, lost.say)
    if settings.get("waits"):
        waits = _Waits(settings["waits"])
        logging.getLogger(_LOST_LOGGERS[1]).addHandler(waits)
        ctx.register_hook("post_api_request", waits.answered)

    # A DELEGATED SUBAGENT'S TURN fires these hooks too, under its own session with parent_session_id set, inside
    # the run's turn (measured on 0.23.3); the notes are the run's session's, so only its own turns count: the
    # first top-level session the gateway turns for, then each session a compaction continues it in. A box whose
    # compression.in_place is false has a compaction rotate the session mid-turn (measured): the turn's end and
    # every later turn name the child, with parent_session_id empty, so the store says whose it is.
    def ours(session):
        with _lock:
            pinned = _turn["session"]
        if not pinned or session == pinned:
            return True
        if not _continues(session, pinned):
            return False
        with _lock:
            _turn["session"] = session
        return True

    def turn_started(**kw):
        session = kw.get("session_id")
        if kw.get("parent_session_id") or not session or not ours(session):
            return
        with _lock:
            if _turn["session"] and _turn["session"] != session:
                return
            _turn["session"] = session
        holding(_Held.started, kw.get("user_message"), kw.get("turn_id"))
        with _lock:
            _turn["running"] = True  # last: where nobody was told that the turn before is over, started ends it
        _wake.set()

    # A TURN'S START CAN GO UNHEARD: a reload empties Hermes's hooks before it loads the plugins again, and what
    # fires in between reaches nobody (plugins.py's unload, 0.23.3 to 1.1.0). So while no session is known, any hook
    # of one the gateway turns for starts its turn. Only then: Hermes's background review sends its requests under
    # the run's session once the turn has ended, and none of them may start it again.
    def missed(kw):
        session = kw.get("session_id")
        with _lock:
            known = _turn["session"]
        if not known and session and _leads(session):
            turn_started(session_id=session, user_message=kw.get("user_message"), turn_id=kw.get("turn_id"))

    def requested(**kw):
        missed(kw)
        if held and held.awaits(kw.get("user_message")):
            turn_started(session_id=kw.get("session_id"), user_message=kw["user_message"], turn_id=kw.get("turn_id"))
        holding(_Held.asked, kw, 0, True)

    def session_ended(**kw):
        # Of a turn that ended with no answer, or cut, this alone is said (read in 0.23.3); turn_ended came first else.
        if kw.get("session_id") and ours(kw["session_id"]):
            holding(_Held.ended, "")

    def turn_ended(**kw):
        session = kw.get("session_id")
        missed(kw)
        if session and not ours(session):
            return
        with _lock:
            _turn["running"] = False
        holding(_Held.ended, kw.get("assistant_response"))

    def response(**kw):
        missed(kw)
        holding(_Held.asked, kw, 1, False)
        if kw.get("session_id") and kw.get("context_length") and ours(kw["session_id"]):
            with _lock:
                _turn["window"] = kw["context_length"]
                _turn["calls"] = kw.get("assistant_tool_call_count") or 0
        if not record:
            return
        usage = kw.get("usage") or {}
        reply = kw.get("response") or {}
        message = reply.get("assistant_message") or {}
        line = {
            "api_request_id": kw.get("api_request_id"),
            "turn_id": kw.get("turn_id"),
            "model": kw.get("response_model") or kw.get("model"),
            "finish_reason": kw.get("finish_reason"),
            "context_length": kw.get("context_length"),
            "tool_calls": len(message.get("tool_calls") or []),
            "delegated": _delegated(message.get("tool_calls") or []),
            "usage": {k: usage.get(k) for k in ("input_tokens", "output_tokens", "cache_read_tokens",
                                                "cache_write_tokens")},
        }
        with _lock, open(record, "a", encoding="utf-8") as f:
            f.write(json.dumps(line, separators=(",", ":")) + "\n")

    def auxiliary(**kw):
        # A side call outside the loop: post_api_request never sees it (Hermes's auxiliary_hooks).
        # An attempt that failed without a response states no usage and is no response.
        usage = kw.get("usage")
        if not record or not usage:
            return
        line = {
            "api_request_id": kw.get("api_request_id"),
            "aux_task": kw.get("aux_task") or "auxiliary",
            "model": kw.get("response_model") or kw.get("model"),
            "usage": {k: usage.get(k) for k in ("input_tokens", "output_tokens", "cache_read_tokens",
                                                "cache_write_tokens")},
        }
        with _lock, open(record, "a", encoding="utf-8") as f:
            f.write(json.dumps(line, separators=(",", ":")) + "\n")

    def command_done(**kw):
        # THE STREAM DOES NOT SAY HOW A LONG ONE ENDED: it shows an answer's first _STREAM_SHOWS characters, and the
        # exit code stands after what the command printed. Its is_error is no word on it either: false for a command
        # that failed again, whose answer Hermes adds a warning to (measured on 0.23.3).
        result = kw.get("result")
        if not record or not isinstance(result, str) or len(result) <= _STREAM_SHOWS:
            return
        try:
            said, _ = json.JSONDecoder().raw_decode(result)
        except ValueError:
            return
        if not isinstance(said, dict) or not isinstance(said.get("exit_code"), int):
            return
        line = {"tool_call_id": kw.get("tool_call_id"), "exit_code": said["exit_code"]}
        output = said.get("output")
        if said["exit_code"] and isinstance(output, str):
            line["start"], line["end"] = output[:_END_KEPT], output[_END_KEPT:][-_END_KEPT:]
            line["over"] = len(output) > 2 * _END_KEPT
        with _lock, open(record, "a", encoding="utf-8") as f:
            f.write(json.dumps({"command": line}, separators=(",", ":")) + "\n")

    def tool_done(**kw):
        if kw.get("session_id") and ours(kw["session_id"]):
            holding(_Held.called, kw)
        if kw.get("tool_name") == "terminal":
            command_done(**kw)
            return
        if not reporting["on"] or kw.get("tool_name") != "skill_view":
            return
        name = (kw.get("args") or {}).get("name")
        want = skills.get(name)
        if not want:
            return
        try:
            result = json.loads(kw.get("result") or "")
        except (TypeError, ValueError):
            return
        content = result.get("content") if isinstance(result, dict) and result.get("success") else None
        if not isinstance(content, str) or hashlib.sha256(content.encode("utf-8")).hexdigest() != want:
            return
        url = _route(skills_file)
        if not url:
            return
        body = json.dumps({"skill": name}).encode()
        request = urllib.request.Request(url, data=body, method="POST", headers={"Content-Type": "application/json"})
        try:
            _opener.open(request, timeout=5).close()
        except Exception as err:  # the run goes on; the load is not reported
            if _status(err) in (401, 404):
                reporting["on"] = False
                logger.warning("crewlet: the skill route refused the plugin; no more loads are reported this run")
            else:
                logger.warning("crewlet: reporting skill %s failed (%s)", name, _status(err) or type(err).__name__)

    hand = settings.get("checkouts")

    def nested(**kw):
        # THE MAIN LOOP'S CALLS ALONE: a delegated subagent's calls carry no marker but their own session id, and a
        # checkout handed into a subagent's result never reaches the run (measured on 0.23.4, and with this plugin
        # on 0.23.3: rig g2, the subagent's clone result untouched, the main loop's next result handed it).
        session, result = kw.get("session_id"), kw.get("result")
        missed(kw)
        with _lock:
            pinned, window, calls = _turn["session"], _turn["window"], _turn["calls"]
        if not isinstance(result, str) or not session or not pinned or not ours(session):
            return None
        added = _hand_checkouts(hand, kw.get("tool_name") or "", kw.get("args"), result, window, calls)
        return result + "\n\n" + added if added else None

    ctx.register_hook("pre_llm_call", turn_started)
    ctx.register_hook("pre_api_request", requested)
    ctx.register_hook("post_llm_call", turn_ended)
    if held:
        ctx.register_hook("on_session_end", session_ended)
        ctx.register_hook("api_request_error", lambda **kw: holding(_Held.asked, kw, 0, False))
    ctx.register_hook("post_api_request", response)
    if settings.get("open"):
        requests = _OpenRequests(settings["open"])
        if held:
            held.over = requests.over
        ctx.register_hook("pre_llm_call", requests.over)
        ctx.register_hook("pre_api_request", requests.sent)
        ctx.register_hook("post_api_request", requests.over)
        ctx.register_hook("api_request_error", requests.over)
        ctx.register_hook("post_llm_call", requests.over)
    ctx.register_hook("post_auxiliary_call", auxiliary)
    ctx.register_hook("post_tool_call", tool_done)
    if hand:
        ctx.register_hook("transform_tool_result", nested)
    if notes_file:
        threading.Thread(target=_notes, args=(notes_file,), name="crewlet-notes", daemon=True).start()


_carry = {}
_carry_lock = threading.Lock()


def _carry_module(path):
    """The run's carry script as a module, loaded once: its checkout_gate is what the launch renders with."""
    with _carry_lock:
        if path not in _carry:
            spec = importlib.util.spec_from_file_location("crewlet_carry", path)
            module = importlib.util.module_from_spec(spec)
            spec.loader.exec_module(module)
            _carry[path] = module
        return _carry[path]


def _room(tool, args, result, window, calls):
    """The characters result has left before Hermes would spill it to a file, as 0.23.3's tool executor
    judges it: the per-result threshold of its budget for the run's window (budget_for_context_window,
    resolve_threshold), a tool it never spills held to the default result size; and the result's share of the
    turn budget among the response's calls (turn_budget, all of it for one call), less the subdirectory hints
    Hermes adds to this result after us ([_hints]), since past that budget Hermes spills the batch's largest
    results first (measured on 0.23.3: a clone handed 86,283 characters beside four 45,687-character reads was
    spilled). Within its share it is never the batch's largest while the batch passes its budget."""
    try:
        try:
            from tools.results import budget_for_context_window  # since 0.23.6
        except ImportError:
            from tools.budget_config import budget_for_context_window
        budget = budget_for_context_window(int(window) if window else None)
        room = min(budget.resolve_threshold(tool), budget.default_result_size,
                   budget.turn_budget // max(calls, 1) - _hints(tool, args))
    except Exception:  # a release whose budget or hints moved: the floor every budget keeps
        room = _FLOOR_RESULT_CHARS
    return int(room) - len(result)


def _hints(tool, args):
    """The characters of the subdirectory hints Hermes 0.23.3 adds to this call's result after the plugin's answer
    (agent/tool_executor.py, check_tool_call: one for each directory the call's paths newly reach, ancestors
    included, subdirectory_hints.py's _add_path_candidate), as a tracker of Hermes's own answers for the call
    from the run's working directory (where agent_init.py starts the session's). It has loaded nothing the
    session's tracker has, so it answers for every directory that one would, never fewer."""
    from agent.runtime_cwd import scope_terminal_cwd
    from agent.subdirectory_hints import SubdirectoryHintTracker
    tracker = SubdirectoryHintTracker(working_dir=scope_terminal_cwd() or None)
    return len(tracker.check_tool_call(tool, args if isinstance(args, dict) else {}) or "")


# A checkout whose renders failed this many times is claimed as left out, said once: a render fails once for each
# hand's bound it outlives, by its age, whichever firings wait on it (0.23.3 fires every call of a parallel batch at
# once, so counting each firing that found it running would give up a render on time), and once where it raised.
# One render took 0.21 to 0.40 s for three checkouts (measured on 0.23.3) against a bound of seconds, so a busy
# moment gets two more bounds and a render that hangs or fails for a cause a retry does not change is said by the
# third, never retried at every call.
_RENDER_TRIES = 3

# Hermes 0.23.3's own hook bound where plugins.hook_callback_timeout sets none (hermes_cli/plugins.py's default), which
# the hand holds itself to where the box has Hermes wait on a hook for good.
_HOOK_DEFAULT_SECONDS = 30.0

# root -> {"worker", "started", "span", "answer", "stamp", "error", "failures"}, under _lock: "worker" is the
# running render (None once it finished), "failures" what finished renders counted, "error" the last one raised.
_renders = {}


def _hook_bound():
    """The seconds Hermes waits on a hook callback before it abandons it (its own resolver), its default where it
    sets none or cannot be read."""
    try:
        from hermes_cli.plugins import _resolve_hook_callback_timeout
        bound = float(_resolve_hook_callback_timeout())
    except Exception:  # a release whose resolver moved: the launch's gate has turned the hand off already
        return _HOOK_DEFAULT_SECONDS
    return bound if bound > 0 else _HOOK_DEFAULT_SECONDS


def _failures(record, now):
    """What record's renders have failed by now: the finished ones' count, and each bound the running one has
    outlived since the firing that started it."""
    if record["worker"] is None:
        return record["failures"]
    return record["failures"] + int((now - record["started"]) // record["span"])


def _start_render(hand, root, window, started, span, record):
    """A worker rendering root (the carry script's checkout_gate) for a firing that started at `started` and gives
    it `span` seconds, its outcome kept in record for whichever firing comes after it, with the stamp of what it
    read (checkout_stamp, taken first, so a change during the render shows). The last try renders each part apart, so
    one that fails takes no other with it. Called under _lock."""
    last = record["failures"] == _RENDER_TRIES - 1

    def work():
        try:
            carry = _carry_module(hand["carry"])
            stamp = carry.checkout_stamp(root)
            answer, error = carry.checkout_gate([root], int(window) if window else None,
                                                         apart=last)["checkouts"][root], None
        except Exception as err:  # said as the render's error once it has failed enough
            answer, stamp, error = None, None, "%s: %s" % (type(err).__name__, str(err)[:200])
        late = int((time.monotonic() - started) // span)
        with _lock:
            if error is None:  # a render that answered starts the count afresh: nothing older names its cause
                record.update(answer=answer, stamp=stamp, failures=0, error=None)
            else:
                record["error"] = error
                record["failures"] += max(late, 1)
            record["worker"] = None

    worker = threading.Thread(target=work, name="crewlet-checkouts", daemon=True)
    record.update(worker=worker, started=started, span=span, answer=None)
    worker.start()


def _within(deadline, fn):
    """fn() on a worker, waited on until deadline: (True, its value), else (False, None) where it raised (logged)
    or runs on, which it does only within the bounds of the walks it makes."""
    out = {}

    def work():
        try:
            out["value"] = fn()
        except Exception as err:  # the firing goes on without it
            out["error"] = "%s: %s" % (type(err).__name__, str(err)[:200])

    worker = threading.Thread(target=work, name="crewlet-checkouts", daemon=True)
    worker.start()
    worker.join(max(0.0, deadline - time.monotonic()))
    if "error" in out:
        logger.warning("crewlet: reading what a checkout's hand needs failed (%s)", out["error"])
    return ("value" in out and not worker.is_alive()), out.get("value")


def _gate(hand, roots, window, started, until, claim_by):
    """The gate for a firing that started at `started`: each root's kept answer, unless what it read changed since
    (then rendered afresh) or cannot be told by `until` (then kept, not handed); a render started for a root with
    none (never while one runs); every running render waited on until `until`; a root whose renders failed
    _RENDER_TRIES times claimed as left out, said with the last error, else as late; the rest left out of the gate,
    so they wait unclaimed. Where one brings skills, the home's taken names are read for the claim by `claim_by`,
    else nothing is claimed: a person may have added a skill since a kept answer was rendered."""
    carry = _carry_module(hand["carry"])
    with _lock:
        kept = [root for root in roots if (_renders.get(root) or {}).get("answer") is not None]
    told, stamps = _within(until, lambda: {root: carry.checkout_stamp(root) for root in kept}) if kept else (True, {})
    untold = set() if told else set(kept)
    waits = []
    with _lock:
        for root in roots:
            record = _renders.setdefault(root, {"worker": None, "answer": None, "stamp": None, "error": None,
                                                "failures": 0})
            if told and root in stamps and record["answer"] is not None and (stamps[root] is None or
                                                                           stamps[root] != record["stamp"]):
                record["answer"] = None  # its count started afresh when that render answered
            if record["worker"] is None and record["answer"] is None and record["failures"] < _RENDER_TRIES:
                _start_render(hand, root, window, started, until - started, record)
            if record["worker"] is not None:
                waits.append(record["worker"])
    for worker in waits:
        worker.join(max(0.0, until - time.monotonic()))
    now = max(time.monotonic(), until) if waits else time.monotonic()  # a render still running outlived this bound
    gate = {"checkouts": {}, "taken": {}}
    with _lock:
        for root in roots:
            record = _renders[root]
            if record["answer"] is not None:
                if root not in untold:
                    gate["checkouts"][root] = record["answer"]
            elif _failures(record, now) >= _RENDER_TRIES:
                why = ("its render failed: %s" % record["error"]) if record["error"] else \
                    "Hermes did not render it within the hand's bound %d times" % _RENDER_TRIES
                gate["checkouts"][root] = {"text": "", "files": [], "skills": [],
                                           "said": ["the instructions and skills of %s are left out: %s" % (root, why)]}
    if any(answer["skills"] for answer in gate["checkouts"].values()):
        named, taken = _within(claim_by, carry.skill_names)
        gate = gate if named else {"checkouts": {}, "taken": {}}
        gate["taken"] = taken or {}
    return gate


def _hand_checkouts(hand, tool, args, result, window, calls):
    """What a nested firing adds to result, "" for nothing, within Hermes's own hook bound less hand["margin"]: the
    checkouts the note helper may claim (hermes-peek), Hermes's own answer for each ([_gate], waited on until
    hand["render_reserve"] is left), then the helper's claim and answer within the result's room (hermes-nested,
    bounded by the hand's end), started only while hand["claim_reserve"] is left; nothing where the render's
    reserve was gone before a render could start, or where the launch turned the hand off (its gate's
    nested-off). The runner's hermesrepo.go sizes the two reserves."""
    if os.path.exists(os.path.join(os.path.dirname(hand["config"]), "nested-off")):
        return ""
    started = time.monotonic()
    end = started + _hook_bound() - hand["margin"]
    until = end - hand["render_reserve"]

    def helper(*args, stdin=None):
        done = subprocess.run([hand["helper"], *args, "-config", hand["config"]], input=stdin, capture_output=True,
                              timeout=max(0.1, end - time.monotonic()), check=False)
        if done.stderr:
            logger.warning("crewlet: the note helper said: %s", done.stderr.decode("utf-8", "replace")[-2000:])
        return done.stdout if done.returncode == 0 else b""

    try:
        roots = (json.loads(helper("-adapter", "hermes-peek") or b"{}").get("roots") or [])
        if not roots or time.monotonic() >= until:
            return ""  # no room left for a render and a claim: every checkout waits
        gate = _gate(hand, roots, window, started, until, end - hand["claim_reserve"])
        if not gate["checkouts"]:
            return ""
        room = _room(tool, args, result, window, calls)
        # A wait ends with the render's reserve left, twice the claim's: a box that held the firing past its bound
        # by more than the difference leaves the claim to a later firing.
        if end - time.monotonic() < hand["claim_reserve"]:
            return ""
        return helper("-adapter", "hermes-nested", "-room", str(room),
                      stdin=json.dumps(gate).encode("utf-8")).decode("utf-8", "replace")
    except Exception as err:  # the run goes on; a checkout claimed is in the run's log, a later one waits
        logger.warning("crewlet: handing a checkout cloned during the run failed (%s)", type(err).__name__)
        return ""


async def _reach(stack, session):
    """The run's gateway through Hermes's own client, which stack closes, and what it says of the session; None, None
    where none is to be reached."""
    from hermes_constants import get_hermes_home
    from hermes_cli.gateway_client import connect_gateway
    from hermes_cli.gateway_runtime import attachable, discover_gateway_endpoint, gateway_profile_home

    async with asyncio.timeout(_REACH_SECONDS):
        found = await asyncio.to_thread(discover_gateway_endpoint, gateway_profile_home(get_hermes_home()))
        if not attachable(found):
            return None, None
        client = await stack.enter_async_context(connect_gateway(endpoint=found.endpoint))
        return client, await client.rpc("session.resume", session_id=session)


async def _rests_async(session):
    async with contextlib.AsyncExitStack() as stack:
        _, snapshot = await _reach(stack, session)
    # A turn is "started" in the session's queue from before its first hook until it is settled, its compactions and
    # retries included; "running" alone is false of a live one while an earlier turn's outcome is unknown (read in
    # 0.23.3 and 1.1.1).
    return (snapshot or {}).get("running") is False and not any(
        turn.get("status") == "started" for turn in snapshot.get("pending") or [])


async def _steer_async(session, text, sent):
    async with contextlib.AsyncExitStack() as stack:
        client, snapshot = await _reach(stack, session)
        if client is None:
            return False
        sent["steer"] = True
        async with asyncio.timeout(_STEER_SECONDS):
            answer = await client.rpc("session.steer", session_id=session, text=text,
                                      execution_generation=snapshot["execution_generation"])
    # 0.23.3's session.steer answers queued (kept for the turn) or rejected (no turn running, nothing kept);
    # redirected is session.redirect's. It takes no key that would make a repeat harmless.
    return (answer or {}).get("status") == "queued"


def _steer(session, text):
    """Whether to move past the note: steered, or its steer sent with its outcome unknown (its answer lost or
    late), which the session's record decides, since a repeat could put it in the turn twice; not where it failed
    before the steer was sent, or Hermes rejected it, so it is tried again."""
    sent = {"steer": False}
    try:
        return asyncio.run(_steer_async(session, text, sent))
    except Exception as err:
        if sent["steer"]:
            logger.warning("crewlet: a note's steer has an unknown outcome (%s); its record decides", type(err).__name__)
            return True
        logger.warning("crewlet: a note could not be steered into the turn (%s)", type(err).__name__)
        return False


def _notes(notes_file):
    """Polls only while a turn runs, at the pace the other runners' plugins keep: a failed poll or a
    refused note waits a second, doubling to thirty, reset by the next success; a poll that handed
    nothing over starts the next no sooner than a second after it began."""
    cursor, pause = 0, 1.0
    while True:
        with _lock:
            running, session = _turn["running"], _turn["session"]
        if not running or not session:
            _wake.wait(1.0)
            _wake.clear()
            continue
        began = time.monotonic()
        url = _route(notes_file)
        try:
            # The route holds a poll ten seconds while no note waits (mcpbridge's pollHold).
            with _opener.open(url + "/notes?after=%d" % cursor, timeout=20) as answer:
                notes = json.loads(answer.read(1 << 20)).get("notes") or []
        except Exception as err:
            if _status(err) in (401, 404):
                logger.warning("crewlet: the notes route refused the plugin; its notes wait for the run's review")
                return
            time.sleep(pause)
            pause = min(pause * 2, 30.0)
            continue
        handed = False
        for note in notes:
            seq, text = note.get("seq"), note.get("message")
            if not isinstance(seq, int) or seq <= cursor or not isinstance(text, str) or not text:
                continue
            if not _steer(session, text):
                break
            cursor, handed = seq, True
        if notes and not handed:
            time.sleep(pause)
            pause = min(pause * 2, 30.0)
            continue
        pause = 1.0
        time.sleep(max(0.0, 1.0 - (time.monotonic() - began)))
