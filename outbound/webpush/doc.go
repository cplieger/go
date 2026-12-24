// Package webpush encrypts, signs and posts one Web Push message to one
// browser subscription and classifies the push service's answer.
//
// It follows RFC 8030 (TTL, Urgency, Topic), RFC 8291 and RFC 8188 (the
// aes128gcm message encryption) and RFC 8292 (VAPID). It posts only to the
// browser vendors' push hosts, through package ssrf's transport. It holds no
// storage, no retry policy and no logger: whether, when and how often to send
// is the caller's decision, read from Result and Error.
package webpush
