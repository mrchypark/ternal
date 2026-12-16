#!/bin/sh
set -eu

chart=target/kiri-chaos-private-20261203/chaos-mesh-2.8.9.tgz
values=target/kiri-chaos-private-20261203/helm-values.yaml
installer=target/kiri-chaos-private-20261203/install-chaosmesh.sh
contract=deploy/e2e/kiri-chaos-daemon-contract.jq
image=cr.chaos-mesh.dev/chaos-mesh/chaos-daemon:v2.8.9@sha256:b6b487b0cc77866c20c39c33f9bff5be305f394fa73b4a59130f1e5b2bd5c46f

[ "$(shasum -a 256 "$chart" | awk '{print $1}')" = b40bc7398bfdba48f7ba958c460aa3e82807abadf00b0c9f2fc38a0c82d64c0c ] || {
    echo 'pinned chart hash mismatch' >&2; exit 1;
}
[ "$(shasum -a 256 "$values" | awk '{print $1}')" = 66c2d0b632efd999cd21ff518fdd916d019c3c96da74fe5f928d66a9cf8aecc4 ] || {
    echo 'reviewed values hash mismatch' >&2; exit 1;
}
rg -F 'jq -e --arg daemon_image "$daemon_image" -f deploy/e2e/kiri-chaos-daemon-contract.jq' "$installer" >/dev/null || {
    echo 'installer does not use the reviewed daemon contract' >&2; exit 1;
}

daemon=$(helm template ternal-chaos-kiri "$chart" --namespace ternal-chaos-system -f "$values" |
    yq -o=json -I=0 'select(.kind == "DaemonSet" and .metadata.name == "chaos-daemon")')
[ -n "$daemon" ] || { echo 'pinned chart did not render the expected daemonset' >&2; exit 1; }
printf '%s\n' "$daemon" | jq -e '.spec.template.spec | (has("hostNetwork") | not) and (has("hostIPC") | not)' >/dev/null || {
    echo 'fixture no longer covers omitted network and IPC defaults' >&2; exit 1;
}

check_valid() {
    jq -e --arg daemon_image "$image" -f "$contract" >/dev/null
}
check_invalid() {
    if jq -e --arg daemon_image "$image" -f "$contract" >/dev/null 2>&1; then
        echo "invalid daemon spec was accepted: $1" >&2
        exit 1
    fi
}

printf '%s\n' "$daemon" | check_valid || { echo 'rendered daemon did not match approved host contract' >&2; exit 1; }
printf '%s\n' "$daemon" | jq '.spec.template.spec.hostNetwork = false' | check_valid || {
    echo 'explicit hostNetwork=false neighboring case failed' >&2; exit 1;
}
printf '%s\n' "$daemon" | jq '.spec.template.spec.hostIPC = false' | check_valid || {
    echo 'explicit hostIPC=false neighboring case failed' >&2; exit 1;
}
printf '%s\n' "$daemon" | jq '.spec.template.spec.containers[0].args = []' | check_valid || {
    echo 'explicit empty daemon args neighboring case failed' >&2; exit 1;
}
printf '%s\n' "$daemon" | jq '.spec.template.spec.hostNetwork = true' | check_invalid explicit-host-network
printf '%s\n' "$daemon" | jq '.spec.template.spec.hostIPC = true' | check_invalid explicit-host-ipc
printf '%s\n' "$daemon" | jq '.spec.template.spec.containers[0].args = ["--runtime-socket-path", "/wrong.sock"]' | check_invalid extra-wrong-runtime-socket-args
printf '%s\n' "$daemon" | jq '(.spec.template.spec.volumes[] | select(.name == "socket-path").hostPath.path) = "/run/k3s/containerd/containerd.sock"' | check_invalid socket-file-hostPath
printf '%s\n' "$daemon" | jq '(.spec.template.spec.containers[0].volumeMounts[] | select(.name == "socket-path").mountPath) = "/socket"' | check_invalid socket-directory-mount
printf '%s\n' "$daemon" | jq '(.spec.template.spec.containers[0].command | index("/host-run/containerd.sock")) as $i | .spec.template.spec.containers[0].command[$i] = "/wrong/containerd.sock"' | check_invalid runtime-socket-argument
printf '%s\n' "$daemon" | jq '.spec.template.spec.containers[0].command += ["--runtime-socket-path","/other.sock"]' | check_invalid duplicate-runtime-socket-argument
printf '%s\n' "$daemon" | jq '(.spec.template.spec.containers[0].command[2]) = "other-runtime"' | check_invalid runtime-argument

echo 'daemon host defaults, privilege, resources, full args, and directory-to-socket mapping checks passed'
