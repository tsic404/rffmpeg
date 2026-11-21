package worker

// End-to-end coverage for a supported rtsps UDP build: the worker must not
// execute the request without media evidence. The stand-in build performs the
// TLS control dialogue, sends the SETUP-named RTP/RTCP datagrams, and reports
// both the destination and the send result. The test checks that the worker
// turns that report into C-134's derived/server elements.

import (
	"bufio"
	"crypto/tls"
	"io"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tsic404/rffmpeg/pkg/protocol"
)

func buildRTSPSUDPFFmpeg(t *testing.T) string {
	t.Helper()
	source, err := os.ReadFile("testdata/rtsps_udp_ffmpeg.go")
	if err != nil {
		t.Fatalf("read rtsps UDP ffmpeg fixture: %v", err)
	}
	dir := t.TempDir()
	sourcePath := filepath.Join(dir, "main.go")
	if err := os.WriteFile(sourcePath, source, 0o644); err != nil {
		t.Fatalf("write fixture source: %v", err)
	}
	binaryPath := filepath.Join(dir, "ffmpeg-rtsps-udp")
	cmd := exec.Command("go", "build", "-o", binaryPath, sourcePath)
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build rtsps UDP ffmpeg fixture: %v\n%s", err, out)
	}
	return binaryPath
}

// rtspsUDPFixture answers the RTSP publish dialogue over TLS and receives the
// RTP/RTCP datagrams its SETUP reply names.
type rtspsUDPFixture struct {
	listener net.Listener
	rtp      *net.UDPConn
	rtcp     *net.UDPConn

	mu          sync.Mutex
	setups      []string
	rtpPackets  int
	rtcpPackets int
}

func startRTSPSUDPFixture(t *testing.T, addr netip.Addr, cert tls.Certificate) *rtspsUDPFixture {
	t.Helper()
	raw, err := net.Listen("tcp", net.JoinHostPort(addr.String(), "0"))
	if err != nil {
		t.Fatalf("listen RTSPS control: %v", err)
	}
	rtp, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IP(addr.AsSlice())})
	if err != nil {
		raw.Close()
		t.Fatalf("listen RTP: %v", err)
	}
	rtcp, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IP(addr.AsSlice())})
	if err != nil {
		raw.Close()
		rtp.Close()
		t.Fatalf("listen RTCP: %v", err)
	}
	fixture := &rtspsUDPFixture{listener: raw, rtp: rtp, rtcp: rtcp}
	go fixture.readDatagrams(rtp, true)
	go fixture.readDatagrams(rtcp, false)

	config := &tls.Config{Certificates: []tls.Certificate{cert}}
	go func() {
		for {
			conn, err := raw.Accept()
			if err != nil {
				return
			}
			go func(conn net.Conn) {
				defer conn.Close()
				tlsConn := tls.Server(conn, config)
				_ = tlsConn.SetDeadline(time.Now().Add(30 * time.Second))
				if err := tlsConn.Handshake(); err != nil {
					return
				}
				fixture.serveRTSP(tlsConn)
			}(conn)
		}
	}()
	t.Cleanup(func() {
		raw.Close()
		rtp.Close()
		rtcp.Close()
	})
	return fixture
}

func (f *rtspsUDPFixture) readDatagrams(conn *net.UDPConn, rtp bool) {
	buf := make([]byte, 64)
	for {
		n, _, err := conn.ReadFromUDP(buf)
		if err != nil {
			return
		}
		if n == 0 {
			continue
		}
		f.mu.Lock()
		if rtp {
			f.rtpPackets++
		} else {
			f.rtcpPackets++
		}
		f.mu.Unlock()
	}
}

func (f *rtspsUDPFixture) serveRTSP(conn *tls.Conn) {
	reader := bufio.NewReader(conn)
	for {
		line, err := reader.ReadString('\n')
		if err != nil {
			return
		}
		fields := strings.Fields(line)
		if len(fields) == 0 {
			return
		}
		method := fields[0]
		cseq := "1"
		contentLength := 0
		transport := ""
		for {
			header, err := reader.ReadString('\n')
			if err != nil {
				return
			}
			header = strings.TrimRight(header, "\r\n")
			if header == "" {
				break
			}
			name, value, ok := strings.Cut(header, ":")
			if !ok {
				continue
			}
			switch strings.ToLower(strings.TrimSpace(name)) {
			case "cseq":
				cseq = strings.TrimSpace(value)
			case "content-length":
				contentLength, _ = strconv.Atoi(strings.TrimSpace(value))
			case "transport":
				transport = strings.TrimSpace(value)
			}
		}
		if contentLength > 0 {
			if _, err := io.CopyN(io.Discard, reader, int64(contentLength)); err != nil {
				return
			}
		}
		extra := "Session: 12345678\r\n"
		if method == "SETUP" {
			f.mu.Lock()
			f.setups = append(f.setups, transport)
			f.mu.Unlock()
			extra = "Transport: RTP/AVP/UDP;unicast;server_port=" +
				strconv.Itoa(f.rtpPort()) + "-" + strconv.Itoa(f.rtcpPort()) +
				";source=" + f.udpHost() + ";mode=record\r\nSession: 12345678\r\n"
		}
		if _, err := io.WriteString(conn, "RTSP/1.0 200 OK\r\nCSeq: "+cseq+"\r\n"+extra+"\r\n"); err != nil {
			return
		}
	}
}

func (f *rtspsUDPFixture) controlPort() int {
	return f.listener.Addr().(*net.TCPAddr).Port
}

func (f *rtspsUDPFixture) rtpPort() int {
	return f.rtp.LocalAddr().(*net.UDPAddr).Port
}

func (f *rtspsUDPFixture) rtcpPort() int {
	return f.rtcp.LocalAddr().(*net.UDPAddr).Port
}

func (f *rtspsUDPFixture) udpHost() string {
	return f.rtp.LocalAddr().(*net.UDPAddr).IP.String()
}

func (f *rtspsUDPFixture) observed() (setups []string, rtpPackets, rtcpPackets int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.setups...), f.rtpPackets, f.rtcpPackets
}

func TestRTSPSUDPBuildMediaEvidenceBecomesDerivedServerFlows(t *testing.T) {
	addr := privateIPv4(t)
	cert, _ := testTLSCertificate(t, "rtsps.example.test")
	fixture := startRTSPSUDPFixture(t, addr, cert)
	ffmpegPath := buildRTSPSUDPFFmpeg(t)

	target := "rtsps://" + net.JoinHostPort(addr.String(), strconv.Itoa(fixture.controlPort())) + "/live"
	stack := newPushE2EStack(t)
	job := testPushJob(t, stack, "push-rtsps-udp-supported", target, testUploadID("push-rtsps-udp-supported"))
	job.Args = []string{
		"-i", "<INPUT_FILE>", "-c:v", "mpeg4", "-f", "rtsp",
		"-rtsp_transport", "udp",
	}

	w := newFailureMatrixWorker(t, ffmpegPath, stack.server.URL, t.TempDir())
	w.rtspsUDPSupported = true
	runJob(t, w, job)

	info := stack.getJob(t, job.ID)
	if info.Status != protocol.JobStatusCompleted {
		t.Fatalf("status = %s (%s: %s %s), want completed",
			info.Status, info.FailureType, info.Error, info.FailureDetails)
	}
	setups, rtpPackets, rtcpPackets := fixture.observed()
	if len(setups) != 1 {
		t.Fatalf("SETUP requests = %v, want one", setups)
	}
	if !strings.HasPrefix(strings.ToUpper(setups[0]), "RTP/AVP/UDP") {
		t.Fatalf("SETUP Transport = %q, want RTP/AVP/UDP", setups[0])
	}
	if rtpPackets == 0 || rtcpPackets == 0 {
		t.Fatalf("receiver datagrams = rtp %d, rtcp %d, want both", rtpPackets, rtcpPackets)
	}

	var session, rtp, rtcp *protocol.PushConnection
	for i := range info.PushConnections {
		element := &info.PushConnections[i]
		switch {
		case element.Family == "rtsps" && element.Purpose == "session":
			session = element
		case element.Family == "rtp" && element.Purpose == "derived":
			rtp = element
		case element.Family == "rtcp" && element.Purpose == "derived":
			rtcp = element
		}
	}
	if session == nil {
		t.Fatalf("push_connections = %+v, want an rtsps session", info.PushConnections)
	}
	if session.Result != pushResultConnected || session.Target != net.JoinHostPort(addr.String(), strconv.Itoa(fixture.controlPort())) {
		t.Fatalf("rtsps session = %+v, want connected on the judged control address", *session)
	}
	wantRTP := net.JoinHostPort(addr.String(), strconv.Itoa(fixture.rtpPort()))
	wantRTCP := net.JoinHostPort(addr.String(), strconv.Itoa(fixture.rtcpPort()))
	for name, element := range map[string]*protocol.PushConnection{"rtp": rtp, "rtcp": rtcp} {
		if element == nil {
			t.Fatalf("push_connections = %+v, want a derived %s flow", info.PushConnections, name)
		}
		if element.Origin != pushOriginServer || element.Result != pushResultSent {
			t.Fatalf("%s flow = %+v, want derived/server/sent", name, *element)
		}
	}
	if rtp.Target != wantRTP {
		t.Fatalf("rtp target = %q, want the actual SETUP destination %q", rtp.Target, wantRTP)
	}
	if rtcp.Target != wantRTCP {
		t.Fatalf("rtcp target = %q, want the actual SETUP destination %q", rtcp.Target, wantRTCP)
	}
}

// TestRTSPSUDPBuildWithoutEvidenceFailsInsteadOfSilentlyCompleting pins the
// other half of the same code path: a supported build that claims success but
// writes no media report must not produce a completed push with an incomplete
// connection list.
func TestRTSPSUDPBuildWithoutEvidenceFailsInsteadOfSilentlyCompleting(t *testing.T) {
	addr := privateIPv4(t)
	cert, _ := testTLSCertificate(t, "rtsps.example.test")
	fixture := startRTSPSUDPFixture(t, addr, cert)

	dir := t.TempDir()
	reportless := filepath.Join(dir, "ffmpeg-no-report")
	script := `#!/bin/sh
` + `exec "` + buildRTSPSUDPFFmpeg(t) + `" "$@"`
	// The stand-in writes the report only when the worker hands it a path.
	// Clearing the variable here models a build that ignores the capability.
	script = strings.Replace(script, "exec \"", "RFFMPEG_RTSPS_MEDIA_REPORT= exec \"", 1)
	if err := os.WriteFile(reportless, []byte(script), 0o755); err != nil {
		t.Fatalf("write reportless ffmpeg: %v", err)
	}

	target := "rtsps://" + net.JoinHostPort(addr.String(), strconv.Itoa(fixture.controlPort())) + "/live"
	stack := newPushE2EStack(t)
	job := testPushJob(t, stack, "push-rtsps-udp-no-report", target, testUploadID("push-rtsps-udp-no-report"))
	job.Args = []string{"-i", "<INPUT_FILE>", "-c:v", "mpeg4", "-f", "rtsp", "-rtsp_transport", "udp"}

	w := newFailureMatrixWorker(t, reportless, stack.server.URL, t.TempDir())
	w.rtspsUDPSupported = true
	runJob(t, w, job)

	info := stack.getJob(t, job.ID)
	if info.Status != protocol.JobStatusFailed || info.FailureType != string(protocol.FailureFFmpegError) {
		t.Fatalf("status = %s (%s: %s), want failed/FFMPEG_ERROR", info.Status, info.FailureType, info.Error)
	}
}

// rtspsUDPReportingFFmpeg wraps the RTSPS stand-in and replaces the media
// report it wrote with the given JSON lines. It drives the real worker path —
// TLS control dialogue, real SETUP, real datagrams — while letting a test pick
// the exact per-flow send results a build would report, including combinations
// a real build reaches only intermittently.
func rtspsUDPReportingFFmpeg(t *testing.T, reportLines ...string) string {
	t.Helper()
	dir := t.TempDir()
	linesPath := filepath.Join(dir, "report-lines")
	if err := os.WriteFile(linesPath, []byte(strings.Join(reportLines, "\n")+"\n"), 0o644); err != nil {
		t.Fatalf("write report lines: %v", err)
	}
	script := `#!/bin/sh
report="$RFFMPEG_RTSPS_MEDIA_REPORT"
` + shellSingleQuote(buildRTSPSUDPFFmpeg(t)) + ` "$@"
status=$?
if [ -n "$report" ]; then
  cp ` + shellSingleQuote(linesPath) + ` "$report"
fi
exit $status
`
	path := filepath.Join(dir, "ffmpeg-rtsps-report")
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatalf("write reporting ffmpeg: %v", err)
	}
	return path
}

// TestRTSPSUDPFlowSentThenFailedIsFFmpegErrorWithoutRedelivery pins C-142 and
// C-137 together: a flow that delivered media and then failed locally keeps
// `failed` as its element, and the job fails FFMPEG_ERROR instead of
// completing or switching addresses, because redelivery is forbidden.
func TestRTSPSUDPFlowSentThenFailedIsFFmpegErrorWithoutRedelivery(t *testing.T) {
	addr := privateIPv4(t)
	cert, _ := testTLSCertificate(t, "rtsps.example.test")
	fixture := startRTSPSUDPFixture(t, addr, cert)
	target := "rtsps://" + net.JoinHostPort(addr.String(), strconv.Itoa(fixture.controlPort())) + "/live"

	stack := newPushE2EStack(t)
	job := testPushJob(t, stack, "push-rtsps-udp-delivered-then-failed", target,
		testUploadID("push-rtsps-udp-delivered-then-failed"))
	job.Args = []string{"-i", "<INPUT_FILE>", "-c:v", "mpeg4", "-f", "rtsp", "-rtsp_transport", "udp"}

	ffmpegPath := rtspsUDPReportingFFmpeg(t,
		`{"family":"rtp","target":"`+net.JoinHostPort(addr.String(), strconv.Itoa(fixture.rtpPort()))+`","result":"sent"}`,
		`{"family":"rtp","target":"`+net.JoinHostPort(addr.String(), strconv.Itoa(fixture.rtpPort()))+`","result":"failed"}`,
		`{"family":"rtcp","target":"`+net.JoinHostPort(addr.String(), strconv.Itoa(fixture.rtcpPort()))+`","result":"sent"}`,
	)
	w := newFailureMatrixWorker(t, ffmpegPath, stack.server.URL, t.TempDir())
	w.rtspsUDPSupported = true
	runJob(t, w, job)

	info := stack.getJob(t, job.ID)
	if info.Status != protocol.JobStatusFailed || info.FailureType != string(protocol.FailureFFmpegError) {
		t.Fatalf("status = %s (%s: %s), want failed/FFMPEG_ERROR", info.Status, info.FailureType, info.Error)
	}
	setups, _, _ := fixture.observed()
	if len(setups) != 1 {
		t.Fatalf("SETUP requests = %v, want exactly one execution (a redelivery would SETUP again)", setups)
	}
	var rtp *protocol.PushConnection
	for i := range info.PushConnections {
		if info.PushConnections[i].Family == "rtp" && info.PushConnections[i].Purpose == "derived" {
			rtp = &info.PushConnections[i]
		}
	}
	if rtp == nil {
		t.Fatalf("push_connections = %+v, want the rtp derived flow", info.PushConnections)
	}
	if rtp.Result != pushResultFailed {
		t.Fatalf("rtp flow = %+v, want failed: one local send failure makes the flow failed (C-142)", *rtp)
	}
}

// TestRTSPSUDPAllFlowsFailedIsFFmpegError pins the other half: a build that
// reports only local send failures must not complete the job on its exit code.
func TestRTSPSUDPAllFlowsFailedIsFFmpegError(t *testing.T) {
	addr := privateIPv4(t)
	cert, _ := testTLSCertificate(t, "rtsps.example.test")
	fixture := startRTSPSUDPFixture(t, addr, cert)
	target := "rtsps://" + net.JoinHostPort(addr.String(), strconv.Itoa(fixture.controlPort())) + "/live"

	stack := newPushE2EStack(t)
	job := testPushJob(t, stack, "push-rtsps-udp-all-failed", target, testUploadID("push-rtsps-udp-all-failed"))
	job.Args = []string{"-i", "<INPUT_FILE>", "-c:v", "mpeg4", "-f", "rtsp", "-rtsp_transport", "udp"}
	// The fixture reports port 9 (discard) so the failure is real: the build
	// never reaches the receiver's media sockets.
	ffmpegPath := rtspsUDPReportingFFmpeg(t,
		`{"family":"rtp","target":"`+net.JoinHostPort(addr.String(), "9")+`","result":"failed"}`,
		`{"family":"rtcp","target":"`+net.JoinHostPort(addr.String(), "9")+`","result":"failed"}`,
	)
	w := newFailureMatrixWorker(t, ffmpegPath, stack.server.URL, t.TempDir())
	w.rtspsUDPSupported = true
	runJob(t, w, job)

	info := stack.getJob(t, job.ID)
	if info.Status != protocol.JobStatusFailed || info.FailureType != string(protocol.FailureFFmpegError) {
		t.Fatalf("status = %s (%s: %s), want failed/FFMPEG_ERROR", info.Status, info.FailureType, info.Error)
	}
}

// TestTLSHalfHandshakeFallsBackToSecondJudgedAddress pins the address-switch
// half of C-140/C-142: a first address whose TLS handshake never completes is
// unreachable, and the second reachable address is the one that carries the
// session. The worker loop uses exactly these ledger queries to decide.
func TestTLSHalfHandshakeFallsBackToSecondJudgedAddress(t *testing.T) {
	const requestName = "stream.example.test"
	addr1 := netip.MustParseAddr("127.0.0.1")
	addr2 := netip.MustParseAddr("127.0.0.2")
	cert, pool := testTLSCertificate(t, requestName)

	probe, err := net.Listen("tcp", net.JoinHostPort(addr1.String(), "0"))
	if err != nil {
		t.Fatal(err)
	}
	port := probe.Addr().(*net.TCPAddr).Port
	probe.Close()

	half, err := net.Listen("tcp", net.JoinHostPort(addr1.String(), strconv.Itoa(port)))
	if err != nil {
		t.Fatalf("listen half-handshake address: %v", err)
	}
	defer half.Close()
	go func() {
		for {
			conn, err := half.Accept()
			if err != nil {
				return
			}
			go func(conn net.Conn) {
				wrapped := &halfHandshakeConn{Conn: conn}
				server := tls.Server(wrapped, &tls.Config{Certificates: []tls.Certificate{cert}, MaxVersion: tls.VersionTLS12})
				_ = server.SetDeadline(time.Now().Add(5 * time.Second))
				_ = server.Handshake()
				_ = conn.Close()
			}(conn)
		}
	}()

	full, err := net.Listen("tcp", net.JoinHostPort(addr2.String(), strconv.Itoa(port)))
	if err != nil {
		t.Fatalf("listen reachable address: %v", err)
	}
	defer full.Close()
	go func() {
		for {
			conn, err := full.Accept()
			if err != nil {
				return
			}
			go func(conn net.Conn) {
				defer conn.Close()
				server := tls.Server(conn, &tls.Config{Certificates: []tls.Certificate{cert}})
				_ = server.SetDeadline(time.Now().Add(5 * time.Second))
				if err := server.Handshake(); err != nil {
					return
				}
				buf := make([]byte, 32)
				_, _ = server.Read(buf)
			}(conn)
		}
	}()

	requestHost := net.JoinHostPort(requestName, strconv.Itoa(port))
	out := jobOutput{target: "rtsps://" + requestHost + "/live", addresses: []netip.Addr{addr1, addr2}}
	ledger := newPushLedger()
	proxy, err := startJudgedHTTPProxy(out.addresses, out.requestHost(), ledger)
	if err != nil {
		t.Fatal(err)
	}
	defer proxy.Close()

	var w Worker
	for attempt, addr := range out.addresses {
		mark := ledger.mark()
		proxy.BeginAttempt()
		proxy.SetAttemptTarget(net.JoinHostPort(addr.String(), strconv.Itoa(port)))
		proxy.SetAttemptTLS(true)
		entry, err := w.openPushAttempt(out, out.pushTransport(), addr, proxy, ledger, nil)
		if err != nil {
			t.Fatal(err)
		}

		conn, reader, status := dialCONNECT(t, proxy.URL(), requestHost)
		if !strings.Contains(status, " 200 ") {
			conn.Close()
			t.Fatalf("attempt %d: CONNECT status = %q, want 200", attempt+1, status)
		}
		client := tls.Client(&bufferedConn{Conn: conn, reader: reader}, &tls.Config{
			ServerName: requestName,
			RootCAs:    pool,
			MinVersion: tls.VersionTLS12,
			MaxVersion: tls.VersionTLS12,
		})
		handshakeErr := client.Handshake()
		if handshakeErr == nil {
			_, _ = client.Write([]byte("rtsps-session"))
		}
		_ = conn.Close()
		entry.collect()

		unusable := ledger.attemptedSince(mark) && !ledger.usableSince(mark)
		if attempt == 0 {
			if handshakeErr == nil {
				t.Fatal("the first address unexpectedly completed a TLS handshake")
			}
			if !unusable {
				t.Fatalf("first address was not judged unusable; elements = %+v", ledger.snapshot())
			}
			continue
		}
		if handshakeErr != nil {
			t.Fatalf("second address handshake failed: %v", handshakeErr)
		}
		if unusable {
			t.Fatalf("second address was judged unusable; elements = %+v", ledger.snapshot())
		}
	}

	elements := ledger.snapshot()
	if len(elements) != 2 {
		t.Fatalf("push_connections = %+v, want the half-handshake and connected sessions", elements)
	}
	wantFirst := net.JoinHostPort(addr1.String(), strconv.Itoa(port))
	wantSecond := net.JoinHostPort(addr2.String(), strconv.Itoa(port))
	if elements[0].Target != wantFirst || elements[0].Result != pushResultUnreachable {
		t.Fatalf("first element = %+v, want unreachable at %s", elements[0], wantFirst)
	}
	if elements[1].Target != wantSecond || elements[1].Result != pushResultConnected {
		t.Fatalf("second element = %+v, want connected at %s", elements[1], wantSecond)
	}
}
