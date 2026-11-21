// Command rtsps_udp_ffmpeg is a test stand-in for a deployment ffmpeg build
// that honours `-rtsp_transport udp` for rtsps. It performs the TLS control
// dialogue through the worker's proxy, sends the two RTP/RTCP datagrams the
// SETUP reply names, and writes the build's media report.
package main

import (
	"bufio"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
)

func main() {
	if len(os.Args) < 2 {
		os.Exit(2)
	}
	target := os.Args[len(os.Args)-1]
	parsed, err := url.Parse(target)
	if err != nil {
		os.Exit(2)
	}
	conn, err := dial(parsed.Host)
	if err != nil {
		os.Exit(1)
	}
	tlsConn := tls.Client(conn, &tls.Config{
		ServerName:         parsed.Hostname(),
		InsecureSkipVerify: true,
		MinVersion:         tls.VersionTLS12,
	})
	if err := tlsConn.Handshake(); err != nil {
		os.Exit(1)
	}
	reader := bufio.NewReader(tlsConn)
	if err := publish(tlsConn, reader, parsed); err != nil {
		os.Exit(1)
	}
	_ = tlsConn.Close()
}

type bufferedConn struct {
	net.Conn
	reader *bufio.Reader
}

func (c *bufferedConn) Read(p []byte) (int, error) {
	return c.reader.Read(p)
}

func dial(host string) (net.Conn, error) {
	proxy := os.Getenv("http_proxy")
	if proxy == "" {
		return net.DialTimeout("tcp", host, 5*time.Second)
	}
	conn, err := net.DialTimeout("tcp", strings.TrimPrefix(proxy, "http://"), 5*time.Second)
	if err != nil {
		return nil, err
	}
	if _, err := fmt.Fprintf(conn, "CONNECT %s HTTP/1.1\r\nHost: %s\r\n\r\n", host, host); err != nil {
		conn.Close()
		return nil, err
	}
	reader := bufio.NewReader(conn)
	status, err := reader.ReadString('\n')
	if err != nil || !strings.Contains(status, " 200 ") {
		conn.Close()
		return nil, fmt.Errorf("proxy CONNECT failed: %q", status)
	}
	for {
		line, err := reader.ReadString('\n')
		if err != nil {
			conn.Close()
			return nil, err
		}
		if line == "\r\n" || line == "\n" {
			break
		}
	}
	return &bufferedConn{Conn: conn, reader: reader}, nil
}

func publish(conn net.Conn, reader *bufio.Reader, target *url.URL) error {
	base := target.String()
	if _, err := request(conn, reader, "OPTIONS", base, ""); err != nil {
		return err
	}
	headers, err := request(conn, reader, "SETUP", base+"/streamid=0",
		"Transport: RTP/AVP/UDP;unicast;client_port=5000-5001;mode=record\r\n")
	if err != nil {
		return err
	}
	rtpPort, rtcpPort, source, err := parseTransport(headerValue(headers, "Transport"), target.Hostname())
	if err != nil {
		return err
	}
	if _, err := request(conn, reader, "RECORD", base, ""); err != nil {
		return err
	}
	results := []mediaResult{
		sendDatagram("rtp", source, rtpPort),
		sendDatagram("rtcp", source, rtcpPort),
	}
	writeReport(results)
	_, err = request(conn, reader, "TEARDOWN", base, "")
	return err
}

type mediaResult struct {
	Family string `json:"family"`
	Target string `json:"target"`
	Result string `json:"result"`
}

func sendDatagram(family, host string, port int) mediaResult {
	target := net.JoinHostPort(host, strconv.Itoa(port))
	result := mediaResult{Family: family, Target: target, Result: "sent"}
	conn, err := net.DialTimeout("udp", target, 2*time.Second)
	if err != nil {
		result.Result = "failed"
		return result
	}
	defer conn.Close()
	if _, err := conn.Write([]byte("rffmpeg-" + family + "-media")); err != nil {
		result.Result = "failed"
	}
	return result
}

func writeReport(results []mediaResult) {
	path := os.Getenv("RFFMPEG_RTSPS_MEDIA_REPORT")
	if path == "" {
		return
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	defer file.Close()
	for _, result := range results {
		line, err := json.Marshal(result)
		if err != nil {
			continue
		}
		_, _ = file.Write(append(line, '\n'))
	}
}

func request(conn net.Conn, reader *bufio.Reader, method, uri, extra string) (string, error) {
	head := method + " " + uri + " RTSP/1.0\r\nCSeq: 1\r\n" + extra + "\r\n"
	if _, err := io.WriteString(conn, head); err != nil {
		return "", err
	}
	return readResponse(reader)
}

func readResponse(reader *bufio.Reader) (string, error) {
	status, err := reader.ReadString('\n')
	if err != nil {
		return "", err
	}
	if !strings.Contains(status, " 200 ") {
		return "", fmt.Errorf("RTSP response: %q", status)
	}
	var headers strings.Builder
	for {
		line, err := reader.ReadString('\n')
		if err != nil {
			return "", err
		}
		if line == "\r\n" || line == "\n" {
			break
		}
		headers.WriteString(line)
	}
	return headers.String(), nil
}

func headerValue(headers, name string) string {
	for _, line := range strings.Split(headers, "\n") {
		key, value, ok := strings.Cut(line, ":")
		if ok && strings.EqualFold(strings.TrimSpace(key), name) {
			return strings.TrimSpace(value)
		}
	}
	return ""
}

func parseTransport(value, fallbackHost string) (int, int, string, error) {
	var ports, source string
	for _, part := range strings.Split(value, ";") {
		part = strings.TrimSpace(part)
		switch {
		case strings.HasPrefix(strings.ToLower(part), "server_port="):
			ports = part[len("server_port="):]
		case strings.HasPrefix(strings.ToLower(part), "source="):
			source = part[len("source="):]
		}
	}
	if source == "" {
		source = fallbackHost
	}
	first, second, ok := strings.Cut(ports, "-")
	rtpPort, err := strconv.Atoi(first)
	if err != nil || !ok {
		return 0, 0, "", fmt.Errorf("SETUP Transport has no server_port pair: %q", value)
	}
	rtcpPort, err := strconv.Atoi(second)
	if err != nil {
		return 0, 0, "", fmt.Errorf("SETUP Transport has an invalid server_port pair: %q", value)
	}
	return rtpPort, rtcpPort, source, nil
}
