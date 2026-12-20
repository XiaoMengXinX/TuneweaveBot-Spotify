# TuneweaveBot-Spotify

[TuneweaveBot](https://github.com/XiaoMengXinX/TuneweaveBot) 的 Spotify 插件。

用 `sp_dc` cookie 换取 web-player token 访问 Spotify：元数据/搜索走 Pathfinder GQL，
歌词走 color-lyrics，音频走 Widevine（track-playback → storage-resolve → 本地构造
PSSH → license → CENC 解密），解密后的 AAC/MP4 经宿主的 `media` 能力落盘上传。

这是**数据面重**的插件：密文由宿主下载到 `/scratch`，插件按分片流式解密，内存占用
与音轨时长无关，明文经 `media.*` 流式交给宿主，详见插件开发文档
[plugins/README.md §9](https://github.com/XiaoMengXinX/TuneweaveBot/blob/master/plugins/README.md)。

同时启用[YouTube Music插件](https://github.com/XiaoMengXinX/TuneweaveBot-YouTubeMusic)后，Spotify未登录时，宿主可以用公开embed页的曲目信息查找同一首录音。宿主请求本地化信息时，插件按指定语言读取同一Spotify ID的歌名、艺人和时长。遇到艺人列表可能被截断等情况，宿主通过 `provider.release` 额外获取公开发行日期和封面缩略图。

## 安装与更新

使用支持ABI v2的[TuneweaveBot](https://github.com/XiaoMengXinX/TuneweaveBot/releases)。在管理面板的插件页粘贴以下地址。安装成功后，Bot会等待当前任务完成并自动重载。

```text
https://github.com/XiaoMengXinX/TuneweaveBot-Spotify/releases/latest/download/spotify.wasm.gz
```

发布版通过[version.json](https://github.com/XiaoMengXinX/TuneweaveBot-Spotify/releases/latest/download/version.json)检查更新。管理员可在面板中更新，也可以在私聊中发送 `/checkupdate`。需要回退时，从[历史版本](https://github.com/XiaoMengXinX/TuneweaveBot-Spotify/releases)下载对应的压缩包。

从ABI v1升级时，请同步升级宿主和其他启用的插件，手动替换旧版Spotify插件。

## 构建与测试

使用Go 1.27.5或更高版本。在插件仓库根目录执行 `./build.sh --check` 运行检查、测试并构建，直接执行 `./build.sh` 只构建。

独立构建和CI需要Git和上游仓库的网络访问权限。脚本直接从上游解析一次 `pluginsdk@latest`，在临时模块文件中锁定测试和打包所用的版本，保留仓库中的 `go.mod` 和 `go.sum`。同一标签再次构建时可能选中更新的SDK，可在 `dist/version.json` 的 `sdk` 字段查看实际版本。

使用本地SDK联调时，在尚无 `go.work` 的插件目录执行 `go work init . ../TuneweaveBot/pluginsdk`。脚本沿用当前工作区，本地SDK的版本标为 `workspace`。执行 `GOWORK=off ./build.sh --check` 可按CI的方式独立构建。

脚本生成 `dist/spotify.wasm`、`dist/spotify.wasm.gz` 和 `dist/version.json`。将压缩包复制到宿主配置的 `[plugins] dir` 目录后重载插件。同一目录内只保留一种格式。

`version.json` 记录版本号、构建时间、commit和压缩包的SHA-256。本地构建默认关闭在线更新。自行托管时，可将 `RELEASE_URL` 设为压缩包和版本文件所在目录的URL。

## 发布

向 `master` 推送代码、向该分支提交PR或手动运行Plugin工作流时，GitHub Actions会运行检查和测试，并上传可供下载的构建产物。

发布稳定版时，更新并提交 `main.go` 中的 `pluginVersion`，再推送对应的 `vX.Y.Z` 标签。只有标签推送会触发发布。工作流将Latest更新地址写入插件，核对版本号、commit和压缩包的SHA-256后创建Release。补发旧版时，Latest仍指向最高稳定版本。

## 配置

接口请求需要单独走代理时，在 `[plugins.spotify]` 中设置 `proxy`（如 `socks5://127.0.0.1:1080`）。

```toml
[plugins]
fs_dir = "./plugin-fs"   # 只读挂进沙箱的目录，wvd_path 相对它解析

[plugins.spotify]
wvd_path = "spotify.wvd" # Widevine L3 设备文件，相对 [plugins] fs_dir
market = "US"            # 歌词请求的地区代码（ISO 3166-1 alpha-2）
instances = 2            # 常驻实例数（搜索/匹配），上限 4；下载并发由 [download] concurrency 控制
```

### sp_dc

登录 `open.spotify.com` 后，从浏览器Cookie中复制 `sp_dc` 的值。管理员私聊发送 `/login spotify token`，用该值回复Bot的提示消息，也可在管理面板选择Spotify登录并粘贴该值。

从TuneweaveBot `v1.0.0-beta.15` 起，登录凭据保存在SQLite的插件KV中。宿主仅在数据库缺少主凭据键时导入旧配置的 `sp_dc`。确认登录有效后可删除配置中的旧值。管理员私聊发送 `/logout spotify` 可清除共享凭据和缓存的访问令牌，重启后仍保持退出状态。

确认凭据失效后，宿主会暂停Spotify的新下载，默认提醒管理员。失效状态按凭据在实例间共享，未安装备用插件时搜索会提示登录，定时检查仍会复核。

启用备用音源时，登录失效会使关键词搜索切换到YouTube Music。指定单曲需通过[同曲匹配](https://github.com/XiaoMengXinX/TuneweaveBot/blob/master/plugins/README.md#6-登录auth)，并由YouTube Music返回可用音频。上传和缓存归到实际音源。重新登录后恢复Spotify。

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
