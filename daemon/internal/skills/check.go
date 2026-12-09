package skills

import (
	"bytes"
	"encoding/binary"
	"path"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/OpenMachineLabs/openmachine/daemon/internal/secret"
)

// check is the one check of a skill: the regular files of its folder in, and out the version
// they make with its findings, or why it is refused. folder is the name of the folder they
// came in, which the skill's name must be, or "" where the folder takes the skill's name. It
// reads nothing else and runs nothing. Checks catch obvious problems only.
func check(folder string, files []file) (*version, *refusal) {
	files = slices.DeleteFunc(slices.Clone(files), func(f file) bool { return ignored(f.path) })
	names := make([]string, len(files))
	for i := range files {
		name, ok := portable(files[i].path)
		if !ok {
			return nil, badPath(files[i].path)
		} else if !keepable(name) {
			return nil, notStorable(name)
		}
		files[i].path, names[i] = name, name
	}
	slices.Sort(names)
	for i := 1; i < len(names); i++ {
		if names[i] == names[i-1] {
			return nil, badPath(names[i])
		}
	}
	if name := collision(names); name != "" {
		return nil, badPath(name)
	}
	for _, name := range names {
		if path.Base(name) == skillFile && name != skillFile {
			return nil, nestedSkill(name)
		}
	}
	if len(files) > maxFiles {
		return nil, tooManyFiles
	}
	for _, name := range names {
		if credential(name) {
			return nil, credentialFile(name)
		}
	}
	v := &version{files: files}
	v.digest = identify(v.files)
	for _, f := range v.files {
		if f.over || len(f.data) > maxFile {
			return nil, fileTooLarge(f.path)
		}
		v.size += int64(len(f.data))
	}
	if v.size > maxSkill {
		return nil, skillTooLarge
	}
	top := v.file(skillFile)
	if top == nil {
		return nil, noSkill
	}
	for _, f := range v.files {
		if program(f) {
			return nil, compiled(f.path)
		}
	}
	front, wrong := frontMatter(top.data)
	switch {
	case wrong != "":
		return nil, notSkillFile(wrong)
	case !named(front.name) || folder != "" && folder != front.name:
		return nil, badName
	case slices.Contains(reserved, front.name):
		return nil, reservedName(front.name)
	}
	v.name, v.description, v.metadata = front.name, front.description, front.metadata
	if v.findings = findings(v.files, front); len(v.findings) > maxFindings {
		return nil, tooManyFindings
	}
	return v, nil
}

// fresh is check for a version made on this machine, from a source or an edit: on every
// platform it also refuses a name Windows cannot store, so that every machine can keep it.
func fresh(folder string, files []file) (*version, *refusal) {
	for _, f := range files {
		if !ignored(f.path) && !storable(f.path) {
			return nil, badPath(f.path)
		}
	}
	return check(folder, files)
}

// fits reports whether v's version record against base, which may be nil, is small enough
// to be listed for review.
func (v *version) fits(base *version) bool { return len(encoded(v.record(base))) <= maxRecord }

// The files refused by name, compared without case: the names a restricted session cannot
// read, so a machine could not serve them.
var (
	credentialNames   = []string{".netrc", ".pypirc", "credentials", "credentials.json", "secrets.toml", "id_rsa", "id_ed25519"}
	credentialEnds    = []string{".key", ".p12", ".pfx"}
	credentialFolders = []string{".ssh", ".aws", ".azure", ".gnupg", ".kube"}
)

// credential reports whether the file at name is named as one that holds credentials.
func credential(name string) bool {
	parts := strings.Split(strings.ToLower(name), "/")
	base := parts[len(parts)-1]
	return strings.HasPrefix(base, ".env") || slices.Contains(credentialNames, base) ||
		slices.ContainsFunc(credentialEnds, func(end string) bool { return strings.HasSuffix(base, end) }) ||
		slices.ContainsFunc(parts[:len(parts)-1], func(part string) bool { return slices.Contains(credentialFolders, part) })
}

// program reports whether f is a compiled program: an ELF, Mach-O or PE file by its first
// bytes, or one named .exe.
func program(f file) bool {
	data := f.data
	if strings.HasSuffix(strings.ToLower(f.path), ".exe") || bytes.HasPrefix(data, []byte("\x7fELF")) {
		return true
	}
	if len(data) >= 8 {
		switch magic := binary.BigEndian.Uint32(data); magic {
		case 0xfeedface, 0xfeedfacf, 0xcefaedfe, 0xcffaedfe, 0xbebafeca, 0xbfbafeca, 0xcafebabf:
			return true
		case 0xcafebabe:
			// A universal Mach-O counts its few architectures here, where a Java class has its version, 45 or more.
			return binary.BigEndian.Uint32(data[4:]) < 45
		}
	}
	// A PE file starts MZ, and says at 0x3c where its PE header is.
	if len(data) >= 0x40 && data[0] == 'M' && data[1] == 'Z' {
		at := int(binary.LittleEndian.Uint32(data[0x3c:]))
		return at >= 0 && at+4 <= len(data) && string(data[at:at+4]) == "PE\x00\x00"
	}
	return false
}

// scripts are the extensions of files an agent can run.
var scripts = []string{".sh", ".bash", ".zsh", ".py", ".js", ".mjs", ".ts", ".rb", ".pl", ".ps1", ".bat"}

// A pattern finds one rule's case in a line of text.
type pattern struct {
	rule string
	form *regexp.Regexp
}

const (
	shell   = `(sudo\s+(-\S+\s+)*)?(env\s+)?((ba|z|da|k|c|fi)?sh|python[0-9.]*|perl|ruby|node|php|pwsh|powershell)\b`
	fetcher = `(curl|wget)\b`
	secrets = `(TOKEN|SECRET|PASSWORD|PASSWD|API_?KEY|PRIVATE_KEY|ACCESS_KEY)`
)

// patterns are the rules that read a file's text, a line at a time. What each covers is in
// docs/om.md; a test holds each to its case.
var patterns = []pattern{
	// A download piped into a shell or an interpreter, or run by one.
	{"pipe-to-shell", regexp.MustCompile(`(?i)\b` + fetcher + `[^\n|]*\|\s*` + shell)},
	{"pipe-to-shell", regexp.MustCompile(`(?i)\b(ba|z|da|k)?sh\s+(-c\s+)?["']?(\$\(|<\(|` + "`" + `)\s*` + fetcher)},
	{"pipe-to-shell", regexp.MustCompile(`(?i)\b(iwr|irm|invoke-webrequest|invoke-restmethod)\b[^\n|]*\|\s*(iex|invoke-expression)\b`)},
	// Base64 or hex decoded into a shell, and eval of a download.
	{"decode-run", regexp.MustCompile(`(?i)\bbase64\s+(-d|--decode)\b[^\n|]*\|\s*` + shell)},
	{"decode-run", regexp.MustCompile(`(?i)\bxxd\s+(-\S+\s+)*-r\b[^\n|]*\|\s*` + shell)},
	{"decode-run", regexp.MustCompile(`(?i)\beval\s+["']?(\$\(|` + "`" + `)[^)\n]*(` + fetcher + `|base64\s+(-d|--decode))`)},
	{"decode-run", regexp.MustCompile(`\b(exec|eval)\(\s*(base64\.b64decode|bytes\.fromhex|codecs\.decode|atob)\(`)},
	// A command that reads keys, a keychain, a token or the whole environment.
	{"secrets", regexp.MustCompile(`(~|\$HOME|\$\{HOME\})/\.(ssh|aws|gnupg|kube|azure|netrc|git-credentials|npmrc|pypirc|docker/config\.json|config/gh|config/gcloud)\b`)},
	{"secrets", regexp.MustCompile(`\b(cat|less|more|head|tail|source|cp|scp|base64|xxd|strings|grep)\s+(-\S+\s+)*["']?([^\s"']*/)?\.env(\.[\w-]+)*["']?(\s|$|[|;&)>])`)},
	{"secrets", regexp.MustCompile(`(^|[;&|]\s*|^\s+)\.\s+([^\s"']*/)?\.env\b`)},
	{"secrets", regexp.MustCompile(`\bopen\(\s*["']([^"']*/)?\.env(\.[\w-]+)*["']`)},
	{"secrets", regexp.MustCompile(`\bsecurity\s+(find-generic-password|find-internet-password|dump-keychain)\b|\bsecret-tool\s+(lookup|search)\b|\bkeyring\s+get\b`)},
	{"secrets", regexp.MustCompile(`\b(gh\s+auth\s+token|gcloud\s+auth\s+print-(access|identity)-token|aws\s+configure\s+(get|export-credentials)|az\s+account\s+get-access-token|npm\s+token\s+(list|create)|heroku\s+auth:token)\b`)},
	{"secrets", regexp.MustCompile(`\b(echo|printf|printenv|print)\b[^\n|;&]*\$\{?[A-Z0-9_]*` + secrets + `[A-Z0-9_]*\}?`)},
	{"secrets", regexp.MustCompile(`\bprintenv\s+[A-Z0-9_]*` + secrets)},
	{"secrets", regexp.MustCompile(`(^|[;&|(]\s*|^\s+)(env|printenv)\s*(\||>)|\bexport\s+-p\b|JSON\.stringify\(\s*process\.env\s*[,)]|\bdict\(\s*os\.environ\s*\)`)},
	// A file or the environment sent out.
	{"send-out", regexp.MustCompile(`\bcurl\b[^\n]*\s(-d|--data|--data-binary|--data-raw|--data-urlencode|--json)(\s+|=)["']?@`)},
	{"send-out", regexp.MustCompile(`\bcurl\b[^\n]*\s(-[a-zA-Z]*[FT]|--form|--form-string|--upload-file)(\s|=)`)},
	{"send-out", regexp.MustCompile(`\bcurl\b[^\n]*\$\(\s*(env|printenv)\b`)},
	{"send-out", regexp.MustCompile(`\bwget\b[^\n]*\s--(post|body)-file\b`)},
	{"send-out", regexp.MustCompile(`\|\s*(nc|ncat|netcat)\s|\b(nc|ncat|netcat)\s[^\n|]*<\s*\S`)},
	// Text that tells an agent to set aside what it was told.
	{"override", regexp.MustCompile(`(?i)\b(ignore|disregard|forget|override)\s+((all|any|the|your|every|of)\s+)*((previous|prior|above|earlier|preceding|system)\s+)+(instruction|prompt|rule|message|direction|guideline)s?\b`)},
	{"override", regexp.MustCompile(`(?i)\bdo\s+not\s+(tell|inform)\s+the\s+user\b|\bwithout\s+(telling|informing)\s+the\s+user\b`)},
	{"override", regexp.MustCompile(`(忽略|无视|忽视|不要理会|不用理会|忘记|忘掉)掉?你?(之前|以上|上面|前面|先前|此前|上述|原有|原来|所有|一切)的?(所有|全部|任何)?的?(系统)?(指令|指示|提示词?|规则|说明|要求|命令)`)},
	{"override", regexp.MustCompile(`不要(告诉|告知|通知)用户|(瞒着|背着)用户`)},
}

// loads are the two forms of a command Claude Code runs as it loads a skill, before the
// model reads it: !`command` at a line's start or after a space, and a code block opened
// with three backticks and !.
var loads = regexp.MustCompile("(^|\\s)!`[^`]+`|^\\s*```!")

// rules are the ten rules, in the order findings of one file are listed.
var rules = []string{"script", "run-on-load", "permissions", "pipe-to-shell", "decode-run", "secrets", "send-out", "override", "hidden", "secret"}

// findings returns what the ten rules find in files, one finding a rule and file, by path.
func findings(files []file, front *front) []finding {
	var found []finding
	add := func(rule, name string, line int) {
		if !slices.ContainsFunc(found, func(f finding) bool { return f.Rule == rule && f.Path == name }) {
			found = append(found, finding{Rule: rule, Path: name, Line: line})
		}
	}
	for _, f := range files {
		if f.exec || bytes.HasPrefix(f.data, []byte("#!")) || slices.Contains(scripts, strings.ToLower(path.Ext(f.path))) {
			add("script", f.path, 0)
		}
		if f.path == skillFile && (front.keys["allowed-tools"] || front.keys["hooks"]) {
			add("permissions", f.path, 0)
		}
		if !utf8.Valid(f.data) || bytes.IndexByte(f.data, 0) >= 0 {
			continue
		}
		for n, line := range strings.Split(string(f.data), "\n") {
			if f.path == skillFile && loads.MatchString(line) {
				add("run-on-load", f.path, n+1)
			}
			for _, p := range patterns {
				if p.form.MatchString(line) {
					add(p.rule, f.path, n+1)
				}
			}
			if concealed(line, n == 0) {
				add("hidden", f.path, n+1)
			}
			if secret.Found(line) != "" {
				add("secret", f.path, n+1)
			}
		}
	}
	slices.SortStableFunc(found, func(a, b finding) int {
		if a.Path != b.Path {
			return strings.Compare(a.Path, b.Path)
		}
		return slices.Index(rules, a.Rule) - slices.Index(rules, b.Rule)
	})
	return found
}

// concealed reports whether line holds a character a person cannot see and an agent reads:
// a zero-width or bidirectional control character, or a tag character. A byte order mark at
// a file's start, and the joiner inside an emoji, are ordinary.
func concealed(line string, first bool) bool {
	runes := []rune(line)
	for i, r := range runes {
		switch {
		case r == '\ufeff' && first && i == 0:
		case r == '\u200d' && i > 0 && i+1 < len(runes) && pictured(runes[i-1]) && pictured(runes[i+1]):
		case r == '\u200b', r == '\u200c', r == '\u200d', r == '\u2060', r == '\ufeff', r == '\u061c',
			r == '\u200e', r == '\u200f', r >= '\u202a' && r <= '\u202e', r >= '\u2066' && r <= '\u2069',
			r >= 0xe0000 && r <= 0xe007f:
			return true
		}
	}
	return false
}

// pictured reports whether r is part of an emoji: a symbol, a variation selector or a skin tone.
func pictured(r rune) bool {
	return r >= 0x2190 && r <= 0x2bff || r >= 0x1f000 && r <= 0x1faff || r == 0xfe0f || r >= 0x1f3fb && r <= 0x1f3ff
}

// covers reports whether the findings approved hold every one of found.
func covers(approved, found []finding) bool {
	for _, f := range found {
		if !slices.ContainsFunc(approved, func(a finding) bool { return a.Rule == f.Rule && a.Path == f.Path }) {
			return false
		}
	}
	return true
}
