use std::{io::Read, net::SocketAddr, path::PathBuf};

use anyhow::{Context, Result, bail, ensure};
use clap::{Parser, Subcommand};
use iroh::{EndpointAddr, EndpointId, RelayUrl, SecretKey};
use iroh_pigeons::{RoostConfig, Tunnel};

#[derive(Parser)]
struct Args {
    #[command(subcommand)]
    command: Command,
}

#[derive(Subcommand)]
enum Command {
    CheckIdentity {
        #[arg(long)]
        key_dir: PathBuf,
        #[arg(long)]
        expected_id: EndpointId,
    },
    Roost {
        #[arg(long)]
        key_dir: PathBuf,
        #[arg(long)]
        expected_id: EndpointId,
        #[arg(long, default_value_t = 22)]
        ssh_port: u16,
        #[arg(long)]
        relay_url: Vec<RelayUrl>,
    },
    Fly {
        remote: EndpointId,
        #[arg(long)]
        key_dir: PathBuf,
        #[arg(long)]
        expected_id: EndpointId,
        #[arg(long)]
        direct_address: Vec<SocketAddr>,
        #[arg(long)]
        relay_url: Vec<RelayUrl>,
    },
}

#[cfg(unix)]
fn read_secret(dir: &std::path::Path, expected: EndpointId) -> Result<SecretKey> {
    let text = {
        use std::os::unix::fs::PermissionsExt;
        let file = std::fs::File::open(dir.join("pigeons_ed25519"))
            .context("open persistent transport private key")?;
        let metadata = file.metadata()?;
        ensure!(
            metadata.is_file() && metadata.permissions().mode() & 0o7077 == 0,
            "transport private key has unsafe permissions"
        );
        let mut text = String::new();
        file.take(4096).read_to_string(&mut text)?;
        text
    };
    let bytes =
        z32::decode(text.trim().as_bytes()).context("invalid transport private key encoding")?;
    let bytes: [u8; 32] = bytes
        .try_into()
        .map_err(|_| anyhow::anyhow!("invalid transport private key length"))?;
    let key = SecretKey::from_bytes(&bytes);
    ensure!(
        key.public() == expected,
        "transport identity changed before use"
    );
    Ok(key)
}

#[cfg(windows)]
fn read_secret(_: &std::path::Path, _: EndpointId) -> Result<SecretKey> {
    bail!("Windows private key ACL verification is not implemented")
}

fn main() -> Result<()> {
    let runtime = tokio::runtime::Runtime::new()?;
    let result = runtime.block_on(run());
    // Tokio stdin reads cannot be cancelled; do not wait for them after cleanup.
    runtime.shutdown_background();
    result
}

async fn run() -> Result<()> {
    match Args::parse().command {
        Command::CheckIdentity {
            key_dir,
            expected_id,
        } => {
            read_secret(&key_dir, expected_id)?;
            println!("{expected_id}");
            Ok(())
        }
        Command::Roost {
            key_dir,
            expected_id,
            ssh_port,
            relay_url,
        } => {
            let mut builder = Tunnel::builder_ephemeral().await?;
            builder.secret_key = read_secret(&key_dir, expected_id)?;
            builder.roost = Some(RoostConfig { ssh_port });
            builder.relay_urls = relay_url;
            let tunnel = builder.build().await?;
            ensure!(
                tunnel.endpoint().id() == expected_id,
                "bound endpoint identity mismatch"
            );
            println!("roost is running! id: {}", expected_id);
            tokio::signal::ctrl_c().await?;
            tunnel.close().await
        }
        Command::Fly {
            remote,
            key_dir,
            expected_id,
            direct_address,
            relay_url,
        } => {
            if direct_address.is_empty() && relay_url.is_empty() {
                bail!("an explicit direct or relay route is required");
            }
            let mut builder = Tunnel::builder_ephemeral().await?;
            builder.secret_key = read_secret(&key_dir, expected_id)?;
            builder.relay_urls = relay_url.clone();
            let tunnel = builder.build().await?;
            ensure!(
                tunnel.endpoint().id() == expected_id,
                "bound endpoint identity mismatch"
            );
            let mut remote_addr = EndpointAddr::new(remote);
            for address in direct_address {
                remote_addr = remote_addr.with_ip_addr(address);
            }
            for url in relay_url {
                remote_addr = remote_addr.with_relay_url(url);
            }
            let result = tunnel.fly_stdio(remote_addr).await;
            let close = tunnel.close().await;
            result.and(close)
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::str::FromStr;

    #[test]
    fn public_vector_and_wrong_expected_id() {
        let dir = std::env::temp_dir().join(format!("ternal-identity-{}", std::process::id()));
        std::fs::create_dir(&dir).unwrap();
        let path = dir.join("pigeons_ed25519");
        std::fs::write(
            &path,
            "feinwktkfeinwktkfeinwktkfeinwktkfeinwktkfeinwktkfeiy",
        )
        .unwrap();
        #[cfg(unix)]
        {
            use std::os::unix::fs::PermissionsExt;
            std::fs::set_permissions(&path, std::fs::Permissions::from_mode(0o600)).unwrap();
        }
        let expected = EndpointId::from_str(
            "197f6b23e16c8532c6abc838facd5ea789be0c76b2920334039bfa8b3d368d61",
        )
        .unwrap();
        assert_eq!(read_secret(&dir, expected).unwrap().public(), expected);
        assert!(read_secret(&dir, SecretKey::generate().public()).is_err());
        std::fs::remove_file(path).unwrap();
        std::fs::remove_dir(dir).unwrap();
    }

    #[tokio::test]
    async fn injected_key_matches_bound_endpoint() {
        let expected = EndpointId::from_str(
            "197f6b23e16c8532c6abc838facd5ea789be0c76b2920334039bfa8b3d368d61",
        )
        .unwrap();
        let mut builder = Tunnel::builder_ephemeral().await.unwrap();
        builder.secret_key = SecretKey::from_bytes(&[42; 32]);
        builder.isvc_api_secret = None;
        builder.relay_urls = vec![RelayUrl::from_str("http://127.0.0.1:9").unwrap()];
        let tunnel = builder.build().await.unwrap();
        assert_eq!(tunnel.endpoint().id(), expected);
        tunnel.close().await.unwrap();
    }
}
