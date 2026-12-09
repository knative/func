#!/usr/bin/env bash

cat <<EOF > registries.conf
unqualified-search-registries = ["docker.io", "quay.io", "registry.fedoraproject.org", "registry.access.redhat.com"]
short-name-mode="permissive"

[[registry]]
location="registry.localtest.me"
insecure=true
EOF

CONTAINERS_REGISTRIES_CONF="$(pwd)/registries.conf"
export CONTAINERS_REGISTRIES_CONF

print_podman_log() {
  echo '::group::Podman Output'
  cat podman_log.txt
  echo ''
  echo '::endgroup::'
}

# Run no other podman command while the service starts: two podman
# processes that open a new podman database at once can fail with
# "database is locked". So the socket path is fixed, not read from
# 'podman info'. Podman creates no directory for a socket it is given.
podman_socket=/run/podman/podman.sock
mkdir -p "$(dirname "${podman_socket}")"
podman system service --time=0 --log-level=info "unix://${podman_socket}" > podman_log.txt 2>&1 &
podman_pid=$!

# Start the tests only once the service answers. Before it serves, it moves
# every process in this container's root cgroup to a child cgroup. A test
# process started during the move can stay in the root cgroup, and then no
# container starts: "controller `pids` is not available".
ready=false
for _ in $(seq 1 60); do
  if curl --silent --fail --max-time 1 --output /dev/null --unix-socket "${podman_socket}" http://d/_ping; then
    ready=true
    break
  fi
  if ! kill -0 "$podman_pid" > /dev/null 2>&1; then
    break
  fi
  sleep 1
done
if [ "$ready" != true ]; then
  echo "error: podman service did not answer on ${podman_socket}" >&2
  kill -TERM "$podman_pid" > /dev/null 2>&1
  wait "$podman_pid" > /dev/null 2>&1
  print_podman_log
  exit 1
fi

DOCKER_HOST="unix://${podman_socket}"
export DOCKER_HOST
make test-integration
e=$?

kill -TERM "$podman_pid" > /dev/null 2>&1
wait "$podman_pid" > /dev/null 2>&1

print_podman_log

exit $e
