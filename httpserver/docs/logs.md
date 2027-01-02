# Log lines

This page lists every line that httpserver and its package imagecache write, for whoever reads an app's log or builds an alert on it.

The message of a line is a name that never changes with the case. The field `detail` says what the line means for you, where the name does not say it. Lines go to the logger the app hands in, and to `slog.Default()` when it hands in none. No line holds a password, a key or a request's query.

## Requests

| Line | Level | When | Fields |
| --- | --- | --- | --- |
| `httpserver.request.answered` | Info, or what `WithLogLevel` says | Once for each request that `Logging` sees | `method`, `path`, `status`, `duration_ms`, `request_id`, and `client_ip`, `refusal` and your own where they apply |
| `httpserver.handler.panicked` | Error | `Recoverer` caught a panic of a handler | the type and the place of the panic, `request_id` |
| `httpserver.panic_hook.panicked` | Error | Your panic hook panicked itself | the same |
| `httpserver.error_responder.panicked` | Error | Your responder panicked while it answered for a panic | the same |
| `httpserver.path_transform.panicked` | Error | Your `WithPathFunc` or `WithPathValue` panicked, so the path is left out | the same |
| `httpserver.client_ip.panicked` | Error | Your `WithClientIPFunc` panicked, so the address is left out | the same, `method`, `path` |
| `httpserver.log_level.panicked` | Error | Your `WithLogLevel` panicked, so the line is written at Info | the same, `method`, `path`, `status` |
| `httpserver.metric_hook.panicked` | Error | Your `WithRecordRouteMetric` panicked, so this request is not counted | the same, `method`, `path`, `status`, `duration_ms` |
| `httpserver.answer.encode_failed` | Warn | A JSON answer could not be written after its status was sent | `status`, `error`, `detail` |
| `httpserver.error_code.malformed` | Warn | An error's code is no machine token, once for each process | `code`, `replacement`, `detail` |

## Host names and proxies

| Line | Level | When | Fields |
| --- | --- | --- | --- |
| `httpserver.ports.opened` | Info | `Ports.Run` begins to serve, once | `https`, `plain`, `ops` where the app has that port here, `detail` |
| `httpserver.host.refused` | Warn | A request names a `Host` that is not listed | `reason`, `host`, `remote`, `request_id` |
| `httpserver.websocket.refused` | Warn | A page of another address wants to open a WebSocket | `reason`, `host`, `remote`, `request_id`, `detail` |
| `httpserver.settings.refused` | Warn | Entries of the settings that `OpenPorts` got count for nothing | the places of the entries, from 1: `public_urls`, `aliases`, `monitoring_names`, `trusted_proxies` |
| `httpserver.ops_hosts.dropped` | Warn | No `Host` can match some entries of the ops port's list | `setting`, `positions`, `detail` |
| `httpserver.proxy.network_trusted` | Info | A whole network is trusted as a proxy | `positions`, `detail` |
| `httpserver.proxy.gateway_trusted` | Warn | The default gateway or an address of this machine is trusted as a proxy | `positions`, `detail` |
| `httpserver.routes.read_failed` | Warn | The machine's routes and addresses cannot be read | `error`, `positions`, `detail` |
| `httpserver.routes.watch_lost` | Warn | The watch over the machine's routes ended | `error`, `detail` |
| `httpserver.routes.watch_recovered` | Info | The watch is open again, and the routes were read | none |
| `httpserver.forwarder.read_failed` | Warn | `ForwarderCheck` cannot read the machine's network, once for each source | `source`, `reason`, `detail` |
| `httpserver.hsts.preload_dropped` | Warn | A gate leaves `preload` out of its header, because the rest of the policy does not allow it | `gate`, `error`, `detail` |

## Certificates and their keys

| Line | Level | When | Fields |
| --- | --- | --- | --- |
| `httpserver.outside_certificate.used` | Info | A certificate from outside is served from now on | `not_after`, `names` |
| `httpserver.outside_certificate.failed` | Warn | The certificate from outside cannot be used, once for each reason | `file`, `reason`, `missing`, `error` |
| `httpserver.outside_certificate.recovered` | Info | It can be used again | `failed_seconds` |
| `httpserver.outside_certificate.reachable` | Warn | Everybody on the machine can read its key | `reach`, `detail` |
| `httpserver.certificate.renewed` | Info | The app made itself a new certificate | `reason` |
| `httpserver.certificate.renew_failed` | Warn | It could not make one, once for each reason | `error` |
| `httpserver.certificate.renew_recovered` | Info | It could again | `failed_seconds` |
| `httpserver.certificate.write_failed` | Warn | The new certificate is served and could not be saved | `error` |
| `httpserver.certificate.write_recovered` | Info | It is saved | `failed_seconds` |
| `httpserver.root.ending` | Warn | The app's own root ends soon | `not_after`, `root_fingerprint` |
| `httpserver.root.staged` | Info | A next root waits to be activated | `root_fingerprint` |
| `httpserver.root.activated` | Info | The next root is the one in use | `root_fingerprint`, `final_window_seconds` |
| `httpserver.root.remove_failed` | Warn | A copy of the root in use could not be removed | `file`, `error`, `detail` |
| `httpserver.file.reachable` | Warn | Others can read a key file, or nobody can tell whether they can | `file`, `reach`, `detail` |
| `httpserver.key_folder.reachable` | Warn | Others can reach the folder of the keys | `reach` |
| `httpserver.key_file.write_unclear` | Warn | A key file is written, and the disk reported an error after it | `file`, `phase`, `error`, `detail` |
| `httpserver.key_file.moved_aside` | Warn | A key file did not hold the key that the app had written, and lies beside it now | `file`, `sibling`, `intended`, `found`, `error`, `detail` |
| `httpserver.key_file.move_unconfirmed` | Warn | The same, and nobody can tell whether it was moved | `file`, `intended`, `found`, `error`, `detail` |

## Start and stop

| Line | Level | When | Fields |
| --- | --- | --- | --- |
| `httpserver.ops_listener.unserved` | Info | The app was asked to stop before its ops port was served | `setting`, `reason`, `detail` |
| `httpserver.ops_requests.cut` | Warn | Requests on the ops port were still open at the end of the grace | `setting`, `grace`, `detail` |
| `httpserver.web_ui.unbuilt` | Warn | The program was built without its web pages | `manifest`, `detail` |

## Kept images

| Line | Level | When | Fields |
| --- | --- | --- | --- |
| `imagecache.fetch.unstarted` | Debug | The caller left before the fetch began | `space`, `file`, `reason` |
| `imagecache.fetch.failed` | Debug | Your `Fetch` returned an error | `space`, `file`, `reason` |
| `imagecache.fetch.panicked` | Error | Your `Fetch` panicked | `space`, `file`, the type and the place of the panic |
| `imagecache.image.dropped` | Warn | What came is no image the cache takes, or is too large | `space`, `file`, `reason`, `type`, `sniffed`, `size` |
| `imagecache.image.too_large` | Warn | One image is larger than the whole cache may be, so it was served and not kept | `space`, `file`, `size`, `detail` |
| `imagecache.key.too_long` | Warn | A part of a key is over 128 bytes | `part`, `len`, `detail` |
| `imagecache.file.write_failed` | Warn | An image was served and could not be kept | `space`, `file`, `reason` |
| `imagecache.file.open_failed` | Warn | A kept image could not be opened, and is fetched again | `file`, `reason` |
| `imagecache.file.read_failed` | Warn | A kept image could not be read, and is fetched again | `file`, `reason` |
| `imagecache.file.damaged` | Warn | A kept image is damaged, and is fetched again | `file` |
| `imagecache.file.load_failed` | Warn | A file could not be read at the start | `file`, `reason` |
| `imagecache.files.refused` | Warn | Files at the start were none the cache can keep | `count`, `detail` |
| `imagecache.files.remove_failed` | Warn | Files the cache let go could not be removed | `count`, `reason` |
| `imagecache.temps.remove_failed` | Warn | Unfinished files of an earlier start could not be removed | `failed` |
