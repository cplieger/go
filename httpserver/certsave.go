package httpserver

import (
	"context"
	"errors"
	"net/http"
	"slices"
)

// Save makes a the live authority list. It issues a serving certificate for
// a and builds every registered gate for it, then calls persist, and
// publishes only once persist returns nil. persist stores the whole new
// settings or returns an error having stored none, resolving its own
// ambiguous write before it answers. An error from persist or before it
// changes nothing; an error after it is the serving certificate file's write,
// with a saved and served and the file rewritten by the next Save, renewal or
// start. One Save, renewal or rotation runs at a time.
func (c *Certs) Save(a *Authorities, persist func() error) error {
	if a == nil || persist == nil {
		return errors.New("httpserver: Save needs an authority list and a persist function")
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closing.Load() {
		return errCertsClosed
	}
	now := c.clock.now()
	g := c.gen.Load()
	leaf, err := newLeaf(c.rand, now, g.root, c.fixedName, a)
	if err != nil {
		return err
	}
	gates, err := c.buildGates(a)
	if err != nil {
		return err
	}
	if err := persist(); err != nil {
		return err
	}
	werr := c.dir.writeLeaf(context.Background(), leaf)
	c.gen.Store(newGeneration(a, g.root, leaf, gates))
	c.afterPublish(now, werr, "list_change")
	select {
	case c.rearm <- struct{}{}:
	default:
	}
	return werr
}

// register adds a gate the store rebuilds at every Save, building it for the
// live list now. It returns the gate's index in every generation.
func (c *Certs) register(b gateBuilder) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closing.Load() {
		return 0, errCertsClosed
	}
	g := c.gen.Load()
	h, err := b(g.auth)
	if err != nil {
		return 0, err
	}
	c.builders = append(c.builders, b)
	gates := append(slices.Clone(g.gates), h)
	c.gen.Store(newGeneration(g.auth, g.root, g.leaf, gates))
	return len(gates) - 1, nil
}

func (c *Certs) buildGates(a *Authorities) ([]http.Handler, error) {
	gates := make([]http.Handler, 0, len(c.builders))
	for _, b := range c.builders {
		h, err := b(a)
		if err != nil {
			return nil, err
		}
		gates = append(gates, h)
	}
	return gates, nil
}
