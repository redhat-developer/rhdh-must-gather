#!/bin/bash
# Validate Operator deployment collection in must-gather output
#
# Usage:
#   ./tests/e2e/test-operator.sh --validate --output-dir <dir> --cr <ns>:<name>:<replicas> [--cr ...]
#
# Options:
#   --output-dir <dir>              Path to must-gather output directory (required)
#   --cr <ns>:<name>:<replicas>     Backstage CR specification (can be specified multiple times)
#                                   - ns: namespace where the CR was deployed
#                                   - name: name of the Backstage CR
#                                   - replicas: expected number of replicas
#   --expect-pprof                  Assert operator pprof outcome under operator/ns=rhdh-operator/pprof
#   --with-pprof                    Require successful profiles (strict); implies --expect-pprof
#
# Exit codes:
#   0 - All validations passed
#   1 - One or more validations failed

set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
# shellcheck source=tests/e2e/lib/test-utils.sh
source "$SCRIPT_DIR/lib/test-utils.sh"

# Default values
MODE=""
OUTPUT_DIR=""
declare -a CR_SPECS=()
EXPECT_PPROF=false
WITH_PPROF=false

# Parse arguments
while [[ $# -gt 0 ]]; do
    case "$1" in
        --validate)
            MODE="validate"
            shift
            ;;
        --output-dir)
            OUTPUT_DIR="$2"
            shift 2
            ;;
        --cr)
            CR_SPECS+=("$2")
            shift 2
            ;;
        --expect-pprof)
            EXPECT_PPROF=true
            shift
            ;;
        --with-pprof)
            WITH_PPROF=true
            EXPECT_PPROF=true
            shift
            ;;
        *)
            log_error "Unknown option: $1"
            exit 1
            ;;
    esac
done

if [ "$MODE" != "validate" ]; then
    log_error "Usage: $0 --validate --output-dir <dir> --cr <ns>:<name>:<replicas> [--cr ...]"
    exit 1
fi

if [ -z "$OUTPUT_DIR" ]; then
    log_error "--output-dir is required"
    exit 1
fi

if [ ${#CR_SPECS[@]} -eq 0 ]; then
    log_error "At least one --cr specification is required"
    exit 1
fi

log_info ""
log_info "=========================================="
log_info "Validating Operator deployment collection"
log_info "=========================================="
log_info "Output directory: $OUTPUT_DIR"
log_info "Backstage CRs to validate: ${#CR_SPECS[@]}"
for spec in "${CR_SPECS[@]}"; do
    log_info "  - $spec"
done

reset_errors

# --- Validate operator collection structure ---
log_info ""
log_info "--- Validating operator collection structure ---"

check_dir_not_empty "$OUTPUT_DIR/operator" "Operator collection directory"
check_file_not_empty "$OUTPUT_DIR/operator/all-deployments.txt" "all-deployments.txt"

# --- Validate CRDs ---
log_info ""
log_info "--- Validating CRDs collection ---"
check_dir_not_empty "$OUTPUT_DIR/operator/crds" "CRDs directory"
backstage_crd=$(find "$OUTPUT_DIR/operator/crds" -name "backstages.rhdh.redhat.com.yaml" 2>/dev/null | head -1)
if [ -n "$backstage_crd" ]; then
    log_info "✓ Found Backstage CRD: $(basename "$backstage_crd")"
else
    log_error "✗ Backstage CRD not found in $OUTPUT_DIR/operator/crds"
    ((ERRORS++))
fi

# --- Validate OLM collection (if present) ---
log_info ""
log_info "--- Validating OLM collection ---"
if [ -d "$OUTPUT_DIR/operator/olm" ]; then
    # OLM directory exists - check if it has content
    if [ -n "$(ls -A "$OUTPUT_DIR/operator/olm" 2>/dev/null)" ]; then
        log_info "✓ Found non-empty OLM directory"
    else
        log_info "○ OLM directory exists but is empty (expected on vanilla Kubernetes)"
    fi
else
    log_info "○ OLM directory not present (expected on vanilla Kubernetes)"
fi

# --- Validate operator namespace collection ---
log_info ""
log_info "--- Validating operator namespace collection ---"
operator_ns_dir="$OUTPUT_DIR/operator/ns=rhdh-operator"
if [ -d "$operator_ns_dir" ]; then
    log_info "✓ Found operator namespace directory: $operator_ns_dir"
    check_dir_not_empty "$operator_ns_dir/deployments" "operator deployments directory"
    # The deployment file is named by label selector (e.g., app=rhdh-operator.yaml)
    operator_deployment=$(find "$operator_ns_dir/deployments" -name "*.yaml" 2>/dev/null | head -1)
    if [ -n "$operator_deployment" ]; then
        log_info "✓ Found operator deployment: $(basename "$operator_deployment")"
    else
        log_error "✗ No operator deployment YAML found in $operator_ns_dir/deployments"
        ((ERRORS++))
    fi
    check_file_not_empty "$operator_ns_dir/logs.txt" "operator logs"
    check_file_contains "$OUTPUT_DIR/operator/all-deployments.txt" "rhdh-operator" "operator deployment in all-deployments.txt"
else
    log_error "✗ Operator namespace directory not found at $operator_ns_dir"
    ((ERRORS++))
fi

# --- Validate operator Go pprof collection ---
if [ "$EXPECT_PPROF" = true ]; then
    log_info ""
    log_info "--- Validating operator Go pprof collection ---"
    pprof_base="$OUTPUT_DIR/operator/ns=rhdh-operator/pprof"

    if [ ! -d "$pprof_base" ]; then
        log_error "✗ Operator pprof directory not found at $pprof_base"
        ERRORS=$((ERRORS + 1))
    else
        pprof_pods=("$pprof_base"/pod=*)
        if [ ! -d "${pprof_pods[0]}" ]; then
            if [ "$WITH_PPROF" = true ]; then
                log_error "✗ strict pprof mode requires a running operator pod with profiles; found none under $pprof_base"
                ERRORS=$((ERRORS + 1))
            elif [ -f "$pprof_base/no-pods.txt" ]; then
                log_info "○ pprof skipped: no running operator pods"
            else
                log_error "✗ pprof directory has no pod data and no no-pods.txt"
                ERRORS=$((ERRORS + 1))
            fi
        else
            for pod_dir in "${pprof_pods[@]}"; do
                [ -d "$pod_dir" ] || continue
                pod_name=$(basename "$pod_dir")
                if [ "$WITH_PPROF" = true ]; then
                    check_file_not_empty "$pod_dir/operator-heap.pb.gz" "operator heap profile in $pod_name"
                    check_file_not_empty "$pod_dir/operator-allocs.pb.gz" "operator allocs profile in $pod_name"
                    check_file_not_empty "$pod_dir/operator-goroutine.txt" "operator goroutine dump in $pod_name"
                    if [ -f "$pod_dir/operator-heap.pb.gz" ] && ! gzip -t "$pod_dir/operator-heap.pb.gz" 2>/dev/null; then
                        log_error "✗ operator-heap.pb.gz is not valid gzip in $pod_name"
                        ERRORS=$((ERRORS + 1))
                    fi
                    if [ -f "$pod_dir/operator-allocs.pb.gz" ] && ! gzip -t "$pod_dir/operator-allocs.pb.gz" 2>/dev/null; then
                        log_error "✗ operator-allocs.pb.gz is not valid gzip in $pod_name"
                        ERRORS=$((ERRORS + 1))
                    fi
                    if [ -f "$pod_dir/operator-goroutine.txt" ] && ! grep -q "goroutine" "$pod_dir/operator-goroutine.txt"; then
                        log_error "✗ operator-goroutine.txt does not look like a debug=2 dump in $pod_name"
                        ERRORS=$((ERRORS + 1))
                    fi
                    if command -v go >/dev/null 2>&1 && [ -f "$pod_dir/operator-heap.pb.gz" ]; then
                        if ! go tool pprof -top "$pod_dir/operator-heap.pb.gz" >/dev/null 2>&1; then
                            log_error "✗ go tool pprof cannot open operator-heap.pb.gz in $pod_name"
                            ERRORS=$((ERRORS + 1))
                        else
                            log_info "✓ go tool pprof opened operator-heap.pb.gz in $pod_name"
                        fi
                    fi
                else
                    if [ -f "$pod_dir/operator-heap.pb.gz" ] \
                        || [ -f "$pod_dir/pprof-not-enabled.txt" ] \
                        || [ -f "$pod_dir/collection-failed.txt" ]; then
                        log_info "✓ pprof outcome recorded for $pod_name"
                    else
                        log_error "✗ no pprof profiles or guidance files in $pod_name"
                        ERRORS=$((ERRORS + 1))
                    fi
                fi
            done
        fi
    fi
fi

# --- Validate each Backstage CR ---
for spec in "${CR_SPECS[@]}"; do
    IFS=':' read -r cr_namespace cr_name cr_replicas <<< "$spec"
    
    log_info ""
    log_info "--- Validating Backstage CR: $cr_name (namespace: $cr_namespace, replicas: $cr_replicas) ---"
    
    cr_base_dir="$OUTPUT_DIR/operator/backstage-crs/ns=$cr_namespace/$cr_name"
    
    check_dir_not_empty "$OUTPUT_DIR/operator/backstage-crs" "Backstage CRs directory"
    check_dir_not_empty "$OUTPUT_DIR/operator/backstage-crs/ns=$cr_namespace" "Backstage CR namespace directory"
    check_dir_not_empty "$cr_base_dir" "Backstage CR directory"
    
    # CR definition is named <cr-name>.yaml
    check_file_not_empty "$cr_base_dir/$cr_name.yaml" "Backstage CR YAML"
    check_file_not_empty "$cr_base_dir/describe.txt" "Backstage CR description"
    
    # Validate workload - the collection script uses "deployment" as the directory name
    # for both Deployment and StatefulSet workloads. The YAML file is named after the
    # workload kind (deployment.yaml or statefulset.yaml).
    workload_dir="$cr_base_dir/deployment"
    if [ -d "$workload_dir" ]; then
        check_dir_not_empty "$workload_dir" "workload directory"

        if [ -f "$workload_dir/deployment.yaml" ]; then
            log_info "✓ Found Deployment workload definition"
            check_file_not_empty "$workload_dir/deployment.yaml" "workload YAML"
            check_file_not_empty "$workload_dir/deployment.describe.txt" "workload description"
        elif [ -f "$workload_dir/statefulset.yaml" ]; then
            log_info "✓ Found StatefulSet workload definition"
            check_file_not_empty "$workload_dir/statefulset.yaml" "workload YAML"
            check_file_not_empty "$workload_dir/statefulset.describe.txt" "workload description"
        else
            log_error "✗ No workload YAML found in $workload_dir"
            ((ERRORS++))
        fi
        
        # Validate pods
        check_dir_not_empty "$workload_dir/pods" "workload pods directory"
        
        # Count pods from pods.yaml or by checking the directory
        if [ -f "$workload_dir/pods/pods.txt" ]; then
            # Count pods from pods.txt (excluding header)
            pod_count=$(grep -c "backstage-" "$workload_dir/pods/pods.txt" 2>/dev/null || echo "0")
            if [ "$pod_count" -eq "$cr_replicas" ]; then
                log_info "✓ Found expected $cr_replicas pod(s)"
            else
                log_error "✗ Expected $cr_replicas pod(s), found $pod_count"
                ((ERRORS++))
            fi
        else
            log_warn "○ Could not verify pod count (pods.txt not found)"
        fi
        
        # Validate per-pod logs structure
        if [ -d "$workload_dir/logs" ]; then
            log_pod_count=$(find "$workload_dir/logs" -mindepth 1 -maxdepth 1 -type d -name 'pod=*' 2>/dev/null | wc -l)
            if [ "$log_pod_count" -ge 1 ]; then
                log_info "✓ Found $log_pod_count pod log directory(ies)"
                for pod_log_dir in "$workload_dir/logs"/pod=*; do
                    if [ -d "$pod_log_dir" ]; then
                        pod_name=$(basename "$pod_log_dir")
                        container_count=$(find "$pod_log_dir" -mindepth 1 -maxdepth 1 -type d -name 'container=*' 2>/dev/null | wc -l)
                        if [ "$container_count" -ge 1 ]; then
                            log_info "✓ Found $container_count container log directory(ies) in $pod_name"
                        else
                            log_error "✗ No container log directories in $pod_name"
                            ((ERRORS++))
                        fi
                        # Check aggregated log files
                        if [ -f "$pod_log_dir/logs-app.current.txt" ]; then
                            log_info "✓ Found aggregated current logs in $pod_name"
                        else
                            log_error "✗ Missing logs-app.current.txt in $pod_name"
                            ((ERRORS++))
                        fi
                    fi
                done
            else
                log_error "✗ No pod log directories found in $workload_dir/logs"
                ((ERRORS++))
            fi
        else
            log_error "✗ logs directory not found in $workload_dir"
            ((ERRORS++))
        fi
        
        # Validate processes (if pods are running)
        if [ -d "$workload_dir/processes" ]; then
            process_pod_count=$(find "$workload_dir/processes" -mindepth 1 -maxdepth 1 -type d -name 'pod=*' 2>/dev/null | wc -l)
            if [ "$process_pod_count" -ge "$cr_replicas" ]; then
                log_info "✓ Found $process_pod_count pod(s) with process information (expected: $cr_replicas)"
                # Validate process files in each pod
                for pod_dir in "$workload_dir/processes"/pod=*; do
                    if [ -d "$pod_dir" ]; then
                        pod_name=$(basename "$pod_dir")
                        check_file_not_empty "$pod_dir/container=backstage-backend.txt" "backstage-backend container process list in $pod_name"
                    fi
                done
            elif [ "$process_pod_count" -ge 1 ]; then
                log_warn "○ Found $process_pod_count pod(s) with process information, expected $cr_replicas (some pods may not be running)"
            else
                log_info "○ No pod process directories found (pods may not be running)"
            fi
        else
            log_info "○ No processes directory (pods may not be running)"
        fi

        if [ -d "$workload_dir/data" ]; then
            pkg_json_count=$(find "$workload_dir/data" -path '*/dynamic-plugins-root/*' -name package.json | wc -l | tr -d ' ' || true)
            if [ "${pkg_json_count:-0}" -ge 1 ]; then
                log_info "Found $pkg_json_count package.json file(s) in dynamic-plugins-root"
            else
                log_error "No package.json files found under dynamic-plugins-root in $workload_dir/data"
                ((ERRORS++))
            fi
        else
            log_error "Data directory not found in $workload_dir"
            ((ERRORS++))
        fi

        # Validate rollout history collection
        if [ -d "$workload_dir/rollout-history" ]; then
            log_info "✓ Found rollout-history directory"
            check_file_not_empty "$workload_dir/rollout-history/history.txt" "rollout history"
            check_file_contains "$workload_dir/rollout-history/history.txt" "REVISION" "rollout history header"
            check_file_no_error "$workload_dir/rollout-history/history.txt" "rollout history"
            if [ -f "$workload_dir/deployment.yaml" ]; then
                if [ -d "$workload_dir/rollout-history/replicasets" ]; then
                    log_info "✓ Found replicasets directory in rollout-history"
                    check_file_not_empty "$workload_dir/rollout-history/replicasets/replicasets.yaml" "ReplicaSets YAML"
                    check_file_contains "$workload_dir/rollout-history/replicasets/replicasets.yaml" "kind: ReplicaSet" "ReplicaSets YAML content"
                    check_file_no_error "$workload_dir/rollout-history/replicasets/replicasets.yaml" "ReplicaSets YAML"
                    check_file_not_empty "$workload_dir/rollout-history/replicasets/replicasets.describe.txt" "ReplicaSets description"
                    check_file_no_error "$workload_dir/rollout-history/replicasets/replicasets.describe.txt" "ReplicaSets description"
                else
                    log_error "✗ replicasets directory not found in rollout-history"
                    ((ERRORS++))
                fi
            elif [ -f "$workload_dir/statefulset.yaml" ]; then
                if [ -d "$workload_dir/rollout-history/controllerrevisions" ]; then
                    log_info "✓ Found controllerrevisions directory in rollout-history"
                    check_file_not_empty "$workload_dir/rollout-history/controllerrevisions/controllerrevisions.yaml" "ControllerRevisions YAML"
                    check_file_contains "$workload_dir/rollout-history/controllerrevisions/controllerrevisions.yaml" "kind: ControllerRevision" "ControllerRevisions YAML content"
                    check_file_no_error "$workload_dir/rollout-history/controllerrevisions/controllerrevisions.yaml" "ControllerRevisions YAML"
                    check_file_not_empty "$workload_dir/rollout-history/controllerrevisions/controllerrevisions.describe.txt" "ControllerRevisions description"
                    check_file_no_error "$workload_dir/rollout-history/controllerrevisions/controllerrevisions.describe.txt" "ControllerRevisions description"
                else
                    log_error "✗ controllerrevisions directory not found in rollout-history"
                    ((ERRORS++))
                fi
            fi
        else
            log_error "✗ rollout-history directory not found in $workload_dir"
            ((ERRORS++))
        fi
    else
        log_error "✗ Workload directory not found at $workload_dir"
        ((ERRORS++))
    fi

    # Validate dependent services (PostgreSQL) - stored in db-statefulset/
    deps_dir="$cr_base_dir/db-statefulset"
    if [ -d "$deps_dir" ]; then
        log_info "✓ Found PostgreSQL dependency directory"
        check_file_not_empty "$deps_dir/db-statefulset.yaml" "PostgreSQL StatefulSet YAML"
        check_file_not_empty "$deps_dir/db-statefulset.describe.txt" "PostgreSQL StatefulSet description"
        # Verify PostgreSQL logs are collected
        postgres_log_files=$(find "$deps_dir" -maxdepth 1 -name 'logs-*.txt' 2>/dev/null | wc -l)
        if [ "$postgres_log_files" -ge 1 ]; then
            log_info "✓ Found $postgres_log_files PostgreSQL log file(s)"
        else
            log_warn "○ No PostgreSQL log files found"
        fi
        # Validate rollout history for DB StatefulSet
        if [ -d "$deps_dir/rollout-history" ]; then
            log_info "✓ Found rollout-history directory for DB StatefulSet"
            check_file_not_empty "$deps_dir/rollout-history/history.txt" "DB StatefulSet rollout history"
            check_file_contains "$deps_dir/rollout-history/history.txt" "REVISION" "DB StatefulSet rollout history header"
            check_file_no_error "$deps_dir/rollout-history/history.txt" "DB StatefulSet rollout history"
            if [ -d "$deps_dir/rollout-history/controllerrevisions" ]; then
                log_info "✓ Found controllerrevisions directory in DB StatefulSet rollout-history"
                check_file_not_empty "$deps_dir/rollout-history/controllerrevisions/controllerrevisions.yaml" "DB ControllerRevisions YAML"
                check_file_contains "$deps_dir/rollout-history/controllerrevisions/controllerrevisions.yaml" "kind: ControllerRevision" "DB ControllerRevisions YAML content"
                check_file_no_error "$deps_dir/rollout-history/controllerrevisions/controllerrevisions.yaml" "DB ControllerRevisions YAML"
                check_file_not_empty "$deps_dir/rollout-history/controllerrevisions/controllerrevisions.describe.txt" "DB ControllerRevisions description"
                check_file_no_error "$deps_dir/rollout-history/controllerrevisions/controllerrevisions.describe.txt" "DB ControllerRevisions description"
            else
                log_error "✗ controllerrevisions directory not found in DB StatefulSet rollout-history"
                ((ERRORS++))
            fi
        else
            log_error "✗ rollout-history directory not found in $deps_dir"
            ((ERRORS++))
        fi
    else
        log_info "○ No db-statefulset directory (external database may be configured)"
    fi

    # Validate dual workload detection (both Deployment and StatefulSet with same name)
    if [ -f "$cr_base_dir/warning-dual-workload.txt" ]; then
        log_warn "⚠ Dual workload detected: both Deployment and StatefulSet exist for $cr_name"
        check_file_not_empty "$cr_base_dir/warning-dual-workload.txt" "dual-workload warning"
        # Validate that the rhdh-statefulset directory was also created
        sts_dir="$cr_base_dir/rhdh-statefulset"
        if [ -d "$sts_dir" ]; then
            log_info "✓ Found rhdh-statefulset directory for dual workload collection"
            check_file_not_empty "$sts_dir/statefulset.yaml" "RHDH StatefulSet YAML"
            check_file_not_empty "$sts_dir/statefulset.describe.txt" "RHDH StatefulSet description"
        else
            log_error "✗ rhdh-statefulset directory not found despite dual-workload warning"
            ((ERRORS++))
        fi
    fi
done

log_info ""
log_info "Operator validation completed with $(get_error_count) error(s)"

if [ "$(get_error_count)" -eq 0 ]; then
    exit 0
else
    exit 1
fi
