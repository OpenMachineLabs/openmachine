package daemon

import (
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Card is what a person who opens a terminal on this machine reads first: the
// machine m names, the session's permission, whether its commands are
// recorded, m's Console links and, on Windows, the Shell, Tips and Screen lines.
// Unless term is dumb it is coloured, and also boxed when every name it prints
// is printable ASCII and the box fits in cols columns, 0 counting as 80. Its
// lines end "\r\n". Every string it prints is cleaned first, a link that is
// not a plain https address is left out, and a name that cleaning leaves empty
// gives "".
func Card(m *Machine, mode string, folders []string, recorded bool, system, term string, cols int) string {
	name := clean(m.Name)
	if name == "" {
		return ""
	}
	owner, readers := "Personal", "the owner"
	if m.Team != nil {
		owner, readers = clean(*m.Team), "team admins"
	}
	permission := map[string]string{"read_only": "Read only", "full_access": "Full access"}[mode]
	folder := ""
	if mode == "workspace" {
		folder = clean(folders[0])
		permission = "Workspace · " + folder
		if n := len(folders) - 1; n > 0 {
			permission += fmt.Sprintf(" and %d more", n)
		}
	}
	recording := []string{"90", "Not recorded"}
	if recorded {
		recording = []string{"33", "Recorded", "", " · " + readers + " can read them"}
	}
	// A row is pairs of a colour code, "" for none, and its text.
	label := func(text string, width int) []string {
		return []string{"90", text, "", strings.Repeat(" ", width-len(text))}
	}
	rows := [][]string{nil, {"1;32", name}, {"90", owner + " · " + system}, nil,
		append(label("Permission", 12), "", permission), append(label("Commands", 12), recording...), nil}
	width := func(row []string) (n int) {
		for i := 1; i < len(row); i += 2 {
			n += utf8.RuneCountInString(row[i])
		}
		return n
	}
	w := 54
	for _, row := range rows {
		w = max(w, width(row)+4)
	}
	if cols == 0 {
		cols = 80
	}
	// The names are cleaned, so any rune of theirs that is not printable ASCII is above '~'.
	boxed := term != "dumb" && w+2 <= cols && strings.IndexFunc(name+owner+folder, func(r rune) bool { return r > '~' }) < 0

	var b strings.Builder
	line := func(row ...string) {
		for i := 0; i < len(row); i += 2 {
			if row[i] == "" || term == "dumb" {
				b.WriteString(row[i+1])
			} else {
				b.WriteString("\x1b[" + row[i] + "m" + row[i+1] + "\x1b[0m")
			}
		}
		b.WriteString("\r\n")
	}
	indent, pad := "", 12
	if boxed {
		indent, pad = "  ", 9
		line("90", "╭─", "", " ", "1", "Open Machine", "", " ", "90", strings.Repeat("─", w-15)+"╮")
		for _, row := range rows {
			line(append(append([]string{"90", "│", "", "  "}, row...), "", strings.Repeat(" ", w-4-width(row))+"  ", "90", "│")...)
		}
		line("90", "╰"+strings.Repeat("─", w)+"╯")
	} else {
		line("1", "Open Machine")
		for _, row := range [][]string{rows[1], rows[2], rows[4], rows[5]} {
			line(row...)
		}
	}
	for _, link := range [][2]string{{"Machine", m.Links.Machine}, {"Logs", m.Links.Logs}} {
		if strings.HasPrefix(link[1], "https://") && len(link[1]) <= 2048 && strings.IndexFunc(link[1], func(r rune) bool { return r <= ' ' || r > '~' }) < 0 {
			line(append([]string{"", indent}, append(label(link[0], pad), "", link[1])...)...)
		}
	}
	if system == "Windows" {
		line(append([]string{"", indent}, append(label("Shell", pad), "", "bash; PowerShell: powershell -NoProfile -Command '…'; cmd: cmd //c …")...)...)
		line(append([]string{"", indent}, append(label("Tips", pad), "", "MSYS_NO_PATHCONV=1 keeps /x arguments; run a .bat with cmd //c x.bat; "+
			"python may be the Microsoft Store stub; servers on 127.0.0.1 avoid the firewall prompt")...)...)
		line(append([]string{"", indent}, append(label("Screen", pad), "", "om screen")...)...)
	}
	line()
	return b.String()
}

// clean drops s's control and format characters, which include the
// bidirectional overrides, and changes nothing else.
func clean(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return -1
		}
		return r
	}, s)
}
