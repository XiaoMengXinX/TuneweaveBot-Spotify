package main

import (
	"context"
	"errors"
	"io"

	"github.com/XiaoMengXinX/TuneweaveBot/pluginsdk"
)

// qualityBitrate 是优先音质（kbps），Free 账号会回落到更低码率。
const qualityBitrate = 256

// provider 实现 pluginsdk.Provider 及其搜索、歌词、元数据、归一化能力。
type provider struct{}

var errNotConfigured = pluginsdk.Fail(pluginsdk.CodeAuthRequired, "未配置 sp_dc，请用 /login spotify token 登录")

func (provider) Match(_ *pluginsdk.Context, text string) (*pluginsdk.Ref, error) {
	id := matchTrack(text)
	if id == "" {
		return nil, nil
	}
	ref := makeRef(id)
	return &ref, nil
}

func (provider) Canonicalize(_ *pluginsdk.Context, ref pluginsdk.Ref) (pluginsdk.Ref, error) {
	return makeRef(ref.ID), nil
}

// 兼容 go.mod 锁定的旧 SDK，发布构建使用最新 SDK。
func callContext(c *pluginsdk.Context) (context.Context, context.CancelFunc) {
	if host, ok := any(c).(interface {
		CallContext() (context.Context, context.CancelFunc)
	}); ok {
		return host.CallContext()
	}
	return context.WithCancel(context.Background())
}

func (provider) Resolve(c *pluginsdk.Context, ref pluginsdk.Ref) (*pluginsdk.Track, error) {
	if !client.configured() {
		return nil, errNotConfigured
	}
	if client.device == nil {
		return nil, pluginsdk.Fail(pluginsdk.CodeInternal, "Widevine 设备不可用，无法下载音频")
	}
	ctx, cancel := callContext(c)
	defer cancel()
	meta, err := getTrackOrFail(ctx, ref.ID)
	if err != nil {
		return nil, providerError(err)
	}

	sink, err := c.OpenMedia("m4a")
	if err != nil {
		return nil, err
	}
	opts := pluginsdk.DownloadOptions{Title: meta.Name, Album: meta.AlbumName}
	out := &countingWriter{w: sink}
	// token 被拒只会发生在 license 之前，此时尚未写入 sink，可以安全重试
	var bitrate int
	derr := client.withToken(ctx, func(ctx context.Context, auth WebAuth) (err error) {
		bitrate, err = DownloadAndDecrypt(ctx, c, client.http, auth, client.device, ref.ID, qualityBitrate, opts, out)
		return err
	})
	if derr != nil {
		_ = sink.Abort()
		return nil, providerError(derr)
	}
	if err := sink.Close(); err != nil {
		return nil, err
	}
	// 与其他 provider 一致报告平均码率（bps）；缺少时长时用格式标称码率
	if meta.DurationMs > 0 {
		bitrate = int(out.n * 8 * 1000 / int64(meta.DurationMs))
	}

	// 不设 Size：宿主以落盘后的明文文件大小为准。
	return &pluginsdk.Track{
		Ref:          makeRef(ref.ID),
		Title:        meta.Name,
		Artists:      meta.Artists,
		Album:        meta.AlbumName,
		DurationMS:   meta.DurationMs,
		CoverURL:     meta.CoverURL,
		AudioURL:     sink.Ref(),
		Ext:          "m4a",
		BitRate:      bitrate,
		ProviderName: displayName,
		TagFormat:    pluginsdk.TagFormatID3,
		TagPayload:   buildTags(ctx, meta),
	}, nil
}

// getTrackOrFail 把"曲目不存在"转成宿主可识别的 not_found 错误。
func getTrackOrFail(ctx context.Context, id string) (*apiTrack, error) {
	meta, err := client.getTrack(ctx, id)
	if errors.Is(err, errNotFound) {
		return nil, pluginsdk.Fail(pluginsdk.CodeNotFound, "track not found")
	}
	return meta, err
}

type countingWriter struct {
	w io.Writer
	n int64
}

func (c *countingWriter) Write(p []byte) (int, error) {
	n, err := c.w.Write(p)
	c.n += int64(n)
	return n, err
}

func (provider) Metadata(c *pluginsdk.Context, ref pluginsdk.Ref) (*pluginsdk.TrackSummary, error) {
	ctx, cancel := callContext(c)
	defer cancel()
	originalErr := errNotConfigured
	if client.configured() {
		meta, err := getTrackOrFail(ctx, ref.ID)
		if err == nil {
			return &pluginsdk.TrackSummary{
				Ref:        makeRef(ref.ID),
				Title:      meta.Name,
				Artists:    meta.Artists,
				Album:      meta.AlbumName,
				DurationMS: meta.DurationMs,
			}, nil
		}
		originalErr = providerError(err)
		if !errors.Is(err, errSpDCInvalid) {
			return nil, originalErr
		}
	}
	summary, err := client.publicMetadata(ctx, ref.ID, "")
	if errors.Is(err, errPublicTrack) {
		return nil, originalErr
	}
	return summary, err
}

func (provider) Search(c *pluginsdk.Context, keyword string, limit, offset int) ([]pluginsdk.TrackSummary, int, error) {
	if !client.configured() {
		return nil, 0, errNotConfigured
	}
	ctx, cancel := callContext(c)
	defer cancel()
	items, total, err := client.search(ctx, keyword, limit, offset)
	if err != nil {
		return nil, 0, providerError(err)
	}
	out := make([]pluginsdk.TrackSummary, 0, len(items))
	for _, it := range items {
		out = append(out, pluginsdk.TrackSummary{
			Ref:        makeRef(it.ID),
			Title:      it.Name,
			Artists:    it.Artists,
			Album:      it.AlbumName,
			DurationMS: it.DurationMs,
		})
	}
	return out, total, nil
}

func (provider) Lyrics(c *pluginsdk.Context, ref pluginsdk.Ref) (*pluginsdk.Lyric, error) {
	if !client.configured() {
		return nil, errNotConfigured
	}
	ctx, cancel := callContext(c)
	defer cancel()
	meta, err := getTrackOrFail(ctx, ref.ID)
	if err != nil {
		return nil, providerError(err)
	}
	lrc, err := client.lyrics(ctx, ref.ID)
	if err != nil {
		return nil, providerError(err)
	}
	return &pluginsdk.Lyric{
		LRC:     lrc,
		Title:   meta.Name,
		Artists: meta.Artists,
		Album:   meta.AlbumName,
	}, nil
}
