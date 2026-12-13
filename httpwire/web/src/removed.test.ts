import { describe, expect, it } from "vitest";
import { WIRE_CODES } from "./codes.js";
import headers from "./headers.ts?raw";
import mainIndex from "./index.ts?raw";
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

// client-contract: the caller supplies `opts.key`, and the key minter is reactive's.
describe("the key minter", () => {
  it.each(["newIdempotencyKey", "idempotencyKeyHeader"])("%s is gone", (name) => {
    expect(mainIndex).not.toMatch(new RegExp(`\\b${name}\\b`));
    expect(headers).not.toMatch(new RegExp(`\\b${name}\\b`));
  });

  it("leaves no key corpus behind", () => {
    expect(Object.keys(import.meta.glob("../testdata/*.json"))).not.toContain(
      "../testdata/idempotency-keys.json",
    );
  });

  // Its one reader was the action layer's prepare step.
  it("takes declared out of TransportSpec", () => {
    expect(transportTypes).not.toMatch(/\breadonly declared\b/);
  });
});

// A form's error mapping belongs to the form library that renders it, so the wire package has none.
describe("the form error mapping", () => {
  it.each(["formErrors", "FormErrors", "FormFieldError", "FormWideError"])(
    "%s is not exported",
    (name) => {
      expect(mainIndex).not.toMatch(new RegExp(`\\b${name}\\b`));
    },
  );

  it("leaves no form module behind", () => {
    expect(Object.keys(import.meta.glob("./*.ts"))).not.toContain("./form.ts");
  });
});

// The server refuses a page breaking the list rules before writing it, and a pager is the caller's.
describe("the list pager", () => {
  it.each(["checkListAnswer", "pages", "ListAnswer"])("%s is not exported", (name) => {
    expect(mainIndex).not.toMatch(new RegExp(`\\b${name}\\b`));
  });

  it("leaves no list module behind", () => {
    expect(Object.keys(import.meta.glob("./*.ts"))).not.toContain("./list.ts");
  });
});

// An open check's answer is its app's own type, so the wire package holds none to rules.
describe("the open check", () => {
  it.each([
    "CHECK_ANSWERS",
    "checkChecked",
    "NOT_STORED",
    "CheckAnswer",
    "Checked",
    "NotStored",
    "SourceCheck",
  ])("%s is not exported", (name) => {
    expect(mainIndex).not.toMatch(new RegExp(`\\b${name}\\b`));
  });

  it("leaves no check module behind", () => {
    expect(Object.keys(import.meta.glob("./*.ts"))).not.toContain("./checked.ts");
  });

  it("leaves no check corpus behind", () => {
    expect(Object.keys(import.meta.glob("../testdata/*.json"))).not.toContain(
      "../testdata/checked.json",
    );
  });
});

// Restore runs with the app stopped, so no server answers maintenance.
describe("maintenance", () => {
  it("is not a wire code", () => {
    expect(WIRE_CODES).not.toContain("maintenance");
  });
});

// A record is checked against its credential and fingerprint alone, so none is stale or expired.
describe("the record cross-check codes", () => {
  it.each(["idempotency_record_stale", "idempotency_record_expired"])(
    "%s is not a wire code",
    (code) => {
      expect(WIRE_CODES).not.toContain(code);
    },
  );
});

// errcode's field fact: the envelope's field types are named as the Go ones are.
describe("the field error types", () => {
  it.each(["FieldError", "FieldRange"])("%s is not exported", (name) => {
    expect(mainIndex).not.toMatch(new RegExp(`\\b${name}\\b`));
  });
});
