import { afterEach, describe, expect, it } from "vitest";
import { createFeedSession } from "../test-helpers/feed-client.js";
import hooksUrl from "../test-helpers/worker-entry.ts?sharedworker&url";
import {
  CASE_MS,
  QUIET_MS,
  STORE,
  fixtureUrl,
  listenings,
  pageOpener,
  queries,
  sleep,
  waitFor,
} from "./test-helpers/feed-cases.js";

const fixture = import.meta.env["SSE_FIXTURE"];
const sharedWorker = typeof SharedWorker !== "undefined";
const HB = 300;

const { open, detachAll } = pageOpener(hooksUrl);
afterEach(detachAll);

describe.skipIf(!fixture)("a row deleted while a tab was out of reach", () => {
  it.skipIf(!sharedWorker)(
    "is gone from a tab that slept past its line to the shared worker, once it wakes",
    async () => {
      const session = await createFeedSession(fixtureUrl(), [STORE]);
      await session.commit("store", [{ kind: "runs", key: "r1", value: "a" }]);
      const awake = open(session, { heartbeatMs: HB });
      const slept = open(session, { heartbeatMs: HB });
      const rowsAwake = await awake.watch("runs");
      const rowsSlept = await slept.watch("runs");
      await waitFor(
        "both listening frames",
        () => listenings(awake) === 1 && listenings(slept) === 1,
      );
      expect([...rowsSlept.rows]).toEqual([["r1", "a"]]);
      const { connects } = await session.state();

      slept.sleep(true);
      await waitFor("the line to end", () => awake.events.some((e) => e.kind === "port_expired"));
      await session.commit("store", [{ kind: "runs", key: "r1", removed: true }]);
      await waitFor("the deletion in the other tab", () => rowsAwake.rows.size === 0);
      await sleep(QUIET_MS);
      expect([...rowsSlept.rows]).toEqual([["r1", "a"]]);

      slept.sleep(false);
      await waitFor("the deletion in the tab that slept", () => rowsSlept.rows.size === 0);
      await sleep(QUIET_MS);
      // Its own catch-up brought it, from where it stood, with no new connection.
      expect(await queries(session)).toEqual([
        ["store", 101, ["runs"], "rows"],
        ["store", 101, ["runs"], "rows"],
      ]);
      expect([rowsAwake.rereads, rowsSlept.rereads]).toEqual([0, 0]);
      expect((await session.state()).connects).toBe(connects);
    },
    CASE_MS,
  );

  it(
    "is gone from a tab with a stream of its own, once that stream is back",
    async () => {
      const session = await createFeedSession(fixtureUrl(), [STORE]);
      await session.commit("store", [{ kind: "runs", key: "r1", value: "a" }]);
      const page = open(session, { supported: false });
      const runs = await page.watch("runs");
      await waitFor("the listening frame", () => listenings(page) === 1);
      await session.hold();
      await session.drop(false);
      await session.commit("store", [{ kind: "runs", key: "r1", removed: true }]);
      await sleep(QUIET_MS);
      expect([...runs.rows]).toEqual([["r1", "a"]]);

      await session.release();
      await waitFor("the deletion", () => runs.rows.size === 0);
      expect(page.attachment.mode()).toBe("fallback");
      expect(await queries(session)).toEqual([["store", 101, ["runs"], "rows"]]);
      expect(runs.rereads).toBe(0);
    },
    CASE_MS,
  );
});
