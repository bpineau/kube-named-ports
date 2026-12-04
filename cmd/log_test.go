package cmd

import (
	"errors"
	"net"
	"strings"
	"testing"
	"time"
)

func TestSyslogSeverity(t *testing.T) {
	conn, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	logger, closer, err := (logOptions{Level: "trace", Output: "syslog", Server: conn.LocalAddr().String()}).logger()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = closer.Close() })
	logger.Error(errors.New("quota exceeded"), "sync failed")
	logger.V(2).Info("trace detail")
	if err := conn.SetReadDeadline(time.Now().Add(2 * time.Second)); err != nil {
		t.Fatal(err)
	}
	var packet [2048]byte
	// PRI is LOG_USER (8) plus LOG_ERR (3) or LOG_DEBUG (7).
	for _, want := range []struct{ prefix, message string }{{"<11>", "quota exceeded"}, {"<15>", "trace detail"}} {
		n, _, err := conn.ReadFrom(packet[:])
		if err != nil {
			t.Fatal(err)
		}
		if got := string(packet[:n]); !strings.HasPrefix(got, want.prefix) || !strings.Contains(got, want.message) {
			t.Fatalf("unexpected syslog datagram %q", got)
		}
	}
}
