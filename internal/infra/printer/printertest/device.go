package printertest

import (
	"bytes"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"
	"time"
)

// Device is the rest of a printer at 127.0.0.1: it says who it is when asked over
// UDP, and answers GET /system/info to who has the access code.
type Device struct {
	DiscoveryPort, HTTPPort int

	mu           sync.Mutex
	serial, info string
	code         string
	silent       bool
	delay        time.Duration
	handler      http.HandlerFunc
	tokens       []string
	asked        int
	now, most    int
	leaked       bool
}

// NewDevice starts a device with SerialNumber and AccessCode.
func NewDevice(t testing.TB) *Device {
	t.Helper()
	d := &Device{serial: SerialNumber, info: SerialNumber, code: AccessCode}
	pc, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pc.Close() })
	go d.discovery(pc)
	srv := httptest.NewServer(http.HandlerFunc(d.systemInfo))
	t.Cleanup(srv.Close)
	d.DiscoveryPort, d.HTTPPort = pc.LocalAddr().(*net.UDPAddr).Port, srv.Listener.Addr().(*net.TCPAddr).Port
	return d
}

func (d *Device) discovery(pc *net.UDPConn) {
	buf := make([]byte, 2048)
	for {
		n, from, err := pc.ReadFrom(buf)
		if err != nil {
			return
		}
		d.mu.Lock()
		d.asked++
		d.leaked = d.leaked || d.code != "" && bytes.Contains(buf[:n], []byte(d.code))
		serial, silent := d.serial, d.silent
		d.mu.Unlock()
		if !silent {
			_, _ = pc.WriteTo(fmt.Appendf(nil, `{"id":0,"result":{"host_name":"CC2","sn":%q,"token_status":1,"lan_status":1}}`, serial), from)
		}
	}
}

func (d *Device) systemInfo(w http.ResponseWriter, r *http.Request) {
	d.mu.Lock()
	token := r.Header.Get("X-Token")
	d.tokens = append(d.tokens, token)
	d.now++
	d.most = max(d.most, d.now)
	info, code, delay, h := d.info, d.code, d.delay, d.handler
	d.mu.Unlock()
	time.Sleep(delay)
	defer func() { d.mu.Lock(); d.now--; d.mu.Unlock() }()
	switch {
	case h != nil:
		h(w, r)
	case token != code && code != "":
		w.WriteHeader(http.StatusUnauthorized)
	default:
		_, _ = fmt.Fprintf(w, `{"error_code":0,"system_info":{"sn":%q}}`, info)
	}
}

func (d *Device) set(f func()) { d.mu.Lock(); f(); d.mu.Unlock() }

// SetSerial changes the serial number given over UDP, and that of /system/info.
func (d *Device) SetSerial(udp, http string) { d.set(func() { d.serial, d.info = udp, http }) }

// SetAccessCode changes the access code; "" takes any.
func (d *Device) SetAccessCode(code string) { d.set(func() { d.code = code }) }

// SetSilent has the device answer nothing over UDP, like one that is off.
func (d *Device) SetSilent(silent bool) { d.set(func() { d.silent = silent }) }

// SetDelay makes every /system/info take that long.
func (d *Device) SetDelay(t time.Duration) { d.set(func() { d.delay = t }) }

// SetHandler answers /system/info in place of the device, nil: not any more.
func (d *Device) SetHandler(h http.HandlerFunc) { d.set(func() { d.handler = h }) }

// Tokens are the access codes that /system/info was sent, in order.
func (d *Device) Tokens() []string { d.mu.Lock(); defer d.mu.Unlock(); return slices.Clone(d.tokens) }

// Asked is how often it was asked over UDP who it is.
func (d *Device) Asked() int { d.mu.Lock(); defer d.mu.Unlock(); return d.asked }

// Most is how many requests there were at the same time at most.
func (d *Device) Most() int { d.mu.Lock(); defer d.mu.Unlock(); return d.most }

// Leaked reports whether an access code came over UDP.
func (d *Device) Leaked() bool { d.mu.Lock(); defer d.mu.Unlock(); return d.leaked }
