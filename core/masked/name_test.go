package masked_test

import (
	"strings"
	"testing"

	"github.com/cplieger/go/core/masked"
)

func TestIsCredentialName(t *testing.T) {
	t.Parallel()
	for name, want := range map[string]bool{
		"Authorization": true, "Proxy-Authorization": true, "Set-Cookie": true, "Cookie": true,
		"x-api-key": true, "X-Gitlab-Token": true, "X-Functions-Key": true, "X-Plex-Token": true,
		"KIRO_API_KEY": true, "STRIPE_KEY": true, "OPENAI_KEY": true, "DB_PASSWORD": true,
		"apiKey": true, "APIKey": true, "accessToken": true, "clientSecret": true, "smtpPass": true,
		"client_secret": true, "secret": true, "SECRET_KEY_BASE": true, "refresh_token": true, "private_key": true,
		"aws.credentials": true, "credential": true, "passwd": true, "password": true, "passphrase": true, "token": true,

		// Query parameters of trackers and indexers.
		"apikey": true, "API_KEY": true, "apitoken": true, "api_token": true, "access_token": true, "auth_token": true,
		"passkey": true, "authkey": true, "torrent_pass": true, "pass": true, "rss_key": true, "prowlarr_apikey": true,

		// Odd capitals, and names that run together.
		"APIkey": true, "passWord": true, "PassWord": true, "Password": true, "ApiToken": true, "accesskey": true, "rsskey": true, "privatekey": true,

		// What the settings of the store refuse.
		"old_passwords": true, "privateKey": true, "credentials": true,

		// Form fields and signs.
		"user[password]": true, "api_key[]": true, "password\u00a0": true, "api\u3000key": true, "db:password": true, "x/token": true,

		"MYSQL_PWD": true, "X-Registry-Auth": true, "X-Amz-Signature": true, "sig": true, "jwt": true, "passcode": true, "WIFI_PSK": true,
		"_sid": true, "connect.sid": true, "sessionid": true, "PHPSESSID": true, "JSESSIONID": true, "OPENAI_API_KEYS": true, "routing_key": true, "public_key": true,

		// The second of its kind.
		"password2": true, "API_KEY_2": true, "token-1": true,

		// As a person reads it.
		"pass\u200bword": true, "access\u00adToken": true, "api\u034f_key": true, "api\U000E0100_key": true, "pass\u180eword": true,
		"\uff50\uff41\uff53\uff53\uff57\uff4f\uff52\uff44": true, "API\uff3fKEY": true, "to\x00ken": true,

		"sort_key": false, "primary_key": false, "idempotency-key": false,
		"\uff53\uff4f\uff52\uff54\uff3f\uff4b\uff45\uff59": false,
		"token_count": false, "max_tokens": false, "tokenizer": false, "password_changed_at": false, "api_key_id": false,
		"PWD": false, "OLDPWD": false, "auth": false, "side": false, "design": false, "sort[key]": false,
		"key": false, "monkey": false, "bypass": false, "compass": false, "mode": false, "user": false, "cookies_enabled": false,
		"": false, "\u200b": false, "_": false, "42": false,
	} {
		if got := masked.IsCredentialName(name); got != want {
			t.Errorf("IsCredentialName(%+q) = %v, want %v", name, got, want)
		}
	}
}

// FuzzIsCredentialName holds that what a reader cannot see in a name, and how wide
// it is written, changes nothing, and that a prefix takes no credential away.
func FuzzIsCredentialName(f *testing.F) {
	for _, s := range []string{"api_key", "accessToken", "sort_key", "APIKey", "password2", "bypass", "\xff"} {
		f.Add(s, uint8(3))
	}
	f.Fuzz(func(t *testing.T, name string, at uint8) {
		masked.IsCredentialName(name) // a broken text must not crash it
		name = strings.ToValidUTF8(name, "")
		want := masked.IsCredentialName(name)
		runes := []rune(name)
		i := min(int(at), len(runes))
		if hidden := string(runes[:i]) + "\u200b" + string(runes[i:]); masked.IsCredentialName(hidden) != want {
			t.Fatalf("IsCredentialName(%+q) = %v, and with a character nobody sees %+q %v", name, want, hidden, !want)
		}
		wide := strings.Map(func(r rune) rune {
			if r > ' ' && r <= '~' {
				return r - '!' + '\uff01'
			}
			return r
		}, name)
		if masked.IsCredentialName(wide) != want {
			t.Fatalf("IsCredentialName(%+q) = %v, and wide %v", name, want, !want)
		}
		if want && !masked.IsCredentialName("my_"+name) {
			t.Fatalf("IsCredentialName(%+q) is true, and with my_ in front it is not", name)
		}
	})
}
