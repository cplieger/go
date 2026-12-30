import { afterEach, expect, it } from "vitest";
import { createHost } from "./host.js";
import { endWorld, pass, world } from "./test-helpers/page.js";
import { LIVE, NOW } from "./test-helpers/server.js";

afterEach(endWorld);

it("a tab that comes gets the last word with its time, and none once the line is lost", async () => {
  const w = world("tasks");
  const attach = createHost(JSON.stringify([LIVE, NOW].map((p) => new URL(p, location.href).href)));
  const come = (): unknown[] => {
    const heard: unknown[] = [];
    const port = {
      onmessage: null as ((ev: unknown) => void) | null,
      postMessage: (m: unknown) => heard.push(m),
    };
    attach(port as unknown as MessagePort);
    port.onmessage?.({ data: { kinds: ["tasks"] } });
    return heard;
  };
  const heardAt = Date.now();
  const one = come();
  await pass(10_000);
  const word = { at: new Map([["tasks", "a.1"]]), account: null, heardAt };
  expect(one).toEqual([{ here: true }, word]);
  expect(come()[0]).toEqual(word);
  w.server.line = w.server.now = 502;
  w.server.cut();
  await pass(1000);
  expect(come()[0]).toEqual({ here: true });
});
