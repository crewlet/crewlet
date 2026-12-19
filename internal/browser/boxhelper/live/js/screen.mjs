// screen.mjs: the screen of the page in view, only while the relay's watch
// says on, paced to its rate with one frame in flight. While the page
// changes it takes one capture a slot, sent unless it shows what the capture
// before it did; once two agree a screencast stands watch over the still
// page, which costs nothing while nothing changes: its first frame, the page
// as it is, is sent, and any later frame showing anything else, or a resize,
// stops it, and the captures take over, the first sent whatever it shows. A
// capture never runs beside its page's screencast, and a new document starts
// the screen again. The first frame asked after a batch of a person's input
// drew goes at once, its tag listing the batches it is the first to show: a
// batch a still page drew nothing for within frames.tag_drop_ms is on none,
// nor one waiting as a dialog opened on the page in view.
// internal/browser/boxhelper/live's package doc carries the argument.

import { on, send } from "./cdp.mjs"
import { describe } from "./common.mjs"
import { jpegSize } from "./jpeg.mjs"
import { guarded } from "./pages.mjs"

// Screen is one box's screen. frames is config.json's frames block; records
// the most batches of a person's input it waits to show (control.records);
// boot() the boot frames are numbered in; emit hands a frame's header and its
// JPEG to the relay; every timer is clock's.
export class Screen {
  constructor({ clock, log, frames, records, boot, emit }) {
    this.clock = clock
    this.log = log
    this.frames = frames
    this.records = records
    this.boot = boot
    this.emit = emit
    this.record = undefined
    this.watch = undefined
    this.run = undefined
    this.inFlight = undefined
    this.lastSlot = -Infinity
    this.slotTimer = undefined
    this.stopping = new WeakMap()
    this.seq = 0
    this.seqBoot = undefined
    // kept is the last frames.kept frames sent, the oldest first, each {boot,
    // seq, tab, device_width, device_height, page_scale}: what a person's
    // point was mapped on (sent).
    this.kept = []
    // waiting is each batch of a person's input that drew and no frame sent
    // yet shows, the oldest first, {epoch, seq, dispatched_ms, applied_ms}, at
    // most records. unasked is whether one was told since the newest capture
    // was asked, or waits past a screencast's first frame, the two captures
    // before it bracketing it (frame).
    this.waiting = []
    this.unasked = false
  }

  // batched is a batch of a person's input, an event of which drew, applied
  // at applied_ms after the relay handed it over at dispatched_ms: the first
  // frame asked at or after applied_ms shows it, and goes at once (rushed),
  // its tag listing it (shown).
  batched({ epoch, seq, dispatched_ms, applied_ms }) {
    this.waiting.push({ epoch, seq, dispatched_ms, applied_ms })
    if (this.waiting.length > this.records) this.waiting.shift()
    this.unasked = true
    this.slot()
  }

  // asked is page opening a dialog: on the page in view, no batch waiting is
  // tagged, since the frames that would show it come once the dialog is
  // answered and would count its time.
  asked(page) {
    if (page !== null && page === this.record?.page) this.waiting = []
  }

  // sent is the frame of boot and seq among the last kept, or undefined.
  sent(boot, seq) {
    return this.kept.find((f) => f.boot === boot && f.seq === seq)
  }

  // show is the page in view, a registry's record or undefined: told again
  // once its session opens.
  show(record) {
    this.record = record
    this.update()
  }

  // watched is the relay's newest watch, {on, fps}, or undefined once the
  // relay said bye or its connection closed: no frame_ack comes after it. A
  // slot waiting at another rate is timed again at this one.
  watched(watch) {
    const retimed = watch?.fps !== this.watch?.fps
    this.watch = watch
    if (watch === undefined) this.inFlight = undefined
    if (retimed) {
      this.clock.clearTimeout(this.slotTimer)
      this.slotTimer = undefined
    }
    this.update()
    if (retimed) this.slot()
  }

  // acked is the relay's frame_ack: the frame in flight, its post answered.
  acked(boot, seq) {
    const f = this.inFlight
    if (f === undefined || f.boot !== boot || f.seq !== seq) return
    this.inFlight = undefined
    this.slot()
  }

  close() {
    this.watched(undefined)
  }

  // update runs the screen where the page in view is watched and its session
  // open, on that page alone, and stops it anywhere else. A run opens with
  // its first capture, sent whatever it shows: the page as it is.
  update() {
    const record = this.watch?.on === true && this.record?.session !== undefined ? this.record : undefined
    if (this.run !== undefined && this.run.record === record && this.run.session === record?.session) return
    if (this.run !== undefined) this.stop(this.run)
    if (record === undefined) return
    const run = { record, session: record.session, stops: [], last: undefined, held: undefined, failed: false,
      capturing: false, casting: false, fresh: false, opened: undefined, still: undefined }
    this.run = run
    this.letGo(this.clock.now())
    run.stops.push(on(run.session, "Page.screencastFrame", guarded(this.log, "screen_failed", (f) => this.frame(run, f))))
    run.stops.push(on(run.session, "Page.frameResized", guarded(this.log, "screen_failed", () => this.resized(run))))
    run.stops.push(on(run.session, "Page.frameNavigated", guarded(this.log, "screen_failed", (e) => this.navigated(run, e))))
    this.slot()
  }

  // navigated is run's page committing a new document in its main frame: the
  // run starts again, as on a change of page, since Chromium may never answer
  // a call in flight on the document left, a capture's among them, and a
  // frame held of it shows a page gone. A frame inside the page restarts
  // nothing.
  navigated(run, e) {
    if (this.run !== run || e?.frame?.parentId !== undefined) return
    this.stop(run)
    this.update()
  }

  // stop ends run: its screencast stopped, where one runs, and a frame held
  // for its slot dropped.
  stop(run) {
    if (this.run !== run) return
    this.run = undefined
    for (const stop of run.stops) stop()
    run.held = undefined
    if (run.casting) this.uncast(run)
  }

  // slot opens once 1000/fps ms have passed since the last slot taken, or at
  // once for a batch of a person's input no frame shows yet (rushed), and no
  // frame sent awaits its frame_ack: a frame held is sent, or, while no
  // screencast runs, one capture is taken.
  slot() {
    if (this.inFlight !== undefined || this.watch === undefined) return
    const run = this.run
    const wait = this.rushed(run) ? 0 : this.lastSlot + 1000 / this.watch.fps - this.clock.now()
    if (wait > 0) {
      this.slotTimer ??= this.clock.setTimeout(
        guarded(this.log, "screen_failed", () => {
          this.slotTimer = undefined
          this.slot()
        }),
        wait,
      )
      return
    }
    this.clock.clearTimeout(this.slotTimer)
    this.slotTimer = undefined
    if (run?.held !== undefined) {
      const frame = run.held
      run.held = undefined
      return this.forward(frame)
    }
    if (run !== undefined && !run.casting && !run.capturing) this.background(this.shoot(run))
  }

  // rushed is whether a batch waiting opens the slot at once: a frame held
  // goes where it was asked at or after the oldest applied, and one asked
  // before every one waits its slot, since it may show the page before them;
  // with none held, a capture is taken where one waits unasked, so one that
  // fails or never fits is taken again no sooner.
  rushed(run) {
    if (this.waiting.length === 0) return false
    if (run?.held !== undefined) return run.held.asked >= this.waiting[0].applied_ms
    return this.unasked
  }

  // letGo drops each batch waiting that applied frames.tag_drop_ms or more
  // before at, when a page lying still changed or another came into view: the
  // change is taken as none of its doing, so a frame showing it tells nothing
  // of how fast the batch showed, and one whose own change a slow page drew
  // that late goes unmeasured.
  letGo(at) {
    while (this.waiting.length > 0 && at - this.waiting[0].applied_ms >= this.frames.tag_drop_ms) this.waiting.shift()
  }

  // shoot takes run's capture for its slot once its page's screencast,
  // where one was stopped, has said so: held to be sent unless it shows what
  // the capture before it did, where the page is still and a screencast
  // takes over. One that sends nothing else takes its slot, as a frame sent
  // does, so a page whose captures fail or never fit is captured no faster.
  async shoot(run) {
    run.capturing = true
    let shot
    try {
      await this.stopping.get(run.session)
      if (this.run === run) shot = await this.capture(run, this.frames.quality, 1)
    } finally {
      run.capturing = false
    }
    if (this.run !== run) return
    if (shot !== undefined && alike(shot, run.last)) return this.background(this.cast(run, shot))
    run.last = shot
    if (shot?.meta !== undefined) {
      return this.hold(run, { capture: "screenshot", record: run.record, jpeg: shot.jpeg, meta: shot.meta,
        asked: shot.asked })
    }
    this.lastSlot = this.clock.now()
    this.slot()
  }

  // capture is one capture of run's page, of its visual viewport fitted to
  // the frame's bound and scaled by scale, at quality, its metadata from the
  // same layout metrics: {jpeg, meta, page, quality, size, asked, answered},
  // size the width and height it was asked for, meta undefined where it is not
  // to be sent, asked and answered when it was; or undefined where a call
  // failed, logged once until a capture succeeds. One past the byte bound is
  // taken again at the oversize quality and scale. It is scaled, by a clip,
  // only where it must be: a scaled capture runs through device emulation.
  async capture(run, quality, scale) {
    const asked = this.clock.now()
    this.unasked = false
    let metrics
    let shot
    let size
    try {
      metrics = await send(run.session, "Page.getLayoutMetrics")
      if (this.run !== run) return undefined
      const view = metrics.cssVisualViewport
      const fit = Math.min(1, this.frames.max_width / view.clientWidth, this.frames.max_height / view.clientHeight)
      const scaled = fit * scale
      size = { width: Math.round(view.clientWidth * scaled), height: Math.round(view.clientHeight * scaled) }
      const params = { format: "jpeg", quality, captureBeyondViewport: false }
      if (scaled < 1) {
        params.clip = { x: view.pageX, y: view.pageY, width: view.clientWidth, height: view.clientHeight, scale: scaled }
      }
      shot = await send(run.session, "Page.captureScreenshot", params)
    } catch (err) {
      if (!run.failed) this.log("screen_failed", { call: "capture", error: describe(err) })
      run.failed = true
      return undefined
    }
    run.failed = false
    if (this.run !== run) return undefined
    const answered = this.clock.now()
    const jpeg = Buffer.from(String(shot?.data ?? ""), "base64")
    const page = {
      device_width: Math.round(metrics.cssLayoutViewport?.clientWidth),
      device_height: Math.round(metrics.cssLayoutViewport?.clientHeight),
      page_scale: metrics.cssVisualViewport?.scale,
    }
    if (jpeg.length > this.frames.max_bytes) {
      this.log("frame_oversize", { bytes: jpeg.length })
      if (quality !== this.frames.oversize_quality || scale !== this.frames.oversize_scale) {
        return this.capture(run, this.frames.oversize_quality, this.frames.oversize_scale)
      }
      return { jpeg, meta: undefined, page, quality, size, asked, answered }
    }
    const meta = this.within(jpeg, { at_ms: answered, ...page, offset_top: 0 })
    return { jpeg, meta, page, quality, size, asked, answered }
  }

  // cast starts run's screencast over its still page at the quality and
  // size of the capture that found it still, the size its bound, into which
  // the screencast fits the page as the capture was fitted, so its first
  // frame comes as that capture did. It is given every frame and nothing
  // that holds one back, since any frame after the first is a change, which
  // stops it. A start that fails ends the run.
  async cast(run, shot) {
    run.casting = true
    run.fresh = true
    run.still = shot.asked
    const params = {
      format: "jpeg",
      quality: shot.quality,
      maxWidth: shot.size.width,
      maxHeight: shot.size.height,
      everyNthFrame: 1,
    }
    try {
      await send(run.session, "Page.startScreencast", params)
    } catch (err) {
      this.log("screen_failed", { call: "start", error: describe(err) })
      this.stop(run)
    }
  }

  // frame is one screencast frame of run, acknowledged to Chromium as it
  // comes. A start's first is the page as it is, held for its slot once its
  // bytes are a JPEG the hub takes and its metadata within the wire's bounds;
  // past the byte bound it is dropped, since its replacement would be a
  // capture beside the screencast. It lists only the batches it may be the
  // first to show (below). A later one is a change, made when it was drawn,
  // unless it is alike the first: a scaled capture's emulation, undone after
  // it answers, can draw the still page again once the screencast runs. One
  // that comes once the screencast is stopping starts nothing.
  frame(run, f) {
    this.chromiumAck(run.session, f?.sessionId)
    if (this.run !== run || !run.casting) return
    const jpeg = Buffer.from(String(f?.data ?? ""), "base64")
    const m = f?.metadata
    const at = typeof m?.timestamp === "number" && m.timestamp > 0 ? Math.round(m.timestamp * 1000) : this.clock.now()
    if (!run.fresh) return alikeFrame(jpeg, m, run.opened) ? undefined : this.changed(run, at)
    run.fresh = false
    run.opened = { jpeg, metadata: m }
    if (jpeg.length > this.frames.max_bytes) return this.log("frame_oversize", { bytes: jpeg.length })
    const meta = this.within(jpeg, {
      at_ms: at,
      device_width: Math.round(m?.deviceWidth),
      device_height: Math.round(m?.deviceHeight),
      offset_top: Math.round(m?.offsetTop),
      page_scale: m?.pageScaleFactor,
    })
    if (meta === undefined) return
    // Two captures that agree, the still one and the one before it, bracket a
    // batch handed over once the one was answered and applied by the other's
    // asking: it drew nothing, so the first frame lists only the others applied
    // by its drawing, asked as the newest of them applied. A bracketed batch
    // after that waits for a change, unasked; one before it is let go, as a tag
    // lists batches in order. With none, the frame is asked as that capture
    // was, listing nothing and waiting its slot.
    const between = (b) => b.dispatched_ms >= run.last.answered && b.applied_ms <= run.still
    const newest = this.waiting.findLast((b) => b.applied_ms <= at && !between(b))
    this.waiting = this.waiting.filter((b) => !between(b) || b.applied_ms > (newest?.applied_ms ?? -Infinity))
    if (this.waiting.some(between)) this.unasked = true
    this.hold(run, { capture: "screencast", record: run.record, jpeg, meta, asked: newest?.applied_ms ?? run.last.asked })
  }

  // resized is run's page resized: a change while it is cast; every capture
  // reads the page's size afresh.
  resized(run) {
    if (this.run === run && run.casting) this.changed(run, this.clock.now())
  }

  // changed is run's page changed at at while cast: its screencast is stopped
  // at once, a first frame not yet sent dropped, and the captures take over at
  // the next slot, the first sent whatever it shows.
  changed(run, at) {
    this.letGo(at)
    run.held = undefined
    run.last = undefined
    this.uncast(run)
    this.slot()
  }

  // uncast stops run's screencast. The next capture of its page waits for
  // the answer, and no other page's does: the floor pin answers the stop of
  // a page whose main thread is busy only once it is free, and a crashed
  // page's never.
  uncast(run) {
    run.casting = false
    run.fresh = false
    const stopped = send(run.session, "Page.stopScreencast").catch((err) =>
      this.log("screen_failed", { call: "stop", error: describe(err) }),
    )
    this.stopping.set(run.session, stopped)
  }

  // within is meta with jpeg's own width and height, or undefined, logged,
  // where jpeg is no JPEG the hub takes or a field is past its bound.
  within(jpeg, meta) {
    const f = this.frames
    const size = jpegSize(jpeg, f.jpeg_header_bytes)
    if (size === undefined || size.width < 1 || size.width > f.max_width || size.height < 1 || size.height > f.max_height) {
      this.log("frame_dropped", { why: "not_jpeg" })
      return undefined
    }
    const device = (n, least) => Number.isInteger(n) && n >= least && n <= f.device_max
    const scaled = typeof meta.page_scale === "number" && meta.page_scale >= f.scale_min && meta.page_scale <= f.scale_max
    if (!device(meta.device_width, 1) || !device(meta.device_height, 1) || !device(meta.offset_top, 0) || !scaled) {
      this.log("frame_dropped", { why: "metadata" })
      return undefined
    }
    return { ...meta, width: size.width, height: size.height }
  }

  // hold keeps run's frame for the next slot.
  hold(run, frame) {
    run.held = frame
    this.slot()
  }

  // forward sends frame to the relay, numbered in its boot, tagged with the
  // batches it is the first to show.
  forward(frame) {
    const boot = this.boot()
    if (boot !== this.seqBoot) {
      this.seqBoot = boot
      this.seq = 0
    }
    this.seq += 1
    const { at_ms, width, height, device_width, device_height, offset_top, page_scale } = frame.meta
    const header = { t: "frame", v: 1, boot, seq: this.seq, tab: frame.record.id, capture: frame.capture, at_ms, width,
      height, device_width, device_height, offset_top, page_scale }
    const batch = this.shown(frame)
    if (batch !== undefined) header.batch = batch
    this.inFlight = { boot, seq: this.seq }
    this.lastSlot = this.clock.now()
    this.kept.push({ boot, seq: this.seq, tab: header.tab, device_width, device_height, page_scale })
    if (this.kept.length > this.frames.kept) this.kept.shift()
    this.emit(header, frame.jpeg)
  }

  // shown is the tag of the batches frame is the first to show, each waiting
  // that applied by when frame was asked: the newest's epoch; the seqs of that
  // epoch's, rising, the newest frames.tag_batches_max where more wait, an
  // older epoch's dropped with them, their hold over; and box_ms, frame's
  // at_ms less the newest's handover. undefined for none, or where box_ms
  // falls outside 0 to frames.box_ms_max, logged.
  shown(frame) {
    const shows = []
    while (this.waiting.length > 0 && this.waiting[0].applied_ms <= frame.asked) shows.push(this.waiting.shift())
    const newest = shows.at(-1)
    if (newest === undefined) return undefined
    const { epoch, seq, dispatched_ms } = newest
    const box_ms = frame.meta.at_ms - dispatched_ms
    if (!(box_ms >= 0 && box_ms <= this.frames.box_ms_max)) {
      this.log("tag_dropped", { epoch, seq, box_ms })
      return undefined
    }
    const seqs = shows.filter((b) => b.epoch === epoch).map((b) => b.seq)
    return { epoch, seqs: seqs.slice(-this.frames.tag_batches_max), box_ms }
  }

  // background runs promise unawaited, what it rejects with logged: a
  // rejection nobody handles would reach the model's next answer.
  background(promise) {
    promise.catch((err) => this.log("screen_failed", { error: describe(err) }))
  }

  // chromiumAck acknowledges a screencast frame to Chromium, a failure
  // logged: the session of a page gone answers none.
  chromiumAck(session, sessionId) {
    send(session, "Page.screencastFrameAck", { sessionId }).catch((err) =>
      this.log("screen_failed", { call: "ack", error: describe(err) }),
    )
  }
}

// alikeFrame is whether a screencast frame shows what the start's first did:
// the same bytes, of a page of the same size, offset and scale.
function alikeFrame(jpeg, m, opened) {
  if (opened === undefined || !jpeg.equals(opened.jpeg)) return false
  return ["deviceWidth", "deviceHeight", "offsetTop", "pageScaleFactor"].every((k) =>
    Object.is(m?.[k], opened.metadata?.[k]),
  )
}

// alike is whether shot shows what last did: the same bytes, of a page of
// the same size and scale.
function alike(shot, last) {
  if (last === undefined || !shot.jpeg.equals(last.jpeg)) return false
  return ["device_width", "device_height", "page_scale"].every((k) => Object.is(shot.page[k], last.page[k]))
}
