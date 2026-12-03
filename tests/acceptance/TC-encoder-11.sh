#!/usr/bin/env bash
# TC-encoder-11: VAAPI 路径选择（AC-65，C-143）
#
# 前置：本机至少两个可访问 /dev/dri 节点，且都能用 h264_vaapi 编码。判据：
#   - 未指定设备时，首轮 -vaapi_device 取通过探测的路径里字节序最小者；
#   - 显式指定另一个节点时，首轮用该路径；
#   - 两次均一次尝试成功，产物可解码。
set -euo pipefail
PORT="${PORT:-18999}"
ENV_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
source "$ENV_DIR/_env.sh"

mapfile -t NODES < <(dri_nodes)
PROVEN=()
for node in "${NODES[@]}"; do
	ffmpeg_encodes_vaapi h264_vaapi "$node" && PROVEN+=("$node")
done
if [[ "${#PROVEN[@]}" -lt 2 ]]; then
	echo "NOTE: host lacks two h264_vaapi-capable /dev/dri nodes; topology skipped"
	exit 0
fi
FIRST="${PROVEN[0]}"
SECOND="${PROVEN[1]}"

build_binaries
start_server
start_worker
wait_ready

MEDIA="$(make_media nodes11.mp4 3)"
assert_one_attempt_on() {
	local log="$1" node="$2"
	local starts
	starts="$(attempt_starts "$log")"
	[[ "$(grep -c 'event=start' <<<"$starts")" -eq 1 ]] ||
		fail "expected one attempt, got: $starts"
	grep -qF "device=$node" <<<"$starts" || fail "first attempt did not use $node"
	grep -qF "vaapi_device=$node" <<<"$starts" || fail "-vaapi_device was not $node"
	grep -qE 'event=end .*result=success' <<<"$(attempt_ends "$log")" || fail "no success end record"
}

LOG="$TMP_ROOT/default-path.log"
set +e
"$RFFMPEG_BIN/rffmpeg" -i "$MEDIA" -c:v h264_vaapi "$TMP_ROOT/default-path.mp4" 2>"$LOG"
set -e
[[ -s "$TMP_ROOT/default-path.mp4" ]] || fail "default-path job produced no output"
assert_one_attempt_on "$LOG" "$FIRST"
CODE="$(ffprobe -v error -select_streams v:0 -show_entries stream=codec_name -of default=nw=1:nk=1 "$TMP_ROOT/default-path.mp4")"
[[ "$CODE" == "h264" ]] || fail "default-path product codec = $CODE, want h264"

LOG2="$TMP_ROOT/explicit-path.log"
set +e
"$RFFMPEG_BIN/rffmpeg" -i "$MEDIA" -c:v h264_vaapi -vaapi_device "$SECOND" "$TMP_ROOT/explicit-path.mp4" 2>"$LOG2"
set -e
[[ -s "$TMP_ROOT/explicit-path.mp4" ]] || fail "explicit-path job produced no output"
assert_one_attempt_on "$LOG2" "$SECOND"
CODE2="$(ffprobe -v error -select_streams v:0 -show_entries stream=codec_name -of default=nw=1:nk=1 "$TMP_ROOT/explicit-path.mp4")"
[[ "$CODE2" == "h264" ]] || fail "explicit-path product codec = $CODE2, want h264"

echo "PASS: default path used byte-first $FIRST, explicit device used $SECOND, no retry"
