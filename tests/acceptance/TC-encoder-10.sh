#!/usr/bin/env bash
# TC-encoder-10: 两个可访问节点仅一个能编码（AC-65，C-143/C-144/C-145）
#
# 前置：本机至少两个可访问 /dev/dri 节点，且只有其中一个能用 h264_vaapi
# 编码。判据：
#   - /api/v1/workers 的 encoders 含 h264_vaapi（有证明的组合存在）；
#   - 显式 -c:v h264_vaapi 与按容器自动选择的请求都在首轮使用通过探测的
#     节点，且各只有一次尝试；
#   - 产物可解码且属于 h264 族。
set -euo pipefail
PORT="${PORT:-18999}"
ENV_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
source "$ENV_DIR/_env.sh"

PASSING="" FAILING=""
while IFS= read -r node; do
	[[ -n "$node" ]] || continue
	if ffmpeg_encodes_vaapi h264_vaapi "$node"; then
		[[ -n "$PASSING" ]] || PASSING="$node"
	else
		[[ -n "$FAILING" ]] || FAILING="$node"
	fi
done < <(dri_nodes)

if [[ -z "$PASSING" || -z "$FAILING" ]]; then
	echo "NOTE: host lacks two accessible /dev/dri nodes with exactly one h264_vaapi-capable; topology skipped"
	exit 0
fi

build_binaries
start_server
start_worker
wait_ready

api_get /api/v1/workers | python3 -c '
import json, sys
workers = json.load(sys.stdin)["workers"]
encoders = {e for w in workers for e in w["encoders"]}
assert "h264_vaapi" in encoders, sorted(encoders)
' || fail "h264_vaapi missing from the worker encoder list"

MEDIA="$(make_media nodes.mp4 3)"
assert_first_round() {
	local log="$1" want_encoder="$2"
	local starts
	starts="$(attempt_starts "$log")"
	[[ "$(grep -c 'event=start' <<<"$starts")" -eq 1 ]] ||
		fail "expected exactly one attempt, got: $starts"
	grep -qF "attempt=1 event=start" <<<"$starts" || fail "first attempt is not numbered 1"
	grep -qF "encoder=$want_encoder" <<<"$starts" || fail "first attempt did not use $want_encoder"
	grep -qF "device=$PASSING" <<<"$starts" || fail "first attempt did not use the proven node $PASSING"
	grep -qF "vaapi_device=$PASSING" <<<"$starts" || fail "-vaapi_device was not the proven node"
	grep -qE 'event=end .*result=success' <<<"$(attempt_ends "$log")" || fail "no success end record"
}

# Explicit target encoder, no device parameter.
LOG="$TMP_ROOT/explicit.log"
set +e
"$RFFMPEG_BIN/rffmpeg" -i "$MEDIA" -c:v h264_vaapi "$TMP_ROOT/explicit.mp4" 2>"$LOG"
set -e
[[ -s "$TMP_ROOT/explicit.mp4" ]] || fail "explicit VAAPI job produced no output"
assert_first_round "$LOG" h264_vaapi
CODE="$(ffprobe -v error -select_streams v:0 -show_entries stream=codec_name -of default=nw=1:nk=1 "$TMP_ROOT/explicit.mp4")"
[[ "$CODE" == "h264" ]] || fail "product codec = $CODE, want h264"

# Container-derived selection (C-70): no encoder, --auto-hw upgrades to the
# proven hardware encoder.
LOG2="$TMP_ROOT/auto.log"
set +e
RFFMPEG_AUTO_HW=true "$RFFMPEG_BIN/rffmpeg" -i "$MEDIA" "$TMP_ROOT/auto.mp4" 2>"$LOG2"
set -e
[[ -s "$TMP_ROOT/auto.mp4" ]] || fail "auto-selected job produced no output"
assert_first_round "$LOG2" h264_vaapi
CODE2="$(ffprobe -v error -select_streams v:0 -show_entries stream=codec_name -of default=nw=1:nk=1 "$TMP_ROOT/auto.mp4")"
[[ "$CODE2" == "h264" ]] || fail "auto-selected product codec = $CODE2, want h264"

echo "PASS: only the proven node was used, first round succeeded (proven=$PASSING unproven=$FAILING)"
