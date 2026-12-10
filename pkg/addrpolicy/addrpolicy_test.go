package addrpolicy

import (
	"context"
	"errors"
	"net/netip"
	"strings"
	"testing"
)

// TestLiteralAddrCoversNumericSpellings locks the parser agreement C-129 needs:
// ffmpeg resolves its target through the C library, which accepts the inet_aton
// numeric spellings of an IPv4 address. A spelling netip rejects but the C
// library accepts would reach a denied address while the judgement sees a host
// name, so every such spelling must parse to the same address.
func TestLiteralAddrCoversNumericSpellings(t *testing.T) {
	cases := []struct {
		host string
		want string
	}{
		{"127.0.0.1", "127.0.0.1"},
		{"127.1", "127.0.0.1"},      // the trailing part fills the remaining bytes
		{"127.0.1", "127.0.0.1"},    // three-part form
		{"2130706433", "127.0.0.1"}, // one 32-bit number
		{"0x7f000001", "127.0.0.1"}, // hexadecimal
		{"017700000001", "127.0.0.1"},
		{"127.0x0.0.1", "127.0.0.1"}, // mixed per-part bases
		{"0xa9fea9fe", "169.254.169.254"},
		{"169.254.169.254", "169.254.169.254"},
		{"10.0.0.5", "10.0.0.5"},
		{"192.168.1.1", "192.168.1.1"},
		{"255.255.255.255", "255.255.255.255"},
	}
	for _, tc := range cases {
		addr, ok := literalAddr(tc.host)
		if !ok {
			t.Errorf("literalAddr(%q) did not parse, want %s", tc.host, tc.want)
			continue
		}
		if got := addr.String(); got != tc.want {
			t.Errorf("literalAddr(%q) = %s, want %s", tc.host, got, tc.want)
		}
	}

	for _, host := range []string{
		"example.test",
		"media.example.com",
		"127.0.0.1.example.test",
		"300.1.0.1",
		"127.1.2.3.4",
		"",
	} {
		if addr, ok := literalAddr(host); ok {
			t.Errorf("literalAddr(%q) = %s, want no literal address", host, addr)
		}
	}
}

// TestCheckOutputLiteralJudgesNumericSpellings locks the submission side of
// C-129 for the inet_aton spellings: each names the same denied address as its
// dotted-quad form, so it must be refused there too.
func TestCheckOutputLiteralJudgesNumericSpellings(t *testing.T) {
	for _, target := range []string{
		"udp://127.1:9000/stream",
		"udp://2130706433:9000/stream",
		"udp://0x7f000001:9000/stream",
		"udp://017700000001:9000/stream",
		"udp://0xa9fea9fe:9/stream",
	} {
		if err := CheckOutputLiteral(target); err == nil {
			t.Errorf("CheckOutputLiteral(%q) = nil, want a denial", target)
		}
	}
	for _, target := range []string{
		"udp://10.0.0.1:9000/stream",
		"rtmp://10.20.30.40:1935/live/x",
		"udp://media.example.test:9000/stream",
	} {
		if err := CheckOutputLiteral(target); err != nil {
			t.Errorf("CheckOutputLiteral(%q) = %v, want allowed", target, err)
		}
	}
}

// TestCheckOutputTargetFailsClosed locks the execution side of C-129: a target
// whose address cannot be judged is refused, never handed to ffmpeg on the hope
// that its resolver fails the same way.
func TestCheckOutputTargetFailsClosed(t *testing.T) {
	for _, target := range []string{
		"udp://127.1:9000/stream",
		"udp://2130706433:9000/stream",
		"udp://0xa9fea9fe:9/stream",
		"udp://no-such-host.invalid:9000/stream",
		"udp://:9000/stream",
	} {
		if _, err := CheckOutputTarget(context.Background(), target); err == nil {
			t.Errorf("CheckOutputTarget(%q) = nil, want a refusal", target)
		}
	}
	addrs, err := CheckOutputTarget(context.Background(), "udp://10.20.30.40:9000/stream")
	if err != nil {
		t.Errorf("CheckOutputTarget(private address) = %v, want allowed", err)
	}
	want := []netip.Addr{netip.MustParseAddr("10.20.30.40")}
	if len(addrs) != 1 || addrs[0] != want[0] {
		t.Errorf("CheckOutputTarget(private address) = %v, want %v", addrs, want)
	}
}

// TestDeniedClass__namesEveryAddressClass pins the C-128 / C-129 deny list at
// class granularity: AC-59 requires each never-a-destination class to be
// refused while private space stays allowed, and the reported class is what a
// job's failure reason names.
func TestDeniedClass__namesEveryAddressClass(t *testing.T) {
	cases := []struct {
		addr  string
		class string
	}{
		{"0.1.2.3", "this-network"},
		{"100.64.0.1", "shared address space"},
		{"127.0.0.1", "loopback"},
		{"169.254.169.254", "link-local"},
		{"192.0.0.8", "IETF protocol assignment"},
		{"192.0.2.10", "documentation"},
		{"192.88.99.1", "6to4 relay anycast"},
		{"198.18.0.1", "benchmarking"},
		{"198.51.100.7", "documentation"},
		{"203.0.113.9", "documentation"},
		{"224.0.0.1", "multicast"},
		{"240.0.0.1", "reserved"},
		{"255.255.255.255", "reserved"},
		{"::", "unspecified"},
		{"::1", "loopback"},
		{"64:ff9b::1", "NAT64"},
		{"100::1", "discard-only"},
		{"2001::1", "Teredo"},
		{"2001:2::1", "benchmarking"},
		{"2001:10::1", "ORCHID"},
		{"2001:db8::1", "documentation"},
		{"2002::1", "6to4"},
		{"fe80::1", "link-local"},
		{"ff02::1", "multicast"},
		// An IPv4-mapped IPv6 spelling is judged as its IPv4 form, so it
		// cannot slip past the loopback rule.
		{"::ffff:127.0.0.1", "loopback"},
	}
	for _, tc := range cases {
		if got := DeniedClass(netip.MustParseAddr(tc.addr)); got != tc.class {
			t.Errorf("DeniedClass(%s) = %q, want %q", tc.addr, got, tc.class)
		}
	}

	// A zone qualifier names an interface, not an address: the link-local
	// judgement must not depend on it.
	if got := DeniedClass(netip.MustParseAddr("fe80::1%eth0")); got != "link-local" {
		t.Errorf("DeniedClass(fe80::1%%eth0) = %q, want link-local", got)
	}

	// C-128 / C-129 put private space on the allowed side: a worker in the
	// operator's own network treats intranet media as an in-scope source.
	for _, addr := range []string{
		"10.0.0.5",
		"172.16.0.9",
		"192.168.1.20",
		"fc00::1",
		"fd12:3456::1",
		"8.8.8.8",
		"2606:4700:4700::1111",
	} {
		if got := DeniedClass(netip.MustParseAddr(addr)); got != "" {
			t.Errorf("DeniedClass(%s) = %q, want allowed", addr, got)
		}
	}
}

// TestResolve__refusesLiteralAddressInDeniedClass covers the judgement the
// dialer makes before connecting: a literal in a denied class never reaches
// resolution or a connection, and an allowed literal is returned canonicalised
// so the caller dials the judged address itself.
func TestResolve__refusesLiteralAddressInDeniedClass(t *testing.T) {
	_, err := Resolve(context.Background(), "http://169.254.169.254/latest", "169.254.169.254")
	var denied *DeniedError
	if !errors.As(err, &denied) {
		t.Fatalf("Resolve(link-local literal) error = %v, want *DeniedError", err)
	}
	if denied.Class != "link-local" || denied.Addr != "169.254.169.254" {
		t.Errorf("DeniedError = %+v, want link-local 169.254.169.254", denied)
	}
	if !strings.Contains(denied.Error(), "169.254.169.254") || !strings.Contains(denied.Error(), "link-local") {
		t.Errorf("DeniedError.Error() = %q, want the address and class", denied.Error())
	}

	addrs, err := Resolve(context.Background(), "http://10.1.2.3/x", "10.1.2.3")
	if err != nil {
		t.Fatalf("Resolve(private literal): %v", err)
	}
	if len(addrs) != 1 || addrs[0].String() != "10.1.2.3" {
		t.Fatalf("Resolve(private literal) = %v, want [10.1.2.3]", addrs)
	}

	// An IPv4-mapped spelling of an allowed address is judged and returned as
	// its IPv4 form.
	addrs, err = Resolve(context.Background(), "http://[::ffff:10.1.2.3]/x", "::ffff:10.1.2.3")
	if err != nil {
		t.Fatalf("Resolve(mapped private literal): %v", err)
	}
	if len(addrs) != 1 || addrs[0].String() != "10.1.2.3" {
		t.Fatalf("Resolve(mapped private literal) = %v, want [10.1.2.3]", addrs)
	}
}

// TestCheckInputURL__rejectsNonHTTPAndHostlessTargets pins C-128's submission
// shape rule: only an http(s) URL with a host is a remote input, and a denied
// literal is refused before any request is made.
func TestCheckInputURL__rejectsNonHTTPAndHostlessTargets(t *testing.T) {
	for _, raw := range []string{
		"rtmp://example.com/live",
		"file:///etc/passwd",
		"ftp://10.0.0.1/a.mp4",
		"http:///etc/passwd",
		"https://",
		"://missing-scheme",
		"http://127.0.0.1/a.mp4",
		"https://[::1]/a.mp4",
	} {
		if err := CheckInputURL(context.Background(), raw); err == nil {
			t.Errorf("CheckInputURL(%q) = nil, want a refusal", raw)
		}
	}
	for _, raw := range []string{
		"http://10.20.30.40/a.mp4",
		"https://192.168.1.5:8080/a.mp4",
	} {
		if err := CheckInputURL(context.Background(), raw); err != nil {
			t.Errorf("CheckInputURL(%q) = %v, want allowed", raw, err)
		}
	}
}
