package printer

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/big"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Work-Fort/Replicator/internal/domain"

	mqtt "github.com/eclipse/paho.mqtt.golang"
	"github.com/eclipse/paho.mqtt.golang/packets"
)

// Defaults, from elegoo-link unless noted (see PROTOCOL.md).
const (
	DefaultMQTTPort            = 1883             // ElegooCC2MqttProtocol::processConnectionUrl
	DefaultHTTPPort            = 80               // /system/info, /upload, /download
	DefaultConnectTimeout      = 5 * time.Second  // MqttProtocol::doConnect
	DefaultRegistrationTimeout = 3 * time.Second  // ElegooCC2MqttProtocol::getRegistrationTimeoutMs
	DefaultRequestTimeout      = 15 * time.Second // BasePrinter::getDefaultTimeout
	DefaultHeartbeatInterval   = 10 * time.Second // getHeartbeatIntervalSeconds
	DefaultHeartbeatTimeout    = 65 * time.Second // getHeartbeatTimeoutSeconds
	DefaultReconnectInterval   = 5 * time.Second  // ConnectionManagerBase::reconnectLoop
	mqttKeepAlive              = 60 * time.Second
	mqttUsername               = "elegoo"
	userAgent                  = "ElegooLink/1.0.6" // ELEGOO_LINK_USER_AGENT, elegoo-link 1.0.6
	firstRequestID             = 100000             // BaseMessageAdapter::generatePrinterRequestId
	statusPollInterval         = 2 * time.Second    // BasePrinter::statusPollingThreadFunc

	registerOK                = "ok"
	registerAlreadyRegistered = "already registered" // accepted by Elegoo's LAN web UI
	registerTooManyClients    = "too many clients"
)

// Options configures a Client. Host and AccessCode are required.
type Options struct {
	// Host is the printer's IP address or host name.
	Host string
	// AccessCode is the printer's LAN access code (MQTT password and HTTP
	// X-Token). It is never logged.
	AccessCode string
	// SerialNumber is the printer's serial number, used in every topic. If
	// empty it is fetched from GET /system/info, as elegoo-link does.
	SerialNumber string
	// ClientID overrides the MQTT client ID. Leave empty to generate one (see
	// NewClientID). Two connections with the same ID kick each other off the
	// broker, so never reuse another client's ID.
	ClientID string

	MQTTPort int // default 1883
	HTTPPort int // default 80
	// DiscoveryPort is the UDP port VerifyEndpoint asks at, default DiscoveryPort.
	DiscoveryPort int

	ConnectTimeout      time.Duration // MQTT CONNECT, default 5s
	RegistrationTimeout time.Duration // api_register round trip, default 3s
	RequestTimeout      time.Duration // used when a ctx has no deadline, default 15s
	HeartbeatInterval   time.Duration // {"type":"PING"} period, default 10s
	HeartbeatTimeout    time.Duration // reconnect when no PONG for this long, default 65s
	ReconnectInterval   time.Duration // wait between reconnect attempts, default 5s
	// DisableReconnect turns off automatic reconnection.
	DisableReconnect bool

	// HTTPClient is used for /system/info, upload, download and the camera.
	// Defaults to NewHTTPClient(nil), which has no overall timeout (requests
	// use contexts).
	HTTPClient *http.Client
	// Logger receives debug/info/warn logs. Defaults to discarding.
	Logger *slog.Logger

	// OnStatus is called with the merged status after every full status
	// (1002) and every pushed delta (6000). Calls are serialized on one
	// goroutine; a slow callback drops intermediate updates, never blocks
	// the connection.
	OnStatus func(*domain.Status)
	// OnAttributes is called for pushed attribute reports (6008) and
	// attribute responses (1001).
	OnAttributes func(*domain.Attributes)
	// OnConnectionChange is called when the client goes up or down. err is
	// the reason for going down (nil on Close).
	OnConnectionChange func(connected bool, err error)
}

func (o *Options) setDefaults() {
	if o.MQTTPort == 0 {
		o.MQTTPort = DefaultMQTTPort
	}
	if o.HTTPPort == 0 {
		o.HTTPPort = DefaultHTTPPort
	}
	if o.ConnectTimeout == 0 {
		o.ConnectTimeout = DefaultConnectTimeout
	}
	if o.RegistrationTimeout == 0 {
		o.RegistrationTimeout = DefaultRegistrationTimeout
	}
	if o.RequestTimeout == 0 {
		o.RequestTimeout = DefaultRequestTimeout
	}
	if o.HeartbeatInterval == 0 {
		o.HeartbeatInterval = DefaultHeartbeatInterval
	}
	if o.HeartbeatTimeout == 0 {
		o.HeartbeatTimeout = DefaultHeartbeatTimeout
	}
	if o.ReconnectInterval == 0 {
		o.ReconnectInterval = DefaultReconnectInterval
	}
	if o.HTTPClient == nil {
		o.HTTPClient = NewHTTPClient(nil)
	}
	if o.Logger == nil {
		o.Logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
}

// NewClientID returns a client ID in Elegoo's "1_PC_<digits>" scheme.
//
// elegoo-link uses "1_PC_" plus a random number in [1000, 9999]. Because an
// MQTT client-ID collision makes the broker disconnect the older client, we
// keep the prefix but use 10 random digits, which makes colliding with the
// slicer's own "1_PC_NNNN" session practically impossible. The firmware
// accepts longer suffixes (pycentauri registers "1_PC_" + 12-14 digits).
func NewClientID() string {
	n, err := rand.Int(rand.Reader, big.NewInt(9_000_000_000))
	if err != nil {
		panic(err) // crypto/rand never fails on supported platforms
	}
	return "1_PC_" + strconv.FormatInt(n.Int64()+1_000_000_000, 10)
}

// Client is a connection to one CC2 printer. It is safe for concurrent use.
type Client struct {
	opts      Options
	sn        string
	clientID  string
	requestID string // registration request_id: clientID + "_req"
	log       *slog.Logger

	seq atomic.Int64

	mu        sync.Mutex
	conn      *conn // current connection, nil while down
	closed    bool
	pending   map[int64]pendingCall
	reconnect bool // a reconnect loop is running

	status statusCache

	statusEvents chan *domain.Status
	attrEvents   chan *domain.Attributes
	done         chan struct{}
	wg           sync.WaitGroup
}

// conn is one MQTT session (connect + subscribe + register).
type conn struct {
	mq       mqtt.Client
	stop     chan struct{} // closed when this session ends
	stopOnce sync.Once
	regCh    chan registerResponse
	out      *outbox      // commands that are not waited for (Client.send)
	lastPong atomic.Int64 // unix nanos
}

func (cn *conn) end() { cn.stopOnce.Do(func() { close(cn.stop) }) }

// pendingCall is a request waiting for its response.
type pendingCall struct {
	ch chan rpcResponse
	// apply, if set, is given the result of a successful response on the
	// delivery goroutine, before any later message is handled. It must not
	// block.
	apply func(result json.RawMessage)
}

type rpcResponse struct {
	result json.RawMessage
	err    error
}

type registerResponse struct {
	ClientID string `json:"client_id"`
	Error    string `json:"error"`
}

// Dial connects to the printer, registers this client and starts the
// heartbeat. It returns ErrTooManyClients if the printer's client limit is
// reached (no other client is affected), and ErrUnauthorized for a wrong
// access code.
func Dial(ctx context.Context, opts Options) (*Client, error) {
	if opts.Host == "" {
		return nil, errors.New("replicator: Options.Host is required")
	}
	opts.setDefaults()
	c := &Client{
		opts:         opts,
		sn:           opts.SerialNumber,
		clientID:     opts.ClientID,
		log:          opts.Logger,
		pending:      make(map[int64]pendingCall),
		statusEvents: make(chan *domain.Status, 1),
		attrEvents:   make(chan *domain.Attributes, 1),
		done:         make(chan struct{}),
	}
	if c.clientID == "" {
		c.clientID = NewClientID()
	}
	c.requestID = c.clientID + "_req"
	c.seq.Store(firstRequestID - 1)
	c.status.reset()

	if c.sn == "" {
		info, err := c.SystemInfo(ctx)
		if err != nil {
			return nil, fmt.Errorf("replicator: fetching serial number: %w", err)
		}
		if info.SerialNumber == "" {
			return nil, errors.New("replicator: /system/info returned no serial number")
		}
		c.sn = info.SerialNumber
	}

	if err := c.connect(ctx); err != nil {
		return nil, err
	}
	c.wg.Add(1)
	go c.dispatch()
	return c, nil
}

// SerialNumber returns the printer serial number used in topics.
func (c *Client) SerialNumber() string { return c.sn }

// ClientID returns the MQTT client ID of this connection.
func (c *Client) ClientID() string { return c.clientID }

// Host returns the printer host.
func (c *Client) Host() string { return c.opts.Host }

// Connected reports whether the client is currently connected and registered.
func (c *Client) Connected(_ context.Context) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.conn != nil
}

// Close disconnects and stops all background work. Pending requests fail with
// ErrClosed.
func (c *Client) Close() error {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return nil
	}
	c.closed = true
	cn := c.conn
	c.conn = nil
	c.failPendingLocked(domain.ErrClosed)
	c.mu.Unlock()

	close(c.done)
	if cn != nil {
		cn.end()
		cn.mq.Disconnect(250)
	}
	c.wg.Wait()
	if cn != nil && c.opts.OnConnectionChange != nil {
		c.opts.OnConnectionChange(false, nil)
	}
	return nil
}

func (c *Client) topic(suffix string) string { return "elegoo/" + c.sn + "/" + suffix }

func (c *Client) requestTopic() string  { return c.topic(c.clientID + "/api_request") }
func (c *Client) responseTopic() string { return c.topic(c.clientID + "/api_response") }
func (c *Client) statusTopic() string   { return c.topic("api_status") }
func (c *Client) registerTopic() string { return c.topic("api_register") }
func (c *Client) registerResponseTopic() string {
	return c.topic(c.requestID + "/register_response")
}

// connect runs one full session setup, exactly in elegoo-link's order:
// CONNECT, SUBSCRIBE (3 topics, QoS 1), api_register, wait for
// register_response, start heartbeat.
func (c *Client) connect(ctx context.Context) error {
	cn := &conn{stop: make(chan struct{}), regCh: make(chan registerResponse, 1), out: newOutbox()}
	// The session outlives this call: its goroutines and callbacks get ctx's
	// values but not its deadline or cancellation. They stop with cn.
	bg := context.WithoutCancel(ctx)

	mo := mqtt.NewClientOptions().
		AddBroker("tcp://" + net.JoinHostPort(c.opts.Host, strconv.Itoa(c.opts.MQTTPort))).
		SetClientID(c.clientID).
		SetUsername(mqttUsername).
		SetPassword(c.opts.AccessCode).
		SetProtocolVersion(4). // MQTT 3.1.1, paho C++ default
		SetCleanSession(true).
		SetKeepAlive(mqttKeepAlive).
		SetAutoReconnect(false). // elegoo-link manages reconnection itself
		SetConnectRetry(false).
		SetResumeSubs(false).
		SetOrderMatters(true). // status deltas must merge in order
		SetConnectTimeout(c.opts.ConnectTimeout).
		SetCustomOpenConnectionFn(openDirect).
		SetConnectionLostHandler(func(_ mqtt.Client, err error) {
			c.sessionDown(bg, cn, fmt.Errorf("%w: %w", domain.ErrConnectionLost, err))
		})
	cn.mq = mqtt.NewClient(mo)

	cctx, cancel := context.WithTimeout(ctx, c.opts.ConnectTimeout)
	defer cancel()
	if err := waitToken(cctx, cn.mq.Connect()); err != nil {
		cn.mq.Disconnect(0)
		if errors.Is(err, packets.ErrorRefusedBadUsernameOrPassword) || errors.Is(err, packets.ErrorRefusedNotAuthorised) {
			return fmt.Errorf("%w (MQTT: %w)", domain.ErrUnauthorized, err)
		}
		return fmt.Errorf("replicator: MQTT connect to %s: %w", c.opts.Host, err)
	}
	fail := func(err error) error {
		cn.end()
		cn.mq.Disconnect(250)
		return err
	}

	handler := func(_ mqtt.Client, m mqtt.Message) { c.onMessage(bg, cn, m.Topic(), m.Payload()) }
	for _, t := range []string{c.responseTopic(), c.statusTopic(), c.registerResponseTopic()} {
		if err := waitToken(cctx, cn.mq.Subscribe(t, 1, handler)); err != nil {
			return fail(fmt.Errorf("replicator: subscribe %s: %w", t, err))
		}
	}

	reg, _ := json.Marshal(struct {
		ClientID  string `json:"client_id"`
		RequestID string `json:"request_id"`
	}{c.clientID, c.requestID})
	c.log.Debug("replicator: registering", "client_id", c.clientID)
	if err := waitToken(cctx, cn.mq.Publish(c.registerTopic(), 1, false, reg)); err != nil {
		return fail(fmt.Errorf("replicator: publish api_register: %w", err))
	}
	rctx, rcancel := context.WithTimeout(ctx, c.opts.RegistrationTimeout)
	defer rcancel()
	select {
	case r := <-cn.regCh:
		if r.ClientID != c.clientID {
			return fail(&RegistrationError{Reason: "client_id mismatch: " + r.ClientID})
		}
		if r.Error != registerOK && r.Error != registerAlreadyRegistered {
			return fail(&RegistrationError{Reason: r.Error})
		}
	case <-rctx.Done():
		if ctx.Err() != nil {
			return fail(ctx.Err())
		}
		return fail(domain.ErrRegistrationTimeout)
	}

	cn.lastPong.Store(time.Now().UnixNano())
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return fail(domain.ErrClosed)
	}
	select {
	case <-cn.stop: // dropped before we published it; the lost handler ignored it
		c.mu.Unlock()
		return fail(domain.ErrConnectionLost)
	default:
	}
	c.conn = cn
	c.mu.Unlock()
	c.log.Info("replicator: connected", "host", c.opts.Host, "client_id", c.clientID)

	c.wg.Add(2)
	go c.heartbeat(bg, cn)
	go c.pollInitialStatus(bg, cn)
	go c.sendOut(cn)
	if c.opts.OnConnectionChange != nil {
		c.opts.OnConnectionChange(true, nil)
	}
	return nil
}

// openDirect opens the broker's connection. paho's own way takes a proxy from
// the environment, which would then be given the access code.
func openDirect(broker *url.URL, o mqtt.ClientOptions) (net.Conn, error) {
	return (&net.Dialer{Timeout: o.ConnectTimeout}).Dial("tcp", broker.Host)
}

// sessionDown handles a lost session: fail pending requests, reset the status
// sequence and start reconnecting.
func (c *Client) sessionDown(ctx context.Context, cn *conn, cause error) {
	cn.end()
	c.mu.Lock()
	if c.conn != cn {
		c.mu.Unlock()
		return
	}
	c.conn = nil
	c.failPendingLocked(cause)
	closed := c.closed
	start := !closed && !c.opts.DisableReconnect && !c.reconnect
	if start {
		c.reconnect = true
		c.wg.Add(1)
	}
	c.mu.Unlock()

	c.status.reset()
	c.log.Warn("replicator: connection down", "err", cause)
	if c.opts.OnConnectionChange != nil && !closed {
		c.opts.OnConnectionChange(false, cause)
	}
	if start {
		go c.reconnectLoop(ctx)
	}
}

func (c *Client) reconnectLoop(bg context.Context) {
	defer c.wg.Done()
	defer func() {
		c.mu.Lock()
		c.reconnect = false
		c.mu.Unlock()
	}()
	for {
		select {
		case <-c.done:
			return
		case <-time.After(c.opts.ReconnectInterval):
		}
		ctx, cancel := context.WithTimeout(bg, c.opts.ConnectTimeout+c.opts.RegistrationTimeout)
		go func() {
			select {
			case <-c.done:
				cancel()
			case <-ctx.Done():
			}
		}()
		err := c.connect(ctx)
		cancel()
		if err == nil {
			return
		}
		c.log.Warn("replicator: reconnect failed", "err", err)
	}
}

// heartbeat sends {"type":"PING"} on the request topic and forces a
// reconnect when no PONG arrives within HeartbeatTimeout or three sends in a
// row fail (MqttProtocol::heartbeatLoop).
func (c *Client) heartbeat(ctx context.Context, cn *conn) {
	defer c.wg.Done()
	t := time.NewTicker(c.opts.HeartbeatInterval)
	defer t.Stop()
	failures := 0
	ping := []byte(`{"type":"PING"}`)
	for {
		select {
		case <-cn.stop:
			return
		case <-c.done:
			return
		case <-t.C:
		}
		pctx, cancel := context.WithTimeout(ctx, 2*time.Second)
		err := c.publishRequest(pctx, cn, ping)
		cancel()
		if errors.Is(err, errSessionEnded) {
			return
		}
		if err != nil {
			failures++
		} else {
			failures = 0
		}
		since := time.Since(time.Unix(0, cn.lastPong.Load()))
		if since > c.opts.HeartbeatTimeout || failures >= 3 {
			c.log.Warn("replicator: heartbeat lost", "since_pong", since, "send_failures", failures)
			cn.mq.Disconnect(0)
			c.sessionDown(ctx, cn, fmt.Errorf("%w: heartbeat timeout", domain.ErrConnectionLost))
			return
		}
	}
}

// pollInitialStatus fetches a full status (1002) after each connect so pushed
// deltas have something to merge into, retrying every 2s like
// BasePrinter::statusPollingThreadFunc.
func (c *Client) pollInitialStatus(bg context.Context, cn *conn) {
	defer c.wg.Done()
	for {
		ctx, cancel := context.WithTimeout(bg, 3*time.Second)
		_, err := c.Status(ctx)
		cancel()
		if err == nil || c.status.hasFull() {
			return
		}
		select {
		case <-cn.stop:
			return
		case <-c.done:
			return
		case <-time.After(statusPollInterval):
		}
	}
}

// onMessage routes one incoming message. It runs on paho's delivery
// goroutine and must not block.
func (c *Client) onMessage(bg context.Context, cn *conn, topic string, payload []byte) {
	if topic == c.registerResponseTopic() {
		var r registerResponse
		if err := json.Unmarshal(payload, &r); err != nil {
			c.log.Warn("replicator: bad register_response", "err", err)
			return
		}
		select {
		case cn.regCh <- r:
		default:
		}
		return
	}

	var msg struct {
		Type   string          `json:"type"`
		ID     *int64          `json:"id"`
		Method Method          `json:"method"`
		Result json.RawMessage `json:"result"`
	}
	if err := json.Unmarshal(payload, &msg); err != nil {
		c.log.Debug("replicator: ignoring non-JSON message", "topic", topic)
		return
	}
	if msg.Type == "PONG" {
		cn.lastPong.Store(time.Now().UnixNano())
		return
	}

	switch msg.Method {
	case MethodStatusReport:
		id := int64(-1)
		if msg.ID != nil {
			id = *msg.ID
		}
		_, refresh := c.status.applyDelta(id, msg.Result, c.emitStatus)
		if refresh {
			c.log.Warn("replicator: status pushes out of sequence, refreshing full status")
			go func() {
				ctx, cancel := context.WithTimeout(bg, c.opts.RequestTimeout)
				defer cancel()
				_, _ = c.Status(ctx)
			}()
		}
		return
	case MethodSystemReport:
		if a, err := decodeAttributes(msg.Result); err == nil {
			c.emitAttributes(a)
		}
		return
	}

	if msg.ID == nil || topic != c.responseTopic() {
		return
	}
	c.mu.Lock()
	p, ok := c.pending[*msg.ID]
	delete(c.pending, *msg.ID)
	c.mu.Unlock()
	if !ok {
		return
	}
	result := append(json.RawMessage(nil), msg.Result...)
	if p.apply != nil && checkResult(msg.Method, result) == nil {
		p.apply(result)
	}
	p.ch <- rpcResponse{result: result}
}

func (c *Client) failPendingLocked(err error) {
	for id, p := range c.pending {
		p.ch <- rpcResponse{err: err}
		delete(c.pending, id)
	}
}

// Call sends a raw JSON-RPC request and waits for its response. params is
// marshalled as the "params" object ({} when nil). If result is non-nil the
// response "result" object is unmarshalled into it. A non-zero error_code is
// returned as *PrinterError.
//
// If ctx has no deadline, Options.RequestTimeout applies.
func (c *Client) Call(ctx context.Context, method Method, params, result any) error {
	return c.call(ctx, method, params, result, nil)
}

// call is Call with a hook: apply, if not nil, is given the result of a
// successful response on the delivery goroutine, in arrival order with the
// status pushes (see pendingCall).
func (c *Client) call(ctx context.Context, method Method, params, result any, apply func(json.RawMessage)) error {
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, c.opts.RequestTimeout)
		defer cancel()
	}
	if params == nil {
		params = struct{}{}
	}
	id := c.seq.Add(1)
	body, err := json.Marshal(struct {
		ID     int64  `json:"id"`
		Method Method `json:"method"`
		Params any    `json:"params"`
	}{id, method, params})
	if err != nil {
		return fmt.Errorf("replicator: %s: encoding params: %w", method, err)
	}

	ch := make(chan rpcResponse, 1)
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return domain.ErrClosed
	}
	cn := c.conn
	if cn == nil {
		c.mu.Unlock()
		return domain.ErrNotConnected
	}
	c.pending[id] = pendingCall{ch: ch, apply: apply}
	c.mu.Unlock()
	drop := func() {
		c.mu.Lock()
		delete(c.pending, id)
		c.mu.Unlock()
	}

	// The exchange is traced at debug level: what a command was sent with
	// and what the printer answered (a load during a pause, say) can then be
	// checked in the log. No request carries a secret.
	c.log.Debug("replicator: request", "id", id, "method", method, "message", traceJSON(body))
	// When the session ends meanwhile, the reason is on ch, or about to be.
	if err := c.publishRequest(ctx, cn, body); err != nil && !errors.Is(err, errSessionEnded) {
		drop()
		return fmt.Errorf("replicator: %s: publish: %w", method, err)
	}
	var resp rpcResponse
	select {
	case resp = <-ch:
	case <-ctx.Done():
		drop()
		return fmt.Errorf("replicator: %s: %w", method, ctx.Err())
	}
	if resp.err != nil {
		c.log.Debug("replicator: no response", "id", id, "method", method, "error", resp.err)
		return fmt.Errorf("replicator: %s: %w", method, resp.err)
	}
	c.log.Debug("replicator: response", "id", id, "method", method, "result", traceJSON(resp.result))

	if err := checkResult(method, resp.result); err != nil {
		return err
	}
	if result != nil {
		if err := json.Unmarshal(resp.result, result); err != nil {
			return fmt.Errorf("replicator: %s: decoding result: %w", method, err)
		}
	}
	return nil
}

// checkResult returns the error a response's result stands for: a non-zero
// error_code as *PrinterError, or a result without one.
func checkResult(method Method, result json.RawMessage) error {
	var head struct {
		ErrorCode *int `json:"error_code"`
	}
	if err := json.Unmarshal(result, &head); err != nil {
		return fmt.Errorf("replicator: %s: invalid result: %w", method, err)
	}
	if head.ErrorCode == nil {
		return fmt.Errorf("replicator: %s: response has no error_code", method)
	}
	if *head.ErrorCode != 0 {
		return &PrinterError{Method: method, Code: ErrorCode(*head.ErrorCode)}
	}
	return nil
}

// dispatch delivers status and attribute events to the user callbacks on a
// single goroutine. The event channels hold one item; a newer event replaces
// an undelivered older one. The callbacks run with no lock of the client
// held, so they may call back into it.
func (c *Client) dispatch() {
	defer c.wg.Done()
	for {
		select {
		case <-c.done:
			return
		case s := <-c.statusEvents:
			if c.opts.OnStatus != nil {
				c.opts.OnStatus(s)
			}
		case a := <-c.attrEvents:
			if c.opts.OnAttributes != nil {
				c.opts.OnAttributes(a)
			}
		}
	}
}

// emitStatus queues a status for the subscriber. It never blocks. The status
// cache calls it under its lock (see statusCache), which keeps the statuses
// in the order they were applied.
func (c *Client) emitStatus(raw json.RawMessage) {
	if c.opts.OnStatus == nil {
		return
	}
	s, err := DecodeStatus(raw)
	if err != nil {
		c.log.Warn("replicator: decoding status", "err", err)
		return
	}
	for {
		select {
		case c.statusEvents <- s:
			return
		default:
		}
		select { // replace the stale undelivered update
		case <-c.statusEvents:
		default:
		}
	}
}

func (c *Client) emitAttributes(a *domain.Attributes) {
	if c.opts.OnAttributes == nil {
		return
	}
	for {
		select {
		case c.attrEvents <- a:
			return
		default:
		}
		select {
		case <-c.attrEvents:
		default:
		}
	}
}

// errSessionEnded: the session ended before a message was out.
var errSessionEnded = errors.New("replicator: session ended")

// publishRequest publishes body on the request topic of cn's session. paho's
// Publish itself can block for 30 s when the connection closes under it, so
// it runs apart: the end of the session or of ctx is not held up by it.
func (c *Client) publishRequest(ctx context.Context, cn *conn, body []byte) error {
	done := make(chan error, 1)
	go func() { done <- waitToken(ctx, cn.mq.Publish(c.requestTopic(), 1, false, body)) }()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		return ctx.Err()
	case <-cn.stop:
		return errSessionEnded
	}
}

func waitToken(ctx context.Context, t mqtt.Token) error {
	select {
	case <-t.Done():
		return t.Error()
	case <-ctx.Done():
		return ctx.Err()
	}
}

// traceLimit bounds one message in the debug trace: a full status is long.
const traceLimit = 2048

// traceJSON is a message for the debug trace, cut to traceLimit.
func traceJSON(b []byte) string {
	if len(b) > traceLimit {
		return string(b[:traceLimit]) + "…"
	}
	return string(b)
}
