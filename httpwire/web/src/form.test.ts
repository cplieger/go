import { describe, expect, it } from "vitest";
import type { ErrorEnvelope } from "./envelope.js";
import { formErrors } from "./form.js";

interface Control {
  readonly name: string;
}

const name: Control = { name: "name" };
const key: Control = { name: "key" };

function lookupOf(
  controls: Readonly<Record<string, Control>>,
): (path: string) => Control | undefined {
  return (path) => (Object.hasOwn(controls, path) ? controls[path] : undefined);
}

function envelope(fields?: ErrorEnvelope["fields"]): ErrorEnvelope {
  const env: ErrorEnvelope = {
    code: "bad_body",
    message: "Some fields need a fix.",
    remediation: "Fix the fields named and send again.",
    request_id: "req-1",
  };
  if (fields !== undefined) {
    env.fields = fields;
  }
  return env;
}

describe("formErrors", () => {
  it("puts each field error the form knows at its control, in the envelope's order", () => {
    const got = formErrors(
      envelope([
        { path: "items[1].key", code: "required", message: "Enter a key." },
        {
          path: "name",
          code: "range",
          message: "1 to 64 characters",
          range: { min: 1, max: 64, of: "characters" },
        },
      ]),
      lookupOf({ "items[1].key": key, name }),
    );
    expect(got.errors).toEqual([
      { field: key, message: "Enter a key." },
      { field: name, message: "1 to 64 characters" },
    ]);
  });

  it("gives a path the form does not know to the form as a whole", () => {
    const got = formErrors(
      envelope([
        { path: "items[2].value", code: "required", message: "Enter a value." },
        { path: "name", code: "required", message: "Enter a name." },
        { path: "", code: "malformed", message: "The body is not JSON." },
      ]),
      lookupOf({ name }),
    );
    expect(got.errors).toEqual([
      { message: "Enter a value." },
      { field: name, message: "Enter a name." },
      { message: "The body is not JSON." },
    ]);
  });

  it("joins the errors of one control into one sentence list, since a control shows one error", () => {
    const got = formErrors(
      envelope([
        { path: "name", code: "range", message: "1 to 64 characters" },
        { path: "items[1].key", code: "required", message: "Enter a key." },
        { path: "name", code: "pattern", message: "Use letters and digits only." },
        { path: "name.first", code: "required", message: "Enter a first name." },
      ]),
      lookupOf({ name, "name.first": name, "items[1].key": key }),
    );
    expect(got.errors).toEqual([
      {
        field: name,
        message: "1 to 64 characters Use letters and digits only. Enter a first name.",
      },
      { field: key, message: "Enter a key." },
    ]);
  });

  it("gives a refusal that names no field to the form with the envelope's message", () => {
    const env = envelope();
    env.code = "stale_version";
    env.message = "These settings changed on another device.";
    expect(formErrors(env, lookupOf({ name })).errors).toEqual([
      { message: "These settings changed on another device." },
    ]);
    env.fields = [];
    expect(formErrors(env, lookupOf({ name })).errors).toEqual([
      { message: "These settings changed on another device." },
    ]);
  });

  it("keeps the message, the remediation and the request id", () => {
    const got = formErrors(
      envelope([{ path: "items[1].key", code: "required", message: "Enter a key." }]),
      lookupOf({}),
    );
    expect(got.message).toBe("Some fields need a fix.");
    expect(got.remediation).toBe("Fix the fields named and send again.");
    expect(got.requestId).toBe("req-1");
  });

  it("asks the lookup only for the paths the envelope names", () => {
    const asked: string[] = [];
    formErrors(
      envelope([
        { path: "a", code: "required", message: "x" },
        { path: "b[0]", code: "required", message: "y" },
      ]),
      (path) => {
        asked.push(path);
        return undefined;
      },
    );
    expect(asked).toEqual(["a", "b[0]"]);
  });
});
