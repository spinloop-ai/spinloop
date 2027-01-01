#!/usr/bin/env bash
#
# Drives the durable state end to end against locally emulated AWS: a
# ministack container stands in for DynamoDB and S3, a stub gateway
# answers inference, and stub agents work the items. The scenarios are the
# contract `state:` adds — an absent table is refused naming its shape;
# the backlog, records and lease stand in rows that outlive the process; a
# second factory is refused naming its holder; a killed holder's lease
# lapses and the next process takes it; recovery names the session a dead
# process left working and a workflow resumes at its interrupted step; on
# a brand-new host — scratch wiped, logs only in the bucket — reads stand
# from the mirror and appends continue the durable copy after words it
# never held; and a fresh attempt then writes its words onto that mirror,
# over the failed attempt's output the way `work retry` has always done.
# A hosted scene then checks bearer-authenticated 202 adds/removes, 404/409
# refusals and a polling outbox/Fargate-stub dispatch without taking a lease. This is both the CI
# integration test
# and something a maintainer can run locally — there is no CI-only path
# that can drift from what you run by hand.
#
# Usage: ./run-tests.sh [--keep]
#   --keep  leave the stack and the sandbox standing afterwards, to poke at

set -euo pipefail

HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
readonly HERE
REPO_ROOT="$(cd "${HERE}/../.." && pwd)"
readonly REPO_ROOT
# The binaries built from this working tree, so the test covers this commit.
readonly SPINLOOP_BIN="${HERE}/.spinloop-test-bin"
readonly PROVISION_BIN="${HERE}/.provision-bin"
readonly STUBGW_BIN="${HERE}/.stubgateway-bin"
readonly HOSTEDSTUB_BIN="${HERE}/.hostedstub-bin"
readonly SANDBOX="${HERE}/.state-sandbox"
readonly MINISTACK_URL=http://127.0.0.1:4566
readonly STUB_URL=http://127.0.0.1:4111
readonly WORK_URL=http://127.0.0.1:4010
readonly HOSTED_URL=http://127.0.0.1:4012
readonly TABLE=spinloop-state
readonly BUCKET=spinloop-logs
readonly WORKSPACE_BUCKET=spinloop-workspaces
readonly NAMESPACE=e2e
readonly HOSTED_NAMESPACE=hosted-e2e
readonly HOSTED_TOKEN=hosted-token
readonly READY_TIMEOUT_SECS=90

keep_stack=0
failures=0
stub_pid=""
factory_pid=""
factory_rc=0
hosted_pid=""

# Every AWS call in the run — the factory's and the helper's — goes to
# ministack under fake credentials. The endpoints are the SDK's own
# service-specific overrides; the metadata-off flag keeps a missing
# credential chain from stalling on an unreachable IMDS.
export AWS_ACCESS_KEY_ID=local
export AWS_SECRET_ACCESS_KEY=local
export AWS_REGION=us-east-1
export AWS_ENDPOINT_URL_DYNAMODB="${MINISTACK_URL}"
export AWS_ENDPOINT_URL_S3="${MINISTACK_URL}"
export AWS_EC2_METADATA_DISABLED=true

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
# Report a failing assertion and record it, without aborting the run.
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
# Assert that one `grep -n` style `line:text` match precedes another, for
# the assertions about what a log gained in what order.
# Arguments:
#   Description, earlier `line:text`, later `line:text`.
#######################################
assert_before() {
  local description="$1" first="$2" second="$3"
  if [[ -n "${first}" && -n "${second}" ]] \
    && (( $(cut -d: -f1 <<<"${first}") < $(cut -d: -f1 <<<"${second}") )); then
    pass "${description}"
  else
    fail "${description}" "'${first%%:*}' before '${second%%:*}'" "first='${first}' second='${second}'"
  fi
}

#######################################
# Run a docker compose command, showing its output only when it fails.
# Globals:
#   HERE
# Arguments:
#   Arguments to `docker compose`.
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
# The operator's helper: stands the table and bucket up, reads rows and
# mirror objects back, plants the rows an earlier host would have left.
# Globals:
#   PROVISION_BIN, TABLE, BUCKET
# Arguments:
#   The helper's verb and arguments.
#######################################
provision() {
  "${PROVISION_BIN}" -table "${TABLE}" -bucket "${BUCKET}" "$@"
}

#######################################
# `spinloop work` against the running factory's API.
# Globals:
#   SPINLOOP_BIN, WORK_URL
# Arguments:
#   Arguments to `spinloop work`.
#######################################
work() {
  "${SPINLOOP_BIN}" work "$@" --url "${WORK_URL}"
}

#######################################
# The state column for one item in the API's list, or "" when it is
# nowhere to be seen.
# Arguments:
#   Item id.
#######################################
item_state() {
  work list 2>/dev/null | awk -v id="$1" '$1 == id {print $2}'
}

#######################################
# Wait until one item reaches a state.
# Arguments:
#   Item id, expected state, timeout in seconds.
#######################################
wait_state() {
  local id="$1" want="$2" timeout="${3:-60}"
  local deadline=$((SECONDS + timeout))
  while (( SECONDS < deadline )); do
    if [[ "$(item_state "${id}")" == "${want}" ]]; then
      return 0
    fi
    sleep 1
  done
  return 1
}

#######################################
# `spinloop work` against the hosted API, including its mandatory bearer.
# Globals:
#   SPINLOOP_BIN, HOSTED_URL, HOSTED_TOKEN
# Arguments:
#   Arguments to `spinloop work`.
#######################################
hosted_work() {
  "${SPINLOOP_BIN}" work "$@" --url "${HOSTED_URL}" --api-token "${HOSTED_TOKEN}"
}

#######################################
# The hosted API's state column for one item, or "" when it is absent.
# Arguments:
#   Item id.
#######################################
hosted_item_state() {
  hosted_work list 2>/dev/null | awk -v id="$1" '$1 == id {print $2}'
}

#######################################
# Wait until a hosted item reaches a state.
# Arguments:
#   Item id, expected state, timeout in seconds.
#######################################
hosted_wait_state() {
  local id="$1" want="$2" timeout="${3:-60}"
  local deadline=$((SECONDS + timeout))
  while (( SECONDS < deadline )); do
    if [[ "$(hosted_item_state "${id}")" == "${want}" ]]; then
      return 0
    fi
    sleep 1
  done
  return 1
}

#######################################
# Start the hosted API and its polling outbox/Fargate supervisor stand-in.
# Globals:
#   HOSTEDSTUB_BIN, SANDBOX, STUB_URL, hosted_pid
# Arguments:
#   The hosted stub's logfile.
#######################################
hosted_start() {
  local logfile="$1"
  (
    PATH="${SANDBOX}/bin:${PATH}" \
      HOME="${SANDBOX}/home" \
      XDG_CONFIG_HOME="${SANDBOX}/home/.config" \
      "${HOSTEDSTUB_BIN}" \
        -addr 127.0.0.1:4012 \
        -config-dir "${SANDBOX}/hosted" \
        -metadata-addr 127.0.0.1:4113 \
        -gateway-url "${STUB_URL}" >"${logfile}" 2>&1
  ) &
  hosted_pid=$!
}

#######################################
# Wait for authenticated hosted health, or for the stub to exit first.
# Globals:
#   HOSTED_URL, HOSTED_TOKEN, hosted_pid
# Arguments:
#   Timeout in seconds.
#######################################
hosted_wait_up() {
  local timeout="${1:-45}"
  local deadline=$((SECONDS + timeout))
  while (( SECONDS < deadline )); do
    if [[ "$(curl -sS -o /dev/null -w '%{http_code}' \
      -H "Authorization: Bearer ${HOSTED_TOKEN}" \
      "${HOSTED_URL}/health" 2>/dev/null || true)" == "200" ]]; then
      return 0
    fi
    if ! kill -0 "${hosted_pid}" 2>/dev/null; then
      return 1
    fi
    sleep 0.5
  done
  return 1
}

#######################################
# Start a factory run against the shared state, in the background. The
# harness is the sandbox's stub agent, and HOME/XDG stand in the sandbox so
# the dispatch writes nothing real. The pid is left in factory_pid.
# Globals:
#   SPINLOOP_BIN, SANDBOX, STUB_URL, factory_pid
# Arguments:
#   The run's logfile; extra flags after that.
#######################################
factory_start() {
  local logfile="$1"
  shift
  # Callers may name their own --listen (a stranger factory cannot share
  # the live one's port); then --loopback, which answers the same
  # question, is not passed.
  local loop=(--loopback)
  local a
  for a in "$@"; do
    [[ "${a}" == --listen* ]] && loop=()
  done
  (
    PATH="${SANDBOX}/bin:${PATH}" \
      HOME="${SANDBOX}/home" \
      XDG_CONFIG_HOME="${SANDBOX}/home/.config" \
      OPENAI_API_KEY=test-token \
      "${SPINLOOP_BIN}" factory \
        --gateway "${STUB_URL}" \
        --factory-config "${SANDBOX}/factory.yaml" \
        --workflows "${SANDBOX}/workflows.yaml" \
        --items "${SANDBOX}/work.yaml" \
        --harness opencode \
        "${loop[@]+"${loop[@]}"}" "$@" >"${logfile}" 2>&1
  ) &
  factory_pid=$!
}

#######################################
# Wait for a started factory to print the work list address — the point the
# state opened and the lease was taken. False when the process died
# first (the refusal is then in its logfile).
# Globals:
#   factory_pid
# Arguments:
#   The logfile, timeout in seconds.
#######################################
factory_wait_up() {
  local logfile="$1" timeout="${2:-45}"
  local deadline=$((SECONDS + timeout))
  while (( SECONDS < deadline )); do
    if grep -q "^Work list on" "${logfile}" 2>/dev/null; then
      return 0
    fi
    if ! kill -0 "${factory_pid}" 2>/dev/null; then
      return 1
    fi
    sleep 0.5
  done
  return 1
}

#######################################
# Stop a started factory and wait for it, leaving the exit status in
# factory_rc. The wait runs in the calling shell — a command substitution
# cannot reap the script's child — so callers must not wrap this in $().
# Globals:
#   factory_pid, factory_rc
# Arguments:
#   Signal (INT for the clean end, KILL for the crash).
#######################################
factory_stop() {
  local sig="${1:-INT}"
  kill "-${sig}" "${factory_pid}" 2>/dev/null || true
  factory_rc=0
  wait "${factory_pid}" 2>/dev/null || factory_rc=$?
  factory_pid=""
}

#######################################
# Tear the stack, the helpers and the sandbox down unless --keep.
# Globals:
#   keep_stack, HERE, HOSTEDSTUB_BIN, stub_pid, factory_pid, hosted_pid
#######################################
cleanup() {
  # The hosted stub is scene-local even with --keep: stop it and remove its
  # binary so a later run cannot inherit a live API or an old executable.
  if [[ -n "${hosted_pid}" ]]; then
    kill -KILL "${hosted_pid}" 2>/dev/null || true
    wait "${hosted_pid}" 2>/dev/null || true
    hosted_pid=""
  fi
  rm -f "${HOSTEDSTUB_BIN}"
  [[ -n "${factory_pid}" ]] && kill -KILL "${factory_pid}" 2>/dev/null || true
  [[ -n "${stub_pid}" ]] && kill "${stub_pid}" 2>/dev/null || true
  if (( keep_stack )); then
    echo
    echo "Stack left standing (--keep). Try:"
    echo "  ${HERE}/.provision-bin -table ${TABLE} rows ${NAMESPACE}"
    echo "  ${HERE}/.provision-bin -table ${TABLE} objects"
    echo "  docker compose -f ${HERE}/compose.yaml down -v"
    return
  fi
  echo
  echo "Tearing down..."
  docker compose -f "${HERE}/compose.yaml" down -v >/dev/null 2>&1 || true
  rm -f "${SPINLOOP_BIN}" "${PROVISION_BIN}" "${STUBGW_BIN}"
  rm -rf "${SANDBOX}"
}

#######################################
# A run that must be refused: start a factory, insist it dies, and return
# its whole output. Leaves factory_pid as it found it — the refusal is a
# stranger knocking, not a new holder.
# Globals:
#   SANDBOX, factory_pid
# Arguments:
#   The logfile to leave the refusal in.
#######################################
factory_refused() {
  local logfile="$1" saved="${factory_pid}"
  # A stranger may be refused while the live factory holds the API port,
  # so it knocks on its own.
  factory_start "${logfile}" --listen 127.0.0.1:4011
  local deadline=$((SECONDS + 30))
  while (( SECONDS < deadline )); do
    if ! kill -0 "${factory_pid}" 2>/dev/null; then
      wait "${factory_pid}" 2>/dev/null || true
      factory_pid="${saved}"
      cat "${logfile}"
      return 0
    fi
    sleep 0.5
  done
  # It is up after all — nothing refused it. Stop it and say so loudly.
  kill -KILL "${factory_pid}" 2>/dev/null || true
  wait "${factory_pid}" 2>/dev/null || true
  factory_pid="${saved}"
  fail "the open was expected to refuse" "a refusal" "the factory started and worked"
  return 0
}

#######################################
# The absent table is refused, naming the table and the shape it needs —
# and the helper then plays the operator: the table and the bucket stand
# up here, and nowhere else does the run create them.
# Globals:
#   TABLE, BUCKET, NAMESPACE, SANDBOX
#######################################
test_absent_table_is_refused_then_stood_up() {
  echo "The absent table is refused, and the operator stands it up"
  local out
  out="$(factory_refused "${SANDBOX}/refuse1.log")"
  assert_contains "the refusal names the table" "${out}" "${TABLE}"
  assert_contains "and says to stand it up" "${out}" "stand the table up"
  assert_contains "and names the keys it needs" "${out}" "ns"
  provision up >/dev/null
  pass "the operator's helper stood the table and the bucket up"
}

#######################################
# The first run: the banner names the state, an item added over the API
# enters as a row, runs to done, and its log — agent output and notes —
# stands in the mirror.
# Globals:
#   SANDBOX, NAMESPACE, BUCKET
#######################################
test_run_one_works_through_the_table() {
  echo "A backlog added over the API is worked through the table"
  factory_start "${SANDBOX}/run1.log"
  if ! factory_wait_up "${SANDBOX}/run1.log"; then
    fail "the run starts on the shared state" "the work list address" "$(cat "${SANDBOX}/run1.log")"
    return
  fi
  local log
  log="$(cat "${SANDBOX}/run1.log")"
  assert_contains "the banner names the table and namespace" \
    "${log}" "Working dynamodb://${TABLE}/${NAMESPACE}"
  assert_contains "and the log mirror" "${log}" "Logs mirror to s3://${BUCKET}/logs"
  assert_contains "the empty backlog says so" "${log}" "0 items in the backlog"

  work add --id alpha --prompt "speak" --dir "${SANDBOX}/work/alpha" --model durable-model >/dev/null
  local rows
  rows="$(provision rows "${NAMESPACE}")"
  assert_contains "the item entered as a row" "${rows}" "item#alpha"
  assert_contains "the lease row stands" "${rows}" "lease"

  if wait_state alpha done 60; then
    pass "the item ran to done"
  else
    fail "the item ran to done" "done" "$(item_state alpha)"
  fi
  rows="$(provision rows "${NAMESPACE}")"
  assert_contains "the record stands as a row" "${rows}" "state#alpha"
  local kept
  kept="$(work logs alpha)"
  assert_contains "the kept log carries the agent's output" "${kept}" "stub agent output"
  assert_contains "and the launch note" "${kept}" "running against durable-model"
  local mirror
  mirror="$(provision object logs/alpha.log)"
  assert_contains "the mirror carries the agent's words too" "${mirror}" "stub agent output"
  assert_contains "and the done note" "${mirror}" "done"
}

#######################################
# A second factory on the same backlog is refused, naming the namespace
# and the holder of the lease.
# Globals:
#   NAMESPACE, SANDBOX
#######################################
test_second_factory_refused_by_name() {
  echo "A second factory on the backlog is refused by name"
  local out
  out="$(factory_refused "${SANDBOX}/refuse2.log")"
  assert_contains "the refusal names the backlog" "${out}" "${NAMESPACE}"
  assert_contains "and speaks of the other factory" "${out}" "another factory"
  # The holder is host:pid:hex — the pid is a number between colons;
  # matching the shape proves the name carried through the error.
  if grep -qE "another factory \([^ ]+:[0-9]+:[0-9a-f]+\)" <<<"${out}"; then
    pass "it names the holder's host, pid and tail"
  else
    fail "it names the holder's host, pid and tail" "host:pid:hex" "${out}"
  fi
}

#######################################
# The crash and the lapse: SIGKILL the holder mid-item; the immediate
# reopen is refused (the lease has a heartbeat's word to say); when the
# term lapses the next process takes the lease on its open and recovers
# the item the dead run left running.
# Globals:
#   SANDBOX, NAMESPACE, factory_pid
#######################################
test_killed_lease_lapses_and_the_next_takes_it() {
  echo "A killed holder's lease lapses and the next process takes it"
  work add --id hold --prompt "hold the line" --dir "${SANDBOX}/work/hold" --model durable-model >/dev/null
  if ! wait_state hold running 30; then
    fail "an item is running before the kill" "running" "$(item_state hold)"
    return
  fi
  kill -KILL "${factory_pid}" 2>/dev/null || true
  wait "${factory_pid}" 2>/dev/null || true
  factory_pid=""

  local out
  out="$(factory_refused "${SANDBOX}/refuse3.log")"
  assert_contains "the immediate reopen is refused" "${out}" "another factory"

  # The lapse is bounded by the lease term: poll opens until one is
  # granted, and it must be granted inside the term plus a slack of its
  # own — the lapse itself is what is under test, so the polling is.
  local taken=0
  local deadline=$((SECONDS + 90))
  while (( SECONDS < deadline )); do
    factory_start "${SANDBOX}/run2.log"
    if factory_wait_up "${SANDBOX}/run2.log" 15; then
      taken=1
      break
    fi
    kill -KILL "${factory_pid}" 2>/dev/null || true
    wait "${factory_pid}" 2>/dev/null || true
    sleep 1
  done
  if (( taken )); then
    pass "the next factory took the lapsed lease on its open"
  else
    fail "the next factory took the lapsed lease on its open" "a banner within the lapse window" "$(cat "${SANDBOX}/run2.log")"
    return
  fi

  assert_equals "the item the crash left running was recovered, not re-run" \
    "$(item_state hold)" "failed"
  local kept
  kept="$(work logs hold)"
  assert_contains "the recovery names the interruption" "${kept}" "the factory stopped while it was running"
}

#######################################
# The cold host: rows are planted the way an earlier host leaves them — a
# plain item running under a session, a workflow mid-step — the scratch is
# wiped, and a new run on the same table must restore the truth: fail the
# plain item naming the session, resume the workflow at its step, and read
# every log through the mirror its own scratch never held.
# Globals:
#   SANDBOX, NAMESPACE, BUCKET
#######################################
test_cold_host_restores_the_truth() {
  echo "A cold host restores the truth from the table and the mirror"
  factory_stop INT
  sleep 1 # let the stopped run's process group settle before the wipe

  provision add-item "${NAMESPACE}" ghost "${SANDBOX}/work/ghost" durable-model "-" "return a ghost" >/dev/null
  provision add-item "${NAMESPACE}" wf "${SANDBOX}/work/wf" durable-model "twostep" "a sequence" >/dev/null
  # The earlier host's agent words, left in the bucket as that host would
  # have left them. This host's recovery append must continue this copy,
  # standing after these words rather than in place of them.
  provision put-object logs/ghost.log "an earlier host's agent words
" >/dev/null
  provision put-state "${NAMESPACE}" ghost \
    '{"state":"running","startedAt":"2026-12-15T00:00:00Z","session":"sess-forgotten"}' >/dev/null
  provision put-state "${NAMESPACE}" wf \
    '{"state":"running","startedAt":"2026-12-15T00:00:00Z","step":"build","session":"sess-halfway","steps":[{"name":"design","state":"done","endedAt":"2026-12-15T00:01:00Z"},{"name":"build","state":"running","startedAt":"2026-12-15T00:02:00Z"}]}' >/dev/null
  # Recorded progress also needs the definition identity that produced it.
  provision put-workflow-input "${NAMESPACE}" wf twostep \
    '[{"name":"design","prompt":"design the thing"},{"name":"build","prompt":"build the thing"}]' >/dev/null

  # The wipe: this host now knows the work only from the table and the
  # mirror — every log read below that fell back to the scratch would
  # start empty.
  rm -rf "${SANDBOX}/.scratch"

  factory_start "${SANDBOX}/run3.log"
  if ! factory_wait_up "${SANDBOX}/run3.log" 60; then
    fail "the cold run starts" "the work list address" "$(cat "${SANDBOX}/run3.log")"
    return
  fi

  if wait_state wf done 90; then
    pass "the workflow item ran its interrupted step to done"
  else
    fail "the workflow item ran its interrupted step to done" "done" "$(item_state wf)"
  fi
  assert_equals "the plain item the plant left running is failed" \
    "$(item_state ghost)" "failed"

  local kept
  kept="$(work logs ghost)"
  assert_contains "the recovery names the session the agent may still be working" \
    "${kept}" "its agent may still be working session sess-forgotten"
  local mirrored
  mirrored="$(provision object logs/ghost.log)"
  assert_contains "the durable mirror carries the earlier host's words" \
    "${mirrored}" "an earlier host's agent words"
  assert_contains "and the note that reached it too" \
    "${mirrored}" "may still be working session sess-forgotten"
  local planted note
  planted=$(grep -n "an earlier host's agent words" <<<"${mirrored}" | head -1 || true)
  note=$(grep -n "may still be working session" <<<"${mirrored}" | head -1 || true)
  assert_before "the note stands after the words it never held locally, not in place of them" \
    "${planted}" "${note}"

  kept="$(work logs wf)"
  assert_contains "the workflow resumed at the step it left running" \
    "${kept}" "resumed at step build"
  assert_contains "and ran that step, not the one before it" \
    "$(cat "${SANDBOX}/work/wf/launches.txt" 2>/dev/null)" "build the thing"

  kept="$(work logs alpha)"
  assert_contains "a log this host's scratch never held still reads, from the mirror" \
    "${kept}" "stub agent output"
}

#######################################
# The new attempt: the failed ghost returns through the API, its agent
# runs again, and its output — the retry's note and the agent's fresh
# words — stands in the durable mirror. Writing over the failed attempt's
# output is the retry contract as it has ever been (see `work retry`: the
# failed attempt's output stays until the new attempt writes over it);
# what the mirror adds is that the new host *read* that output first and
# continued it with its appends, proven in the cold-host scenario above.
# Globals:
#   SANDBOX, BUCKET
#######################################
test_retry_writes_onto_the_durable_log() {
  echo "A new attempt writes its words onto the durable mirror"
  work retry ghost >/dev/null
  if wait_state ghost done 60; then
    pass "the retried item ran to done"
  else
    fail "the retried item ran to done" "done" "$(item_state ghost)"
  fi
  # The save mirrors its logs a breath after the record flips in the
  # API's own view; poll the object until the new attempt's words stand
  # in it before reading it.
  local mirrored=""
  local deadline=$((SECONDS + 30))
  while (( SECONDS < deadline )); do
    mirrored="$(provision object logs/ghost.log || true)"
    [[ "${mirrored}" == *"stub agent output"* ]] && break
    sleep 1
  done
  assert_contains "the new attempt's words stand in the durable copy" "${mirrored}" "stub agent output"
  assert_contains "and so does its done note" "${mirrored}" "done"
  local kept
  kept="$(work logs ghost)"
  assert_contains "and the kept log answers with them" "${kept}" "stub agent output"
}

#######################################
# A clean end gives the lease back.
# Globals:
#   factory_pid, NAMESPACE
#######################################
test_clean_end_returns_the_lease() {
  echo "A clean end gives the lease back"
  factory_stop INT
  assert_equals "the signal ends the run cleanly" "${factory_rc}" "0"
  sleep 1
  local rows
  rows="$(provision rows "${NAMESPACE}")"
  assert_not_contains "the lease row is gone" "${rows}" "lease"
}

#######################################
# The hosted scene: a complete hosted configuration, bearer-authenticated
# health, add/remove (202), removal refusals, then the polling outbox stand-in
# invokes the real Fargate supervisor locally. There are no streams, pipe or
# ECS tasks here.
# Globals:
#   SANDBOX, TABLE, BUCKET, WORKSPACE_BUCKET, HOSTED_NAMESPACE, HOSTED_TOKEN
#######################################
test_hosted_api_dispatches_through_the_outbox() {
  echo "A hosted API item is dispatched by the polling outbox stand-in"
  local dir="${SANDBOX}/hosted"
  rm -rf "${dir}"
  mkdir -p "${dir}/work/hosted"
  cat > "${dir}/factory.yaml" <<EOF
dispatch: fargate
harness: opencode
model: durable-model
baseDir: ${dir}
state:
  store: dynamodb
  table: ${TABLE}
  namespace: ${HOSTED_NAMESPACE}
  logs-bucket: ${BUCKET}
  logs-prefix: hosted-logs
  scratch: ${dir}/.scratch
workspace:
  store: s3
  bucket: ${WORKSPACE_BUCKET}
  prefix: hosted-workspaces
EOF
  # hostedstub calls EnsureBacklog on startup. Keep the staged items file
  # empty so this scene's item enters through the API, not through seeding.
  : > "${dir}/work.yaml"

  # The workspace bucket is operator-provisioned just like the logs bucket.
  "${PROVISION_BIN}" -table "${TABLE}" -bucket "${WORKSPACE_BUCKET}" up >/dev/null
  hosted_start "${dir}/hosted.log"
  if ! hosted_wait_up 45; then
    fail "the hosted API starts" "authenticated health" "$(cat "${dir}/hosted.log")"
    return
  fi
  pass "the hosted API starts with the complete hosted configuration"

  local code
  code="$(curl -sS -o /dev/null -w '%{http_code}' \
    "${HOSTED_URL}/health" 2>/dev/null || true)"
  assert_equals "the hosted health refuses a missing bearer" "${code}" "401"
  code="$(curl -sS -o /dev/null -w '%{http_code}' \
    -H "Authorization: Bearer ${HOSTED_TOKEN}" \
    "${HOSTED_URL}/health" 2>/dev/null || true)"
  assert_equals "the hosted health accepts the bearer" "${code}" "200"

  cat > "${dir}/add.json" <<EOF
{"id":"hosted","prompt":"hosted API work","dir":"${dir}/work/hosted","model":"durable-model"}
EOF
  code="$(curl -sS -o "${dir}/add-response.json" -w '%{http_code}' \
    -X POST \
    -H "Authorization: Bearer ${HOSTED_TOKEN}" \
    -H 'Content-Type: application/json' \
    --data-binary "@${dir}/add.json" \
    "${HOSTED_URL}/v1/items" 2>/dev/null || true)"
  assert_equals "the hosted add returns 202 Accepted" "${code}" "202"
  if [[ "${code}" != "202" ]]; then
    return
  fi

  local rows
  rows="$(provision rows "${HOSTED_NAMESPACE}")"
  assert_contains "the hosted add commits the item row" "${rows}" "item#hosted"
  assert_contains "the hosted add commits the outbox row" "${rows}" "outbox#"
  assert_contains "the outbox intent names the hosted item" "${rows}" '"itemId":"hosted"'

  if hosted_wait_state hosted done 90; then
    pass "the polling outbox stand-in runs the hosted item to done"
  else
    fail "the polling outbox stand-in runs the hosted item to done" \
      "done" "$(hosted_item_state hosted)"
    return
  fi

  rows="$(provision rows "${HOSTED_NAMESPACE}")"
  assert_contains "the hosted item remains a durable row" "${rows}" "item#hosted"
  assert_contains "the hosted record stands as a row" "${rows}" "state#hosted"
  assert_contains "the hosted record is done" "${rows}" '"state":"done"'
  assert_contains "the hosted outbox row remains durable" "${rows}" "outbox#"
  assert_not_contains "the hosted API takes no foreground lease" "${rows}" "lease"

  # The supervisor uploads before it commits done; poll briefly for the
  # object rather than assuming the two writes are simultaneously visible.
  local mirrored=""
  local deadline=$((SECONDS + 30))
  while (( SECONDS < deadline )); do
    mirrored="$(provision object hosted-logs/hosted.log 2>/dev/null || true)"
    [[ "${mirrored}" == *"stub agent output"* ]] && break
    sleep 1
  done
  assert_contains "the hosted S3 log carries the agent output" \
    "${mirrored}" "stub agent output"
  assert_contains "and the hosted done note" "${mirrored}" "done"

  # A second item proves the real CLI remove path, while the first item is
  # removed with a raw request so the 202 response itself is observable.
  hosted_work add --id cli-item --prompt "hosted CLI removal" \
    --dir "${dir}/work/hosted" --model durable-model >/dev/null
  if ! hosted_wait_state cli-item done 90; then
    fail "the second hosted item reaches done before CLI removal" \
      "done" "$(hosted_item_state cli-item)"
    return
  fi

  code="$(curl -sS -o "${dir}/remove-response.json" -w '%{http_code}' \
    -X DELETE -H "Authorization: Bearer ${HOSTED_TOKEN}" \
    "${HOSTED_URL}/v1/items/hosted" 2>/dev/null || true)"
  assert_equals "the hosted remove returns 202 Accepted" "${code}" "202"
  assert_contains "the hosted remove response names the item" \
    "$(cat "${dir}/remove-response.json")" '"id":"hosted"'
  assert_equals "the hosted list forgets the removed item" \
    "$(hosted_item_state hosted)" ""
  rows="$(provision rows "${HOSTED_NAMESPACE}")"
  assert_not_contains "hosted removal takes the item row" "${rows}" "item#hosted"
  assert_not_contains "hosted removal takes the record row" "${rows}" "state#hosted"
  assert_contains "hosted removal commits its durable fence" "${rows}" "removal#hosted"
  objects="$(provision objects)"
  assert_not_contains "hosted removal takes the S3 log" "${objects}" "hosted-logs/hosted.log"

  local cli_out cli_rc=0
  cli_out="$(hosted_work remove cli-item 2>&1)" || cli_rc=$?
  assert_equals "spinloop work remove accepts the hosted 202" "${cli_rc}" "0"
  assert_contains "spinloop work remove reports the hosted item" "${cli_out}" 'item "cli-item" removed'
  rows="$(provision rows "${HOSTED_NAMESPACE}")"
  assert_not_contains "CLI removal takes the durable item" "${rows}" "item#cli-item"
  assert_not_contains "CLI removal takes the durable record" "${rows}" "state#cli-item"
  assert_contains "CLI removal commits its durable fence" "${rows}" "removal#cli-item"
  objects="$(provision objects)"
  assert_not_contains "CLI removal takes the S3 log" "${objects}" "hosted-logs/cli-item.log"

  code="$(curl -sS -o "${dir}/missing-response.json" -w '%{http_code}' \
    -X DELETE -H "Authorization: Bearer ${HOSTED_TOKEN}" \
    "${HOSTED_URL}/v1/items/missing-item" 2>/dev/null || true)"
  assert_equals "a missing hosted removal returns 404" "${code}" "404"
  assert_contains "the missing hosted refusal names the id" \
    "$(cat "${dir}/missing-response.json")" "missing-item"

  # Plant a running record rather than starting another agent. Removal must
  # refuse it before changing the item, record or fence.
  provision add-item "${HOSTED_NAMESPACE}" running-item "${dir}/work/hosted" \
    durable-model "-" "running removal fixture" >/dev/null
  provision put-state "${HOSTED_NAMESPACE}" running-item \
    '{"state":"running","startedAt":"2026-12-20T00:00:00Z"}' >/dev/null
  code="$(curl -sS -o "${dir}/running-response.json" -w '%{http_code}' \
    -X DELETE -H "Authorization: Bearer ${HOSTED_TOKEN}" \
    "${HOSTED_URL}/v1/items/running-item" 2>/dev/null || true)"
  assert_equals "a running hosted removal returns 409" "${code}" "409"
  assert_contains "the running hosted refusal names the abort" \
    "$(cat "${dir}/running-response.json")" "abort it first"
  rows="$(provision rows "${HOSTED_NAMESPACE}")"
  assert_contains "the running item row remains" "${rows}" "item#running-item"
  assert_contains "the running record remains" "${rows}" "state#running-item"
  assert_not_contains "the running removal writes no fence" "${rows}" "removal#running-item"
}

#######################################
# Wait until ministack answers a DynamoDB call. The probe is the real
# shape — a ListTables POST — so the emulator is not merely listening but
# serving the service the factory needs first.
#######################################
wait_for_ministack() {
  local deadline=$((SECONDS + READY_TIMEOUT_SECS))
  while (( SECONDS < deadline )); do
    if [[ "$(curl -s -o /dev/null -w '%{http_code}' -X POST \
      -H 'Content-Type: application/json' \
      -H 'X-Amz-Target: DynamoDB_20120810.ListTables' \
      -d '{}' "${MINISTACK_URL}/")" == "200" ]]; then
      return 0
    fi
    sleep 1
  done
  echo "Error: ministack did not serve DynamoDB within ${READY_TIMEOUT_SECS}s" >&2
  docker compose -f "${HERE}/compose.yaml" logs --tail 20 >&2 || true
  return 1
}

#######################################
# The stub agent: records the launch in its working directory, speaks its
# output (the kept log's agent half), and calls the stub gateway the way a
# real agent's inference would arrive. On a prompt that says hold it
# stays up until its factory dies, so the crash scenario has an item
# genuinely in flight and no orphan lingering after it.
# Globals:
#   SANDBOX, STUB_URL
#######################################
write_stub_agent() {
  mkdir -p "${SANDBOX}/bin"
  # The agent runs in the item's `workspace/` subdirectory of its dir, so
  # the launch log goes one up, beside it — the way the harness examples
  # record launches.
  cat > "${SANDBOX}/bin/opencode" <<STUB
#!/usr/bin/env bash
echo "\$@" >> ../launches.txt
echo "stub agent output"
curl -fsS -X POST -H 'Content-Type: application/json' \\
  -d '{"model":"durable-model","messages":[{"role":"user","content":"hi"}]}' \\
  "${STUB_URL}/v1/chat/completions" >> reply.txt 2>reply.err || true
case "\$*" in
  *hold*) while kill -0 \$PPID 2>/dev/null; do sleep 0.5; done ;;
esac
sleep 1
STUB
  chmod +x "${SANDBOX}/bin/opencode"
}

################
# Main.
set -o errtrace
trap cleanup EXIT
for (( i = 1; i <= $#; i++ )); do
  [[ "${!i}" == "--keep" ]] && keep_stack=1
done

echo "Building the binary and helpers..."
(cd "${REPO_ROOT}" && go build -o "${SPINLOOP_BIN}" ./cmd/spinloop \
  && go build -o "${PROVISION_BIN}" ./examples/factory-state/provision \
  && go build -o "${STUBGW_BIN}" ./examples/factory-state/stubgateway \
  && go build -o "${HOSTEDSTUB_BIN}" ./examples/factory-state/hostedstub)

rm -rf "${SANDBOX}"
mkdir -p "${SANDBOX}/home" "${SANDBOX}/work/alpha" "${SANDBOX}/work/hold" \
  "${SANDBOX}/work/wf" "${SANDBOX}/work/ghost"
write_stub_agent
cat > "${SANDBOX}/factory.yaml" <<EOF
state:
  store: dynamodb
  table: ${TABLE}
  namespace: ${NAMESPACE}
  logs-bucket: ${BUCKET}
  scratch: ${SANDBOX}/.scratch
EOF
cat > "${SANDBOX}/workflows.yaml" <<'EOF'
twostep:
  - name: design
    prompt: design the thing
  - name: build
    prompt: build the thing
EOF
: > "${SANDBOX}/work.yaml"

compose up -d
wait_for_ministack
pass "ministack is up"

"${STUBGW_BIN}" -addr 127.0.0.1:4111 &
stub_pid=$!
sleep 1

test_absent_table_is_refused_then_stood_up
test_run_one_works_through_the_table
test_second_factory_refused_by_name
test_killed_lease_lapses_and_the_next_takes_it
test_cold_host_restores_the_truth
test_retry_writes_onto_the_durable_log
test_clean_end_returns_the_lease
test_hosted_api_dispatches_through_the_outbox

echo
if (( failures > 0 )); then
  echo "${failures} failure(s)." >&2
  exit 1
fi
echo "All durable-state assertions passed."
