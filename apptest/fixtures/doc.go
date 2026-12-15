// Package fixtures holds recorded upstream answers for an upstream client's
// tests: one answer file format whose body is any bytes ([Decode], [Encode],
// [Load]), a replay server over net/http/httptest ([NewReplay],
// [ReplayAll]), and a check that no committed answer carries a credential
// ([Check], [Scan]), with each upstream's markers and placeholders passed
// in as a [Policy]. Recording and scrubbing stay with the client that
// records.
package fixtures
