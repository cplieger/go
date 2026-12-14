/** The bound a retry loop passes as `capMs`, as go's `httpclient.RetryAfterCap`: 60 seconds. */
export const RETRY_AFTER_CAP_MS = 60_000;

/**
 * The wait in milliseconds a `Retry-After` value states: its delay-seconds, or the time from `now`
 * (`Date.now()` by default) to its HTTP-date in any of RFC 9110 section 5.6.7's three forms, a past
 * date being 0. Uncapped unless `capMs` is passed; `undefined` for `null` or any other string.
 */
export function parseRetryAfter(
  value: string | null,
  options: { readonly capMs?: number; readonly now?: number } = {},
): number | undefined {
  const { capMs = Infinity, now = Date.now() } = options;
  const v = value ?? "";
  if (/^\d+$/.test(v)) {
    return Math.min(Number(v) * 1000, Number.MAX_SAFE_INTEGER, capMs);
  }
  const imf = imfFixdate(v, now);
  const at = IMF_FIXDATE.test(imf) ? Date.parse(imf) : NaN;
  // toUTCString writes IMF-fixdate (ECMA-262 Date.prototype.toUTCString), so only a real date
  // round-trips; it writes a year past 9999 in five digits, which RFC 9110's 4DIGIT year refuses.
  return !Number.isNaN(at) && new Date(at).toUTCString() === imf
    ? Math.min(Math.max(0, at - now), capMs)
    : undefined;
}

const IMF_FIXDATE = /^[A-Z][a-z]{2}, \d{2} [A-Z][a-z]{2} \d{4} \d{2}:\d{2}:\d{2} GMT$/;
const RFC850_DATE =
  /^(Mon|Tues|Wednes|Thurs|Fri|Satur|Sun)day, (\d{2})-([A-Z][a-z]{2})-(\d{2}) (\d{2}:\d{2}:\d{2}) GMT$/;
const ASCTIME_DATE = /^([A-Z][a-z]{2}) ([A-Z][a-z]{2}) (\d{2}| \d) (\d{2}:\d{2}:\d{2}) (\d{4})$/;

/** `v` rewritten as IMF-fixdate when it is an RFC 850 or asctime date, else `v`. */
function imfFixdate(v: string, now: number): string {
  const rfc850 = RFC850_DATE.exec(v);
  if (rfc850 !== null) {
    const [, day = "", date = "", mon = "", yy = "", time = ""] = rfc850;
    // RFC 9110 section 5.6.7's 50-year rule, applied by year number rather than timestamp: a
    // two-digit year over 50 past now's year is the latest past year with those digits.
    const thisYear = new Date(now).getUTCFullYear();
    const year = thisYear - (thisYear % 100) + Number(yy);
    return `${day.slice(0, 3)}, ${date} ${mon} ${String(year > thisYear + 50 ? year - 100 : year)} ${time} GMT`;
  }
  const asctime = ASCTIME_DATE.exec(v);
  if (asctime !== null) {
    const [, day = "", mon = "", date = "", time = "", year = ""] = asctime;
    return `${day}, ${date.trim().padStart(2, "0")} ${mon} ${year} ${time} GMT`;
  }
  return v;
}
