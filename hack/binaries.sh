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
# Installs binaries on linux systems.
#

source "$(cd "$(dirname "$0")" && pwd)/common.sh"

install_binaries() {
  assert_supported_os
  set_os_arch_vars
  warn_architecture

  local root="$(cd "$(dirname "$0")" && pwd)"
  local bin="${root}/bin"

  local kubectl_version=1.33.1
  local kind_version=0.32.0
  local dapr_version=1.16.0
  local helm_version=3.18.0
  local stern_version=1.32.0
  local kn_version=1.18.0
  local jq_version=1.7.1
  local yq_version=4.50.1
  local act_version=0.2.84

  echo "${blue}Installing binaries${reset}"
  echo "  OS:           ${OS}"
  echo "  Architecture: ${ARCH}"
  echo "  Destination:  ${bin}"

  mkdir -p "${bin}"

  install_kubectl
  install_kind
  install_dapr
  install_helm
  install_stern
  install_kn
  install_jq
  install_yq
  install_act

  echo "${green}DONE${reset}"

}

assert_supported_os() {
  os_name=$(uname -s)
  if [ "$os_name" != "Linux" ] && [ "$os_name" != "Darwin" ]; then
    echo "${yellow}----------------------------------------------------------------------${reset}"
    echo "${yellow}This script only supports Linux and Darwin (macOS)${reset}"
    echo "Please install the dependencies manually"
    echo "${yellow}----------------------------------------------------------------------${reset}"
    exit 1
  fi
}

set_os_arch_vars() {
  OS=$(uname -s | tr '[:upper:]' '[:lower:]')
  ARCH_RAW=$(uname -m)

  # Map architecture names
  case "${ARCH_RAW}" in
    x86_64)
      ARCH="amd64"
      ;;
    aarch64|arm64)
      ARCH="arm64"
      ;;
    *)
      ARCH="${ARCH_RAW}"
      ;;
  esac

  # Override with environment variable if set
  ARCH="${ARCH:-$ARCH}"
}

warn_architecture() {
  arch=$(uname -m)
  if [ "$arch" != "x86_64" ] && [ "$arch" != "arm64" ] && [ "$arch" != "aarch64" ]; then
    echo -e "${yellow}Detected untested architecture ${arch}.${reset}\n This script is tested with amd64 and arm64, but you can use the ARCH env variable to specify an architecture to be interpolated in download links."
  fi
}

install_kubectl() {
    echo '=== kubectl'
    # Download to a .tmp file, then move it in place: a download that fails
    # stops the script and leaves the installed binary as it was.
    fetch "https://dl.k8s.io/v${kubectl_version}/bin/${OS}/${ARCH}/kubectl" > "${bin}"/kubectl.tmp
    chmod +x "${bin}"/kubectl.tmp
    mv "${bin}"/kubectl.tmp "${bin}"/kubectl
    "${bin}"/kubectl version --client=true
}

install_kind() {
    echo '=== kind'
    fetch "https://github.com/kubernetes-sigs/kind/releases/download/v$kind_version/kind-${OS}-${ARCH}" > "${bin}"/kind.tmp
    chmod +x "${bin}"/kind.tmp
    mv "${bin}"/kind.tmp "${bin}"/kind
    "${bin}"/kind version
}

install_dapr() {
    echo '=== dapr'
    fetch "https://github.com/dapr/cli/releases/download/v$dapr_version/dapr_${OS}_${ARCH}.tar.gz" | \
      tar fxz - -C "${bin}" dapr
    "${bin}"/dapr version
}

install_helm() {
  echo '=== helm'
    fetch "https://get.helm.sh/helm-v$helm_version-${OS}-${ARCH}.tar.gz" | \
      tar fxz - -C "${bin}" "${OS}-${ARCH}/helm"
    mv "${bin}/${OS}-${ARCH}"/helm "${bin}" && rmdir "${bin}/${OS}-${ARCH}"
    "${bin}"/helm version
}

install_stern() {
  echo '=== stern'
  fetch "https://github.com/stern/stern/releases/download/v${stern_version}/stern_${stern_version}_${OS}_${ARCH}.tar.gz" | \
    tar fxz - -C "${bin}" stern
  "${bin}"/stern -v
}

install_kn() {
  echo '=== kn'
  fetch "https://github.com/knative/client/releases/download/knative-v${kn_version}/kn-${OS}-${ARCH}" > "${bin}"/kn.tmp
  chmod +x "${bin}"/kn.tmp
  mv "${bin}"/kn.tmp "${bin}"/kn
  "${bin}"/kn version
}

install_jq() {
  echo '=== jq'
  # jq uses different naming conventions for macOS
  if [ "$OS" = "darwin" ]; then
    JQ_OS="macos"
  else
    JQ_OS="linux"
  fi
  fetch "https://github.com/jqlang/jq/releases/download/jq-${jq_version}/jq-${JQ_OS}-${ARCH}" > "${bin}"/jq.tmp
  chmod +x "${bin}"/jq.tmp
  mv "${bin}"/jq.tmp "${bin}"/jq
  "${bin}"/jq --version
}

install_yq() {
  echo '=== yq'
  CGO_ENABLED=0 GOBIN="${bin}" go install "github.com/mikefarah/yq/v4@v${yq_version}"
}

install_act() {
  echo '=== act'
  # act uses different letter capitalization for macOS and linux
  if [ "$OS" = "darwin" ]; then
    ACT_OS="Darwin"
  else
    ACT_OS="Linux"
  fi

  if [ "$ARCH" = "amd64" ]; then
    ACT_ARCH="x86_64"
  else
    ACT_ARCH="$ARCH"
  fi

  fetch "https://github.com/nektos/act/releases/download/v${act_version}/act_${ACT_OS}_${ACT_ARCH}.tar.gz" | \
    tar fxz - -C "${bin}" act
  "${bin}"/act --version
}

if [ "$0" = "${BASH_SOURCE[0]}" ]; then
  set -o errexit
  set -o nounset
  set -o pipefail

  function main() {
    install_binaries
  }
  main "$@"
fi
