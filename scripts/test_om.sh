#!/usr/bin/env bash
# Serial tests change process-wide settings. Run them alongside the slower
# parallel tests in separate processes, with the same package set in each.
set -euo pipefail

skills='^TestSkills'
args=(-count=1 -parallel 8)

# Windows has separate runners for the expensive memory/log and timed skills tests.
if [[ $1 != all ]]; then
  memory='^Test(Memory|Log)'
  case "$1" in
    om) filter=(-skip "$memory|$skills") ;;
    memory) filter=(-run "$memory") ;;
    skills) filter=(-run "$skills") ;;
    *) echo "usage: $0 all|om|memory|skills" >&2; exit 2 ;;
  esac
  go test "${args[@]}" -v -timeout 20m "${filter[@]}" ./...
  exit
fi

timed='^TestSkills(DailyPass|SignedRequestsAreLimited)$'
storage="^Test(Memory|Install$)|$skills"
network='^Test(Log|Lease|Discovery|Probe|Presence|BrokerWaitsAfterAFailure|JoinStatus$|Up$|Move$)'
skip="$storage|$network"

go test "${args[@]}" -run "$storage" -skip "$timed" ./... &
storage_pid=$!
go test "${args[@]}" -run "$network" ./... &
network_pid=$!

# The complement includes every new test. Collect all three results even on failure.
failed=0
go test "${args[@]}" -skip "$skip" ./... || failed=1
wait "$storage_pid" || failed=1
wait "$network_pid" || failed=1

# These tests time arrivals at the server. Keep other groups off the runner while they run.
go test "${args[@]}" -run "$timed" ./... || failed=1
exit "$failed"
