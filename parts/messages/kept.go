package messages

import (
	"encoding/binary"
	"fmt"
	"time"

	"github.com/cplieger/bolttable/v2"
)

// Kept is where the messages lie in the app's store.
type Kept struct {
	rows      *bolttable.Table[uint64, row]
	bySubject *bolttable.Index[uint64, row]
	byDue     *bolttable.Index[uint64, row]
	looked    *bolttable.Table[string, look]
	wishes    *bolttable.Table[uint64, Wish]
	devices   *bolttable.Table[string, device]
	own       *bolttable.Table[string, string]
	out       *bolttable.Table[string, outgoing]
	outDue    *bolttable.Index[string, outgoing]
	results   *bolttable.Table[string, MessageWayResult]
	browsers  *bolttable.Namespace
}

type (
	row struct { //nolint:govet // fieldalignment: the fields stand in the order they are read in
		ID      uint64         `json:"id"`
		Kind    string         `json:"kind"`
		Subject string         `json:"subject"`
		Values  map[string]any `json:"values,omitempty"`
		To      string         `json:"to"`
		Person  int64          `json:"person,omitempty"`
		At      time.Time      `json:"at"`
		// When the browsers show it; zero once that is done.
		Due time.Time `json:"due,omitzero"`
	}
	// look says when somebody saw a message.
	look struct {
		At time.Time `json:"at"`
	}
)

// Define adds the messages to an app's store. id is a word of the app's own,
// such as "subflux.messages".
//
// The browsers and the key for them stay out of every copy, and so does what is
// on its way to a chat: a copy that is
// brought back must not bring back a phone that was signed out since, and
// whoever finds a copy must not be able to send to one.
func Define(s *bolttable.Schema, id string) (*Kept, error) {
	var k Kept
	ns, err := s.Namespace("messages", bolttable.NamespaceOptions{ID: id})
	if err != nil {
		return nil, fmt.Errorf("messages: %w", err)
	}
	if k.browsers, err = s.Namespace("messages-browsers", bolttable.NamespaceOptions{ID: id + "-browsers", NotCopied: true}); err != nil {
		return nil, fmt.Errorf("messages: %w", err)
	}
	try := func(what string, e error) {
		if err == nil && e != nil {
			err = fmt.Errorf("messages: %s: %w", what, e)
		}
	}
	var e error
	k.rows, e = bolttable.DefineTable(ns, "messages", bolttable.Uint64Key{}, bolttable.JSON[row](), bolttable.TableOptions{ID: id + "-rows"})
	try("the messages", e)
	k.looked, e = bolttable.DefineTable(ns, "messages-seen", bolttable.StringKey{}, bolttable.JSON[look](), bolttable.TableOptions{ID: id + "-seen"})
	try("what was seen", e)
	k.wishes, e = bolttable.DefineTable(ns, "messages-wishes", bolttable.Uint64Key{}, bolttable.JSON[Wish](), bolttable.TableOptions{ID: id + "-wishes"})
	try("the wishes", e)
	k.devices, e = bolttable.DefineTable(k.browsers, "messages-devices", bolttable.StringKey{}, bolttable.JSON[device](), bolttable.TableOptions{ID: id + "-devices"})
	try("the devices", e)
	k.own, e = bolttable.DefineTable(k.browsers, "messages-own", bolttable.StringKey{}, bolttable.JSON[string](), bolttable.TableOptions{ID: id + "-own"})
	try("the key", e)
	k.out, e = bolttable.DefineTable(k.browsers, "messages-out", bolttable.StringKey{}, bolttable.JSON[outgoing](), bolttable.TableOptions{ID: id + "-out"})
	try("what goes out", e)
	k.results, e = bolttable.DefineTable(k.browsers, "messages-results", bolttable.StringKey{}, bolttable.JSON[MessageWayResult](), bolttable.TableOptions{ID: id + "-results"})
	try("the last results", e)
	if err != nil {
		return nil, err
	}
	k.bySubject, e = bolttable.DefineIndex(k.rows, "subject", bolttable.IndexOptions{}, func(_ uint64, r *row) ([]bolttable.Entry, error) {
		return []bolttable.Entry{{Key: subjectKey(r.Kind, r.Subject)}}, nil
	})
	try("the subjects", e)
	k.byDue, e = bolttable.DefineIndex(k.rows, "due", bolttable.IndexOptions{}, func(_ uint64, r *row) ([]bolttable.Entry, error) {
		if r.Due.IsZero() {
			return nil, nil
		}
		return []bolttable.Entry{{Key: dueKey(r.Due)}}, nil
	})
	try("what is due", e)
	k.outDue, e = bolttable.DefineIndex(k.out, "due", bolttable.IndexOptions{}, func(_ string, o *outgoing) ([]bolttable.Entry, error) {
		if o.Due.IsZero() {
			return nil, nil
		}
		return []bolttable.Entry{{Key: dueKey(o.Due)}}, nil
	})
	try("what goes out next", e)
	try("the end of what went out", bolttable.DefineEnd(k.out, bolttable.EndOptions[string, outgoing]{At: func(_ string, o *outgoing) time.Time { return o.At.Add(stays) }}))
	try("the end of a message", bolttable.DefineEnd(k.rows, bolttable.EndOptions[uint64, row]{At: func(_ uint64, r *row) time.Time { return r.At.Add(stays) }}))
	try("the end of a browser", bolttable.DefineEnd(k.devices, bolttable.EndOptions[string, device]{At: func(_ string, d *device) time.Time { return d.Last }}))
	try("the end of a look", bolttable.DefineEnd(k.looked, bolttable.EndOptions[string, look]{At: func(_ string, l *look) time.Time { return l.At.Add(stays) }}))
	return &k, err
}

// isFor reports whether a message is meant for a person, as far as it names one.
func (r *row) isFor(person int64) bool { return r.Person == 0 || r.Person == person }

// subjectKey keeps the two parts apart whatever they hold: the length of the
// first stands before it.
func subjectKey(kind, subject string) []byte {
	b := binary.BigEndian.AppendUint16(nil, uint16(len(kind))) //nolint:gosec // G115: a kind's name is short
	b = append(b, kind...)
	b = binary.BigEndian.AppendUint32(b, uint32(len(subject))) //nolint:gosec // G115: so is a subject
	return append(b, subject...)
}

func lookKey(person int64, message uint64) string { return fmt.Sprintf("%016x:%016x", person, message) }
