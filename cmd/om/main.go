// Command om is the program every Open Machine computer runs: a daemon
// that serves OM SSH on the private network and dials it for local SSH clients,
// the ProxyCommand those clients run, and, inside an SSH session, the Git
// credential helper and fixed GitHub operations of its broker. It also keeps what an
// agent tried and learned on this computer, in files of the person's own.
//
//	om daemon -core-python PATH [-core-state DIR] [-core-config FILE] [-login NAME -bash DIR]
//	om proxy [-state DIR] HOST
//	om git-credential get|store|erase
//	om github pr create|view|list ... | ci [REF]
//	om communication on|off|status [--team TEAM]
//	om memory brief|project|guide|record|propose|mark|get|query|groups|group|forget|restore|sync|export|view|setup ...
//	om screen status|windows|shot [ID]|press ID TEXT|click ID X Y|key ID KEY...|type ID TEXT   (Windows)
//
// The daemon takes its state and the Connector's identity from HOME. On
// Linux every other command is the headless product's; on Windows the daemon
// starts om pty-host for each terminal, and om screen drives the desktop.
package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"runtime"
	"syscall"
	"time"

	"github.com/OpenMachineLabs/openmachine/daemon"
)

// hardwareID, set only by test builds (-ldflags -X main.hardwareID=...), replaces this machine's hardware ID.
var hardwareID string

// accountHome, set only by test builds (-ldflags -X main.accountHome=...), replaces the home the user database names.
var accountHome string

// platform runs a command only this platform's om has, and reports false for any other.
var platform = func([]string) (int, bool) { return 0, false }

func main() {
	if hardwareID != "" {
		daemon.HardwareID = func(string) (string, error) { return hardwareID, nil }
	}
	home, _ := os.UserHomeDir()
	if code, ok := platform(os.Args[1:]); ok {
		os.Exit(code)
	}
	if len(os.Args) < 2 {
		usage()
	}
	flags := flag.NewFlagSet(os.Args[1], flag.ExitOnError)
	switch os.Args[1] {
	case "daemon":
		python := flags.String("core-python", "", "Core's Python interpreter")
		coreState := flags.String("core-state", "", "Core's state directory, if not its default")
		coreConfig := flags.String("core-config", "", "Core's configuration, if not its default")
		login, bash := new(string), new(string)
		if runtime.GOOS == "windows" {
			login = flags.String("login", "", "the login name its SSH server accepts")
			bash = flags.String("bash", "", "the bundled bash's folder")
		}
		flags.Parse(os.Args[2:])
		if *python == "" || flags.NArg() != 0 || runtime.GOOS == "windows" && (*login == "" || *bash == "") {
			usage()
		}
		core := daemon.Core{Python: *python, Home: home, Login: *login, Bash: *bash}
		if *coreConfig != "" {
			core.Args = append(core.Args, "--config", *coreConfig)
		}
		if *coreState != "" {
			core.Args = append(core.Args, "--state-dir", *coreState)
		}
		daemon.LogDiscarded(daemon.StateDir(home))
		ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
		defer stop()
		if err := daemon.Run(ctx, core); err != nil {
			log.Fatal(err)
		}
	case "proxy":
		state := flags.String("state", daemon.StateDir(home), "the daemon's state directory")
		flags.Parse(os.Args[2:])
		if flags.NArg() != 1 {
			usage()
		}
		if err := daemon.Proxy(*state, flags.Arg(0), os.Stdin, os.Stdout); err != nil {
			fmt.Fprintf(os.Stderr, "om: %v\n", err)
			os.Exit(255)
		}
	case "git-credential":
		os.Exit(daemon.GitCredential(os.Args[2:], os.Stdin, os.Stdout, os.Stderr))
	case "github":
		os.Exit(daemon.GitHub(os.Args[2:], os.Stdout, os.Stderr))
	case "memory", "skills", "communication":
		account, err := daemon.AccountHome()
		if accountHome != "" {
			account, err = accountHome, nil
		}
		if err != nil {
			fmt.Fprintf(os.Stderr, "om: %v\n", err)
			os.Exit(1)
		}
		if os.Args[1] == "communication" {
			os.Exit(daemon.Communication(account, os.Args[2:], os.Stdin, os.Stdout, os.Stderr))
		}
		self := self()
		// The launch folder selects the store, as getcwd names it: $PWD may be stale.
		dir, _ := syscall.Getwd()
		if os.Args[1] == "skills" {
			os.Exit(daemon.Skills(self, account, dir, os.Args[2:], daemon.SkillsHost(), os.Stdin, os.Stdout, os.Stderr))
		}
		os.Exit(daemon.Memory(self, account, dir, os.Args[2:], time.Now, os.Stdin, os.Stdout, os.Stderr))
	default:
		usage()
	}
}

func usage() {
	fmt.Fprintln(os.Stderr, "usage: om daemon -core-python PATH [-core-state DIR] [-core-config FILE]\n       om proxy [-state DIR] HOST\n"+
		"       om git-credential get|store|erase\n       om github pr create|view|list ... | ci [REF]\n"+
		"       om communication on|off|status [--team TEAM]\n"+
		"       om memory brief|project|guide|record|propose|mark|get|query|groups|group|forget|restore|sync|export|view|setup ...\n"+
		"       om skills add|list|show|update|rollback|remove|disable|enable|sync|recover|draft|approve|reject ...")
	os.Exit(2)
}
