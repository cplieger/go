package toasttest

import "slices"

// fail scripts the next unanswered push to answer err, as webpush answers
// a refusal or a failure with no answer.
func (f *FakeSender) fail(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.answers = append(f.answers, fakeAnswer{err: err})
}

// built answers the public keys of the senders built, oldest first.
func (f *FakeSender) built() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.keys)
}
