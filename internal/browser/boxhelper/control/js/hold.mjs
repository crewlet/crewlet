// hold.mjs: a person's hold on the box's browser, as the supervisor keeps it
// for the job a relay names. Placed and restated by that job's relay on
// relay.sock, it refuses every call of the job's model in the engine's words:
// arming while a call of the job runs, held once none does, and a call still
// running at the arming bound cut off. It ends at an ended of its epoch, at a
// hold of epoch 0, at a later epoch, at another job's hello on either socket,
// at the supervisor's stop, and, unrestated for its time to live, by lapsing.
// internal/browser/boxhelper/control's package doc carries the argument.

// WORDS are a hold's three sentences, the engine's: for a call refused while
// held, for one cut off at the arming bound, and for an end the box never
// heard.
const WORDS = ["refusal", "cut", "lost"]

// HOLD_KEYS are the keys a hold record declares: its type and version, and
// what a hold is.
const HOLD_KEYS = new Set(["t", "v", "job", "epoch", "ttl_ms", ...WORDS])

// Hold is one supervisor's hold, of at most one job at a time, every timer on
// clock. bounds is launch.json's control: arm_limit_ms, how long a hold arms
// before it cuts the job's calls off; ttl_max_ms, the most a hold's time to
// live may be; and words_bytes, the most each sentence may take. cut(job,
// text) cuts off the calls in flight on job's model connection, changed() is
// told whenever what state() answers changes, placed(job, epoch) of every
// hold placed, and over(job, epoch, lost, refusal) of every end, with the
// hold's own words for an end the box never heard and for a refused call.
export class Hold {
  constructor({ clock, log, bounds, cut, changed, placed = () => {}, over }) {
    this.clock = clock
    this.log = log
    this.bounds = bounds
    this.cutCalls = cut
    this.changed = changed
    this.placed = placed
    this.over = over
    // live is the hold: the record as last restated, its phase, and its
    // timers, ttl and, while arming, arming.
    this.live = undefined
    // newest is the latest epoch of each job placed or ended in this boot,
    // the one job's at a time: a lower one is a stale hub's, and the same one
    // once its ended came a lease that will never live again.
    this.newest = { job: undefined, epoch: 0, ended: false }
    // flight is the model connection's job and its calls in flight.
    this.flight = { job: undefined, n: 0 }
  }

  // restated is a hold record from the relay of job, taken whole or answered
  // with why not: the relay is then to be cut off. A hold of epoch 0 ends the
  // live one; one of the live epoch renews it, restarting its time to live
  // with the words it restates; a later one ends the live hold and is placed,
  // one change of the state; an earlier one of the same job, or the same once
  // its ended came, is ignored.
  restated(job, h) {
    if (Object.keys(h).some((key) => !HOLD_KEYS.has(key))) return "bad_hold"
    if (h.epoch === 0) return void this.end("released")
    const refused = this.check(job, h)
    if (refused !== undefined) return refused
    const newest = this.newest
    if (newest.job === job && (h.epoch < newest.epoch || (h.epoch === newest.epoch && newest.ended))) return undefined
    const live = this.live
    if (live !== undefined && live.job === job && live.epoch === h.epoch) {
      this.clock.clearTimeout(live.ttl)
      Object.assign(live, this.recordOf(h))
      live.ttl = this.clock.setTimeout(() => this.end("lapsed"), h.ttl_ms)
      return undefined
    }
    this.drop("superseded")
    this.place(job, h)
    return undefined
  }

  // check is why h, from the relay of job, is no hold this box takes, or
  // undefined: its job the relay's own, an epoch of at least 1, a time to
  // live within ttl_max_ms, and each sentence 1 to words_bytes bytes.
  check(job, h) {
    if (h.job !== job) return "hold_of_another_job"
    if (!Number.isInteger(h.epoch) || h.epoch < 1) return "bad_hold"
    if (!Number.isInteger(h.ttl_ms) || h.ttl_ms < 1 || h.ttl_ms > this.bounds.ttl_max_ms) return "bad_hold"
    for (const key of WORDS) {
      const text = h[key]
      if (typeof text !== "string" || text === "" || Buffer.byteLength(text) > this.bounds.words_bytes) return "bad_hold"
    }
    return undefined
  }

  // recordOf is what of h a live hold keeps.
  recordOf(h) {
    return { job: h.job, epoch: h.epoch, ttl_ms: h.ttl_ms, refusal: h.refusal, cut: h.cut, lost: h.lost }
  }

  // place makes h the live hold: arming where its job's model connection
  // has a call in flight, held where it has none.
  place(job, h) {
    const arming = this.flight.job === job && this.flight.n > 0
    const live = { ...this.recordOf(h), phase: arming ? "arming" : "held" }
    live.ttl = this.clock.setTimeout(() => this.end("lapsed"), h.ttl_ms)
    if (arming) live.arming = this.clock.setTimeout(() => this.armed(), this.bounds.arm_limit_ms)
    this.live = live
    this.newest = { job, epoch: h.epoch, ended: false }
    this.log("hold_placed", { epoch: h.epoch, phase: live.phase })
    this.placed(job, h.epoch)
    this.changed()
  }

  // closed is an ended of job's epoch from its relay: the live hold of that
  // epoch ends, and an epoch at or past the newest placed is never placed
  // again, its lease being one that will not live again.
  closed(job, epoch) {
    if (this.newest.job !== job || epoch >= this.newest.epoch) this.newest = { job, epoch, ended: true }
    if (this.live?.job === job && this.live.epoch === epoch) this.end("ended")
  }

  // armed is the arming bound reached: the job's calls still running are cut
  // off with the hold's own words, and the hold is held.
  armed() {
    const live = this.live
    if (live?.phase !== "arming") return
    live.phase = "held"
    live.arming = undefined
    this.log("hold_cut", { epoch: live.epoch })
    this.cutCalls(live.job, live.cut)
    this.changed()
  }

  // relayed is a relay of job saying its hello: a hold of another job ends.
  relayed(job) {
    if (this.live !== undefined && this.live.job !== job) this.end("other_job")
  }

  // model is the model connection's job, undefined once it closed: a hold of
  // another job ends, and the connection begins with no call in flight.
  model(job) {
    if (job !== undefined && this.live !== undefined && this.live.job !== job) this.end("other_job")
    this.flown(job, 0)
  }

  // flown is the calls in flight on job's model connection: an arming hold of
  // that job, or of a job no connection now serves, is held at none.
  flown(job, n) {
    this.flight = { job, n }
    const live = this.live
    if (live?.phase !== "arming" || (n > 0 && job === live.job)) return
    this.clock.clearTimeout(live.arming)
    live.arming = undefined
    live.phase = "held"
    this.log("hold_armed", { epoch: live.epoch })
    this.changed()
  }

  // gate is the refusal of a call of job's model, while a hold of job lives,
  // arming or held: the engine's words, never forwarded.
  gate(job) {
    return this.live !== undefined && this.live.job === job ? this.live.refusal : undefined
  }

  // end ends the live hold, why one of ended, released, lapsed, other_job or
  // stopped, and tells over and then changed of it.
  end(why) {
    if (this.drop(why)) this.changed()
  }

  // drop ends the live hold as end does, why one of end's or superseded, and
  // tells over of it but not changed: a later epoch placed over it at once is
  // one change of what state() answers, as no state shows a moment with no
  // hold between them (restated). It answers whether a hold lived.
  drop(why) {
    const live = this.live
    if (live === undefined) return false
    this.clock.clearTimeout(live.ttl)
    if (live.arming !== undefined) this.clock.clearTimeout(live.arming)
    this.live = undefined
    this.log("hold_ended", { epoch: live.epoch, why })
    this.over(live.job, live.epoch, live.lost, live.refusal)
    return true
  }

  // close ends the live hold at the supervisor's stop.
  close() {
    this.end("stopped")
  }

  // state is the hold as the box's state reports it, {job, epoch, phase}, or
  // undefined with none.
  state() {
    const live = this.live
    return live === undefined ? undefined : { job: live.job, epoch: live.epoch, phase: live.phase }
  }
}
