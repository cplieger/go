package callgate

// LastTry leaves b's credential one refusal short of being switched off.
func LastTry(b *Binding) {
	b.g.mu.Lock()
	defer b.g.mu.Unlock()
	b.g.credential(b.key).failures = maxAuthFailures - 1
}
