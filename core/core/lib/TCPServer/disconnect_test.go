package TCPServer

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"strings"
	"syscall"
	"testing"
	"time"

	"whoisthat-core/lib/logger"
	"whoisthat-core/lib/version"
)

func TestIsExpectedDisconnect(t *testing.T) {
	expected := []error{
		io.EOF,
		net.ErrClosed,
		syscall.ECONNRESET,
		syscall.EPIPE,
		fmt.Errorf("read: %w", syscall.ECONNRESET),
		&net.OpError{Op: "read", Net: "unix", Err: os.NewSyscallError("read", syscall.ECONNRESET)},
	}
	for _, err := range expected {
		if !isExpectedDisconnect(err) {
			t.Errorf("isExpectedDisconnect(%v) = false, want true", err)
		}
	}

	unexpected := []error{
		io.ErrUnexpectedEOF,
		errors.New("invalid frame length"),
		fmt.Errorf("invalid JSON: %w", errors.New("unexpected end of JSON input")),
	}
	for _, err := range unexpected {
		if isExpectedDisconnect(err) {
			t.Errorf("isExpectedDisconnect(%v) = true, want false", err)
		}
	}
}

type errReadConn struct {
	net.Conn
	err error
}

func (c errReadConn) Read([]byte) (int, error) {
	return 0, c.err
}

func captureLogs(t *testing.T) *bytes.Buffer {
	t.Helper()
	oldWriter := log.Writer()
	oldFlags := log.Flags()
	var buf bytes.Buffer
	log.SetOutput(&buf)
	log.SetFlags(0)
	logger.SetLevel("warn")
	t.Cleanup(func() {
		log.SetOutput(oldWriter)
		log.SetFlags(oldFlags)
		logger.SetLevel("")
	})
	return &buf
}

func TestHandleConnectionExpectedDisconnectDoesNotWarn(t *testing.T) {
	buf := captureLogs(t)

	server, client := net.Pipe()
	defer client.Close()
	cc := newClientConn(errReadConn{Conn: server, err: syscall.ECONNRESET})
	s := newTestServer()
	s.handleConnection(cc, "reset", false)

	if strings.Contains(buf.String(), "[WARN]") {
		t.Fatalf("expected peer reset must not log WARN, got %q", buf.String())
	}
	if strings.Contains(buf.String(), "[DEBU] IPC client disconnected") {
		t.Fatalf("debug line must be filtered at default level, got %q", buf.String())
	}

	logger.SetLevel("debug")
	server2, client2 := net.Pipe()
	defer client2.Close()
	cc2 := newClientConn(errReadConn{Conn: server2, err: syscall.ECONNRESET})
	s.handleConnection(cc2, "reset-debug", false)
	if !strings.Contains(buf.String(), "[DEBU] IPC client disconnected") {
		t.Fatalf("expected debug disconnect log, got %q", buf.String())
	}
}

func TestHandleConnectionUnexpectedReadErrorStillWarns(t *testing.T) {
	buf := captureLogs(t)
	logger.SetLevel("warn")

	server, client := net.Pipe()
	defer client.Close()
	cc := newClientConn(errReadConn{Conn: server, err: errors.New("broken frame")})
	s := newTestServer()
	s.handleConnection(cc, "broken", false)

	if !strings.Contains(buf.String(), "[WARN] Failed to read message: broken frame") {
		t.Fatalf("expected WARN for unexpected read error, got %q", buf.String())
	}
}

func TestHandleConnectionNetClosedDoesNotWarn(t *testing.T) {
	buf := captureLogs(t)

	server, client := net.Pipe()
	defer client.Close()
	cc := newClientConn(errReadConn{Conn: server, err: net.ErrClosed})
	s := newTestServer()
	s.handleConnection(cc, "closed", false)

	if strings.Contains(buf.String(), "[WARN]") {
		t.Fatalf("closed connection must not log WARN, got %q", buf.String())
	}
}

func TestTCPAuthExpectedDisconnectDoesNotWarn(t *testing.T) {
	buf := captureLogs(t)
	logger.SetLevel("warn")

	server, client := net.Pipe()
	defer client.Close()
	cc := newClientConn(errReadConn{Conn: server, err: syscall.ECONNRESET})
	defer closeClient(cc)
	s := &Server{tcpToken: "secret"}
	if s.authenticateTCP(cc, bufio.NewReader(cc.conn)) {
		t.Fatal("authenticateTCP accepted a reset connection")
	}
	if strings.Contains(buf.String(), "[WARN]") {
		t.Fatalf("expected pre-hello reset must not log WARN, got %q", buf.String())
	}
}

func TestTCPAuthInvalidTokenStillWarns(t *testing.T) {
	buf := captureLogs(t)
	logger.SetLevel("warn")

	server, client := net.Pipe()
	defer client.Close()
	cc := newClientConn(server)
	defer closeClient(cc)
	s := &Server{tcpToken: "secret"}

	done := make(chan bool, 1)
	go func() {
		done <- s.authenticateTCP(cc, bufio.NewReader(server))
	}()
	writeFramed(t, client, []byte(fmt.Sprintf(
		`{"msg":"hello","data":{"token":"wrong","protocol_version":%d}}`, version.ProtocolVersion)))
	if payload, ok := readFramed(t, client, time.Second); !ok || !strings.Contains(string(payload), "hello-error") {
		t.Fatalf("auth response = %q, want hello-error", payload)
	}
	if <-done {
		t.Fatal("authenticateTCP accepted an invalid token")
	}
	if !strings.Contains(buf.String(), "[WARN] TCP IPC: rejected client") {
		t.Fatalf("expected WARN for invalid token, got %q", buf.String())
	}
}
