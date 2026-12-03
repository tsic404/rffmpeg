#!/usr/bin/env bash
# TC-encoder-15: 同族重试仅用于允许的场景（AC-68，C-146）
#
# shim 按计数让作业进程失败，探测原样通过。
#   A 显式编码器在执行时已确认不可用 → 换用同族候选重试，通知在首轮失败之后；
#   B 自动选出的编码器初始化失败 → 换用同族候选重试；
#   C 该次重试也失败 → 同次认领不再出现新的编码重试，终态失败。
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
if [[ -n "$enc" ]] && grep -qw -- "$enc" "$SHIM_TARGETS" 2>/dev/null; then
	count=0
	[[ -f "$SHIM_COUNT" ]] && count="$(cat "$SHIM_COUNT")"
	limit="$(cat "$SHIM_LIMIT" 2>/dev/null || echo 0)"
	if [[ "$count" -lt "$limit" ]]; then
		printf '%s' "$((count + 1))" >"$SHIM_COUNT"
		case "$(cat "$SHIM_MESSAGE" 2>/dev/null)" in
		unknown) echo "Unknown encoder '$enc'" >&2 ;;
		*) echo "Failed to initialise encoder: Invalid argument" >&2 ;;
		esac
		exit 1
	fi
fi
exec "$real" "$@"
SH
chmod +x "$SHIM"

start_server
WORKER_DIR="$TMP_ROOT/worker-retry15"
mkdir -p "$WORKER_DIR"
LOG="$TMP_ROOT/worker-retry15.log"
env RFFMPEG_SERVER_URL="$(acceptance_server_url)" \
	RFFMPEG_TOKEN="$AUTH_TOKEN" \
	RFFMPEG_WORKER_NAME="retry-worker-15" \
	RFFMPEG_TEMP_DIR="$WORKER_DIR" \
	RFFMPEG_CACHE_ENABLED=false \
	RFFMPEG_FFMPEG_PATH="$SHIM" \
	REAL_FFMPEG="$REAL_FFMPEG" \
	SHIM_TARGETS="$TMP_ROOT/shim-targets" \
	SHIM_COUNT="$TMP_ROOT/shim-count" \
	SHIM_LIMIT="$TMP_ROOT/shim-limit" \
	SHIM_MESSAGE="$TMP_ROOT/shim-message" \
	"$RFFMPEG_BIN/rffmpeg-worker" >>"$LOG" 2>&1 &
WORKER15_PID=$!
echo "$WORKER15_PID" >> "$PIDFILE"
printf 'retry-worker-15 %s\n' "$WORKER15_PID" >> "$TMP_ROOT/workers.pids"
wait_worker "retry-worker-15"

MEDIA="$(make_media retry15.mp4 3)"

arm_shim() {
	printf '0' >"$TMP_ROOT/shim-count"
	printf '%s' "$1" >"$TMP_ROOT/shim-limit"
	printf '%s' "$2" >"$TMP_ROOT/shim-message"
	printf '%s' "$3" >"$TMP_ROOT/shim-targets"
}

run_job() {
	local log="$1"
	shift
	set +e
	"$RFFMPEG_BIN/rffmpeg" -i "$MEDIA" "$@" "$TMP_ROOT/retry15-out.mp4" 2>"$log"
	local rc=$?
	set -e
	rm -f "$TMP_ROOT/retry15-out.mp4"
	printf '%s' "$rc"
}

# A: user-selected encoder confirmed unavailable → same-family retry.
arm_shim 1 unknown "$TARGET"
A_RC="$(RFFMPEG_AUTO_HW=false run_job "$TMP_ROOT/case-a.log" -c:v "$TARGET")"
[[ "$A_RC" -eq 0 ]] || fail "case A did not recover: rc=$A_RC"
A_LOG="$TMP_ROOT/case-a.log"
A_RETRY="$(grep -F 'encoding_retry=true' <<<"$(attempt_starts "$A_LOG")" || true)"
[[ -n "$A_RETRY" ]] || fail "case A ran no encoding retry after a confirmed-unavailable encoder"
grep -qE 'encoder=(libx264|h264_[a-z0-9_]+)' <<<"$A_RETRY" || fail "case A retry left the h264 family: $A_RETRY"
FAIL_END_LINE="$(grep -nE 'event=end .*result=failure' "$A_LOG" | head -1 | cut -d: -f1)"
FALLBACK_LINE="$(grep -nE '^\[rffmpeg\] h264_vaapi unavailable, fallback to ' "$A_LOG" | head -1 | cut -d: -f1)"
RETRY_LINE="$(grep -nF 'event=start stage=encoding_retry' "$A_LOG" | head -1 | cut -d: -f1)"
[[ -n "$FAIL_END_LINE" && -n "$FALLBACK_LINE" && -n "$RETRY_LINE" ]] || fail "case A is missing a failure/fallback/retry record"
((FAIL_END_LINE < FALLBACK_LINE && FALLBACK_LINE < RETRY_LINE)) ||
	fail "case A ordering is wrong ($FAIL_END_LINE/$FALLBACK_LINE/$RETRY_LINE)"

# B: auto-selected encoder init failure → same-family retry.
arm_shim 1 init "$TARGET"
B_RC="$(RFFMPEG_AUTO_HW=true run_job "$TMP_ROOT/case-b.log")"
[[ "$B_RC" -eq 0 ]] || fail "case B did not recover: rc=$B_RC"
B_LOG="$TMP_ROOT/case-b.log"
B_RETRY="$(grep -F 'encoding_retry=true' <<<"$(attempt_starts "$B_LOG")" || true)"
[[ -n "$B_RETRY" ]] || fail "case B ran no encoding retry after an auto-selected init failure"
grep -qE 'encoder=(libx264|h264_[a-z0-9_]+)' <<<"$B_RETRY" || fail "case B retry left the h264 family: $B_RETRY"

# C: the single retry also fails → no second encoding retry, terminal failure.
arm_shim 2 unknown "$TARGET libx264"
C_RC="$(RFFMPEG_AUTO_HW=false run_job "$TMP_ROOT/case-c.log" -c:v "$TARGET")"
[[ "$C_RC" -ne 0 ]] || fail "case C reported success although both attempts failed"
C_LOG="$TMP_ROOT/case-c.log"
RETRIES="$(grep -cF 'event=start stage=encoding_retry' "$C_LOG" || true)"
[[ "$RETRIES" -eq 1 ]] || fail "case C ran $RETRIES encoding retries, want exactly one"
JOB="$(job_id_from_log "$C_LOG")"
[[ -n "$JOB" ]] || fail "case C did not return a job id"
api_get "/api/v1/jobs/$JOB" | python3 -c '
import json, sys
job = json.load(sys.stdin)["job"]
assert job["status"] == "failed", job["status"]
' || fail "case C terminal state is not failed"

echo "PASS: unavailable/auto-selected cases retried inside the h264 family once; a failed retry was not repeated"
