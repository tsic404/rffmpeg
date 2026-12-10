#!/usr/bin/env bash
# Shared environment for the runtime-acceptance pass under tests/runtime/.
#
# A run script sources this file. It provides: binary build (if missing),
# an isolated Server + Worker on a task-private port, readiness waits, media
# helpers, and a cleanup that kills only the PIDs it recorded (never bare
# process names — a shared host may run other tasks' servers/workers).
#
# Overridable via the environment:
#   PORT                server port                (default 18999)
#   AUTH_TOKEN          server/worker/client token (default test-token-acceptance)
#   RFFMPEG_BIN         directory holding the three binaries (default <repo>/bin;
#                       when set, the binaries are reused as-is — when unset, the
#                       repo is always rebuilt so stale binaries never serve the run)
#   SERVER_EXTRA_FLAGS  extra rffmpeg-server flags, space-separated
#   HTTP_PORT           port for start_http_fileserver (default PORT+1000)
#   WAIT_READY_BUDGET_S  registration wait once the server is healthy (default 300;
#                        a wedged-worker guard, not a performance bound)

set -euo pipefail

ENV_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "$ENV_DIR/../.." && pwd)"

PORT="${PORT:-18999}"
AUTH_TOKEN="${AUTH_TOKEN:-test-token-acceptance}"
# A worker registers only after a full encoder enumeration and GPU probe. That
# cost belongs to the host, not to the behaviour under test, and it grows with
# host load (tens of seconds on a cold host). The budget therefore guards a
# wedged worker only: while a worker process is alive the wait continues.
WAIT_READY_BUDGET_S="${WAIT_READY_BUDGET_S:-300}"
RFFMPEG_BIN_EXPLICIT="${RFFMPEG_BIN:-}"
RFFMPEG_BIN="${RFFMPEG_BIN:-$REPO_ROOT/bin}"

# The run directory is always created by this script (mktemp -d), so cleanup
# can remove it without ever touching a caller-supplied path; the cleanup
# additionally re-checks the path pattern before deleting.
TMP_PARENT="${TMPDIR:-/tmp}"
TMP_PARENT="${TMP_PARENT%/}"
TMP_ROOT="$(mktemp -d "$TMP_PARENT/rffmpeg-acceptance.XXXXXX")"

DATA_DIR="$TMP_ROOT/data"
WORK_DIR="$TMP_ROOT/worker"
MEDIA_DIR="$TMP_ROOT/media"
PIDFILE="$TMP_ROOT/acceptance.pids"
SERVER_LOG="$TMP_ROOT/server.log"
WORKER_LOG="$TMP_ROOT/worker.log"

mkdir -p "$DATA_DIR" "$WORK_DIR" "$MEDIA_DIR"
: > "$PIDFILE"

acceptance_server_url() { printf 'http://127.0.0.1:%s' "$PORT"; }

# The CLI's configuration plane carries the run's endpoint and credential: the
# CLI defines no option of its own, so a case that needs another value overrides
# these variables in front of the invocation, and one that needs "nothing
# configured" unsets them (env -u).
export RFFMPEG_SERVER_URL="$(acceptance_server_url)"
export RFFMPEG_TOKEN="$AUTH_TOKEN"

# build_binaries produces the three contract-named binaries. An explicit
# RFFMPEG_BIN is authoritative and reused as-is (it may point at a build
# produced elsewhere); without one, the repo is always rebuilt so a stale
# bin/ left on the worktree can never pass the run.
build_binaries() {
	if [[ -n "${RFFMPEG_BIN_EXPLICIT:-}" ]]; then
		local f
		for f in rffmpeg rffmpeg-server rffmpeg-worker; do
			[[ -x "$RFFMPEG_BIN/$f" ]] || { echo "RFFMPEG_BIN=$RFFMPEG_BIN lacks $f" >&2; return 1; }
		done
		return 0
	fi
	make -C "$REPO_ROOT" build >/dev/null
	local f
	for f in rffmpeg rffmpeg-server rffmpeg-worker; do
		[[ -x "$RFFMPEG_BIN/$f" ]] || { echo "build did not produce $RFFMPEG_BIN/$f" >&2; return 1; }
	done
}

start_server() {
	local -a extra=()
	if [[ -n "${SERVER_EXTRA_FLAGS:-}" ]]; then
		read -r -a extra <<<"$SERVER_EXTRA_FLAGS"
	fi
	local -a cmd=("$RFFMPEG_BIN/rffmpeg-server"
		--port "$PORT"
		--data-dir "$DATA_DIR"
		--auth-token "$AUTH_TOKEN")
	if ((${#extra[@]} > 0)); then
		cmd+=("${extra[@]}")
	fi
	"${cmd[@]}" >>"$SERVER_LOG" 2>&1 &
	SERVER_PID=$!
	echo "$SERVER_PID" >> "$PIDFILE"
}

# stop_server terminates the server recorded by this run and waits for it, so
# a following start_server can rebind the same port (restart-recovery tests).
stop_server() {
	if [[ -n "${SERVER_PID:-}" ]]; then
		kill "$SERVER_PID" 2>/dev/null || true
		wait "$SERVER_PID" 2>/dev/null || true
	fi
}

# wait_server_api blocks until the authenticated API answers. /health only
# proves the HTTP listener is up; registration goes through auth, the handler
# and the database. A worker that cannot register exits by design, so starting
# one before the server accepts API calls turns a startup race into a missing
# worker. Budget matches wait_server_ready's: startup is sub-second even with
# several servers starting at once.
wait_server_api() {
	local deadline=$((SECONDS + 30)) body
	until body="$(api_get /api/v1/workers 2>/dev/null)" && grep -q '"workers"' <<<"$body"; do
		((SECONDS < deadline)) || {
			echo "server API did not answer before starting a worker; see $SERVER_LOG" >&2
			return 1
		}
		sleep 0.1
	done
}

start_worker() {
	local name="${1:-acceptance-worker-$PORT}"
	shift || true
	wait_server_api
	local workdir="$WORK_DIR" log="$WORKER_LOG"
	if [[ "$name" != "acceptance-worker-$PORT" ]]; then
		workdir="$TMP_ROOT/worker-$name"
		log="$TMP_ROOT/worker-$name.log"
		mkdir -p "$workdir"
	fi
	env RFFMPEG_SERVER_URL="$(acceptance_server_url)" \
		RFFMPEG_TOKEN="$AUTH_TOKEN" \
		RFFMPEG_WORKER_NAME="$name" \
		RFFMPEG_TEMP_DIR="$workdir" \
		RFFMPEG_CACHE_ENABLED=false \
		"$@" \
		"$RFFMPEG_BIN/rffmpeg-worker" >>"$log" 2>&1 &
	WORKER_PID=$!
	echo "$WORKER_PID" >> "$PIDFILE"
	printf '%s %s\n' "$name" "$WORKER_PID" >> "$TMP_ROOT/workers.pids"
}

# worker_pid prints the PID recorded for a named worker (empty when absent).
worker_pid() {
	awk -v name="$1" '$1 == name { pid = $2 } END { if (pid != "") print pid }' \
		"$TMP_ROOT/workers.pids" 2>/dev/null || true
}

# ffmpeg_pids_in prints the PIDs of the job's ffmpeg processes: every process
# whose argv[0] names ffmpeg and whose working directory is the given job
# workspace. The Worker starts each ffmpeg attempt inside the workspace
# (C-126), so the cwd identifies the job without walking the Worker's parent
# chain: `pgrep -P` does not expose that chain on every host, and an empty
# match would silently turn an injection into a no-op.
ffmpeg_pids_in() {
	local job_dir="$1" p argv0
	job_dir="$(readlink -f "$job_dir" 2>/dev/null || true)"
	[[ -n "$job_dir" ]] || return 0
	for p in /proc/[0-9]*; do
		argv0=""
		IFS= read -r -d '' argv0 2>/dev/null <"$p/cmdline" || true
		case "${argv0##*/}" in
		ffmpeg*) ;;
		*) continue ;;
		esac
		[[ "$(readlink -f "$p/cwd" 2>/dev/null || true)" == "$job_dir" ]] || continue
		printf '%s\n' "${p#/proc/}"
	done
}

# job_ffmpeg_pids prints the ffmpeg PIDs running in the job's own workspace.
# The workspace is $WORK_DIR/<jobID> (C-126), not $WORK_DIR itself: passing the
# worker root makes ffmpeg_pids_in's exact-cwd match fail even while the job's
# ffmpeg is alive, which would turn a process-leak check into a false pass.
job_ffmpeg_pids() {
	ffmpeg_pids_in "$WORK_DIR/$1"
}

# wait_job_ffmpeg_pids blocks until the job's ffmpeg process exists and prints
# its PIDs, one per line. Use it to positively identify the target process
# before judging whether a timeout or an interrupt removed it.
wait_job_ffmpeg_pids() {
	local job="$1"
	local budget="${2:-30}"
	local deadline=$((SECONDS + budget))
	local pids
	until pids="$(job_ffmpeg_pids "$job")" && [[ -n "$pids" ]]; do
		((SECONDS < deadline)) ||
			{ echo "job $job: no ffmpeg process in $WORK_DIR/$job within ${budget}s" >&2; return 1; }
		sleep 0.2
	done
	printf '%s\n' "$pids"
}

# wait_job_ffmpeg_exit blocks until every recorded PID has exited, and fails
# when one is still alive at the budget. Pass the exact PID list that
# wait_job_ffmpeg_pids recorded, so a replacement process cannot mask a leak.
wait_job_ffmpeg_exit() {
	local job="$1"
	local pids="$2"
	local budget="${3:-15}"
	local deadline=$((SECONDS + budget))
	local pid alive
	while :; do
		alive=0
		while IFS= read -r pid; do
			[[ -n "$pid" ]] || continue
			if kill -0 "$pid" 2>/dev/null; then
				alive=1
				break
			fi
		done <<<"$pids"
		[[ $alive -eq 0 ]] && return 0
		((SECONDS < deadline)) ||
			{ echo "job $job: recorded ffmpeg PIDs still alive: $pids" >&2; return 1; }
		sleep 0.2
	done
}

# wait_job_ffmpeg_empty blocks until no ffmpeg runs in the job's workspace.
# Unlike wait_job_ffmpeg_exit it rescans, so a replacement process started by
# the same job after the first one exited is caught as well.
wait_job_ffmpeg_empty() {
	local job="$1"
	local budget="${2:-15}"
	local deadline=$((SECONDS + budget))
	local pids
	while :; do
		pids="$(job_ffmpeg_pids "$job")"
		[[ -z "$pids" ]] && return 0
		((SECONDS < deadline)) ||
			{ echo "job $job: ffmpeg still running in $WORK_DIR/$job: $pids" >&2; return 1; }
		sleep 0.2
	done
}

# is_worker_alive reports whether the named worker's process still runs. An
# unrecorded PID is treated as alive: only positive evidence may fail a wait.
is_worker_alive() {
	local pid
	pid="$(worker_pid "$1")"
	[[ -z "$pid" ]] || kill -0 "$pid" 2>/dev/null
}

# is_any_worker_alive reports whether at least one worker started by this run
# still runs. wait_ready names no worker, and registration can complete only
# while some worker is alive.
is_any_worker_alive() {
	local _name pid
	[[ -s "$TMP_ROOT/workers.pids" ]] || return 0
	while read -r _name pid; do
		[[ -n "$pid" ]] || continue
		kill -0 "$pid" 2>/dev/null && return 0
	done < "$TMP_ROOT/workers.pids"
	return 1
}

# wait_server_ready blocks until the health endpoint answers. Tests that
# intentionally run without a Worker use this instead of wait_ready. Server
# startup has no encoder enumeration and answers in well under a second even
# with six servers starting at once, so a short budget is safe here.
wait_server_ready() {
	local deadline=$((SECONDS + 30))
	until curl -fsS -o /dev/null "$(acceptance_server_url)/health"; do
		((SECONDS < deadline)) || { echo "server did not become healthy; see $SERVER_LOG" >&2; return 1; }
		sleep 0.2
	done
}

# wait_ready blocks until the health endpoint answers AND the worker is
# registered and not offline. The registration budget starts after the server
# answers, and inside it the wait fails only on evidence: a worker process that
# exited before registering, or the wedged-worker ceiling. Host startup cost
# below the ceiling never fails the case.
wait_ready() {
	wait_server_ready
	local deadline=$((SECONDS + WAIT_READY_BUDGET_S))
	local workers
	until workers="$(curl -fsS -H "Authorization: Bearer $AUTH_TOKEN" "$(acceptance_server_url)/api/v1/workers")" &&
		grep -q '"status":"online"\|"status":"idle"\|"status":"busy"' <<<"$workers"; do
		if ! is_any_worker_alive; then
			echo "no worker process from this run is alive; see $WORKER_LOG" >&2
			return 1
		fi
		((SECONDS < deadline)) ||
			{ echo "worker did not register within ${WAIT_READY_BUDGET_S}s; see $WORKER_LOG" >&2; return 1; }
		sleep 0.2
	done
}

# wait_worker blocks until the named worker appears in the workers list, under
# the same liveness-first rule as wait_ready.
wait_worker() {
	local name="$1" deadline=$((SECONDS + WAIT_READY_BUDGET_S))
	until api_get /api/v1/workers | grep -q "\"name\":\"$name\""; do
		is_worker_alive "$name" ||
			{ echo "worker $name exited before registering" >&2; return 1; }
		((SECONDS < deadline)) ||
			{ echo "worker $name did not register within ${WAIT_READY_BUDGET_S}s" >&2; return 1; }
		sleep 0.2
	done
}

# api_get performs an authenticated GET against the run's server.
api_get() {
	curl -fsS -H "Authorization: Bearer $AUTH_TOKEN" "$(acceptance_server_url)$1"
}

# now_ns prints a monotonic nanosecond timestamp. busybox date has no %N, so
# python3's monotonic clock is the primary source; a nanosecond-capable date is
# only a fallback when python3 is missing.
if command -v python3 >/dev/null; then
	now_ns() { python3 -c 'import time; print(int(time.monotonic() * 1e9))'; }
elif command -v date >/dev/null && [[ "$(date +%s%N)" =~ ^[0-9]{19}$ ]]; then
	now_ns() { date +%s%N; }
else
	now_ns() { echo "FATAL: neither python3 nor a nanosecond-capable date is available" >&2; exit 1; }
fi

# job_field prints one field of a job object ("job" envelope unwrapped).
job_field() {
	api_get "/api/v1/jobs/$1" |
		python3 -c 'import json,sys; print(json.load(sys.stdin)["job"].get(sys.argv[1]))' "$2"
}

# job_id_from_log extracts the submitted job id from a CLI log. The trailing
# `|| true` keeps an empty/missing log from failing the caller under pipefail.
job_id_from_log() {
	grep -oE 'Job submitted: [0-9a-f-]+' "$1" 2>/dev/null | awk '{print $3}' || true
}

# wait_job_status blocks until the job reaches one of the space-separated
# statuses and prints it; the timeout is the second argument, in seconds.
wait_job_status() {
	local id="$1" budget="${2:-300}" want="$3" status=""
	local deadline=$((SECONDS + budget))
	while :; do
		status="$(job_field "$id" status 2>/dev/null || true)"
		case " $want " in *" $status "*) printf '%s' "$status"; return 0 ;; esac
		((SECONDS < deadline)) || { echo "job $id stayed $status; want one of: $want" >&2; return 1; }
		sleep 0.5
	done
}

# make_media renders a silent H.264 test clip and prints its path. Repeated
# calls in one run reuse the file (same name → same content).
make_media() {
	local path="$MEDIA_DIR/$1" duration="$2" size="${3:-640x480}"
	if [[ ! -f "$path" ]]; then
		ffmpeg -loglevel error -y -f lavfi \
			-i "testsrc=duration=$duration:size=$size:rate=24" \
			-c:v libx264 -preset ultrafast -pix_fmt yuv420p "$path"
	fi
	printf '%s' "$path"
}

# make_media_av renders a test clip with a sine audio track.
make_media_av() {
	local path="$MEDIA_DIR/$1" duration="$2" size="${3:-640x480}"
	if [[ ! -f "$path" ]]; then
		ffmpeg -loglevel error -y \
			-f lavfi -i "testsrc=duration=$duration:size=$size:rate=24" \
			-f lavfi -i "sine=frequency=440:duration=$duration" \
			-c:v libx264 -preset ultrafast -pix_fmt yuv420p \
			-c:a aac -shortest "$path"
	fi
	printf '%s' "$path"
}

# make_audio renders an audio-only AAC test clip.
make_audio() {
	local path="$MEDIA_DIR/$1" duration="$2"
	if [[ ! -f "$path" ]]; then
		ffmpeg -loglevel error -y -f lavfi -i "sine=frequency=440:duration=$duration" \
			-c:a aac "$path"
	fi
	printf '%s' "$path"
}

# private_host_ip prints the host's own RFC1918 IPv4 address, or fails when the
# host has none. Remote input tests need it: the address policy refuses loopback
# and link-local targets while private space is explicitly allowed (C-128), so a
# fixture server reached over 127.0.0.1 would be refused by design.
private_host_ip() {
	python3 - "$@" <<'PY'
import ipaddress, socket, sys

candidates = []
try:
    probe = socket.socket(socket.AF_INET, socket.SOCK_DGRAM)
    # TEST-NET-1: connect() only selects a route, no packet is sent.
    probe.connect(("192.0.2.1", 9))
    candidates.append(probe.getsockname()[0])
    probe.close()
except OSError:
    pass
try:
    for info in socket.getaddrinfo(socket.gethostname(), None, socket.AF_INET):
        candidates.append(info[4][0])
except OSError:
    pass

for raw in candidates:
    try:
        ip = ipaddress.ip_address(raw)
    except ValueError:
        continue
    if ip.is_loopback or ip.is_link_local or ip.is_unspecified or ip.is_multicast:
        continue
    if ip.is_private:
        print(ip)
        sys.exit(0)
sys.exit(1)
PY
}

# media_url_base prints the base URL the Worker fetches the fixture server from:
# the host's private address, never loopback (C-128).
media_url_base() {
	local ip
	ip="$(private_host_ip)" || fail "no private (RFC1918) host address to serve remote inputs from"
	printf 'http://%s:%s' "$ip" "${HTTP_PORT:-$((PORT + 1000))}"
}

# unreachable_input_url prints an input URL that passes the address policy but
# has no listener behind it. Loopback is refused by policy (C-128) before any
# connection, so a private host address is preferred when one exists; the
# loopback form still exercises the same observable outcome — a remote input
# that never answers is INPUT_UNREACHABLE, never INFRA.
unreachable_input_url() {
	local host="127.0.0.1"
	private_host_ip >/dev/null 2>&1 && host="$(private_host_ip)"
	printf 'http://%s:9/unreachable.mp4' "$host"
}

# start_http_fileserver serves MEDIA_DIR (or the given directory) over HTTP so
# remote-URL input tests exercise the Worker's own download path. It binds every
# interface because the remote URL must carry the host's private address
# (media_url_base), which the Worker accepts while loopback stays refused
# (C-128). Sets HTTP_PORT and records the PID for cleanup. The default port
# leaves a wide gap from PORT so concurrently running TC scripts (which take
# consecutive server ports) cannot collide with a neighbour's file server.
start_http_fileserver() {
	local dir="${1:-$MEDIA_DIR}"
	HTTP_PORT="${HTTP_PORT:-$((PORT + 1000))}"
	python3 -m http.server "$HTTP_PORT" --bind 0.0.0.0 --directory "$dir" \
		>>"$TMP_ROOT/http.log" 2>&1 &
	HTTP_PID=$!
	echo "$HTTP_PID" >> "$PIDFILE"
	local deadline=$((SECONDS + 15))
	until curl -fsS -o /dev/null "http://127.0.0.1:$HTTP_PORT/" 2>/dev/null; do
		((SECONDS < deadline)) || { echo "http fileserver did not start; see $TMP_ROOT/http.log" >&2; return 1; }
		sleep 0.2
	done
}

# fail prints the failure reason and exits non-zero.
fail() {
	echo "FAIL: $*" >&2
	exit 1
}

# expect_rc asserts an exact exit code.
expect_rc() {
	[[ "$1" == "$2" ]] || fail "$3: rc=$1, want $2"
}

# expect_in_file asserts a fixed substring appears in a file.
expect_in_file() {
	grep -qF -- "$2" "$1" || fail "$1 lacks expected text: $2"
}

# expect_no_panic guards the user-facing error paths: no panic, no goroutine
# dump, no stack trace.
expect_no_panic() {
	! grep -qE 'panic:|goroutine [0-9]+ \[|runtime error' "$1" ||
		fail "$1 contains a panic/stack trace"
}

# acceptance_cleanup kills only the PIDs recorded by this run and removes the
# run directory this script created. Safe to call twice.
acceptance_cleanup() {
	local pid
	if [[ -s "$PIDFILE" ]]; then
		while IFS= read -r pid; do
			[[ -n "$pid" ]] && kill "$pid" 2>/dev/null || true
		done < "$PIDFILE"
		: > "$PIDFILE"
	fi
	if [[ "${RFFMPEG_KEEP_TMP:-}" == "1" ]]; then
		echo "kept run directory: $TMP_ROOT" >&2
		return 0
	fi
	case "$TMP_ROOT" in
	"$TMP_PARENT"/rffmpeg-acceptance.*) rm -rf -- "$TMP_ROOT" ;;
	*) echo "refusing to remove unexpected run directory: $TMP_ROOT" >&2 ;;
	esac
}

trap acceptance_cleanup EXIT

# dri_nodes prints every accessible /dev/dri node byte-ascending. These are the
# VAAPI candidates C-143 covers: render and primary nodes alike.
dri_nodes() {
	python3 - <<'PY'
import glob
for path in sorted(glob.glob("/dev/dri/renderD*") + glob.glob("/dev/dri/card*")):
    try:
        with open(path, "rb"):
            pass
    except OSError:
        continue
    print(path)
PY
}

# ffmpeg_encodes_vaapi <encoder> <node> is the external capability fact the
# startup probe records: one short synthetic encode on that node.
ffmpeg_encodes_vaapi() {
	local encoder="$1" node="$2"
	ffmpeg -hide_banner -v error -nostats \
		-vaapi_device "$node" \
		-f lavfi -i nullsrc=s=320x240:r=30:d=0.2 \
		-frames:v 1 -c:v "$encoder" -vf format=nv12,hwupload -f null - >/dev/null 2>&1
}

# attempt_starts <log> prints the C-145 start records, one per launched ffmpeg.
attempt_starts() {
	grep -E '^\[rffmpeg\] attempt .*event=start' "$1" || true
}

# attempt_ends <log> prints the C-145 end records.
attempt_ends() {
	grep -E '^\[rffmpeg\] attempt .*event=end' "$1" || true
}
