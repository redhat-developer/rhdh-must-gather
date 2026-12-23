#!/bin/bash
# E2E test script for rhdh-must-gather
# This script runs the must-gather against a Kubernetes or OpenShift cluster and validates the output.
# It automatically detects the cluster type and uses the appropriate deployment method.
#
# Usage:
#   ./tests/e2e/run-e2e-tests.sh --image <image> [OPTIONS]
#   ./tests/e2e/run-e2e-tests.sh --local [OPTIONS]
#
# Options:
#   --image <image>     Full image name (required unless --local is used)
#   --local             Run in local mode using 'make clean-out run-local' (no image required)
#   --target-branch <branch> Target branch (used for defaults, default: main)
#   --operator-branch <branch> Override RHDH operator branch (default: derived from --target-branch)
#   --chart-branch <branch> Override RHDH Helm chart branch (default: derived from --target-branch)
#   --helm-values-file <file> Override Helm values file (default: auto-generated from --target-branch)
#   --skip-helm         Skip Helm release test
#   --skip-helm-standalone Skip standalone Helm deployment test
#   --skip-operator     Skip Operator test
#   --with-heap-dumps   Collect heap dumps from ALL instances (nightly mode).
#                       Without this flag, heap dumps are only collected from RHDHSUPP-308 test instance.
#   --heap-dump-method <method>  Heap dump method: 'inspector' (default) or 'sigusr2'. Only used with --with-heap-dumps.
#   --with-operator-pprof   Enable PPROF_BIND_ADDRESS on the operator and require successful pprof profiles in validation
#   --helm-timeout <duration>  Timeout for Helm install/upgrade (default: 60m)
#   --help              Show this help message
#
# Examples:
#   ./tests/e2e/run-e2e-tests.sh --image quay.io/rhdh-community/rhdh-must-gather:pr-123
#   ./tests/e2e/run-e2e-tests.sh --image quay.io/rhdh-community/rhdh-must-gather:pr-123 --skip-operator
#   ./tests/e2e/run-e2e-tests.sh --image quay.io/rhdh-community/rhdh-must-gather:pr-123 --skip-helm --skip-helm-standalone
#   ./tests/e2e/run-e2e-tests.sh --local
#

set -euo pipefail

# Get script directory for sourcing lib and calling test scripts
SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"

# shellcheck source=tests/e2e/lib/test-utils.sh
source "$SCRIPT_DIR/lib/test-utils.sh"

show_help() {
    sed -n '2,/^$/p' "$0" | sed 's/^#//; s/^ //; /^$/d'
    exit 0
}

# Dump debug information to help troubleshoot CI failures
# This function is automatically triggered on non-zero exit via the cleanup trap
# shellcheck disable=SC2329
dump_debug_info() {
    log_warn "=== DEBUG INFO START ==="
    log_warn "Script exiting with error, collecting must-gather for debugging..."

    # Clean up cluster-scoped resources (ClusterRole/ClusterRoleBinding) left by
    # the previous must-gather Helm chart. Without this, helm upgrade --install
    # fails because these resources are annotated with the old release namespace.
    local release_label="app.kubernetes.io/instance=rhdh-must-gather"
    kubectl delete clusterrolebinding -l "$release_label" 2>/dev/null || true
    kubectl delete clusterrole -l "$release_label" 2>/dev/null || true

    # Run must-gather to collect cluster state for debugging
    local debug_image="quay.io/rhdh-community/rhdh-must-gather:latest"
    make deploy-k8s \
        FULL_IMAGE_NAME="$debug_image" \
        OUTPUT_FILE=./e2e-cluster.mustgather \
        HELM_SET="" \
        || log_warn "Failed to collect must-gather for debugging"

    log_warn "=== DEBUG INFO END : ./e2e-cluster.mustgather.tar.gz ==="
}

# Cleanup function to handle multiple cleanup tasks
CLEANUP_TASKS=()
# shellcheck disable=SC2329
cleanup() {
    local exit_code=$?
    # Run dump_debug_info if exiting with error (before cleanup destroys the test resources)
    if [ "$exit_code" -ne 0 ]; then
        dump_debug_info
    fi
    for cmd in "${CLEANUP_TASKS[@]}"; do
        log_info "Cleanup: $cmd"
        eval "$cmd" || true
    done
}
trap cleanup EXIT

# Default values
FULL_IMAGE_NAME=""
LOCAL_MODE=false
TARGET_BRANCH="main"
OPERATOR_BRANCH=""
CHART_BRANCH=""
HELM_VALUES_FILE=""
SKIP_HELM=false
SKIP_HELM_STANDALONE=false
SKIP_OPERATOR=false
WITH_HEAP_DUMPS=false
HEAP_DUMP_METHOD=""
WITH_OPERATOR_PPROF=false
HELM_TIMEOUT=""

# Timeout for waiting for RHDH instances to be ready (in seconds)
RHDH_READY_TIMEOUT=600

# Parse named arguments
while [[ $# -gt 0 ]]; do
    case "$1" in
        --image)
            FULL_IMAGE_NAME="$2"
            shift 2
            ;;
        --local)
            LOCAL_MODE=true
            shift
            ;;
        --target-branch)
            TARGET_BRANCH="$2"
            shift 2
            ;;
        --operator-branch)
            OPERATOR_BRANCH="$2"
            shift 2
            ;;
        --chart-branch)
            CHART_BRANCH="$2"
            shift 2
            ;;
        --helm-chart-version)
            log_warn "--helm-chart-version is deprecated and ignored (chart is sourced from rhdh-chart repo)"
            shift 2
            ;;
        --helm-values-file)
            HELM_VALUES_FILE="$2"
            shift 2
            ;;
        --skip-helm)
            SKIP_HELM=true
            shift
            ;;
        --skip-helm-standalone)
            SKIP_HELM_STANDALONE=true
            shift
            ;;
        --skip-operator)
            SKIP_OPERATOR=true
            shift
            ;;
        --with-heap-dumps)
            WITH_HEAP_DUMPS=true
            shift
            ;;
        --heap-dump-method)
            HEAP_DUMP_METHOD="$2"
            shift 2
            ;;
        --with-operator-pprof)
            WITH_OPERATOR_PPROF=true
            shift
            ;;
        --helm-timeout)
            HELM_TIMEOUT="$2"
            shift 2
            ;;
        --help|-h)
            show_help
            ;;
        *)
            log_error "Unknown option: $1"
            log_error "Use --help for usage information."
            exit 1
            ;;
    esac
done

if [ "$LOCAL_MODE" = true ] && [ -n "$FULL_IMAGE_NAME" ]; then
    log_warn "--image is ignored when --local is used"
fi

if [ "$LOCAL_MODE" = false ] && [ -z "$FULL_IMAGE_NAME" ]; then
    log_error "Error: --image is required (or use --local for local mode)"
    log_error "Use --help for usage information."
    exit 1
fi

if [ "$LOCAL_MODE" = true ]; then
    log_info "Starting E2E tests in local mode"
else
    log_info "Starting E2E tests with image: $FULL_IMAGE_NAME"

    # Extract registry, image name, and tag from full image name
    # e.g., quay.io/rhdh-community/rhdh-must-gather:pr-123
    REGISTRY=$(echo "$FULL_IMAGE_NAME" | cut -d'/' -f1)
    IMAGE_NAME=$(echo "$FULL_IMAGE_NAME" | cut -d':' -f1 | cut -d'/' -f2-)
    IMAGE_TAG=$(echo "$FULL_IMAGE_NAME" | cut -d':' -f2)

    log_info "Registry: $REGISTRY"
    log_info "Image name: $IMAGE_NAME"
    log_info "Image tag: $IMAGE_TAG"
fi

# Log skip options
if [ "$SKIP_HELM" = true ]; then
    log_info "Skipping Helm release test (--skip-helm)"
fi
if [ "$SKIP_HELM_STANDALONE" = true ]; then
    log_info "Skipping standalone Helm deployment test (--skip-helm-standalone)"
fi
if [ "$WITH_OPERATOR_PPROF" = true ]; then
    log_info "Operator pprof collection: enabled (--with-operator-pprof)"
fi
if [ "$SKIP_OPERATOR" = true ]; then
    log_info "Skipping Operator test (--skip-operator)"
fi
if [ "$WITH_HEAP_DUMPS" = true ]; then
    log_info "Heap dump collection: ALL instances (--with-heap-dumps)"
    if [ -n "$HEAP_DUMP_METHOD" ]; then
        log_info "Heap dump method: $HEAP_DUMP_METHOD"
    fi
else
    log_info "Heap dump collection: RHDHSUPP-308 instance only"
fi

# Ensure we're in the project root
PROJECT_ROOT="$(cd "$SCRIPT_DIR/../.." && pwd)"
cd "$PROJECT_ROOT"

log_info "Working directory: $PROJECT_ROOT"

# Use override branches if provided, otherwise use TARGET_BRANCH
EFFECTIVE_OPERATOR_BRANCH="${OPERATOR_BRANCH:-$TARGET_BRANCH}"
EFFECTIVE_CHART_BRANCH="${CHART_BRANCH:-$TARGET_BRANCH}"

# Generate timestamp for namespace naming
TIMESTAMP=$(date +%s)

# Track namespaces for common validation
ALL_NAMESPACES=()

# ============================================================================
# SETUP PHASE: Deploy RHDH instances
# ============================================================================
log_info ""
log_info "=========================================="
log_info "Setting up RHDH instances for testing"
log_info "=========================================="

# Clone the RHDH Helm chart repo to use the chart source directly.
# This avoids downstream OCI chart quirks (digest-based image refs,
# lightspeed enabled by default, etc.).
RHDH_CHART_PATH=""
if [ "$SKIP_HELM" = false ] || [ "$SKIP_HELM_STANDALONE" = false ]; then
    RHDH_CHART_DIR="$(mktemp -d)"
    CLEANUP_TASKS+=("rm -rf $RHDH_CHART_DIR")
    log_info "Cloning redhat-developer/rhdh-chart (branch: $EFFECTIVE_CHART_BRANCH)..."
    git clone --depth 1 --branch "$EFFECTIVE_CHART_BRANCH" \
        https://github.com/redhat-developer/rhdh-chart.git "$RHDH_CHART_DIR"
    RHDH_CHART_PATH="$RHDH_CHART_DIR/charts/rhdh"
    helm repo add bitnami https://charts.bitnami.com/bitnami 2>/dev/null || true
    helm dependency build "$RHDH_CHART_PATH"
fi

# --- Helm Release Setup ---
NS_HELM=""
HELM_RELEASE=""
if [ "$SKIP_HELM" = false ]; then
    NS_HELM="test-e2e-helm-$TIMESTAMP"
    log_info "Creating namespace: $NS_HELM"
    kubectl create namespace "$NS_HELM"
    CLEANUP_TASKS+=("kubectl delete namespace $NS_HELM --wait=false")
    ALL_NAMESPACES+=("$NS_HELM")

    log_info "Deploying Helm release with 2 replicas..."
    # Use provided values file or generate one based on resolved chart major version
    if [ -n "$HELM_VALUES_FILE" ]; then
        if [ ! -f "$HELM_VALUES_FILE" ]; then
            log_error "Helm values file not found: $HELM_VALUES_FILE"
            exit 1
        fi
        log_info "Using provided Helm values file: $HELM_VALUES_FILE"
        TEMP_VALUES_FILE="$HELM_VALUES_FILE"
    else
        TEMP_VALUES_FILE="$(mktemp)"
        cat > "$TEMP_VALUES_FILE" <<EOF
replicaCount: 2
host: rhdh-helm.127.0.0.1.sslip.io
resources: null
intelligentAssistant:
  plugins: []
dynamicPlugins:
  includes: []
  plugins: []
  initContainer:
    resources: null
openshift:
  route:
    enabled: false
ingress:
  enabled: true
extraEnv:
  - name: RHDH_MISCONFIG_TRIGGER
    valueFrom:
      secretKeyRef:
        name: nonexistent-secret
        key: dummy
EOF
        if [ "$HEAP_DUMP_METHOD" = "sigusr2" ]; then
            cat >> "$TEMP_VALUES_FILE" <<'EOF'
  - name: NODE_OPTIONS
    value: "--heapsnapshot-signal=SIGUSR2 --diagnostic-dir=/tmp"
EOF
        fi
    fi

    HELM_RELEASE="my-helm"
    helm -n "$NS_HELM" install "$HELM_RELEASE" "$RHDH_CHART_PATH" --values "$TEMP_VALUES_FILE"

    log_info "Waiting for 2 Helm-deployed pods: init complete, then backstage-backend -> CreateContainerConfigError (expected misconfig)..."
    if ! wait_for_helm_misconfigured_backstage_pods "$NS_HELM" "$HELM_RELEASE" 2 "$RHDH_READY_TIMEOUT"; then
        exit 1
    fi
    log_info "Helm release '$HELM_RELEASE' with 2 replicas deployed successfully in namespace $NS_HELM"
else
    log_info "Skipping Helm release setup"
fi

# --- Standalone Helm Setup ---
NS_STANDALONE=""
STANDALONE_DEPLOY=""
STANDALONE_POSTGRES=""
if [ "$SKIP_HELM_STANDALONE" = false ]; then
    NS_STANDALONE="test-e2e-standalone-$TIMESTAMP"
    log_info "Creating namespace: $NS_STANDALONE"
    kubectl create namespace "$NS_STANDALONE"
    CLEANUP_TASKS+=("kubectl delete namespace $NS_STANDALONE --wait=false")
    ALL_NAMESPACES+=("$NS_STANDALONE")

    log_info "Deploying standalone Helm release (helm template + kubectl apply)..."
    STANDALONE_RELEASE="my-helm-standalone"
    STANDALONE_VALUES_FILE="$(mktemp)"
    # Default plugins must be included here: IA (Intelligent Assistant) is
    # enabled by default in RHDH and requires its plugin from the default catalog.
    cat > "$STANDALONE_VALUES_FILE" <<EOF
host: rhdh-standalone.127.0.0.1.sslip.io
dynamicPlugins:
  includes:
    - dynamic-plugins.default.yaml
openshift:
  route:
    enabled: false
ingress:
  enabled: true
EOF
    if [ "$HEAP_DUMP_METHOD" = "sigusr2" ]; then
        cat >> "$STANDALONE_VALUES_FILE" <<'EOF'
extraEnv:
  - name: NODE_OPTIONS
    value: "--heapsnapshot-signal=SIGUSR2 --diagnostic-dir=/tmp"
EOF
    fi

    # Render the Helm chart and apply directly (no Helm release tracking)
    log_info "Rendering Helm chart with 'helm template' and applying with kubectl..."
    helm template "$STANDALONE_RELEASE" "$RHDH_CHART_PATH" \
        --namespace "$NS_STANDALONE" \
        --values "$STANDALONE_VALUES_FILE" | kubectl apply -n "$NS_STANDALONE" -f -

    # Wait for the standalone-deployed RHDH pod to be running (not necessarily Ready)
    log_info "Waiting for standalone-deployed RHDH pod to be running..."
    STANDALONE_POD=""
    TIMEOUT=$RHDH_READY_TIMEOUT
    until STANDALONE_POD=$(kubectl -n "$NS_STANDALONE" get pods -l "app.kubernetes.io/instance=$STANDALONE_RELEASE" -o jsonpath='{.items[0].metadata.name}' 2>/dev/null) && [ -n "$STANDALONE_POD" ]; do
        sleep 2
        TIMEOUT=$((TIMEOUT - 2))
        if [ $TIMEOUT -le 0 ]; then
            break
        fi
    done
    if [ -z "$STANDALONE_POD" ]; then
        log_error "Could not find standalone-deployed RHDH pod in namespace $NS_STANDALONE."
        exit 1
    fi
    log_info "Found standalone-deployed pod: $STANDALONE_POD"
    if ! kubectl -n "$NS_STANDALONE" wait --for=jsonpath='{.status.phase}'=Running pod/"$STANDALONE_POD" --timeout=${RHDH_READY_TIMEOUT}s; then
        log_error "Standalone-deployed pod $STANDALONE_POD did not reach Running state."
        exit 1
    fi
    log_info "Standalone-deployed pod $STANDALONE_POD is running."

    # Get the deployment name
    STANDALONE_DEPLOY=$(kubectl -n "$NS_STANDALONE" get deployment -l "app.kubernetes.io/instance=$STANDALONE_RELEASE" -o jsonpath='{.items[0].metadata.name}' 2>/dev/null || true)
    if [ -z "$STANDALONE_DEPLOY" ]; then
        log_error "Could not find standalone deployment in namespace $NS_STANDALONE."
        exit 1
    fi

    # Get the PostgreSQL StatefulSet name (dependent service from subchart)
    STANDALONE_POSTGRES=$(kubectl -n "$NS_STANDALONE" get statefulset -l "app.kubernetes.io/managed-by=Helm,app.kubernetes.io/instance=$STANDALONE_RELEASE,app.kubernetes.io/name=postgresql" -o jsonpath='{.items[0].metadata.name}' 2>/dev/null || true)
    if [ -z "$STANDALONE_POSTGRES" ]; then
        log_warn "Could not find PostgreSQL StatefulSet in namespace $NS_STANDALONE (may not be part of this chart version)"
    else
        log_info "Found PostgreSQL StatefulSet: $STANDALONE_POSTGRES"
        kubectl -n "$NS_STANDALONE" wait --for=jsonpath='{.status.phase}'=Running pod/"${STANDALONE_POSTGRES}-0" --timeout=${RHDH_READY_TIMEOUT}s 2>/dev/null || true
    fi
    log_info "Standalone deployment '$STANDALONE_DEPLOY' deployed successfully in namespace $NS_STANDALONE"
else
    log_info "Skipping standalone Helm deployment setup"
fi

# --- Operator Setup ---
NS_OPERATOR=""
NS_STATEFULSET=""
BACKSTAGE_CR=""
BACKSTAGE_CR_STATEFULSET=""
if [ "$SKIP_OPERATOR" = false ]; then
    log_info "Deploying RHDH Operator from branch: $EFFECTIVE_OPERATOR_BRANCH..."
    OPERATOR_MANIFEST="https://raw.githubusercontent.com/redhat-developer/rhdh-operator/$EFFECTIVE_OPERATOR_BRANCH/dist/rhdh/install.yaml"
    # The operator's install.yaml bundles CRDs and CRs (e.g. DevHubPluginCatalog)
    # in a single manifest. Applying it in one pass races: the API server needs
    # time to register CRD endpoints before CRs of that kind can be created.
    # Work around this by applying CRDs first, waiting, then applying the full
    # manifest including CRs.
    OPERATOR_MANIFEST_FILE=$(mktemp)
    curl --proto '=https' --proto-redir '=https' -fsSL "$OPERATOR_MANIFEST" -o "$OPERATOR_MANIFEST_FILE"
    if [ "$EFFECTIVE_OPERATOR_BRANCH" = "main" ]; then
        # On main, the manifest references the productized operator image
        # (quay.io/rhdh/rhdh-rhel10-operator or quay.io/rhdh/rhdh-rhel9-operator),
        # which may be outdated or unavailable. Swap it for the upstream 'next' tag
        # so E2E tests always run against a current build of the operator.
        UPSTREAM_OPERATOR_IMAGE="quay.io/rhdh-community/operator:next"
        sed -i.bak \
            -e "s|quay.io/rhdh/rhdh-rhel9-operator:[^ ]*|${UPSTREAM_OPERATOR_IMAGE}|g" \
            -e "s|quay.io/rhdh/rhdh-rhel10-operator:[^ ]*|${UPSTREAM_OPERATOR_IMAGE}|g" \
            "$OPERATOR_MANIFEST_FILE" && rm -f "${OPERATOR_MANIFEST_FILE}.bak"
    fi
    # CR kinds whose CRDs are defined in the same manifest. Applied separately
    # after CRDs are established to avoid the registration race.
    OPERATOR_CR_KINDS=(
        "DevHubPluginCatalog"
    )
    if [ ${#OPERATOR_CR_KINDS[@]} -gt 0 ]; then
        # Build a yq select expression that excludes all CR kinds
        YQ_FILTER="select(.kind != \"${OPERATOR_CR_KINDS[0]}\""
        for kind in "${OPERATOR_CR_KINDS[@]:1}"; do
            YQ_FILTER="$YQ_FILTER and .kind != \"$kind\""
        done
        YQ_FILTER="$YQ_FILTER)"
        # Use the filtered manifest for cleanup — if setup aborts before the CR
        # API is registered, kubectl delete on the full manifest would fail to
        # resolve the CR kind. Deleting the CRD cascades to any CR instances.
        OPERATOR_MANIFEST_FILTERED=$(mktemp)
        yq "$YQ_FILTER" "$OPERATOR_MANIFEST_FILE" > "$OPERATOR_MANIFEST_FILTERED"
        CLEANUP_TASKS+=("kubectl delete -f $OPERATOR_MANIFEST_FILTERED --wait=false")
        CLEANUP_TASKS+=("rm -f $OPERATOR_MANIFEST_FILTERED")
        # Apply the filtered manifest first
        kubectl apply -f "$OPERATOR_MANIFEST_FILTERED"
        # Wait for CRDs to be fully registered
        for crd in $(kubectl get crds -o name 2>/dev/null | grep '\.rhdh\.redhat\.com$'); do
            kubectl wait --for=condition=Established "$crd" --timeout=30s
        done
    else
        CLEANUP_TASKS+=("kubectl delete -f $OPERATOR_MANIFEST_FILE --wait=false")
    fi
    CLEANUP_TASKS+=("rm -f $OPERATOR_MANIFEST_FILE")
    # Apply the full manifest (including CRs if any were deferred above)
    kubectl apply -f "$OPERATOR_MANIFEST_FILE"

    log_info "Waiting for rhdh-operator deployment to be available in rhdh-operator namespace..."
    if ! kubectl -n rhdh-operator wait --for=condition=Available deployment/rhdh-operator --timeout=${RHDH_READY_TIMEOUT}s; then
        log_error "Timed out waiting for rhdh-operator deployment to be available."
        exit 1
    fi
    log_info "rhdh-operator deployment is now available."

    if [ "$WITH_OPERATOR_PPROF" = true ]; then
        log_info "Enabling operator Go pprof (PPROF_BIND_ADDRESS=127.0.0.1:6060)..."
        kubectl -n rhdh-operator set env deployment/rhdh-operator PPROF_BIND_ADDRESS=127.0.0.1:6060
        kubectl -n rhdh-operator rollout status deployment/rhdh-operator --timeout=${RHDH_READY_TIMEOUT}s
    fi

    ALL_NAMESPACES+=("rhdh-operator")

    # Create namespaces for Backstage CRs
    NS_OPERATOR="test-e2e-operator-$TIMESTAMP"
    NS_STATEFULSET="test-e2e-sts-$TIMESTAMP"
    kubectl create namespace "$NS_OPERATOR"
    kubectl create namespace "$NS_STATEFULSET"
    CLEANUP_TASKS+=("kubectl delete namespace $NS_OPERATOR --wait=false")
    CLEANUP_TASKS+=("kubectl delete namespace $NS_STATEFULSET --wait=false")
    ALL_NAMESPACES+=("$NS_OPERATOR" "$NS_STATEFULSET")

    # Create ConfigMap to disable default dynamic plugins for faster startup
    DYNAMIC_PLUGINS_CM="dynamic-plugins-config"
    log_info "Creating dynamic plugins ConfigMap..."
    for ns in "$NS_OPERATOR" "$NS_STATEFULSET"; do
        kubectl -n "$ns" apply -f - <<EOF
apiVersion: v1
kind: ConfigMap
metadata:
  name: $DYNAMIC_PLUGINS_CM
data:
  dynamic-plugins.yaml: |
    includes:
      - dynamic-plugins.default.yaml
    plugins: []
EOF
    done

    log_info "Deploying Backstage CR (kind: Deployment in v1alpha4)..."
    BACKSTAGE_CR="my-op"
    BACKSTAGE_CR_EXTRA_ENVS=""
    if [ "$HEAP_DUMP_METHOD" = "sigusr2" ]; then
        BACKSTAGE_CR_EXTRA_ENVS='
    extraEnvs:
      envs:
        - name: NODE_OPTIONS
          value: "--heapsnapshot-signal=SIGUSR2 --diagnostic-dir=/tmp"'
    fi
    kubectl -n "$NS_OPERATOR" apply -f - <<EOF
apiVersion: rhdh.redhat.com/v1alpha4
kind: Backstage
metadata:
  name: $BACKSTAGE_CR
spec:
  application:
    dynamicPluginsConfigMapName: $DYNAMIC_PLUGINS_CM
$BACKSTAGE_CR_EXTRA_ENVS
EOF

    log_info "Deploying Backstage CR (kind: StatefulSet in v1alpha5)..."
    BACKSTAGE_CR_STATEFULSET="my-op-statefulset"
    BACKSTAGE_CR_STS_EXTRA=""
    if [ "$HEAP_DUMP_METHOD" = "sigusr2" ]; then
        BACKSTAGE_CR_STS_EXTRA='
    extraEnvs:
      envs:
        - name: NODE_OPTIONS
          value: "--heapsnapshot-signal=SIGUSR2 --diagnostic-dir=/tmp"'
    fi
    kubectl -n "$NS_STATEFULSET" apply -f - <<EOF
apiVersion: rhdh.redhat.com/v1alpha5
kind: Backstage
metadata:
  name: $BACKSTAGE_CR_STATEFULSET
spec:
  deployment:
    kind: StatefulSet
  application:
    dynamicPluginsConfigMapName: $DYNAMIC_PLUGINS_CM
$BACKSTAGE_CR_STS_EXTRA
EOF

    # Wait for the Backstage pod to be running (not necessarily Ready - we just need it to exist for must-gather)
    log_info "Waiting for Backstage pod for CR $BACKSTAGE_CR to be running..."
    OPERATOR_POD=""
    TIMEOUT=$RHDH_READY_TIMEOUT
    until OPERATOR_POD=$(kubectl -n "$NS_OPERATOR" get pods -l "rhdh.redhat.com/app=backstage-$BACKSTAGE_CR" -o jsonpath='{.items[0].metadata.name}' 2>/dev/null) && [ -n "$OPERATOR_POD" ]; do
        sleep 2
        TIMEOUT=$((TIMEOUT - 2))
        if [ $TIMEOUT -le 0 ]; then
            log_error "Timed out waiting for Backstage pod for CR $BACKSTAGE_CR to appear."
            exit 1
        fi
    done
    log_info "Found Backstage pod: $OPERATOR_POD, waiting for it to be running..."
    if ! kubectl -n "$NS_OPERATOR" wait --for=jsonpath='{.status.phase}'=Running pod/"$OPERATOR_POD" --timeout=${RHDH_READY_TIMEOUT}s; then
        log_error "Backstage pod $OPERATOR_POD did not reach Running state."
        exit 1
    fi
    log_info "Backstage pod $OPERATOR_POD is now running."

    log_info "Waiting for Backstage pods for CR $BACKSTAGE_CR_STATEFULSET to be running..."
    STATEFULSET_POD=""
    TIMEOUT=$RHDH_READY_TIMEOUT
    until STATEFULSET_POD=$(kubectl -n "$NS_STATEFULSET" get pods -l "rhdh.redhat.com/app=backstage-$BACKSTAGE_CR_STATEFULSET" -o jsonpath='{.items[0].metadata.name}' 2>/dev/null) && [ -n "$STATEFULSET_POD" ]; do
        sleep 2
        TIMEOUT=$((TIMEOUT - 2))
        if [ $TIMEOUT -le 0 ]; then
            log_error "Timed out waiting for Backstage pod for CR $BACKSTAGE_CR_STATEFULSET to appear."
            exit 1
        fi
    done
    log_info "Found Backstage pod: $STATEFULSET_POD, waiting for it to be running..."
    if ! kubectl -n "$NS_STATEFULSET" wait --for=jsonpath='{.status.phase}'=Running pod/"$STATEFULSET_POD" --timeout=${RHDH_READY_TIMEOUT}s; then
        log_error "Backstage pod $STATEFULSET_POD did not reach Running state."
        exit 1
    fi
    log_info "Backstage pod $STATEFULSET_POD is now running."
else
    log_info "Skipping Operator setup"
fi

# --- RHDHSUPP-308 Test Setup (standalone manifest from helm template) ---
NS_RHDHSUPP308="test-e2e-rhdhsupp308-$TIMESTAMP"
RHDHSUPP308_INSTANCE="rhdhsupp-308"
RHDHSUPP308_DEPLOY="rhdhsupp-308-backstage"
log_info "Creating namespace: $NS_RHDHSUPP308"
kubectl create namespace "$NS_RHDHSUPP308"
CLEANUP_TASKS+=("kubectl delete namespace $NS_RHDHSUPP308 --wait=false")
ALL_NAMESPACES+=("$NS_RHDHSUPP308")

log_info "Deploying RHDHSUPP-308 test manifest..."
RHDHSUPP308_MANIFEST="$SCRIPT_DIR/testdata/RHDHSUPP-308/helm_template_output.test.yaml"
if [ ! -f "$RHDHSUPP308_MANIFEST" ]; then
    log_error "RHDHSUPP-308 test manifest not found: $RHDHSUPP308_MANIFEST"
    exit 1
fi
kubectl apply -n "$NS_RHDHSUPP308" -f "$RHDHSUPP308_MANIFEST"

# Wait for PostgreSQL to be ready first (backstage needs a running DB).
# kubectl wait fails immediately if no pods match, so poll until the pod exists.
log_info "Waiting for RHDHSUPP-308 PostgreSQL pod to appear..."
TIMEOUT=$RHDH_READY_TIMEOUT
until kubectl -n "$NS_RHDHSUPP308" get pods -l "app.kubernetes.io/name=postgresql,app.kubernetes.io/instance=$RHDHSUPP308_INSTANCE" -o name 2>/dev/null | grep -q .; do
    sleep 2
    TIMEOUT=$((TIMEOUT - 2))
    if [ $TIMEOUT -le 0 ]; then
        log_error "RHDHSUPP-308 PostgreSQL pod never appeared."
        kubectl get pods -n "$NS_RHDHSUPP308"
        exit 1
    fi
done
log_info "Waiting for RHDHSUPP-308 PostgreSQL pod to be ready..."
if ! kubectl wait --for=condition=Ready pod -l "app.kubernetes.io/name=postgresql,app.kubernetes.io/instance=$RHDHSUPP308_INSTANCE" \
    -n "$NS_RHDHSUPP308" --timeout=${TIMEOUT}s; then
    log_error "RHDHSUPP-308 PostgreSQL pod did not become ready."
    kubectl get pods -n "$NS_RHDHSUPP308"
    exit 1
fi

# Wait for backstage pod to be ready (not just Running).
log_info "Waiting for RHDHSUPP-308 backstage pod to appear..."
TIMEOUT=$RHDH_READY_TIMEOUT
until kubectl -n "$NS_RHDHSUPP308" get pods -l "app.kubernetes.io/name=backstage,app.kubernetes.io/instance=$RHDHSUPP308_INSTANCE" -o name 2>/dev/null | grep -q .; do
    sleep 2
    TIMEOUT=$((TIMEOUT - 2))
    if [ $TIMEOUT -le 0 ]; then
        log_error "RHDHSUPP-308 backstage pod never appeared."
        kubectl get pods -n "$NS_RHDHSUPP308"
        exit 1
    fi
done
log_info "Waiting for RHDHSUPP-308 backstage pod to be ready..."
if ! kubectl wait --for=condition=Ready pod -l "app.kubernetes.io/name=backstage,app.kubernetes.io/instance=$RHDHSUPP308_INSTANCE" \
    -n "$NS_RHDHSUPP308" --timeout=${TIMEOUT}s; then
    log_error "RHDHSUPP-308 backstage pod did not become ready."
    kubectl get pods -n "$NS_RHDHSUPP308"
    exit 1
fi
RHDHSUPP308_POD=$(kubectl -n "$NS_RHDHSUPP308" get pods -l "app.kubernetes.io/name=backstage,app.kubernetes.io/instance=$RHDHSUPP308_INSTANCE" -o jsonpath='{.items[0].metadata.name}')
log_info "RHDHSUPP-308 pod $RHDHSUPP308_POD is ready."

# ============================================================================
# RUN MUST-GATHER
# ============================================================================
log_info ""
log_info "=========================================="
log_info "Running must-gather"
log_info "=========================================="

GATHER_OPTS="--with-heap-dumps"
GATHER_HELM_SET=""
GATHER_HELM_SET_STRING=""
if [ "$WITH_HEAP_DUMPS" = true ]; then
    # Nightly mode: collect from all instances, with optional method override
    if [ -n "$HEAP_DUMP_METHOD" ]; then
        GATHER_OPTS="$GATHER_OPTS --heap-dump-method $HEAP_DUMP_METHOD"
        # For SIGUSR2, reduce stability wait time for E2E tests (default is 150s)
        # deploy-k8s.sh will pick this up and add it to the Helm values file
        if [ "$HEAP_DUMP_METHOD" = "sigusr2" ]; then
            export HEAP_DUMP_SIGUSR2_STABLE_SECONDS=30
        fi
    fi
    # Heap snapshots are large (~150-180MB each); collecting from all instances
    # plus post-collection obfuscation needs more memory than the chart default.
    GATHER_HELM_SET="resources.limits.memory=1Gi resources.requests.memory=256Mi resources.limits.cpu=1500m resources.requests.cpu=250m"

    # Allow overriding the number of obfuscation workers via env var.
    # deploy-k8s.sh writes HEAP_DUMP_SIGUSR2_STABLE_SECONDS at
    # extraEnvVars[0] when set, so use index 1 in that case to avoid
    # collision; otherwise use index 0.
    # Use --set-string for the value because Helm --set would render a
    # bare number as an integer, but K8s env var values must be strings.
    if [ -n "${OBFUSCATE_WORKERS:-}" ]; then
        if [ -n "${HEAP_DUMP_SIGUSR2_STABLE_SECONDS:-}" ]; then
            WORKER_IDX=1
        else
            WORKER_IDX=0
        fi
        GATHER_HELM_SET="$GATHER_HELM_SET gather.extraEnvVars[$WORKER_IDX].name=OBFUSCATE_WORKERS"
        GATHER_HELM_SET_STRING="gather.extraEnvVars[$WORKER_IDX].value=$OBFUSCATE_WORKERS"
        log_info "Obfuscation workers override: $OBFUSCATE_WORKERS"
    fi
else
    # Regular E2E: collect only from RHDHSUPP-308 instance to speed up testing
    GATHER_OPTS="$GATHER_OPTS --heap-dump-instances $RHDHSUPP308_INSTANCE"
fi

if [ "$LOCAL_MODE" = true ]; then
    log_info "Running in local mode"
    log_info "Running make clean-out run-local..."
    make clean-out run-local OPTS="$GATHER_OPTS"
    OUTPUT_DIR="./out"
    if [ ! -d "$OUTPUT_DIR" ]; then
        log_error "No output directory found at $OUTPUT_DIR!"
        exit 1
    fi
    log_info "Using output directory: $OUTPUT_DIR"
elif is_openshift; then
    log_info "Detected OpenShift cluster"
    if ! command -v oc &>/dev/null; then
        log_error "OpenShift cluster detected but 'oc' command not found. Please install the OpenShift CLI."
        exit 1
    fi
    log_info "Running make deploy-openshift..."
    make deploy-openshift \
        REGISTRY="$REGISTRY" \
        IMAGE_NAME="$IMAGE_NAME" \
        IMAGE_TAG="$IMAGE_TAG" \
        OPTS="$GATHER_OPTS"
    # Find the output directory (most recent must-gather.local.* directory)
    OUTPUT_DIR=$(find . -maxdepth 1 -type d -name 'must-gather.local.*' -printf '%T@ %p\n' 2>/dev/null | sort -rn | head -1 | cut -d' ' -f2-)
    if [ -z "$OUTPUT_DIR" ]; then
        log_error "No output directory found!"
        exit 1
    fi
    log_info "Found output directory: $OUTPUT_DIR"
    # Find the actual data subdirectory (named after the image digest)
    OUTPUT_DIR=$(find "$OUTPUT_DIR" -mindepth 1 -maxdepth 1 -type d ! -name '.*' | head -1)
    if [ -z "$OUTPUT_DIR" ]; then
        log_error "No data subdirectory found in must-gather output!"
        exit 1
    fi
    log_info "Using data directory: $OUTPUT_DIR"
else
    log_info "Detected Kubernetes cluster (non-OpenShift)"
    log_info "Running make deploy-k8s..."
    make deploy-k8s \
        REGISTRY="$REGISTRY" \
        IMAGE_NAME="$IMAGE_NAME" \
        IMAGE_TAG="$IMAGE_TAG" \
        OPTS="$GATHER_OPTS" \
        ${GATHER_HELM_SET:+HELM_SET="$GATHER_HELM_SET"} \
        ${GATHER_HELM_SET_STRING:+HELM_SET_STRING="$GATHER_HELM_SET_STRING"} \
        ${HELM_TIMEOUT:+HELM_TIMEOUT="$HELM_TIMEOUT"} \
        DEPLOY_K8S_EXTRA_OPTS="--no-compress"
    # Find the output tarball (most recent one, .tar or .tar.gz)
    OUTPUT_TARBALL=$(find . -maxdepth 1 \( -name 'rhdh-must-gather-output.k8s.*.tar' -o -name 'rhdh-must-gather-output.k8s.*.tar.gz' \) -printf '%T@ %p\n' 2>/dev/null | sort -rn | head -1 | cut -d' ' -f2-)
    if [ -z "$OUTPUT_TARBALL" ]; then
        log_error "No output tarball found!"
        exit 1
    fi
    log_info "Found output tarball: $OUTPUT_TARBALL"
    # Extract and validate the output
    OUTPUT_DIR="${OUTPUT_TARBALL%.tar.gz}"
    OUTPUT_DIR="${OUTPUT_DIR%.tar}"
    log_info "Extracting to: $OUTPUT_DIR"
    mkdir -p "$OUTPUT_DIR"
    tar xf "$OUTPUT_TARBALL" -C "$OUTPUT_DIR"
fi

# ============================================================================
# VALIDATION PHASE: Run validation scripts
# ============================================================================
log_info ""
log_info "=========================================="
log_info "Running validation checks"
log_info "=========================================="

VALIDATION_FAILURES=0

# Common validations (always run if any test is enabled)
if [ ${#ALL_NAMESPACES[@]} -gt 0 ]; then
    log_info ""
    log_info "Running common validations..."
    COMMON_ARGS=("$OUTPUT_DIR")
    if [ "$LOCAL_MODE" = true ]; then
        COMMON_ARGS+=(--local)
    fi
    # Join namespaces with comma
    NS_LIST=$(IFS=,; echo "${ALL_NAMESPACES[*]}")
    COMMON_ARGS+=(--namespaces "$NS_LIST")
    if ! "$SCRIPT_DIR/validate-common.sh" "${COMMON_ARGS[@]}"; then
        log_error "Common validation failed!"
        ((VALIDATION_FAILURES++))
    fi
fi

# Helm validation
if [ "$SKIP_HELM" = false ] && [ -n "$NS_HELM" ]; then
    log_info ""
    log_info "Running Helm validation..."
    if ! "$SCRIPT_DIR/validate-helm.sh" --validate --output-dir "$OUTPUT_DIR" --namespace "$NS_HELM" --release "$HELM_RELEASE" --replicas 2; then
        log_error "Helm validation failed!"
        ((VALIDATION_FAILURES++))
    fi
fi

# Standalone Helm validation
if [ "$SKIP_HELM_STANDALONE" = false ] && [ -n "$NS_STANDALONE" ]; then
    log_info ""
    log_info "Running standalone Helm validation..."
    STANDALONE_VALIDATE_ARGS=(--validate --output-dir "$OUTPUT_DIR" --namespace "$NS_STANDALONE" --instance "$STANDALONE_RELEASE" --deployment "$STANDALONE_DEPLOY")
    if [ -n "$STANDALONE_POSTGRES" ]; then
        STANDALONE_VALIDATE_ARGS+=(--postgres "$STANDALONE_POSTGRES")
    fi
    if ! "$SCRIPT_DIR/validate-helm-standalone.sh" "${STANDALONE_VALIDATE_ARGS[@]}"; then
        log_error "Standalone Helm validation failed!"
        ((VALIDATION_FAILURES++))
    fi
fi

# Operator validation
if [ "$SKIP_OPERATOR" = false ] && [ -n "$NS_OPERATOR" ]; then
    log_info ""
    log_info "Running Operator validation..."
    VALIDATE_OPERATOR_ARGS=(
        --validate
        --output-dir "$OUTPUT_DIR"
        --cr "$NS_OPERATOR:$BACKSTAGE_CR:1"
        --cr "$NS_STATEFULSET:$BACKSTAGE_CR_STATEFULSET:1"
        --expect-pprof
    )
    # Gather always uses --with-heap-dumps, so assert the pprof outcome path.
    # Strict profile checks only when --with-operator-pprof enabled the operator.
    if [ "$WITH_OPERATOR_PPROF" = true ]; then
        VALIDATE_OPERATOR_ARGS+=(--with-pprof)
    fi
    if ! "$SCRIPT_DIR/validate-operator.sh" "${VALIDATE_OPERATOR_ARGS[@]}"; then
        log_error "Operator validation failed!"
        ((VALIDATION_FAILURES++))
    fi
fi

# RHDHSUPP-308 standalone validation (always runs)
log_info ""
log_info "Running RHDHSUPP-308 standalone validation..."
RHDHSUPP308_POSTGRES="rhdhsupp-308-postgresql"
if ! "$SCRIPT_DIR/validate-helm-standalone.sh" --validate \
    --output-dir "$OUTPUT_DIR" \
    --namespace "$NS_RHDHSUPP308" \
    --instance "$RHDHSUPP308_INSTANCE" \
    --deployment "$RHDHSUPP308_DEPLOY" \
    --postgres "$RHDHSUPP308_POSTGRES"; then
    log_error "RHDHSUPP-308 standalone validation failed!"
    ((VALIDATION_FAILURES++))
fi

# Heap dump validation for RHDHSUPP-308 instance (always runs since heap dumps are always collected)
log_info ""
log_info "Running heap dump validation for RHDHSUPP-308 instance..."
if ! "$SCRIPT_DIR/validate-heap-dumps.sh" --validate \
    --output-dir "$OUTPUT_DIR" \
    --namespace "$NS_RHDHSUPP308" \
    --instance "$RHDHSUPP308_INSTANCE" \
    --deployment "$RHDHSUPP308_DEPLOY" \
    --type standalone \
    --require-success; then
    log_error "Heap dump validation failed for RHDHSUPP-308!"
    ((VALIDATION_FAILURES++))
fi

# Additional heap dump validations (only in nightly mode with --with-heap-dumps)
if [ "$WITH_HEAP_DUMPS" = true ]; then
    # Standalone Helm heap dump validation
    if [ "$SKIP_HELM_STANDALONE" = false ] && [ -n "$NS_STANDALONE" ]; then
        log_info ""
        log_info "Running heap dump validation for standalone Helm deployment..."
        if ! "$SCRIPT_DIR/validate-heap-dumps.sh" --validate \
            --output-dir "$OUTPUT_DIR" \
            --namespace "$NS_STANDALONE" \
            --instance "$STANDALONE_RELEASE" \
            --deployment "$STANDALONE_DEPLOY" \
            --type standalone \
            --require-success; then
            log_error "Heap dump validation failed for standalone Helm!"
            ((VALIDATION_FAILURES++))
        fi
    fi

    # Operator CR heap dump validation (Deployment)
    if [ "$SKIP_OPERATOR" = false ] && [ -n "$NS_OPERATOR" ]; then
        log_info ""
        log_info "Running heap dump validation for Operator CR (Deployment)..."
        if ! "$SCRIPT_DIR/validate-heap-dumps.sh" --validate \
            --output-dir "$OUTPUT_DIR" \
            --namespace "$NS_OPERATOR" \
            --deployment "backstage-$BACKSTAGE_CR" \
            --type operator \
            --cr "$BACKSTAGE_CR" \
            --require-success; then
            log_error "Heap dump validation failed for Operator CR $BACKSTAGE_CR!"
            ((VALIDATION_FAILURES++))
        fi
    fi

    # Operator CR heap dump validation (StatefulSet)
    if [ "$SKIP_OPERATOR" = false ] && [ -n "$NS_STATEFULSET" ]; then
        log_info ""
        log_info "Running heap dump validation for Operator CR (StatefulSet)..."
        if ! "$SCRIPT_DIR/validate-heap-dumps.sh" --validate \
            --output-dir "$OUTPUT_DIR" \
            --namespace "$NS_STATEFULSET" \
            --deployment "backstage-$BACKSTAGE_CR_STATEFULSET" \
            --type operator \
            --cr "$BACKSTAGE_CR_STATEFULSET" \
            --require-success; then
            log_error "Heap dump validation failed for Operator CR $BACKSTAGE_CR_STATEFULSET!"
            ((VALIDATION_FAILURES++))
        fi
    fi
fi

log_info ""
log_info "=========================================="
log_info "E2E Test Summary"
log_info "=========================================="

if [ $VALIDATION_FAILURES -eq 0 ]; then
    log_info "All validation checks passed!"
    exit 0
else
    log_error "$VALIDATION_FAILURES validation suite(s) failed!"
    exit 1
fi
