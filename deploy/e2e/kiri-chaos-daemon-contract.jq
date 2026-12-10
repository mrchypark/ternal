.spec.template.spec.hostPID == true
and (.spec.template.spec.hostNetwork // false) == false
and (.spec.template.spec.hostIPC // false) == false
and (.spec.template.spec.containers | length) == 1
and any(.spec.template.spec.containers[];
    .name == "chaos-daemon"
    and .image == $daemon_image
    and .securityContext.privileged == true
    and (.args // []) == []
    and .command == [
        "/usr/local/bin/chaos-daemon",
        "--runtime", "containerd",
        "--http-port", "31766",
        "--grpc-port", "31767",
        "--ca", "/etc/chaos-daemon/cert/ca.crt",
        "--cert", "/etc/chaos-daemon/cert/tls.crt",
        "--key", "/etc/chaos-daemon/cert/tls.key",
        "--runtime-socket-path", "/host-run/containerd.sock"
    ]
    and .resources.requests.cpu == "50m"
    and .resources.requests.memory == "64Mi"
    and .resources.limits.cpu == "500m"
    and .resources.limits.memory == "256Mi")
and ([.spec.template.spec.volumes[] | select(.hostPath != null) | .hostPath.path]
    == ["/run/k3s/containerd", "/sys", "/lib/modules"])
and any(.spec.template.spec.volumes[];
    .name == "socket-path" and .hostPath.path == "/run/k3s/containerd")
and any(.spec.template.spec.containers[].volumeMounts[];
    .name == "socket-path" and .mountPath == "/host-run")
