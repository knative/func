#!/usr/bin/env bash

# Licensed under the Apache License, Version 2.0 (the "License");
# you may not use this file except in compliance with the License.
# You may obtain a copy of the License at
#
#     https://www.apache.org/licenses/LICENSE-2.0
#
# Unless required by applicable law or agreed to in writing, software
# distributed under the License is distributed on an "AS IS" BASIS,
# WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
# See the License for the specific language governing permissions and
# limitations under the License.

#
# Allocate a Kind cluster with Knative, Kourier and a local container registry.
#

set -o errexit
set -o nounset
set -o pipefail

source "$(cd "$(dirname "$0")" && pwd)/common.sh"
# this is where versions of common components are (like knative)
source "$(cd "$(dirname "$0")" && pwd)/component-versions.sh"

main() {
  local max_attempts="${FUNC_CLUSTER_RETRIES:-1}"
  local attempt=0
  local rc

  if [ "$max_attempts" -gt 1 ]; then
    echo "${blue}Cluster allocation will retry up to ${max_attempts} time(s)${reset}"
  fi

  until [ "$attempt" -ge "$max_attempts" ]
  do
    attempt=$((attempt+1))

    if [ "$max_attempts" -gt 1 ]; then
      echo "${blue}------------------ Attempt $attempt ------------------${reset}"
    fi

    # Run the attempt in a subshell with errexit on, so that the first
    # command that fails ends it. Do not call allocate_cluster as an if
    # condition or in a && or || list: bash turns errexit off inside it
    # there, and every failed command would be ignored.
    set +o errexit
    ( set -o errexit; allocate_cluster )
    rc=$?
    set -o errexit

    if [ "$rc" -eq 0 ]; then
      if [ "$max_attempts" -gt 1 ]; then
        echo "${green}------------------ Success! Cluster allocated ------------------${reset}"
      fi
      return 0
    fi

    # Delete the failed cluster only when another attempt follows. The last
    # one stays, for the logs CI dumps after a failure and for debugging.
    if [ "$attempt" -lt "$max_attempts" ]; then
      echo "${red}------------------ Allocation failed, cleaning up... ------------------${reset}"
      local script_dir
      script_dir="$(cd "$(dirname "$0")" && pwd)"
      if [ -x "${script_dir}/delete.sh" ]; then
        "${script_dir}/delete.sh" || true
      fi
      echo "${yellow}------------------ Sleeping for 30 seconds before retry ------------------${reset}"
      sleep 30
    fi
  done

  echo "${red}------------------ Max retries ($max_attempts) reached, exiting ------------------${reset}"
  exit 1
}

allocate_cluster() {
  echo "${blue}Allocating${reset}"

  set_versions
  kubernetes
  loadbalancer

  echo "${blue}Beginning Cluster Configuration${reset}"
  echo "Tasks will be executed in parallel.  Logs will be prefixed:"
  echo "svr:  Serving, DNS and Networking"
  echo "evt:  Eventing and Namespace"
  echo "reg:  Local Registry"
  echo "dpr:  Dapr Runtime"
  echo "tkt:  Tekton Pipelines"
  echo "keda: Keda"
  echo "kfk:  Kafka (Strimzi)"
  echo "fop:  Func Operator"
  echo ""

  local pids=""

  # Each core component is opt-out (default on). A focused job can skip the ones
  # it does not need to free the single kind node's scarce CPU/memory -- e.g. the
  # slim Kafka integration job installs only KEDA + Kafka + the registry mirror.
  # The steps of a stream run as a list, (a; b), not as a && b: bash turns
  # errexit off in every command of a && list but the last, so a failed
  # step there would not stop the stream.
  if [ "${FUNC_CLUSTER_SERVING:-true}" = "true" ]; then
    ( set -o pipefail; (serving; dns; networking) 2>&1 | sed  -e 's/^/svr /')&
    pids="$pids $!"
  fi
  if [ "${FUNC_CLUSTER_EVENTING:-true}" = "true" ]; then
    ( set -o pipefail; (eventing; namespace) 2>&1 | sed  -e 's/^/evt /')&
    pids="$pids $!"
  fi
  # The in-cluster registry backs the containerd localhost:5000 mirror (via
  # hostPort), so most jobs need it even when they do not build images.
  if [ "${FUNC_CLUSTER_REGISTRY:-true}" = "true" ]; then
    ( set -o pipefail; registry 2>&1 | sed  -e 's/^/reg /') &
    pids="$pids $!"
  fi
  if [ "${FUNC_CLUSTER_DAPR:-true}" = "true" ]; then
    ( set -o pipefail; dapr_runtime 2>&1 | sed  -e 's/^/dpr /')&
    pids="$pids $!"
  fi
  if [ "${FUNC_CLUSTER_TEKTON:-true}" = "true" ]; then
    ( set -o pipefail; (tekton; pac) 2>&1 | sed  -e 's/^/tkt /')&
    pids="$pids $!"
  fi
  # KEDA is opt-out (default on). Skipped when FUNC_CLUSTER_KEDA=false to free
  # CPU reservation for jobs that don't use it (e.g. Core/Metadata/Remote e2e).
  # FUNC_CLUSTER_KEDA is the same env var bound by `func cluster create --keda`.
  if [ "${FUNC_CLUSTER_KEDA:-true}" = "true" ]; then
    ( set -o pipefail; (keda; keda_http_addon) 2>&1 | sed  -e 's/^/keda /')&
    pids="$pids $!"
  fi
  # Kafka (Strimzi) is opt-in (default off); only the integration-tests job needs
  # a real broker to exercise run.kafka end to end. Installing it everywhere would
  # waste scarce kind memory on jobs that never touch Kafka.
  if [ "${FUNC_CLUSTER_KAFKA:-false}" = "true" ]; then
    ( set -o pipefail; kafka 2>&1 | sed  -e 's/^/kfk /')&
    pids="$pids $!"
  fi
  if [ "${FUNC_CLUSTER_FUNC_OPERATOR:-true}" = "true" ]; then
    ( set -o pipefail; func_operator 2>&1 | sed  -e 's/^/fop /')&
    pids="$pids $!"
  fi

  # Wait for every install before failing, so that none from a failed
  # attempt runs on into the next attempt's cluster. Wait on the saved
  # pids: jobs -p no longer lists a stream that has already ended.
  local pid failed=0
  for pid in $pids; do
    wait "$pid" || failed=1
  done
  if [ "$failed" -ne 0 ]; then
    echo "${red}Cluster configuration failed, see the errors above${reset}"
    return 1
  fi

  # Magic DNS only matters for in-cluster resolution of *.localtest.me (knative
  # routes); it is a serving concern, so skip it when serving is not installed.
  if [ "${FUNC_CLUSTER_SERVING:-true}" = "true" ]; then
    magic_dns
  fi

  next_steps

  echo -e "\n${green}🎉 DONE${reset}\n"
}

kubernetes() {
  # The in-cluster registry's hostPort (5000 on the node) is reachable from the
  # host only through the Contour ingress (registry.localtest.me), which ships
  # with serving. Slim clusters that skip serving (e.g. the Kafka integration
  # job) have no ingress, so a host-side `func deploy` build+push cannot reach
  # the registry. For those, map a host port straight to the node's registry.
  # Use host port 5001 rather than 5000: on macOS the AirPlay Receiver listens
  # on *:5000, which makes `kind create cluster` fail to bind a 5000 mapping --
  # so a plain 5000 mapping would break cluster creation for every developer on
  # a Mac, not just the Kafka job. The node still serves the registry on
  # containerPort 5000; a containerd mirror teaches it that localhost:5001
  # (how pushed images are tagged) resolves to that same registry. Full
  # clusters push through the ingress and need no host mapping at all.
  local registry_host_mapping=""
  local registry_mirror_patch=""
  if [ "${FUNC_CLUSTER_SERVING:-true}" != "true" ]; then
    registry_host_mapping=$'\n    - containerPort: 5000\n      hostPort: 5001\n      listenAddress: "127.0.0.1"\n    - containerPort: 5000\n      hostPort: 5001\n      listenAddress: "::1"'
    registry_mirror_patch=$'\n  [plugins."io.containerd.grpc.v1.cri".registry.mirrors."localhost:5001"]\n    endpoint = ["http://localhost:5000"]'
  fi

  cat <<EOF | $KIND create cluster --name=func --kubeconfig="${KUBECONFIG}" --wait=60s --config=-
kind: Cluster
apiVersion: kind.x-k8s.io/v1alpha4
networking:
  ipFamily: dual
nodes:
  - role: control-plane
    image: kindest/node:${kind_node_version}
    extraPortMappings:
    - containerPort: 80
      hostPort: 80
      listenAddress: "127.0.0.1"
    - containerPort: 443
      hostPort: 443
      listenAddress: "127.0.0.1"
    - containerPort: 30022
      hostPort: 30022
      listenAddress: "127.0.0.1"
    - containerPort: 80
      hostPort: 80
      listenAddress: "::1"
    - containerPort: 443
      hostPort: 443
      listenAddress: "::1"
    - containerPort: 30022
      hostPort: 30022
      listenAddress: "::1"${registry_host_mapping}
containerdConfigPatches:
- |-
  [plugins."io.containerd.grpc.v1.cri".registry.mirrors."registry.localtest.me"]
    endpoint = ["http://localhost:5000"]
  [plugins."io.containerd.grpc.v1.cri".registry.mirrors."registry.default.svc.cluster.local:5000"]
    endpoint = ["http://localhost:5000"]
  [plugins."io.containerd.grpc.v1.cri".registry.mirrors."ghcr.io"]
    endpoint = ["http://localhost:5000"]
  [plugins."io.containerd.grpc.v1.cri".registry.mirrors."quay.io"]
    endpoint = ["http://localhost:5000"]${registry_mirror_patch}
EOF
  sleep 10
  $KUBECTL wait pod --for=condition=Ready -l '!job-name' -n kube-system --timeout=5m
  echo "${green}✅ Kubernetes${reset}"
}

serving() {
  echo "${blue}Installing Serving${reset}"
  echo "Version: ${knative_serving_version}"

  fetch "https://github.com/knative/serving/releases/download/knative-${knative_serving_version}/serving-crds.yaml" | $KUBECTL apply -f -

  $KUBECTL wait --for=condition=Established --all crd --timeout=5m

  fetch "https://github.com/knative/serving/releases/download/knative-${knative_serving_version}/serving-core.yaml" | $KUBECTL apply -f -

  $KUBECTL wait deployment --all --for=condition=Available -n knative-serving --timeout=10m

  $KUBECTL get pod -A
  echo "${green}✅ Knative Serving${reset}"
}

dns() {
  echo "${blue}Configuring DNS${reset}"

  i=0; n=10
  while :; do
    $KUBECTL patch configmap/config-domain \
    --namespace knative-serving \
    --type merge \
    --patch '{"data":{"localtest.me":""}}' && break

    (( i+=1 ))
    if (( i>=n )); then
      echo "Unable to set knative domain"
      exit 1
    fi
    echo 'Retrying...'
    sleep 5
  done
  echo "${green}✅ DNS${reset}"
}

arr2yaml() {
  echo -n '['
  local e
  local s=""
  for e in "$@"; do
    printf '%s"%s"' "$s" "$e";
    s=", "
  done
  echo -n ']'
}

loadbalancer() {
  echo "${blue}Installing Load Balancer (Metallb)${reset}"
  fetch "https://raw.githubusercontent.com/metallb/metallb/v0.13.7/config/manifests/metallb-native.yaml" | $KUBECTL apply -f -
  # Wait on the workloads a manifest creates, not on their pods: kubectl
  # apply creates the workloads before it returns, while a pod wait right
  # after it can find no pod yet, and fail, or only some, and pass early.
  $KUBECTL wait deployment/controller --for=condition=Available -n metallb-system --timeout=300s
  $KUBECTL rollout status daemonset/speaker -n metallb-system --timeout=300s

  local kind_addr
  local kind_addr6
  local addr_array

  kind_addr="$($CONTAINER_ENGINE container inspect func-control-plane | $JQ '.[0].NetworkSettings.Networks.kind.IPAddress' -r)"
  kind_addr6="$($CONTAINER_ENGINE container inspect func-control-plane | $JQ '.[0].NetworkSettings.Networks.kind.GlobalIPv6Address' -r)"

  addr_array=()

  if [[ -n "$kind_addr" ]]; then
    addr_array+=("$kind_addr/32");
  fi

  if [[ -n "$kind_addr6" ]]; then
    addr_array+=("$kind_addr6/128");
  fi


  # MetalLB's webhook can refuse or time out for a while after its pods are
  # Ready, so retry until it accepts the pool.
  echo "Setting up address pool."
  local i=0 n=30
  until $KUBECTL apply -f - <<EOF
apiVersion: metallb.io/v1beta1
kind: IPAddressPool
metadata:
  name: example
  namespace: metallb-system
spec:
  addresses: $(arr2yaml "${addr_array[@]}")
---
apiVersion: metallb.io/v1beta1
kind: L2Advertisement
metadata:
  name: empty
  namespace: metallb-system
EOF
  do
    (( i+=1 ))
    if (( i>=n )); then
      echo "Unable to set up the address pool"
      exit 1
    fi
    echo 'Retrying...'
    sleep 5
  done
  echo "${green}✅ Loadbalancer${reset}"
}

networking() {
  echo "${blue}Installing Ingress Controller (Contour)${reset}"
  echo "Version: ${contour_version}"

  echo "Installing a configured Contour."
  fetch "https://github.com/knative/net-contour/releases/download/knative-${contour_version}/contour.yaml" \
    | $YQ '(select(.kind == "Deployment" and .metadata.name == "contour").spec.template.spec.containers[0].args[] | select(. == "--xds-address=0.0.0.0")) = "--xds-address=::"' \
    | $YQ '(select(.kind == "Deployment" and .metadata.name == "contour").spec.template.spec.containers[0].args)
          += ["--envoy-service-http-address=::", "--envoy-service-https-address=::", "--stats-address=::"]' \
    | $KUBECTL apply -f -

  $KUBECTL wait deployment --all --for=condition=Available -n contour-external --timeout=10m
  $KUBECTL rollout status daemonset/envoy -n contour-external --timeout=10m

  echo "Installing the Knative Contour controller."
  fetch "https://github.com/knative/net-contour/releases/download/knative-${contour_version}/net-contour.yaml" | $KUBECTL apply -f -
  $KUBECTL wait deployment --all --for=condition=Available -n knative-serving --timeout=10m

  echo "Configuring Knative Serving to use Contour."
  $KUBECTL patch configmap/config-network \
    --namespace knative-serving \
    --type merge \
    --patch '{"data":{"ingress-class":"contour.ingress.networking.knative.dev"}}'

  echo "Patch domain-template"
  $KUBECTL patch -n knative-serving cm/config-network --patch '{"data":{"domain-template":"{{.Name}}-{{.Namespace}}-ksvc.{{.Domain}}"}}'

  echo "Patching contour to prefer duals-tack"
  $KUBECTL patch -n contour-external svc/envoy --type merge --patch '{"spec":{"ipFamilyPolicy":"PreferDualStack"}}'

  $KUBECTL wait deployment --all --for=condition=Available -n contour-external --timeout=10m
  $KUBECTL rollout status daemonset/envoy -n contour-external --timeout=10m
  $KUBECTL wait deployment --all --for=condition=Available -n knative-serving --timeout=10m
  echo "${green}✅ Ingress${reset}"
}

eventing() {
  echo "${blue}Installing Eventing${reset}"
  echo "Version: ${knative_eventing_version}"

  # CRDs
  fetch "https://github.com/knative/eventing/releases/download/knative-${knative_eventing_version}/eventing-crds.yaml" | $KUBECTL apply -f -
  $KUBECTL wait --for=condition=Established --all crd --timeout=5m

  # Core
  fetch "https://github.com/knative/eventing/releases/download/knative-${knative_eventing_version}/eventing-core.yaml" | $KUBECTL apply -f -
  $KUBECTL wait deployment --all --for=condition=Available -n knative-eventing --timeout=10m
  $KUBECTL rollout status statefulset/request-reply -n knative-eventing --timeout=10m

  # Channel
  fetch "https://github.com/knative/eventing/releases/download/knative-${knative_eventing_version}/in-memory-channel.yaml" | $KUBECTL apply -f -
  $KUBECTL wait deployment --all --for=condition=Available -n knative-eventing --timeout=10m

  # Broker
  fetch "https://github.com/knative/eventing/releases/download/knative-${knative_eventing_version}/mt-channel-broker.yaml" | $KUBECTL apply -f -
  $KUBECTL wait deployment --all --for=condition=Available -n knative-eventing --timeout=10m

  local -r broker_host="${FUNC_E2E_BROKER_HOST:-broker.localtest.me}"
  echo "Exposing broker at ${broker_host}"
  $KUBECTL apply -f - <<EOF
apiVersion: networking.k8s.io/v1
kind: Ingress
metadata:
  name: broker-ingress
  namespace: knative-eventing
spec:
  ingressClassName: contour-external
  rules:
    - host: ${broker_host}
      http:
        paths:
          - backend:
              service:
                name: broker-ingress
                port:
                  number: 80
            pathType: Prefix
            path: /
EOF

  echo "${green}✅ Eventing${reset}"
}

registry() {
  echo "${blue}Creating Registry${reset}"

  # Deploy the registry as a Deployment inside the cluster
  $KUBECTL apply -f - <<EOF
apiVersion: apps/v1
kind: Deployment
metadata:
  name: registry
  namespace: default
spec:
  replicas: 1
  selector:
    matchLabels:
      app: registry
  template:
    metadata:
      labels:
        app: registry
    spec:
      containers:
      - name: registry
        image: public.ecr.aws/docker/library/registry:2
        ports:
        - containerPort: 5000
          hostPort: 5000
        volumeMounts:
        - name: registry-data
          mountPath: /var/lib/registry
      volumes:
      - name: registry-data
        emptyDir: {}
---
apiVersion: v1
kind: Service
metadata:
  name: registry
  namespace: default
spec:
  selector:
    app: registry
  ports:
  - port: 5000
    targetPort: 5000
---
apiVersion: networking.k8s.io/v1
kind: Ingress
metadata:
  name: registry
  namespace: default
spec:
  ingressClassName: contour-external
  rules:
  - host: registry.localtest.me
    http:
      paths:
      - backend:
          service:
            name: registry
            port:
              number: 5000
        pathType: Prefix
        path: /
EOF

  $KUBECTL apply -f - <<EOF
apiVersion: v1
kind: ConfigMap
metadata:
  name: local-registry-hosting
  namespace: kube-public
data:
  localRegistryHosting.v1: |
    host: "registry.localtest.me"
    help: "https://kind.sigs.k8s.io/docs/user/local-registry/"
EOF

  $KUBECTL wait --for=condition=Available deployment/registry -n default --timeout=10m
  echo "${green}✅ Registry${reset}"
}

namespace() {
  echo "${blue}Configuring Namespace \"func\"${reset}"

  # Create Namespace
  $KUBECTL create namespace "func"

  # Default Broker
  $KUBECTL apply -f - <<EOF
  apiVersion: eventing.knative.dev/v1
  kind: Broker
  metadata:
   name: func-broker
   namespace: func
EOF

  # Default Channel
  $KUBECTL apply -f - << EOF
apiVersion: v1
kind: ConfigMap
metadata:
  name: imc-channel
  namespace: knative-eventing
data:
  channelTemplateSpec: |
    apiVersion: messaging.knative.dev/v1
    kind: InMemoryChannel
EOF

  # Connect Default Broker->Channel
  $KUBECTL apply -f - << EOF
apiVersion: v1
kind: ConfigMap
metadata:
  name: config-br-defaults
  namespace: knative-eventing
data:
  default-br-config: |
    # This is the cluster-wide default broker channel.
    clusterDefault:
      brokerClass: MTChannelBasedBroker
      apiVersion: v1
      kind: ConfigMap
      name: imc-channel
      namespace: knative-eventing
EOF

  echo "${green}✅ Namespace${reset}"
}

dapr_runtime() {
  echo "${blue}Installing Dapr Runtime${reset}"
  echo "Version:\\n$($DAPR version)"

  local dapr_flags=""
  if [ "${GITHUB_ACTIONS:-false}" = "true" ]; then
    dapr_flags="--image-registry=ghcr.io/dapr --log-as-json"
  fi

  # Install Dapr Runtime. With the dashboard version given, dapr makes no
  # GitHub API call to find the newest one, which GitHub refuses at times
  # without a token.
  # shellcheck disable=SC2086
  $DAPR init ${dapr_flags} --kubernetes --wait --timeout 600 \
    --dashboard-version "${dapr_dashboard_version}"

  # Enalble Redis Persistence and Pub/Sub
  #
  # 1) Redis
  # Creates a Redis leader with three replicas
  # TODO: helm and the bitnami charts are likely not necessary.  The Bitnami
  # charts do tweak quite a few settings, but I am skeptical it is necessary
  # in a CI/CD environment, as it does add nontrivial support overhead.
  # TODO: If the bitnami redis chart seems worth the effort, munge this command
  # to only start a single instance rather than four.
  # helm repo add bitnami https://charts.bitnami.com/bitnami
  echo "${blue}- Redis ${reset}"
  # Deploy Redis using simple manifest with official Redis image
  # (Bitnami images have migration issues as of Sept 2025)
  $KUBECTL apply -f - << EOF
apiVersion: v1
kind: Service
metadata:
  name: redis-master
  namespace: default
spec:
  ports:
  - port: 6379
    targetPort: 6379
  selector:
    app: redis
---
apiVersion: apps/v1
kind: StatefulSet
metadata:
  name: redis-master
  namespace: default
spec:
  serviceName: redis-master
  replicas: 1
  selector:
    matchLabels:
      app: redis
  template:
    metadata:
      labels:
        app: redis
    spec:
      containers:
      - name: redis
        image: redis:7-alpine
        ports:
        - containerPort: 6379
        volumeMounts:
        - name: redis-storage
          mountPath: /data
  volumeClaimTemplates:
  - metadata:
      name: redis-storage
    spec:
      accessModes: [ "ReadWriteOnce" ]
      resources:
        requests:
          storage: 1Gi
EOF

  # 2) Expose a Redis-backed Dapr State Storage component
  echo "${blue}- State Storage Component${reset}"
  $KUBECTL apply -f - << EOF
apiVersion: dapr.io/v1alpha1
kind: Component
metadata:
  name: statestore
  namespace: default
spec:
  type: state.redis
  version: v1
  metadata:
  - name: redisHost
    value: redis-master.default.svc.cluster.local:6379
  - name: redisPassword
    value: ""
EOF

  # 3) Expose A Redis-backed Dapr Pub/Sub Component
  echo "${blue}- Pub/Sub Component${reset}"
  $KUBECTL apply -f - << EOF
apiVersion: dapr.io/v1alpha1
kind: Component
metadata:
  name: pubsub
  namespace: default
spec:
  type: pubsub.redis
  version: v1
  metadata:
  - name: redisHost
    value: redis-master.default.svc.cluster.local:6379
  - name: redisPassword
    secretKeyRef:
    value: ""
EOF

  echo "${green}✅ Dapr Runtime${reset}"
}

tekton() {
  echo "${blue}Installing Tekton ${tekton_version} ${reset}"

  tekton_release="previous/${tekton_version}"
  namespace="${NAMESPACE:-default}"

  fetch "https://storage.googleapis.com/tekton-releases/pipeline/${tekton_release}/release.yaml" | $KUBECTL apply -f -
  $KUBECTL wait deployment/tekton-pipelines-controller deployment/tekton-pipelines-webhook \
    --for=condition=Available -n tekton-pipelines --timeout=10m
  sleep 10

  # Grant permissions for Knative resources (services, routes, etc.)
  $KUBECTL create clusterrolebinding "${namespace}:knative-serving-namespaced-admin" --clusterrole=knative-serving-namespaced-admin --serviceaccount="${namespace}:default"
  # Grant permissions for standard Kubernetes resources (deployments, services, etc.) needed by k8s deployer
  $KUBECTL create clusterrolebinding "${namespace}:admin" --clusterrole=admin --serviceaccount="${namespace}:default"
  # Grant permissions for HTTPScaledObject Keda resources needed by keda deployer
  $KUBECTL create clusterrolebinding "${namespace}:keda-add-ons-http-operator" --clusterrole=keda-add-ons-http-operator --serviceaccount="${namespace}:default"
  # Grant permissions for the core KEDA resources the keda deployer manages
  # directly: ScaledObjects (looked up on every keda deploy and created for the
  # kafka trigger) and TriggerAuthentications (created for a SASL/TLS kafka
  # trigger). No built-in role covers these, and binding keda-operator would
  # grant far more than the deployer needs, so define a narrow role. Applied as
  # explicit YAML (not `kubectl create clusterrole --resource=...`) because the
  # KEDA CRDs may still be installing in parallel and the imperative form needs
  # API discovery to resolve the resource names.
  $KUBECTL apply -f - <<EOF
apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRole
metadata:
  name: func-keda-scaler
rules:
- apiGroups: ["keda.sh"]
  resources: ["scaledobjects", "triggerauthentications"]
  verbs: ["get", "list", "create", "update", "delete"]
---
apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRoleBinding
metadata:
  name: ${namespace}:func-keda-scaler
roleRef:
  apiGroup: rbac.authorization.k8s.io
  kind: ClusterRole
  name: func-keda-scaler
subjects:
- kind: ServiceAccount
  name: default
  namespace: ${namespace}
EOF

  echo "${green}✅ Tekton${reset}"
}

pac() {
  echo "${blue}Installing PAC (Pipelines-as-Code) ${pac_version} ${reset}"

  local -r pac_ctr_host="${FUNC_INT_PAC_HOST:-pac-ctr.localtest.me}"

  # Install Pipelines as Code
  fetch "https://raw.githubusercontent.com/openshift-pipelines/pipelines-as-code/release-${pac_version}/release.k8s.yaml" | $KUBECTL apply -f -
  $KUBECTL wait deployment --all --for=condition=Available -n pipelines-as-code --timeout=10m

  # Install ingress for the PaC controller. This is used by VCS Webhooks.
  $KUBECTL apply -f - << EOF
apiVersion: networking.k8s.io/v1
kind: Ingress
metadata:
  name: pipelines-as-code
  namespace: pipelines-as-code
spec:
  ingressClassName: contour-external
  rules:
  - host: ${pac_ctr_host}
    http:
      paths:
      - backend:
          service:
            name: pipelines-as-code-controller
            port:
              number: 8080
        pathType: Prefix
        path: /
EOF
  echo "the Pipeline as Code controller is available at: http://${pac_ctr_host}"
  echo "${green}✅ PAC${reset}"
}

magic_dns() {
  echo "${blue}Configuring Magic DNS${reset}"

  local cluster_node_addr
  local cluster_node_addr6

  cluster_node_addr="$($CONTAINER_ENGINE container inspect func-control-plane | $JQ ".[0].NetworkSettings.Networks.kind.IPAddress" -r)"
  cluster_node_addr6="$($CONTAINER_ENGINE container inspect func-control-plane | $JQ ".[0].NetworkSettings.Networks.kind.GlobalIPv6Address" -r)"

  local a_recs=""
  local aaaa_recs=""

  if [[ -n $cluster_node_addr ]]; then
    a_recs="\
localtest.me.            IN      A       ${cluster_node_addr}\n\
*.localtest.me.          IN      A       ${cluster_node_addr}\n"
  fi

  if [[ -n $cluster_node_addr6 ]]; then
    aaaa_recs="\
localtest.me.            IN      AAAA    ${cluster_node_addr6}\n\
*.localtest.me.          IN      AAAA    ${cluster_node_addr6}\n"
  fi

  # On IPv6-only clusters, CoreDNS pods can only speak IPv6 but the node's
  # /etc/resolv.conf may contain only an IPv4 nameserver (e.g. 172.18.0.1 on
  # Docker). Bridge this gap with socat: proxy DNS from the node's IPv6
  # address to the IPv4 nameserver. This preserves full container-runtime DNS
  # resolution (container names, search domains, etc.).
  # Note: the node itself may be dual-stack (Docker assigns IPv4 to the
  # container regardless of Kind's ipFamily), so we check whether CoreDNS
  # pods have IPv4 to determine if the cluster is truly IPv6-only.
  local dns_forward="forward . /etc/resolv.conf"
  local node_resolv
  node_resolv="$($CONTAINER_ENGINE exec func-control-plane cat /etc/resolv.conf 2>/dev/null || true)"
  local coredns_ip
  coredns_ip="$($KUBECTL get pods -n kube-system -l k8s-app=kube-dns -o jsonpath='{.items[0].status.podIP}' 2>/dev/null || true)"
  if [[ "$coredns_ip" == *":"* ]] && [[ -n "$cluster_node_addr6" ]] && ! echo "$node_resolv" | grep -qE 'nameserver\s+[0-9a-fA-F]*:'; then
    local ipv4_ns
    ipv4_ns="$(echo "$node_resolv" | grep -oP 'nameserver\s+\K[0-9.]+' | head -1 || true)"
    if [[ -n "$ipv4_ns" ]]; then
      echo "Node has no IPv6 nameservers — proxying DNS via socat (${cluster_node_addr6} → ${ipv4_ns})"
      $CONTAINER_ENGINE exec func-control-plane bash -c "
        apt-get update -qq >/dev/null 2>&1 && apt-get install -y -qq socat >/dev/null 2>&1
        socat UDP6-LISTEN:53,bind=[${cluster_node_addr6}],fork,reuseaddr UDP4:${ipv4_ns}:53 &
        socat TCP6-LISTEN:53,bind=[${cluster_node_addr6}],fork,reuseaddr TCP4:${ipv4_ns}:53 &
      "
      dns_forward="forward . ${cluster_node_addr6}"
    fi
  fi

  $KUBECTL patch cm/coredns -n kube-system --patch-file /dev/stdin <<EOF
{
  "data": {
    "Corefile": ".:53 {\n    errors\n    health {\n       lameduck 5s\n    }\n    ready\n    kubernetes cluster.local in-addr.arpa ip6.arpa {\n       pods insecure\n       fallthrough in-addr.arpa ip6.arpa\n       ttl 30\n    }\n    file /etc/coredns/example.db localtest.me\n    prometheus :9153\n    ${dns_forward} {\n       max_concurrent 1000\n    }\n    cache 30\n    loop\n    reload\n    loadbalance\n}\n",
    "example.db": "; localtest.me test file\n\
localtest.me.            IN      SOA     sns.dns.icann.org. noc.dns.icann.org. 2015082541 7200 3600 1209600 3600\n\
$a_recs\
$aaaa_recs"
  }
}
EOF

  $KUBECTL patch deploy/coredns -n kube-system --patch-file /dev/stdin <<EOF
{
  "spec": {
    "template": {
      "spec": {
        "\$setElementOrder/volumes": [
          {
            "name": "config-volume"
          }
        ],
        "volumes": [
          {
            "\$retainKeys": [
              "configMap",
              "name"
            ],
            "configMap": {
              "items": [
                {
                  "key": "Corefile",
                  "path": "Corefile"
                },
                {
                  "key": "example.db",
                  "path": "example.db"
                }
              ]
            },
            "name": "config-volume"
          }
        ]
      }
    }
  }
}
EOF
  # The deployment patch restarts coredns. Wait for that rollout, as
  # pkg/cluster does: a wait on every kube-system pod raced with the old
  # coredns pods as they went away.
  $KUBECTL rollout status deployment/coredns -n kube-system --timeout=2m

  echo "${green}✅ Magic DNS${reset}"
}

keda() {
  echo "${blue}Installing Keda${reset}"
  echo "Version: ${keda_version}"

  fetch "https://github.com/kedacore/keda/releases/download/${keda_version}/keda-${keda_version:1}.yaml" | $KUBECTL apply --server-side -f -
  fetch "https://github.com/kedacore/keda/releases/download/${keda_version}/keda-${keda_version:1}-core.yaml" | $KUBECTL apply --server-side -f -
  echo "Waiting for Keda to become ready"
  $KUBECTL wait deployment --all --timeout=10m --for=condition=Available --namespace keda

  $KUBECTL get pod -n keda
  echo "${green}✅ Keda${reset}"
}

keda_http_addon() {
  echo "${blue}Installing Keda HTTP add-on${reset}"
  echo "Version: ${keda_http_addon_version}"

  local crds_url="https://github.com/kedacore/http-add-on/releases/download/${keda_http_addon_version}/keda-add-ons-http-${keda_http_addon_version:1}-crds.yaml"
  local addon_url="https://github.com/kedacore/http-add-on/releases/download/${keda_http_addon_version}/keda-add-ons-http-${keda_http_addon_version:1}.yaml"

  fetch "${crds_url}" | $KUBECTL apply --server-side -f -
  if [ "${GITHUB_ACTIONS:-false}" = "true" ]; then
    echo "Installing Keda HTTP add-on with single-replica settings for CI."
    fetch "${addon_url}" \
      | $YQ '(select(.kind == "Deployment" and (.metadata.name == "keda-add-ons-http-interceptor" or .metadata.name == "keda-add-ons-http-scaler")).spec.replicas) = 1' \
      | $YQ '(select(.kind == "ScaledObject" and .metadata.name == "keda-add-ons-http-interceptor").spec.minReplicaCount) = 1' \
      | $KUBECTL apply --server-side -f -
  else
    fetch "${addon_url}" | $KUBECTL apply --server-side -f -
  fi
  echo "Waiting for Keda HTTP add-on to become ready"
  $KUBECTL wait deployment --all --timeout=10m --for=condition=Available --namespace keda

  $KUBECTL get pod -n keda
  echo "${green}✅ Keda HTTP add-on${reset}"
}

# Mirrored by kafkaManifest in pkg/cluster/kafka.go: keep the two in sync, and
# the names in sync with the constants of pkg/testing/strimzi, which the Kafka
# tests use.
kafka() {
  echo "${blue}Installing Kafka (Strimzi)${reset}"
  echo "Version: ${strimzi_version}"

  $KUBECTL create namespace kafka --dry-run=client -o yaml | $KUBECTL apply -f -

  # The release operator manifest is namespaced to "myproject"; retarget its
  # RoleBinding/ClusterRoleBinding subjects at the "kafka" namespace. The
  # operator watches its own namespace (STRIMZI_NAMESPACE via fieldRef), which is
  # where the Kafka CR below is created.
  local operator_url="https://github.com/strimzi/strimzi-kafka-operator/releases/download/${strimzi_version}/strimzi-cluster-operator-${strimzi_version}.yaml"
  fetch "${operator_url}" | sed 's/namespace: myproject/namespace: kafka/' | $KUBECTL apply --server-side -n kafka -f -
  echo "Waiting for the Strimzi cluster operator to become ready"
  $KUBECTL wait deployment/strimzi-cluster-operator --timeout=300s --for=condition=Available --namespace kafka

  # Single-node KRaft broker with a TLS + SCRAM-SHA-512 listener on 9093. No
  # authorizer is configured, so an authenticated user may read any topic/group.
  # Resources are kept minimal for CI. Readiness only needs the broker to accept
  # connections and assign partitions; no messages are produced here.
  cat <<EOF | $KUBECTL apply -n kafka -f -
apiVersion: kafka.strimzi.io/v1
kind: KafkaNodePool
metadata:
  name: dual-role
  labels:
    strimzi.io/cluster: func-kafka
spec:
  replicas: 1
  roles:
    - controller
    - broker
  storage:
    type: jbod
    volumes:
      - id: 0
        type: ephemeral
        kraftMetadata: shared
  # Memory-bounded but no CPU request: the single-node CI cluster is already
  # near its CPU-reservation ceiling (KEDA's HTTP add-on pods go Pending with
  # "Insufficient cpu" otherwise), and an idle test broker needs little CPU, so
  # let it run on overcommit rather than reserving a slice KEDA needs.
  resources:
    requests:
      memory: 512Mi
    limits:
      memory: 1Gi
---
apiVersion: kafka.strimzi.io/v1
kind: Kafka
metadata:
  name: func-kafka
spec:
  kafka:
    version: 4.3.1
    metadataVersion: 4.3-IV0
    listeners:
      - name: tls
        port: 9093
        type: internal
        tls: true
        authentication:
          type: scram-sha-512
    config:
      offsets.topic.replication.factor: 1
      transaction.state.log.replication.factor: 1
      transaction.state.log.min.isr: 1
      default.replication.factor: 1
      min.insync.replicas: 1
    jvmOptions:
      -Xms: 512m
      -Xmx: 512m
  entityOperator:
    topicOperator: {}
    userOperator: {}
---
apiVersion: kafka.strimzi.io/v1
kind: KafkaTopic
metadata:
  name: test-topic
  labels:
    strimzi.io/cluster: func-kafka
spec:
  partitions: 1
  replicas: 1
---
apiVersion: kafka.strimzi.io/v1
kind: KafkaUser
metadata:
  name: test-kafka-user
  labels:
    strimzi.io/cluster: func-kafka
spec:
  authentication:
    type: scram-sha-512
EOF

  # Bounded timeouts so a provisioning failure surfaces quickly rather than
  # hanging the whole CI job (a prior run wedged for 2h on an unbounded wait
  # for a Kafka CR that strict schema validation had rejected).
  echo "Waiting for the Kafka cluster to become ready"
  $KUBECTL wait kafka/func-kafka --timeout=600s --for=condition=Ready --namespace kafka
  $KUBECTL wait kafkatopic/test-topic --timeout=300s --for=condition=Ready --namespace kafka
  $KUBECTL wait kafkauser/test-kafka-user --timeout=300s --for=condition=Ready --namespace kafka

  $KUBECTL get pod -n kafka
  echo "${green}✅ Kafka (Strimzi)${reset}"
}

func_operator() {
  echo "${blue}Installing Func Operator${reset}"
  echo "Version: ${func_operator_version}"

  fetch "https://github.com/functions-dev/func-operator/releases/download/${func_operator_version}/func-operator.yaml" | $KUBECTL apply --server-side -f -
  $KUBECTL wait deployment --all --timeout=10m --for=condition=Available --namespace func-operator-system

  $KUBECTL get pod -n func-operator-system
  echo "${green}✅ Func Operator${reset}"
}

next_steps() {
  echo -e ""
  echo -e "${blue}Next Steps${reset}"
  echo -e "${blue}----------${reset}"
  echo -e ""
  echo -e "${grey}REGISTRY"
  echo -e "Before using the cluster for integration and E2E tests, please run \"${reset}registry.sh${grey}\" (Linux systems) which will configure podman or docker to communicate with the in-cluster container registry without TLS."
  echo -e ""
  echo -e "For other operating systems, or to do this manually, edit the docker daemon config:"
  echo -e "  - Linux: /etc/docker/daemon.json"
  echo -e "  - macOS: ~/.docker/daemon.json (or via Docker Desktop settings)"
  echo -e "Add the following configuration:"
  echo -e "${reset}{ \"insecure-registries\": [ \"registry.localtest.me\" ] }"
  echo -e ""
  echo -e "${grey}On Linux, also create /etc/docker/certs.d/registry.localtest.me/hosts.toml with:"
  echo -e "${reset}server = \"http://registry.localtest.me\""
  echo -e ""
  echo -e "${grey}For podman, edit /etc/container/registries.conf to include:"
  echo -e "${reset}[[registry]]\nlocation = \"registry.localtest.me\"\ninsecure = true\n"
  echo -e "${grey}The cluster and resources can be removed with \"${reset}delete.sh\""
  echo -e ""
  echo -e "${grey}KUBECONFIG"
  echo -e "The kubeconfig for your test cluster has been saved to:${reset}"
  echo -e "${KUBECONFIG}"
  echo -e ""
}

main "$@"
