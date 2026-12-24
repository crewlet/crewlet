// The probe the box helper's Go suite drives the helper's modules with, through
// boxhelpertest's Probe: the modules the engine wrote into a box, imported
// from that box's folder (argv[2]), so a case drives the bytes a box runs, in
// the box's environment. Nothing here decides anything: the Go cases judge
// what it reports.
//
// Commands, one JSON object a line on stdin, each answered by one line on
// stdout naming its op, in order:
//   {"op":"install","folder":F,"fail":X,"abort":A}
//                                          install config.json's tree in F,
//                                          with the probe's whole environment:
//                                          the tree's name and directory and
//                                          whether that call installed it, or
//                                          the reason, cause and detail it is
//                                          withheld with, and either way the
//                                          pid of each npm it started; A true
//                                          aborts its signal as npm starts, as
//                                          a caller's deadline would
//   {"op":"npm_cause","stdout":S}          the code and cause npm's --json
//                                          answer S stands for
//   {"op":"load","dir":T}                  require an installed tree's
//                                          packages: the type of mcp's
//                                          createConnection and of the core's
//                                          chromium.launchPersistentContext,
//                                          and every coreBundle.js loaded
//   {"op":"identify","pid":P}              what the kernel says of P as the
//                                          reap reads it: alive, and its start
//   {"op":"proc","pid":P,"stat":S,"cmdline":C}
//                                          what running makes of P on Linux
//                                          where the kernel's stat line for it
//                                          reads S and its command line C:
//                                          alive, argv or command, and start
//   {"op":"signal","pid":P,"sig":S,"group":G}
//                                          send S, a signal's number or name,
//                                          to P, or to its group with G:
//                                          whether anyone was sent it
//   {"op":"record","body":B}               what the reap reads of a record
//                                          holding B: its pid and start, or
//                                          nothing
//   {"op":"prints"}                        every reason the modules print,
//                                          with its causes
//   {"op":"word_max"}                      the most of a peer's word the
//                                          modules log or compare
//                                          (common.mjs's WORD_MAX)
//   {"op":"entry_max"}                     the most of one entry supervisor.log
//                                          keeps, its fields as JSON
//                                          (common.mjs's ENTRY_MAX)
//   {"op":"describe","message":M,"bare":B} what the modules log of an error of
//                                          message M, or with B of a
//                                          rejection's reason M that is no
//                                          error (common.mjs's describe)
//   {"op":"folder","folder":F,"fail":X}    ensure's hold of its folder F: ok,
//                                          or the reason, cause and detail it
//                                          gives
//   {"op":"lock","folder":F,"fail":X,"watch":E}
//                                          ensure's lock step in F, on the
//                                          probe's clock, the folder's watch
//                                          refused with errno E if set: ok and
//                                          what the lock holds, or the reason,
//                                          cause and detail it gives
//   {"op":"takeover","folder":F}           two lock steps, B and C, in F at
//                                          once, on the probe's clock, a
//                                          holder live where it is the probe,
//                                          ordered as two ensures can run:
//                                          both judge the lock F holds stale,
//                                          C's next step waits for B's, B's
//                                          removal of the lock for C's next
//                                          step, and C's removal for B's own
//                                          lock. The order each took the lock
//                                          and the first gave it back
//   {"op":"sweep","folder":F,"name":N}     sweep F's pw/ of all but the tree
//                                          named N: the entries it removed
//   {"op":"sandbox_cause","uid":U,"files":{P:C}}
//                                          the cause a box with uid U and
//                                          those files' texts shows
//   {"op":"launch_failure","message":M,"name":N,"sandbox":S,"uid":U,"files":F}
//                                          the reason and cause of a launch
//                                          that failed with that error
//   {"op":"supervise","launch":L,"reject_first":R,"fail":X,"umask":U,"live":A,"at_once":O}
//                                          the supervisor of launch.json L in
//                                          this process, on the probe's own
//                                          clock, its profile's lock read
//                                          through X's file system, once it is
//                                          ready or failed, or with O at once,
//                                          a start that throws logged as its
//                                          supervise_failed {error};
//                                          with R an unhandled rejection is
//                                          raised just before it starts, with
//                                          U the probe's umask is U as it
//                                          starts, as a looser starter's would
//                                          be, and A names its attachments, in
//                                          order: "record", a stand-in
//                                          recording each call it is told;
//                                          "fail", one whose attach throws;
//                                          "fail_hooks", one whose every hook
//                                          throws or rejects; "gate_throws",
//                                          one whose gate and onFlight throw,
//                                          naming the tool of the call told;
//                                          "looks", one that has each answered
//                                          browser_press_key wait, recorded
//                                          under its key, for a look_fails op
//                                          that never comes past the first;
//                                          "stop", one that stops the
//                                          supervisor as it attaches, its
//                                          close recorded;
//                                          "hold", one whose attach waits for
//                                          the release op; "live", the live
//                                          view (live.mjs); "control", the
//                                          live view with a person's control
//                                          (control.mjs), as helper.mjs
//                                          composes them
//   {"op":"attached","until":U}            answer once "record" has recorded
//                                          a call whose fields hold U's values
//   {"op":"advance","ms":N}                move the clock N ms, every timer due
//                                          run: the clock's reading then
//   {"op":"kill_chromium","until":S}       kill the supervised Chromium's group,
//                                          and answer once the supervisor has
//                                          it again or has crashed out, or
//                                          with S once its state is S: the
//                                          pid it killed, and the browser's
//                                          pid then, where it has one
//   {"op":"release"}                       let every call a hold fault holds
//                                          run, and every later one at once
//   {"op":"freeze_chromium"}               stop the supervised Chromium's
//                                          group: the pid it stopped
//   {"op":"context"}                       how many pages the supervisor's
//                                          context holds, or its refusal
//   {"op":"stop"}                          ask the supervisor to stop, and
//                                          answer once it is closing its
//                                          browser, the grace on the clock
//   {"op":"stopped"}                       answer once it has stopped
//   {"op":"cut","job":J,"text":T}          the supervisor cuts off the calls
//                                          in flight on J's model connection
//                                          with T
//   {"op":"own_call","job":J,"tool":N,"args":A}
//                                          the supervisor makes a call of
//                                          its own, N with A, on J's model
//                                          connection, answering at once
//   {"op":"own_answer"}                    answer once that call is answered:
//                                          its result, or null
//   {"op":"look_fails"}                    the first look "looks" began throws
//   {"op":"answer_held"}                   what a transport of its own wrote a
//                                          model of its calls 1 to 4, the
//                                          server's answers to 1 and 4 waiting
//                                          for what attaches: with 1 answered
//                                          (held); 2 answered too, then 3 cut
//                                          off (passed); 1's wait over (done);
//                                          and 4's over once the model is gone
//                                          (gone), each its id and "ran" or
//                                          "cut"
//   {"op":"own_cut","tool":N,"args":A}     a call of what attaches, N with A,
//                                          over a model connection's transport
//                                          on a stand-in socket, past its
//                                          bound on the probe's clock: each
//                                          message handed the server, in
//                                          order, and its answer, or null
//   {"op":"events"}                        the supervisor's state and events
//   {"op":"reject"}                        raise a rejection nobody handles
//   {"op":"fence","boundary":B,"text":T}   T fenced as a page's words under B
//   {"op":"edit","from":F,"message":M,"boundary":B,"gate":G}
//                                          what one model connection's edits
//                                          make of M from F ("model" or
//                                          "server"): the lines toward the
//                                          model, the messages toward the
//                                          server, a refusal, and its table
//                                          of tools/call in flight after it;
//                                          the connection is the probe's one,
//                                          drawn at its first edit with B,
//                                          what attaches answering a call G,
//                                          or nothing with G unset; and each
//                                          count of the calls in flight it
//                                          told what attaches, and every
//                                          entry it and any supervisor
//                                          logged, in order
//   {"op":"edit_cut","text":T}             that connection's calls in flight
//                                          cut off with T, answered as edit
//   {"op":"edit_own","tool":N,"args":A}    a call of what attaches on that
//                                          connection: its request toward the
//                                          server, answered as edit; edit's
//                                          answers carry too each tab move it
//                                          told onTabs and each own call's
//                                          answer, in order
//   {"op":"edit_closed"}                   that connection closed: its table
//                                          and each count it told, as edit
//                                          answers them
//   {"op":"sdk_cut","tree":T,"text":W}     a model connection's edits before
//                                          a server of the MCP SDK installed
//                                          tree T's server is built on, each
//                                          of whose calls runs until the probe
//                                          lets it go: a call cut off with W
//                                          while it runs, then let go, and a
//                                          call after it: each line toward the
//                                          model, and the edits' events
//   {"op":"tools","launch":L}              the tools the pinned server lists
//                                          under launch.json L's config, no
//                                          edit between
// The live view's (internal/browser/boxhelper/live), on the box's config:
//   {"op":"config_read"}                   readConfig's answer for the box's
//                                          config.json: ok, or its refusal
//   {"op":"cdp"}                           the table: every command with its
//                                          parameters, and every event
//   {"op":"cdp_send","method":M,"params":P}
//                                          what send does with M and P on a
//                                          session the probe plays: what the
//                                          session was sent, and any refusal,
//                                          with whether the call was off the
//                                          table
//   {"op":"jpeg_size","jpeg_b64":J}        the width and height jpeg.mjs reads
//                                          of J, or none
//   {"op":"tabs_listed","answer":A}        what a browser_tabs answer A lists
//   {"op":"state_make","boot":B,"running":R,"tabs":T,"fields":F,"times":N}
//                                          the document made of T and the
//                                          control's fields F (none by
//                                          default) N times over (default 1),
//                                          under the box's state and control
//                                          bounds, the last, and its bytes as
//                                          the relay posts it
//   {"op":"state_reads","length":L}        the document made of one tab and a
//                                          prompt on it under the box's
//                                          bounds, the prompt's message and
//                                          default each L code points that
//                                          count each one read through their
//                                          iterator and all L for any other
//                                          read of their text: the prompt as
//                                          listed, and how many of each were
//                                          read
//   {"op":"tabs_overflow","next":N,"live":L}
//                                          a registry whose next number is N
//                                          numbers L pages, then one more: each
//                                          id, the boot before and after, and
//                                          what it logged
//   {"op":"screen","fps":F,"shot_b64":S,"viewport":V}
//                                          a screen on the probe's clock over
//                                          page t1, on a session the probe
//                                          plays, in view and watched at F,
//                                          its viewport V ({width, height},
//                                          1280 by 800 by default) at page
//                                          scale 1, each capture answered with
//                                          S, and each start of its screencast
//                                          followed by a frame of what the last
//                                          capture showed, as Chromium's every
//                                          start is
//   {"op":"show","id":I}                   the page in view moves to page I,
//                                          opened at its first show as t1 was,
//                                          on a session of its own
//   {"op":"cdp_shots","shots_b64":L,"cast_b64":C,"cast_late_ms":T}
//                                          the page in view's session answers
//                                          its next captures with L's JPEGs in
//                                          turn, the last of them every later
//                                          one, with C each start's frame
//                                          shows C rather than the last
//                                          capture, and with T it comes T ms
//                                          after it was drawn
//   {"op":"cdp_viewport","width":W,"height":H,"scale":S}
//                                          the page in view's session reads its
//                                          page as W by H at page scale S from
//                                          then on
//   {"op":"cdp_frame","jpeg_b64":J,"metadata":D,"session_id":I}
//                                          the page in view's session sends
//                                          the screen a frame, drawn now unless
//                                          D's timestamp says when
//   {"op":"cdp_hold","on":O}               with O, every session holds its
//                                          answer to each stop of its
//                                          screencast until O is false
//   {"op":"cdp_hold_captures","on":O}      with O, every session holds its
//                                          answer to each capture until O is
//                                          false
//   {"op":"cdp_resized","times":N}         the page in view's session says, N
//                                          times at once, the page resized
//   {"op":"cdp_hang","on":O}               with O, the page in view's session
//                                          never answers a capture asked until
//                                          O is false, as Chromium answers none
//                                          in flight as its page navigates
//   {"op":"cdp_navigated","sub":B}         the page in view's session says a
//                                          new document committed: in a frame
//                                          inside the page with B, else in its
//                                          main frame
//   {"op":"frame_ack","seq":N}             the relay acknowledges frame N
//   {"op":"batched","epoch":E,"seq":S,"dispatched_ms":D,"applied_ms":A}
//                                          the screen is told batch S of
//                                          epoch E drew, handed over at D and
//                                          applied at A, as a person's input
//                                          tells it; answering the clock too
//   {"op":"asked","id":I}                  page I, opened as show opens it,
//                                          opens a dialog, as the control tells
//                                          the screen
//   {"op":"sent","boot":B,"seqs":S}        only what the screen keeps of each
//                                          of S's frames of boot B it sent:
//                                          its tab and viewport, or null
//   {"op":"cdp_fail","times":N}            every later call of the page in
//                                          view's session fails, or with N
//                                          only the next N
//   {"op":"page_closed"}                   no page is in view
//   {"op":"watch","on":O,"fps":F}          the relay's watch moves
//   {"op":"relay_gone"}                    the screen is told the relay went,
//                                          as the live view tells it on a
//                                          relay's bye or close
//   {"op":"live","job":J,"shot_b64":S,"viewport":V}
//                                          the live view (live.mjs) on the
//                                          probe's clock, attached to a
//                                          stand-in of a ready supervisor whose
//                                          browser has one page, t1, in view
//                                          under J's model connection, on a
//                                          session the probe plays as the
//                                          screen op's, with S and V as there:
//                                          its relay.sock listens in the box's
//                                          folder, where a case dials it as a
//                                          relay does and is sent its frames
//   {"op":"relay_closed"}                  answer once every connection made
//                                          to the live view's relay.sock has
//                                          closed, the live view told of each
//                                          it accepted
//   {"op":"relay_retry","verb":V,"answers":A}
//                                          a relay on the probe's clock whose
//                                          requests of V (state by default,
//                                          poll, or frame, one the supervisor
//                                          sends) are answered A in turn, each
//                                          {status, retry_after, code}, the
//                                          last answering every later one, and
//                                          its other requests never: the
//                                          clock's reading as the relay
//                                          started, the reading and status of
//                                          each request of V, and the type of
//                                          each record the relay told its
//                                          supervisor, and when
//   {"op":"dial","url":U}                  one POST of the relay's dialer to
//                                          U, in the probe's environment: its
//                                          status, the hub it names, and the
//                                          wait its Retry-After asks in ms,
//                                          null with none; or the code it
//                                          failed with
//   {"op":"error_code","message":M,"code":C,"name":N}
//                                          what the relay's log carries of an
//                                          error of message M, with code C and
//                                          name N where set
//   {"op":"relay_slot","verb":V,"answers":A,"puts":P,"until":U,"hubs":H,"named":N}
//                                          a relay on the probe's clock told
//                                          a document of V, state (the
//                                          default) or checkin, at each of
//                                          P's times, each {at, rev}, a
//                                          check-in's rev its since_ms, its
//                                          polls answered 200 naming H's hubs
//                                          in turn, each {hub, after}, after
//                                          that many ms, the rest never, and
//                                          its posts of them answered A in
//                                          turn, each {status, retry_after,
//                                          code, after}, after that many ms,
//                                          the last answering every later
//                                          post; each post reaches the hub
//                                          the poll answer given last names,
//                                          H's first before any, and its
//                                          answer names that hub unless N is
//                                          false, as an older bridge's names
//                                          none; until U ms on: each post's
//                                          time, rev, status and the hub it
//                                          reached, and what the relay logged
//   {"op":"relay_burst","states":N}        a relay on the probe's clock told N
//                                          states at once, every post answered
//                                          at once: each post's clock reading
//                                          and rev
//   {"op":"relay_term","settle":E}         a relay on the probe's clock whose
//                                          poll and state post never answer,
//                                          or with E end as they are
//                                          abandoned, TERMed: the clock's
//                                          reading at the TERM, the type of
//                                          each record it told a stand-in
//                                          supervisor and when, and its exit,
//                                          its code and when, one ms short of
//                                          term_ms after the TERM and at
//                                          term_ms, each null where it had not
//                                          exited
//   {"op":"relay_parent"}                  a relay on the probe's clock whose
//                                          parent's pid reads the same for
//                                          three relay.parent_ms, then 1:
//                                          whether it said bye before the
//                                          change, when the pid changed, and
//                                          when it said bye, null where it
//                                          said none
//   {"op":"relay_polls","answers":N}       a relay on the probe's clock whose
//                                          polls are answered in turn, N of
//                                          them: how many it asked, and the
//                                          most in flight at once
//   {"op":"relay_hold","answers":A,"breaks":B,"down":D,"until":U,
//    "reports":R,"outcomes":O}
//                                          a relay on the probe's clock, its
//                                          backoff unjittered, whose polls are
//                                          answered A in turn, each {after,
//                                          hold, cursor, commands, hub,
//                                          status, code}: after that many ms,
//                                          200 of hub (default "probe") at its
//                                          turn's level, stating hold, and
//                                          cursor and commands where given, or
//                                          status refusing it with code, the
//                                          rest never; its stand-in
//                                          supervisor's link closed at each
//                                          of B's times, each next one
//                                          answering its hello at once, but
//                                          closed unanswered where it begins
//                                          within one of D's [from, to)
//                                          spans; each of R's [at, record]
//                                          sent the relay on its link at at
//                                          ms, and its outcome posts answered
//                                          O in turn as A's refusals are, a
//                                          204 past them; until U ms on: each
//                                          poll's time and query, every record
//                                          the relay handed a supervisor, in
//                                          order, each with its link and time,
//                                          and each outcome's time and body
// A person's control's (internal/browser/boxhelper/control), on the box's
// config:
//   {"op":"hold","call":C,"args":A}        C "new" makes a hold on the probe's
//                                          clock under the box's bounds, its
//                                          cuts, ends and log kept; any other
//                                          C is that method of it called with
//                                          A: what it answered, the hold as
//                                          the state reports it, and every
//                                          cut, end and log entry so far
//   {"op":"control","call":C,"args":A}     C "new" makes the control
//                                          (control.mjs) on the probe's clock
//                                          under the box's control, state and
//                                          words, beside a registry of no
//                                          page, its cuts, log, the records it
//                                          sent and its own tab calls kept,
//                                          each held until answered, and what
//                                          it told its guard of a tab; "gate"
//                                          [J, B, T, A] is its gate, asking of
//                                          job J's call of T with A fenced
//                                          under B, and "flown" [J, N, I, F]
//                                          its onFlight, the I'th call asked
//                                          of answered, with an error for F,
//                                          and whether that answer waits, ""
//                                          for one that never did, or is done
//                                          waiting (after);
//                                          "link" [J] links a
//                                          relay of J and tells the control
//                                          its hello, none for J null; "page"
//                                          [K, {id, title, url}] tells its
//                                          page observer K of that page;
//                                          "tabs" [J, U, C, V, S] has the
//                                          registry mirror job J's server over
//                                          a stand-in page at each address of
//                                          U, whose reload is held as a tab
//                                          call is, the C'th its current and
//                                          the V'th in view, asked what it
//                                          shows only with S, which says how
//                                          it answers, and "moved"
//                                          [J, T] a tab move of J's server
//                                          answered with T; "answer" [T]
//                                          answers its oldest tab call or
//                                          reload held with the text T,
//                                          nothing for null; "advance" [N]
//                                          moves the clock; any other
//                                          C is that method of it, called with
//                                          A: answered as the hold op is, but
//                                          for its ends, once its promises
//                                          ran, with what it sent, its tab
//                                          calls and how many tabs the live
//                                          hold's report keeps each way, null
//                                          with none
//   {"op":"dialog_ids","next":N,"open":O,"tabs":T,"tabs_from":F}
//                                          what pages ask (prompts.mjs), beside
//                                          a registry numbering T pages from F
//                                          (default 1), its next dialog number
//                                          N, numbers O dialogs, then one more:
//                                          each id, the tabs' ids, the boot
//                                          before and after, and what was
//                                          logged
//   {"op":"select_ids","next":N}          the ids of two selects offered in
//                                          turn (prompts.mjs) from select id
//                                          N, beside a registry of boot
//                                          00000000000000f0 numbering one
//                                          page t1, and its boot after each
//   {"op":"chooser_reads"}                 what pages ask (prompts.mjs) over a
//                                          stand-in browser of one page, t1,
//                                          told a file chooser before any
//                                          hold, then during one, then of a
//                                          frame's and its main frame's
//                                          navigations, another chooser and
//                                          the hold's end: its fields after
//                                          each, and every member it read of
//                                          a chooser, in order
//   {"op":"hold_over"}                     the control (control.mjs) under the
//                                          box's control, state and words over
//                                          a stand-in browser of one page, t1,
//                                          in view, told by its relay a hold
//                                          of epoch 1, a confirm opening that
//                                          nothing else listens for, a file
//                                          chooser, a hold of epoch 2 before
//                                          epoch 1's ended, and a release:
//                                          after each, what was done to the
//                                          confirm, the hold's epoch, the
//                                          dialogs' types, the file chooser
//                                          and how many listen for one on t1
//   {"op":"dialog_asked"}                  the control over a stand-in browser
//                                          as hold_over's, its page t1 opening
//                                          an alert before any hold and a
//                                          confirm during one of epoch 1: the
//                                          tab of each dialog it told its
//                                          view's screen of, what was done to
//                                          each dialog, and the dialogs listed
//   {"op":"input","call":C,"args":A}       C "new" makes a person's input
//                                          (input.mjs) on the probe's clock
//                                          under the box's control bounds,
//                                          A[0]'s over them, over a stand-in
//                                          page t1 in view of boot
//                                          0123456789abcdef, every frame named
//                                          one of t1 at 1280 by 800, a select
//                                          s1 offered on it and an alert d1 its
//                                          dialog events answer, closing any
//                                          dialog open; "batch" [J, B]
//                                          hands it job J's batch B, a tab
//                                          event's see logged as a call; "held"
//                                          [J, E, P] sets the hold it reads,
//                                          none without J, its end or another
//                                          epoch's letting go as the control's
//                                          does; "view" [F] puts t1 in view
//                                          with F's fields over it, none for
//                                          null, a press on it left of 100
//                                          landing on a popup select in a frame
//                                          of another process where F has
//                                          framed, offered (its read and that
//                                          frame's session's detach each a call
//                                          on the page), past 200 on the page's
//                                          own content, and past 400 on what
//                                          holds it back until its release;
//                                          "frame" [F] sets F's fields
//                                          over every frame; "dialog" [D] has a
//                                          dialog open on t1 or not, its page
//                                          alone named open; "found"
//                                          [F...] has the guard's checks find
//                                          each F in turn, the last for the
//                                          rest, each check a call "check" on
//                                          the page, the person's words
//                                          guard.mjs's own; "launched" a
//                                          relaunch; "stall" [O] leaves each
//                                          later call on the page, or those of
//                                          the kinds O lists, to "apply_done";
//                                          and "advance" [N] moves the clock:
//                                          what it answered, the records it
//                                          sent, each call on the page, each
//                                          batch it told the screen drew, each
//                                          event's word to the prompts that it
//                                          touched the page, true where it
//                                          closes a popup, every log entry so
//                                          far, and what it told the guard,
//                                          beside each "back", "forward" and
//                                          "reload" of the page as it began:
//                                          "tab", "leaving", a page a Tab was
//                                          sent, "resting", "ended", "over",
//                                          that a Tab's keys were sent, "left",
//                                          a check's answer waited for no
//                                          longer, "a press"
//                                          or "a release", with " on the page"
//                                          or " on a frame" where it knew
//                                          (told)
//   {"op":"input_lists"}                   every kind of event, and each
//                                          closed list's values, the input
//                                          reads a batch's events against,
//                                          and its reasons (REASONS)
//   {"op":"classify","facts":F}            the guard's class (guard.mjs) of a
//                                          field that says F of itself in its
//                                          frame's world, whether its
//                                          segments take typed digits as keys,
//                                          whether it takes inserted text, and
//                                          its picker
//   {"op":"focused"}                       the guard's finding on the page in
//                                          view of the supervisor the
//                                          supervise op runs with "control":
//                                          its class, whether it is typed key
//                                          by key, whether it takes inserted
//                                          text, its picker, an unknown
//                                          field's or a document's id; null
//                                          with no page in view
//   {"op":"sessionless"}                   the page in view of that supervisor
//                                          holds no DevTools session of the
//                                          helper's from now on, as the
//                                          registry leaves a page whose
//                                          session failed to open, the one
//                                          opened or opening let go: its tab
//   {"op":"framed","url":U,"gone":G}       answer once a frame of the page in
//                                          view of that supervisor is at U, or
//                                          with G true once none is, as
//                                          Playwright tells the page, and the
//                                          browser has it there too
//   {"op":"asking","url":U,"past":N}       answer once that supervisor's guard
//                                          began more than N checks, and the
//                                          last is over, or waits while the
//                                          page in view's frame at U has a
//                                          question to answer; with no N, at
//                                          once: how many began (begun), and
//                                          whether the last is over (over)
//   {"op":"keep_finding"}                  keep the guard's next finding, once
//                                          made, from what asked for it until
//                                          give_finding
//   {"op":"give_finding"}                  give it
//   {"op":"focus_passes"}                  what the guard finds on stand-in
//                                          pages whose frames each have a
//                                          process of their own, and how often
//                                          it asked each: a Tab on its way
//                                          through two frames into a password
//                                          field of a third (through), or
//                                          through one and one inside it into
//                                          a third's (nested), or into one
//                                          that came to the page after it was
//                                          asked twice (late); nothing on its
//                                          way, checked before a Tab the page
//                                          keeps, after it and again (still);
//                                          a Tab that ran off the page's end,
//                                          which lost the focus until brought
//                                          to the front (ended), or for good
//                                          before the Tab, checked as still is
//                                          (adrift);
//                                          and, after a Tab, one frame drawn
//                                          in its page's process (shared), or
//                                          whose session does not open
//                                          (unopened) or answers errors
//                                          (erring), or two whose sessions end
//                                          one after the other as each goes,
//                                          told once the page answers (gone),
//                                          or goes on to another process
//                                          (moved), with what each logged, ""
//                                          the class of a check that threw
//                                          (failing)
//   {"op":"focus_beside"}                  what the guard finds on a stand-in
//                                          page beside a frame that hangs
//                                          (silent) or answers errors
//                                          (failing), by where the page says
//                                          its focus is and what was sent it
//                                          (found): the first check's class,
//                                          "waits" or "refused" (first), how
//                                          often it brought the page to the
//                                          front (fronted), ten for another
//                                          tab, and paused for the frame
//                                          (pauses), how often the next
//                                          paused (again), and the class once
//                                          the frame says it has the focus
//                                          (then); beside none that hangs, the
//                                          finding where no document has the
//                                          focus and each frame names a field,
//                                          by its type, or the page takes it
//                                          (nobody), and what gave the page the
//                                          focus before (gave); the class of a
//                                          second key once the frame a press
//                                          landed in has the focus, the first
//                                          still waiting (entered_late); how
//                                          often a check brought the page to
//                                          the front once A answered, by what
//                                          became of it meanwhile (stopped);
//                                          and by check of one key after
//                                          another, its class and how often
//                                          each process was asked (keys)
//   {"op":"tab_keys","n":N,"settled":E,    press Tab N times on the page in
//    "sent":B}                             view, as the model's tools do, the
//                                          guard told of none, once the
//                                          supervisor logged that the hold of
//                                          epoch E settled; with sent all at
//                                          once, answered as the browser took
//                                          them, whether or not the page did
//   {"op":"field_ids","next":N}            the guard's ids (guard.mjs) of
//                                          fields a, b and a again from N,
//                                          beside a registry of boot
//                                          00000000000000f0 that draws
//                                          00000000000000a1 next, the boot
//                                          after them, and its finding on a
//                                          page whose every DevTools call
//                                          fails, with how many descents it
//                                          tried and what it logged
//   {"op":"field_documents"}               by way the guard may find what is
//                                          focused, the ids a guard of its own
//                                          names it by on a stand-in page:
//                                          read twice, once Playwright told
//                                          the page a frame of it navigated,
//                                          once it told one was taken away,
//                                          once the frames the session shows
//                                          hold another loader's document, and
//                                          once another of that same loader's
//   {"op":"field_words"}                   whether a person's word on f1,
//                                          said for job J's epoch 1, holds for
//                                          that hold, for epoch 2, and once
//                                          the registry draws a new boot
// Each screen op answers what the screen did so far, in order, each by the
// probe's own word for it, so a case spells no DevTools method: a session
// told metrics, captured (a capture), started {params} (the screencast),
// stopped, stop_answered (the session's answer to it), or chromium_ack
// {session_id}, each with its page's tab; forwarded {the frame's header, its
// bytes and their sha256}; logged {log}; and the rejections nobody handled in
// the probe. The live and relay_closed ops answer alike of the live view's
// screen, whose frames go to the relay dialled on relay.sock rather than
// here, and which that relay tells its watch, acknowledgements and end: of
// the ops after screen only the cdp ones reach it, and advance answers of it
// too.
// A fault X is {method, errno, after, times, kill, uid, kill_holder,
// kill_reading, blank_reading, hold}: every call of the file system's method
// after the first `after`, or with times only that many, throws the error
// Node gives for errno, a name; with kill the first such call kills the
// probe, as SIGKILL would a box's helper part way; with uid it answers its
// stat with that uid; with kill_holder it reads the link, kills the group of
// the Chromium it names on its profile, and answers once that browser is gone
// and Playwright has said so, as a browser that dies while its launch is
// read; with kill_reading a read of a browser's command line does that to the
// browser, and answers what it read less --no-sandbox, as a sandboxed browser
// that dies as its command line is read; with blank_reading such a read
// answers nothing, as the kernel does once a browser's main thread exits;
// with hold it waits for the release op, then runs as itself.
// A supervisor's answers carry its state, every event it and the edit op's
// connection logged, in order, the line it reported to ensure, if any, and
// every call "record" recorded.
// A command that throws anything else answers {"op":"error","message":M}.

import { createHash } from "node:crypto"
import dc from "node:diagnostics_channel"
import { EventEmitter } from "node:events"
import fs from "node:fs"
import fsp from "node:fs/promises"
import { constants } from "node:os"
import path from "node:path"
import { createInterface } from "node:readline"
import { pathToFileURL } from "node:url"
import { getSystemErrorName } from "node:util"

const folder = process.argv[2]
const module = (name) => import(pathToFileURL(path.join(folder, name)).href)
const { ENTRY_MAX, PRINTS, WORD_MAX, carries, describe, gone, readConfig, realClock, running, signal, Withheld } =
  await module("common.mjs")
const tree = await module("tree.mjs")
const chromium = await module("chromium.mjs")
const { holdFolder, takeLock } = await module("ensure.mjs")
const { supervise } = await module("supervise.mjs")
const { fence } = await module("fence.mjs")
const { Edits, ModelTransport, mcpConfig } = await module("serve.mjs")
const cdp = await module("cdp.mjs")
const { jpegSize } = await module("jpeg.mjs")
const { States } = await module("state.mjs")
const { Pages, tabsListed } = await module("pages.mjs")
const { Screen } = await module("screen.mjs")
const { attachment: liveView } = await module("live.mjs")
const { Relay, errorCode } = await module("relay.mjs")
const { dialer } = await module("dial.mjs")
const { record: recordOf } = await module("frames.mjs")
const { Hold } = await module("hold.mjs")
const { Prompts } = await module("prompts.mjs")
const input = await module("input.mjs")
const guard = await module("guard.mjs")
const { control } = await module("control.mjs")

const answer = (fields) => process.stdout.write(JSON.stringify(fields) + "\n")

// sha256 is bytes' SHA-256 in hex, by which a case tells the pictures a
// screen sent apart.
const sha256 = (bytes) => createHash("sha256").update(bytes).digest("hex")

// errorOf is the error Node gives for errno, a name: its negative number, and
// as its code libuv's name for it, which for EDQUOT is none
// (getSystemErrorName answers "Unknown system error -122" on Linux).
function errorOf(name, where) {
  const errno = -constants.errno[name]
  if (!Number.isInteger(errno)) throw new Error(`${name} is no errno this platform names`)
  const code = getSystemErrorName(errno)
  return Object.assign(new Error(`${code}: the probe's ${name} in ${where}`), { code, errno })
}

// HOLDER_GONE_MS bounds a kill_holder's or a kill_reading's wait for the
// browser it killed, which goes in milliseconds.
const HOLDER_GONE_MS = 30_000

// held is what a hold fault's calls wait for, until the release op settles it.
let release
const held = new Promise((resolve) => {
  release = resolve
})

// faulty is the file system with method failing as fail says, every call
// after the first fail.after, or fail.times of them; none fails with no fail.
function faulty(fail) {
  if (fail == null) return fsp
  const after = fail.after ?? 0
  const throws =
    !fail.kill && fail.uid === undefined && !fail.kill_holder && !fail.kill_reading && !fail.blank_reading && !fail.hold
  if (throws) errorOf(fail.errno, fail.method)
  let calls = 0
  return new Proxy(fsp, {
    get(target, method) {
      const real = target[method]
      if (method !== fail.method) return real
      return async (...args) => {
        const call = calls++
        if (call < after || (fail.times !== undefined && call >= after + fail.times)) return real.apply(target, args)
        if (fail.hold) {
          await held
          return real.apply(target, args)
        }
        if (fail.kill) process.kill(process.pid, "SIGKILL")
        if (fail.uid !== undefined) {
          const st = await real.apply(target, args)
          return Object.assign(Object.create(Object.getPrototypeOf(st)), st, { uid: fail.uid })
        }
        if (fail.kill_holder) return killHolder(await real.apply(target, args), args[0])
        if (fail.kill_reading) return killReading(String(args[0]), await real.apply(target, args))
        if (fail.blank_reading) return blankReading(String(args[0]), await real.apply(target, args))
        throw errorOf(fail.errno, method)
      }
    },
  })
}

// launched is the browser context the probe's supervisor launched last, as
// watchLaunches keeps it.
let launched

// watchLaunches keeps each context the supervisor of the launch in file
// launches in launched: its tree's chromium is the one the supervisor loads,
// one instance by the require cache, so a wrapper set on it here is the one
// the supervisor calls.
async function watchLaunches(file) {
  const { core } = tree.load(JSON.parse(await fsp.readFile(file, "utf8")).tree)
  const launch = core.chromium.launchPersistentContext
  core.chromium.launchPersistentContext = async function (...args) {
    launched = await launch.apply(this, args)
    return launched
  }
}

// killBrowser kills the group pid leads, and answers once the process has
// gone and the browser last launched has said it disconnected, so whatever
// Playwright tells of the death has been told.
async function killBrowser(pid) {
  const browser = launched?.browser()
  const told = browser?.isConnected() ? new Promise((resolve) => browser.once("disconnected", resolve)) : undefined
  signal(pid, "SIGKILL", true)
  await gone(pid, HOLDER_GONE_MS, realClock)
  await told
}

// killHolder kills the Chromium the SingletonLock at link names, target, where
// that is a process on link's profile (killBrowser), and answers target.
async function killHolder(target, link) {
  const pid = Number(target.slice(target.lastIndexOf("-") + 1))
  if (carries(await running(pid), `--user-data-dir=${path.dirname(link)}`)) await killBrowser(pid)
  return target
}

// killReading kills the browser whose command line it read at file, body,
// where that is a process on a profile (killBrowser), and answers body less
// --no-sandbox, the command line of a browser its own sandbox holds; anything
// else it read it answers as it is.
async function killReading(file, body) {
  const m = /^\/proc\/([0-9]+)\/cmdline$/.exec(file)
  if (m === null || !String(body).includes("--user-data-dir=")) return body
  await killBrowser(Number(m[1]))
  return String(body).replace(/[\0 ]--no-sandbox(?=[\0 ]|$)/g, "")
}

// blankReading answers nothing for the command line of a process on a
// profile it read at file, body, as the kernel answers once that browser's
// main thread exits; anything else it read it answers as it is.
function blankReading(file, body) {
  const browser = /^\/proc\/[0-9]+\/cmdline$/.test(file) && String(body).includes("--user-data-dir=")
  return browser ? "" : body
}

// clock is the probe's own: time moves only when a case advances it, and
// then every timer due runs, in order.
const clock = (() => {
  let now = Date.now()
  let seq = 0
  const timers = []
  return {
    now: () => now,
    setTimeout: (f, ms) => {
      const t = { at: now + Math.max(0, ms), f, seq: seq++ }
      timers.push(t)
      return t
    },
    clearTimeout: (t) => {
      const i = timers.indexOf(t)
      if (i >= 0) timers.splice(i, 1)
    },
    // nextAt is when the earliest timer is due, or undefined with none.
    nextAt() {
      return timers.length === 0 ? undefined : Math.min(...timers.map((t) => t.at))
    },
    advance(ms) {
      const to = now + ms
      for (;;) {
        timers.sort((a, b) => a.at - b.at || a.seq - b.seq)
        if (timers.length === 0 || timers[0].at > to) break
        const t = timers.shift()
        now = t.at
        t.f()
      }
      now = to
    },
  }
})()

// files is a reader of fixed texts, as sandboxCause takes one.
const files = (texts = {}) => async (file) => (Object.hasOwn(texts, file) ? String(texts[file]).trim() : undefined)

// refused is a Withheld's answer.
const refused = (err) => ({ reason: err.reason, cause: err.cause, detail: err.detail })

// BODY is what a document's body says of itself, the element it names where
// nothing in it is focused.
const BODY = { tag: "body", rest: true }

// turning is a clock whose every wait is over once all else at hand is done,
// for what stand-ins that answer at once are asked.
const turning = { setTimeout: (fn) => setImmediate(fn), clearTimeout: clearImmediate, now: () => 0 }

let supervisor
let edits
// holding is the hold op's hold, with every cut it asked, end it told and
// entry it logged; controlling is the control op's control, and inputting the
// input op's input, likewise; attachedControl is the control the "control"
// attachment composed into the supervise op's live view.
let holding
let controlling
let inputting
let attachedControl
// asks is each frame the attached control's guard asked where the focus is
// and has no answer from, one entry an ask, looks the asking ops that wait on
// it, begun how many checks that guard began, over the last that is over, and
// keeping what keeps its next finding, {given, give}, a promise and what settles
// it.
const asks = []
const looks = new Set()
let begun = 0
let over = 0
let keeping
// gateSays is what the edit op's stand-in gate answers its next call, gatedOf
// each call it was asked of, flights each count of the calls in flight the
// probe's edits told it, and flownOf the place in gatedOf of each told answered,
// and whether it failed.
let gateSays
const gatedOf = []
const flownOf = []
let ownCall
const flights = []
const tabsTold = [] // each tab move the probe's edits told onTabs
const ownAnswers = [] // each answer of an own call of the probe's edits
const events = []
const reports = []
const logged = new Set() // each called with every event as it is logged
const attached = [] // each call "record" was told, as it recorded it
const recorded = new Set() // each called with every call as it is recorded

// record is a call "record" was told.
function record(call) {
  attached.push(call)
  for (const listener of recorded) listener(call)
}

// looking is how each look the "looks" attachment began fails, in turn.
const looking = []

// texts is an answer's text items, joined by newlines.
const texts = (answer) =>
  (Array.isArray(answer?.content) ? answer.content : []).map((item) => item?.text ?? "").join("\n")

// closed records a close of an attachment to s, as s shows then.
const closed = (s) => () =>
  record({ hook: "close", state: s.state, socket: fs.existsSync(s.launch.sockets.browser) })

// attachments are the stand-ins the supervise op attaches, by name; each
// hook a recording one is told is recorded, with what the supervisor showed
// then.
const attachments = {
  record: {
    attach(s) {
      record({ hook: "attach", state: s.state, socket: fs.existsSync(s.launch.sockets.browser), boot: s.boot })
      return {
        onLaunched: (context) =>
          record({ hook: "launched", current: context === s.current?.context, pages: context.pages().length }),
        onState: (state) => record({ hook: "state", state }),
        onModel: (job) => record({ hook: "model", job: job ?? null }),
        onTabs: (job, action, answer) => record({ hook: "tabs", job, action, text: texts(answer) }),
        close: closed(s),
      }
    },
  },
  fail: {
    attach() {
      throw new Error("an attachment that fails to attach")
    },
  },
  fail_hooks: {
    attach() {
      const throws = () => {
        throw new Error("a hook that throws")
      }
      const rejects = () => Promise.reject(new Error("a hook that rejects"))
      return { onLaunched: throws, onState: rejects, onModel: throws, onTabs: rejects, close: throws }
    },
  },
  gate_throws: {
    attach() {
      const throws = (...told) => {
        throw new Error(`told of ${told.find((of) => of?.tool)?.tool}`)
      }
      return { gate: throws, onFlight: throws }
    },
  },
  looks: {
    attach: () => ({
      onFlight(job, n, call) {
        if (call?.tool !== "browser_press_key") return undefined
        record({ hook: "look", text: call.args.key })
        return new Promise((_, reject) => looking.push(reject))
      },
    }),
  },
  stop: {
    attach(s) {
      void s.stop()
      return { close: closed(s) }
    },
  },
  hold: {
    async attach() {
      await held
      return undefined
    },
  },
  live: {
    attach: (s) => liveView().attach(s),
  },
  control: {
    attach: (s) =>
      liveView({
        control: (supervisor, view) => {
          attachedControl = control(supervisor, view)
          const { guard: g } = attachedControl
          const ask = g.ask.bind(g)
          const check = g.check.bind(g)
          const tell = () => {
            for (const look of [...looks]) look()
          }
          g.ask = async (record, kept, frame, wait) => {
            asks.push(frame)
            tell()
            try {
              return await ask(record, kept, frame, wait)
            } finally {
              asks.splice(asks.indexOf(frame), 1)
            }
          }
          g.check = async (...args) => {
            const turn = ++begun
            let finding
            try {
              finding = await check(...args)
            } finally {
              over = Math.max(over, turn)
              tell()
            }
            await keeping?.given
            return finding
          }
          return attachedControl
        },
      }).attach(s),
  },
}

// listed is a server's answer to tools/list under config, over a transport of
// the probe's own, with nothing between them: no browser, which tools/list
// never reaches.
async function listed(createConnection, config) {
  const server = await createConnection(config)
  const answers = new Map()
  const transport = {
    start: async () => {},
    send: async (m) => answers.get(m.id)?.(m),
    close: async () => {},
  }
  const ask = (id, method, params) =>
    new Promise((resolve) => {
      answers.set(id, resolve)
      transport.onmessage({ jsonrpc: "2.0", id, method, params })
    })
  await server.connect(transport)
  await ask(1, "initialize", { protocolVersion: "2025-11-25", capabilities: {}, clientInfo: { name: "probe", version: "1" } })
  transport.onmessage({ jsonrpc: "2.0", method: "notifications/initialized" })
  const answer = await ask(2, "tools/list", {})
  await server.close()
  return answer.result.tools
}

// cutBeforePinned is the sdk_cut op: a model connection's edits before a
// server of the SDK the installed tree at dir builds its server on, over a
// transport of the probe's own, the server's one handler the probe's, each
// call running until its gate opens. Call 2 is cut off with text while it
// runs, its gate opened once the cut's cancel has reached the server, and
// call 3 follows: {toModel, events}, each line toward the model and every
// event the edits logged, a late answer they drop among them.
async function cutBeforePinned(dir, text) {
  const { Server, CallToolRequestSchema } = tree.load(dir).require("playwright-core/lib/utilsBundle")
  const server = new Server({ name: "probe", version: "1" }, { capabilities: { tools: {} } })
  const runs = new Map()
  server.setRequestHandler(CallToolRequestSchema, (request, extra) => {
    const run = gate()
    runs.set(extra.requestId, run)
    return run.opened.then(() => ({ content: [{ type: "text", text: `call ${extra.requestId} ran` }] }))
  })
  const toModel = []
  const logged = []
  const edits = new Edits({ log: (kind, fields = {}) => logged.push({ kind, ...fields }) })
  const transport = { start: async () => {}, close: async () => {} }
  const hand = (out) => {
    toModel.push(...out.toModel)
    for (const m of out.toServer) transport.onmessage(m)
  }
  transport.send = async (m) => hand(edits.fromServer(m))
  await server.connect(transport)
  const call = (id) => ({ jsonrpc: "2.0", id, method: "tools/call", params: { name: "browser_snapshot", arguments: {} } })
  hand(edits.fromModel({ jsonrpc: "2.0", id: 1, method: "initialize",
    params: { protocolVersion: "2025-11-25", capabilities: {}, clientInfo: { name: "probe", version: "1" } } }))
  hand(edits.fromModel({ jsonrpc: "2.0", method: "notifications/initialized" }))
  hand(edits.fromModel(call(2)))
  await settledChains()
  hand(edits.cut(text))
  await settledChains()
  runs.get(2)?.open()
  await settledChains()
  hand(edits.fromModel(call(3)))
  await settledChains()
  runs.get(3)?.open()
  await settledChains()
  await server.close()
  return { toModel, events: logged }
}

// settled answers once the supervisor's state is one of states.
function settled(states) {
  return new Promise((resolve) => {
    const listener = (state) => {
      if (!states.includes(state)) return
      supervisor.listeners.delete(listener)
      resolve(state)
    }
    supervisor.listeners.add(listener)
  })
}

// supervised is a supervisor's answer, whose parts the op table's paragraph
// on a supervisor's answers names.
const supervised = () => ({ state: supervisor?.state ?? "starting", events, reports, attached })

// gate is a promise and the function that settles it.
function gate() {
  let open
  const opened = new Promise((resolve) => {
    open = resolve
  })
  return { opened, open }
}

// paced is the file system of one of the takeover op's lock steps, each call
// run through hooks: before(call) is awaited ahead of it and after(call,
// done) runs once it has settled, done {got}, its answer, or undefined where
// it threw. A call is {method, file, judged}: file is its path's base name,
// and judged whether the step had read the lock before it, and so judged it.
function paced(hooks) {
  let judged = false
  return new Proxy(fsp, {
    get(target, method) {
      const real = target[method]
      if (typeof real !== "function") return real
      return async (...args) => {
        const call = { method, file: path.basename(String(args[0])), judged }
        await hooks.before(call)
        let done
        try {
          done = { got: await real.apply(target, args) }
          return done.got
        } finally {
          if (method === "readFile" && call.file === "ensure.lock") judged = true
          hooks.after(call, done)
        }
      }
    },
  })
}

// takeovers are the takeover op's two lock steps in folder, ordered by gates
// as its line says, and answer {steps, readHolder}: each step's promise, by
// name, and for each a gate it opens once it has read a live holder's lock,
// the other's, which it waits on.
function takeovers(folder, config, planted) {
  const g = { bNext: gate(), cNext: gate(), bTook: gate(), B: gate(), C: gate() }
  const live = (holder) => holder.pid === process.pid
  const step = (name) => {
    let next = false
    return paced({
      async before(call) {
        if (name === "C" && call.judged && !next) await g.bNext.opened
        if (call.method === "rm" && call.file === "ensure.lock") await (name === "B" ? g.cNext : g.bTook).opened
      },
      after(call, done) {
        if (call.judged && !next) {
          next = true
          g[name === "B" ? "bNext" : "cNext"].open()
        }
        if (name === "B" && call.method === "writeFile" && call.file === "ensure.lock" && done !== undefined) {
          g.bTook.open()
        }
        if (call.method === "readFile" && call.file === "ensure.lock" && done !== undefined && done.got !== planted) {
          g[name].open()
        }
      },
    })
  }
  const steps = {}
  for (const name of ["B", "C"]) steps[name] = takeLock(folder, config, { clock, io: step(name), live })
  return { steps, readHolder: { B: g.B, C: g.C } }
}

// unhandled counts the rejections nobody handled in the probe, from the
// first screen or live op on, each of which calls countUnhandled.
let unhandled = 0
let countingUnhandled = false

function countUnhandled() {
  if (countingUnhandled) return
  countingUnhandled = true
  process.on("unhandledRejection", () => {
    unhandled += 1
  })
}

// session is the DevTools session the probe plays for page tab: each call
// recorded with its tab and answered as the browser would, failing where a
// case says, and each event the case raises handed to its listeners. Its
// target is named by its tab, untitled, and it detaches at once. Its page
// is its viewport at its scale, at the top; its captures answer its shots
// in turn, the last of them every later one; each start of its screencast
// is answered, then followed by a frame of its page, start1, start2 and on,
// as Chromium's every start is, of what the last capture showed or of cast
// where a case set one, stamped as drawn then and coming castLate ms on;
// while stops or captures are held it answers none of them; and a capture
// asked while it hangs is never answered.
class Session {
  constructor(tab, shot, viewport) {
    this.tab = tab
    this.shots = [shot]
    this.page = shot
    this.cast = undefined
    this.castLate = 0
    this.starts = 0
    this.viewport = viewport
    this.scale = 1
    this.listeners = new Map()
    this.failing = false
    this.hanging = false
  }
  async send(method, params) {
    const told = {
      "Page.getLayoutMetrics": () => ({ kind: "metrics" }),
      "Page.captureScreenshot": () => ({ kind: "captured", params }),
      "Page.startScreencast": () => ({ kind: "started", params }),
      "Page.stopScreencast": () => ({ kind: "stopped" }),
      "Page.screencastFrameAck": () => ({ kind: "chromium_ack", session_id: params.sessionId }),
    }[method]
    screened.push({ ...(told?.() ?? { kind: "called", method }), tab: this.tab, at: clock.now() })
    if (method === "Page.stopScreencast") {
      await stopsHeld?.promise
      screened.push({ kind: "stop_answered", tab: this.tab, at: clock.now() })
    }
    if (this.failing === true || this.failing > 0) {
      if (this.failing !== true) this.failing -= 1
      throw new Error(`the probe fails ${method}`)
    }
    if (method === "Page.captureScreenshot" && this.hanging) return new Promise(() => {})
    if (method === "Target.getTargetInfo") return { targetInfo: { targetId: this.tab, type: "page", title: "" } }
    if (method === "Page.getLayoutMetrics") {
      const viewport = { pageX: 0, pageY: 0, clientWidth: this.viewport.width, clientHeight: this.viewport.height }
      return {
        cssLayoutViewport: viewport,
        cssVisualViewport: { ...viewport, offsetX: 0, offsetY: 0, scale: this.scale, zoom: 1 },
      }
    }
    if (method === "Page.captureScreenshot") {
      await capturesHeld?.promise
      this.page = this.shots.length > 1 ? this.shots.shift() : this.shots[0]
      return { data: this.page }
    }
    if (method === "Page.startScreencast") {
      this.starts += 1
      const metadata = { deviceWidth: this.viewport.width, deviceHeight: this.viewport.height, offsetTop: 0,
        pageScaleFactor: this.scale, timestamp: clock.now() / 1000 }
      const frame = { data: this.cast ?? this.page, metadata, sessionId: `start${this.starts}` }
      const come = () => this.emit("Page.screencastFrame", frame)
      if (this.castLate > 0) clock.setTimeout(come, this.castLate)
      else setImmediate(come)
    }
    return {}
  }
  on(event, f) {
    this.listeners.set(event, [...(this.listeners.get(event) ?? []), f])
  }
  off(event, f) {
    this.listeners.set(event, (this.listeners.get(event) ?? []).filter((g) => g !== f))
  }
  emit(event, params) {
    for (const f of this.listeners.get(event) ?? []) f(params)
  }
  async detach() {}
}

// stopsHeld, while a case holds them, keeps every session's answer to a stop
// of its screencast until the case lets them go.
let stopsHeld

// holdStops holds the sessions' answers to their stops, or with on false
// lets every one held go.
function holdStops(on) {
  if (on) {
    let open
    stopsHeld ??= { promise: new Promise((resolve) => (open = resolve)), open }
    return
  }
  stopsHeld?.open()
  stopsHeld = undefined
}

// capturesHeld, while a case holds them, keeps every session's answer to a
// capture until the case lets them go: a capture asked before a batch of a
// person's input applied and answered after it.
let capturesHeld

// holdCaptures holds the sessions' answers to their captures, or with on
// false lets every one held go.
function holdCaptures(on) {
  if (on) {
    let open
    capturesHeld ??= { promise: new Promise((resolve) => (open = resolve)), open }
    return
  }
  capturesHeld?.open()
  capturesHeld = undefined
}

// screened is everything the probe's screen, or the live op's, did, in
// order; screen is the probe's; staged every page it was shown, by tab, each
// on its session, opened at its first show with opening's shot and viewport;
// and stage the page in view.
const screened = []
let screen
const staged = new Map()
let opening
let stage

// stageOf is page tab, opened at its first asking: its page, which only a
// dialog it opens names, and its session.
const stageOf = (tab) => {
  if (!staged.has(tab)) {
    staged.set(tab, { id: tab, page: {}, session: new Session(tab, opening.shot, opening.viewport) })
  }
  return staged.get(tab)
}

// screenLog logs into screened, as the screen's log and the live view's.
const screenLog = (kind, fields = {}) => screened.push({ kind: "logged", log: kind, ...fields, at: clock.now() })

// contextOf is the browser context the live op tells its view was launched,
// in Playwright's stead: the one context of a browser at version, holding one
// page whose session is session. Its title reads find no page, and nothing
// opens, closes or loads, so it raises no event.
function contextOf(session, version) {
  const quiet = { on() {}, off() {} }
  const browser = {
    ...quiet,
    version: () => version,
    contexts: () => [context],
    newBrowserCDPSession: async () => ({ send: async () => ({ targetInfos: [] }), detach: async () => {} }),
  }
  const page = { ...quiet, context: () => context, url: () => "about:blank" }
  const context = { ...quiet, browser: () => browser, pages: () => [page], newCDPSession: async () => session }
  return context
}

// relayConns are the connections made to the live view's relay.sock and not
// yet closed, as Node's channel of a server's connections tells them, the
// view keeping its server to itself; relayConnsClosed is what awaits the last
// one's close, and an await resumes only once every listener of that close
// has run, the live view's among them.
const relayConns = new Set()
const relayConnsClosed = []

// keepRelayConns keeps relayConns for the server listening on socket.
function keepRelayConns(socket) {
  dc.subscribe("net.server.socket", ({ socket: conn }) => {
    if (conn.server?.address() !== socket) return
    relayConns.add(conn)
    conn.on("close", () => {
      relayConns.delete(conn)
      if (relayConns.size === 0) for (const closed of relayConnsClosed.splice(0)) closed()
    })
  })
}

// turn answers once the promises of the moment have run.
const turn = () => new Promise((resolve) => setImmediate(resolve))

// settledChains answers once chains of promises have run, however many turns
// they take: a relay's, or the screen's with the frames its session sends
// after a turn.
const settledChains = async () => {
  for (let i = 0; i < 20; i++) await turn()
}

// untilDone runs a relay on the probe's clock until done says it is, each
// timer at exactly its time once every promise before it has settled.
async function untilDone(done) {
  for (let step = 0; step < 400; step++) {
    await settledChains()
    if (done()) return
    const next = clock.nextAt()
    if (next === undefined) return
    clock.advance(next - clock.now())
  }
}

// screenAnswer is what the screen did so far.
const screenAnswer = async () => {
  await settledChains()
  return { screen: screened, unhandled }
}

// relayAt is a relay on the probe's clock: its supervisor a stand-in that
// answers its hello and keeps what it writes in told, each {t, at}; request
// answers its requests, by verb; log is handed what it logs.
async function relayAt({ told, request, log = () => {}, ppid = () => 4242, exit = () => {}, frame = false }) {
  const config = await readConfig(folder)
  const link = () => {
    const sock = new EventEmitter()
    sock.destroyed = false
    sock.write = (bytes) => {
      const n = bytes.readUInt32BE(0)
      told.push({ t: JSON.parse(bytes.subarray(4, 4 + n).toString("utf8")).t, at: clock.now() })
      return true
    }
    const closed = () => {
      if (sock.destroyed) return
      sock.destroyed = true
      sock.emit("close")
    }
    sock.end = (done) => {
      closed()
      done?.()
    }
    sock.destroy = closed
    queueMicrotask(() => {
      sock.emit("connect")
      sock.emit("data", recordOf({ t: "hello", v: 1, helper: config.helper, boot: "0123456789abcdef", chromium: {} }))
      if (frame) sock.emit("data", recordOf(aFrame, Buffer.from([0xff, 0xd8, 0xff, 0xd9])))
    })
    return sock
  }
  const relay = new Relay({
    config,
    wiring: { url: "http://127.0.0.1:1/mcp/crewlet_rt1.probe/browser", job: "0a1b2c3d-0000-4000-8000-00000000000a" },
    socket: path.join(folder, "relay.sock"),
    io: {
      clock,
      log,
      exit,
      ppid,
      connect: link,
      request: (url, o) => request(new URL(url).pathname.split("/").pop(), o),
      random: Math.random,
    },
  })
  relay.start()
  await settledChains()
  return { relay, config }
}

// never is a request that never answers, whatever asks it to stop.
const never = () => new Promise(() => {})

// aState is a state the probe's relay posts, aCheckin a check-in, and aFrame
// a frame's header.
const aState = { v: 1, boot: "0123456789abcdef", rev: 1, running: "running", tabs: [] }
const aCheckin = { v: 1, job: "0a1b2c3d-0000-4000-8000-00000000000a", connected: true, since_ms: 1,
  supervisor: "answering" }
const aFrame = { t: "frame", v: 1, boot: "0123456789abcdef", seq: 1, tab: "t1", capture: "screencast", at_ms: 1,
  width: 1, height: 1, device_width: 1, device_height: 1, offset_top: 0, page_scale: 1 }

// standIn is a stand-in browser of one context and one page, which a stand-in
// registry numbers t1, holds in view where inView, and tells no observer of:
// all of either that what pages ask (prompts.mjs) and the control
// (control.mjs) read.
function standIn({ inView = false } = {}) {
  const frame = {}
  const page = Object.assign(new EventEmitter(), { mainFrame: () => frame })
  const ctx = Object.assign(new EventEmitter(), { pages: () => [page] })
  const browser = Object.assign(new EventEmitter(), { contexts: () => [ctx] })
  ctx.browser = () => browser
  const pages = {
    view: inView ? { page } : undefined,
    tabOf: (p) => (p === page ? "t1" : undefined),
    renew() {},
    observe() {},
    pin() {},
    unpin() {},
  }
  return { frame, page, ctx, pages }
}

// focusing is a stand-in DevTools session showing frames F0 to F<depth>, each
// holding the document of doc.loader numbered doc.node, whose element n,
// numbered n + 1 past it and focused in frame n's guard world or inside
// element n-1's closed root, is as node(n) describes it, none focused where
// node is undefined, saying tag of itself in that world: where tag is
// undefined, that read fails, as a call to a page going away does.
function focusing(doc, depth, node, tag) {
  const n = (id) => Number(String(id).slice(1))
  const answers = {
    "Page.getFrameTree": () => ({
      frameTree: {
        frame: { id: "F0", loaderId: doc.loader },
        childFrames: Array.from({ length: depth }, (_, i) => ({ frame: { id: `F${i + 1}`, loaderId: doc.loader } })),
      },
    }),
    "Page.createIsolatedWorld": ({ frameId }) => ({ executionContextId: n(frameId) }),
    "Runtime.evaluate": ({ contextId, expression }) => {
      if (expression === "document") return { result: { objectId: "document" } }
      if (expression === guard.FOCUSED) return { result: { value: [true, node !== undefined, node !== undefined] } }
      return { result: node === undefined ? {} : { objectId: `e${contextId}` } }
    },
    "DOM.describeNode": ({ objectId }) => {
      if (objectId === "document") return { node: { backendNodeId: doc.node } }
      return { node: { backendNodeId: doc.node + n(objectId) + 1, ...node(n(objectId)) } }
    },
    "DOM.resolveNode": ({ backendNodeId }) => ({ object: { objectId: `r${backendNodeId}` } }),
    "Runtime.callFunctionOn": ({ objectId, returnByValue }) => {
      if (returnByValue !== true) return { result: { objectId: `e${n(objectId) + 1}` } }
      if (tag === undefined) throw new Error("the probe's page went away")
      return { result: { value: { tag, has: true, focused: true } } }
    },
    "Runtime.releaseObjectGroup": () => ({}),
  }
  return {
    send: async (method, params = {}) => {
      if (!Object.hasOwn(answers, method)) throw new Error(`the probe's page answers no ${method}`)
      return answers[method](params)
    },
    detach: async () => {},
  }
}

// browserAt settles once the browser itself has page's frame at url, which
// Playwright and the page's server may hear of before it, a batch sent by then
// going unanswered. A frame drawn in its page's process is no target of the
// browser's, so its page's word is all there is.
async function browserAt(page, url) {
  const frame = page.frames().find((f) => f.url() === url)
  if (frame === undefined) return
  try {
    await (await page.context().newCDPSession(frame === page.mainFrame() ? page : frame)).detach()
  } catch (err) {
    if (String(err?.message).includes("part of the parent frame's session")) return
    throw err
  }
  console.error(`framed: waiting for the browser to have ${url}`)
  const session = await page.context().browser().newBrowserCDPSession()
  await new Promise((resolve, reject) => {
    const told = ({ targetInfo }) => targetInfo.url === url && resolve()
    for (const event of ["Target.targetCreated", "Target.targetInfoChanged"]) session.on(event, told)
    session.send("Target.setDiscoverTargets", { discover: true }).catch(reject)
  })
  await session.detach()
}

const commands = {
  async config_read() {
    try {
      await readConfig(folder)
      return { ok: true }
    } catch (err) {
      return { refused: err.message }
    }
  },
  cdp() {
    return { sends: cdp.SENDS, reads: cdp.READS }
  },
  async cdp_send({ method, params }) {
    const sent = []
    try {
      await cdp.send({ send: async (m, p) => sent.push({ method: m, params: p }) }, method, params)
      return { sent }
    } catch (err) {
      return { refused: err.message, off_table: err instanceof cdp.OffTable, sent }
    }
  },
  async jpeg_size({ jpeg_b64: jpeg }) {
    const config = await readConfig(folder)
    return { size: jpegSize(Buffer.from(jpeg, "base64"), config.frames.jpeg_header_bytes) ?? null }
  },
  tabs_listed({ answer }) {
    return { listed: tabsListed(answer) ?? null }
  },
  async state_make({ boot, running, tabs, fields, times = 1 }) {
    const config = await readConfig(folder)
    const states = new States(config.state, config.control)
    let doc
    for (let i = 0; i < times; i++) doc = states.make(boot, running, tabs, fields)
    return { doc, bytes: Buffer.byteLength(JSON.stringify(doc)) }
  },
  async state_reads({ length }) {
    const config = await readConfig(folder)
    const read = { message: 0, default: 0 }
    const words = "x".repeat(length)
    // counted is words as a page's, counting each code point read through
    // their iterator under key, and every one for any other read of the text.
    const counted = (key) =>
      Object.assign(new String(words), {
        *[Symbol.iterator]() {
          for (const point of words) {
            read[key] += 1
            yield point
          }
        },
        [Symbol.toPrimitive]() {
          read[key] = length
          return words
        },
      })
    const tab = { id: "t1", title: "", url: "https://example.com/", front: true, loading: false, crashed: false }
    const prompt = { id: "d1", tab: "t1", type: "prompt", message: counted("message"), default: counted("default") }
    const doc = new States(config.state, config.control).make("00000000000000c1", "running", [tab], {
      dialogs: [prompt],
    })
    return { listed: doc.dialogs[0], read }
  },
  tabs_overflow({ next, live }) {
    const logged = []
    const boots = ["00000000000000a1", "00000000000000b2"]
    const pages = new Pages({
      boot: "00000000000000f0",
      newBoot: () => boots.shift(),
      log: (kind, fields) => logged.push({ kind, ...fields }),
      onChange: () => {},
    })
    pages.next = next
    const before = pages.boot
    for (let i = 0; i < live; i++) pages.records.push({ id: pages.nextID() })
    const numbered = pages.records.map((r) => r.id)
    const added = pages.nextID()
    return { numbered, ids: pages.records.map((r) => r.id), added, boot_before: before, boot: pages.boot, logged }
  },
  async screen({ fps, shot_b64: shot, viewport = { width: 1280, height: 800 } }) {
    countUnhandled()
    const config = await readConfig(folder)
    opening = { shot, viewport }
    staged.clear()
    stage = stageOf("t1")
    screen = new Screen({
      clock,
      log: screenLog,
      frames: config.frames,
      records: config.control.records,
      boot: () => "0123456789abcdef",
      emit: (header, jpeg) =>
        screened.push({ kind: "forwarded", ...header, bytes: jpeg.length, sha256: sha256(jpeg), at: clock.now() }),
    })
    screen.show(stage)
    screen.watched({ on: true, fps })
    return screenAnswer()
  },
  show({ id }) {
    stage = stageOf(id)
    screen.show(stage)
    return screenAnswer()
  },
  cdp_shots({ shots_b64: shots, cast_b64: cast, cast_late_ms: late }) {
    stage.session.shots = [...shots]
    if (cast !== undefined) stage.session.cast = cast
    if (late !== undefined) stage.session.castLate = late
    return screenAnswer()
  },
  cdp_viewport({ width, height, scale }) {
    stage.session.viewport = { width, height }
    stage.session.scale = scale
    return screenAnswer()
  },
  cdp_hold({ on }) {
    holdStops(on)
    return screenAnswer()
  },
  cdp_hold_captures({ on }) {
    holdCaptures(on)
    return screenAnswer()
  },
  cdp_frame({ jpeg_b64: jpeg, metadata, session_id: sessionId }) {
    const drawn = { timestamp: clock.now() / 1000, ...metadata }
    stage.session.emit("Page.screencastFrame", { data: jpeg, metadata: drawn, sessionId })
    return screenAnswer()
  },
  cdp_resized({ times }) {
    for (let i = 0; i < times; i++) stage.session.emit("Page.frameResized", {})
    return screenAnswer()
  },
  cdp_hang({ on }) {
    stage.session.hanging = on
    return screenAnswer()
  },
  cdp_navigated({ sub }) {
    const frame = sub ? { id: "f2", parentId: stage.id, loaderId: "l2", url: "https://example.com/inner" }
      : { id: stage.id, loaderId: "l2", url: "https://example.com/" }
    stage.session.emit("Page.frameNavigated", { frame, type: "Navigation" })
    return screenAnswer()
  },
  frame_ack({ seq }) {
    screen.acked("0123456789abcdef", seq)
    return screenAnswer()
  },
  async batched({ epoch, seq, dispatched_ms, applied_ms }) {
    screen.batched({ epoch, seq, dispatched_ms, applied_ms })
    return { now: clock.now(), ...(await screenAnswer()) }
  },
  asked({ id }) {
    screen.asked(stageOf(id).page)
    return screenAnswer()
  },
  // sent is what the screen kept of each frame of boot it sent, by seq.
  sent({ boot, seqs }) {
    return { kept: seqs.map((seq) => screen.sent(boot, seq) ?? null) }
  },
  cdp_fail({ times }) {
    stage.session.failing = times ?? true
    return screenAnswer()
  },
  page_closed() {
    screen.show(undefined)
    return screenAnswer()
  },
  watch({ on, fps }) {
    screen.watched({ on, fps })
    return screenAnswer()
  },
  relay_gone() {
    screen.watched(undefined)
    return screenAnswer()
  },
  async live({ job, shot_b64: shot, viewport = { width: 1280, height: 800 } }) {
    countUnhandled()
    const config = await readConfig(folder)
    opening = { shot, viewport }
    staged.clear()
    stage = stageOf("t1")
    const socket = path.join(folder, "relay.sock")
    keepRelayConns(socket)
    const expected = config.chromium.expected_version
    const context = contextOf(stage.session, expected)
    // What the live view reads of a supervisor: its launch's fields as ensure
    // writes them from config.json, its browser the build the pin expects.
    const hooks = await liveView().attach({
      launch: {
        helper: config.helper,
        sandbox: config.sandbox,
        hello_ms: config.hello_ms,
        frames: config.frames,
        state: config.state,
        relay: { header_bytes: config.relay.header_bytes },
        control: config.control,
        sockets: { relay: socket },
        chromium: { build: "expected", version: expected },
      },
      clock,
      io: { log: screenLog },
      boot: "0123456789abcdef",
      state: "ready",
      current: { context },
    })
    hooks.onLaunched(context)
    hooks.onState("ready")
    hooks.onModel(job)
    return screenAnswer()
  },
  async relay_closed() {
    if (relayConns.size > 0) await new Promise((resolve) => relayConnsClosed.push(resolve))
    return screenAnswer()
  },
  async relay_retry({ verb: asked = "state", answers }) {
    const attempts = []
    const told = []
    let next = 0
    const { relay } = await relayAt({
      told,
      frame: asked === "frame",
      request: (verb) => {
        if (verb !== asked) return never()
        const a = answers[Math.min(next, answers.length - 1)]
        next += 1
        attempts.push({ at: clock.now(), status: a.status })
        const retryAfter = a.retry_after === undefined ? undefined : a.retry_after * 1000
        return Promise.resolve({ status: a.status, retryAfter, body: Buffer.from(JSON.stringify({ error: a.code ?? "" })) })
      },
    })
    const start = clock.now()
    if (asked === "state") relay.state.put(aState)
    await untilDone(() => attempts.length >= answers.length && (asked !== "frame" || told.some((m) => m.t === "frame_ack")))
    return { start, attempts, told }
  },
  async dial({ url }) {
    const config = await readConfig(folder)
    const d = dialer({ clock: realClock, bodyBytes: config.relay.body_bytes })
    try {
      const { status, hub, retryAfter } = await d.request(url, { method: "POST", bound: 10_000 })
      return { status, hub, retry_after_ms: retryAfter ?? null }
    } catch (err) {
      return { failed: String(err?.code ?? err) }
    } finally {
      d.close()
    }
  },
  error_code({ message, code, name }) {
    const err = new Error(message)
    if (code !== undefined) err.code = code
    if (name !== undefined) err.name = name
    return { error: errorCode(err) }
  },
  async relay_slot({ verb: asked = "state", answers, puts, until, hubs = [], named = true }) {
    const posts = []
    const logs = []
    let next = 0
    let polls = 0
    // serving is the hub a post reaches, as the bridge's routing finds the one
    // that serves: H's first until a poll answer names the next. Which hub a
    // post reaches is so the relay's doing, by when it posts, never the post's
    // place among the answers.
    let serving = hubs[0]?.hub ?? ""
    const { relay } = await relayAt({
      told: [],
      log: (kind, fields) => logs.push({ kind, ...fields }),
      request: (verb, o) => {
        if (verb === "poll" && polls < hubs.length) {
          const { hub, after } = hubs[polls]
          polls += 1
          const body = Buffer.from(JSON.stringify({ v: 1, hub, level: 0, watch: { on: false, fps: 2 } }))
          return new Promise((resolve) =>
            clock.setTimeout(() => {
              serving = hub
              resolve({ status: 200, body })
            }, after),
          )
        }
        if (verb !== asked) return never()
        const a = answers[Math.min(next, answers.length - 1)]
        next += 1
        const doc = JSON.parse(o.body.toString("utf8"))
        const rev = asked === "state" ? doc.rev : doc.since_ms
        const hub = serving
        posts.push({ at: clock.now(), rev, status: a.status, hub })
        const answer = {
          status: a.status,
          retryAfter: a.retry_after === undefined ? undefined : a.retry_after * 1000,
          hub: named && hub !== "" ? hub : undefined,
          body: Buffer.from(JSON.stringify({ error: a.code ?? "" })),
        }
        return new Promise((resolve) => clock.setTimeout(() => resolve(answer), a.after ?? 0))
      },
    })
    const start = clock.now()
    const slot = asked === "state" ? relay.state : relay.checkin
    const docOf = (rev) => (asked === "state" ? { ...aState, rev } : { ...aCheckin, since_ms: rev })
    for (const { at, rev } of puts) clock.setTimeout(() => slot.put(docOf(rev)), at)
    await untilDone(() => clock.now() >= start + until)
    return { posts: posts.map((p) => ({ ...p, at: p.at - start })), logs }
  },
  async relay_burst({ states }) {
    const posts = []
    const { relay } = await relayAt({
      told: [],
      request: (verb, o) => {
        if (verb !== "state") return never()
        posts.push({ at: clock.now(), rev: JSON.parse(o.body.toString("utf8")).rev })
        return Promise.resolve({ status: 204, body: Buffer.alloc(0) })
      },
    })
    for (let rev = 1; rev <= states; rev++) relay.state.put({ ...aState, rev })
    await untilDone(() => posts.at(-1)?.rev === states)
    return { posts }
  },
  async relay_term({ settle }) {
    const told = []
    let exited
    const abandoned = (verb, o) =>
      new Promise((resolve, reject) => o.signal.addEventListener("abort", () => reject(new Error("abandoned"))))
    const { relay, config } = await relayAt({
      told,
      request: settle ? abandoned : never,
      exit: (code) => {
        exited ??= { code, at: clock.now() }
      },
    })
    relay.state.put(aState)
    await settledChains()
    const term = clock.now()
    relay.leave("SIGTERM")
    await settledChains()
    clock.advance(config.relay.term_ms - 1)
    await settledChains()
    const early = exited ?? null
    clock.advance(1)
    await settledChains()
    return { term, early, exited: exited ?? null, told }
  },
  async relay_polls({ answers }) {
    let asked = 0
    let inFlight = 0
    let most = 0
    const held = []
    await relayAt({
      told: [],
      request: (verb) => {
        if (verb !== "poll") return never()
        asked += 1
        inFlight += 1
        most = Math.max(most, inFlight)
        const level = asked
        return new Promise((resolve) =>
          held.push(() => {
            inFlight -= 1
            const body = { v: 1, hub: "probe", level, watch: { on: false, fps: 2 } }
            resolve({ status: 200, body: Buffer.from(JSON.stringify(body)) })
          }),
        )
      },
    })
    for (let i = 0; i < answers; i++) {
      held.shift()?.()
      await settledChains()
    }
    return { asked, most }
  },
  async relay_parent() {
    const told = []
    let parent = 4242
    const { config } = await relayAt({ told, request: never, ppid: () => parent })
    clock.advance(3 * config.relay.parent_ms)
    await settledChains()
    const stayed = told.some((m) => m.t === "bye")
    parent = 1
    const gone = clock.now()
    clock.advance(2 * config.relay.parent_ms)
    await settledChains()
    return { stayed, gone, bye: told.find((m) => m.t === "bye")?.at ?? null }
  },
  async relay_hold({ answers, breaks, down, until, reports, outcomes = [] }) {
    const config = await readConfig(folder)
    const start = clock.now()
    const polls = []
    const records = []
    const posts = []
    let links = 0
    let current
    // connect is the stand-in supervisor's side of each link the relay
    // opens: each record kept whole, and the hello answered at once.
    const connect = () => {
      const link = ++links
      const sock = new EventEmitter()
      sock.destroyed = false
      sock.write = (bytes) => {
        const header = JSON.parse(bytes.subarray(4, 4 + bytes.readUInt32BE(0)).toString("utf8"))
        records.push({ ...header, link, at: clock.now() - start })
        return true
      }
      sock.destroy = () => {
        if (sock.destroyed) return
        sock.destroyed = true
        sock.emit("close")
      }
      sock.end = (done) => {
        sock.destroy()
        done?.()
      }
      const since = clock.now() - start
      const unanswered = (down ?? []).some(([from, to]) => since >= from && since < to)
      queueMicrotask(() => {
        if (unanswered) return sock.destroy()
        sock.emit("connect")
        sock.emit("data", recordOf({ t: "hello", v: 1, helper: config.helper, boot: "0123456789abcdef", chromium: {} }))
      })
      current = sock
      return sock
    }
    const request = (url, o) => {
      const u = new URL(url)
      if (u.pathname.split("/").pop() === "outcome") {
        const { status = 204, code = "" } = outcomes[posts.length] ?? {}
        posts.push({ at: clock.now() - start, body: JSON.parse(o.body.toString("utf8")) })
        return Promise.resolve({ status, body: Buffer.from(JSON.stringify({ error: code })) })
      }
      if (u.pathname.split("/").pop() !== "poll") return never()
      const turn = polls.length
      polls.push({ at: clock.now() - start, query: u.search.slice(1) })
      if (turn >= answers.length) return never()
      const { after = 0, hold, cursor, commands, hub = "probe", status = 200, code = "" } = answers[turn]
      const said = { v: 1, hub, level: turn + 1, watch: { on: false, fps: 2 }, hold }
      if (cursor !== undefined) said.cursor = cursor
      if (commands !== undefined) said.commands = commands
      const body = Buffer.from(JSON.stringify(status === 200 ? said : { error: code }))
      return new Promise((resolve) => clock.setTimeout(() => resolve({ status, body }), after))
    }
    const relay = new Relay({
      config,
      wiring: { url: "http://127.0.0.1:1/mcp/crewlet_rt1.probe/browser", job: "0a1b2c3d-0000-4000-8000-00000000000a" },
      socket: path.join(folder, "relay.sock"),
      io: { clock, log: () => {}, exit: () => {}, ppid: () => 4242, connect, request, random: () => 0.5 },
    })
    for (const at of breaks ?? []) clock.setTimeout(() => current.destroy(), at)
    for (const [at, rec] of reports ?? []) clock.setTimeout(() => current.emit("data", recordOf(rec)), at)
    relay.start()
    await untilDone(() => clock.now() >= start + until)
    return { polls, records, posts }
  },
  async install({ folder, fail, abort }) {
    const pids = []
    const caller = new AbortController()
    const spawned = (pid) => {
      pids.push(pid)
      if (abort) caller.abort()
    }
    try {
      const config = await readConfig(folder)
      return { ...(await tree.install(folder, config, { io: faulty(fail), signal: caller.signal, spawned })), pids }
    } catch (err) {
      if (!(err instanceof Withheld)) throw err
      return { ...refused(err), pids }
    }
  },
  npm_cause({ stdout }) {
    return tree.npmFailure(stdout)
  },
  load({ dir }) {
    const { mcp, core, require } = tree.load(dir)
    return {
      create_connection: typeof mcp.createConnection,
      launch_persistent_context: typeof core.chromium?.launchPersistentContext,
      bundles: Object.keys(require.cache).filter((file) => path.basename(file) === "coreBundle.js"),
    }
  },
  async identify({ pid }) {
    const { alive, start } = await running(pid)
    return { alive, start }
  },
  async proc({ pid, stat, cmdline }) {
    const texts = { [`/proc/${pid}/stat`]: stat, [`/proc/${pid}/cmdline`]: cmdline }
    const readFile = async (file) => {
      if (typeof texts[file] !== "string") throw errorOf("ENOENT", file)
      return texts[file]
    }
    const { alive, argv, command, start } = await running(pid, { readFile })
    return { alive, argv, command, start }
  },
  signal({ pid, sig, group }) {
    return { sent: signal(pid, sig, group) }
  },
  record({ body }) {
    return tree.recordOf(body)
  },
  prints() {
    return { prints: PRINTS }
  },
  word_max() {
    return { word_max: WORD_MAX }
  },
  entry_max() {
    return { entry_max: ENTRY_MAX }
  },
  describe({ message, bare }) {
    return { described: describe(bare ? message : new Error(message)) }
  },
  async folder({ folder, fail }) {
    try {
      await holdFolder(folder, faulty(fail))
      return { ok: true }
    } catch (err) {
      if (!(err instanceof Withheld)) throw err
      return refused(err)
    }
  },
  async lock({ folder, fail, watch }) {
    const refuse = () => {
      throw errorOf(watch, "watch")
    }
    try {
      const config = await readConfig(folder)
      await takeLock(folder, config, { clock, io: faulty(fail), watch: watch === undefined ? undefined : refuse })
      return { ok: true, holder: await fsp.readFile(path.join(folder, "ensure.lock"), "utf8") }
    } catch (err) {
      if (!(err instanceof Withheld)) throw err
      return refused(err)
    }
  },
  async takeover({ folder }) {
    const config = await readConfig(folder)
    const file = path.join(folder, "ensure.lock")
    const { steps, readHolder } = takeovers(folder, config, await fsp.readFile(file, "utf8"))
    const order = []
    const taken = {}
    for (const name of ["B", "C"]) {
      taken[name] = steps[name].then(() => {
        order.push(`${name} took`)
        return name
      })
    }
    const first = await Promise.race([taken.B, taken.C])
    const other = first === "B" ? "C" : "B"
    // The other has taken the lock too, or waits on the first's.
    await Promise.race([taken[other], readHolder[other].opened])
    if (!order.includes(`${other} took`)) {
      order.push(`${first} gave it back`)
      await fsp.rm(file)
      await taken[other]
    }
    return { order }
  },
  async sweep({ folder, name }) {
    return { removed: await tree.sweep(folder, name) }
  },
  async sandbox_cause({ uid, files: texts }) {
    return { cause: await chromium.sandboxCause({ uid, read: files(texts) }) }
  },
  async launch_failure({ message, name, sandbox, uid, files: texts }) {
    const err = Object.assign(new Error(message), name === undefined ? {} : { name })
    const failed = await chromium.launchFailure(err, sandbox, () => chromium.sandboxCause({ uid, read: files(texts) }))
    return { reason: failed.reason, cause: failed.cause }
  },
  async supervise({ launch, reject_first: rejectFirst, fail, umask, live, at_once: atOnce }) {
    const io = {
      clock,
      fs: faulty(fail),
      log: (kind, fields = {}) => {
        const e = { kind, ...fields, at: clock.now() }
        events.push(e)
        for (const listener of logged) listener(e)
      },
      report: (line) => reports.push(line),
      exit: (code) => process.exit(code),
    }
    if (fail?.kill_holder || fail?.kill_reading) await watchLaunches(launch)
    if (umask !== undefined) process.umask(umask)
    if (rejectFirst) Promise.reject(new Error("a rejection raised as the supervisor starts"))
    const names = live ?? []
    const unknown = names.find((name) => !Object.hasOwn(attachments, name))
    if (unknown !== undefined) throw new Error(`no attachment is named ${unknown}`)
    const started = supervise(launch, io, names.map((name) => attachments[name])).then((s) => {
      supervisor = s
    })
    if (!atOnce) await started
    else started.catch((err) => events.push({ kind: "supervise_failed", error: String(err?.message ?? err) }))
    return supervised()
  },
  async attached({ until = {} }) {
    const matches = (call) => Object.entries(until).every(([key, value]) => (call[key] ?? null) === value)
    if (!attached.some(matches)) {
      await new Promise((resolve) => {
        const listener = (call) => {
          if (!matches(call)) return
          recorded.delete(listener)
          resolve()
        }
        recorded.add(listener)
      })
    }
    return supervised()
  },
  async advance({ ms }) {
    clock.advance(ms)
    if (stage === undefined) return { now: clock.now() }
    return { now: clock.now(), ...(await screenAnswer()) }
  },
  async kill_chromium({ until }) {
    const pid = supervisor.current?.pid
    const back = settled(until === undefined ? ["ready", "crashed_out"] : [until])
    process.kill(-pid, "SIGKILL")
    await back
    return { ...supervised(), killed: pid, pid: supervisor.current?.pid }
  },
  release() {
    release()
    return {}
  },
  freeze_chromium() {
    const pid = supervisor.current?.pid
    process.kill(-pid, "SIGSTOP")
    return { frozen: pid }
  },
  async context() {
    try {
      const context = await supervisor.context()
      return { pages: context.pages().length }
    } catch (err) {
      return { refused: err.message }
    }
  },
  async stop() {
    const closing = new Promise((resolve) => {
      const listener = (e) => {
        if (e.kind !== "closing_browser") return
        logged.delete(listener)
        resolve()
      }
      logged.add(listener)
    })
    await Promise.race([closing, supervisor.stop()])
    return supervised()
  },
  async stopped() {
    await supervisor.stopped
    return supervised()
  },
  events() {
    return supervised()
  },
  reject() {
    Promise.reject(new Error("a rejection nobody handles, raised between jobs"))
    return {}
  },
  fence({ boundary, text }) {
    return { fenced: fence(boundary, text) }
  },
  edit({ from, message, boundary, gate }) {
    edits ??= new Edits({
      boundary,
      log: (kind, fields = {}) => events.push({ kind, ...fields }),
      gate: (call) => {
        gatedOf.push(call)
        return gateSays
      },
      onFlight: (n, call, failed) => {
        flights.push(n)
        if (call !== undefined) flownOf.push({ call: gatedOf.indexOf(call), failed })
      },
      onTabs: (action, answer) => tabsTold.push({ action, text: texts(answer) }),
    })
    gateSays = gate
    const out = from === "model" ? edits.fromModel(message) : edits.fromServer(message)
    const gated = gatedOf.map(({ tool, args }) => ({ tool, args }))
    const flown = flownOf
    return { ...out, in_flight: edits.inFlight, flights, gated, flown, events, tabs: tabsTold, owned: ownAnswers }
  },
  edit_own({ tool, args }) {
    const { message: request } = edits.own(tool, args, (answer) => ownAnswers.push(answer ?? null))
    return { request, in_flight: edits.inFlight, flights, events, tabs: tabsTold, owned: ownAnswers }
  },
  edit_cut({ text }) {
    return { ...edits.cut(text), in_flight: edits.inFlight, flights, events }
  },
  edit_closed() {
    edits.closed()
    return { in_flight: edits.inFlight, flights, owned: ownAnswers }
  },
  sdk_cut({ tree: dir, text }) {
    return cutBeforePinned(dir, text)
  },
  cut({ job, text }) {
    supervisor.cut(job, text)
    return supervised()
  },
  own_call({ job, tool, args }) {
    ownCall = supervisor.call(job, tool, args)
    return supervised()
  },
  async own_answer() {
    return { answered: (await ownCall) ?? null, ...supervised() }
  },
  look_fails() {
    looking[0](new Error("a look that fails"))
    return supervised()
  },
  async answer_held() {
    const wrote = []
    const sock = { destroyed: false, write: (line) => wrote.push(JSON.parse(line)) > 0 }
    const looks = []
    const held = new Set([1, 4])
    const edits = new Edits({
      onFlight: (n, call) => (held.has(call?.args.n) ? new Promise((resolve) => looks.push(resolve)) : undefined),
    })
    const transport = new ModelTransport(sock, Buffer.alloc(0), edits, () => {})
    const asks = (n) =>
      edits.fromModel({ jsonrpc: "2.0", id: n, method: "tools/call", params: { name: "browser_press_key", arguments: { n } } })
    const sends = (id) => transport.send({ jsonrpc: "2.0", id, result: { content: [] } })
    const seen = async () => {
      await settledChains()
      return wrote.map(({ id, result }) => `${id} ${result.isError === true ? "cut" : "ran"}`)
    }
    for (const n of [1, 2, 3]) asks(n)
    const first = sends(1)
    const was = await seen()
    void sends(2)
    await settledChains()
    transport.cut("cut off")
    const passed = await seen()
    looks[0]()
    await first
    const done = await seen()
    asks(4)
    const last = sends(4)
    await settledChains()
    sock.destroyed = true
    looks[1]()
    await last
    return { held: was, passed, done, gone: await seen() }
  },
  async own_cut({ tool, args }) {
    const toServer = []
    const log = () => {}
    const transport = new ModelTransport({ destroyed: false }, Buffer.alloc(0), new Edits({ log }), log)
    transport.onmessage = (m) => toServer.push(m)
    const answered = transport.call(tool, args, clock, 1)
    await settledChains()
    clock.advance(1)
    return { to_server: toServer, answered: (await answered) ?? null }
  },
  async hold({ call, args }) {
    if (call === "new") {
      const config = await readConfig(folder)
      const h = { cuts: [], ends: [], logged: [] }
      h.hold = new Hold({
        clock,
        log: (kind, fields = {}) => h.logged.push({ kind, ...fields, at: clock.now() }),
        bounds: config.control,
        cut: (job, text) => h.cuts.push({ job, text, at: clock.now() }),
        changed: () => {},
        over: (job, epoch, lost) => h.ends.push({ job, epoch, lost, at: clock.now() }),
      })
      holding = h
    }
    const answered = call === "new" ? undefined : holding.hold[call](...args)
    return {
      answered: answered ?? null,
      hold: holding.hold.state() ?? null,
      cuts: holding.cuts,
      ends: holding.ends,
      logged: holding.logged,
    }
  },
  async control({ call, args }) {
    if (call === "new") {
      const config = await readConfig(folder)
      const c = { cuts: [], logged: [], sent: [], calls: [], held: [], linked: undefined, observer: undefined, asked: [], guarded: [] }
      c.pages = new Map()
      const s = {
        clock,
        io: { log: (kind, fields = {}) => c.logged.push({ kind, ...fields, at: clock.now() }) },
        launch: { control: config.control, state: config.state, words: config.words, frames: config.frames },
        cut: (job, text) => c.cuts.push({ job, text, at: clock.now() }),
        call: (job, tool, args) =>
          new Promise((resolve) => {
            c.calls.push({ job, tool, args, at: clock.now() })
            c.held.push(resolve)
          }),
      }
      const registry = new Pages({ boot: "0123456789abcdef", log: s.io.log, onChange: () => {} })
      c.registry = registry
      const view = {
        changed: () => {},
        pages: registry,
        send: (job, header) => job === c.linked && c.sent.push({ job, header, at: clock.now() }) > 0,
        frame: () => undefined,
        drew: () => {},
        asked: () => {},
      }
      c.control = control(s, view)
      for (const how of ["tabbed", "crossed", "over"]) {
        const told = c.control.guard[how].bind(c.control.guard)
        c.control.guard[how] = (record, tab) => {
          c.guarded.push(`${how} ${record.id}`)
          return told(record, tab)
        }
      }
      c.observer = registry.observer
      controlling = c
    }
    const c = controlling
    const target = c.control
    const hooks = target.hooks()
    const calls = {
      gate: (job, boundary, tool, args) => {
        const asked = { tool, args, fence: (text) => fence(boundary, text) }
        c.asked.push(asked)
        return hooks.gate(job, asked)
      },
      flown: (job, n, i, failed) => {
        const after = hooks.onFlight(job, n, c.asked[i], failed)
        c.after = after === undefined ? "" : "waits"
        after?.then(() => (c.after = "done"))
      },
      advance: (ms) => clock.advance(ms),
      link: (job) => {
        c.linked = job ?? undefined
        if (job !== null) target.relayed(job)
      },
      page: (kind, { id, title, url }) => {
        const page = c.pages.get(id) ?? { id, title: "", url: "about:blank" }
        Object.assign(page, title === undefined ? {} : { title }, url === undefined ? {} : { url })
        page.page = { url: () => page.url }
        c.pages.set(id, page)
        c.observer[kind](page, url)
      },
      tabs: (job, urls, current, viewed, says) => {
        const reload = () => new Promise((resolve) => c.held.push(resolve))
        const reads = {
          never: () => new Promise(() => {}),
          its_document: async () => ({ frameTree: { frame: { id: "f0", loaderId: "L1" } } }),
          its_end: async () => Promise.reject(new Error("the page closed")),
        }
        const session = says === undefined ? undefined : { send: reads[says] }
        const order = urls.map((url, i) => ({ id: `t${i + 1}`, session, page: { url: () => url, reload } }))
        c.registry.mirror = { job, order, current: order[current], contexts: new Set() }
        c.registry.view = order[viewed]
      },
      moved: (job, text) => c.registry.told(job, "select", { content: [{ type: "text", text }] }),
      answer: (text) => c.held.shift()?.(text === null ? undefined : { content: [{ type: "text", text }] }),
    }
    const answered = call === "new" ? undefined : (calls[call] ?? target[call].bind(target))(...args)
    await settledChains()
    const report = target.report
    return {
      answered: answered ?? null,
      hold: target.fields().hold ?? null,
      cuts: c.cuts,
      logged: c.logged,
      sent: c.sent,
      calls: c.calls,
      guarded: c.guarded,
      after: c.after ?? "",
      kept: report === undefined ? null : { opened: report.opened.size, closed: report.closed.length },
    }
  },
  // input is a person's input over a stand-in page in view, t1, of boot
  // 0123456789abcdef, whose every frame named is one of it at 1280 by 800,
  // whose select s1 is offered, any value chosen, and whose alert d1 a dialog
  // event answers:
  // new, with bounds over config.json's control; batch(job, b); held(job,
  // epoch, phase), the hold, none without a job, an end or another epoch
  // telling the input it ended, as the control's over does; view(fields), t1
  // with fields over it in view, none for null, framed where they say so;
  // frame(fields) over every frame; dialog(open); found(...findings), the
  // guard's in turn, the last for the rest; launched(); stall(on), each
  // later call on the page, or of the kinds on lists, left to apply_done to
  // finish; and advance(ms) on the clock.
  async input({ call, args }) {
    if (call === "new") {
      const config = await readConfig(folder)
      const n = {
        sent: [],
        logged: [],
        applied: [],
        drew: [],
        touched: [],
        stalled: [],
        stall: false,
        hold: undefined,
        dialog: false,
        told: [],
      }
      n.findings = [{ class: "safe", typed: false, inserts: true, picker: "" }]
      const touch = (kind) => (...a) => {
        n.applied.push({ kind, args: a, at: clock.now() })
        const stalls = n.stall === true || (Array.isArray(n.stall) && n.stall.includes(kind))
        return stalls ? new Promise((resolve) => n.stalled.push(resolve)) : Promise.resolve()
      }
      const leaves = (kind) => (...a) => {
        n.told.push(kind)
        return touch(kind)(...a)
      }
      // framed is t1's DevTools session where a press lands on a popup
      // select in a frame of another process, whose read is a call of kind
      // read and whose session's letting go one of kind detach.
      const session = (answers) => ({ send: async (method, params) => answers[method]?.(params) ?? {}, detach: touch("detach") })
      const metrics = () => ({ cssLayoutViewport: { pageX: 0, pageY: 0, clientWidth: 100, clientHeight: 100 } })
      const inner = session({
        "Page.getFrameTree": () => ({ frameTree: { frame: { id: "f1" } } }),
        "Page.getLayoutMetrics": metrics,
        "DOM.getNodeForLocation": () => ({ backendNodeId: 2, frameId: "f1" }),
        "DOM.describeNode": () => ({ node: { nodeName: "SELECT" } }),
        "DOM.resolveNode": () => ({ object: { objectId: "o1" } }),
        "Runtime.callFunctionOn": () => touch("read")().then(() => ({ result: { value: { options: [] } } })),
      })
      const framed = session({
        "Page.getLayoutMetrics": metrics,
        "DOM.getNodeForLocation": ({ x }) => ({ backendNodeId: x < 200 ? 1 : x < 400 ? 3 : 4, frameId: "f0" }),
        "DOM.describeNode": ({ backendNodeId: id }) => ({ node: id === 1 ? { nodeName: "IFRAME", frameId: "f1" } : { nodeName: "P" } }),
        "DOM.resolveNode": ({ backendNodeId: id }) => ({ object: { objectId: id === 4 ? "held" : "o3" } }),
        "Runtime.callFunctionOn": ({ objectId, arguments: [first] }) => ({
          result: { value: first.objectId === undefined && { picker: "", labelled: objectId === "held" } },
        }),
        "DOM.getBoxModel": () => ({ model: { content: [0, 0, 100, 0, 100, 100, 0, 100] } }),
      })
      const frames = [{}, {}]
      const page = {
        mouse: { move: touch("move"), down: touch("down"), up: touch("up"), wheel: touch("wheel") },
        keyboard: {
          down: touch("key_down"),
          up: touch("key_up"),
          press: touch("key_press"),
          insertText: touch("insert_text"),
          type: touch("type"),
        },
        goBack: leaves("back"),
        goForward: leaves("forward"),
        reload: leaves("reload"),
        frames: () => frames,
        mainFrame: () => frames[0],
        context: () => ({ newCDPSession: async () => inner }),
      }
      const t1 = { id: "t1", page, crashed: false, closed: false }
      n.viewed = ({ framed: on, ...fields }) => ({ ...t1, session: on ? framed : undefined, ...fields })
      n.view = n.viewed({})
      const pages = {
        boot: "0123456789abcdef",
        get view() {
          return n.view
        },
        byID: (id) => (id === n.view?.id ? n.view : undefined),
      }
      const guarding = new guard.Guard({ clock, pages, log: () => {}, bounds: config.control })
      guarding.tabbed = () => ({ sent: n.told.push("tab") })
      guarding.leaving = async (record, tab) => {
        await turn()
        if (tab !== undefined) n.told.push("leaving")
      }
      guarding.over = async () => void n.told.push("over")
      guarding.ended = () => void n.told.push("ended")
      guarding.left = () => void n.told.push("left")
      guarding.moving = () => true
      guarding.resting = async () => void n.told.push("resting")
      const lands = (on) => (on === undefined ? "" : on === frames[0] ? " on the page" : " on a frame")
      guarding.pressed = (record, on) => void n.told.push("a press" + lands(on))
      guarding.released = (record, on) => void n.told.push("a release" + lands(on))
      guarding.check = async (record, options = {}) => {
        const found = n.findings.length > 1 ? n.findings.shift() : n.findings[0]
        await touch("check")(options)
        return structuredClone(found)
      }
      n.input = new input.Input({
        clock,
        log: (kind, fields = {}) => n.logged.push({ kind, ...fields, at: clock.now() }),
        bounds: { ...config.control, ...args[0] },
        deviceMax: config.frames.device_max,
        pages,
        prompts: {
          dialogOn: (page) => n.dialog && page !== undefined && page === n.view?.page,
          touched: (page, closes = true) => void n.touched.push(closes),
          opening: () => ({ opened: new Promise(() => {}), stop() {} }),
          offer: () => {},
          offerOn: (id) => (id === "s1" ? n.view?.page : undefined),
          choose: async () => undefined,
          typeOf: (id) => (id === "d1" ? "alert" : undefined),
          // An answer closes the dialog, as Playwright tells it closed before
          // the answer settles.
          answer: async () => {
            n.dialog = false
          },
        },
        guard: guarding,
        frame: (boot, seq) => {
          return { boot, seq, tab: "t1", device_width: 1280, device_height: 800, page_scale: 1, ...n.frame }
        },
        drew: (batch) => void n.drew.push(batch),
        hold: () => n.hold,
        send: (job, header) => n.sent.push({ job, header, at: clock.now() }),
        see: (job, record) => void n.applied.push({ kind: "see", args: [record.id], at: clock.now() }),
      })
      inputting = n
    }
    const n = inputting
    const calls = {
      batch: (job, b) => n.input.batch(job, b),
      held: (job, epoch, phase) => {
        const was = n.hold
        n.hold = job === undefined ? undefined : { job, epoch, phase }
        if (was !== undefined && (was.job !== job || was.epoch !== epoch)) void n.input.ended()
      },
      view: (fields) => {
        n.view = fields === null ? undefined : n.viewed(fields)
      },
      frame: (fields) => {
        n.frame = fields
      },
      launched: () => n.input.launched(),
      dialog: (open) => {
        n.dialog = open
      },
      found: (...findings) => {
        n.findings = findings
      },
      stall: (on) => {
        n.stall = on
      },
      apply_done: () => {
        for (const resolve of n.stalled.splice(0)) resolve()
      },
      advance: (ms) => clock.advance(ms),
    }
    const answered = call === "new" ? undefined : calls[call](...args)
    await settledChains()
    const { sent, applied, drew, touched, logged, told } = n
    return { answered: answered ?? null, sent, applied, drew, touched, logged, told, now: clock.now() }
  },
  // input_lists is every kind of event, and every value of each closed list,
  // the box reads a batch's events against, and every reason it refuses one
  // with.
  input_lists() {
    return {
      kinds: Object.keys(input.KINDS),
      mouse_actions: input.MOUSE_ACTIONS,
      buttons: input.BUTTONS,
      modifiers: input.MODIFIERS,
      nav_actions: input.NAV_ACTIONS,
      dialog_actions: input.DIALOG_ACTIONS,
      key_actions: input.KEY_ACTIONS,
      named_keys: input.NAMED_KEYS,
      key_codes: input.KEY_CODES,
      text_sources: input.TEXT_SOURCES,
      reasons: input.REASONS,
    }
  },
  classify({ facts }) {
    return guard.classify(facts)
  },
  async focused() {
    const record = attachedControl?.view.pages.view
    return { focused: record === undefined ? null : await attachedControl.guard.check(record) }
  },
  // sessionless leaves the page in view with no session of the helper's, as
  // the registry's open does once it fails: one it sets later is let go.
  sessionless() {
    const record = attachedControl?.view.pages.view
    if (record === undefined) throw new Error("no page is in view")
    const opened = record.session
    Object.defineProperty(record, "session", {
      configurable: true,
      get: () => undefined,
      set: (session) => void session?.detach().catch(() => {}),
    })
    opened?.detach().catch(() => {})
    return { tab: record.id }
  },
  // framed answers once a frame of the page in view is at url, or with gone
  // once none is: Playwright sets a frame's address, or forgets the frame, as
  // it tells the page, in one turn. Until then each telling goes to stderr
  // with where the frames are, which a case that waits in vain fails with. A
  // frame at url is waited for in the browser too (browserAt).
  async framed({ url, gone = false }) {
    const page = attachedControl?.view.pages.view?.page
    if (page === undefined) throw new Error("no page is in view")
    const tells = ["framenavigated", "framedetached"]
    await new Promise((resolve) => {
      const told = () => {
        const at = page.frames().map((frame) => frame.url())
        if (at.includes(url) === gone) return void console.error(`framed: the page's frames are at ${at.join(", ")}`)
        for (const event of tells) page.off(event, told)
        resolve()
      }
      for (const event of tells) page.on(event, told)
      told()
    })
    if (!gone) await browserAt(page, url)
    return { url }
  },
  // tab_keys presses Tab n times on the page in view, as the model's tools do,
  // once the hold of epoch settled ended for them; with sent it answers once the
  // browser took them all, which answers a session's calls in turn.
  async tab_keys({ n, settled, sent }) {
    const ended = (e) => e.kind === "hold_settled" && e.epoch === settled
    if (!events.some(ended)) {
      await new Promise((resolve) => {
        const listener = (e) => {
          if (!ended(e)) return
          logged.delete(listener)
          resolve()
        }
        logged.add(listener)
      })
    }
    const { page, session } = attachedControl.view.pages.view
    if (sent) {
      const tab = { key: "Tab", code: "Tab", windowsVirtualKeyCode: 9 }
      for (let i = 0; i < n; i++) {
        for (const type of ["rawKeyDown", "keyUp"]) session.send("Input.dispatchKeyEvent", { type, ...tab }).catch(() => {})
      }
      await session.send("Page.getNavigationHistory")
      return {}
    }
    for (let i = 0; i < n; i++) await page.keyboard.press("Tab")
    return {}
  },
  // asking answers once the guard's last check, begun past the past-th, waits
  // while the frame at url has a question to answer, or is over; with no past,
  // at once.
  async asking({ url, past }) {
    await new Promise((resolve) => {
      const look = () => {
        const waits = over === begun || asks.some((frame) => frame.url() === url)
        if (past !== undefined && (begun <= past || !waits)) return
        looks.delete(look)
        resolve()
      }
      looks.add(look)
      look()
    })
    return { begun, over: over === begun }
  },
  // keep_finding keeps the guard's next finding until give_finding gives it.
  async keep_finding() {
    let give
    keeping = { given: new Promise((resolve) => (give = resolve)), give }
    return {}
  },
  async give_finding() {
    keeping.give()
    keeping = undefined
    return {}
  },
  // focus_passes is what guards of their own find on stand-in pages whose
  // frames each hold a process of their own, as the header says. Such a page
  // passes a Tab along path, "page" the page itself, one step each time the
  // process that has it is asked anything, and past one frame only once the
  // page was asked after: the slowest a browser may be. The last on the path
  // keeps it, in a password field. asked counts each frame's asks; at the one
  // goes or moves names, its session ends, as it goes, told once the page was
  // asked after, or as it moves; and the frame late is on the page once that
  // was asked twice.
  async focus_passes() {
    const bounds = (await readConfig(folder)).control
    const passing = (inside, path, { opens = () => {}, late, moves = {}, goes = {}, lost = 0 } = {}) => {
      const asked = {}
      const listed = {}
      const logged = []
      let at = 0
      let passed = false
      let looked = 0
      const hears = (who) => {
        if (path[at] === who && (who === "page" || !passed)) {
          at++
          passed = who !== "page"
        }
        if (who === "page") passed = false
      }
      const last = path.at(-1)
      const session = (who) => {
        const focused = () => at === path.length && last !== "page" && (who === "page" || who === last)
        const answers = {
          "Page.getFrameTree": () => ({ frameTree: { frame: { id: who, loaderId: "L1" } } }),
          "Page.createIsolatedWorld": () => ({ executionContextId: 1 }),
          "Runtime.evaluate": ({ expression }) =>
            expression === "document"
              ? { result: { objectId: "document" } }
              : expression === guard.FOCUSED
                ? { result: { value: [who === "page" ? lost === 0 : focused(), focused(), who !== "page" && focused()] } }
                : { result: { objectId: focused() ? "focused" : "body" } },
          "DOM.describeNode": ({ objectId }) => {
            if (objectId === "document") return { node: { backendNodeId: 1, localName: "" } }
            if (objectId === "body") return { node: { backendNodeId: 3, localName: "body" } }
            return { node: { backendNodeId: 2, ...(who === "page" ? { localName: "iframe", frameId: last } : { localName: "input" }) } }
          },
          "Runtime.callFunctionOn": ({ objectId }) => {
            const body = { ...BODY, has: who === "page" && lost === 0 }
            const field = { tag: "input", native: "input", type: "password", has: true, focused: true }
            return { result: { value: objectId === "body" ? body : field } }
          },
          "Runtime.releaseObjectGroup": () => ({}),
        }
        return {
          send: async (method, params = {}) => {
            if (method === "Page.getFrameTree" && who === "page") looked++
            if (method === "Page.getFrameTree" && who !== "page") {
              listed[who] = (listed[who] ?? 0) + 1
              if (listed[who] === goes[who]) frames[who].left = looked
              if (listed[who] === moves[who] || frames[who].left < Infinity) throw ended()
            }
            if (params.expression === guard.FOCUSED && who !== "page") asked[who] = (asked[who] ?? 0) + 1
            hears(who)
            return answers[method](params)
          },
          detach: async () => {},
        }
      }
      const ended = () => new Error("the probe's session is closed")
      const main = { parentFrame: () => null }
      const frames = {}
      for (const name of Object.keys(inside)) {
        const frame = { name, parentFrame: () => frames[inside[name]] ?? main, left: Infinity }
        frames[name] = Object.assign(frame, { isDetached: () => looked > frame.left })
      }
      const page = Object.assign(new EventEmitter(), {
        frames: () => [
          main,
          ...Object.values(frames).filter((frame) => !frame.isDetached() && (frame.name !== late || looked > 1)),
        ],
        mainFrame: () => main,
        bringToFront: async () => void (lost = Math.max(lost - 1, 0)),
        context: () => ({ newCDPSession: async (frame) => {
            if (frame.left < Infinity) throw ended()
            return opens(frame) ?? session(frame.name)
          },
        }),
      })
      const pages = new Pages({ boot: "00000000000000f0", newBoot: () => "00000000000000a1", log: () => {}, onChange: () => {} })
      const g = new guard.Guard({ clock: turning, pages, log: (kind) => logged.push(kind), bounds })
      const record = { id: "t1", page, session: session("page") }
      const check = async () => {
        for (const name of Object.keys(asked)) delete asked[name]
        try {
          const found = await g.check(record)
          return { class: found.class, field: found.field ?? "", asked: { ...asked } }
        } catch {
          return { class: "", field: "", asked: { ...asked } }
        }
      }
      return { g, record, check, logged }
    }
    const beside = { A: null, B: null, C: null }
    const tabbed = (inside, path, options) => {
      const p = passing(inside, path, options)
      p.g.tabbed(p.record)
      return p
    }
    const through = await tabbed(beside, ["page", "A", "page", "B", "page", "C"]).check()
    const nested = await tabbed({ A: null, D: "A", B: null }, ["page", "A", "D", "A", "page", "B"]).check()
    const late = await tabbed(beside, ["page", "A", "page", "B", "page", "C"], { late: "C" }).check()
    const quiet = passing(beside, ["page"])
    const still = [await quiet.check()]
    quiet.g.tabbed(quiet.record)
    still.push(await quiet.check(), await quiet.check())
    const ended = [await tabbed(beside, ["page"], { lost: 1 }).check()]
    const gone = passing(beside, ["page"], { lost: Infinity })
    const adrift = [await gone.check()]
    gone.g.tabbed(gone.record)
    adrift.push(await gone.check(), await gone.check())
    const ways = {
      shared: () => {
        throw new Error("This frame does not have a separate CDP session, it is a part of the parent frame's session")
      },
      unopened: () => {
        throw new Error("the probe opens no session")
      },
      erring: () => ({ send: async () => Promise.reject(new Error("the probe's frame answers nothing")), detach: async () => {} }),
    }
    const failing = {}
    const cases = Object.entries(ways).map(([way, opens]) => [way, tabbed({ A: null }, ["page"], { opens })])
    for (const way of ["goes", "moves"]) {
      cases.push([way, tabbed({ A: null, B: null }, ["page"], { [way]: { A: 1, B: 2 } })])
    }
    for (const [way, p] of cases) {
      failing[way] = { ...(await p.check()), logged: p.logged }
    }
    return { through, nested, late, still, ended, adrift, failing }
  },
  // focus_beside is what a guard of its own finds on a stand-in page beside
  // frames A and B, each in a process of its own, as the header says. at is
  // where the page says its focus is, "own" a text field of its own, a frame's
  // name, or "none"; has names each that says it has the focus, itself or in a
  // frame within, and on the one whose field is the one focused. Each frame
  // names a password field, or a text field where plain. A hangs, or answers
  // errors, until the case lets it answer; gives is on once the page is brought
  // to the front, and takes whether its window takes the focus itself. gave is
  // each of the two asked of it, in order.
  async focus_beside() {
    const bounds = (await readConfig(folder)).control
    const beside = ({ at, has, on = "", gives = "", takes = false, failing = false, hangs = true, plain = false }) => {
      const page = { at, has, on, asked: {}, pauses: 0, fronted: 0, gave: [] }
      let answer
      const held = new Promise((resolve) => (answer = resolve))
      let hung = hangs
      const session = (who) => {
        const says = () => ({ has: page.has.includes(who), focused: page.on === who })
        const answers = {
          "Page.getFrameTree": () => ({ frameTree: { frame: { id: who, loaderId: page.loader?.[who] ?? "L1" } } }),
          "Page.createIsolatedWorld": () => ({ executionContextId: 1 }),
          "Runtime.evaluate": ({ expression }) => {
            if (expression === "document") return { result: { objectId: "document" } }
            if (expression === "window.focus()") {
              page.gave.push(who)
              if (takes) Object.assign(page, { has: who, on: "" })
              return { result: {} }
            }
            if (expression === guard.FOCUSED) {
              const { has, focused } = says()
              return { result: { value: [has, who !== "page" || page.at !== "none", has && focused] } }
            }
            return { result: { objectId: who === "page" && page.at === "none" ? "body" : "focused" } }
          },
          "DOM.describeNode": ({ objectId }) => {
            if (objectId === "document") return { node: { backendNodeId: 1, localName: "" } }
            if (objectId === "body") return { node: { backendNodeId: 3, localName: "body" } }
            const named = who === "page" && page.at !== "own"
            return { node: { backendNodeId: 2, ...(named ? { localName: "iframe", frameId: page.at } : { localName: "input" }) } }
          },
          "Runtime.callFunctionOn": ({ objectId }) => {
            const field = { tag: "input", native: "input", type: who === "page" || plain ? "text" : "password" }
            return { result: { value: { ...(objectId === "body" ? BODY : field), ...says() } } }
          },
          "Runtime.releaseObjectGroup": () => ({}),
        }
        return {
          send: async (method, params = {}) => {
            if (method === "Page.getFrameTree") page.asked[who] = (page.asked[who] ?? 0) + 1
            if ((who === "A" && hung) || page.still) {
              if (failing) throw new Error("the probe's frame answers nothing")
              await held
            }
            return answers[method](params)
          },
          detach: async () => {},
        }
      }
      const main = { parentFrame: () => null }
      const frames = ["A", "B"].map((name) => ({ name, parentFrame: () => main, isDetached: () => false }))
      const shown = Object.assign(new EventEmitter(), {
        frames: () => [main, ...frames],
        mainFrame: () => main,
        bringToFront: async () => {
          page.fronted++
          page.gave.push("front")
          if (page.has === "") Object.assign(page, { has: gives, on: gives === "page" ? "" : gives })
        },
        context: () => ({ newCDPSession: async (frame) => session(frame.name), pages: () => [shown, second] }),
      })
      const second = { bringToFront: async () => void (page.fronted += 10) }
      const pages = new Pages({ boot: "00000000000000f0", newBoot: () => "00000000000000a1", log: () => {}, onChange: () => {} })
      const pausing = { ...turning, setTimeout: (fn) => turning.setTimeout(() => (page.pauses++, fn())) }
      const g = new guard.Guard({ clock: pausing, pages, log: () => {}, bounds })
      const record = { id: "t1", page: shown, session: session("page") }
      const answers = () => {
        hung = false
        answer()
      }
      return { g, record, page, main, frames, answers }
    }
    // turns lets all else at hand be done, and checked is a check's class,
    // "waits" where it has not settled by then, or "refused" where it threw.
    const turns = async () => {
      for (let i = 0; i < 10; i++) await new Promise((resolve) => setImmediate(resolve))
    }
    const checked = async ({ g, record }) => {
      const check = { found: "waits" }
      check.done = g.check(record).then(
        (f) => Object.assign(check, { found: f?.class, field: f?.field }),
        () => (check.found = "refused"),
      )
      await turns()
      return check
    }
    const own = { at: "own", has: "page", on: "page" }
    const none = { at: "none", has: "page" }
    // leaves is a person's Tab, then their going to another document, the page
    // still where it says nothing before that, then, ended, their hold's end,
    // and their click on the next document's own field.
    const leaves = ({ still = false, ended = false } = {}) => async (c) => {
      const pressed = tab(c)
      c.page.still = still
      await c.g.leaving(c.record, pressed)
      Object.assign(c.page, { still: false, loader: { page: "L2" } })
      if (ended) {
        c.g.ended()
        await c.g.over(c.record, pressed)
      }
      Object.assign(c.page, own)
      c.g.pressed(c.record, c.main)
    }
    const lost = { at: "none", has: "" }
    const tab = ({ g, record }) => g.tabbed(record)
    // models is a Tab of the model's, first done before its call is answered
    // (over), or none answers it, then after it, and a person's click on the
    // page's own field, which has the focus by then.
    const models = ({ first = () => {}, answered = true, then = () => {} } = {}) => async (c) => {
      const pressed = c.g.tabbed(c.record)
      first(c)
      if (answered) await c.g.over(c.record, pressed)
      then(c)
      Object.assign(c.page, own)
      c.g.pressed(c.record, c.main)
    }
    const entered = { at: "B", has: "pageB", on: "B" }
    const enters = ({ g, record, frames }) => {
      g.ended()
      g.pressed(record, frames[1])
    }
    const cases = {
      own,
      none,
      ended: { ...own, sent: ({ g }) => g.ended() },
      ended_released: {
        ...own,
        sent: ({ g, record, main }) => {
          g.ended()
          g.released(record, main)
        },
      },
      ended_pressed_other: {
        ...own,
        sent: ({ g, record, frames }) => {
          g.ended()
          g.pressed(record, frames[1])
        },
      },
      ended_entered: { ...entered, sent: enters },
      ended_entered_unfocused: { ...entered, on: "", sent: enters },
      ended_entered_before: {
        ...entered,
        sent: (c) => {
          enters(c)
          c.g.ended()
        },
      },
      ended_released_other: {
        ...entered,
        sent: ({ g, record, frames }) => {
          g.ended()
          g.released(record, frames[1])
        },
      },
      ended_pressed: {
        ...own,
        sent: ({ g, record, main }) => {
          g.ended()
          g.pressed(record, main)
        },
      },
      named: { at: "A", has: "pageA", on: "A" },
      stale: { ...own, has: "pageB", on: "B" },
      tabbed: { ...none, sent: tab },
      tabbed_past: { ...own, sent: tab },
      tabbed_pressed: {
        ...own,
        sent: (c) => {
          tab(c)
          c.g.pressed(c.record, c.main)
        },
      },
      tabbed_rested: {
        ...own,
        sent: async (c) => {
          tab(c)
          await c.g.resting(c.record)
          c.g.pressed(c.record, c.main)
        },
      },
      tabbed_resting: {
        ...none,
        sent: async (c) => {
          tab(c)
          await c.g.resting(c.record)
          Object.assign(c.page, own)
          c.g.pressed(c.record, c.main)
        },
      },
      model_rested: { ...own, sent: models() },
      model_unanswered: { ...own, sent: models({ answered: false }) },
      model_moving: { ...none, sent: models() },
      model_crossed: { ...own, sent: models({ first: ({ g, record }) => g.crossed(record) }) },
      model_again: { ...own, sent: models({ first: tab }) },
      model_left: { ...none, sent: models({ then: ({ page }) => (page.loader = { page: "L2" }) }) },
      model_left_unanswered: { ...none, sent: models({ answered: false, then: ({ page }) => (page.loader = { page: "L2" }) }) },
      model_frame_left: { ...none, sent: models({ then: ({ page }) => (page.loader = { B: "L2" }) }) },
      person_left: { ...none, sent: leaves() },
      person_left_ended: { ...none, sent: leaves({ ended: true }) },
      person_left_unread: { ...none, sent: leaves({ still: true }) },
      pressed: { ...own, sent: ({ g, record, frames }) => g.pressed(record, frames[0]) },
      pressed_other: { ...own, sent: ({ g, record, frames }) => g.pressed(record, frames[1]) },
      pressed_unread: { ...own, sent: ({ g, record }) => g.pressed(record, undefined) },
      released: { ...own, sent: ({ g, record, frames }) => g.released(record, frames[0]) },
      lost,
      lost_given_page: { ...lost, gives: "page" },
      lost_given_B: { ...lost, gives: "B" },
    }
    const found = {}
    for (const [name, { sent = () => {}, ...as }] of Object.entries(cases)) {
      found[name] = {}
      for (const [way, failing] of [["silent", false], ["failing", true]]) {
        const c = beside({ ...as, failing })
        c.g.pressed(c.record, c.main)
        await sent(c)
        c.page.pauses = 0
        const first = await checked(c)
        const row = { first: first.found, fronted: c.page.fronted, pauses: c.page.pauses, again: 0 }
        if (first.found !== "waits") {
          await checked(c)
          row.again = c.page.pauses - row.pauses
        }
        Object.assign(c.page, { has: "A", on: "A" })
        c.answers()
        await first.done
        await turns()
        row.then = (await checked(c)).found
        found[name][way] = row
      }
    }
    // Nothing hanging and no document with the focus, each frame names a
    // password field still, or a text field.
    const nobody = {}
    for (const [name, as] of Object.entries({ password: {}, text: { plain: true }, taken: { takes: true } })) {
      const c = beside({ ...lost, hangs: false, ...as })
      const check = await checked(c)
      nobody[name] = { class: check.found, field: check.field ?? "", gave: c.page.gave }
    }
    // Frame B says it has the focus only after the key that followed the press.
    const slow = beside({ ...entered, on: "" })
    enters(slow)
    await checked(slow)
    slow.page.on = "B"
    const { found: entered_late } = await checked(slow)
    const stopped = {}
    for (const [name, stop] of Object.entries({
      waited: () => {},
      ended: ({ g }) => g.ended(),
      left: ({ g, record }) => g.left(record),
    })) {
      const c = beside(lost)
      c.g.ended()
      const check = await checked(c)
      stop(c)
      c.answers()
      await check.done
      stopped[name] = c.page.fronted
    }
    // keys is what each check of one key after another asks, a hold ended just
    // before: with the page's own field focused, twice; with nothing, twice;
    // with frame B's; once B says it does not have it, though the page still
    // names it; once B has it and the page names nothing, twice; and once A
    // has it instead.
    const c = beside({ ...own, hangs: false })
    c.g.ended()
    const keys = []
    const none_on = (who) => ({ at: "none", has: who, on: who })
    const steps = [own, own, { ...none, on: "" }, {}, { at: "B", has: "pageB", on: "B" }, { at: "B", has: "pageA", on: "A" }]
    for (const step of [...steps, none_on("B"), {}, none_on("A")]) {
      Object.assign(c.page, step, { asked: {} })
      const { class: is } = await c.g.check(c.record)
      keys.push({ class: is, asked: { ...c.page.asked } })
    }
    return { found, nobody, entered_late, stopped, keys }
  },
  // field_ids is the guard's ids of fields a, b and a again from next,
  // beside a registry of boot 00000000000000f0 that draws 00000000000000a1
  // next, and its finding on a page whose every DevTools call fails, each
  // descent starting at the frame tree.
  async field_ids({ next }) {
    const logged = []
    const boots = ["00000000000000a1", "00000000000000b2"]
    const pages = new Pages({ boot: "00000000000000f0", newBoot: () => boots.shift(), log: () => {}, onChange: () => {} })
    const log = (kind, fields) => logged.push({ kind, ...fields })
    const g = new guard.Guard({ clock, pages, log, bounds: (await readConfig(folder)).control })
    g.restart()
    g.next = next
    const ids = [g.idOf("a"), g.idOf("b"), g.idOf("a")]
    let tried = 0
    const failing = {
      send: async (method) => {
        if (method === "Page.getFrameTree") tried++
        throw new Error(`the probe's page answers no ${method}`)
      },
    }
    const failed = await g.check({ id: "t1", page: standIn().page, session: failing })
    return { ids, boot: pages.boot, failed, tried, logged }
  },
  // field_documents is, by way, the guard's ids of what is focused on a
  // stand-in page, on a guard of its own, each read in turn as the header
  // says: on a page with no session (sessionless), every DevTools call failing
  // (failing), the descent failing once it described an element
  // (failed_after), past the closed roots' and the frames' bounds (past_roots,
  // past_frames), at a frame it cannot enter (not_entered), on a fenced frame,
  // a plugin's embed and a canvas its world classes unknown, and on a button
  // and no element, where the document is named.
  async field_documents() {
    const bounds = (await readConfig(folder)).control
    // ways are each way's session, or the focus a session focusing shows.
    const ways = {
      sessionless: undefined,
      failing: { send: async (method) => Promise.reject(new Error(`the probe's page answers no ${method}`)) },
      failed_after: { node: () => ({ localName: "div" }) },
      past_roots: {
        node: (n) => ({ localName: "div", shadowRoots: [{ shadowRootType: "closed", backendNodeId: n }] }),
      },
      past_frames: { node: (n) => ({ localName: "iframe", frameId: `F${n + 1}` }) },
      not_entered: { node: () => ({ localName: "iframe", frameId: "X1" }) },
      fenced: { node: () => ({ localName: "fencedframe" }), tag: "fencedframe" },
      embed: { node: () => ({ localName: "embed" }), tag: "embed" },
      canvas: { node: () => ({ localName: "canvas" }), tag: "canvas" },
      button: { node: () => ({ localName: "button" }), tag: "button" },
      no_element: {},
    }
    const ids = {}
    for (const [way, focus] of Object.entries(ways)) {
      const boot = "00000000000000f0"
      const pages = new Pages({ boot, newBoot: () => "00000000000000a1", log: () => {}, onChange: () => {} })
      const g = new guard.Guard({ clock, pages, log: () => {}, bounds })
      const main = {}
      const page = Object.assign(new EventEmitter(), {
        frames: () => [main],
        mainFrame: () => main,
        context: () => ({ newCDPSession: async () => Promise.reject(new Error("the probe opens no session")) }),
      })
      const doc = { loader: "L1", node: 1 }
      const given = focus === undefined || focus.send !== undefined
      const session = given ? focus : focusing(doc, bounds.guard_frames, focus.node, focus.tag)
      const record = { id: "t1", page, session }
      const field = async () => (await g.check(record)).field
      ids[way] = [await field(), await field()]
      for (const told of ["framenavigated", "framedetached"]) {
        page.emit(told, main)
        ids[way].push(await field())
      }
      for (const next of [{ loader: "L2" }, { node: 1001 }]) {
        Object.assign(doc, next)
        ids[way].push(await field())
      }
    }
    return { ids }
  },
  // field_words is whether a person's word on f1, said for job J's epoch 1,
  // holds for that hold, for epoch 2, and once the registry, of boot
  // 00000000000000f0, draws a new boot.
  async field_words() {
    const pages = new Pages({ boot: "00000000000000f0", newBoot: () => "00000000000000a1", log: () => {}, onChange: () => {} })
    const g = new guard.Guard({ clock, pages, log: () => {}, bounds: (await readConfig(folder)).control })
    const job = aCheckin.job
    g.confirm(job, 1, "f1")
    const held = g.confirmed(job, 1, "f1")
    const next = g.confirmed(job, 2, "f1")
    pages.renew()
    return { held, next, renewed: g.confirmed(job, 1, "f1") }
  },
  dialog_ids({ next, open, tabs, tabs_from: from = 1 }) {
    const logged = []
    const log = (kind, fields) => logged.push({ kind, ...fields })
    const boots = ["00000000000000a1", "00000000000000b2"]
    const pages = new Pages({ boot: "00000000000000f0", newBoot: () => boots.shift(), log, onChange: () => {} })
    pages.next = from
    for (let i = 0; i < tabs; i++) pages.records.push({ id: pages.nextID() })
    const prompts = new Prompts({ pages, log, changed: () => {}, asked: () => {} })
    prompts.next = next
    const before = pages.boot
    for (let i = 0; i < open; i++) prompts.open.push({ id: prompts.nextID() })
    const numbered = prompts.open.map((d) => d.id)
    const added = prompts.nextID()
    const ids = prompts.open.map((d) => d.id)
    return { numbered, ids, added, tabs: pages.records.map((r) => r.id), boot_before: before, boot: pages.boot, logged }
  },
  // select_ids is the ids two selects offered in turn take from next, and
  // the registry's boot after each, which draws 00000000000000a1 next.
  select_ids({ next }) {
    const boots = ["00000000000000a1", "00000000000000b2"]
    const pages = new Pages({ boot: "00000000000000f0", newBoot: () => boots.shift(), log: () => {}, onChange: () => {} })
    const { page } = standIn()
    pages.records.push({ id: pages.nextID(), page })
    const prompts = new Prompts({ pages, log: () => {}, changed: () => {}, asked: () => {} })
    prompts.selects = next
    const offered = []
    for (let i = 0; i < 2; i++) {
      prompts.offer({ page }, { options: [], cut: false })
      offered.push({ id: prompts.offered.id, boot: pages.boot })
    }
    return { offered, tabs: pages.records.map((r) => r.id) }
  },
  chooser_reads() {
    const reads = []
    const { frame, page, ctx, pages } = standIn()
    const prompts = new Prompts({ pages, log: () => {}, changed: () => {}, asked: () => {} })
    prompts.launched(ctx)
    // chooser is a file chooser that records every member read of it, each
    // other than isMultiple a function doing nothing.
    const chooser = (multiple) =>
      new Proxy(
        { isMultiple: () => multiple },
        {
          get(target, key) {
            reads.push(String(key))
            return target[key] ?? (async () => {})
          },
        },
      )
    const seen = []
    const step = (what) => seen.push({ what, fields: prompts.fields() })
    page.emit("filechooser", chooser(true))
    step("asked before any hold")
    prompts.held({ job: aCheckin.job, epoch: 1, phase: "held" })
    page.emit("filechooser", chooser(true))
    step("asked during the hold")
    page.emit("framenavigated", {})
    step("a frame of its page navigated")
    page.emit("framenavigated", frame)
    step("its page navigated")
    page.emit("filechooser", chooser(false))
    step("asked again")
    prompts.held(undefined)
    step("the hold ended")
    return { reads, seen }
  },
  async hold_over() {
    const config = await readConfig(folder)
    const { page, ctx, pages } = standIn({ inView: true })
    const launch = { control: config.control, state: config.state, words: config.words, frames: config.frames }
    const s = { clock, io: { log: () => {} }, launch, cut: () => {} }
    const c = control(s, { pages, changed: () => {}, send: () => true, frame: () => undefined, drew: () => {},
      asked: () => {} })
    c.launched(ctx)
    // confirm closes as Playwright's dialog does once answered.
    const done = []
    const answer = (how) => {
      done.push(how)
      ctx.emit("dialogclosed", confirm)
    }
    const confirm = {
      type: () => "confirm",
      message: () => "Go on?",
      defaultValue: () => "",
      page: () => page,
      accept: async () => answer("accepted"),
      dismiss: async () => answer("dismissed"),
    }
    const job = aCheckin.job
    const holdOf = (epoch) => ({ t: "hold", v: 1, job, epoch, ttl_ms: config.control.ttl_max_ms, refusal: "r",
      cut: "c", lost: "l" })
    const seen = []
    const step = (what) => {
      const f = c.fields()
      seen.push({ what, done: [...done], epoch: f.hold?.epoch ?? 0, dialogs: f.dialogs.map((d) => d.type),
        file_chooser: f.file_chooser ?? null, choosers_heard: page.listenerCount("filechooser") })
    }
    c.record(job, holdOf(1))
    step("epoch 1 placed")
    ctx.emit("dialog", confirm)
    step("a confirm nothing else listens for")
    page.emit("filechooser", { isMultiple: () => true })
    step("a file chooser")
    c.record(job, holdOf(2))
    step("epoch 2 placed over epoch 1")
    c.record(job, { t: "hold", v: 1, epoch: 0 })
    step("released")
    return { seen }
  },
  // dialog_asked is the tabs the control tells its view's screen of as the
  // page in view of a stand-in browser opens dialogs: an alert before any
  // hold, which nobody would answer, so closed, and a confirm during one,
  // kept; with what was done to each and the dialogs the state lists.
  async dialog_asked() {
    const config = await readConfig(folder)
    const { page, ctx, pages } = standIn({ inView: true })
    const launch = { control: config.control, state: config.state, words: config.words, frames: config.frames }
    const s = { clock, io: { log: () => {} }, launch, cut: () => {} }
    const asked = []
    const c = control(s, { pages, changed: () => {}, send: () => true, frame: () => undefined, drew: () => {},
      asked: (p) => asked.push(pages.tabOf(p) ?? null) })
    c.launched(ctx)
    const done = []
    const dialogOf = (type) => ({ type: () => type, message: () => "Go on?", defaultValue: () => "",
      page: () => page, accept: async () => done.push(`${type} accepted`),
      dismiss: async () => done.push(`${type} dismissed`) })
    ctx.emit("dialog", dialogOf("alert"))
    const job = aCheckin.job
    c.record(job, { t: "hold", v: 1, job, epoch: 1, ttl_ms: config.control.ttl_max_ms, refusal: "r", cut: "c",
      lost: "l" })
    ctx.emit("dialog", dialogOf("confirm"))
    await settledChains()
    return { asked, done, dialogs: c.fields().dialogs.map((d) => d.type) }
  },
  async tools({ launch }) {
    const l = JSON.parse(await fsp.readFile(launch, "utf8"))
    const { mcp } = tree.load(l.tree)
    return { tools: (await listed(mcp.createConnection, mcpConfig(l))).map((tool) => tool.name) }
  },
}

for await (const line of createInterface({ input: process.stdin, crlfDelay: Infinity })) {
  const command = JSON.parse(line)
  try {
    answer({ op: command.op, ...(await commands[command.op](command)) })
  } catch (err) {
    answer({ op: "error", message: `${command.op}: ${err?.stack ?? err}` })
  }
}
process.exit(0)
