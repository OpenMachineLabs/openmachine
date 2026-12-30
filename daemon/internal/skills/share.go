package skills

import (
	"cmp"
	"fmt"
	"regexp"
	"slices"
	"strings"
)

// A ShareRequest asks the account, through the daemon, about sharing Version of the skill
// Name with the person's team. Without Confirm it changes nothing.
type ShareRequest struct {
	Device  string `json:"device,omitempty"` // checked by the daemon, never sent
	V       int    `json:"v"`
	Name    string `json:"name"`
	Version string `json:"version"`
	Confirm string `json:"confirm,omitempty"`
}

// A ShareReply is the account's answer. Confirm comes only with ready, and Error and Message
// in place of the rest.
type ShareReply struct {
	Team    string `json:"team"`
	Role    string `json:"role"`    // member or admin
	Status  string `json:"status"`  // ready, pending or shared
	Version string `json:"version"` // the pending or shared version
	Confirm string `json:"confirm"`
	Error   string `json:"error"`
	Message string `json:"message"`
}

var confirmForm = regexp.MustCompile(`^[0-9a-f]{64}$`)

// share is om skill share: the version in use offered to the person's team, after a yes to
// what the account says that does. The daemon's sync sends the files later.
func (c *command) share(name, confirm string) error {
	v, r, err := c.shareable(name)
	if err != nil {
		return err
	}
	reply, err := c.askShare(r)
	if err != nil {
		return err
	} else if reply.Status != "ready" {
		c.shared(name, reply)
		return nil
	}
	if confirm != "" && confirm != reply.Confirm {
		return &refusal{name: name, text: "The preview for " + name + " has changed. Run the command again without --confirm."}
	}
	c.describe(v, v.source.from(), nil)
	for _, f := range v.files {
		fmt.Fprintf(c.stdout, "    %s\n", shown(f.path))
	}
	team := shown(reply.Team)
	if reply.Role == "admin" {
		fmt.Fprintf(c.stdout, "  As an admin, you add this skill to %s immediately. No machines will install it yet.\n", team)
	} else {
		fmt.Fprintf(c.stdout, "  An admin of %s will review this skill before the team gets it.\n", team)
	}
	fmt.Fprintln(c.stdout, "  Once shared, the team receives future versions you accept and may install them automatically.")
	if !c.agreed(confirm != "", "Share "+name+" with "+team+"?", "Not shared", c.self+" skill share "+name+" --confirm "+reply.Confirm) {
		return nil
	}
	if _, now, err := c.shareable(name); err != nil {
		return err
	} else if now != r {
		return &refusal{name: name, text: name + " changed while this command ran. Run it again."}
	}
	r.Confirm = reply.Confirm
	if reply, err = c.askShare(r); err != nil {
		return err
	}
	c.shared(name, reply)
	return nil
}

// Only preview the verified version that both this device and the account use.
// Repeat the check after a yes without holding the store lock across the prompt.
func (c *command) shareable(name string) (*version, ShareRequest, error) {
	var r ShareRequest
	l, err := c.current()
	if err != nil {
		return nil, r, err
	}
	if err := c.known(l, name); err != nil {
		return nil, r, err
	}
	e := l.Skills[key(name)]
	refuse := func(text string) (*version, ShareRequest, error) {
		return nil, r, &refusal{name: name, text: text}
	}
	switch {
	case l.Team != "" || e.Source.Type == "team" || e.Source.Type == "shared":
		return refuse("Share a skill of your own from your personal machine.")
	case e.Review != nil || e.Found != nil:
		return refuse("Finish reviewing " + name + " before sharing it.")
	case e.Digest == nil:
		return nil, r, notHereYet(name)
	case e.Off || e.stopped():
		return refuse(name + " must be active before you share it.")
	case l.standing() != synced || !l.confirmed(e) || e.Cloud.Status != "active" || e.Pin != nil ||
		e.Cloud.Version == nil || *e.Cloud.Version != *e.Digest || slices.ContainsFunc(l.Proposals, func(p pending) bool { return p.Key == key(name) }):
		return refuse(name + " must match the version in your account. Wait for sync or check Review in the Console.")
	}
	v := c.described(name, *e.Digest, e)
	if v == nil || !isDir(c.work(name)) {
		return refuse("Cannot verify the installed files of " + name + ".")
	}
	if edited(c.work(name), v.files) {
		return nil, r, editedHere(name, c.self, short(v.digest, 7))
	}
	if len(v.findings) > 0 || e.Approved != nil && len(e.Approved.Flags) > 0 {
		return refuse(name + " has warnings. Review it in the Console.")
	}
	return v, ShareRequest{Device: e.Cloud.Device, V: 1, Name: name, Version: v.digest}, nil
}

// askShare sends r once. An answer that is lost or incomplete is an error, and after a
// confirmation it leaves open whether the skill was shared.
func (c *command) askShare(r ShareRequest) (ShareReply, error) {
	reply, err := c.sys.Share(r)
	done := (reply.Status == "pending" || reply.Status == "shared") && digestForm.MatchString(reply.Version)
	ready := reply.Status == "ready" && r.Confirm == "" && confirmForm.MatchString(reply.Confirm)
	why := ""
	switch {
	case err != nil:
		why = "no answer from Open Machine on this machine (" + shown(cause(err)) + "). Check that it is running and up to date"
	case reply.Error != "":
		return reply, &refusal{name: r.Name, text: shown(cmp.Or(reply.Message, reply.Error))}
	case strings.TrimSpace(reply.Team) == "" || reply.Role != "member" && reply.Role != "admin" || !ready && !done:
		why = "the answer about sharing " + r.Name + " was incomplete"
	default:
		return reply, nil
	}
	if r.Confirm == "" {
		return reply, &refusal{name: r.Name, text: why + ". Nothing was shared."}
	}
	return reply, &refusal{name: r.Name, text: why + ". It may have been shared. Run " + c.self + " skill share " + r.Name + " to check."}
}

// shared prints where a skill offered to the team stands.
func (c *command) shared(name string, reply ShareReply) {
	if reply.Status == "pending" {
		fmt.Fprintf(c.stdout, "%s version %s is waiting for an admin of %s in Team Review.\n", name, short(reply.Version, 16), shown(reply.Team))
	} else {
		fmt.Fprintf(c.stdout, "%s version %s is shared with %s.\n", name, short(reply.Version, 16), shown(reply.Team))
	}
}
