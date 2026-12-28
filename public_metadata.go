package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"

	"github.com/XiaoMengXinX/TuneweaveBot/pluginsdk"
)

var embedDataScript = regexp.MustCompile(`<script\b[^>]*\sid=["']__NEXT_DATA__["'][^>]*>`)

func (provider) Release(c *pluginsdk.Context, ref pluginsdk.Ref, locale string) (*pluginsdk.Track, error) {
	ctx, cancel := callContext(c)
	defer cancel()
	return client.publicTrack(ctx, ref.ID, locale)
}

func (provider) Recording(c *pluginsdk.Context, ref pluginsdk.Ref, locale string) (*pluginsdk.TrackSummary, error) {
	ctx, cancel := callContext(c)
	defer cancel()
	return client.publicMetadata(ctx, ref.ID, locale)
}

func (c *apiClient) publicMetadata(ctx context.Context, id, locale string) (*pluginsdk.TrackSummary, error) {
	t, err := c.publicTrack(ctx, id, locale)
	if err != nil {
		return nil, err
	}
	return &pluginsdk.TrackSummary{Ref: t.Ref, Title: t.Title, Artists: t.Artists, DurationMS: t.DurationMS}, nil
}

var errPublicTrack = pluginsdk.Fail(pluginsdk.CodeNoResult, "Spotify未返回公开曲目信息")

func (c *apiClient) publicTrack(ctx context.Context, id, locale string) (*pluginsdk.Track, error) {
	if !spotifyID.MatchString(id) {
		return nil, errPublicTrack
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://open.spotify.com/embed/track/"+id, nil)
	if err != nil {
		return nil, err
	}
	if locale != "" {
		req.URL.RawQuery = "locale=" + url.QueryEscape(locale)
		req.Header.Set("Accept-Language", locale)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, providerError(err)
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusTooManyRequests:
		return nil, providerError(errRateLimited)
	case http.StatusNotFound:
		return nil, errPublicTrack
	case http.StatusOK:
	default:
		return nil, pluginsdk.Fail(pluginsdk.CodeInternal, fmt.Sprintf("获取公开曲目信息失败（HTTP %d）", resp.StatusCode))
	}
	page, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return nil, err
	}
	track := parseEmbedMetadata(page, id)
	if track == nil {
		return nil, errPublicTrack
	}
	return track, nil
}

func parseEmbedMetadata(page []byte, id string) *pluginsdk.Track {
	start := embedDataScript.FindIndex(page)
	if start == nil {
		return nil
	}
	data, _, ok := bytes.Cut(page[start[1]:], []byte("</script>"))
	if !ok {
		return nil
	}
	var payload struct {
		Props struct {
			PageProps struct {
				State struct {
					Data struct {
						Entity struct {
							Type           string
							ID             string
							Name           string
							Duration       int
							Artists        []struct{ Name string }
							ReleaseDate    struct{ ISOString string }
							VisualIdentity struct {
								Image []struct {
									URL      string
									MaxWidth int
								}
							}
						}
					}
				}
			}
		}
	}
	if json.Unmarshal(data, &payload) != nil {
		return nil
	}
	track := payload.Props.PageProps.State.Data.Entity
	title := strings.TrimSpace(track.Name)
	if track.Type != "track" || track.ID != id || title == "" || track.Duration <= 0 || len(track.Artists) == 0 {
		return nil
	}
	artists := make([]string, len(track.Artists))
	for i, artist := range track.Artists {
		artists[i] = strings.TrimSpace(artist.Name)
		if artists[i] == "" {
			return nil
		}
	}
	var cover string
	var width int
	for _, image := range track.VisualIdentity.Image {
		if image.MaxWidth > 0 && (width == 0 || image.MaxWidth < width) && strings.HasPrefix(image.URL, "https://") {
			cover, width = image.URL, image.MaxWidth
		}
	}
	date, _, _ := strings.Cut(track.ReleaseDate.ISOString, "T")
	return &pluginsdk.Track{
		CoverURL: cover, Extra: map[string]string{"release_date": date},
		Ref:        makeRef(id),
		Title:      title,
		Artists:    artists,
		DurationMS: track.Duration,
	}
}
