import { describe, expect, it } from "vitest";

import { RESEND_CASES, type ResendAnswer, type ResendCase } from "./resend-cases.js";

// The rules of docs/concepts/resend.md in their order, so a case that breaks one shows here and
// not in a client.
function run(c: ResendCase): { sendings: number; want: ResendCase["want"] } {
  const { replay } = c;
  const until = replay === undefined ? 0 : "tag" in replay ? 120_000 : replay.windowMs / 2;
  const gone = replay !== undefined && "tag" in replay ? replay.gone : undefined;
  let now = 0;
  let pause = 1000;
  let uncertain = false;
  for (let sendings = 1; ; sendings++) {
    const a: ResendAnswer =
      c.answers[sendings - 1] ?? c.answers[c.answers.length - 1] ?? c.answers[0];
    now += a.afterMs ?? 0;
    let wait = pause;
    if (a.kind === "success") {
      return { sendings, want: "done" };
    }
    if (a.kind === "refusal" && a.code !== "outcome_unknown") {
      if (sendings > 1 && a.code === gone) {
        return { sendings, want: "done" };
      }
      const again =
        a.code === "idempotency_in_flight" || (a.noEffect && [429, 503].includes(a.status));
      if (!again) {
        return { sendings, want: uncertain ? "mayHaveRun" : "refused" };
      }
      wait = a.retryAfterMs ?? pause;
    } else {
      uncertain = true;
    }
    if (now + wait >= until) {
      return { sendings, want: uncertain ? "mayHaveRun" : "refused" };
    }
    now += wait;
    pause *= 2;
  }
}

describe("RESEND_CASES", () => {
  it.each(RESEND_CASES.map((c) => [c.name, c] as const))("%s", (_, c) => {
    expect(run(c)).toEqual({ sendings: c.sendings, want: c.want });
  });

  it("names each case once", () => {
    expect(new Set(RESEND_CASES.map((c) => c.name)).size).toBe(RESEND_CASES.length);
  });
});
