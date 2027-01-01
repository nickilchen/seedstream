#!/usr/bin/env bash
# SeedStream Android App 构建脚本（无需 Gradle：aapt2 + javac + d8 + zipalign + apksigner）
#
# 用法：bash android-app/build.sh
# 可选环境变量：
#   ANDROID_SDK_ROOT / ANDROID_HOME      Android SDK 根目录（标准布局 build-tools/ platforms/ ndk/）
#   ANDROID_BUILD_TOOLS                  build-tools 目录（含 aapt2、zipalign、lib/d8.jar、lib/apksigner.jar）
#   ANDROID_PLATFORM_JAR                 平台 android.jar 路径
#   ANDROID_NDK_HOME / ANDROID_NDK_ROOT  NDK 根目录（r27c 测试通过）
#   SEEDSTREAM_UPDATE_TOKEN              自动更新源 Token（不写入仓库，由 CI Secret 注入）
#   SEEDSTREAM_UPDATE_ENDPOINT / SEEDSTREAM_UPDATE_DATASET / SEEDSTREAM_UPDATE_VERSION_PATH / SEEDSTREAM_UPDATE_APK_PATH
#   SEEDSTREAM_KEYSTORE                  签名 keystore（默认 android-app/debug.keystore，不存在则自动生成）
#   OUT_APK                              输出 APK（默认 dist/SeedStream-Android.apk）
set -euo pipefail

ROOT="$(cd "$(dirname "$0")/.." && pwd)"
APP="$ROOT/android-app"
SERVER="$ROOT/server"
LIB="$APP/serverlib"
OUT_DIR="${OUT_DIR:-$ROOT/dist}"
OUT_APK="${OUT_APK:-$OUT_DIR/SeedStream-Android.apk}"
PKG_PATH="com/seedstream/app"

case "$(uname -s)" in
  MINGW*|MSYS*|CYGWIN*) IS_WIN=1 ;;
  *) IS_WIN=0 ;;
esac
EXE=""
[ "$IS_WIN" = 1 ] && EXE=".exe"

# ---------- 定位工具链 ----------
SDK_ROOT="${ANDROID_SDK_ROOT:-${ANDROID_HOME:-}}"
BT_DIR="${ANDROID_BUILD_TOOLS:-}"
if [ -z "$BT_DIR" ] && [ -n "$SDK_ROOT" ] && [ -d "$SDK_ROOT/build-tools" ]; then
  BT_DIR="$(ls -d "$SDK_ROOT"/build-tools/* 2>/dev/null | sort -V | tail -1 || true)"
fi
ANDROID_JAR="${ANDROID_PLATFORM_JAR:-}"
if [ -z "$ANDROID_JAR" ] && [ -n "$SDK_ROOT" ] && [ -d "$SDK_ROOT/platforms" ]; then
  ANDROID_JAR="$(ls "$SDK_ROOT"/platforms/android-*/android.jar 2>/dev/null | sort -V | tail -1 || true)"
fi
NDK_DIR="${ANDROID_NDK_HOME:-${ANDROID_NDK_ROOT:-}}"
if [ -z "$NDK_DIR" ] && [ -n "$SDK_ROOT" ] && [ -d "$SDK_ROOT/ndk" ]; then
  NDK_DIR="$(ls -d "$SDK_ROOT"/ndk/* 2>/dev/null | sort -V | tail -1 || true)"
fi

[ -n "$BT_DIR" ] && [ -d "$BT_DIR" ] || { echo "ERROR: 找不到 Android build-tools，请设置 ANDROID_BUILD_TOOLS 或 ANDROID_SDK_ROOT" >&2; exit 1; }
[ -n "$ANDROID_JAR" ] && [ -f "$ANDROID_JAR" ] || { echo "ERROR: 找不到 android.jar，请设置 ANDROID_PLATFORM_JAR 或 ANDROID_SDK_ROOT" >&2; exit 1; }
[ -n "$NDK_DIR" ] && [ -d "$NDK_DIR" ] || { echo "ERROR: 找不到 Android NDK，请设置 ANDROID_NDK_HOME" >&2; exit 1; }

TC_DIR="$(ls -d "$NDK_DIR"/toolchains/llvm/prebuilt/*/bin 2>/dev/null | head -1)"
[ -d "$TC_DIR" ] || { echo "ERROR: NDK 缺少 LLVM 工具链: $NDK_DIR" >&2; exit 1; }

PYTHON="${PYTHON:-}"
if [ -z "$PYTHON" ]; then
  # 注意：Windows 上 python3 可能是 Microsoft Store 的空壳，需实际运行一次验证
  for c in python3 python; do
    if command -v "$c" >/dev/null 2>&1 && "$c" -c "import sys" >/dev/null 2>&1; then PYTHON="$c"; break; fi
  done
fi
[ -n "$PYTHON" ] || { echo "ERROR: 需要 python3" >&2; exit 1; }

# Go 交叉编译要求 CC 为绝对路径；Windows 下 NDK 的 target clang 是 .cmd 包装器且路径含空格，需要再包一层 .cmd
abs_path() { (cd "$1" && pwd); }
CC_EXT=""
[ "$IS_WIN" = 1 ] && CC_EXT=".cmd"
CC_RAW="$(abs_path "$TC_DIR")/aarch64-linux-android24-clang$CC_EXT"
CXX_RAW="$(abs_path "$TC_DIR")/aarch64-linux-android24-clang++$CC_EXT"
if [ "$IS_WIN" = 1 ] && [[ "$CC_RAW" == *" "* ]]; then
  WRAP_DIR="${HOME:-/tmp}/.seedstream-cc"
  mkdir -p "$WRAP_DIR"
  printf '@echo off\r\ncall "%s" %%*\r\n' "$(cygpath -w "$CC_RAW")" > "$WRAP_DIR/aarch64-clang.cmd"
  printf '@echo off\r\ncall "%s" %%*\r\n' "$(cygpath -w "$CXX_RAW")" > "$WRAP_DIR/aarch64-clangxx.cmd"
  CC_PATH="$(cygpath -m "$WRAP_DIR/aarch64-clang.cmd")"
  CXX_PATH="$(cygpath -m "$WRAP_DIR/aarch64-clangxx.cmd")"
else
  CC_PATH="$CC_RAW"
  CXX_PATH="$CXX_RAW"
fi

# ---------- 0) 同步最新前端到内嵌库（go:embed） ----------
rm -rf "$LIB/client"
cp -r "$SERVER/client" "$LIB/client"

# ---------- 1) 交叉编译 Go 内嵌服务（android/arm64, c-shared） ----------
SO_DIR="$APP/jni/arm64-v8a"
mkdir -p "$SO_DIR"
(
  cd "$LIB"
  CGO_ENABLED=1 GOOS=android GOARCH=arm64 CC="$CC_PATH" CXX="$CXX_PATH" \
    go build -buildmode=c-shared -ldflags="-s -w -checklinkname=0" -trimpath \
    -o "$SO_DIR/libseedstream.so" .
)

# ---------- 2) JNI 桥 ----------
"$TC_DIR/clang$EXE" --target=aarch64-linux-android24 -shared -fPIC -O2 \
  -I"$SO_DIR" "$APP/jni/jni_bridge.c" \
  -L"$SO_DIR" -lseedstream -Wl,-soname,libseedstreamjni.so \
  -o "$SO_DIR/libseedstreamjni.so"

# ---------- 3) libc++_shared.so（Android 系统不自带）+ ijkplayer 原生库 ----------
SYSROOT_LIB="$(ls -d "$TC_DIR"/../sysroot/usr/lib/aarch64-linux-android 2>/dev/null | head -1)"
[ -f "$SYSROOT_LIB/libc++_shared.so" ] || { echo "ERROR: NDK sysroot 缺少 libc++_shared.so" >&2; exit 1; }
cp "$SYSROOT_LIB/libc++_shared.so" "$SO_DIR/libc++_shared.so"
cp "$APP/libs/libijkplayer.so" "$SO_DIR/libijkplayer.so"

# ---------- 4) 生成 UpdateConfig.java（更新源 Token 不进仓库） ----------
B="$APP/build"
rm -rf "$B"
mkdir -p "$B/gen" "$B/gen-src/$PKG_PATH" "$B/classes" "$B/dex"
cat > "$B/gen-src/$PKG_PATH/UpdateConfig.java" <<EOF
package com.seedstream.app;

/** 由 build.sh 生成，勿提交到仓库 */
final class UpdateConfig {
    static final String ENDPOINT = "${SEEDSTREAM_UPDATE_ENDPOINT:-https://www.modelscope.ai}";
    static final String DATASET = "${SEEDSTREAM_UPDATE_DATASET:-nickchen88/media}";
    static final String TOKEN = "${SEEDSTREAM_UPDATE_TOKEN:-}";
    static final String VERSION_PATH = "${SEEDSTREAM_UPDATE_VERSION_PATH:-seedstream/version.json}";
    static final String APK_PATH = "${SEEDSTREAM_UPDATE_APK_PATH:-seedstream/SeedStream-Android.apk}";
}
EOF

# ---------- 5) 资源编译与链接 ----------
"$BT_DIR/aapt2$EXE" compile --dir "$APP/res" -o "$B/res.zip"
"$BT_DIR/aapt2$EXE" link -o "$B/base.apk" -I "$ANDROID_JAR" --manifest "$APP/AndroidManifest.xml" \
  -R "$B/res.zip" --java "$B/gen" --auto-add-overlay

# ---------- 6) Java 编译 + d8 ----------
if [ "$IS_WIN" = 1 ]; then
  JAVAC_CP="$(cygpath -w "$ANDROID_JAR");$(cygpath -w "$APP/libs/ijkplayer-classes.jar")"
else
  JAVAC_CP="$ANDROID_JAR:$APP/libs/ijkplayer-classes.jar"
fi
javac -encoding UTF-8 --release 8 -classpath "$JAVAC_CP" -d "$B/classes" \
  "$B/gen/$PKG_PATH/R.java" \
  "$B/gen-src/$PKG_PATH/UpdateConfig.java" \
  "$APP/src/$PKG_PATH/MainActivity.java" "$APP/src/$PKG_PATH/PlayerActivity.java" \
  "$APP/src/$PKG_PATH/GoBridge.java" "$APP/src/$PKG_PATH/UpdateManager.java" "$APP/src/$PKG_PATH/ApkProvider.java"
jar cf "$B/classes.jar" -C "$B/classes" .
java -cp "$BT_DIR/lib/d8.jar" com.android.tools.r8.D8 --lib "$ANDROID_JAR" --min-api 24 \
  --output "$B/dex" "$B/classes.jar" "$APP/libs/ijkplayer-classes.jar"

# ---------- 7) 打包：dex + 未压缩 .so（zipalign -p 做页对齐） ----------
cp "$B/base.apk" "$B/unsigned.apk"
"$PYTHON" - "$APP" <<'PYEOF'
import sys, zipfile, os
app = sys.argv[1]
b = os.path.join(app, "build")
z = zipfile.ZipFile(os.path.join(b, "unsigned.apk"), "a")
dex_dir = os.path.join(b, "dex")
for f in sorted(os.listdir(dex_dir)):
    if f.endswith(".dex"):
        z.write(os.path.join(dex_dir, f), f)
for so in ("libseedstream.so", "libseedstreamjni.so", "libc++_shared.so", "libijkplayer.so"):
    z.write(os.path.join(app, "jni", "arm64-v8a", so), "lib/arm64-v8a/" + so, compress_type=zipfile.ZIP_STORED)
z.close()
print("dex + .so appended")
PYEOF

"$BT_DIR/zipalign$EXE" -f -p 4 "$B/unsigned.apk" "$B/aligned.apk"

# ---------- 8) 签名 ----------
KEYSTORE="${SEEDSTREAM_KEYSTORE:-$APP/debug.keystore}"
if [ ! -f "$KEYSTORE" ]; then
  keytool -genkeypair -keystore "$KEYSTORE" -storepass android -keypass android \
    -alias androiddebugkey -keyalg RSA -keysize 2048 -validity 10000 \
    -dname "CN=SeedStream Debug,O=SeedStream,C=CN"
fi
mkdir -p "$(dirname "$OUT_APK")"
java -jar "$BT_DIR/lib/apksigner.jar" sign --ks "$KEYSTORE" --ks-pass pass:android \
  --key-pass pass:android --v1-signing-enabled true --v2-signing-enabled true \
  --out "$OUT_APK" "$B/aligned.apk"
rm -f "$OUT_APK.idsig"
java -jar "$BT_DIR/lib/apksigner.jar" verify --print-certs "$OUT_APK" | head -3
echo "built: $OUT_APK"
