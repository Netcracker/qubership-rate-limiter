# Agent instructions

This repository holds qubership-rate-limiter: an Envoy rate limit service, a Kubernetes operator that compiles
`RateLimitPolicy` resources into the service's configuration, the Helm charts, and the tests of all three.

This file is written by hand and is its own source: there is no `.apm/` directory. It is an exception to the deployed
`apm-authoring` rule and skill: edit it directly, and do not run `apm compile`, which overwrites it.

## Modules

- The repository has two Go modules: the root `go.mod` and `engine/go.mod`. `./...` in the root does not see `engine/`.
  `api/manifest`, `tests/charts`, and `tests/e2e-go` belong to the root module only.
- Packages under `service/` must not import `k8s.io/client-go` or `sigs.k8s.io/controller-runtime`.
  `make build-service` fails when the binary depends on either.

## Commands

Run the commands of a row after the change in its first column. First prepare the shell: see the first detail below.

| After changing | Run | Passes when |
| --- | --- | --- |
| Any Go code | `go test ./...`, then `cd engine && go test ./...` | both exit with code 0 |
| Any Go code, before a commit | `make vet`, then `make lint` | both exit with code 0, no findings |
| `operator/` or `api/` | `make setup-envtest`, then `REQUIRE_ENVTEST=1 go test ./...` | exits with code 0 |
| The Redis store or `records` | the two Redis commands below, with Docker or `REDIS_ADDR` | code 0, no Redis skip |
| `tests/e2e-go` | `go test -tags e2e -run '^$' ./tests/e2e-go` | the package compiles, no cluster needed |
| Gateway behavior | `make test-e2e-go`, only on a disposable cluster: see below | code 0, suites of the change ran |
| `helm-templates/`, `tests/charts` | `make helm-lint`, `make promtool`, then the chart tests below | all exit 0 |
| Before opening a pull request | `make test` | exits with code 0, then check `git status` |

Details that decide whether a result counts:

- Before any `go test` or `make test`, run `unset USE_EXISTING_CLUSTER REDIS_ADDR` in the same shell and read
  `go env GOFLAGS`. If its tags include `e2e`, also run `export GOFLAGS=-tags=`: clearing the variable is not enough,
  because `go env -w` can have saved the value. Otherwise the envtest suites can change the cluster of the current
  kubeconfig context, even with `REQUIRE_ENVTEST=1`, the load test can write to a shared Redis, and `./...` and
  `make test` can run the cluster tests.
  With `REDIS_ADDR` unset, `go test ./...` in either module and `make test` can start Redis containers.
  If Docker runs on a remote host, `records` can write to an unrelated Redis on the same local port. Before either
  Redis suite uses Docker, check the active context and any `DOCKER_CONTEXT` or `DOCKER_HOST` overrides. Use Docker
  only if each suite can reach its own container through a port bound to loopback on the test machine.
  Otherwise, keep `docker` off `PATH` for general checks and use `REDIS_ADDR` for any required Redis checks below.
- If the effective `GOFLAGS` filter tests or prevent them from running, run the checks without those flags.
  For example, inherited `-run` or `-skip` flags can exclude the Redis tests. Keep the explicit `-run '^$'` for
  the E2E compile check.
- With `USE_EXISTING_CLUSTER` unset and no binaries configured or detected, the envtest suites skip if
  `REQUIRE_ENVTEST` is empty or unset. Any nonempty value, including `0`, makes them fail. An invalid asset path can
  fail startup. `make setup-envtest` downloads the binaries into `bin/` and needs internet on the first run.
- The Redis suites skip without `REDIS_ADDR` or Docker, and only `-v` shows the skip. Run
  `cd engine && go test -v -count=1 ./store/redis`, then, in the root, `go test -v -count=1 ./service/internal/records`.
  Set `REDIS_ADDR` for these two commands only, and only to a disposable Redis. They pass when both exit with code 0
  and the output has no `REDIS_ADDR is not set`.
- A standalone Redis does not test Redis Cluster behavior. After changing a scan across masters or the keys of a
  `records` script, require both Redis Cluster tests in the `Build` workflow to pass. For a local check instead,
  use an existing disposable Redis Cluster with multiple masters. Verify its addresses from the test machine.
  Both commands above must pass with `REDIS_ADDR` set to those addresses and `REDIS_REQUIRE_CLUSTER=1`.
- `make test-e2e-go` scales the operator, the service, and Redis to zero, and brings Redis back with one replica. Run it
  only on a disposable cluster, such as kind, where the Redis behind the Secret `rate-limiter-redis` is disposable too:
  it can be outside `E2E_NAMESPACE`. In one shell, export `KUBECONFIG` with the absolute path of that cluster's readable
  kubeconfig, run `unset HELM_KUBECONTEXT HELM_KUBEAPISERVER`, check that `kubectl config current-context` names the
  cluster, and run the target with `E2E_NAMESPACE` set (the default is `core`). The suite does not find a relative path,
  and in a Pod it then uses the cluster that hosts the Pod. Helm, which the suite also runs, follows its own two
  variables first. If you cannot verify both targets, use the `E2E` workflow: it creates its own kind cluster.
- The suite installs nothing. A run counts only when the installed images and charts are built from your change and the
  probe backend `tests/e2e/manifests/echo.yaml` is applied. `.github/workflows/e2e-test.yml` has every step.
- Optional checks can skip on a passing E2E run. Missing required setup fails it. Check in `artifacts/e2e-go.xml` that
  the suites of your change ran. The satellite suite needs `E2E_SATELLITE_NAMESPACE`: see `README.md#develop`.
- `make test` also generates, formats, and vets, so it can modify files. Commit only the changes the task asked for.
- The chart tests are `CHARTS_TEST_REQUIRE_HELM=1 CHARTS_TEST_REQUIRE_PROMTOOL=1 go test -count=1 ./tests/charts/`.
  Without the two variables they skip with exit code 0 when `helm` or `promtool` is missing.

## Generated files

Edit the source, run the generator, and commit both together. Never edit a generated file by hand.

| Generated file | Source | Command |
| --- | --- | --- |
| `api/v1/zz_generated.deepcopy.go` | the types in `api/v1/` | `make generate` |
| `config/crd/bases/*.yaml` | the types in `api/v1/` | `make manifests` |
| `config/rbac/role.yaml` | the `+kubebuilder:rbac` markers in `operator/` | `make manifests` |
| `helm-templates/rate-limiter-crds/templates/crd-*.yaml` | `config/crd/bases/` | `make sync-helm-crds` |
| `api/manifest/testdata/v<N>.*` | `api/manifest`, `api/v1/` | `go test ./api/manifest -update`: see Compatibility |

- The generator is `controller-gen`. `make` installs it into `bin/` at the version in `CONTROLLER_TOOLS_VERSION`.
- After changing `api/v1/` or an RBAC marker, run `make generate sync-helm-crds`, the command CI runs. It passes when a
  second run changes none of the first four files in the table.
- The other files in `config/rbac/` are written by hand. So is the `Role.yaml` of the `rate-limiter-operator` chart:
  after a change of RBAC markers, update it separately.
- There are no mock generators and no `go:generate` directives. Test doubles are written by hand.

## Compatibility

Before any breaking change, stop. Describe the change and the break to a human, and continue only after an explicit
yes. Breaking a documented contract requires approval even if the contract is missing from the list below.
For example, clients depend on the stable error codes in the management API.

- **CRD, `api/v1/`:** fields are only added, and a new field is optional. Do not remove or rename a field. Do not
  tighten a bound or a validation rule: rules are only relaxed.
- **Rate limit config, `api/manifest`:** the operator writes it and the service reads it with a strict decoder, so a
  service of the previous version refuses a config with a field it does not know. Fields of `Manifest`, `Domain`, and
  the payload are only added. Removing or renaming one is breaking: stop and ask. After a yes, the reader keeps the old
  JSON name while a golden file of any supported version has it. `-update` writes every `RateLimitPolicySpec` field to
  the new golden files, so a payload field that is kept is in the next version too. Before removing it, agree with a
  human on a separate migration plan: how new golden files stop listing it while the reader still accepts old payloads.
  Any change to what the operator writes, including a new field in `RateLimitPolicySpec`, takes these steps in order:
  1. Increase `FormatVersion` in `api/manifest/manifest.go`.
  2. In `api/manifest/manifest_test.go`, set new fields of `RateLimitPolicySpec` and its nested types in
     `payloadSample()`. For new `Manifest` or `Domain` fields, check that `sample()` covers them without changing
     existing sample values. Skip this step if no field was added.
     For each new top-level `Manifest` field, add its expected value to the empty-namespace assertion in
     `operator/internal/config/reconciler_test.go`.
  3. Delete the golden files older than the previous version from `api/manifest/testdata`. Keep the previous one.
  4. In `api/manifest/manifest_test.go`, set the input version of `TestDecode_refusesAManifestWithoutDomains`
     to the oldest version in `SupportedVersions()`. In `service/internal/config/config_test.go`, use the same
     version for the input and expected `version` in the case "a field the manifest does not define" of
     `TestRead_refusesAReadingItCannotApplyWhole`. Otherwise `Decode` rejects the version before checking the fields.
  5. Run `go test ./api/manifest -update` once. It writes the new goldens and fails only in
     `TestDecode_readsEverySupportedVersion`, because the new golden did not exist yet. Any other failure is a real one.
     Never run `-update` to make a failing test pass: a failing golden test means the format changed by accident.
  6. Run `go test ./api/manifest`, then `go test ./...` in the root. They pass when both exit with code 0.
- **Helm values** of the `rate-limiter` and `rate-limiter-operator` charts: do not rename or remove a value. A new value
  needs a safe default in `values.yaml`, an entry in `values.schema.json`, and a row in `docs/helm-chart.md`.
- **Metric and label names**, defined in `internal/metrics`: do not rename them. The dashboard and the alerts read
  them. Add a new metric to the table in `docs/helm-chart.md`, section "Metrics: the naming contract".
- **Alert names** in `helm-templates/*/templates/PrometheusRule.yaml`: do not rename them. A new alert needs a test
  group in `tests/charts/testdata`, a row in `docs/helm-chart.md`, an entry in `alertsOf`, and its severity in the table
  of `TestCharts_labelEachAlertWithItsSeverity`, both in `tests/charts/alerts_test.go`.
  Add the alert to the troubleshooting table in `docs/runbook.md` and to its chart's alert list in `README.md`.

## Tests

Tests in `*_test.go` files use three stacks. Unit tests of the root module run on the Go `testing` engine with testify
`assert` and `require`. The `engine/` module has its own `go.mod` without testify, so its tests use Go `testing` alone,
with `t.Errorf("f(%v) = %v, want %v", ...)` messages. The envtest suites under `operator/` and the e2e suite in
`tests/e2e-go` (build tag `e2e`) run on the Ginkgo v2 engine with Gomega assertions. One failed Gomega `Expect` stops
the spec, so a spec that checks several fields of one result uses `gstruct.MatchFields`, which reports every field.
Every Ginkgo `Entry` carries a description, because an entry without one is named by its parameters.

The alert rule tests in `tests/charts/testdata` run through `promtool test rules`, which reports every failing test
group of a file and names the group for an `alert_rule_test` failure but not for a `promql_expr_test` failure, so a
`promql_expr_test` case runs in a promtool call of its own.

## Commits and pull requests

- For commit messages, including drafts and amendments, follow "Commit messages" in
  `.claude/rules/qubership-repo-essentials.md`.
- For pull request titles, follow "Commits and pull requests" in `CONTRIBUTING.md`.
- Follow `markdown-line-length-120` when editing Markdown in the repository.

## Where to read more

- `README.md#develop` and `docs/helm-chart.md`: build, run, and test from a host; chart values, metrics, and alerts.
- `docs/ratelimitpolicy-cr-spec.md` and `docs/management-api.md`: the `RateLimitPolicy` resource, the management API.
- `docs/engine.md` and `docs/store-contract.md`: the `engine/` module, what a counter store must guarantee.
- `docs/deployment-topology.md` and `docs/runbook.md`: deployment, operation, and handling a version skew.
