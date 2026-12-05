#![cfg(unix)]

use std::{net::Ipv4Addr, os::unix::fs::PermissionsExt, process::Stdio, time::Duration};

use iroh::{
    Endpoint, SecretKey,
    endpoint::{RelayMode, VarInt, presets},
};
use iroh_pigeons::{RoostConfig, Tunnel};
use tokio::{
    io::{AsyncReadExt, AsyncWriteExt},
    net::TcpListener,
    process::Command,
    time::timeout,
};

#[tokio::test]
async fn peer_disconnect_exits_with_stdin_open() {
    timeout(Duration::from_secs(30), async {
        let listener = TcpListener::bind((Ipv4Addr::LOCALHOST, 0)).await.unwrap();
        let mut builder = Tunnel::builder_ephemeral().await.unwrap();
        builder.secret_key = SecretKey::from_bytes(&[42; 32]);
        builder.roost = Some(RoostConfig {
            ssh_port: listener.local_addr().unwrap().port(),
        });
        builder.isvc_api_secret = None;
        builder.relay_urls = vec!["http://127.0.0.1:9".parse().unwrap()];
        let server = builder.build().await.unwrap();
        let port = server
            .endpoint()
            .bound_sockets()
            .into_iter()
            .find(|a| a.is_ipv4())
            .unwrap()
            .port();
        let dir = tempfile::tempdir().unwrap();
        let path = dir.path().join("pigeons_ed25519");
        std::fs::write(&path, z32::encode(&[43; 32])).unwrap();
        std::fs::set_permissions(&path, std::fs::Permissions::from_mode(0o600)).unwrap();
        let mut client = Command::new(env!("CARGO_BIN_EXE_ternal-transport"))
            .args([
                "fly",
                &server.endpoint().id().to_string(),
                "--key-dir",
                dir.path().to_str().unwrap(),
                "--expected-id",
                &SecretKey::from_bytes(&[43; 32]).public().to_string(),
                "--direct-address",
                &format!("127.0.0.1:{port}"),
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
        let _stdin = client.stdin.take().unwrap();
        let (probe, _) = listener.accept().await.unwrap();
        drop(probe);
        let (mut conn, _) = listener.accept().await.unwrap();
        conn.write_all(b"ready").await.unwrap();
        let mut banner = [0; 5];
        client
            .stdout
            .as_mut()
            .unwrap()
            .read_exact(&mut banner)
            .await
            .unwrap();
        assert_eq!(&banner, b"ready");
        server.endpoint().close().await;
        let status = match timeout(Duration::from_secs(5), client.wait()).await {
            Ok(result) => result.unwrap(),
            Err(_) => {
                client.kill().await.unwrap();
                client.wait().await.unwrap();
                panic!("bridge did not exit after peer disconnected with stdin open");
            }
        };
        assert!(!status.success(), "peer disconnect was reported as success");
    })
    .await
    .expect("runtime shutdown test timed out");
}

#[tokio::test]
async fn peer_stop_exits_with_stdin_open() {
    timeout(Duration::from_secs(30), async {
        let peer = Endpoint::builder(presets::Minimal)
            .relay_mode(RelayMode::Disabled)
            .clear_ip_transports()
            .bind_addr("127.0.0.1:0")
            .unwrap()
            .alpns(vec![b"/pigeons/1".to_vec()])
            .bind()
            .await
            .unwrap();
        let port = peer
            .bound_sockets()
            .into_iter()
            .find(|a| a.is_ipv4())
            .unwrap()
            .port();
        let dir = tempfile::tempdir().unwrap();
        let path = dir.path().join("pigeons_ed25519");
        std::fs::write(&path, z32::encode(&[43; 32])).unwrap();
        std::fs::set_permissions(&path, std::fs::Permissions::from_mode(0o600)).unwrap();
        let mut client = Command::new(env!("CARGO_BIN_EXE_ternal-transport"))
            .args([
                "fly",
                &peer.id().to_string(),
                "--key-dir",
                dir.path().to_str().unwrap(),
                "--expected-id",
                &SecretKey::from_bytes(&[43; 32]).public().to_string(),
                "--direct-address",
                &format!("127.0.0.1:{port}"),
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
        let _stdin = client.stdin.take().unwrap();
        let conn = peer.accept().await.unwrap().await.unwrap();
        let (mut send, mut recv) = conn.accept_bi().await.unwrap();
        let mut preface = [255];
        recv.read_exact(&mut preface).await.unwrap();
        assert_eq!(preface, [0]);
        send.write_all(b"ready").await.unwrap();
        let mut banner = [0; 5];
        client
            .stdout
            .as_mut()
            .unwrap()
            .read_exact(&mut banner)
            .await
            .unwrap();
        assert_eq!(&banner, b"ready");
        recv.stop(VarInt::from_u32(7)).unwrap();
        let status = match timeout(Duration::from_secs(5), client.wait()).await {
            Ok(result) => result.unwrap(),
            Err(_) => {
                client.kill().await.unwrap();
                client.wait().await.unwrap();
                panic!("bridge did not exit after peer STOP with stdin open");
            }
        };
        assert!(!status.success(), "peer STOP was reported as success");
        peer.close().await;
    })
    .await
    .expect("peer STOP test timed out");
}
