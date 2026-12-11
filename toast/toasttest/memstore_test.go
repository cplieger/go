package toasttest

import (
	"errors"
	"iter"
	"slices"
	"testing"
	"time"

	"github.com/cplieger/go/toast"
)

var memStart = time.Date(2026, time.December, 17, 9, 0, 0, 0, time.UTC)

func newMem(t *testing.T, bound int) (*MemStore, *Clock) {
	t.Helper()
	c := NewClock(memStart)
	return NewMemStore(bound, c.Now), c
}

func openRow(id, receiver, subject string) toast.ToastRow {
	return toast.ToastRow{
		ID: id, Receiver: receiver, Subject: subject, Kind: "k",
		State: toast.Open, RaisedAt: memStart, Push: toast.Push{State: toast.PushNew},
	}
}

func update(t *testing.T, m *MemStore, fn func(toast.Tx) error) {
	t.Helper()
	if err := m.Update(t.Context(), fn); err != nil {
		t.Fatalf("Update: %v", err)
	}
}

func rev(t *testing.T, m *MemStore, id string) uint64 {
	t.Helper()
	var r toast.ToastRow
	err := m.View(t.Context(), func(tx toast.Tx) error {
		var err error
		r, _, err = tx.Toast(id)
		return err
	})
	if err != nil {
		t.Fatalf("View: %v", err)
	}
	return r.Rev
}

func TestMemStoreStamp(t *testing.T) {
	m, _ := newMem(t, 0)
	update(t, m, func(tx toast.Tx) error {
		if err := tx.PutToast(openRow("a", "1", "s1")); err != nil {
			return err
		}
		return tx.PutToast(openRow("b", "1", "s2"))
	})
	first := rev(t, m, "a")
	t.Run("one stamp per Update", func(t *testing.T) {
		if got := rev(t, m, "b"); got != first || first == 0 {
			t.Errorf("Rev of a = %d, of b = %d; want one non-zero stamp", first, got)
		}
	})
	update(t, m, func(toast.Tx) error { return nil })
	update(t, m, func(tx toast.Tx) error { return tx.PutToast(openRow("a", "1", "s1")) })
	t.Run("rises at each Update", func(t *testing.T) {
		if got := rev(t, m, "a"); got <= first {
			t.Errorf("Rev after a later Update = %d, want above %d", got, first)
		}
	})
	before := rev(t, m, "a")
	update(t, m, func(tx toast.Tx) error { return tx.PutPush("a", toast.Push{State: toast.PushNone}) })
	t.Run("PutPush keeps Rev", func(t *testing.T) {
		if got := rev(t, m, "a"); got != before {
			t.Errorf("Rev after PutPush = %d, want %d", got, before)
		}
	})
}

func TestMemStoreBound(t *testing.T) {
	m, _ := newMem(t, 2)
	update(t, m, func(tx toast.Tx) error {
		if err := tx.PutToast(openRow("a", "1", "s1")); err != nil {
			return err
		}
		return tx.PutToast(openRow("b", "1", "s2"))
	})
	update(t, m, func(tx toast.Tx) error {
		t.Run("unlocked row past the bound", func(t *testing.T) {
			if err := tx.PutToast(openRow("c", "1", "s3")); !errors.Is(err, toast.ErrBound) {
				t.Errorf("PutToast = %v, want ErrBound", err)
			}
		})
		t.Run("rewrite of a stored row", func(t *testing.T) {
			if err := tx.PutToast(openRow("a", "1", "s1")); err != nil {
				t.Errorf("PutToast = %v, want nil", err)
			}
		})
		t.Run("locked row", func(t *testing.T) {
			row := openRow("d", "1", "s4")
			row.Locked = true
			if err := tx.PutToast(row); err != nil {
				t.Errorf("PutToast = %v, want nil", err)
			}
		})
		t.Run("another receiver", func(t *testing.T) {
			if err := tx.PutToast(openRow("e", "2", "s1")); err != nil {
				t.Errorf("PutToast = %v, want nil", err)
			}
		})
		return nil
	})
	t.Run("refusal wrote nothing", func(t *testing.T) {
		err := m.View(t.Context(), func(tx toast.Tx) error {
			if _, ok, _ := tx.Toast("c"); ok {
				t.Error("the refused row is stored")
			}
			if _, ok, _ := tx.Toast("d"); !ok {
				t.Error("the locked row written after the refusal is missing")
			}
			return nil
		})
		if err != nil {
			t.Errorf("View: %v", err)
		}
	})
}

func TestMemStoreAfterFn(t *testing.T) {
	m, _ := newMem(t, 0)
	update(t, m, func(tx toast.Tx) error { return tx.PutToast(openRow("a", "1", "s1")) })
	var (
		kept    toast.Tx
		members iter.Seq2[toast.ToastRow, error]
	)
	err := m.View(t.Context(), func(tx toast.Tx) error {
		kept, members = tx, tx.ToastsBySubject("s1")
		return nil
	})
	if err != nil {
		t.Fatalf("View: %v", err)
	}
	t.Run("iterator", func(t *testing.T) {
		n := 0
		for _, err := range members {
			n++
			if !errors.Is(err, errTxDone) {
				t.Errorf("iterator answered %v, want errTxDone", err)
			}
		}
		if n != 1 {
			t.Errorf("iterator yielded %d times, want one error", n)
		}
	})
	t.Run("read", func(t *testing.T) {
		if _, _, err := kept.Toast("a"); !errors.Is(err, errTxDone) {
			t.Errorf("Toast = %v, want errTxDone", err)
		}
	})
}

func TestMemStoreRollback(t *testing.T) {
	m, _ := newMem(t, 0)
	boom := errors.New("boom")
	err := m.Update(t.Context(), func(tx toast.Tx) error {
		if err := tx.PutToast(openRow("a", "1", "s1")); err != nil {
			return err
		}
		return boom
	})
	if !errors.Is(err, boom) {
		t.Fatalf("Update = %v, want fn's error", err)
	}
	t.Run("nothing written", func(t *testing.T) {
		if got := rev(t, m, "a"); got != 0 {
			t.Errorf("row stored with Rev %d", got)
		}
	})
	t.Run("no wake", func(t *testing.T) {
		select {
		case <-m.Wake():
			t.Error("Wake sent after a failed Update")
		default:
		}
	})
	t.Run("nothing changed", func(t *testing.T) {
		if got := m.Changed(); len(got) != 0 {
			t.Errorf("Changed = %v, want none", got)
		}
	})
}

func TestMemStoreIn(t *testing.T) {
	m, _ := newMem(t, 0)
	var outer toast.Tx
	update(t, m, func(tx toast.Tx) error {
		outer = tx
		t.Run("own Update", func(t *testing.T) {
			in, err := m.In(toast.WrapTxn(tx))
			if err != nil || in != tx {
				t.Errorf("In = %v, %v; want the Update's Tx", in, err)
			}
		})
		t.Run("another store", func(t *testing.T) {
			other, _ := newMem(t, 0)
			if _, err := other.In(toast.WrapTxn(tx)); !errors.Is(err, errForeignTxn) {
				t.Errorf("In = %v, want errForeignTxn", err)
			}
		})
		return nil
	})
	t.Run("after its fn", func(t *testing.T) {
		if _, err := m.In(toast.WrapTxn(outer)); !errors.Is(err, errForeignTxn) {
			t.Errorf("In = %v, want errForeignTxn", err)
		}
	})
	t.Run("zero Txn", func(t *testing.T) {
		if _, err := m.In(toast.Txn{}); !errors.Is(err, errForeignTxn) {
			t.Errorf("In = %v, want errForeignTxn", err)
		}
	})
}

func TestMemStoreReportClear(t *testing.T) {
	type report struct{ table, reason, cause string }
	cases := []struct {
		table string
		want  []report
	}{
		{"toasts", []report{
			{"toasts", "format", ""},
			{"windows", "group", "toasts"},
			{"window_values", "group", "toasts"},
			{"deliveries", "cascade", "toasts"},
		}},
		{"window_values", []report{
			{"window_values", "format", ""},
			{"toasts", "group", "window_values"},
			{"windows", "group", "window_values"},
			{"deliveries", "cascade", "toasts"},
		}},
		{"installations", []report{
			{"installations", "format", ""},
			{"subscriptions", "cascade", "installations"},
			{"checkpoint", "group", "installations"},
			{"server_key", "group", "installations"},
			{"cursors", "group", "installations"},
		}},
		{"conditions", []report{{"conditions", "format", ""}}},
	}
	for _, tc := range cases {
		t.Run(tc.table, func(t *testing.T) {
			m, _ := newMem(t, 0)
			if err := m.reportClear(t.Context(), tc.table, "format"); err != nil {
				t.Fatalf("reportClear: %v", err)
			}
			var clears []toast.Clear
			update(t, m, func(tx toast.Tx) error {
				var err error
				if clears, err = tx.Clears(); err != nil {
					return err
				}
				for _, c := range clears {
					if err := tx.AckClear(c.Token); err != nil {
						return err
					}
				}
				return nil
			})
			got := make([]report, len(clears))
			for i, c := range clears {
				got[i] = report{c.Table, c.Reason, c.Cause}
			}
			if !slices.Equal(got, tc.want) {
				t.Errorf("Clears = %v, want %v", got, tc.want)
			}
			err := m.View(t.Context(), func(tx toast.Tx) error {
				left, err := tx.Clears()
				if len(left) != 0 {
					t.Errorf("Clears after AckClear = %v, want none", left)
				}
				return err
			})
			if err != nil {
				t.Errorf("View: %v", err)
			}
		})
	}
}
