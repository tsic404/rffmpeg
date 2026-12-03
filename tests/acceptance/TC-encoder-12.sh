#!/usr/bin/env bash
# TC-encoder-12: 节点可访问但目标 VAAPI 编码器在所有节点均未通过（AC-66）
#
# 判据：
#   1. 有同族软件候选时，首轮前回退到 libx264，只执行一次且成功；
#      不得出现 encoder=h264_vaapi 的尝试。
#   2. 移除全部同族候选（手工清单只留 h264_vaapi 与另一族）后，提交按
#      C-58 得到 ENCODER_UNAVAILABLE，无执行。
set -euo pipefail
PORT="${PORT:-18999}"
ENV_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
source "$ENV_DIR/_env.sh"

if [[ -z "$(dri_nodes)" ]]; then
	echo "NOTE: host exposes no accessible /dev/dri node; topology skipped"
	exit 0
fi
while IFS= read -r node; do
	[[ -n "$node" ]] || continue
	if ffmpeg_encodes_vaapi h264_vaapi "$node"; then
		echo "NOTE: a node can encode h264_vaapi; the 'all nodes fail' topology is not available"
		exit 0
	fi
done < <(dri_nodes)

build_binaries
start_server
start_worker
wait_ready

MEDIA="$(make_media fallback12.mp4 3)"
LOG="$TMP_ROOT/software-fallback.log"
set +e
"$RFFMPEG_BIN/rffmpeg" -i "$MEDIA" -c:v h264_vaapi "$TMP_ROOT/software-fallback.mp4" 2>"$LOG"
RC=$?
set -e
expect_rc "$RC" 0 "software fallback rc"
[[ -s "$TMP_ROOT/software-fallback.mp4" ]] || fail "fallback produced no output"

STARTS="$(attempt_starts "$LOG")"
[[ "$(grep -c 'event=start' <<<"$STARTS")" -eq 1 ]] ||
	fail "expected exactly one attempt, got: $STARTS"
grep -qF "encoder=h264_vaapi" <<<"$STARTS" && fail "an unproven h264_vaapi attempt ran"
grep -qE '^\[rffmpeg\] h264_vaapi unavailable, fallback to [A-Za-z0-9_.-]+$' "$LOG" ||
	fail "missing rewrite-time fallback line"
CODE="$(ffprobe -v error -select_streams v:0 -show_entries stream=codec_name -of default=nw=1:nk=1 "$TMP_ROOT/software-fallback.mp4")"
[[ "$CODE" == "h264" ]] || fail "fallback product codec = $CODE, want h264"

# Part 2: keep only h264_vaapi (unproven) and another family in the manual
# list, so the worker registers but has no h264-family candidate at all.
CONFIG="$TMP_ROOT/manual-worker.json"
cat >"$CONFIG" <<'JSON'
{
  "auto_detect_codecs": false,
  "auto_detect_gpu": true,
  "manual_encoders": ["h264_vaapi", "libvpx-vp9"],
  "manual_decoders": ["h264"],
  "manual_ffmpeg_version": "manual-probe"
}
JSON
# Phase 2 runs on a fresh server with its own data directory: no phase-1
# worker record can be scheduled, so the only candidate is the manual worker.
PORT=$((PORT + 1))
DATA_DIR="$TMP_ROOT/data-phase2"
mkdir -p "$DATA_DIR"
export RFFMPEG_SERVER_URL="$(acceptance_server_url)"
start_server

MANUAL_DIR="$TMP_ROOT/worker-manual-12"
mkdir -p "$MANUAL_DIR"
env RFFMPEG_SERVER_URL="$(acceptance_server_url)" \
	RFFMPEG_TOKEN="$AUTH_TOKEN" \
	RFFMPEG_WORKER_NAME="manual-worker-12" \
	RFFMPEG_TEMP_DIR="$MANUAL_DIR" \
	RFFMPEG_CACHE_ENABLED=false \
	"$RFFMPEG_BIN/rffmpeg-worker" -config "$CONFIG" >>"$TMP_ROOT/worker-manual-12.log" 2>&1 &
MANUAL_PID=$!
echo "$MANUAL_PID" >> "$PIDFILE"
printf 'manual-worker-12 %s\n' "$MANUAL_PID" >> "$TMP_ROOT/workers.pids"
wait_worker "manual-worker-12"

api_get /api/v1/workers | python3 -c '
import json, sys
workers = json.load(sys.stdin)["workers"]
named = [w for w in workers if w["name"] == "manual-worker-12"]
assert named, workers
encoders = set(named[0]["encoders"])
assert "h264_vaapi" not in encoders, encoders
assert "libvpx-vp9" in encoders, encoders
' || fail "manual-list worker reported an unproven h264_vaapi or lost the other family"

LOG2="$TMP_ROOT/unavailable.log"
set +e
"$RFFMPEG_BIN/rffmpeg" -i "$MEDIA" -c:v h264_vaapi "$TMP_ROOT/unavailable.mp4" 2>"$LOG2"
RC2=$?
set -e
expect_rc "$RC2" 1 "no same-family candidate rc"
JOB="$(job_id_from_log "$LOG2")"
[[ -n "$JOB" ]] || fail "submission did not return a job id"
api_get "/api/v1/jobs/$JOB" | python3 -c '
import json, sys
job = json.load(sys.stdin)["job"]
assert job["failure_type"] == "ENCODER_UNAVAILABLE", job["failure_type"]
assert not job.get("started_at"), "the job must not have started"
' || fail "job record is not ENCODER_UNAVAILABLE / never started"

echo "PASS: unproven VAAPI used only the same-family fallback; without candidates ENCODER_UNAVAILABLE"
