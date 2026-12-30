package webhook_test

import (
	"context"
	"fmt"

	"github.com/cplieger/go/core/masked"
	"github.com/cplieger/go/webhook"
)

// A settings page shows the fields of a template and what would be sent.
func ExampleTemplate_Preview() {
	templates, _ := webhook.Load(context.Background(), "")
	ntfy, _ := templates.Get("ntfy")
	for _, f := range ntfy.Fields() {
		fmt.Println(f.Name, f.Kind)
	}
	p, err := ntfy.Preview(webhook.Values{
		"topic": masked.NewSecret("my-topic"),
		"key":   masked.NewSecret("tk_123"),
	}, webhook.Message{Title: "Backup is late", Text: "Look at it.", Level: webhook.Critical})
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println(p.Method, p.Host, p.Headers)
	fmt.Println(p.Body)
	// Output:
	// Server address
	// Topic secret
	// Access token secret
	// Title line
	// Content text
	// POST ntfy.sh [{Authorization Bearer ••••}]
	// {"topic":"••••","title":"Backup is late","message":"Look at it.","priority":5}
}

// A tool without users sends to a server at home.
func ExampleSender_Send() {
	templates, _ := webhook.Load(context.Background(), "")
	gotify, _ := templates.Get("gotify")
	values := webhook.Values{
		"address": masked.NewSecret("http://169.254.169.254"),
		"key":     masked.NewSecret("token"),
	}
	r := webhook.NewSender(webhook.Config{UserAgent: "mytool"}).Send(context.Background(), &gotify, values,
		webhook.Message{Title: "Job is late", Text: "No sign for two hours."}, webhook.Reach{Home: true})
	fmt.Println(r.Outcome, r.Err)
	// Output: never webhook: not_allowed at 169.254.169.254: The address leads to a place that is not allowed.
}
