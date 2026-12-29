package toasttest

import (
	"errors"
	"slices"
	"testing"

	"github.com/cplieger/go/core/errcode"
	"github.com/cplieger/go/toast"
	"github.com/cplieger/go/toast/internal/store"
	"github.com/cplieger/go/toast/toasttest/testdata"
)

func (r *rig) save(p toast.Principal, ifMatch string, doc toast.Preferences) (toast.Preferences, error) {
	r.t.Helper()
	return r.svc.SavePreferences(r.t.Context(), p, ifMatch, doc)
}

func (r *rig) mustSave(p toast.Principal, ifMatch string, doc toast.Preferences) toast.Preferences {
	r.t.Helper()
	got, err := r.save(p, ifMatch, doc)
	if err != nil {
		r.t.Fatalf("SavePreferences: %v", err)
	}
	return got
}

func customDoc(kinds map[string]toast.Switches) toast.Preferences {
	if kinds == nil {
		kinds = map[string]toast.Switches{}
	}
	return toast.Preferences{Preset: "custom", Custom: kinds}
}

func fieldsOf(t *testing.T, err error) errcode.FieldErrors {
	t.Helper()
	fs, ok := errors.AsType[errcode.FieldErrors](err)
	if !ok {
		t.Fatalf("err = %v, want an errcode.FieldErrors", err)
	}
	return fs
}

func hasField(fs errcode.FieldErrors, path string, code errcode.Code) bool {
	return slices.ContainsFunc(fs, func(f errcode.Field) bool { return f.Path == path && f.Code == code })
}

func TestPreferenceResolution(t *testing.T) {
	r, _ := newReadRig(t)
	me := testdata.Session(alice)
	t.Run("no stored document answers the default preset", func(t *testing.T) {
		doc, err := r.svc.Preferences(t.Context(), me)
		if err != nil || doc.Preset != testdata.PresetStandard || doc.Revision != "" || doc.Custom != nil {
			t.Errorf("Preferences = %+v, %v", doc, err)
		}
	})
	var rev string
	t.Run("a Custom save is stored and answered with a new revision", func(t *testing.T) {
		got := r.mustSave(me, "", customDoc(map[string]toast.Switches{testdata.KindImport: {InApp: true}}))
		if got.Preset != "custom" || got.Custom[testdata.KindImport] != (toast.Switches{InApp: true}) || got.Revision == "" {
			t.Errorf("saved = %+v", got)
		}
		rev = got.Revision
		if read, _ := r.svc.Preferences(t.Context(), me); read.Revision != rev || read.Custom[testdata.KindImport] != (toast.Switches{InApp: true}) {
			t.Errorf("read back = %+v", read)
		}
	})
	t.Run("a save against another revision is stale and writes nothing", func(t *testing.T) {
		if _, err := r.save(me, "old", toast.Preferences{Preset: testdata.PresetEverything}); !errors.Is(err, toast.ErrStale) {
			t.Errorf("SavePreferences = %v, want ErrStale", err)
		}
		if read, _ := r.svc.Preferences(t.Context(), me); read.Preset != "custom" {
			t.Errorf("the stale save wrote %q", read.Preset)
		}
	})
	t.Run("a preset choice overwrites Custom", func(t *testing.T) {
		got := r.mustSave(me, rev, toast.Preferences{Preset: testdata.PresetEssential, TZ: "Europe/Paris"})
		if got.Preset != testdata.PresetEssential || got.Custom != nil || got.TZ != "Europe/Paris" || got.Revision == rev {
			t.Errorf("saved = %+v", got)
		}
	})
	t.Run("the saved preset decides the next raise", func(t *testing.T) {
		r.raise(toast.Toast{Kind: testdata.KindImport, Subject: "import:1", To: toast.Starter(alice), Facts: map[string]any{"job": "j", "series": "s", "finished": serviceStart}})
		if _, ok := r.open(alice, "import:1"); ok {
			t.Error("an import, outside Essential, was written")
		}
	})
}

func TestSaveEffects(t *testing.T) {
	t.Run("both switches off closes the kind's open toasts kind_off", func(t *testing.T) {
		r, _ := newReadRig(t)
		r.raise(itemFailed("item:1"))
		r.mustSave(testdata.Session(alice), "", customDoc(map[string]toast.Switches{testdata.KindItemFailed: {}}))
		if row := r.ofKind(alice, testdata.KindItemFailed)[0]; row.State != toast.Closed || row.Cause != store.CauseKindOff {
			t.Errorf("row = %v %v, want closed kind_off", row.State, row.Cause)
		}
	})
	t.Run("the browser switch off cancels pushes and keeps the row", func(t *testing.T) {
		r, _ := newReadRig(t)
		r.raise(itemFailed("item:1"))
		row, _ := r.open(alice, "item:1")
		r.update(func(tx *store.Tx) error {
			return errors.Join(
				putSub(tx, store.Subscription{ID: "s1", Account: alice}, ""),
				tx.PutDelivery(&store.Delivery{ToastID: row.ID, SubscriptionID: "s1", State: store.DeliveryPending, NextAt: serviceStart}),
			)
		})
		r.mustSave(testdata.Session(alice), "", customDoc(map[string]toast.Switches{testdata.KindItemFailed: {InApp: true}}))
		got := r.toast(row.ID)
		if got.State != toast.Open || got.Push.State != toast.PushNone {
			t.Errorf("row = %v push %v, want open with no push", got.State, got.Push.State)
		}
		if ds := r.deliveries(row.ID); ds[0].State != store.DeliveryExpired {
			t.Errorf("delivery = %v, want expired", ds[0].State)
		}
	})
	t.Run("the in-app switch off alone keeps the row and its push", func(t *testing.T) {
		r, _ := newReadRig(t)
		r.raise(itemFailed("item:1"))
		r.mustSave(testdata.Session(alice), "", customDoc(map[string]toast.Switches{testdata.KindItemFailed: {Browser: true}}))
		if got, _ := r.open(alice, "item:1"); !offered(got.Push) {
			t.Errorf("push = %+v, want still held for the browser", got.Push)
		}
	})
	t.Run("a locked toast stays open under any save", func(t *testing.T) {
		r, _ := newReadRig(t)
		r.raise(password("pw:1"))
		r.mustSave(testdata.Session(alice), "", toast.Preferences{Preset: testdata.PresetEssential})
		if _, ok := r.open(alice, "pw:1"); !ok {
			t.Error("the locked toast closed")
		}
	})
}

func TestSaveFields(t *testing.T) {
	r, d := newReadRig(t)
	me := testdata.Session(alice)
	d.kinds[testdata.KindMention] = true
	cases := []struct {
		doc  toast.Preferences
		name string
		path string
		code errcode.Code
	}{
		{name: "no preset", doc: toast.Preferences{}, path: "preset", code: errcode.FieldRequired},
		{name: "an unknown preset", doc: toast.Preferences{Preset: "loud"}, path: "preset", code: errcode.FieldMalformed},
		{name: "a zone LoadLocation refuses", doc: toast.Preferences{Preset: testdata.PresetStandard, TZ: "Mars/Olympus"}, path: "tz", code: errcode.FieldMalformed},
		{name: "custom under a preset", doc: toast.Preferences{Preset: testdata.PresetStandard, Custom: map[string]toast.Switches{testdata.KindImport: {}}}, path: "custom", code: errcode.FieldUnion},
		{name: "Custom with no custom", doc: toast.Preferences{Preset: "custom"}, path: "custom", code: errcode.FieldRequired},
		{name: "an unknown kind", doc: customDoc(map[string]toast.Switches{"nope": {}}), path: "custom[nope]", code: errcode.FieldUnknown},
		{name: "a kind the reader may not read", doc: customDoc(map[string]toast.Switches{testdata.KindMention: {}}), path: "custom[mention]", code: errcode.FieldUnknown},
		{name: "an unknown kind with dots in its name", doc: customDoc(map[string]toast.Switches{"host.reenrol_required": {}}), path: "custom[host.reenrol_required]", code: errcode.FieldUnknown},
		{name: "a kind name no path element holds", doc: customDoc(map[string]toast.Switches{"a/b": {}}), path: "custom", code: errcode.FieldUnknown},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := r.save(me, "", c.doc)
			fs := fieldsOf(t, err)
			if !hasField(fs, c.path, c.code) {
				t.Errorf("fields = %+v, want %s %s", []errcode.Field(fs), c.path, c.code)
			}
			for _, f := range fs {
				if !f.Valid() {
					t.Errorf("field %+v fails errcode.Field.Valid", f)
				}
			}
		})
	}
	t.Run("a refused save writes nothing", func(t *testing.T) {
		if doc, _ := r.svc.Preferences(t.Context(), me); doc.Revision != "" {
			t.Errorf("a refused save stored %+v", doc)
		}
	})
}

func TestSaveLockedFields(t *testing.T) {
	r, _ := newReadRig(t)
	me := testdata.Session(alice)
	lockedPath := "custom[" + testdata.KindPassword + "]"
	t.Run("a locked kind beside another refused field answers both under ErrKindLocked", func(t *testing.T) {
		doc := customDoc(map[string]toast.Switches{testdata.KindPassword: {InApp: true}, "host.unknown": {}})
		doc.TZ = "Mars/Olympus"
		_, err := r.save(me, "", doc)
		if !errors.Is(err, toast.ErrKindLocked) {
			t.Errorf("SavePreferences = %v, want ErrKindLocked", err)
		}
		fs := fieldsOf(t, err)
		for _, want := range []errcode.Field{
			{Path: lockedPath, Code: "kind_locked"},
			{Path: "custom[host.unknown]", Code: errcode.FieldUnknown},
			{Path: "tz", Code: errcode.FieldMalformed},
		} {
			if !hasField(fs, want.Path, want.Code) {
				t.Errorf("fields = %+v, want %s %s among them", []errcode.Field(fs), want.Path, want.Code)
			}
		}
		if len(fs) != 3 {
			t.Errorf("fields = %+v, want 3", []errcode.Field(fs))
		}
	})
	t.Run("every locked kind turned off is named", func(t *testing.T) {
		_, err := r.save(me, "", customDoc(map[string]toast.Switches{testdata.KindPassword: {}, testdata.KindSession: {Browser: true}, "reply": {}}))
		if !errors.Is(err, toast.ErrKindLocked) {
			t.Errorf("SavePreferences = %v, want ErrKindLocked", err)
		}
		fs := fieldsOf(t, err)
		for _, kind := range []string{testdata.KindPassword, testdata.KindSession, "reply"} {
			if !hasField(fs, "custom["+kind+"]", "kind_locked") {
				t.Errorf("fields = %+v, want custom[%s] kind_locked", []errcode.Field(fs), kind)
			}
		}
	})
	t.Run("a refusal with no locked kind is not ErrKindLocked", func(t *testing.T) {
		_, err := r.save(me, "", customDoc(map[string]toast.Switches{testdata.KindPassword: {InApp: true, Browser: true}, "host.unknown": {}}))
		if errors.Is(err, toast.ErrKindLocked) {
			t.Errorf("SavePreferences = %v, want no ErrKindLocked", err)
		}
		if fs := fieldsOf(t, err); len(fs) != 1 || !hasField(fs, "custom[host.unknown]", errcode.FieldUnknown) {
			t.Errorf("fields = %+v, want custom[host.unknown] unknown alone", []errcode.Field(fs))
		}
	})
	t.Run("a refused save writes nothing", func(t *testing.T) {
		if doc, _ := r.svc.Preferences(t.Context(), me); doc.Revision != "" {
			t.Errorf("a refused save stored %+v", doc)
		}
	})
}

func TestReplySwitches(t *testing.T) {
	r, _ := newReadRig(t)
	me := testdata.Session(alice)
	t.Run("reply's in-app switch off is ErrKindLocked", func(t *testing.T) {
		_, err := r.save(me, "", customDoc(map[string]toast.Switches{"reply": {Browser: true}}))
		if !errors.Is(err, toast.ErrKindLocked) {
			t.Errorf("SavePreferences = %v, want ErrKindLocked", err)
		}
	})
	t.Run("the cap's fold is no kind a person sets", func(t *testing.T) {
		_, err := r.save(me, "", customDoc(map[string]toast.Switches{"capped": {}}))
		if fs := fieldsOf(t, err); len(fs) != 1 || fs[0].Path != "custom[capped]" || fs[0].Code != errcode.FieldUnknown {
			t.Errorf("SavePreferences = %v, want custom[capped] unknown", err)
		}
	})
	t.Run("reply's browser switch is free", func(t *testing.T) {
		got := r.mustSave(me, "", customDoc(map[string]toast.Switches{"reply": {InApp: true}, testdata.KindPassword: {InApp: true, Browser: true}}))
		if got.Custom["reply"] != (toast.Switches{InApp: true}) {
			t.Errorf("saved = %+v", got.Custom)
		}
	})
}

func TestKinds(t *testing.T) {
	r, d := newReadRig(t)
	d.kinds[testdata.KindMention] = true
	v, err := r.svc.Kinds(t.Context(), testdata.Session(alice), "ja")
	if err != nil {
		t.Fatalf("Kinds: %v", err)
	}
	byName := map[string]toast.KindInfo{}
	for _, k := range v.Kinds {
		byName[k.Name] = k
	}
	t.Run("reply first, the unreadable kind left out", func(t *testing.T) {
		if v.Kinds[0].Name != "reply" || v.Kinds[0].Locked != toast.LockedInApp {
			t.Errorf("first = %+v, want reply locked in the app", v.Kinds[0])
		}
		if _, ok := byName[testdata.KindMention]; ok {
			t.Error("a kind the reader may not read was listed")
		}
	})
	t.Run("fold preferences mark a window-fold or digest member for one Include switch", func(t *testing.T) {
		for kind, want := range map[string]bool{
			testdata.KindReview: true, testdata.KindPick: true, testdata.KindRound: true,
			testdata.KindReleaseBetter: false, testdata.KindItemFailed: false, testdata.KindReviewFold: false,
		} {
			if got := byName[kind].Include; got != want {
				t.Errorf("%s Include = %v, want %v", kind, got, want)
			}
		}
		if k := byName[testdata.KindReview]; k.Into != testdata.KindReviewFold {
			t.Errorf("review = %+v", k)
		}
	})
	t.Run("labels in the best language, else the default's, else the key", func(t *testing.T) {
		if got := byName[testdata.KindItemFailed].Label; got != "項目の失敗" {
			t.Errorf("item.failed label = %q", got)
		}
		if got := byName[testdata.KindReview].Label; got != "Review requested" {
			t.Errorf("review label = %q, want the default language's", got)
		}
		if got := byName["reply"].Label; got != "reply" {
			t.Errorf("reply label = %q, want its name: the built-in kind has no words", got)
		}
		if v.Categories[0] != (toast.CategoryInfo{ID: testdata.CategoryJobs, Label: "ジョブ"}) {
			t.Errorf("categories = %+v", v.Categories)
		}
		if p := v.Presets[1]; p.ID != testdata.PresetStandard || !p.Default || p.Label != "preset.standard" {
			t.Errorf("standard preset = %+v, want the default, labelled by its key", p)
		}
		if p := v.Presets[0]; p.Label != "Essential" || p.Description != "What needs you." || p.Default {
			t.Errorf("essential preset = %+v", p)
		}
	})
}
