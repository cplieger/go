# problem

What is wrong right now, since when, and what helps: one list for the page, for agents, for alarms and for the log.

```go
open := problem.New(problem.Config{
	Kinds: []problem.ProblemKind{
		{Code: "key_refused", Grave: true, Where: "sites", About: "The site refuses the key. Enter a new one in the settings."},
		{Code: "sonarr_away", About: "Sonarr does not answer. New episodes are found once it is back."},
	},
	State: saved, Save: save, // so that a restart does not make old problems look new
})
open.Numbers(numbers) // subflux_condition{code="key_refused",id="opensubtitles"} 1

if err := ask(site); errors.Is(err, errKeyRefused) {
	open.Set("key_refused", site.ID, map[string]string{"site": site.Name})
} else if err == nil {
	open.Clear("key_refused", site.ID) // every time it works, not only after a Set
}
open.Keep("key_refused", siteIDs...) // sites that were removed from the settings
```

The second value, the ID, stands on the numbers page, where whoever can read it needs no sign-in: a number or a short name of your own, never an address or a title. When a key was changed, `Clear` its problem at once; the next request says whether it was right.

`parts/problems` brings the list into the app's calls. What a restart could repair belongs into `process/health` instead.
