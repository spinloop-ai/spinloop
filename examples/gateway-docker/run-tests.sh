#!/usr/bin/env bash
#
# Drives the dockerised gateway stack and asserts the behaviours the gateway
# promises: a model is listed once running, a cold request wakes a node and
# streams a reply, the engine key is injected and never reaches the caller, a
# wrong token is 401, and wake: off refuses. This is both the CI integration
# test and something a maintainer can run locally — there is no CI-only path
# that can drift from what you run by hand.
#
# Usage: ./run-tests.sh [--keep]
#   --keep  leave the stack running afterwards, to poke at it yourself

set -euo pipefail

HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
readonly HERE
REPO_ROOT="$(cd "${HERE}/../.." && pwd)"
readonly REPO_ROOT
# Where the built binary lands; the stack is driven by the spinloop built from
# this working tree, so the test covers this commit.
readonly SPINLOOP_BIN="${HERE}/.spinloop-test-bin"
readonly READY_TIMEOUT_SECS=90
readonly GATEWAY_URL=http://127.0.0.1:4000
readonly GATEWAY_COLD_URL=http://127.0.0.1:4001
readonly COMPLETION_BODY='{"model":"fake-model","messages":[{"role":"user","content":"hi"}]}'

keep_stack=0
failures=0

#######################################
# Report a passing assertion.
# Arguments:
#   Description of what passed.
# Outputs:
#   Writes the result to stdout.
#######################################
pass() {
  echo "  ok   - $1"
}

#######################################
# Report a failing assertion and record it, without aborting the run — one
# failure should not hide the rest.
# Globals:
#   failures
# Arguments:
#   Description, expected, actual.
# Outputs:
#   Writes the failure to stderr.
#######################################
fail() {
  echo "  FAIL - $1" >&2
  echo "         expected: $2" >&2
  echo "         actual:   $3" >&2
  failures=$((failures + 1))
}

#######################################
# Assert that a string contains a substring.
# Arguments:
#   Description, haystack, needle.
#######################################
assert_contains() {
  local description="$1" haystack="$2" needle="$3"
  if [[ "${haystack}" == *"${needle}"* ]]; then
    pass "${description}"
  else
    fail "${description}" "to contain '${needle}'" "${haystack}"
  fi
}

#######################################
# Assert that a string does not contain a substring.
# Arguments:
#   Description, haystack, needle.
#######################################
assert_not_contains() {
  local description="$1" haystack="$2" needle="$3"
  if [[ "${haystack}" != *"${needle}"* ]]; then
    pass "${description}"
  else
    fail "${description}" "not to contain '${needle}'" "${haystack}"
  fi
}

#######################################
# Assert an exact string equality.
# Arguments:
#   Description, actual, expected.
#######################################
assert_equals() {
  local description="$1" actual="$2" expected="$3"
  if [[ "${actual}" == "${expected}" ]]; then
    pass "${description}"
  else
    fail "${description}" "${expected}" "${actual}"
  fi
}

#######################################
# Run a docker compose command, showing its output only when it fails. These
# commands are noisy on success and the test's own output is the point, but a
# silent failure is worse than noise: a `compose up` that cannot pull leaves
# nothing behind but "Tearing down..." and an exit code.
# Globals:
#   HERE
# Arguments:
#   Arguments to pass to docker compose.
# Returns:
#   The command's exit status.
#######################################
compose() {
  local out rc=0
  out="$(docker compose -f "${HERE}/compose.yaml" "$@" 2>&1)" || rc=$?
  if (( rc != 0 )); then
    echo "Error: docker compose $* failed (exit ${rc}):" >&2
    echo "${out}" >&2
  fi
  return "${rc}"
}

#######################################
# The container state for one service, or "" when docker cannot say.
# Globals:
#   HERE
# Arguments:
#   Service name.
# Outputs:
#   Writes the state to stdout.
#######################################
container_state() {
  docker compose -f "${HERE}/compose.yaml" ps --format '{{.State}}' "$1" 2>/dev/null
}

#######################################
# Dump what the containers are doing, for a wait that timed out.
# Globals:
#   HERE
# Outputs:
#   Writes container state and recent logs to stderr.
#######################################
diagnose_fleet() {
  docker compose -f "${HERE}/compose.yaml" ps >&2 2>&1 || true
  docker compose -f "${HERE}/compose.yaml" logs --tail 20 >&2 2>&1 || true
}

#######################################
# Run `spinloop fleet` against the example's fleet.yaml.
# Globals:
#   SPINLOOP_BIN, HERE
# Arguments:
#   Arguments to pass to `spinloop fleet`.
# Outputs:
#   The command's stdout; stderr is discarded so assertions read cleanly.
#######################################
fleet() {
  "${SPINLOOP_BIN}" fleet "$@" --fleet "${HERE}/fleet.yaml" 2>/dev/null
}

#######################################
# `spinloop status` against this example's fleet file. status is a top-level
# verb rather than a fleet subcommand, so it needs its own wrapper.
# Globals:
#   SPINLOOP_BIN, HERE
# Outputs:
#   The command's stdout; stderr is discarded so assertions read cleanly.
#######################################
status() {
  "${SPINLOOP_BIN}" status "$@" --fleet "${HERE}/fleet.yaml" 2>/dev/null
}

#######################################
# `spinloop metrics` against this example's fleet file. metrics is a top-level
# verb rather than a fleet subcommand, so it needs its own wrapper.
# Globals:
#   SPINLOOP_BIN, HERE
# Arguments:
#   Arguments to pass to `spinloop metrics`.
# Outputs:
#   The command's stdout; stderr is discarded so assertions read cleanly.
#######################################
metrics() {
  "${SPINLOOP_BIN}" metrics "$@" --fleet "${HERE}/fleet.yaml" 2>/dev/null
}

#######################################
# `spinloop logs` against this example's fleet file, for the same reason.
# Globals:
#   SPINLOOP_BIN, HERE
# Arguments:
#   Arguments to pass to `spinloop logs`.
# Outputs:
#   The command's stdout; stderr is discarded so assertions read cleanly.
#######################################
logs() {
  "${SPINLOOP_BIN}" logs "$@" --fleet "${HERE}/fleet.yaml" 2>/dev/null
}

#######################################
# As fleet(), but merging stderr — for assertions about error messages.
# Globals:
#   SPINLOOP_BIN, HERE
#######################################
fleet_with_stderr() {
  "${SPINLOOP_BIN}" fleet "$@" --fleet "${HERE}/fleet.yaml" 2>&1
}

#######################################
# The state column for one node, or "" when the node is absent.
# Arguments:
#   Node name.
#######################################
# Print the current daemon instance ID for a node. Prefer a running instance;
# after a stop, use the latest instance so the assertion can inspect it explicitly.
instance_id() {
  local name="$1" port token body running
  case "${name}" in
    node-a) port=14242; token="${NODE_A_TOKEN}" ;;
    node-b) port=14243; token="${NODE_B_TOKEN}" ;;
    *) return 1 ;;
  esac
  body="$(curl -fsS -H "Authorization: Bearer ${token}" \
    "http://127.0.0.1:${port}/v1/engines" 2>/dev/null || true)"
  running="$(grep -o '"instanceId":"[^"]*","state":"running"' <<<"${body}" | head -1 | cut -d'"' -f4)"
  if [[ -n "${running}" ]]; then
    printf '%s\n' "${running}"
    return 0
  fi
  grep -o '"instanceId":"[^"]*"' <<<"${body}" | tail -1 | cut -d'"' -f4
}

node_state() {
  local name="$1" id
  id="$(instance_id "${name}")"
  if [[ -n "${id}" ]]; then
    status --instance-id "${id}" | awk -v n="${name}" '$1 == n {print $2}'
    return
  fi
  status | awk -v n="${name}" '$1 == n {print $2}'
}

#######################################
# A gateway container's logs, for assertions about what it did. Defaults to
# the waking gateway; pass the cold service's name to read the wake: off one.
# Globals:
#   HERE
#######################################
gateway_logs() {
  docker compose -f "${HERE}/compose.yaml" logs --no-color "${1:-gateway}" 2>/dev/null || true
}

#######################################
# The process list inside node-a.
# Globals:
#   HERE
#######################################
node_a_processes() {
  docker compose -f "${HERE}/compose.yaml" exec -T node-a ps ax 2>/dev/null || true
}

#######################################
# GET a gateway path with the gateway's token.
# Globals:
#   GATEWAY_URL, GATEWAY_TOKEN
# Arguments:
#   Port (4000 or 4001), path.
#######################################
gateway_get() {
  local port="$1" path="$2"
  curl -fsS -H "Authorization: Bearer ${GATEWAY_TOKEN}" \
    "http://127.0.0.1:${port}${path}" 2>/dev/null || true
}

#######################################
# POST a completion body at a gateway. Returns the body; a non-2xx makes the
# function fail, which is what the positive-path assertions want.
# Globals:
#   GATEWAY_TOKEN
# Arguments:
#   Port, path, body, extra curl arguments (e.g. a header dump file flag).
#######################################
gateway_post() {
  local port="$1" path="$2" body="$3"
  shift 3
  curl -fsS -X POST -H "Authorization: Bearer ${GATEWAY_TOKEN}" \
    -H "Content-Type: application/json" -d "${body}" \
    "http://127.0.0.1:${port}${path}" "$@" 2>/dev/null || true
}

#######################################
# Wait until both node daemons answer, so assertions do not race the
# containers' startup.
# Globals:
#   READY_TIMEOUT_SECS
# Returns:
#   0 once both nodes report a state, 1 on timeout.
#######################################
wait_for_fleet() {
  local deadline=$((SECONDS + READY_TIMEOUT_SECS))
  while (( SECONDS < deadline )); do
    # Read the table into a variable rather than piping it: under `pipefail`
    # a `grep -q` that matches and exits first can leave the pipeline
    # reporting the writer's SIGPIPE, which reads here as "nothing
    # unreachable" — the opposite of what was found.
    if [[ "$(status)" != *unreachable* ]]; then
      return 0
    fi
    sleep 2
  done
  echo "Error: the fleet did not become reachable in ${READY_TIMEOUT_SECS}s" >&2
  status >&2 || true
  diagnose_fleet
  return 1
}

#######################################
# Wait until both gateways answer /health.
# Globals:
#   READY_TIMEOUT_SECS, GATEWAY_TOKEN
#######################################
wait_for_gateways() {
  local deadline=$((SECONDS + READY_TIMEOUT_SECS))
  while (( SECONDS < deadline )); do
    if [[ -n "$(gateway_get 4000 /health)" && -n "$(gateway_get 4001 /health)" ]]; then
      return 0
    fi
    sleep 2
  done
  echo "Error: the gateways did not come up in ${READY_TIMEOUT_SECS}s" >&2
  diagnose_fleet
  return 1
}

#######################################
# Wait for one node to reach a state.
# Arguments:
#   Node name, expected state, timeout in seconds.
# Returns:
#   0 when the state is reached, 1 on timeout.
#######################################
wait_for_state() {
  local name="$1" want="$2" timeout="$3"
  local deadline=$((SECONDS + timeout))
  while (( SECONDS < deadline )); do
    if [[ "$(node_state "${name}")" == "${want}" ]]; then
      return 0
    fi
    sleep 1
  done
  return 1
}

#######################################
# Tear the stack down unless --keep was given. Registered as an EXIT trap so a
# failure part-way through still cleans up.
# Globals:
#   keep_stack, HERE
#######################################
cleanup() {
  if (( keep_stack )); then
    echo
    echo "Stack left running (--keep). Try:"
    echo "  cd ${HERE} && set -a && . ./.env && set +a"
    echo "  curl -H 'Authorization: Bearer \$GATEWAY_TOKEN' http://127.0.0.1:4000/v1/models"
    echo "Tear down with: docker compose -f ${HERE}/compose.yaml down -v"
    return
  fi
  echo
  echo "Tearing down..."
  docker compose -f "${HERE}/compose.yaml" down -v >/dev/null 2>&1 || true
  rm -f "${SPINLOOP_BIN}"
}

#######################################
# Assert the gateway announces what it is serving when it starts: which
# fleet file, which port, whether it demands a token and whether it wakes —
# so a log reader can tell two gateways of one binary apart.
#######################################
test_gateway_announces_startup() {
  echo "The gateway announces its startup"
  local logs
  logs="$(gateway_logs)"
  assert_contains "the waking gateway logged its start" "${logs}" "msg=starting"
  assert_contains "it named its fleet file" "${logs}" "fleet=/opt/gw/fleet.yaml"
  assert_contains "it named its auth" "${logs}" "auth=token"
  assert_contains "it says it wakes" "${logs}" "wake=true"
  assert_contains "it counted its nodes" "${logs}" "nodes=2"
  local cold
  cold="$(gateway_logs gateway-cold)"
  assert_contains "the wake: off gateway says it will not wake" "${cold}" "wake=false"
  assert_contains "and names its own file" "${cold}" "fleet=/opt/gw/fleet-cold.yaml"
}

#######################################
# Assert the gateway's own door: its token in, 401 out, and a 404 that names
# what it serves.
#######################################
test_gateway_auth() {
  echo "The gateway's own door"
  local ok
  ok="$(gateway_get 4000 /health)"
  assert_contains "health answers with the token" "${ok}" '"ok":true'
  assert_equals "no token is 401" \
    "$(curl -s -o /dev/null -w '%{http_code}' "${GATEWAY_URL}/health")" "401"
  assert_equals "a wrong token is 401" \
    "$(curl -s -o /dev/null -w '%{http_code}' -H 'Authorization: Bearer not-the-token' "${GATEWAY_URL}/health")" "401"

  local out
  out="$(curl -s -w '\n%{http_code}' -H "Authorization: Bearer ${GATEWAY_TOKEN}" \
    "${GATEWAY_URL}/v1/nope" 2>/dev/null || true)"
  assert_contains "an unknown path names the paths served" "${out}" "the gateway serves"
  assert_contains "it names /v1/models" "${out}" "/v1/models"
  assert_contains "and it is a 404" "${out}" "404"
}

#######################################
# Assert a cold fleet lists what a wake can start, and the wake: off gateway
# lists nothing — it decides whether to start, and nothing is running.
#######################################
test_cold_listing() {
  echo "A cold fleet lists what a wake can start"
  local models cold
  models="$(gateway_get 4000 /v1/models)"
  assert_contains "the waking gateway lists the source's served name" \
    "${models}" '"id":"fake-model"'
  cold="$(gateway_get 4001 /v1/models)"
  assert_contains "the wake: off gateway lists nothing, since nothing runs" \
    "${cold}" '"data":[]'
}

#######################################
# Assert the wake: off gateway refuses a cold request, names the node and the
# command that would start it, and starts nothing.
#######################################
test_wake_off_refuses_cold() {
  echo "wake: off refuses a cold request"
  local out
  out="$(curl -s -w '\n%{http_code}' -X POST \
    -H "Authorization: Bearer ${GATEWAY_TOKEN}" \
    -H "Content-Type: application/json" -d "${COMPLETION_BODY}" \
    "${GATEWAY_COLD_URL}/v1/chat/completions" 2>/dev/null || true)"
  assert_contains "nothing is serving, so the request fails" "${out}" "503"
  assert_contains "the failure names the policy" "${out}" "wake is off"
  assert_contains "it names the node and the start command" \
    "${out}" "spinloop fleet start node-a"
  assert_equals "and node-a was not started" "$(node_state node-a)" "idle"
  assert_equals "nor was node-b" "$(node_state node-b)" "idle"

  # The refusal is not silent: the cold gateway logged one Warn line naming
  # the status and the model it could not serve, and no part of the body.
  local logs
  logs="$(gateway_logs gateway-cold)"
  assert_contains "the cold gateway logged the refusal" "${logs}" "msg=refused"
  assert_contains "it named the 503" "${logs}" "status=503"
  assert_contains "it named the wanted model" "${logs}" "model=fake-model"
  assert_contains "and the body's size" "${logs}" "bytes="
  if printf '%s' "${logs}" | grep -q '"content":"hi"'; then
    fail "the refusal line carries no part of the request body" "no body" "body present"
  else
    pass "the refusal line carries no part of the request body"
  fi
}

#######################################
# Assert the command the refusal names actually starts the node.
#######################################
test_suggested_start_works() {
  echo "The command the refusal names starts the node"
  fleet start node-a >/dev/null
  if wait_for_state node-a running 30; then
    pass "fleet start node-a brings it up"
  else
    fail "fleet start node-a brings it up" "running" "$(node_state node-a)"
  fi
  assert_contains "status shows what it serves" \
    "$(status --instance-id "$(instance_id node-a)")" "fake-model"
}

#######################################
# Assert wake: off still routes to what is already running: it decides
# whether to start, not whether to answer.
#######################################
test_wake_off_routes_running() {
  echo "wake: off still routes what is already running"
  # The cold gateway's last reading is from before the start; let it go stale
  # rather than race the two-second cache.
  sleep 3
  local out
  out="$(gateway_post 4001 /v1/chat/completions "${COMPLETION_BODY}")"
  assert_contains "the running node answers through the cold gateway" \
    "${out}" "Hello from the fake engine"
}

#######################################
# Assert the model list is what the fleet is running.
#######################################
test_models_listing() {
  echo "The model list is what the fleet is running"
  local models
  models="$(gateway_get 4000 /v1/models)"
  assert_contains "the gateway lists the served name" "${models}" '"id":"fake-model"'
}

#######################################
# Assert a running node answers through the waking gateway, and the gateway
# logged the route with its node and its wake state.
#######################################
test_gateway_serves_running_node() {
  echo "A running node answers through the gateway"
  local out
  out="$(gateway_post 4000 /v1/chat/completions "${COMPLETION_BODY}")"
  assert_contains "the reply is the engine's" "${out}" "Hello from the fake engine"

  local logs
  logs="$(gateway_logs)"
  assert_contains "the gateway logged the route" "${logs}" "msg=routed"
  assert_contains "it named the node" "${logs}" "node=node-a"
  assert_contains "it knew the node was already running" "${logs}" "woken=false"
}

#######################################
# Assert the engine key is injected and never reaches the caller: the engine
# is gated (a direct call without the key is refused, with it answered), the
# key arrived as a file path, and no reply, log or process list carries it.
#######################################
test_engine_key_gating() {
  echo "The engine key is injected, and never reaches the caller"
  local url="http://127.0.0.1:18080/v1/chat/completions"
  assert_equals "a direct call with no key is refused" \
    "$(curl -s -o /dev/null -w '%{http_code}' -X POST -H 'Content-Type: application/json' \
       -d "${COMPLETION_BODY}" "${url}")" "401"
  assert_equals "a direct call with a wrong key is refused" \
    "$(curl -s -o /dev/null -w '%{http_code}' -X POST \
       -H "Authorization: Bearer not-the-key" -H 'Content-Type: application/json' \
       -d "${COMPLETION_BODY}" "${url}")" "401"
  local reply
  reply="$(curl -fsS -X POST -H "Authorization: Bearer ${NODE_A_ENGINE_KEY}" \
    -H 'Content-Type: application/json' -d "${COMPLETION_BODY}" "${url}" 2>/dev/null || true)"
  assert_contains "the node's own key opens it" "${reply}" "Hello from the fake engine"

  local status id
  id="$(instance_id node-a)"
  status="$(curl -fsS -H "Authorization: Bearer ${NODE_A_TOKEN}" \
    "http://127.0.0.1:14242/v1/engines/${id}" 2>/dev/null || true)"
  assert_contains "the node reports its engine needs a key" "${status}" '"requiresKey":true'
  assert_not_contains "the node never discloses the key" "${status}" "${NODE_A_ENGINE_KEY}"

  local enginelog
  enginelog="$(logs --node node-a --instance-id "${id}" --limit 50 2>/dev/null || true)"
  assert_contains "the engine was gated by file" "${enginelog}" "--api-key-file"
  assert_not_contains "the key itself never reaches the command line" \
    "${enginelog}" "${NODE_A_ENGINE_KEY}"
  assert_not_contains "the key is not in the node's process list" \
    "$(node_a_processes)" "${NODE_A_ENGINE_KEY}"

  local via_gateway
  via_gateway="$(gateway_post 4000 /v1/chat/completions "${COMPLETION_BODY}")"
  assert_not_contains "the key never appears in a reply through the gateway" \
    "${via_gateway}" "${NODE_A_ENGINE_KEY}"
}

#######################################
# Assert a cold request to the waking gateway starts a node and the streamed
# reply passes through in the server-sent-events shape.
#######################################
test_cold_request_wakes_and_streams() {
  echo "A cold request wakes a node and streams a reply"
  fleet stop node-a >/dev/null
  wait_for_state node-a stopped 30 || true
  # Let the gateway's reading of the fleet go stale, so the request below
  # sees the stop rather than a two-second-old reading of a running node.
  sleep 3

  local headers="${HERE}/.stream-headers"
  local out
  out="$(gateway_post 4000 /v1/chat/completions \
    '{"model":"fake-model","stream":true,"messages":[{"role":"user","content":"hi"}]}' \
    -D "${headers}" || true)"
  assert_contains "a streamed reply is server-sent-events" \
    "$(cat "${headers}" 2>/dev/null)" "text/event-stream"
  assert_contains "the chunks pass through" "${out}" "Hello from the fake engine"
  assert_contains "the stream ends" "${out}" "data: [DONE]"
  rm -f "${headers}"

  if wait_for_state node-a running 60; then
    pass "the request left the node it woke running"
  else
    fail "the request left the node it woke running" "running" "$(node_state node-a)"
  fi
  assert_contains "the gateway logged the wake" \
    "$(gateway_logs)" "Waking node-a to serve fake-model"
  # The lifecycle lines beside the request's: the wake accounting itself,
  # the stop marked as it was noticed, and the request's own line carrying
  # the streamed reply's size.
  local logs
  logs="$(gateway_logs)"
  assert_contains "the wake accounts itself on its own line" \
    "${logs}" "msg=woke node=node-a model=fake-model"
  assert_contains "the node losing its engine was marked as a change" \
    "${logs}" "msg=topology node=node-a"
  assert_contains "the routed line carries the streamed reply's size" \
    "${logs}" "resp_bytes="
  if grep 'msg=woke' <<<"${logs}" | grep -q 'waited=0s'; then
    fail "the wake's line names a non-zero wait" "waited>0" \
      "$(grep 'msg=woke' <<<"${logs}")"
  else
    pass "the wake's line names a non-zero wait"
  fi
}

#######################################
# Assert `spinloop code` against the client's Spinloop points the agent at the
# fleet file's gateway — the section's address, the section's token variable —
# and writes the harness config for it.
# Globals:
#   HERE, SPINLOOP_BIN, GATEWAY_TOKEN
#######################################
test_launch_points_agent_at_gateway() {
  echo "A launch points the agent at the fleet's gateway"
  local sandbox="${HERE}/.launch-sandbox"
  rm -rf "${sandbox}"
  mkdir -p "${sandbox}/bin" "${sandbox}/home"
  cat > "${sandbox}/bin/opencode" <<'STUB'
#!/usr/bin/env bash
echo "HARNESS base_url=${OPENAI_BASE_URL:-<unset>} key=${OPENAI_API_KEY:-<unset>}"
STUB
  chmod +x "${sandbox}/bin/opencode"

  # The Spinloop is named explicitly, so the fleet is named explicitly too: a
  # launch picks up a directory's fleet.yaml only for a Spinloop it was not
  # told the path of. Its gateway section is where the agent goes.
  local launch
  launch="$(PATH="${sandbox}/bin:${PATH}" HOME="${sandbox}/home" \
    XDG_CONFIG_HOME="${sandbox}/home/.config" \
    OPENAI_BASE_URL="" \
    OPENAI_API_KEY="" \
    "${SPINLOOP_BIN}" code -O=client/Spinloop --fleet fleet.yaml -H opencode 2>&1 || true)"
  assert_contains "the agent is pointed at the gateway with its prefix" \
    "${launch}" "base_url=http://127.0.0.1:4000/v1"
  assert_contains "the agent is given the gateway's token as its key" \
    "${launch}" "key=${GATEWAY_TOKEN}"
  local config="${sandbox}/home/.config/opencode/opencode.json"
  if [[ -f "${config}" ]]; then
    pass "the harness config was written"
    assert_contains "and it carries the gateway's address" \
      "$(cat "${config}")" "127.0.0.1:4000"
  else
    fail "the harness config was written" "${config}" "missing"
  fi
  rm -rf "${sandbox}"
}

#######################################
# Assert a launch that cannot authenticate the gateway fails before the agent
# is started and before anything is written, naming the variable the fleet
# file's gateway section holds.
# Globals:
#   HERE, SPINLOOP_BIN
#######################################
test_launch_fails_without_token() {
  echo "A launch without the gateway's token fails, naming the variable"
  local sandbox="${HERE}/.launch-sandbox"
  rm -rf "${sandbox}"
  mkdir -p "${sandbox}/bin" "${sandbox}/home"
  cat > "${sandbox}/bin/opencode" <<'STUB'
#!/usr/bin/env bash
echo "HARNESS base_url=${OPENAI_BASE_URL:-<unset>} key=${OPENAI_API_KEY:-<unset>}"
STUB
  chmod +x "${sandbox}/bin/opencode"

  local launch
  launch="$(PATH="${sandbox}/bin:${PATH}" HOME="${sandbox}/home" \
    XDG_CONFIG_HOME="${sandbox}/home/.config" \
    OPENAI_BASE_URL="" \
    GATEWAY_TOKEN="" \
    "${SPINLOOP_BIN}" code -O=client/Spinloop --fleet fleet.yaml -H opencode 2>&1 || true)"
  assert_contains "the failure names the variable to set" "${launch}" "GATEWAY_TOKEN"
  assert_not_contains "the agent was not started" "${launch}" "HARNESS"
  if [[ ! -f "${sandbox}/home/.config/opencode/opencode.json" ]]; then
    pass "no harness config was written"
  else
    fail "no harness config was written" "no opencode.json" "one was written"
  fi
  rm -rf "${sandbox}"
}

#######################################
# Count one state in the factory's state file: 0 before the file exists.
# Globals:
#   HERE
# Arguments:
#   State (running, done, failed).
#######################################
state_count() {
  local want="$1"
  grep -o "\"state\":[[:space:]]*\"${want}\"" \
    "${HERE}/.orch-sandbox/work.yaml.state.json" 2>/dev/null | wc -l | tr -d ' ' || true
}

#######################################
# Work a small backlog against the stack's gateway with a stub agent: the
# items end done, the run's declared concurrency holds the in-flight count,
# each agent runs against the model it names and in its item's own directory
# with the gateway's token as its key, and the signal ends the run cleanly.
# Globals:
#   HERE, SPINLOOP_BIN, GATEWAY_TOKEN, GATEWAY_URL
#######################################
test_factory_works_the_backlog() {
  echo "The factory works the backlog at the pace it declares"
  local sandbox="${HERE}/.orch-sandbox"
  rm -rf "${sandbox}"
  mkdir -p "${sandbox}/bin" "${sandbox}/home" "${sandbox}/work/a" \
    "${sandbox}/work/b" "${sandbox}/work/c"

  # The agent: record what it was launched with and the key its own config
  # names, then take its time, so two items are in flight at once and a third
  # must wait. It also makes one real call at the gateway, addressed the way
  # its own config tells it: the round trip this run must prove.
  cat > "${sandbox}/bin/opencode" <<'STUB'
#!/usr/bin/env bash
echo "$@" > args.txt
# The key the agent's own config names, read the way opencode reads it: a
# {file:…} reference is the file itself, so the round trip below proves the
# managed token file, not merely the environment.
ref="$(sed -n 's/.*"apiKey"[[:space:]]*:[[:space:]]*"\([^"]*\)".*/\1/p' \
  "${XDG_CONFIG_HOME}/opencode/opencode.json" 2>/dev/null | head -1)"
key="${OPENAI_API_KEY:-<unset>}"
case "${ref}" in
  \{file:\}*}) key="$(cat "${ref:6:${#ref}-7}" 2>/dev/null)" ;;
esac
echo "key=${key}" > key.txt
base="$(sed -n 's/.*"baseURL"[[:space:]]*:[[:space:]]*"\([^"]*\)".*/\1/p' \
  "${XDG_CONFIG_HOME}/opencode/opencode.json" 2>/dev/null | head -1)"
if [ -n "${base}" ] && [ -n "${key}" ] && [ "${key}" != "<unset>" ]; then
  curl -fsS -X POST -H "Authorization: Bearer ${key}" \
    -H 'Content-Type: application/json' \
    -d '{"model":"fake-model","messages":[{"role":"user","content":"hi"}]}' \
    "${base%/}/chat/completions" > reply.txt 2>reply.err
fi
sleep 3
STUB
  chmod +x "${sandbox}/bin/opencode"

  cat > "${sandbox}/work.yaml" <<EOF
- id: a
  instructions: do a
  dir: ${sandbox}/work/a
  model: fake-model
- id: b
  instructions: do b
  dir: ${sandbox}/work/b
  model: fake-model
- id: c
  instructions: do c
  dir: ${sandbox}/work/c
  model: fake-model
EOF

  local out="${sandbox}/factory.out"
  (
    PATH="${sandbox}/bin:${PATH}" \
      HOME="${sandbox}/home" \
      XDG_CONFIG_HOME="${sandbox}/home/.config" \
      OPENAI_API_KEY="${GATEWAY_TOKEN}" \
      "${SPINLOOP_BIN}" factory \
        --gateway "${GATEWAY_URL}" \
        --items "${sandbox}/work.yaml" \
        --harness opencode \
        --concurrency 2 \
        -l \
        > "${out}" 2>&1
  ) &
  local orch_pid=$!

  # Poll the state the factory keeps beside the items file: the in-
  # flight count must never pass the run's declared total, and the run
  # ends with all three items done.
  local max_inflight=0 inflight
  local deadline=$((SECONDS + 90))
  while (( SECONDS < deadline )); do
    inflight="$(state_count running)"
    if (( inflight > max_inflight )); then
      max_inflight="${inflight}"
    fi
    if (( $(state_count done) == 3 )); then
      break
    fi
    sleep 0.2
  done

  assert_contains "the banner names the file and the backlog" \
    "$(cat "${out}")" "in the backlog"
  assert_equals "the items ended done" "$(state_count done)" "3"
  assert_equals "the run's total held the in-flight count" "${max_inflight}" "2"
  assert_contains "the run works each item against the model it names" \
    "$(cat "${out}")" "model=fake-model"
  assert_contains "the dispatch's provider is keyed by the gateway, not the node" \
    "$(cat "${sandbox}/work/b/workspace/args.txt")" "gateway-127-0-0-1-4000/"
  assert_contains "the agent was given the gateway's token as its key" \
    "$(cat "${sandbox}/work/a/workspace/key.txt")" "key=${GATEWAY_TOKEN}"
  assert_contains "the agent's inference reached the gateway, at the address its config named" \
    "$(cat "${sandbox}/work/a/workspace/reply.txt" 2>/dev/null)" "Hello from the fake engine"

  kill -INT "${orch_pid}" 2>/dev/null || true
  local rc=0
  wait "${orch_pid}" || rc=$?
  assert_equals "the signal ends the run cleanly" "${rc}" "0"

  rm -rf "${sandbox}"
}

#######################################
# Serve the work list while the factory works, against the stack's
# gateway with a stub agent: the work list shows the items as they flow, an
# add over the API is worked to done, an abort returns a running item to the
# backlog and the run admits it again, and a remove takes an item with its
# record and its output.
# Globals:
#   HERE, SPINLOOP_BIN, GATEWAY_TOKEN, GATEWAY_URL
#######################################
test_factory_work_list_api() {
  echo "The factory serves the work list while it works"
  local sandbox="${HERE}/.orch-api-sandbox"
  rm -rf "${sandbox}"
  mkdir -p "${sandbox}/bin" "${sandbox}/home" "${sandbox}/work/a" \
    "${sandbox}/work/b" "${sandbox}/work/c"

  # The agent: it records each launch in the item's own directory — outside
  # the workspace scratch, which is disposable by contract and wiped at
  # every attempt — then holds where its instructions say hold, takes its
  # time otherwise.
  cat > "${sandbox}/bin/opencode" <<'STUB'
#!/usr/bin/env bash
echo "$@" >> ../launches.txt
if [[ "$*" == *hold* ]]; then
  sleep 300
fi
sleep 2
STUB
  chmod +x "${sandbox}/bin/opencode"

  cat > "${sandbox}/work.yaml" <<EOF
- id: a
  instructions: do a
  dir: ${sandbox}/work/a
  model: fake-model
EOF

  local out="${sandbox}/factory.out"
  (
    PATH="${sandbox}/bin:${PATH}" \
      HOME="${sandbox}/home" \
      XDG_CONFIG_HOME="${sandbox}/home/.config" \
      OPENAI_API_KEY="${GATEWAY_TOKEN}" \
      "${SPINLOOP_BIN}" factory \
        --gateway "${GATEWAY_URL}" \
        --items "${sandbox}/work.yaml" \
        --harness opencode \
        -l \
        > "${out}" 2>&1
  ) &
  local orch_pid=$!

  # The startup line names the address the work list answers on.
  local addr deadline=$((SECONDS + 30))
  while (( SECONDS < deadline )); do
    addr="$(sed -n 's/^Work list on //p' "${out}" 2>/dev/null | head -1)"
    if [[ -n "${addr}" ]]; then
      break
    fi
    sleep 0.2
  done
  if [[ -z "${addr}" ]]; then
    fail "the startup line names the work list's address" "a 'Work list on' line" "$(cat "${out}")"
    kill -INT "${orch_pid}" 2>/dev/null || true
    wait "${orch_pid}" 2>/dev/null || true
    rm -rf "${sandbox}"
    return
  fi
  local base="http://${addr}"

  # The file's item is worked, and the work list shows it done.
  local list
  deadline=$((SECONDS + 60))
  while (( SECONDS < deadline )); do
    list="$(curl -fsS "${base}/v1/items" 2>/dev/null || true)"
    if [[ "${list}" == *'"id":"a"'* && "${list}" == *'"state":"done"'* ]]; then
      break
    fi
    sleep 0.2
  done
  assert_contains "the work list shows the item the run worked, done" \
    "${list}" '"state":"done"'

  # An add over the API enters the backlog and is worked to done, like any
  # item the run reads from the file.
  local add
  add="$(curl -fsS -X POST -H 'Content-Type: application/json' \
    -d "{\"id\":\"b\",\"instructions\":\"do b\",\"dir\":\"${sandbox}/work/b\",\"model\":\"fake-model\"}" \
    "${base}/v1/items")"
  assert_contains "the add is answered with the item it created" "${add}" '"id":"b"'
  deadline=$((SECONDS + 60))
  while (( SECONDS < deadline )); do
    list="$(curl -fsS "${base}/v1/items" 2>/dev/null || true)"
    if echo "${list}" | grep -q '"id":"b"[^}]*"state":"done"'; then
      break
    fi
    sleep 0.2
  done
  if echo "${list}" | grep -q '"id":"b"[^}]*"state":"done"'; then
    pass "the added item is worked to done"
  else
    fail "the added item is worked to done" '"id":"b" ... "state":"done"' "${list}"
  fi

  # An item the agent holds: it goes running, and stays there.
  add="$(curl -fsS -X POST -H 'Content-Type: application/json' \
    -d "{\"id\":\"c\",\"instructions\":\"hold the line\",\"dir\":\"${sandbox}/work/c\",\"model\":\"fake-model\"}" \
    "${base}/v1/items")"
  assert_contains "the add is answered with the item it created" "${add}" '"id":"c"'
  deadline=$((SECONDS + 60))
  while (( SECONDS < deadline )); do
    list="$(curl -fsS "${base}/v1/items" 2>/dev/null || true)"
    if echo "${list}" | grep -q '"id":"c"[^}]*"state":"running"'; then
      break
    fi
    sleep 0.2
  done
  if echo "${list}" | grep -q '"id":"c"[^}]*"state":"running"'; then
    pass "the held item is running"
  else
    fail "the held item is running" '"id":"c" ... "state":"running"' "${list}"
  fi

  # Its removal is refused while it runs, naming the abort that goes first.
  local body code
  body="$(curl -s -X DELETE "${base}/v1/items/c")"
  code="$(curl -s -o /dev/null -w '%{http_code}' -X DELETE "${base}/v1/items/c")"
  assert_equals "removing a running item is refused" "${code}" "409"
  assert_contains "the refusal names the abort that goes first" "${body}" "abort"

  # The abort stops the agent, and the run admits the item again: it is
  # launched a second time. The counter lives in the item directory, not
  # the scratch: the retry mirrors the store — which saw nothing of the
  # aborted attempt — and so starts the workspace clean.
  body="$(curl -s -X POST "${base}/v1/items/c/abort")"
  assert_contains "the abort is answered for the item it stopped" "${body}" '"id":"c"'
  deadline=$((SECONDS + 60))
  while (( SECONDS < deadline )); do
    if [[ "$(wc -l < "${sandbox}/work/c/launches.txt" 2>/dev/null | tr -d ' ')" == "2" ]]; then
      break
    fi
    sleep 0.2
  done
  assert_equals "the aborted item is admitted again, launched a second time" \
    "$(wc -l < "${sandbox}/work/c/launches.txt" 2>/dev/null | tr -d ' ')" "2"

  # A remove of an ended item takes the item, its record, and its output.
  body="$(curl -s -X DELETE "${base}/v1/items/a")"
  assert_contains "the remove is answered for the item it took" "${body}" '"id":"a"'
  list="$(curl -fsS "${base}/v1/items")"
  assert_not_contains "the work list no longer carries the removed item" \
    "${list}" '"id":"a"'
  assert_not_contains "the state no longer carries the removed item's record" \
    "$(cat "${sandbox}/work.yaml.state.json" 2>/dev/null)" '"a"'
  if [[ ! -f "${sandbox}/work.yaml.logs/a.log" ]]; then
    pass "the removed item's kept output is gone"
  else
    fail "the removed item's kept output is gone" "no log file" "one is still there"
  fi

  kill -INT "${orch_pid}" 2>/dev/null || true
  local rc=0
  wait "${orch_pid}" || rc=$?
  assert_equals "the signal ends the run cleanly" "${rc}" "0"

  rm -rf "${sandbox}"
}

main() {
  if [[ "${1:-}" == "--keep" ]]; then
    keep_stack=1
  fi

  cd "${HERE}"
  if [[ ! -f .env ]]; then
    echo "Using .env.example for tokens (no .env present)"
    cp .env.example .env
  fi
  set -a
  # shellcheck source=/dev/null
  . ./.env
  set +a

  trap cleanup EXIT

  echo "Building spinloop from the working tree..."
  (cd "${REPO_ROOT}" && go build -o "${SPINLOOP_BIN}" ./cmd/spinloop)

  echo "Bringing the stack up..."
  compose up -d --build
  wait_for_fleet
  wait_for_gateways

  echo
  test_gateway_announces_startup
  echo
  test_gateway_auth
  echo
  test_cold_listing
  echo
  test_wake_off_refuses_cold
  echo
  test_suggested_start_works
  echo
  test_wake_off_routes_running
  echo
  test_models_listing
  echo
  test_gateway_serves_running_node
  echo
  test_engine_key_gating
  echo
  test_cold_request_wakes_and_streams
  echo
  test_launch_points_agent_at_gateway
  echo
  test_launch_fails_without_token
  echo
  test_factory_works_the_backlog
  echo
  test_factory_work_list_api

  echo
  if (( failures > 0 )); then
    echo "${failures} assertion(s) failed" >&2
    return 1
  fi
  echo "All assertions passed"
}

main "$@"
