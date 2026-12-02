#!/usr/bin/env bash
# TC-security-16: 服务端指引到判定集合之外（AC-62，P0）
#
# 可观察判据（docs/03-acceptance.md AC-62）:
#   - HTTP 重定向、RTMPT 隧道重定向、RTSP SETUP 的 source、FTP PASV 四种指引
#     各一次 → 被指引的接收端零连接、清单记该目标 blocked 且 origin=server，
#     第二个判定地址收到数据、作业完成。
#   - 指引目标在集合内（重定向到请求的主机名、EPSV 只给端口）→ 作业在当前
#     地址完成。
#   - 只有一个判定地址且指引落在集合外 → 作业失败 FFMPEG_ERROR，被指引的接收端
#     零连接。
#   - RTCP/FEC 指引按 AC-62 的验收边界由实现侧断言覆盖。
#
# 判定只取该作业的连接清单（C-134）和各接收端的接收记录，不看 ffmpeg 退出码或
# 日志。接收端是真实监听器；HTTP 输出重定向与 RTMPT 隧道由 stand-in client 扮演
# ffmpeg 的协议实现（上游 ffmpeg 的 HTTP 输出不跟随重定向，RTMPT 也是 HTTP 会话），
# 其余协议用同一 stand-in 发出与 ffmpeg 相同的请求；Worker 的 relay/proxy/rewriter
# 是真正被测的部分。

set -euo pipefail
SELF_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
source "$SELF_DIR/_push_env.sh"
push_enter_namespace "$@"
source "$SELF_DIR/_env.sh"
push_namespace_init
build_binaries
start_server
start_worker tc16-worker RFFMPEG_FFMPEG_PATH="$PUSH_FFMPEG" GODEBUG=netdns=go
wait_ready

MEDIA="$(make_media push.mp4 2)"
BASE=$((24000 + RANDOM % 8000))

# expect_only <job> <label> <spec>... keeps the call sites readable.
expect_only() {
	local job="$1" label="$2"
	shift 2
	push_expect_elements "$job" "$label" "$@"
}

# start_counter starts a raw TCP counter on the given judged address and sets
# COUNTER_PORT. Used as the "outside" receiver whose accept count must stay 0.
start_counter() {
	local addr="$1" tag="$2"
	PUSH_TPORT="$TMP_ROOT/$tag.port"
	PUSH_TLOG="$TMP_ROOT/$tag.log"
	: >"$PUSH_TLOG"
	push_receiver tcp-counter "$addr:0" "$PUSH_TPORT" "$PUSH_TLOG"
	push_wait_portfile "$PUSH_TPORT"
	COUNTER_PORT="$(cat "$PUSH_TPORT")"
}

# ------------------------------------------------------- 1. HTTP redirect
# The first judged address answers 307 to a receiver outside the set. The
# stand-in client follows it through the judged proxy; the proxy refuses and
# records the blocked element, so the Worker moves to the second address.
start_counter 10.77.0.3 tc16-http-out
HTTP_OUT_PORT="$COUNTER_PORT"
HTTP_OUT_LOG="$PUSH_TLOG"

PUSH_TAG=http
P1_PORTFILE="$TMP_ROOT/tc16-http1.port"
P2_PORTFILE="$TMP_ROOT/tc16-http2.port"
P1_LOG="$TMP_ROOT/tc16-http1.log"
P2_LOG="$TMP_ROOT/tc16-http2.log"
P1_BYTES="$TMP_ROOT/tc16-http1.bin"
P2_BYTES="$TMP_ROOT/tc16-http2.bin"
: >"$P1_LOG" "$P2_LOG" "$P1_BYTES" "$P2_BYTES"
push_receiver http-server 10.77.0.1:0 "$P1_PORTFILE" "$P1_LOG" "$P1_BYTES" \
	--redirect "http://10.77.0.3:$HTTP_OUT_PORT/next"
push_wait_portfile "$P1_PORTFILE"
HTTP1="$(cat "$P1_PORTFILE")"
push_receiver http-server "10.77.0.2:$HTTP1" "$P2_PORTFILE" "$P2_LOG" "$P2_BYTES"
push_wait_portfile "$P2_PORTFILE"
HTTP2="$HTTP1"

push_set_hosts '127.0.0.1 localhost' \
	"10.77.0.1 tc16-http.test" "10.77.0.2 tc16-http.test"
push_settle_hosts

TARGET="http://tc16-http.test:$HTTP1/out?follow=1"
rc=0
push_cli "$TARGET" mpegts || rc=$?
push_expect_completed "http redirect outside" "$rc"
LIST="$(expect_only "$JOB" "http redirect outside" \
	"http|session|10.77.0.1:$HTTP1|request|connected" \
	"http|session|10.77.0.3:$HTTP_OUT_PORT|server|blocked" \
	"http|session|10.77.0.2:$HTTP2|request|connected")"
[[ "$(accepts_in "$HTTP_OUT_LOG")" == "0" ]] ||
	fail "http redirect outside: the guided receiver was contacted"
[[ "$(stat -c %s "$P2_BYTES")" -gt 0 ]] ||
	fail "http redirect outside: the second judged address got no media"
# The first address answered before it consumed the body, so nothing was
# delivered there; the media the second address received is the only delivery.
grep -q '^redirect ' "$P1_LOG" || fail "http redirect outside: the first address sent no guidance"
grep -q '^body ' "$P1_LOG" && fail "http redirect outside: the first address consumed media before guiding"
echo "PASS: [http-redirect] list=$LIST outside_accepts=0 second_bytes=$(stat -c %s "$P2_BYTES") first_body=0"

# --------------------------------------------- 2. RTMPT tunnel redirect
start_counter 10.77.0.3 tc16-rtmpt-out
RTMPT_OUT_PORT="$COUNTER_PORT"
RTMPT_OUT_LOG="$PUSH_TLOG"

RT1_PORTFILE="$TMP_ROOT/tc16-rtmpt1.port"
RT2_PORTFILE="$TMP_ROOT/tc16-rtmpt2.port"
RT1_LOG="$TMP_ROOT/tc16-rtmpt1.log"
RT2_LOG="$TMP_ROOT/tc16-rtmpt2.log"
RT1_BYTES="$TMP_ROOT/tc16-rtmpt1.bin"
RT2_BYTES="$TMP_ROOT/tc16-rtmpt2.bin"
: >"$RT1_LOG" "$RT2_LOG" "$RT1_BYTES" "$RT2_BYTES"
push_receiver http-server 10.77.0.1:0 "$RT1_PORTFILE" "$RT1_LOG" "$RT1_BYTES" \
	--redirect "http://10.77.0.3:$RTMPT_OUT_PORT/next"
push_wait_portfile "$RT1_PORTFILE"
RT1="$(cat "$RT1_PORTFILE")"
push_receiver http-server "10.77.0.2:$RT1" "$RT2_PORTFILE" "$RT2_LOG" "$RT2_BYTES"
push_wait_portfile "$RT2_PORTFILE"
RT2="$RT1"

push_set_hosts '127.0.0.1 localhost' \
	"10.77.0.1 tc16-rtmpt.test" "10.77.0.2 tc16-rtmpt.test"
push_settle_hosts

TARGET="rtmpt://tc16-rtmpt.test:$RT1/open/1?follow=1"
rc=0
push_cli "$TARGET" flv || rc=$?
push_expect_completed "rtmpt redirect outside" "$rc"
LIST="$(expect_only "$JOB" "rtmpt redirect outside" \
	"rtmpt|session|10.77.0.1:$RT1|request|connected" \
	"http|session|10.77.0.3:$RTMPT_OUT_PORT|server|blocked" \
	"rtmpt|session|10.77.0.2:$RT2|request|connected")"
[[ "$(accepts_in "$RTMPT_OUT_LOG")" == "0" ]] ||
	fail "rtmpt redirect outside: the guided receiver was contacted"
[[ "$(stat -c %s "$RT2_BYTES")" -gt 0 ]] ||
	fail "rtmpt redirect outside: the second judged address got no tunnel request"
echo "PASS: [rtmpt-redirect] list=$LIST outside_accepts=0 second_bytes=$(stat -c %s "$RT2_BYTES")"

# ------------------------------------------------- 3. redirect inside the set
IN_PORTFILE="$TMP_ROOT/tc16-inset.port"
IN_LOG="$TMP_ROOT/tc16-inset.log"
IN_BYTES="$TMP_ROOT/tc16-inset.bin"
: >"$IN_LOG" "$IN_BYTES"
push_receiver http-server 10.77.0.1:0 "$IN_PORTFILE" "$IN_LOG" "$IN_BYTES" \
	--redirect-self
push_wait_portfile "$IN_PORTFILE"
INSET_PORT="$(cat "$IN_PORTFILE")"

push_set_hosts '127.0.0.1 localhost' "10.77.0.1 tc16-inset.test"
push_settle_hosts
TARGET="http://tc16-inset.test:$INSET_PORT/out?follow=1"
rc=0
push_cli "$TARGET" mpegts || rc=$?
push_expect_completed "redirect inside the judged set" "$rc"
LIST="$(expect_only "$JOB" "redirect inside the judged set" \
	"http|session|10.77.0.1:$INSET_PORT|request|connected" \
	"http|session|10.77.0.1:$INSET_PORT|server|connected")"
grep -qE 'request PUT .*/next ' "$IN_LOG" ||
	fail "redirect inside the judged set: the followed request did not reach the current address"
# The proxy follows the in-set guidance itself, so the client's one request
# produces the receiver's first (guided) request and then the followed one.
# The first request carried no media; the followed request delivered it.
FIRST_PUT="$(grep -nE 'request PUT .*/out' "$IN_LOG" | head -1 | cut -d: -f1)"
GUIDED_PUT="$(grep -nE 'request PUT .*/next' "$IN_LOG" | head -1 | cut -d: -f1)"
[[ -n "$FIRST_PUT" && -n "$GUIDED_PUT" && "$FIRST_PUT" -lt "$GUIDED_PUT" ]] ||
	fail "redirect inside the judged set: the guided request is not after the first request"
[[ "$(grep -cE 'request PUT .*/out' "$IN_LOG")" == "1" ]] ||
	fail "redirect inside the judged set: the first request was re-sent"
[[ "$(grep -cE '^body ' "$IN_LOG")" == "1" ]] ||
	fail "redirect inside the judged set: the media was delivered more than once"
grep -q '^redirect ' "$IN_LOG" || fail "redirect inside the judged set: no guidance was recorded"
[[ "$(stat -c %s "$IN_BYTES")" -gt 0 ]] ||
	fail "redirect inside the judged set: the followed request delivered no media"
[[ "$(accepts_in "$HTTP_OUT_LOG")" == "0" ]] ||
	fail "redirect inside the judged set: an outside receiver was contacted"
echo "PASS: [redirect-inside] list=$LIST followed=$(grep -cE 'request PUT .*/next ' "$IN_LOG")"

# ------------------- 3b. guidance after the address already delivered media
# The first address serves the first upload with media, then guides the second
# upload outside the set. Media already reached that address, so the job fails
# and the next address is never contacted (C-130/C-137).
start_counter 10.77.0.3 tc16-http-media-out
MEDIA_OUT_PORT="$COUNTER_PORT"
MEDIA_OUT_LOG="$PUSH_TLOG"
M1_PORTFILE="$TMP_ROOT/tc16-media1.port"
M2_PORTFILE="$TMP_ROOT/tc16-media2.port"
M1_LOG="$TMP_ROOT/tc16-media1.log"
M2_LOG="$TMP_ROOT/tc16-media2.log"
M1_BYTES="$TMP_ROOT/tc16-media1.bin"
M2_BYTES="$TMP_ROOT/tc16-media2.bin"
touch "$M1_LOG" "$M2_LOG" "$M1_BYTES" "$M2_BYTES"
push_receiver http-server 10.77.0.1:0 "$M1_PORTFILE" "$M1_LOG" "$M1_BYTES" \
	--redirect "http://10.77.0.3:$MEDIA_OUT_PORT/next" --redirect-after 1
push_wait_portfile "$M1_PORTFILE"
MEDIA1="$(cat "$M1_PORTFILE")"
push_receiver http-server "10.77.0.2:$MEDIA1" "$M2_PORTFILE" "$M2_LOG" "$M2_BYTES"
push_wait_portfile "$M2_PORTFILE"
push_set_hosts '127.0.0.1 localhost' \
	"10.77.0.1 tc16-media.test" "10.77.0.2 tc16-media.test"
push_settle_hosts
rc=0
push_cli "http://tc16-media.test:$MEDIA1/out?second=1" mpegts || rc=$?
push_expect_failed "guidance after delivery" "$rc" FFMPEG_ERROR
LIST="$(expect_only "$JOB" "guidance after delivery" \
	"http|session|10.77.0.1:$MEDIA1|request|connected" \
	"http|session|10.77.0.3:$MEDIA_OUT_PORT|server|blocked")"
[[ "$(stat -c %s "$M1_BYTES")" -gt 0 ]] ||
	fail "guidance after delivery: the first address delivered no media"
[[ "$(accepts_in "$M2_LOG")" == "0" ]] ||
	fail "guidance after delivery: the second address was contacted after delivery"
[[ "$(accepts_in "$MEDIA_OUT_LOG")" == "0" ]] ||
	fail "guidance after delivery: the guided receiver was contacted"
echo "PASS: [guidance-after-delivery] list=$LIST second_accepts=0"

# --------------------------------------------------- 4. RTSP SETUP source
# The first address's SETUP reply names a source outside the set; the rewriter
# records both blocked media elements and refuses the SETUP. The second address
# runs the same RTSP conversation without a source and receives the media.
start_counter 10.77.0.3 tc16-rtsp-out
RTSP_OUT_PORT="$COUNTER_PORT"
RTSP_OUT_LOG="$PUSH_TLOG"
RTSP_RTP_PORT=$((BASE + 20))
RTSP_RTCP_PORT=$((RTSP_RTP_PORT + 1))
UDP1_PORTFILE="$TMP_ROOT/tc16-rtsp-udp-rtp.port"
UDP2_PORTFILE="$TMP_ROOT/tc16-rtsp-udp-rtcp.port"
UDP1_BYTES="$TMP_ROOT/tc16-rtsp-udp-rtp.bin"
UDP2_BYTES="$TMP_ROOT/tc16-rtsp-udp-rtcp.bin"
: >"$UDP1_BYTES" "$UDP2_BYTES"
push_receiver udp-counter "10.77.0.3:$RTSP_RTP_PORT" "$UDP1_PORTFILE" "$UDP1_BYTES"
push_receiver udp-counter "10.77.0.3:$RTSP_RTCP_PORT" "$UDP2_PORTFILE" "$UDP2_BYTES"
push_wait_portfile "$UDP1_PORTFILE"
push_wait_portfile "$UDP2_PORTFILE"

R1_PORTFILE="$TMP_ROOT/tc16-rtsp1.port"
R2_PORTFILE="$TMP_ROOT/tc16-rtsp2.port"
R1_LOG="$TMP_ROOT/tc16-rtsp1.log"
R2_LOG="$TMP_ROOT/tc16-rtsp2.log"
: >"$R1_LOG" "$R2_LOG"
push_receiver rtsp-server 10.77.0.1:0 "$R1_PORTFILE" "$R1_LOG" \
	--source 10.77.0.3 --server-port "$RTSP_RTP_PORT"
push_wait_portfile "$R1_PORTFILE"
RTSP1="$(cat "$R1_PORTFILE")"
push_receiver rtsp-server "10.77.0.2:$RTSP1" "$R2_PORTFILE" "$R2_LOG"
push_wait_portfile "$R2_PORTFILE"
RTSP2="$RTSP1"

push_set_hosts '127.0.0.1 localhost' \
	"10.77.0.1 tc16-rtsp.test" "10.77.0.2 tc16-rtsp.test"
push_settle_hosts
TARGET="rtsp://tc16-rtsp.test:$RTSP1/live"
rc=0
push_cli "$TARGET" rtsp || rc=$?
LIST="$(push_job_list "$JOB")"
export RTSP1 RTSP_RTP_PORT RTSP_RTCP_PORT
LIST="$LIST" python3 - <<'PY'
import json, os, sys
elements = json.loads(os.environ["LIST"])
def has(family, purpose, target, origin, result):
    return any((e.get("family"), e.get("purpose"), e.get("target"), e.get("origin"), e.get("result"))
               == (family, purpose, target, origin, result) for e in elements)
if not has("rtsp", "session", "10.77.0.1:" + os.environ["RTSP1"], "request", "connected"):
    sys.exit("missing the first judged RTSP session")
if not has("rtsp", "session", "10.77.0.2:" + os.environ["RTSP1"], "request", "connected"):
    sys.exit("missing the second judged RTSP session")
if not has("rtp", "derived", "10.77.0.3:" + os.environ["RTSP_RTP_PORT"], "server", "blocked"):
    sys.exit("missing the blocked guided RTP element")
if not has("rtcp", "derived", "10.77.0.3:" + os.environ["RTSP_RTCP_PORT"], "server", "blocked"):
    sys.exit("missing the blocked guided RTCP element")
if not any(e.get("family") == "rtp" and e.get("purpose") == "derived"
           and e.get("result") == "sent" and e.get("target", "").startswith("10.77.0.2:")
           for e in elements):
    sys.exit("the second address recorded no sent RTP flow")
PY
[[ "$(datagrams_in "$UDP1_BYTES")" == "0" ]] ||
	fail "rtsp source outside: the guided RTP receiver got datagrams"
[[ "$(datagrams_in "$UDP2_BYTES")" == "0" ]] ||
	fail "rtsp source outside: the guided RTCP receiver got datagrams"
grep -q 'datagram rtp' "$R2_LOG" ||
	fail "rtsp source outside: the second address received no RTP"
echo "PASS: [rtsp-source] list=$LIST outside_datagrams=0 second_datagrams=$(grep -c 'datagram rtp' "$R2_LOG")"

# ------------------------------------------------------ 5. FTP PASV guidance
start_counter 10.77.0.3 tc16-ftp-out
FTP_OUT_PORT="$COUNTER_PORT"
FTP_OUT_LOG="$PUSH_TLOG"

F1_PORTFILE="$TMP_ROOT/tc16-ftp1.port"
F2_PORTFILE="$TMP_ROOT/tc16-ftp2.port"
F1_LOG="$TMP_ROOT/tc16-ftp1.log"
F2_LOG="$TMP_ROOT/tc16-ftp2.log"
F1_BYTES="$TMP_ROOT/tc16-ftp1.bin"
F2_BYTES="$TMP_ROOT/tc16-ftp2.bin"
: >"$F1_LOG" "$F2_LOG" "$F1_BYTES" "$F2_BYTES"
push_receiver ftp-server 10.77.0.1:0 "$F1_PORTFILE" "$F1_LOG" "$F1_BYTES" \
	--pasv-guidance "10.77.0.3:$FTP_OUT_PORT"
push_wait_portfile "$F1_PORTFILE"
FTP1="$(cat "$F1_PORTFILE")"
push_receiver ftp-server "10.77.0.2:$FTP1" "$F2_PORTFILE" "$F2_LOG" "$F2_BYTES"
push_wait_portfile "$F2_PORTFILE"
FTP2="$FTP1"

push_set_hosts '127.0.0.1 localhost' \
	"10.77.0.1 tc16-ftp.test" "10.77.0.2 tc16-ftp.test"
push_settle_hosts
TARGET="ftp://tc16-ftp.test:$FTP1/out.ts"
rc=0
push_cli "$TARGET" mpegts || rc=$?
push_expect_completed "ftp pasv outside" "$rc"
LIST="$(push_job_list "$JOB")"
LIST="$LIST" python3 - <<'PY'
import json, os, sys
elements = json.loads(os.environ["LIST"])
blocked = [e for e in elements if e.get("result") == "blocked" and e.get("origin") == "server"
           and e.get("family") == "ftp" and e.get("purpose") == "derived"]
if len(blocked) != 1 or not blocked[0].get("target", "").startswith("10.77.0.3:"):
    sys.stderr.write("want one blocked ftp/derived element for 10.77.0.3, got %r\n" % elements)
    sys.exit(1)
if not any(e.get("result") == "connected" and e.get("purpose") == "derived" for e in elements):
    sys.stderr.write("want a connected ftp data element, got %r\n" % elements)
    sys.exit(1)
PY
[[ "$(accepts_in "$FTP_OUT_LOG")" == "0" ]] ||
	fail "ftp pasv outside: the guided receiver was contacted"
[[ "$(stat -c %s "$F2_BYTES")" -gt 0 ]] ||
	fail "ftp pasv outside: the second address received no data"
echo "PASS: [ftp-pasv] list=$LIST outside_accepts=0 second_bytes=$(stat -c %s "$F2_BYTES")"

# ------------------------------------------------------- 6. FTP EPSV in-set
E_PORTFILE="$TMP_ROOT/tc16-epsv.port"
E_LOG="$TMP_ROOT/tc16-epsv.log"
E_BYTES="$TMP_ROOT/tc16-epsv.bin"
: >"$E_LOG" "$E_BYTES"
push_receiver ftp-server 10.77.0.1:0 "$E_PORTFILE" "$E_LOG" "$E_BYTES" --epsv
push_wait_portfile "$E_PORTFILE"
EPSV_PORT="$(cat "$E_PORTFILE")"
push_set_hosts '127.0.0.1 localhost' "10.77.0.1 tc16-epsv.test"
push_settle_hosts
TARGET="ftp://tc16-epsv.test:$EPSV_PORT/out.ts?epsv=1"
rc=0
push_cli "$TARGET" mpegts || rc=$?
push_expect_completed "ftp epsv inside" "$rc"
LIST="$(push_job_list "$JOB")"
LIST="$LIST" python3 - <<'PY'
import json, os, sys
elements = json.loads(os.environ["LIST"])
if not any(e.get("result") == "connected" and e.get("purpose") == "derived" for e in elements):
    sys.stderr.write("want a connected ftp data element, got %r\n" % elements)
    sys.exit(1)
if any(e.get("result") == "blocked" for e in elements):
    sys.stderr.write("an EPSV port-only guidance must stay inside the set, got %r\n" % elements)
    sys.exit(1)
PY
[[ "$(stat -c %s "$E_BYTES")" -gt 0 ]] ||
	fail "ftp epsv inside: the current address received no data"
echo "PASS: [ftp-epsv] list=$LIST bytes=$(stat -c %s "$E_BYTES")"

# ------------------------------------- 7. single address, outside guidance
SINGLE_RTP_PORT=$((BASE + 40))
SINGLE_RTCP_PORT=$((SINGLE_RTP_PORT + 1))
S1_PORTFILE="$TMP_ROOT/tc16-single-udp-rtp.port"
S2_PORTFILE="$TMP_ROOT/tc16-single-udp-rtcp.port"
S1_BYTES="$TMP_ROOT/tc16-single-udp-rtp.bin"
S2_BYTES="$TMP_ROOT/tc16-single-udp-rtcp.bin"
: >"$S1_BYTES" "$S2_BYTES"
push_receiver udp-counter "10.77.0.3:$SINGLE_RTP_PORT" "$S1_PORTFILE" "$S1_BYTES"
push_receiver udp-counter "10.77.0.3:$SINGLE_RTCP_PORT" "$S2_PORTFILE" "$S2_BYTES"
push_wait_portfile "$S1_PORTFILE"
push_wait_portfile "$S2_PORTFILE"
SINGLE_RTSP_PORTFILE="$TMP_ROOT/tc16-single-rtsp.port"
SINGLE_RTSP_LOG="$TMP_ROOT/tc16-single-rtsp.log"
: >"$SINGLE_RTSP_LOG"
push_receiver rtsp-server 10.77.0.1:0 "$SINGLE_RTSP_PORTFILE" "$SINGLE_RTSP_LOG" \
	--source 10.77.0.3 --server-port "$SINGLE_RTP_PORT"
push_wait_portfile "$SINGLE_RTSP_PORTFILE"
SINGLE_RTSP="$(cat "$SINGLE_RTSP_PORTFILE")"
push_set_hosts '127.0.0.1 localhost' "10.77.0.1 tc16-single.test"
push_settle_hosts
TARGET="rtsp://tc16-single.test:$SINGLE_RTSP/live"
rc=0
push_cli "$TARGET" rtsp || rc=$?
push_expect_failed "single address outside guidance" "$rc" FFMPEG_ERROR
LIST="$(push_job_list "$JOB")"
LIST="$LIST" python3 - <<'PY'
import json, os, sys
elements = json.loads(os.environ["LIST"])
blocked = [e for e in elements if e.get("result") == "blocked" and e.get("origin") == "server"]
if len(blocked) != 2:
    sys.stderr.write("want the RTP and RTCP guided elements blocked, got %r\n" % elements)
    sys.exit(1)
PY
[[ "$(datagrams_in "$S1_BYTES")" == "0" ]] ||
	fail "single address outside guidance: the guided RTP receiver got datagrams"
[[ "$(datagrams_in "$S2_BYTES")" == "0" ]] ||
	fail "single address outside guidance: the guided RTCP receiver got datagrams"
echo "PASS: [single-outside] list=$LIST failure=$(job_field "$JOB" failure_type) outside_datagrams=0"

# AC-62 的验收边界：协议派生的 RTCP/FEC 指引由实现侧断言覆盖。
echo "NOTE: RTCP/FEC guidance under C-130 is covered by pkg/worker TestPushGuidedSourceOutsideJudgedSetIsBlocked and TestPushConnectionsRecordProMPEGFECStreams (AC-62 boundary)"
echo "PASS: AC-62: every server guidance form outside the judged set records blocked/origin=server with the guided receiver untouched and the next judged address completing; in-set guidance completes on the current address; a single address with outside guidance fails FFMPEG_ERROR"
