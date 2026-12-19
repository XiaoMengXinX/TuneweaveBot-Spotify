package main

import (
	"context"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/XiaoMengXinX/TuneweaveBot/pluginsdk"
)

const (
	metadataID = "4uLU6hMCjMI75M1A2tKUQC"
	embedPage  = `<script type="application/json" id="__NEXT_DATA__">{"props":{"pageProps":{"state":{"data":{"entity":{
		"type":"track","id":"` + metadataID + `","name":"A \u0026 B","duration":213560,
		"artists":[{"name":"Artist, One"},{"name":"Artist Two"}]
	}}}}}}</script>`
)

func TestMetadataPublic(t *testing.T) {
	origClient, origMint := client, mintWebToken
	t.Cleanup(func() { client, mintWebToken = origClient, origMint })
	expired := fmt.Errorf("expired: %w", errSpDCInvalid)
	mintWebToken = func(context.Context, *http.Client, string) (*WebTokenResult, error) {
		return nil, expired
	}
	want := &pluginsdk.TrackSummary{
		Ref: makeRef(metadataID), Title: "A & B", Artists: []string{"Artist, One", "Artist Two"}, DurationMS: 213560,
	}
	for _, tc := range []struct {
		name, cookie string
		status       int
		body         string
		wantErr      error
	}{
		{"unconfigured", "", 200, embedPage, nil},
		{"expired", "expired", 200, embedPage, nil},
		{"unavailable", "", 404, embedPage, errNotConfigured},
		{"missing data", "expired", 200, "<html></html>", providerError(expired)},
		{"wrong track", "", 200, strings.Replace(embedPage, metadataID, "2takcwOaAZWiXQijPHIx7B", 1), errNotConfigured},
		{"wrong type", "", 200, strings.Replace(embedPage, `"track"`, `"episode"`, 1), errNotConfigured},
		{"missing title", "", 200, strings.Replace(embedPage, `A \u0026 B`, " ", 1), errNotConfigured},
		{"missing artist", "", 200, strings.Replace(embedPage, "Artist Two", "", 1), errNotConfigured},
		{"missing duration", "", 200, strings.Replace(embedPage, "213560", "0", 1), errNotConfigured},
	} {
		t.Run(tc.name, func(t *testing.T) {
			hc := &http.Client{Transport: roundTripFunc(func(r *http.Request) *http.Response {
				if r.Method != http.MethodGet || r.URL.String() != "https://open.spotify.com/embed/track/"+metadataID {
					t.Fatalf("unexpected request: %s %s", r.Method, r.URL)
				}
				for _, h := range []string{"Cookie", "Authorization", "Client-Token"} {
					if r.Header.Get(h) != "" {
						t.Fatalf("unexpected header %s", h)
					}
				}
				return reply(tc.status, tc.body)
			})}
			client = newAPIClient(hc, tc.cookie, "", nil, memKV{})
			got, err := (provider{}).Metadata(nil, pluginsdk.Ref{ID: metadataID})
			if tc.wantErr != nil {
				if got != nil || !reflect.DeepEqual(err, tc.wantErr) {
					t.Fatalf("got (%+v, %v), want (nil, %v)", got, err, tc.wantErr)
				}
			} else if err != nil || !reflect.DeepEqual(got, want) {
				t.Fatalf("got (%+v, %v), want (%+v, nil)", got, err, want)
			}
		})
	}
}

func TestMetadataConfigured(t *testing.T) {
	orig := client
	t.Cleanup(func() { client = orig })
	for _, status := range []int{http.StatusOK, http.StatusNotFound} {
		client, _ = newTestClient(t, []string{"valid"}, func(token string, r *http.Request) *http.Response {
			if r.URL.String() != pathfinderURL || token != "valid" {
				t.Fatalf("unexpected request: %s", r.URL)
			}
			return reply(status, `{"data":{"trackUnion":{"id":"`+metadataID+`","name":"Track","albumOfTrack":{"name":"Album"}}}}`)
		})
		got, err := (provider{}).Metadata(nil, makeRef(metadataID))
		if status == http.StatusOK {
			if err != nil || got.Title != "Track" || got.Album != "Album" {
				t.Fatalf("got (%+v, %v)", got, err)
			}
		} else if got != nil || !reflect.DeepEqual(err, pluginsdk.Fail(pluginsdk.CodeNotFound, "track not found")) {
			t.Fatalf("got (%+v, %v), want track not found", got, err)
		}
	}
}
