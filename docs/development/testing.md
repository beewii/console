# Testing and continuous integration

Run focused tests while developing, for example `go test ./internal/adapter/driving/http -run TestName`, and `make verify` before opening a pull request.

## Integration tests

`make test-integration` owns an isolated `postgres-test` Compose service with a
tmpfs data directory and fixed test-only roles. It always removes the service.
The integration packages share that database, so they run one at a time. There
`console` is a superuser, which row security never binds, so a second service,
`postgres-test-restricted`, runs the same migrations under the production owner for
the `TestRestrictedOwner` tests. The
`internal/cli` resilience test runs the real application sync worker against a
controlled mTLS App Covenant server: the application keeps its state while the
worker is stopped, a member added meanwhile stays pending and arrives after the
restart, a later member arrives through the change feed alone, the console's
own writes are never taken for drift, and a change made in the application is
flagged and reconciled.
Both services run the PostgreSQL 18 image of `compose.yaml` unless
`POSTGRES_TEST_IMAGE` names another one. PostgreSQL 17 is the oldest supported
version, so CI runs the suite a second time on it:

```sh
POSTGRES_TEST_IMAGE=postgres:17.12-alpine3.24@sha256:f9cf3e1f0066f0eb0c48707d864f0ac5941e9ff454a072077d97a4d278d07d73 make test-integration
```

`make verify` includes this gate, so Docker is an explicit verification
dependency. The GitHub Actions jobs call the same repository targets, except
that the `image` job builds the same Dockerfile through Buildx to use its cache.

CI keeps one cache per job for the Go modules, `.tmp/go-build` and
`.tmp/staticcheck`, keyed on the Go version and both `go.sum` files, and the BuildKit
layers of the image in the GitHub Actions cache. Tests that depend on something
outside the Go test cache, such as a database, must pass `-count=1` to keep
running against a restored cache.

## Contract tests

`make test-contract COVENANT_DIR=../app-covenant` builds that directory's harness
and starts a real managed instance with temporary mTLS certificates and a
separate Compose project using an ephemeral PostgreSQL port. It requires
Docker Compose, OpenSSL, curl, and setsid. Readiness is bounded; exit, error,
and interruption clean up the process, certificates, and Compose resources.
The technical integration test verifies the five tenancy writes, durable values,
unchanged timestamps on retries, conflicts, and tenant isolation. Separately,
it runs the `provisioning` profile scenarios S-01-S-13 with all certificate
variants and a second authorized URI for rate-limit checks. Every applicable
provisioning assertion
must pass and the harness must exit with code 0. Nonconformance, blocked
coverage, transport failures and invalid reports fail the target. The full
report is retained in `.tmp/contract-report.json`. Fixtures use disposable data
and are removed after the run.

Deferred assertions concern GET, ETag and event capabilities or observations
unavailable to the black-box runner. PostgreSQL tests additionally check rejected
writes without mutation, stable timestamps and owner protection across concurrent
provisioning and console writes. The `provisioning` profile verifies only the
runner's applicable assertions;
full contract behavior requires application tests. Application extensions do
not become part of the common contract through this integration.

## Continuous integration

The [CI workflow](../../.github/workflows/ci.yaml) runs four independent jobs in parallel:
`checks`, `integration`, `contract` and `image`, which builds and scans the production
image. One failure hides no other result. The `contract` job checks out App Covenant at
immutable commit `c2296d73736f30b612cb2c3963cb50be16cda113` into `.tmp/app-covenant`
and runs `make test-contract COVENANT_DIR=.tmp/app-covenant`.
The JSON report is uploaded when available, including on test failure, and
retained for 30 days. Updating the contract requires an explicit revision change.
The pinned runner supports the `provisioning` profile. Publish App Covenant
changes before updating the SHA on this page and in the workflow, then validate
the conformance check on pull requests and `main`. Verify local paired changes
with `make test-contract COVENANT_DIR=../app-covenant`.

App Covenant is checked out anonymously, without credentials, so pull requests
from forks run this check too.
