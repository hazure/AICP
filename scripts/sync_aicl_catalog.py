#!/usr/bin/env python3
"""Precisely locate and update/insert the AICP bundle entry in AICL catalog files.

Supports both:
  1. catalog.json (`items` and `components` arrays)
  2. client/android/app/src/debug/assets/components_manifest.json (`components` array)

Behavior:
  - Locates existing entry matching `id == component_id` (or fallback `category == "AICP"`
    with `componentRole == "non_visual_engine"`).
  - Updates release-bound fields (`version`, `sourceUrl`, `downloadUrl`, `fileName`,
    `sizeBytes`, `sha256`, `releaseDate`, and version tag inside `tags`) in-place while
    preserving all unrelated metadata and key order, and inserts any missing required fields.
  - If the target entry is absent from an array, precisely inserts a complete schema-v2 entry.
  - Re-reads and validates all modified JSON files before exiting.
"""

from __future__ import annotations

import argparse
import datetime
import json
import pathlib
import re
import sys
from typing import Any

SHA256_RE = re.compile(r"^[0-9a-f]{64}$")
VERSION_TAG_RE = re.compile(r"^v\d+\.\d+\.\d+[a-z0-9._-]*$", re.IGNORECASE)


def find_target_index(entries: list[dict[str, Any]], component_id: str) -> int | None:
    for idx, entry in enumerate(entries):
        if isinstance(entry, dict) and str(entry.get("id", "")).strip().lower() == component_id.lower():
            return idx
    for idx, entry in enumerate(entries):
        if (
            isinstance(entry, dict)
            and str(entry.get("category", "")).strip().upper() == "AICP"
            and str(entry.get("componentRole", "")).strip().lower() == "non_visual_engine"
        ):
            return idx
    return None


def update_tags_version(tags: list[Any], version: str) -> list[Any]:
    updated: list[Any] = []
    replaced = False
    for tag in tags:
        if isinstance(tag, str) and VERSION_TAG_RE.match(tag.strip()):
            if not replaced:
                updated.append(version)
                replaced = True
        else:
            updated.append(tag)
    if not replaced:
        insert_at = 1 if len(updated) >= 1 else 0
        updated.insert(insert_at, version)
    return updated


def upsert_field_near(
    entry: dict[str, Any],
    key: str,
    value: Any,
    after_keys: tuple[str, ...] = (),
) -> dict[str, Any]:
    """Update key in-place if present, otherwise insert right after the first matching anchor key."""
    if key in entry:
        entry[key] = value
        return entry
    new_entry: dict[str, Any] = {}
    inserted = False
    for k, v in entry.items():
        new_entry[k] = v
        if not inserted and k in after_keys:
            new_entry[key] = value
            inserted = True
    if not inserted:
        new_entry[key] = value
    return new_entry


def build_default_catalog_item(args: argparse.Namespace, today: str) -> dict[str, Any]:
    return {
        "id": args.component_id,
        "name": f"AICP 兼容运行时组件包 (Box64 + Wine + DXVK + DAC)",
        "version": args.version,
        "summary": "AICP 不可视化运行时一体化组件包，统一整合 Wine Bionic、Box64、DXVK、Native DAC Layer 与自描述 layout.json 校验契约。",
        "category": "AICP",
        "channel": "STABLE",
        "sourceType": "GITHUB",
        "originType": "ORIGINAL",
        "license": "MIT / LGPL-2.1",
        "author": "hazure",
        "releaseDate": today,
        "sourceUrl": args.release_url,
        "downloadUrl": args.download_url,
        "fileName": args.file_name,
        "sizeBytes": args.size_bytes,
        "sha256": args.sha256,
        "componentRole": "non_visual_engine",
        "providesLayoutGeneration": True,
        "tags": ["AICP", args.version, "Box64", "Wine", "一体化组件包"],
        "isCompatibleVersion": True,
        "isFeatured": True,
    }


def build_default_component_entry(args: argparse.Namespace) -> dict[str, Any]:
    return {
        "id": args.component_id,
        "version": args.version,
        "name": "AICP 兼容运行时组件包 (Box64 + Wine + DXVK + DAC)",
        "description": "AICP 不可视化运行时一体化组件包（含自描述 layout.json 与 64 位 SHA-256 校验契约）",
        "category": "AICP",
        "author": "hazure",
        "downloadUrl": args.download_url,
        "sourceUrl": args.release_url,
        "fileName": args.file_name,
        "sizeBytes": args.size_bytes,
        "sha256": args.sha256,
        "componentRole": "non_visual_engine",
        "providesLayoutGeneration": True,
        "enabled": True,
    }


def patch_entry(entry: dict[str, Any], args: argparse.Namespace, today: str, is_catalog_item: bool) -> dict[str, Any]:
    res = dict(entry)
    res = upsert_field_near(res, "version", args.version, after_keys=("name", "id"))
    if is_catalog_item:
        res = upsert_field_near(res, "releaseDate", today, after_keys=("author", "license"))
    res = upsert_field_near(res, "sourceUrl", args.release_url, after_keys=("releaseDate", "author"))
    res = upsert_field_near(res, "downloadUrl", args.download_url, after_keys=("sourceUrl", "author"))
    res = upsert_field_near(res, "fileName", args.file_name, after_keys=("downloadUrl", "sourceUrl"))
    res = upsert_field_near(res, "sizeBytes", args.size_bytes, after_keys=("fileName",))
    res = upsert_field_near(res, "sha256", args.sha256, after_keys=("sizeBytes", "fileName"))
    res = upsert_field_near(res, "componentRole", "non_visual_engine", after_keys=("sha256",))
    res = upsert_field_near(res, "providesLayoutGeneration", True, after_keys=("componentRole",))
    if is_catalog_item and isinstance(res.get("tags"), list):
        res["tags"] = update_tags_version(res["tags"], args.version)
    return res


def sync_catalog_json(path: pathlib.Path, args: argparse.Namespace, today: str, now_iso: str) -> bool:
    raw = path.read_text(encoding="utf-8")
    data = json.loads(raw)

    items = data.setdefault("items", [])
    if not isinstance(items, list):
        raise ValueError(f"{path}: 'items' is not a JSON array")
    item_idx = find_target_index(items, args.component_id)
    if item_idx is not None:
        items[item_idx] = patch_entry(items[item_idx], args, today, is_catalog_item=True)
    else:
        items.append(build_default_catalog_item(args, today))

    components = data.setdefault("components", [])
    if not isinstance(components, list):
        raise ValueError(f"{path}: 'components' is not a JSON array")
    comp_idx = find_target_index(components, args.component_id)
    if comp_idx is not None:
        components[comp_idx] = patch_entry(components[comp_idx], args, today, is_catalog_item=False)
    else:
        components.append(build_default_component_entry(args))

    # Only bump updatedAt if actual content changed
    probe = dict(data)
    old_updated = json.loads(raw).get("updatedAt")
    probe["updatedAt"] = old_updated
    if json.dumps(probe, indent=2, ensure_ascii=False) + "\n" == raw:
        return False

    data["updatedAt"] = now_iso
    path.write_text(json.dumps(data, indent=2, ensure_ascii=False) + "\n", encoding="utf-8")
    verify_entries(path, ("items", "components"), args)
    return True


def sync_components_manifest(path: pathlib.Path, args: argparse.Namespace, today: str) -> bool:
    raw = path.read_text(encoding="utf-8")
    data = json.loads(raw)
    components = data.setdefault("components", [])
    if not isinstance(components, list):
        raise ValueError(f"{path}: 'components' is not a JSON array")
    comp_idx = find_target_index(components, args.component_id)
    if comp_idx is not None:
        components[comp_idx] = patch_entry(components[comp_idx], args, today, is_catalog_item=False)
    else:
        components.append(build_default_component_entry(args))

    rendered = json.dumps(data, indent=2, ensure_ascii=False) + "\n"
    if rendered == raw:
        return False
    path.write_text(rendered, encoding="utf-8")
    verify_entries(path, ("components",), args)
    return True


def verify_entries(path: pathlib.Path, sections: tuple[str, ...], args: argparse.Namespace) -> None:
    reloaded = json.loads(path.read_text(encoding="utf-8"))
    for sec in sections:
        arr = reloaded.get(sec, [])
        idx = find_target_index(arr, args.component_id)
        if idx is None:
            raise AssertionError(f"{path} [{sec}]: missing target entry id={args.component_id}")
        entry = arr[idx]
        for field, expected in (
            ("version", args.version),
            ("sourceUrl", args.release_url),
            ("downloadUrl", args.download_url),
            ("fileName", args.file_name),
            ("sizeBytes", args.size_bytes),
            ("sha256", args.sha256),
        ):
            if entry.get(field) != expected:
                raise AssertionError(
                    f"{path} [{sec}][{idx}].{field} mismatch: expected {expected!r}, got {entry.get(field)!r}"
                )


def main() -> int:
    parser = argparse.ArgumentParser(description="Precisely sync AICP bundle entry in AICL catalog files")
    parser.add_argument("--aicl-root", required=True, help="Root directory of AliceInCradleLauncher repo")
    parser.add_argument("--component-id", default="aicp", help="Target component ID (default: aicp)")
    parser.add_argument("--version", required=True, help="AICP version (e.g. v0.1.0i)")
    parser.add_argument("--release-url", required=True, help="GitHub Release page URL")
    parser.add_argument("--download-url", required=True, help="Direct download URL for unified bundle")
    parser.add_argument("--file-name", required=True, help="Bundle filename")
    parser.add_argument("--size-bytes", required=True, type=int, help="Exact file size in bytes")
    parser.add_argument("--sha256", required=True, help="64-hex lowercase SHA-256 checksum")
    args = parser.parse_args()

    args.sha256 = args.sha256.strip().lower()
    if not SHA256_RE.match(args.sha256):
        sys.exit(f"Invalid sha256: {args.sha256!r}")
    if args.size_bytes <= 0:
        sys.exit(f"Invalid size-bytes: {args.size_bytes}")

    root = pathlib.Path(args.aicl_root)
    now = datetime.datetime.now(datetime.timezone.utc)
    today = now.strftime("%Y-%m-%d")
    now_iso = now.strftime("%Y-%m-%dT%H:%M:%SZ")

    changed_files: list[str] = []
    catalog_path = root / "catalog.json"
    if catalog_path.is_file():
        if sync_catalog_json(catalog_path, args, today, now_iso):
            changed_files.append(str(catalog_path))

    manifest_path = root / "client/android/app/src/debug/assets/components_manifest.json"
    if manifest_path.is_file():
        if sync_components_manifest(manifest_path, args, today):
            changed_files.append(str(manifest_path))

    print(json.dumps({"changed": bool(changed_files), "files": changed_files}, ensure_ascii=False))
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
