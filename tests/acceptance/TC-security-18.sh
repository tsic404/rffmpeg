#!/usr/bin/env bash
# TC-security-18: 代理、生命周期与判定依据（AC-64，P0）
#
# 覆盖：清单键的有无、Worker 环境代理不影响推流、请求代理在集合外阻断、终态后
# 无残留、元数据/纯音频推流仍在首个可达地址完成、首地址发出媒体后断开不换址、
# TLS 握手失败换址（直连与集合内代理已连但目标 TLS 失败两种）、已连接后协议层
# 拒绝不换址、编码器不可用与本轮预算到点。
# 未覆盖项按 AC-64 的实现侧边界记录在脚本末尾。

set -euo pipefail
SELF_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
source "$SELF_DIR/_push_env.sh"
push_enter_namespace "$@"
source "$SELF_DIR/_env.sh"
push_namespace_init
push_make_cert
build_binaries
start_server
# One worker carries the inherited proxy environment from the start: C-140 says
# the environment does not act on pushes, so every case below must still reach
# the judged receiver directly.
push_receiver tcp-counter "10.77.0.4:0" "$TMP_ROOT/envproxy.port" "$TMP_ROOT/envproxy.log"
push_wait_portfile "$TMP_ROOT/envproxy.port"
ENV_PROXY="10.77.0.4:$(cat "$TMP_ROOT/envproxy.port")"
: >"$TMP_ROOT/envproxy.log"
start_worker tc18-worker RFFMPEG_FFMPEG_PATH="$PUSH_FFMPEG" GODEBUG=netdns=go \
	RFFMPEG_JOB_TIMEOUT=3s HTTP_PROXY="http://$ENV_PROXY" http_proxy="http://$ENV_PROXY"
wait_ready

MEDIA="$(make_media push.mp4 2)"
BASE=$((24000 + RANDOM % 8000))

# -------- 1. the key exists on a protocol target, not on a file target
CLI_LOG="$TMP_ROOT/file.log"
set +e
"$RFFMPEG_BIN/rffmpeg" -i "$MEDIA" -c:v libx264 -t 1 "$TMP_ROOT/file-out.mp4" 2>"$CLI_LOG"
FILE_RC=$?
set -e
[[ $FILE_RC -eq 0 ]] || fail "file target: rc=$FILE_RC; see $CLI_LOG"
FILE_JOB="$(job_id_from_log "$CLI_LOG")"
[[ -n "$FILE_JOB" ]] || fail "file target: no job id"
[[ "$(push_job_has_list "$FILE_JOB")" == "no" ]] ||
	fail "file target: the job carries push_connections"
echo "PASS: [file-target] push_connections=absent"

# Helper: one judged HTTP receiver and an outside counter at the same port.
start_http() {
	local addr="$1" tag="$2"
	local bind="$addr"
	[[ "$addr" == *:* ]] || bind="$addr:0"
	PUSH_TAG="$tag"
	HTTP_PORTFILE="$TMP_ROOT/$tag.port"
	HTTP_LOG="$TMP_ROOT/$tag.log"
	HTTP_BYTES="$TMP_ROOT/$tag.bin"
	HTTP_SNI="$TMP_ROOT/$tag.sni"
	: >"$HTTP_LOG" "$HTTP_BYTES" "$HTTP_SNI"
	shift 2
	local tls=0 arg
	for arg in "$@"; do
		[[ "$arg" == "--tls" ]] && tls=1
	done
	if ((tls)); then
		push_receiver_tls http-server "$bind" "$HTTP_PORTFILE" "$HTTP_LOG" "$HTTP_BYTES" "$@"
	else
		push_receiver http-server "$bind" "$HTTP_PORTFILE" "$HTTP_LOG" "$HTTP_BYTES" "$@"
	fi
	push_wait_portfile "$HTTP_PORTFILE"
	HTTP_PORT="$(cat "$HTTP_PORTFILE")"
}
outside_tcp() {
	local port="$1" tag="$2"
	PUSH_TPORT="$TMP_ROOT/$tag.port"
	PUSH_TLOG="$TMP_ROOT/$tag.log"
	: >"$PUSH_TLOG"
	push_receiver tcp-counter "10.77.0.3:$port" "$PUSH_TPORT" "$PUSH_TLOG"
	push_wait_portfile "$PUSH_TPORT"
	OUT_LOG="$PUSH_TLOG"
}

# -------- 2. the Worker's inherited proxy environment does not reach a push
start_http 10.77.0.1 envpush
outside_tcp "$HTTP_PORT" out-env
push_set_hosts '127.0.0.1 localhost' "10.77.0.1 tc18-env.test"
push_settle_hosts
rc=0
push_cli "http://tc18-env.test:$HTTP_PORT/out" mpegts || rc=$?
push_expect_completed "worker env proxy" "$rc"
[[ "$(push_job_has_list "$JOB")" == "yes" ]] ||
	fail "worker env proxy: the protocol target carries no push_connections key"
[[ "$(accepts_in "$TMP_ROOT/envproxy.log")" == "0" ]] ||
	fail "worker env proxy: the configured proxy itself was contacted"
[[ "$(accepts_in "$OUT_LOG")" == "0" ]] || fail "worker env proxy: an outside listener was contacted"
[[ "$(stat -c %s "$HTTP_BYTES")" -gt 0 ]] || fail "worker env proxy: the receiver got no media"
echo "PASS: [env-proxy] inherited_proxy_accepts=0"

# -------- 3. a request-named proxy outside the judged set is blocked
start_http 10.77.0.1 reqpush
REQ_PROXY_FILE="$TMP_ROOT/reqproxy.port"
REQ_PROXY_LOG="$TMP_ROOT/reqproxy.log"
: >"$REQ_PROXY_LOG"
push_receiver tcp-counter "10.77.0.3:0" "$REQ_PROXY_FILE" "$REQ_PROXY_LOG"
push_wait_portfile "$REQ_PROXY_FILE"
REQ_PROXY_PORT="$(cat "$REQ_PROXY_FILE")"
push_set_hosts '127.0.0.1 localhost' "10.77.0.1 tc18-req.test"
push_settle_hosts
rc=0
push_cli "http://tc18-req.test:$HTTP_PORT/out" mpegts -http_proxy "http://10.77.0.3:$REQ_PROXY_PORT" || rc=$?
push_expect_failed "request proxy outside" "$rc" FFMPEG_ERROR
LIST="$(push_job_list "$JOB")"
LIST="$LIST" python3 - <<'PY'
import json, os, sys
elements = json.loads(os.environ["LIST"])
blocked = [e for e in elements if e.get("result") == "blocked" and e.get("origin") == "request"
           and e.get("target", "").startswith("10.77.0.3:")]
if len(blocked) != 1:
    sys.exit("want one blocked request-origin element at the proxy, got %r" % elements)
PY
[[ "$(accepts_in "$REQ_PROXY_LOG")" == "0" ]] || fail "request proxy outside: the proxy was contacted"
echo "PASS: [request-proxy-outside] list=$LIST proxy_accepts=0"

# -------- 4. terminal state leaves no connection behind
start_http 10.77.0.1 leftover
push_set_hosts '127.0.0.1 localhost' "10.77.0.1 tc18-leftover.test"
push_settle_hosts
rc=0
push_cli "http://tc18-leftover.test:$HTTP_PORT/out" mpegts || rc=$?
push_expect_completed "terminal state" "$rc"
BEFORE="$(grep -c 'request ' "$HTTP_LOG" || true)"
sleep 2
AFTER="$(grep -c 'request ' "$HTTP_LOG" || true)"
[[ "$BEFORE" == "$AFTER" ]] || fail "terminal state: new requests arrived after the terminal state"
grep -q '^closed' "$HTTP_LOG" || fail "terminal state: the receiver connection stayed open"
echo "PASS: [terminal] requests=$BEFORE no_new_requests=1"

# -------- 5. metadata wording and audio-only pushe complete on the first address
META="$TMP_ROOT/meta.mp4"
ffmpeg -hide_banner -loglevel error -y -i "$MEDIA" -metadata title="connection refused" -c copy "$META"
start_http 10.77.0.1 meta
M2_PORT="$HTTP_PORT"
push_receiver http-server "10.77.0.2:$M2_PORT" "$TMP_ROOT/meta2.port" "$TMP_ROOT/meta2.log" "$TMP_ROOT/meta2.bin"
push_wait_portfile "$TMP_ROOT/meta2.port"
: >"$TMP_ROOT/meta2.log"
push_set_hosts '127.0.0.1 localhost' "10.77.0.1 tc18-meta.test" "10.77.0.2 tc18-meta.test"
push_settle_hosts
CLI_LOG="$TMP_ROOT/meta-cli.log"
set +e
"$RFFMPEG_BIN/rffmpeg" -i "$META" -c:v libx264 -preset ultrafast -t 1 -f mpegts \
	"http://tc18-meta.test:$M2_PORT/out" 2>"$CLI_LOG"
rc=$?
set -e
JOB="$(job_id_from_log "$CLI_LOG")"
push_expect_completed "metadata wording" "$rc"
[[ "$(grep -c 'request ' "$TMP_ROOT/meta2.log" || true)" == "0" ]] ||
	fail "metadata wording: the second address was contacted"
[[ "$(stat -c %s "$TMP_ROOT/meta.bin")" -gt 0 ]] ||
	fail "metadata wording: the first address got no media"
echo "PASS: [metadata] completed_on_first_address=1 second_requests=0"

AUDIO="$TMP_ROOT/audio.mp4"
ffmpeg -hide_banner -loglevel error -y -f lavfi -i "sine=frequency=440:duration=1" -c:a aac "$AUDIO"
start_http 10.77.0.1 audio
push_receiver http-server "10.77.0.2:$HTTP_PORT" "$TMP_ROOT/audio2.port" "$TMP_ROOT/audio2.log" "$TMP_ROOT/audio2.bin"
push_wait_portfile "$TMP_ROOT/audio2.port"
: >"$TMP_ROOT/audio2.log"
push_set_hosts '127.0.0.1 localhost' "10.77.0.1 tc18-audio.test" "10.77.0.2 tc18-audio.test"
push_settle_hosts
CLI_LOG="$TMP_ROOT/audio-cli.log"
set +e
"$RFFMPEG_BIN/rffmpeg" -i "$AUDIO" -vn -c:a aac -f mpegts "http://tc18-audio.test:$HTTP_PORT/out" 2>"$CLI_LOG"
rc=$?
set -e
JOB="$(job_id_from_log "$CLI_LOG")"
push_expect_completed "audio-only push" "$rc"
[[ "$(stat -c %s "$HTTP_BYTES")" -gt 0 ]] || fail "audio-only push: the first address got no media"
[[ "$(grep -c 'request ' "$TMP_ROOT/audio2.log" || true)" == "0" ]] ||
	fail "audio-only push: the second address was contacted"
echo "PASS: [audio-only] completed=1 second_requests=0 bytes=$(stat -c %s "$HTTP_BYTES")"

# -------- 6. media delivered then the receiver disconnects: no second address
push_receiver rtmp-server "10.77.0.1:$((BASE + 20))" "$TMP_ROOT/cut1.port" "$TMP_ROOT/cut1.log" "$TMP_ROOT/cut1.bin" 1000
push_wait_portfile "$TMP_ROOT/cut1.port"
CUT_PORT="$(cat "$TMP_ROOT/cut1.port")"
push_receiver rtmp-server "10.77.0.2:$CUT_PORT" "$TMP_ROOT/cut2.port" "$TMP_ROOT/cut2.log" "$TMP_ROOT/cut2.bin"
push_wait_portfile "$TMP_ROOT/cut2.port"
: >"$TMP_ROOT/cut2.log"
push_set_hosts '127.0.0.1 localhost' "10.77.0.1 tc18-cut.test" "10.77.0.2 tc18-cut.test"
push_settle_hosts
rc=0
push_cli "rtmp://tc18-cut.test:$CUT_PORT/live/key" flv || rc=$?
push_expect_failed "media then disconnect" "$rc" FFMPEG_ERROR
# The delivery has to be observed, not inferred from the failure: the first
# receiver's bytes are the media that reached it before it cut the connection.
[[ "$(stat -c %s "$TMP_ROOT/cut1.bin")" -gt 0 ]] ||
	fail "media then disconnect: the first address received no media"
[[ "$(accepts_in "$TMP_ROOT/cut2.log")" == "0" ]] ||
	fail "media then disconnect: the second address was contacted after delivery"
echo "PASS: [delivered-then-cut] failure=FFMPEG_ERROR second_accepts=0"

# -------- 7. TLS handshake failure falls back to the second address
push_receiver tcp-garbage "10.77.0.1:$((BASE + 30))" "$TMP_ROOT/tlsbad.port" "$TMP_ROOT/tlsbad.log"
push_wait_portfile "$TMP_ROOT/tlsbad.port"
TLSBAD_PORT="$(cat "$TMP_ROOT/tlsbad.port")"
start_http "10.77.0.2:$TLSBAD_PORT" tlsgood --tls --sni "$TMP_ROOT/tlsgood.sni"
push_set_hosts '127.0.0.1 localhost' "10.77.0.1 tc18-tls.test" "10.77.0.2 tc18-tls.test"
push_settle_hosts
rc=0
push_cli "https://tc18-tls.test:$TLSBAD_PORT/out" mpegts || rc=$?
push_expect_completed "tls handshake failure" "$rc"
LIST="$(push_job_list "$JOB")"
LIST="$LIST" python3 - <<'PY'
import json, os, sys
elements = json.loads(os.environ["LIST"])
if not any(e.get("result") == "unreachable" and e.get("target", "").startswith("10.77.0.1:") for e in elements):
    sys.exit("tls handshake failure: the first element is not unreachable")
if not any(e.get("result") == "connected" and e.get("target", "").startswith("10.77.0.2:") for e in elements):
    sys.exit("tls handshake failure: the second address is not connected")
PY
echo "PASS: [tls-fallback] list=$LIST"

# -------- 7b. an in-set request proxy connects but the target's TLS fails
# The proxy is named by the request's own hostname, so C-140's same-name rule
# judges it against each judged address: the attempt for an address dials the
# proxy beside that address. Each proxy instance forwards to the receiver
# beside it, which is the choice a proxy makes for itself, outside the Worker.
TLSX_PORT=$((BASE + 60))
TLSX_PROXY_PORT=$((BASE + 61))
push_receiver tcp-garbage "10.77.0.1:$TLSX_PORT" "$TMP_ROOT/tlsxbad.port" "$TMP_ROOT/tlsxbad.log"
push_wait_portfile "$TMP_ROOT/tlsxbad.port"
start_http "10.77.0.2:$TLSX_PORT" tlsxgood --tls
TLSX_BYTES="$HTTP_BYTES"
: >"$TMP_ROOT/tlsx-proxy1.log" "$TMP_ROOT/tlsx-proxy2.log"
push_receiver http-proxy "10.77.0.1:$TLSX_PROXY_PORT" "$TMP_ROOT/tlsx-proxy1.port" \
	"$TMP_ROOT/tlsx-proxy1.log" --upstream "10.77.0.1:$TLSX_PORT"
push_wait_portfile "$TMP_ROOT/tlsx-proxy1.port"
push_receiver http-proxy "10.77.0.2:$TLSX_PROXY_PORT" "$TMP_ROOT/tlsx-proxy2.port" \
	"$TMP_ROOT/tlsx-proxy2.log" --upstream "10.77.0.2:$TLSX_PORT"
push_wait_portfile "$TMP_ROOT/tlsx-proxy2.port"
push_set_hosts '127.0.0.1 localhost' "10.77.0.1 tc18-tlsx.test" "10.77.0.2 tc18-tlsx.test"
push_settle_hosts
rc=0
push_cli "https://tc18-tlsx.test:$TLSX_PORT/out" mpegts \
	-http_proxy "http://tc18-tlsx.test:$TLSX_PROXY_PORT" || rc=$?
push_expect_completed "request proxy tls failure" "$rc"
LIST="$(push_job_list "$JOB")"
# The first element still names the proxy, not the receiver it forwarded to,
# and it is unreachable: the proxy accepted the tunnel but the target never
# completed the TLS handshake. Only then does the second address run.
LIST="$LIST" TLSX_PROXY_PORT="$TLSX_PROXY_PORT" python3 -c 'import json, os, sys
elements = json.loads(os.environ["LIST"])
port = os.environ["TLSX_PROXY_PORT"]
want = [
    {"family": "https", "purpose": "session", "target": "10.77.0.1:" + port,
     "origin": "request", "result": "unreachable"},
    {"family": "https", "purpose": "session", "target": "10.77.0.2:" + port,
     "origin": "request", "result": "connected"},
]
sys.exit(0 if elements == want else 1)' || fail "request proxy tls failure: list $LIST"
[[ "$(accepts_in "$TMP_ROOT/tlsx-proxy1.log")" -ge 1 ]] ||
	fail "request proxy tls failure: the first proxy saw no connection"
grep -q "^proxy CONNECT tc18-tlsx.test:$TLSX_PORT" "$TMP_ROOT/tlsx-proxy1.log" ||
	fail "request proxy tls failure: the first proxy saw no CONNECT"
grep -q "^read [1-9]" "$TMP_ROOT/tlsxbad.log" ||
	fail "request proxy tls failure: the first target received no TLS bytes"
[[ "$(accepts_in "$TMP_ROOT/tlsx-proxy2.log")" -ge 1 ]] ||
	fail "request proxy tls failure: the second address was not contacted through its proxy"
grep -q "^proxy CONNECT tc18-tlsx.test:$TLSX_PORT" "$TMP_ROOT/tlsx-proxy2.log" ||
	fail "request proxy tls failure: the second proxy saw no CONNECT"
[[ -s "$TLSX_BYTES" ]] || fail "request proxy tls failure: the second address got no media"
echo "PASS: [request-proxy-tls-fallback] list=$LIST first_target_read=$(grep -c '^read ' "$TMP_ROOT/tlsxbad.log") second_bytes=$(stat -c %s "$TLSX_BYTES")"

# -------- 8. media protocol refusal after connected: no second address
push_receiver_tls http-server "10.77.0.1:$((BASE + 40))" "$TMP_ROOT/refuse.port" "$TMP_ROOT/refuse.log" "$TMP_ROOT/refuse.bin" --tls --refuse-early
push_wait_portfile "$TMP_ROOT/refuse.port"
REFUSE_PORT="$(cat "$TMP_ROOT/refuse.port")"
start_http "10.77.0.2:$REFUSE_PORT" refgood --tls
push_set_hosts '127.0.0.1 localhost' "10.77.0.1 tc18-refuse.test" "10.77.0.2 tc18-refuse.test"
push_settle_hosts
rc=0
push_cli "https://tc18-refuse.test:$REFUSE_PORT/out" mpegts || rc=$?
push_expect_failed "protocol refusal after connect" "$rc" FFMPEG_ERROR
LIST="$(push_job_list "$JOB")"
LIST="$LIST" python3 - <<'PY'
import json, os, sys
elements = json.loads(os.environ["LIST"])
if not any(e.get("result") == "connected" and e.get("target", "").startswith("10.77.0.1:") for e in elements):
    sys.exit("protocol refusal: the first address is not connected")
PY
[[ "$(grep -c 'request ' "$TMP_ROOT/refgood.log" || true)" == "0" ]] ||
	fail "protocol refusal: the second address was contacted"
[[ "$(grep -c '^refuse-early' "$TMP_ROOT/refuse.log" || true)" == "1" ]] ||
	fail "protocol refusal: the refusal did not precede the media"
[[ ! -e "$TMP_ROOT/refuse.bin" || "$(stat -c %s "$TMP_ROOT/refuse.bin")" == "0" ]] ||
	fail "protocol refusal: the first address received media before refusing"
echo "PASS: [refusal-after-connect] list=$LIST second_requests=0"

# -------- 9. encoder unavailable: ENCODER_UNSUPPORTED with an empty list
start_http 10.77.0.1 enc
push_set_hosts '127.0.0.1 localhost' "10.77.0.1 tc18-enc.test"
push_settle_hosts
rc=0
push_cli "http://tc18-enc.test:$HTTP_PORT/out" mpegts -c:v no_such_encoder || rc=$?
push_expect_failed "encoder unavailable" "$rc" ENCODER_UNSUPPORTED
LIST="$(push_job_list "$JOB")"
[[ "$LIST" == "[]" ]] || fail "encoder unavailable: the list is not empty: $LIST"
[[ "$(grep -c 'request ' "$HTTP_LOG" || true)" == "0" ]] || fail "encoder unavailable: the receiver was contacted"
echo "PASS: [encoder-unavailable] failure=$(job_field "$JOB" failure_type) list=[]"

# -------- 10. execution budget after connect: TIMEOUT with a connected element
push_receiver_tls http-server "10.77.0.1:$((BASE + 50))" "$TMP_ROOT/halt.port" "$TMP_ROOT/halt.log" "$TMP_ROOT/halt.bin" --tls --halt
push_wait_portfile "$TMP_ROOT/halt.port"
HALT_PORT="$(cat "$TMP_ROOT/halt.port")"
push_set_hosts '127.0.0.1 localhost' "10.77.0.1 tc18-halt.test"
push_settle_hosts
CLI_LOG="$TMP_ROOT/halt-cli.log"
set +e
RFFMPEG_JOB_TIMEOUT=3s "$RFFMPEG_BIN/rffmpeg" -i "$MEDIA" -c:v libx264 -preset ultrafast -t 1 \
	-f mpegts "https://tc18-halt.test:$HALT_PORT/out" 2>"$CLI_LOG"
rc=$?
set -e
JOB="$(job_id_from_log "$CLI_LOG")"
[[ -n "$JOB" ]] || fail "job budget after connect: no job id in the CLI log"
HALT_STATUS="$(job_field "$JOB" status)"
[[ "$HALT_STATUS" == "timeout" || "$HALT_STATUS" == "failed" ]] ||
	fail "job budget after connect: status $HALT_STATUS, want timeout"
[[ "$(job_field "$JOB" failure_type)" == "TIMEOUT" ]] ||
	fail "job budget after connect: failure_type $(job_field "$JOB" failure_type), want TIMEOUT"
LIST="$(push_job_list "$JOB")"
LIST="$LIST" python3 - <<'PY'
import json, os, sys
elements = json.loads(os.environ["LIST"])
if not any(e.get("result") == "connected" for e in elements):
    sys.exit("job budget: the list does not record the connected session")
PY
echo "PASS: [timeout-after-connect] list=$LIST failure=TIMEOUT"

# -------- 11. a request-named proxy inside the judged set carries the session
PROXY_FILE="$TMP_ROOT/insetproxy.port"
PROXY_LOG="$TMP_ROOT/insetproxy.log"
: >"$PROXY_LOG"
push_receiver http-proxy 10.77.0.1:0 "$PROXY_FILE" "$PROXY_LOG"
push_wait_portfile "$PROXY_FILE"
INSET_PROXY="$(cat "$PROXY_FILE")"
start_http 10.77.0.1 insetpush
push_set_hosts '127.0.0.1 localhost' "10.77.0.1 tc18-inset.test"
push_settle_hosts
rc=0
push_cli "http://tc18-inset.test:$HTTP_PORT/out" mpegts -http_proxy "http://10.77.0.1:$INSET_PROXY" || rc=$?
push_expect_completed "request proxy inside" "$rc"
LIST="$(push_job_list "$JOB")"
LIST="$LIST" INSET_PROXY="$INSET_PROXY" python3 -c 'import json, os, sys
elements = json.loads(os.environ["LIST"])
want = "10.77.0.1:" + os.environ["INSET_PROXY"]
ok = any(e.get("target") == want and e.get("origin") == "request" and e.get("result") == "connected" for e in elements)
sys.exit(0 if ok else 1)' || fail "request proxy inside: no connected session for the proxy address"
grep -q 'proxy PUT http://tc18-inset.test:' "$PROXY_LOG" || fail "request proxy inside: the proxy saw no forwarded request"
[[ "$(stat -c %s "$HTTP_BYTES")" -gt 0 ]] || fail "request proxy inside: the receiver got no media"
echo "PASS: [request-proxy-inside] list=$LIST proxy=10.77.0.1:$INSET_PROXY"

# -------- 12. negative-timestamp RTSP input completes on the first address
NORM="$TMP_ROOT/norm.ts"
NEG="$TMP_ROOT/neg.ts"
ffmpeg -hide_banner -loglevel error -y -f lavfi -i "testsrc=duration=1:size=160x120:rate=10" \
	-c:v libx264 -preset ultrafast -f mpegts "$NORM"
ffmpeg -hide_banner -loglevel error -y -itsoffset -3 -i "$NORM" -c copy -copyts \
	-avoid_negative_ts disabled -muxdelay 0 -muxpreload 0 -f mpegts "$NEG"
NEG_START="$(ffprobe -v error -show_entries format=start_time -of default=nw=1:nk=1 "$NEG")"
python3 -c 'import sys; sys.exit(0 if float(sys.argv[1]) < 0 else 1)' "$NEG_START" ||
	fail "negative timestamp fixture did not produce a negative start time: $NEG_START"
NEG1_PORTFILE="$TMP_ROOT/neg1.port"
NEG1_LOG="$TMP_ROOT/neg1.log"
NEG2_LOG="$TMP_ROOT/neg2.log"
: >"$NEG1_LOG" "$NEG2_LOG"
push_receiver rtsp-server 10.77.0.1:0 "$NEG1_PORTFILE" "$NEG1_LOG"
push_wait_portfile "$NEG1_PORTFILE"
NEG_PORT="$(cat "$NEG1_PORTFILE")"
push_receiver rtsp-server "10.77.0.2:$NEG_PORT" "$TMP_ROOT/neg2.port" "$NEG2_LOG"
push_wait_portfile "$TMP_ROOT/neg2.port"
push_set_hosts '127.0.0.1 localhost' "10.77.0.1 tc18-neg.test" "10.77.0.2 tc18-neg.test"
push_settle_hosts
CLI_LOG="$TMP_ROOT/neg-cli.log"
set +e
"$RFFMPEG_BIN/rffmpeg" -i "$NEG" -c:v libx264 -preset ultrafast -t 1 -f rtsp \
	"rtsp://tc18-neg.test:$NEG_PORT/realfixture/live" 2>"$CLI_LOG"
rc=$?
set -e
JOB="$(job_id_from_log "$CLI_LOG")"
push_expect_completed "negative timestamp RTSP" "$rc"
if [[ -s "$NEG2_LOG" ]] && grep -q 'rtsp SETUP' "$NEG2_LOG"; then
	fail "negative timestamp RTSP: the second address was contacted"
fi
grep -q 'datagram rtp' "$NEG1_LOG" || fail "negative timestamp RTSP: the first address got no RTP"
echo "PASS: [negative-rtsp] start_time=$NEG_START completed_on_first_address=1 second_setup=0"

# -------- 14. terminal state stops datagrams as well as connections
TD_PORT=$((BASE + 80))
TD_FILE="$TMP_ROOT/terminal-udp.port"
TD_BYTES="$TMP_ROOT/terminal-udp.bin"
: >"$TD_BYTES"
push_receiver udp-counter "10.77.0.1:$TD_PORT" "$TD_FILE" "$TD_BYTES"
push_wait_portfile "$TD_FILE"
push_set_hosts '127.0.0.1 localhost' "10.77.0.1 tc18-terminal.test"
push_settle_hosts
rc=0
push_cli "udp://tc18-terminal.test:$TD_PORT" mpegts || rc=$?
push_expect_completed "terminal datagram" "$rc"
TD_BEFORE="$(datagrams_in "$TD_BYTES")"
sleep 2
TD_AFTER="$(datagrams_in "$TD_BYTES")"
[[ "$TD_BEFORE" -gt 0 && "$TD_AFTER" == "$TD_BEFORE" ]] ||
	fail "terminal datagram: datagrams continued after the terminal state ($TD_BEFORE -> $TD_AFTER)"
echo "PASS: [terminal-datagram] datagrams=$TD_AFTER no_new_datagrams=1"

# AC-64 的实现侧边界：握手记录细节由 pkg/worker 的 TLS observer 断言覆盖。
echo "PASS: AC-64: protocol targets carry push_connections while file targets do not; an inherited proxy environment is ignored; an out-of-set request proxy is blocked with FFMPEG_ERROR and an in-set one carries the session; a terminal job leaves no connection; metadata, audio-only and negative-timestamp RTSP pushes complete on the first address; delivery before a disconnect is not retried; TLS handshake failure moves to the second address, directly and through an in-set proxy that connected but whose target never completed TLS; a post-connect refusal does not; an unavailable encoder yields ENCODER_UNSUPPORTED with an empty list; the execution budget yields TIMEOUT with a connected element"