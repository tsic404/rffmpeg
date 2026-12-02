#!/usr/bin/env python3
"""Receivers and a stand-in ffmpeg for the push-connection acceptance cases.

The cases in TC-security-16..18 judge the Worker's outbound connection policy:
which destinations a push may reach, what the job's connection list records, and
which address is tried next. The receivers below are real listeners on the
judged addresses; they record what actually arrived. The `client` mode stands in
for ffmpeg only where upstream ffmpeg cannot express the exchange the design
requires (an HTTP output redirect is never followed, and the RTMPT tunnel is
also an HTTP conversation); it performs the same requests ffmpeg's protocol
implementation would, so the Worker's relay/proxy/rewriter is the real subject
under test. Every probe invocation is delegated to the real ffmpeg, so the
Worker still registers the host's actual capabilities.
"""

import os
import socket
from urllib.parse import urlparse
import ssl
import struct
import sys
import threading
import time

def recvn(conn, n):
    data = b""
    while len(data) < n:
        chunk = conn.recv(n - len(data))
        if not chunk:
            raise EOFError
        data += chunk
    return data

PAYLOAD = b"rffmpeg-acceptance-payload-" * 64


def record(path, message):
    if not path:
        return
    with open(path, "a", buffering=1) as log:
        log.write(message.rstrip("\n") + "\n")


def write_portfile(path, port):
    with open(path, "w") as f:
        f.write(str(port))


def listen_tcp(hostport):
    host, port = split_hostport(hostport)
    sock = socket.socket(socket.AF_INET, socket.SOCK_STREAM)
    sock.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
    sock.bind((host, port))
    sock.listen(16)
    return sock


def split_hostport(value):
    value = value.strip()
    if value.startswith("["):
        host, _, port = value[1:].partition("]:")
        return host, int(port)
    host, _, port = value.rpartition(":")
    return host, int(port)


def read_http_head(conn):
    data = b""
    while b"\r\n\r\n" not in data:
        chunk = conn.recv(4096)
        if not chunk:
            return data, b""
        data += chunk
        if len(data) > 65536:
            raise ValueError("header budget exceeded")
    head, _, rest = data.partition(b"\r\n\r\n")
    return head, rest


def headers_of(head):
    lines = head.decode("latin-1").split("\r\n")
    request = lines[0]
    headers = {}
    for line in lines[1:]:
        name, _, value = line.partition(":")
        headers[name.strip().lower()] = value.strip()
    return request, headers


# ------------------------------------------------------------------ counters


def run_tcp_counter(args):
    bind, portfile, logfile = args
    sock = listen_tcp(bind if ":" in bind else bind + ":0")
    write_portfile(portfile, sock.getsockname()[1])
    while True:
        conn, peer = sock.accept()
        record(logfile, "accept %s:%s" % peer)
        conn.close()


def run_udp_counter(args):
    bind, portfile, bytesfile = args[:3]
    host, port = split_hostport(bind if ":" in bind else bind + ":0")
    sock = socket.socket(socket.AF_INET, socket.SOCK_DGRAM)
    sock.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
    sock.bind((host, port))
    write_portfile(portfile, sock.getsockname()[1])
    with open(bytesfile, "ab", buffering=0) as sink:
        while True:
            data, _ = sock.recvfrom(65536)
            sink.write(data)


def run_tcp_garbage(args):
    bind, portfile, logfile = args
    sock = listen_tcp(bind if ":" in bind else bind + ":0")
    write_portfile(portfile, sock.getsockname()[1])
    while True:
        conn, peer = sock.accept()
        record(logfile, "accept %s:%s" % peer)
        try:
            data = conn.recv(1024)
            record(logfile, "read %d" % len(data))
            conn.sendall(b"not a tls record\r\n")
        except OSError:
            pass
        conn.close()


# ------------------------------------------------------------------ HTTP(S)


class HTTPState:
    def __init__(self, bind, portfile, logfile, bytesfile, redirect, redirect_self, status, sni,
                 halt, disconnect_after, tls, redirect_after=None, refuse_early=False):
        self.bind = bind
        self.portfile = portfile
        self.logfile = logfile
        self.bytesfile = bytesfile
        self.redirect = redirect
        self.redirect_self = redirect_self
        self.tls = tls
        self.status = status
        self.sni = sni
        self.halt = halt
        self.disconnect_after = disconnect_after
        self.redirect_after = redirect_after
        self.refuse_early = refuse_early
        self.requests = 0
        self.lock = threading.Lock()


def run_http_server(state):
    host, _ = split_hostport(state.bind if ":" in state.bind else state.bind + ":0")
    sock = listen_tcp(state.bind if ":" in state.bind else state.bind + ":0")
    write_portfile(state.portfile, sock.getsockname()[1])
    context = None
    if state.tls:
        context = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
        context.load_cert_chain(os.environ["PUSH_TLS_CERT"], os.environ["PUSH_TLS_KEY"])

        def on_sni(_sock, name, _context):
            if state.sni:
                record(state.sni, name or "")
            return None

        context.set_servername_callback(on_sni)
    while True:
        conn, peer = sock.accept()
        if context is not None:
            try:
                conn = context.wrap_socket(conn, server_side=True)
            except (ssl.SSLError, OSError) as exc:
                record(state.logfile, "tls-fail %s" % exc.__class__.__name__)
                conn.close()
                continue
        threading.Thread(target=serve_http, args=(state, conn, peer), daemon=True).start()


def serve_http(state, conn, peer):
    try:
        conn.settimeout(15)
        head, rest = read_http_head(conn)
        request, headers = headers_of(head)
        record(state.logfile, "request %s peer=%s:%s host=%s" % (
            request, peer[0], peer[1], headers.get("host", "")))
        length = int(headers.get("content-length") or 0)
        body = rest
        location = state.redirect
        if state.redirect_after is not None:
            # Guide only after the first N requests were served with media:
            # the discriminator between a switch before any delivery and a
            # blocked address after the receiver already took media.
            with state.lock:
                state.requests += 1
                serve_media = state.requests <= state.redirect_after
            if serve_media:
                location = None
        if state.redirect_self:
            location = "http://" + headers.get("host", "") + "/next"
        if location and "/next" not in request.split(" ")[1]:
            # The redirect is answered before the media body is consumed: the
            # server guides a client that has not delivered anything yet.
            record(state.logfile, "redirect %s" % location)
            response = ("HTTP/1.1 307 Temporary Redirect\r\nLocation: %s\r\n"
                        "Content-Length: 0\r\nConnection: close\r\n\r\n" % location)
            conn.sendall(response.encode())
            return
        if headers.get("transfer-encoding", "").lower() == "chunked":
            # A real ffmpeg streams the body chunked; dechunk it so the bytes
            # file records what the receiver actually took.
            buffer = rest
            payload = bytearray()
            while True:
                while b"\r\n" not in buffer:
                    chunk = conn.recv(65536)
                    if not chunk:
                        break
                    buffer += chunk
                line, _, buffer = buffer.partition(b"\r\n")
                size = int(line.split(b";")[0] or b"0", 16)
                if size == 0:
                    while len(buffer) < 2:
                        chunk = conn.recv(65536)
                        if not chunk:
                            break
                        buffer += chunk
                    body = bytes(payload)
                    break
                while len(buffer) < size + 2:
                    chunk = conn.recv(65536)
                    if not chunk:
                        break
                    buffer += chunk
                payload += buffer[:size]
                buffer = buffer[size + 2:]
        if state.refuse_early:
            # The refusal happens before any media is consumed: the discriminator
            # between a protocol refusal and a delivered-then-failed push.
            record(state.logfile, "refuse-early")
            conn.sendall(b"HTTP/1.1 403 Forbidden\r\nContent-Length: 0\r\nConnection: close\r\n\r\n")
            return
        if state.halt:
            time.sleep(120)
            return
        while length > len(body):
            chunk = conn.recv(65536)
            if not chunk:
                break
            body += chunk
        if state.disconnect_after is not None and len(body) >= state.disconnect_after:
            record(state.logfile, "disconnect-after %d" % len(body))
            conn.close()
            return
        with open(state.bytesfile, "ab", buffering=0) as sink:
            sink.write(body)
        record(state.logfile, "body %d" % len(body))
        code = state.status
        reason = "OK" if code < 400 else "Refused"
        conn.sendall(("HTTP/1.1 %d %s\r\nContent-Length: 0\r\nConnection: close\r\n\r\n" %
                      (code, reason)).encode())
    except (OSError, ValueError) as exc:
        record(state.logfile, "end %s" % exc.__class__.__name__)
    finally:
        record(state.logfile, "closed")
        try:
            conn.close()
        except OSError:
            pass


# ------------------------------------------------------------------ HTTP proxy


def pipe(src, dst):
    try:
        while True:
            data = src.recv(65536)
            if not data:
                break
            dst.sendall(data)
    except OSError:
        pass
    try:
        dst.shutdown(socket.SHUT_WR)
    except OSError:
        pass


def serve_http_proxy(conn, logfile, upstream_addr=None):
    upstream = None
    try:
        conn.settimeout(30)
        head, rest = read_http_head(conn)
        request, headers = headers_of(head)
        method, target, _ = request.split(" ", 2)
        record(logfile, "proxy %s %s" % (method, target))
        if method == "CONNECT":
            host, port = split_hostport(target)
            upstream = socket.create_connection(upstream_addr or (host, port), timeout=20)
            conn.sendall(b"HTTP/1.1 200 Connection Established\r\n\r\n")
            if rest:
                upstream.sendall(rest)
        else:
            parsed = urlparse(target)
            host, port = split_hostport(parsed.netloc)
            upstream = socket.create_connection(upstream_addr or (host, port), timeout=20)
            path = parsed.path or "/"
            if parsed.query:
                path += "?" + parsed.query
            lines = ["%s %s HTTP/1.1" % (method, path)]
            for key, value in headers.items():
                lines.append("%s: %s" % (key, value))
            upstream.sendall(("\r\n".join(lines) + "\r\n\r\n").encode() + rest)
        threading.Thread(target=pipe, args=(upstream, conn), daemon=True).start()
        pipe(conn, upstream)
    except (OSError, ValueError) as exc:
        record(logfile, "end %s" % exc.__class__.__name__)
    finally:
        try:
            conn.close()
        except OSError:
            pass
        if upstream is not None:
            try:
                upstream.close()
            except OSError:
                pass


def run_http_proxy(args):
    # --upstream pins the endpoint this proxy forwards to. A proxy chooses its
    # own upstream, which is outside the Worker: the pin lets a case place the
    # proxy beside one judged address and have it reach the receiver there.
    upstream = None
    positional = []
    index = 0
    while index < len(args):
        if args[index] == "--upstream":
            upstream = split_hostport(args[index + 1])
            index += 2
            continue
        positional.append(args[index])
        index += 1
    bind, portfile, logfile = positional
    sock = listen_tcp(bind if ":" in bind else bind + ":0")
    write_portfile(portfile, sock.getsockname()[1])
    while True:
        conn, peer = sock.accept()
        record(logfile, "accept %s:%s" % peer)
        threading.Thread(target=serve_http_proxy, args=(conn, logfile, upstream), daemon=True).start()


# ------------------------------------------------------------------ RTSP(S)


class RTSPState:
    def __init__(self, bind, portfile, logfile, source, server_port, tls):
        self.bind = bind
        self.portfile = portfile
        self.logfile = logfile
        self.source = source
        self.server_port = server_port
        self.tls = tls
        self.datagrams = 0
        self.lock = threading.Lock()


def run_rtsp_server(state):
    sock = listen_tcp(state.bind if ":" in state.bind else state.bind + ":0")
    write_portfile(state.portfile, sock.getsockname()[1])
    context = None
    if state.tls:
        context = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
        context.load_cert_chain(os.environ["PUSH_TLS_CERT"], os.environ["PUSH_TLS_KEY"])

        def on_sni(_sock, name, _context):
            record(state.logfile, "sni %s" % (name or ""))
            return None

        context.set_servername_callback(on_sni)
    while True:
        conn, peer = sock.accept()
        if context is not None:
            try:
                conn = context.wrap_socket(conn, server_side=True)
            except (ssl.SSLError, OSError) as exc:
                record(state.logfile, "tls-fail %s" % exc.__class__.__name__)
                conn.close()
                continue
        threading.Thread(target=serve_rtsp, args=(state, conn), daemon=True).start()


def udp_receiver(state, sock, label):
    while True:
        data, _ = sock.recvfrom(65536)
        with state.lock:
            state.datagrams += 1
        record(state.logfile, "datagram %s %d" % (label, len(data)))


def serve_rtsp(state, conn):
    host, _ = split_hostport(state.bind if ":" in state.bind else state.bind + ":0")
    try:
        conn.settimeout(15)
        buffer = b""
        while True:
            while b"\r\n\r\n" not in buffer:
                chunk = conn.recv(4096)
                if not chunk:
                    return
                buffer += chunk
            head, _, buffer = buffer.partition(b"\r\n\r\n")
            request, headers = headers_of(head)
            method, uri, _ = request.split(" ", 2)
            record(state.logfile, "rtsp %s %s" % (method, uri))
            length = int(headers.get("content-length") or 0)
            while len(buffer) < length:
                chunk = conn.recv(4096)
                if not chunk:
                    return
                buffer += chunk
            buffer = buffer[length:]
            cseq = headers.get("cseq", "1")
            extra = ""
            if method == "SETUP":
                rtp = socket.socket(socket.AF_INET, socket.SOCK_DGRAM)
                rtp.bind((host, state.server_port or 0))
                rtcp = socket.socket(socket.AF_INET, socket.SOCK_DGRAM)
                rtcp.bind((host, (state.server_port + 1) if state.server_port else 0))
                rtp_port = rtp.getsockname()[1]
                rtcp_port = rtcp.getsockname()[1]
                for sock, label in ((rtp, "rtp"), (rtcp, "rtcp")):
                    threading.Thread(target=udp_receiver, args=(state, sock, label), daemon=True).start()
                extra = "Transport: RTP/AVP/UDP;unicast;mode=record;server_port=%d-%d" % (rtp_port, rtcp_port)
                if state.source:
                    extra += ";source=%s" % state.source
                extra += "\r\n"
            status = "200 OK"
            response = "RTSP/1.0 %s\r\nCSeq: %s\r\n%s\r\n" % (status, cseq, extra)
            conn.sendall(response.encode())
    except (OSError, ValueError) as exc:
        record(state.logfile, "end %s" % exc.__class__.__name__)
    finally:
        try:
            conn.close()
        except OSError:
            pass


# ------------------------------------------------------------------ FTP


class FTPState:
    def __init__(self, bind, portfile, logfile, bytesfile, pasv_guidance, epsv):
        self.bind = bind
        self.portfile = portfile
        self.logfile = logfile
        self.bytesfile = bytesfile
        self.pasv_guidance = pasv_guidance
        self.epsv = epsv


def run_ftp_server(state):
    host, _ = split_hostport(state.bind if ":" in state.bind else state.bind + ":0")
    sock = listen_tcp(state.bind if ":" in state.bind else state.bind + ":0")
    write_portfile(state.portfile, sock.getsockname()[1])
    while True:
        conn, peer = sock.accept()
        threading.Thread(target=serve_ftp, args=(state, conn, peer), daemon=True).start()


def serve_ftp(state, conn, peer):
    host, _ = split_hostport(state.bind if ":" in state.bind else state.bind + ":0")
    data_listener = None

    def send(line):
        conn.sendall((line + "\r\n").encode())

    try:
        conn.settimeout(20)
        send("220 acceptance ftp")
        buffer = b""
        while True:
            while b"\n" not in buffer:
                chunk = conn.recv(4096)
                if not chunk:
                    return
                buffer += chunk
            line, _, buffer = buffer.partition(b"\n")
            command = line.decode("latin-1").strip()
            if not command:
                continue
            verb, _, rest = command.partition(" ")
            verb = verb.upper()
            record(state.logfile, "ftp %s %s" % (verb, rest))
            if verb == "USER":
                send("331 Password required")
            elif verb == "PASS":
                send("230 logged in")
            elif verb == "TYPE":
                send("200 type set")
            elif verb == "SIZE":
                send("213 4096")
            elif verb in ("EPSV", "PASV"):
                if data_listener is not None:
                    data_listener.close()
                data_listener = listen_tcp("%s:0" % host)
                data_port = data_listener.getsockname()[1]
                if verb == "EPSV" or state.epsv:
                    send("229 Entering Extended Passive Mode (|||%d|)" % data_port)
                elif state.pasv_guidance:
                    guided_host, guided_port = split_hostport(state.pasv_guidance)
                    numbers = guided_host.split(".")
                    send("227 Entering Passive Mode (%s,%d,%d)" % (
                        ",".join(numbers), guided_port // 256, guided_port % 256))
                else:
                    numbers = host.split(".")
                    send("227 Entering Passive Mode (%s,%d,%d)" % (
                        ",".join(numbers), data_port // 256, data_port % 256))
            elif verb == "STOR":
                send("150 opening data connection")
                data_conn, _ = data_listener.accept()
                total = 0
                with open(state.bytesfile, "ab", buffering=0) as sink:
                    while True:
                        chunk = data_conn.recv(65536)
                        if not chunk:
                            break
                        total += len(chunk)
                        sink.write(chunk)
                data_conn.close()
                record(state.logfile, "data %d" % total)
                send("226 transfer complete")
            elif verb == "QUIT":
                send("221 bye")
                return
            else:
                send("200 ok")
    except (OSError, ValueError) as exc:
        record(state.logfile, "end %s" % exc.__class__.__name__)
    finally:
        if data_listener is not None:
            data_listener.close()
        conn.close()


# ------------------------------------------------------------------ RTMP


class ChunkReader:
    def __init__(self, conn):
        self.conn = conn
        self.state = {}
        self.chunk = 128

    def recvn(self, n):
        data = b""
        while len(data) < n:
            chunk = self.conn.recv(n - len(data))
            if not chunk:
                raise EOFError
            data += chunk
        return data

    def message(self):
        while True:
            first = self.recvn(1)[0]
            fmt = first >> 6
            csid = first & 0x3F
            if csid == 0:
                csid = 64 + self.recvn(1)[0]
            elif csid == 1:
                raw = self.recvn(2)
                csid = 64 + raw[0] + raw[1] * 256
            state = self.state.setdefault(csid, {"length": 0, "type": 0, "payload": bytearray()})
            if fmt <= 2:
                self.recvn(3)
            if fmt <= 1:
                state["length"] = int.from_bytes(self.recvn(3), "big")
                state["type"] = self.recvn(1)[0]
                if fmt == 0:
                    self.recvn(4)
            remaining = state["length"] - len(state["payload"])
            state["payload"] += self.recvn(min(self.chunk, remaining))
            if len(state["payload"]) < state["length"]:
                continue
            message = (state["type"], bytes(state["payload"]))
            state["payload"] = bytearray()
            return message


def amf_read(buf, i):
    kind = buf[i]
    i += 1
    if kind == 0x00:
        return struct.unpack(">d", buf[i:i + 8])[0], i + 8
    if kind == 0x01:
        return buf[i] != 0, i + 1
    if kind == 0x02:
        size = int.from_bytes(buf[i:i + 2], "big")
        return buf[i + 2:i + 2 + size].decode("utf-8", "replace"), i + 2 + size
    if kind in (0x03, 0x08):
        if kind == 0x08:
            i += 4
        obj = {}
        while True:
            size = int.from_bytes(buf[i:i + 2], "big")
            i += 2
            if size == 0:
                return obj, i + 1
            key = buf[i:i + size].decode("utf-8", "replace")
            i += size
            value, i = amf_read(buf, i)
            obj[key] = value
    if kind == 0x05:
        return None, i
    if kind == 0x06:
        return None, i
    raise ValueError("amf0 type %d" % kind)


def amf_str(text):
    raw = text.encode()
    return b"\x02" + len(raw).to_bytes(2, "big") + raw


def amf_num(value):
    return b"\x00" + struct.pack(">d", value)


def amf_object(pairs):
    out = b"\x03"
    for key, value in pairs.items():
        raw = key.encode()
        out += len(raw).to_bytes(2, "big") + raw + value
    return out + b"\x00\x00\x09"


def rtmp_send(conn, csid, stream_id, msg_type, payload):
    out = bytearray([csid])
    out += b"\x00\x00\x00"
    out += len(payload).to_bytes(3, "big")
    out.append(msg_type)
    out += stream_id.to_bytes(4, "little")
    out += payload[:128]
    rest = payload[128:]
    while rest:
        out += bytes([0xC0 | csid]) + rest[:128]
        rest = rest[128:]
    conn.sendall(bytes(out))


def run_rtmp_server(args, tls=False):
    bind, portfile, logfile, bytesfile = args[:4]
    disconnect_after = int(args[4]) if len(args) > 4 else 0
    sock = listen_tcp(bind if ":" in bind else bind + ":0")
    write_portfile(portfile, sock.getsockname()[1])
    context = None
    if tls:
        context = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
        context.load_cert_chain(os.environ["PUSH_TLS_CERT"], os.environ["PUSH_TLS_KEY"])

        def on_sni(_sock, name, _ctx):
            record(logfile, "sni %s" % (name or ""))
            return None

        context.set_servername_callback(on_sni)
    while True:
        conn, peer = sock.accept()
        record(logfile, "accept %s:%s" % peer)
        if context is not None:
            try:
                conn = context.wrap_socket(conn, server_side=True)
            except (ssl.SSLError, OSError) as exc:
                record(logfile, "tls-fail %s" % exc.__class__.__name__)
                conn.close()
                continue
        threading.Thread(target=serve_rtmp, args=(conn, logfile, bytesfile, disconnect_after),
                         daemon=True).start()


def serve_rtmp(conn, logfile, bytesfile, disconnect_after):
    total = 0
    try:
        conn.settimeout(30)
        recvn(conn, 1)
        c1 = recvn(conn, 1536)
        conn.sendall(b"\x00" * 1 + b"\x00" * 8 + os.urandom(1528) + c1)
        recvn(conn, 1536)
        reader = ChunkReader(conn)
        while True:
            msg_type, payload = reader.message()
            if msg_type != 20:
                if msg_type in (8, 9, 18):
                    total += len(payload)
                    with open(bytesfile, "w") as f:
                        f.write(str(total))
                    if disconnect_after and total >= disconnect_after:
                        record(logfile, "disconnect-after %d" % total)
                        conn.close()
                        return
                continue
            name, at = amf_read(payload, 0)
            txn, at = amf_read(payload, at)
            if name == "connect":
                obj, _ = amf_read(payload, at)
                if isinstance(obj, dict):
                    record(logfile, "connect tcurl=%s app=%s" % (obj.get("tcUrl", ""), obj.get("app", "")))
                body = (amf_str("_result") + amf_num(txn) +
                        amf_object({"fmsVer": amf_str("FMS/3,0,1,123"), "capabilities": amf_num(31)}) +
                        amf_object({"level": amf_str("status"), "code": amf_str("NetConnection.Connect.Success"),
                                    "description": amf_str("Connection succeeded."), "objectEncoding": amf_num(0)}))
                rtmp_send(conn, 3, 0, 20, body)
            elif name == "createStream":
                rtmp_send(conn, 3, 0, 20, amf_str("_result") + amf_num(txn) + b"\x05" + amf_num(1))
            elif name == "publish":
                body = (amf_str("onStatus") + amf_num(0) + b"\x05" +
                        amf_object({"level": amf_str("status"), "code": amf_str("NetStream.Publish.Start"),
                                    "description": amf_str("Start publishing")}))
                rtmp_send(conn, 5, 0, 20, body)
    except (EOFError, OSError, ValueError) as exc:
        record(logfile, "end %s" % exc.__class__.__name__)
    finally:
        try:
            conn.close()
        except OSError:
            pass


# ------------------------------------------------------------------ client

PROBE_FLAGS = ("-version", "-encoders", "-decoders", "-hwaccels", "-codecs", "-filters",
               "-pix_fmts", "-formats", "-bsfs", "-muxers", "-demuxers", "-protocols",
               "-buildconf", "-hide_banner")


def real_ffmpeg():
    return os.environ.get("RFFMPEG_REAL_FFMPEG") or "ffmpeg"


def client_main(argv):
    if any(flag in argv for flag in PROBE_FLAGS):
        os.execvp(real_ffmpeg(), [real_ffmpeg()] + argv)
    target = argv[-1]
    if "://" not in target:
        # A file target is not a push: let the real ffmpeg produce it.
        os.execvp(real_ffmpeg(), [real_ffmpeg()] + argv)
    if target.split("://", 1)[0].lower() == "srt":
        # SRT needs a real SRT handshake on both ends; the Worker still relays
        # the datagrams through the judged address, so the real ffmpeg client
        # is the correct peer for this family.
        os.execvp(real_ffmpeg(), [real_ffmpeg()] + argv)
    scheme, _, rest = target.partition("://")
    scheme = scheme.lower()
    query = {}
    if "?" in rest:
        rest, _, raw = rest.partition("?")
        for part in raw.split("&"):
            key, _, value = part.partition("=")
            query[key] = value
    if query.get("real") == "1":
        os.execvp(real_ffmpeg(), [real_ffmpeg()] + argv)
    hostpart, _, path = rest.partition("/")
    host, port = split_hostport(hostpart)
    hostname = host
    if "/realfixture/" in "/" + path:
        # Some cases need ffmpeg's own protocol implementation on the client
        # side (negative timestamps, RTSPS); the Worker still reads the path,
        # the judged address and the connection list itself.
        os.execvp(real_ffmpeg(), [real_ffmpeg()] + argv)
    proxy = os.environ.get("http_proxy") or os.environ.get("HTTP_PROXY")
    for index, arg in enumerate(argv):
        if arg == "-http_proxy" and index + 1 < len(argv):
            # ffmpeg's option wins over the environment, as it does natively.
            proxy = argv[index + 1]
            break
    if proxy and "://" in proxy:
        proxy = proxy.split("://", 1)[1].rstrip("/")
    if scheme in ("http", "rtmpt", "https"):
        return client_http(scheme, host, port, hostname, path, target, proxy, query)
    if scheme in ("rtmp", "rtmps"):
        return client_rtmp(scheme, host, port, hostname, target, proxy, path)
    if scheme in ("rtsp", "rtsps"):
        return client_rtsp(scheme, host, port, proxy, path, argv)
    if scheme == "ftp":
        return client_ftp(host, port, path, query)
    if scheme in ("udp", "rtp", "rtp_mpegts"):
        return client_datagrams(scheme, host, port, argv, query)
    sys.stderr.write("fixture: unsupported scheme %s\n" % scheme)
    return 1


def client_http(scheme, host, port, hostname, path, target, proxy, query):
    tls = scheme == "https"
    try:
        if tls:
            if not proxy:
                return 1
            sock = socket.create_connection(split_hostport(proxy), timeout=20)
            sock.sendall(("CONNECT %s:%d HTTP/1.1\r\nHost: %s:%d\r\n\r\n" %
                          (hostname, port, hostname, port)).encode())
            status = read_connect_response(sock)
            if not (200 <= status < 300):
                return 1
            context = ssl.SSLContext(ssl.PROTOCOL_TLS_CLIENT)
            context.check_hostname = False
            context.verify_mode = ssl.CERT_NONE
            sock = context.wrap_socket(sock, server_hostname=hostname)
        else:
            sock = socket.create_connection(split_hostport(proxy) if proxy else (host, port), timeout=20)
        via_proxy = proxy is not None
        request_target = target if via_proxy else "/" + path
        if scheme == "rtmpt" and via_proxy:
            # The RTMPT tunnel is an HTTP conversation: ffmpeg sends http://
            # requests carrying the tunnel path, not the rtmpt:// URL.
            request_target = "http://%s:%d/%s" % (hostname, port, path)
        if tls:
            request_target = "/" + path
        body = PAYLOAD
        head = ("PUT %s HTTP/1.1\r\nHost: %s:%d\r\nContent-Length: %d\r\nConnection: close\r\n\r\n" %
                (request_target, hostname, port, len(body)))
        sock.sendall(head.encode() + body)
        status = read_status(sock)
        if query.get("second") == "1" and 200 <= status < 300:
            # A protocol that issues a second upload request after the first
            # one delivered media; its guidance must not cause a re-delivery.
            second_target = (request_target + "2") if via_proxy else "/" + path + "2"
            second_body = PAYLOAD[:64]
            sock2 = socket.create_connection(split_hostport(proxy) if proxy else (host, port), timeout=20)
            sock2.sendall(("PUT %s HTTP/1.1\r\nHost: %s:%d\r\nContent-Length: %d\r\nConnection: close\r\n\r\n" %
                           (second_target, hostname, port, len(second_body))).encode() + second_body)
            second_status = read_status(sock2)
            sock2.close()
            if not (200 <= second_status < 300):
                return 1
        if 300 <= status < 400 and query.get("follow") == "1" and not tls:
            location = read_location(sock)
            if not location:
                return 1
            parsed_scheme, _, parsed_rest = location.partition("://")
            next_hostpart, _, next_path = parsed_rest.partition("/")
            next_host, next_port = split_hostport(next_hostpart)
            sock.close()
            sock = socket.create_connection(split_hostport(proxy) if proxy else (next_host, next_port), timeout=20)
            next_target = location if via_proxy else "/" + next_path
            head = ("PUT %s HTTP/1.1\r\nHost: %s:%d\r\nContent-Length: %d\r\nConnection: close\r\n\r\n" %
                    (next_target, next_host, next_port, len(body)))
            sock.sendall(head.encode() + body)
            status = read_status(sock)
        sock.close()
        return 0 if 200 <= status < 300 else 1
    except OSError as exc:
        sys.stderr.write("fixture http: %s\n" % exc)
        return 1


def read_status(sock):
    data = b""
    while b"\r\n" not in data:
        chunk = sock.recv(1)
        if not chunk:
            return 0
        data += chunk
    parts = data.split(b" ")
    try:
        return int(parts[1])
    except (IndexError, ValueError):
        return 0

def read_connect_response(sock):
    # A CONNECT tunnel is followed by TLS; the whole proxy response head must be
    # consumed first, or the TLS record layer reads the leftover CRLF.
    data = b""
    while b"\r\n\r\n" not in data:
        chunk = sock.recv(1)
        if not chunk:
            return 0
        data += chunk
    try:
        return int(data.split(b" ")[1])
    except (IndexError, ValueError):
        return 0

def read_location(sock):
    # The status line was consumed; read the remaining headers.
    data = b""
    while b"\r\n\r\n" not in data:
        chunk = sock.recv(1)
        if not chunk:
            break
        data += chunk
    for line in data.decode("latin-1").split("\r\n"):
        name, _, value = line.partition(":")
        if name.strip().lower() == "location":
            return value.strip()
    return ""


def client_rtmp(scheme, host, port, hostname, target, proxy, path):
    try:
        if scheme == "rtmps":
            if not proxy:
                return 1
            sock = socket.create_connection(split_hostport(proxy), timeout=20)
            sock.sendall(("CONNECT %s:%d HTTP/1.1\r\nHost: %s:%d\r\n\r\n" %
                          (hostname, port, hostname, port)).encode())
            status = read_connect_response(sock)
            if not (200 <= status < 300):
                return 1
            context = ssl.SSLContext(ssl.PROTOCOL_TLS_CLIENT)
            context.check_hostname = False
            context.verify_mode = ssl.CERT_NONE
            sock = context.wrap_socket(sock, server_hostname=hostname)
        else:
            sock = socket.create_connection((host, port), timeout=20)
        sock.settimeout(20)
        sock.sendall(b"\x03" + b"\x00" * 8 + os.urandom(1528))
        recvn(sock, 1)
        s1 = recvn(sock, 1536)
        recvn(sock, 1536)
        sock.sendall(s1)
        connect = amf_str("connect") + amf_num(1) + amf_object({
            "app": amf_str(path.split("/")[0] or "live"),
            "tcUrl": amf_str(target),
            "flashVer": amf_str("FMLE/3.0"),
        })
        rtmp_send(sock, 3, 0, 20, connect)
        rtmp_send(sock, 3, 0, 20, amf_str("createStream") + amf_num(2) + b"\x05")
        rtmp_send(sock, 3, 0, 20, amf_str("publish") + amf_num(3) + b"\x05" +
                  amf_str("/" + path) + amf_str("live"))
        for _ in range(8):
            rtmp_send(sock, 4, 1, 8, PAYLOAD[:1000])
        time.sleep(0.2)
        sock.settimeout(1)
        try:
            while True:
                data = sock.recv(4096)
                if not data:
                    sock.close()
                    return 1
        except socket.timeout:
            sock.close()
            return 0
        except OSError:
            sock.close()
            return 1
    except OSError as exc:
        sys.stderr.write("fixture rtmp: %s\n" % exc)
        return 1


def client_rtsp(scheme, host, port, proxy, path, argv):
    try:
        if scheme == "rtsps":
            if not proxy:
                return 1
            sock = socket.create_connection(split_hostport(proxy), timeout=20)
            sock.sendall(("CONNECT %s:%d HTTP/1.1\r\nHost: %s:%d\r\n\r\n" %
                          (host, port, host, port)).encode())
            status = read_connect_response(sock)
            if not (200 <= status < 300):
                return 1
            context = ssl.SSLContext(ssl.PROTOCOL_TLS_CLIENT)
            context.check_hostname = False
            context.verify_mode = ssl.CERT_NONE
            sock = context.wrap_socket(sock, server_hostname=host)
        else:
            sock = socket.create_connection((host, port), timeout=20)
        sock.settimeout(20)
        session = {"cseq": 0, "buffer": b""}

        def request(method, extra="", body=b""):
            session["cseq"] += 1
            head = "%s rtsp://%s:%d/%s RTSP/1.0\r\nCSeq: %d\r\n" % (method, host, port, path, session["cseq"])
            head += extra
            if body:
                head += "Content-Length: %d\r\n" % len(body)
            head += "\r\n"
            sock.sendall(head.encode() + body)
            return read_rtsp_response(sock, session)

        request("OPTIONS")
        request("ANNOUNCE", "Content-Type: application/sdp\r\n", b"v=0\r\n")
        status, headers, _ = request(
            "SETUP", "Transport: RTP/AVP/UDP;unicast;client_port=5000-5001;mode=record\r\n")
        if status != 200:
            return 1
        transport = headers.get("transport", "")
        source = "127.0.0.1"
        rtp_port = 0
        rtcp_port = 0
        for part in transport.split(";"):
            part = part.strip()
            if part.lower().startswith("source="):
                source = part.split("=", 1)[1]
            if part.lower().startswith("server_port="):
                first, _, second = part.split("=", 1)[1].partition("-")
                rtp_port = int(first)
                rtcp_port = int(second or first)
        if not rtp_port:
            return 1
        rtp = socket.socket(socket.AF_INET, socket.SOCK_DGRAM)
        rtcp = socket.socket(socket.AF_INET, socket.SOCK_DGRAM)
        for _ in range(4):
            rtp.sendto(PAYLOAD[:1000], (source, rtp_port))
            rtcp.sendto(PAYLOAD[:64], (source, rtcp_port))
        request("RECORD")
        for _ in range(4):
            rtp.sendto(PAYLOAD[:1000], (source, rtp_port))
        request("TEARDOWN")
        sock.close()
        return 0
    except OSError as exc:
        sys.stderr.write("fixture rtsp: %s\n" % exc)
        return 1


def read_rtsp_response(sock, session):
    while b"\r\n\r\n" not in session["buffer"]:
        chunk = sock.recv(4096)
        if not chunk:
            raise OSError("rtsp closed")
        session["buffer"] += chunk
    head, _, session["buffer"] = session["buffer"].partition(b"\r\n\r\n")
    lines = head.decode("latin-1").split("\r\n")
    parts = lines[0].split(" ")
    status = int(parts[1]) if len(parts) > 1 else 0
    headers = {}
    for line in lines[1:]:
        name, _, value = line.partition(":")
        headers[name.strip().lower()] = value.strip()
    return status, headers, session["buffer"]


def client_ftp(host, port, path, query):
    try:
        sock = socket.create_connection((host, port), timeout=20)
        sock.settimeout(20)

        def readline():
            data = b""
            while b"\n" not in data:
                chunk = sock.recv(1)
                if not chunk:
                    raise OSError("ftp closed")
                data += chunk
            return data.decode("latin-1").strip()

        def command(line):
            sock.sendall((line + "\r\n").encode())
            return readline()

        readline()
        command("USER anonymous")
        command("PASS guest")
        command("TYPE I")
        command("SIZE /" + path)
        if query.get("epsv") == "1":
            reply = command("EPSV")
            if not reply.startswith("229"):
                return 1
            data_port = int(reply.split("|||")[1].split("|")[0])
            data_host = host
        else:
            reply = command("PASV")
            if not reply.startswith("227"):
                return 1
            numbers = reply.split("(")[1].split(")")[0].split(",")
            data_host = ".".join(numbers[:4])
            data_port = int(numbers[4]) * 256 + int(numbers[5])
        data = socket.create_connection((data_host, data_port), timeout=20)
        command("STOR /" + path)
        data.sendall(PAYLOAD)
        data.close()
        command("QUIT")
        sock.close()
        return 0
    except OSError as exc:
        sys.stderr.write("fixture ftp: %s\n" % exc)
        return 1


def client_datagrams(scheme, host, port, argv, query):
    try:
        sock = socket.socket(socket.AF_INET, socket.SOCK_DGRAM)
        ports = [(port, PAYLOAD[:1200])]
        if scheme in ("rtp", "rtp_mpegts"):
            rtcp_port = query.get("rtcpport") or query.get("rtcp_port") or str(port + 1)
            ports.append((int(rtcp_port), PAYLOAD[:64]))
            if "prompeg" in " ".join(argv):
                ports.append((port + 2, PAYLOAD[:256]))
                ports.append((port + 4, PAYLOAD[:256]))
        for _ in range(8):
            for target_port, payload in ports:
                sock.sendto(payload, (host, target_port))
        sock.close()
        return 0
    except OSError as exc:
        sys.stderr.write("fixture dgram: %s\n" % exc)
        return 1


# ------------------------------------------------------------------ dispatch

def main():
    mode = sys.argv[1]
    args = sys.argv[2:]
    if mode == "client":
        return client_main(args)
    if mode == "tcp-counter":
        run_tcp_counter(args)
    elif mode == "udp-counter":
        run_udp_counter(args)
    elif mode == "tcp-garbage":
        run_tcp_garbage(args)
    elif mode == "http-proxy":
        run_http_proxy(args)
    elif mode == "http-server":
        opts = {"redirect": None, "redirect_self": False, "status": 200, "sni": None,
                "halt": False, "disconnect_after": None, "tls": False, "redirect_after": None,
                "refuse_early": False}
        positional = []
        index = 0
        while index < len(args):
            if args[index] == "--redirect":
                opts["redirect"] = args[index + 1]
                index += 2
            elif args[index] == "--status":
                opts["status"] = int(args[index + 1])
                index += 2
            elif args[index] == "--sni":
                opts["sni"] = args[index + 1]
                index += 2
            elif args[index] == "--halt":
                opts["halt"] = True
                index += 1
            elif args[index] == "--disconnect-after":
                opts["disconnect_after"] = int(args[index + 1])
                index += 2
            elif args[index] == "--redirect-after":
                opts["redirect_after"] = int(args[index + 1])
                index += 2
            elif args[index] == "--refuse-early":
                opts["refuse_early"] = True
                index += 1
            elif args[index] == "--redirect-self":
                opts["redirect_self"] = True
                index += 1
            elif args[index] == "--tls":
                opts["tls"] = True
                index += 1
            else:
                positional.append(args[index])
                index += 1
        state = HTTPState(positional[0], positional[1], positional[2], positional[3],
                          opts["redirect"], opts["redirect_self"], opts["status"], opts["sni"],
                          opts["halt"], opts["disconnect_after"], opts["tls"], opts["redirect_after"],
                          opts["refuse_early"])
        run_http_server(state)
    elif mode == "rtsp-server":
        opts = {"source": None, "server_port": 0, "tls": False}
        positional = []
        index = 0
        while index < len(args):
            if args[index] == "--source":
                opts["source"] = args[index + 1]
                index += 2
            elif args[index] == "--server-port":
                opts["server_port"] = int(args[index + 1])
                index += 2
            elif args[index] == "--tls":
                opts["tls"] = True
                index += 1
            else:
                positional.append(args[index])
                index += 1
        run_rtsp_server(RTSPState(positional[0], positional[1], positional[2],
                                  opts["source"], opts["server_port"], opts["tls"]))
    elif mode == "ftp-server":
        opts = {"pasv_guidance": None, "epsv": False}
        positional = []
        index = 0
        while index < len(args):
            if args[index] == "--pasv-guidance":
                opts["pasv_guidance"] = args[index + 1]
                index += 2
            elif args[index] == "--epsv":
                opts["epsv"] = True
                index += 1
            else:
                positional.append(args[index])
                index += 1
        run_ftp_server(FTPState(positional[0], positional[1], positional[2], positional[3],
                                opts["pasv_guidance"], opts["epsv"]))
    elif mode == "rtmp-server":
        run_rtmp_server(args, tls=False)
    elif mode == "rtmps-server":
        run_rtmp_server(args, tls=True)
    else:
        sys.stderr.write("unknown fixture mode %s\n" % mode)
        return 2
    return 0


if __name__ == "__main__":
    sys.exit(main())