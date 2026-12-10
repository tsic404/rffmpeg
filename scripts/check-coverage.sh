#!/usr/bin/env bash
# Frozen unit-test statement coverage gate for the whole module.
#
# Measurement (the only supported one):
#   go test -count=1 -coverpkg=./... -coverprofile=coverage.out ./...
#   go tool cover -func=coverage.out | tail -1
#
# -coverpkg=./... instruments every package in the module in a single run, so a
# statement exercised by another package's test still counts as covered. The
# per-package form (`go test -coverprofile` without -coverpkg) is not used for
# the gate: each package rewrites the same profile, so its total depends on
# iteration order and is not reproducible.
#
# Exclusion policy — nothing is excluded beyond what the Go toolchain does
# itself; the denominator is therefore never narrowed to reach the floor:
#   * _test.go files are never instrumented by `go test -cover`.
#   * third-party code is outside ./... (module dependencies are not counted).
#   * pkg/ffmpegopts/muxers_gen.go is generated but still counted: it is
#     compiled into the server and fully exercised, so excluding it would only
#     move the denominator by a fraction of a percent.
#   * pkg/server/db/dbtest is test support shipped as a regular package; it is
#     counted as well (the db tests exercise it).
#
# COVERAGE_MIN overrides the floor (percent). CI passes it through so the
# failing path can be reproduced without editing the repository.
set -euo pipefail

floor="${COVERAGE_MIN:-80}"
profile="${COVERAGE_PROFILE:-coverage.out}"

if [ ! -f go.mod ]; then
    echo "check-coverage: run from the repository root" >&2
    exit 2
fi

go test -count=1 -coverpkg=./... -coverprofile="$profile" ./...

# Full per-function report, as the frozen `go tool cover -func` output.
go tool cover -func="$profile"

# The merged profile repeats a block once per test binary that instruments it.
# Deduplicate by block location and treat any covered occurrence as covered, so
# the numerator and denominator match `go tool cover -func`'s total.
read -r covered total pct <<<"$(awk '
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
        printf "%d %d %.2f\n", c, t, (t ? 100 * c / t : 0)
    }
' "$profile")"

echo
echo "frozen unit-test statement coverage: ${covered}/${total} statements = ${pct}% (floor ${floor}%)"

if awk -v c="$pct" -v f="$floor" 'BEGIN { exit !(c + 0 >= f + 0) }'; then
    exit 0
fi

echo "check-coverage: ${pct}% is below the ${floor}% floor for the whole module" >&2
exit 1
