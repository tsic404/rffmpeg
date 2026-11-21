package worker

// Coverage for the two TLS findings on the proxy paths: the name the request
// used must reach the TLS layer (C-131), and a tunnel only counts as connected
// once the channel and its handshake completed (C-140/C-142).

import (
	"bufio"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/binary"
	"encoding/pem"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func testTLSCertificate(t *testing.T, name string) (tls.Certificate, *x509.CertPool) {
	cert, _, pool := testTLSCertificateWithKey(t, name, false)
	return cert, pool
}

// testClientCertificate returns a client-auth certificate. The observer test
// needs one to drive TLS 1.3 client authentication through the proxy.
func testClientCertificate(t *testing.T, name string) tls.Certificate {
	cert, _, _ := testTLSCertificateWithKey(t, name, true)
	return cert
}

func testTLSCertificateWithKey(t *testing.T, name string, client bool) (tls.Certificate, *ecdsa.PrivateKey, *x509.CertPool) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	usage := []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}
	if client {
		usage = []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: name},
		DNSNames:     []string{name},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage:  usage,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := tls.X509KeyPair(
		pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
		pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER}),
	)
	if err != nil {
		t.Fatal(err)
	}
	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	pool.AddCert(leaf)
	return cert, key, pool
}

// tlsReceiverFixture records the SNI of every completed handshake.
type tlsReceiverFixture struct {
	listener net.Listener
	mu       sync.Mutex
	names    []string
	accepted int
}

func startTLSReceiverFixture(t *testing.T, addr netip.Addr, cert tls.Certificate) *tlsReceiverFixture {
	t.Helper()
	raw, err := net.Listen("tcp", net.JoinHostPort(addr.String(), "0"))
	if err != nil {
		t.Fatalf("listen TLS receiver: %v", err)
	}
	fixture := &tlsReceiverFixture{listener: raw}
	config := &tls.Config{
		Certificates: []tls.Certificate{cert},
		GetConfigForClient: func(hello *tls.ClientHelloInfo) (*tls.Config, error) {
			fixture.mu.Lock()
			fixture.names = append(fixture.names, hello.ServerName)
			fixture.mu.Unlock()
			return nil, nil
		},
	}
	go func() {
		for {
			conn, err := raw.Accept()
			if err != nil {
				return
			}
			fixture.mu.Lock()
			fixture.accepted++
			fixture.mu.Unlock()
			go func(conn net.Conn) {
				defer conn.Close()
				tlsConn := tls.Server(conn, config)
				_ = tlsConn.SetDeadline(time.Now().Add(10 * time.Second))
				if err := tlsConn.Handshake(); err != nil {
					return
				}
				buf := make([]byte, 64)
				n, err := tlsConn.Read(buf)
				if err == nil && n > 0 {
					// A real receiver answers the protocol's first word. The
					// observer's TLS 1.3 verdict requires such a response, so a
					// fixture that reads and stays silent would model an
					// unresponsive endpoint, not a working push receiver.
					_, _ = tlsConn.Write([]byte("rffmpeg-receiver-ack"))
				}
			}(conn)
		}
	}()
	t.Cleanup(func() { raw.Close() })
	return fixture
}

func (f *tlsReceiverFixture) port() int {
	return f.listener.Addr().(*net.TCPAddr).Port
}

func (f *tlsReceiverFixture) serverNames() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.names...)
}

// dialCONNECT opens a tunnel through proxy and consumes the proxy's response
// head, leaving conn positioned at the first tunnelled byte.
func dialCONNECT(t *testing.T, proxyURL, target string) (net.Conn, *bufio.Reader, string) {
	t.Helper()
	conn, err := net.Dial("tcp", strings.TrimPrefix(proxyURL, "http://"))
	if err != nil {
		t.Fatalf("dial proxy: %v", err)
	}
	_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
	if _, err := fmt.Fprintf(conn, "CONNECT %s HTTP/1.1\r\nHost: %s\r\n\r\n", target, target); err != nil {
		conn.Close()
		t.Fatalf("write CONNECT: %v", err)
	}
	reader := bufio.NewReader(conn)
	status, err := reader.ReadString('\n')
	if err != nil {
		conn.Close()
		t.Fatalf("read CONNECT response: %v", err)
	}
	for {
		line, err := reader.ReadString('\n')
		if err != nil {
			conn.Close()
			t.Fatalf("read CONNECT headers: %v", err)
		}
		if line == "\r\n" || line == "\n" {
			break
		}
	}
	return conn, reader, strings.TrimSpace(status)
}

// TestJudgedProxyTLSKeepsRequestHostname is the C-131 assertion for the path
// TLS families now take: the socket lands on the judged address while SNI and
// certificate verification see the host the request named.
func TestJudgedProxyTLSKeepsRequestHostname(t *testing.T) {
	const requestName = "stream.example.test"
	addr := netip.MustParseAddr("127.0.0.1")
	cert, pool := testTLSCertificate(t, requestName)
	receiver := startTLSReceiverFixture(t, addr, cert)
	requestHost := net.JoinHostPort(requestName, strconv.Itoa(receiver.port()))
	out := jobOutput{target: "rtmps://" + requestHost + "/live"}

	ledger := newPushLedger()
	proxy, err := startJudgedHTTPProxy([]netip.Addr{addr}, requestHost, ledger)
	if err != nil {
		t.Fatal(err)
	}
	defer proxy.Close()

	// Open the attempt the way the worker does for a TLS family. The target
	// ffmpeg receives must still carry the request's host name; replacing it
	// with the relay address is exactly the defect this records (C-131).
	var w Worker
	attempt, err := w.openPushAttempt(out, out.pushTransport(), addr, proxy, ledger, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer attempt.close()
	if attempt.target != out.target {
		t.Fatalf("ffmpeg target = %q, want the request's own name %q", attempt.target, out.target)
	}

	conn, reader, status := dialCONNECT(t, proxy.URL(), requestHost)
	if !strings.Contains(status, " 200 ") {
		t.Fatalf("CONNECT status = %q, want 200", status)
	}
	tlsConn := tls.Client(&bufferedConn{Conn: conn, reader: reader},
		&tls.Config{ServerName: requestName, RootCAs: pool, MinVersion: tls.VersionTLS12})
	if err := tlsConn.Handshake(); err != nil {
		t.Fatalf("TLS handshake through the judged proxy: %v", err)
	}
	if _, err := tlsConn.Write([]byte("rtmps-payload")); err != nil {
		t.Fatalf("write after handshake: %v", err)
	}
	// A push client waits for the receiver's first answer; the TLS 1.3 verdict
	// needs that record before the connection closes.
	_ = tlsConn.SetReadDeadline(time.Now().Add(2 * time.Second))
	_, _ = tlsConn.Read(make([]byte, 64))
	_ = tlsConn.Close()

	names := receiver.serverNames()
	if len(names) != 1 || names[0] != requestName {
		t.Fatalf("receiver SNI = %v, want [%s]: TLS must see the request host, not the judged address", names, requestName)
	}
	if attempted, established := proxy.Observed(); !attempted || !established {
		t.Fatalf("Observed = (%v, %v), want the TLS tunnel to establish", attempted, established)
	}
	attempt.collect()
	elements := ledger.snapshot()
	if len(elements) != 1 {
		t.Fatalf("push_connections = %+v, want one rtmps session element", elements)
	}
	element := elements[0]
	if element.Family != "rtmps" || element.Purpose != "session" || element.Result != pushResultConnected {
		t.Fatalf("element = %+v, want a connected rtmps session", element)
	}
	if want := net.JoinHostPort(addr.String(), strconv.Itoa(receiver.port())); element.Target != want {
		t.Fatalf("element target = %q, want the judged address %q", element.Target, want)
	}
}

// bufferedConn keeps bytes the CONNECT head reader already buffered.
type bufferedConn struct {
	net.Conn
	reader *bufio.Reader
}

func (c *bufferedConn) Read(p []byte) (int, error) {
	return c.reader.Read(p)
}

// TestJudgedProxyTLSHandshakeFailureIsUnreachable covers the counterexample on
// the judged proxy: the receiver accepts TCP and then closes without a
// handshake, so the dial alone must not be reported as a connection.
func TestJudgedProxyTLSHandshakeFailureIsUnreachable(t *testing.T) {
	addr := netip.MustParseAddr("127.0.0.1")
	raw, err := net.Listen("tcp", net.JoinHostPort(addr.String(), "0"))
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	go func() {
		for {
			conn, err := raw.Accept()
			if err != nil {
				return
			}
			conn.Close()
		}
	}()
	port := raw.Addr().(*net.TCPAddr).Port

	proxy, err := startJudgedHTTPProxy([]netip.Addr{addr}, "stream.example.test:"+strconv.Itoa(port), newPushLedger())
	if err != nil {
		t.Fatal(err)
	}
	defer proxy.Close()
	proxy.BeginAttempt()
	proxy.SetAttemptTarget(net.JoinHostPort(addr.String(), strconv.Itoa(port)))
	proxy.SetAttemptTLS(true)

	conn, _, _ := dialCONNECT(t, proxy.URL(), "stream.example.test:"+strconv.Itoa(port))
	defer conn.Close()
	// The receiver closed right after the dial, so no handshake can complete.
	_ = conn.SetReadDeadline(time.Now().Add(500 * time.Millisecond))
	buf := make([]byte, 1)
	_, _ = conn.Read(buf)

	if attempted, established := proxy.Observed(); !attempted || established {
		t.Fatalf("Observed = (%v, %v), want attempted-but-not-established after the refused handshake", attempted, established)
	}
}

// halfHandshakeConn lets the server finish its first flight, then closes as
// soon as the client sends its second one. A TLS 1.2 client sends key exchange,
// ChangeCipherSpec and Finished in that flight, before the server has sent its
// own Finished, so the handshake never completes.
type halfHandshakeConn struct {
	net.Conn
	mu          sync.Mutex
	records     int
	pending     []byte
	wroteFlight bool
	closed      bool
}

func (c *halfHandshakeConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	if n == 0 {
		return n, err
	}
	c.mu.Lock()
	c.pending = append(c.pending, p[:n]...)
	closeNow := false
	for len(c.pending) >= 5 {
		length := int(binary.BigEndian.Uint16(c.pending[3:5]))
		if len(c.pending) < 5+length {
			break
		}
		c.pending = c.pending[5+length:]
		c.records++
		if c.records > 1 && c.wroteFlight && !c.closed {
			c.closed = true
			closeNow = true
			break
		}
	}
	c.mu.Unlock()
	if closeNow {
		_ = c.Conn.Close()
		return 0, io.EOF
	}
	return n, err
}

func (c *halfHandshakeConn) Write(p []byte) (int, error) {
	n, err := c.Conn.Write(p)
	if n > 0 {
		c.mu.Lock()
		c.wroteFlight = true
		c.mu.Unlock()
	}
	return n, err
}

// TestJudgedProxyTLSHalfHandshakeIsUnreachable covers the C-140/C-142
// counterexample: the client kept sending handshake records after ServerHello,
// but the server closed before its Finished. Seeing the client talk is not
// handshake completion, so the tunnel must be unreachable.
func TestJudgedProxyTLSHalfHandshakeIsUnreachable(t *testing.T) {
	const requestName = "stream.example.test"
	addr := netip.MustParseAddr("127.0.0.1")
	cert, pool := testTLSCertificate(t, requestName)

	raw, err := net.Listen("tcp", net.JoinHostPort(addr.String(), "0"))
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	go func() {
		for {
			conn, err := raw.Accept()
			if err != nil {
				return
			}
			go func(conn net.Conn) {
				wrapped := &halfHandshakeConn{Conn: conn}
				server := tls.Server(wrapped, &tls.Config{
					Certificates: []tls.Certificate{cert},
					MaxVersion:   tls.VersionTLS12,
				})
				_ = server.SetDeadline(time.Now().Add(5 * time.Second))
				_ = server.Handshake()
				_ = conn.Close()
			}(conn)
		}
	}()
	port := raw.Addr().(*net.TCPAddr).Port
	requestHost := net.JoinHostPort(requestName, strconv.Itoa(port))

	proxy, err := startJudgedHTTPProxy([]netip.Addr{addr}, requestHost, newPushLedger())
	if err != nil {
		t.Fatal(err)
	}
	defer proxy.Close()
	proxy.BeginAttempt()
	proxy.SetAttemptTarget(net.JoinHostPort(addr.String(), strconv.Itoa(port)))
	proxy.SetAttemptTLS(true)

	conn, reader, status := dialCONNECT(t, proxy.URL(), requestHost)
	if !strings.Contains(status, " 200 ") {
		conn.Close()
		t.Fatalf("CONNECT status = %q, want 200", status)
	}
	client := tls.Client(&bufferedConn{Conn: conn, reader: reader}, &tls.Config{
		ServerName: requestName,
		RootCAs:    pool,
		MinVersion: tls.VersionTLS12,
		MaxVersion: tls.VersionTLS12,
	})
	if err := client.Handshake(); err == nil {
		client.Close()
		t.Fatal("half handshake unexpectedly succeeded")
	}
	_ = conn.Close()

	if attempted, established := proxy.Observed(); !attempted || established {
		t.Fatalf("Observed = (%v, %v), want attempted-but-unreachable: the server never finished the TLS handshake",
			attempted, established)
	}
}

// tls13Receiver runs a TLS 1.3 endpoint that optionally requires client
// authentication. clientAuth=RequireAnyClientCert with no client certificate
// reproduces a receiver that rejects the client after it has already sent
// encrypted Certificate/CertificateVerify records. port 0 picks an ephemeral
// port; the chosen one is returned.
func tls13Receiver(t *testing.T, addr netip.Addr, port int, serverCert tls.Certificate, clientAuth tls.ClientAuthType, clientCAs *x509.CertPool) (int, *atomic.Int64) {
	t.Helper()
	raw, err := net.Listen("tcp", net.JoinHostPort(addr.String(), strconv.Itoa(port)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { raw.Close() })
	var handshakes atomic.Int64
	config := &tls.Config{
		Certificates: []tls.Certificate{serverCert},
		MinVersion:   tls.VersionTLS13,
		MaxVersion:   tls.VersionTLS13,
		ClientAuth:   clientAuth,
		ClientCAs:    clientCAs,
	}
	go func() {
		for {
			conn, err := raw.Accept()
			if err != nil {
				return
			}
			go func(conn net.Conn) {
				defer conn.Close()
				server := tls.Server(conn, config)
				_ = server.SetDeadline(time.Now().Add(5 * time.Second))
				if err := server.Handshake(); err != nil {
					return
				}
				handshakes.Add(1)
				buf := make([]byte, 32)
				n, err := server.Read(buf)
				if err == nil && n > 0 {
					_, _ = server.Write([]byte("rffmpeg-rtsps-ack"))
				}
			}(conn)
		}
	}()
	return raw.Addr().(*net.TCPAddr).Port, &handshakes
}

func dialProxyTLS13(t *testing.T, proxyURL, requestHost, requestName string, clientCerts []tls.Certificate) error {
	t.Helper()
	conn, reader, status := dialCONNECT(t, proxyURL, requestHost)
	if !strings.Contains(status, " 200 ") {
		conn.Close()
		t.Fatalf("CONNECT status = %q, want 200", status)
	}
	client := tls.Client(&bufferedConn{Conn: conn, reader: reader}, &tls.Config{
		ServerName:         requestName,
		InsecureSkipVerify: true,
		MinVersion:         tls.VersionTLS13,
		MaxVersion:         tls.VersionTLS13,
		Certificates:       clientCerts,
	})
	errHandshake := client.Handshake()
	if errHandshake == nil {
		_, _ = client.Write([]byte("rtsps-session-payload"))
		// Wait for the receiver's answer so the tunnel's TLS 1.3 verdict sees
		// the server's first post-handshake record, as a real push client does.
		_ = client.SetReadDeadline(time.Now().Add(2 * time.Second))
		_, _ = client.Read(make([]byte, 64))
	}
	_ = client.Close()
	_ = conn.Close()
	return errHandshake
}

// TestJudgedProxyTLS13ClientAuthRejectionIsUnreachable pins the finding that a
// ciphertext length cannot stand in for a Finished: under TLS 1.3 client
// authentication the client's encrypted Certificate is longer than a Finished,
// so a receiver that rejects it must still be reported unreachable (C-142) and
// the next judged address used.
func TestJudgedProxyTLS13ClientAuthRejectionIsUnreachable(t *testing.T) {
	const requestName = "stream.example.test"
	addr1 := netip.MustParseAddr("127.0.0.1")
	addr2 := netip.MustParseAddr("127.0.0.2")
	serverCert, _, serverPool := testTLSCertificateWithKey(t, requestName, false)
	clientCert := testClientCertificate(t, "client.example.test")
	_ = serverPool

	// The first address demands a certificate the client does not present; the
	// second accepts and verifies the one it does.
	port, _ := tls13Receiver(t, addr1, 0, serverCert, tls.RequireAnyClientCert, nil)
	acceptedPool := x509.NewCertPool()
	leaf, err := x509.ParseCertificate(clientCert.Certificate[0])
	if err != nil {
		t.Fatal(err)
	}
	acceptedPool.AddCert(leaf)
	_, secondHandshakes := tls13Receiver(t, addr2, port, serverCert, tls.RequireAndVerifyClientCert, acceptedPool)

	requestHost := net.JoinHostPort(requestName, strconv.Itoa(port))
	out := jobOutput{target: "rtsps://" + requestHost + "/live", addresses: []netip.Addr{addr1, addr2}}
	ledger := newPushLedger()
	proxy, err := startJudgedHTTPProxy(out.addresses, out.requestHost(), ledger)
	if err != nil {
		t.Fatal(err)
	}
	defer proxy.Close()
	var w Worker

	// First address: the server requires a certificate but takes any; the
	// client presents none, so the server rejects the finished handshake.
	mark := ledger.mark()
	proxy.BeginAttempt()
	proxy.SetAttemptTarget(net.JoinHostPort(addr1.String(), strconv.Itoa(port)))
	proxy.SetAttemptTLS(true)
	entry, err := w.openPushAttempt(out, out.pushTransport(), addr1, proxy, ledger, nil)
	if err != nil {
		t.Fatal(err)
	}
	// The client-side handshake can succeed: TLS 1.3 lets the client send its
	// Finished before the server has judged its certificate. What must not
	// succeed is the worker's verdict.
	_ = dialProxyTLS13(t, proxy.URL(), requestHost, requestName, nil)
	entry.collect()
	if ledger.usableSince(mark) {
		t.Fatalf("first address judged usable after client-auth rejection; elements = %+v", ledger.snapshot())
	}

	// Second address: accepts the certificate and completes.
	mark = ledger.mark()
	proxy.BeginAttempt()
	proxy.SetAttemptTarget(net.JoinHostPort(addr2.String(), strconv.Itoa(port)))
	proxy.SetAttemptTLS(true)
	entry, err = w.openPushAttempt(out, out.pushTransport(), addr2, proxy, ledger, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := dialProxyTLS13(t, proxy.URL(), requestHost, requestName, []tls.Certificate{clientCert}); err != nil {
		t.Fatalf("second address handshake failed: %v", err)
	}
	entry.collect()
	if !ledger.usableSince(mark) {
		t.Fatalf("second address judged unusable after a completed TLS 1.3 client-auth handshake; elements = %+v", ledger.snapshot())
	}
	if got := secondHandshakes.Load(); got == 0 {
		t.Fatal("the accepting receiver completed no handshake")
	}
}

// TestRequestProxyRefusalIsRecordedUnreachable covers C-140 on the proxy the
// request named: the proxy accepts TCP and answers 407, so the element must be
// unreachable and the attempt must not open a second connection.
func TestRequestProxyRefusalIsRecordedUnreachable(t *testing.T) {
	addr := netip.MustParseAddr("127.0.0.1")
	refusing, err := net.Listen("tcp", net.JoinHostPort(addr.String(), "0"))
	if err != nil {
		t.Fatal(err)
	}
	defer refusing.Close()
	var mu sync.Mutex
	accepted := 0
	go func() {
		for {
			conn, err := refusing.Accept()
			if err != nil {
				return
			}
			mu.Lock()
			accepted++
			mu.Unlock()
			go func(conn net.Conn) {
				defer conn.Close()
				reader := bufio.NewReader(conn)
				for {
					line, err := reader.ReadString('\n')
					if err != nil {
						return
					}
					if line == "\r\n" || line == "\n" {
						break
					}
				}
				_, _ = io.WriteString(conn, "HTTP/1.1 407 Proxy Authentication Required\r\n\r\n")
				time.Sleep(200 * time.Millisecond)
			}(conn)
		}
	}()

	out := jobOutput{target: "https://stream.example.test:8443/live"}
	args := []string{"-i", "<INPUT_FILE>", "-http_proxy", "http://" + refusing.Addr().String(), out.target}
	ledger := newPushLedger()
	var w Worker
	attempt, err := w.openPushAttempt(out, pushTransportTCP, addr, nil, ledger, args)
	if err != nil {
		t.Fatal(err)
	}
	defer attempt.close()

	relayURL := ""
	if attempt.rewriteArgs != nil {
		for i, arg := range attempt.rewriteArgs(args) {
			if arg == "-http_proxy" && i+1 < len(args) {
				relayURL = attempt.rewriteArgs(args)[i+1]
			}
		}
	}
	if relayURL == "" {
		t.Fatal("the request proxy was not repointed at its relay")
	}
	conn, _, status := dialCONNECT(t, relayURL, "stream.example.test:8443")
	defer conn.Close()
	if !strings.Contains(status, "407") {
		t.Fatalf("relay response = %q, want the proxy's 407", status)
	}
	attempt.collect()

	mu.Lock()
	connections := accepted
	mu.Unlock()
	if connections != 1 {
		t.Fatalf("the refusing proxy accepted %d connection(s), want exactly 1", connections)
	}
	elements := ledger.snapshot()
	if len(elements) != 1 {
		t.Fatalf("push_connections = %+v, want one element", elements)
	}
	if elements[0].Result != pushResultUnreachable {
		t.Fatalf("element = %+v, want unreachable: a proxy that refuses the tunnel is not a connection", elements[0])
	}
	if elements[0].Target != refusing.Addr().String() {
		t.Fatalf("element target = %q, want the request proxy %q", elements[0].Target, refusing.Addr().String())
	}
}
