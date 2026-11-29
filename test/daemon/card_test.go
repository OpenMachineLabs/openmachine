package daemon

import (
	"regexp"
	"strings"
	"testing"

	"github.com/OpenMachineLabs/openmachine/daemon"
)

// The cards a person sees, without their colour, as they are specified.
const (
	teamMac = `╭─ Open Machine ───────────────────────────────────────╮
│                                                      │
│  bella-team-mac-mini                                 │
│  Open Machine Team · macOS                           │
│                                                      │
│  Permission  Full access                             │
│  Commands    Recorded · team admins can read them    │
│                                                      │
╰──────────────────────────────────────────────────────╯
  Machine  https://console.openmachine.app/machines/dev_6c1f0e8a42b97d35e0a1c4f8b2d69e73a5c0f1b8d4e27a96
  Logs     https://console.openmachine.app/logs?owner=team&machine=dev_6c1f0e8a42b97d35e0a1c4f8b2d69e73a5c0f1b8d4e27a96

`
	personalLinux = `╭─ Open Machine ─────────────────────────────────────────╮
│                                                        │
│  gpu-box                                               │
│  Personal · Linux                                      │
│                                                        │
│  Permission  Workspace · /home/luozhu/code and 1 more  │
│  Commands    Not recorded                              │
│                                                        │
╰────────────────────────────────────────────────────────╯
  Machine  https://console.openmachine.app/machines/dev_b04e9d2f71c83a56e9f0a2d4c7b18e35f6a9c0d2e4b71f38
  Logs     https://console.openmachine.app/logs?owner=personal&machine=dev_b04e9d2f71c83a56e9f0a2d4c7b18e35f6a9c0d2e4b71f38

`
	narrow = `Open Machine
bella-team-mac-mini
Open Machine Team · macOS
Permission  Full access
Commands    Recorded · team admins can read them
Machine     https://console.openmachine.app/machines/dev_6c1f0e8a42b97d35e0a1c4f8b2d69e73a5c0f1b8d4e27a96
Logs        https://console.openmachine.app/logs?owner=team&machine=dev_6c1f0e8a42b97d35e0a1c4f8b2d69e73a5c0f1b8d4e27a96

`
)

func TestCard(t *testing.T) {
	team := "Open Machine Team"
	mac := daemon.Machine{Name: "bella-team-mac-mini", Team: &team}
	mac.Links.Machine = "https://console.openmachine.app/machines/dev_6c1f0e8a42b97d35e0a1c4f8b2d69e73a5c0f1b8d4e27a96"
	mac.Links.Logs = "https://console.openmachine.app/logs?owner=team&machine=dev_6c1f0e8a42b97d35e0a1c4f8b2d69e73a5c0f1b8d4e27a96"
	gpu := daemon.Machine{Name: "gpu-box"}
	gpu.Links.Machine = "https://console.openmachine.app/machines/dev_b04e9d2f71c83a56e9f0a2d4c7b18e35f6a9c0d2e4b71f38"
	gpu.Links.Logs = "https://console.openmachine.app/logs?owner=personal&machine=dev_b04e9d2f71c83a56e9f0a2d4c7b18e35f6a9c0d2e4b71f38"
	with := func(m daemon.Machine, edit func(*daemon.Machine)) daemon.Machine {
		edit(&m)
		return m
	}
	for _, c := range []struct {
		name         string
		m            daemon.Machine
		mode         string
		folders      []string
		recorded     bool
		system, term string
		cols         int
		want         string   // the whole card once its colour is removed, if given
		has, hasNot  []string // in the card as printed
	}{
		{name: "a team Mac", m: mac, mode: "full_access", recorded: true, system: "macOS", term: "xterm-256color", cols: 80, want: teamMac,
			has: []string{"\x1b[1mOpen Machine\x1b[0m", "\x1b[1;32mbella-team-mac-mini\x1b[0m", "\x1b[90mOpen Machine Team · macOS\x1b[0m",
				"\x1b[90mPermission\x1b[0m", "\x1b[90mCommands\x1b[0m", "\x1b[33mRecorded\x1b[0m", "\x1b[90m╭─\x1b[0m", "\x1b[90m│\x1b[0m",
				"\x1b[90m╰" + strings.Repeat("─", 54) + "╯\x1b[0m", "\x1b[0m  " + mac.Links.Machine + "\r\n", "\x1b[0m     " + mac.Links.Logs + "\r\n"}},
		{name: "a personal Linux machine in a Workspace, not recorded", m: gpu, mode: "workspace", folders: []string{"/home/luozhu/code", "/srv/data"},
			system: "Linux", term: "xterm-256color", cols: 80, want: personalLinux,
			has: []string{"\x1b[90mPersonal · Linux\x1b[0m", "\x1b[90mNot recorded\x1b[0m", "\x1b[0m  " + gpu.Links.Machine + "\r\n"}},
		{name: "a narrow terminal", m: mac, mode: "full_access", recorded: true, system: "macOS", term: "xterm-256color", cols: 50, want: narrow,
			has: []string{"\x1b[1mOpen Machine\x1b[0m\r\n", "\x1b[1;32mbella-team-mac-mini\x1b[0m\r\n", "\x1b[90mMachine\x1b[0m     " + mac.Links.Machine + "\r\n"}},
		{name: "a dumb terminal", m: mac, mode: "full_access", recorded: true, system: "macOS", term: "dumb", cols: 80, want: narrow, hasNot: []string{"\x1b"}},
		{name: "a width of 0 counts as 80", m: mac, mode: "full_access", recorded: true, system: "macOS", term: "xterm-256color", want: teamMac},
		{name: "a width of 55 drops the 56-wide box", m: mac, mode: "full_access", recorded: true, system: "macOS", term: "xterm-256color", cols: 55, want: narrow},
		{name: "Read only", m: mac, mode: "read_only", system: "macOS", term: "dumb", has: []string{"\r\nPermission  Read only\r\n"}},
		{name: "a Workspace folder", m: mac, mode: "workspace", folders: []string{"/srv/app"}, system: "macOS", term: "dumb",
			has: []string{"\r\nPermission  Workspace · /srv/app\r\n"}},
		{name: "three Workspace folders", m: mac, mode: "workspace", folders: []string{"/srv/app", "/srv/b", "/srv/c"}, system: "macOS", term: "dumb",
			has: []string{"\r\nPermission  Workspace · /srv/app and 2 more\r\n"}},
		{name: "recorded on a personal machine", m: gpu, mode: "full_access", recorded: true, system: "Linux", term: "dumb",
			has: []string{"\r\nCommands    Recorded · the owner can read them\r\n"}},
		{name: "a non-ASCII name", m: with(mac, func(m *daemon.Machine) { m.Name = "bella-的-mac" }), mode: "full_access", system: "macOS", term: "xterm-256color", cols: 80,
			has: []string{"\x1b[1mOpen Machine\x1b[0m\r\n\x1b[1;32mbella-的-mac\x1b[0m\r\n"}, hasNot: []string{"╭"}},
		{name: "a name with control and format characters", m: with(mac, func(m *daemon.Machine) { m.Name = "evil\x1b[31m\r\n\u202emachine" }), mode: "full_access",
			system: "macOS", term: "dumb", has: []string{"Open Machine\r\nevil[31mmachine\r\n"}, hasNot: []string{"\x1b", "\u202e"}},
		{name: "an http link", m: with(mac, func(m *daemon.Machine) { m.Links.Machine = "http://console.openmachine.app/machines/dev_1" }), mode: "full_access",
			system: "macOS", term: "dumb", has: []string{"\r\nLogs        " + mac.Links.Logs + "\r\n"}, hasNot: []string{"Machine     "}},
		{name: "a link with a space", m: with(mac, func(m *daemon.Machine) { m.Links.Logs = mac.Links.Logs + " x" }), mode: "full_access",
			system: "macOS", term: "dumb", has: []string{"\r\nMachine     " + mac.Links.Machine + "\r\n"}, hasNot: []string{"Logs        "}},
		{name: "a link over 2048 bytes", m: with(mac, func(m *daemon.Machine) {
			m.Links.Machine = "https://console.openmachine.app/machines/" + strings.Repeat("a", 2048)
		}),
			mode: "full_access", system: "macOS", term: "dumb", has: []string{"\r\nLogs        " + mac.Links.Logs + "\r\n"}, hasNot: []string{"Machine     "}},
	} {
		t.Run(c.name, func(t *testing.T) {
			got := daemon.Card(&c.m, c.mode, c.folders, c.recorded, c.system, c.term, c.cols)
			if want := strings.ReplaceAll(c.want, "\n", "\r\n"); c.want != "" && regexp.MustCompile("\x1b\\[[0-9;]*m").ReplaceAllString(got, "") != want {
				t.Errorf("card without colour:\n%s\nwant:\n%s", got, want)
			}
			if !strings.HasSuffix(got, "\r\n") || strings.Count(got, "\n") != strings.Count(got, "\r\n") || strings.Count(got, "\r") != strings.Count(got, "\r\n") {
				t.Errorf("card %q has a line that does not end \\r\\n", got)
			}
			for _, s := range c.has {
				if !strings.Contains(got, s) {
					t.Errorf("card %q lacks %q", got, s)
				}
			}
			for _, s := range c.hasNot {
				if strings.Contains(got, s) {
					t.Errorf("card %q holds %q", got, s)
				}
			}
		})
	}
}
