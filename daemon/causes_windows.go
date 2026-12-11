package daemon

import (
	"context"
	"encoding/xml"
	"errors"
	"log"
	"os"
	"strings"
	"sync"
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
	isInJob      = windows.NewLazySystemDLL("kernel32.dll").NewProc("IsProcessInJob")
)

// blocks are the sessions running now, each with its job and stderr, and the
// last blocked-file line om said.
var blocks struct {
	sync.Mutex
	live map[*blockTarget]struct{}
	last string
}

// A blockTarget is a running session: its job, which every program it starts
// stays in, its stderr, and the files it was told about.
type blockTarget struct {
	job    windows.Handle
	stderr *os.File
	told   map[string]bool
}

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
// process that loaded or started it, and as the last one for om status; a
// process that has exited is in no session, as a job's completion port did
// not report a session's later processes. It skips Windows' own policies and
// other accounts' processes, which no agent of this account ran.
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
	p, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, e.System.Execution.PID)
	blocks.Lock()
	blocks.last = line
	var tell *os.File
	if err == nil { // else it is gone: in no session
		defer windows.CloseHandle(p)
		for t := range blocks.live {
			var in int32
			if ok, _, _ := isInJob.Call(uintptr(p), uintptr(t.job), uintptr(unsafe.Pointer(&in))); ok != 0 && in != 0 {
				if !t.told[file] {
					t.told[file], tell = true, t.stderr
				}
				break
			}
		}
	}
	blocks.Unlock()
	if tell != nil {
		// A goroutine, so a client that stops reading cannot block the event reader; after the session ends the write fails harmlessly.
		go tell.WriteString(line + "\r\n")
	}
}

// LastBlock is the last blocked-file line om said, or "".
func LastBlock() string {
	blocks.Lock()
	defer blocks.Unlock()
	return blocks.last
}

// addStatus sets the socket status's blocked to the last blocked-file line, or
// null before the first.
func addStatus(reply map[string]any) {
	if last := LastBlock(); last != "" {
		reply["blocked"] = last
	} else {
		reply["blocked"] = nil
	}
}

// watchSession sends blocked-file lines for the programs in job to stderr
// until the returned function runs; it keeps its own handles to both.
func watchSession(job windows.Handle, stderr *os.File) (func(), error) {
	self := windows.CurrentProcess()
	var j, w windows.Handle
	if err := windows.DuplicateHandle(self, job, self, &j, 0, false, windows.DUPLICATE_SAME_ACCESS); err != nil {
		return nil, err
	}
	if err := windows.DuplicateHandle(self, windows.Handle(stderr.Fd()), self, &w, 0, false, windows.DUPLICATE_SAME_ACCESS); err != nil {
		windows.CloseHandle(j)
		return nil, err
	}
	t := &blockTarget{job: j, stderr: os.NewFile(uintptr(w), "stderr"), told: map[string]bool{}}
	blocks.Lock()
	if blocks.live == nil {
		blocks.live = map[*blockTarget]struct{}{}
	}
	blocks.live[t] = struct{}{}
	blocks.Unlock()
	return func() {
		blocks.Lock()
		delete(blocks.live, t)
		blocks.Unlock()
		windows.CloseHandle(t.job)
		t.stderr.Close()
	}, nil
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
