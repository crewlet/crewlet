import { act } from "@testing-library/react";

/** A stand-in IntersectionObserver whose sections come near, or leave, only when a case says so. */
export class NearBy {
  static made: NearBy[] = [];
  targets: Element[] = [];
  constructor(
    private readonly said: IntersectionObserverCallback,
    /** What the observer was made with: its root, margin and thresholds. */
    readonly options?: IntersectionObserverInit,
  ) {
    NearBy.made.push(this);
  }
  observe(el: Element) {
    this.targets.push(el);
  }
  unobserve() {}
  disconnect() {
    this.targets = [];
  }
  takeRecords() {
    return [];
  }
  /** Say the sections of `paths` came within one view. */
  static near(...paths: string[]) {
    NearBy.say(true, paths);
  }
  /** Say the sections of `paths` left it. */
  static away(...paths: string[]) {
    NearBy.say(false, paths);
  }
  private static say(isIntersecting: boolean, paths: string[]) {
    for (const o of NearBy.made) {
      const entries = o.targets
        .filter((t) => paths.includes((t as HTMLElement).dataset.path ?? ""))
        .map((target) => ({ target, isIntersecting }) as unknown as IntersectionObserverEntry);
      if (entries.length > 0) act(() => o.said(entries, o as unknown as IntersectionObserver));
    }
  }
}
