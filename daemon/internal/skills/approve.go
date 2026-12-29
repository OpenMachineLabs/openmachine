package skills

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"regexp"
	"slices"
	"strings"

	"github.com/OpenMachineLabs/openmachine/daemon/internal/memory"
)

// A proposal is a version a command would put in use for a skill, decided from the lock as
// it was read with no lock held.
type proposal struct {
	group   string
	members []string // verified again after an interactive confirmation
	name    string
	v       *version  // the version, with the findings found now
	base    *version  // the version in use, which it is shown against; nil for a first
	before  []finding // the findings approved with the version in use; nil for a first
	was     []byte    // the skill's entry in the lock when this was decided, as decided gives it
	source  *source   // the entry's source once this is in use; nil leaves it
	commit  *string   // the commit this version came from
	flags   []finding // the findings its approval records
	heading string    // where it is from, as shown
	inPlace bool      // the working copy already holds it: an edit kept
	review  bool      // it has findings no approval covers: held, never installed by a command
	manual  bool      // the version was previewed against a different or unknown base
	fresh   bool      // it was read from the skill's source, where a version not taken is still newer
	via     string    // how it was approved, when not on this machine's command line: draft
	by      *string   // and by whom
}

// version reads the version of name kept under digest, nil when it is not kept whole.
func (s *store) version(name, digest string) *version {
	files, ok := load(s.kept(name, digest), digest)
	if !ok {
		return nil
	}
	v := &version{name: name, files: files, digest: digest}
	for _, f := range files {
		v.size += int64(len(f.data))
	}
	return v
}

// altered reports whether the working copy of name may hold other than version digest:
// edited here, or, with that version's kept files gone or damaged, other than its ID. A
// copy that is not there is made again from the version, and is no edit of it.
func (s *store) altered(name, digest string) bool {
	if _, err := os.Lstat(s.work(name)); errors.Is(err, fs.ErrNotExist) {
		return false
	} else if base := s.version(name, digest); base != nil {
		return edited(s.work(name), base.files)
	}
	files, err := readTree(s.work(name))
	if err != nil {
		return true
	}
	v, refused := check(name, files)
	return refused != nil || v.digest != digest
}

// decided is what of the entry e a command decides from: all of it but its links, the last
// check of its source, which any command's commit may change for every skill, and its preview.
func decided(e *entry) []byte {
	if e == nil {
		return encoded(e)
	}
	rest := *e
	rest.Links, rest.Upstream, rest.Preview = nil, nil, nil
	return encoded(&rest)
}

// still returns the skill's entry when it is as p was decided from.
func (c *command) still(l *lock, p *proposal) (*entry, error) {
	e := l.Skills[key(p.name)]
	if !bytes.Equal(decided(e), p.was) {
		return nil, &refusal{name: p.name, text: p.name + " changed while this command ran. Run it again."}
	}
	if len(p.members) > 0 && !slices.Equal(p.members, memory.Read(c.home, c.dir, memory.Grown{}).Members(p.group)) {
		return nil, staleGroup(p.name)
	}
	return e, nil
}

// install puts p's version in use: kept under its ID, entered in the lock as approved on
// this machine, then put in place as the working copy and linked.
func (c *command) install(p *proposal) (map[string][]linked, error) {
	return c.commit(func(l *lock) error {
		e, err := c.still(l, p)
		if err != nil {
			return err
		}
		if e != nil && e.Digest != nil && *e.Digest != p.v.digest && !p.inPlace {
			// A copy edited in place is never overwritten by another version.
			if c.altered(p.name, *e.Digest) {
				return editedHere(p.name, c.self, short(*e.Digest, 7))
			}
		}
		if e == nil {
			e = &entry{Versions: []kept{}, Links: []string{}}
			l.Skills[key(p.name)] = e
		}
		now := stamp(c.sys.Now())
		// Keeping an edit of a repository copy isn't a fetch. A rollback is none of these.
		refresh := p.fresh && p.source != nil && e.Source.same(*p.source) && p.source.Ref == e.Source.Ref ||
			p.inPlace && slices.Contains([]string{"dir", "file", "archive", "promoted"}, e.Source.Type) ||
			p.via == "draft" && e.Source.Type == "promoted"
		c.own(l, e, p.name, p.v.digest, refresh && !p.manual)
		approved := approval{Via: "local", By: c.by(), At: now, Flags: append([]finding{}, p.flags...)}
		if p.via != "" {
			approved.Via, approved.By = p.via, p.by
		}
		if err := c.use(e, p.name, p.v, approved, p.commit, p.inPlace); err != nil {
			return err
		}
		if p.source != nil {
			e.Source = *p.source
		}
		// A version held for review is no longer the next: the person chose this one.
		e.Review = nil
		if p.fresh {
			e.Upstream = &upstream{CheckedAt: now}
		}
		return nil
	})
}

// use puts v in use for e, approved as given: kept under its ID, first among the versions
// kept, and put in place as the working copy unless it is there already.
func (c *command) use(e *entry, name string, v *version, approved approval, commit *string, inPlace bool) error {
	digest := v.digest
	if err := c.keep(name, digest, v.files); err != nil {
		return errUnwritable
	}
	e.Digest, e.Approved, e.Preview = &digest, &approved, nil
	// A version from before this machine joined its team, put in use again, is the team's.
	e.Before = slices.DeleteFunc(e.Before, func(d string) bool { return d == digest })
	e.Versions = slices.DeleteFunc(e.Versions, func(k kept) bool { return k.Digest == digest })
	e.Versions = slices.Insert(e.Versions, 0, kept{Digest: digest, At: stamp(c.sys.Now()), Commit: commit, Flags: &approved.Flags})
	if e.Upstream != nil && e.Upstream.Newer != nil && e.Upstream.Newer.Digest == digest {
		e.Upstream.Newer = nil
	}
	if !inPlace {
		c.after = append(c.after, func() error { return replaceTree(c.work(name), v.files) })
	}
	return nil
}

// own records what putting digest in use means on a machine that syncs. On an entry the
// account confirmed for this device, a version other than the account's is this machine's
// own: pinned against the account's change, its base the account version this machine last
// followed, kept through further versions of its own, and proposed for the account's review.
// A refresh of the account's version itself, on this device, proposes it with the account's
// update tag for that version. The account's own version clears the pin and proposes nothing.
// An entry not yet confirmed sets no pin: it is offered as it is, and the answer decides.
func (c *command) own(l *lock, e *entry, name, digest string, refresh bool) {
	k := key(name)
	// The person chose to have this skill here: an ask to take this machine off it goes.
	l.withdraw("remove", k)
	if e.Cloud != nil && e.Cloud.Device == "" {
		// A copy the account left out, or an offer it refused, is offered again once a command
		// changes it; one here before this machine joined its team is the team's.
		e.unjoin(digest)
	}
	if !l.confirmed(e) {
		return
	}
	// Why the account's version was not here no longer matters: the person chose this one.
	e.Cloud.Failed, e.Cloud.Waiting, e.Cloud.Holder = nil, "", ""
	l.withdraw("version", k)
	if e.Cloud.Version != nil && *e.Cloud.Version == digest {
		e.Pin = nil
		return
	}
	tag := ""
	if refresh && e.Digest != nil && e.Cloud.Version != nil && e.Cloud.Device == c.sys.Device {
		// A second confirmed update can supersede one still waiting on the same account version.
		// An unmarked edit or rollback cannot start that chain.
		pin := e.Pin
		if pin == nil && *e.Digest == *e.Cloud.Version ||
			pin != nil && pin.UpdateTag == e.Cloud.UpdateTag && pin.Digest == *e.Digest &&
				pin.Against == e.Cloud.Change && pin.Base != nil && *pin.Base == *e.Cloud.Version {
			tag = e.Cloud.UpdateTag
		}
	}
	base := e.Digest
	if e.Pin != nil {
		base = e.Pin.Base
	}
	if base != nil {
		copied := *base
		base = &copied
	}
	if e.Cloud.Version != nil {
		e.Pin = &pin{Digest: digest, Base: base, Against: e.Cloud.Change, UpdateTag: tag}
	}
	l.propose("version", k, digest, c.sys.Now()).UpdateTag = tag
}

// hold keeps p's version for review: staged, with review in the lock, and not installed.
func (c *command) hold(p *proposal) error {
	_, err := c.commit(func(l *lock) error {
		e, err := c.still(l, p)
		if err != nil {
			return err
		}
		if err := c.stage(p.name, p.v.digest, p.v.files); err != nil {
			return errUnwritable
		}
		if e == nil {
			e = &entry{Source: *p.source, Versions: []kept{}, Links: []string{}}
			l.Skills[key(p.name)] = e
		}
		// A version held for review is offered or proposed, never this machine's own: the
		// account's review installs it.
		l.withdraw("remove", key(p.name))
		if e.Cloud != nil && e.Cloud.Device == "" {
			e.unjoin(p.v.digest)
		}
		e.Review = &review{Digest: p.v.digest, Flags: p.v.findings, At: stamp(c.sys.Now())}
		if p.commit != nil {
			e.Review.Commit = *p.commit
		}
		if l.confirmed(e) {
			l.propose("version", key(p.name), p.v.digest, c.sys.Now())
		}
		return nil
	})
	return err
}

// notePreview records the version p showed against the one in use and, for one read from the
// skill's source, that the source has a version this machine did not take.
func (c *command) notePreview(p *proposal) error {
	_, err := c.commit(func(l *lock) error {
		if e, err := c.still(l, p); err == nil && e != nil && e.Digest != nil && *e.Digest != p.v.digest {
			e.Preview = &preview{Base: *e.Digest, Digest: p.v.digest}
			if p.fresh {
				e.Upstream = &upstream{CheckedAt: stamp(c.sys.Now()), Newer: &newer{Commit: p.commit, Digest: p.v.digest}}
			}
		}
		return nil
	})
	return err
}

var versionForm = regexp.MustCompile(`^[0-9a-f]{16,64}$`)

// versionsGiven reads the --version values of a command line as the ID given for each proposal: a
// bare ID is the one proposal's, and NAME@ID that skill's. An ID is as an earlier run
// printed it: 16 hex characters or more, every one matching the version found now.
func versionsGiven(values []string, proposals []*proposal) (map[string]string, error) {
	given := map[string]string{}
	for _, value := range values {
		name, id, both := strings.Cut(value, "@")
		if !both {
			name, id = "", value
		}
		if !versionForm.MatchString(id) {
			return nil, shortVersion
		} else if both && !slices.ContainsFunc(proposals, func(p *proposal) bool { return p.name == name }) {
			return nil, &refusal{name: name, text: "This command shows no version of " + shown(name) + "; give --version only for the skills it printed."}
		}
		for _, p := range proposals {
			if name == p.name || !both && len(proposals) == 1 {
				if !strings.HasPrefix(p.v.digest, "sha256:"+id) {
					return nil, sourceChanged(id)
				}
				given[p.name] = id
			}
		}
	}
	return given, nil
}

// decide puts the proposals in use as far as the person approved them. A version with
// findings is held for review, whatever the flags. One with none takes a yes: on a terminal
// the answer to a question; or, on a terminal as off one, --yes with the ID an earlier run
// printed for every skill, so that the yes an agent relays is for the version the person was
// shown, whether or not the agent's shell is a terminal. again is the command line of that
// later run, up to its --yes; named, whether it names each version with its skill.
func (c *command) decide(l *lock, proposals []*proposal, yes bool, versions []string, again string, named bool) error {
	given, err := versionsGiven(versions, proposals)
	if err != nil {
		return err
	}
	// --yes installs only when every skill to install has its version named, or none.
	bound := yes && !slices.ContainsFunc(proposals, func(p *proposal) bool { return !p.review && given[p.name] == "" })
	var waiting []*proposal
	failed := false
	for _, p := range proposals {
		c.describe(p.v, p.heading, p.before)
		if err := c.scopeChange(p, l.Skills[key(p.name)], bound, named || len(proposals) > 1); err != nil {
			return err
		}
		c.changes(p)
		switch {
		case p.review:
			if err := c.hold(p); err != nil {
				return err
			}
			c.waits(l)
			continue
		case !bound && (yes || !c.sys.Terminal):
			waiting = append(waiting, p)
		case !bound && !c.ask("Install it for the agents on this machine?"):
			fmt.Fprintln(c.stdout, "Not installed.")
		default:
			// --version identifies the incoming files. The earlier preview must also match the current base.
			if e := l.Skills[key(p.name)]; bound && e != nil && e.Digest != nil {
				p.manual = e.Preview == nil || *e.Preview != preview{Base: *e.Digest, Digest: p.v.digest}
			}
			report, err := c.install(p)
			if err != nil {
				return err
			}
			c.outcome("installed", p.name, report)
			failed = c.complain(report) || failed
			continue
		}
		if p.base != nil {
			if err := c.notePreview(p); err != nil {
				return err
			}
		}
	}
	if len(waiting) > 0 {
		fmt.Fprintf(c.stdout, "Not installed. Show the person the lines above; after their yes:\n  %s --yes", again)
		for _, p := range waiting {
			if named || len(proposals) > 1 {
				fmt.Fprintf(c.stdout, " --version %s@%s", p.name, short(p.v.digest, 16))
			} else {
				fmt.Fprintf(c.stdout, " --version %s", short(p.v.digest, 16))
			}
			fmt.Fprint(c.stdout, p.memberFlag(named || len(proposals) > 1))
		}
		fmt.Fprintln(c.stdout)
		if yes {
			fmt.Fprintln(c.stderr, "om: --yes installs a skill only with its --version, as printed above")
			failed = true
		}
	}
	if failed {
		return errSaid
	}
	return nil
}

// changes prints what p's version changes against the one in use: the files added, removed
// and changed, and how SKILL.md differs.
func (c *command) changes(p *proposal) {
	if p.base == nil {
		return
	}
	added, removed, changed := p.v.against(p.base)
	fmt.Fprintf(c.stdout, "  against version %s, in use:\n", short(p.base.digest, 7))
	for _, group := range []struct {
		what  string
		paths []string
	}{{"added", added}, {"removed", removed}, {"changed", changed}} {
		for _, name := range group.paths {
			fmt.Fprintf(c.stdout, "    %-7s  %s\n", group.what, shown(name))
		}
	}
	old, now := p.base.file(skillFile), p.v.file(skillFile)
	if old == nil || now == nil || bytes.Equal(old.data, now.data) {
		return
	}
	fmt.Fprintln(c.stdout, "  SKILL.md:")
	before, after := strings.Split(string(old.data), "\n"), strings.Split(string(now.data), "\n")
	if before[len(before)-1] == "" && after[len(after)-1] == "" {
		// Both end with a line end, which is no line of its own.
		before, after = before[:len(before)-1], after[:len(after)-1]
	}
	lines := diff(before, after)
	for i, line := range lines {
		if i == maxDiff {
			fmt.Fprintf(c.stdout, "    ... and %s\n", plural(len(lines)-i, "more line"))
			break
		}
		fmt.Fprintf(c.stdout, "    %s\n", shown(line))
	}
}

// maxDiff is how many lines of a SKILL.md's diff are printed.
const maxDiff = 200

// diff returns the lines of old that now lacks, each after "-", and those now adds, each
// after "+", in the order of the file.
func diff(old, now []string) []string {
	for len(old) > 0 && len(now) > 0 && old[0] == now[0] {
		old, now = old[1:], now[1:]
	}
	for len(old) > 0 && len(now) > 0 && old[len(old)-1] == now[len(now)-1] {
		old, now = old[:len(old)-1], now[:len(now)-1]
	}
	var lines []string
	if len(old)*len(now) > 4<<20 {
		// Too long to align: all of the one, then all of the other.
		for _, line := range old {
			lines = append(lines, "-"+line)
		}
		for _, line := range now {
			lines = append(lines, "+"+line)
		}
		return lines
	}
	// common[i][j] is how many lines old[i:] and now[j:] share, in order.
	common := make([][]int32, len(old)+1)
	for i := range common {
		common[i] = make([]int32, len(now)+1)
	}
	for i := len(old) - 1; i >= 0; i-- {
		for j := len(now) - 1; j >= 0; j-- {
			if old[i] == now[j] {
				common[i][j] = common[i+1][j+1] + 1
			} else {
				common[i][j] = max(common[i+1][j], common[i][j+1])
			}
		}
	}
	for i, j := 0, 0; i < len(old) || j < len(now); {
		switch {
		case i < len(old) && j < len(now) && old[i] == now[j]:
			i, j = i+1, j+1
		case j == len(now) || i < len(old) && common[i+1][j] >= common[i][j+1]:
			lines = append(lines, "-"+old[i])
			i++
		default:
			lines = append(lines, "+"+now[j])
			j++
		}
	}
	return lines
}
