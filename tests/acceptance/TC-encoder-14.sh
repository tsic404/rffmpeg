#!/usr/bin/env bash
# TC-encoder-14: 显式编码器仍可用时保留用户选择（AC-68，C-146，F4 负向）
#
# 关闭自动硬件升级，指定已通过探测的 h264_vaapi。shim 让首个作业进程按模式
# 失败：
#   init  —— 编码初始化失败（Invalid argument）
#   disk  —— 写盘空间不足
# 判据：init 模式不换编码器（若有重试，仍为同一编码器且用户参数不变）；
# disk 模式不出现编码重试，终态为 DISK_FULL。
set -euo pipefail
PORT="${PORT:-18999}"
ENV_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
source "$ENV_DIR/_env.sh"

TARGET="h264_vaapi"
PROVEN=""
while IFS= read -r node; do
	[[ -n "$node" ]] || continue
	if ffmpeg_encodes_vaapi "$TARGET" "$node"; then PROVEN="$node"; break; fi
done < <(dri_nodes)
[[ -n "$PROVEN" ]] || { echo "NOTE: no node can encode h264_vaapi; topology skipped"; exit 0; }

build_binaries

SHIM="$TMP_ROOT/ffmpeg-job-shim"
REAL_FFMPEG="$(command -v ffmpeg)"
cat >"$SHIM" <<'SH'
#!/usr/bin/env bash
real="$REAL_FFMPEG"
if [[ "$*" == *nullsrc* || "$*" == *"-encoders"* || "$*" == *"-version"* ]]; then
	exec "$real" "$@"
fi
enc=""
prev=""
for arg in "$@"; do
	[[ "$prev" == "-c:v" ]] && enc="$arg"
	prev="$arg"
done
mode="$(cat "$MODE_FILE" 2>/dev/null || true)"
if [[ "$enc" == "$FAIL_ENC" && -n "$mode" ]]; then
	case "$mode" in
	init) echo "Failed to initialise encoder: Invalid argument" >&2 ;;
	disk) echo "av_interleaved_write_frame(): No space left on device" >&2 ;;
	esac
	exit 1
fi
exec "$real" "$@"
SH
chmod +x "$SHIM"

start_server
WORKER_DIR="$TMP_ROOT/worker-explicit"
mkdir -p "$WORKER_DIR"
LOG="$TMP_ROOT/worker-explicit.log"
env RFFMPEG_SERVER_URL="$(acceptance_server_url)" \
	RFFMPEG_TOKEN="$AUTH_TOKEN" \
	RFFMPEG_WORKER_NAME="explicit-worker-14" \
	RFFMPEG_TEMP_DIR="$WORKER_DIR" \
	RFFMPEG_CACHE_ENABLED=false \
	RFFMPEG_FFMPEG_PATH="$SHIM" \
	REAL_FFMPEG="$REAL_FFMPEG" \
	FAIL_ENC="$TARGET" \
	MODE_FILE="$TMP_ROOT/fail-mode" \
	"$RFFMPEG_BIN/rffmpeg-worker" >>"$LOG" 2>&1 &
WORKER14_PID=$!
echo "$WORKER14_PID" >> "$PIDFILE"
printf 'explicit-worker-14 %s\n' "$WORKER14_PID" >> "$TMP_ROOT/workers.pids"
wait_worker "explicit-worker-14"

MEDIA="$(make_media explicit14.mp4 3)"

run_case() {
	local mode="$1"
	printf '%s' "$mode" >"$TMP_ROOT/fail-mode"
	set +e
	env RFFMPEG_AUTO_HW=false \
		"$RFFMPEG_BIN/rffmpeg" -i "$MEDIA" -c:v "$TARGET" -crf 25 -preset fast "$TMP_ROOT/$mode.mp4" 2>"$TMP_ROOT/$mode.cli.log"
	local rc=$?
	set -e
	printf '%s' "$rc"
}

INIT_RC="$(run_case init)"
[[ "$INIT_RC" -ne 0 ]] || fail "the injected init failure reported rc=0"
INIT_LOG="$TMP_ROOT/init.cli.log"
STARTS="$(attempt_starts "$INIT_LOG")"
[[ "$(grep -c 'event=start' <<<"$STARTS")" -eq 1 ]] ||
	fail "init failure ran more than one attempt (C-146 at most one encoding retry): $STARTS"
grep -qF "encoder=$TARGET" <<<"$STARTS" || fail "the attempt did not keep the user encoder"
RETRY="$(grep -F 'encoding_retry=true' <<<"$STARTS" || true)"
if [[ -n "$RETRY" ]]; then
	grep -qF "encoder=$TARGET" <<<"$RETRY" || fail "retry switched away from the user-selected encoder: $RETRY"
fi
LAST_ARGS="$(grep 'Executing ffmpeg with args:' "$LOG" | tail -1)"
grep -qF -- "-c:v $TARGET" <<<"$LAST_ARGS" || fail "worker did not use the user encoder: $LAST_ARGS"
grep -qF -- "-crf 25" <<<"$LAST_ARGS" || fail "worker dropped the user's -crf: $LAST_ARGS"

DISK_RC="$(run_case disk)"
[[ "$DISK_RC" -ne 0 ]] || fail "the injected disk-full failure reported rc=0"
DISK_LOG="$TMP_ROOT/disk.cli.log"
if grep -qF 'encoding_retry=true' "$DISK_LOG"; then
	fail "disk-full failure triggered an encoding retry"
fi
JOB="$(job_id_from_log "$DISK_LOG")"
[[ -n "$JOB" ]] || fail "disk-full case did not return a job id"
api_get "/api/v1/jobs/$JOB" | python3 -c '
import json, sys
job = json.load(sys.stdin)["job"]
assert job["failure_type"] == "DISK_FULL", job["failure_type"]
' || fail "disk-full terminal type is not DISK_FULL"

echo "PASS: init failure kept the user encoder with at most one retry; disk full had no encoding retry"
