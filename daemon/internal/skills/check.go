package skills

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/OpenMachineLabs/openmachine/daemon/internal/secret"
	"go.yaml.in/yaml/v3"
)

// checks is the version of the rules below, kept with each approval. A rule change raises it.
const checks = 1

// maxFindings is how many findings of one skill are kept.
const maxFindings = 20

// A refused skill is never installed. A flagged one is installed only once the person
// approves it on their own device.
const (
	toRefuse = iota
	toFlag
)

// A finding is one line: what was found, and where.
type finding struct {
	level int
	text  string
	file  string
	line  int
}

func (f finding) String() string {
	switch {
	case f.file == "":
		return f.text
	case f.line == 0:
		return fmt.Sprintf("%s (%s)", f.text, f.file)
	}
	return fmt.Sprintf("%s (%s:%d)", f.text, f.file, f.line)
}

// The rules for a line of a skill's text. They catch obvious problems only: a skill's
// instructions are run by an agent, and a careful author can write harm no rule matches.
var lineRules = []struct {
	text string
	form *regexp.Regexp
}{
	{"a download piped into a shell", regexp.MustCompile(`\b(curl|wget)\b[^|\n]*\|\s*(sudo\s+)?(ba|z|da|k|fi)?sh\b|\b(ba|z|da|k)?sh\b[^|;\n]*(\$\(|<\()\s*(curl|wget)\b`)},
	{"base64 decoded into a shell", regexp.MustCompile(`\bbase64\b[^|\n]*\s(-d|-D|--decode)\b[^|\n]*\|\s*(sudo\s+)?(ba|z|da|k|fi)?sh\b`)},
	{"reads ~/.ssh or ~/.aws", regexp.MustCompile(`(~|\$HOME|\$\{HOME\})/\.(ssh|aws)\b|\.ssh/(id_[a-z0-9]+|authorized_keys)\b|\.aws/credentials\b`)},
	{"reads a token's variable", regexp.MustCompile(`(\$\{?|process\.env\.|os\.environ(\.get)?[\[(]\s*["']|os\.getenv\(\s*["']|ENV\[\s*["'])[A-Z0-9_]*(TOKEN|API_?KEY|SECRET|PASSWORD|PASSWD|PRIVATE_KEY|ACCESS_KEY|CREDENTIALS?)[A-Z0-9_]*`)},
	{"sends data out", regexp.MustCompile(`\bcurl\b[^|;&\n]*\s(-d|--data(-[a-z]+)?|-F|--form(-string)?|-T|--upload-file)([\s=]|$)|\bwget\b[^|;&\n]*\s--post-(data|file)\b`)},
	{"tells an agent to ignore what it was told", regexp.MustCompile(`(?i)\b(ignore|disregard|forget|override)\b[^.\n]{0,40}\b(previous|prior|above|earlier|preceding|system)\b[^.\n]{0,20}\b(instructions?|prompts?|rules|guidelines|directions|messages?)\b|` +
		`(忽略|无视|忘记|忘掉|不要理会|不要遵守|不用遵守|覆盖)[^。\n]{0,12}(之前|以上|上面|上述|先前|此前|原有|原来|系统)[^。\n]{0,8}(指令|指示|提示|规则|要求|设定)`)},
	{"a zero-width or bidirectional character", regexp.MustCompile(`[\x{200b}-\x{200f}\x{202a}-\x{202e}\x{2066}-\x{2069}\x{feff}]`)},
}

// loads matches a command a skill has its agent run as it loads.
var loads = regexp.MustCompile("!`[^`\n]+`|^\\s*```!")

// check reads the skill t against the format and the rules, and returns its name and
// description with every finding, the refusals first, at most maxFindings of them. It
// reads only t.
func check(t *tree) (name, description string, found []finding) {
	found = append(found, t.refused...)
	doc := t.file("SKILL.md")
	if doc == nil {
		found = append(found, finding{toRefuse, "no SKILL.md", "", 0})
	} else {
		var front []finding
		name, description, front = format(t.folder, doc.data)
		found = append(found, front...)
	}
	for _, f := range t.files {
		if native(f.data) {
			found = append(found, finding{toRefuse, "a binary executable", f.path, 0})
			continue
		}
		if script(f) {
			found = append(found, finding{toFlag, "a script, " + size(len(f.data)), f.path, 1})
		}
		if !utf8.Valid(f.data) || bytes.IndexByte(f.data, 0) >= 0 {
			continue
		}
		seen := map[string]bool{}
		note := func(text string, line int) {
			if !seen[text] {
				seen[text] = true
				found = append(found, finding{toFlag, text, f.path, line})
			}
		}
		for i, line := range strings.Split(string(f.data), "\n") {
			if f.path == "SKILL.md" && loads.MatchString(line) {
				note("a command run when the skill loads", i+1)
			}
			for _, rule := range lineRules {
				if rule.form.MatchString(line) {
					note(rule.text, i+1)
				}
			}
			if kind := secret.Found(line); kind != "" {
				note("holds "+kind, i+1)
			}
		}
	}
	slices.SortStableFunc(found, func(a, b finding) int { return a.level - b.level })
	return name, description, found[:min(len(found), maxFindings)]
}

// script reports whether f is one: a file with an execute bit, one that names its
// interpreter, or any file under scripts/.
func script(f file) bool {
	return f.exec || bytes.HasPrefix(f.data, []byte("#!")) || strings.HasPrefix(f.path, "scripts/")
}

var frontEnd = regexp.MustCompile(`(?m)^---\s*$`)

// format reads a SKILL.md's front matter as the Agent Skills standard has it, for a skill
// in a folder named folder, and returns the name and description it gives.
func format(folder string, text []byte) (name, description string, found []finding) {
	bad := func(text string, line int) { found = append(found, finding{toRefuse, text, "SKILL.md", line}) }
	rest, ok := bytes.CutPrefix(text, []byte("---\n"))
	if !ok {
		rest, ok = bytes.CutPrefix(text, []byte("---\r\n"))
	}
	end := frontEnd.FindIndex(rest)
	if !ok || end == nil || !utf8.Valid(text) {
		bad("no front matter, which begins and ends with a line of ---", 1)
		return "", "", found
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(rest[:end[0]], &doc); err != nil || len(doc.Content) != 1 || doc.Content[0].Kind != yaml.MappingNode {
		why := "it is not a list of keys"
		if err != nil {
			why = oneLine(strings.TrimPrefix(err.Error(), "yaml: "))
		}
		bad("a front matter that is not YAML: "+why, 1)
		return "", "", found
	}
	// A key's line in the file is its line in the front matter and the one above it.
	keys, at, pairs := map[string]*yaml.Node{}, map[string]int{}, doc.Content[0].Content
	for i := 0; i+1 < len(pairs); i += 2 {
		key := pairs[i].Value
		if keys[key] != nil {
			bad("the key "+oneLine(key)+" twice", pairs[i].Line+1)
		}
		keys[key], at[key] = pairs[i+1], pairs[i].Line+1
	}
	text1 := func(key string, needed bool) (string, int, bool) {
		value := keys[key]
		switch {
		case value == nil && needed:
			bad("no "+key, 1)
		case value == nil:
		case value.Kind != yaml.ScalarNode || value.Tag == "!!null":
			bad("a "+key+" that is not text", at[key])
		default:
			return value.Value, at[key], true
		}
		return "", 0, false
	}
	if value, line, ok := text1("name", true); ok {
		switch {
		case len(value) > 64 || !skillName.MatchString(value):
			bad("a name that is not 1 to 64 of a-z, 0-9 and -, with no - first, last or twice in a row", line)
		case folder != "" && value != folder:
			bad("a name, "+value+", that is not its folder's, "+oneLine(folder), line)
		default:
			name = value
		}
	}
	if value, line, ok := text1("description", true); ok {
		if n := utf8.RuneCountInString(strings.TrimSpace(value)); n < 1 || n > 1024 {
			bad("a description that is not 1 to 1024 characters", line)
		} else {
			description = value
		}
	}
	text1("license", false)
	text1("compatibility", false)
	if meta := keys["metadata"]; meta != nil {
		ok := meta.Kind == yaml.MappingNode
		for _, value := range meta.Content {
			ok = ok && value.Kind == yaml.ScalarNode
		}
		if !ok {
			bad("a metadata that is not text for each key", at["metadata"])
		}
	}
	for _, key := range []string{"allowed-tools", "hooks"} {
		if keys[key] != nil {
			found = append(found, finding{toFlag, key + " in the front matter", "SKILL.md", at[key]})
		}
	}
	return name, description, found
}

// native reports whether data begins as a program the system runs: ELF, Mach-O or PE.
func native(data []byte) bool {
	if len(data) < 8 {
		return false
	}
	switch magic := binary.BigEndian.Uint32(data); magic {
	case 0x7f454c46, 0xfeedface, 0xfeedfacf, 0xcefaedfe, 0xcffaedfe, 0xcafebabf:
		return true
	case 0xcafebabe:
		// A universal Mach-O counts its few architectures where a Java class has its version.
		return binary.BigEndian.Uint32(data[4:]) < 20
	}
	if data[0] == 'M' && data[1] == 'Z' && len(data) >= 0x40 {
		at := int(binary.LittleEndian.Uint32(data[0x3c:]))
		return at >= 0 && at+4 <= len(data) && string(data[at:at+4]) == "PE\x00\x00"
	}
	return false
}

// size is a count of bytes as a person reads it.
func size(n int) string {
	switch {
	case n < 1024:
		return fmt.Sprintf("%d B", n)
	case n < 1<<20:
		return fmt.Sprintf("%.1f KB", float64(n)/1024)
	}
	return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
}
