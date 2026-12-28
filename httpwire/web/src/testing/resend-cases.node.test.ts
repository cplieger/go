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
  let nothing = true;
  for (let sendings = 1; ; sendings++) {
    const a: ResendAnswer =
      c.answers[sendings - 1] ?? c.answers[c.answers.length - 1] ?? c.answers[0];
    now += a.afterMs ?? 0;
    const refused = a.kind === "refusal" ? a : undefined;
    if (a.kind === "success" || (sendings > 1 && gone !== undefined && refused?.code === gone)) {
      return { sendings, want: "done" };
    }
    const running = refused?.code === "idempotency_in_flight";
    nothing &&= refused?.noEffect === true && !running;
    const again =
      refused === undefined
        ? a.kind !== "other"
        : running ||
          refused.code === "outcome_unknown" ||
          refused.code === "store_unavailable" ||
          (refused.noEffect && refused.preLookup === true && [429, 503].includes(refused.status));
    const wait = Math.max(refused?.retryAfterMs ?? 0, pause);
    if (!again || now + wait >= until) {
      return { sendings, want: nothing ? "refused" : "mayHaveRun" };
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
