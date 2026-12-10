#!/usr/bin/env bash
# Frozen coverage gate: isolated unit tests only, whole-module denominator.
#
# Measurement:
#   go test -count=1 -skip <unit-profile exclusions> \
#       -coverpkg=./... -coverprofile=coverage.out ./...
#   go tool cover -func=coverage.out
#
# Unit profile
#   * Tests listed in scripts/unit-profile-skip.txt are not executed. That
#     file names every case that needs the real ffmpeg/ffprobe, real media,
#     host hardware, sudo/loop devices or compiled helper binaries, plus
#     why it is integration evidence rather than a unit test. The list is
#     verified against `go test -list` before the run, so a rename fails
#     the gate instead of silently widening the profile.
#   * ffmpeg and ffprobe are replaced by always-failing stubs on PATH that
#     log every invocation. The run never executes a real media tool, and any
#     test that still reaches the default stub fails the gate even when the
#     test itself passes: a stub hit means the case belongs in the skip list
#     or needs its own fixture.
#   * RFFMPEG_UNIT_PROFILE=1 tells package test harnesses that the isolated
#     profile is active (pkg/worker installs a fixed ffprobe for input
#     duration probes).
#   * Nothing is removed from the denominator: one -coverpkg=./... run
#     instruments every package in the module. Skipped tests only lose
#     hits; their production statements stay in the total.
#
# Gate
#   Compared on raw statement counts, never on the rounded percentage:
#   pass iff covered*100 >= floor*total. COVERAGE_MIN sets the floor
#   (default 80). `--compare COVERED TOTAL` applies the same comparison to
#   synthetic counts; it is the harness for the exactly-80 and
#   rounds-to-80.00-but-below boundary evidence.
#
# The profile path is fixed at coverage.out so the HTML report always
# renders the run that was just gated. GO selects the Go command.
set -euo pipefail

profile=coverage.out
go_cmd="${GO:-go}"
floor="${COVERAGE_MIN:-80}"

die() {
    echo "check-coverage: $*" >&2
    exit 2
}

valid_floor() {
    [[ "$floor" =~ ^[0-9]+([.][0-9]+)?$ ]]
}

# compare_floor COVERED TOTAL prints the report and exits 0 only when the
# raw fraction meets the floor.
compare_floor() {
    local covered=$1 total=$2 pct
    [[ "$covered" =~ ^[0-9]+$ ]] || die "--compare covered must be an integer, got '$covered'"
    [[ "$total" =~ ^[0-9]+$ ]] || die "--compare total must be an integer, got '$total'"
    [ "$total" -gt 0 ] || die "--compare total must be positive"
    pct=$(awk -v c="$covered" -v t="$total" 'BEGIN { printf "%.2f", 100 * c / t }')
    echo "frozen unit-test statement coverage: ${covered}/${total} statements = ${pct}% (floor ${floor}%)"
    if awk -v c="$covered" -v t="$total" -v f="$floor" \
        'BEGIN { exit !((c + 0) * 100 >= (f + 0) * (t + 0)) }'; then
        exit 0
    fi
    echo "check-coverage: ${pct}% is below the ${floor}% floor (${covered}*100 < ${floor}*${total})" >&2
    exit 1
}

valid_floor || die "COVERAGE_MIN='$floor' is not a number"

if [ "${1:-}" = "--compare" ]; then
    [ $# -eq 3 ] || die "usage: $0 --compare COVERED TOTAL"
    compare_floor "$2" "$3"
fi

if [ ! -f go.mod ]; then
    die "run from the repository root"
fi

skip_file=scripts/unit-profile-skip.txt
if [ ! -f "$skip_file" ]; then
    die "missing $skip_file"
fi

skip_names=()
while IFS= read -r name; do
    skip_names+=("$name")
done < <(grep -vE '^[[:space:]]*(#|$)' "$skip_file")
[ "${#skip_names[@]}" -gt 0 ] || die "$skip_file has no test names"

listed=$("$go_cmd" test -list '^Test' ./... 2>/dev/null | grep -E '^Test' | sort -u) ||
    die "'$go_cmd test -list' failed"
missing=()
for name in "${skip_names[@]}"; do
    grep -Fqx -- "$name" <<<"$listed" || missing+=("$name")
done
if [ "${#missing[@]}" -gt 0 ]; then
    die "unit-profile skip names not found (renamed or removed?): ${missing[*]}"
fi

skip_regex=$(IFS='|'; echo "${skip_names[*]}")

poison_dir=$(mktemp -d)
hits_file=$(mktemp)
trap 'rm -rf "$poison_dir" "$hits_file"' EXIT
for tool in ffmpeg ffprobe; do
    cat >"$poison_dir/$tool" <<EOF
#!/bin/sh
printf '%s %s\n' "$tool" "\$*" >> "$hits_file"
exit 97
EOF
    chmod +x "$poison_dir/$tool"
done

PATH="$poison_dir:$PATH" RFFMPEG_UNIT_PROFILE=1 \
    "$go_cmd" test -count=1 -skip "^(${skip_regex})$" \
        -coverpkg=./... -coverprofile="$profile" ./...

if [ -s "$hits_file" ]; then
    echo "check-coverage: unit tests reached the default ffmpeg/ffprobe stub:" >&2
    cat "$hits_file" >&2
    echo "check-coverage: add the case to $skip_file or give it its own fixture" >&2
    exit 2
fi

"$go_cmd" tool cover -func="$profile"

# The merged profile repeats a block once per test binary that instruments
# it. Deduplicate by block location and treat any covered occurrence as
# covered, so the numerator and denominator match `go tool cover -func`.
read -r covered total <<<"$(awk '
    NR == 1 { next }                    # mode: set
    {
        if (!seen[$1]++) {
            order[++n] = $1
            stmt[$1] = $2
            hit[$1] = ($3 + 0 > 0)
        } else if ($3 + 0 > 0) {
            hit[$1] = 1
        }
    }
    END {
        for (i = 1; i <= n; i++) {
            t += stmt[order[i]]
            if (hit[order[i]]) c += stmt[order[i]]
        }
        printf "%d %d\n", c, t
    }
' "$profile")"

compare_floor "$covered" "$total"
