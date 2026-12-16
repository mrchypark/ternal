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
    decode_secret(&text, expected)
}

#[cfg(windows)]
fn read_secret(dir: &std::path::Path, expected: EndpointId) -> Result<SecretKey> {
    let file = std::fs::File::open(dir.join("pigeons_ed25519"))
        .context("open persistent transport private key")?;
    ensure!(
        file.metadata()?.is_file(),
        "transport private key is not a regular file"
    );
    check_private_acl(&file)?;
    let mut text = String::new();
    file.take(4096).read_to_string(&mut text)?;
    decode_secret(&text, expected)
}

fn decode_secret(text: &str, expected: EndpointId) -> Result<SecretKey> {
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
fn check_private_acl(file: &std::fs::File) -> Result<()> {
    use std::ffi::c_void;
    use std::mem::size_of;
    use std::os::windows::io::AsRawHandle;
    use std::ptr;
    use windows_sys::Win32::Foundation::{CloseHandle, ERROR_SUCCESS, HANDLE, HLOCAL, LocalFree};
    use windows_sys::Win32::Security::Authorization::{GetSecurityInfo, SE_FILE_OBJECT};
    use windows_sys::Win32::Security::{
        ACCESS_ALLOWED_ACE, ACL, DACL_SECURITY_INFORMATION, EqualSid, GetAce,
        GetSecurityDescriptorControl, GetTokenInformation, OWNER_SECURITY_INFORMATION,
        PSECURITY_DESCRIPTOR, PSID, SE_DACL_PRESENT, SE_DACL_PROTECTED, TOKEN_QUERY, TOKEN_USER,
        TokenUser,
    };
    use windows_sys::Win32::System::SystemServices::ACCESS_ALLOWED_ACE_TYPE;
    use windows_sys::Win32::System::Threading::{GetCurrentProcess, OpenProcessToken};

    struct OwnedToken(HANDLE);
    impl Drop for OwnedToken {
        fn drop(&mut self) {
            unsafe {
                CloseHandle(self.0);
            }
        }
    }
    struct LocalDescriptor(PSECURITY_DESCRIPTOR);
    impl Drop for LocalDescriptor {
        fn drop(&mut self) {
            unsafe {
                LocalFree(self.0 as HLOCAL);
            }
        }
    }

    let mut token: HANDLE = ptr::null_mut();
    if unsafe { OpenProcessToken(GetCurrentProcess(), TOKEN_QUERY, &mut token) } == 0 {
        bail!(
            "open current process token: {}",
            std::io::Error::last_os_error()
        );
    }
    let token = OwnedToken(token);
    let mut token_bytes = 0u32;
    unsafe {
        GetTokenInformation(token.0, TokenUser, ptr::null_mut(), 0, &mut token_bytes);
    }
    if token_bytes == 0 {
        bail!(
            "size current process token user: {}",
            std::io::Error::last_os_error()
        );
    }
    let words = (token_bytes as usize).div_ceil(size_of::<usize>());
    let mut user = vec![0usize; words];
    let mut returned = 0u32;
    if unsafe {
        GetTokenInformation(
            token.0,
            TokenUser,
            user.as_mut_ptr().cast(),
            token_bytes,
            &mut returned,
        )
    } == 0
    {
        bail!(
            "read current process token user: {}",
            std::io::Error::last_os_error()
        );
    }
    if (returned as usize) < size_of::<TOKEN_USER>() {
        bail!("current process token user is incomplete");
    }
    let current_sid = unsafe { (*(user.as_ptr() as *const TOKEN_USER)).User.Sid };
    ensure!(
        !current_sid.is_null(),
        "current process user SID is missing"
    );

    let mut owner: PSID = ptr::null_mut();
    let mut dacl: *mut ACL = ptr::null_mut();
    let mut descriptor: PSECURITY_DESCRIPTOR = ptr::null_mut();
    let error = unsafe {
        GetSecurityInfo(
            file.as_raw_handle() as HANDLE,
            SE_FILE_OBJECT,
            OWNER_SECURITY_INFORMATION | DACL_SECURITY_INFORMATION,
            &mut owner,
            ptr::null_mut(),
            &mut dacl,
            ptr::null_mut(),
            &mut descriptor,
        )
    };
    if error != ERROR_SUCCESS {
        bail!(
            "inspect private key ACL: {}",
            std::io::Error::from_raw_os_error(error as i32)
        );
    }
    if descriptor.is_null() {
        bail!("inspect private key ACL: empty security descriptor");
    }
    let descriptor = LocalDescriptor(descriptor);
    if owner.is_null() || dacl.is_null() {
        bail!("private key ACL is missing an owner or DACL");
    }
    if unsafe { EqualSid(owner, current_sid) } == 0 {
        bail!("private key owner is not the current user");
    }

    let mut control = 0u16;
    let mut revision = 0u32;
    if unsafe { GetSecurityDescriptorControl(descriptor.0, &mut control, &mut revision) } == 0 {
        bail!(
            "inspect private key security descriptor: {}",
            std::io::Error::last_os_error()
        );
    }
    if control & SE_DACL_PRESENT == 0 || control & SE_DACL_PROTECTED == 0 {
        bail!("private key DACL is not protected");
    }

    let acl = unsafe { &*dacl };
    ensure!(acl.AceCount == 1, "private key DACL is not owner-only");
    let mut ace_pointer: *mut c_void = ptr::null_mut();
    if unsafe { GetAce(dacl, 0, &mut ace_pointer) } == 0 {
        bail!(
            "read private key DACL access entry: {}",
            std::io::Error::last_os_error()
        );
    }
    ensure!(!ace_pointer.is_null(), "private key DACL entry is missing");
    let ace = unsafe { &*(ace_pointer as *const ACCESS_ALLOWED_ACE) };
    ensure!(
        ace.Header.AceType == ACCESS_ALLOWED_ACE_TYPE as u8
            && ace.Header.AceFlags == 0
            && (ace.Header.AceSize as usize) >= size_of::<ACCESS_ALLOWED_ACE>(),
        "private key DACL is not owner-only"
    );
    let ace_sid = ptr::addr_of!(ace.SidStart) as *mut c_void;
    ensure!(
        unsafe { EqualSid(ace_sid, current_sid) } != 0,
        "private key DACL is not owner-only"
    );
    Ok(())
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
        let dir = tempfile::tempdir().unwrap();
        let path = dir.path().join("pigeons_ed25519");
        let private = "feinwktkfeinwktkfeinwktkfeinwktkfeinwktkfeinwktkfeiy";
        #[cfg(unix)]
        {
            std::fs::write(&path, private).unwrap();
            use std::os::unix::fs::PermissionsExt;
            std::fs::set_permissions(&path, std::fs::Permissions::from_mode(0o600)).unwrap();
        }
        #[cfg(windows)]
        {
            let sid = current_user_sid_for_test();
            write_test_key_with_sddl(&path, private, &format!("O:{sid}D:P(A;;FA;;;{sid})"));
        }
        let expected = EndpointId::from_str(
            "197f6b23e16c8532c6abc838facd5ea789be0c76b2920334039bfa8b3d368d61",
        )
        .unwrap();
        assert_eq!(
            read_secret(dir.path(), expected).unwrap().public(),
            expected
        );
        assert!(read_secret(dir.path(), SecretKey::generate().public()).is_err());
    }

    #[cfg(windows)]
    fn current_user_sid_for_test() -> String {
        use std::mem::size_of;
        use std::ptr;
        use windows_sys::Win32::Foundation::{CloseHandle, HANDLE, HLOCAL, LocalFree};
        use windows_sys::Win32::Security::Authorization::ConvertSidToStringSidW;
        use windows_sys::Win32::Security::{
            GetTokenInformation, TOKEN_QUERY, TOKEN_USER, TokenUser,
        };
        use windows_sys::Win32::System::Threading::{GetCurrentProcess, OpenProcessToken};
        use windows_sys::core::PWSTR;

        unsafe {
            let mut token: HANDLE = ptr::null_mut();
            assert_ne!(
                OpenProcessToken(GetCurrentProcess(), TOKEN_QUERY, &mut token),
                0
            );
            let mut size = 0u32;
            GetTokenInformation(token, TokenUser, ptr::null_mut(), 0, &mut size);
            assert_ne!(size, 0);
            let mut user = vec![0usize; (size as usize).div_ceil(size_of::<usize>())];
            let mut returned = 0u32;
            assert_ne!(
                GetTokenInformation(
                    token,
                    TokenUser,
                    user.as_mut_ptr().cast(),
                    size,
                    &mut returned
                ),
                0
            );
            CloseHandle(token);
            let sid = (*(user.as_ptr() as *const TOKEN_USER)).User.Sid;
            let mut text: PWSTR = ptr::null_mut();
            assert_ne!(ConvertSidToStringSidW(sid, &mut text), 0);
            let mut length = 0usize;
            while *text.add(length) != 0 {
                length += 1;
            }
            let result = String::from_utf16_lossy(std::slice::from_raw_parts(text, length));
            LocalFree(text as HLOCAL);
            result
        }
    }

    #[cfg(windows)]
    fn write_test_key_with_sddl(path: &std::path::Path, text: &str, sddl: &str) {
        use std::io::Write;
        use std::mem::size_of;
        use std::os::windows::ffi::OsStrExt;
        use std::os::windows::io::FromRawHandle;
        use std::ptr;
        use windows_sys::Win32::Foundation::{
            GENERIC_WRITE, HLOCAL, INVALID_HANDLE_VALUE, LocalFree,
        };
        use windows_sys::Win32::Security::Authorization::ConvertStringSecurityDescriptorToSecurityDescriptorW;
        use windows_sys::Win32::Security::{PSECURITY_DESCRIPTOR, SECURITY_ATTRIBUTES};
        use windows_sys::Win32::Storage::FileSystem::{
            CREATE_NEW, CreateFileW, FILE_ATTRIBUTE_NORMAL,
        };

        let wide_sddl: Vec<u16> = sddl.encode_utf16().chain(std::iter::once(0)).collect();
        let mut descriptor: PSECURITY_DESCRIPTOR = ptr::null_mut();
        assert_ne!(
            unsafe {
                ConvertStringSecurityDescriptorToSecurityDescriptorW(
                    wide_sddl.as_ptr(),
                    1,
                    &mut descriptor,
                    ptr::null_mut(),
                )
            },
            0
        );
        let attributes = SECURITY_ATTRIBUTES {
            nLength: size_of::<SECURITY_ATTRIBUTES>() as u32,
            lpSecurityDescriptor: descriptor,
            bInheritHandle: 0,
        };
        let wide_path: Vec<u16> = path
            .as_os_str()
            .encode_wide()
            .chain(std::iter::once(0))
            .collect();
        let handle = unsafe {
            CreateFileW(
                wide_path.as_ptr(),
                GENERIC_WRITE,
                0,
                &attributes,
                CREATE_NEW,
                FILE_ATTRIBUTE_NORMAL,
                ptr::null_mut(),
            )
        };
        assert_ne!(handle, INVALID_HANDLE_VALUE);
        assert!(!handle.is_null());
        unsafe {
            LocalFree(descriptor as HLOCAL);
        }
        let mut file =
            unsafe { std::fs::File::from_raw_handle(handle as std::os::windows::io::RawHandle) };
        file.write_all(text.as_bytes()).unwrap();
        file.sync_all().unwrap();
        drop(file);
    }

    #[cfg(windows)]
    #[test]
    fn rejects_permissive_private_key_acl() {
        use std::str::FromStr;

        let dir = tempfile::tempdir().unwrap();
        let path = dir.path().join("pigeons_ed25519");
        let sid = current_user_sid_for_test();
        write_test_key_with_sddl(
            &path,
            "feinwktkfeinwktkfeinwktkfeinwktkfeinwktkfeinwktkfeiy",
            &format!("O:{sid}D:P(A;;FA;;;{sid})(A;;FA;;;WD)"),
        );
        let expected = EndpointId::from_str(
            "197f6b23e16c8532c6abc838facd5ea789be0c76b2920334039bfa8b3d368d61",
        )
        .unwrap();
        let error = read_secret(dir.path(), expected).unwrap_err();
        assert!(format!("{error:#}").contains("DACL"));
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
