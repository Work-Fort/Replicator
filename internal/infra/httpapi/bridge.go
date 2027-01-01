package httpapi

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"time"

	replicatorv1 "github.com/Work-Fort/Proto/gen/go/workfort/replicator/v1"
	"github.com/gorilla/websocket"
	"google.golang.org/protobuf/encoding/protojson"

	"github.com/Work-Fort/Replicator/internal/domain"
	"github.com/Work-Fort/Replicator/internal/service"
)

// BridgePath is the WebSocket that Scope Desktop connects a user's printer to
// (workfort.replicator.v1, bridge.proto).
const BridgePath = "/v1/bridge"

// Bridge takes the bridges' connections. It decides who may bridge what.
type Bridge interface {
	Check(ctx context.Context, c domain.Caller) error
	Open(ctx context.Context, c domain.Caller, in service.BridgeHello) (*service.BridgeSession, error)
}

// Limits of a bridge's connection.
const (
	maxBridgeFrame     = 64 << 10
	bridgeHelloTimeout = 10 * time.Second
	bridgeWriteTimeout = 10 * time.Second
	// A bridge is pinged that often, and is gone once nothing was heard of it, not
	// even the answer to a ping, for so long.
	bridgePing = 20 * time.Second
	bridgeIdle = 60 * time.Second
)

// closeBridgeReplaced is the close code for a connection that another one of the
// same owner has taken the place of. A bridge that gets it does not reconnect by
// itself, or the two would take turns.
const closeBridgeReplaced = 4409

var bridgeUpgrader = websocket.Upgrader{
	HandshakeTimeout: bridgeWriteTimeout,
	// A page cannot send the Authorization header that a bridge needs, and no cookie
	// counts, so there is nothing for a page of another origin to abuse.
	CheckOrigin: func(*http.Request) bool { return true },
}

// handleBridge serves BridgePath. WithAccess has verified the bearer token.
func handleBridge(b Bridge) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		noStore(w)
		caller := callerOf(r.Context())
		if err := b.Check(r.Context(), caller); err != nil {
			writeProblem(w, err)
			return
		}
		if !websocket.IsWebSocketUpgrade(r) {
			writeProblem(w, domain.BadRequestf("this address is for a WebSocket"))
			return
		}
		ws, err := bridgeUpgrader.Upgrade(w, r, nil)
		if err != nil {
			return // it is answered
		}
		defer func() { _ = ws.Close() }()
		ws.SetReadLimit(maxBridgeFrame)
		c := &bridgeConn{ws: ws, acks: make(chan struct{}, 8)}
		code, reason := c.serve(r.Context(), b, caller, r.Host)
		_ = ws.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(code, reason), time.Now().Add(bridgeWriteTimeout))
	}
}

type bridgeConn struct {
	ws   *websocket.Conn
	acks chan struct{} // heartbeats to answer
}

// ended is err, which ended the connection, without its text: that has the address
// of the other side, or the words it closed the connection with.
func ended(err error) error {
	if errors.Is(err, websocket.ErrReadLimit) {
		return websocket.ErrReadLimit
	}
	return service.ErrBridgeClosed
}

// read returns the next frame.
func (c *bridgeConn) read(wait time.Duration) (*replicatorv1.BridgeClientFrame, error) {
	_ = c.ws.SetReadDeadline(time.Now().Add(wait))
	kind, b, err := c.ws.ReadMessage()
	if err != nil {
		return nil, ended(err)
	}
	if kind != websocket.TextMessage {
		return nil, errBadFrame
	}
	return decodeBridgeFrame(b)
}

func (c *bridgeConn) write(f *replicatorv1.BridgeServerFrame) error {
	b, err := protojson.MarshalOptions{UseProtoNames: true}.Marshal(f)
	if err != nil {
		return err
	}
	_ = c.ws.SetWriteDeadline(time.Now().Add(bridgeWriteTimeout))
	if err := c.ws.WriteMessage(websocket.TextMessage, b); err != nil {
		return ended(err)
	}
	return nil
}

// serve runs the connection to its end, and returns what to close it with.
func (c *bridgeConn) serve(ctx context.Context, b Bridge, caller domain.Caller, host string) (code int, reason string) {
	first, err := c.read(bridgeHelloTimeout)
	if err != nil {
		return closeOf(err)
	}
	if first.GetHello() == nil {
		return closeOf(errBadFrame)
	}
	hello, err := helloFromProto(first.GetHello())
	if err != nil {
		return closeOf(err)
	}
	hello.Host = host
	s, err := b.Open(ctx, caller, hello)
	if err != nil {
		return closeOf(err)
	}
	if err := c.write(&replicatorv1.BridgeServerFrame{Payload: &replicatorv1.BridgeServerFrame_Welcome{Welcome: &replicatorv1.BridgeWelcome{
		WsSessionId: s.ID, PrinterId: hello.ID, ConnectionGeneration: s.ConnectionGeneration,
	}}}); err != nil {
		s.Close(service.ErrBridgeClosed)
		return closeOf(err)
	}
	c.ws.SetPongHandler(func(string) error { return c.ws.SetReadDeadline(time.Now().Add(bridgeIdle)) })
	written := make(chan struct{})
	go func() {
		defer close(written)
		c.writeAll(s)
		_ = c.ws.SetReadDeadline(time.Now()) // ends the reading
	}()
	err = c.readAll(s)
	s.Close(err) // the first reason counts
	<-written
	return closeOf(s.Err())
}

// writeAll writes what goes to the bridge until the session ends. Commands come
// before anything else, and an emergency stop is the first of them.
func (c *bridgeConn) writeAll(s *service.BridgeSession) {
	ping := time.NewTicker(bridgePing)
	defer ping.Stop()
	for {
		var err error
		if cmd := s.Take(); cmd != nil {
			err = c.write(commandToProto(cmd))
		} else {
			select {
			case <-s.Done():
				return
			case <-s.Wake():
			case <-c.acks:
				err = c.write(&replicatorv1.BridgeServerFrame{Payload: &replicatorv1.BridgeServerFrame_HeartbeatAck{HeartbeatAck: &replicatorv1.BridgeHeartbeatAck{}}})
			case <-ping.C:
				err = c.ws.WriteControl(websocket.PingMessage, nil, time.Now().Add(bridgeWriteTimeout))
			}
		}
		if err != nil {
			s.Close(service.ErrBridgeClosed)
			return
		}
	}
}

// readAll hands what the bridge says to the session, until either ends.
func (c *bridgeConn) readAll(s *service.BridgeSession) error {
	for {
		f, err := c.read(bridgeIdle)
		if err != nil {
			return err
		}
		switch p := f.GetPayload().(type) {
		case *replicatorv1.BridgeClientFrame_LinkUpdate:
			u, perr := linkUpdateFromProto(p.LinkUpdate)
			if err = perr; err == nil {
				err = s.Update(u)
			}
		case *replicatorv1.BridgeClientFrame_Telemetry:
			r, perr := reportFromProto(p.Telemetry)
			if err = perr; err == nil {
				err = s.Observe(p.Telemetry.GetLocalLinkGen(), r)
			}
		case *replicatorv1.BridgeClientFrame_CommandReply:
			r, perr := replyFromProto(p.CommandReply)
			if err = perr; err == nil {
				s.Reply(r)
			}
		case *replicatorv1.BridgeClientFrame_Heartbeat:
			select {
			case c.acks <- struct{}{}:
			case <-s.Done():
			}
		default: // a second hello
			err = errBadFrame
		}
		if err != nil {
			return err
		}
	}
}

// closeOf is the close code and reason for why a connection ends. The reason is a
// fixed code, never the text of an error.
func closeOf(err error) (code int, reason string) {
	switch {
	case errors.Is(err, errBadFrame), errors.Is(err, service.ErrBridgeProtocol), errors.Is(err, domain.ErrInvalidInput):
		return websocket.ClosePolicyViolation, "bad_frame"
	case errors.Is(err, domain.ErrAccessDenied):
		return websocket.ClosePolicyViolation, "access_denied"
	case errors.Is(err, websocket.ErrReadLimit):
		return websocket.CloseMessageTooBig, "too_large"
	case errors.Is(err, service.ErrBridgeReplaced):
		return closeBridgeReplaced, "replaced"
	case errors.Is(err, service.ErrBridgeShutdown):
		return websocket.CloseGoingAway, "shutdown"
	case errors.Is(err, service.ErrBridgeClosed):
		return websocket.CloseNormalClosure, ""
	}
	slog.Error("connecting a bridge failed", "error", err) // the store
	return websocket.CloseTryAgainLater, "try_again_later"
}
