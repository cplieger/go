package webpush_test

import (
	"crypto/ecdh"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"

	"github.com/cplieger/go/outbound/webpush"
)

func ExampleNew() {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		fmt.Println(err)
		return
	}
	sender, err := webpush.New(webpush.Config{Key: key, Contact: "mailto:push@example.com"})
	if err != nil {
		fmt.Println(err)
		return
	}
	// The subscribe page passes this to pushManager.subscribe as its
	// applicationServerKey.
	fmt.Println(len(sender.PublicKey()))
	// Output: 87
}

func ExampleCheckSubscription() {
	browser, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		fmt.Println(err)
		return
	}
	sub := webpush.Subscription{
		Endpoint: "https://web.push.apple.com/QGtl2X4",
		P256dh:   base64.RawURLEncoding.EncodeToString(browser.PublicKey().Bytes()),
		Auth:     base64.RawURLEncoding.EncodeToString(make([]byte, 16)),
	}
	ep, err := webpush.CheckSubscription(sub)
	fmt.Println(ep.Host, ep.Declarative, err)

	sub.Endpoint = "https://push.example.com/QGtl2X4"
	_, err = webpush.CheckSubscription(sub)
	if werr, ok := errors.AsType[*webpush.Error](err); ok {
		fmt.Println(werr.Reason)
	}
	// Output:
	// web.push.apple.com true <nil>
	// host_not_allowed
}
