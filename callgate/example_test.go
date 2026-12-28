package callgate_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/cplieger/go/callgate"
	"github.com/cplieger/go/httpclient/v2"
)

var outcomeNames = map[callgate.Outcome]string{
	callgate.OutcomeOK:      "ok",
	callgate.OutcomeRefused: "refused",
	callgate.OutcomeUnknown: "unknown",
}

func ExampleOutcomeOf() {
	failed := errors.New("the write failed")
	req, _ := http.NewRequest(http.MethodPost, "http://127.0.0.1:1/", strings.NewReader("x"))
	resp, refused := httpclient.WitnessSend(nil).RoundTrip(req) // the error proves that nothing left
	if refused == nil {
		resp.Body.Close()
	}
	for _, c := range []struct {
		err    error
		name   string
		answer callgate.Answer
	}{
		{name: "accepted"},
		{name: "refused by the gate", err: &callgate.RefusedError{Code: callgate.CodeHeld}},
		{name: "a permanent 4xx", err: failed, answer: callgate.Answer{Kind: callgate.OK, Status: 422}},
		{name: "a proxy's 502", err: failed, answer: callgate.Answer{Kind: callgate.Transient, Status: 502}},
		{name: "a refused connection", err: refused, answer: callgate.Answer{Kind: callgate.Transient, Cause: httpclient.CauseOf(refused)}},
		{name: "a timeout", err: failed, answer: callgate.Answer{Kind: callgate.Transient, Cause: httpclient.CauseTimeout}},
	} {
		fmt.Printf("%s: %s\n", c.name, outcomeNames[callgate.OutcomeOf(c.err, c.answer)])
	}
	// Output:
	// accepted: ok
	// refused by the gate: refused
	// a permanent 4xx: refused
	// a proxy's 502: unknown
	// a refused connection: refused
	// a timeout: unknown
}

func ExampleSettle() {
	r := callgate.Result{
		Outcome: callgate.OutcomeUnknown,
		Err:     errors.New("no reply"),
		Answer:  callgate.Answer{Kind: callgate.Transient, Cause: httpclient.CauseTimeout},
	}
	// The re-read finds the item as the write meant to leave it.
	r = callgate.Settle(context.Background(), r, func(context.Context) (bool, error) { return true, nil })
	fmt.Println(outcomeNames[r.Outcome], r.Err)
	// Output: ok <nil>
}

func ExampleCooldowns() {
	c := callgate.NewCooldowns(map[string]time.Duration{"rescan": 2 * time.Minute})

	// The app holds the item's lock around Check, the write and Start.
	fmt.Println("first rescan:", c.Check("rescan", "item-1"))
	c.Start("rescan", "item-1", callgate.OutcomeOK)

	if re, ok := errors.AsType[*callgate.RefusedError](c.Check("rescan", "item-1")); ok {
		fmt.Println("second rescan:", re.Code)
	}
	fmt.Println("another item:", c.Check("rescan", "item-2"))
	fmt.Println("an action with no cooldown:", c.Check("search", "item-1"))

	// A person fixed the cause and sends the rescan again.
	c.Clear("rescan", "item-1")
	fmt.Println("after Clear:", c.Check("rescan", "item-1"))
	// Output:
	// first rescan: <nil>
	// second rescan: cooldown_active
	// another item: <nil>
	// an action with no cooldown: <nil>
	// after Clear: <nil>
}
