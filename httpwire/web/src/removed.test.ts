import { describe, expect, it } from "vitest";
import testingIndex from "./testing/index.ts?raw";
import transportFixture from "./testing/transport-fixture.ts?raw";
import transportTest from "./testing/transport.test.ts?raw";
import transportTypes from "./testing/transport.ts?raw";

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

// client-contract "The expected account": one rule, reactive's, with no none realm, generation or
// account-changed hook.
describe("the browser account state", () => {
  it.each(["TransportNone", "TransportCredential", "TransportSession"])(
    "%s is not exported",
    (name) => {
      expect(testingIndex).not.toMatch(new RegExp(`\\b${name}\\b`));
    },
  );

  it.each(["superseded", "onAccountChanged", "generation", "credential"])(
    "%s is gone from the fixture's types",
    (name) => {
      expect(transportTypes).not.toContain(name);
    },
  );
});
