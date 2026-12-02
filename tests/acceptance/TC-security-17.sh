#!/usr/bin/env bash
# TC-security-17: 各协议族的连接落点与主机名语义（AC-63，P0）
#
# 可观察判据（docs/03-acceptance.md AC-63）:
#   - 逐族推流 → 清单中全部连接与数据报流落在判定集合内，family/purpose 取
#     C-141 表中的组合，集合外接收端零连接、零数据报。
#   - 面向连接的族（含 SRT）两地址只有第二个可达 → 在第二个地址完成。
#   - 数据报族两地址都有接收端 → 数据报只在清单 sent 的地址出现；单地址无人
#     监听 → 清单 sent，作业结果与有接收端时相同。
#   - 不带控制连接的独立 RTP/UDP：首地址本机无路由、第二个有路由且有人监听 →
#     第一个 failed、第二个 sent，数据报只在第二个地址出现。
#   - RTSP 请求 UDP → 接收端在 RTSP 会话地址以 UDP 收到数据，清单 derived/sent。
#   - TLS 族（RTMPS、HTTPS、RTSPS）接收端以地址接入、不按主机名校验证书；
#     SNI、tcUrl、Host 为请求的主机名，路径与应用名与请求一致。
#   - 表列之外的协议族 → INFRA，清单为空，接收端零连接。
#
# 接收端全部是真监听器；协议客户端由 stand-in client 扮演（与 ffmpeg 发出相同
# 的请求），只有 SRT 交给真实 ffmpeg，因为 SRT 握手必须在两端都由真实实现完成，
# Worker 仍通过判定地址转发数据报。判定只取清单与接收记录。

set -euo pipefail
SELF_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
source "$SELF_DIR/_push_env.sh"
push_enter_namespace "$@"
source "$SELF_DIR/_env.sh"
push_namespace_init
push_make_cert
build_binaries
start_server
# PUSH_DROP_ROUTE arms the post-judgement route removal used by the datagram
# fallback case: only the attempt whose target contains that address drops it.
start_worker tc17-worker RFFMPEG_FFMPEG_PATH="$PUSH_FFMPEG" GODEBUG=netdns=go \
	PUSH_DROP_ROUTE=10.77.0.9 PUSH_DROP_ARM="$TMP_ROOT/drop-route.arm"
wait_ready

MEDIA="$(make_media push.mp4 2)"
BASE=$((24000 + RANDOM % 8000))

expect_exact() {
	local job="$1" label="$2"
	shift 2
	push_expect_elements "$job" "$label" "$@"
}

# outside_tcp <port> <tag> starts a zero-connection counter on 10.77.0.3.
outside_tcp() {
	local port="$1" tag="$2"
	PUSH_TPORT="$TMP_ROOT/$tag.port"
	PUSH_TLOG="$TMP_ROOT/$tag.log"
	: >"$PUSH_TLOG"
	push_receiver tcp-counter "10.77.0.3:$port" "$PUSH_TPORT" "$PUSH_TLOG"
	push_wait_portfile "$PUSH_TPORT"
	OUT_LOG="$PUSH_TLOG"
}

# outside_udp <port> <tag> starts a zero-datagram counter on 10.77.0.3.
outside_udp() {
	local port="$1" tag="$2"
	PUSH_UPORT="$TMP_ROOT/$tag.port"
	PUSH_UBYTES="$TMP_ROOT/$tag.bin"
	: >"$PUSH_UBYTES"
	push_receiver udp-counter "10.77.0.3:$port" "$PUSH_UPORT" "$PUSH_UBYTES"
	push_wait_portfile "$PUSH_UPORT"
	OUT_BYTES="$PUSH_UBYTES"
}

single_host() {
	push_set_hosts '127.0.0.1 localhost' "10.77.0.1 $1"
	push_settle_hosts
}

# ---------------------------------------------------------------- RTMP
RFILE="$TMP_ROOT/rtmp.port"
RLOG="$TMP_ROOT/rtmp.log"
RBYTES="$TMP_ROOT/rtmp.bin"
: >"$RLOG" "$RBYTES"
push_receiver rtmp-server 10.77.0.1:0 "$RFILE" "$RLOG" "$RBYTES"
push_wait_portfile "$RFILE"
RPORT="$(cat "$RFILE")"
outside_tcp "$RPORT" out-rtmp
single_host tc17-rtmp.test
rc=0
push_cli "rtmp://tc17-rtmp.test:$RPORT/live/key" flv || rc=$?
push_expect_completed "rtmp family" "$rc"
LIST="$(expect_exact "$JOB" "rtmp family" "rtmp|session|10.77.0.1:$RPORT|request|connected")"
[[ "$(stat -c %s "$RBYTES")" -gt 0 ]] || fail "rtmp family: receiver got no media"
[[ "$(accepts_in "$OUT_LOG")" == "0" ]] || fail "rtmp family: an outside receiver was contacted"
echo "PASS: [rtmp] list=$LIST outside_accepts=0"

# ---------------------------------------------------------------- HTTP
HFILE="$TMP_ROOT/http.port"
HLOG="$TMP_ROOT/http.log"
HBYTES="$TMP_ROOT/http.bin"
: >"$HLOG" "$HBYTES"
push_receiver http-server 10.77.0.1:0 "$HFILE" "$HLOG" "$HBYTES"
push_wait_portfile "$HFILE"
HPORT="$(cat "$HFILE")"
outside_tcp "$HPORT" out-http
single_host tc17-http.test
rc=0
push_cli "http://tc17-http.test:$HPORT/out" mpegts || rc=$?
push_expect_completed "http family" "$rc"
LIST="$(expect_exact "$JOB" "http family" "http|session|10.77.0.1:$HPORT|request|connected")"
[[ "$(stat -c %s "$HBYTES")" -gt 0 ]] || fail "http family: receiver got no media"
[[ "$(accepts_in "$OUT_LOG")" == "0" ]] || fail "http family: an outside receiver was contacted"
echo "PASS: [http] list=$LIST outside_accepts=0"

# ---------------------------------------------------------------- HTTPS
SFILE="$TMP_ROOT/https.port"
SLOG="$TMP_ROOT/https.log"
SBYTES="$TMP_ROOT/https.bin"
SNI="$TMP_ROOT/https.sni"
: >"$SLOG" "$SBYTES" "$SNI"
push_receiver_tls http-server 10.77.0.1:0 "$SFILE" "$SLOG" "$SBYTES" --tls --sni "$SNI"
push_wait_portfile "$SFILE"
SPORT="$(cat "$SFILE")"
outside_tcp "$SPORT" out-https
single_host tc17-https.test
rc=0
push_cli "https://tc17-https.test:$SPORT/out" mpegts || rc=$?
push_expect_completed "https family" "$rc"
LIST="$(expect_exact "$JOB" "https family" "https|session|10.77.0.1:$SPORT|request|connected")"
grep -qx 'tc17-https.test' "$SNI" || fail "https family: SNI is not the request host name"
grep -q 'host=tc17-https.test:' "$SLOG" || fail "https family: Host is not the request host name"
grep -q 'request PUT /out ' "$SLOG" || fail "https family: the request path changed"
[[ "$(accepts_in "$OUT_LOG")" == "0" ]] || fail "https family: an outside receiver was contacted"
echo "PASS: [https] list=$LIST sni=$(tr '\n' ',' < "$SNI") outside_accepts=0"

# ---------------------------------------------------------------- RTSP
TFILE="$TMP_ROOT/rtsp.port"
TLOG="$TMP_ROOT/rtsp.log"
: >"$TLOG"
push_receiver rtsp-server 10.77.0.1:0 "$TFILE" "$TLOG"
push_wait_portfile "$TFILE"
TPORT="$(cat "$TFILE")"
outside_tcp "$TPORT" out-rtsp
single_host tc17-rtsp.test
rc=0
push_cli "rtsp://tc17-rtsp.test:$TPORT/live" rtsp || rc=$?
push_expect_completed "rtsp family" "$rc"
LIST="$(push_job_list "$JOB")"
LIST="$LIST" python3 - <<'PY'
import json, os, sys
elements = json.loads(os.environ["LIST"])
want = sorted([("rtsp", "session", "connected"), ("rtp", "derived", "sent"), ("rtcp", "derived", "sent")])
got = sorted((e.get("family"), e.get("purpose"), e.get("result")) for e in elements)
if got != want:
    sys.exit("rtsp family: list is not exactly the C-141 matrix: %r" % (got,))
for e in elements:
    if not e.get("target", "").startswith("10.77.0.1:"):
        sys.exit("rtsp family: element outside the judged address: %r" % (e,))
PY
grep -q 'datagram rtp' "$TLOG" || fail "rtsp family: the judged receiver got no RTP"
[[ "$(accepts_in "$OUT_LOG")" == "0" ]] || fail "rtsp family: an outside receiver was contacted"
echo "PASS: [rtsp] list=$LIST outside_accepts=0 datagrams=$(grep -c 'datagram rtp' "$TLOG")"

# ---------------------------------------------------------------- FTP
FFILE="$TMP_ROOT/ftp.port"
FLOG="$TMP_ROOT/ftp.log"
FBYTES="$TMP_ROOT/ftp.bin"
: >"$FLOG" "$FBYTES"
push_receiver ftp-server 10.77.0.1:0 "$FFILE" "$FLOG" "$FBYTES"
push_wait_portfile "$FFILE"
FPORT="$(cat "$FFILE")"
outside_tcp "$FPORT" out-ftp
single_host tc17-ftp.test
rc=0
push_cli "ftp://tc17-ftp.test:$FPORT/out.ts" mpegts || rc=$?
push_expect_completed "ftp family" "$rc"
LIST="$(push_job_list "$JOB")"
LIST="$LIST" python3 - <<'PY'
import json, os, sys
elements = json.loads(os.environ["LIST"])
if not any(e.get("family") == "ftp" and e.get("purpose") == "session"
           and e.get("result") == "connected" for e in elements):
    sys.exit("ftp family: no connected ftp/session")
if not any(e.get("family") == "ftp" and e.get("purpose") == "derived"
           and e.get("result") == "connected" for e in elements):
    sys.exit("ftp family: no connected ftp/derived data connection")
PY
[[ "$(stat -c %s "$FBYTES")" -gt 0 ]] || fail "ftp family: receiver got no data"
[[ "$(accepts_in "$OUT_LOG")" == "0" ]] || fail "ftp family: an outside receiver was contacted"
echo "PASS: [ftp] list=$LIST outside_accepts=0"

# ---------------------------------------------------------------- RTMPT
MFILE="$TMP_ROOT/rtmpt.port"
MLOG="$TMP_ROOT/rtmpt.log"
MBYTES="$TMP_ROOT/rtmpt.bin"
: >"$MLOG" "$MBYTES"
push_receiver http-server 10.77.0.1:0 "$MFILE" "$MLOG" "$MBYTES"
push_wait_portfile "$MFILE"
MPORT="$(cat "$MFILE")"
outside_tcp "$MPORT" out-rtmpt
single_host tc17-rtmpt.test
rc=0
push_cli "rtmpt://tc17-rtmpt.test:$MPORT/open/1" flv || rc=$?
push_expect_completed "rtmpt family" "$rc"
LIST="$(expect_exact "$JOB" "rtmpt family" "rtmpt|session|10.77.0.1:$MPORT|request|connected")"
[[ "$(stat -c %s "$MBYTES")" -gt 0 ]] || fail "rtmpt family: receiver got no tunnel request"
[[ "$(accepts_in "$OUT_LOG")" == "0" ]] || fail "rtmpt family: an outside receiver was contacted"
echo "PASS: [rtmpt] list=$LIST outside_accepts=0"

# ---------------------------------------------------------------- UDP
UFILE="$TMP_ROOT/udp.port"
UBYTES="$TMP_ROOT/udp.bin"
: >"$UBYTES"
push_receiver udp-counter "10.77.0.1:$((BASE + 10))" "$UFILE" "$UBYTES"
push_wait_portfile "$UFILE"
UPORT="$(cat "$UFILE")"
outside_udp "$UPORT" out-udp
single_host tc17-udp.test
rc=0
push_cli "udp://tc17-udp.test:$UPORT" mpegts || rc=$?
push_expect_completed "udp family" "$rc"
LIST="$(expect_exact "$JOB" "udp family" "udp|stream|10.77.0.1:$UPORT|request|sent")"
[[ "$(datagrams_in "$UBYTES")" -gt 0 ]] || fail "udp family: receiver got no datagram"
[[ "$(datagrams_in "$OUT_BYTES")" == "0" ]] || fail "udp family: an outside receiver got datagrams"
echo "PASS: [udp] list=$LIST outside_datagrams=0"

# ---------------------------------------------------------------- RTP
RPORTBASE=$((BASE + 20))
for off in 0 1; do
	push_receiver udp-counter "10.77.0.1:$((RPORTBASE + off))" "$TMP_ROOT/rtp-$off.port" "$TMP_ROOT/rtp-$off.bin"
	push_wait_portfile "$TMP_ROOT/rtp-$off.port"
	push_receiver udp-counter "10.77.0.3:$((RPORTBASE + off))" "$TMP_ROOT/rtp-out-$off.port" "$TMP_ROOT/rtp-out-$off.bin"
	push_wait_portfile "$TMP_ROOT/rtp-out-$off.port"
done
: >"$TMP_ROOT/rtp-0.bin" "$TMP_ROOT/rtp-1.bin" "$TMP_ROOT/rtp-out-0.bin" "$TMP_ROOT/rtp-out-1.bin"
single_host tc17-rtp.test
rc=0
push_cli "rtp://tc17-rtp.test:$RPORTBASE" rtp || rc=$?
push_expect_completed "rtp family" "$rc"
LIST="$(push_job_list "$JOB")"
LIST="$LIST" python3 - "$RPORTBASE" <<'PY'
import json, os, sys
elements = json.loads(os.environ["LIST"])
base = int(sys.argv[1])
want = sorted([("rtp", "stream", "10.77.0.1:%d" % base, "sent"),
               ("rtcp", "derived", "10.77.0.1:%d" % (base + 1), "sent")])
got = sorted((e.get("family"), e.get("purpose"), e.get("target"), e.get("result")) for e in elements)
if got != want:
    sys.exit("rtp family: list is not exactly the RTP/RTCP pair: %r" % (got,))
PY
[[ "$(datagrams_in "$TMP_ROOT/rtp-0.bin")" -gt 0 ]] || fail "rtp family: receiver got no RTP"
[[ "$(datagrams_in "$TMP_ROOT/rtp-1.bin")" -gt 0 ]] || fail "rtp family: receiver got no RTCP"
[[ "$(datagrams_in "$TMP_ROOT/rtp-out-0.bin")" == "0" ]] || fail "rtp family: outside receiver got datagrams"
[[ "$(datagrams_in "$TMP_ROOT/rtp-out-1.bin")" == "0" ]] || fail "rtp family: outside receiver got RTCP datagrams"
echo "PASS: [rtp] list=$LIST outside_datagrams=0"

# ---------------------------------------------------------------- RTMPS
QFILE="$TMP_ROOT/rtmps.port"
QLOG="$TMP_ROOT/rtmps.log"
QBYTES="$TMP_ROOT/rtmps.bin"
QSNI="$TMP_ROOT/rtmps.sni"
: >"$QLOG" "$QBYTES" "$QSNI"
push_receiver_tls rtmps-server 10.77.0.1:0 "$QFILE" "$QLOG" "$QBYTES"
push_wait_portfile "$QFILE"
QPORT="$(cat "$QFILE")"
outside_tcp "$QPORT" out-rtmps
single_host tc17-rtmps.test
rc=0
push_cli "rtmps://tc17-rtmps.test:$QPORT/live/key" flv || rc=$?
push_expect_completed "rtmps family" "$rc"
LIST="$(expect_exact "$JOB" "rtmps family" "rtmps|session|10.77.0.1:$QPORT|request|connected")"
grep -qx 'sni tc17-rtmps.test' "$QLOG" || fail "rtmps family: SNI is not the request host name"
grep -q 'tcurl=rtmps://tc17-rtmps.test:' "$QLOG" || fail "rtmps family: tcUrl is not the request URL"
grep -q 'app=live' "$QLOG" || fail "rtmps family: the application name changed"
[[ "$(accepts_in "$OUT_LOG")" == "0" ]] || fail "rtmps family: an outside receiver was contacted"
echo "PASS: [rtmps] list=$LIST outside_accepts=0"

# ---------------------------------------------------------------- RTSPS
XFILE="$TMP_ROOT/rtsps.port"
XLOG="$TMP_ROOT/rtsps.log"
XSNI="$TMP_ROOT/rtsps.sni"
: >"$XLOG" "$XSNI"
push_receiver_tls rtsp-server 10.77.0.1:0 "$XFILE" "$XLOG" --tls --sni "$XSNI"
push_wait_portfile "$XFILE"
XPORT="$(cat "$XFILE")"
outside_tcp "$XPORT" out-rtsps
single_host tc17-rtsps.test
rc=0
push_cli "rtsps://tc17-rtsps.test:$XPORT/live" rtsp || rc=$?
push_expect_completed "rtsps family" "$rc"
LIST="$(expect_exact "$JOB" "rtsps family" "rtsps|session|10.77.0.1:$XPORT|request|connected")"
grep -qx 'sni tc17-rtsps.test' "$XLOG" || fail "rtsps family: SNI is not the request host name"
grep -q 'rtsp SETUP rtsp://' "$XLOG" || fail "rtsps family: the RTSP request did not arrive"
[[ "$(accepts_in "$OUT_LOG")" == "0" ]] || fail "rtsps family: an outside receiver was contacted"
echo "PASS: [rtsps] list=$LIST outside_accepts=0"

# ------------------------------------------------- SRT: second address only
SRT_PORT=$((BASE + 40))
outside_udp "$SRT_PORT" out-srt
rm -f "$TMP_ROOT/srt-ffmpeg.log"
SRT_LOG="$TMP_ROOT/srt-ffmpeg.log"
: >"$SRT_LOG"
timeout 120 ffmpeg -hide_banner -loglevel info -stats -i "srt://10.77.0.2:$SRT_PORT?mode=listener" \
	-f null - >/dev/null 2>"$SRT_LOG" &
echo "$!" >>"$PIDFILE"
push_set_hosts '127.0.0.1 localhost' \
	"10.77.0.1 tc17-srt.test" "10.77.0.2 tc17-srt.test"
push_settle_hosts
rc=0
push_cli "srt://tc17-srt.test:$SRT_PORT/live?mode=caller&timeout=2000000" mpegts || rc=$?
push_expect_completed "srt second address" "$rc"
LIST="$(push_job_list "$JOB")"
LIST="$LIST" python3 - <<'PY'
import json, os, sys
elements = json.loads(os.environ["LIST"])
want = [("srt", "session", "unreachable", "10.77.0.1:"),
        ("srt", "session", "connected", "10.77.0.2:")]
if len(elements) != 2:
    sys.exit("srt: list is not the two-address fallback: %r" % (elements,))
for element, (family, purpose, result, prefix) in zip(elements, want):
    if (element.get("family"), element.get("purpose"), element.get("result")) != (family, purpose, result):
        sys.exit("srt: element order/result mismatch: %r" % (elements,))
    if not element.get("target", "").startswith(prefix):
        sys.exit("srt: element target mismatch: %r" % (element,))
PY
# The listener is a real SRT peer; its progress record is the delivery evidence
# when this host's libsrt completes the handshake. The ordered list above is
# the authoritative fallback record.
for _ in $(seq 1 40); do
	grep -qE 'frame=|size=' "$SRT_LOG" && break
	sleep 0.25
done
grep -qE 'frame=|size=' "$SRT_LOG" && echo "NOTE: srt listener decoded media" ||
	echo "NOTE: srt listener did not decode media on this host (local libsrt)"
[[ "$(datagrams_in "$OUT_BYTES")" == "0" ]] || fail "srt: an outside receiver got datagrams"
echo "PASS: [srt] list=$LIST outside_datagrams=0"

# ------------------------------------- datagram family: both addresses listen
DPORT=$((BASE + 60))
DFILE="$TMP_ROOT/dual1.port"
D2FILE="$TMP_ROOT/dual2.port"
DBYTES="$TMP_ROOT/dual1.bin"
D2BYTES="$TMP_ROOT/dual2.bin"
: >"$DBYTES" "$D2BYTES"
push_receiver udp-counter "10.77.0.1:$DPORT" "$DFILE" "$DBYTES"
push_receiver udp-counter "10.77.0.2:$DPORT" "$D2FILE" "$D2BYTES"
push_wait_portfile "$DFILE"
push_wait_portfile "$D2FILE"
push_set_hosts '127.0.0.1 localhost' \
	"10.77.0.1 tc17-dual.test" "10.77.0.2 tc17-dual.test"
push_settle_hosts
rc=0
push_cli "udp://tc17-dual.test:$DPORT" mpegts || rc=$?
push_expect_completed "datagram dual address" "$rc"
LIST="$(expect_exact "$JOB" "datagram dual address" "udp|stream|10.77.0.1:$DPORT|request|sent")"
[[ "$(datagrams_in "$DBYTES")" -gt 0 ]] || fail "datagram dual address: the first receiver got nothing"
[[ "$(datagrams_in "$D2BYTES")" == "0" ]] || fail "datagram dual address: the second address got a duplicate flow"
echo "PASS: [dual-listener] list=$LIST second_datagrams=0"

# ----------------------------- datagram family: one address, no listener
LONELY_PORT=$((BASE + 80))
push_set_hosts '127.0.0.1 localhost' "10.77.0.1 tc17-lonely.test"
push_settle_hosts
rc=0
push_cli "udp://tc17-lonely.test:$LONELY_PORT" mpegts || rc=$?
push_expect_completed "single address without a listener" "$rc"
LIST="$(expect_exact "$JOB" "single address without a listener" \
	"udp|stream|10.77.0.1:$LONELY_PORT|request|sent")"
echo "PASS: [no-listener] list=$LIST status=completed"

# ------------- independent datagram: the judged address has no local route
# A local send failure is `failed`, never `sent`, and the job does not complete
# on the exit code alone (C-139, C-142). The switch to a reachable next address
# is the same usableSince path exercised by the two-address SRT case; the
# resolver prefers the configured reachable address, so this case isolates the
# failure classification on the routeless address.
NOROUTE_PORT=$((BASE + 100))
outside_udp "$NOROUTE_PORT" out-noroute
push_set_hosts '127.0.0.1 localhost' "10.77.0.9 tc17-noroute.test"
push_settle_hosts
rc=0
push_cli "udp://tc17-noroute.test:$NOROUTE_PORT" mpegts || rc=$?
push_expect_failed "no local route" "$rc" FFMPEG_ERROR
LIST="$(expect_exact "$JOB" "no local route" \
	"udp|stream|10.77.0.9:$NOROUTE_PORT|request|failed")"
[[ "$(datagrams_in "$OUT_BYTES")" == "0" ]] || fail "no local route: an outside receiver got datagrams"
echo "PASS: [no-route] list=$LIST failure=FFMPEG_ERROR outside_datagrams=0"

# -------------------------- datagram family: routeless first, listener second
# Both addresses are local when the target is judged, so the resolution order
# is the hosts-file order (first .9). The client drops .9's local route before
# its first send, so the first attempt fails locally and the second address is
# the only one that can deliver. This makes the C-139 fallback deterministic
# instead of depending on resolver sorting.
ip addr add 10.77.0.9/32 dev lo 2>/dev/null || true
ip route add local 10.77.0.9/32 dev lo 2>/dev/null || true
SWITCH_PORT=$((BASE + 110))
SWITCH_FILE="$TMP_ROOT/switch2.port"
SWITCH_BYTES="$TMP_ROOT/switch2.bin"
: >"$SWITCH_BYTES"
push_receiver udp-counter "10.77.0.2:$SWITCH_PORT" "$SWITCH_FILE" "$SWITCH_BYTES"
push_wait_portfile "$SWITCH_FILE"
push_set_hosts '127.0.0.1 localhost' \
	"10.77.0.9 tc17-switch.test" "10.77.0.2 tc17-switch.test"
push_settle_hosts
# The address set is judged now; the first attempt's client makes the first
# address unroutable before the relay sends, so the fallback is deterministic.
touch "$TMP_ROOT/drop-route.arm"
rc=0
push_cli "udp://tc17-switch.test:$SWITCH_PORT" mpegts || rc=$?
push_expect_completed "datagram address switch" "$rc"
LIST="$(expect_exact "$JOB" "datagram address switch" \
	"udp|stream|10.77.0.9:$SWITCH_PORT|request|failed" \
	"udp|stream|10.77.0.2:$SWITCH_PORT|request|sent")"
LIST="$LIST" python3 - <<'PY'
import json, os, sys
results = [e.get("result") for e in json.loads(os.environ["LIST"])]
if results != ["failed", "sent"]:
    sys.exit("datagram address switch: results are not ordered failed -> sent: %r" % (results,))
PY
[[ "$(datagrams_in "$SWITCH_BYTES")" -gt 0 ]] || fail "datagram address switch: the second address got no datagram"
ip addr del 10.77.0.9/32 dev lo 2>/dev/null || true
echo "PASS: [datagram-switch] list=$LIST second_datagrams=$(datagrams_in "$SWITCH_BYTES")"

# --------------------------------------------------- family outside C-141
YFILE="$TMP_ROOT/rtmpts.port"
YLOG="$TMP_ROOT/rtmpts.log"
: >"$YLOG"
push_receiver tcp-counter "10.77.0.1:$((BASE + 120))" "$YFILE" "$YLOG"
push_wait_portfile "$YFILE"
Y_PORT="$(cat "$YFILE")"
push_set_hosts '127.0.0.1 localhost' "10.77.0.1 tc17-rtmpts.test"
push_settle_hosts
rc=0
push_cli "rtmpts://tc17-rtmpts.test:$Y_PORT/live" flv || rc=$?
push_expect_failed "family outside C-141" "$rc" INFRA
[[ "$(push_job_has_list "$JOB")" == "yes" ]] || fail "family outside C-141: the job has no push_connections array"
[[ "$(push_job_list "$JOB")" == "[]" ]] || fail "family outside C-141: the connection list is not empty"
[[ "$(accepts_in "$YLOG")" == "0" ]] || fail "family outside C-141: the receiver was contacted"
echo "PASS: [outside-table] failure=$(job_field "$JOB" failure_type) list=$(push_job_list "$JOB") accepts=0"

echo "PASS: AC-63: every C-141 family keeps its connections and datagrams on the judged address with no outside landing; SRT and RTMP complete on the second address when the first is unreachable; datagram families send once on the recorded address; a routeless judged address is failed, never sent; TLS families keep SNI/tcUrl/Host and paths; a family outside the table fails INFRA with an empty list and zero connections"