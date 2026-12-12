// Package toasttest is toast's test kit: MemStore, an in-memory
// toast.Store with the expiry deadlines and per-receiver bound docs/store.md
// sets; Clock, the injected time a test and its store share; Harness, a
// Service run step by step on that Clock with a FakeSender; and the
// conformance suites a store passes, Store and AlwaysOn.
package toasttest
