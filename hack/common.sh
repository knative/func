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

init() {
  find_executables
  populate_environment
  define_colors
}

# find executables opportunistically (not all scripts require all binaries)
find_executables() {
  KUBECTL=$(find_executable "kubectl" || true)
  KIND=$(find_executable "kind" || true)
  DAPR=$(find_executable "dapr" || true)
  HELM=$(find_executable "helm" || true)
  STERN=$(find_executable "stern" || true)
  KN=$(find_executable "kn" || true)
  JQ=$(find_executable "jq" || true)
  YQ=$(find_executable "yq" || true)
}

populate_environment() {
  # User's KUBECOFNIG and that used by these scripts should be isolated:
  export KUBECONFIG="$(cd "$(dirname "$0")" && pwd)/bin/kubeconfig.yaml"
  # Detect architecture, default to amd64 if unable to detect
  if [[ -z "${ARCH:-}" ]]; then
    local machine_arch=$(uname -m)
    case $machine_arch in
      x86_64) export ARCH="amd64" ;;
      aarch64|arm64) export ARCH="arm64" ;;
      *) export ARCH="amd64" ;;
    esac
  else
    export ARCH="$ARCH"
  fi
  # Resolve the actual container engine:
  #  1. Honour explicit CONTAINER_ENGINE if already set.
  #  2. Default to docker.
  #  3. If docker is actually podman (podman-docker package), switch to podman.
  #  4. If docker is absent but podman is present, use podman.
  if [[ -z "${CONTAINER_ENGINE:-}" ]]; then
    if command -v docker &>/dev/null; then
      CONTAINER_ENGINE=docker
      # Detect podman-docker: /usr/bin/docker is a wrapper that exec's podman.
      if docker --version 2>/dev/null | grep -qi podman; then
        CONTAINER_ENGINE=podman
      fi
    elif command -v podman &>/dev/null; then
      CONTAINER_ENGINE=podman
    else
      CONTAINER_ENGINE=docker
    fi
  fi
  export CONTAINER_ENGINE
  export TERM="${TERM:-dumb}"

  echo "KUBECONFIG=${KUBECONFIG}"
  echo "CONTAINER_ENGINE=${CONTAINER_ENGINE}"
  echo "TERM=${TERM}"
}

define_colors() {
  # For some reason TERM=dumb results in the tput commands exiting 1.  It must
  # not support that terminal type. A reasonable fallback should be "xterm".
  local TERM="$TERM"
  if [[ -z "$TERM" || "$TERM" == "dumb" ]]; then
    TERM="xterm" # Set TERM to a tput-friendly value when undefined or "dumb".
  fi
  # shellcheck disable=SC2155
  red=$(tput bold)$(tput setaf 1)
  # shellcheck disable=SC2155
  green=$(tput bold)$(tput setaf 2)
  # shellcheck disable=SC2155
  blue=$(tput bold)$(tput setaf 4)
  # shellcheck disable=SC2155
  grey=$(tput bold)$(tput setaf 8)
  # shellcheck disable=SC2155
  yellow=$(tput bold)$(tput setaf 11)
  # shellcheck disable=SC2155
  reset=$(tput sgr0)
}

# find returns the path to an executable by name.
# An environment variable FUNC_TEST_$name takes precedence.
# Next is an executable matching the name in hack/bin/
# (the install location of hack/binaries.sh)
# Finally, a matching executable from the current PATH is used.
find_executable() {
  local name="$1" # requested binary name
  local path="" # the path to output

  # Use the environment variable if defined
  local env=$(echo "FUNC_TEST_$name" | awk '{print toupper($0)}')
  local path="${!env:-}"
  if [[ -x "$path" ]]; then
    echo "$path" && return 0
  fi

  # Use the binary installed into hack/bin/ by cluster.sh if
  # it exists.
  path=$(cd "$(dirname "$0")" && pwd)"/bin/$name"
  if [[ -x "$path" ]]; then
    echo "$path" && return 0
  fi

  # Finally fallback to anything matching in the current PATH
  path=$(command -v "$name")
  if [[ -x "$path" ]]; then
    echo "$path" && return 0
  fi

  echo "Error: ${name} not found." >&2
  return 1
}

# fetch <url>: print the file at url. --fail makes an HTTP error a failed
# download; without it, curl prints the error page as if it were the file.
# curl retries any error 8 times, with pauses that double from 1 second
# (about 4 minutes of pauses in all). A connection not made in 15 seconds,
# or a transfer slower than 1 KB a second for a minute, counts as an error;
# a slow download that keeps moving has no time limit. It downloads to a
# file first: a retry cannot take back what curl already wrote to a pipe.
# --no-progress-meter hides only the progress meter: curl still prints each
# failed try and when it will try again.
fetch() {
  local file rc=0
  file="$(mktemp)"
  curl --fail --no-progress-meter --location \
    --connect-timeout 15 --speed-limit 1024 --speed-time 60 \
    --retry 8 --retry-all-errors --output "${file}" "$1" || rc=$?
  if [ "${rc}" -eq 0 ]; then
    cat "${file}"
  fi
  rm -f "${file}"
  return "${rc}"
}

init "$@"
