// Package bambutest is a Bambu Lab printer in LAN-Only Mode for tests: its MQTT broker
// and its FTP server, both with TLS, as far as the driver uses them. There is nothing
// real behind it.
package bambutest

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"math/big"
	"net"
	"net/textproto"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/eclipse/paho.mqtt.golang/packets"
)

// What a printer made by New has.
const (
	Serial     = "01P00A000000001"
	AccessCode = "s3cr3t42"

	// DeveloperModeOn and DeveloperModeOff are values of "fun".
	DeveloperModeOn  = "3EC18FFF9CFF"
	DeveloperModeOff = "3EC1AFFF9CFF"
)

// Command is what the printer was told to do.
type Command struct {
	Name string
	Body map[string]any
}

// Printer is the fake printer.
type Printer struct {
	IP                 string
	MQTTPort, FTPSPort int
	CertSHA256         string
	SPKISHA256         string

	tls *tls.Config

	mu       sync.Mutex
	status   map[string]any
	commands []Command
	files    map[string][]byte
	received int // bytes inside TLS
	signIns  int
	resumed  bool
	sessions map[*session]bool
	faults   Faults
}

// Faults are what the printer does wrong.
type Faults struct {
	// PassiveIP is the address that PASV gives in place of the printer's own, and
	// PassivePort the port.
	PassiveIP   string
	PassivePort int
	// RefuseProtection: PROT P is refused. PlainData: it is accepted, and the data is
	// expected without TLS.
	RefuseProtection, PlainData bool
	// DataCert is what the data connection shows in place of the printer's own.
	DataCert *tls.Certificate
	// Silent: commands are carried out and not answered.
	Silent bool
	// Refuse is an err_code for every command.
	Refuse int
}

// Certificate makes a self-signed certificate for a serial number, with a new key.
func Certificate(t testing.TB, serial string) tls.Certificate {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	c := &x509.Certificate{
		SerialNumber: big.NewInt(time.Now().UnixNano()), Subject: pkix.Name{CommonName: serial},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
	}
	der, err := x509.CreateCertificate(rand.Reader, c, c, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}
}

// New starts an idle printer at 127.0.0.1, with Developer Mode on.
func New(t testing.TB) *Printer { return NewAt(t, "127.0.0.1", 0, 0, Certificate(t, Serial)) }

// NewAt is New at an address, with a certificate.
func NewAt(t testing.TB, ip string, mqttPort, ftpsPort int, cert tls.Certificate) *Printer {
	t.Helper()
	leaf, err := x509.ParseCertificate(cert.Certificate[0])
	if err != nil {
		t.Fatal(err)
	}
	a, b := sha256.Sum256(leaf.Raw), sha256.Sum256(leaf.RawSubjectPublicKeyInfo)
	p := &Printer{
		IP: ip, CertSHA256: hex.EncodeToString(a[:]), SPKISHA256: hex.EncodeToString(b[:]),
		tls: &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12}, files: map[string][]byte{}, sessions: map[*session]bool{},
		status: map[string]any{
			"gcode_state": "IDLE", "stg_cur": -1, "print_error": 0, "hms": []any{}, "fun": DeveloperModeOn,
			"bed_temper": 21.5, "bed_target_temper": 0.0, "nozzle_temper": 22.0, "nozzle_target_temper": 0.0,
			"subtask_name": "", "gcode_file": "",
		},
	}
	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	serve := func(port int, handle func(*tls.Conn)) int {
		ln, err := (&net.ListenConfig{}).Listen(ctx, "tcp", fmt.Sprintf("%s:%d", ip, port))
		if err != nil {
			t.Fatal(err)
		}
		context.AfterFunc(ctx, func() { _ = ln.Close() })
		wg.Go(func() {
			for {
				c, err := ln.Accept()
				if err != nil {
					return
				}
				wg.Go(func() {
					defer func() { _ = c.Close() }()
					defer context.AfterFunc(ctx, func() { _ = c.Close() })()
					tc := tls.Server(c, p.tls)
					if tc.HandshakeContext(ctx) == nil {
						handle(tc)
					}
				})
			}
		})
		return ln.Addr().(*net.TCPAddr).Port
	}
	p.MQTTPort = serve(mqttPort, p.mqtt)
	p.FTPSPort = serve(ftpsPort, p.ftps)
	t.Cleanup(func() { cancel(); wg.Wait() })
	return p
}

// Fail sets what the printer does wrong from now on.
func (p *Printer) Fail(f Faults) { p.mu.Lock(); p.faults = f; p.mu.Unlock() }

func (p *Printer) fault() Faults { p.mu.Lock(); defer p.mu.Unlock(); return p.faults }

// Received is how many bytes came in inside TLS: what somebody could read who has the
// key of this printer's certificate.
func (p *Printer) Received() int { p.mu.Lock(); defer p.mu.Unlock(); return p.received }

// SignIns is how often the right access code came, over either protocol.
func (p *Printer) SignIns() int { p.mu.Lock(); defer p.mu.Unlock(); return p.signIns }

// DataResumed reports whether the last data connection resumed the session of the
// command connection.
func (p *Printer) DataResumed() bool { p.mu.Lock(); defer p.mu.Unlock(); return p.resumed }

// Commands are the commands so far, without the requests for the status.
func (p *Printer) Commands() []Command {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]Command(nil), p.commands...)
}

// Files are the files that were stored, by name. One that did not get here whole is
// there, too.
func (p *Printer) Files() map[string][]byte {
	p.mu.Lock()
	defer p.mu.Unlock()
	return maps.Clone(p.files)
}

// Set changes the status and reports the change.
func (p *Printer) Set(change map[string]any) {
	p.mu.Lock()
	maps.Copy(p.status, change)
	p.mu.Unlock()
	p.report(change, 1)
}

// Drop ends every MQTT connection.
func (p *Printer) Drop() {
	p.mu.Lock()
	defer p.mu.Unlock()
	for s := range p.sessions {
		_ = s.c.Close()
	}
}

func (p *Printer) report(fields map[string]any, kind int) {
	body := maps.Clone(fields)
	body["command"], body["msg"] = "push_status", kind
	p.publish(body)
}

func (p *Printer) publish(body map[string]any) {
	b, _ := json.Marshal(map[string]any{"print": body})
	p.mu.Lock()
	defer p.mu.Unlock()
	for s := range p.sessions {
		s.publish(b)
	}
}

// counted counts what was received.
type counted struct {
	net.Conn
	p *Printer
}

func (c counted) Read(b []byte) (int, error) {
	n, err := c.Conn.Read(b)
	c.p.mu.Lock()
	c.p.received += n
	c.p.mu.Unlock()
	return n, err
}

type session struct {
	c  net.Conn
	mu sync.Mutex
}

func (s *session) write(p packets.ControlPacket) { s.mu.Lock(); defer s.mu.Unlock(); _ = p.Write(s.c) }

func (s *session) publish(b []byte) {
	m := packets.NewControlPacket(packets.Publish).(*packets.PublishPacket)
	m.TopicName, m.Payload = "device/"+Serial+"/report", b
	s.write(m)
}

func (p *Printer) mqtt(tc *tls.Conn) {
	s := &session{c: tc}
	r := bufio.NewReader(counted{tc, p})
	defer func() { p.mu.Lock(); delete(p.sessions, s); p.mu.Unlock() }()
	signedIn := false
	for {
		cp, err := packets.ReadPacket(r)
		if err != nil {
			return
		}
		if c, ok := cp.(*packets.ConnectPacket); ok {
			ack := packets.NewControlPacket(packets.Connack).(*packets.ConnackPacket)
			if signedIn = c.Username == "bblp" && string(c.Password) == AccessCode; !signedIn {
				ack.ReturnCode = packets.ErrRefusedNotAuthorised
			} else {
				p.mu.Lock()
				p.signIns++
				p.mu.Unlock()
			}
			s.write(ack)
		}
		if !signedIn {
			return
		}
		switch m := cp.(type) {
		case *packets.SubscribePacket:
			ack := packets.NewControlPacket(packets.Suback).(*packets.SubackPacket)
			ack.MessageID, ack.ReturnCodes = m.MessageID, []byte{0}
			if len(m.Topics) != 1 || m.Topics[0] != "device/"+Serial+"/report" {
				ack.ReturnCodes[0] = 0x80
			}
			p.mu.Lock()
			p.sessions[s] = true
			p.mu.Unlock()
			s.write(ack)
		case *packets.PingreqPacket:
			s.write(packets.NewControlPacket(packets.Pingresp))
		case *packets.PublishPacket:
			if m.Qos == 1 {
				ack := packets.NewControlPacket(packets.Puback).(*packets.PubackPacket)
				ack.MessageID = m.MessageID
				s.write(ack)
			}
			if m.TopicName == "device/"+Serial+"/request" {
				p.request(m.Payload)
			} else {
				p.record("publish to "+m.TopicName, nil)
			}
		}
	}
}

func (p *Printer) record(name string, body map[string]any) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.commands = append(p.commands, Command{name, body})
}

func (p *Printer) request(b []byte) {
	var m map[string]map[string]any
	if json.Unmarshal(b, &m) != nil || len(m) != 1 {
		p.record("garbage", nil)
		return
	}
	if push := m["pushing"]; push["command"] == "pushall" {
		p.mu.Lock()
		all := maps.Clone(p.status)
		p.mu.Unlock()
		p.report(all, 0)
		return
	}
	body := m["print"]
	name, _ := body["command"].(string)
	p.record(name, body)
	f := p.fault()
	p.mu.Lock()
	off := p.status["fun"] == DeveloperModeOff
	p.mu.Unlock()
	answer := map[string]any{"command": name, "sequence_id": body["sequence_id"], "result": "success", "reason": ""}
	if off {
		f.Refuse = 84033543
	}
	if f.Refuse != 0 {
		answer["result"], answer["err_code"] = "failed", f.Refuse
	}
	if !f.Silent {
		p.publish(answer)
	}
	if f.Refuse != 0 {
		return
	}
	switch name {
	case "project_file":
		p.Set(map[string]any{"gcode_state": "RUNNING", "stg_cur": 0, "print_error": 0, "subtask_name": body["subtask_name"], "mc_percent": 3, "layer_num": 1, "total_layer_num": 20, "mc_remaining_time": 7})
	case "pause":
		p.Set(map[string]any{"gcode_state": "PAUSE"})
	case "resume":
		p.Set(map[string]any{"gcode_state": "RUNNING"})
	case "stop":
		p.Set(map[string]any{"gcode_state": "FAILED", "print_error": 0x0300400C})
	}
}

func (p *Printer) ftps(tc *tls.Conn) {
	t := textproto.NewConn(struct {
		io.Reader
		io.Writer
		io.Closer
	}{counted{tc, p}, tc, tc})
	say := func(format string, args ...any) { _ = t.PrintfLine(format, args...) }
	say("220 ready")
	user, signedIn, protected := "", false, false
	var data net.Listener
	defer func() {
		if data != nil {
			_ = data.Close()
		}
	}()
	for {
		line, err := t.ReadLine()
		if err != nil {
			return
		}
		verb, arg, _ := strings.Cut(line, " ")
		f := p.fault()
		switch {
		case verb == "USER":
			user = arg
			say("331 password")
		case verb == "PASS" && user == "bblp" && arg == AccessCode:
			signedIn = true
			p.mu.Lock()
			p.signIns++
			p.mu.Unlock()
			say("230 signed in")
		case verb == "QUIT":
			say("221 bye")
			return
		case !signedIn:
			say("530 no")
		case verb == "PBSZ", verb == "TYPE":
			say("200 fine")
		case verb == "PROT" && arg == "P" && !f.RefuseProtection:
			protected = true
			say("200 fine")
		case verb == "PASV" && protected:
			if data, err = (&net.ListenConfig{}).Listen(context.Background(), "tcp", p.IP+":0"); err != nil {
				return
			}
			ip, port := p.IP, data.Addr().(*net.TCPAddr).Port
			if f.PassiveIP != "" {
				ip, port = f.PassiveIP, f.PassivePort
			}
			say("227 Entering Passive Mode (%s,%d,%d)", strings.ReplaceAll(ip, ".", ","), port>>8, port&255)
		case verb == "STOR" && data != nil:
			say("150 go on")
			say("%s", p.store(data, arg, f))
		default:
			say("502 no")
		}
	}
}

func (p *Printer) store(ln net.Listener, name string, f Faults) string {
	_ = ln.(*net.TCPListener).SetDeadline(time.Now().Add(5 * time.Second))
	c, err := ln.Accept()
	if err != nil {
		return "425 no connection"
	}
	defer func() { _ = c.Close() }()
	var from io.Reader
	if f.PlainData {
		_, _ = io.WriteString(c, "go on\r\n")
		from = &notTLS{r: bufio.NewReader(c)}
	} else {
		cfg := p.tls
		if f.DataCert != nil {
			cfg = &tls.Config{Certificates: []tls.Certificate{*f.DataCert}, MinVersion: tls.VersionTLS12}
		}
		tc := tls.Server(c, cfg)
		if err := tc.HandshakeContext(context.Background()); err != nil {
			return "522 no TLS"
		}
		p.mu.Lock()
		p.resumed = tc.ConnectionState().DidResume
		p.mu.Unlock()
		from = tc
	}
	var got bytes.Buffer
	_, err = io.Copy(&got, from)
	p.mu.Lock()
	defer p.mu.Unlock()
	if got.Len() > 0 || err == nil && !f.PlainData {
		p.files[name] = got.Bytes()
	}
	if err != nil {
		return "426 broken"
	}
	return "226 stored"
}

// notTLS leaves out a TLS handshake: what else comes was sent in the clear.
type notTLS struct {
	r      *bufio.Reader
	opened bool
}

func (n *notTLS) Read(b []byte) (int, error) {
	if !n.opened {
		n.opened = true
		if first, err := n.r.Peek(1); err == nil && (first[0] == 22 || first[0] == 21) {
			_, _ = io.Copy(io.Discard, n.r)
			return 0, io.EOF
		}
	}
	return n.r.Read(b)
}
