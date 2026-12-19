package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"regexp"
	"strings"

	"github.com/XiaoMengXinX/TuneweaveBot/pluginsdk"
)

var embedDataScript = regexp.MustCompile(`<script\b[^>]*\sid=["']__NEXT_DATA__["'][^>]*>`)

// publicMetadata 只读取公开 embed 页，无法确认曲目信息时由 Metadata 保留原登录错误。
func (c *apiClient) publicMetadata(ctx context.Context, id string) *pluginsdk.TrackSummary {
	if !spotifyID.MatchString(id) {
		return nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://open.spotify.com/embed/track/"+id, nil)
	if err != nil {
		return nil
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil
	}
	page, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return nil
	}
	return parseEmbedMetadata(page, id)
}

func parseEmbedMetadata(page []byte, id string) *pluginsdk.TrackSummary {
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
							Type     string
							ID       string
							Name     string
							Duration int
							Artists  []struct{ Name string }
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
	return &pluginsdk.TrackSummary{
		Ref:        makeRef(id),
		Title:      title,
		Artists:    artists,
		DurationMS: track.Duration,
	}
}
