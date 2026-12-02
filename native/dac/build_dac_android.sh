#!/usr/bin/env bash
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
ANDROID_API_LEVEL="${ANDROID_API_LEVEL:-28}"
OUT_DIR="${OUT_DIR:-${SCRIPT_DIR}/dist}"

if [ -z "${ANDROID_NDK_HOME:-}" ]; then
  echo "[ERROR] ANDROID_NDK_HOME is not set" >&2
  exit 1
fi

HOST_TAG=""
for candidate in linux-x86_64 linux-aarch64 darwin-x86_64 darwin-arm64; do
  if [ -d "${ANDROID_NDK_HOME}/toolchains/llvm/prebuilt/${candidate}/bin" ]; then
    HOST_TAG="${candidate}"
    break
  fi
done

if [ -z "${HOST_TAG}" ]; then
  echo "[ERROR] Unable to locate NDK LLVM prebuilt toolchain under ${ANDROID_NDK_HOME}" >&2
  exit 1
fi

CC="${ANDROID_NDK_HOME}/toolchains/llvm/prebuilt/${HOST_TAG}/bin/aarch64-linux-android${ANDROID_API_LEVEL}-clang"
if [ ! -x "${CC}" ]; then
  echo "[ERROR] NDK compiler not found: ${CC}" >&2
  exit 1
fi

mkdir -p "${OUT_DIR}"
"${CC}" -std=c11 -O2 -shared -fPIC -Wall -Wextra -Werror \
  -D__ANDROID_API__="${ANDROID_API_LEVEL}" \
  -o "${OUT_DIR}/libaicl_dac.so" \
  "${SCRIPT_DIR}/aicl_dac_layer.c" \
  -ldl -llog -landroid

cp "${SCRIPT_DIR}/VkLayer_aicl_dac.json" "${OUT_DIR}/VkLayer_aicl_dac.json"
(
  cd "${OUT_DIR}"
  sha256sum libaicl_dac.so VkLayer_aicl_dac.json
)
