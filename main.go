// Command spotify 是 TuneweaveBot 的 Spotify WASM 插件。
//
// 元数据/搜索/歌词走 sp_dc cookie 换取的 web-player token；音频走 Widevine：
// track-playback → storage-resolve → 本地构造 PSSH → license → CENC 解密，
// 解密后的 AAC/MP4 经 media.* 能力交给宿主上传。内置公开 L3 设备可开箱即用，
// 也可用 wvd_path 覆盖为自备 .wvd。
package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"

	widevine "github.com/iyear/gowidevine"

	"github.com/XiaoMengXinX/TuneweaveBot/pluginsdk"
)

const (
	providerName = "spotify"
	displayName  = "Spotify"
	providerCode = "sp"
)

// Config 是 [plugins.spotify] 段传入的配置。
type Config struct {
	SpDC    string `json:"sp_dc"`
	WVDPath string `json:"wvd_path"`
	Market  string `json:"market"`
}

var (
	client *apiClient
	cfg    Config
)

// pluginVersion 也被 build.sh 读取，写入发布用的 version.json。
const pluginVersion = "2.1.4"

// 构建时由 -ldflags -X 注入；更新地址只在发布构建中注入，本地构建不参与自动更新。
var (
	commitSHA  string
	buildTime  string
	updateURL  string
	versionURL string
)

// c-shared reactor 不会执行 main，插件在 init 中注册。
func init() {
	pluginsdk.Register(pluginsdk.Plugin{
		Manifest: pluginsdk.Manifest{
			Name:             providerName,
			DisplayName:      displayName,
			Version:          pluginVersion,
			Commit:           commitSHA,
			BuildTime:        buildTime,
			UpdateURL:        updateURL,
			VersionURL:       versionURL,
			Code:             providerCode,
			Media:            true,
			AuthRequired:     true,
			AuthFallback:     "youtubemusic",
			DefaultTagFormat: pluginsdk.TagFormatID3,
			Commands: []pluginsdk.Command{
				{Name: "spotify", Description: "使用 Spotify 点歌"},
			},
			Resources: pluginsdk.Resources{Instances: 4},
			LinkHosts: []string{"open.spotify.com", "play.spotify.com"},
			HTTPAllowedHosts: []string{
				"open.spotify.com",
				"accounts.spotify.com",
				"api.spotify.com",
				"api-partner.spotify.com",
				"clienttoken.spotify.com",
				"spclient.wg.spotify.com",
				"gew1-spclient.spotify.com",
				"git.gay",
				"*.scdn.co",
				"*.spotifycdn.com",
			},
			ConfigSchema: []pluginsdk.ConfigField{
				{Key: "sp_dc", Type: "string", Default: "", Secret: true, Comment: "登录 open.spotify.com 后 Cookie 中的 sp_dc，用 /login spotify token 也可提交"},
				{Key: "wvd_path", Type: "string", Default: "", Comment: "Widevine L3 设备文件(.wvd)路径，相对 [plugins] fs_dir 只读挂载目录；留空使用内置公开设备（可能被吊销）"},
				{Key: "market", Type: "string", Default: "US", Comment: "歌词请求的地区代码（ISO 3166-1 alpha-2）"},
			},
		},
		Init:     initPlugin,
		Provider: provider{},
		Auth:     authenticator{},
	})
}

func main() {}

func initPlugin(c *pluginsdk.Context, credential string) error {
	cfg = Config{}
	if err := c.Config(&cfg); err != nil {
		return pluginsdk.Fail(pluginsdk.CodeInvalidRequest, "invalid plugin config")
	}

	if credential == "" {
		credential = cfg.SpDC
		if credential == "" {
			if value, found, err := c.KVGet("sp_dc"); err == nil && found {
				credential = string(value)
			}
		}
	}
	hc := pluginsdk.NewHTTPClient()
	hc.Transport = limitTransport{base: hc.Transport, kv: c}
	client = newAPIClient(hc, credential, cfg.Market, loadDevice(c), c)
	client.log = c.Log
	return nil
}

func providerError(err error) error {
	if errors.Is(err, errRateLimited) {
		return pluginsdk.Fail(pluginsdk.CodeRateLimited, errRateLimited.Error())
	}
	if errors.Is(err, errSpDCInvalid) {
		return pluginsdk.Fail(pluginsdk.CodeAuthRequired, err.Error())
	}
	if ue, ok := errors.AsType[*url.Error](err); ok {
		host, _ := errors.AsType[*pluginsdk.Error](ue.Err)

		if sdk, ok := any(host).(interface{ LogCause() error }); ok && host != nil {
			if cause := sdk.LogCause(); cause != nil {
				return cause
			}
		}
		for _, cause := range []error{context.Canceled, context.DeadlineExceeded, io.ErrUnexpectedEOF, io.EOF} {
			if errors.Is(ue, cause) || (host != nil && host.Message == cause.Error()) {
				return cause
			}
		}
		if ue.Timeout() {
			return context.DeadlineExceeded
		}
		return errors.New("HTTP 请求失败")
	}
	return err
}

// loadDevice 优先用配置的 wvd_path，否则回落到内置公开设备。
func loadDevice(c *pluginsdk.Context) *widevine.Device {
	if cfg.WVDPath != "" {
		if dev, err := LoadWVDeviceFile(cfg.WVDPath); err == nil {
			return dev
		} else {
			if path, ok := errors.AsType[*os.PathError](err); ok {
				err = path.Err
			}
			c.Log(pluginsdk.LevelWarn, fmt.Sprintf("加载设备失败，改用内置设备：%v", err))
		}
	}
	dev, err := builtinDevice()
	if err != nil {
		c.Log(pluginsdk.LevelWarn, "加载内置设备失败："+err.Error())
		return nil
	}
	return dev
}

func makeRef(id string) pluginsdk.Ref {
	link := "https://open.spotify.com/track/" + id
	return pluginsdk.Ref{Provider: providerName, ID: id, PageURL: link, ShareText: link}
}
