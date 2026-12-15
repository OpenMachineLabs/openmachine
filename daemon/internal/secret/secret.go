// Package secret detects credentials and redacts them in logs.
package secret

import (
	"regexp"
	"strings"
	"unicode"
)

// tokenPrefixes begin the access tokens of the services Token knows.
const tokenPrefixes = `omkey_|ominv_|ommove_|gh[pousr]_|github_pat_|xox[abpr]-|AKIA|ASIA|sk-ant-|sk-|sk_live_|rk_live_|AIza|npm_|pypi-`

// The four shapes. The log's redaction hides what each matches outside its groups.
var (
	PrivateKey  = regexp.MustCompile(`-----BEGIN [A-Z ]*PRIVATE KEY-----(?s:.*?)(?:-----END [A-Z ]*PRIVATE KEY-----|$)`)
	URLPassword = regexp.MustCompile(`(://[^/\s:@'"]*:)()()[^/\s@'"]*(@)`)
	Token       = regexp.MustCompile(`(^|[^A-Za-z0-9_-])(?:` + tokenPrefixes + `)[A-Za-z0-9_-]{16,}`)
	JWT         = regexp.MustCompile(`eyJ[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+`)

	tokenPrefix = regexp.MustCompile(`^(?:` + tokenPrefixes + `)`)
)

// Found names the first secret s holds, in words for a person, or "" when it holds none. It
// is stricter than the shapes, which the log hides when in doubt, since om memory refuses
// what it finds: a password in a URL is not empty, and a token's characters after its
// prefix hold a digit or both cases, as random ones do, and an ordinary name such as
// npm_install_duration_seconds does not.
func Found(s string) string {
	for _, shape := range []struct {
		name string
		form *regexp.Regexp
		is   func(match []int) bool
	}{
		{"a private key", PrivateKey, nil},
		{"a password in a URL", URLPassword, func(m []int) bool { return m[8] > m[7] }},
		{"an access token", Token, func(m []int) bool { return random(tokenPrefix.ReplaceAllString(s[m[3]:m[1]], "")) }},
		{"a JSON Web Token", JWT, nil},
	} {
		for _, m := range shape.form.FindAllStringSubmatchIndex(s, -1) {
			if shape.is == nil || shape.is(m) {
				return shape.name
			}
		}
	}
	return ""
}

// random reports whether s looks generated: it holds a digit, or both an upper and a lower case letter.
func random(s string) bool {
	return strings.ContainsFunc(s, unicode.IsDigit) || strings.ContainsFunc(s, unicode.IsUpper) && strings.ContainsFunc(s, unicode.IsLower)
}

var (
	secretName = `[\w-]*(?i:PASS|PWD|SECRET|TOKEN|KEY|CREDENTIAL|AUTH|COOKIE|SESSION|PRIVATE|SIGNATURE)[\w-]*`
	// shellWord is the rest of a shell word: quoted strings, escapes and plain characters.
	shellWord = `(?:'[^']*'|"(?:[^"\\]|\\.)*"|\\.|[^\s;|&<>'"\\])*`
	// Redact hides a value by its shape or the name before it, preserving the matched groups.
	redactions = []*regexp.Regexp{
		PrivateKey,
		// A header, as far as its quote or, unquoted, its command.
		regexp.MustCompile(`('` + secretName + `:[ \t]*)[^'\n]*|("` + secretName + `:[ \t]*)[^"\n]*|((?:^|[\s=])` + secretName + `:[ \t]*)[^'"\n;|&]*`),
		// NAME=value: an assignment, an option or a URL's query parameter.
		regexp.MustCompile(`(\b` + secretName + `=)` + shellWord),
		regexp.MustCompile(`(--` + secretName + `[ \t]+)(?:'[^']*'|"(?:[^"\\]|\\.)*"|\\.|[^\s;|&<>'"\\-])` + shellWord),
		URLPassword,
		Token,
		JWT,
	}
)

// Redact hides the passwords and tokens of a command or script.
func Redact(s string) string {
	for _, r := range redactions {
		s = r.ReplaceAllString(s, "${1}${2}${3}[hidden]${4}")
	}
	return s
}
