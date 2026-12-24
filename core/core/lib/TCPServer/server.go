package TCPServer

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"

	"golang.org/x/sys/unix"

	cmd "whoisthat-core/commands"
	"whoisthat-core/db"
	"whoisthat-core/lib"
	appconfig "whoisthat-core/lib/AppConfig"
	"whoisthat-core/lib/logger"
	proxy "whoisthat-core/lib/proxy/mainproxy"
	tunmode "whoisthat-core/lib/proxy/tun"
	"whoisthat-core/structs"
	"whoisthat-core/utils"
)

const (
	maxTCPClients = 32
	maxUDSClients = 128
)

type Server struct {
	clients         map[string]*clientConn
	DB              *db.DB
	mutex           sync.Mutex
	idSeq           atomic.Uint64
	proxy_manager   *proxy.ProxyManager
	tun_manager     *tunmode.TunModeManager
	stop_sig        chan<- bool
	missingBinaries []MissingBinary
	// tcpToken is the shared secret required to speak TCP IPC. Empty when
	// TCP is disabled or token setup failed (in which case TCP is not opened).
	tcpToken string
}

// clientConn wraps a net.Conn with its own dedicated outbound goroutine fed
// by a buffered channel. This decouples Broadcast from slow/stuck clients:
// Broadcast just enqueues non-blockingly under the mutex and returns; the
// per-client goroutine does the actual blocking Write. A client whose recv
// buffer fills (e.g. the TUI's command connection that never reads) no
// longer stalls the whole server.
type clientConn struct {
	conn net.Conn
	out  chan []byte
	// stop is closed by shutdown; done is closed by writeLoop when it exits.
	// Keeping them separate lets tests wait for the writer without making
	// shutdown wait (writeLoop itself calls shutdown on write errors).
	stop      chan struct{}
	done      chan struct{}
	closeOnce sync.Once
	// writeMu serialises writeLoop with the synchronous handshake responses
	// so a broadcast cannot interleave its frame bytes with hello-ok/error.
	writeMu sync.Mutex
}

func newClientConn(conn net.Conn) *clientConn {
	c := &clientConn{
		conn: conn,
		out:  make(chan []byte, 64),
		stop: make(chan struct{}),
		done: make(chan struct{}),
	}
	go c.writeLoop()
	return c
}

func (c *clientConn) writeLoop() {
	defer close(c.done)
	for {
		select {
		case <-c.stop:
			return
		case msg, ok := <-c.out:
			if !ok {
				return
			}
			if err := c.writeFrame(msg); err != nil {
				c.shutdown()
				return
			}
		}
	}
}

func (c *clientConn) writeFrame(msg []byte) error {
	length := make([]byte, 4)
	binary.BigEndian.PutUint32(length, uint32(len(msg)))

	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	if _, err := c.conn.Write(length); err != nil {
		return err
	}
	_, err := c.conn.Write(msg)
	return err
}

func (c *clientConn) shutdown() {
	c.closeOnce.Do(func() {
		close(c.stop)
		_ = c.conn.Close()
	})
}

func NewServer(database *db.DB, proxy_manager *proxy.ProxyManager, tun_manager *tunmode.TunModeManager, stop_sig chan<- bool, missingBinaries []MissingBinary) *Server {
	return &Server{
		DB:              database,
		clients:         make(map[string]*clientConn),
		proxy_manager:   proxy_manager,
		tun_manager:     tun_manager,
		stop_sig:        stop_sig,
		missingBinaries: missingBinaries,
	}
}

func (s *Server) Start() {
	app_config := appconfig.GetConfig()

	go s.handleTunModeStatusChange()
	go s.handleStatusChange()
	go s.handleTestResults()
	go s.handleTrafficSamples()
	s.handleXrayStatus()

	// If the proxy subprocess dies on its own, the TUN device must not be left
	// half-configured. The kill-switch (when enabled) is already armed and is
	// deliberately left in place: a crash is exactly when it must keep holding.
	s.proxy_manager.SetUnexpectedExitHandler(func(reason string) {
		cmd.ConnectionMutex.Lock()
		defer cmd.ConnectionMutex.Unlock()
		if s.proxy_manager.GetStatus().Reason != reason {
			return
		}
		if err := s.tun_manager.StopIfActive(); err != nil {
			logger.Warn("proxy exit TUN cleanup:", err)
			reason += "; TUN cleanup failed"
		}
		s.Broadcast(lib.CreateJsonNotification("warn", structs.Warning{Key: "proxy-exited", Content: reason}))
	})

	// clientID must be unique per connection. UDS peers all report the same
	// (empty) RemoteAddr, so fall back to a monotonic counter when the address
	// is not distinguishing.
	udsSlots := make(chan struct{}, maxUDSClients)
	tcpSlots := make(chan struct{}, maxTCPClients)

	// Unix domain socket — the secure default transport. Access is gated by
	// filesystem permissions (0600, user-owned dir), so only the owning user
	// can command the cap_net_admin-holding core.
	sockPath := appconfig.SocketPath()
	if err := utils.EnsurePrivateDir(filepath.Dir(sockPath), os.Getuid()); err != nil {
		logger.Fatal("refusing to use an unsafe socket directory:", err)
	}
	// Remove a stale socket left by a previous core. A live one must never be
	// replaced: a core from an older build holds no flock, and stealing its
	// socket would leave two daemons fighting over the same TUN/firewall state.
	if utils.SocketIsLive(sockPath) {
		logger.Warn("refusing to replace a live core socket at ", sockPath)
		os.Exit(0) // this process is a redundant instance; nothing of ours exists yet
	}
	_ = os.Remove(sockPath)
	if uds, err := net.Listen("unix", sockPath); err != nil {
		logger.Fatal("failed to listen on unix socket:", err)
	} else {
		if err := os.Chmod(sockPath, 0600); err != nil {
			logger.Warn("failed to chmod socket:", err)
		}
		logger.Infof("listening on unix socket %s", sockPath)
		go s.acceptLoop(uds, "uds", udsSlots)
	}

	// Legacy TCP — opt-in only (remote/advanced use). Every TCP client must
	// prove knowledge of the per-user token before it can issue commands.
	if app_config.TCPEnabled {
		token, err := appconfig.EnsureIPCToken()
		if err != nil {
			logger.Error("TCP IPC disabled: cannot create authentication token:", err)
		} else {
			s.tcpToken = token
		}
	}
	if app_config.TCPEnabled && s.tcpToken != "" {
		port := app_config.CoreTCPPort
		if listen4, err := net.Listen("tcp4", fmt.Sprintf("127.0.0.1:%d", port)); err != nil {
			logger.Warn("failed to listen on IPv4:", err)
		} else {
			go s.acceptLoop(listen4, "tcp4", tcpSlots)
		}
		if listen6, err := net.Listen("tcp6", fmt.Sprintf("[::1]:%d", port)); err != nil {
			logger.Warn("failed to listen on IPv6:", err)
		} else {
			go s.acceptLoop(listen6, "tcp6", tcpSlots)
		}
		logger.Infof("listening on tcp port %d (v4 + v6)", port)
	}
}

func (s *Server) acceptLoop(listener net.Listener, kind string, slots chan struct{}) {
	for {
		conn, err := listener.Accept()
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				return
			}
			logger.Warn("failed to accept connection:", err)
			continue
		}
		select {
		case slots <- struct{}{}:
		default:
			logger.Warnf("connection limit reached for %s, closing %s", kind, conn.RemoteAddr())
			_ = conn.Close()
			continue
		}

		cc := newClientConn(conn)
		clientID := fmt.Sprintf("%s#%d:%s", kind, s.idSeq.Add(1), conn.RemoteAddr())
		go s.serveAccepted(cc, clientID, kind != "uds", slots)
	}
}

func (s *Server) serveAccepted(cc *clientConn, clientID string, requireAuth bool, slots chan struct{}) {
	defer func() { <-slots }()
	s.handleConnection(cc, clientID, requireAuth)
}

// Broadcast enqueues msg onto every client's outbound channel non-blockingly.
// A client whose channel is full (slow reader) is dropped — its goroutine
// will close the connection on the next failed write. We never block inside
// the server mutex, so a stuck client can't deadlock the rest of the system.
func (s *Server) Broadcast(msg []byte) {
	s.mutex.Lock()
	defer s.mutex.Unlock()

	for id, cc := range s.clients {
		select {
		case cc.out <- msg:
		default:
			// Client is too far behind — drop it. The writeLoop will detect
			// the closed channel / failed write and tear down the conn.
			logger.Warnf("dropping slow client %s (outbound queue full)", id)
			cc.shutdown()
			delete(s.clients, id)
		}
	}
}

func peerUID(conn net.Conn) (uint32, bool) {
	uc, ok := conn.(*net.UnixConn)
	if !ok {
		return 0, false
	}
	raw, err := uc.SyscallConn()
	if err != nil {
		return 0, false
	}
	var uid uint32
	var found bool
	if err := raw.Control(func(fd uintptr) {
		cred, err := unix.GetsockoptUcred(int(fd), unix.SOL_SOCKET, unix.SO_PEERCRED)
		if err == nil && cred != nil {
			uid, found = cred.Uid, true
		}
	}); err != nil {
		return 0, false
	}
	return uid, found
}

func (s *Server) handleConnection(cc *clientConn, clientID string, requireAuth bool) {
	conn := cc.conn
	defer func() {
		cc.shutdown()
		s.mutex.Lock()
		if cur, ok := s.clients[clientID]; ok && cur == cc {
			delete(s.clients, clientID)
		}
		s.mutex.Unlock()
	}()

	if !requireAuth {
		if uid, ok := peerUID(conn); ok && uid != uint32(os.Getuid()) {
			logger.Warnf("UDS client rejected: peer uid %d != %d", uid, os.Getuid())
			return
		}
	}

	reader := bufio.NewReader(conn)
	if requireAuth && !s.authenticateTCP(cc, reader) {
		return
	}

	// Pre-flight unicast: warn this newly-connected client about any external
	// binaries the core needs but couldn't find at startup. Sent directly to
	// cc.out (NOT Broadcast) so each new TUI gets the message exactly once on
	// connect — without it, the user has no idea why hy2/TUN tests silently
	// fail until they read core.log.
	if len(s.missingBinaries) > 0 {
		sendMissingBinaryWarnings(cc, s.missingBinaries)
	}

	// Register only after authentication and preflight. Until this point the
	// client must not receive broadcasts (they may contain profile URIs and
	// subscription tokens). Registration must happen before the read loop:
	// handlers broadcast replies to the requesting client too, and a TUI attach
	// would otherwise miss its own full application-state.
	s.mutex.Lock()
	s.clients[clientID] = cc
	s.mutex.Unlock()

	baseHandler := cmd.Cmd{DB: s.DB, Broadcast: s.Broadcast, TunManager: s.tun_manager}

	for {
		raw_tcp_message, err := readTCPMessage(reader)
		if err != nil {
			if isExpectedDisconnect(err) {
				logger.Debug("IPC client disconnected:", err)
			} else {
				logger.Warn("Failed to read message:", err)
			}
			return
		}

		// Each request gets its own copy: async commands (test-profile,
		// test-group, update-subscription) outlive this iteration and must not
		// read the id of a later request.
		handler := baseHandler
		handler.RequestID = raw_tcp_message.ID
		handler.Reply = func(msg string, obj any) {
			cc.enqueue(lib.CreateJsonNotificationWithID(msg, obj, raw_tcp_message.ID))
		}
		// Name and id only: payloads may contain subscription URIs/tokens.
		logger.Debugf("ipc: %s (id=%q) from %s", raw_tcp_message.Msg, raw_tcp_message.ID, conn.RemoteAddr())
		if raw_tcp_message.WantResult {
			if strings.TrimSpace(raw_tcp_message.ID) == "" || !supportsOperationResult(raw_tcp_message.Msg) {
				cc.enqueue(lib.CreateJsonNotificationWithID("warn", structs.Warning{
					Key: "invalid-request", Content: "want_result requires an id and a connection operation",
				}, raw_tcp_message.ID))
				continue
			}
			handler.OperationReply = func(result structs.OperationResult) {
				cc.enqueue(lib.CreateJsonNotificationWithID("operation-result", result, raw_tcp_message.ID))
			}
		}
		object := handler.OperationReply == nil || bytes.HasPrefix(bytes.TrimSpace(raw_tcp_message.Data), []byte("{"))
		if !object || !s.dispatch(handler, raw_tcp_message) {
			if handler.OperationReply != nil {
				handler.OperationReply(structs.OperationResult{
					Operation:        raw_tcp_message.Msg,
					ConnectionStatus: s.proxy_manager.GetStatus(), TunEnabled: s.tun_manager.IsEnabledLocked(),
					Error: &structs.Warning{Key: "invalid-request", Content: "invalid operation payload"},
				})
				continue
			}
			return
		}
	}
}

func supportsOperationResult(operation string) bool {
	switch operation {
	case "connect", "disconnect", "enable-tun", "disable-tun":
		return true
	default:
		return false
	}
}

func (c *clientConn) enqueue(frame []byte) {
	select {
	case c.out <- frame:
	default:
		c.shutdown()
	}
}
