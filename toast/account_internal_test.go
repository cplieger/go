package toast

import (
	"fmt"
	"slices"
	"testing"
	"time"
)

// forgetTx answers the reads readyToForget makes over a list of forgotten
// accounts in order, each in owing holding one locked toast with a pending
// delivery. Every other Tx method is the nil embedded one's.
type forgetTx struct {
	Tx
	owing    map[string]bool
	accounts []string
}

func (f forgetTx) Forgotten(from string, limit int) ([]string, string, error) {
	start := 0
	if from != "" {
		start, _ = slices.BinarySearch(f.accounts, from)
		if start < len(f.accounts) && f.accounts[start] == from {
			start++
		}
	}
	rest := f.accounts[start:]
	n := min(limit, len(rest))
	next := ""
	if n < len(rest) {
		next = rest[n-1]
	}
	return slices.Clone(rest[:n]), next, nil
}

func (f forgetTx) ToastsOf(account string, _ Range) ([]ToastRow, string, error) {
	if !f.owing[account] {
		return nil, "", nil
	}
	return []ToastRow{{ID: "toast-" + account, Receiver: account, Locked: true}}, "", nil
}

func (forgetTx) DeliveriesOf(string) ([]DeliveryRow, error) {
	return []DeliveryRow{{State: DeliveryPending}}, nil
}

func TestReadyToForgetPastOwingPages(t *testing.T) {
	f := forgetTx{owing: map[string]bool{}}
	for i := range 2*batch + 1 {
		a := fmt.Sprintf("acc-owes-%05d", i)
		f.accounts = append(f.accounts, a)
		f.owing[a] = true
	}
	const free = "acc-zfree"
	f.accounts = append(f.accounts, free)
	t.Run("a free account after pages of owing accounts is ready", func(t *testing.T) {
		got, err := readyToForget(f, time.Unix(0, 0))
		if err != nil || !slices.Equal(got, []string{free}) {
			t.Errorf("readyToForget = %v, %v; want [%s]", got, err, free)
		}
	})
	t.Run("only owing accounts leave none ready", func(t *testing.T) {
		g := f
		g.accounts = f.accounts[:len(f.accounts)-1]
		got, err := readyToForget(g, time.Unix(0, 0))
		if err != nil || len(got) != 0 {
			t.Errorf("readyToForget = %v, %v; want none", got, err)
		}
	})
}
