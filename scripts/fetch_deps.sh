#!/usr/bin/env bash
set -euo pipefail

# Resolve repository root dynamically without hardcoding machine paths.
SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd -P)"
REPO_ROOT="${AICP_REPO_ROOT:-$(cd "${SCRIPT_DIR}/.." && pwd -P)}"
MANIFEST_PATH="${AICP_DEPS_MANIFEST:-${REPO_ROOT}/configs/deps_manifest.json}"

ONLY_FILTER=""
DOWNLOAD_ROOTFS="0"
DRY_RUN="0"
JSON_MODE="0"
MIRROR_PREFIX="${AICP_GITHUB_MIRROR:-}"
MIRROR_FIRST="${AICP_MIRROR_FIRST:-0}"

usage() {
  cat >&2 <<'EOF'
Usage: scripts/fetch_deps.sh [options]

Options:
  --only <ids>         Comma-separated dependency IDs to process (e.g. dxvk,wine,fex)
  --manifest <path>    Override path to deps_manifest.json
  --mirror <prefix>    Prepend a GitHub download mirror prefix (e.g. https://ghfast.top/)
  --mirror-first       Try mirror URLs before official URL
  --download-rootfs    Opt in to downloading the large FEX Linux SquashFS rootfs
  --dry-run            Validate manifest and show planned actions without downloading
  --json               Emit single-line structured JSON summary to stdout (logs stay on stderr)
  -h, --help           Show this help message
EOF
}

while [[ $# -gt 0 ]]; do
  case "$1" in
    --only)
      [[ $# -ge 2 ]] || { echo "[ERROR] --only requires an argument" >&2; exit 2; }
      ONLY_FILTER="$2"
      shift 2
      ;;
    --manifest)
      [[ $# -ge 2 ]] || { echo "[ERROR] --manifest requires a path" >&2; exit 2; }
      MANIFEST_PATH="$2"
      shift 2
      ;;
    --mirror)
      [[ $# -ge 2 ]] || { echo "[ERROR] --mirror requires a URL prefix" >&2; exit 2; }
      MIRROR_PREFIX="$2"
      shift 2
      ;;
    --mirror-first)
      MIRROR_FIRST="1"
      shift
      ;;
    --download-rootfs)
      DOWNLOAD_ROOTFS="1"
      shift
      ;;
    --dry-run)
      DRY_RUN="1"
      shift
      ;;
    --json)
      JSON_MODE="1"
      shift
      ;;
    -h|--help)
      usage
      exit 0
      ;;
    *)
      echo "[ERROR] Unknown option: $1" >&2
      usage
      exit 2
      ;;
  esac
done

for tool in python3 curl sha256sum; do
  if ! command -v "$tool" >/dev/null 2>&1; then
    echo "[ERROR] Required host tool not found in PATH: ${tool}" >&2
    exit 1
  fi
done

if [[ ! -f "$MANIFEST_PATH" ]]; then
  echo "[ERROR] Manifest file not found: ${MANIFEST_PATH}" >&2
  exit 1
fi

export AICP_FETCH_REPO_ROOT="$REPO_ROOT"
export AICP_FETCH_MANIFEST="$MANIFEST_PATH"
export AICP_FETCH_ONLY="$ONLY_FILTER"
export AICP_FETCH_ROOTFS="$DOWNLOAD_ROOTFS"
export AICP_FETCH_DRY_RUN="$DRY_RUN"
export AICP_FETCH_JSON="$JSON_MODE"
export AICP_FETCH_MIRROR_PREFIX="$MIRROR_PREFIX"
export AICP_FETCH_MIRROR_FIRST="$MIRROR_FIRST"

python3 - <<'PYEOF'
import hashlib
import json
import os
import pathlib
import shutil
import subprocess
import sys
import tarfile
import time


def log_info(msg: str) -> None:
    print(f"[INFO] {msg}", file=sys.stderr, flush=True)


def log_warn(msg: str) -> None:
    print(f"[WARN] {msg}", file=sys.stderr, flush=True)


def log_error(msg: str) -> None:
    print(f"[ERROR] {msg}", file=sys.stderr, flush=True)


def sha256_file(path: pathlib.Path) -> str:
    h = hashlib.sha256()
    with path.open("rb") as f:
        while True:
            chunk = f.read(65536)
            if not chunk:
                break
            h.update(chunk)
    return h.hexdigest()


def safe_resolve_rel(repo_root: pathlib.Path, rel: str) -> pathlib.Path:
    rel_clean = rel.strip().replace("\\", "/")
    if not rel_clean or os.path.isabs(rel_clean):
        raise ValueError(f"path must be relative: {rel!r}")
    candidate = (repo_root / rel_clean).resolve()
    root_resolved = repo_root.resolve()
    if candidate != root_resolved and root_resolved not in candidate.parents:
        raise ValueError(f"path escapes repo root: {rel!r}")
    return candidate


def build_candidate_urls(primary: str, mirrors: list[str], mirror_prefix: str, mirror_first: bool) -> list[str]:
    urls: list[str] = []
    prefixed: list[str] = []
    if mirror_prefix and primary.startswith("https://github.com/"):
        p = mirror_prefix.rstrip("/") + "/" + primary
        prefixed.append(p)
    all_mirrors = prefixed + [m for m in mirrors if m]
    if mirror_first:
        urls.extend(all_mirrors)
        if primary:
            urls.append(primary)
    else:
        if primary:
            urls.append(primary)
        urls.extend(all_mirrors)
    dedup: list[str] = []
    seen = set()
    for u in urls:
        if u not in seen:
            seen.add(u)
            dedup.append(u)
    return dedup


def download_with_fallback(
    urls: list[str],
    dest_file: pathlib.Path,
    expected_sha256: str,
    connect_timeout: int,
    max_time: int,
    retries: int,
) -> tuple[bool, str, str]:
    dest_file.parent.mkdir(parents=True, exist_ok=True)
    tmp_file = dest_file.with_suffix(dest_file.suffix + ".part")
    errors_seen: list[str] = []

    for url in urls:
        for attempt in range(1, retries + 2):
            if tmp_file.exists():
                tmp_file.unlink()
            log_info(f"Downloading ({attempt}/{retries + 1}): {url}")
            cmd = [
                "curl",
                "-fSL",
                "--connect-timeout",
                str(connect_timeout),
                "--max-time",
                str(max_time),
                "-A",
                "aicp-fetch-deps/1.0",
                "-o",
                str(tmp_file),
                url,
            ]
            proc = subprocess.run(cmd, stdout=sys.stderr, stderr=sys.stderr, check=False)
            if proc.returncode != 0:
                errors_seen.append(f"{url}: curl exit {proc.returncode}")
                if tmp_file.exists():
                    tmp_file.unlink()
                time.sleep(1)
                continue

            got_sha = sha256_file(tmp_file)
            if expected_sha256 and got_sha.lower() != expected_sha256.lower():
                errors_seen.append(f"{url}: sha256 mismatch got {got_sha} want {expected_sha256}")
                if tmp_file.exists():
                    tmp_file.unlink()
                break

            os.replace(tmp_file, dest_file)
            return True, url, got_sha

    return False, "", "; ".join(errors_seen)


def fetch_and_verify_sidecar_sha256(
    used_url: str,
    got_sha: str,
    connect_timeout: int,
    max_time: int,
) -> tuple[bool, str]:
    sidecar_url = used_url + ".sha256"
    log_info(f"Fetching sidecar checksum: {sidecar_url}")
    proc = subprocess.run(
        [
            "curl",
            "-fsSL",
            "--connect-timeout",
            str(connect_timeout),
            "--max-time",
            str(min(max_time, 30)),
            "-A",
            "aicp-fetch-deps/1.0",
            sidecar_url,
        ],
        capture_output=True,
        text=True,
        check=False,
    )
    if proc.returncode != 0:
        return False, f"sidecar {sidecar_url}: curl exit {proc.returncode}"
    tokens = proc.stdout.strip().split()
    if not tokens:
        return False, f"sidecar {sidecar_url}: empty checksum payload"
    want_sha = tokens[0].strip().lower()
    if len(want_sha) != 64 or any(c not in "0123456789abcdef" for c in want_sha):
        return False, f"sidecar {sidecar_url}: invalid sha256 digest {want_sha!r}"
    if got_sha.lower() != want_sha:
        return False, f"sidecar sha256 mismatch got {got_sha} want {want_sha}"
    return True, want_sha


def validate_tar_member_rel(member_name: str) -> pathlib.PurePosixPath | None:
    raw = member_name.strip().replace("\\", "/")
    if not raw or raw == ".":
        return None
    raw_p = pathlib.PurePosixPath(raw)
    if raw_p.is_absolute() or ".." in raw_p.parts:
        raise ValueError(f"unsafe tar member path blocked: {member_name!r}")
    while raw.startswith("./"):
        raw = raw[2:]
    if not raw or raw == ".":
        return None
    return pathlib.PurePosixPath(raw)


def extract_runtime_bundle_tar(archive_path: pathlib.Path, target_dir: pathlib.Path, repo_root: pathlib.Path) -> list[dict]:
    target_dir.mkdir(parents=True, exist_ok=True)
    root_resolved = target_dir.resolve()
    recorded: list[dict] = []

    with tarfile.open(archive_path, "r:*") as tf:
        for m in tf.getmembers():
            rel_p = validate_tar_member_rel(m.name)
            if rel_p is None:
                continue
            out_path = (root_resolved / str(rel_p)).resolve()
            if out_path != root_resolved and root_resolved not in out_path.parents:
                raise ValueError(f"extraction target escapes targetDir: {out_path}")

            if m.isdir():
                out_path.mkdir(parents=True, exist_ok=True)
                continue

            if m.issym():
                link_target = m.linkname.replace("\\", "/")
                if os.path.isabs(link_target):
                    raise ValueError(f"absolute symlink target blocked: {m.name!r} -> {m.linkname!r}")
                resolved_link = (out_path.parent / link_target).resolve()
                if resolved_link != root_resolved and root_resolved not in resolved_link.parents:
                    raise ValueError(f"unsafe archive symlink target blocked: {m.name!r} -> {m.linkname!r}")
                out_path.parent.mkdir(parents=True, exist_ok=True)
                if out_path.exists() or out_path.is_symlink():
                    out_path.unlink()
                os.symlink(link_target, out_path)
                continue

            if m.islnk():
                link_rel = validate_tar_member_rel(m.linkname)
                if link_rel is None:
                    raise ValueError(f"empty hardlink target: {m.name!r}")
                target_file = (root_resolved / str(link_rel)).resolve()
                if target_file != root_resolved and root_resolved not in target_file.parents:
                    raise ValueError(f"unsafe archive hardlink target blocked: {m.name!r} -> {m.linkname!r}")
                out_path.parent.mkdir(parents=True, exist_ok=True)
                if out_path.exists() or out_path.is_symlink():
                    out_path.unlink()
                try:
                    os.link(target_file, out_path)
                except OSError:
                    # Fallback on filesystems disallowing hardlinks (e.g. Android scoped storage)
                    shutil.copy2(target_file, out_path)
                continue

            if not m.isfile():
                continue

            out_path.parent.mkdir(parents=True, exist_ok=True)
            src = tf.extractfile(m)
            if src is None:
                raise RuntimeError(f"failed reading member {m.name} from archive")
            tmp_out = out_path.with_name(out_path.name + ".tmp")
            with src, tmp_out.open("wb") as dst:
                shutil.copyfileobj(src, dst, length=65536)
            os.chmod(tmp_out, 0o755 if (m.mode & 0o111) else 0o644)
            os.replace(tmp_out, out_path)

            if len(recorded) < 16 or out_path.suffix in (".dll", ".json") or rel_p.parts[0] == "bin":
                recorded.append({
                    "member": str(rel_p),
                    "file": str(out_path.relative_to(repo_root)),
                    "sizeBytes": out_path.stat().st_size,
                })

    return recorded


def extract_selected_from_tar(archive_path: pathlib.Path, target_dir: pathlib.Path, dep: dict) -> list[dict]:
    exact_list = [str(p) for x in dep.get("extractFiles", []) if (p := validate_tar_member_rel(x)) is not None]
    basenames = set(dep.get("extractBasenames", []))
    fallback_suffix = dep.get("fallbackAllPattern", "")
    extracted: list[dict] = []

    target_dir.mkdir(parents=True, exist_ok=True)
    with tarfile.open(archive_path, "r:*") as tf:
        members = [m for m in tf.getmembers() if m.isfile()]

        def matches(member_name: str, use_fallback: bool = False) -> str | None:
            rel_p = validate_tar_member_rel(member_name)
            if rel_p is None:
                return None
            clean = str(rel_p)
            base = rel_p.name
            if exact_list:
                if clean in exact_list:
                    return base
                return None
            if basenames:
                if base in basenames:
                    return base
                return None
            if use_fallback and fallback_suffix and base.endswith(fallback_suffix):
                return base
            return None

        selected = []
        for m in members:
            out_name = matches(m.name, use_fallback=False)
            if out_name:
                selected.append((m, out_name))

        if not selected and fallback_suffix:
            for m in members:
                out_name = matches(m.name, use_fallback=True)
                if out_name:
                    selected.append((m, out_name))

        for m, out_name in selected:
            out_path = (target_dir / out_name).resolve()
            if target_dir.resolve() not in out_path.parents:
                raise ValueError(f"extraction target escapes targetDir: {out_path}")
            src = tf.extractfile(m)
            if src is None:
                raise RuntimeError(f"failed reading member {m.name} from archive")
            tmp_out = out_path.with_suffix(out_path.suffix + ".tmp")
            with src, tmp_out.open("wb") as dst:
                shutil.copyfileobj(src, dst, length=65536)
            os.replace(tmp_out, out_path)
            extracted.append({
                "member": m.name,
                "file": str(out_path.relative_to(pathlib.Path(os.environ["AICP_FETCH_REPO_ROOT"]).resolve())),
                "sizeBytes": out_path.stat().st_size,
                "sha256": sha256_file(out_path),
            })

    return extracted


def verify_existing_outputs(dep: dict, target_dir: pathlib.Path, cache_archive: pathlib.Path, repo_root: pathlib.Path) -> tuple[bool, list[dict]]:
    expected_outputs = dep.get("expectedOutputs", [])
    if not expected_outputs:
        return False, []
    expected_sha = dep.get("sha256", "")
    if expected_sha:
        if not cache_archive.is_file() or sha256_file(cache_archive).lower() != expected_sha.lower():
            return False, []
    found: list[dict] = []
    for name in expected_outputs:
        p = target_dir / name
        if not p.is_file() or p.stat().st_size == 0:
            return False, []
        found.append({
            "file": str(p.relative_to(repo_root)),
            "sizeBytes": p.stat().st_size,
            "sha256": sha256_file(p),
        })
    return True, found


def main() -> int:
    repo_root = pathlib.Path(os.environ["AICP_FETCH_REPO_ROOT"]).resolve()
    manifest_path = pathlib.Path(os.environ["AICP_FETCH_MANIFEST"]).resolve()
    only_raw = os.environ.get("AICP_FETCH_ONLY", "").strip()
    only_ids = {x.strip() for x in only_raw.split(",") if x.strip()} if only_raw else set()
    download_rootfs = os.environ.get("AICP_FETCH_ROOTFS", "0") == "1"
    dry_run = os.environ.get("AICP_FETCH_DRY_RUN", "0") == "1"
    json_mode = os.environ.get("AICP_FETCH_JSON", "0") == "1"
    mirror_prefix = os.environ.get("AICP_FETCH_MIRROR_PREFIX", "").strip()
    mirror_first = os.environ.get("AICP_FETCH_MIRROR_FIRST", "0") == "1"

    with manifest_path.open("r", encoding="utf-8") as f:
        manifest = json.load(f)

    defaults = manifest.get("defaults", {})
    connect_timeout = int(defaults.get("connectTimeoutSec", 15))
    max_time = int(defaults.get("timeoutSec", 180))
    retries = int(defaults.get("retries", 2))
    cache_dir = safe_resolve_rel(repo_root, manifest.get("cacheDir", "deps/_cache"))

    results = []
    fatal_failures = 0

    for dep in manifest.get("dependencies", []):
        dep_id = dep["id"]
        if only_ids and dep_id not in only_ids:
            continue

        target_dir = safe_resolve_rel(repo_root, dep["targetDir"])
        target_dir.mkdir(parents=True, exist_ok=True)
        archive_name = dep.get("archiveName", "")
        archive_path = (target_dir / archive_name) if dep.get("kind") == "metadata_index" else (cache_dir / archive_name)

        already_ok, existing_files = verify_existing_outputs(dep, target_dir, archive_path, repo_root)
        if already_ok and not (dep_id == "fex" and download_rootfs):
            log_info(f"[{dep_id}] Already verified on disk; skipping download (idempotent)")
            results.append({
                "id": dep_id,
                "version": dep.get("version", ""),
                "status": "skipped_verified",
                "files": existing_files,
            })
            continue

        urls = build_candidate_urls(dep.get("url", ""), dep.get("mirrors", []), mirror_prefix, mirror_first)
        if dry_run:
            log_info(f"[{dep_id}] DRY-RUN would fetch from: {urls}")
            results.append({
                "id": dep_id,
                "version": dep.get("version", ""),
                "status": "dry_run",
                "candidateUrls": urls,
            })
            continue

        ok, used_url, err_detail = download_with_fallback(
            urls=urls,
            dest_file=archive_path,
            expected_sha256=dep.get("sha256", ""),
            connect_timeout=connect_timeout,
            max_time=max_time,
            retries=retries,
        )
        if not ok:
            if dep.get("tolerant", False):
                log_warn(f"[{dep_id}] Deferred with tolerance ({err_detail})")
                results.append({
                    "id": dep_id,
                    "version": dep.get("version", ""),
                    "status": "tolerant_deferred",
                    "error": err_detail,
                    "metadataOnly": dep.get("metadataOnly", {}),
                })
                continue
            log_error(f"[{dep_id}] Mandatory download failed: {err_detail}")
            fatal_failures += 1
            results.append({
                "id": dep_id,
                "version": dep.get("version", ""),
                "status": "failed",
                "error": err_detail,
            })
            continue

        archive_sha = sha256_file(archive_path)
        if not dep.get("sha256", "") and not dep.get("sha256Sidecar", False) and not dep.get("allowUnverified", False):
            log_warn(f"[{dep_id}] Missing both sha256 and sha256Sidecar checksum declaration")
            if not dep.get("tolerant", False):
                if archive_path.exists():
                    archive_path.unlink()
                log_error(f"[{dep_id}] Refusing unverified mandatory asset without sha256/sha256Sidecar")
                fatal_failures += 1
                results.append({
                    "id": dep_id,
                    "version": dep.get("version", ""),
                    "status": "failed",
                    "error": "missing checksum declaration (sha256 or sha256Sidecar required)",
                })
                continue
        if not dep.get("sha256", "") and dep.get("sha256Sidecar", False):
            sc_ok, sc_info = fetch_and_verify_sidecar_sha256(used_url, archive_sha, connect_timeout, max_time)
            if not sc_ok:
                if archive_path.exists():
                    archive_path.unlink()
                if dep.get("tolerant", False):
                    log_warn(f"[{dep_id}] Sidecar verification failed with tolerance ({sc_info})")
                    results.append({
                        "id": dep_id,
                        "version": dep.get("version", ""),
                        "status": "tolerant_deferred",
                        "error": sc_info,
                        "metadataOnly": dep.get("metadataOnly", {}),
                    })
                    continue
                log_error(f"[{dep_id}] Sidecar checksum verification failed: {sc_info}")
                fatal_failures += 1
                results.append({
                    "id": dep_id,
                    "version": dep.get("version", ""),
                    "status": "failed",
                    "error": sc_info,
                })
                continue

        entry_res: dict = {
            "id": dep_id,
            "version": dep.get("version", ""),
            "status": "fetched",
            "usedUrl": used_url,
            "archiveSha256": archive_sha,
            "archiveBytes": archive_path.stat().st_size,
        }

        if dep.get("kind") == "archive_extract":
            extracted = extract_selected_from_tar(archive_path, target_dir, dep)
            if not extracted:
                if dep.get("tolerant", False):
                    log_warn(f"[{dep_id}] Archive fetched cleanly but matching binaries were absent; keeping metadata/archive")
                    entry_res["status"] = "archive_cached_no_match"
                else:
                    log_error(f"[{dep_id}] Expected files not found inside archive {archive_path.name}")
                    fatal_failures += 1
                    entry_res["status"] = "extract_failed"
            entry_res["files"] = extracted
        elif dep.get("kind") == "runtime_bundle":
            extracted = extract_runtime_bundle_tar(archive_path, target_dir, repo_root)
            if not extracted:
                if dep.get("tolerant", False):
                    log_warn(f"[{dep_id}] Runtime bundle extracted zero recorded entries")
                    entry_res["status"] = "archive_cached_no_match"
                else:
                    log_error(f"[{dep_id}] Runtime bundle archive was empty: {archive_path.name}")
                    fatal_failures += 1
                    entry_res["status"] = "extract_failed"
            entry_res["files"] = extracted
        elif dep.get("kind") == "metadata_index":
            entry_res["files"] = [{
                "file": str(archive_path.relative_to(repo_root)),
                "sizeBytes": archive_path.stat().st_size,
                "sha256": archive_sha,
            }]
            if dep_id == "fex" and download_rootfs:
                large = dep.get("optionalLargeAsset", {})
                if large.get("url"):
                    large_dest = target_dir / large["archiveName"]
                    l_urls = build_candidate_urls(large["url"], [], mirror_prefix, mirror_first)
                    l_ok, l_url, l_err = download_with_fallback(l_urls, large_dest, "", connect_timeout, max(max_time, 600), retries)
                    if l_ok:
                        entry_res["largeRootfs"] = {
                            "status": "fetched",
                            "file": str(large_dest.relative_to(repo_root)),
                            "sizeBytes": large_dest.stat().st_size,
                            "sha256": sha256_file(large_dest),
                            "usedUrl": l_url,
                        }
                    else:
                        log_warn(f"[{dep_id}] Optional large rootfs deferred: {l_err}")
                        entry_res["largeRootfs"] = {"status": "tolerant_deferred", "error": l_err}
            elif dep_id == "fex":
                log_info("[fex] RootFS metadata index cached; skipping ~501 MiB Ubuntu_24_04.sqsh download unless --download-rootfs is passed")
                entry_res["largeRootfs"] = {"status": "skipped_opt_in", "archiveName": dep.get("optionalLargeAsset", {}).get("archiveName", "")}

        results.append(entry_res)

    if json_mode:
        print(json.dumps({"success": fatal_failures == 0, "results": results}, separators=(",", ":")))
    return 1 if fatal_failures > 0 else 0


if __name__ == "__main__":
    sys.exit(main())
PYEOF
