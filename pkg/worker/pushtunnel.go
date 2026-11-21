package worker

import (
	"bytes"
	"encoding/binary"
	"strconv"
	"strings"
	"sync"
)

// TLS record content types (RFC 8446 §5.1).
const (
	tlsRecordChangeCipherSpec = 20
	tlsRecordHandshake        = 22
	tlsRecordApplicationData  = 23
	tlsHandshakeServerHel     = 2
	// tlsExtensionSupportedVersions is the ServerHello extension that names the
	// negotiated TLS version (RFC 8446 §4.2.1). It is plaintext, so the observer
	// can tell TLS 1.3 from TLS 1.2 without keys.
	tlsExtensionSupportedVersions = 0x002b
	tlsVersion13                  = 0x0304
	// tls13AlertCiphertextLen is the exact ciphertext length of an encrypted
	// TLS 1.3 alert: a two-byte alert body, the one-byte inner content type and
	// the 16-byte AEAD tag. Nothing else at that length can be told apart, so
	// the observer treats a record of this size as "not a usable response"
	// rather than guessing at its plaintext.
	tls13AlertCiphertextLen = 2 + 1 + 16
)

// proxyTunnelObserver answers the two questions C-140 and C-142 ask of a
// proxied push: was the receiver channel established, and did the TLS
// handshake the protocol needs complete? A TCP connection to the proxy is not
// connection evidence on its own, so the relay feeds both directions through
// this observer and reports its verdict instead of the dial result.
type proxyTunnelObserver struct {
	tls bool
	// headless marks a tunnel whose channel the worker itself established (the
	// judged proxy dialled the receiver and answered 200). There is no proxy
	// response to parse, so the channel counts as ready from the start.
	headless bool

	mu             sync.Mutex
	clientHeadDone bool
	serverHeadDone bool
	clientHead     []byte
	serverHead     []byte
	clientConnect  bool

	channelReady bool
	rejected     bool

	clientRecords  []byte
	serverRecords  []byte
	sawServerHello bool
	serverCCS      bool
	serverFinished bool
	tls13          bool
	// TLS 1.3 keeps the handshake encrypted, so no record's plaintext proves
	// completion. The client's Finished is its last handshake record and is
	// encrypted, but a receiver that rejects client authentication answers it
	// with a fixed-size encrypted alert instead of session data. The observer
	// therefore requires the client to have spoken after the ServerHello and
	// the server's next encrypted record to be session data: a post-handshake
	// NewSessionTicket, application data, or a protocol response. Only that
	// first server reaction decides, so a later alert or close cannot turn a
	// completed handshake into a rejection.
	clientSpoke13        bool
	serverUsableResponse bool
	serverRejected13     bool
}

func newProxyTunnelObserver(tls bool) *proxyTunnelObserver {
	return &proxyTunnelObserver{tls: tls}
}

// newEstablishedTunnelObserver watches a tunnel whose receiver channel the
// worker already opened, so only the TLS handshake is still unknown.
func newEstablishedTunnelObserver(tls bool) *proxyTunnelObserver {
	return &proxyTunnelObserver{tls: tls, headless: true, channelReady: true}
}

// ClientBytes consumes one chunk travelling from ffmpeg to the proxy.
func (o *proxyTunnelObserver) ClientBytes(chunk []byte) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.rejected {
		return
	}
	if o.headless {
		// The worker opened this channel itself, so the first client bytes are
		// the protocol's own (TLS records for an encrypted family), not a
		// proxy request.
		o.clientConnect = true
	} else if !o.clientHeadDone {
		head, rest, done := splitHTTPHead(o.clientHead, chunk)
		o.clientHead = head
		if !done {
			if len(o.clientHead) > pushHeaderBudget {
				o.rejected = true
			}
			return
		}
		o.clientHeadDone = true
		o.clientConnect = requestTargetsConnect(o.clientHead)
		chunk = rest
	}
	if !o.clientConnect || !o.tls || !o.channelReady {
		return
	}
	o.clientRecords = observeTLSRecords(o.clientRecords, chunk, func(typ byte, payload []byte) {
		if typ == tlsRecordApplicationData && o.sawServerHello {
			// TLS 1.3 hides handshake and application records behind the same
			// content type, so the payload cannot tell a client's
			// Certificate/CertificateVerify from its Finished, and the length of
			// either is not a completion fact.
			o.clientSpoke13 = true
		}
	})
}

// ServerBytes consumes one chunk travelling from the proxy to ffmpeg.
func (o *proxyTunnelObserver) ServerBytes(chunk []byte) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.rejected {
		return
	}
	if !o.headless && !o.serverHeadDone {
		head, rest, done := splitHTTPHead(o.serverHead, chunk)
		o.serverHead = head
		if !done {
			if len(o.serverHead) > pushHeaderBudget {
				o.rejected = true
			}
			return
		}
		o.serverHeadDone = true
		o.applyResponse(o.clientConnect, o.serverHead)
		chunk = rest
	}
	if !o.channelReady || !o.tls {
		return
	}
	o.serverRecords = observeTLSRecords(o.serverRecords, chunk, func(typ byte, payload []byte) {
		switch typ {
		case tlsRecordChangeCipherSpec:
			o.serverCCS = true
		case tlsRecordHandshake:
			if len(payload) > 0 && payload[0] == tlsHandshakeServerHel && !o.sawServerHello {
				o.sawServerHello = true
				o.tls13 = serverHelloNegotiatesTLS13(payload)
			}
			// After its ChangeCipherSpec a TLS 1.2 server sends Finished as
			// its only remaining handshake record. That is the server-side
			// completion fact; seeing the client's key-exchange flight alone
			// is not.
			if o.serverCCS {
				o.serverFinished = true
			}
		case tlsRecordApplicationData:
			if o.sawServerHello && o.clientSpoke13 {
				// The server's own flight comes before the client's, so any
				// encrypted record after the client spoke is a reaction to it.
				// The first reaction is the server's verdict; later records are
				// session traffic or a close alert and cannot revise it.
				if !o.serverUsableResponse && !o.serverRejected13 {
					if len(payload) == tls13AlertCiphertextLen {
						o.serverRejected13 = true
					} else {
						o.serverUsableResponse = true
					}
				}
			}
		}
	})
}

// applyResponse decides whether the proxy's answer established the channel. A
// CONNECT tunnel counts only on a 2xx; a plain proxied request counts once the
// proxy returns a response it did not generate itself, because 407 and the
// gateway errors are the proxy refusing or failing to reach the receiver.
func (o *proxyTunnelObserver) applyResponse(connect bool, head []byte) {
	code, ok := httpStatusCode(head)
	if !ok {
		o.rejected = true
		return
	}
	if connect {
		if code < 200 || code > 299 {
			o.rejected = true
			return
		}
		o.channelReady = true
		return
	}
	switch code {
	case 407, 502, 503, 504:
		o.rejected = true
	default:
		o.channelReady = true
	}
}

// Established is the C-140/C-142 verdict for this tunnel. Without TLS the
// receiver channel is the whole requirement. A TLS family additionally needs
// handshake-completion evidence:
//   - TLS 1.2 completes when the server sends its Finished after
//     ChangeCipherSpec.
//   - TLS 1.3 encrypts every handshake message, so no single record proves
//     completion, and the ciphertext length cannot stand in for it: under
//     client authentication the client's Certificate/CertificateVerify are
//     encrypted too and can be longer than a Finished. It also accepts the
//     client's Finished before the server has decided on its certificate, so a
//     rejection arrives only as a later encrypted alert. The observer therefore
//     requires a server record that cannot be that alert: the client must have
//     spoken after the ServerHello, and the server must then have answered with
//     an encrypted record whose ciphertext is not an alert's fixed size. A
//     receiver that accepts the connection and then stays silent would read as
//     unreachable; that is the honest side to err on, and it is recorded in the
//     PR rather than hidden behind a length guess.
func (o *proxyTunnelObserver) Established() bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	if !o.channelReady || o.rejected {
		return false
	}
	if !o.tls {
		return true
	}
	if !o.sawServerHello {
		return false
	}
	if o.tls13 {
		return o.clientSpoke13 && o.serverUsableResponse && !o.serverRejected13
	}
	return o.serverFinished
}

// serverHelloNegotiatesTLS13 reads the supported_versions extension of a
// ServerHello. Absence of the extension means TLS 1.2 or older.
func serverHelloNegotiatesTLS13(handshake []byte) bool {
	// handshake[0] is the message type, [1:4] the length, then legacy_version
	// (2), random (32), session_id, cipher_suite (2), compression (1).
	if len(handshake) < 4+2+32+1 {
		return false
	}
	body := handshake[4:]
	if len(body) < 2+32+1 {
		return false
	}
	rest := body[2+32:]
	sessionLen := int(rest[0])
	rest = rest[1:]
	if len(rest) < sessionLen+2+1 {
		return false
	}
	rest = rest[sessionLen+2+1:]
	if len(rest) < 2 {
		return false
	}
	extLen := int(binary.BigEndian.Uint16(rest[:2]))
	rest = rest[2:]
	if len(rest) < extLen {
		return false
	}
	for len(rest) >= 4 {
		extType := binary.BigEndian.Uint16(rest[:2])
		extSize := int(binary.BigEndian.Uint16(rest[2:4]))
		rest = rest[4:]
		if len(rest) < extSize {
			return false
		}
		if extType == tlsExtensionSupportedVersions && extSize >= 2 {
			return binary.BigEndian.Uint16(rest[:2]) == tlsVersion13
		}
		rest = rest[extSize:]
	}
	return false
}

// Rejected reports that the proxy answered with a refusal or a gateway error,
// so the current address is unusable regardless of any later byte.
func (o *proxyTunnelObserver) Rejected() bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.rejected
}

// splitHTTPHead appends chunk to buf and splits off the header that ends at the
// first blank line. rest is what followed the header on this chunk.
func splitHTTPHead(buf []byte, chunk []byte) (head, rest []byte, done bool) {
	buf = append(buf, chunk...)
	if i := bytes.Index(buf, []byte("\r\n\r\n")); i >= 0 {
		return buf[:i], buf[i+4:], true
	}
	return buf, nil, false
}

// requestTargetsConnect reports whether the request head asks the proxy for a
// CONNECT tunnel rather than naming an absolute URI.
func requestTargetsConnect(head []byte) bool {
	line := head
	if i := bytes.IndexByte(line, '\n'); i >= 0 {
		line = line[:i]
	}
	fields := strings.Fields(string(line))
	return len(fields) > 0 && strings.EqualFold(fields[0], "CONNECT")
}

// httpStatusCode reads the status code of a response head.
func httpStatusCode(head []byte) (int, bool) {
	line := head
	if i := bytes.IndexByte(line, '\n'); i >= 0 {
		line = line[:i]
	}
	fields := strings.Fields(string(line))
	if len(fields) < 2 || !strings.HasPrefix(strings.ToUpper(fields[0]), "HTTP/") {
		return 0, false
	}
	code, err := strconv.Atoi(fields[1])
	if err != nil || code < 100 || code > 599 {
		return 0, false
	}
	return code, true
}

// observeTLSRecords walks the record layer of one direction, reporting every
// complete record and returning the bytes of a record still in flight.
func observeTLSRecords(buf []byte, chunk []byte, onRecord func(typ byte, payload []byte)) []byte {
	buf = append(buf, chunk...)
	for len(buf) >= 5 {
		length := int(binary.BigEndian.Uint16(buf[3:5]))
		if length > pushHeaderBudget {
			return nil
		}
		if len(buf) < 5+length {
			break
		}
		onRecord(buf[0], buf[5:5+length])
		buf = buf[len(buf)-len(buf[5+length:]):]
		buf = append([]byte(nil), buf...)
	}
	return buf
}

// pushSchemeUsesTLS reports whether a target scheme runs TLS on the connection
// itself, which is what makes the handshake part of C-142's `connected`.
func pushSchemeUsesTLS(scheme string) bool {
	switch strings.ToLower(scheme) {
	case "https", "rtmps", "rtmpts", "rtsps":
		return true
	}
	return false
}
