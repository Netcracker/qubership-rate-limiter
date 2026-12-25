# Agent instructions

This repository holds qubership-rate-limiter: an Envoy rate limit service, a Kubernetes operator that compiles
`RateLimitPolicy` resources into the service's configuration, the Helm charts, and the tests of all three.

This file is written by hand and is its own source: there is no `.apm/` directory. It is an exception to the deployed
`apm-authoring` rule and skill: edit it directly, and do not run `apm compile`, which overwrites it.

## Modules

- The repository has two Go modules: the root `go.mod` and `engine/go.mod`.
- `./...` in the root does not see `engine/`. Run `go test ./...` and `go vet ./...` in both directories.
  `api/manifest`, `tests/charts`, and `tests/e2e-go` belong to the root module only.
- Packages under `service/` must not import `k8s.io/client-go` or `sigs.k8s.io/controller-runtime`.
  `make build-service` fails when the binary depends on either.

## Commands

Run a command after the change in its first column. A command passes when it exits with code 0, except the first
`-update` run described under Compatibility.

| After changing | Run | Passes when |
| --- | --- | --- |
| Any Go code | `go test ./...`, then `cd engine && go test ./...` | both exit with code 0 |
| Any Go code, before a commit | `make lint` | exits with code 0, no findings |
| `operator/` or `api/` | `make setup-envtest`, then `REQUIRE_ENVTEST=1 go test ./...` | exits with code 0 |
| The Redis store or `records` | the two Redis commands below, with Docker or `REDIS_ADDR` | code 0, no Redis skip |
| `tests/e2e-go` | `go test -tags e2e -run '^$' ./tests/e2e-go` | the package compiles, no cluster needed |
| Gateway behavior | `make test-e2e-go`, only on a disposable cluster: see below | code 0, suites of the change ran |
| `helm-templates/`, `tests/charts` | `make helm-lint`, `make promtool`, then the chart tests below | all exit 0 |
| Before opening a pull request | `make test` | exits with code 0, then check `git status` |

Details that decide whether a result counts:

- Run every root `go test` and `make test` with `USE_EXISTING_CLUSTER` unset: run `unset USE_EXISTING_CLUSTER` first, in
  the same shell. With `true`, the envtest suites under `operator/` install CRDs and change objects in the cluster of
  the current kubeconfig context, even with `REQUIRE_ENVTEST=1`.
- With it unset and without `REQUIRE_ENVTEST=1`, these suites skip silently when the control plane binaries are missing,
  and `go test` still exits with code 0. `make setup-envtest` downloads them into `bin/` and needs internet.
- The Redis suites skip without `REDIS_ADDR` or Docker, and without `-v` a skip is not printed. Run
  `cd engine && go test -v -count=1 ./store/redis`, then, in the root, `go test -v -count=1 ./service/internal/records`.
  They pass when both exit with code 0 and the output has no `--- SKIP` caused by `REDIS_ADDR` (its reason line says
  `REDIS_ADDR is not set`).
- `make test-e2e-go` scales the operator, the service, and Redis to zero, and brings Redis back with one replica. Run it
  only on a disposable cluster, such as kind, where the Redis behind the Secret `rate-limiter-redis` is disposable too:
  it can be outside `E2E_NAMESPACE`. In one shell, export `KUBECONFIG` with the path of that cluster's kubeconfig, check
  that `kubectl config current-context` names it, and run the target with `E2E_NAMESPACE` set (the default is `core`).
  Without `KUBECONFIG`, a run inside a Pod uses the cluster that hosts the Pod, whatever the context check shows. If you
  cannot verify the target, use the `E2E` workflow of the pull request, which creates its own kind cluster.
- The suite installs nothing. A run counts only when the installed images and charts are built from your change and the
  probe backend `tests/e2e/manifests/echo.yaml` is applied. `.github/workflows/e2e-test.yml` has every step.
- An e2e suite whose setup is missing skips, and the run still exits with code 0. Check in `artifacts/e2e-go.xml` that
  the suites of your change ran. The satellite suite needs `E2E_SATELLITE_NAMESPACE` and the second namespace described
  in `README.md#develop`.
- `make test` runs `generate`, `manifests`, and `fmt` first, so it can modify files. Read `git status` after it and
  commit only the changes the task asked for.
- The chart tests are `CHARTS_TEST_REQUIRE_HELM=1 CHARTS_TEST_REQUIRE_PROMTOOL=1 go test -count=1 ./tests/charts/`.
  Without the two variables they skip with exit code 0 when `helm` or `promtool` is missing.
- `go test ./api/manifest -update` is not a test run. It rewrites golden files: see Compatibility.

## Generated files

Edit the source, run the generator, and commit the result together with the source. Never edit a generated file by
hand.

| Generated file | Source | Command |
| --- | --- | --- |
| `api/v1/zz_generated.deepcopy.go` | the types in `api/v1/` | `make generate` |
| `config/crd/bases/*.yaml` | the types in `api/v1/` | `make manifests` |
| `config/rbac/role.yaml` | the `+kubebuilder:rbac` markers in `operator/` | `make manifests` |
| `helm-templates/rate-limiter-crds/templates/crd-*.yaml` | `config/crd/bases/` | `make sync-helm-crds` |
| `api/manifest/testdata/v<N>.*` | `api/manifest` and `api/v1/` | `go test ./api/manifest -update` |

- The generator is `controller-gen`. `make` installs it into `bin/` at the version in `CONTROLLER_TOOLS_VERSION`.
- After changing `api/v1/` or an RBAC marker, run `make generate sync-helm-crds`, the command CI runs. It passes when a
  second run changes nothing under `api`, `config/rbac`, `config/crd/bases`, and
  `helm-templates/rate-limiter-crds/templates`.
- The other files in `config/rbac/` are written by hand. So is the `Role.yaml` of the `rate-limiter-operator` chart:
  after a change of RBAC markers, update it separately.
- `go test ./api/manifest -update` is for a new `FormatVersion` only, as described under Compatibility.
- There are no mock generators and no `go:generate` directives. Test doubles are written by hand.

## Compatibility

Before any breaking change, stop. Describe the change and the break to a human, and continue only after an explicit
yes. The rules below define what counts as breaking.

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
  3. Delete the golden files older than the previous version from `api/manifest/testdata`. Keep the previous one.
  4. In `api/manifest/manifest_test.go`, set the input version of `TestDecode_refusesAManifestWithoutDomains`
     to the oldest version in `SupportedVersions()`. In `service/internal/config/config_test.go`, use the same
     version for the input and expected `version` in the case "a field the manifest does not define" of
     `TestRead_refusesAReadingItCannotApplyWhole`. Otherwise `Decode` rejects the version before checking the fields.
  5. Run `go test ./api/manifest -update` once. This first run exits with an error in
     `TestDecode_readsEverySupportedVersion`, because the golden of the new version did not exist yet. It still writes
     the new goldens. Any other failure in this run is a real one.
  6. Run `go test ./api/manifest`, then `go test ./...` in the root. They pass when both exit with code 0.

  Never run `-update` to make a failing test pass. A failing golden test means the format changed by accident.
- **Helm values** in `values.yaml` and `values.schema.json` of `helm-templates/rate-limiter` and
  `helm-templates/rate-limiter-operator`: do not rename or remove a value. A new value needs a safe default, an entry in
  the schema, and a row in `docs/helm-chart.md`.
- **Metric and label names**, defined in `internal/metrics`: do not rename them. The dashboard and the alerts read
  them. Add a new metric to the table in `docs/helm-chart.md`, section "Metrics: the naming contract".
- **Alert names** in `helm-templates/*/templates/PrometheusRule.yaml`: do not rename them. A new alert needs a test
  group in `tests/charts/testdata`, a row in `docs/helm-chart.md`, an entry in `alertsOf`, and its severity in the table
  of `TestCharts_labelEachAlertWithItsSeverity`, both in `tests/charts/alerts_test.go`.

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

- Commit messages and the pull request title follow Conventional Commits: `type(scope): summary`, the scope optional.
- Add the trailer `Assisted-by: <tool> (<model-id>)` to every commit an agent wrote or changed.
- CI checks every commit message and the title: see `CONTRIBUTING.md`.
- Markdown lines are at most 120 characters.

## Where to read more

- `README.md#develop`: build, run, and test the component from a host.
- `docs/helm-chart.md`: chart values, metrics, and alerts.
- `docs/ratelimitpolicy-cr-spec.md`: the `RateLimitPolicy` resource.
- `docs/engine.md`: the `engine/` module.
- `docs/store-contract.md`: what a counter store must guarantee.
- `docs/management-api.md`: the management API.
- `docs/deployment-topology.md`: how the pieces are deployed.
- `docs/runbook.md`: operating the service and handling a version skew.
