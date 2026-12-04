package skills

import (
	"regexp"
	"strings"
	"unicode/utf8"

	"go.yaml.in/yaml/v3"
)

// skillFile is the file that makes a folder a skill.
const skillFile = "SKILL.md"

// nameForm is a skill's name: 1 to 64 of a-z, 0-9 and -, with no - first, last or doubled.
var nameForm = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)

// reserved are the names Claude Code keeps in its own skills folder.
var reserved = []string{"synced", "anthropic-skills"}

// named reports whether name has a skill's form.
func named(name string) bool { return len(name) <= 64 && nameForm.MatchString(name) }

// A front is what a SKILL.md's front matter says.
type front struct {
	name, description string
	keys              map[string]bool
	metadata          map[string]string
}

// frontMatter reads the YAML mapping between a SKILL.md's first line, ---, and the next, and
// says in a few words what is wrong with one a skill cannot have. The name is checked by its
// caller, which knows the folder.
func frontMatter(data []byte) (*front, string) {
	if !utf8.Valid(data) {
		return nil, "it is not UTF-8 text"
	}
	text := strings.ReplaceAll(string(data), "\r\n", "\n")
	rest, ok := strings.CutPrefix(text, "---\n")
	end := strings.Index("\n"+rest, "\n---\n")
	if last, closed := strings.CutSuffix(rest, "\n---"); closed && end < 0 {
		rest, end = last+"\n", len(last)
	}
	if !ok || end < 0 {
		return nil, "it does not start with front matter between two --- lines"
	}
	var keys map[string]yaml.Node
	if err := yaml.Unmarshal([]byte(rest[:end]), &keys); err != nil || keys == nil {
		return nil, "its front matter is not a YAML mapping"
	}
	f := &front{keys: map[string]bool{}, metadata: map[string]string{}}
	for key := range keys {
		f.keys[key] = true
	}
	// scalar is the string a key holds, "" for none, and whether the key is absent or holds one.
	scalar := func(key string) (string, bool) {
		node, ok := keys[key]
		if !ok || node.Kind == yaml.ScalarNode && node.Tag == "!!null" {
			return "", true
		}
		return node.Value, node.Kind == yaml.ScalarNode
	}
	var fine bool
	if f.name, fine = scalar("name"); !fine {
		f.name = ""
	}
	if f.description, fine = scalar("description"); !fine || strings.TrimSpace(f.description) == "" {
		return nil, "it has no description"
	} else if f.description = strings.TrimSpace(f.description); utf8.RuneCountInString(f.description) > 1024 {
		return nil, "its description is over 1024 characters"
	}
	if _, fine = scalar("license"); !fine {
		return nil, "its license is not a string"
	}
	if value, fine := scalar("compatibility"); !fine {
		return nil, "its compatibility is not a string"
	} else if utf8.RuneCountInString(value) > 500 {
		return nil, "its compatibility is over 500 characters"
	}
	if _, fine = scalar("allowed-tools"); !fine {
		return nil, "its allowed-tools is not a string"
	}
	if node, ok := keys["metadata"]; ok && !(node.Kind == yaml.ScalarNode && node.Tag == "!!null") {
		var pairs map[string]yaml.Node
		if node.Kind != yaml.MappingNode || node.Decode(&pairs) != nil {
			return nil, "its metadata is not a map of strings"
		}
		for key, value := range pairs {
			if value.Kind != yaml.ScalarNode {
				return nil, "its metadata is not a map of strings"
			}
			f.metadata[key] = value.Value
		}
	}
	return f, ""
}
