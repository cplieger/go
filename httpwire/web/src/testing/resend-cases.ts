/** What one sending of a write gets back. */
export type ResendAnswer =
  | {
      /**
       * `lost`: the connection failed, or the client's own timeout ended the wait. `cut`: an
       * answer began and broke off. `proxy`: a 502, 503 or 504 that is no error envelope.
       * `other`: any other answer that is neither a declared success nor an error envelope, such
       * as a redirect or a proxy's web page. `success`: a declared success.
       */
      readonly kind: "lost" | "cut" | "proxy" | "other" | "success";
      /** How long after the sending it came, in milliseconds; 0 when absent. */
      readonly afterMs?: number;
    }
  | {
      /** An error envelope. */
      readonly kind: "refusal";
      readonly status: number;
      readonly code: string;
      /** Whether the row's `noEffect` lists the code. */
      readonly noEffect: boolean;
      /** Whether the row's `preLookup` lists it; false when absent. */
      readonly preLookup?: boolean;
      readonly retryAfterMs?: number;
      readonly afterMs?: number;
    };

/** A write whose answer may be lost, what each sending of it gets, and how it has to end. */
export interface ResendCase {
  readonly name: string;
  readonly method: "POST" | "PUT" | "DELETE";
  /** The spec's `replay`: under a key, under a tag, or absent on a write never sent again. */
  readonly replay?: { readonly windowMs: number } | { readonly tag: true; readonly gone?: string };
  /** The answer to each sending, in order. The last one stands for every later sending. */
  readonly answers: readonly [ResendAnswer, ...ResendAnswer[]];
  /** How many times the client sends the write in all, the person's own press included. */
  readonly sendings: number;
  /**
   * `done`: it is saved, and nobody hears of the trouble. `refused`: nothing was done, and the
   * person sees the refusal. `mayHaveRun`: the person hears that it may have been done, and the
   * page reads what is there now.
   */
  readonly want: "done" | "refused" | "mayHaveRun";
}

const KEY = { windowMs: 600_000 } as const;
const TAG = { tag: true } as const;
const GONE = { tag: true, gone: "note_missing" } as const;
const STALE = { kind: "refusal", status: 412, code: "stale_version", noEffect: true } as const;
const MISSING = { kind: "refusal", status: 404, code: "note_missing", noEffect: true } as const;
const BUSY = {
  kind: "refusal",
  status: 429,
  code: "rate_limited",
  noEffect: true,
  preLookup: true,
} as const;
const CLOSED = { kind: "refusal", status: 503, code: "store_unavailable", noEffect: true } as const;

/**
 * How a client ends a write whose answer may be lost: the rules of "Sending a write again", which
 * every API's document carries. The pauses are 1, 2, 4 seconds and so on.
 */
export const RESEND_CASES: readonly ResendCase[] = [
  {
    name: "a save under a tag: the answer is lost, then it is known again",
    method: "PUT",
    replay: TAG,
    answers: [{ kind: "lost" }, { kind: "success" }],
    sendings: 2,
    want: "done",
  },
  {
    name: "a write under a key: the answer is lost, then the kept one comes",
    method: "POST",
    replay: KEY,
    answers: [{ kind: "lost" }, { kind: "success" }],
    sendings: 2,
    want: "done",
  },
  {
    name: "a write with neither is not sent again",
    method: "POST",
    answers: [{ kind: "lost" }],
    sendings: 1,
    want: "mayHaveRun",
  },
  {
    name: "an answer that breaks off is no answer",
    method: "PUT",
    replay: TAG,
    answers: [{ kind: "cut" }, { kind: "success" }],
    sendings: 2,
    want: "done",
  },
  {
    name: "a proxy's own 502 is no answer",
    method: "POST",
    replay: KEY,
    answers: [{ kind: "proxy" }, { kind: "success" }],
    sendings: 2,
    want: "done",
  },
  {
    name: "outcome_unknown is asked again",
    method: "POST",
    replay: KEY,
    answers: [
      { kind: "refusal", status: 502, code: "outcome_unknown", noEffect: false },
      { kind: "success" },
    ],
    sendings: 2,
    want: "done",
  },
  {
    name: "the first sending still runs: the client waits as long as it is told",
    method: "POST",
    replay: KEY,
    answers: [
      { kind: "lost" },
      {
        kind: "refusal",
        status: 409,
        code: "idempotency_in_flight",
        noEffect: true,
        retryAfterMs: 20_000,
      },
      { kind: "success" },
    ],
    sendings: 3,
    want: "done",
  },
  {
    name: "the first sending still runs past its own time: the pauses go on",
    method: "POST",
    replay: { windowMs: 60_000 },
    answers: [
      { kind: "lost" },
      {
        kind: "refusal",
        status: 409,
        code: "idempotency_in_flight",
        noEffect: true,
        retryAfterMs: 1,
      },
    ],
    sendings: 5,
    want: "mayHaveRun",
  },
  {
    name: "another sending of it still runs, and the time is short",
    method: "POST",
    replay: { windowMs: 60_000 },
    answers: [
      {
        kind: "refusal",
        status: 409,
        code: "idempotency_in_flight",
        noEffect: true,
        retryAfterMs: 90_000,
      },
    ],
    sendings: 1,
    want: "mayHaveRun",
  },
  {
    name: "a store that is still closed is asked again",
    method: "PUT",
    replay: TAG,
    answers: [{ ...CLOSED, retryAfterMs: 5000 }, { kind: "success" }],
    sendings: 2,
    want: "done",
  },
  {
    name: "too many requests at this moment",
    method: "POST",
    replay: KEY,
    answers: [
      { ...BUSY, retryAfterMs: 2000 },
      { ...BUSY, retryAfterMs: 1000 },
      { kind: "success" },
    ],
    sendings: 3,
    want: "done",
  },
  {
    name: "the app's own refusal at 503 is an answer",
    method: "POST",
    replay: KEY,
    answers: [
      { kind: "refusal", status: 503, code: "queue_full", noEffect: true, retryAfterMs: 1000 },
    ],
    sendings: 1,
    want: "refused",
  },
  {
    name: "a store that stays closed past the time: nothing was done",
    method: "PUT",
    replay: TAG,
    answers: [{ ...CLOSED, retryAfterMs: 300_000 }],
    sendings: 1,
    want: "refused",
  },
  {
    name: "a store that was closed, and then somebody else was faster",
    method: "PUT",
    replay: TAG,
    answers: [{ ...CLOSED, retryAfterMs: 5000 }, STALE],
    sendings: 2,
    want: "refused",
  },
  {
    name: "a store that was closed, and then the server fails",
    method: "PUT",
    replay: TAG,
    answers: [
      { ...CLOSED, retryAfterMs: 5000 },
      { kind: "refusal", status: 500, code: "internal_error", noEffect: false },
    ],
    sendings: 2,
    want: "mayHaveRun",
  },
  {
    name: "a proxy's sign-in page is no success and no reason to send again",
    method: "PUT",
    replay: TAG,
    answers: [{ kind: "other" }],
    sendings: 1,
    want: "mayHaveRun",
  },
  {
    name: "somebody else was faster, and the first sending says so",
    method: "PUT",
    replay: TAG,
    answers: [STALE],
    sendings: 1,
    want: "refused",
  },
  {
    name: "somebody saved after the lost answer",
    method: "PUT",
    replay: TAG,
    answers: [{ kind: "lost" }, STALE],
    sendings: 2,
    want: "mayHaveRun",
  },
  {
    name: "the sign-in changed after the lost answer",
    method: "POST",
    replay: KEY,
    answers: [
      { kind: "lost" },
      {
        kind: "refusal",
        status: 409,
        code: "idempotency_credential_changed",
        noEffect: true,
      },
    ],
    sendings: 2,
    want: "mayHaveRun",
  },
  {
    name: "the app was updated after the lost answer",
    method: "POST",
    replay: KEY,
    answers: [
      { kind: "lost" },
      { kind: "refusal", status: 409, code: "wire_mismatch", noEffect: true },
    ],
    sendings: 2,
    want: "mayHaveRun",
  },
  {
    name: "a repeat that fails in the server",
    method: "PUT",
    replay: TAG,
    answers: [
      { kind: "lost" },
      { kind: "refusal", status: 500, code: "internal_error", noEffect: false },
    ],
    sendings: 2,
    want: "mayHaveRun",
  },
  {
    name: "a DELETE whose thing is gone on the repeat is done",
    method: "DELETE",
    replay: GONE,
    answers: [{ kind: "lost" }, MISSING],
    sendings: 2,
    want: "done",
  },
  {
    name: "a DELETE whose thing was gone before is refused",
    method: "DELETE",
    replay: GONE,
    answers: [MISSING],
    sendings: 1,
    want: "refused",
  },
  {
    name: "a DELETE that gets another 404 on the repeat",
    method: "DELETE",
    replay: GONE,
    answers: [
      { kind: "lost" },
      { kind: "refusal", status: 404, code: "not_found", noEffect: false },
    ],
    sendings: 2,
    want: "mayHaveRun",
  },
  {
    name: "2 minutes under a tag, with 30 seconds of patience for each sending",
    method: "PUT",
    replay: TAG,
    answers: [{ kind: "lost", afterMs: 30_000 }],
    sendings: 4,
    want: "mayHaveRun",
  },
  {
    name: "half of a window of one minute under a key",
    method: "POST",
    replay: { windowMs: 60_000 },
    answers: [{ kind: "lost" }],
    sendings: 5,
    want: "mayHaveRun",
  },
];
