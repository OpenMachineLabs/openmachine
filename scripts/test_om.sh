#!/usr/bin/env bash
# Serial tests change process-wide settings. Run independent groups in separate
# processes, with the same package set in each.
set -euo pipefail

skills='^TestSkills'
memory='^Test(Memory|Log)'
network='^Test(Lease|Discovery|Probe|Presence|BrokerWaitsAfterAFailure|JoinStatus$|Up$|Move$)'
args=(-count=1 -parallel 8)

if [[ $1 == all ]]; then
  first="^Test(Memory|Install$)|$skills"
  network="^TestLog|$network"
  # These tests time arrivals at the server. Keep other groups off the runner.
  alone='^TestSkills(DailyPass|SendRule|SignedRequestsAreLimited)$'
  skip="$first|$network"
else
  args+=(-v -timeout 20m)
  case "$1" in
    memory) go test "${args[@]}" -run "$memory" ./...; exit ;;
    skills) go test "${args[@]}" -run "$skills" ./...; exit ;;
    om)
      # Run SSH sessions and daemon startup checks alongside the loopback tests.
      # Wait for all three groups before changing the account proxy or power policy.
      first='^Test(WindowsSessions|Sessions|Install|DaemonLog|DialHoldsATeamSession)$'
      network="$network|^TestDesktopRequests$"
      alone='^Test(OwnProxy|SessionProxy$|KeepOnline)'
      skip="$first|$network|$alone|$memory|$skills"
      ;;
    *) echo "usage: $0 all|om|memory|skills" >&2; exit 2 ;;
  esac
fi

go test "${args[@]}" -run "$first" -skip "$alone" ./... &
first_pid=$!
go test "${args[@]}" -run "$network" ./... &
network_pid=$!

# The complement includes every new test. Collect every result even on failure.
failed=0
go test "${args[@]}" -skip "$skip" ./... || failed=1
wait "$first_pid" || failed=1
wait "$network_pid" || failed=1
go test "${args[@]}" -run "$alone" ./... || failed=1
exit "$failed"
