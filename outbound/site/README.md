# site

One pace for one foreign site, for everything in the app that calls it.

```go
s := site.New(site.Config{
	Name:     "opensubtitles",
	Every:    time.Second, // from one start to the next
	AtOnce:   2,
	Refusals: 3,           // refused keys in a row until it stops
	KeyID:    keyVersion,  // changes with the key: a version number, never the key or a part of it
	State:    saved, Save: save,
})
client := httpclient.New(time.Minute)
client.Transport = s.Wrap(client.Transport)

req = req.WithContext(site.First(ctx)) // a person waits for it: before the background
resp, err := client.Do(req)
if held, ok := errors.AsType[*site.Error](err); ok {
	// nothing was sent: held.Code is site_stopped, site_waits or site_used_up, held.Until when to come again
}
s.State()          // for a page: stopped, waiting until when, how many of today's number are used
s.Restart(version) // the key was changed, or a person wants another try with it
```

- **A refused key stops it.** After `Refusals` in a row nothing is sent until `Restart`. While the site has not taken the key, requests go one by one, so it never sees one refused login more than allowed, however many ask at once.
- **"Too many" makes all wait,** as long as the site says, else a minute and then longer. `Restart` with the same key does not shorten that.
- **A redirect to another host takes no key along,** in no header and no content. `httpclient.New` follows none there at all; `httpclient.RedirectPolicy` allows the hosts a site sends downloads to.
- **It never repeats a request.** One that would have to wait longer than `Patience` (a minute) fails at once. Shorter waits count against the time of the request's context and against `http.Client.Timeout`; put the limits for a slow server on the transport (`ResponseHeaderTimeout`) instead.
- **Read each answer to its end or close it:** the turn lasts that long.
- A site that says "wrong key" in the content of a good answer gets a `Read` of its own, which looks in with `Peek`.
- One `Site` for each site and key: one for each host if an app calls many. Two limits that count apart, such as requests and downloads, are two Sites, one around the other.
