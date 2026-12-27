package wiregen_test

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/cplieger/go/httpwire"
	"github.com/cplieger/go/wiregen/v3"
	"github.com/cplieger/go/wiregen/v3/testdata/offers"
)

func offersRegistry(t *testing.T) *testRegistry {
	t.Helper()
	d, err := httpwire.Derive(described(offers.Table()), nil)
	if err != nil {
		t.Fatal(err)
	}
	r := tableRegistry(t, d)
	r.Enums = append(r.Enums, wiregen.StringEnum[offers.Method]())
	return r
}

// The type of a list of offers has two forms for each call, told apart by
// whether it is blocked.
func TestOffersInTheClientsTypes(t *testing.T) {
	types := mustGen(t, offersRegistry(t).typesFile)
	for _, want := range []string{
		"  offers?: PullOffers;\n",
		`/** PullOffers is what can be done with a pull request now. */
export type PullOffers = (
  | {
      /** Merge puts the request into its branch. */
      call: "pulls.merge";
      note?: string;
      methods: Method[];
      /** Queue says that the branch merges through a queue. */
      queue: boolean;
      blocked?: undefined;
    }
  | {
      /** Merge puts the request into its branch. */
      call: "pulls.merge";
`,
	} {
		if !strings.Contains(types, want) {
			t.Errorf("the types lack %q:\n%s", want, types)
		}
	}
	if strings.Contains(types, "MergeOffer") {
		t.Errorf("the types name what an offer holds apart from it:\n%s", types)
	}
}

// Where the table skips every call a thing could offer, its list is there and
// stays empty.
func TestOffersOfSkippedCallsAlone(t *testing.T) {
	tbl := offers.Table()
	kept := tbl.Endpoints[:0]
	var acts []httpwire.Endpoint
	for _, ep := range tbl.Endpoints {
		if ep.Method == http.MethodPost {
			acts = append(acts, ep)
			continue
		}
		kept = append(kept, ep)
	}
	tbl.Endpoints = kept
	pulls := &httpwire.Adapter{Name: "pullhttp", Endpoints: acts}
	names := make([]string, 0, len(acts))
	for i := range acts {
		acts[i].Adapter = pulls.Name
		names = append(names, acts[i].Name)
		pulls.Bindings = append(pulls.Bindings, httpwire.Bind(acts[i].Name, func(context.Context, httpwire.Call[offers.PullID, httpwire.None, httpwire.None, httpwire.None]) (httpwire.None, error) {
			return httpwire.None{}, nil
		}))
	}
	tbl.Adapters = []httpwire.AdapterUse{{Adapter: pulls, Skip: names}}
	d, err := httpwire.Derive(described(tbl), nil)
	if err != nil {
		t.Fatal(err)
	}
	r := tableRegistry(t, d)
	r.Enums = append(r.Enums, wiregen.StringEnum[offers.Method]())
	r.opts = append(r.opts, wiregen.WithArbitraries(true))
	for what, got := range map[string]string{
		"export type PullOffers = never[];": mustGen(t, r.typesFile),
		"return [];":                        mustGen(t, r.decodersFile),
		"fc.constant<PullOffers>([])":       mustGen(t, r.arbitrariesFile),
	} {
		if !strings.Contains(got, what) {
			t.Errorf("no %q in\n%s", what, got)
		}
	}
	schemas := obj(obj(decodeDoc(t, mustGen(t, r.openapiFile))["components"])["schemas"])
	if got := jsonOf(t, schemas["PullOffers"]); got != `{"maxItems":0,"type":"array"}` {
		t.Errorf("PullOffers = %s, want an empty list", got)
	}
}

// A call that no table names is refused, and never left out of the list as one
// the table skips.
func TestOffersOfNoRowAreRefused(t *testing.T) {
	flying := offersRegistry(t)
	flying.Types = append(flying.Types, wiregen.TypeRef[offers.Flying]())
	alone := newTestRegistry()
	alone.Types = []wiregen.Type{wiregen.TypeRef[offers.Pull]()}
	alone.Enums = []wiregen.EnumRef{wiregen.StringEnum[offers.Method]()}
	for want, r := range map[string]*testRegistry{
		"offers pulls.fly, which is no row of the table": flying,
		"offers pulls.merge, which is no row of a table": alone,
	} {
		if err := generateErr(t, r); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("Generate = %v, want %q", err, want)
		}
	}
}

// The document states each call's offer as one component: what it always
// has, what it has while it is open, and the codes it can be blocked with.
func TestOffersInTheDocument(t *testing.T) {
	r := offersRegistry(t)
	schemas := obj(obj(decodeDoc(t, mustGen(t, r.openapiFile))["components"])["schemas"])
	const at = "#/components/schemas/PullOffers."
	list := map[string]any{"type": "array", "items": map[string]any{
		"oneOf":               []any{map[string]any{"$ref": at + "pulls.merge"}, map[string]any{"$ref": at + "pulls.close"}, map[string]any{"$ref": at + "pulls.fetch"}},
		"discriminator":       map[string]any{"propertyName": "call", "mapping": map[string]any{"pulls.merge": at + "pulls.merge", "pulls.close": at + "pulls.close", "pulls.fetch": at + "pulls.fetch"}},
		"x-extensible-one-of": true,
	}}
	if got := jsonOf(t, schemas["PullOffers"]); got != jsonOf(t, list) {
		t.Errorf("PullOffers = %s, want %s", got, jsonOf(t, list))
	}
	merge := obj(schemas["PullOffers.pulls.merge"])
	if got := jsonOf(t, []any{merge["required"], merge["x-offer-holds"]}); got != `[["call"],["methods","queue"]]` {
		t.Errorf("an offer of the merge always has, and while open: %s", got)
	}
	props := obj(merge["properties"])
	if got := jsonOf(t, props["call"]); got != `{"const":"pulls.merge"}` {
		t.Errorf("call = %s", got)
	}
	codes, _ := obj(props["blocked"])["x-extensible-enum"].([]any)
	if !slices.Contains(codes, any("repo_archived")) || slices.Contains(codes, any("host_down")) || slices.Contains(codes, any("internal_error")) || slices.Contains(codes, any("method_not_allowed")) || slices.Contains(codes, any("invalid_path")) {
		t.Errorf("blocked by %v, want the refusals of the call and none of the server's failures or of the checks before it", codes)
	}
	for _, name := range []string{"note", "reason", "detail"} {
		if props[name] == nil {
			t.Errorf("the merge's offer states no %s", name)
		}
	}
	if fetch := obj(obj(schemas["PullOffers.pulls.fetch"])["properties"]); fetch["blocked_from"] == nil {
		t.Errorf("an offer that ends states no time: %v", fetch)
	}
	if schemas["MergeOffer"] != nil || schemas["OfferEnds"] != nil || schemas["BlockedOffer"] != nil {
		t.Error("the document has a component of what an offer holds")
	}
	if md, err := r.file(t.Context(), "reference Markdown"); err != nil || !strings.Contains(md, "PullOffers.pulls.merge") {
		t.Errorf("the reference page does not name the offer (%v)", err)
	}
}
