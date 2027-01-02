# Testing from a local machine

The Redis and e2e tests can write to a shared Redis or stop a running installation. Prepare the shell as
[`AGENTS.md`](../AGENTS.md#commands) says before you run them. Paths and `make` targets on this page are relative to
the repository root.

## Docker and Redis

- With `REDIS_ADDR` unset, `go test ./...` in either module and `make test` can start Redis containers.
  If Docker runs on a remote host, `records` can write to an unrelated Redis on the same local port. Before either
  Redis suite uses Docker, check the active context and any `DOCKER_CONTEXT` or `DOCKER_HOST` overrides. Use Docker
  only if each suite can reach its own container through a port bound to loopback on the test machine.
  Otherwise, keep `docker` off `PATH` for general checks and use `REDIS_ADDR` for any required Redis checks below.
- The Redis suites skip without `REDIS_ADDR` or Docker, and only `-v` shows the skip. Run
  `cd engine && go test -v -count=1 ./store/redis`, then, in the root, `go test -v -count=1 ./service/internal/records`.
  Set `REDIS_ADDR` for these two commands only, and only to a disposable Redis. They pass when both exit with code 0
  and the output has no `REDIS_ADDR is not set`.

## Redis Cluster

- A standalone Redis does not test Redis Cluster behavior. After changing a scan across masters or the keys of a
  `records` script, require both Redis Cluster tests in the `Build` workflow to pass. For a local check instead,
  use an existing disposable Redis Cluster with multiple masters. Verify its addresses from the test machine.
  Both commands above must pass with `REDIS_ADDR` set to those addresses and `REDIS_REQUIRE_CLUSTER=1`.

## E2E tests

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
