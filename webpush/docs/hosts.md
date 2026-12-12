# The push-host list

webpush sends only to the browser vendors' push services. This page lists each host it admits, the vendor source that names it, the hosts it leaves off and why, and the size and header limits each vendor states.

## The list

The list is a library constant with no override. `CheckSubscription` and `Send` refuse any other host with `host_not_allowed`, and the same list is the fixed-host set webpush hands to ssrf, so a proxy sees the push host by name.

| Host | Match | Vendor source | Declarative |
| --- | --- | --- | --- |
| `fcm.googleapis.com` | exact | Google, Chrome for Developers, [Web Push interoperability wins](https://developer.chrome.com/blog/web-push-interop-wins): a working subscription's endpoint origin is `fcm.googleapis.com` | no |
| `push.services.mozilla.com` and `.push.services.mozilla.com` | exact, and label suffix | Mozilla, [autopush HTTP API](https://mozilla-services.github.io/autopush-rs/http.html): the send call is `https://updates.push.services.mozilla.com/wpush/v1/...`, Mozilla reserves the right to change any portion of the push URL, and its Topic example sends to the bare `https://push.services.mozilla.com/wpush/...` | no |
| `.notify.windows.com` | label suffix | Microsoft Learn, [WNS overview](https://learn.microsoft.com/en-us/windows/apps/develop/notifications/push-notifications/wns-overview): a service must check that the channel URI uses the domain `notify.windows.com`, and must not rely on the subdomain, which changes | no |
| `.push.apple.com` | label suffix | Apple, [Sending web push notifications in web apps and browsers](https://developer.apple.com/documentation/usernotifications/sending-web-push-notifications-in-web-apps-and-browsers): servers allow `https://*.push.apple.com` | yes |

A label-suffix entry matches a host with at least one label before the suffix, such as `wns2-db5p.notify.windows.com`. It never matches the bare suffix (`notify.windows.com`) or a name glued to it (`evilnotify.windows.com`).

`Endpoint.Declarative` is true for Apple's hosts, which take the declarative push envelope.

## Left off

- **`jmt17.google.com`.** No Google document names it as a push service. The one public report, [Stack Overflow 79580596](https://stackoverflow.com/questions/79580596), ties it to Chrome builds other than the stable official one and says it is not interchangeable with `fcm.googleapis.com`. A browser that subscribes there is refused with `host_not_allowed`. Adding it is one entry and a release, once Google documents it.
- **`*.mozaws.net`.** It is Mozilla's AWS zone. Its push name there is the staging service, `updates-autopush.stage.mozaws.net`, and no production endpoint uses the zone. A suffix over the whole zone would admit any host Mozilla runs on AWS.

## Which host a browser gets

| Browser | Endpoint host | Checked |
| --- | --- | --- |
| Chrome for Testing 159 (Chromium), headless, fresh profile | `fcm.googleapis.com` | 11 Dec 2026, a `pushManager.subscribe` call with a throwaway key |
| Google-branded Chrome Canary | pending | runs with the device checks before the first stable release |

## Vendor limits

webpush keeps every message inside the smallest limit a vendor states:

- **Mozilla.** Firefox for Android receives push through Mozilla's FCM bridge, which limits the body to 2,744 bytes ([autopush HTTP API](https://mozilla-services.github.io/autopush-rs/http.html)). A webpush body is at most 86 + 2,560 + 16 = 2,662 bytes, which is why `MaxPayload` is 2,559.
- **Apple.** A payload over 4 KB is refused, and the `TTL` header must be a positive number ([Sending web push notifications in web apps and browsers](https://developer.apple.com/documentation/usernotifications/sending-web-push-notifications-in-web-apps-and-browsers), its error table). webpush refuses a TTL under 1 s.
- **Microsoft.** WNS's documented limits are written for native WNS requests. This page states them for Edge's Web Push route once a device test has checked them.
