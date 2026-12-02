#!/usr/bin/env bash
# Shared harness for the push-connection acceptance cases (TC-security-16..18).
#
# The cases need an address set the Worker's address policy lets through
# (loopback and link-local are refused by C-128) and a resolution source under
# the case's control (C-130/C-133: after the judgement hosts names are not
# resolved again). Both are built inside a user+mount+network namespace: the
# judged private addresses are added to loopback and a temporary /etc/hosts is
# bind-mounted over the system path. No host state is touched.
#
# A case opts in by calling push_enter_namespace before sourcing this file's
# siblings; the re-exec keeps RFFMPEG_BIN so the binaries are built once on the
# host, where the network is available.

set -euo pipefail

PUSH_SELF_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
PUSH_REPO_ROOT="$(cd "$PUSH_SELF_DIR/../.." && pwd)"

# push_enter_namespace re-executes the calling case inside one namespace. The
# caller passes "$@" so no argument is lost.
push_enter_namespace() {
	if [[ "${RFFMPEG_PUSH_NAMESPACE:-}" == "1" ]]; then
		return 0
	fi
	local case_script="${BASH_SOURCE[1]}"
	command -v unshare >/dev/null 2>&1 ||
		{ echo "FAIL: push acceptance cases need unshare (user, mount and network namespaces)" >&2; exit 1; }
	command -v ip >/dev/null 2>&1 ||
		{ echo "FAIL: push acceptance cases need iproute2 for the judged addresses" >&2; exit 1; }
	unshare -Urnm true 2>/dev/null ||
		{ echo "FAIL: push acceptance cases need a permitted 'unshare -Urnm'" >&2; exit 1; }
	if [[ -z "${RFFMPEG_BIN:-}" ]]; then
		RFFMPEG_BIN="$PUSH_REPO_ROOT/bin"
		make -C "$PUSH_REPO_ROOT" build >/dev/null
	else
		for f in rffmpeg rffmpeg-server rffmpeg-worker; do
			[[ -x "$RFFMPEG_BIN/$f" ]] || { echo "FAIL: RFFMPEG_BIN=$RFFMPEG_BIN lacks $f" >&2; exit 1; }
		done
	fi
	exec unshare -Urnm env RFFMPEG_PUSH_NAMESPACE=1 RFFMPEG_BIN="$RFFMPEG_BIN" \
		"${BASH:-bash}" "$case_script" "$@"
}

# push_namespace_init adds the judged addresses and installs the controlled
# resolution source. Called once, after sourcing _env.sh.
push_namespace_init() {
	ip link set lo up
	local addr
	for addr in 10.77.0.1 10.77.0.2 10.77.0.3 10.77.0.4; do
		ip addr add "$addr/32" dev lo 2>/dev/null || true
	done
	PUSH_HOSTS="$TMP_ROOT/hosts"
	printf '127.0.0.1 localhost\n' >"$PUSH_HOSTS"
	mount --bind "$PUSH_HOSTS" /etc/hosts
	PUSH_FIXTURES="$PUSH_SELF_DIR/push_fixtures.py"
	PUSH_FFMPEG="$TMP_ROOT/ffmpeg-fixture"
	cat >"$PUSH_FFMPEG" <<WRAPPER
#!/usr/bin/env bash
# PUSH_DROP_ROUTE makes one judged address unroutable after the address set
# was judged: the order is fixed at resolution time, and the first attempt
# fails locally. Used to exercise the datagram fallback deterministically.
if [[ -n "\${PUSH_DROP_ROUTE:-}" && -e "\${PUSH_DROP_ARM:-/nonexistent}" ]]; then
	rm -f "\$PUSH_DROP_ARM"
	ip route del local "\$PUSH_DROP_ROUTE" table local 2>/dev/null || true
fi
exec python3 "$PUSH_FIXTURES" client "\$@"
WRAPPER
	chmod +x "$PUSH_FFMPEG"
}

# push_set_hosts writes the controlled hosts file. The Worker's resolver may
# keep a short cache; push_settle_hosts waits one refresh window after a change.
push_set_hosts() {
	printf '%s\n' "$@" >"$PUSH_HOSTS"
}

push_settle_hosts() {
	sleep 6
}

# push_wait_portfile blocks until a receiver publishes its port.
push_wait_portfile() {
	local portfile="$1" deadline=$((SECONDS + 15))
	until [[ -s "$portfile" ]]; do
		((SECONDS < deadline)) || fail "receiver did not start: $portfile"
		sleep 0.1
	done
}

# push_receiver starts one fixture process and records its PID. Every argument
# after the mode name is passed through.
push_receiver() {
	python3 "$PUSH_FIXTURES" "$@" >>"$TMP_ROOT/receivers.log" 2>&1 &
	echo "$!" >>"$PIDFILE"
}

# push_receiver_tls starts a receiver that terminates TLS, with the case's
# self-signed certificate in its environment.
push_receiver_tls() {
	PUSH_TLS_CERT="$PUSH_CERT" PUSH_TLS_KEY="$PUSH_KEY" \
		python3 "$PUSH_FIXTURES" "$@" >>"$TMP_ROOT/receivers.log" 2>&1 &
	echo "$!" >>"$PIDFILE"
}

# push_make_cert writes the self-signed certificate the TLS receivers use. The
# stand-in client does not verify it; the case is about connection placement,
# not about the certificate chain.
push_make_cert() {
	PUSH_CERT="$TMP_ROOT/cert.pem"
	PUSH_KEY="$TMP_ROOT/key.pem"
	openssl req -x509 -newkey rsa:2048 -nodes -keyout "$PUSH_KEY" -out "$PUSH_CERT" \
		-days 2 -subj "/CN=rffmpeg-acceptance" >/dev/null 2>&1
}

# push_expect_elements <job> <label> <spec>... asserts the list is exactly the
# given multiset. A spec is family/purpose/target/origin/result.
push_expect_elements() {
	local job="$1" label="$2"
	shift 2
	local list
	list="$(push_job_list "$job")"
	if ! LIST="$list" python3 - "$label" "$@" <<'PY'
import json, os, sys

label = sys.argv[1]
wanted = []
for spec in sys.argv[2:]:
    family, purpose, target, origin, result = spec.split("|", 4)
    wanted.append((family, purpose, target, origin, result))
got = []
for element in json.loads(os.environ["LIST"]):
    got.append((element.get("family"), element.get("purpose"), element.get("target"),
                element.get("origin"), element.get("result")))
if sorted(wanted) != sorted(got):
    sys.stderr.write("want %r\ngot  %r\n" % (sorted(wanted), sorted(got)))
    sys.exit(1)
PY
	then
		fail "$label: push_connections assertion failed; list: $list"
	fi
	printf '%s' "$list"
}

# push_job_list prints the job's push_connections array as compact JSON. A job
# whose record has no array, or a non-array value, is a contract violation: the
# empty list is never substituted for a missing key.
push_job_list() {
	api_get "/api/v1/jobs/$1" |
		python3 -c '
import json, sys
job = json.load(sys.stdin)["job"]
if "push_connections" not in job:
    sys.exit("job %s carries no push_connections key" % job.get("id"))
conns = job["push_connections"]
if not isinstance(conns, list):
    sys.exit("push_connections is not an array: %r" % (conns,))
sys.stdout.write(json.dumps(conns, separators=(",", ":")))
'
}

# push_job_has_list reports whether the job object carries the key at all.
push_job_has_list() {
	api_get "/api/v1/jobs/$1" |
		python3 -c 'import json,sys; print("yes" if "push_connections" in json.load(sys.stdin)["job"] else "no")'
}

# push_assert_list <job> <label> reads a JSON document from stdin with
# {"elements":[...], "problems":[...]}? The cases instead use push_verify with
# a Python predicate, so the assertion stays readable at the call site.
push_verify() {
	local job="$1" label="$2" predicate="$3" list
	list="$(push_job_list "$job")"
	if ! LIST="$list" python3 -c "$predicate"; then
		fail "$label: push_connections assertion failed; list: $list"
	fi
	printf '%s' "$list"
}

# push_cli runs one CLI submission against the deployed Server and leaves the
# log path in $CLI_LOG and the job id in $JOB when the process printed one.
push_cli() {
	local target="$1" format="$2"
	shift 2
	CLI_LOG="$TMP_ROOT/cli-$(printf '%s' "$target" | sha256sum | cut -c1-8)-$RANDOM.log"
	set +e
	"$RFFMPEG_BIN/rffmpeg" -i "$MEDIA" -c:v libx264 -preset ultrafast -t 1 \
		-f "$format" "$@" "$target" 2>"$CLI_LOG"
	local rc=$?
	set -e
	JOB="$(job_id_from_log "$CLI_LOG")"
	return $rc
}

# push_expect_completed asserts rc=0, a job id and the completed state.
push_expect_completed() {
	local label="$1" rc="$2"
	[[ $rc -eq 0 ]] || fail "$label: rc=$rc, want 0; see $CLI_LOG"
	[[ -n "$JOB" ]] || fail "$label: no job id in the CLI log"
	[[ "$(job_field "$JOB" status)" == "completed" ]] ||
		fail "$label: job $JOB is $(job_field "$JOB" status), want completed; see $CLI_LOG"
}

# push_expect_failed <label> <rc> <failure-type> asserts the terminal state.
push_expect_failed() {
	local label="$1" rc="$2" wanted="$3"
	[[ $rc -ne 0 ]] || fail "$label: rc=0, want a failure; see $CLI_LOG"
	[[ -n "$JOB" ]] || fail "$label: no job id in the CLI log"
	[[ "$(job_field "$JOB" status)" == "failed" ]] ||
		fail "$label: job $JOB is $(job_field "$JOB" status), want failed; see $CLI_LOG"
	[[ "$(job_field "$JOB" failure_type)" == "$wanted" ]] ||
		fail "$label: failure_type $(job_field "$JOB" failure_type), want $wanted; see $CLI_LOG"
}

# accepts_in <log> counts accepted connections recorded by tcp-counter.
accepts_in() {
	grep -c '^accept ' "$1" 2>/dev/null || true
}

# datagrams_in <bytesfile> prints the byte count a udp-counter recorded. A
# missing file means the counter never produced a receive record, which is not
# the same fact as zero traffic and must not be read as one.
datagrams_in() {
	local file="$1"
	[[ -f "$file" ]] || fail "udp counter file $file is missing; no receive record exists"
	stat -c %s "$file"
}