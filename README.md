# TuneweaveBot-Spotify

[TuneweaveBot](https://github.com/XiaoMengXinX/TuneweaveBot) 的 Spotify 插件。

用 `sp_dc` cookie 换取 web-player token 访问 Spotify：元数据/搜索走 Pathfinder GQL，
歌词走 color-lyrics，音频走 Widevine（track-playback → storage-resolve → 本地构造
PSSH → license → CENC 解密），解密后的 AAC/MP4 经宿主的 `media` 能力落盘上传。

这是**数据面重**的插件：密文由宿主下载到 `/scratch`，插件按分片流式解密，内存占用
与音轨时长无关，明文经 `media.*` 流式交给宿主，详见插件开发文档
[plugins/README.md §9](https://github.com/XiaoMengXinX/TuneweaveBot/blob/master/plugins/README.md)。

## 安装

使用支持ABI v2的[TuneweaveBot v1.0.0-beta.10](https://github.com/XiaoMengXinX/TuneweaveBot/releases/tag/v1.0.0-beta.10)或兼容版本。在面板的插件页粘贴以下地址安装，然后重载插件。

```text
https://github.com/XiaoMengXinX/TuneweaveBot-Spotify/releases/latest/download/spotify.wasm.gz
```

从ABI v1升级时，先更新宿主和其他启用的插件，再手动替换旧的Spotify插件。此后Bot通过[version.json](https://github.com/XiaoMengXinX/TuneweaveBot-Spotify/releases/latest/download/version.json)检查更新。

## 构建

使用Go 1.26或更高版本。`go.mod` 固定了与ABI v2兼容的 `pluginsdk` 版本。

```sh
GOWORK=off bash build-plugins.sh   # 输出 dist/plugins/spotify.wasm.gz 与 version.json
```

构建时把 commit 与构建时间注入插件 manifest（显示在 `/status`），`version.json` 记录版本、
构建时间、commit 和 sha256。产物经 gzip 压缩，TuneweaveBot 直接加载，把 `spotify.wasm.gz`
放进插件目录（`[plugins] dir`，默认 `./plugins`），或在面板的插件页用下载地址安装。接口请求需要
单独走代理时，在 `[plugins.spotify]` 中设置 `proxy`（如 `socks5://127.0.0.1:1080`）。

## 发布

向 `master` 推送代码、提交PR或手动运行Plugin工作流时，GitHub Actions会检查代码、运行测试并构建WASM。可在对应的Actions运行页面下载 `spotify` Artifact。

发布稳定版时，先更新并提交 `main.go` 中的 `pluginVersion`，再推送对应的 `vX.Y.Z` 标签。工作流核对版本号、commit和压缩包的SHA-256后创建Release。补发旧版本时，Latest仍指向最高稳定版本。

普通CI构建和默认的本地构建不参与在线更新。

## 配置

```toml
[plugins]
fs_dir = "./plugin-fs"   # 只读挂进沙箱的目录，wvd_path 相对它解析

[plugins.spotify]
sp_dc = ""               # open.spotify.com Cookie 里的 sp_dc；留空可用 /login spotify token 提交
wvd_path = "spotify.wvd" # Widevine L3 设备文件，相对 [plugins] fs_dir
market = "US"            # 歌词请求的地区代码（ISO 3166-1 alpha-2）
instances = 2            # 常驻实例数（搜索/匹配），上限 4；下载并发由 [download] concurrency 控制
```

### sp_dc

登录 open.spotify.com 后从浏览器 Cookie 里取 `sp_dc`，填进配置或用
`/login spotify token` 提交（凭据写回配置文件并保存到 KV，配置为空时读取 KV）。失效时
`auth.status` 会报未登录，宿主暂停下载并提醒管理员。失效状态按凭据在实例间共享，未安装备用插件时搜索会提示登录，定时检查仍会复核。

同时加载独立的 `youtubemusic` 插件后，登录失效时关键词搜索切换到YouTube Music。指定单曲从Spotify公开的embed页面读取歌名、艺人和时长，宿主核对完整艺人列表、歌名和时长。匹配成功后，YouTube Music仍需返回可用音频。YouTube Music插件1.2.0起，音乐站要求重新加载时会查询同一视频的公开播放器。若仍无法播放，Bot会提示原因。重新登录后恢复Spotify。

同一个接口返回 HTTP 429 后，各实例按 Retry-After 暂停请求。响应未指定等待时间时，直接报告限流。

### Widevine 设备（.wvd）

解密 Spotify 的 Widevine CENC 音频需要一个 L3 设备文件（`.wvd`）。插件运行在
wazero 沙箱里，宿主实例化时只把 `[plugins] fs_dir` 这个目录**只读**挂进沙箱，
所以 `wvd_path` 是相对 `fs_dir` 的路径，不是任意宿主绝对路径。

取得 `.wvd`：在一台实体 Android 设备（建议 13/14+）上用 KeyDive 之类工具提取。
把文件放进 `fs_dir`，`wvd_path` 填相对名即可。

### 内置设备

`device_embed.go` 中的 `builtinWVD` 是一份内置的公开 L3 设备，**开箱即用**：不配 `wvd_path` 时自动使用它。
但：

- 公开 L3 设备随时可能被 Google/Spotify 吊销，届时音频下载开始失败；
- 它是和别人共享的公开设备，稳定性和速率都没保证。

需要稳定使用时优先自备 `.wvd` + `wvd_path`，内置设备只作开箱即用的回落。把
`builtinWVD` 置空再重新构建即可禁用内置回落（此时必须配 `wvd_path`）。

## 标签

宿主为 m4a 写入 iTunes 标签与封面：标题、艺人、专辑、专辑艺人、发行日期、曲目号/总数、
碟号、作曲、版权（℗），以及 `ISRC`/`UPC`/`EAN`/`label` 自定义字段。专辑艺人、厂牌、
ISRC 等来自 spclient `metadata/4/track`，作曲来自 credits，这两项获取失败时只缺对应字段。

## 质量

优先 AAC 256k（format `11`），Free 账号拿不到 256k license 时自动回落 128k
（format `10`）。403 会带诊断：区分账号等级不足、设备被吊销、token 被拒等。
