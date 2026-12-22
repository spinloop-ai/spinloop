/**
 * The runner-neutral half of booting the instance's engine under the spinloop
 * daemon: rendering the daemon's stored deploy config from the environment's,
 * and the boot-script tail that enables the daemon and requests the first
 * start over its control API. Each runner's spec (vllm.ts, llamacpp.ts)
 * supplies its half — key delivery, env files, the synced model path — and
 * calls back into these.
 */

import type { DeployConfig } from '../shared/deploy-config';

/**
 * Render the daemon's stored deploy config: the same shape `spinloop cloud
 * deploy` produces, with the cloud-owned settings resolved in — the model as
 * the synced local path, the bind address and port, and the runner's key
 * delivery — so the daemon's ordinary start serves exactly what the old
 * per-runner unit ran — the model as the runner's synced local path
 * (spec.syncedModelPath). No --metrics here: the daemon switches the
 * engine's metrics endpoint on itself.
 */
export function daemonDeployConfig(
  cfg: DeployConfig,
  modelId: string,
  port: number,
  extraServeArgs: string[],
): string {
  return JSON.stringify(
    {
      runner: cfg.runner,
      modelId,
      quant: '',
      contextSize: cfg.contextSize,
      // JSON.stringify drops an undefined property entirely, so an unset
      // parallel is simply absent from the JSON the daemon reads — matching
      // Go's `omitempty` on the other end of this same field.
      parallel: cfg.parallel,
      servedModelName: cfg.servedModelName,
      serveArgs: ['--host', '0.0.0.0', '--port', String(port), ...extraServeArgs, ...cfg.serveArgs],
    },
    null,
    2,
  );
}

/**
 * The daemon's config directory on the instance. The unit pins
 * SPINLOOP_CONFIG_DIR to this fixed system path so the daemon's config location
 * does not depend on $HOME — a bare systemd service gets none, and the earlier
 * $HOME-based default made the daemon read a different directory than the boot
 * wrote to. The daemon's per-instance state lives here; the boot's start config
 * is input to an explicit start request, never a daemon fallback.
 */
export const DAEMON_CONFIG_DIR = '/var/lib/spinloop';

/** Where the boot writes the daemon's bearer token — root-only, read by the
 * daemon via --api-token-file and by the crash-nudge script at runtime. */
export const DAEMON_TOKEN_FILE = `${DAEMON_CONFIG_DIR}/daemon/token`;

/**
 * The crash-nudge script the boot writes fresh at every launch — never the
 * AMI-baked copy, which is inert. The script reads the environment's bearer
 * token from the root-only token file at runtime (never embedded in its own
 * contents) and asks the daemon's status periodically, starting the engine
 * when — and only when — status says crashed. A deliberate stop stays stopped.
 * The timer is enabled by the boot; the script is overwritten on every boot,
 * so no token ever sits in the baked script or its process list.
 */
function nudgeScript(): string {
  return `cat >/usr/local/bin/spinloop-nudge <<'NUDGE'
#!/bin/sh
# Only a crashed engine is nudged; a deliberate stop stays stopped.
TOKEN=$(cat ${DAEMON_TOKEN_FILE})
STATUS=$(curl -s --max-time 5 -H "Authorization: Bearer \$TOKEN" http://127.0.0.1:4242/v1/engines) || exit 0
printf '%s' "\$STATUS" | grep -q '"state":"crashed"' || exit 0
printf '%s' "\$STATUS" | grep -q '"state":"running"' && exit 0
curl -s --max-time 15 -X POST -H "Authorization: Bearer \$TOKEN" -H "Content-Type: application/json" --data-binary @${DAEMON_CONFIG_DIR}/daemon/start-config.json http://127.0.0.1:4242/v1/start
NUDGE
chmod 0755 /usr/local/bin/spinloop-nudge
`;
}

/**
 * The daemon boot shared by both runners: write the deploy config where the
 * daemon reads it (its pinned SPINLOOP_CONFIG_DIR), write the token file the
 * daemon authenticates with, enable spinloop-daemon.service (and the baked
 * crash-nudge timer), and write the crash-nudge script fresh. The engine is
 * not started here: the daemon never auto-starts, and the control plane's
 * start request issues the start — on every path, a fresh boot and a re-wake
 * alike, the same explicit API start any client performs. The daemon's first
 * answer is therefore the boot's signal that this tail ran, which the start
 * Lambda waits for before issuing the start.
 *
 * The boot script sets DAEMON_TOKEN (the environment's bearer token, fetched
 * from its secret by the boot's own secrets step) before this tail runs; the
 * token is written root-only and never appears in the script itself.
 */
export function daemonBoot(deployConfigJson: string, unitExtra: string): string {
  return `mkdir -p ${DAEMON_CONFIG_DIR}/daemon
cat >${DAEMON_CONFIG_DIR}/daemon/start-config.json <<'DEPLOYCONFIG'
${deployConfigJson}
DEPLOYCONFIG
chmod 600 ${DAEMON_CONFIG_DIR}/daemon/start-config.json

# The daemon's bearer token: the boot fetches it from the environment's
# daemon-token secret (the secrets step above) and writes it root-only, so the
# daemon authenticates every request with it and no token sits in the unit
# file or the process list.
printf '%s' "\$DAEMON_TOKEN" >${DAEMON_TOKEN_FILE}
chmod 600 ${DAEMON_TOKEN_FILE}

cat >/etc/systemd/system/spinloop-daemon.service <<'UNIT'
[Unit]
Description=spinloop daemon (engine host)
After=network-online.target
Wants=network-online.target
[Service]
Environment=SPINLOOP_CONFIG_DIR=${DAEMON_CONFIG_DIR}
${unitExtra}ExecStart=/usr/local/bin/spinloop daemon --api-addr 0.0.0.0:4242 --api-token-file ${DAEMON_TOKEN_FILE}
Restart=on-failure
RestartSec=5
[Install]
WantedBy=multi-user.target
UNIT

${nudgeScript()}
systemctl daemon-reload
systemctl enable --now spinloop-daemon.service
systemctl enable --now spinloop-nudge.timer || echo "NUDGE_TIMER_MISSING"
`;
}
