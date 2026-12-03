#!/usr/bin/env bash
# TC-encoder-13: 启动编码探测用完预算仍继续上报能力（AC-67，C-144）
#
# 用 RFFMPEG_FFMPEG_PATH 指向的 shim 只改观察：对 SLOW_ENC 的探测挂起（超过
# 单次 5s 上限），对 FAIL_ENC 的探测立即报错，其余探测原样执行。判据：
#   - 单次超时与失败各有一条 combo_result 记录；
#   - 已开始的组合按 encoder_priority 排序，总阶段不超过 30s；
#   - 预算内通过的目标与可用软件编码器仍上报，未通过者不出现。
set -euo pipefail
PORT="${PORT:-18999}"
ENV_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
source "$ENV_DIR/_env.sh"

mapfile -t NODES < <(dri_nodes)
[[ "${#NODES[@]}" -gt 0 ]] || { echo "NOTE: no accessible /dev/dri node; topology skipped"; exit 0; }

TARGET="h264_vaapi"
PASS_NODE=""
for node in "${NODES[@]}"; do
	if ffmpeg_encodes_vaapi "$TARGET" "$node"; then PASS_NODE="$node"; break; fi
done
[[ -n "$PASS_NODE" ]] || { echo "NOTE: no node can encode h264_vaapi; topology skipped"; exit 0; }

ENCODER_LIST="$(ffmpeg -hide_banner -v quiet -encoders 2>/dev/null)"
SLOW_ENC=""
FAIL_ENC=""
for candidate in hevc_vaapi vp9_vaapi av1_vaapi mpeg2_vaapi; do
	grep -qw "$candidate" <<<"$ENCODER_LIST" || continue
	[[ -n "$SLOW_ENC" ]] || { SLOW_ENC="$candidate"; continue; }
	FAIL_ENC="$candidate"
	break
done
[[ -n "$SLOW_ENC" && -n "$FAIL_ENC" ]] ||
	{ echo "NOTE: ffmpeg lists fewer than two spare VAAPI encoders; topology skipped"; exit 0; }

build_binaries

SHIM="$TMP_ROOT/ffmpeg-probe-shim"
REAL_FFMPEG="$(command -v ffmpeg)"
cat >"$SHIM" <<'SH'
#!/usr/bin/env bash
real="$REAL_FFMPEG"
enc=""
node=""
prev=""
for arg in "$@"; do
	case "$prev" in
	-c:v) enc="$arg" ;;
	-vaapi_device) node="$arg" ;;
	esac
	prev="$arg"
done
if [[ "$*" == *nullsrc* ]]; then
	if [[ "$enc" == "$SLOW_ENC" && "$node" == "$SLOW_NODE" ]]; then
		sleep 10
		exit 1
	fi
	if [[ "$enc" == "$FAIL_ENC" ]]; then
		echo "probe failed" >&2
		exit 1
	fi
fi
exec "$real" "$@"
SH
chmod +x "$SHIM"

CONFIG="$TMP_ROOT/probe-worker.json"
cat >"$CONFIG" <<JSON
{
  "encoder_priority": ["$TARGET", "$SLOW_ENC"],
  "encoder_blacklist": []
}
JSON

start_server
WORKER_DIR="$TMP_ROOT/worker-probe"
mkdir -p "$WORKER_DIR"
LOG="$TMP_ROOT/worker-probe.log"
env RFFMPEG_SERVER_URL="$(acceptance_server_url)" \
	RFFMPEG_TOKEN="$AUTH_TOKEN" \
	RFFMPEG_WORKER_NAME="probe-worker-13" \
	RFFMPEG_TEMP_DIR="$WORKER_DIR" \
	RFFMPEG_CACHE_ENABLED=false \
	RFFMPEG_FFMPEG_PATH="$SHIM" \
	REAL_FFMPEG="$REAL_FFMPEG" \
	SLOW_ENC="$SLOW_ENC" SLOW_NODE="$PASS_NODE" FAIL_ENC="$FAIL_ENC" \
	"$RFFMPEG_BIN/rffmpeg-worker" -config "$CONFIG" >>"$LOG" 2>&1 &
PROBE_PID=$!
echo "$PROBE_PID" >> "$PIDFILE"
printf 'probe-worker-13 %s\n' "$PROBE_PID" >> "$TMP_ROOT/workers.pids"
wait_worker "probe-worker-13"

FIRST_START="$(grep -m1 'event=combo_start' "$LOG" || true)"
[[ -n "$FIRST_START" ]] || fail "no combo_start record"
grep -qF "encoder=$TARGET" <<<"$FIRST_START" || fail "priority encoder was not probed first: $FIRST_START"

grep -qE "encoder=$SLOW_ENC device=$PASS_NODE result=timeout" "$LOG" ||
	fail "missing timeout record for $SLOW_ENC on $PASS_NODE"
grep -qE "encoder=$FAIL_ENC .*result=failed" "$LOG" ||
	fail "missing failed record for $FAIL_ENC"

STAGE_END="$(grep -m1 'event=stage_end' "$LOG" || true)"
[[ -n "$STAGE_END" ]] || fail "no stage_end record"
DURATION="$(sed -n 's/.*duration=\([^ ]*\).*/\1/p' <<<"$STAGE_END")"
python3 - "$DURATION" <<'PY' || fail "probe stage exceeded the 30s budget: $DURATION"
import re, sys
value = sys.argv[1]
match = re.fullmatch(r'([0-9.]+)(ns|us|µs|ms|s|m|h)', value)
assert match, value
scale = {"ns": 1e-9, "us": 1e-6, "µs": 1e-6, "ms": 1e-3, "s": 1, "m": 60, "h": 3600}[match.group(2)]
assert float(match.group(1)) * scale <= 30.5, value
PY

api_get /api/v1/workers | python3 -c '
import json, sys
encoders = set(json.load(sys.stdin)["workers"][0]["encoders"])
assert "h264_vaapi" in encoders, encoders
assert "libx264" in encoders, encoders
assert "'"$SLOW_ENC"'" not in encoders, encoders
assert "'"$FAIL_ENC"'" not in encoders, encoders
' || fail "the timed-out or failed encoder reached the worker report"

echo "PASS: timeout/failure recorded, ordering honoured, stage within 30s, only proven encoders reported"
