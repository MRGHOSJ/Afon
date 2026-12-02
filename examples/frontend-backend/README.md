# frontend-backend

The CI e2e example: a two-service app (Go `FROM scratch` images) plus a
pinned ingress-nginx controller on a kind cluster, wired through
`image-ref` → `k8s-manifests` → `k8s-apply`. This is the flow
`scripts/e2e.sh` runs end to end:

```
plan → apply → break (readiness probe on a dead port) → automatic
rollback → history → status → restore → converged plan `none`
```

Unlike the other examples, its images are built for real (locally or in
CI) and `kind load`-ed — never pulled by the cluster — and
`ingress-nginx.yaml` is vendored from the tagged upstream release
`controller-v1.15.1` (see the file header for source + SHA256).

## Run it

```sh
# From the repo root — the script owns everything: cluster create,
# image build + kind load, ingress install, all assertions, teardown.
bash scripts/e2e.sh

# Keep the cluster and logs for poking afterwards:
KEEP_CLUSTER=1 bash scripts/e2e.sh
```

## Files

| File | Role |
|---|---|
| `flow.yaml` | 2 × `image-ref`, `k8s-manifests` (with `images:` overrides), `k8s-apply` (`onFailure: rollback`) |
| `kind.yaml` | kind cluster config: port-maps 80/443 |
| `ingress-nginx.yaml` | vendored pinned controller + admission jobs |
| `deploy/` | frontend, backend, ingress objects |
| `fixtures/backend-broken.yaml` | broken copy: probe port 1, period 1s, threshold 1 |
| `frontend/`, `backend/` | tiny Go services with `AFON-E2E-*` markers |

## Notes

- Plan against a fresh namespace needs it to exist first; pass
  `--create-namespace` to `apply` to have it created for you.
- The Ingress status assertion accepts any non-empty ip-or-hostname —
  the vendored controller publishes `localhost`.
- Manual run from a Windows host: use WSL2 (Docker Desktop with the
  WSL2 backend) or Git Bash with Docker Desktop running; ports 80/443
  must be free on the host.
