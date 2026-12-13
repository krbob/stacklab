# Prometheus And Grafana Monitoring

Stacklab can join an existing single-host monitoring stack:

- node_exporter observes host CPU, RAM, filesystems, disks, network, and sensors;
- cAdvisor observes Docker container CPU, working-set memory, network, and OOMs;
- Stacklab's authenticated `/metrics` endpoint observes the application itself;
- Prometheus retains history and Grafana displays it. Stacklab does not store a
  second copy of monitoring history.
- Versioned Prometheus rules detect missing monitoring targets, host capacity
  pressure, container OOMs and application failures.

The versioned [dashboard](../../deploy/monitoring/stacklab-overview.json) has UID
`stacklab-overview`. It uses the shared `host` target label and lets the operator
filter Docker series by Compose project. Existing dashboards and data sources
can be kept. The default Prometheus datasource UID is `prometheus`; a datasource
selector permits another instance.

The dashboard refreshes every minute. Job, WebSocket and network event charts
use adaptive overlapping windows, so short events remain visible when viewing
a week or more. Use the selected-range summary cards for totals; do not add
overlapping graph points. Container CPU, memory, throttling and uptime series
group recreated instances by host, Compose project and container name.
Alert timelines show firing evaluations within the adaptive sampling window;
their colored intervals can extend beyond an alert's actual duration. The
separate active-alert cards show the state at the end of the selected range.

## Repeatable Setup From A Release Or Git

[setup.py](../../scripts/monitoring/setup.py) configures monitoring on a local,
rootful Linux Docker Engine host with Compose v2 (`docker compose` or
`docker-compose`), running
Stacklab as a systemd service. It supports
both package and tarball installations. It does not install or replace Stacklab;
install a release that supports `/metrics` first.

The tool and all templates ship in release archives under `monitoring/` and in
Debian packages under `/usr/lib/stacklab/monitoring/`. Python 3.9 or newer and
PyYAML are required. Debian packages recommend `python3` and `python3-yaml`; if
recommendations were disabled, install them explicitly:

```bash
sudo apt-get install python3 python3-yaml
```

### New Monitoring Stack

Copy [setup.example.json](../../deploy/monitoring/setup.example.json) into your
workspace, for example `/srv/stacklab/monitoring-setup.json`. Set `host_label` to
the name to display in Grafana. The example uses the packaged workspace and
Stacklab's default listener. For a tarball install, set `workspace` to your actual
root, normally `/opt/stacklab`; `state_dir` normally remains `/var/lib/stacklab`.

Preview and apply from a package installation:

```bash
sudo python3 /usr/lib/stacklab/monitoring/setup.py --config /srv/stacklab/monitoring-setup.json
sudo python3 /usr/lib/stacklab/monitoring/setup.py --config /srv/stacklab/monitoring-setup.json --apply --deploy
```

From a Git checkout, use `python3 scripts/monitoring/setup.py`; from an extracted
release, use `python3 monitoring/setup.py`, with the same arguments. The default
invocation only previews file changes. `--apply` writes configuration and enables
Stacklab metrics; `--deploy` additionally starts containers and verifies the
scrape targets. Without `--deploy`, the generated stack can be deployed through
Stacklab's existing stack actions.

Standalone mode creates Prometheus, Grafana, node_exporter and cAdvisor with
pinned image versions. They use host networking with loopback listeners, so the
default `http://127.0.0.1:8080/metrics` is reachable without changing Stacklab's
listener. Ports default to Grafana 3000, Prometheus 9090, node_exporter 9100, and
cAdvisor 8081. These ports must be available on the new host.

Grafana grants anonymous Viewer access and listens on loopback. For remote access,
forward its port over SSH:

```bash
ssh -L 3000:127.0.0.1:3000 user@server
```

Then open `http://localhost:3000/d/stacklab-overview`. To use a reverse proxy,
configure `grafana_listen` with a host address reachable from that proxy and
configure the proxy separately. The generated stack has no dependency on a
particular domain, Traefik network, or certificate resolver.

### Existing Prometheus And Grafana

Start from [setup.existing.example.json](../../deploy/monitoring/setup.existing.example.json)
and set `metrics_url` to the full endpoint URL reachable **from Prometheus**.
For a bridged container, this may be a host bridge address or an HTTPS hostname.
The example's `host.docker.internal` is configured through Docker's host gateway;
Stacklab must actually listen on an address reachable through that gateway.
A loopback-only listener is unsuitable for this bridged mode.

Existing mode requires services named `prometheus` and `grafana`, Prometheus
attached to the configured Compose `network`, and existing file provisioning in
Grafana. `prometheus_config` must be mounted at `/etc/prometheus/prometheus.yml`,
and `dashboard_dir` must point to the host directory already read by a Grafana
provider. The defaults match Stacklab's `config/<stack>/prometheus/` and
`config/<stack>/grafana/dashboards/` layout.

The tool merges three scrape jobs, two exporters and infrastructure alert rules into the existing files. It
preserves other services, jobs, alert rules, retention, Grafana settings, networks,
and named data volumes. YAML formatting/comments can change when files are
serialized; review the Git diff. Existing provider and datasource configuration
is kept; select your Prometheus datasource in the dashboard if its UID differs.

On first adoption of an integration configured manually, existing `node-exporter`,
`cadvisor` services or monitoring jobs cause a conflict. Review those definitions,
then use `--adopt-existing` with the preview and first apply. Subsequent runs
recognize the `x-stacklab-monitoring` marker committed in the Compose file, so
adoption is not needed after cloning that configuration to another host.

### Configuration Options

Only the setup JSON contains installation-specific choices. Unknown keys are
rejected to catch misspellings. Tokens, passwords and package versions do not
belong in this file.

| Option | Default / purpose |
| --- | --- |
| `schema_version` | `1` |
| `mode` | `standalone` or `existing` |
| `workspace`, `state_dir` | `/srv/stacklab`, `/var/lib/stacklab`; state must be outside the Git workspace |
| `stack`, `host_label` | Compose project `monitoring`, displayed host `server` |
| `metrics_url` | `http://127.0.0.1:8080/metrics`; full URL without embedded credentials |
| `systemd_unit`, `service_user` | `stacklab.service`, `stacklab`; must match the installed unit |
| `prometheus_gid` | `65534`; numeric group that can read the Prometheus token bind mount |
| `compose_file` | `<workspace>/stacks/<stack>/compose.yaml` |
| `prometheus_config` | `<workspace>/config/<stack>/prometheus/prometheus.yml` |
| `dashboard_dir` | `<workspace>/config/<stack>/grafana/dashboards` |
| `network` | `monitoring`; existing mode's exporter/Prometheus network |
| `host_gateway` | `auto`; detect the Docker bridge gateway in existing mode |
| `docker_root` | `auto`; detect Docker's data directory for cAdvisor |
| `grafana_listen` | `127.0.0.1:3000`; standalone Grafana listener |
| `prometheus_listen` | `127.0.0.1:9090`; standalone listener / existing Prometheus address inside its container |
| `node_exporter_port`, `cadvisor_port` | `9100`, `8081`; cAdvisor's port option applies to standalone mode |
| `hardware_monitoring` | `false`; enable the optional host hardware textfile collector and freshness alerts described below |

### Reapply, Update, And Recover

The token lives at `<state_dir>/monitoring/metrics-token`. An existing token is
retained; a missing one is generated locally. Its mode is `0440`, owner is the
service user, and group is `prometheus_gid`. The tool writes a separate environment
file and a `90-monitoring.conf` systemd drop-in. It preserves the main Stacklab
environment file and restarts Stacklab only when its metrics settings change.
Reapplying matching configuration preserves the token inode and avoids a service
restart. A package upgrade does not remove these runtime settings.

Run the same command after changing setup options or adopting new exporter or
dashboard templates from a Stacklab release. Prometheus/Grafana image choices in
an existing stack remain under your control. `--deploy` pulls missing images,
validates Prometheus configuration, recreates affected containers to attach updated
files, and waits for all three targets plus application metrics. To verify later:

```bash
python3 /usr/lib/stacklab/monitoring/setup.py --config /srv/stacklab/monitoring-setup.json --verify
```

Verification requires Docker access but does not read or print the token. It
queries Prometheus from inside its container, including when hostnames only
resolve in Docker. It also checks that the infrastructure rules are loaded and
evaluate successfully.

Before writing changed files, the tool stores their prior contents and metadata
under `<state_dir>/monitoring/backups/<timestamp>/`, together with a `restore.json`
mapping. On failure it restores those files and the prior metrics settings. If
container deployment already started, reconcile the running stack with the
restored Compose configuration; on a first deployment, remove only the newly
created monitoring containers. Data volumes are never deleted by the tool.
Keep the backup directory private because it may contain old credentials.

### Move To Another Server

1. Commit the setup JSON, generated Compose file and monitoring configuration
   directories to your workspace repository. Review the diff before pushing.
2. Install Stacklab, Docker and the setup tool dependencies on the new host; clone
   the workspace. Update `workspace`, addresses and `host_label` if they changed.
   In existing mode also adapt the existing stack's own bind paths/networks.
3. Restore Stacklab's private state if migrating the whole application. For
   monitoring alone, either restore the token privately or let setup generate a
   new one; the new Prometheus instance will use the same token file automatically.
4. Run the same `--apply --deploy` command. It recreates the host settings from the
   versioned configuration; no installer prepared for the old host is needed.
5. Restore Prometheus/Grafana named volumes from a consistent backup if you need
   prior history or other saved Grafana state. Without those volumes, provisioning
   recreates the dashboard and datasource, and metric history starts fresh.

The setup state receipt and backup directory are not needed to reproduce the
configuration from Git. Tokens and measurement history are intentionally separate
from the versioned files.

## Infrastructure Alerts

[stacklab.rules.yaml](../../deploy/monitoring/stacklab.rules.yaml) is installed
beside `prometheus.yml` and mounted at `/etc/prometheus/stacklab.rules.yaml`.
Setup registers that file without removing existing `rule_files` entries or
duplicating a matching wildcard. Existing Stock rules and Alertmanager routing
remain in place. Rule changes are applied by running setup again.

The `stacklab-infrastructure` group includes three expected-target records with
the configured `host_label`. They let the availability alert detect a removed or
missing scrape job as well as `up == 0`. Each generated setup monitors one local
host; keep the expected-target labels aligned with the three scrape jobs.

| Condition | Threshold / hold time | Severity |
| --- | --- | --- |
| Expected host, Docker or Stacklab scrape missing/down | 2 minutes | Critical |
| CPU utilization | Above 90% for 15 minutes | Warning |
| Available RAM | Below 10% for 10 minutes | Warning |
| Available filesystem space | Below 15% for 30 minutes; below 5% for 5 minutes | Warning / critical |
| Free inodes | Below 10% for 15 minutes, when a finite inode count exists | Warning |
| Root filesystem read-only | 2 minutes | Critical |
| Hardware temperature | Above 85°C, or within 10°C of a lower hardware critical limit, for 10 minutes | Warning |
| Compose container OOM | Counter increased within 5 minutes | Critical |
| Stacklab readiness failed | 2 minutes | Critical |
| Stacklab HTTP 5xx or failed/timed-out job | Counter increased within 5 minutes | Warning |

Filesystem capacity alerts exclude virtual mounts and read-only filesystems.
For a filesystem with an intentionally smaller free-space reserve, setup accepts
`"filesystem_warning_thresholds": {"/mnt/storage": 0.10}`. Values are free-space
ratios greater than `0.05` and below `1`. Unlisted mounts retain the 15% warning;
the 5% critical threshold and inode/read-only protection remain unchanged. Keep
this setting in the setup JSON so subsequent setup runs preserve the policy.
Setup also applies these warning overrides to the filesystem utilization graph
and current utilization cards, keeping their thresholds aligned with the rules.
The free-space card shows the available bytes beside the utilization cards.

Temperature checks ignore readings outside 0–150°C. Missing optional hardware or
OOM metrics do not establish a healthy value. Exporter availability is not a
Docker healthcheck: these rules cannot detect every stopped or unhealthy
application without an inventory of expected services and application probes.

Corrected PCIe errors trigger a warning after more than 10 errors in a rolling
15-minute window, sustained for 5 minutes. This alert uses `keep_firing_for: 30m`
so brief drops below the threshold remain part of the same incident. Recovery is
reported only after 30 continuous minutes below the threshold, reducing repeated
firing/recovery notifications. Uncorrected PCIe errors retain their immediate
critical alert.

For a reviewed device-specific exception, setup accepts
`"pcie_correctable_ignored_errors": {"0000:01:00.0": ["RxErr"]}`. It applies
only to the configured `host_label` and exact PCI address. Those corrected error
types remain in metrics and Grafana but do not trigger this warning; any new
other corrected type on that device does, with the same 5-minute hold and
30-minute recovery delay. Other hosts/devices keep the default threshold. If an
ignored type's metric is missing, the aggregate warning remains enabled.
Uncorrected PCIe and NVMe/SMART alerts are unchanged. Error names are exact and
case-sensitive. `rules_for_host(assets, configuration(raw))` in `setup.py` renders
only the rules for a separately validated reload, without applying the full setup.

The dashboard shows the active infrastructure alert count and firing history for
the selected host, independent of the Compose project filter. An empty count
means the expected-target records are unavailable; it is not displayed as zero.
**Notifications require an Alertmanager with a configured receiver.** Setup
creates rules and dashboard visibility; it does not configure email, chat or
push notifications, and does not add an Alertmanager service. Prometheus itself
being down also requires an independent external availability check.

The separate application-alert panels include non-infrastructure rules for the
selected host and legacy rules with no `host` label. In multi-host installations,
an unassigned alert may belong to another host. These panels do not change
notification routing; using Grafana alone is a supported visibility-only setup.

### HTTP latency and WebSocket diagnostics

`stacklab_http_response_duration_seconds` excludes upgraded WebSocket connections,
so the response p95 is not inflated by connection lifetimes. The original
`stacklab_http_request_duration_seconds` retains its all-handler semantics for
existing consumers. `stacklab_websocket_connection_duration_seconds` measures
closed connection lifetimes separately. New histograms have no historical values
before the updated application first runs, and quantiles are empty without events.

`stacklab_websocket_failures_total{operation,reason}` categorizes unexpected errors
with bounded labels. Normal closure (1000), going away (1001), empty close frames
(1005), revoked sessions (1008), and intentional local shutdown are excluded.
Abrupt disconnects (1006), timeouts, protocol failures and transport errors remain
visible. Each failed connection is counted once. The warning log includes the
request ID, connection ID, operation, reason and close code, but no frame payload,
session cookie or peer-provided close reason. Match these IDs to the HTTP access
log; successfully upgraded requests are logged with status 101.

CPU throttling requires CFS counters, normally exposed for containers with CPU
quotas. A host with no quotas can legitimately show no data. The dashboard labels
that case as unavailable instead of converting missing measurements to zero.

The rules are tested with `promtool`, including transient restarts, missing jobs,
threshold hold times, invalid sensors, unsupported inode counts, counter resets
and recovery. Run the same check as CI:

```bash
docker run --rm -v "$PWD:/workspace:ro" -w /workspace --entrypoint /bin/promtool \
  prom/prometheus:v3.14.0 test rules scripts/monitoring/rules.test.yaml
```

## Manual Setup Reference

The remaining sections describe the individual steps for installations where the
operator manages host configuration through another provisioning system.

### Enable Stacklab Metrics

Use a build with the `/metrics` endpoint. On a package-managed Linux host:

```bash
sudo install -d -o stacklab -g stacklab -m 0750 /var/lib/stacklab/monitoring
sudo sh -c 'umask 077; openssl rand -hex 32 > /var/lib/stacklab/monitoring/metrics-token'
sudo chown stacklab:65534 /var/lib/stacklab/monitoring/metrics-token
sudo chmod 0440 /var/lib/stacklab/monitoring/metrics-token
```

The file owner permits Stacklab to read it; group 65534 permits the Prometheus
container's `nobody` user to read the bind-mounted file. Adjust the group if your
Prometheus container uses a different identity. Keep this file outside
`/srv/stacklab` and Git. Do not print it, put it in a scrape URL, or paste it into
the Grafana dashboard.

Add to `/etc/stacklab/stacklab.env`, then restart Stacklab:

```text
STACKLAB_METRICS_TOKEN_FILE=/var/lib/stacklab/monitoring/metrics-token
```

`/metrics` uses the main `STACKLAB_HTTP_ADDR` listener. Choose a scrape target
reachable from Prometheus: a host Docker-bridge address on an internal network,
or an HTTPS reverse-proxy address. A loopback-only listener cannot be reached
through `host.docker.internal` from a bridged container. Do not broaden the
application's listener to all interfaces just to enable monitoring.

The token grants access only to `/metrics`. Browser sessions do not grant scrape
access. Changing the configured token requires a Stacklab restart and recreation
of Prometheus if a single-file bind mount was replaced atomically.

See the [metrics contract](../api/service-metrics.md) for names and semantics.

## Add The Exporters And Scrape Jobs

[compose.exporters.yaml](../../deploy/monitoring/compose.exporters.yaml) is an
override for an existing Compose stack with a `prometheus` service and
`monitoring` network. Merge its services and the Prometheus secret mount into the
managed stack's main `compose.yaml`, or pass both files to Compose. Preserve the
existing project name, networks, and Prometheus/Grafana data volumes.

node_exporter uses the host PID/network namespaces and a read-only root mount so
it reports host interfaces and filesystems. Its listener binds only to Docker's
host gateway, normally `172.17.0.1`; set `MONITORING_HOST_GATEWAY` if it differs.
Its enabled collectors match the dashboard, avoiding unrelated storage/network
subsystem collectors. Virtual bridge/veth interfaces are excluded.
cAdvisor needs privileged cgroup/device access for Docker on Linux. It has no
published port and exports only the whitelisted Compose project/service labels,
not arbitrary container labels or environment variables. Both exporters are
excluded from Traefik routing.

Adapt [prometheus.scrape.yaml](../../deploy/monitoring/prometheus.scrape.yaml) to
your listener address and append the three jobs to your existing `scrape_configs`.
Keep the same `host` value on all three jobs. Retain the existing scrape interval
and retention policy; 15-second collection and 30-day retention work well for
this dashboard. Pull only the new exporter images when adding monitoring.

For manual installations, copy `stacklab.rules.yaml` beside `prometheus.yml`,
set the three expected-target records' `host` labels to the scrape jobs' host,
and add `/etc/prometheus/stacklab.rules.yaml` to `rule_files` unless an existing
wildcard already includes it. Ensure the rule file is mounted in Prometheus.

Validate the combined Compose and Prometheus configurations before deployment:

```bash
docker compose config --quiet
docker compose exec -T prometheus promtool check config /etc/prometheus/prometheus.yml
docker compose up -d --pull never prometheus node-exporter cadvisor
```

The first deployment recreates Prometheus to attach the secret mount; its named
data volume is preserved. For later configuration or rule edits, first ensure the
running container sees the intended files. Replacing a single-file bind mount's
host file atomically (for example, by renaming a new file over it) leaves the
container attached to the old inode. In that case, validate the replacement files
with `promtool` using a fresh mount, then recreate only Prometheus with
`docker compose up -d --no-deps --force-recreate --pull never prometheus`, preserving
its data volume. A reload cannot refresh that mount, and validation inside the
old container would only check the old file.

When the changed files are already visible inside the running container, validate
them and check that PID 1 is `prometheus`:

```bash
docker compose exec -T prometheus promtool check config /etc/prometheus/prometheus.yml
docker compose exec -T prometheus cat /proc/1/comm
docker compose exec -T prometheus sh -c 'wget -qO- http://127.0.0.1:9090/metrics | grep -E "^prometheus_config_last_reload_(successful|success_timestamp_seconds) "'
```

Record the last successful reload timestamp. Continue only if validation passes
and PID 1 is Prometheus; adapt the local URL above if its listener differs. Send
the signal from inside the container:

```bash
docker compose exec -T prometheus sh -c 'kill -HUP 1'
docker compose exec -T prometheus wget -qO- http://127.0.0.1:9090/-/ready
docker compose exec -T prometheus sh -c 'wget -qO- http://127.0.0.1:9090/metrics | grep -E "^prometheus_config_last_reload_(successful|success_timestamp_seconds) "'
```

Reload is asynchronous: repeat the read-only checks until readiness succeeds,
`prometheus_config_last_reload_successful` is `1`, and
`prometheus_config_last_reload_success_timestamp_seconds` advances. Also verify
the expected targets and rule groups in Prometheus. Signal delivery alone does
not confirm that the new configuration loaded; if the timestamp does not advance
or the success metric is `0`, inspect the reload error before proceeding.

Do not use `docker kill` or `docker compose kill` for this reload. Docker Engine
26.1.5 marks the container as manually stopped even when a handled `SIGHUP` leaves
it running; with `unless-stopped`, it can then remain stopped after a host or
daemon restart. Sending HUP through `exec` avoids that Docker API side effect.
See the [Prometheus reload documentation](https://prometheus.io/docs/prometheus/latest/management_api/#reload)
and [Docker signal handling](https://github.com/moby/moby/blob/v26.1.5/daemon/kill.go#L83-L90).

## Provision And Verify The Dashboard

Place `stacklab-overview.json` under the existing provisioned dashboard directory,
for example `grafana/dashboards/Homelab/stacklab-overview.json`. A provider with
`foldersFromFilesStructure: true` creates the folder automatically. Grafana picks
up the file at its configured polling interval; its default home dashboard can
remain unchanged.

Verify all three targets are `UP` in Prometheus, then open
`/d/stacklab-overview` in Grafana. The top row distinguishes successful collection
from Stacklab readiness. Rates need at least two samples; p95 and average job
duration can be empty when no requests/jobs occurred in the selected window.
Temperature panels require available hwmon sensors; only readings within 0–150°C
are plotted, so invalid firmware readings do not distort the scale. Filesystems
without a finite inode count are omitted from the inode panel. OOM series depend on
cAdvisor/kernel support. Container CPU uses percent of one core, so a container
using multiple cores can exceed 100%. Working-set memory differs from process
RSS. HTTP p95 includes WebSocket handlers when they close.
Containers using host networking share host network counters; their throughput
cannot be attributed exclusively to one container. The dashboard makes this
limitation visible above the network panels. The same applies to containers
sharing another container's network namespace. Use the host network panel for
host totals, and do not sum the container series. A missing CPU throttling graph
is expected without CPU quotas or when CFS counters are unavailable.

Source and credential changes should be backed up before deployment. To roll
back, restore the previous Compose/scrape configuration, remove only the two
exporter services, restore the prior dashboard file if present, and recreate
Prometheus with its original named volume. Never use `docker compose down -v`.
Disable Stacklab scraping by removing its token-file setting and restarting the
service. Filesystem metadata and the token should retain their original ownership
and permissions when restored.

The dashboard JSON is generated by
[generate-dashboard.py](../../scripts/monitoring/generate-dashboard.py), which
uses only Python's standard library. Regenerate it after editing panel definitions.

## Optional Hardware Reliability Collection

Enable `"hardware_monitoring": true` in the setup JSON to attach the
`stacklab_hardware_monitoring="true"` label to the node-exporter target and read
textfiles from `/var/lib/node_exporter/textfile_collector` on the host. The label
lets Prometheus alert when the entire hardware metrics file disappears, including
before the first successful collection. The default is `false`; no optional
hardware service is installed or expected by the basic setup.

The bundled `hardware-metrics.py` collects every minute:

- PCIe AER totals and corrected-error types from sysfs, without double-counting
  root-port forwarded errors;
- Btrfs read/write/flush/corruption/generation errors and missing-device state
  from `/sys/fs/btrfs/*/devinfo/*` (requires kernel `error_stats` support);
- SMART health, critical-warning bits, media errors, error-log entries, unsafe
  shutdowns, temperature, endurance used and spare capacity for explicitly
  selected NVMe controllers, using `smartctl --json --health --attributes`.

This is read-only collection: it does not reset counters, run self-tests, scrub
filesystems or change firmware/power settings. Only NVMe controller paths such as
`/dev/nvme0` are accepted; ATA/SATA and USB disks are not polled or woken. The
collector exports neither disk serial numbers nor raw logs. SMART read failures
and timeouts have separate collection-failure metrics; a disk reporting failed
health is still a successful read, not a discarded sample.

On Debian/Ubuntu install `smartmontools`. The optional `nvme-cli`, `pciutils` and
`btrfs-progs` packages are useful for later diagnosis. `smartd` is independent of
this collector and is not required; leave its notification policy under the
operator's control. The collector itself sends no notifications; optional
Alertmanager delivery into Stacklab is described below.

Install from a release package as root (for a tarball, replace
`/usr/lib/stacklab/monitoring` with its extracted `monitoring` directory):

```bash
sudo install -d -m 0755 /usr/local/lib/stacklab-monitoring /var/lib/node_exporter/textfile_collector
sudo install -m 0644 /usr/lib/stacklab/monitoring/hardware-metrics.py /usr/local/lib/stacklab-monitoring/hardware-metrics.py
sudo install -d -m 0755 /etc/stacklab
sudo install -m 0644 /usr/lib/stacklab/monitoring/assets/hardware-monitoring.example.json /etc/stacklab/hardware-monitoring.json
sudo install -m 0644 /usr/lib/stacklab/monitoring/assets/stacklab-hardware-metrics.service /usr/lib/stacklab/monitoring/assets/stacklab-hardware-metrics.timer /etc/systemd/system/
```

Edit `/etc/stacklab/hardware-monitoring.json` to select existing NVMe controllers
(up to eight), or set `"nvme_devices": []` for PCIe/Btrfs-only collection. Keep
this config and the Python program root-owned: the systemd collector needs root
to read NVMe health and Btrfs sysfs, while node-exporter stays unprivileged with
read-only host access. Then start and validate collection:

```bash
sudo systemctl daemon-reload
sudo systemctl start stacklab-hardware-metrics.service
sudo systemctl enable --now stacklab-hardware-metrics.timer
sudo systemctl status stacklab-hardware-metrics.timer
```

Set `"hardware_monitoring": true` in the main setup JSON and reapply the
monitoring setup with `--apply --deploy`. Grafana adds **Hardware reliability**
and **Host reliability** sections. The collector atomically publishes
`stacklab-hardware.prom`; no partial textfiles are scraped. Missing, stale or
unsupported data is displayed as unavailable, not as healthy/zero. Collection
freshness and per-component read failures are themselves monitored. The service
has a 100-second timeout; each NVMe read is limited to 10 seconds.

The standard node-exporter configuration also enables EDAC, vmstat and PSI for
memory-controller errors, host OOM kills and memory/I/O stalls. EDAC panels are
normally empty without supported ECC hardware/drivers. Network error/drop
panels use existing host-interface counters; drops alone do not trigger alerts.

Hardware alerts use the existing infrastructure group and Grafana alert panels:

| Condition | Severity / delay |
| --- | --- |
| More than 10 corrected PCIe errors / 15m | warning after 5m |
| New uncorrected PCIe, NVMe media, Btrfs or EDAC error; host OOM | critical, recent 15m |
| Failed NVMe health, critical-warning bits or low spare capacity | critical after 1m |
| NVMe endurance used ≥90% | warning after 10m |
| New unsafe NVMe shutdown | warning, recent 15m |
| Missing Btrfs device | critical after 1m |
| Hardware output older than 3m or absent | warning after 2m |
| Hardware read failure | warning after 2m |
| Node collector/textfile parse failure | warning after 5m |
| Full memory stalls >10% | warning after 5m |
| Full I/O stalls >20% | warning after 15m |
| More than 10 network errors / 5m | warning after 5m |

Historical error totals alone do not trigger new-event alerts. Prometheus
`increase` is an estimate, handles counter resets and cannot reliably recover
increments during monitoring outages or before its first sample. NVMe error-log
entries may reflect unsupported commands rather than damaged media, so they are
graphed without a generic disk-failure alert. SMART health and critical warnings
are current states; endurance is a manufacturer estimate, not free disk space.

For rollback, set `hardware_monitoring` back to `false`, reapply setup, then stop
and disable `stacklab-hardware-metrics.timer`. Keep earlier monitoring config
backups and collected history; do not reset the kernel or disk counters.

## Optional Alertmanager Delivery To Stacklab

Enable monitoring notifications in Settings → Notifications, set the exact
`host` label used above and generate the ingest token. Store that token outside
Git in a file readable only by Alertmanager, then mount it read-only at
`/run/secrets/stacklab-notification-token`. This credential is separate from
`/metrics` authentication. Rotation invalidates the old token.

Merge this fragment into the existing Alertmanager configuration, preserving
its default receiver and other routes. Replace `server` and the Stacklab origin
with values reachable from Alertmanager. `existing-default` names the receiver
already configured on your installation.

```yaml
route:
  receiver: existing-default
  routes:
    - receiver: stacklab
      matchers:
        - 'stacklab_monitoring="true"'
        - 'host="server"'
      group_by: [host, alertname, instance, device, mountpoint]
      group_wait: 30s
      group_interval: 5m
      repeat_interval: 6h

receivers:
  - name: stacklab
    webhook_configs:
      - url: https://stacklab.example/api/integrations/alertmanager/events
        send_resolved: true
        http_config:
          authorization:
            type: Bearer
            credentials_file: /run/secrets/stacklab-notification-token
```

Validate the merged file with `amtool check-config` and check its reload result.
If Prometheus is not already connected to Alertmanager, add its reachable
address under Prometheus `alerting.alertmanagers` and validate that file too.
Receiver/authentication fields follow the
[Alertmanager configuration reference](https://prometheus.io/docs/alerting/latest/configuration/).
The Stacklab setup script does not create an Alertmanager container, secret
mount or route automatically.

The receiver requires `host` and `stacklab_monitoring="true"`, accepts known
bundled alert names, rejects truncated payloads and permits at most 100 alerts
per request. Keep resource grouping small enough for that limit. Unknown rule
names are ignored; `StacklabJobFailures` is owned by native job notifications.

Disk space and inode alerts include the mountpoint in both firing and resolved
summaries, for example `Low filesystem space on server (/mnt/storage).`
Stacklab omits the mountpoint if the label is missing or fails validation.
Minimal privacy mode hides the host and mountpoint in outgoing messages.

Repeated firing webhooks use the same source occurrence and do not send a new
push for every Alertmanager repeat interval. Recovery goes only to targets with
provider-accepted or in-flight firing attempts that remain enabled by current
policy. In-flight requests cannot be recalled or strictly ordered against
recovery; conservative selection can send recovery even if firing later fails.

Test a controlled firing/resolved pair, check delivery history and confirm the
notification on the device. Provider acceptance does not prove display. A
resolved rule reports that it stopped firing; missing evidence must not be
interpreted as a healthy disk.

Configure a separate receiver and availability/dead-man check **outside this
host** for Stacklab or total-host outages. A webhook back to stopped Stacklab
cannot report its outage, and local Alertmanager stops with its host. The
backup-protection heartbeat measures fresh usable copies, so keep it separate
from process availability. No live monitoring configuration is deployed by
writing this documentation.
