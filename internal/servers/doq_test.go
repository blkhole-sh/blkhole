package servers

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math/big"
	"os"
	"sync"
	"testing"
	"testing/iotest"
	"time"

	"github.com/blkhole-sh/blkhole/internal/services"
	"github.com/miekg/dns"
	"github.com/quic-go/quic-go"
)

// mockResolver records the device hash it was called with. Resolve runs on a
// server goroutine while the tests read the hash, hence the mutex.
type mockResolver struct {
	mu            sync.Mutex
	deviceHash    string
	responseRcode int
}

func (m *mockResolver) Resolve(msg *dns.Msg, deviceHash string) (*dns.Msg, error) {
	m.mu.Lock()
	m.deviceHash = deviceHash
	m.mu.Unlock()
	resp := new(dns.Msg)
	resp.SetRcode(msg, m.responseRcode)
	rr, _ := dns.NewRR(msg.Question[0].Name + " 300 IN A 127.0.0.1")
	resp.Answer = append(resp.Answer, rr)
	return resp, nil
}

func (m *mockResolver) DeviceHash() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.deviceHash
}

func selfSignedTLSConfig(t *testing.T) *tls.Config {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "example.com"},
		DNSNames:     []string{"example.com", "*.example.com"},
		NotBefore:    time.Now(),
		NotAfter:     time.Now().Add(time.Hour),
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return &tls.Config{
		Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}},
	}
}

// startTestDoQ starts a DoQ server on an ephemeral UDP port and returns its address.
func startTestDoQ(t *testing.T, resolver services.Resolver) string {
	t.Helper()
	tlsConf := selfSignedTLSConfig(t)
	tlsConf.NextProtos = []string{"doq"}
	listener, err := quic.ListenAddr("127.0.0.1:0", tlsConf, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close() })

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go serveDoQ(ctx, listener, resolver, "example.com")

	return listener.Addr().String()
}

func dialTestDoQ(t *testing.T, addr, serverName string) *quic.Conn {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn, err := quic.DialAddr(ctx, addr, &tls.Config{
		InsecureSkipVerify: true,
		ServerName:         serverName,
		NextProtos:         []string{"doq"},
	}, nil)
	if err != nil {
		t.Fatalf("failed to dial doq server: %v", err)
	}
	t.Cleanup(func() { conn.CloseWithError(0, "") })
	return conn
}

// exchange sends a DoQ query on a new stream and returns the response.
func exchange(conn *quic.Conn, msg *dns.Msg) (*dns.Msg, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	stream, err := conn.OpenStreamSync(ctx)
	if err != nil {
		return nil, err
	}

	query, err := msg.Pack()
	if err != nil {
		return nil, err
	}
	if err := binary.Write(stream, binary.BigEndian, uint16(len(query))); err != nil {
		return nil, err
	}
	if _, err := stream.Write(query); err != nil {
		return nil, err
	}
	// Signal end of query with FIN (RFC 9250 section 4.2)
	if err := stream.Close(); err != nil {
		return nil, err
	}

	stream.SetReadDeadline(time.Now().Add(5 * time.Second))
	var length uint16
	if err := binary.Read(stream, binary.BigEndian, &length); err != nil {
		return nil, err
	}
	buf := make([]byte, length)
	if _, err := io.ReadFull(stream, buf); err != nil {
		return nil, err
	}

	var extra [1]byte
	if n, err := stream.Read(extra[:]); n != 0 || err != io.EOF {
		return nil, fmt.Errorf("expected response FIN, got %d bytes and error %v", n, err)
	}
	resp := new(dns.Msg)
	if err := resp.Unpack(buf); err != nil {
		return nil, err
	}
	return resp, nil
}

func TestDoQResolvesQuery(t *testing.T) {
	resolver := &mockResolver{}
	addr := startTestDoQ(t, resolver)
	conn := dialTestDoQ(t, addr, "abc123.example.com")

	msg := new(dns.Msg)
	msg.SetQuestion("test.example.org.", dns.TypeA)
	msg.Id = 0

	resp, err := exchange(conn, msg)
	if err != nil {
		t.Fatalf("doq exchange failed: %v", err)
	}
	if resp.Rcode != dns.RcodeSuccess {
		t.Errorf("expected NOERROR, got %s", dns.RcodeToString[resp.Rcode])
	}
	if len(resp.Answer) != 1 {
		t.Errorf("expected 1 answer, got %d", len(resp.Answer))
	}
	if resp.Id != 0 {
		t.Errorf("expected response message id 0, got %d", resp.Id)
	}
	if hash := resolver.DeviceHash(); hash != "abc123" {
		t.Errorf("expected device hash 'abc123' from SNI, got %q", hash)
	}
}

func TestDoQBareDomainHasNoDeviceHash(t *testing.T) {
	resolver := &mockResolver{deviceHash: "sentinel"}
	addr := startTestDoQ(t, resolver)
	conn := dialTestDoQ(t, addr, "example.com")

	msg := new(dns.Msg)
	msg.SetQuestion("test.example.org.", dns.TypeA)
	msg.Id = 0

	if _, err := exchange(conn, msg); err != nil {
		t.Fatalf("doq exchange failed: %v", err)
	}
	if hash := resolver.DeviceHash(); hash != "" {
		t.Errorf("expected empty device hash for bare domain, got %q", hash)
	}
}

func TestDoQRejectsNonZeroMessageID(t *testing.T) {
	resolver := &mockResolver{}
	addr := startTestDoQ(t, resolver)
	conn := dialTestDoQ(t, addr, "example.com")

	msg := new(dns.Msg)
	msg.SetQuestion("test.example.org.", dns.TypeA)
	msg.Id = 42

	_, err := exchange(conn, msg)
	if err == nil {
		t.Fatal("expected error for non-zero message id, got response")
	}
	var appErr *quic.ApplicationError
	if !errors.As(err, &appErr) {
		t.Fatalf("expected quic application error, got %v", err)
	}
	if appErr.ErrorCode != doqProtocolError {
		t.Errorf("expected DOQ_PROTOCOL_ERROR (2), got %d", appErr.ErrorCode)
	}
}

func testDoQFrame(t *testing.T) []byte {
	t.Helper()
	msg := new(dns.Msg).SetQuestion("example.org.", dns.TypeA)
	msg.Id = 0
	payload, err := msg.Pack()
	if err != nil {
		t.Fatal(err)
	}
	return append(binary.BigEndian.AppendUint16(nil, uint16(len(payload))), payload...)
}

func TestDoQInvalidFraming(t *testing.T) {
	frame := testDoQFrame(t)
	resolver := &mockResolver{deviceHash: "not called"}
	addr := startTestDoQ(t, resolver)
	for name, data := range map[string][]byte{
		"incomplete prefix": frame[:1],
		"incomplete body":   frame[:len(frame)-1],
		"trailing data":     append(frame, 0),
	} {
		t.Run(name, func(t *testing.T) {
			conn := dialTestDoQ(t, addr, "abc123.example.com")
			s, err := conn.OpenStreamSync(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			s.SetDeadline(time.Now().Add(2 * time.Second))
			if _, err := s.Write(data); err != nil {
				t.Fatal(err)
			}
			if err := s.Close(); err != nil {
				t.Fatal(err)
			}
			var b [1]byte
			_, err = s.Read(b[:])
			var appErr *quic.ApplicationError
			if !errors.As(err, &appErr) || appErr.ErrorCode != doqProtocolError {
				t.Fatalf("want DOQ_PROTOCOL_ERROR, got %v", err)
			}
			if resolver.DeviceHash() != "not called" {
				t.Fatal("resolved invalid frame")
			}
		})
	}
}

// Simulate deadline expiry precisely at FIN or halfway through a response write,
// without relying on QUIC flow control or sleeping for the production timeout.
type deadlineStream struct {
	io.Reader
	deadline              time.Time
	failWrite, writes     int
	closed                bool
	readReset, writeReset quic.StreamErrorCode
}

func (s *deadlineStream) SetDeadline(d time.Time) error { s.deadline = d; return nil }
func (s *deadlineStream) Read(b []byte) (int, error) {
	if s.deadline.IsZero() {
		return 0, errors.New("test stream read without a deadline")
	}
	return s.Reader.Read(b)
}
func (s *deadlineStream) Write(b []byte) (int, error) {
	s.writes++
	if s.writes == s.failWrite {
		return len(b) / 2, os.ErrDeadlineExceeded
	}
	return len(b), nil
}
func (s *deadlineStream) Close() error                          { s.closed = true; return nil }
func (s *deadlineStream) CancelRead(code quic.StreamErrorCode)  { s.readReset = code }
func (s *deadlineStream) CancelWrite(code quic.StreamErrorCode) { s.writeReset = code }

func TestDoQStreamCompletion(t *testing.T) {
	for _, tc := range []struct {
		name                  string
		end                   error
		failWrite             int
		closed                bool
		readReset, writeReset quic.StreamErrorCode
	}{
		{"separate FIN", io.EOF, 0, true, 0, 0},
		{"FIN timeout", os.ErrDeadlineExceeded, 0, false, doqRequestCancelled, doqRequestCancelled},
		{"partial prefix", io.EOF, 1, false, 0, doqInternalError},
		{"partial payload", io.EOF, 2, false, 0, doqInternalError},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := &deadlineStream{Reader: io.MultiReader(bytes.NewReader(testDoQFrame(t)), iotest.ErrReader(tc.end)), failWrite: tc.failWrite}
			r := &mockResolver{}
			handleDoQStream(nil, s, r, "registered")
			if s.deadline.IsZero() {
				t.Fatal("no stream deadline set")
			}
			if (r.DeviceHash() == "registered") != (tc.end == io.EOF) {
				t.Fatal("a request must have a FIN before resolution")
			}
			if s.closed != tc.closed || s.readReset != tc.readReset || s.writeReset != tc.writeReset {
				t.Fatalf("closed=%t, CancelRead=%d, CancelWrite=%d", s.closed, s.readReset, s.writeReset)
			}
		})
	}
}

func TestDoQUnencodableResponse(t *testing.T) {
	s := &deadlineStream{Reader: bytes.NewReader(testDoQFrame(t))}
	handleDoQStream(nil, s, &mockResolver{responseRcode: -1}, "registered")
	if s.closed || s.writes != 0 || s.writeReset != doqInternalError || s.readReset != 0 {
		t.Fatal("unencodable response must reset only the write side")
	}
}
