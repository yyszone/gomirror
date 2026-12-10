#!/usr/bin/env bash
set -euo pipefail
ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
if ! command -v gradle >/dev/null 2>&1; then
  echo "未找到 gradle。请安装 Android Studio，或将 gradle 加入 PATH 后重试。" >&2
  echo "也可以在 Android Studio 中打开：$ROOT/android/recorder" >&2
  exit 1
fi
cd "$ROOT/android/recorder"
gradle --no-daemon assembleDebug
APK="$ROOT/android/recorder/app/build/outputs/apk/debug/app-debug.apk"
if [[ ! -s "$APK" ]]; then
  echo "APK 构建命令结束，但没有找到：$APK" >&2
  exit 1
fi
mkdir -p "$ROOT/dist"
cp "$APK" "$ROOT/dist/gomirror-recorder.apk"
echo "APK 已生成：$ROOT/dist/gomirror-recorder.apk"
