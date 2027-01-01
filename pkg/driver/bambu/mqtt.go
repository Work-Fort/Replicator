package bambu

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"net"
	"strconv"
	"sync"
	"time"

	"github.com/eclipse/paho.mqtt.golang/packets"

	"github.com/Work-Fort/Replicator/internal/domain"
	"github.com/Work-Fort/Replicator/pkg/driver"
)

// Limits of an MQTT connection.
const (
	mqttKeepalive    = 30 * time.Second
	mqttWriteTimeout = 10 * time.Second
)

const userName = "bblp"

// session is one MQTT connection to the printer. It subscribes to the printer's
// reports, and can publish only what this file has a method for.
//
// It writes each packet itself, instead of leaving that to an MQTT client: only so is
// it known for a command whether a write has begun.
type session struct {
	c      net.Conn
	r      *bufio.Reader
	serial string

	wmu sync.Mutex // one packet is written at a time
	id  uint16     // of the last packet that needed one

	mu      sync.Mutex
	seq     int64
	waiting map[string]*Pending // by sequence_id
	over    bool
}

// openSession signs in and subscribes. c has the verified printer at its other end.
func openSession(ctx context.Context, c *tls.Conn, serial, clientID, accessCode string) (_ *session, err error) {
	stop := context.AfterFunc(ctx, func() { _ = c.Close() })
	defer func() {
		if !stop() && err != nil {
			err = context.Cause(ctx)
		}
		if err != nil {
			_ = c.Close()
		}
	}()
	// So that no answer of ours is taken for that to another program.
	n, err := rand.Int(rand.Reader, big.NewInt(1_000_000_000))
	if err != nil {
		return nil, err
	}
	s := &session{c: c, r: bufio.NewReader(c), serial: serial, waiting: map[string]*Pending{}, seq: 1_000_000_000 + n.Int64()}
	_ = c.SetReadDeadline(time.Now().Add(DefaultConnectTimeout))
	hello := packets.NewControlPacket(packets.Connect).(*packets.ConnectPacket)
	hello.ProtocolName, hello.ProtocolVersion, hello.CleanSession = "MQTT", 4, true
	hello.Keepalive, hello.ClientIdentifier = uint16(mqttKeepalive/time.Second), clientID
	hello.UsernameFlag, hello.Username, hello.PasswordFlag, hello.Password = true, userName, true, []byte(accessCode)
	if err := s.write(hello); err != nil {
		return nil, err
	}
	p, err := packets.ReadPacket(s.r)
	if err != nil {
		return nil, err
	}
	ack, ok := p.(*packets.ConnackPacket)
	switch {
	case !ok:
		return nil, errors.New("bambu: the printer does not speak MQTT")
	case ack.ReturnCode == packets.ErrRefusedBadUsernameOrPassword, ack.ReturnCode == packets.ErrRefusedNotAuthorised:
		return nil, domain.ErrUnauthorized
	case ack.ReturnCode != packets.Accepted:
		return nil, fmt.Errorf("bambu: the printer refused the connection with code %d", ack.ReturnCode)
	}
	sub := packets.NewControlPacket(packets.Subscribe).(*packets.SubscribePacket)
	sub.Topics, sub.Qoss = []string{"device/" + serial + "/report"}, []byte{0}
	sub.Qos, sub.MessageID = 1, 1
	s.id = 1
	if err := s.write(sub); err != nil {
		return nil, err
	}
	for {
		p, err := packets.ReadPacket(s.r)
		if err != nil {
			return nil, err
		}
		if ack, ok := p.(*packets.SubackPacket); ok {
			if len(ack.ReturnCodes) != 1 || ack.ReturnCodes[0] > 2 {
				return nil, errors.New("bambu: the printer does not give its status")
			}
			return s, nil
		}
	}
}

// write writes one packet at once. A caller other than openSession holds wmu.
func (s *session) write(p packets.ControlPacket) error {
	_ = s.c.SetWriteDeadline(time.Now().Add(mqttWriteTimeout))
	return p.Write(s.c)
}

// read returns the next report. Other packets are dealt with here.
func (s *session) read() ([]byte, error) {
	for {
		_ = s.c.SetReadDeadline(time.Now().Add(2 * mqttKeepalive)) // it answers pings in between
		p, err := packets.ReadPacket(s.r)
		if err != nil {
			return nil, err
		}
		if m, ok := p.(*packets.PublishPacket); ok {
			if m.Qos == 1 {
				ack := packets.NewControlPacket(packets.Puback).(*packets.PubackPacket)
				ack.MessageID = m.MessageID
				s.wmu.Lock()
				err = s.write(ack)
				s.wmu.Unlock()
			}
			return m.Payload, err
		}
	}
}

func (s *session) ping() error {
	s.wmu.Lock()
	defer s.wmu.Unlock()
	return s.write(packets.NewControlPacket(packets.Pingreq))
}

// request is a publish to the printer. The caller holds wmu.
func (s *session) request(section string, qos byte, body map[string]any) error {
	b, err := json.Marshal(map[string]any{section: body})
	if err != nil {
		return err
	}
	m := packets.NewControlPacket(packets.Publish).(*packets.PublishPacket)
	m.TopicName, m.Payload, m.Qos = "device/"+s.serial+"/request", b, qos
	if qos > 0 {
		if s.id++; s.id == 0 {
			s.id = 1
		}
		m.MessageID = s.id
	}
	return s.write(m)
}

func (s *session) nextSeq() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.seq++
	return strconv.FormatInt(s.seq, 10)
}

// pushAll asks for the full status. It changes nothing on the printer.
func (s *session) pushAll() error {
	seq := s.nextSeq()
	s.wmu.Lock()
	defer s.wmu.Unlock()
	return s.request("pushing", 0, map[string]any{"sequence_id": seq, "command": "pushall", "version": 1, "push_target": 1})
}

// verb is one of the four commands there are.
type verb string

const (
	verbStart  verb = "project_file"
	verbPause  verb = "pause"
	verbResume verb = "resume"
	verbStop   verb = "stop"
)

// send writes a command, unless gate fails right before. Once the write has begun,
// an error of it is ErrUnknown.
func (s *session) send(v verb, params map[string]any, gate func() error) (*Pending, error) {
	p := &Pending{verb: v, done: make(chan struct{})}
	body := map[string]any{"sequence_id": s.nextSeq(), "command": string(v), "param": ""}
	for k, x := range params {
		body[k] = x
	}
	seq := body["sequence_id"].(string)

	s.wmu.Lock()
	defer s.wmu.Unlock()
	if err := gate(); err != nil {
		return nil, err
	}
	s.mu.Lock()
	if s.over {
		s.mu.Unlock()
		return nil, disconnected()
	}
	s.waiting[seq] = p
	s.mu.Unlock()
	if err := s.request("print", 1, body); err != nil {
		s.mu.Lock()
		delete(s.waiting, seq)
		s.mu.Unlock()
		_ = s.c.Close() // the rest of a packet may be missing
		return nil, fmt.Errorf("%w: %w", driver.ErrUnknown, err)
	}
	return p, nil
}

// ours reports whether a answers a command of this connection.
func (s *session) ours(a commandAnswer) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	p := s.waiting[a.SequenceID]
	return p != nil && string(p.verb) == a.Command
}

// answer ends the command that a report answers.
func (s *session) answer(a commandAnswer, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if p := s.waiting[a.SequenceID]; p != nil && string(p.verb) == a.Command {
		delete(s.waiting, a.SequenceID)
		p.end(err)
	}
}

// close ends the connection. What was not answered is not known from then on.
func (s *session) close(why error) {
	_ = s.c.Close()
	s.mu.Lock()
	defer s.mu.Unlock()
	s.over = true
	for seq, p := range s.waiting {
		delete(s.waiting, seq)
		p.end(fmt.Errorf("%w: %w", driver.ErrUnknown, why))
	}
}

// Pending is a command that was written. Commands leave in the order of the calls
// that gave them.
type Pending struct {
	verb verb
	done chan struct{}
	err  error
}

func (p *Pending) end(err error) {
	p.err = err
	close(p.done)
}

// Wait returns what became of the command: nil, driver.ErrRefused or
// driver.ErrUnknown. That is the outcome, too, when ctx is done first.
func (p *Pending) Wait(ctx context.Context) error {
	select {
	case <-p.done:
		return p.err
	case <-ctx.Done():
	}
	select {
	case <-p.done: // it ended just now
		return p.err
	default:
		return fmt.Errorf("%w: %w", driver.ErrUnknown, ctx.Err())
	}
}
