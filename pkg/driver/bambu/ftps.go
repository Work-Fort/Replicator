package bambu

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/textproto"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/Work-Fort/Replicator/internal/domain"
)

// Limits of an upload.
const (
	ftpsAnswerTimeout = 30 * time.Second
	ftpsIdleTimeout   = time.Minute
	// The printer answers once it has written the whole file to its storage.
	ftpsDoneTimeout = 2 * time.Minute
)

var (
	errPlainData = errors.New("the printer does not encrypt the file transfer")
	errDataHost  = errors.New("the printer wants the file at another address than its own")

	pasvForm = regexp.MustCompile(`\((\d{1,3}),(\d{1,3}),(\d{1,3}),(\d{1,3}),(\d{1,3}),(\d{1,3})\)`)
	epsvForm = regexp.MustCompile(`\(\|\|\|(\d{1,5})\|\)`)
)

// transfer is the way of one file to the printer, over implicit FTPS.
type transfer struct {
	pin        pin
	accessCode string
	host       string // an IP address
	port       int
	timeout    time.Duration // of a connection
	// ready is asked before the access code is sent and before the file is made.
	// allowed is asked before each part of it after that.
	ready, allowed func() error
	// begun is called right before the printer is told to make the file.
	begun func()
}

// reply is an FTP answer that was not the one expected.
type reply struct{ code int }

func (r *reply) Error() string { return "the printer answered with FTP code " + strconv.Itoa(r.code) }

// control is the command connection.
type control struct {
	c *tls.Conn
	t *textproto.Conn
}

// expect reads an answer with a code that starts with want. Its text is dropped.
func (c *control) expect(want int, timeout time.Duration) (string, error) {
	_ = c.c.SetReadDeadline(time.Now().Add(timeout))
	code, text, err := c.t.ReadResponse(want)
	var pe *textproto.Error
	if errors.As(err, &pe) {
		return "", &reply{code}
	}
	return text, err
}

func (c *control) ask(want int, line string) (string, error) {
	_ = c.c.SetWriteDeadline(time.Now().Add(ftpsAnswerTimeout))
	if err := c.t.PrintfLine("%s", line); err != nil {
		return "", err
	}
	return c.expect(want, ftpsAnswerTimeout)
}

// run stores r as name. Both connections are verified on their own, before the access
// code goes over the first or a byte of the file over the second.
func (t *transfer) run(ctx context.Context, r io.Reader, name string) error {
	if err := checkPrintName(name); err != nil { // it becomes a line of the protocol
		return err
	}
	cfg := t.pin.tls()
	// Some printers want the session of the first connection on the second.
	cfg.ClientSessionCache = tls.NewLRUClientSessionCache(4)
	tc, err := dialTLS(ctx, t.host, t.port, t.timeout, cfg)
	if err != nil {
		return err
	}
	defer func() { _ = tc.Close() }()
	defer context.AfterFunc(ctx, func() { _ = tc.Close() })()
	c := &control{tc, textproto.NewConn(tc)}
	if _, err := c.expect(220, ftpsAnswerTimeout); err != nil {
		return err
	}
	if err := t.ready(); err != nil {
		return err
	}
	if _, err := c.ask(331, "USER "+userName); err != nil {
		return err
	}
	if _, err := c.ask(230, "PASS "+t.accessCode); err != nil {
		if r := (*reply)(nil); errors.As(err, &r) && r.code == 530 {
			return domain.ErrUnauthorized
		}
		return err
	}
	if _, err := c.ask(200, "PBSZ 0"); err != nil {
		return err
	}
	if _, err := c.ask(200, "PROT P"); err != nil {
		return fmt.Errorf("%w: %w", errPlainData, err)
	}
	if _, err := c.ask(200, "TYPE I"); err != nil {
		return err
	}
	addr, err := c.passive(tc.RemoteAddr())
	if err != nil {
		return err
	}
	raw, err := (&net.Dialer{Timeout: t.timeout}).DialContext(ctx, "tcp", addr)
	if err != nil {
		return err
	}
	defer func() { _ = raw.Close() }()
	defer context.AfterFunc(ctx, func() { _ = raw.Close() })()
	if err := t.ready(); err != nil {
		return err
	}
	t.begun()
	if _, err := c.ask(1, "STOR "+name); err != nil {
		return err
	}
	// The printer starts TLS there only once it has the command.
	data := tls.Client(raw, cfg)
	hctx, cancel := context.WithTimeout(ctx, t.timeout)
	err = data.HandshakeContext(hctx)
	cancel()
	if err != nil {
		if record := (tls.RecordHeaderError{}); errors.As(err, &record) {
			return errPlainData
		}
		return err
	}
	if err := t.copy(data, r); err != nil {
		return err
	}
	if err := data.Close(); err != nil {
		return err
	}
	if _, err := c.expect(2, ftpsDoneTimeout); err != nil {
		return err
	}
	_, _ = c.ask(221, "QUIT")
	return nil
}

func (t *transfer) copy(to net.Conn, r io.Reader) error {
	buf := make([]byte, 64<<10)
	for {
		n, err := r.Read(buf)
		if n > 0 {
			if err := t.allowed(); err != nil {
				return err
			}
			_ = to.SetWriteDeadline(time.Now().Add(ftpsIdleTimeout))
			if _, err := to.Write(buf[:n]); err != nil {
				return err
			}
		}
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
	}
}

// passive returns where the printer takes the file. That is never another host than
// the one the commands go to: the answer could send the file, or a connection from
// inside the network, anywhere.
func (c *control) passive(peer net.Addr) (string, error) {
	tcp, ok := peer.(*net.TCPAddr)
	if !ok {
		return "", errDataHost
	}
	port := 0
	if ip := tcp.IP.To4(); ip != nil {
		text, err := c.ask(227, "PASV")
		if err != nil {
			return "", err
		}
		m := pasvForm.FindStringSubmatch(text)
		if m == nil {
			return "", errDataHost
		}
		if !ip.Equal(net.ParseIP(strings.Join(m[1:5], "."))) {
			return "", errDataHost
		}
		hi, _ := strconv.Atoi(m[5])
		lo, _ := strconv.Atoi(m[6])
		if hi > 255 || lo > 255 {
			return "", errDataHost
		}
		port = hi<<8 | lo
	} else {
		// This answer has no address, only a port of the same host.
		text, err := c.ask(229, "EPSV")
		if err != nil {
			return "", err
		}
		m := epsvForm.FindStringSubmatch(text)
		if m == nil {
			return "", errDataHost
		}
		port, _ = strconv.Atoi(m[1])
	}
	if port < 1 || port > 65535 {
		return "", errDataHost
	}
	return (&net.TCPAddr{IP: tcp.IP, Zone: tcp.Zone, Port: port}).String(), nil
}
