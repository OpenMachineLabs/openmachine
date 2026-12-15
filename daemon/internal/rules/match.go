package rules

import (
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	star  rune = -1 // *: one or more letters or digits of any script, or . _ + @ -
	stars rune = -2 // **: anything, nothing included
)

// glob reports whether pattern matches the whole of text, in one pass over
// text with no backtracking; \* is a star.
func glob(pattern, text string) bool {
	var space [64]rune
	tokens, plain := space[:0], true
	for k := 0; k < len(pattern); {
		r, size := utf8.DecodeRuneInString(pattern[k:])
		double := strings.HasPrefix(pattern[k+size:], "*")
		switch {
		case r == '\\' && double:
			tokens, k = append(tokens, '*'), k+2
		case r == '*' && double:
			tokens, k, plain = append(tokens, stars), k+2, false
		case r == '*':
			tokens, k, plain = append(tokens, star), k+1, false
		default:
			tokens, k = append(tokens, lower(r)), k+size
		}
	}
	if plain {
		k := 0
		for _, r := range text {
			if k == len(tokens) || lower(r) != tokens[k] {
				return false
			}
			k++
		}
		return k == len(tokens)
	}
	// A state is 2p, before token p, or 2p+1, inside the * that is token p.
	m := len(tokens)
	settle := func(set []bool) {
		for s := 0; s < 2*m; s++ {
			if set[s] && (s%2 == 1 || tokens[s/2] == stars) {
				set[s/2*2+2] = true
			}
		}
	}
	var spaceNow, spaceNext [129]bool
	now, next := spaceNow[:], spaceNext[:]
	if 2*m+1 > len(now) {
		now, next = make([]bool, 2*m+1), make([]bool, 2*m+1)
	}
	now, next = now[:2*m+1], next[:2*m+1]
	now[0] = true
	settle(now)
	for _, r := range text {
		r, alive := lower(r), false
		clear(next)
		for s := 0; s < 2*m; s++ {
			if !now[s] {
				continue
			}
			switch t := tokens[s/2]; {
			case t == stars:
				next[s], alive = true, true
			case t == star:
				if unicode.IsLetter(r) || unicode.IsNumber(r) || strings.ContainsRune("._+@-", r) {
					next[s|1], alive = true, true
				}
			case t == r:
				next[s+2], alive = true, true
			}
		}
		if !alive {
			return false
		}
		settle(next)
		now, next = next, now
	}
	return now[2*m]
}

func pieces(path string) []string {
	var out []string
	for _, piece := range strings.Split(path, "/") {
		switch piece {
		case "..":
			if len(out) > 0 {
				out = out[:len(out)-1]
			}
		case "", ".":
		default:
			out = append(out, piece)
		}
	}
	return out
}

// tidy returns word as a pattern compares it: without trailing slashes, and a
// path from / ~ or $HOME without its . and .. pieces.
func tidy(word string) string {
	head := ""
	for _, h := range []string{"~", "$HOME", "${HOME}"} {
		if word == h || strings.HasPrefix(word, h+"/") {
			head = h
		}
	}
	if strings.HasPrefix(word, "/") {
		head = "/"
	}
	if head == "" {
		return strings.TrimRight(word, "/")
	}
	rest := strings.Join(pieces(word[len(head):]), "/")
	if head == "/" {
		return "/" + rest
	}
	if rest != "" {
		return head + "/" + rest
	}
	return head
}

// alternative matches one word: -x by its letter, --x up to an =, anything
// else as a glob, on Windows slashed.
func alternative(alt, word string, windows bool) bool {
	if strings.HasPrefix(alt, "--") {
		return equalLow(word, alt) || len(word) > len(alt) && word[len(alt)] == '=' && equalLow(word[:len(alt)], alt)
	}
	if len(alt) == 2 && alt[0] == '-' && isLetter(alt[1]) {
		return len(word) > 1 && word[0] == '-' && word[1] != '-' && strings.IndexByte(word[1:], alt[1]) >= 0
	}
	if windows {
		alt = slashed(alt)
	}
	return glob(alt, word)
}

func token(alts []string, word string, windows bool) bool {
	return slices.ContainsFunc(alts, func(alt string) bool { return alternative(alt, word, windows) })
}

// holds reports whether p's first token matches c's name and every other
// token its name or one of its later words.
func holds(p Pattern, c *command) bool {
	if len(c.words) == 0 || len(p.W) == 0 || !token(p.W[0], name(c), c.windows) {
		return false
	}
	top := c
	if c.of != nil {
		top = c.of
	}
	if p.Into != nil && !slices.ContainsFunc(top.into, func(one string) bool { return token(p.Into, one, c.windows) }) {
		return false
	}
	if c.tidied == nil {
		c.tidied = []string{tidy(name(c))}
		for _, w := range c.words[1:] {
			if c.windows {
				w = slashed(w)
			}
			c.tidied = append(c.tidied, tidy(w))
		}
	}
	for _, alts := range p.W[1:] {
		if !slices.ContainsFunc(alts, func(alt string) bool {
			for k, w := range c.tidied {
				// On Windows a word that is / and one letter is a switch (rd /s), never a drive's root.
				flag := c.windows && k > 0 && len(c.words[k]) == 2 && c.words[k][0] == '/' && isLetter(c.words[k][1])
				if !(flag && driveRoot(alt)) && alternative(alt, w, c.windows) {
					return true
				}
			}
			return false
		}) {
			return false
		}
	}
	return true
}

// driveRoot reports whether alt names a drive's root: C:, C:\ or C:/.
func driveRoot(alt string) bool {
	return len(alt) >= 2 && len(alt) <= 3 && isLetter(alt[0]) && alt[1] == ':' && (len(alt) == 2 || alt[2] == '\\' || alt[2] == '/')
}

// held reports whether a pattern of list holds c and none of its exceptions does.
func held(list []Pattern, c *command) bool {
	return slices.ContainsFunc(list, func(p Pattern) bool { return !p.Not && holds(p, c) }) &&
		!slices.ContainsFunc(list, func(p Pattern) bool { return p.Not && holds(p, c) })
}

func expand(path, home string) string {
	switch {
	case path == "~":
		return home
	case strings.HasPrefix(path, "~/"):
		return home + path[1:]
	case strings.HasPrefix(path, "$HOME"):
		return home + path[5:]
	case strings.HasPrefix(path, "${HOME}"):
		return home + path[7:]
	}
	return path
}

// windowsHome reports whether home, the home of the machine's user, is a
// Windows machine's: it begins with a drive.
func windowsHome(home string) bool {
	return len(home) > 2 && isLetter(home[0]) && home[1] == ':' && (home[2] == '\\' || home[2] == '/')
}

var backslashes = strings.NewReplacer(`\*`, `\*`, `\`, `/`)

// slashed returns a word or pattern of a Windows machine as its rules compare
// it: with / for each \ not before a *, /C for a drive's C: or C:/, and no
// .exe at its end.
func slashed(s string) string {
	if strings.Contains(s, `\`) {
		s = backslashes.Replace(s)
	}
	if len(s) > 1 && isLetter(s[0]) && s[1] == ':' && (len(s) == 2 || s[2] == '/') {
		s = "/" + s[:1] + strings.TrimSuffix(s[2:], "/")
	}
	if len(s) > 4 && equalLow(s[len(s)-4:], ".exe") {
		s = s[:len(s)-4]
	}
	return s
}

// names reports whether word names the path pattern: a bare name is any
// piece of it, a path from / or ~ its start, any other path a run of pieces.
func names(word, pattern, home string) bool {
	if windowsHome(home) {
		word, pattern, home = slashed(word), slashed(pattern), slashed(home)
	}
	text, rule := expand(word, home), expand(pattern, home)
	if !strings.Contains(rule, "/") {
		return slices.ContainsFunc(pieces(text), func(piece string) bool { return glob(pattern, piece) })
	}
	want := pieces(rule)
	run := func(have []string, from int) bool {
		if len(have)-from < len(want) {
			return false
		}
		for j, piece := range want {
			if !glob(piece, have[from+j]) {
				return false
			}
		}
		return true
	}
	if rule[0] == '/' || rule[0] == '~' {
		return run(pieces(text), 0) || !strings.HasPrefix(text, "/") && run(pieces(home+"/"+text), 0)
	}
	have := pieces(text)
	for from := range have {
		if run(have, from) {
			return true
		}
	}
	return false
}

// paths returns the paths word may name: itself, what follows its first =,
// and each of those without a leading @. A link, text of several lines, or a
// word longer than a path, as a JavaScript string counts it, names none.
func paths(word string) []string {
	if len(word) > maxPath {
		units := 0
		for _, r := range word {
			units++
			if r > 0xFFFF {
				units++
			}
		}
		if units > maxPath {
			return nil
		}
	}
	if strings.Contains(word, "://") || strings.Contains(word, "\n") {
		return nil
	}
	candidates := []string{word}
	if k := strings.IndexByte(word, '='); k >= 0 {
		candidates = append(candidates, word[k+1:])
	}
	var out []string
	for _, text := range candidates {
		out = append(out, text)
		if strings.HasPrefix(text, "@") {
			out = append(out, text[1:])
		}
	}
	return out
}

// covers reports whether one of list's paths names word and none of its
// exceptions (!path) names it too.
func covers(list []string, word, home string) bool {
	return slices.ContainsFunc(paths(word), func(path string) bool {
		return slices.ContainsFunc(list, func(one string) bool { return !strings.HasPrefix(one, "!") && names(path, one, home) }) &&
			!slices.ContainsFunc(list, func(one string) bool { return strings.HasPrefix(one, "!") && names(path, one[1:], home) })
	})
}

// touches reports whether c does to a file list covers what level forbids.
func (r *Set) touches(level string, list []string, c *command, home string) bool {
	covered := func(w string) bool { return covers(list, w, home) }
	if slices.ContainsFunc(c.outs, covered) || level == "none" && slices.ContainsFunc(c.ins, covered) {
		return true
	}
	changes, used := held(r.Writes, c), held(r.Uses, c)
	copies := false
	if !c.targeted && slices.Contains(r.Copies, name(c)) {
		named := 0
		for k, w := range c.words {
			if k > 0 && !strings.HasPrefix(w, "-") {
				named++
			}
		}
		copies = named > 1
	}
	for k, w := range c.words {
		if !c.skip[k] && (changes || copies && k == len(c.words)-1 || level == "none" && !used) && covered(w) {
			return true
		}
	}
	return false
}

// begins reports whether c, with no variable set before it, begins with
// exactly the allowed words, case ignored.
func begins(allowed []string, c *command) bool {
	if c.env || len(allowed) > len(c.words) {
		return false
	}
	for k, w := range allowed {
		if !equalLow(c.words[k], w) {
			return false
		}
	}
	return true
}
