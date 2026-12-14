#!/usr/bin/env bash
# Serial tests change process-wide settings. Run them alongside the slower
# parallel tests in separate processes, with the same package set in each.
set -euo pipefail

storage='^Test(Memory|Install$)'
network='^Test(Log|Lease|Discovery|Probe|Presence|BrokerWaitsAfterAFailure|JoinStatus$|Up$|Move$)'
skills='^TestSkills'
skip="$storage|$network|$skills"
args=(-count=1 -parallel 8)

# On Windows the skills tests have their own runner.
case "$1" in
  all) storage="$storage|$skills" ;;
  om) args+=(-v -timeout 20m) ;;
  skills) go test "${args[@]}" -v -timeout 20m -run "$skills" ./...; exit ;;
  *) echo "usage: $0 all|om|skills" >&2; exit 2 ;;
esac

go test "${args[@]}" -run "$storage" ./... &
storage_pid=$!
go test "${args[@]}" -run "$network" ./... &
network_pid=$!

# The complement includes every new test. Collect all three results even on failure.
failed=0
go test "${args[@]}" -skip "$skip" ./... || failed=1
wait "$storage_pid" || failed=1
wait "$network_pid" || failed=1
exit "$failed"
