// LatestPresentationMailbox is the uplink input: it keeps only the newest
// presentation intent, so a slow uplink never replays superseded ones.
export class LatestPresentationMailbox {
  #closed = false;
  #pending = null;
  #waiter = null;

  offer(value) {
    if (this.#closed) return false;
    if (this.#waiter) {
      const resolve = this.#waiter;
      this.#waiter = null;
      resolve({ value, done: false });
    } else {
      this.#pending = value;
    }
    return true;
  }

  close() {
    if (this.#closed) return;
    this.#closed = true;
    this.#pending = null;
    if (this.#waiter) {
      const resolve = this.#waiter;
      this.#waiter = null;
      resolve({ value: undefined, done: true });
    }
  }

  [Symbol.asyncIterator]() {
    return {
      next: () => {
        if (this.#pending !== null) {
          const value = this.#pending;
          this.#pending = null;
          return Promise.resolve({ value, done: false });
        }
        if (this.#closed) return Promise.resolve({ value: undefined, done: true });
        return new Promise(resolve => { this.#waiter = resolve; });
      },
    };
  }
}
