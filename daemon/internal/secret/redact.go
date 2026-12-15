package secret

import "regexp"

var (
	secretName = `[\w-]*(?i:PASS|PWD|SECRET|TOKEN|KEY|CREDENTIAL|AUTH|COOKIE|SESSION|PRIVATE|SIGNATURE)[\w-]*`
	// shellWord is the rest of a shell word: quoted strings, escapes and plain characters.
	shellWord = `(?:'[^']*'|"(?:[^"\\]|\\.)*"|\\.|[^\s;|&<>'"\\])*`
	// redactions are Redact's patterns: each hides what it matches outside its groups. Those of
	// package secret match a value by its shape; the others by the name before it.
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
