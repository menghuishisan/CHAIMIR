// ws 提供 WebSocket Hub 基础设施,统一管理连接、Origin 校验、订阅与广播。
package ws

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"chaimir/internal/contracts/apperr"
	"chaimir/internal/platform/jsonx"
	"chaimir/internal/platform/netx"
	"chaimir/pkg/jsonvalue"
	"chaimir/pkg/logging"
	"chaimir/pkg/terminal"

	"github.com/gorilla/websocket"
)

// Hub 维护活跃连接并支持按 topic 定向广播。
type Hub struct {
	mu           sync.RWMutex
	topics       map[string]map[*Conn]struct{}
	connections  map[*Conn]SessionKey // nil 表示已停止接收连接。
	sessions     map[SessionKey]*Conn
	originPolicy OriginPolicy
	options      HubOptions
}

// Conn 表示一条 WebSocket 连接及其订阅集合。
type Conn struct {
	socket    *websocket.Conn
	send      chan outboundMessage
	topics    map[string]struct{}
	ctx       context.Context
	cancel    context.CancelCauseFunc
	closeOnce sync.Once
	closeErr  error
	hub       *Hub
	guard     atomic.Pointer[func(context.Context) error]
}

// outboundMessage 在同一发送队列保留负载类型,区分业务文本和原始终端字节。
type outboundMessage struct {
	messageType int
	payload     []byte
	written     chan error
}

// TopicMessage is the wire envelope for a snapshot or live update on a topic.
type TopicMessage[T any] struct {
	Topic   string `json:"topic"`
	Payload T      `json:"payload"`
}

// SessionKey 标识一条需要单端互斥的连接主体；Scope 允许同一账号在不同受控资源上独立连接和精确撤销。
type SessionKey struct {
	TenantID  int64
	AccountID int64
	Scope     string
	LoginID   int64 // Set only when replacement is local to one logical login.
}

// SessionCloser 只允许按已授权的会话标识关闭连接。
type SessionCloser interface {
	CloseSession(SessionKey) error
}

// HubOptions 描述 WebSocket 连接的统一生命周期边界。
type HubOptions struct {
	ReadTimeout  time.Duration
	WriteTimeout time.Duration
	PingInterval time.Duration
	ReadLimit    int64
}

// OriginPolicy 是统一的 WebSocket Origin 白名单策略。
type OriginPolicy struct {
	allowed        map[string]struct{}
	trustedProxies []*net.IPNet
}

// NewOriginPolicy 根据配置白名单构造 Origin 校验策略。
func NewOriginPolicy(origins []string, trustedProxies []string) OriginPolicy {
	allowed := make(map[string]struct{}, len(origins))
	for _, raw := range origins {
		if netx.ValidHTTPOrigin(raw) {
			allowed[strings.ToLower(raw)] = struct{}{}
		}
	}
	trusted := make([]*net.IPNet, 0, len(trustedProxies))
	for _, raw := range trustedProxies {
		if network := parseTrustedProxy(raw); network != nil {
			trusted = append(trusted, network)
		}
	}
	return OriginPolicy{allowed: allowed, trustedProxies: trusted}
}

// Check 判断请求 Origin 是否为同源或白名单内来源。
func (p OriginPolicy) Check(r *http.Request) bool {
	origins := r.Header.Values("Origin")
	if len(origins) == 0 {
		return true
	}
	if len(origins) != 1 || !netx.ValidHTTPOrigin(origins[0]) {
		return false
	}
	origin := strings.ToLower(origins[0])
	requestOrigin := p.requestOrigin(r)
	if requestOrigin == "" {
		return false
	}
	if strings.EqualFold(origin, requestOrigin) {
		return true
	}
	_, ok := p.allowed[origin]
	return ok
}

// requestOrigin 以实际连接为准，仅接受可信代理给出的单一外部协议。
func (p OriginPolicy) requestOrigin(r *http.Request) string {
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	if p.isTrustedProxy(r) {
		if forwarded := r.Header.Values("X-Forwarded-Proto"); len(forwarded) > 0 {
			if len(forwarded) != 1 || (forwarded[0] != "http" && forwarded[0] != "https") {
				return ""
			}
			scheme = forwarded[0]
		}
	}
	return scheme + "://" + r.Host
}

// isTrustedProxy 只允许来自配置代理网段的请求使用转发协议头。
func (p OriginPolicy) isTrustedProxy(r *http.Request) bool {
	if len(p.trustedProxies) == 0 || r == nil {
		return false
	}
	host := r.RemoteAddr
	if parsedHost, _, err := net.SplitHostPort(r.RemoteAddr); err == nil {
		host = parsedHost
	}
	ip := net.ParseIP(strings.Trim(host, "[]"))
	if ip == nil {
		return false
	}
	for _, network := range p.trustedProxies {
		if network.Contains(ip) {
			return true
		}
	}
	return false
}

// parseTrustedProxy 解析单个代理 IP 或 CIDR,非法值按不可信处理。
func parseTrustedProxy(raw string) *net.IPNet {
	value := strings.TrimSpace(raw)
	if value == "" {
		return nil
	}
	if ip := net.ParseIP(value); ip != nil {
		bits := 128
		if ip.To4() != nil {
			ip = ip.To4()
			bits = 32
		}
		return &net.IPNet{IP: ip, Mask: net.CIDRMask(bits, bits)}
	}
	_, network, err := net.ParseCIDR(value)
	if err != nil {
		return nil
	}
	return network
}

// NewHub 创建带统一 Origin 策略和连接生命周期约束的 Hub。
func NewHub(policy OriginPolicy, options HubOptions) (*Hub, error) {
	if err := validateHubOptions(options); err != nil {
		return nil, err
	}
	return &Hub{
		topics:       make(map[string]map[*Conn]struct{}),
		connections:  make(map[*Conn]SessionKey),
		sessions:     make(map[SessionKey]*Conn),
		originPolicy: policy,
		options:      options,
	}, nil
}

// ReadJSON 从客户端读取一条 JSON 消息。
func (c *Conn) ReadJSON(v any) error {
	_, reader, err := c.socket.NextReader()
	if err == nil {
		err = jsonvalue.DecodeRead(reader, v)
	}
	if err != nil {
		c.close(err)
		return err
	}
	if err := c.refreshReadDeadline(); err != nil {
		c.close(err)
		return err
	}
	return nil
}

// ReadJSONContext 在本次业务执行被取消时中断底层读取,供租约丢失等场景终止空闲流。
func (c *Conn) ReadJSONContext(ctx context.Context, v any) error {
	stop := context.AfterFunc(ctx, func() { c.close(context.Cause(ctx)) })
	defer stop()
	if err := ctx.Err(); err != nil {
		cause := context.Cause(ctx)
		c.close(cause)
		return cause
	}
	err := c.ReadJSON(v)
	if cause := context.Cause(ctx); cause != nil {
		c.close(cause)
		return errors.Join(cause, err)
	}
	return err
}

// Context 保留请求身份与trace,并在连接结束时取消关联执行。
func (c *Conn) Context() context.Context {
	return c.ctx
}

// SendJSON 向客户端发送一条 JSON 消息,复用发送队列避免并发写同一连接。
func (c *Conn) SendJSON(v any) error {
	data, err := jsonx.MarshalDeterministic(v)
	if err != nil {
		return err
	}
	if !c.enqueue(websocket.TextMessage, data) {
		return io.ErrClosedPipe
	}
	return nil
}

// TerminalInput 分离终端二进制输入与文本尺寸消息；调用方只启动一个 stdin 读循环。
func (c *Conn) TerminalInput() (io.Reader, terminal.SizeQueue) {
	input := &terminalReader{conn: c, sizes: make(chan terminal.Size, 1)}
	return input, input
}

// Writer 返回写入 WebSocket 二进制消息的流式 writer,供终端等交互场景透传输出。
func (c *Conn) Writer() io.Writer {
	return connWriter{conn: c}
}

// BindSession 转移主体的唯一连接索引;旧连接关闭异常只记录,不否定已完成的新连接登记。
func (c *Conn) BindSession(ctx context.Context, session SessionKey) error {
	if c == nil || c.hub == nil {
		return fmt.Errorf("WebSocket 连接未挂接 Hub")
	}
	if session.TenantID <= 0 || session.AccountID <= 0 {
		return fmt.Errorf("WebSocket 会话主体非法")
	}
	return c.hub.bindSession(ctx, c, session)
}

// BindAuthorizedSession registers the connection only after checking its live authorization.
// The same check gates outgoing frames and heartbeats until the connection ends.
func (c *Conn) BindAuthorizedSession(session SessionKey, check func(context.Context) error) error {
	if check == nil || !c.guard.CompareAndSwap(nil, &check) {
		return fmt.Errorf("WebSocket 连接授权检查未正确初始化")
	}
	if err := c.checkAuthorization(); err != nil {
		return err
	}
	return c.BindSession(c.ctx, session)
}

func (c *Conn) checkAuthorization() error {
	if check := c.guard.Load(); check != nil {
		ctx, cancel := context.WithTimeout(c.ctx, c.hub.options.WriteTimeout)
		defer cancel()
		err := (*check)(ctx)
		if err == nil {
			err = ctx.Err()
		}
		if err != nil {
			return errors.Join(err, c.closeWithControl(websocket.ClosePolicyViolation, "session_revoked"))
		}
	}
	return c.ctx.Err()
}

// Serve 建立固定订阅型连接，订阅成功后由 Hub 读取直到客户端断开。
func (h *Hub) Serve(w http.ResponseWriter, r *http.Request, subscribe func(*Conn) error) error {
	if subscribe == nil {
		return fmt.Errorf("WebSocket 订阅回调不能为空")
	}
	return h.serve(w, r, subscribe, (*Conn).readLoop)
}

// ServeInteractive 由业务回调负责读取交互消息。
func (h *Hub) ServeInteractive(w http.ResponseWriter, r *http.Request, handle func(*Conn) error) error {
	return h.serve(w, r, nil, handle)
}

func (h *Hub) serve(w http.ResponseWriter, r *http.Request, subscribe, handle func(*Conn) error) error {
	if h == nil || handle == nil {
		return fmt.Errorf("WebSocket Hub 或处理回调未初始化")
	}
	if !websocket.IsWebSocketUpgrade(r) {
		return fmt.Errorf("WebSocket 协议升级请求不完整")
	}
	h.mu.RLock()
	draining := h.connections == nil
	h.mu.RUnlock()
	if draining {
		return fmt.Errorf("WebSocket Hub 正在退出")
	}
	upgrader := websocket.Upgrader{CheckOrigin: h.originPolicy.Check}
	socket, err := upgrader.Upgrade(w, r, nil)
	if err != nil {
		return err
	}
	// 升级后 HTTP 已移交连接，后续错误只写日志。
	ctx, cancel := context.WithCancelCause(r.Context())
	conn := &Conn{socket: socket, send: make(chan outboundMessage, 32), topics: make(map[string]struct{}), ctx: ctx, cancel: cancel, hub: h}
	h.mu.Lock()
	if h.connections == nil {
		h.mu.Unlock()
		logConnectionError(r, "WebSocket 下线关闭失败", conn.closeWithControl(websocket.CloseGoingAway, "server_draining"))
		return nil
	}
	h.connections[conn] = SessionKey{}
	h.mu.Unlock()
	stop := context.AfterFunc(r.Context(), func() { conn.close(context.Cause(r.Context())) })
	var loops sync.WaitGroup
	defer func() { stop(); conn.close(nil); loops.Wait() }()
	err = conn.initializeReadLifecycle()
	if err == nil && subscribe != nil {
		err = subscribe(conn)
	}
	if err != nil {
		conn.close(err)
		logConnectionError(r, "WebSocket 初始化失败", errors.Join(err, conn.closeErr))
		return nil
	}
	loops.Go(conn.writeLoop)
	loops.Go(conn.pingLoop)
	err = handle(conn)
	if subscribe == nil && err == nil && ctx.Err() == nil {
		err = conn.closeWithControl(websocket.CloseNormalClosure, "")
	} else {
		conn.close(err)
	}
	logConnectionError(r, "WebSocket 连接异常结束", errors.Join(err, context.Cause(ctx)))
	return nil
}

// close 幂等结束连接并保留首个原因,关闭错误仅记内部日志,不包含任何负载。
func (c *Conn) close(cause error) {
	c.closeOnce.Do(func() {
		if cause == nil {
			cause = io.ErrClosedPipe
		}
		c.cancel(cause)
		c.closeErr = c.socket.Close()
		c.hub.unregister(c)
		if c.closeErr != nil {
			logging.ErrorContext(c.ctx, "WebSocket 连接关闭失败", apperr.ErrInternal.WithCause(c.closeErr))
		}
	})
}

// connectionError 把结束原因交给仍在等待的流式读写者,保留实际网络错误。
func (c *Conn) connectionError() error {
	if cause := context.Cause(c.ctx); cause != nil {
		return cause
	}
	return io.ErrClosedPipe
}

// logConnectionError 记录升级后的非预期连接错误,正常关闭和客户端断连不作为服务故障上报。
func logConnectionError(r *http.Request, message string, err error) {
	if err == nil {
		return
	}
	// 应用失败必须保留,不能因同一原因链里包含正常断连而整组忽略。
	if expectedConnectionEnd(err) {
		return
	}
	logging.ErrorContext(r.Context(), message, apperr.ErrInternal.WithCause(err))
}

// expectedConnectionEnd 只在全部原因均为正常断开时忽略日志,不掩盖同组协议或执行失败。
func expectedConnectionEnd(err error) bool {
	if err == nil {
		return true
	}
	if _, isAppError := errors.AsType[*apperr.Error](err); isAppError {
		return false
	}
	if joined, ok := err.(interface{ Unwrap() []error }); ok {
		for _, cause := range joined.Unwrap() {
			if !expectedConnectionEnd(cause) {
				return false
			}
		}
		return true
	}
	if wrapped, ok := err.(interface{ Unwrap() error }); ok {
		return expectedConnectionEnd(wrapped.Unwrap())
	}
	return errors.Is(err, context.Canceled) || errors.Is(err, io.EOF) || errors.Is(err, io.ErrClosedPipe) || errors.Is(err, net.ErrClosed) ||
		websocket.IsCloseError(err, websocket.CloseNormalClosure, websocket.CloseGoingAway, websocket.CloseNoStatusReceived)
}

// Subscribe 在广播可见前排入首帧。编码与权限检查不占用 Hub 锁。
func (c *Conn) Subscribe(topics []string, initial any) error {
	if c == nil || c.hub == nil || len(topics) == 0 {
		return fmt.Errorf("WebSocket 连接或订阅主题无效")
	}
	for _, topic := range topics {
		if strings.TrimSpace(topic) == "" {
			return fmt.Errorf("WebSocket topic 不能为空")
		}
	}
	data, err := jsonx.MarshalDeterministic(initial)
	if err != nil {
		return err
	}
	h := c.hub
	h.mu.Lock()
	defer h.mu.Unlock()
	session, registered := h.connections[c]
	if !registered || c.ctx.Err() != nil {
		return c.connectionError()
	}
	if h.sessions[session] != c {
		return fmt.Errorf("WebSocket 连接未绑定当前会话")
	}
	if !c.enqueue(websocket.TextMessage, data) {
		return c.connectionError()
	}
	for _, topic := range topics {
		topic = strings.TrimSpace(topic)
		if h.topics[topic] == nil {
			h.topics[topic] = make(map[*Conn]struct{})
		}
		h.topics[topic][c] = struct{}{}
		c.topics[topic] = struct{}{}
	}
	return nil
}

func (h *Hub) unregister(c *Conn) {
	h.mu.Lock()
	defer h.mu.Unlock()
	session := h.connections[c]
	delete(h.connections, c)
	if h.sessions[session] == c {
		delete(h.sessions, session)
	}
	for topic := range c.topics {
		if set := h.topics[topic]; set != nil {
			delete(set, c)
			if len(set) == 0 {
				delete(h.topics, topic)
			}
		}
	}
}

// Broadcast 向指定 topic 的所有连接广播;发送缓冲满时跳过以避免阻塞整个 Hub。
func (h *Hub) Broadcast(topic string, payload []byte) int {
	if h == nil {
		return 0
	}
	topic = strings.TrimSpace(topic)
	if topic == "" {
		return 0
	}
	h.mu.RLock()
	defer h.mu.RUnlock()
	delivered := 0
	for c := range h.topics[topic] {
		if c.enqueue(websocket.TextMessage, payload) {
			delivered++
		}
	}
	return delivered
}

// CloseSession 主动关闭指定主体的在线连接,供上层在单端登录踢线等场景复用。
func (h *Hub) CloseSession(session SessionKey) error {
	h.mu.RLock()
	conn := h.sessions[session]
	h.mu.RUnlock()
	if conn == nil {
		return nil
	}
	return conn.closeWithControl(websocket.ClosePolicyViolation, "session_replaced")
}

// RetainScopeSessions 关闭指定租户和作用域中未获当前授权的连接；空集合关闭全部。
func (h *Hub) RetainScopeSessions(tenantID int64, scope string, accountIDs []int64) error {
	allowed := make(map[int64]struct{}, len(accountIDs))
	for _, accountID := range accountIDs {
		allowed[accountID] = struct{}{}
	}
	h.mu.RLock()
	connections := make(map[*Conn]SessionKey)
	for session, conn := range h.sessions {
		if session.TenantID == tenantID && session.Scope == scope {
			if _, ok := allowed[session.AccountID]; !ok {
				connections[conn] = session
			}
		}
	}
	h.mu.RUnlock()
	return closeConnections(connections, websocket.ClosePolicyViolation, "session_revoked")
}

// CloseAll 在服务进入 draining 状态时关闭全部 WebSocket 连接,让客户端重新连接到仍然就绪的副本。
func (h *Hub) CloseAll(reason string) error {
	if h == nil {
		return nil
	}
	h.mu.Lock()
	connections := h.connections
	h.connections = nil
	clear(h.sessions)
	h.mu.Unlock()
	return closeConnections(connections, websocket.CloseGoingAway, reason)
}

func closeConnections(connections map[*Conn]SessionKey, code int, reason string) error {
	var pending sync.WaitGroup
	var mu sync.Mutex
	var failures []error
	for conn, session := range connections {
		pending.Go(func() {
			if err := conn.closeWithControl(code, reason); err != nil {
				mu.Lock()
				failures = append(failures, fmt.Errorf("关闭 WebSocket 连接失败: tenant_id=%d account_id=%d scope=%s: %w", session.TenantID, session.AccountID, session.Scope, err))
				mu.Unlock()
			}
		})
	}
	pending.Wait()
	return errors.Join(failures...)
}

// writeLoop 按入队类型顺序写入消息,不把原始终端字节改成UTF-8文本。
func (c *Conn) writeLoop() {
	for {
		var msg outboundMessage
		select {
		case <-c.ctx.Done():
			return
		case msg = <-c.send:
		}
		if c.ctx.Err() != nil {
			return
		}
		if err := c.checkAuthorization(); err != nil {
			logging.ErrorContext(c.ctx, "WebSocket 写入授权失败", apperr.ErrUnauthorized.WithCause(err))
			return
		}
		// 每次写入前设置统一写超时,避免慢连接永久占住发送协程。
		err := c.socket.SetWriteDeadline(time.Now().Add(c.hub.options.WriteTimeout))
		if err == nil {
			err = c.socket.WriteMessage(msg.messageType, msg.payload)
		}
		if msg.written != nil {
			msg.written <- err
		}
		if err != nil {
			c.close(err)
			logging.ErrorContext(c.ctx, "WebSocket 消息写入失败", apperr.ErrInternal.WithCause(errors.Join(err, c.closeErr)))
			return
		}
	}
}

// readLoop 持续读取直到客户端断开;当前固定订阅场景不解析消息体。
func (c *Conn) readLoop() error {
	for {
		_, reader, err := c.socket.NextReader()
		if err == nil {
			_, err = io.Copy(io.Discard, reader)
		}
		if err != nil {
			if websocket.IsCloseError(err, websocket.CloseNormalClosure, websocket.CloseGoingAway) {
				return nil
			}
			return err
		}
		if err := c.refreshReadDeadline(); err != nil {
			return err
		}
	}
}

// initializeReadLifecycle 为所有连接统一设置消息上限、空闲超时和控制帧续期。
func (c *Conn) initializeReadLifecycle() error {
	c.socket.SetReadLimit(c.hub.options.ReadLimit)
	if err := c.refreshReadDeadline(); err != nil {
		return err
	}
	c.socket.SetPongHandler(func(string) error {
		return c.refreshReadDeadline()
	})
	c.socket.SetPingHandler(func(appData string) error {
		if err := c.refreshReadDeadline(); err != nil {
			return err
		}
		return c.writeControl(websocket.PongMessage, []byte(appData))
	})
	return nil
}

// refreshReadDeadline 在收到有效消息或控制帧后续期连接读截止时间。
func (c *Conn) refreshReadDeadline() error {
	return c.socket.SetReadDeadline(time.Now().Add(c.hub.options.ReadTimeout))
}

// pingLoop 定期发送 ping,让对端回 pong 以持续刷新读超时并尽早识别失活连接。
func (c *Conn) pingLoop() {
	ticker := time.NewTicker(c.hub.options.PingInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ticker.C:
			if err := c.checkAuthorization(); err != nil {
				logging.ErrorContext(c.ctx, "WebSocket 心跳授权失败", apperr.ErrUnauthorized.WithCause(err))
				return
			}
			if err := c.writeControl(websocket.PingMessage, []byte("ping")); err != nil {
				c.close(err)
				logging.ErrorContext(c.ctx, "WebSocket 心跳写入失败", apperr.ErrInternal.WithCause(errors.Join(err, c.closeErr)))
				return
			}
		case <-c.ctx.Done():
			return
		}
	}
}

// bindSession 在锁内转移唯一索引,旧连接关闭失败不回滚也不传给新连接。
func (h *Hub) bindSession(ctx context.Context, conn *Conn, session SessionKey) error {
	h.mu.Lock()
	if conn.ctx.Err() != nil {
		h.mu.Unlock()
		return conn.connectionError()
	}
	current, registered := h.connections[conn]
	if !registered {
		h.mu.Unlock()
		return io.ErrClosedPipe
	}
	if current != (SessionKey{}) && current != session {
		h.mu.Unlock()
		return fmt.Errorf("WebSocket 连接已绑定其他会话")
	}
	previous := h.sessions[session]
	h.sessions[session] = conn
	h.connections[conn] = session
	h.mu.Unlock()

	if previous != nil && previous != conn {
		if err := previous.closeWithControl(websocket.ClosePolicyViolation, "session_replaced"); err != nil {
			logging.ErrorContext(ctx, "WebSocket 旧连接清理失败,新连接已登记", err,
				slog.Int64("tenant_id", session.TenantID), slog.Int64("account_id", session.AccountID), slog.String("scope", session.Scope))
		}
	}
	return nil
}

// writeControl 在统一写超时保护下发送控制帧。
func (c *Conn) writeControl(messageType int, payload []byte) error {
	return c.socket.WriteControl(messageType, payload, time.Now().Add(c.hub.options.WriteTimeout))
}

// closeWithControl 先发关闭控制帧,再关闭底层连接,避免客户端感知为无原因断链。
func (c *Conn) closeWithControl(code int, reason string) error {
	message := websocket.FormatCloseMessage(code, reason)
	writeErr := c.writeControl(websocket.CloseMessage, message)
	c.close(writeErr)
	return errors.Join(writeErr, c.closeErr)
}

type terminalReader struct {
	conn  *Conn
	buf   bytes.Reader
	sizes chan terminal.Size
}

func (r *terminalReader) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	for {
		if r.buf.Len() > 0 {
			n, err := r.buf.Read(p)
			if r.buf.Len() == 0 {
				r.buf.Reset(nil)
			}
			return n, err
		}
		messageType, data, err := r.conn.socket.ReadMessage()
		if err != nil {
			r.conn.close(err)
			return 0, err
		}
		if err := r.conn.refreshReadDeadline(); err != nil {
			r.conn.close(err)
			return 0, err
		}
		switch messageType {
		case websocket.TextMessage:
			var size terminal.Size
			if err := jsonvalue.DecodeKnownFields(data, &size); err != nil {
				err = fmt.Errorf("解析终端尺寸失败: %w", err)
				r.conn.close(err)
				return 0, err
			}
			if size.Width == 0 || size.Height == 0 {
				err := fmt.Errorf("终端行列数必须为正整数")
				r.conn.close(err)
				return 0, err
			}
			// 尺寸是当前快照，连续拖动时只需尚未消费的最新值，不阻塞输入。
			select {
			case <-r.sizes:
			default:
			}
			r.sizes <- size
		case websocket.BinaryMessage:
			if len(data) == 0 {
				continue
			}
			r.buf.Reset(data)
		}
	}
}

func (r *terminalReader) Next() *terminal.Size {
	if r.conn.ctx.Err() != nil {
		return nil
	}
	select {
	case size := <-r.sizes:
		return &size
	case <-r.conn.ctx.Done():
		return nil
	}
}

type connWriter struct {
	conn *Conn
}

// Write 经唯一队列等待原始二进制消息实际写入,背压到PTY且不提前丢弃尾块。
func (w connWriter) Write(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	if w.conn.ctx.Err() != nil {
		return 0, w.conn.connectionError()
	}
	data := bytes.Clone(p)
	written := make(chan error, 1)
	select {
	case w.conn.send <- outboundMessage{messageType: websocket.BinaryMessage, payload: data, written: written}:
	case <-w.conn.ctx.Done():
		return 0, w.conn.connectionError()
	}
	select {
	case err := <-written:
		if err != nil {
			return 0, err
		}
		return len(p), nil
	case <-w.conn.ctx.Done():
		return 0, w.conn.connectionError()
	}
}

// enqueue 为业务文本非阻塞入队;消费者不关闭队列,结束信号消除发送与关闭竞争。
func (c *Conn) enqueue(messageType int, data []byte) bool {
	if c == nil || c.ctx.Err() != nil {
		return false
	}
	select {
	case c.send <- outboundMessage{messageType: messageType, payload: data}:
		return true
	case <-c.ctx.Done():
		return false
	default:
		return false
	}
}

// validateHubOptions 校验组合根注入的连接生命周期阈值,避免基础层用硬编码默认值兜底。
func validateHubOptions(options HubOptions) error {
	if options.ReadTimeout <= 0 {
		return fmt.Errorf("WebSocket 读超时必须大于 0")
	}
	if options.WriteTimeout <= 0 {
		return fmt.Errorf("WebSocket 写超时必须大于 0")
	}
	if options.PingInterval <= 0 {
		return fmt.Errorf("WebSocket ping 间隔必须大于 0")
	}
	if options.PingInterval >= options.ReadTimeout {
		return fmt.Errorf("WebSocket ping 间隔必须短于读超时")
	}
	if options.ReadLimit <= 0 {
		return fmt.Errorf("WebSocket 单消息读取上限必须大于 0")
	}
	return nil
}
