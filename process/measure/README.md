# measure

The numbers of an app for Prometheus, on one page.

```go
numbers := measure.New("subflux", version, log)

saved := numbers.Counter("saved_total", "Subtitles saved, by site.",
	measure.Label{Name: "site", Values: sites}) // each site shows from the start, with 0
saved.Add(1, "opensubtitles")

queue := numbers.Gauge("queue_depth", "Jobs that wait.")
queue.Set(3)

problems := numbers.Gauge("condition", "Open problems.", measure.Label{Name: "code"}, measure.Label{Name: "id"})
numbers.Read("conditions", func(ctx context.Context) error { // each time somebody asks
	open, err := store.OpenProblems(ctx)
	if err != nil {
		return err // they stay as they were, and subflux_read_ok{numbers="conditions"} is 0
	}
	problems.Replace(func(set func(float64, ...string)) {
		for _, p := range open {
			set(1, p.Code, p.ID)
		}
	})
	return nil
})

serve.Config{Metrics: numbers, Count: numbers.Requests()} // http_requests_total, http_request_duration_seconds
```

- **A number is kept once.** For one that is also in a chart or a list, the app's stored figure is the source: the page reads it through a call, and `Read` asks the same function when Prometheus comes. Never count it a second time here.
- **Labels are public.** Whoever reads the page sees them all: no names, titles or addresses. A label whose values never repeat fills Prometheus; one warning comes at 2,000.
- **`Gauge.Only`** is for one state of many: this one is 1, the others are 0. **`Histogram`** counts how long things take.
- **`subflux_build_info`** and seven numbers about the process come by themselves, under the names Go dashboards look for: start, processor time, memory, open files, goroutines, heap, Go version.
- Mistakes in the program (a wrong name, one twice, a wrong number of label values) panic when it starts or at the first use.

For exemplars, native histograms or numbers from other libraries take [prometheus/client_golang](https://github.com/prometheus/client_golang).
