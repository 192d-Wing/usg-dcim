package httpx

import (
	"bufio"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestNewServer(t *testing.T) {
	srv := NewServer(":0", http.NotFoundHandler())
	if srv.ReadHeaderTimeout <= 0 || srv.IdleTimeout <= 0 {
		t.Errorf("header %v, idle %v: both must be set", srv.ReadHeaderTimeout, srv.IdleTimeout)
	}
	if least := srv.ReadHeaderTimeout + RequestTimeout; srv.ReadTimeout <= least {
		t.Errorf("ReadTimeout %v: must be set and above %v, or it cancels requests still being handled", srv.ReadTimeout, least)
	}
}

// A body that never arrives in full ends with ReadTimeout.
func TestNewServer_UnfinishedBody(t *testing.T) {
	srv := NewServer("", LimitBody(func(*http.Request) int64 { return MiB })(http.NotFoundHandler()))
	srv.ReadTimeout = 200 * time.Millisecond
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = srv.Serve(l) }()
	defer srv.Close()
	conn, err := net.Dial("tcp", l.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
	if _, err := io.WriteString(conn, "POST / HTTP/1.1\r\nHost: x\r\nContent-Length: 100\r\n\r\nabc"); err != nil {
		t.Fatal(err)
	}
	answer, err := io.ReadAll(bufio.NewReader(conn)) // until the server closes
	if err != nil || !strings.HasPrefix(string(answer), "HTTP/1.1 400 ") {
		t.Errorf("%v, %q", err, answer)
	}
}
