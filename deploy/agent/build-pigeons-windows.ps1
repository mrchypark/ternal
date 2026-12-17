$ErrorActionPreference = 'Stop'
Set-StrictMode -Version Latest

function Get-NativeWindowsPlatform {
    if (-not [System.Runtime.InteropServices.RuntimeInformation]::IsOSPlatform([System.Runtime.InteropServices.OSPlatform]::Windows)) { throw 'pigeons Windows build requires Windows' }
    $osArchitecture = [System.Runtime.InteropServices.RuntimeInformation]::OSArchitecture
    $processArchitecture = [System.Runtime.InteropServices.RuntimeInformation]::ProcessArchitecture
    if ($osArchitecture -ne $processArchitecture) { throw "pigeons Windows build requires a native process (OS: $osArchitecture, process: $processArchitecture)" }
    switch ($processArchitecture.ToString()) { 'X64' { 'amd64' } 'Arm64' { 'arm64' } default { throw "unsupported native Windows architecture: $processArchitecture" } }
}
function Get-WindowsRustTarget([string] $Platform) {
    switch ($Platform) {
        'amd64' { return 'x86_64-pc-windows-msvc' }
        'arm64' { return 'aarch64-pc-windows-msvc' }
        default { throw "unsupported native Windows platform: $Platform" }
    }
}
function Install-PinnedCargoNextest([string] $WorkRoot, [string] $TargetTriple) {
    $version = '0.9.103'
    switch ($TargetTriple) {
        'x86_64-pc-windows-msvc' { $sha256 = 'f4764e4f58c297b917364922b998c70b521a2fda271b0a7d141654a9800817d6' }
        'aarch64-pc-windows-msvc' { $sha256 = '1e02ee45c8176b03b5dda6b355bf226060073b1d12b86f3f45b98c5b4e8a3a06' }
        default { throw "unsupported cargo-nextest target: $TargetTriple" }
    }
    $asset = "cargo-nextest-$version-$TargetTriple.zip"
    $archive = Join-Path $WorkRoot $asset
    $extract = Join-Path $WorkRoot "cargo-nextest-$TargetTriple"
    $bin = Join-Path $WorkRoot "cargo-nextest-$TargetTriple-bin"
    New-Item -ItemType Directory -Path $extract -Force | Out-Null
    New-Item -ItemType Directory -Path $bin -Force | Out-Null
    Invoke-WebRequest -Uri "https://github.com/nextest-rs/nextest/releases/download/cargo-nextest-$version/$asset" -OutFile $archive -MaximumRedirection 5
    Assert-Sha256 $archive $sha256
    Expand-Archive -LiteralPath $archive -DestinationPath $extract -Force
    $binaries = @(Get-ChildItem -LiteralPath $extract -Recurse -File -Filter 'cargo-nextest.exe')
    if ($binaries.Count -ne 1) { throw "expected exactly one cargo-nextest.exe in $asset" }
    Copy-Item -LiteralPath $binaries[0].FullName -Destination (Join-Path $bin 'cargo-nextest.exe')
    $bin
}
function Read-PigeonsBuildConfig([string] $Path) {
    $values = @{}
    foreach ($line in [System.IO.File]::ReadAllLines($Path)) {
        $trimmed = $line.Trim(); if ($trimmed.Length -eq 0 -or $trimmed.StartsWith('#')) { continue }
        if ($trimmed -notmatch '^(?<name>[A-Z][A-Z0-9_]*)=(?<value>[^\r\n]*)$') { throw "invalid build config line: $line" }
        if ($values.ContainsKey($Matches.name)) { throw "duplicate build config key: $($Matches.name)" }; $values[$Matches.name] = $Matches.value
    }
    foreach ($name in @('PIGEONS_REPOSITORY', 'PIGEONS_VERSION', 'PIGEONS_COMMIT', 'PIGEONS_SOURCE_SHA256', 'PIGEONS_CARGO_LOCK_SHA256')) { if (-not $values.ContainsKey($name) -or [string]::IsNullOrWhiteSpace($values[$name])) { throw "missing build config key: $name" } }
    if ($values.PIGEONS_COMMIT -notmatch '^[0-9a-f]{40}$') { throw 'PIGEONS_COMMIT must be a full lowercase Git commit' }
    foreach ($name in @('PIGEONS_SOURCE_SHA256', 'PIGEONS_CARGO_LOCK_SHA256')) { if ($values[$name] -notmatch '^[0-9a-f]{64}$') { throw "$name must be a lowercase SHA-256 digest" } }
    $values
}
function Require-Command([string] $Name) { if (-not (Get-Command $Name -CommandType Application -ErrorAction SilentlyContinue)) { throw "missing required command: $Name" } }
function Assert-Sha256([string] $Path, [string] $Expected) { $actual = (Get-FileHash -LiteralPath $Path -Algorithm SHA256).Hash.ToLowerInvariant(); if ($actual -cne $Expected) { throw "SHA-256 mismatch for ${Path}: expected $Expected, got $actual" } }
function AbsolutePath([string] $Path) { if ([string]::IsNullOrWhiteSpace($Path)) { throw 'path must not be empty' }; if ([System.IO.Path]::IsPathRooted($Path)) { return [System.IO.Path]::GetFullPath($Path) }; [System.IO.Path]::GetFullPath((Join-Path (Get-Location).ProviderPath $Path)) }

$platform = Get-NativeWindowsPlatform
$targetTriple = Get-WindowsRustTarget $platform
$config = Read-PigeonsBuildConfig (Join-Path $PSScriptRoot 'pigeons-build.env')
Require-Command cargo; Require-Command rustc; Require-Command tar
$output = AbsolutePath $(if ([string]::IsNullOrWhiteSpace($env:TERNAL_TRANSPORT_OUTPUT)) { "dist/pigeons-windows-$platform.exe" } else { $env:TERNAL_TRANSPORT_OUTPUT })
$targetDirectory = AbsolutePath $(if ([string]::IsNullOrWhiteSpace($env:TERNAL_TRANSPORT_TARGET_DIR)) { "target/pigeons-windows-$platform" } else { $env:TERNAL_TRANSPORT_TARGET_DIR })
if ([System.IO.Path]::GetExtension($output) -cne '.exe') { throw "pigeons Windows output must use .exe: $output" }
$work = Join-Path ([System.IO.Path]::GetTempPath()) ('ternal pigeons build ' + [guid]::NewGuid().ToString('N'))
$archive = Join-Path $work 'pigeons.tar.gz'; $sourceDirectory = Join-Path $work "pigeons-$($config.PIGEONS_COMMIT)"
$repoRoot = [System.IO.Path]::GetFullPath((Join-Path $PSScriptRoot '../..'))
$nextestExit = 0
New-Item -ItemType Directory -Path $work | Out-Null
try {
    $ProgressPreference = 'SilentlyContinue'
    Invoke-WebRequest -Uri "https://codeload.github.com/$($config.PIGEONS_REPOSITORY)/tar.gz/$($config.PIGEONS_COMMIT)" -OutFile $archive -MaximumRedirection 5
    Assert-Sha256 $archive $config.PIGEONS_SOURCE_SHA256
    & tar -xzf $archive -C $work; if ($LASTEXITCODE -ne 0) { throw "tar failed to extract pinned pigeons source (exit $LASTEXITCODE)" }
    Assert-Sha256 (Join-Path $sourceDirectory 'Cargo.lock') $config.PIGEONS_CARGO_LOCK_SHA256
    New-Item -ItemType Directory -Path $targetDirectory -Force | Out-Null
    $previousTarget = $env:CARGO_TARGET_DIR; $previousRustFlags = $env:RUSTFLAGS
    $env:CARGO_TARGET_DIR = $targetDirectory
    $env:RUSTFLAGS = if ([string]::IsNullOrWhiteSpace($previousRustFlags)) { '-C link-arg=/Brepro' } else { "$previousRustFlags -C link-arg=/Brepro" }
    try {
        $pigeonsManifest = Join-Path $sourceDirectory 'Cargo.toml'
        & cargo fmt --all --manifest-path $pigeonsManifest -- --check; if ($LASTEXITCODE -ne 0) { throw 'pinned pigeons formatting check failed' }
        $nextestBin = Install-PinnedCargoNextest -WorkRoot $work -TargetTriple $targetTriple
        $previousPath = $env:PATH
        $env:PATH = "$nextestBin;$previousPath"
        try {
            $versionText = (& cargo nextest --version 2>&1 | Out-String).Trim()
            if ($LASTEXITCODE -ne 0) { $nextestExit = $LASTEXITCODE }
            elseif ($versionText -notmatch '^cargo-nextest 0\.9\.103(\s|$)') { throw "unexpected cargo-nextest version: $versionText" }
            else {
                Write-Output $versionText
                & cargo nextest run --config-file (Join-Path $sourceDirectory '.github/nextest.toml') --profile windows-ci --manifest-path $pigeonsManifest --locked --workspace --all-features --lib --bins --tests --examples --target $targetTriple
                $nextestExit = $LASTEXITCODE
            }
        } finally { $env:PATH = $previousPath }
        if ($nextestExit -eq 0) {
            $bridgeManifest = Join-Path $repoRoot 'transport/bridge/Cargo.toml'
            & cargo test --locked --manifest-path $bridgeManifest; if ($LASTEXITCODE -ne 0) { throw 'Ternal transport bridge tests failed' }
            & cargo build --locked --release --manifest-path $bridgeManifest; if ($LASTEXITCODE -ne 0) { throw 'cargo failed to build Ternal transport bridge' }
        }
    } finally { $env:RUSTFLAGS = $previousRustFlags; $env:CARGO_TARGET_DIR = $previousTarget }
    if ($nextestExit -eq 0) {
        $builtBinary = Join-Path $targetDirectory 'release/ternal-transport.exe'; if (-not (Test-Path -LiteralPath $builtBinary -PathType Leaf)) { throw "cargo did not produce expected Ternal transport binary: $builtBinary" }
        New-Item -ItemType Directory -Path (Split-Path -Parent $output) -Force | Out-Null; Copy-Item -LiteralPath $builtBinary -Destination $output -Force
        Write-Output ("built`t{0}`tpigeons={1}`tcommit={2}" -f $output, $config.PIGEONS_VERSION, $config.PIGEONS_COMMIT)
    }
} finally { Remove-Item -LiteralPath $work -Recurse -Force -ErrorAction SilentlyContinue }
if ($nextestExit -ne 0) { exit $nextestExit }
