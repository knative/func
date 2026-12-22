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
# Points func's Go or Python templates at an unreleased func-go or
# func-python and embeds the templates again. Build func after this, and
# for a cluster the func-util image with images.sh: every Go or Python
# function they build then uses that middleware.
#
#   hack/use-middleware.sh go <func-go directory>
#   hack/use-middleware.sh python <func-python URL>
#
# Go: each scaffolding directory gets a copy of func-go (go.mod, go.sum and
# the source files of the packages it imports) and a replace that points
# at it. The copy sits inside the scaffolding because func builds from that
# directory alone, in containers too.
#
# Python: the func-python requirement becomes a URL that pip and Poetry
# download at build time, such as
# https://github.com/knative-extensions/func-python/archive/<commit>.tar.gz
#
# Image labels keep showing the released func-go version, and no version
# for Python.
#
# To undo, as it changes only these files:
#   git checkout templates/go/scaffolding/*/go.mod \
#     templates/go/scaffolding/*/go.sum \
#     templates/python/scaffolding/*/pyproject.toml \
#     generate/zz_filesystem_generated.go
#   rm -rf templates/go/scaffolding/*/func-go
#
# Example, test a func-go change with the Go e2e tests, on a cluster from
# cluster.sh, registry.sh and images.sh (run images.sh after this script):
#   hack/use-middleware.sh go ../func-go
#   FUNC_E2E_MATRIX_RUNTIMES=go make test-e2e-matrix
#

set -o errexit
set -o nounset
set -o pipefail

root="$(cd "$(dirname "$0")/.." && pwd)"

# $1: the func-go directory, as ../middleware.
use_go() {
  local src="$1" dir pkgs files f
  # A go.work above the scaffolding would hide its go.mod.
  export GOWORK=off
  for dir in "${root}"/templates/go/scaffolding/*/; do
    # The func-go packages this scaffolding imports.
    pkgs="$(grep -ho '"knative.dev/func-go/[^"]*"' "${dir}"*.go | tr -d '"' | sort -u)" || true
    if [[ -z "${pkgs}" ]]; then
      echo "${dir} imports no func-go package" >&2
      exit 1
    fi

    # Their source files and those of the func-go packages they import,
    # each as knative.dev/func-go/<path>.
    # shellcheck disable=SC2086 # one package a word
    files="$(cd "${src}" && go list -deps -f \
      '{{if and .Module (eq .Module.Path "knative.dev/func-go")}}{{range .GoFiles}}{{$.ImportPath}}/{{.}}{{"\n"}}{{end}}{{end}}' \
      ${pkgs})"

    rm -rf "${dir}func-go"
    mkdir "${dir}func-go"
    cp "${src}/go.mod" "${src}/go.sum" "${dir}func-go/"
    for f in ${files}; do
      f="${f#knative.dev/func-go/}"
      mkdir -p "${dir}func-go/$(dirname "${f}")"
      cp "${src}/${f}" "${dir}func-go/${f}"
    done

    (cd "${dir}" && go mod edit -replace knative.dev/func-go=./func-go && go mod tidy)
  done

  # Without its own .git, git would name the commit of a repository around it.
  local commit="(not a git checkout)" changes
  if [[ -e "${src}/.git" ]]; then
    if commit="$(git -C "${src}" rev-parse HEAD)" && changes="$(git -C "${src}" status --porcelain)"; then
      [[ -z "${changes}" ]] || commit+=" with uncommitted changes"
    else
      commit="(git cannot read it)"
    fi
  fi
  echo "Using func-go ${commit} from ${src}"
  (cd "${root}" && grep -H 'knative.dev/func-go =>' templates/go/scaffolding/*/go.mod)
}

# $1: the URL of a func-python archive, as
# https://github.com/knative-extensions/func-python/archive/<sha>.tar.gz.
use_python() {
  local url="$1" file
  # Escape what sed reads as special in a replacement.
  url="$(printf '%s' "${url}" | sed 's/[&|\\]/\\&/g')"
  for file in "${root}"/templates/python/scaffolding/*/pyproject.toml; do
    if ! grep -q '"func-python[^"]*"' "${file}"; then
      echo "${file} does not require func-python" >&2
      exit 1
    fi
    sed -i.bak "s|\"func-python[^\"]*\"|\"func-python @ ${url}\"|" "${file}"
    rm "${file}.bak"
  done

  (cd "${root}" && grep -H 'func-python @' templates/python/scaffolding/*/pyproject.toml)
}

case "${1:-}:$#" in
  go:2) use_go "$2" ;;
  python:2) use_python "$2" ;;
  *)
    echo "usage: $0 go <func-go directory> | python <func-python URL>" >&2
    exit 2
    ;;
esac

make -C "${root}" generate/zz_filesystem_generated.go
