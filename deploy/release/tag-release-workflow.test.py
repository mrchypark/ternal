#!/usr/bin/env python3
import pathlib
import re
import sys


workflow = pathlib.Path(".github/workflows/release.yml").read_text()
args = sys.argv[1:]
if args == ["--failure-fixture"]:
    workflow = workflow.replace(
        '(cd "$(dirname "$chart")" && sha256sum "$(basename "$chart")") > helm-chart-sha256.txt',
        'sha256sum "$chart" > helm-chart-sha256.txt',
    ).replace(
        "if recorded_chart != [chart_digest, chart.name]:",
        'if recorded_chart != [chart_digest, f"dist/release/{chart.name}"]:',
    )
elif args == ["--publish-rebuild-fixture"]:
    workflow = workflow.replace(
        "cp staged/candidate/*.tar.gz staged/candidate/*.zip release/",
        "cp staged/native/* release/",
    )
elif args not in ([], ["--valid-fixture"]):
    raise SystemExit(
        "usage: tag-release-workflow.test.py "
        "[--failure-fixture|--valid-fixture|--publish-rebuild-fixture]"
    )

if not workflow.startswith('name: Tag release\n\non:\n  push:\n    tags: ["v*"]\n'):
    raise SystemExit("tag release workflow must only start from a v* tag push")

for forbidden in ("workflow_dispatch:", "pull_request:", "schedule:", "workflow_call:", "cloudbuild", "google-github-actions"):
    if forbidden in workflow:
        raise SystemExit(f"tag release workflow contains forbidden trigger or backend: {forbidden}")

uses = re.findall(r"^\s*-?\s*uses:\s*([^\s]+)", workflow, re.MULTILINE)
allowed_local = "./.github/workflows/native-release-assets.yml"
if not uses or any(
    action != allowed_local and re.fullmatch(r"[^@]+@[0-9a-f]{40}", action) is None
    for action in uses
):
    raise SystemExit("every external tag release action must use a full commit pin")
if workflow.count(f"uses: {allowed_local}") != 0:
    raise SystemExit("tag release must publish the qualified candidate instead of rebuilding native assets")
if "staged/native" in workflow:
    raise SystemExit("tag release must not stage archives rebuilt from the tag")

ci = pathlib.Path(".github/workflows/ci.yaml").read_text()


def ci_job(name):
    match = re.search(
        rf"(?ms)^  {re.escape(name)}:\n(.*?)(?=^  [a-zA-Z0-9_-]+:\n|\Z)",
        ci,
    )
    if match is None:
        raise SystemExit(f"CI job is missing: {name}")
    return match.group(1)


if "continue-on-error:" in ci:
    raise SystemExit("CI gates must not be optional")
uses = re.findall(r"^\s*-?\s*uses:\s*([^\s]+)", ci, re.MULTILINE)
if not uses or any(re.fullmatch(r"[^@]+@[0-9a-f]{40}", action) is None for action in uses):
    raise SystemExit("every CI action must use a full commit pin")

ci_jobs = (
    "guard",
    "build-contracts",
    "go-test",
    "go-build",
    "scratch-init",
    "object-store-contract",
    "local-admission",
    "test",
)
job_sources = {name: ci_job(name) for name in ci_jobs}
for name in ci_jobs[:-1]:
    if name != "guard" and not re.search(r"(?m)^    needs: guard$", job_sources[name]):
        raise SystemExit(f"CI job {name} must fan out only after the fast guard passes")
    if re.search(r"(?m)^    (?:if|continue-on-error):", job_sources[name]):
        raise SystemExit(f"CI job {name} must be mandatory and dependency-driven")

guard = job_sources["guard"]
if re.search(r"(?m)^    needs:", guard) or "uses: actions/setup-go@" in guard:
    raise SystemExit("CI guard must stay the fast Go-free root of the dependency graph")
for required in (
    "./scripts/check-public-config.sh",
    "sh scripts/check-public-config.test.sh",
    "./frontend/build.sh",
    "git diff --exit-code -- internal/web/static",
    "python3 deploy/release/release-candidate-workflow.test.py",
    "python3 deploy/release/tag-release-workflow.test.py",
    "sh deploy/release/verify-candidate-capsule.test.sh",
):
    if required not in guard:
        raise SystemExit(f"CI guard lost a fast mandatory gate: {required}")

go_test = job_sources["go-test"]
for required in (
    "go vet ./...",
    'test -z "$(gofmt -l cmd internal)"',
    "\"$(go env GOPATH)/bin/actionlint\" -shellcheck '' -pyflakes ''",
    "python3 deploy/security/render_trustguard_test.py",
    "sh deploy/security/managed-trustguard.test.sh",
    "sh deploy/security/managed-controller.test.sh",
    "go test -race -count=1 -timeout=10m ./...",
):
    if required not in go_test:
        raise SystemExit(f"CI Go test/lint job lost a mandatory gate: {required}")
for required in (
    "https://get.helm.sh/helm-v4.2.3-linux-amd64.tar.gz",
    "e9b88b4ee95b18c706839c28d3a0220e5bc470e9cd9262410c90793c45ff8b7c",
    "https://github.com/mikefarah/yq/releases/download/v4.53.3/yq_linux_amd64",
    "fa52a4e758c63d38299163fbdd1edfb4c4963247918bf9c1c5d31d84789eded4",
):
    if required not in go_test:
        raise SystemExit(f"CI Go test/lint pinned tool is missing: {required}")
if "go build " in go_test or "docker build" in go_test:
    raise SystemExit("CI race tests must run independently of builds and Docker probes")

contracts = job_sources["build-contracts"]
for required in (
    "go build -trimpath -o dist/bin/ternal-api ./cmd/ternal-api",
    "go build -trimpath -o dist/bin/ternalctl ./cmd/ternalctl",
    "go build -trimpath -o dist/bin/ternal-agent ./cmd/ternal-agent",
    "sh deploy/agent/build-pigeons-native.test.sh",
    "sh deploy/agent/package-linux-amd64.test.sh",
    "sh deploy/cli/package-linux-amd64.test.sh",
    "sh deploy/e2e/kiri-oidc-e2e-20261204/client-flow.test.sh",
    "sh deploy/e2e/object-store-contract.test.sh",
    "sh deploy/backup/local-backup.test.sh",
    "sh deploy/backup/local-backup-restore.test.sh",
    "sh deploy/k8s-secret-helpers.test.sh",
    "sh deploy/e2e/local-go-smoke.sh",
    "sh deploy/pigeons-smoke/transport-matrix.test.sh",
    "sh deploy/release/qualify-native-archives.test.sh",
    "sh deploy/vind/helm-render-check.sh",
):
    if required not in contracts:
        raise SystemExit(f"CI build/contract job lost a mandatory gate: {required}")
if contracts.index("go build -trimpath -o dist/bin/ternalctl ./cmd/ternalctl") > contracts.index("sh deploy/cli/package-linux-amd64.test.sh"):
    raise SystemExit("CI packaging contract must build its real CLI input before testing it")

build = job_sources["go-build"]
if "fail-fast: true" not in build or "target: [linux-amd64, linux-arm64]" not in build:
    raise SystemExit("CI Go cross-build matrix must run both Linux targets in parallel with fail-fast")
for required in (
    'CGO_ENABLED=0 GOOS=linux GOARCH="$arch" go build -trimpath -o "dist/bin/ternal-api-linux-$arch" ./cmd/ternal-api',
    'CGO_ENABLED=0 GOOS=linux GOARCH="$arch" go build -trimpath -o "dist/bin/ternal-anchor-linux-$arch" ./cmd/ternal-anchor',
):
    if required not in build:
        raise SystemExit(f"CI Go build matrix lost a mandatory build: {required}")

local_source = job_sources["local-admission"]
if re.search(r"(?m)^    (?:if|continue-on-error):", local_source) or "secrets." in local_source:
    raise SystemExit("CI Local admission must run without optional gates or secrets")
for required in (
    "runs-on: ubuntu-24.04",
    "timeout-minutes: 20",
    "uses: actions/checkout@9c091bb21b7c1c1d1991bb908d89e4e9dddfe3e0",
    "persist-credentials: false",
    "command -v docker",
    "command -v python3",
    "command -v timeout",
    "https://get.helm.sh/helm-v4.2.3-linux-amd64.tar.gz",
    "e9b88b4ee95b18c706839c28d3a0220e5bc470e9cd9262410c90793c45ff8b7c",
    "https://github.com/mikefarah/yq/releases/download/v4.53.3/yq_linux_amd64",
    "fa52a4e758c63d38299163fbdd1edfb4c4963247918bf9c1c5d31d84789eded4",
):
    if required not in local_source:
        raise SystemExit(f"independent CI Local admission prerequisite is missing: {required}")

for name, source in (("CI", local_source), ("tag release", workflow)):
    for required in (
        "https://github.com/kubernetes-sigs/kind/releases/download/v0.31.0/kind-linux-amd64",
        "eb244cbafcc157dff60cf68693c14c9a75c4e6e6fedaf9cd71c58117cb93e3fa",
        "https://dl.k8s.io/release/v1.34.0/bin/linux/amd64/kubectl",
        "cfda68cba5848bc3b6c6135ae2f20ba2c78de20059f68789c090166d6abc3e2c",
    ):
        if required not in source:
            raise SystemExit(f"{name} Local admission tool pin is missing: {required}")
    call = "          sh deploy/security/local-admission-check.sh"
    if source.splitlines().count(call) != 1:
        raise SystemExit(f"{name} must run actual Local admission exactly once without a shell skip")
    step = next(part for part in re.split(r"(?m)^      - name: ", source) if call in part)
    if re.search(r"(?m)^\s*(?:if|continue-on-error):", step):
        raise SystemExit(f"{name} Local admission must not be optional")
    if "          sh deploy/security/local-admission-check.test.sh" not in step:
        raise SystemExit(f"{name} Local admission wrapper regression must run before the gate")
    if "        id: local_admission" not in step:
        raise SystemExit(f"{name} Local admission must expose its safe diagnostic output")
    uploads = [part for part in re.split(r"(?m)^      - name: ", source) if "          name: local-admission-" in part]
    if len(uploads) != 1:
        raise SystemExit(f"{name} must preserve one sanitized Local admission failure artifact")
    for required in (
        "if: ${{ always() && steps.local_admission.outcome != 'success' && steps.local_admission.outputs.diagnostics_path != '' }}",
        "uses: actions/upload-artifact@ea165f8d65b6e75b540449e92b4886f43607fa02",
        "path: ${{ steps.local_admission.outputs.diagnostics_path }}",
        "if-no-files-found: error",
        "retention-days: 7",
    ):
        if required not in uploads[0]:
            raise SystemExit(f"{name} sanitized Local diagnostic upload contract is missing: {required}")

aggregate = job_sources["test"]
if "sh deploy/security/local-admission-check.sh" in aggregate:
    raise SystemExit("CI test aggregator must not serialize Local admission")
if "if: ${{ always() }}" not in aggregate:
    raise SystemExit("CI test aggregator must run even when a dependency failed")
required_needs = set(ci_jobs[:-1])
needed = set(re.findall(r"(?m)^      - ([a-zA-Z0-9_-]+)$", aggregate))
if needed != required_needs:
    raise SystemExit(f"CI test aggregator dependency mismatch: {sorted(needed)}")
if (
    "toJSON(needs)" not in aggregate
    or 'all(.[]; .result == "success")' not in aggregate
    or f"length == {len(required_needs)}" not in aggregate
):
    raise SystemExit("CI test aggregator must require success from every dependency")

scratch = job_sources["scratch-init"]
if "uses: actions/setup-go@" in scratch:
    raise SystemExit("CI scratch image job must not restore the host Go cache")
if "docker/build-push-action" in scratch or "cache-to: type=gha" in scratch:
    raise SystemExit("CI scratch must use the production Dockerfile directly without cache-upload overhead")
for required in (
    'docker build --tag "$image" --label "ternal.probe.owner=$owner" .',
    "for command in local-preflight local-restore; do",
    'timeout --kill-after=5s 60s docker run --name "$name"',
    '--label "ternal.probe.owner=$owner" --rm --network none --read-only --cap-drop=ALL',
    'test "$status" -eq 1',
    "ternal-api: local-preflight requires TERNAL_DATA_LOCAL=1",
):
    if required not in scratch:
        raise SystemExit(f"CI scratch command probe is missing: {required}")
absence = next(part for part in re.split(r"(?m)^      - name: ", scratch) if "Verify scratch probe image is absent" in part)
if 'test -z "$ids"' not in absence:
    raise SystemExit("CI scratch probe must reject a pre-existing image before building")
build_step = next(part for part in re.split(r"(?m)^      - name: ", scratch) if "Build scratch probe image" in part)
if "        if:" in build_step or "continue-on-error:" in build_step:
    raise SystemExit("CI scratch image build must not be optional")
probe = next(part for part in re.split(r"(?m)^      - name: ", scratch) if "Verify scratch init command dispatch" in part)
if re.search(r"(?m)^        (?:if|continue-on-error):", probe):
    raise SystemExit("CI scratch command probe must not be optional")
if 'test -n "$ids"' not in probe or 'test "$label" = "$owner"' not in probe:
    raise SystemExit("CI scratch probe must verify the built image and its owner label")
if not (
    scratch.index("Verify scratch probe image is absent")
    < scratch.index("Build scratch probe image")
    < scratch.index("Verify scratch init command dispatch")
):
    raise SystemExit("CI scratch image absence, build, and probe order changed")
cleanup = next(part for part in re.split(r"(?m)^      - name: ", scratch) if "Verify scratch probe cleanup" in part)
if "        if: ${{ always() }}" not in cleanup:
    raise SystemExit("CI scratch cleanup must run even after a failed or cancelled build")
for required in (
    'dc ps -aq --filter "name=^/$name$"',
    'dc inspect --format',
    'dc rm --force "$name"',
    'dc image rm "$image"',
    '[ -z "$ids" ]',
    'test "$failed" -eq 0',
):
    if required not in cleanup:
        raise SystemExit(f"CI scratch cleanup contract is missing: {required}")

provider = job_sources["object-store-contract"]
if "fail-fast: true" not in provider or "max-parallel" in provider or "provider: [s3, gcs, azure]" not in provider:
    raise SystemExit("CI provider contracts must run in parallel with matrix fail-fast")
for required in (
    "name: Verify provider resources were removed",
    "if: ${{ always() }}",
    "name: Preserve sanitized provider diagnostics",
    "if: ${{ always() && steps.provider_contract.outputs.diagnostics_path != '' }}",
):
    if required not in provider:
        raise SystemExit(f"CI provider cleanup or diagnostics lost: {required}")

for required in (
    "IMAGE_NAME: ghcr.io/mrchypark/ternal",
    "actions: read",
    "packages: write",
    "id-token: write",
    "platforms: linux/amd64,linux/arm64",
    "${{ env.IMAGE_NAME }}:${{ github.ref_name }}",
    "${{ env.IMAGE_NAME }}:sha-${{ github.sha }}",
    "helm package deploy/helm/ternal",
    'chart="dist/release/ternal-$version.tgz"',
    '(cd "$(dirname "$chart")" && sha256sum "$(basename "$chart")") > helm-chart-sha256.txt',
    "helm-chart-sha256.txt",
    "--fail-on high",
    "-e DOCKER_CONFIG=/auth",
    '-v "$HOME/.docker/config.json:/auth/config.json:ro"',
    "sbom-amd64.spdx.json",
    "sbom-arm64.spdx.json",
    "cosign sign --yes",
    "cosign verify",
    "docker buildx imagetools create",
    "contents: write",
    "needs:\n      - release",
    "--workflow release-candidate.yaml",
    "name: ternal-go-candidate-",
    "deploy/release/verify-candidate-capsule.sh",
    "cp staged/candidate/*.tar.gz staged/candidate/*.zip release/",
    '"candidate_run_id": os.environ["CANDIDATE_RUN_ID"]',
    "release-provenance.json",
    '"pigeons_repository": build["PIGEONS_REPOSITORY"]',
    '"pigeons_cargo_lock_sha256": build["PIGEONS_CARGO_LOCK_SHA256"]',
    "release-sha256.txt",
    "deploy/security/render_trustguard_test.py",
    "dist/release/ternal-trustguard.py",
    "ternal-trustguard.py",
    'gh release create "$GITHUB_REF_NAME" release/*',
    'gh release edit "$GITHUB_REF_NAME" --draft=false',
    "ternalctl-windows-arm64.zip",
    "ternal-agent-linux-amd64.tar.gz",
    "ternal-agent-linux-arm64.tar.gz",
):
    if required not in workflow:
        raise SystemExit(f"tag release security contract is missing: {required}")

release_tag = "${{ env.IMAGE_NAME }}:${{ github.ref_name }}"
if workflow.index(release_tag) < workflow.index("cosign verify"):
    raise SystemExit("release tag must be promoted only after scan and sign gates pass")

if workflow.count("-e DOCKER_CONFIG=/auth") != 2:
    raise SystemExit("both private-registry scanners must use the mounted Docker auth directory")
if "/root/.docker/config.json" in workflow:
    raise SystemExit("scanner authentication must not assume the container runs as root")
if re.search(r"(?:tar -tzf|unzip -Z1).*\| grep -Eq", workflow):
    raise SystemExit("archive inventory checks must consume the full pipe under pipefail")
if 'f"dist/release/{chart.name}"' in workflow:
    raise SystemExit("published Helm checksum must use the downloadable asset basename")

inventories = re.findall(r"expected='(.*?)'\n\s+actual=", workflow, re.DOTALL)
if len(inventories) != 2:
    raise SystemExit("tag release must verify both staged and published asset inventories")
for inventory in inventories:
    names = [line.strip() for line in inventory.splitlines()]
    normalized = [re.sub(r"^ternal-.*\.tgz$", "ternal-0.tgz", name) for name in names]
    if normalized != sorted(normalized):
        raise SystemExit("tag release expected asset inventory must be lexically sorted")

print("GitHub Actions tag release workflow contract passed")
