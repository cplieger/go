package kirocli_test

import (
	"encoding/json"
	"testing"

	"github.com/cplieger/go/kirocli"
)

func FuzzDecodeSessionRecord_idThroughGate(f *testing.F) {
	for _, seed := range []string{
		`{"id":"sess_abc"}`, `{"id":"sess_a","id":"sess_b"}`, `{"ID":"sess_abc"}`, `{"id":"sess_../x"}`,
		`{"id":"sess_abc","_meta":{"kiro":{"workflow":{"workflowId":"wf"}}},"workspacePaths":["/w"],"title":"t"}`,
		`{"id":"sess_abc","_meta":null}`, `[]`, `null`, `{`,
	} {
		f.Add([]byte(seed))
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		rec, err := kirocli.DecodeSessionRecord(data)
		if err != nil {
			return
		}
		var top map[string]json.RawMessage
		var raw string
		if json.Unmarshal(data, &top) != nil || json.Unmarshal(top["id"], &raw) != nil || rec.ID.String() != raw {
			t.Fatalf("DecodeSessionRecord(%q).ID = %q, want the exact \"id\" member", data, rec.ID)
		}
		if _, err := kirocli.ParseSessionID(raw); err != nil {
			t.Fatalf("DecodeSessionRecord(%q) admitted %q, which the gate refuses", data, raw)
		}
	})
}
