#![cfg(unix)]

use std::{
    net::{IpAddr, Ipv4Addr, SocketAddr},
    os::unix::fs::PermissionsExt,
    process::Stdio,
    time::Duration,
};

use iroh::{EndpointAddr, SecretKey};
use iroh_pigeons::{RoostConfig, Tunnel};
use tokio::{
    io::{AsyncReadExt, AsyncWriteExt},
    net::TcpListener,
    process::Command,
    time::timeout,
};

#[tokio::test]
async fn direct_bridge_preserves_server_first_and_half_close() {
    timeout(Duration::from_secs(20), async {
        let listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
        let port = listener.local_addr().unwrap().port();
        let ssh = tokio::spawn(async move {
            let (probe, _) = listener.accept().await.unwrap();
            drop(probe);
            let (mut conn, _) = listener.accept().await.unwrap();
            conn.write_all(b"SSH-2.0-test\r\n").await.unwrap();
            let mut input = Vec::new();
            conn.read_to_end(&mut input).await.unwrap();
            assert_eq!(input, b"client data");
            conn.write_all(b"server data").await.unwrap();
            conn.shutdown().await.unwrap();
        });

        let mut builder = Tunnel::builder_ephemeral().await.unwrap();
        builder.secret_key = SecretKey::from_bytes(&[42; 32]);
        builder.roost = Some(RoostConfig { ssh_port: port });
        builder.isvc_api_secret = None;
        builder.relay_urls = vec!["http://127.0.0.1:9".parse().unwrap()];
        let server = builder.build().await.unwrap();
        let udp_port = server
            .endpoint()
            .bound_sockets()
            .into_iter()
            .find(|a| a.is_ipv4())
            .unwrap()
            .port();
        let direct = SocketAddr::new(IpAddr::V4(Ipv4Addr::LOCALHOST), udp_port);
        let remote = EndpointAddr::new(server.endpoint().id()).with_ip_addr(direct);

        let dir = tempfile::tempdir().unwrap();
        let path = dir.path().join("pigeons_ed25519");
        let client_key = SecretKey::from_bytes(&[43; 32]);
        std::fs::write(&path, z32::encode(&[43; 32])).unwrap();
        std::fs::set_permissions(&path, std::fs::Permissions::from_mode(0o600)).unwrap();
        let checked = Command::new(env!("CARGO_BIN_EXE_ternal-transport"))
            .args([
                "check-identity",
                "--key-dir",
                dir.path().to_str().unwrap(),
                "--expected-id",
                &client_key.public().to_string(),
            ])
            .output()
            .await
            .unwrap();
        assert!(checked.status.success());
        assert_eq!(
            String::from_utf8(checked.stdout).unwrap().trim(),
            client_key.public().to_string()
        );
        let mut client = Command::new(env!("CARGO_BIN_EXE_ternal-transport"))
            .args([
                "fly",
                &remote.id.to_string(),
                "--key-dir",
                dir.path().to_str().unwrap(),
                "--expected-id",
                &client_key.public().to_string(),
                "--direct-address",
                &direct.to_string(),
                "--relay-url",
                "http://127.0.0.1:9",
            ])
            .env("HOME", dir.path())
            .stdin(Stdio::piped())
            .stdout(Stdio::piped())
            .stderr(Stdio::piped())
            .kill_on_drop(true)
            .spawn()
            .unwrap();
        let mut stdout = client.stdout.take().unwrap();
        let mut banner = [0; 14];
        stdout.read_exact(&mut banner).await.unwrap();
        assert_eq!(&banner, b"SSH-2.0-test\r\n");
        let mut stdin = client.stdin.take().unwrap();
        stdin.write_all(b"client data").await.unwrap();
        stdin.shutdown().await.unwrap();
        drop(stdin);
        let mut rest = Vec::new();
        stdout.read_to_end(&mut rest).await.unwrap();
        let output = client.wait_with_output().await.unwrap();
        assert!(
            output.status.success(),
            "{}",
            String::from_utf8_lossy(&output.stderr)
        );
        assert_eq!(rest, b"server data");
        ssh.await.unwrap();
        server.close().await.unwrap();
    })
    .await
    .expect("direct bridge timed out");
}

#[tokio::test]
#[ignore = "requires a local sshd and permission to run it as the current user"]
async fn direct_ssh_enforces_host_key() {
    timeout(Duration::from_secs(30), async {
        let dir = tempfile::tempdir().unwrap();
        let host_key = dir.path().join("host");
        let client_key = dir.path().join("client");
        for path in [&host_key, &client_key] {
            let status = Command::new("ssh-keygen").args(["-q", "-t", "ed25519", "-N", "", "-f"]).arg(path).status().await.unwrap();
            assert!(status.success());
        }
        let client_public = dir.path().join("client.pub");
        let reserved = std::net::TcpListener::bind("127.0.0.1:0").unwrap();
        let port = reserved.local_addr().unwrap().port();
        drop(reserved);
        let sshd_log = dir.path().join("sshd.log");
        let mut sshd = Command::new("/usr/sbin/sshd")
            .args(["-D", "-e", "-f", "/dev/null", "-h"]).arg(&host_key)
            .args(["-p", &port.to_string(), "-o", "ListenAddress=127.0.0.1", "-o", "UsePAM=no", "-o", "PasswordAuthentication=no", "-o", "KbdInteractiveAuthentication=no"])
            .arg("-o").arg(format!("AuthorizedKeysFile={}", client_public.display()))
            .arg("-o").arg(format!("PidFile={}", dir.path().join("sshd.pid").display()))
            .stdout(Stdio::null()).stderr(Stdio::from(std::fs::File::create(&sshd_log).unwrap())).kill_on_drop(true).spawn().unwrap();
        loop {
            if tokio::net::TcpStream::connect((Ipv4Addr::LOCALHOST, port)).await.is_ok() { break; }
            if let Some(status) = sshd.try_wait().unwrap() { panic!("isolated sshd exited: {status}: {}", std::fs::read_to_string(&sshd_log).unwrap_or_default()); }
            tokio::time::sleep(Duration::from_millis(30)).await;
        }
        let mut builder = Tunnel::builder_ephemeral().await.unwrap();
        builder.secret_key = SecretKey::from_bytes(&[42; 32]);
        builder.roost = Some(RoostConfig { ssh_port: port });
        builder.isvc_api_secret = None;
        builder.relay_urls = vec!["http://127.0.0.1:9".parse().unwrap()];
        let server = builder.build().await.unwrap();
        let udp_port = server.endpoint().bound_sockets().into_iter().find(|a| a.is_ipv4()).unwrap().port();
        let key_dir = dir.path().join("identity");
        std::fs::create_dir(&key_dir).unwrap();
        let secret_path = key_dir.join("pigeons_ed25519");
        std::fs::write(&secret_path, z32::encode(&[43; 32])).unwrap();
        std::fs::set_permissions(&secret_path, std::fs::Permissions::from_mode(0o600)).unwrap();
        let client_id = SecretKey::from_bytes(&[43; 32]).public().to_string();
        let endpoint = server.endpoint().id().to_string();
        let proxy = format!("{} fly {} --key-dir {} --expected-id {} --direct-address 127.0.0.1:{} --relay-url http://127.0.0.1:9", env!("CARGO_BIN_EXE_ternal-transport"), endpoint, key_dir.display(), client_id, udp_port);
        let known_hosts = dir.path().join("known_hosts");
        let host_public = std::fs::read_to_string(dir.path().join("host.pub")).unwrap();
        let wrong_public = std::fs::read_to_string(&client_public).unwrap();
        let run_ssh = |known: &str| {
            std::fs::write(&known_hosts, format!("fixture {known}")).unwrap();
            let mut command = Command::new("ssh");
            command.args(["-F", "/dev/null", "-o", "BatchMode=yes", "-o", "IdentitiesOnly=yes", "-o", "StrictHostKeyChecking=yes", "-o", "GlobalKnownHostsFile=/dev/null", "-o", "HostKeyAlias=fixture"])
                .arg("-o").arg(format!("UserKnownHostsFile={}", known_hosts.display()))
                .arg("-o").arg(format!("ProxyCommand={proxy}"))
                .arg("-i").arg(&client_key).arg(&endpoint).arg("printf ternal-direct-ssh")
                .env("HOME", dir.path()).kill_on_drop(true);
            command
        };
        let wrong = run_ssh(&wrong_public).output().await.unwrap();
        assert!(!wrong.status.success(), "wrong SSH host key accepted");
        assert!(String::from_utf8_lossy(&wrong.stderr).contains("REMOTE HOST IDENTIFICATION HAS CHANGED"));
        let correct = run_ssh(&host_public).output().await.unwrap();
        assert!(correct.status.success(), "{}", String::from_utf8_lossy(&correct.stderr));
        assert_eq!(correct.stdout, b"ternal-direct-ssh");
        server.close().await.unwrap();
        sshd.kill().await.unwrap();
        sshd.wait().await.unwrap();
    }).await.expect("direct SSH test timed out");
}
