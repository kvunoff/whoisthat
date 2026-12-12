package TCPServer

import (
	"bufio"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"whoisthat-core/lib/version"
)

// newTestServer returns a Server with an empty clients map. DB and managers
// stay nil: the tests below never reach command dispatch, only Broadcast and
// connection lifecycle.
func newTestServer() *Server {
	return &Server{
		clients: make(map[string]*clientConn),
	}
}

// closeClient tears down a test clientConn deterministically: shutdown closes
// stop so writeLoop exits, and closes the underlying conn idempotently.
func closeClient(cc *clientConn) {
	if cc == nil {
		return
	}
	cc.shutdown()
}

// drainingReader pulls everything the writeLoop writes to its pipe end and
// discards it, keeping the outbound queue from filling up (the "fast" client).
func drainingReader(t *testing.T, r net.Conn) {
	t.Helper()
	go func() {
		_, _ = io.Copy(io.Discard, r)
	}()
}

// readFramed reads one 4-byte-length-prefixed message from r. Returns the
// payload, or an error if the framing/timeout fails.
func readFramed(t *testing.T, r net.Conn, timeout time.Duration) ([]byte, bool) {
	t.Helper()
	_ = r.SetReadDeadline(time.Now().Add(timeout))
	lengthBuf := make([]byte, 4)
	if _, err := io.ReadFull(r, lengthBuf); err != nil {
		return nil, false
	}
	length := binary.BigEndian.Uint32(lengthBuf)
	payload := make([]byte, length)
	if _, err := io.ReadFull(r, payload); err != nil {
		return nil, false
	}
	return payload, true
}

// TestBroadcast_FramingExact verifies the writeLoop emits the documented wire
// format (4-byte big-endian length + payload) using a single reader, and that
// every broadcast to a draining client is delivered in order.
func TestBroadcast_FramingExact(t *testing.T) {
	s := newTestServer()
	a, b := net.Pipe()
	defer a.Close()
	defer b.Close()

	cc := newClientConn(a)
	defer closeClient(cc)
	s.clients["c1"] = cc

	payloads := [][]byte{[]byte(`{"k":"v"}`), []byte("hello"), []byte(`{"x":1}`)}
	for _, p := range payloads {
		s.Broadcast(p)
	}

	for _, want := range payloads {
		got, ok := readFramed(t, b, time.Second)
		if !ok {
			t.Fatal("did not receive a framed message")
		}
		if string(got) != string(want) {
			t.Fatalf("payload = %q, want %q", got, want)
		}
	}
}

// TestBroadcast_DropsSlowClient: a client whose outbound queue is full must be
// dropped by Broadcast (removed from map + shutdown conn) rather than blocking.
//
// We construct the clientConn WITHOUT starting its writeLoop and pre-fill out
// to exactly its capacity, so the "queue full" condition is deterministic
// rather than a race with the writeLoop draining into net.Pipe.
func TestBroadcast_DropsSlowClient(t *testing.T) {
	s := newTestServer()
	a, b := net.Pipe()
	defer b.Close()

	cc := &clientConn{conn: a, out: make(chan []byte, 64), stop: make(chan struct{})} // no writeLoop goroutine
	s.clients["slow"] = cc

	// Fill the queue to capacity.
	for i := 0; i < cap(cc.out); i++ {
		cc.out <- []byte("x")
	}
	// The next Broadcast must find the queue full and drop the client.
	s.Broadcast([]byte("overflow"))

	s.mutex.Lock()
	_, present := s.clients["slow"]
	s.mutex.Unlock()
	if present {
		t.Fatal("expected slow client to be dropped from the map")
	}

	select {
	case <-cc.stop:
	default:
		t.Fatal("expected dropped client conn to be stopped (cc.stop)")
	}
}

// TestShutdown_Idempotent: concurrent shutdown calls on the same clientConn
// must not race or panic on a double-close (verified under -race).
func TestShutdown_Idempotent(t *testing.T) {
	a, _ := net.Pipe()
	defer a.Close()
	cc := newClientConn(a)
	defer closeClient(cc)

	const n = 50
	var wg sync.WaitGroup
	wg.Add(n)
	start := make(chan struct{})
	for i := 0; i < n; i++ {
		go func() {
			defer wg.Done()
			<-start
			cc.shutdown()
		}()
	}
	close(start)
	wg.Wait()

	select {
	case <-cc.stop:
	case <-time.After(time.Second):
		t.Fatal("cc.stop was not closed after shutdowns")
	}
	select {
	case <-cc.done:
	case <-time.After(time.Second):
		t.Fatal("writeLoop did not exit after shutdown")
	}
}

// TestHandleConnection_DeferDeleteGuard exercises the cur == cc pointer guard
// (TCPServer.go:154): when a new clientConn reuses a clientID, the old
// connection's deferred cleanup must NOT delete the replacement from the map.
func TestHandleConnection_DeferDeleteGuard(t *testing.T) {
	s := newTestServer()

	// Two pipes; both will be registered under the same clientID "dup".
	a1, b1 := net.Pipe()
	a2, b2 := net.Pipe()
	defer b1.Close()
	defer b2.Close()

	sig1 := newSignalConn(a1)
	cc1 := newClientConn(sig1)
	cc2 := newClientConn(a2)
	defer closeClient(cc2)

	handleReturned := make(chan struct{})
	go func() {
		s.handleConnection(cc1, "dup", false)
		close(handleReturned)
	}()

	// The first Read starts only after handleConnection registers the client
	// and parks in the read loop.
	waitSignal(t, sig1.readStart, "cc1 read loop")

	s.mutex.Lock()
	if s.clients["dup"] != cc1 {
		s.mutex.Unlock()
		t.Fatal("handleConnection did not register cc1 before the read loop")
	}
	// Reuse the id with the replacement clientConn.
	s.clients["dup"] = cc2
	s.mutex.Unlock()

	// Closing b1 causes cc1's read (handleConnection) to hit io.EOF and return.
	b1.Close()

	select {
	case <-handleReturned:
	case <-time.After(time.Second):
		t.Fatal("handleConnection did not return after conn closed")
	}

	// The deferred cleanup must have left the replacement in place.
	s.mutex.Lock()
	cur, ok := s.clients["dup"]
	s.mutex.Unlock()
	if !ok || cur != cc2 {
		t.Fatalf("clients[dup] = (%p, %v), want cc2 (%p)", cur, ok, cc2)
	}

	// Stop cc1's writeLoop goroutine deterministically.
	closeClient(cc1)
}

// TestBroadcast_ConcurrentManyClients hammers Broadcast against many clients
// under the race detector. Mix of draining and non-draining clients to also
// exercise the slow-drop path concurrently.
func TestBroadcast_ConcurrentManyClients(t *testing.T) {
	s := newTestServer()

	const numClients = 32
	conns := make([]*clientConn, 0, numClients)
	for i := 0; i < numClients; i++ {
		a, b := net.Pipe()
		if i%2 == 0 {
			drainingReader(t, b) // fast clients: drain
		}
		// slow clients: never read → some get dropped under load
		cc := newClientConn(a)
		conns = append(conns, cc)
		id := "c" + itoa(i)
		s.mutex.Lock()
		s.clients[id] = cc
		s.mutex.Unlock()
	}
	// Tear down every clientConn so no writeLoop goroutine outlives the test.
	t.Cleanup(func() {
		for _, cc := range conns {
			closeClient(cc)
		}
	})

	var wg sync.WaitGroup
	const senders = 8
	wg.Add(senders)
	start := make(chan struct{})
	for i := 0; i < senders; i++ {
		go func(seed int) {
			defer wg.Done()
			<-start
			for j := 0; j < 100; j++ {
				s.Broadcast([]byte{byte(seed), byte(j)})
			}
		}(i)
	}
	close(start)
	wg.Wait()

	// No assertion on final client count — slow clients may legitimately be
	// dropped. The point is that -race finds no data races and nothing deadlocks.
}

// itoa is a tiny strconv-free int→string for test IDs.
func itoa(i int) string {
	if i == 0 {
		return "0"
	}
	var buf [20]byte
	pos := len(buf)
	for i > 0 {
		pos--
		buf[pos] = byte('0' + i%10)
		i /= 10
	}
	return string(buf[pos:])
}

// TestBroadcast_FramingOverUnixSocket verifies the writeLoop's wire format is
// transport-agnostic: the same 4-byte-length-prefixed framing must round-trip
// over a real Unix domain socket (the new default IPC transport), not just
// net.Pipe. Uses a socketpair via net.Listen("unix").
func TestBroadcast_FramingOverUnixSocket(t *testing.T) {
	dir := t.TempDir()
	sockPath := dir + "/test.sock"

	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatalf("listen unix: %v", err)
	}
	defer ln.Close()

	accepted := make(chan net.Conn, 1)
	go func() {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		accepted <- c
	}()

	client, err := net.Dial("unix", sockPath)
	if err != nil {
		t.Fatalf("dial unix: %v", err)
	}
	defer client.Close()

	var server net.Conn
	select {
	case server = <-accepted:
	case <-time.After(time.Second):
		t.Fatal("accept timed out")
	}
	defer server.Close()

	s := newTestServer()
	cc := newClientConn(server)
	defer closeClient(cc)
	s.clients["u1"] = cc

	payloads := [][]byte{[]byte(`{"msg":"hello"}`), []byte("second"), []byte(`{"x":42}`)}
	for _, p := range payloads {
		s.Broadcast(p)
	}
	for _, want := range payloads {
		got, ok := readFramed(t, client, time.Second)
		if !ok {
			t.Fatal("did not receive a framed message over unix socket")
		}
		if string(got) != string(want) {
			t.Fatalf("payload = %q, want %q", got, want)
		}
	}
}

func writeFramed(t *testing.T, w net.Conn, payload []byte) {
	t.Helper()
	length := make([]byte, 4)
	binary.BigEndian.PutUint32(length, uint32(len(payload)))
	if _, err := w.Write(length); err != nil {
		t.Fatalf("write length: %v", err)
	}
	if _, err := w.Write(payload); err != nil {
		t.Fatalf("write payload: %v", err)
	}
}

func TestTCPAuthRequiresToken(t *testing.T) {
	hello := func(token string) string {
		return fmt.Sprintf(`{"msg":"hello","data":{"token":%q,"protocol_version":%d}}`,
			token, version.ProtocolVersion)
	}
	tests := []struct {
		name    string
		payload string
		ok      bool
	}{
		{"valid", hello("secret"), true},
		{"bad-token", hello("wrong"), false},
		{"bad-protocol", `{"msg":"hello","data":{"token":"secret","protocol_version":2}}`, false},
		{"wrong-message", `{"msg":"connect","data":{}}`, false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server, client := net.Pipe()
			defer server.Close()
			defer client.Close()

			s := &Server{tcpToken: "secret"}
			cc := newClientConn(server)
			defer closeClient(cc)

			done := make(chan bool, 1)
			go func() {
				done <- s.authenticateTCP(cc, bufio.NewReader(server))
			}()

			writeFramed(t, client, []byte(tt.payload))
			payload, got := readFramed(t, client, time.Second)
			if !got {
				t.Fatal("no handshake response")
			}
			if tt.ok {
				if string(payload) == "" || !strings.Contains(string(payload), "hello-ok") {
					t.Fatalf("expected hello-ok, got %s", payload)
				}
			} else if !strings.Contains(string(payload), "hello-error") {
				t.Fatalf("expected hello-error, got %s", payload)
			}
			if authOK := <-done; authOK != tt.ok {
				t.Fatalf("authenticateTCP = %v, want %v", authOK, tt.ok)
			}
		})
	}
}

func TestTCPAuthRejectsOversizedHello(t *testing.T) {
	server, client := net.Pipe()
	defer server.Close()
	defer client.Close()

	s := &Server{tcpToken: "secret"}
	cc := newClientConn(server)
	defer closeClient(cc)

	done := make(chan bool, 1)
	go func() {
		done <- s.authenticateTCP(cc, bufio.NewReader(server))
	}()

	var length [4]byte
	binary.BigEndian.PutUint32(length[:], MaxHelloSize+1)
	if _, err := client.Write(length[:]); err != nil {
		t.Fatalf("write length: %v", err)
	}

	select {
	case ok := <-done:
		if ok {
			t.Fatal("oversized hello accepted")
		}
	case <-time.After(time.Second):
		t.Fatal("authenticateTCP did not return")
	}
}

func TestAcceptLoop_FailedAuthNotRegistered(t *testing.T) {
	s := newTestServer()
	s.tcpToken = "secret"

	ln := newTestListener()
	slots := make(chan struct{}, 1)
	acceptDone := make(chan struct{})
	go func() {
		s.acceptLoop(ln, "tcp", slots)
		close(acceptDone)
	}()

	server, client := net.Pipe()
	target := newSignalConn(server)
	t.Cleanup(func() {
		_ = client.Close()
		_ = ln.Close()
		select {
		case <-acceptDone:
		case <-time.After(time.Second):
			t.Error("acceptLoop did not exit")
		}
	})

	ln.conns <- target
	waitSignal(t, target.readStart, "auth read")

	hello := fmt.Sprintf(
		`{"msg":"hello","data":{"token":"wrong","protocol_version":%d}}`,
		version.ProtocolVersion,
	)
	writeFramed(t, client, []byte(hello))
	if got, ok := readFramed(t, client, time.Second); !ok || !strings.Contains(string(got), "hello-error") {
		t.Fatalf("auth response = %q, want hello-error", got)
	}
	waitSignal(t, target.closed, "auth rejection close")

	s.mutex.Lock()
	n := len(s.clients)
	s.mutex.Unlock()
	if n != 0 {
		t.Fatalf("failed auth left %d registered clients", n)
	}
}

func TestAcceptLoop_RejectsOverLimit(t *testing.T) {
	s := newTestServer()
	ln := newTestListener()
	slots := make(chan struct{}, 1)
	acceptDone := make(chan struct{})
	go func() {
		s.acceptLoop(ln, "uds", slots)
		close(acceptDone)
	}()

	a1, b1 := net.Pipe()
	c1 := newSignalConn(a1)
	a2, b2 := net.Pipe()
	c2 := newSignalConn(a2)

	t.Cleanup(func() {
		_ = b1.Close()
		_ = b2.Close()
		_ = ln.Close()
		select {
		case <-c1.closed:
		case <-time.After(time.Second):
			t.Error("first handler did not shut down")
		}
		select {
		case <-acceptDone:
		case <-time.After(time.Second):
			t.Error("acceptLoop did not exit")
		}
	})

	ln.conns <- c1
	waitSignal(t, c1.readStart, "first UDS read")

	ln.conns <- c2
	waitSignal(t, c2.closed, "over-limit close")
	select {
	case <-c2.readStart:
		t.Fatal("over-limit connection reached the handler")
	default:
	}
}

func TestAcceptLoop_LimitsAreIndependent(t *testing.T) {
	s := newTestServer()
	tcpLn := newTestListener()
	udsLn := newTestListener()
	tcpSlots := make(chan struct{}, 1)
	tcpSlots <- struct{}{}
	udsSlots := make(chan struct{}, 1)
	tcpDone := make(chan struct{})
	udsDone := make(chan struct{})
	go func() {
		s.acceptLoop(tcpLn, "tcp", tcpSlots)
		close(tcpDone)
	}()
	go func() {
		s.acceptLoop(udsLn, "uds", udsSlots)
		close(udsDone)
	}()

	tcpServer, tcpClient := net.Pipe()
	tcpSig := newSignalConn(tcpServer)
	udsServer, udsClient := net.Pipe()
	udsSig := newSignalConn(udsServer)

	t.Cleanup(func() {
		_ = tcpClient.Close()
		_ = udsClient.Close()
		_ = tcpLn.Close()
		_ = udsLn.Close()
		select {
		case <-udsSig.closed:
		case <-time.After(time.Second):
			t.Error("UDS handler did not shut down")
		}
		select {
		case <-tcpDone:
		case <-time.After(time.Second):
			t.Error("TCP acceptLoop did not exit")
		}
		select {
		case <-udsDone:
		case <-time.After(time.Second):
			t.Error("UDS acceptLoop did not exit")
		}
	})

	tcpLn.conns <- tcpSig
	waitSignal(t, tcpSig.closed, "TCP rejection")

	udsLn.conns <- udsSig
	waitSignal(t, udsSig.readStart, "UDS accepted")
}

func TestServeAccepted_ReleasesSlot(t *testing.T) {
	s := newTestServer()
	server, client := net.Pipe()
	_ = client.Close()
	cc := newClientConn(server)
	defer closeClient(cc)

	slots := make(chan struct{}, 1)
	slots <- struct{}{}
	s.serveAccepted(cc, "uds#1", false, slots)

	select {
	case <-slots:
		t.Fatal("serveAccepted did not release the slot")
	default:
	}
}

func TestShutdown_StopsWriteLoop(t *testing.T) {
	a, _ := net.Pipe()
	cc := newClientConn(a)
	cc.shutdown()

	select {
	case <-cc.done:
	case <-time.After(time.Second):
		t.Fatal("writeLoop did not exit after shutdown")
	}
}

// testListener lets tests feed accepted connections deterministically instead
// of racing a real listener. acceptLoop only needs net.Listener.
type testListener struct {
	conns  chan net.Conn
	closed chan struct{}
	once   sync.Once
}

func newTestListener() *testListener {
	return &testListener{
		conns:  make(chan net.Conn),
		closed: make(chan struct{}),
	}
}

func (l *testListener) Accept() (net.Conn, error) {
	select {
	case conn := <-l.conns:
		return conn, nil
	case <-l.closed:
		return nil, net.ErrClosed
	}
}

func (l *testListener) Close() error {
	l.once.Do(func() { close(l.closed) })
	return nil
}

func (l *testListener) Addr() net.Addr { return testAddr{} }

type testAddr struct{}

func (testAddr) Network() string { return "test" }
func (testAddr) String() string  { return "test" }

// signalConn reports the first Read (handler reached auth/read-loop) and Close
// (accept loop rejected the connection or the handler shut it down).
type signalConn struct {
	net.Conn
	readOnce  sync.Once
	readStart chan struct{}
	closeOnce sync.Once
	closed    chan struct{}
}

func newSignalConn(conn net.Conn) *signalConn {
	return &signalConn{
		Conn:      conn,
		readStart: make(chan struct{}),
		closed:    make(chan struct{}),
	}
}

func (c *signalConn) Read(p []byte) (int, error) {
	c.readOnce.Do(func() { close(c.readStart) })
	return c.Conn.Read(p)
}

func (c *signalConn) Close() error {
	c.closeOnce.Do(func() { close(c.closed) })
	return c.Conn.Close()
}

func waitSignal(t *testing.T, ch <-chan struct{}, name string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(time.Second):
		t.Fatalf("timed out waiting for %s", name)
	}
}

func waitClientCount(t *testing.T, s *Server, want int) {
	t.Helper()
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		s.mutex.Lock()
		n := len(s.clients)
		s.mutex.Unlock()
		if n == want {
			return
		}
		time.Sleep(time.Millisecond)
	}
	s.mutex.Lock()
	n := len(s.clients)
	s.mutex.Unlock()
	t.Fatalf("client count = %d, want %d", n, want)
}

func TestAcceptLoop_NoPreAuthBroadcast(t *testing.T) {
	s := newTestServer()
	s.tcpToken = "secret"
	s.missingBinaries = []MissingBinary{{Name: "xray", Hint: "missing"}}

	ln := newTestListener()
	slots := make(chan struct{}, 1)
	acceptDone := make(chan struct{})
	go func() {
		s.acceptLoop(ln, "tcp", slots)
		close(acceptDone)
	}()

	// Control client is already registered and proves Broadcast delivers.
	controlServer, controlClient := net.Pipe()
	control := newClientConn(controlServer)
	s.mutex.Lock()
	s.clients["control"] = control
	s.mutex.Unlock()

	targetServer, targetClient := net.Pipe()
	target := newSignalConn(targetServer)

	t.Cleanup(func() {
		_ = targetClient.Close()
		_ = controlClient.Close()
		closeClient(control)

		select {
		case <-target.closed:
		case <-time.After(time.Second):
			t.Error("target handler did not shut down")
		}
		_ = ln.Close()
		select {
		case <-acceptDone:
		case <-time.After(time.Second):
			t.Error("acceptLoop did not exit")
		}
	})

	ln.conns <- target
	waitSignal(t, target.readStart, "target auth read")

	s.mutex.Lock()
	n := len(s.clients)
	s.mutex.Unlock()
	if n != 1 {
		t.Fatalf("target registered before auth: %d clients", n)
	}

	pre := []byte(`{"msg":"pre-auth","data":{}}`)
	s.Broadcast(pre)
	if got, ok := readFramed(t, controlClient, time.Second); !ok || string(got) != string(pre) {
		t.Fatalf("control did not receive pre-auth frame: %q", got)
	}
	if got, ok := readFramed(t, targetClient, 100*time.Millisecond); ok {
		t.Fatalf("target received pre-auth frame: %q", got)
	}
	_ = targetClient.SetReadDeadline(time.Time{})

	hello := fmt.Sprintf(
		`{"msg":"hello","data":{"token":"secret","protocol_version":%d}}`,
		version.ProtocolVersion,
	)
	writeFramed(t, targetClient, []byte(hello))
	if got, ok := readFramed(t, targetClient, time.Second); !ok || !strings.Contains(string(got), `"hello-ok"`) {
		t.Fatalf("first frame after hello = %q, want hello-ok", got)
	}
	if got, ok := readFramed(t, targetClient, time.Second); !ok || !strings.Contains(string(got), "missing-binary-xray") {
		t.Fatalf("preflight frame = %q, want missing-binary-xray", got)
	}

	waitClientCount(t, s, 2)

	post := []byte(`{"msg":"post-auth","data":{}}`)
	s.Broadcast(post)
	if got, ok := readFramed(t, targetClient, time.Second); !ok || string(got) != string(post) {
		t.Fatalf("target did not receive post-auth frame: %q", got)
	}
}
