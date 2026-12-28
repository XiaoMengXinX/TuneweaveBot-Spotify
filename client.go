package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	widevine "github.com/iyear/gowidevine"

	"github.com/XiaoMengXinX/TuneweaveBot/pluginsdk"
)

const (
	pathfinderURL = "https://api-partner.spotify.com/pathfinder/v2/query"
	lyricsBase    = "https://spclient.wg.spotify.com/color-lyrics/v2/track/"

	getTrackOp     = "getTrack"
	getTrackHash   = "612585ae06ba435ad26369870deaae23b5c8800a256cd8a57e08eddc25a37294"
	findTracksOp   = "findTracks"
	findTracksHash = "755858df4daab8d212980b02a81dcf8c9a58447de318b59d07c4651a1d0450b9"
)

// apiClient 用 sp_dc cookie 换取的 web-player token 访问 Spotify。
// 元数据/搜索走 Pathfinder GQL，歌词走 color-lyrics，音频走 Widevine（widevine.go）。
type apiClient struct {
	http   *http.Client
	spDC   string
	market string
	device *widevine.Device
	kv     kvStore

	log func(level, message string) // 宿主日志，由 initPlugin 设置
}

// kvStore 是宿主 KV，用于在实例间共享登录和限流状态。
type kvStore interface {
	KVList() ([]string, error)
	KVDelete(key string) error
	KVGet(key string) ([]byte, bool, error)
	KVSet(key string, value []byte) error
	KVCompareAndSwap(key string, old, value []byte) (bool, error)
}

func newAPIClient(hc *http.Client, spDC, market string, device *widevine.Device, kv kvStore) *apiClient {
	if market == "" {
		market = "US"
	}
	return &apiClient{http: hc, spDC: strings.TrimSpace(spDC), market: market, device: device, kv: kv}
}

const (
	tokenKVKey    = "web_token"
	refreshWindow = time.Minute
)

// mintWebToken 用 sp_dc 换取新的 web-player token，测试中可替换。
var mintWebToken = WebTokenFromCookie

// cachedToken 是存进 KV 的 web token。下载在临时实例中进行，不共享就要每首歌重新换一次。
type cachedToken struct {
	Auth       WebAuth          `json:"auth"`
	ExpiresAt  time.Time        `json:"expires_at"`
	Invalid    bool             `json:"invalid,omitempty"`
	Owner      string           `json:"owner"`                // sp_dc 指纹
	Refreshing map[string]int64 `json:"refreshing,omitempty"` // 各账号正在进行的刷新租约
}

func (c *apiClient) tokenOwner() string {
	sum := sha256.Sum256([]byte(c.spDC))
	return hex.EncodeToString(sum[:8])
}

func tokenFresh(expiry time.Time) bool { return time.Now().Before(expiry.Add(-refreshWindow)) }

func (c *apiClient) configured() bool { return c.spDC != "" }

// webAuth 返回缓存的 web-player 凭据，临近过期时刷新。
func (c *apiClient) webAuth(ctx context.Context) (WebAuth, error) {
	return c.cachedAuth(ctx, false, "")
}

// 登录检查可复查已失效的 cookie。请求被拒时，只跳过被拒的那枚 token。
func (c *apiClient) cachedAuth(ctx context.Context, recheck bool, rejected string) (WebAuth, error) {
	owner := c.tokenOwner()
	var waiting bool
	for {
		if err := ctx.Err(); err != nil {
			return WebAuth{}, err
		}
		cached, raw, err := c.readToken()
		if err != nil {
			return WebAuth{}, err
		}
		now := time.Now()
		if cached.Refreshing[owner] > now.UnixNano() {
			select {
			case <-ctx.Done():
				return WebAuth{}, ctx.Err()
			case <-time.After(100 * time.Millisecond):
			}
			waiting = true
			continue
		}
		if waiting && cached.Owner != "" && cached.Owner != owner && cached.Refreshing[owner] == 0 {
			return WebAuth{}, errors.New("等待刷新期间登录账号已变更")
		}
		if cached.Owner == owner {
			if cached.Invalid && !recheck {
				return WebAuth{}, errSpDCInvalid
			}
			if cached.Auth.Bearer != "" && cached.Auth.Bearer != rejected && tokenFresh(cached.ExpiresAt) {
				return cached.Auth, nil
			}
		}
		// 用提前刷新的时间窗口限制 mint，实例中断后其他实例可接管。
		until := now.Add(refreshWindow)
		if cached.Refreshing == nil {
			cached.Refreshing = make(map[string]int64)
		}
		maps.DeleteFunc(cached.Refreshing, func(_ string, end int64) bool { return end <= now.UnixNano() })
		cached.Refreshing[owner] = until.UnixNano()
		ok, err := c.swapToken(raw, cached)
		if err != nil {
			return WebAuth{}, err
		}
		if ok {
			return c.refreshAuth(ctx, owner, until)
		}
	}
}

func (c *apiClient) readToken() (cachedToken, []byte, error) {
	raw, found, err := c.kv.KVGet(tokenKVKey)
	var cached cachedToken
	if found && json.Unmarshal(raw, &cached) != nil {
		cached = cachedToken{}
	}
	return cached, raw, err
}

func (c *apiClient) swapToken(raw []byte, next cachedToken) (bool, error) {
	data, err := json.Marshal(next)
	if err != nil {
		return false, err
	}
	return c.kv.KVCompareAndSwap(tokenKVKey, raw, data)
}

func (c *apiClient) refreshAuth(ctx context.Context, owner string, until time.Time) (WebAuth, error) {
	ctx, cancel := context.WithDeadline(ctx, until)
	defer cancel()
	var result *cachedToken
	defer func() {
		if err := c.finishRefresh(owner, until.UnixNano(), result); err != nil {
			c.logf(pluginsdk.LevelWarn, "保存登录状态失败：%v", err)
		}
	}()
	next, err := c.mint(ctx)
	if ctx.Err() != nil {
		return WebAuth{}, ctx.Err()
	}
	if err == nil || next.Invalid {
		result = &next
	}
	return next.Auth, err
}

// 登录提交会替换整条记录。只发布当前租约的结果，并保留其他账号的在途刷新。
func (c *apiClient) finishRefresh(owner string, until int64, result *cachedToken) error {
	for {
		cached, raw, err := c.readToken()
		if err != nil || cached.Refreshing[owner] != until {
			return err
		}
		delete(cached.Refreshing, owner)
		if result != nil {
			result.Refreshing = cached.Refreshing
			cached = *result
		}
		if ok, err := c.swapToken(raw, cached); err != nil || ok {
			return err
		}
	}
}

func (c *apiClient) mint(ctx context.Context) (cachedToken, error) {
	wt, err := mintWebToken(ctx, c.http, c.spDC)
	if wt != nil {
		c.logf(pluginsdk.LevelDebug, "获取 Web Token：%s", strings.Join(wt.Steps, "；"))
	}
	token := cachedToken{Owner: c.tokenOwner()}
	if err != nil {
		token.Invalid = errors.Is(err, errSpDCInvalid)
		return token, err
	}
	if wt.TOTPWarning != "" {
		c.logf(pluginsdk.LevelWarn, "%s", wt.TOTPWarning)
	}
	token.Auth = WebAuth{Bearer: wt.AccessToken, ClientToken: wt.ClientToken}
	if wt.ExpiresAtMs > 0 {
		token.ExpiresAt = time.UnixMilli(wt.ExpiresAtMs)
	} else {
		token.ExpiresAt = time.Now().Add(30 * time.Minute)
	}
	return token, nil
}

var (
	// errSpDCInvalid 表示 /api/token 判定 sp_dc 无效（TOTP 正确时返回 401，或只给匿名 token）。
	// 这是判定未登录的唯一依据，其余失败（网络、TOTP 密钥错误、业务接口报错等）都与登录状态无关。
	errSpDCInvalid = errors.New("sp_dc 已失效")
	// errTokenRejected 标记请求可能因 token 失效被拒，withToken 据此换新 token 重试一次。
	errTokenRejected = errors.New("token 被拒")
)

// tokenRejected 判断状态码是否可能由 token 失效引起（400/401）。
func tokenRejected(status int) bool {
	return status == http.StatusBadRequest || status == http.StatusUnauthorized
}

func rejectedErr(what string, status int) error {
	return fmt.Errorf("%s HTTP %d: %w", what, status, errTokenRejected)
}

// 可选请求和刷新重试给返回结果留出最后一秒。
const returnReserve = time.Second

func optionalContext(ctx context.Context) (context.Context, context.CancelFunc) {
	if deadline, ok := ctx.Deadline(); ok {
		return context.WithDeadline(ctx, deadline.Add(-returnReserve))
	}
	return context.WithCancel(ctx)
}

// withToken 用当前 web-player token 执行 do；token 被拒时换新 token 重试一次。
// 刷新后仍被拒绝时按普通错误返回，不影响登录状态。
func (c *apiClient) withToken(ctx context.Context, do func(context.Context, WebAuth) error) error {
	auth, err := c.webAuth(ctx)
	if err != nil {
		return err
	}
	if err = do(ctx, auth); !errors.Is(err, errTokenRejected) {
		return err
	}
	if cause := ctx.Err(); cause != nil {
		return cause
	}
	rejection := err
	retryCtx, cancel := optionalContext(ctx)
	defer cancel()
	if retryCtx.Err() != nil {
		c.logf(pluginsdk.LevelDebug, "剩余时间不足，跳过 Web Token 刷新重试")
		return rejection
	}
	c.logf(pluginsdk.LevelDebug, "%s，刷新 Web Token 后重试", strings.TrimSuffix(err.Error(), ": "+errTokenRejected.Error()))
	auth, err = c.cachedAuth(retryCtx, false, auth.Bearer)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if errors.Is(retryCtx.Err(), context.DeadlineExceeded) {
		return rejection
	}
	if err != nil {
		return err
	}
	if err = do(retryCtx, auth); errors.Is(err, errTokenRejected) {
		return fmt.Errorf("%s（刷新 Web Token 后重试仍被拒绝）", strings.TrimSuffix(err.Error(), ": "+errTokenRejected.Error()))
	}
	return err
}

func (c *apiClient) logf(level, format string, args ...any) {
	if c.log != nil {
		c.log(level, fmt.Sprintf(format, args...))
	}
}

// pathfinderQuery 访问 Pathfinder GQL。web-player token 调用公开 Web API 会被 429。
func (c *apiClient) pathfinderQuery(ctx context.Context, operation, hash string, variables map[string]any, out any) error {
	return c.withToken(ctx, func(ctx context.Context, auth WebAuth) error {
		return c.pathfinderOnce(ctx, auth, operation, hash, variables, out)
	})
}

func (c *apiClient) pathfinderOnce(ctx context.Context, auth WebAuth, operation, hash string, variables map[string]any, out any) error {
	payload := map[string]any{
		"variables":     variables,
		"operationName": operation,
		"extensions": map[string]any{
			"persistedQuery": map[string]any{"version": 1, "sha256Hash": hash},
		},
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, pathfinderURL, bytes.NewReader(body))
	if err != nil {
		return err
	}
	ApplyWebAuthHeaders(req, auth)
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return err
	}
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusNotFound:
		return errNotFound
	case http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden:
		return rejectedErr("pathfinder "+operation, resp.StatusCode)
	default:
		return fmt.Errorf("pathfinder %s HTTP %d", operation, resp.StatusCode)
	}
	if out != nil {
		return json.Unmarshal(data, out)
	}
	return nil
}

var errNotFound = fmt.Errorf("资源不存在")

// apiTrack 是曲目的内部统一结构（由 Pathfinder 响应转换而来）。
type apiTrack struct {
	ID          string
	Name        string
	DurationMs  int
	Artists     []string
	AlbumName   string
	CoverURL    string
	TrackNumber int
	TrackTotal  int
	ReleaseDate string
	Copyright   string
}

// pathfinderTrack 对应 Pathfinder trackUnion / 搜索命中的 track 结构，只取所需字段。
type pathfinderTrack struct {
	ID       string `json:"id"`
	URI      string `json:"uri"`
	Name     string `json:"name"`
	Duration struct {
		TotalMilliseconds int `json:"totalMilliseconds"`
	} `json:"duration"`
	FirstArtist  struct{ Items []pathfinderArtist } `json:"firstArtist"`
	OtherArtists struct{ Items []pathfinderArtist } `json:"otherArtists"`
	Artists      struct{ Items []pathfinderArtist } `json:"artists"`
	TrackNumber  int                                `json:"trackNumber"`
	Album        struct {
		ID   string `json:"id"`
		URI  string `json:"uri"`
		Name string `json:"name"`
		Date struct {
			IsoString string `json:"isoString"`
			Precision string `json:"precision"`
		} `json:"date"`
		Copyright struct {
			Items []struct {
				Text string `json:"text"`
				Type string `json:"type"`
			} `json:"items"`
		} `json:"copyright"`
		Tracks struct {
			TotalCount int `json:"totalCount"`
		} `json:"tracks"`
		CoverArt struct {
			Sources []struct {
				URL    string `json:"url"`
				Width  int    `json:"width"`
				Height int    `json:"height"`
			} `json:"sources"`
		} `json:"coverArt"`
	} `json:"albumOfTrack"`
}

type pathfinderArtist struct {
	URI     string `json:"uri"`
	Profile struct {
		Name string `json:"name"`
	} `json:"profile"`
}

// toAPITrack 把 Pathfinder 曲目转为内部结构。封面取最大一张。
func (p pathfinderTrack) toAPITrack() apiTrack {
	artists := make([]string, 0, len(p.FirstArtist.Items)+len(p.OtherArtists.Items))
	src := append(append([]pathfinderArtist{}, p.FirstArtist.Items...), p.OtherArtists.Items...)
	if len(src) == 0 {
		src = p.Artists.Items
	}
	for _, a := range src {
		if a.Profile.Name != "" {
			artists = append(artists, a.Profile.Name)
		}
	}
	cover := ""
	bestArea := -1
	for _, s := range p.Album.CoverArt.Sources {
		if area := s.Width * s.Height; area > bestArea {
			bestArea, cover = area, s.URL
		}
	}
	return apiTrack{
		ID:         pathfinderID(p.ID, p.URI),
		Name:       p.Name,
		DurationMs: p.Duration.TotalMilliseconds,
		Artists:    artists,
		AlbumName:  p.Album.Name,
		CoverURL:   cover,

		TrackNumber: p.TrackNumber,
		TrackTotal:  p.Album.Tracks.TotalCount,
		ReleaseDate: releaseDate(p.Album.Date.IsoString, p.Album.Date.Precision),
		Copyright:   phonogramCopyright(p.Album.Copyright.Items),
	}
}

// releaseDate 按精度截取 ISO 时间，得到 YYYY、YYYY-MM 或 YYYY-MM-DD。
func releaseDate(iso, precision string) string {
	n := map[string]int{"YEAR": 4, "MONTH": 7}[precision]
	if n == 0 {
		n = 10
	}
	if len(iso) < n {
		return ""
	}
	return iso[:n]
}

// phonogramCopyright 取录音版权（P），统一以 ℗ 开头。
func phonogramCopyright(items []struct {
	Text string `json:"text"`
	Type string `json:"type"`
}) string {
	for _, it := range items {
		if it.Type != "P" {
			continue
		}
		text := strings.TrimSpace(strings.Replace(it.Text, "(P)", "℗", 1))
		if !strings.HasPrefix(text, "℗") {
			text = "℗ " + text
		}
		return text
	}
	return ""
}

// pathfinderID 优先用 id 字段，缺失时从 "spotify:track:<id>" URI 末段取。
func pathfinderID(id, uri string) string {
	if id != "" {
		return id
	}
	if i := strings.LastIndex(uri, ":"); i >= 0 {
		return uri[i+1:]
	}
	return ""
}

func pathfinderFailure(action string, raw json.RawMessage) error {
	var detail struct {
		Message    string
		Extensions struct{ Code string }
	}
	message := "Pathfinder " + action + "失败"
	if json.Unmarshal(raw, &detail) == nil {
		if code := detail.Extensions.Code; code != "" {
			message += " " + code
		}
		if detail.Message != "" {
			message += " " + detail.Message
		}
	}
	return errors.New(message)
}

func (c *apiClient) getTrack(ctx context.Context, id string) (*apiTrack, error) {
	var resp struct {
		Errors []json.RawMessage `json:"errors"`
		Data   struct {
			Track pathfinderTrack `json:"trackUnion"`
		} `json:"data"`
	}
	if err := c.pathfinderQuery(ctx, getTrackOp, getTrackHash, map[string]any{"uri": "spotify:track:" + id}, &resp); err != nil {
		return nil, err
	}
	t := resp.Data.Track.toAPITrack()
	if t.ID == "" {
		if len(resp.Errors) != 0 {
			return nil, pathfinderFailure("getTrack 查询", resp.Errors[0])
		}
		return nil, errNotFound
	}
	return &t, nil
}

func (c *apiClient) search(ctx context.Context, keyword string, limit, offset int) ([]apiTrack, int, error) {
	var resp struct {
		Errors []json.RawMessage `json:"errors"`
		Data   struct {
			SearchV2 struct {
				TracksV2 struct {
					Items []struct {
						Item struct {
							Data pathfinderTrack `json:"data"`
						} `json:"item"`
					} `json:"items"`
					TotalCount int `json:"totalCount"`
				} `json:"tracksV2"`
			} `json:"searchV2"`
		} `json:"data"`
	}
	vars := map[string]any{"query": strings.TrimSpace(keyword), "limit": limit, "offset": offset}
	if err := c.pathfinderQuery(ctx, findTracksOp, findTracksHash, vars, &resp); err != nil {
		return nil, 0, err
	}
	raw := resp.Data.SearchV2.TracksV2.Items
	if len(resp.Errors) != 0 && raw == nil {
		return nil, 0, pathfinderFailure("搜索", resp.Errors[0])
	}
	items := make([]apiTrack, 0, len(raw))
	for _, it := range raw {
		t := it.Item.Data.toAPITrack()
		if t.ID != "" {
			items = append(items, t)
		}
	}
	return items, resp.Data.SearchV2.TracksV2.TotalCount, nil
}

// lyrics 取 color-lyrics 歌词，拼成 LRC。无歌词或未同步时返回空串。
func (c *apiClient) lyrics(ctx context.Context, id string) (lrc string, err error) {
	err = c.withToken(ctx, func(ctx context.Context, auth WebAuth) error {
		lrc, err = c.lyricsOnce(ctx, auth, id)
		return err
	})
	return lrc, err
}

func (c *apiClient) lyricsOnce(ctx context.Context, auth WebAuth, id string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, lyricsBase+url.PathEscape(id)+"?format=json&market="+c.market, nil)
	if err != nil {
		return "", err
	}
	ApplyWebAuthHeaders(req, auth)
	resp, err := c.http.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	data, readErr := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusForbidden, http.StatusNotFound: // 无歌词
		return "", nil
	case http.StatusBadRequest, http.StatusUnauthorized:
		return "", rejectedErr("lyrics", resp.StatusCode)
	default:
		return "", fmt.Errorf("歌词请求返回 HTTP %d", resp.StatusCode)
	}
	if readErr != nil {
		return "", fmt.Errorf("读取歌词响应失败：%w", readErr)
	}
	var result struct {
		Lyrics struct {
			SyncType string `json:"syncType"`
			Lines    []struct {
				StartTimeMs string `json:"startTimeMs"`
				Words       string `json:"words"`
			} `json:"lines"`
		} `json:"lyrics"`
	}
	if err := json.Unmarshal(data, &result); err != nil {
		return "", fmt.Errorf("解析歌词响应失败：%w", err)
	}
	synced := !strings.EqualFold(strings.TrimSpace(result.Lyrics.SyncType), "UNSYNCED")
	var b strings.Builder
	for _, line := range result.Lyrics.Lines {
		words := strings.TrimSpace(line.Words)
		if words == "" {
			continue
		}
		if synced {
			if ms, err := strconv.ParseInt(strings.TrimSpace(line.StartTimeMs), 10, 64); err == nil && ms >= 0 {
				b.WriteString(lrcTimestamp(ms))
			}
		}
		b.WriteString(words)
		b.WriteByte('\n')
	}
	return b.String(), nil
}

func lrcTimestamp(ms int64) string {
	m := ms / 60000
	s := (ms % 60000) / 1000
	cs := (ms % 1000) / 10
	return fmt.Sprintf("[%02d:%02d.%02d]", m, s, cs)
}
