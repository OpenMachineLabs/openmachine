package daemon

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"strings"
	"time"
)

// daemonConn is a connection to the local daemon, which can half-close.
type daemonConn interface {
	net.Conn
	CloseWrite() error
}

// Ask sends the daemon whose state is in dir one request line and returns its
// one-line reply.
func Ask(dir, request string) ([]byte, error) {
	c, err := dialDaemon(dir)
	if err != nil {
		return nil, err
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(5 * time.Second))
	if _, err := fmt.Fprintln(c, request); err != nil {
		return nil, err
	}
	return bufio.NewReader(c).ReadBytes('\n')
}

// Proxy is the ProxyCommand: it asks the local daemon, over its owner-only
// socket, for an SSH stream to host and copies it between stdin and stdout.
// It starts no network node of its own; stdout carries SSH bytes only. Before
// ssh's bytes it tells the target which app ran ssh,
// in a line an older target's SSH server skips.
func Proxy(state, host string, stdin io.Reader, stdout io.Writer) error {
	c, err := dialDaemon(state)
	if err != nil {
		return err
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(40 * time.Second))
	if _, err := fmt.Fprintf(c, "dial %s\n", host); err != nil {
		return err
	}
	r := bufio.NewReader(c)
	line, err := r.ReadString('\n')
	if reason, failed := strings.CutPrefix(line, "error "); failed {
		return errors.New(strings.TrimSpace(reason))
	}
	if err != nil || line != "ok\n" {
		return errors.New("the Open Machine Code service did not answer")
	}
	if _, err := fmt.Fprintf(c, "OM-APP %s\r\n", App(os.Getppid(), Process)); err != nil {
		return err
	}
	c.SetDeadline(time.Time{})
	go func() {
		io.Copy(c, stdin)
		c.CloseWrite()
	}()
	_, err = io.Copy(stdout, r)
	return err
}
