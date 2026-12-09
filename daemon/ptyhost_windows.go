package daemon

import (
	"bufio"
	"flag"
	"fmt"
	"io"
	"os"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// procThreadAttributeJobList is PROC_THREAD_ATTRIBUTE_JOB_LIST.
const procThreadAttributeJobList = 0x2000d

// PtyHost is om pty-host, which holds a terminal's pseudo console for the
// daemon. The daemon starts it with the session's environment and five
// handles: the terminal's input and output, a control pipe, the session's
// job and Core's control handle. It starts Core, args, in a new pseudo
// console and in the job, copies the input to the console and the console to
// the output, and reads control lines: "resize C R", and "shell H", the
// shell's handle. When control closes it ends the shell with exit code 129,
// or the job before "shell" came; once the job has no process it closes the
// console, still reading its output, and exits.
func PtyHost(args []string) int {
	flags := flag.NewFlagSet("pty-host", flag.ContinueOnError)
	cols := flags.Uint("cols", 80, "the terminal's columns")
	rows := flags.Uint("rows", 24, "the terminal's rows")
	var h [5]*uint64
	for i, name := range []string{"in", "out", "control", "job", "core"} {
		h[i] = flags.Uint64(name, 0, "an inherited handle")
	}
	if flags.Parse(args) != nil || flags.NArg() == 0 {
		return 2
	}
	in, out, control := os.NewFile(uintptr(*h[0]), "in"), os.NewFile(uintptr(*h[1]), "out"), os.NewFile(uintptr(*h[2]), "control")
	job, core := windows.Handle(*h[3]), windows.Handle(*h[4])
	console, input, output, err := startConsole(flags.Args(), size(*cols, *rows), job, core)
	if err != nil {
		// Core never ran: tell the daemon so on Core's control pipe.
		fmt.Fprintf(os.NewFile(uintptr(core), "core"), `{"status":"denied","error":{"code":"launcher_unavailable","message":%q,"effect":"known_no_effect"}}`+"\n",
			"Core's access launcher could not start: "+err.Error())
		return 1
	}
	go io.Copy(input, in)
	drained := make(chan struct{})
	go func() {
		defer close(drained)
		buf := make([]byte, 32<<10)
		for gone := false; ; {
			n, err := output.Read(buf)
			if n > 0 && !gone {
				_, werr := out.Write(buf[:n])
				gone = werr != nil // the daemon closed the terminal: discard
			}
			if err != nil {
				out.Close()
				return
			}
		}
	}()
	go func() {
		var shell, cols, rows uint64
		for lines := bufio.NewScanner(control); lines.Scan(); {
			if _, err := fmt.Sscanf(lines.Text(), "resize %d %d", &cols, &rows); err == nil {
				windows.ResizePseudoConsole(console, size(uint(cols), uint(rows)))
			} else if _, err := fmt.Sscanf(lines.Text(), "shell %d", &shell); err != nil {
				shell = 0
			}
		}
		// The daemon closed the terminal, or went.
		if shell != 0 {
			windows.TerminateProcess(windows.Handle(shell), 129)
		} else {
			windows.TerminateJobObject(job, 129)
		}
	}()
	for active(job) {
		time.Sleep(100 * time.Millisecond)
	}
	windows.ClosePseudoConsole(console)
	<-drained
	return 0
}

// startConsole creates a pseudo console of size and starts argv in it and in
// job, with core its one inherited handle and null standard handles, so it
// gets the console rather than this process's handles. It returns the
// console and the pipes to its input and from its output.
func startConsole(argv []string, size windows.Coord, job, core windows.Handle) (windows.Handle, *os.File, *os.File, error) {
	defer windows.CloseHandle(core) // Core holds the only other copy
	var consoleIn, input, output, consoleOut, console windows.Handle
	if err := windows.CreatePipe(&consoleIn, &input, nil, 0); err != nil {
		return 0, nil, nil, err
	}
	if err := windows.CreatePipe(&output, &consoleOut, nil, 0); err != nil {
		return 0, nil, nil, err
	}
	err := windows.CreatePseudoConsole(size, consoleIn, consoleOut, 0, &console)
	windows.CloseHandle(consoleIn)
	windows.CloseHandle(consoleOut)
	if err != nil {
		return 0, nil, nil, err
	}
	attrs, err := windows.NewProcThreadAttributeList(3)
	if err != nil {
		return 0, nil, nil, err
	}
	defer attrs.Delete()
	attrs.Update(windows.PROC_THREAD_ATTRIBUTE_PSEUDOCONSOLE, *(*unsafe.Pointer)(unsafe.Pointer(&console)), unsafe.Sizeof(console))
	attrs.Update(procThreadAttributeJobList, unsafe.Pointer(&job), unsafe.Sizeof(job))
	attrs.Update(windows.PROC_THREAD_ATTRIBUTE_HANDLE_LIST, unsafe.Pointer(&core), unsafe.Sizeof(core))
	si := windows.StartupInfoEx{ProcThreadAttributeList: attrs.List()}
	si.Cb, si.Flags = uint32(unsafe.Sizeof(si)), windows.STARTF_USESTDHANDLES
	line, err := windows.UTF16PtrFromString(windows.ComposeCommandLine(argv))
	if err != nil {
		return 0, nil, nil, err
	}
	var pi windows.ProcessInformation
	if err := windows.CreateProcess(nil, line, nil, nil, true, windows.EXTENDED_STARTUPINFO_PRESENT, nil, nil, &si.StartupInfo, &pi); err != nil {
		windows.ClosePseudoConsole(console)
		return 0, nil, nil, err
	}
	windows.CloseHandle(pi.Thread)
	windows.CloseHandle(pi.Process)
	return console, os.NewFile(uintptr(input), "console"), os.NewFile(uintptr(output), "console"), nil
}

// size is a console size of cols and rows, 80 by 24 for a size a client left out.
func size(cols, rows uint) windows.Coord {
	if cols == 0 || rows == 0 {
		cols, rows = 80, 24
	}
	return windows.Coord{X: int16(min(cols, 32767)), Y: int16(min(rows, 32767))}
}

// active reports whether job has a process.
func active(job windows.Handle) bool {
	var info struct {
		times                                 [4]int64
		pageFaults, total, active, terminated uint32
	}
	err := windows.QueryInformationJobObject(job, windows.JobObjectBasicAccountingInformation, uintptr(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info)), nil)
	return err == nil && info.active > 0
}
