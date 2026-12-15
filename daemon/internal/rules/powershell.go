package rules

import (
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"
)

// cmdRuns is cmd's switch that runs what follows it: /c, /k or /r, which cmd finds anywhere, also
// glued to other switches (/d/c) or to the command (/cdir).
var cmdRuns = regexp.MustCompile(`(?i)/[ckr]`)

// cmdPath is a cmdRuns word that bash's runtime makes a drive's path: /c is C:/.
var cmdPath = regexp.MustCompile(`(?i)^/[ckr](/|$)`)

// ran returns the word where what cmd or PowerShell runs begins, and the bytes of it to skip: what
// follows cmd's first cmdRuns, or a prefix of PowerShell's -CommandWithArgs, or, for powershell,
// its first word that is no parameter or a parameter's value.
func ran(own string, words []string) (at, skip int) {
	for k := 1; k < len(words); k++ {
		w := strings.Map(lower, words[k])
		name, param := psParameter(w)
		named := func(p string) bool { return strings.HasPrefix(p, name) }
		switch {
		case own == "cmd":
			if m := cmdRuns.FindStringIndex(words[k]); m != nil {
				return k, m[1]
			}
		case !param:
			if own == "powershell" {
				return k, 0
			}
			return 0, 0 // pwsh's first such word is a script
		case strings.HasPrefix("commandwithargs", name) || name == "cwa":
			return k + 1, 0
		case k+1 < len(words) && !isPSParameter(words[k+1]) && (slices.ContainsFunc(psValues, named) ||
			own == "pwsh" && slices.ContainsFunc(pwshValues, named)):
			k++
		}
	}
	return 0, 0
}

// ranLines returns the lines cmd or PowerShell may run, and the word ran found the first begins in.
// cmd ends a command at each & and |, whatever bash would make of a quote or # before it. A lone /c,
// /k or /r, or /c/x, may be a path bash's runtime made of it, which cmd passes over for the next one.
// Windows 10's powershell does not know -WorkingDirectory and starts its command there, where
// Windows 11's takes a value.
func ranLines(own string, words []string) (at int, lines []string) {
	at, skip := ran(own, words)
	from := func(k, skip int) {
		line := strings.ReplaceAll(strings.Join(words[k:], " ")[skip:], `\`, `\\`) // cmd and PowerShell keep a \
		if own == "cmd" {
			lines = append(lines, strings.FieldsFunc(line, func(r rune) bool { return r == '&' || r == '|' })...)
		} else {
			lines = append(lines, line)
		}
	}
	for k := at; k > 0; {
		from(k, skip)
		next := 0
		if own == "cmd" && cmdPath.MatchString(words[k]) {
			next, skip = ran(own, words[k:])
		}
		if next == 0 {
			break
		}
		k += next
	}
	for k := 1; own == "powershell" && k+1 < len(words) && (at == 0 || k < at); k++ {
		if name, ok := psParameter(strings.Map(lower, words[k])); ok && name != "w" && (name == "wd" || strings.HasPrefix("workingdirectory", name)) {
			from(k+1, 0)
			break
		}
	}
	return at, lines
}

// psParameter returns the name in w and whether w is a PowerShell parameter:
// one that starts with -, /, an en, em or horizontal dash, or // from bash,
// whose runtime passes it as /, with perhaps one more dash after it. A / word
// with another / or \ is a path, which bash's runtime makes C:/x.
func psParameter(w string) (string, bool) {
	if rest, ok := strings.CutPrefix(w, "//"); ok {
		w = "/" + rest
	}
	r, n := utf8.DecodeRuneInString(w)
	if r != '/' && !dash(r) || len(w) == n || r == '/' && strings.ContainsAny(w[n:], `/\`) {
		return "", false
	}
	name := w[n:]
	if r, n := utf8.DecodeRuneInString(name); dash(r) {
		name = name[n:]
	}
	return name, true
}

func isPSParameter(w string) bool { _, ok := psParameter(w); return ok }

func dash(r rune) bool { return r == '-' || r == '\u2013' || r == '\u2014' || r == '\u2015' }
