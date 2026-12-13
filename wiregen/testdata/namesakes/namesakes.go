// Package namesakes holds app types named as httpwire's envelope types are.
package namesakes

// Envelope is an app's own error body.
type Envelope struct {
	Code string `json:"code"`
}

// EnvelopeField is an app's own field refusal.
type EnvelopeField struct {
	Field string `json:"field"`
}

// Upstream is an app's own upstream service.
type Upstream struct {
	Service string `json:"service"`
}
