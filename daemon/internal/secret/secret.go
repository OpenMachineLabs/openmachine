// Package secret holds the shapes that make a value a secret whatever names it.
package secret

import "regexp"

// The four shapes. The log's redaction hides what each matches outside its groups, and
// om memory refuses a text that holds one.
var (
	PrivateKey  = regexp.MustCompile(`-----BEGIN [A-Z ]*PRIVATE KEY-----(?s:.*?)(?:-----END [A-Z ]*PRIVATE KEY-----|$)`)
	URLPassword = regexp.MustCompile(`(://[^/\s:@'"]*:)()()[^/\s@'"]*(@)`)
	Token       = regexp.MustCompile(`(^|[^A-Za-z0-9_-])(?:omkey_|ominv_|ommove_|gh[pousr]_|github_pat_|xox[abpr]-|AKIA|ASIA|sk-ant-|sk-|sk_live_|rk_live_|AIza|npm_|pypi-)[A-Za-z0-9_-]{16,}`)
	JWT         = regexp.MustCompile(`eyJ[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+`)
)

// Found names the first shape s holds, in words for a person, or "" when it holds none.
func Found(s string) string {
	for _, shape := range []struct {
		name string
		form *regexp.Regexp
	}{
		{"a private key", PrivateKey},
		{"a password in a URL", URLPassword},
		{"an access token", Token},
		{"a JSON Web Token", JWT},
	} {
		if shape.form.MatchString(s) {
			return shape.name
		}
	}
	return ""
}
