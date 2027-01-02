/**
 * Dictation in the browser as the kit's transport: the microphone's sound to the
 * recognizer's worker and its words back. A refusal before the first word hands
 * over to the next route (the browser's own recognition); nothing later does.
 */
import type {
  DictationErrorCode,
  DictationTransport,
  DictationTransportEvents,
} from "@crewlethq/ui";
import type { DictationFile, DictationOffer, DictationPack } from "~/contract/dictation.ts";

/** An open source of the microphone's frames, from `audio.ts` or a test's double. */
export interface PcmCapture {
  switchStream(stream: MediaStream): void;
  stop(): void;
}

/** The worker as this uses it, so a test can stand in for it. */
export interface RecognizerWorker {
  onmessage: ((event: MessageEvent) => void) | null;
  onerror: ((event: ErrorEvent) => void) | null;
  postMessage(message: unknown, transfer?: Transferable[]): void;
  terminate(): void;
}

export interface TransportDeps {
  /** Whether the node says it hands out the recognizer now (the viewer's `dictation`). */
  available(): boolean;
  /** The files this node has (`offer.ts`). */
  offer(): Promise<DictationOffer>;
  /** The language to dictate in, among those a node offers. */
  language(codes: readonly string[]): string | undefined;
  /** Starts the worker (`workerAddress.ts`). */
  worker(): RecognizerWorker;
  capture(stream: MediaStream, onFrame: (pcm: ArrayBuffer) => void): Promise<PcmCapture>;
}

/** What the worker says of a session (`recognizer.js`). */
interface Heard {
  id: number;
  preparing?: number | null;
  ready?: boolean;
  partial?: string;
  final?: string;
  done?: boolean;
  failed?: string;
}

/**
 * How long the worker outlives a dictation: a second one in this time starts at
 * once, and after it the 100 MB or more a language takes are the browser's again.
 */
export const KEEP_MS = 2 * 60_000;

/** The one worker, with the language pack it holds. */
interface Host {
  worker: RecognizerWorker;
  pack: string;
  loaded: boolean;
}

interface Files {
  module: DictationFile;
  relaxed_module: DictationFile;
  voice_detector: DictationFile;
  pack: DictationPack;
}

export function createTransport(deps: TransportDeps): DictationTransport {
  let host: Host | null = null;
  let leaving: ReturnType<typeof setTimeout> | undefined;
  let session: Session | null = null;
  let sessions = 0;

  const retire = () => {
    clearTimeout(leaving);
    host?.worker.terminate();
    host = null;
  };

  /** The worker for a pack: the one there is where it holds it, else a new one. */
  const hostFor = (pack: string): Host => {
    clearTimeout(leaving);
    if (host?.pack !== pack) {
      retire();
      host = { worker: deps.worker(), pack, loaded: false };
    }
    return host!;
  };

  /** A session is over: the worker stays a while, or goes now where it is no use to the next. */
  const release = (of: Session, broken: boolean) => {
    if (session === of) session = null;
    clearTimeout(leaving);
    if (!host) return;
    if (broken || !host.loaded) retire();
    else leaving = setTimeout(retire, KEEP_MS);
  };

  class Session {
    readonly id = ++sessions;
    /** Before the recognizer is ready: a refusal here hands over. */
    private opening = true;
    private ended = false;
    private host: Host | null = null;
    private capture: PcmCapture | null = null;
    private settle: (() => void) | null = null;
    private flushed: (() => void) | null = null;
    /** What was said while the list of files was asked for. */
    private early: ArrayBuffer[] = [];

    constructor(
      private readonly events: DictationTransportEvents,
      private stream: MediaStream,
    ) {}

    /** Settles once the recognizer is ready, says it is loading, or can't work here. */
    open(): Promise<void> {
      const settled = new Promise<void>((resolve) => {
        this.settle = resolve;
      });
      void this.listen();
      void this.load();
      return settled;
    }

    /** The microphone from the press on, so the first words are kept while the worker starts. */
    private async listen(): Promise<void> {
      const { stream } = this;
      try {
        const capture = await deps.capture(stream, (pcm) => this.frame(pcm));
        if (this.ended || this.flushed) return capture.stop();
        this.capture = capture;
        if (this.stream !== stream) capture.switchStream(this.stream);
      } catch {
        this.fail(this.opening ? "unavailable" : "dropped");
      }
    }

    private async load(): Promise<void> {
      let files: Files | null = null;
      let language: string | undefined;
      try {
        const { packs, ...common } = await deps.offer();
        language = deps.language(packs.flatMap((p) => p.languages));
        const pack = packs.find((p) => language !== undefined && p.languages.includes(language));
        if (pack) files = { ...common, pack };
      } catch {
        // Nothing to run: said below, as a language this node has no pack for is.
      }
      if (this.ended) return;
      if (!files) return this.fail("unavailable");
      try {
        this.host = hostFor(files.pack.path);
      } catch {
        return this.fail("unavailable");
      }
      const { worker } = this.host;
      worker.onmessage = (event: MessageEvent<Heard>) => {
        if (event.data.id === this.id) this.receive(event.data);
      };
      worker.onerror = () => this.fail(this.opening ? "unavailable" : "dropped");
      worker.postMessage({ id: this.id, files, language });
      for (const pcm of this.early) this.frame(pcm);
      this.early = [];
      if (this.flushed) worker.postMessage({ id: this.id, finish: true });
    }

    private frame(pcm: ArrayBuffer): void {
      if (this.ended) return;
      if (this.host) this.host.worker.postMessage({ id: this.id, sound: pcm }, [pcm]);
      else this.early.push(pcm);
    }

    private receive(heard: Heard): void {
      if (this.ended) return;
      if (heard.preparing !== undefined) {
        this.events.preparing?.(heard.preparing ?? undefined);
        this.settled();
      } else if (heard.ready) {
        this.opening = false;
        this.host!.loaded = true;
        this.events.ready?.();
        this.settled();
      } else if (heard.partial !== undefined) this.events.partial(heard.partial);
      else if (heard.final !== undefined) this.events.final(heard.final);
      else if (heard.done) this.close(false);
      else if (heard.failed !== undefined) {
        console.warn("dictation:", heard.failed);
        this.fail(this.opening ? "unavailable" : "dropped");
      }
    }

    private settled(): void {
      this.settle?.();
      this.settle = null;
    }

    private fail(code: DictationErrorCode): void {
      if (this.ended) return;
      const waiting = this.flushed !== null;
      this.close(true);
      if (!waiting) this.events.error(code);
    }

    /** Ends the session, once. */
    private close(broken: boolean): void {
      this.ended = true;
      this.capture?.stop();
      this.capture = null;
      this.early = [];
      release(this, broken);
      this.flushed?.();
      this.flushed = null;
      this.settled();
    }

    switchStream(stream: MediaStream): void {
      this.stream = stream;
      this.capture?.switchStream(stream);
    }

    /** Stops listening and waits for the last words. */
    flush(): Promise<void> {
      if (this.ended) return Promise.resolve();
      this.capture?.stop();
      this.capture = null;
      return new Promise<void>((resolve) => {
        this.flushed = resolve;
        this.host?.worker.postMessage({ id: this.id, finish: true });
      });
    }

    cancel(): void {
      if (this.ended) return;
      this.host?.worker.postMessage({ id: this.id, cancel: true });
      this.close(false);
    }
  }

  return {
    picksDevice: false,
    available: deps.available,
    start(_deviceId, events, stream) {
      session?.cancel();
      // It hears the kit's open microphone; with none there is nothing to hear.
      if (!stream) return Promise.reject(new Error("no microphone stream"));
      session = new Session(events, stream);
      return session.open();
    },
    switchStream(stream) {
      if (stream) session?.switchStream(stream);
    },
    flush: () => session?.flush() ?? Promise.resolve(),
    cancel: () => session?.cancel(),
  };
}
