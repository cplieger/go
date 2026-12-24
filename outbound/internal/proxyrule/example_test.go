package proxyrule_test

import (
	"errors"
	"fmt"
	"net/url"

	"github.com/cplieger/go/outbound/internal/proxyrule"
)

func ExampleParseURL() {
	_, err := proxyrule.ParseURL("proxy.internal:3128")
	fmt.Println(err)
	if pe, ok := errors.AsType[*proxyrule.Error](err); ok && pe.Reason == proxyrule.NoScheme {
		fmt.Println("add the proxy's scheme, such as http://, to the setting")
	}
	u, err := proxyrule.ParseURL("http://user:secret@proxy.internal:3128")
	fmt.Println(u.Redacted(), err)
	// Output:
	// invalid proxy URL: no_scheme
	// add the proxy's scheme, such as http://, to the setting
	// http://user:xxxxx@proxy.internal:3128 <nil>
}

func ExampleCheckURL() {
	u := &url.URL{Scheme: "socks5", Host: "proxy.internal:1080", User: url.UserPassword("", "secret")}
	fmt.Println(proxyrule.CheckURL(u))
	// Output: invalid proxy URL: bad_userinfo
}

func ExampleRetryableConnectStatus() {
	for _, code := range []int{503, 501, 600} {
		fmt.Println(code, proxyrule.RetryableConnectStatus(code))
	}
	// Output:
	// 503 true
	// 501 false
	// 600 false
}
