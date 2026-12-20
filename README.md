# TuneweaveBot Spotify插件

支持单曲点歌、搜索和歌词。使用Spotify音源需要登录。未登录时可由 [YouTube Music](https://github.com/XiaoMengXinX/TuneweaveBot-YouTubeMusic) 提供备用音源。

## 安装

在 [TuneweaveBot](https://github.com/XiaoMengXinX/TuneweaveBot) 管理面板的插件页粘贴以下地址：

```text
https://github.com/XiaoMengXinX/TuneweaveBot-Spotify/releases/latest/download/spotify.wasm.gz
```

也可从 [Releases](https://github.com/XiaoMengXinX/TuneweaveBot-Spotify/releases) 下载压缩包，放入 `plugins/` 后发送 `/reload`。管理员可用 `/checkupdate` 检查更新。

## 使用

直接发送Spotify单曲链接，或用 `/spotify` 加歌名、单曲ID或 `spotify:track:` URI点歌。用 `/search sp 雑踏、僕らの街` 搜索，用 `/lyric sp 聿日箋秋` 获取歌词。

### 登录

1. 在浏览器登录 [Spotify](https://open.spotify.com/)，从Cookie中复制 `sp_dc` 的值。
2. 管理员私聊发送 `/login spotify token`，用该值回复登录提示，或在面板的Spotify登录页提交。

账号供整个Bot共享，发送 `/logout spotify` 可退出。请妥善保管Cookie。

### 备用音源

同时启用YouTube Music后，Spotify未登录或会话失效时，关键词搜索会转到YouTube Music。发送Spotify单曲链接时，Bot会尝试匹配同一首歌曲。匹配失败可用 `/search ytm 歌名 艺人` 手动选歌。重新登录后恢复Spotify音源。

## 可选配置

歌词地区由 `[plugins.spotify]` 下的 `market` 指定，默认为 `US`。

音质优先使用AAC 256 kbps，账号权限不足时尝试128 kbps。内置的共享设备可能失效，导致下载失败。

[许可证](LICENSE)
