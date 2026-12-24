## Contributing Guide

### Reporting issues

To report issues against this repository, please use JIRA: https://redhat.atlassian.net/browse/RHDHBUGS with Component: **Mustgather**. The team reviews issues there.

To browse the existing issues, you can use this [Query](https://redhat.atlassian.net/issues/?jql=project%20%3D%20%22RHDHBUGS%22%20AND%20component%20%3D%20Mustgather%20AND%20resolution%20%3D%20Unresolved%20ORDER%20BY%20status%2C%20priority%2C%20updated%20%20%20%20DESC).

Contributions are welcome!

### Local Development/Testing

#### Testing

```bash

# View all available targets
make help

# Run locally (requires Go, kubectl/oc, and access to a cluster)
make run-local

# Test with OpenShift using oc adm must-gather
make deploy-openshift

# Test on regular Kubernetes (non-OpenShift) by creating a Job in the cluster
make deploy-k8s

# Clean up test artifacts and images
make clean
```

#### NetworkPolicy enforcement

The E2E tests run on Kind clusters where NetworkPolicies are enforced. KinD's
default CNI (kindnet) ignores NetworkPolicies, so the cluster is created with
[`hack/kind-config.yaml`](hack/kind-config.yaml) (default CNI disabled) and Calico
is installed with [`hack/install-calico.sh`](hack/install-calico.sh). The E2E
workflows do this automatically; to reproduce it locally:

```bash
kind create cluster --config hack/kind-config.yaml --wait 0
./hack/install-calico.sh
make test-e2e
```

#### Regenerating the RPM lockfile

When you change `rpms.in.yaml` or the downstream Containerfile (`.rhdh/docker/Containerfile`), regenerate the lockfile:

```bash
make regen-rpm-lockfile
```

This installs [`rpm-lockfile-prototype`](https://github.com/konflux-ci/rpm-lockfile-prototype) into the local `bin/` directory on first run. It requires the following system packages:

- `python3` and `pip` (`python3-pip`)
- `python3-dnf`
- `skopeo`
- `rpm`

On Fedora/RHEL these are typically already installed. On Debian/Ubuntu, install them with:

```bash
sudo apt-get install python3 python3-pip python3-dnf podman skopeo rpm
```

#### Adding a new collector

1. Create a new Go type implementing the collector interface in `internal/collector/`
2. Add one entry to `registry` in `internal/collector/collector.go`, choosing its `RunMode`:
   - `Default` — runs unless the user passes `--without-<name>`
   - `AlwaysOn` — always runs, no flag (e.g. `network-policies`)
   - `OptIn` — off unless the user passes `--with-<name>` (e.g. `cluster-info`)

   Execution order follows registry order; use `RunAfter` when a collector reads
   another collector's output from the collection directory. No changes to
   `internal/cli/` are needed.
3. Use the Kubernetes client-go SDK for API access (no shell-outs)
4. Respect `Config.TargetNamespaces` for namespace filtering; if the collector
   needs the run's RHDH namespace list, call `Config.ResolveNamespaces(ctx)` —
   it is memoized per run, so it is cheap to call and every collector sees the
   same list. Resolution merges the orchestrator collector's
   `detected-namespaces.txt` artifact, so such a collector must declare
   `RunAfter: ["orchestrator"]` in its registry entry and be listed in
   `TestInRunOrder_ResolutionConsumersRunAfterOrchestrator`
5. Respect `Config.WithSecrets` when collecting secrets

### Building the Image

```bash
# Build locally
make image-build

# Build and push to registry
make image-push REGISTRY=your-registry.com IMAGE_NAME=namespace/rhdh-must-gather

# Build and push with custom image name and tag
make image-push REGISTRY=your-registry.com IMAGE_NAME=namespace/my-rhdh-must-gather IMAGE_TAG=v1.0.0
```

#### Hermetic build (Konflux parity)

Downstream Konflux builds use `.rhdh/docker/Containerfile` with prefetched RPM and Go modules (no network during `podman build`). CI runs the same path via Hermeto.

```bash
# Full hermetic build (fetch deps + build with --network none; version matches make image-build)
make hermetic-build REGISTRY=localhost IMAGE_NAME=rhdh-must-gather IMAGE_TAG=hermetic-test
# Optional: make hermetic-build VERSION=2.1.0-custom

# Or use the script directly
./hack/local-hermeto-build.sh -d . -i localhost/rhdh-must-gather:hermetic-test
podman run --rm localhost/rhdh-must-gather:hermetic-test --help
```

The root `Containerfile` remains for quick local iteration (`make image-build`); production and PR CI use the hermetic Containerfile.
