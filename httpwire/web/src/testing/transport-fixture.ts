import { createFakeServer, type GeneratedEndpoint } from "./fake.js";
import type {
  TransportAnswer,
  TransportCase,
  TransportCredential,
  TransportFixture,
  TransportNone,
  TransportOptions,
  TransportRequest,
  TransportSession,
  TransportSpec,
  TransportWant,
} from "./transport.js";

// The rows' decoders, written as the generated client writes them: required members checked,
// and a row with several success statuses switching on the status.
function record(v: unknown): Readonly<Record<string, unknown>> {
  if (typeof v !== "object" || v === null) {
    throw new TypeError("not an object");
  }
  return v as Readonly<Record<string, unknown>>;
}

function text(o: Readonly<Record<string, unknown>>, name: string): string {
  const v = o[name];
  if (typeof v !== "string") {
    throw new TypeError(`${name} is not a string`);
  }
  return v;
}

interface Note {
  readonly id: string;
  readonly text: string;
  readonly tag: string;
}

function decodeNote(v: unknown): Note {
  const o = record(v);
  return { id: text(o, "id"), text: text(o, "text"), tag: text(o, "tag") };
}

interface User {
  readonly id: string;
  readonly name: string;
}

function decodeUser(v: unknown, status: number): User {
  if (status !== 201 && status !== 200) {
    throw new TypeError(`users.register declares no status ${String(status)}`);
  }
  const o = record(v);
  return { id: text(o, "id"), name: text(o, "name") };
}

interface Nudge {
  readonly kind: string;
}

function decodeNudge(v: unknown, status: number): Nudge | undefined {
  if (status === 204) {
    return undefined;
  }
  if (status !== 200) {
    throw new TypeError(`events.wait declares no status ${String(status)}`);
  }
  return { kind: text(record(v), "kind") };
}

interface Session {
  readonly hint: string;
}

function decodeSession(v: unknown): Session {
  return { hint: text(record(v), "hint") };
}

function decodeFile(v: unknown): Blob {
  if (!(v instanceof Blob)) {
    throw new TypeError("not a Blob");
  }
  return v;
}

// account_mismatch is on every row's union (httpwire's everyRowUnion).
const READ_CODES = ["account_mismatch", "not_found", "rate_limited"];
const SAVE_CODES = [
  "account_mismatch",
  "bad_body",
  "if_match_invalid",
  "if_match_required",
  "not_found",
  "stale_version",
  "wire_mismatch",
];
const REGISTER_CODES = [
  "account_mismatch",
  "bad_body",
  "idempotency_in_flight",
  "idempotency_key_invalid",
  "idempotency_key_required",
  "idempotency_key_reused",
  "wire_mismatch",
];
const WAIT_CODES = ["account_mismatch", "held_limit"];
const FILE_CODES = ["account_mismatch", "not_found"];
const SESSION_CODES = ["account_mismatch", "bad_body", "wire_mismatch"];

const endpoints: Readonly<Record<string, GeneratedEndpoint<unknown>>> = {
  "notes.read": {
    name: "notes.read",
    method: "GET",
    path: "/api/notes/{id}",
    decode: decodeNote,
    codes: READ_CODES,
    statuses: [200],
  },
  "notes.save": {
    name: "notes.save",
    method: "PUT",
    path: "/api/notes/{id}",
    decode: decodeNote,
    codes: SAVE_CODES,
    statuses: [200],
  },
  "users.register": {
    name: "users.register",
    method: "POST",
    path: "/api/users",
    decode: decodeUser,
    codes: REGISTER_CODES,
    statuses: [201, 200],
  },
  "events.wait": {
    name: "events.wait",
    method: "GET",
    path: "/api/events/wait",
    decode: decodeNudge,
    codes: WAIT_CODES,
    statuses: [200, 204],
  },
  "files.read": {
    name: "files.read",
    method: "GET",
    path: "/api/files/{id}",
    decode: decodeFile,
    codes: FILE_CODES,
    statuses: [200],
  },
  "session.change": {
    name: "session.change",
    method: "POST",
    path: "/api/session",
    decode: decodeSession,
    codes: SESSION_CODES,
    statuses: [200],
  },
};

const WIRE = "0123456789abcdef";
const KEY = "00000000-0000-4000-8000-000000000000";
const TAG = '"0123456789abcdef.7"';
const NONE = { query: [], headers: [] };

// Each spec's noEffect and preLookup are the catalog's NoEffect and PreLookup flags of its codes.
const readSpec: TransportSpec = {
  method: "GET",
  path: "/api/notes/n1",
  operation: "notes.read",
  route: "GET /api/notes/{id}",
  answers: { 200: { body: "json" } },
  declared: NONE,
  codes: READ_CODES,
  noEffect: ["account_mismatch", "rate_limited"],
  preLookup: ["account_mismatch", "rate_limited"],
};

const saveSpec = (text: string): TransportSpec => ({
  method: "PUT",
  path: "/api/notes/n1",
  operation: "notes.save",
  route: "PUT /api/notes/{id}",
  headers: { "If-Match": TAG },
  body: { kind: "json", value: { text } },
  answers: { 200: { body: "json" } },
  declared: NONE,
  codes: SAVE_CODES,
  noEffect: [
    "account_mismatch",
    "bad_body",
    "if_match_invalid",
    "if_match_required",
    "stale_version",
    "wire_mismatch",
  ],
  preLookup: [
    "account_mismatch",
    "bad_body",
    "if_match_invalid",
    "if_match_required",
    "wire_mismatch",
  ],
});

const registerSpec: TransportSpec = {
  method: "POST",
  path: "/api/users",
  operation: "users.register",
  route: "POST /api/users",
  body: { kind: "json", value: { name: "ada" } },
  answers: { 201: { body: "json" }, 200: { body: "json" } },
  declared: NONE,
  codes: REGISTER_CODES,
  noEffect: REGISTER_CODES,
  preLookup: [
    "account_mismatch",
    "bad_body",
    "idempotency_key_invalid",
    "idempotency_key_required",
    "wire_mismatch",
  ],
  replay: { windowMs: 90_000 },
};

const waitSpec: TransportSpec = {
  method: "GET",
  path: "/api/events/wait",
  operation: "events.wait",
  route: "GET /api/events/wait",
  answers: { 200: { body: "json" }, 204: { body: "none" } },
  declared: NONE,
  codes: WAIT_CODES,
  noEffect: WAIT_CODES,
  preLookup: WAIT_CODES,
};

const fileSpec: TransportSpec = {
  method: "GET",
  path: "/api/files/f1",
  operation: "files.read",
  route: "GET /api/files/{id}",
  answers: { 200: { body: "bytes", types: ["text/plain"] } },
  declared: NONE,
  codes: FILE_CODES,
  noEffect: ["account_mismatch"],
  preLookup: ["account_mismatch"],
};

const sessionSpec = (hint: string): TransportSpec => ({
  method: "POST",
  path: "/api/session",
  operation: "session.change",
  route: "POST /api/session",
  body: { kind: "json", value: { hint } },
  answers: { 200: { body: "json" } },
  setsAccount: true,
  declared: NONE,
  codes: SESSION_CODES,
  noEffect: SESSION_CODES,
  preLookup: SESSION_CODES,
});

const readRequest: TransportRequest = { method: "GET", path: "/api/notes/n1", headers: {} };
const saveRequest: TransportRequest = {
  method: "PUT",
  path: "/api/notes/n1",
  headers: { "Content-Type": "application/json", "If-Match": TAG, "Wire-Version": WIRE },
};
const registerRequest: TransportRequest = {
  method: "POST",
  path: "/api/users",
  headers: {
    "Content-Type": "application/json",
    "Idempotency-Key": `"${KEY}"`,
    "Wire-Version": WIRE,
  },
};
const waitRequest: TransportRequest = { method: "GET", path: "/api/events/wait", headers: {} };
const fileRequest: TransportRequest = { method: "GET", path: "/api/files/f1", headers: {} };

const NOTE = { id: "n1", text: "first", tag: "0123456789abcdef.7" };
const JSON_HEADERS = {
  "Content-Type": "application/json",
  "Wire-Version": WIRE,
  "X-Request-Id": "req-1",
};
const TEXT_HEADERS = { "Content-Type": "text/plain", "Wire-Version": WIRE };
// A well-formed version other than the bundle's, as a newer server stamps it.
const NEWER = "fedcba9876543210";
const WIRE_FORMS = {
  absent: null,
  malformed: "0123456789ABCDEF",
  doubled: `${WIRE}, ${WIRE}`,
  another: NEWER,
} as const;

// Rule 1's names the transport sets, each refused as a row header.
const TRANSPORT_SET = [
  "Content-Type",
  "If-None-Match",
  "Idempotency-Key",
  "Wire-Version",
  "Account-Expect",
  "Authorization",
  "Proxy-Authorization",
  "Cookie",
];

// A refusal from an access-style guard with a code no row of this fixture declares.
const SESSION_EXPIRED: TransportAnswer = {
  kind: "raw",
  status: 401,
  headers: JSON_HEADERS,
  body: '{"code":"session_expired","message":"session expired","remediation":"Sign in again.","request_id":"req-1"}',
};

const RATE_LIMITED = (ms: number | undefined): TransportCase["want"] => ({
  ok: false,
  failure: "http",
  status: 429,
  code: "rate_limited",
  noEffect: true,
  preLookup: true,
  ...(ms === undefined ? {} : { retryAfterMs: ms }),
});

const invalidCase = (
  name: string,
  spec: TransportSpec,
  opts?: TransportOptions,
): TransportCase => ({
  name,
  spec,
  ...(opts === undefined ? {} : { opts }),
  exchanges: [],
  want: { ok: false, failure: "invalid", status: 0 },
});

// Two canonical hints ("The hint": 22 base64url characters), and "" signed out.
const A = "AAAAAAAAAAAAAAAAAAAAAA";
const B = "BBBBBBBBBBBBBBBBBBBBBA";
const UNKNOWN = "unknown";

const expectHeader = (account: string): Readonly<Record<string, string>> =>
  account === UNKNOWN ? {} : { "Account-Expect": `"${account}"` };
const readAs = (account: string): TransportRequest => ({
  ...readRequest,
  headers: expectHeader(account),
});
const saveAs = (account: string): TransportRequest => ({
  ...saveRequest,
  headers: { ...saveRequest.headers, ...expectHeader(account) },
});
const sessionAs = (account: string): TransportRequest => ({
  method: "POST",
  path: "/api/session",
  headers: { "Content-Type": "application/json", "Wire-Version": WIRE, ...expectHeader(account) },
});
const at = (account: string, generation: number) => ({ account, generation });
const realm = (
  account: string,
  generation: number,
  more?: Omit<TransportSession, "mode" | "account" | "generation">,
): TransportOptions => ({ account: { mode: "session", account, generation, ...more } });
const superseded = (status: number, sent: boolean, otherAccount: boolean): TransportWant => ({
  ok: false,
  failure: "superseded",
  status,
  sent,
  otherAccount,
});
const MISMATCH: TransportAnswer = { kind: "refuse", code: "account_mismatch" };
const OK_NOTE: TransportWant = { ok: true, status: 200, data: NOTE };

// client-contract "What pins it", the expected account: each case a fake fetch can build.
function accountCases(): TransportCase[] {
  const note: TransportAnswer = { kind: "answer", status: 200, data: NOTE };
  const signIn = (hint: string): TransportAnswer => ({
    kind: "answer",
    status: 200,
    data: { hint },
    accountHint: hint,
  });
  return [
    {
      name: "a first read signed out adopts signed out",
      spec: readSpec,
      opts: realm(UNKNOWN, 0),
      exchanges: [{ request: readAs(UNKNOWN), answer: note }],
      want: OK_NOTE,
      calls: { onAccountChanged: 1 },
      account: at("", 0),
    },
    {
      name: "a first read signed in adopts its account",
      spec: readSpec,
      opts: realm(UNKNOWN, 0),
      exchanges: [{ request: readAs(UNKNOWN), account: A, answer: note }],
      want: OK_NOTE,
      calls: { onAccountChanged: 1 },
      account: at(A, 0),
    },
    {
      name: "a first read after a sibling adopted the same account is delivered",
      spec: readSpec,
      opts: realm(UNKNOWN, 0, { then: at(A, 0) }),
      exchanges: [{ request: readAs(UNKNOWN), account: A, answer: note }],
      want: OK_NOTE,
    },
    {
      name: "a first read after a sibling adopted another account is superseded",
      spec: readSpec,
      opts: realm(UNKNOWN, 0, { then: at(B, 0) }),
      exchanges: [{ request: readAs(UNKNOWN), account: A, answer: note }],
      want: superseded(200, true, false),
    },
    invalidCase("a session write without expect is invalid", saveSpec("second"), realm(A, 0)),
    invalidCase(
      "a session write expecting an unknown account is invalid",
      saveSpec("second"),
      realm(UNKNOWN, 0, { expect: at(UNKNOWN, 0) }),
    ),
    {
      name: "a sign-in moves the account and returns its own arm",
      spec: sessionSpec(A),
      opts: realm("", 0, { expect: at("", 0) }),
      exchanges: [{ request: sessionAs(""), answer: signIn(A) }],
      want: { ok: true, status: 200, data: { hint: A } },
      calls: { onAccountChanged: 1 },
      account: at(A, 1),
    },
    {
      name: "a sign-in sent before another move is superseded",
      spec: sessionSpec(A),
      opts: realm("", 0, { expect: at("", 0), then: at(B, 1) }),
      exchanges: [{ request: sessionAs(""), answer: signIn(A) }],
      want: superseded(200, true, false),
    },
    {
      name: "a send suspended across a restore is superseded, not sent",
      spec: saveSpec("second"),
      opts: realm(A, 1, { expect: at(A, 0) }),
      exchanges: [],
      want: superseded(0, false, false),
    },
    {
      name: "a signed-out write after a restore, before the re-read, is not sent",
      spec: saveSpec("second"),
      opts: realm("", 1, { expect: at("", 0) }),
      exchanges: [],
      want: superseded(0, false, false),
    },
    {
      name: "a signed-out write after the re-read meeting B's account_mismatch is superseded",
      spec: saveSpec("second"),
      opts: realm("", 1, { expect: at("", 1) }),
      exchanges: [{ request: saveAs(""), account: B, answer: MISMATCH }],
      want: superseded(409, true, true),
      calls: { onAccountChanged: 1 },
      account: at(B, 2),
    },
    {
      name: "a write under A meeting B's account_mismatch after a read moved to B has no otherAccount",
      spec: saveSpec("second"),
      opts: realm(A, 0, { expect: at(A, 0), then: at(B, 1) }),
      exchanges: [{ request: saveAs(A), account: B, answer: MISMATCH }],
      want: superseded(409, true, false),
    },
    {
      name: "a frozen first read restored after a sign-in never adopts its answer",
      spec: readSpec,
      opts: realm(UNKNOWN, 0, { then: at(UNKNOWN, 1) }),
      exchanges: [{ request: readAs(UNKNOWN), account: A, answer: note }],
      want: superseded(200, true, false),
    },
    {
      name: "account_mismatch naming the request's own account is http",
      spec: readSpec,
      opts: realm(A, 0),
      exchanges: [{ request: readAs(A), account: A, answer: MISMATCH }],
      want: {
        ok: false,
        failure: "http",
        status: 409,
        code: "account_mismatch",
        noEffect: true,
        preLookup: true,
      },
    },
    {
      name: "a signed-in read of a Public row is delivered",
      spec: waitSpec,
      opts: realm(A, 0),
      exchanges: [
        {
          request: { ...waitRequest, headers: expectHeader(A) },
          account: A,
          answer: { kind: "answer", status: 200, data: { kind: "changed" } },
        },
      ],
      want: { ok: true, status: 200, data: { kind: "changed" } },
    },
    {
      name: "a hintless refusal to a first read after a sibling adopted B is http",
      spec: readSpec,
      opts: realm(UNKNOWN, 0, { then: at(B, 0) }),
      exchanges: [
        {
          request: readAs(UNKNOWN),
          answer: { kind: "refuse", code: "rate_limited", headers: { "Account-Hint": null } },
        },
      ],
      want: RATE_LIMITED(undefined),
    },
    {
      name: "a write carrying A after another tab signed in as B is otherAccount",
      spec: saveSpec("second"),
      opts: realm(A, 0, { expect: at(A, 0) }),
      exchanges: [{ request: saveAs(A), account: B, answer: MISMATCH }],
      want: superseded(409, true, true),
      calls: { onAccountChanged: 1 },
      account: at(B, 1),
    },
    {
      name: "a write queued under A sent after the move is not sent",
      spec: saveSpec("second"),
      opts: realm(B, 1, { expect: at(A, 0) }),
      exchanges: [],
      want: superseded(0, false, false),
    },
    {
      name: "a late answer from before the move is superseded",
      spec: readSpec,
      opts: realm(A, 0, { then: at(B, 1) }),
      exchanges: [{ request: readAs(A), account: A, answer: note }],
      want: superseded(200, true, false),
    },
    {
      name: "a sign-out moves the account to signed out",
      spec: sessionSpec(""),
      opts: realm(A, 0, { expect: at(A, 0) }),
      exchanges: [{ request: sessionAs(A), account: A, answer: signIn("") }],
      want: { ok: true, status: 200, data: { hint: "" } },
      calls: { onAccountChanged: 1 },
      account: at("", 1),
    },
    {
      name: "a sign-in whose body fails to decode still moves the account",
      spec: sessionSpec(A),
      opts: realm("", 0, { expect: at("", 0) }),
      exchanges: [
        {
          request: sessionAs(""),
          answer: {
            kind: "raw",
            status: 200,
            headers: { ...JSON_HEADERS, "Account-Hint": `"${A}"` },
            body: '{"account":"a"}',
          },
        },
      ],
      want: { ok: false, failure: "decode", status: 200 },
      calls: { onAccountChanged: 1 },
      account: at(A, 1),
    },
    {
      name: "a read after a lost sign-in meets account_mismatch and is superseded",
      spec: readSpec,
      opts: realm("", 0),
      exchanges: [{ request: readAs(""), account: A, answer: MISMATCH }],
      want: superseded(409, true, true),
      calls: { onAccountChanged: 1 },
      account: at(A, 1),
    },
    {
      name: "a read after its own session was revoked moves to signed out",
      spec: readSpec,
      opts: realm(A, 0),
      exchanges: [{ request: readAs(A), answer: MISMATCH }],
      want: superseded(409, true, true),
      calls: { onAccountChanged: 1 },
      account: at("", 1),
    },
    {
      name: "a malformed Account-Hint moves nothing",
      spec: readSpec,
      opts: realm(A, 0),
      exchanges: [
        {
          request: readAs(A),
          account: A,
          answer: { kind: "answer", status: 200, data: NOTE, headers: { "Account-Hint": B } },
        },
      ],
      want: OK_NOTE,
    },
    {
      name: "a throwing onAccountChanged is reported and the account still moves",
      spec: readSpec,
      opts: { ...realm(UNKNOWN, 0), throwingHooks: true },
      exchanges: [{ request: readAs(UNKNOWN), account: A, answer: note }],
      want: OK_NOTE,
      calls: { onAccountChanged: 1, reported: 1 },
      account: at(A, 0),
    },
  ];
}

// Two principals of one issuer, and an Authorization rotated under the first.
const P1 = { principal: "cli:p1", authorization: "Bearer test-key-1" };
const P2 = { principal: "cli:p2", authorization: "Bearer test-key-2" };
const P1_ROTATED = { principal: "cli:p1", authorization: "Bearer test-key-3" };
// Each credential() answer the transport reads as none.
const BAD_CREDENTIALS: readonly (readonly [string, TransportCredential])[] = [
  ["throwing", { throws: true }],
  ["answering null", null],
  ["with an empty principal", { principal: "", authorization: P1.authorization }],
  ["with an empty authorization", { principal: P1.principal, authorization: "" }],
  ["with a principal without a colon", { principal: "cli", authorization: P1.authorization }],
  ["with a principal without an issuer", { principal: ":p1", authorization: P1.authorization }],
  ["with a principal without an id", { principal: "cli:", authorization: P1.authorization }],
];

const credentialed = (
  credential: TransportCredential,
  more?: Omit<TransportNone, "mode" | "credential">,
): TransportOptions => ({ account: { mode: "none", credential, ...more } });
const withAuthorization = (req: TransportRequest, authorization: string): TransportRequest => ({
  ...req,
  headers: { ...req.headers, Authorization: authorization },
});

// client-contract "What pins it", the `none` realm and its credential: each case a fake fetch can
// build.
function credentialCases(): TransportCase[] {
  const note: TransportAnswer = { kind: "answer", status: 200, data: NOTE };
  const read1 = withAuthorization(readRequest, P1.authorization);
  return [
    {
      name: "a credentialed read sends its Authorization and no Account-Expect",
      spec: readSpec,
      opts: credentialed(P1),
      exchanges: [{ request: read1, answer: note }],
      want: OK_NOTE,
    },
    {
      name: "a credentialed write expecting its principal is delivered",
      spec: saveSpec("second"),
      opts: credentialed(P1, { expect: P1.principal }),
      exchanges: [{ request: withAuthorization(saveRequest, P1.authorization), answer: note }],
      want: OK_NOTE,
    },
    invalidCase(
      "a credentialed write without expect is invalid",
      saveSpec("second"),
      credentialed(P1),
    ),
    invalidCase(
      "setsAccount in a credentialed none realm is invalid",
      sessionSpec(A),
      credentialed(P1, { expect: P1.principal }),
    ),
    {
      name: "a principal changed before the first send is superseded, not sent",
      spec: saveSpec("second"),
      opts: credentialed(P2, { expect: P1.principal }),
      exchanges: [],
      want: superseded(0, false, true),
    },
    {
      name: "a principal changed across a reload is superseded, not sent",
      spec: registerSpec,
      opts: { key: KEY, ...credentialed(P2, { expect: P1.principal }) },
      exchanges: [],
      want: superseded(0, false, true),
    },
    {
      name: "a principal changed during the body read is otherAccount",
      spec: readSpec,
      opts: credentialed(P1, { then: P2 }),
      exchanges: [{ request: read1, answer: note }],
      want: superseded(200, true, true),
    },
    {
      name: "a principal changed before a send's network failure is otherAccount",
      spec: saveSpec("second"),
      opts: credentialed(P1, { expect: P1.principal, then: P2 }),
      exchanges: [
        {
          request: withAuthorization(saveRequest, P1.authorization),
          answer: { kind: "network" },
        },
      ],
      want: superseded(0, true, true),
    },
    {
      name: "a rotated authorization under one principal is delivered",
      spec: readSpec,
      opts: credentialed(P1, { then: P1_ROTATED }),
      exchanges: [{ request: read1, answer: note }],
      want: OK_NOTE,
    },
    ...BAD_CREDENTIALS.map(([how, bad]) =>
      invalidCase(`a credential() ${how} at send is invalid`, readSpec, credentialed(bad)),
    ),
    ...BAD_CREDENTIALS.map(([how, bad]): TransportCase => ({
      name: `a credential() ${how} after fetch is superseded without otherAccount`,
      spec: readSpec,
      opts: credentialed(P1, { then: bad }),
      exchanges: [{ request: read1, answer: note }],
      want: superseded(200, true, false),
    })),
  ];
}

// Each answer kind under each Wire-Version form, on a read and a write: rule 5 accepts only the
// bundle's version on a write and any well-formed one on a read.
function wireCases(): TransportCase[] {
  return Object.entries(WIRE_FORMS).flatMap(([form, v]): TransportCase[] => {
    const another = v === NEWER;
    const calls = another ? { calls: { onWireChanged: 1 } } : {};
    const headers = { "Wire-Version": v };
    return [
      {
        name: `a read's success with Wire-Version ${form}`,
        spec: readSpec,
        exchanges: [
          { request: readRequest, answer: { kind: "answer", status: 200, data: NOTE, headers } },
        ],
        want: another
          ? { ok: true, status: 200, data: NOTE }
          : { ok: false, failure: "unexpected", status: 200 },
        ...calls,
      },
      {
        name: `a read's refusal with Wire-Version ${form}`,
        spec: readSpec,
        exchanges: [
          { request: readRequest, answer: { kind: "refuse", code: "not_found", headers } },
        ],
        want: another
          ? {
              ok: false,
              failure: "http",
              status: 404,
              code: "not_found",
              noEffect: false,
              preLookup: false,
            }
          : { ok: false, failure: "unexpected", status: 404 },
        ...calls,
      },
      {
        name: `a write's success with Wire-Version ${form}`,
        spec: saveSpec("second"),
        exchanges: [
          {
            request: saveRequest,
            answer: { kind: "answer", status: 200, data: NOTE, headers },
          },
        ],
        want: { ok: false, failure: "unexpected", status: 200 },
        ...calls,
      },
      {
        name: `a write's refusal with Wire-Version ${form}`,
        spec: saveSpec("second"),
        exchanges: [
          { request: saveRequest, answer: { kind: "refuse", code: "stale_version", headers } },
        ],
        want: { ok: false, failure: "unexpected", status: 412 },
        ...calls,
      },
    ];
  });
}

/**
 * The shared contract cases of a transport, over six rows: a read whose tag a save sends as
 * `If-Match`, a `Keyed` 201-or-200 write, a held 200-or-204 read, a text download and a
 * `setsAccount` sign-in. httpwire's Go test holds every header they send to its parse and every
 * flag to its catalog.
 */
export const TRANSPORT_FIXTURE: TransportFixture = {
  wireVersion: WIRE,
  errorCodes: {
    account_mismatch: {
      status: 409,
      remediation:
        "Another account is signed in on this server now; reload, then act again as that account or sign in again.",
    },
    bad_body: {
      status: 400,
      remediation: "Fix the request body as the fields describe, then resend it.",
    },
    held_limit: {
      status: 429,
      remediation: "Wait for an open request or stream to end, then retry.",
    },
    idempotency_in_flight: {
      status: 409,
      remediation:
        "Wait, then resend with the same Idempotency-Key to get the first request's answer.",
    },
    idempotency_key_invalid: {
      status: 400,
      remediation: 'Send the key as a quoted string: Idempotency-Key: "<key>".',
    },
    idempotency_key_required: {
      status: 400,
      remediation: 'Resend with an Idempotency-Key header: Idempotency-Key: "<key>".',
    },
    idempotency_key_reused: {
      status: 422,
      remediation:
        "This key was used for a different request. Correct the request and resend it under its own key, or use a new key only for a different action.",
    },
    if_match_invalid: {
      status: 400,
      remediation: "Send If-Match as the quoted tag a read of the row returned.",
    },
    if_match_required: {
      status: 428,
      remediation: "Read the row, then resend with If-Match set to the tag the read returned.",
    },
    not_found: { status: 404, remediation: "Check the path; nothing is served at it." },
    rate_limited: { status: 429, remediation: "Wait for the Retry-After delay, then retry." },
    stale_version: {
      status: 412,
      remediation: "Read the row again, reapply the change, and resend with the new tag.",
    },
    wire_mismatch: {
      status: 409,
      remediation: "Reload the client: the server's API changed since it loaded.",
    },
  },
  endpoints,
  cases: [
    {
      name: "read answers the tag a save sends",
      spec: readSpec,
      exchanges: [{ request: readRequest, answer: { kind: "answer", status: 200, data: NOTE } }],
      want: { ok: true, status: 200, data: NOTE },
    },
    {
      name: "save sends the read's tag as If-Match",
      spec: saveSpec("second"),
      exchanges: [
        {
          request: saveRequest,
          answer: {
            kind: "answer",
            status: 200,
            data: { id: "n1", text: "second", tag: "0123456789abcdef.8" },
          },
        },
      ],
      want: {
        ok: true,
        status: 200,
        data: { id: "n1", text: "second", tag: "0123456789abcdef.8" },
      },
    },
    {
      name: "save over a newer tag is stale",
      spec: saveSpec("third"),
      exchanges: [{ request: saveRequest, answer: { kind: "refuse", code: "stale_version" } }],
      want: {
        ok: false,
        failure: "http",
        status: 412,
        code: "stale_version",
        noEffect: true,
        preLookup: false,
      },
    },
    {
      name: "register first run answers 201",
      spec: registerSpec,
      opts: { key: KEY },
      exchanges: [
        {
          request: registerRequest,
          answer: { kind: "answer", status: 201, data: { id: "u1", name: "ada" } },
        },
      ],
      want: { ok: true, status: 201, data: { id: "u1", name: "ada" } },
    },
    {
      name: "a lost reply resent with the same key replays 200",
      spec: registerSpec,
      opts: { key: KEY },
      exchanges: [
        {
          request: registerRequest,
          answer: { kind: "answer", status: 200, data: { id: "u1", name: "ada" } },
        },
      ],
      want: { ok: true, status: 200, data: { id: "u1", name: "ada" } },
    },
    {
      name: "a second request under a key in flight is idempotency_in_flight",
      spec: registerSpec,
      opts: { key: KEY },
      exchanges: [
        {
          request: registerRequest,
          answer: { kind: "refuse", code: "idempotency_in_flight", retryAfterMs: 1000 },
        },
      ],
      want: {
        ok: false,
        failure: "http",
        status: 409,
        code: "idempotency_in_flight",
        noEffect: true,
        preLookup: false,
        retryAfterMs: 1000,
      },
    },
    {
      name: "register refused with a code outside its union is refused",
      spec: registerSpec,
      opts: { key: KEY },
      exchanges: [
        {
          request: registerRequest,
          answer: {
            kind: "raw",
            status: 412,
            headers: JSON_HEADERS,
            body: '{"code":"stale_version","message":"stale version","remediation":"Read the row again, reapply the change, and resend with the new tag.","request_id":"req-1"}',
          },
        },
      ],
      want: { ok: false, failure: "refused", status: 412, code: "stale_version" },
    },
    {
      name: "held wait answers 200 with a body",
      spec: waitSpec,
      exchanges: [
        { request: waitRequest, answer: { kind: "answer", status: 200, data: { kind: "jobs" } } },
      ],
      want: { ok: true, status: 200, data: { kind: "jobs" } },
    },
    {
      name: "held wait answers 204 with none",
      spec: waitSpec,
      exchanges: [{ request: waitRequest, answer: { kind: "answer", status: 204 } }],
      want: { ok: true, status: 204 },
    },
    {
      name: "held wait answering an undeclared 202 is decode",
      spec: waitSpec,
      exchanges: [
        {
          request: waitRequest,
          answer: { kind: "raw", status: 202, headers: JSON_HEADERS, body: '{"kind":"jobs"}' },
        },
      ],
      want: { ok: false, failure: "decode", status: 202 },
    },
    {
      name: "read refused with a body that is no envelope is unexpected",
      spec: readSpec,
      exchanges: [
        {
          request: readRequest,
          answer: {
            kind: "raw",
            status: 500,
            headers: { ...JSON_HEADERS, "Content-Type": "text/plain; charset=utf-8" },
            body: "oops",
          },
        },
      ],
      want: { ok: false, failure: "unexpected", status: 500 },
    },
    {
      name: "register answering an undeclared 202 is decode",
      spec: registerSpec,
      opts: { key: KEY },
      exchanges: [
        {
          request: registerRequest,
          answer: {
            kind: "raw",
            status: 202,
            headers: JSON_HEADERS,
            body: '{"id":"u1","name":"ada"}',
          },
        },
      ],
      want: { ok: false, failure: "decode", status: 202 },
    },
    {
      name: "read answering a note with no tag is decode",
      spec: readSpec,
      exchanges: [
        {
          request: readRequest,
          answer: {
            kind: "raw",
            status: 200,
            headers: JSON_HEADERS,
            body: '{"id":"n1","text":"first"}',
          },
        },
      ],
      want: { ok: false, failure: "decode", status: 200 },
    },
    {
      name: "read with no answer is network, sent",
      spec: readSpec,
      exchanges: [{ request: readRequest, answer: { kind: "network" } }],
      want: { ok: false, failure: "network", status: 0, sent: true },
    },
    {
      name: "read redirected is unexpected at status 0",
      spec: readSpec,
      exchanges: [{ request: readRequest, answer: { kind: "opaqueRedirect" } }],
      want: { ok: false, failure: "unexpected", status: 0 },
    },
    {
      name: "read cut after its headers is truncated",
      spec: readSpec,
      exchanges: [
        {
          request: readRequest,
          answer: {
            kind: "cutAfter",
            bytes: 8,
            status: 200,
            headers: JSON_HEADERS,
            body: JSON.stringify(NOTE),
          },
        },
      ],
      want: { ok: false, failure: "truncated", status: 200 },
    },
    {
      name: "read answered after its timeout is timeout, sent",
      spec: readSpec,
      opts: { timeoutMs: 20 },
      exchanges: [
        {
          request: readRequest,
          answer: {
            kind: "delay",
            ms: 10_000,
            answer: { kind: "answer", status: 200, data: NOTE },
          },
        },
      ],
      want: { ok: false, failure: "timeout", status: 0, sent: true },
    },
    {
      name: "read cancelled before it is sent is cancelled, not sent",
      spec: readSpec,
      opts: { abort: "beforeSend" },
      exchanges: [],
      want: { ok: false, failure: "cancelled", status: 0, sent: false },
    },
    {
      name: "read cancelled during its body is cancelled, sent",
      spec: readSpec,
      opts: { abort: "duringBody" },
      exchanges: [{ request: readRequest, answer: { kind: "answer", status: 200, data: NOTE } }],
      want: { ok: false, failure: "cancelled", status: 0, sent: true },
    },
    {
      name: "changed input under one key is idempotency_key_reused",
      spec: { ...registerSpec, body: { kind: "json", value: { name: "bob" } } },
      opts: { key: KEY },
      exchanges: [
        { request: registerRequest, answer: { kind: "refuse", code: "idempotency_key_reused" } },
      ],
      want: {
        ok: false,
        failure: "http",
        status: 422,
        code: "idempotency_key_reused",
        noEffect: true,
        preLookup: false,
      },
    },
    {
      name: "a write's wire_mismatch under another version is unexpected",
      spec: saveSpec("second"),
      exchanges: [
        {
          request: saveRequest,
          answer: { kind: "refuse", code: "wire_mismatch", headers: { "Wire-Version": NEWER } },
        },
      ],
      want: { ok: false, failure: "unexpected", status: 409 },
      calls: { onWireChanged: 1 },
    },
    ...wireCases(),
    {
      name: "a listed preLookup code is http with noEffect and preLookup",
      spec: saveSpec("second"),
      exchanges: [{ request: saveRequest, answer: { kind: "refuse", code: "bad_body" } }],
      want: {
        ok: false,
        failure: "http",
        status: 400,
        code: "bad_body",
        noEffect: true,
        preLookup: true,
      },
    },
    {
      name: "a code the catalog does not flag is http with neither",
      spec: saveSpec("second"),
      exchanges: [{ request: saveRequest, answer: { kind: "refuse", code: "not_found" } }],
      want: {
        ok: false,
        failure: "http",
        status: 404,
        code: "not_found",
        noEffect: false,
        preLookup: false,
      },
    },
    {
      name: "a proxy's HTML 502 is unexpected",
      spec: readSpec,
      exchanges: [
        {
          request: readRequest,
          answer: {
            kind: "raw",
            status: 502,
            headers: { "Content-Type": "text/html" },
            body: "<html><body>Bad Gateway</body></html>",
          },
        },
      ],
      want: { ok: false, failure: "unexpected", status: 502 },
    },
    {
      name: "HTML on a JSON row's 200 is decode",
      spec: readSpec,
      exchanges: [
        {
          request: readRequest,
          answer: {
            kind: "raw",
            status: 200,
            headers: { ...JSON_HEADERS, "Content-Type": "text/html" },
            body: "<html><body>Sign in</body></html>",
          },
        },
      ],
      want: { ok: false, failure: "decode", status: 200 },
    },
    {
      name: "a 304 to a read sent without If-None-Match is decode",
      spec: readSpec,
      exchanges: [
        {
          request: readRequest,
          answer: { kind: "raw", status: 304, headers: { "Wire-Version": WIRE }, body: "" },
        },
      ],
      want: { ok: false, failure: "decode", status: 304 },
    },
    {
      name: "a 304 to a write is decode",
      spec: saveSpec("second"),
      exchanges: [
        {
          request: saveRequest,
          answer: { kind: "raw", status: 304, headers: { "Wire-Version": WIRE }, body: "" },
        },
      ],
      want: { ok: false, failure: "decode", status: 304 },
    },
    {
      name: "a JSON row's 200 as text/plain is decode",
      spec: readSpec,
      exchanges: [
        {
          request: readRequest,
          answer: { kind: "raw", status: 200, headers: TEXT_HEADERS, body: JSON.stringify(NOTE) },
        },
      ],
      want: { ok: false, failure: "decode", status: 200 },
    },
    {
      name: "a JSON row's 200 that does not parse is decode",
      spec: readSpec,
      exchanges: [
        {
          request: readRequest,
          answer: { kind: "raw", status: 200, headers: JSON_HEADERS, body: '{"id":"n1",' },
        },
      ],
      want: { ok: false, failure: "decode", status: 200 },
    },
    {
      name: "a download in another media type is decode",
      spec: fileSpec,
      exchanges: [
        {
          request: fileRequest,
          answer: {
            kind: "raw",
            status: 200,
            headers: { ...TEXT_HEADERS, "Content-Type": "application/octet-stream" },
            body: "hello",
          },
        },
      ],
      want: { ok: false, failure: "decode", status: 200 },
    },
    {
      name: "a 300 is decode",
      spec: readSpec,
      exchanges: [
        {
          request: readRequest,
          answer: { kind: "raw", status: 300, headers: { "Wire-Version": WIRE }, body: "" },
        },
      ],
      want: { ok: false, failure: "decode", status: 300 },
    },
    {
      name: "a Public conditional read's 304 is notModified",
      spec: { ...readSpec, ifNoneMatch: TAG },
      exchanges: [
        {
          request: { ...readRequest, headers: { "If-None-Match": TAG } },
          answer: { kind: "raw", status: 304, headers: { "Wire-Version": WIRE }, body: "" },
        },
      ],
      want: { ok: true, status: 304, notModified: true },
    },
    {
      name: "a 304 without Wire-Version is unexpected",
      spec: { ...readSpec, ifNoneMatch: TAG },
      exchanges: [
        {
          request: { ...readRequest, headers: { "If-None-Match": TAG } },
          answer: { kind: "raw", status: 304, headers: {}, body: "" },
        },
      ],
      want: { ok: false, failure: "unexpected", status: 304 },
    },
    invalidCase("swapped routes are invalid", { ...readSpec, route: "GET /api/events/wait" }),
    invalidCase("a dot-segment path resolving to another row is invalid", {
      ...readSpec,
      path: "/api/notes/../events/wait",
    }),
    invalidCase(
      "replay on a GET is invalid",
      { ...readSpec, replay: { windowMs: 90_000 } },
      {
        key: KEY,
      },
    ),
    invalidCase(
      "a Raw descriptor with replay is invalid",
      {
        ...registerSpec,
        answers: {
          201: { body: "bytes", types: ["text/plain"] },
          200: { body: "bytes", types: ["text/plain"] },
        },
      },
      { key: KEY },
    ),
    invalidCase(
      "replay beside ifNoneMatch is invalid",
      { ...registerSpec, ifNoneMatch: TAG },
      {
        key: KEY,
      },
    ),
    {
      name: "a synthesized HEAD descriptor reads its GET route",
      spec: { ...readSpec, method: "HEAD", answers: { 200: { body: "none" } } },
      exchanges: [
        {
          request: { ...readRequest, method: "HEAD" },
          answer: { kind: "answer", status: 200, data: NOTE },
        },
      ],
      want: { ok: true, status: 200 },
    },
    invalidCase("a path on another origin is invalid", {
      ...readSpec,
      path: "//other.invalid/api/notes/n1",
    }),
    invalidCase("a path with userinfo is invalid", {
      ...readSpec,
      path: "https://user:pass@app.invalid/api/notes/n1",
    }),
    invalidCase("a row header named twice in any case is invalid", {
      ...saveSpec("second"),
      headers: { "If-Match": TAG, "if-match": TAG },
    }),
    ...TRANSPORT_SET.map((h) =>
      invalidCase(`a row header named ${h} is invalid`, {
        ...saveSpec("second"),
        headers: { "If-Match": TAG, [h]: "x" },
      }),
    ),
    invalidCase("ifNoneMatch on a PUT is invalid", { ...saveSpec("second"), ifNoneMatch: TAG }),
    invalidCase(
      "setsAccount with replay is invalid",
      { ...registerSpec, setsAccount: true },
      {
        key: KEY,
      },
    ),
    invalidCase("setsAccount in a none realm is invalid", {
      ...saveSpec("second"),
      setsAccount: true,
    }),
    invalidCase("an answer status outside 2xx is invalid", {
      ...readSpec,
      answers: { 200: { body: "json" }, 304: { body: "none" } },
    }),
    invalidCase(
      "replay with a bytes body is invalid",
      { ...registerSpec, body: { kind: "bytes", value: "ada", type: "text/plain" } },
      { key: KEY },
    ),
    invalidCase("a header value Headers refuses is invalid", {
      ...saveSpec("second"),
      headers: { "If-Match": `${TAG}\n${TAG}` },
    }),
    invalidCase("a key on a spec without replay is invalid", readSpec, { key: KEY }),
    invalidCase("a Keyed spec without a key is invalid", registerSpec),
    {
      name: "a download's JSON refusal is http",
      spec: fileSpec,
      exchanges: [{ request: fileRequest, answer: { kind: "refuse", code: "not_found" } }],
      want: {
        ok: false,
        failure: "http",
        status: 404,
        code: "not_found",
        noEffect: false,
        preLookup: false,
      },
    },
    {
      name: "a download cut after its headers is truncated",
      spec: fileSpec,
      exchanges: [
        {
          request: fileRequest,
          answer: {
            kind: "cutAfter",
            bytes: 3,
            status: 200,
            headers: TEXT_HEADERS,
            body: "hello world",
          },
        },
      ],
      want: { ok: false, failure: "truncated", status: 200 },
    },
    {
      name: "a zero-byte download is ok",
      spec: fileSpec,
      exchanges: [
        {
          request: fileRequest,
          answer: { kind: "raw", status: 200, headers: TEXT_HEADERS, body: "" },
        },
      ],
      want: { ok: true, status: 200, data: "" },
    },
    {
      name: "a download as text/plain; charset=utf-8 is ok",
      spec: fileSpec,
      exchanges: [
        {
          request: fileRequest,
          answer: {
            kind: "raw",
            status: 200,
            headers: { ...TEXT_HEADERS, "Content-Type": "text/plain; charset=utf-8" },
            body: "hello",
          },
        },
      ],
      want: { ok: true, status: 200, data: "hello" },
    },
    {
      name: "a timeout already fired is timeout, not sent",
      spec: readSpec,
      opts: { timeoutMs: 0 },
      exchanges: [],
      want: { ok: false, failure: "timeout", status: 0, sent: false },
    },
    {
      name: "a cancel and a fired timeout before send is cancelled, not sent",
      spec: readSpec,
      opts: { abort: "beforeSend", timeoutMs: 0 },
      exchanges: [],
      want: { ok: false, failure: "cancelled", status: 0, sent: false },
    },
    {
      name: "a write redirected is unexpected at status 0",
      spec: saveSpec("second"),
      exchanges: [{ request: saveRequest, answer: { kind: "opaqueRedirect" } }],
      want: { ok: false, failure: "unexpected", status: 0 },
    },
    {
      name: "a write with no answer is network, sent",
      spec: saveSpec("second"),
      exchanges: [{ request: saveRequest, answer: { kind: "network" } }],
      want: { ok: false, failure: "network", status: 0, sent: true },
    },
    {
      name: "a body stalled past its timeout is timeout, sent",
      spec: readSpec,
      opts: { timeoutMs: 30 },
      exchanges: [
        {
          request: readRequest,
          answer: {
            kind: "cutAfter",
            bytes: 8,
            status: 200,
            headers: JSON_HEADERS,
            body: JSON.stringify(NOTE),
            stall: true,
          },
        },
      ],
      want: { ok: false, failure: "timeout", status: 0, sent: true },
    },
    {
      name: "a cancel during the body with a timeout pending is cancelled, sent",
      spec: readSpec,
      opts: { abort: "duringBody", timeoutMs: 10_000 },
      exchanges: [{ request: readRequest, answer: { kind: "answer", status: 200, data: NOTE } }],
      want: { ok: false, failure: "cancelled", status: 0, sent: true },
    },
    {
      name: "invalid UTF-8 in a JSON success is decode",
      spec: readSpec,
      exchanges: [
        {
          request: readRequest,
          answer: {
            kind: "raw",
            status: 200,
            headers: JSON_HEADERS,
            body: "eyJpZCI6Im4xIiwidGV4dCI6Iv8iLCJ0YWciOiJ0In0=",
            base64: true,
          },
        },
      ],
      want: { ok: false, failure: "decode", status: 200 },
    },
    {
      name: "invalid UTF-8 in an envelope is unexpected",
      spec: readSpec,
      exchanges: [
        {
          request: readRequest,
          answer: {
            kind: "raw",
            status: 404,
            headers: JSON_HEADERS,
            body: "eyJjb2RlIjoibm90X2ZvdW5kIiwibWVzc2FnZSI6Im5vIP8gbm90ZSIsInJlbWVkaWF0aW9uIjoiQ2hlY2sgdGhlIHBhdGg7IG5vdGhpbmcgaXMgc2VydmVkIGF0IGl0LiIsInJlcXVlc3RfaWQiOiJyZXEtMSJ9",
            base64: true,
          },
        },
      ],
      want: { ok: false, failure: "unexpected", status: 404 },
    },
    {
      name: "9007199254740993 in a JSON success is decode",
      spec: readSpec,
      exchanges: [
        {
          request: readRequest,
          answer: {
            kind: "raw",
            status: 200,
            headers: JSON_HEADERS,
            body: '{"id":"n1","text":"first","tag":"t","n":9007199254740993}',
          },
        },
      ],
      want: { ok: false, failure: "decode", status: 200 },
    },
    {
      name: "1.00000000000000001 in a JSON success is decode",
      spec: readSpec,
      exchanges: [
        {
          request: readRequest,
          answer: {
            kind: "raw",
            status: 200,
            headers: JSON_HEADERS,
            body: '{"id":"n1","text":"first","tag":"t","n":1.00000000000000001}',
          },
        },
      ],
      want: { ok: false, failure: "decode", status: 200 },
    },
    {
      name: "9007199254740991 in a JSON success is ok",
      spec: readSpec,
      exchanges: [
        {
          request: readRequest,
          answer: { kind: "answer", status: 200, data: { ...NOTE, n: 9_007_199_254_740_991 } },
        },
      ],
      want: { ok: true, status: 200, data: NOTE },
    },
    {
      name: "a 5xx labelled JSON that does not parse is unexpected",
      spec: readSpec,
      exchanges: [
        {
          request: readRequest,
          answer: { kind: "raw", status: 503, headers: JSON_HEADERS, body: '{"code":' },
        },
      ],
      want: { ok: false, failure: "unexpected", status: 503 },
    },
    {
      name: "onAuthLost on an http code in authLostCodes",
      spec: readSpec,
      opts: { authLostCodes: ["not_found"] },
      exchanges: [{ request: readRequest, answer: { kind: "refuse", code: "not_found" } }],
      want: {
        ok: false,
        failure: "http",
        status: 404,
        code: "not_found",
        noEffect: false,
        preLookup: false,
      },
      calls: { onAuthLost: 1 },
    },
    {
      name: "onAuthLost on a refused code in authLostCodes",
      spec: readSpec,
      opts: { authLostCodes: ["session_expired"] },
      exchanges: [{ request: readRequest, answer: SESSION_EXPIRED }],
      want: { ok: false, failure: "refused", status: 401, code: "session_expired" },
      calls: { onAuthLost: 1 },
    },
    {
      name: "a 401 outside authLostCodes calls no onAuthLost",
      spec: readSpec,
      opts: { authLostCodes: ["session_revoked"] },
      exchanges: [{ request: readRequest, answer: SESSION_EXPIRED }],
      want: { ok: false, failure: "refused", status: 401, code: "session_expired" },
    },
    {
      name: "a throwing onAuthLost is reported and its result kept",
      spec: readSpec,
      opts: { authLostCodes: ["session_expired"], throwingHooks: true },
      exchanges: [{ request: readRequest, answer: SESSION_EXPIRED }],
      want: { ok: false, failure: "refused", status: 401, code: "session_expired" },
      calls: { onAuthLost: 1, reported: 1 },
    },
    {
      name: "a throwing onWireChanged is reported and its result kept",
      spec: readSpec,
      opts: { throwingHooks: true },
      exchanges: [
        {
          request: readRequest,
          answer: { kind: "answer", status: 200, data: NOTE, headers: { "Wire-Version": NEWER } },
        },
      ],
      want: { ok: true, status: 200, data: NOTE },
      calls: { onWireChanged: 1, reported: 1 },
    },
    {
      name: "Retry-After in seconds",
      spec: readSpec,
      exchanges: [
        {
          request: readRequest,
          answer: { kind: "refuse", code: "rate_limited", headers: { "Retry-After": "3" } },
        },
      ],
      want: RATE_LIMITED(3000),
    },
    {
      name: "Retry-After as a past HTTP-date is 0",
      spec: readSpec,
      exchanges: [
        {
          request: readRequest,
          answer: {
            kind: "refuse",
            code: "rate_limited",
            headers: { "Retry-After": "Sun, 06 Nov 1994 08:49:37 GMT" },
          },
        },
      ],
      want: RATE_LIMITED(0),
    },
    {
      name: "an unreadable Retry-After is absent",
      spec: readSpec,
      exchanges: [
        {
          request: readRequest,
          answer: { kind: "refuse", code: "rate_limited", headers: { "Retry-After": "soon" } },
        },
      ],
      want: RATE_LIMITED(undefined),
    },
    {
      name: "retry_after_ms wins over Retry-After",
      spec: readSpec,
      exchanges: [
        {
          request: readRequest,
          answer: {
            kind: "refuse",
            code: "rate_limited",
            retryAfterMs: 1500,
            headers: { "Retry-After": "3" },
          },
        },
      ],
      want: RATE_LIMITED(1500),
    },
    ...accountCases(),
    ...credentialCases(),
  ] satisfies readonly TransportCase[],
};

/** The `fetch` that serves one case, and the requests the transport sent through it. */
export interface ServedCase {
  /** The `fetch` to hand the transport under test. */
  readonly fetch: typeof fetch;
  /** Each request the transport sent, unread. */
  readonly sent: readonly Request[];
}

function fail(message: string): Promise<never> {
  const err = new Error(`transport fixture: ${message}`);
  (globalThis as { readonly reportError?: (e: unknown) => void }).reportError?.(err);
  return Promise.reject(err);
}

function aborted(signal: AbortSignal): Error {
  const r: unknown = signal.reason;
  return r instanceof Error ? r : new DOMException("The operation was aborted.", "AbortError");
}

// A body read lazily, so a read after the request signal aborts fails as `fetch`'s does
// (Fetch standard, "abort the fetch() call") even when the whole body was already written.
function guarded(res: Response, signal: AbortSignal, cut?: number, stall?: true): Response {
  const src = res.body;
  if (src === null) {
    return res;
  }
  const reader = src.getReader();
  let left = cut ?? Number.POSITIVE_INFINITY;
  const body = new ReadableStream<Uint8Array>(
    {
      start(ctl) {
        signal.addEventListener("abort", () => {
          ctl.error(aborted(signal));
        });
      },
      async pull(ctl) {
        if (signal.aborted) {
          ctl.error(aborted(signal));
          return;
        }
        if (left === 0 && stall === true) {
          return new Promise<void>((resolve) => {
            signal.addEventListener("abort", () => {
              resolve();
            });
          });
        }
        if (left === 0) {
          ctl.error(new TypeError("transport fixture: body cut"));
          return;
        }
        const r = await reader.read();
        if (r.done) {
          ctl.close();
          return;
        }
        const chunk = r.value.subarray(0, left);
        left -= chunk.byteLength;
        ctl.enqueue(chunk);
      },
    },
    { highWaterMark: 0 },
  );
  return new Response(body, { status: res.status, headers: res.headers });
}

// Fetch standard "null body status": a Response with one of these carries no body.
const NULL_BODY = new Set([101, 103, 204, 205, 304]);

function rawBody(a: { readonly status: number; readonly body: string; readonly base64?: true }) {
  if (a.base64 === true) {
    return Uint8Array.from(atob(a.body), (ch) => ch.charCodeAt(0));
  }
  return a.body === "" && NULL_BODY.has(a.status) ? null : a.body;
}

function withHeaders(
  res: Response,
  over: Readonly<Record<string, string | null>> | undefined,
): Response {
  if (over === undefined) {
    return res;
  }
  const h = new Headers(res.headers);
  for (const [k, v] of Object.entries(over)) {
    if (v === null) {
      h.delete(k);
    } else {
      h.set(k, v);
    }
  }
  return new Response(res.body, { status: res.status, headers: h });
}

// What the contract has every request go with: credentials "omit" being the `none` realm's, and
// "same-origin" a `session` realm's.
const INIT = {
  mode: "same-origin",
  cache: "no-store",
  redirect: "manual",
  credentials: "omit",
} as const;

function opaqueRedirect(): Response {
  const res = Response.error();
  Object.defineProperty(res, "type", { value: "opaqueredirect" });
  return res;
}

/**
 * A `fetch` that answers one case of `TRANSPORT_FIXTURE`, the case's exchanges in order, and
 * records what the transport sent. A request the next exchange does not name, one past the last,
 * or one not sent with the contract's `mode`, `cache`, `redirect` and the case's realm's
 * `credentials` rejects and is reported through `reportError`, as the fake server does. Each
 * exchange is answered by a fake signed in as its `account`.
 */
export function serveTransportCase(c: TransportCase): ServedCase {
  const fixture = TRANSPORT_FIXTURE;
  const ep = fixture.endpoints[c.spec.operation];
  if (ep === undefined) {
    throw new Error(`transport fixture: ${c.name} names no row ${c.spec.operation}`);
  }
  const sent: Request[] = [];
  const sentWith = {
    ...INIT,
    ...(c.opts?.account?.mode === "session" ? { credentials: "same-origin" } : {}),
  };
  const fakeFor = (account: string | undefined) =>
    createFakeServer({
      ...fixture,
      setsCredential: ["session.change"],
      ...(account === undefined ? {} : { account }),
    });
  const answer = (a: TransportAnswer, req: Request, account?: string): Promise<Response> => {
    switch (a.kind) {
      case "answer": {
        const fake = fakeFor(account);
        fake.answer(ep, a.data, {
          status: a.status,
          ...(a.accountHint === undefined ? {} : { accountHint: a.accountHint }),
        });
        return fake.fetch(req).then((res) => guarded(withHeaders(res, a.headers), req.signal));
      }
      case "refuse": {
        const fake = fakeFor(account);
        fake.refuse(
          ep,
          a.code,
          a.retryAfterMs === undefined ? {} : { retryAfterMs: a.retryAfterMs },
        );
        return fake.fetch(req).then((res) => guarded(withHeaders(res, a.headers), req.signal));
      }
      case "raw":
        return Promise.resolve(
          guarded(new Response(rawBody(a), { status: a.status, headers: a.headers }), req.signal),
        );
      case "cutAfter":
        return Promise.resolve(
          guarded(
            new Response(a.body, { status: a.status, headers: a.headers }),
            req.signal,
            a.bytes,
            a.stall,
          ),
        );
      case "network":
        return Promise.reject(new TypeError("transport fixture: no answer"));
      case "opaqueRedirect":
        return Promise.resolve(opaqueRedirect());
      case "delay":
        return new Promise((resolve, reject) => {
          const timer = setTimeout(() => {
            resolve(answer(a.answer, req, account));
          }, a.ms);
          req.signal.addEventListener("abort", () => {
            clearTimeout(timer);
            reject(aborted(req.signal));
          });
        });
    }
  };
  const served = (input: RequestInfo | URL, init?: RequestInit): Promise<Response> => {
    const req = new Request(input, init);
    sent.push(req.clone());
    const x = c.exchanges[sent.length - 1];
    if (x === undefined) {
      return fail(`${c.name} answers ${String(c.exchanges.length)} requests, got another`);
    }
    const path = new URL(req.url).pathname;
    if (req.method !== x.request.method || path !== x.request.path) {
      return fail(
        `${c.name} answers ${x.request.method} ${x.request.path}, got ${req.method} ${path}`,
      );
    }
    for (const [k, v] of Object.entries(sentWith)) {
      const got = req[k as keyof typeof INIT];
      if (got !== v) {
        return fail(`${c.name} wants a request sent with ${k} ${v}, got ${got}`);
      }
    }
    if (req.signal.aborted) {
      return Promise.reject(aborted(req.signal));
    }
    return answer(x.answer, req, x.account);
  };
  return { fetch: served, sent };
}
