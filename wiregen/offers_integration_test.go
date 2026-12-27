//go:build integration

package wiregen_test

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/wiregen/v3"
	"github.com/cplieger/go/wiregen/v3/testdata/offers"
)

const offersMain = `import * as fc from "fast-check";
import { arbPull } from "./arbitraries.gen.js";
import { decodePull, decodePullOffers } from "./decoders.gen.js";
import type { PullOffers } from "./types.gen.js";
// Each form of an offer is told by its blocked, and an open one has what the
// page needs for it.
const says = (o: PullOffers[number]): string => {
  if (o.call === "pulls.merge") {
    return o.blocked === undefined ? "merge " + String(o.queue) + " " + (o.methods ?? []).join("+") : "no merge " + o.blocked;
  }
  return o.call + " " + String(o.blocked);
};
const ends = (o: PullOffers[number]): string | undefined => (o.call === "pulls.fetch" ? o.blocked_from : undefined);
const answered = ANSWER;
const read = decodePull(answered);
const later = decodePullOffers([{ call: "pulls.fly", wings: 2 }, { call: "pulls.close", blocked: "a_later_code", more: 1 }]);
let refused = "";
try {
  decodePullOffers([{ call: "pulls.merge", queue: true }]);
} catch (e) {
  refused = String(e);
}
const drawn = await fc.sample(arbPull, { numRuns: 200, seed: 7 });
const same = drawn.filter((p) => JSON.stringify(decodePull(p)) !== "").length;
const calls = new Set(drawn.flatMap((p) => (p.offers ?? []).map((o) => o.call + (o.blocked === undefined ? " open" : " blocked"))));
console.log(JSON.stringify({ read: (read.offers ?? []).map(says), reason: read.offers, later, refused, ends: (read.offers ?? []).map(ends).filter((e) => e !== undefined), same, calls: [...calls].sort() }));
`

// What the server answers compiles and decodes in the client: an offer that
// is open with what it holds, a blocked one with its code, none of a call
// that the client does not know.
func TestOffersRoundTrip(t *testing.T) {
	r := offersRegistry(t)
	r.opts = append(r.opts, wiregen.WithArbitraries(true))
	pull := func(ctx context.Context) (offers.Pull, error) {
		can, err := httpwire.OffersOf(ctx, offers.PullOffers{
			Merge: httpwire.OfferOf(offers.MergeOffer{Queue: true, Methods: []offers.Method{offers.Squash}}, nil),
			Close: httpwire.OfferOf(httpwire.None{}, &httpwire.Error{Code: "repo_archived", Reason: "by_owner"}),
			Fetch: httpwire.OfferOf(offers.FetchOffer{At: time.Date(2026, 12, 27, 14, 15, 0, 0, time.UTC), Code: "repo_archived"}, nil),
		})
		return offers.Pull{Title: "t", Offers: can}, err
	}
	act := func(context.Context, httpwire.Call[offers.PullID, none, none, none]) (none, error) {
		return none{}, nil
	}
	api := startAPI(t, r.Table, []httpwire.Binding{
		httpwire.Bind("pulls.get", func(ctx context.Context, _ httpwire.Call[offers.PullID, none, none, none]) (offers.Pull, error) {
			return pull(ctx)
		}),
		httpwire.Bind("pulls.list", func(context.Context, httpwire.Call[none, offers.Asked, none, none]) (httpwire.List[offers.Pull], error) {
			return httpwire.List[offers.Pull]{}, nil
		}),
		httpwire.Bind("pulls.merge", act), httpwire.Bind("pulls.close", act), httpwire.Bind("pulls.fetch", act),
	}, []byte(mustGen(t, r.openapiFile)))
	w := answerOf(t, api, "/api/pulls/1")
	if w.Code != http.StatusOK {
		t.Fatalf("answered %d %s", w.Code, w.Body)
	}
	out := runFastCheck(t, r, map[string]string{"fetch-client.ts": fetchTS(t), "main.ts": "const ANSWER: unknown = " + w.Body.String() + ";\n" + offersMain})
	var got struct {
		Ends    []string         `json:"ends"`
		Refused string           `json:"refused"`
		Read    []string         `json:"read"`
		Calls   []string         `json:"calls"`
		Reason  []map[string]any `json:"reason"`
		Later   []map[string]any `json:"later"`
		Same    int              `json:"same"`
	}
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("node output: %v\n%s", err, out)
	}
	if s := jsonOf(t, got.Read); s != `["merge true squash","pulls.close repo_archived","pulls.fetch repo_archived"]` {
		t.Errorf("read as %s", s)
	}
	if s := jsonOf(t, got.Reason[1:]); s != `[{"blocked":"repo_archived","call":"pulls.close","reason":"by_owner"},{"blocked":"repo_archived","blocked_from":"2026-12-27T14:15:00Z","call":"pulls.fetch"}]` {
		t.Errorf("the blocked and the ending offer decode as %s", s)
	}
	if s := jsonOf(t, got.Later); s != `[{"blocked":"a_later_code","call":"pulls.close"}]` {
		t.Errorf("an answer of a later version decodes as %s", s)
	}
	if got.Refused == "" || got.Same != 200 {
		t.Errorf("an open offer with a member missing: %q, %d of 200 draws decode", got.Refused, got.Same)
	}
	if s := jsonOf(t, got.Ends); s != `["2026-12-27T14:15:00Z"]` {
		t.Errorf("the offer that ends says %s", s)
	}
	if len(got.Calls) != 6 {
		t.Errorf("the arbitrary draws %v, want each call open and blocked", got.Calls)
	}
}
