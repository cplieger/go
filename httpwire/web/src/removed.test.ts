import { describe, expect, it } from "vitest";
import transportFixture from "./testing/transport-fixture.ts?raw";
import transportTest from "./testing/transport.test.ts?raw";

// client-contract "What pins it": transport.json is the fixture's one hand-written source, and no
// test compares two copies.
describe("the transport fixture's second source", () => {
  it("is gone from transport-fixture.ts", () => {
    expect(transportFixture).not.toMatch(/\bexchanges:/);
  });

  it("is compared by no test", () => {
    expect(transportTest).not.toContain("transport.json");
  });
});
