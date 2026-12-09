package skills

import (
	"strconv"
	"strings"
)

// A refusal is why a source, or one skill in it, is not taken. code is what a machine
// reports in place of the sentence, "" for a case only the command line meets; path and name
// are what the sentence names, the path from the source's top.
type refusal struct {
	code, path, name string
	text             string
}

func (r *refusal) Error() string { return r.text }

// under returns r for a skill whose folder in its source is dir.
func (r *refusal) under(dir string) *refusal {
	if r.path == "" || dir == "" {
		return r
	}
	moved := *r
	moved.path = dir + "/" + r.path
	moved.text = strings.Replace(r.text, shown(r.at()), shown(moved.at()), 1)
	return &moved
}

// at is what r's sentence calls its path: for a nested SKILL.md, the folder that holds it.
func (r *refusal) at() string {
	if r.code == "nested_skill" {
		return strings.TrimSuffix(r.path, "/"+skillFile)
	}
	return r.path
}

// The refusals a source or a skill can meet, each with its one sentence.
var (
	installCommand  = &refusal{code: "install_command", text: "Paste the repository's link instead."}
	clawHub         = &refusal{code: "clawhub", text: "ClawHub skills are not supported; if the page links a source repository, paste that."}
	skillsPage      = &refusal{code: "skills_page", text: "Paste the GitHub link of the skill."}
	noSkill         = &refusal{code: "no_skill", text: "No SKILL.md here; this may not be a skill."}
	badName         = &refusal{code: "bad_name", text: "The name in SKILL.md must be 1-64 of a-z, 0-9 and -, and its folder's name."}
	skillTooLarge   = &refusal{code: "skill_too_large", text: "This skill is over 16 MB."}
	tooManyFiles    = &refusal{code: "too_many_files", text: "This skill has more than 512 files."}
	recordTooLarge  = &refusal{code: "record_too_large", text: "This skill's file names are too long to list."}
	tooManyFindings = &refusal{code: "too_many_findings", text: "Too many findings to review."}
	noGit           = &refusal{text: "Git is not installed on this Mac: run xcode-select --install."}
	shortVersion    = &refusal{text: "Give the version as printed: 16 characters or more."}
	lockLater       = &refusal{text: "skills.lock was written by a newer Open Machine. Update it, then run this again."}
)

func notSkillFile(why string) *refusal {
	return &refusal{code: "no_skill", text: "SKILL.md is not a skill's: " + why + "."}
}

func reservedName(name string) *refusal {
	return &refusal{code: "reserved_name", name: name, text: "The name " + name + " is reserved by Claude Code; rename the skill."}
}

func nestedSkill(path string) *refusal {
	r := &refusal{code: "nested_skill", path: path}
	r.text = shown(r.at()) + " holds another SKILL.md; a skill cannot hold a skill."
	return r
}

func badPath(path string) *refusal {
	return &refusal{code: "bad_path", path: path, text: shown(path) + " cannot be a file name on every machine; rename it."}
}

func notStorable(path string) *refusal {
	return &refusal{code: "name_not_storable", path: path, text: shown(path) + " cannot be a file name on Windows."}
}

func archiveEntry(path string) *refusal {
	return &refusal{code: "archive_entry", path: path, text: "This archive holds a link, a device or a path outside it: " + shown(path) + "."}
}

func treeLink(path string) *refusal {
	return &refusal{code: "tree_link", path: path, text: shown(path) + " is a link; a skill cannot hold links."}
}

func credentialFile(path string) *refusal {
	return &refusal{code: "credential_file", path: path, text: shown(path) + " looks like a credentials file; take it out of the skill."}
}

func compiled(path string) *refusal {
	return &refusal{code: "compiled", path: path, text: shown(path) + " is a compiled program; a skill cannot hold one."}
}

func fileTooLarge(path string) *refusal {
	return &refusal{code: "file_too_large", path: path, text: shown(path) + " is over 1 MB."}
}

func nameTaken(name, from string) *refusal {
	return &refusal{name: name, text: "a skill named " + name + " from " + from + " is already here; remove it first"}
}

func linkUnreadable(link, why string) *refusal {
	return &refusal{code: "link_unreadable", text: "Could not fetch " + shown(link) + ": " + shown(strings.TrimSuffix(why, ".")) + "."}
}

func noRef(ref, repository string) *refusal {
	return &refusal{code: "no_ref", text: "No branch, tag or commit named " + shown(ref) + " in " + shown(repository) + "."}
}

func notArchive(link string) *refusal {
	return &refusal{code: "no_skill", text: shown(link) + " is not a skill archive or a SKILL.md."}
}

func tooManyRedirects(link string) *refusal {
	return &refusal{code: "redirect", text: shown(link) + " redirects too many times."}
}

func noUpdate(name string) *refusal {
	return &refusal{name: name, text: name + " has no source to update from here. Remove it, then add it from its new source."}
}

func noSource(given string) *refusal {
	return &refusal{text: shown(given) + " is not a file or a folder here, nor a link."}
}

func notRegular(path string) *refusal {
	return &refusal{path: path, text: shown(path) + " is not a regular file; a skill holds only files."}
}

func sourceChanged(version string) *refusal {
	return &refusal{text: "The source changed since version " + version + " was shown. Run it again without --yes."}
}

func lockUnreadable(self string) *refusal {
	return &refusal{text: "skills.lock cannot be read. Nothing was changed. Run " + self + " skills recover."}
}

func notHereYet(name string) *refusal {
	return &refusal{name: name, text: name + " is in your account and not on this machine yet; it is fetched from a machine that has it."}
}

func notEntered(name, self string) *refusal {
	return &refusal{name: name, text: "A skill named " + name + " is here but not in skills.lock. Run " + self + " skills recover, or " + self + " skills remove " + name + "."}
}

func editedHere(name, self, version string) *refusal {
	return &refusal{name: name, text: name + " was edited here. Keep the edit with " + self + " skills update " + name + ", or drop it with " + self + " skills rollback " + name + " --to " + version + "."}
}

// errUnwritable is a store this command cannot write, as in an agent's sandbox or a Read
// only session.
var errUnwritable = &refusal{text: "cannot write ~/.openmachine/skills here: run this command outside the sandbox"}

// shown is s as om prints it on one line: its control characters escaped.
func shown(s string) string {
	var b strings.Builder
	for _, r := range strings.ToValidUTF8(s, "�") {
		if r < 0x20 || r >= 0x7f && r < 0xa0 || r == '\u2028' || r == '\u2029' {
			b.WriteString(strings.Trim(strconv.QuoteRune(r), "'"))
		} else {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// text is a file's text as om prints it: as shown, but for its line ends and tabs.
func text(data []byte) string {
	lines := strings.Split(string(data), "\n")
	for i, line := range lines {
		cells := strings.Split(line, "\t")
		for j, cell := range cells {
			cells[j] = shown(cell)
		}
		lines[i] = strings.Join(cells, "\t")
	}
	return strings.Join(lines, "\n")
}
