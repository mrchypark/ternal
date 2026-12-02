#![cfg(unix)]

use std::{
    net::{IpAddr, Ipv4Addr, SocketAddr},
    path::Path,
    process::Stdio,
    time::Duration,
};

use iroh::{EndpointAddr, SecretKey};
use iroh_pigeons::{RoostConfig, Tunnel};
use tokio::{
    io::{AsyncReadExt, AsyncWriteExt},
    net::TcpListener,
    process::Command,
    task,
    time::{sleep, timeout},
};

#[tokio::test]
async fn denied_ssh_identity_never_runs_remote_command() {
    timeout(Duration::from_secs(30), async {
        let dir = tempfile::tempdir().unwrap();
        let host_key = dir.path().join("host-key");
        let client_key = dir.path().join("unauthorized-client-key");
        let rejected_key = dir.path().join("authorized-rejected-key");
        for path in [&host_key, &client_key, &rejected_key] {
            let status = Command::new("ssh-keygen")
                .args(["-q", "-t", "ed25519", "-N", "", "-f"])
                .arg(path)
                .status()
                .await
                .unwrap();
            assert!(status.success());
        }
        let rejected_public = dir.path().join("authorized-rejected-key.pub");
        let reserved = std::net::TcpListener::bind((Ipv4Addr::LOCALHOST, 0)).unwrap();
        let port = reserved.local_addr().unwrap().port();
        drop(reserved);
        let sshd_log = dir.path().join("sshd.log");
        let mut sshd = Command::new("/usr/sbin/sshd")
            .args(["-D", "-e", "-f", "/dev/null", "-h"])
            .arg(&host_key)
            .args([
                "-p",
                &port.to_string(),
                "-o",
                "ListenAddress=127.0.0.1",
                "-o",
                "UsePAM=no",
                "-o",
                "PasswordAuthentication=no",
                "-o",
                "KbdInteractiveAuthentication=no",
                "-o",
            ])
            .arg(format!("AuthorizedKeysFile={}", rejected_public.display()))
            .arg("-o")
            .arg(format!("PidFile={}", dir.path().join("sshd.pid").display()))
            .stdout(Stdio::null())
            .stderr(Stdio::from(std::fs::File::create(&sshd_log).unwrap()))
            .kill_on_drop(true)
            .spawn()
            .unwrap();
        loop {
            if tokio::net::TcpStream::connect((Ipv4Addr::LOCALHOST, port))
                .await
                .is_ok()
            {
                break;
            }
            if let Some(status) = sshd.try_wait().unwrap() {
                panic!(
                    "isolated sshd exited: {status}: {}",
                    std::fs::read_to_string(&sshd_log).unwrap_or_default()
                );
            }
            sleep(Duration::from_millis(30)).await;
        }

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
            .find(|address| address.is_ipv4())
            .unwrap()
            .port();
        let direct = SocketAddr::new(IpAddr::V4(Ipv4Addr::LOCALHOST), udp_port);
        let remote = EndpointAddr::new(server.endpoint().id()).with_ip_addr(direct);
        let key_dir = dir.path().join("identity");
        std::fs::create_dir(&key_dir).unwrap();
        std::fs::write(
            key_dir.join("pigeons_ed25519"),
            z32::encode(&[43; 32]),
        )
        .unwrap();
        #[cfg(unix)]
        {
            use std::os::unix::fs::PermissionsExt;
            std::fs::set_permissions(
                key_dir.join("pigeons_ed25519"),
                std::fs::Permissions::from_mode(0o600),
            )
            .unwrap();
        }
        let endpoint = remote.id.to_string();
        let proxy = format!(
            "{} fly {} --key-dir {} --expected-id {} --direct-address {} --relay-url http://127.0.0.1:9",
            env!("CARGO_BIN_EXE_ternal-transport"),
            endpoint,
            key_dir.display(),
            SecretKey::from_bytes(&[43; 32]).public(),
            direct,
        );
        let host_public = std::fs::read_to_string(dir.path().join("host-key.pub")).unwrap();
        let known_hosts = dir.path().join("known_hosts");
        std::fs::write(&known_hosts, format!("fixture {host_public}")).unwrap();
        let marker = dir.path().join("command-ran");
        let output = Command::new("ssh")
            .args([
                "-F",
                "/dev/null",
                "-o",
                "BatchMode=yes",
                "-o",
                "IdentitiesOnly=yes",
                "-o",
                "StrictHostKeyChecking=yes",
                "-o",
                "GlobalKnownHostsFile=/dev/null",
                "-o",
                "HostKeyAlias=fixture",
            ])
            .arg("-o")
            .arg(format!("UserKnownHostsFile={}", known_hosts.display()))
            .arg("-o")
            .arg(format!("ProxyCommand={proxy}"))
            .arg("-i")
            .arg(&client_key)
            .arg(&endpoint)
            .arg(format!("touch {}", marker.display()))
            .env("HOME", dir.path())
            .kill_on_drop(true)
            .output()
            .await
            .unwrap();
        assert!(!output.status.success(), "unauthorized SSH identity accepted");
        assert!(
            String::from_utf8_lossy(&output.stderr).contains("Permission denied"),
            "unexpected SSH failure: {}",
            String::from_utf8_lossy(&output.stderr)
        );
        assert!(!marker.exists(), "remote command ran despite denied identity");

        server.close().await.unwrap();
        sshd.kill().await.unwrap();
        sshd.wait().await.unwrap();
    })
    .await
    .expect("denied SSH identity test timed out");
}

#[tokio::test]
async fn server_half_close_does_not_discard_later_client_data() {
    timeout(Duration::from_secs(55), async {
        let listener = TcpListener::bind((Ipv4Addr::LOCALHOST, 0)).await.unwrap();
        let ssh_port = listener.local_addr().unwrap().port();
        let ssh = task::spawn(async move {
            let (probe, _) = listener.accept().await.unwrap();
            drop(probe);
            let (mut conn, _) = listener.accept().await.unwrap();
            conn.write_all(b"SSH-2.0-half-close\r\n").await.unwrap();
            conn.shutdown().await.unwrap();
            let mut request = Vec::new();
            conn.read_to_end(&mut request).await.unwrap();
            assert_eq!(request, b"client-after-server-eof");
        });

        let mut builder = Tunnel::builder_ephemeral().await.unwrap();
        builder.secret_key = SecretKey::from_bytes(&[42; 32]);
        builder.roost = Some(RoostConfig { ssh_port });
        builder.isvc_api_secret = None;
        builder.relay_urls = vec!["http://127.0.0.1:9".parse().unwrap()];
        let server = builder.build().await.unwrap();
        let udp_port = server
            .endpoint()
            .bound_sockets()
            .into_iter()
            .find(|address| address.is_ipv4())
            .unwrap()
            .port();
        let direct = SocketAddr::new(IpAddr::V4(Ipv4Addr::LOCALHOST), udp_port);
        let remote = EndpointAddr::new(server.endpoint().id()).with_ip_addr(direct);
        let dir = tempfile::tempdir().unwrap();
        let key_dir = dir.path().join("identity");
        std::fs::create_dir(&key_dir).unwrap();
        std::fs::write(key_dir.join("pigeons_ed25519"), z32::encode(&[43; 32])).unwrap();
        {
            use std::os::unix::fs::PermissionsExt;
            std::fs::set_permissions(
                key_dir.join("pigeons_ed25519"),
                std::fs::Permissions::from_mode(0o600),
            )
            .unwrap();
        }
        let mut client = Command::new(env!("CARGO_BIN_EXE_ternal-transport"))
            .args([
                "fly",
                &remote.id.to_string(),
                "--key-dir",
                key_dir.to_str().unwrap(),
                "--expected-id",
                &SecretKey::from_bytes(&[43; 32]).public().to_string(),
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
        let mut banner = [0; 20];
        stdout.read_exact(&mut banner).await.unwrap();
        assert_eq!(&banner, b"SSH-2.0-half-close\r\n");
        let mut stdin = client.stdin.take().unwrap();
        stdin.write_all(b"client-after-server-eof").await.unwrap();
        stdin.shutdown().await.unwrap();
        drop(stdin);
        let mut rest = Vec::new();
        stdout.read_to_end(&mut rest).await.unwrap();
        assert!(rest.is_empty());
        let result = client.wait_with_output().await.unwrap();
        assert!(
            result.status.success(),
            "{}",
            String::from_utf8_lossy(&result.stderr)
        );
        ssh.await.unwrap();
        server.close().await.unwrap();
    })
    .await
    .expect("server half-close test timed out");
}

#[tokio::test]
async fn wrong_remote_endpoint_at_live_address_exits_without_ssh_connection() {
    timeout(Duration::from_secs(55), async {
        let listener = TcpListener::bind((Ipv4Addr::LOCALHOST, 0)).await.unwrap();
        let ssh_port = listener.local_addr().unwrap().port();
        let ssh = task::spawn(async move {
            if let Ok(Ok((probe, _))) = timeout(Duration::from_secs(2), listener.accept()).await {
                drop(probe);
            }
            assert!(
                timeout(Duration::from_millis(500), listener.accept())
                    .await
                    .is_err(),
                "wrong remote endpoint reached the SSH socket"
            );
        });
        let server = test_roost(ssh_port).await;
        let direct = server_direct_address(&server);
        let dir = tempfile::tempdir().unwrap();
        let key_dir = client_key_dir(dir.path());
        let wrong_remote = SecretKey::from_bytes(&[44; 32]).public().to_string();
        let client_id = SecretKey::from_bytes(&[43; 32]).public().to_string();
        let output = run_fly(
            &wrong_remote,
            &key_dir,
            &client_id,
            Some(&direct.to_string()),
            Some("http://127.0.0.1:9"),
        )
        .await;
        assert_eq!(output.status.code(), Some(1));
        assert!(output.stdout.is_empty(), "unexpected pre-auth output");
        assert!(
            !output.stderr.is_empty(),
            "network rejection was not reported"
        );
        ssh.await.unwrap();
        server.close().await.unwrap();
    })
    .await
    .expect("wrong endpoint rejection timed out");
}

#[tokio::test]
async fn wrong_direct_address_exits_without_ssh_connection() {
    timeout(Duration::from_secs(55), async {
        let listener = TcpListener::bind((Ipv4Addr::LOCALHOST, 0)).await.unwrap();
        let ssh_port = listener.local_addr().unwrap().port();
        let ssh = task::spawn(async move {
            if let Ok(Ok((probe, _))) = timeout(Duration::from_secs(2), listener.accept()).await {
                drop(probe);
            }
            assert!(
                timeout(Duration::from_millis(500), listener.accept())
                    .await
                    .is_err(),
                "wrong direct address reached the SSH socket"
            );
        });
        let server = test_roost(ssh_port).await;
        let reserved = std::net::UdpSocket::bind((Ipv4Addr::LOCALHOST, 0)).unwrap();
        let wrong_direct = reserved.local_addr().unwrap();
        drop(reserved);
        let remote = server.endpoint().id().to_string();
        let client_id = SecretKey::from_bytes(&[43; 32]).public().to_string();
        let dir = tempfile::tempdir().unwrap();
        let key_dir = client_key_dir(dir.path());
        let output = run_fly(
            &remote,
            &key_dir,
            &client_id,
            Some(&wrong_direct.to_string()),
            Some("http://127.0.0.1:9"),
        )
        .await;
        assert_eq!(output.status.code(), Some(1));
        assert!(
            output.stdout.is_empty(),
            "wrong address produced SSH output"
        );
        assert!(
            !output.stderr.is_empty(),
            "network rejection was not reported"
        );
        ssh.await.unwrap();
        server.close().await.unwrap();
    })
    .await
    .expect("wrong address rejection timed out");
}

#[tokio::test]
async fn unavailable_relay_initial_connect_exits_without_banner() {
    timeout(Duration::from_secs(55), async {
        let reserved = std::net::TcpListener::bind((Ipv4Addr::LOCALHOST, 0)).unwrap();
        let port = reserved.local_addr().unwrap().port();
        drop(reserved);
        let dir = tempfile::tempdir().unwrap();
        let key_dir = client_key_dir(dir.path());
        let remote = SecretKey::from_bytes(&[42; 32]).public().to_string();
        let client_id = SecretKey::from_bytes(&[43; 32]).public().to_string();
        let relay = format!("http://127.0.0.1:{port}");
        let output = run_fly(&remote, &key_dir, &client_id, None, Some(&relay)).await;
        assert_eq!(output.status.code(), Some(1));
        assert!(
            output.stdout.is_empty(),
            "unavailable relay produced SSH output"
        );
        assert!(!output.stderr.is_empty(), "relay failure was not reported");
    })
    .await
    .expect("unavailable relay failure timed out");
}

async fn test_roost(ssh_port: u16) -> Tunnel {
    let mut builder = Tunnel::builder_ephemeral().await.unwrap();
    builder.secret_key = SecretKey::from_bytes(&[42; 32]);
    builder.roost = Some(RoostConfig { ssh_port });
    builder.isvc_api_secret = None;
    builder.relay_urls = vec!["http://127.0.0.1:9".parse().unwrap()];
    builder.build().await.unwrap()
}

fn server_direct_address(server: &Tunnel) -> SocketAddr {
    let port = server
        .endpoint()
        .bound_sockets()
        .into_iter()
        .find(|address| address.is_ipv4())
        .unwrap()
        .port();
    SocketAddr::new(IpAddr::V4(Ipv4Addr::LOCALHOST), port)
}

fn client_key_dir(root: &Path) -> std::path::PathBuf {
    let key_dir = root.join("identity");
    std::fs::create_dir(&key_dir).unwrap();
    std::fs::write(key_dir.join("pigeons_ed25519"), z32::encode(&[43; 32])).unwrap();
    #[cfg(unix)]
    {
        use std::os::unix::fs::PermissionsExt;
        std::fs::set_permissions(
            key_dir.join("pigeons_ed25519"),
            std::fs::Permissions::from_mode(0o600),
        )
        .unwrap();
    }
    key_dir
}

async fn run_fly(
    remote: &str,
    key_dir: &Path,
    client_id: &str,
    direct_address: Option<&str>,
    relay_url: Option<&str>,
) -> std::process::Output {
    let mut command = Command::new(env!("CARGO_BIN_EXE_ternal-transport"));
    command.args([
        "fly",
        remote,
        "--key-dir",
        key_dir.to_str().unwrap(),
        "--expected-id",
        client_id,
    ]);
    if let Some(address) = direct_address {
        command.args(["--direct-address", address]);
    }
    if let Some(relay) = relay_url {
        command.args(["--relay-url", relay]);
    }
    command
        .env("HOME", key_dir.parent().unwrap())
        .stdin(Stdio::null())
        .stdout(Stdio::piped())
        .stderr(Stdio::piped());
    let child = command.kill_on_drop(true).spawn().unwrap();
    timeout(Duration::from_secs(45), child.wait_with_output())
        .await
        .expect("transport subprocess did not exit within 45 seconds")
        .unwrap()
}
