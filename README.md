# OpenEverest Plugin Bench

Plugin Bench is an OpenEverest plugin that benchmarks database instances. Start
a run from an instance's **Performance Benchmark** tab or through the backend
API. Each run executes as a temporary Kubernetes Job, and its settings, logs,
and metrics are kept as run history.

## Supported benchmarks

All drivers are enabled by default in the Helm chart. Each driver's README
covers its options, defaults, and dataset reuse rules.

| Driver | Tool and workload | Metrics | Data on the target | Details |
| --- | --- | --- | --- | --- |
| `pgbench` | pgbench, built-in TPC-B-like script | `tps`, `latency_avg` | Initialization drops and recreates pgbench tables. | [pgbench runner](runners/pgbench/README.md#plugin-bench-usage) |
| `sysbench` | Sysbench `oltp_read_write` (MySQL) | `tps`, `latency_avg` | Preparation creates tables; they remain after the run. | [Sysbench runner](runners/sysbench/README.md#plugin-bench-usage) |
| `mariadb` | Sysbench `oltp_read_write` (MariaDB) | `tps`, `latency_avg` | Same as Sysbench. | [Sysbench runner](runners/sysbench/README.md#mariadb) |
| `go-ycsb` | go-ycsb Workload A (MongoDB) | `ops_per_second`, `latency_avg` | Loading fills a collection in `ycsb`; it remains after the run. | [go-ycsb runner](runners/go-ycsb/README.md#plugin-bench-usage) |
| `hammerdb` | HammerDB TPROC-C (PostgreSQL, MySQL) | `nopm`, `tpm`, average latency per transaction type | Schema build needs an existing, empty database. | [HammerDB runner](runners/hammerdb/README.md#plugin-bench-usage) |
| `valkey` | Memtier, 90% GET and 10% SET | `ops_per_second`, GET/SET rates, `latency_avg`, `latency_p95`, `latency_p99` | Seeds keys under a per-run prefix and removes them afterwards. | [Valkey runner](runners/valkey/README.md#plugin-bench-usage) |

TPM from HammerDB is not comparable with pgbench or Sysbench TPS.

## How it works

The plugin backend coordinates a benchmark run:

1. Resolve authorized connection details for the selected instance through the
   OpenEverest API, using the caller's permissions.
2. Pick the database: the one entered in the form, otherwise the instance's
   default database (the provider's `database` connection key, or the database
   in its connection URI). go-ycsb uses only `ycsb`, and Valkey only `0`.
3. Validate the driver's options and connection details, and create a temporary
   Secret containing the password, connection URI, or TLS material.
4. Create a Kubernetes Job with the driver's runner image and settings.
5. Wait for the Job and collect the runner logs and optional structured metrics.
6. Delete the Job and the temporary Secret.

## Using the benchmark tab

### Find an instance

Open **Performance Benchmark** in the sidebar to list accessible instances in
the host's current Kubernetes cluster. Only providers supported by an enabled
driver appear. Select an instance or **Benchmark** to open its benchmark tab;
use **Retry** if discovery fails. Discovery uses your OpenEverest permissions
and reads instance metadata without requesting database credentials.

Open a supported instance's **Performance Benchmark** tab. Its provider determines
which drivers are offered; the first one is preselected:

| Instance provider | Drivers |
| --- | --- |
| `provider-cloudnative-pg`, `provider-percona-postgresql` | pgbench, HammerDB |
| `percona-server-mysql`, `percona-xtradb-cluster` | Sysbench, HammerDB |
| `mariadb` | Sysbench (MariaDB) |
| `percona-server-mongodb` | go-ycsb |
| `valkey` | Memtier (Valkey) |

The tab checks `/api/status` and only offers drivers enabled on the
backend. If none are enabled for the provider, run lookup remains available.

### Shared settings

Database, **Job resources**, and **Job placement** are shared settings. For SQL
drivers, a blank database uses the instance default when available; otherwise
enter an existing database name. Use a disposable benchmark database.

For both `percona-server-mysql` and PXC (`percona-xtradb-cluster`), a database
name is required because neither provider supplies a default. Create the
database before starting the benchmark; table preparation does not create it.

**Job placement** adds node-affinity rules for a single run on top of the
deployment's node selector; see [Runner placement](#runner-placement).

Each driver's options, defaults, and dataset reuse rules are described in its
runner README:
[pgbench](runners/pgbench/README.md#plugin-bench-usage),
[Sysbench and MariaDB](runners/sysbench/README.md#plugin-bench-usage),
[go-ycsb](runners/go-ycsb/README.md#plugin-bench-usage),
[HammerDB](runners/hammerdb/README.md#plugin-bench-usage), and
[Valkey](runners/valkey/README.md#plugin-bench-usage).

### Results

Each accepted run has its own card and polls for status every two seconds until
completion. Completed cards show the driver, configured runner image, effective
options, and a metrics table. **Raw logs** expands the captured output; a
**Truncated** badge identifies output that reached the backend limit. Missing or
invalid metrics show **Structured metrics unavailable** while preserving the
run's status and logs. Failed runs show their error alongside any available results.

### History and lookup

**History** lists the instance's 20 most recent runs, newest first, with the
tool, status, duration, and metrics (or the error of a failed run). It reloads
when you start a run and when that run finishes; **Refresh** reloads it on
demand. **View** opens a run as a card with its full results and logs; runs
already shown are marked **Shown**. When history is kept only in memory, the
section says so. See [run history storage](#run-history-storage).

Use **Look up a benchmark run** to retrieve a stored run by ID. Looking up an
already displayed ID does not add a duplicate card. Records remain subject to the
configured [run history storage](#run-history-storage).

## Backend API

All endpoints require an OpenEverest bearer token. The backend checks the
caller's access to the target instance through OpenEverest.

| Endpoint | Purpose |
| --- | --- |
| `POST /api/runs` | Start a benchmark run. |
| `GET /api/runs/{id}` | Read one run's status, settings, logs, and metrics. |
| `GET /api/runs?k8sCluster=…&namespace=…&instance=…` | List one instance's recent runs. |
| `GET /api/status` | Report backend readiness and enabled drivers. |

A run request names the target, the driver, and the driver's options. Resources
and node affinity are optional shared fields:

```json
{
  "target": {"k8sCluster": "main", "namespace": "default", "instance": "my-postgres"},
  "database": "bench",
  "driver": "pgbench",
  "options": {"durationSeconds": 60, "clients": 4, "threads": 2, "scale": 1, "initialize": false}
}
```

### Start a run

New clients submit `driver` and a driver-specific `options` object to
`POST /api/runs`. Target, database, resources, and node affinity remain shared
request fields. The driver applies defaults, validates options, and records the
effective configuration and configured runner image for later inspection.

Request examples and option rules for each driver:

- pgbench: [request contract](docs/runner-result-contract.md#request-and-effective-settings)
- Sysbench and MariaDB: [Sysbench runner](runners/sysbench/README.md#api-request)
- go-ycsb: [go-ycsb runner](runners/go-ycsb/README.md#api-request)
- HammerDB: [HammerDB request contract](docs/runner-result-contract.md#hammerdb-requests)
- Valkey: [Valkey runner](runners/valkey/README.md#api-request)

### Read a run

`GET /api/runs/{id}` returns status, effective settings, bounded log output, and
optional numeric metrics. Access requires authorization for the stored target.
Missing or invalid metrics do not turn a successful benchmark into a failed run.
The frontend submits the explicit driver/options envelope and displays these
effective settings and metrics.

### List an instance's runs

`GET /api/runs?k8sCluster=…&namespace=…&instance=…` lists one instance's runs,
newest first. `limit` is optional (default 20, maximum 100). The caller's access
to the instance is verified through OpenEverest before history is read. Entries
contain status, timestamps, effective settings, metrics, and errors but omit
runner output; fetch a single run for its logs. Both run responses include the
target's `databaseType` as reported by OpenEverest.

### Backend status

`GET /api/status` returns generic backend readiness with `status`, `runnerReady`,
`storage` (`ephemeral` for in-memory history, `postgresql` when persistent),
`message`, and a sorted `drivers` array of enabled driver IDs, such as
`["go-ycsb", "hammerdb", "pgbench", "sysbench", "valkey"]`. Disabled drivers are
excluded. The former PostgreSQL-only `database` field has been removed. This
endpoint does not test database connectivity or runner-image availability.

See [the request and runner result contracts](docs/runner-result-contract.md)
for payloads, defaults, compatibility, and metrics transport details.

## Requirements

An OpenEverest installation and a provider for the selected database type are
required when running the plugin in a cluster.

The backend Pod and runner Jobs meet the `restricted` Pod Security Standard.
Images use numeric non-root users and no Pod sets fixed UIDs, GIDs or
`fsGroup`, so OpenShift's default `restricted-v2` SCC can assign IDs from the
namespace range. Runner images write only to `/tmp`.

For local development, install:

- Docker
- kubectl
- Helm
- k3d
- Tilt
- Go
- Node.js and npm

## Configuration

Helm values configure the benchmark drivers, run timeouts, runner placement,
and run history storage.

### Drivers and runner images

Configure enabled benchmark drivers and their runner images through Helm:

```yaml
drivers:
  pgbench:
    enabled: true
    image:
      repository: ""
      tag: ""
      pullPolicy: ""
  sysbench:
    enabled: true
    image:
      repository: ""
      tag: ""
      pullPolicy: ""
  go-ycsb:
    enabled: true
    image:
      repository: ""
      tag: ""
      pullPolicy: ""
  hammerdb:
    enabled: true
    image:
      repository: ""
      tag: ""
      pullPolicy: ""
    executionTimeout: 30m
  valkey:
    enabled: true
    image:
      repository: ""
      tag: ""
      pullPolicy: ""
    executionTimeout: 12m
```

Empty image fields use the defaults below after any legacy pgbench overrides.
With no overrides, pgbench uses
`ghcr.io/openeverest/plugin-bench-pgbench:<appVersion>` and `IfNotPresent`.
`appVersion` comes from the chart being installed, including metadata set by
`helm package --app-version` during a release.

All drivers are enabled by default and use their matching release images.
To use a custom Sysbench image, override its repository or tag:

```yaml
drivers:
  sysbench:
    enabled: true
    image:
      repository: registry.example.com/team/plugin-bench-sysbench
      tag: tested-version
      pullPolicy: IfNotPresent
```

The example registry and tag are placeholders for an image you supply. Empty
Sysbench image fields resolve to
`ghcr.io/openeverest/plugin-bench-sysbench:<appVersion>` and `IfNotPresent`;
the release workflow publishes the matching image alongside the chart.

| Image field | First choice | Deprecated pgbench fallback | Default |
| --- | --- | --- | --- |
| Repository | `drivers.<id>.image.repository` | `runner.image.repository` | `ghcr.io/openeverest/plugin-bench-<id>` |
| Tag | `drivers.<id>.image.tag` | `runner.image.tag` | Chart `appVersion` |
| Pull policy | `drivers.<id>.image.pullPolicy` | `runner.image.pullPolicy` | `IfNotPresent` |

Precedence applies independently to each field. For example, this pins just the
pgbench runner version while inheriting its repository and pull policy:

```yaml
drivers:
  pgbench:
    image:
      tag: "0.1.0"
```

Legacy `runner.image` overrides apply only to pgbench. Migrate them to
`drivers.pgbench.image` when updating your values. Shared resources, timeouts,
node selectors, and tolerations remain under `runner`; the backend Deployment's
own image remains under the top-level `image` settings.

Helm serializes the resolved settings into one backend environment variable.
For a chart with `appVersion: 0.2.0`:

```json
{"go-ycsb":{"enabled":true,"image":"ghcr.io/openeverest/plugin-bench-go-ycsb:0.2.0","imagePullPolicy":"IfNotPresent"},"hammerdb":{"enabled":true,"image":"ghcr.io/openeverest/plugin-bench-hammerdb:0.2.0","imagePullPolicy":"IfNotPresent","executionTimeout":"30m"},"pgbench":{"enabled":true,"image":"ghcr.io/openeverest/plugin-bench-pgbench:0.2.0","imagePullPolicy":"IfNotPresent"},"sysbench":{"enabled":true,"image":"ghcr.io/openeverest/plugin-bench-sysbench:0.2.0","imagePullPolicy":"IfNotPresent"},"valkey":{"enabled":true,"executionTimeout":"12m","image":"ghcr.io/openeverest/plugin-bench-valkey:0.2.0","imagePullPolicy":"IfNotPresent"}}
```

The variable is named `BENCHMARK_DRIVERS`. Each entry requires an explicit
`enabled` boolean. Enabled entries require a nonempty image reference, and pull
policy must be `Always`, `IfNotPresent`, or `Never` (omitted/empty defaults to
`IfNotPresent`). Only drivers compiled into the backend can be enabled; adding
a Helm entry does not install an implementation. The compiled drivers are
pgbench, Sysbench, MariaDB, go-ycsb, HammerDB, and Valkey. At least one must
remain enabled with a usable image. When supplied, `executionTimeout` must be a
duration representing a positive whole number of seconds, such as `30m`; zero
and negative values are rejected.

For deployments setting environment variables directly, `RUNNER_IMAGE` and
`RUNNER_IMAGE_PULL_POLICY` remain deprecated pgbench fallbacks **only when
`BENCHMARK_DRIVERS` is absent**. In that legacy mode, `RUNNER_IMAGE` is required
and pull policy defaults to `IfNotPresent`. A present payload is authoritative:
empty/malformed JSON, unknown fields, unknown enabled drivers, or no enabled
drivers stop startup instead of falling back to legacy variables. Explicit
disablement is never reversed by a legacy image setting.

Each runner's environment variables are documented in its README:
[pgbench](runners/pgbench/README.md#configuration),
[Sysbench](runners/sysbench/README.md#configuration),
[go-ycsb](runners/go-ycsb/README.md#runner-configuration),
[HammerDB](runners/hammerdb/README.md#environment), and
[Valkey](runners/valkey/README.md#configuration). The backend passes
passwords, connection URIs, and TLS material through Secret references and
ordinary settings as environment values.

### Timeouts

- `runner.executionTimeout` (`BENCHMARK_EXECUTION_TIMEOUT`, default `5m`) bounds
  the whole run: scheduling, image startup, connection setup, and preparation.
  A driver's duration option limits only the measured phase.
- `drivers.<id>.executionTimeout` overrides it for one driver; empty inherits the
  shared limit. HammerDB defaults to `30m` and Valkey to `12m` (its runner has a
  10-minute limit for seeding and measurement). For example:
  `--set drivers.hammerdb.executionTimeout=45m`.

### Runner placement

Pin every runner Job to dedicated nodes with `runner.nodeSelector` and
`runner.tolerations`:

```yaml
runner:
  nodeSelector:
    node-role/benchmark: "true"
  tolerations:
    - key: dedicated
      operator: Equal
      value: benchmark
      effect: NoSchedule
```

Invalid values stop the backend at startup. Users can add node rules for a single
run under **Job placement**; they are sent as `nodeAffinity`, so a node must
satisfy both.

### Scheduling failures

If a runner Pod stays `Unschedulable` for `runner.schedulingGracePeriod`
(`BENCHMARK_SCHEDULING_GRACE_PERIOD`, default `2m`), the run fails and its Job and
Secret are removed. Users see a generic "could not be scheduled" message; the
scheduler's details, which reveal node counts and taints, go to the backend log.

The period starts at the first rejection, not at submission, and resets when
scheduling recovers or the Pod is replaced. It does not limit runtime or image
pulls. Leave time for autoscalers to add nodes, or set `"0"` to disable it.

### Run history storage

By default, run history lives in backend memory: it is lost on restart, and
completed runs expire after one hour. To keep it, use a PostgreSQL database, for
example one provisioned with OpenEverest:

1. Create a database (such as `benchmarks`) and an account that can create
   tables in it.
2. Create a Secret with its URI in the plugin's namespace. Secrets from other
   namespaces must be copied there:

   ```bash
   kubectl -n everest-system create secret generic plugin-bench-history \
     --from-literal=uri='postgresql://bench:<password>@<host>:5432/benchmarks?sslmode=require'
   ```

3. Enable PostgreSQL storage:

   ```yaml
   storage:
     type: postgresql
     postgresql:
       existingSecret: plugin-bench-history
       uriKey: uri
   ```

- On startup, the backend applies its schema migrations and refuses a schema
  created by a newer release. An unreachable database or invalid URI stops
  startup instead of falling back to memory.
- Each database belongs to one installation (Helm release). Give each one its own
  database or schema, for example with `search_path=<schema>` in the URI.
- Runs store their target, database type, driver, options, resources, status,
  timestamps, and redacted logs, never credentials. Metrics are stored one row
  per name and unit in `benchmark_run_metrics`, so runs can be compared with SQL.
- History is kept until you delete it; there is no automatic retention yet.
  Avoid benchmarking the database that stores it.

#### Restart recovery

Runs cannot resume after a backend restart, because redacting their logs needs
credentials that only the previous process had. On startup, the backend marks
them `failed` and deletes that release's leftover runner Jobs and Secrets
(labeled `app.kubernetes.io/managed-by=plugin-bench` and
`app.kubernetes.io/instance=<release name>`). Failed cleanup is retried in the
background, and resources from runs started after the restart are never touched.

This assumes one backend per installation: the chart uses the `Recreate`
strategy and rejects `replicaCount` values other than 1.

## Development

### Local environment

Create the development cluster and start the Tilt environment:

```bash
make dev-up
```

If the cluster already exists, run:

```bash
tilt up -f dev/Tiltfile
```

Tilt builds the frontend, backend image, and pgbench, Sysbench, go-ycsb, HammerDB,
and Valkey runner images. It injects each runner's repository and tag
through `drivers.<id>.image.repository` and `drivers.<id>.image.tag`. Runner images
are used when the coordinator starts benchmark Jobs; no published runner image
is needed for this flow.

Set `BENCH_STORAGE=postgresql` in `dev/.env` to deploy a disposable PostgreSQL
and store run history there, which lets you exercise persistence and restart
recovery locally. Its data is lost when that Pod is replaced.

### Tests

```bash
npm ci
npm run test:form
npm run test:components
npm run test:submission
npm run test:status
npm run test:polling
npm run test:result
npm run build

cd backend && go test ./...
cd backend && go vet ./...
# PostgreSQL storage integration tests (skipped unless the URI is set):
cd backend && PLUGIN_BENCH_TEST_POSTGRES_URI='postgres://user:pass@localhost:5432/db?sslmode=disable' go test ./internal/pgstore/ .

helm lint charts/plugin-bench/
docker build -t plugin-bench-pgbench:dev runners/pgbench
docker build -t plugin-bench-sysbench:dev runners/sysbench
docker build -t plugin-bench-go-ycsb:dev runners/go-ycsb
docker build -t plugin-bench-hammerdb:dev runners/hammerdb
docker build -t plugin-bench-valkey:dev runners/valkey
```

Both PR CI and release builds run these frontend test suites before building the
bundle. Component tests include the complete submission/polling/results and run
lookup workflows with mocked API responses, including concurrent cards and
cancellation on unmount or target changes. Each runner README describes its
image checks and integration tests.

For a live check after starting Tilt, use a disposable supported database:

1. Start a short run and confirm the POST contains `driver` and nested `options`.
2. Confirm polling reaches a terminal status and stops. Check effective options,
   metrics, and expandable logs; look up the same ID and confirm no duplicate card.
3. Start two runs and confirm both cards retain their own status and results.
4. Leave the tab during a run and confirm status requests stop. A missing run ID
   should pause status checks with a clear error rather than resubmit a benchmark.

For Sysbench, prepare a small fresh dataset, then repeat with preparation off
and matching table settings. Preparing the same tables again should fail clearly.
For go-ycsb, load a fresh collection, then repeat with loading off and the same
collection and record count. For HammerDB, build the schema in an empty
database, then repeat with the build off and the same warehouse count.

### Releasing

Push a `vX.Y.Z` tag, or `vX.Y.Z-<pre-release>` for a pre-release, to run the
release workflow. It publishes:

- `ghcr.io/openeverest/plugin-bench`, `ghcr.io/openeverest/plugin-bench-pgbench`,
  `ghcr.io/openeverest/plugin-bench-sysbench`, `ghcr.io/openeverest/plugin-bench-go-ycsb`,
  `ghcr.io/openeverest/plugin-bench-hammerdb`, and `ghcr.io/openeverest/plugin-bench-valkey`
  images for `linux/amd64` and `linux/arm64`
- the `oci://ghcr.io/openeverest/charts/plugin-bench` Helm chart
- a GitHub release with the chart archive and release notes

The workflow tests all five runners from their built AMD64 archives before
publishing. Release notes include each image reference and digest.

GHCR creates new packages as private, so the first release fails at the
"Verify public access" step. Make each new package, including
`plugin-bench-sysbench`, `plugin-bench-go-ycsb`, `plugin-bench-hammerdb` and
`plugin-bench-valkey`, public in its GHCR package settings, then re-run the
failed job. Publishing is idempotent, so re-runs are safe.

### Project structure

```text
src/                         React frontend
backend/                     Go backend
backend/internal/everest/    OpenEverest API client
backend/internal/driver/     Driver contracts, registry, workload preparation
backend/internal/coordinator Kubernetes Job and Secret orchestration
backend/internal/runnerresult Generic runner metrics decoder
backend/internal/api/storetest Shared run store conformance tests
backend/internal/pgstore/    PostgreSQL run history storage and migrations
runners/pgbench/             pgbench runner image
runners/sysbench/            MySQL Sysbench runner image
runners/go-ycsb/             MongoDB go-ycsb runner image
runners/hammerdb/            Standalone PostgreSQL/MySQL HammerDB runner image
runners/valkey/              Valkey Memtier runner image
charts/plugin-bench/         Helm chart and Plugin resource
dev/                         Tilt and k3d configuration
docs/                        Request and runner result contracts
spec.md                      Initial MVP specification
```

The benchmark tab is built with MUI and themed from the host through
`@openeverest/plugin-theme`. The backend uses a shared driver interface with
pgbench, Sysbench, go-ycsb, HammerDB, and Valkey implementations. Additional
benchmark tools can supply their own option validation and workload preparation
while sharing the Kubernetes execution lifecycle.

## Acknowledgements

Plugin Bench started as a CNCF LFX Mentorship project in Term 3 2026 and is
actively maintained. Issues and pull requests are welcome.

- Mentee: Abdul Moiz Hussain ([@amh1k](https://github.com/amh1k))
- Mentor: Sergey Pronin ([@spron-in](https://github.com/spron-in))

## License

Licensed under the Apache License 2.0. See [LICENSE](LICENSE).
