# AGENTS.md

Kubebuilder-scaffolded Kubernetes operator (Go, controller-runtime) that manages a `FerretDB` CR (`ferretdb.ferretdb.com/v1alpha1`) by creating a Deployment running FerretDB with the SQLite handler.

## Commands

- `make test` — the full verification step. It runs `manifests generate fmt vet` first, then tests via envtest (`KUBEBUILDER_ASSETS` is set up automatically by downloading k8s 1.31.0 assets into `./bin`). Do not run `go test ./...` bare: envtest tests fail without `KUBEBUILDER_ASSETS`.
- `make lint` — golangci-lint (pinned into `./bin`, config in `.golangci.yml`). Run before `make test`.
- `make run` — run the controller locally against the cluster in the current kubeconfig context. Also runs `manifests generate fmt vet` first, so it rewrites generated files.
- `make manifests` — regenerate CRDs/RBAC from `+kubebuilder:` markers into `config/crd/bases` and `config/rbac`.
- `make generate` — regenerate `zz_generated.deepcopy.go` (deep-copy code). Hand-editing it is pointless.
- Tool binaries (`controller-gen`, `kustomize`, `setup-envtest`) are pinned by version and installed into `./bin` by the Makefile, not expected to be preinstalled.

## Gotchas

- Generated files: CRDs (`config/crd`), RBAC (`config/rbac`), and deepcopy code are all generated. Change the Go types in `api/v1alpha1/` and the RBAC markers in `internal/controller/ferretdb_controller.go`, then run `make manifests generate`. Never edit generated YAML directly.
- The FerretDB operand image is injected via the `FERRETDB_IMAGE` env var, set in `config/manager/manager.yaml` — not hardcoded in the controller. `make deploy IMG=...` sets it via kustomize (`config/manager` `edit set image controller=...`).
- Tests use Ginkgo/Gomega through `internal/controller/suite_test.go`, which boots envtest with CRDs from `config/crd/bases`. `go test ./internal/controller/...` still works as long as `KUBEBUILDER_ASSETS` is set (easiest: just use `make test`).
- `make test`, `make build`, `make run`, and `make docker-build` all chain `manifests generate fmt vet` — running them will touch generated files, so expect diffs after a clean checkout even without code changes.
- `PROJECT` is Kubebuilder config; new API kinds should be added via `kubebuilder create api` (or updated there) so scaffolding stays consistent.
