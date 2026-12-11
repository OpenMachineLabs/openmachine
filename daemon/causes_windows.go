package daemon

import (
	"context"
	"encoding/xml"
	"errors"
	"log"
	"os"
	"strings"
	"sync"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Smart App Control's policy, which Code Integrity names in each file it blocks.
const smartAppControl = "{0283ac0f-fff1-49ae-ada1-8a933130cad6}"

var (
	wevtapi      = windows.NewLazySystemDLL("wevtapi.dll")
	evtSubscribe = wevtapi.NewProc("EvtSubscribe")
	evtNext      = wevtapi.NewProc("EvtNext")
	evtRender    = wevtapi.NewProc("EvtRender")
	evtClose     = wevtapi.NewProc("EvtClose")
)

// blocks knows which running session each process of a session's job belongs
// to, from the jobs' completion port, and keeps a process that exited for a
// while, as the event naming it comes after; and the last blocked-file line om
// said.
var blocks struct {
	sync.Mutex
	port     windows.Handle
	sessions map[uintptr]*blockTarget // by completion key
	pids     map[uint32]*blockPID
	next     uintptr
	last     string
}

// A blockTarget is a running session: its stderr, and the files it was told
// about.
type blockTarget struct {
	stderr *os.File
	told   map[string]bool
}

type blockPID struct {
	session *blockTarget
	exited  time.Time // zero while it runs
}

// exitedKept is how long a session's process that exited still counts as the
// session's, for an event that names it late.
const exitedKept = 30 * time.Second

// watchBlocks says which file Smart App Control or an App Control policy
// blocks, from the Code Integrity log's events 3077, which need no elevation.
func watchBlocks(ctx context.Context) {
	signal, err := windows.CreateEvent(nil, 0, 0, nil)
	if err != nil {
		log.Printf("native: blocked files: %v", err)
		return
	}
	defer windows.CloseHandle(signal)
	channel, _ := windows.UTF16PtrFromString("Microsoft-Windows-CodeIntegrity/Operational")
	query, _ := windows.UTF16PtrFromString("*[System[EventID=3077]]")
	const toFutureEvents = 1
	sub, _, err := evtSubscribe.Call(0, uintptr(signal), uintptr(unsafe.Pointer(channel)), uintptr(unsafe.Pointer(query)), 0, 0, 0, toFutureEvents)
	if sub == 0 {
		log.Printf("native: blocked files: subscribing to Code Integrity's events: %v", err)
		return
	}
	defer evtClose.Call(sub)
	go func() { <-ctx.Done(); windows.SetEvent(signal) }()
	for {
		windows.WaitForSingleObject(signal, windows.INFINITE)
		if ctx.Err() != nil {
			return
		}
		var events [16]uintptr
		var n uint32
		for {
			ok, _, err := evtNext.Call(sub, uintptr(len(events)), uintptr(unsafe.Pointer(&events[0])), 0, 0, uintptr(unsafe.Pointer(&n)))
			if ok == 0 {
				if !errors.Is(err, windows.ERROR_NO_MORE_ITEMS) {
					log.Printf("native: blocked files: %v", err)
				}
				break
			}
			for _, e := range events[:n] {
				if b, err := renderEvent(e); err != nil {
					log.Printf("native: blocked files: %v", err)
				} else {
					ReportBlock(b)
				}
				evtClose.Call(e)
			}
		}
	}
}

// renderEvent is an event's XML.
func renderEvent(e uintptr) ([]byte, error) {
	const asXML = 1
	var used, props uint32
	evtRender.Call(0, e, asXML, 0, 0, uintptr(unsafe.Pointer(&used)), uintptr(unsafe.Pointer(&props))) // only its size
	buf := make([]uint16, used/2+1)
	if ok, _, err := evtRender.Call(0, e, asXML, uintptr(len(buf)*2), uintptr(unsafe.Pointer(&buf[0])), uintptr(unsafe.Pointer(&used)), uintptr(unsafe.Pointer(&props))); ok == 0 {
		return nil, err
	}
	return []byte(windows.UTF16ToString(buf)), nil
}

// ReportBlock says which file one Code Integrity event 3077, given as its XML,
// names: once per file to the stderr of the session whose job holds the
// process that loaded or started it, and as the last one for om status. It
// skips Windows' own policies and other accounts' processes, which no agent of
// this account ran.
func ReportBlock(event []byte) {
	var e struct {
		System struct {
			Execution struct {
				PID uint32 `xml:"ProcessID,attr"`
			}
			Security struct {
				User string `xml:"UserID,attr"`
			}
		}
		Data []struct {
			Name  string `xml:"Name,attr"`
			Value string `xml:",chardata"`
		} `xml:"EventData>Data"`
	}
	if err := xml.Unmarshal(event, &e); err != nil {
		log.Printf("native: blocked files: %v", err)
		return
	}
	data := map[string]string{}
	for _, d := range e.Data {
		data[d.Name] = d.Value
	}
	me, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil || e.System.Security.User != me.User.Sid.String() {
		return
	}
	file := dosPath(data["File Name"])
	var line string
	switch {
	case strings.EqualFold(data["PolicyGUID"], smartAppControl):
		line = "Open Machine: Smart App Control blocked " + file + ". Someone at this PC can turn it off in Windows Security; Open Machine never does."
	case strings.HasPrefix(data["PolicyName"], "Microsoft Windows"):
		return
	default:
		line = "Open Machine: this PC's App Control policy blocked " + file + "; ask whoever manages this PC."
	}
	blocks.Lock()
	blocks.last = line
	var tell *os.File
	if p := blocks.pids[e.System.Execution.PID]; p != nil && !p.session.told[file] { // else in no session
		p.session.told[file], tell = true, p.session.stderr
	}
	blocks.Unlock()
	if tell != nil {
		// Not waiting on a client that reads no more; failing harmlessly once the session's stderr closes.
		go tell.WriteString(line + "\r\n")
	}
}

// LastBlock is the last blocked-file line om said, or "".
func LastBlock() string {
	blocks.Lock()
	defer blocks.Unlock()
	return blocks.last
}

// addStatus adds the last blocked-file line to the socket's status, as blocked, null
// before the first.
func addStatus(reply map[string]any) {
	if last := LastBlock(); last != "" {
		reply["blocked"] = last
	} else {
		reply["blocked"] = nil
	}
}

// watchSession sends blocked-file lines for the programs of job, a new
// session's, to stderr until the returned function runs, which a failed start
// also runs.
func watchSession(job windows.Handle, stderr *os.File) (func(), error) {
	blocks.Lock()
	defer blocks.Unlock()
	if blocks.port == 0 {
		port, err := windows.CreateIoCompletionPort(windows.InvalidHandle, 0, 0, 1)
		if err != nil {
			return nil, err
		}
		blocks.port, blocks.sessions, blocks.pids = port, map[uintptr]*blockTarget{}, map[uint32]*blockPID{}
		go readJobs(port)
	}
	self := windows.CurrentProcess()
	var w windows.Handle
	if err := windows.DuplicateHandle(self, windows.Handle(stderr.Fd()), self, &w, 0, false, windows.DUPLICATE_SAME_ACCESS); err != nil {
		return nil, err
	}
	blocks.next++
	key, t := blocks.next, &blockTarget{stderr: os.NewFile(uintptr(w), "stderr"), told: map[string]bool{}}
	port := struct {
		key  uintptr
		port windows.Handle
	}{key, blocks.port}
	if _, err := windows.SetInformationJobObject(job, windows.JobObjectAssociateCompletionPortInformation, uintptr(unsafe.Pointer(&port)), uint32(unsafe.Sizeof(port))); err != nil {
		t.stderr.Close()
		return nil, err
	}
	blocks.sessions[key] = t
	return func() {
		blocks.Lock()
		delete(blocks.sessions, key)
		for pid, p := range blocks.pids {
			if p.session == t {
				delete(blocks.pids, pid)
			}
		}
		blocks.Unlock()
		t.stderr.Close()
	}, nil
}

// readJobs records each process the sessions' jobs start and end.
func readJobs(port windows.Handle) {
	const newProcess, exitProcess, abnormalExit = 6, 7, 8
	for {
		var msg uint32
		var key uintptr
		var pid *windows.Overlapped // the process ID, for these messages
		if err := windows.GetQueuedCompletionStatus(port, &msg, &key, &pid, windows.INFINITE); err != nil {
			log.Printf("native: blocked files: %v", err)
			return
		}
		id := uint32(uintptr(unsafe.Pointer(pid)))
		now := time.Now()
		blocks.Lock()
		switch t := blocks.sessions[key]; {
		case t != nil && msg == newProcess:
			blocks.pids[id] = &blockPID{session: t}
		case t != nil && (msg == exitProcess || msg == abnormalExit) && blocks.pids[id] != nil && blocks.pids[id].session == t:
			blocks.pids[id].exited = now
		}
		for id, p := range blocks.pids {
			if !p.exited.IsZero() && now.Sub(p.exited) > exitedKept {
				delete(blocks.pids, id)
			}
		}
		blocks.Unlock()
	}
}

// dosPath is a path Code Integrity names, such as
// \Device\HarddiskVolume3\Users\me\a.exe, with its drive letter, or as it is
// when no drive is that volume.
func dosPath(nt string) string {
	for c := 'A'; c <= 'Z'; c++ {
		drive, _ := windows.UTF16PtrFromString(string(c) + ":")
		buf := make([]uint16, windows.MAX_PATH)
		if _, err := windows.QueryDosDevice(drive, &buf[0], uint32(len(buf))); err != nil {
			continue
		}
		if device := windows.UTF16ToString(buf); strings.HasPrefix(strings.ToLower(nt), strings.ToLower(device)+`\`) {
			return string(c) + ":" + nt[len(device):]
		}
	}
	return nt
}
