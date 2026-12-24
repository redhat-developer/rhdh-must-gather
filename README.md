# RHDH Must-Gather

A specialized diagnostic data collection tool for [Red Hat Developer Hub (RHDH)](https://developers.redhat.com/products/rhdh) deployments on Kubernetes and OpenShift clusters.

## Overview

This `must-gather` tool helps users collect essential RHDH data from their deployments, helping support teams and engineers troubleshoot issues effectively. It allows for focused data gathering across any installation method and platform supported by RHDH.

- **Multi-platform**: OpenShift and standard Kubernetes
- **Multi-architecture**: published images are multi-arch manifest lists (`linux/amd64` and `linux/arm64`)
- **Multi-deployment**: Helm-based and Operator-managed RHDH instances
- **RHDH-focused collection**: Only RHDH-specific logs, configurations, and resources

## Quick start

### For OpenShift clusters

You can use the [OpenShift client CLI](https://developers.redhat.com/learn/openshift/download-and-install-red-hat-openshift-cli):

```bash
# Use the published image with the default options
oc adm must-gather --image=quay.io/rhdh-community/rhdh-must-gather

# Or to pass specific options to the gather script
oc adm must-gather --image=quay.io/rhdh-community/rhdh-must-gather -- /usr/bin/gather [options...]
```

### For Kubernetes clusters

You can use the [RHDH Must-Gather Helm chart](https://github.com/redhat-developer/rhdh-chart/tree/main/charts/must-gather):

```bash
# 1. Install must-gather with default options
helm install my-rhdh-must-gather redhat-developer-hub-must-gather \
  --repo https://redhat-developer.github.io/rhdh-chart

# 2. Wait for the gather to complete (pod becomes ready when init container finishes)
kubectl wait --for=condition=ready pod \
  -l app.kubernetes.io/instance=my-rhdh-must-gather,app.kubernetes.io/component=gather \
  --timeout=3600s

# 3. Download the collected data from the data-holder container
kubectl exec deploy/my-rhdh-must-gather -c data-holder -- \
  tar czf - -C /must-gather . > rhdh-must-gather-output.tar.gz

# 4. Clean up
helm uninstall my-rhdh-must-gather
```

**With custom options:**

```bash
# Enable heap dump collection
helm install my-rhdh-must-gather redhat-developer-hub-must-gather \
  --repo https://redhat-developer.github.io/rhdh-chart \
  --set gather.heapDump.enabled=true

# Collect from specific namespaces with secrets
helm install my-rhdh-must-gather redhat-developer-hub-must-gather \
  --repo https://redhat-developer.github.io/rhdh-chart \
  --set "gather.namespaces={rhdh-prod,rhdh-staging}" \
  --set gather.withSecrets=true

# Use a specific image version
helm install my-rhdh-must-gather redhat-developer-hub-must-gather \
  --repo https://redhat-developer.github.io/rhdh-chart \
  --set image.tag=v1.0.0
```

See the [chart documentation](https://github.com/redhat-developer/rhdh-chart/tree/main/charts/must-gather) for all available options.

## What data is collected

See [data-collected.md](./docs/data-collected.md) for more details.

## Using with OMC (OpenShift Must-Gather Client)

See [omc.md](./docs/omc.md) for more details.

## Analyzing heap dumps

See [heap-dumps-collection.md](./docs/heap-dumps-collection.md) for more details.

## Secrets collection and sanitization (opt-in by default)

See [secret-collection-and-sanitization.md](./docs/secret-collection-and-sanitization.md) for more details.

## Disconnected/Airgapped environments

For running in airgapped environments (partially or fully disconnected), see [disconnected-environments.md](./docs/disconnected-environments.md) for instructions on mirroring the container image and/or Helm chart to your internal registry.

## Configuration

### Environment variables

| Variable                 | Default         | Description                                            |
|--------------------------|-----------------|--------------------------------------------------------|
| `BASE_COLLECTION_PATH`   | `/must-gather`  | Output directory for collected data                    |
| `LOG_LEVEL`              | `info`          | Logging level (info, debug, trace)                     |
| `CMD_TIMEOUT`            | `30`            | Timeout for individual kubectl/helm commands (seconds) |
| `MUST_GATHER_SINCE`      | -               | Relative time for log collection (e.g., "2h", "30m")   |
| `MUST_GATHER_SINCE_TIME` | -               | Absolute timestamp for log collection (RFC3339)        |
| `HEAP_DUMP_TIMEOUT`      | `600`           | Timeout for heap dump collection in seconds            |
| `OPERATOR_PPROF_TIMEOUT` | `60`            | Per-request timeout (seconds) for operator Go pprof profiles; the readiness probe uses the shorter of this and 10s |
| `HEAP_DUMP_BUFFER_SIZE`  | `16777216`      | WebSocket buffer size in bytes (16MB) for inspector method |
| `HEAP_DUMP_REMOTE_DIR`   | `/tmp`          | Directory in container for heap dumps (SIGUSR2 method) |
| `RHDH_OBFUSCATE_DOMAINS` | -               | Extra comma-separated domain names to obfuscate when discovery misses them |
| `OBFUSCATE_WORKERS`      | half of available CPUs (min 1) | Obfuscation workers: N = count, 0 = skip, "all" = all CPUs |

### Command-line options

```bash
Usage: ./must_gather [params...]

  A client tool for gathering RHDH information from Helm and Operator installations in an OpenShift or Kubernetes cluster

  Available options:

  > To see this help menu and exit, use:
  --help

  > By default, the tool collects RHDH-specific information including:
  > - platform
  > - helm
  > - operator
  > - orchestrator
  > - route
  > - ingress
  > - namespace-inspect
  > - network-policies

  > You can exclude specific data collection types:
  --without-operator            Skip operator-based RHDH deployment data collection
  --without-orchestrator        Skip Orchestrator-flavored deployment data collection
                                (OpenShift Serverless, Serverless Logic, SonataFlowPlatform)
  --without-helm                Skip Helm-based RHDH deployment data collection  
  --without-platform            Skip platform detection and information
  --without-route               Skip OpenShift route collection
  --without-ingress             Skip Kubernetes ingress collection
  --without-namespace-inspect   Skip deep Namespace inspect


  > You can also choose to enable optional collectors:
  --with-cluster-info           Collect cluster-wide diagnostic information
                                (`--cluster-info` is deprecated, but still accepted)

  > You can limit collection to specific namespaces:
  --namespaces ns1,ns2    Collect data only from specified comma-separated namespaces

  > Security and Privacy Options:
  --with-secrets                Include Kubernetes Secrets in collection (opt-in, disabled by default)
                                When disabled, secret resources are excluded from all collectors
                                When enabled, secrets are collected but automatically sanitized
                                
                                After secret sanitization, obfuscation runs automatically to rewrite
                                IP addresses, MAC addresses, and cluster domain names. If obfuscation
                                fails, the command continues with a warning. See
                                docs/secret-collection-and-sanitization.md.

  > Diagnostic and Troubleshooting Options:
  --with-heap-dumps             Collect heap dumps from running backstage-backend processes and Go pprof profiles from the RHDH operator (opt-in, disabled by default)
                                Heap dumps are collected immediately after pod logs for each deployment/CR
                                Operator pprof requires PPROF_BIND_ADDRESS on the operator; when unset, collection is skipped with guidance written to the output
                                Useful for troubleshooting memory leaks and performance issues
                                
                                IMPORTANT: Requires NODE_OPTIONS environment variable to be set on the backstage-backend RHDH container:
                                  NODE_OPTIONS=--heapsnapshot-signal=SIGUSR2 --diagnostic-dir=/tmp
                                
                                Why these flags?
                                  • --heapsnapshot-signal=SIGUSR2: Built into Node.js v12.0.0+, enables heap dumps
                                  • --diagnostic-dir=/tmp: REQUIRED for read-only root filesystems
                                
                                No image rebuild or source code changes needed!
                                
                                Collection method: SIGUSR2 signal sent directly via kubectl exec
                                Works with any Kubernetes version, no special RBAC permissions needed
                                Warning: May take several minutes and generate large files (100MB-1GB+ per pod)

  Examples:
  # Default collection (includes Namespace inspect for OMC compatibility)
  ./must_gather

  # Collect only Helm data (skip operator data)
  ./must_gather --without-operator

  # Collect only operator data (skip Helm data)
  ./must_gather --without-helm

  # Skip Namespace inspect (not recommended - removes OMC compatibility)
  ./must_gather --without-namespace-inspect

  # Minimal collection (only platform info, no Namespace inspect)
  ./must_gather --without-operator --without-helm --without-route --without-ingress --without-namespace-inspect

  # Collect from specific namespaces only
  ./must_gather --namespaces rhdh-prod,rhdh-staging

  # Combine namespace filtering with exclusions
  ./must_gather --namespaces my-rhdh-ns --without-operator

  # Include secrets in collection (for detailed troubleshooting - secrets will be sanitized)
  ./must_gather --with-secrets

  # Collect heap dumps for memory troubleshooting (requires app configured with NODE_OPTIONS)
  # Prerequisites: Add NODE_OPTIONS=--heapsnapshot-signal=SIGUSR2 --diagnostic-dir=/tmp to the backstage-backend container
  ./must_gather --with-heap-dumps

  # Full diagnostic collection (secrets + heap dumps - generates large output)
  ./must_gather --with-secrets --with-heap-dumps
```

#### Available exclusion flags

| Flag | Description | Use Case |
|------|-------------|----------|
| `--without-operator` | Skip operator-based RHDH deployment data | When you know RHDH is deployed via Helm only |
| `--without-orchestrator` | Skip Orchestrator-related data (Serverless, Serverless Logic, SonataFlowPlatform) | When you know you don't have any Orchestrator flavor instances of RHDH |
| `--without-helm` | Skip Helm-based RHDH deployment data | When you know RHDH is deployed via Operator only |
| `--without-platform` | Skip platform detection and information | For minimal collections when platform info is not needed |
| `--without-route` | Skip OpenShift route collection | For non-OpenShift clusters or when routes are not relevant |
| `--without-ingress` | Skip Kubernetes ingress collection | When ingresses are not used for RHDH access |
| `--without-namespace-inspect` | Skip deep Namespace inspect | **Not recommended** as it removes OMC compatibility. Use only for minimal/quick collections |

#### Namespace filtering

| Flag | Description | Use Case |
|------|-------------|----------|
| `--namespaces ns1,ns2` | Limit collection to specified comma-separated namespaces | When RHDH is deployed in specific known namespaces |
| `--namespaces=ns1,ns2` | Alternative syntax for namespace filtering | Same as above with equals syntax |

**Examples:**
- `--namespaces rhdh-prod,rhdh-staging` - Collect only from production and staging namespaces
- `--namespaces=my-rhdh-ns` - Collect only from a single namespace
- Combine with exclusions: `--namespaces prod-ns --without-helm` - Only operator data from prod-ns

#### Optional feature flags

| Flag | Description | Use Case |
|------|-------------|----------|
| `--with-cluster-info` | Collect cluster-wide diagnostic information | For comprehensive cluster analysis |
| `--with-secrets` | Include Kubernetes Secrets (sanitized) | For detailed troubleshooting requiring secret metadata |
| `--with-heap-dumps` | Collect heap dumps from backstage-backend containers and Go pprof from the RHDH operator | For memory leak investigation and performance analysis |

> `--cluster-info` is deprecated in favor of `--with-cluster-info`. It is still
> accepted (hidden from `--help`) and logs a deprecation warning.

**Examples:**
- `--with-heap-dumps` - Collect heap dumps for all backstage-backend pods
- `--with-secrets --with-heap-dumps` - Full diagnostic collection
- `--namespaces prod-ns --with-heap-dumps` - Heap dumps from specific namespace only

## Output structure

<details>

<summary>Click to expand</summary>

```
/must-gather/
├── version                         # Tool version information (e.g., "rhdh-must-gather x.y.z-sha")
├── GATHER-INCOMPLETE.txt           # Present only when collection was partial (see note below)
├── sanitization-report.txt         # Data sanitization summary and details
├── watermark.txt                   # Records that IP, MAC, and domain obfuscation ran
├── all-routes.txt                  # All OpenShift routes cluster-wide
├── all-ingresses.txt               # All Kubernetes ingresses cluster-wide
├── must-gather.log                 # Must-gather container logs (if running in pod)
├── cluster-info/                   # Cluster-wide information (if --with-cluster-info used)
│   └── [cluster-info dump output]
├── network-policies/               # NetworkPolicy diagnostics (collected by default)
│   ├── detected-namespaces.txt
│   ├── summary.txt
│   ├── cluster/                    # Cluster-scoped AdminNetworkPolicy / ClusterNetworkPolicy if present
│   │   ├── adminnetworkpolicies.yaml
│   │   └── clusternetworkpolicies.yaml
│   ├── peer-namespaces/
│   └── ns=[namespace]/
│       ├── networkpolicies.yaml
│       ├── networkpolicies.json
│       ├── networkpolicies.txt
│       ├── networkpolicies.labels.txt
│       ├── networkpolicies.describe.txt
│       ├── namespace.yaml
│       ├── pods-show-labels.txt
│       └── services.yaml
├── namespace-inspect/              # Deep Namespace inspect (collected by default)
│   ├── inspect.log                 # Inspection command logs
│   ├── inspection-summary.txt      # Summary of inspected namespaces and data collected
│   ├── namespaces/                 # All inspected namespaces (OMC-compatible structure)
│   │   ├── [namespace-1]/          # First namespace (e.g., "rhdh-prod")
│   │   │   ├── [namespace].yaml    # Namespace definition
│   │   │   ├── apps/               # Application resources (Deployments, StatefulSets, etc.)
│   │   │   ├── core/               # Core resources (ConfigMaps, Secrets, Services, etc.)
│   │   │   ├── networking.k8s.io/  # Network policies and configurations
│   │   │   ├── batch/              # Jobs and CronJobs
│   │   │   ├── autoscaling/        # HPA and scaling configurations
│   │   │   └── pods/               # Detailed pod information with logs
│   │   │       └── [pod-name]/
│   │   │           ├── [pod-name].yaml
│   │   │           └── [container-name]/
│   │   │               └── logs/
│   │   │                   ├── current.log
│   │   │                   ├── previous.log
│   │   │                   └── previous.insecure.log
│   │   ├── [namespace-2]/          # Second namespace (e.g., "rhdh-staging")
│   │   │   └── [same structure as above]
│   │   └── [namespace-N]/          # Additional namespaces...
│   ├── aggregated-discovery-api.yaml
│   ├── aggregated-discovery-apis.yaml
│   └── event-filter.html           # Events visualization
├── platform/                       # Platform and infrastructure information
│   ├── platform.json               # Structured platform data (platform, underlying, versions)
│   └── platform.txt                # Human-readable platform summary
├── helm/                           # Helm deployment data (native releases + standalone)
│   ├── all-rhdh-releases.txt       # List of all detected RHDH deployments (native + standalone)
│   ├── all-rhdh-releases.json      # Same data in JSON format
│   ├── releases/                   # Native Helm releases (tracked by Helm)
│   │   └── ns=[namespace]/         # Per-namespace organization
│   │       ├── _configmaps/        # Namespace-wide ConfigMaps with both formats
│   │       │   ├── [configmap-name].yaml               # Full ConfigMap YAML
│   │       │   └── [configmap-name].describe.txt       # kubectl describe output
│   │       ├── _secrets/           # Namespace-wide Secrets (sanitized)
│   │       │   ├── [secret-name].yaml                  # Full Secret YAML (sanitized)
│   │       │   └── [secret-name].describe.txt          # kubectl describe output (data redacted)
│   │       └── [release-name]/     # Per-release directory
│   │           ├── values.yaml         # User-provided values
│   │           ├── all-values.yaml     # All computed values (25KB+ files)
│   │           ├── manifest.yaml       # Deployed manifest (18KB+ files)
│   │           ├── hooks.yaml          # Helm hooks
│   │           ├── history.txt         # Release history
│   │           ├── history.yaml        # Release history (YAML)
│   │           ├── status.txt          # Release status (text)
│   │           ├── status.yaml         # Release status (YAML, 21KB+ files)
│   │           ├── notes.txt           # Release notes
│   │           ├── deployment/         # Application deployment info
│   │           │   ├── deployment.yaml
│   │           │   ├── deployment.describe.txt
│   │           │   ├── logs/           # Per-pod, per-container logs (all replicas)
│   │           │   │   └── pod=[pod-name]/
│   │           │   │       ├── logs-app.current.txt  # Aggregated current logs (all containers)
│   │           │   │       ├── logs-app.previous.txt # Aggregated previous logs (all containers)
│   │           │   │       └── container=[container-name]/
│   │           │   │           ├── current.txt     # Current container logs
│   │           │   │           └── previous.txt    # Previous container instance logs
│   │           │   ├── data/           # Per-pod application data (all running replicas)
│   │           │   │   └── pod=[pod-name]/
│   │           │   │       └── container=backstage-backend/
│   │           │   │           ├── env-vars.txt                # RHDH/Backstage environment variables
│   │           │   │           ├── app-container-userid.txt    # "uid=1001 gid=0(root) groups=0(root)"
│   │           │   │           ├── backstage.json              # {"version": "1.39.1"}
│   │           │   │           ├── build-metadata.json         # RHDH version, source repos
│   │           │   │           ├── node-version.txt            # "v22.16.0"
│   │           │   │           ├── dynamic-plugins-root.fs.txt # Directory listing with plugin packages
│   │           │   │           ├── app-config.dynamic-plugins.yaml # Generated app config
│   │           │   │           └── dynamic-plugins-root/       # package.json per plugin (metadata only)
│   │           │   │               └── <plugin>/package.json
│   │           │   ├── heap-dumps/     # Memory heap dumps (if --with-heap-dumps used)
│   │           │   │   └── pod=[pod-name]/
│   │           │   │       ├── pod-spec.yaml           # Pod specification
│   │           │   │       └── container=[container-name]/
│   │           │   │           ├── heapdump-[timestamp].heapsnapshot  # Heap dump (100MB-1GB+)
│   │           │   │           ├── process-info.txt        # Process and memory info
│   │           │   │           └── heap-dump.log           # Collection logs
│   │           │   ├── processes/      # Process list from running pods (all replicas)
│   │           │   │   └── pod=[pod-name]/
│   │           │   │       └── container=[container-name].txt  # Process list per container
│   │           │   ├── rollout-history/ # Rollout revision history
│   │           │   │   ├── history.txt          # kubectl rollout history output
│   │           │   │   └── replicasets/          # ReplicaSets backing deployment revisions
│   │           │   │       ├── replicasets.yaml
│   │           │   │       └── replicasets.describe.txt
│   │           │   └── pods/           # Pod listing and details
│   │           │       ├── pods.txt
│   │           │       ├── pods.yaml
│   │           │       └── pods.describe.txt
│   │           ├── okp-deployment/      # Intelligent Assistant OKP workload, when enabled
│   │           │   ├── deployment.yaml
│   │           │   ├── deployment.describe.txt
│   │           │   ├── logs/
│   │           │   ├── pods/
│   │           │   ├── processes/
│   │           │   └── rollout-history/
│   │           ├── dependencies/        # Additional non-OKP Helm Deployments, if present
│   │           │   └── [deployment-name]/
│   │           │       ├── deployment.yaml
│   │           │       ├── deployment.describe.txt
│   │           │       ├── logs/        # Per-pod, per-container current and previous logs
│   │           │       ├── pods/        # Pod listing and descriptions
│   │           │       └── rollout-history/
│   │           └── db-statefulset/     # Database StatefulSet info (if database enabled)
│   │               ├── db-statefulset.yaml
│   │               ├── db-statefulset.describe.txt
│   │               ├── logs-db.txt     # Database logs
│   │               ├── logs-db-previous.txt
│   │               ├── rollout-history/ # Rollout revision history
│   │               │   ├── history.txt              # kubectl rollout history output
│   │               │   └── controllerrevisions/     # ControllerRevisions backing statefulset revisions
│   │               │       ├── controllerrevisions.yaml
│   │               │       └── controllerrevisions.describe.txt
│   │               └── pods/           # Database pod details
│   │                   ├── pods.txt
│   │                   ├── pods.yaml
│   │                   └── pods.describe.txt
│   └── standalone/                 # Standalone Helm deployments (helm template + kubectl apply)
│       └── ns=[namespace]/         # Per-namespace organization
│           └── [workload-name]/    # Per-workload directory (Deployment or StatefulSet name)
│               ├── standalone-note.txt   # Explanation of standalone detection
│               ├── helm-metadata.txt     # Extracted Helm labels (chart, instance, version)
│               ├── deployment.yaml       # Deployment YAML (or statefulset.yaml)
│               ├── deployment.describe.txt
│               ├── deployment/           # Application deployment info (same as native releases)
│               │   ├── logs/
│               │   ├── data/
│               │   ├── pods/
│               │   ├── processes/
│               │   └── rollout-history/
│               ├── okp-deployment/      # Intelligent Assistant OKP workload, when enabled
│               │   └── [same workload structure as above, without app data or heap dumps]
│               └── dependencies/         # Dependent services (e.g., PostgreSQL from subchart)
│                   └── [dep-name]/       # Per-dependency directory
│                       ├── statefulset.yaml    # Dependency workload YAML
│                       ├── statefulset.describe.txt
│                       └── logs-[pod].txt      # Dependency logs
├── orchestrator/                   # Orchestrator-flavored deployment data (if detected)
│   ├── summary.txt                 # Summary of all detected Orchestrator components and versions
│   ├── serverless-operators/       # OpenShift Serverless operators information
│   │   ├── ns=openshift-serverless/        # OpenShift Serverless operator namespace
│   │   │   ├── csv-list.txt                # ClusterServiceVersion list (operator version)
│   │   │   ├── csv-all.yaml                # CSV details
│   │   │   ├── deployments.txt             # Operator deployments
│   │   │   ├── pods.txt                    # Operator pods
│   │   │   ├── subscriptions.txt           # OLM subscriptions
│   │   │   └── logs-*.txt                  # Operator logs
│   │   └── ns=openshift-serverless-logic/  # OpenShift Serverless Logic operator namespace
│   │       ├── csv-list.txt                # ClusterServiceVersion list (operator version)
│   │       ├── csv-all.yaml                # CSV details
│   │       ├── deployments.txt             # Operator deployments
│   │       ├── pods.txt                    # Operator pods
│   │       ├── subscriptions.txt           # OLM subscriptions
│   │       └── logs-logic-operator.txt     # Logic operator logs
│   ├── crds/                       # Orchestrator-related Custom Resource Definitions
│   │   ├── found-crds.txt          # List of detected Orchestrator CRDs
│   │   ├── sonataflowplatforms.sonataflow.org.yaml     # SonataFlowPlatform CRD
│   │   ├── sonataflows.sonataflow.org.yaml             # SonataFlow CRD
│   │   ├── knativeservings.operator.knative.dev.yaml   # KnativeServing CRD
│   │   └── knativeeventings.operator.knative.dev.yaml  # KnativeEventing CRD
│   ├── sonataflow-platforms/       # SonataFlowPlatform Custom Resources
│   │   ├── all-sonataflow-platforms.txt    # List of all SonataFlowPlatform CRs
│   │   └── ns=[namespace]/         # Per-namespace SonataFlowPlatform data
│   │       └── [platform-name]/    # Per-platform directory
│   │           ├── [platform-name].yaml    # SonataFlowPlatform CR definition
│   │           ├── describe.txt            # CR description
│   │           ├── related-deployments.txt # Platform-related deployments
│   │           ├── related-services.txt    # Platform-related services
│   │           └── logs.txt                # Platform-related logs
│   ├── sonataflow-workflows/       # SonataFlow Workflow Custom Resources
│   │   ├── all-sonataflow-workflows.txt   # List of all SonataFlow workflows
│   │   └── ns=[namespace]/         # Per-namespace workflow data
│   │       ├── all-workflows.txt   # List of workflows in this namespace
│   │       └── [workflow-name]/    # Per-workflow directory
│   │           ├── workflow.yaml   # SonataFlow workflow definition
│   │           ├── describe.txt    # Workflow description
│   │           ├── pods.txt        # Workflow pods
│   │           └── logs.txt        # Workflow logs
│   └── knative/                    # Knative resources
│       ├── knative-serving-list.txt        # KnativeServing CRs list
│       ├── knative-serving.yaml            # KnativeServing CR details
│       ├── knative-eventing-list.txt       # KnativeEventing CRs list
│       ├── knative-eventing.yaml           # KnativeEventing CR details
│       ├── knative-kafka-list.txt          # KnativeKafka CRs list
│       ├── knative-kafka.yaml              # KnativeKafka CR details
│       ├── knative-serving/                # knative-serving namespace resources
│       │   ├── deployments.txt
│       │   ├── pods.txt
│       │   └── services.txt
│       └── knative-eventing/               # knative-eventing namespace resources
│           ├── deployments.txt
│           ├── pods.txt
│           └── services.txt
└── operator/                       # Operator deployment data (if RHDH operators found)
    ├── all-deployments.txt         # List of all RHDH operator deployments
    ├── olm/                        # OLM information
    │   ├── rhdh-csv-all.txt        # ClusterServiceVersions
    │   ├── rhdh-subscriptions-all.txt # Subscriptions
    │   ├── installplans-all.txt     # InstallPlans
    │   ├── operatorgroups-all.txt   # OperatorGroups
    │   └── catalogsources-all.txt   # CatalogSources
    ├── crds/                       # Custom Resource Definitions
    │   ├── all-crds.txt            # All CRDs in cluster
    │   ├── backstages.rhdh.redhat.com.yaml # RHDH CRD definition
    │   └── backstages.rhdh.redhat.com.describe.txt # CRD description
    ├── ns=[operator-namespace]/     # Per-operator-namespace data (e.g., ns=rhdh-operator)
    │   ├── all-resources.txt       # All resources in namespace
    │   ├── configs/                # ConfigMaps with both formats
    │   │   ├── all-configmaps.txt
    │   │   ├── [configmap-name].yaml       # Full ConfigMap YAML
    │   │   └── [configmap-name].describe.txt # kubectl describe output
    │   ├── deployments/            # Operator deployments
    │   │   ├── all-deployments.txt
    │   │   ├── [deployment-selector].yaml
    │   │   └── [deployment-selector].describe.txt
    │   ├── logs.txt               # Operator logs
    │   ├── logs-previous.txt      # Operator logs (previous instances)
    │   └── pprof/                 # Go pprof profiles (if --with-heap-dumps used)
    │       ├── deployment.yaml
    │       ├── list-pods.txt      # Only if listing pods failed
    │       ├── no-pods.txt        # Only if no running operator pod
    │       └── pod=[pod-name]/
    │           ├── pod-spec.yaml
    │           ├── pprof.log
    │           ├── pprof-analysis.txt       # Full success only
    │           ├── pprof-not-enabled.txt    # Env unset on Deployment and Pod
    │           ├── collection-failed.txt    # Configured but unreachable / invalid / partial
    │           ├── operator-heap.pb.gz
    │           ├── operator-allocs.pb.gz
    │           └── operator-goroutine.txt
    └── backstage-crs/              # Backstage Custom Resources
        ├── all-backstage-crs.txt   # List of all Backstage CRs
        └── ns=[cr-namespace]/      # Per-CR-namespace data (where Backstage CRs are deployed)
            ├── _configmaps/        # Namespace-wide ConfigMaps with both formats
            │   ├── [configmap-name].yaml               # Full ConfigMap YAML
            │   └── [configmap-name].describe.txt       # kubectl describe output
            ├── _secrets/           # Namespace-wide Secrets (sanitized)
            │   ├── [secret-name].yaml                  # Full Secret YAML (sanitized)
            │   └── [secret-name].describe.txt          # kubectl describe output (data redacted)
            └── [cr-name]/          # Per-CR directory
                ├── [cr-name].yaml      # CR definition
                ├── describe.txt        # CR description
                ├── warning-dual-workload.txt  # Warning if both Deployment and StatefulSet exist
                ├── deployment/         # RHDH workload (Deployment or StatefulSet)
                │   ├── deployment.yaml              # or statefulset.yaml if kind is StatefulSet
                │   ├── deployment.describe.txt      # or statefulset.describe.txt
                │   ├── logs/           # Per-pod, per-container logs (all replicas)
                │   │   └── pod=[pod-name]/
                │   │       ├── logs-app.current.txt  # Aggregated current logs (all containers)
                │   │       ├── logs-app.previous.txt # Aggregated previous logs (all containers)
                │   │       └── container=[container-name]/
                │   │           ├── current.txt     # Current container logs
                │   │           └── previous.txt    # Previous container instance logs
                │   ├── data/           # Per-pod application data (all running replicas)
                │   │   └── pod=[pod-name]/
                │   │       └── container=backstage-backend/
                │   │           ├── env-vars.txt                # RHDH/Backstage environment variables
                │   │           ├── app-container-userid.txt    # "uid=1001 gid=0(root) groups=0(root)"
                │   │           ├── backstage.json              # {"version": "1.39.1"}
                │   │           ├── build-metadata.json         # RHDH version, source repos
                │   │           ├── node-version.txt            # "v22.16.0"
                │   │           ├── dynamic-plugins-root.fs.txt # Directory listing with plugin packages
                │   │           ├── app-config.dynamic-plugins.yaml # Generated app config
                │   │           └── dynamic-plugins-root/       # package.json per plugin (metadata only)
                │   │               └── <plugin>/package.json
                │   ├── heap-dumps/     # Memory heap dumps (if --with-heap-dumps used)
                │   │   └── pod=[pod-name]/
                │   │       ├── pod-spec.yaml           # Pod specification
                │   │       └── container=[container-name]/
                │   │           ├── heapdump-[timestamp].heapsnapshot  # Heap dump (100MB-1GB+)
                │   │           ├── process-info.txt        # Process and memory info
                │   │           └── heap-dump.log           # Collection logs
                │   ├── processes/      # Process list from running pods (all replicas)
                │   │   └── pod=[pod-name]/
                │   │       └── container=[container-name].txt  # Process list per container
                │   ├── rollout-history/ # Rollout revision history
                │   │   ├── history.txt          # kubectl rollout history output
                │   │   └── replicasets/          # or controllerrevisions/ for StatefulSets
                │   │       ├── replicasets.yaml
                │   │       └── replicasets.describe.txt
                │   └── pods/           # Pod listing and details
                │       ├── pods.txt
                │       ├── pods.yaml
                │       └── pods.describe.txt
                ├── rhdh-statefulset/   # Only if dual workload detected (see warning-dual-workload.txt)
                │   └── [same structure as deployment/ above, with statefulset.yaml]
                ├── okp-deployment/     # Operator-managed OKP workload, when the add-on is enabled
                │   └── [same workload structure as deployment/ above, without app data or heap dumps]
                └── db-statefulset/     # Database StatefulSet (if database enabled)
                    ├── db-statefulset.yaml
                    ├── db-statefulset.describe.txt
                    ├── logs-db.txt     # Database logs
                    ├── logs-db-previous.txt
                    ├── rollout-history/ # Rollout revision history
                    │   ├── history.txt              # kubectl rollout history output
                    │   └── controllerrevisions/     # ControllerRevisions backing statefulset revisions
                    │       ├── controllerrevisions.yaml
                    │       └── controllerrevisions.describe.txt
                    └── pods/           # Database pods
                        ├── pods.txt
                        ├── pods.yaml
                        └── pods.describe.txt
```

</details>

> **Note**: The tool automatically detects and collects data for both Helm and Operator-based RHDH deployments. For cluster-wide information, use the `--with-cluster-info` flag or combine with standard `oc adm must-gather`.

### Incomplete collection

When one or more collectors fail, the tool writes a `GATHER-INCOMPLETE.txt`
marker file at the bundle root listing the collectors that did not complete.
An exit code of zero does not guarantee a complete gather; check for the
presence of this file to detect partial collection. The marker does not
cover external termination (such as the `oc adm must-gather` volume guard)
or write errors that a collector neither returns nor records in the bundle
(as an error file).

A fully successful re-run into the same output directory removes a marker
left by an earlier run. A re-run that fails during startup, before any
collector runs, leaves an existing marker in place, so a partial bundle
keeps its warning.

## Contributing and reporting issues

See [CONTRIBUTING.md](./CONTRIBUTING.md).

## License

Apache License 2.0 - see [LICENSE](LICENSE) for details.
