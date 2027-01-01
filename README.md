# SeedStream（种子流播）

自托管的种子流媒体工具：**Go 服务端 + 中文 Web 界面 + 独立 Android App**。在浏览器或手机里直接边下边播磁链 / `.torrent` 里的视频，支持 MKV 转封装、多音轨、内嵌字幕，安卓端内置 ijkplayer 原生播放器（FFmpeg 软解，HEVC 10bit 也能播）。

> SeedStream 基于开源项目 [BitPlay](https://github.com/aculix/bitplay)（MIT）改造：重命名、全量中文汉化、多文件选片与广告小文件过滤、裸磁链自动补公共 tracker、单飞去重、原生安卓播放器、自动更新等。详见 [致谢与许可](#致谢与许可)。

## 功能

- **搜索 / 播放**：粘贴磁链或上传 `.torrent` 即可解析并播放；可接入 Prowlarr / Jackett 做站内聚合搜索（可选）。
- **边下边播**：服务端用 `anacrolix/torrent` 按需下载，浏览器通过 HTTP Range 流式播放；支持 mp4 / mkv / webm / avi 等。
- **MKV 实时转封装**：检测到 ffmpeg 时，MKV / AVI 或浏览器不支持的音轨会用 `ffmpeg -c copy` 流式转封装为分片 MP4（不重编码），支持多音轨切换、内嵌 SRT 自动转 VTT。
- **多文件种子的选片**：播放器上方常驻选片栏（正片 / 小文件分组、上一集 / 下一集、下载进度与 peers），小于 50MB 或不足最大视频 5% 的疑似广告 / 预告片自动排后且不默认选中。
- **裸磁链容错**：没有 `tr=` 的磁链自动补充公共 tracker；同一 infohash 的元数据获取单飞去重，刷新 / 断连不中断。
- **中文界面**：完整简体中文 UI（设置、维护页、错误提示等）。
- **Android App（独立运行）**：Go 服务被编译成 `arm64-v8a` 原生库（`libseedstream.so`）内嵌进 APK，App 进程内监听 `127.0.0.1:3347`，**不需要电脑服务器**；内置 ijkplayer 原生播放器（软解优先，失败切硬解），支持 HEVC 10bit / MKV；自动更新。

## 仓库结构

```
server/                 Go 服务端（单 main.go，标准库 net/http）+ 前端静态资源 client/
  main.go               HTTP API、种子会话管理、ffmpeg 转封装、代理、Prowlarr/Jackett 搜索
  client/               Web 界面（原生 JS + Video.js 8 + Tailwind 生成的 CSS）
  Dockerfile            alpine + ffmpeg 的极小镜像
android-app/            Android 独立 App 源码（无 Gradle，手工 aapt2 + javac + d8 构建）
  src/com/seedstream/app/
    MainActivity.java   WebView 壳 + 启动内嵌 Go 服务 + JS 桥
    PlayerActivity.java 原生播放器（ijkplayer，SurfaceView + 自绘控制条）
    GoBridge.java       JNI 入口
    UpdateManager.java  自动更新（检查 version.json → 下载 APK → 校验 sha256 → 系统安装器）
    ApkProvider.java    向系统安装器提供 content:// 安装包
  serverlib/            Go 服务端库化版本（go:embed 内嵌前端，导出 StartSeedStream 给 JNI）
  jni/jni_bridge.c      JNI 桥（Java_com_seedstream_app_GoBridge_start）
  libs/                 ijkplayer 的 classes.jar（来自 tv-native 的 ijkplayer-cmake-release.aar）
  build.sh              一条龙构建脚本（Linux / macOS / Windows Git Bash）
.github/workflows/ci.yml  CI：服务端编译、Android APK、Docker 镜像（ghcr.io）、Tag 发布 Release
```

## 快速开始

### 1) 服务端（电脑 / NAS / 服务器）

```bash
cd server
go build -o seedstream-server .
./seedstream-server            # 默认监听 0.0.0.0:3347，静态资源从 ./client 读取
```

或 Docker（镜像自带 ffmpeg）：

```bash
docker build -t seedstream server
docker run -d --name seedstream -p 3347:3347 \
  -v "$PWD/data/config:/app/config" -v "$PWD/data/torrent-data:/app/torrent-data" \
  seedstream
```

打开 `http://<主机>:3347/`。公网部署请务必设置鉴权（Basic Auth）：

| 环境变量 | 说明 |
|---|---|
| `SEEDSTREAM_AUTH_USERNAME` / `SEEDSTREAM_AUTH_PASSWORD` | 同时设置后整个站点启用 Basic Auth（建议前面套 HTTPS 反代） |
| `SEEDSTREAM_MAX_REMUX` | ffmpeg 转封装最大并发路数（默认 3） |

> 注意：服务端默认无鉴权且监听所有网卡，请只在可信网络使用或加鉴权；BT 流量若需走代理，建议用 gluetun 等网络层方案（内置 SOCKS5 仅代理 HTTP 层）。

### 2) Android App

环境要求：Android SDK（platform 34、build-tools 34.0.0）、NDK r27c、JDK 17、Go 1.25+、Python 3。

```bash
export ANDROID_SDK_ROOT=/path/to/android-sdk     # 标准布局：build-tools/ platforms/ ndk/
export ANDROID_NDK_HOME=$ANDROID_SDK_ROOT/ndk/27.1.12297006
export SEEDSTREAM_UPDATE_TOKEN=...               # 可选：自动更新源 Token（不写进仓库）
bash android-app/build.sh                        # 产物：dist/SeedStream-Android.apk
```

- 仅 `arm64-v8a`，minSdk 24（Android 7.0+）。
- 自动更新源（Endpoint / 数据集 / 路径 / Token）由 `build.sh` 生成 `UpdateConfig.java` 注入；不设置 Token 时 App 正常运行、仅禁用「检查更新」。
- 签名使用 `android-app/debug.keystore`（首次自动生成）；正式发布可用 `SEEDSTREAM_KEYSTORE` 指定自己的 keystore。

## CI 流水线

`.github/workflows/ci.yml` 在 push / PR / tag 时运行：

| Job | 内容 |
|---|---|
| `server` | `go vet` + 编译 linux-amd64 服务端，打包 `client/` 后上传 artifact |
| `android` | 安装 Android SDK/NDK，运行 `android-app/build.sh` 构建 APK 并上传 artifact（更新 Token 来自 `SEEDSTREAM_UPDATE_TOKEN` Secret） |
| `docker` | push 时构建并推送 `ghcr.io/<owner>/seedstream:latest` 与 `:<sha>`（需要仓库有 Packages 写权限） |
| `release` | 推送 `v*` tag 时自动创建 GitHub Release 并附上服务端包与 APK |

## 致谢与许可

- 服务端与 Web 界面基于 [aculix/bitplay](https://github.com/aculix/bitplay)（MIT License, Copyright (c) 2025 Aculix Technologies LLP.）修改而来；本仓库为独立重命名的衍生项目，保留了原始 MIT 许可与版权声明（见 `LICENSE`）。
- Android 端播放器使用 [bilibili/ijkplayer](https://github.com/bilibili/ijkplayer)（`ijkplayer-cmake-release.aar` 的 classes 与 arm64 原生库）。
- 前端依赖：Video.js、videojs-hotkeys、butterup、Tailwind CSS；Go 依赖：anacrolix/torrent、golang.org/x/net 等（见 `server/go.mod`）。

本项目仅提供技术工具，不包含任何内容源；请遵守当地法律法规，不要用于传播或观看未经授权的内容。
