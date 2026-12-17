#!/usr/bin/env python3
import pathlib
import re


workflow = pathlib.Path(".github/workflows/release-candidate.yaml").read_text()
native = pathlib.Path(".github/workflows/native-release-assets.yml").read_text()
windows_pigeons = pathlib.Path("deploy/agent/build-pigeons-windows.ps1").read_text()
combined = workflow + native

expected_header = """name: Go release candidate archives

on:
  workflow_dispatch:
    inputs:
      release_tag:
        description: 'Only v0.3.26 omits Windows; blank builds all platforms'
        type: string
        required: false
        default: ''

permissions:
  contents: read
"""
if not workflow.startswith(expected_header):
    raise SystemExit("release candidate workflow must remain manual with read-only contents permission")

for forbidden in (
    "inputs:",
    "pull_request:",
    "push:",
    "schedule:",
    "workflow_call:",
    "id-token:",
    "packages:",
    "cloudbuild",
    "google-github-actions",
):
    if forbidden in workflow.removeprefix(expected_header):
        raise SystemExit(f"release candidate workflow contains forbidden capability: {forbidden}")

if not native.startswith("name: Native release assets\n\non:\n  workflow_call:\n    inputs:\n      unix_only:\n        type: boolean\n        required: false\n        default: false\n\npermissions:\n  contents: read\n"):
    raise SystemExit("native release workflow must be reusable with read-only contents permission")

uses = re.findall(r"^\s*-?\s*uses:\s*([^\s]+)$", combined, re.MULTILINE)
allowed_local = "./.github/workflows/native-release-assets.yml"
if not uses or any(
    action != allowed_local and re.fullmatch(r"[^@]+@[0-9a-f]{40}", action) is None
    for action in uses
):
    raise SystemExit("every external release candidate action must use a full commit pin")
if workflow.count(f"uses: {allowed_local}") != 1:
    raise SystemExit("release candidate must call the local native build exactly once")
if native.count("-buildvcs=false") != 3:
    raise SystemExit("every native Go release build must disable ref-dependent VCS stamping")
if windows_pigeons.count("-C link-arg=/Brepro") != 2:
    raise SystemExit("Windows pigeons builds must disable PE timestamp stamping")
if windows_pigeons.count("cargo test --locked") != 1:
    raise SystemExit("Windows Ternal bridge tests must remain mandatory under cargo test")
if windows_pigeons.count("cargo nextest run") != 1:
    raise SystemExit("Windows upstream tests must run under cargo-nextest")
if windows_pigeons.index("cargo test --locked") > windows_pigeons.index("cargo build --locked --release"):
    raise SystemExit("Windows bridge tests must run before the release binary is built")
if windows_pigeons.index("cargo nextest run") > windows_pigeons.index("cargo build --locked --release"):
    raise SystemExit("Windows upstream tests must run before the release binary is built")
for required in (
    "cargo build --locked --release",
    "Assert-Sha256 $archive $config.PIGEONS_SOURCE_SHA256",
    "Assert-Sha256 (Join-Path $sourceDirectory 'Cargo.lock') $config.PIGEONS_CARGO_LOCK_SHA256",
    "cargo-nextest-$version-$TargetTriple.zip",
    "cargo nextest run",
    "--config-file (Join-Path $sourceDirectory '.github/nextest.toml')",
    "--profile windows-ci",
    "--workspace --all-features --lib --bins --tests --examples --target $targetTriple",
    "f4764e4f58c297b917364922b998c70b521a2fda271b0a7d141654a9800817d6",
    "1e02ee45c8176b03b5dda6b355bf226060073b1d12b86f3f45b98c5b4e8a3a06",
    "$nextestExit = $LASTEXITCODE",
    "if ($nextestExit -ne 0) { exit $nextestExit }",
):
    if required not in windows_pigeons:
        raise SystemExit(f"Windows build integrity guard is missing: {required}")
if "cargo test --locked" not in pathlib.Path("deploy/agent/build-pigeons-native.sh").read_text():
    raise SystemExit("Linux/macOS upstream tests must remain mandatory")
if "full Windows OpenSSH/relay runtime qualification is deferred" not in pathlib.Path("deploy/cli/package-windows.ps1").read_text():
    raise SystemExit("Windows bundles must disclose deferred end-to-end qualification")

qualification = "          sh deploy/release/qualify-native-archives.sh \"$@\""
steps = re.split(r"(?m)^      - name: ", native)
timer_test = "go test -count=1 -timeout=30s ./scripts/archive-timer-src"
timers = [step for step in steps if timer_test in step]
if len(timers) != 1 or "if: startsWith(matrix.platform, 'macos-')" not in timers[0]:
    raise SystemExit("both macOS native runners must test the qualification timer")
if "continue-on-error:" in timers[0] or "|| true" in timers[0] or "brew install coreutils" in native:
    raise SystemExit("macOS qualification timer checks must not be bypassed or require Homebrew")
if native.index(timer_test) > native.index(qualification):
    raise SystemExit("macOS timer must be tested before native archive qualification")
if native.index(timer_test) < native.index('cmp "$RUNNER_TEMP/first-${{ matrix.archive }}" "dist/${{ matrix.archive }}"'):
    raise SystemExit("the qualification timer must be tested after native archive packaging")
qualified = [step for step in steps if qualification in step]
if len(qualified) != 1 or "if: matrix.family == 'unix'" not in qualified[0]:
    raise SystemExit("Linux/macOS actual native archives must pass the shared functional qualifier")
if "continue-on-error:" in qualified[0] or "|| true" in qualified[0]:
    raise SystemExit("native archive functional qualification must not be bypassed")
if native.index(qualification) > native.index("      - name: Upload CLI archive"):
    raise SystemExit("native archives must be qualified before upload")
for required in (
    'set -- "${{ matrix.platform }}" "dist/${{ matrix.archive }}"',
    'linux-*) set -- "$@" "dist/ternal-agent-${{ matrix.platform }}.tar.gz"',
    'transport-identity --key-dir "/probe/$bundle-keys"',
    'test "$first" = "$second"',
    'device-keygen /probe/device.key',
    'test "$(stat -c %a /probe/device.key)" = 600',
    'test "$key_status" = 1',
    'cmp /probe/device-before.key /probe/device.key',
    '--rm --network none',
    'timeout --kill-after=5s 120s docker run --name "$probe"',
):
    if required not in native:
        raise SystemExit(f"native archive runtime contract is missing: {required}")
ci = pathlib.Path(".github/workflows/ci.yaml").read_text()
if "          sh deploy/release/qualify-native-archives.test.sh" not in ci.splitlines():
    raise SystemExit("CI must run the native archive qualifier fixture tests")

archives = (
    "ternal-agent-linux-amd64.tar.gz",
    "ternal-agent-linux-arm64.tar.gz",
    "ternalctl-linux-amd64.tar.gz",
    "ternalctl-linux-arm64.tar.gz",
    "ternalctl-macos-amd64.tar.gz",
    "ternalctl-macos-arm64.tar.gz",
    "ternalctl-windows-amd64.zip",
    "ternalctl-windows-arm64.zip",
)
for archive in archives:
    minimum = 1 if archive.startswith("ternal-agent-") else 2
    if combined.count(archive) < minimum:
        raise SystemExit(f"release candidate inventory is not bound end-to-end: {archive}")

if "pattern:" in workflow or "merge-multiple:" in workflow:
    raise SystemExit("release candidate downloads must bind each expected artifact by exact name")
if 'glob("ternal-*"' in workflow or "sha256sum ternal-*" in workflow:
    raise SystemExit("release candidate provenance must not use a partial artifact-name glob")
for artifact in (archive.removesuffix(".tar.gz").removesuffix(".zip") for archive in archives):
    if f"name: {artifact}\n          path: candidate" not in workflow:
        raise SystemExit(f"release candidate download is not bound by exact artifact name: {artifact}")

for required in (
    'test "$GITHUB_REF" = refs/heads/main',
    "test \"$(git rev-parse HEAD)\" = \"$GITHUB_SHA\"",
    "cmp \"$RUNNER_TEMP/first-${{ matrix.archive }}\" \"dist/${{ matrix.archive }}\"",
    "Windows archive is not reproducible",
    '"source_commit": os.environ["GITHUB_SHA"]',
    '"pigeons_repository": build["PIGEONS_REPOSITORY"]',
    '"pigeons_cargo_lock_sha256": build["PIGEONS_CARGO_LOCK_SHA256"]',
    "archive_paths = sorted(path for path in candidate.iterdir() if path.is_file())",
    "candidate-sha256.txt",
    'name: ternal-agent-${{ matrix.platform }}',
    'path: dist/ternal-agent-${{ matrix.platform }}.tar.gz',
):
    if required not in combined:
        raise SystemExit(f"release candidate identity or reproducibility guard is missing: {required}")

print("GitHub Actions release candidate workflow contract passed")
