package headless

import (
	"flag"
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/OpenMachineLabs/openmachine/daemon"
)

const usage = `usage: om up [-key KEY | -key-file FILE] [-name NAME]
       om down
       om status [-json]
       om screen status|windows|shot [ID]|press ID TEXT|click ID X Y|key ID KEY...|type ID TEXT
       om logout
       om update
       om set auto-update on|off
       om set keep-online on|off
       om uninstall
       om version`

// Version is this om's release, set by the builder; om install -check
// compares it with the installed one.
var Version string

func run(args []string, stdout, stderr io.Writer) error {
	if len(args) == 0 || !slices.Contains(strings.Fields("install uninstall supervise up down status logout update set version move"), args[0]) {
		return errUsage
	}
	flags := flag.NewFlagSet(args[0], flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	key := flags.String("key", "", "")
	keyFile := flags.String("key-file", "", "")
	name := flags.String("name", "", "")
	asJSON := flags.Bool("json", false, "")
	noWait := flags.Bool("no-wait", false, "")
	pending := flags.String("pending", "", "")
	check := flags.Bool("check", false, "")
	server := flags.String("server", "", "")
	channel := flags.String("channel", "", "")
	downloads := flags.String("downloads", "", "")
	fromDaemon := flags.Bool("from-daemon", false, "")
	fromUninstaller := flags.Bool("from-uninstaller", false, "")
	result := flags.String("result", "", "")
	if flags.Parse(args[1:]) != nil {
		return errUsage
	}
	// Each command takes only its own options.
	allowed := map[string]string{"up": "key key-file name no-wait", "logout": "pending", "status": "json", "install": "check server channel downloads",
		"update": "from-daemon", "uninstall": "from-uninstaller result"}[args[0]]
	known := true
	flags.Visit(func(f *flag.Flag) {
		known = known && slices.Contains(strings.Fields(allowed), f.Name) && (f.Name != "pending" || *pending != "")
	})
	rest := flags.Args()
	if !known || len(rest) != map[string]int{"set": 2}[args[0]] || *key != "" && *keyFile != "" {
		return errUsage
	}
	m, err := open(stdout, stderr)
	if err != nil {
		return err
	}
	defer func() {
		if m.lock != nil {
			m.lock.Close()
		}
	}()
	switch args[0] {
	case "install":
		if *check {
			return m.check()
		}
		return m.install(*server, *channel, *downloads)
	case "uninstall":
		if *fromUninstaller {
			return m.uninstall()
		}
		return m.uninstallCommand(*result)
	case "supervise":
		return m.supervise()
	case "up":
		k, err := readKey(*key, *keyFile)
		if err != nil {
			return err
		}
		return m.change(func() error { return m.up(k, *name, !*noWait) })
	case "down":
		return m.change(func() error {
			if _, err := m.connect(false); err != nil {
				return refused("turning the connection off", err)
			}
			fmt.Fprintln(stdout, "Disconnected. Jobs keep running.")
			return nil
		})
	case "logout":
		return m.change(func() error { return m.logout(*pending) })
	case "move": // what the daemon runs when this machine is moved in the Console: never typed
		secret, _ := io.ReadAll(io.LimitReader(Input, 128))
		return m.change(func() error { return m.move(strings.TrimSpace(string(secret))) })
	case "set":
		if rest[1] != "on" && rest[1] != "off" {
			return errUsage
		}
		switch rest[0] {
		case "auto-update":
			return m.change(func() error {
				m.rec.AutoUpdate = rest[1] == "on"
				return m.save()
			})
		case "keep-online":
			return m.change(func() error {
				line, err := daemon.SetKeepOnline(m.state, rest[1] == "on")
				if err != nil {
					return whole(err.Error())
				}
				fmt.Fprintln(stdout, line)
				return nil
			})
		}
		return errUsage
	case "update":
		return m.update(*fromDaemon)
	case "status", "version":
		if err := m.load(); err != nil {
			return err
		}
		if err := m.installed(); err != nil {
			return err
		}
		if args[0] == "status" {
			return m.status(*asJSON)
		}
		fmt.Fprintf(stdout, "Open Machine %s\n", m.rec.Release.Version)
	}
	return nil
}

// whole is a failure whose line is printed as it is, without "om: ".
func whole(line string) error { return &failure{line: line, whole: true} }
