package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/iotest"
	"testing/synctest"
	"time"
)

type memKV map[string][]byte

func (m memKV) KVDelete(key string) error              { delete(m, key); return nil }
func (m memKV) KVList() ([]string, error)              { return slices.Collect(maps.Keys(m)), nil }
func (m memKV) KVGet(key string) ([]byte, bool, error) { v, ok := m[key]; return v, ok, nil }
func (m memKV) KVSet(key string, value []byte) error   { m[key] = value; return nil }
func (m memKV) KVCompareAndSwap(key string, old, value []byte) (bool, error) {
	if !bytes.Equal(m[key], old) {
		return false, nil
	}
	m[key] = value
	return true, nil
}

type sharedKV struct {
	memKV
	mu sync.Mutex
}

func (m *sharedKV) KVGet(key string) ([]byte, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.memKV.KVGet(key)
}

func (m *sharedKV) KVCompareAndSwap(key string, old, value []byte) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.memKV.KVCompareAndSwap(key, old, value)
}

type roundTripFunc func(*http.Request) *http.Response

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r), nil }

func reply(status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body)), Header: http.Header{}}
}

// newTestClient 依次发放 tokens 中的 token；respond 按请求携带的 token 决定响应。
func newTestClient(t *testing.T, tokens []string, respond func(token string, r *http.Request) *http.Response) (*apiClient, *int) {
	t.Helper()
	minted := 0
	orig := mintWebToken
	mintWebToken = func(context.Context, *http.Client, string) (*WebTokenResult, error) {
		tok := tokens[min(minted, len(tokens)-1)]
		minted++
		return &WebTokenResult{AccessToken: tok}, nil
	}
	t.Cleanup(func() { mintWebToken = orig })
	hc := &http.Client{Transport: roundTripFunc(func(r *http.Request) *http.Response {
		return respond(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "), r)
	})}
	return newAPIClient(hc, "dc", "US", nil, memKV{}), &minted
}

func TestRejectedTokenIsRefreshedOnce(t *testing.T) {
	c, minted := newTestClient(t, []string{"stale", "fresh"}, func(token string, _ *http.Request) *http.Response {
		if token == "fresh" {
			return reply(http.StatusOK, `{"data":{}}`)
		}
		return reply(http.StatusUnauthorized, "")
	})
	if err := c.pathfinderQuery(context.Background(), "op", "hash", nil, nil); err != nil {
		t.Fatalf("换新 token 后应成功: %v", err)
	}
	if *minted != 2 {
		t.Fatalf("minted = %d, want 2", *minted)
	}
}

// 新 token 有效且非匿名时仍失败：普通错误，不判定 sp_dc 失效，只重试一次。
func TestPersistentRejectionStopsAfterRetry(t *testing.T) {
	c, minted := newTestClient(t, []string{"a", "b", "c"}, func(string, *http.Request) *http.Response {
		return reply(http.StatusForbidden, `{"error":"forbidden"}`)
	})
	var logs []string
	c.log = func(level, msg string) {
		if level != "debug" || strings.Contains(msg, "刷新 Web Token 后重试") {
			logs = append(logs, level+": "+msg)
		}
	}
	err := c.pathfinderQuery(context.Background(), "getTrack", "hash", nil, nil)
	if err == nil || errors.Is(err, errSpDCInvalid) || errors.Is(err, errTokenRejected) || *minted != 2 {
		t.Fatalf("err = %v, minted = %d", err, *minted)
	}
	if !strings.Contains(err.Error(), "pathfinder getTrack HTTP 403") || !strings.Contains(err.Error(), "重试仍被拒绝") || strings.Contains(err.Error(), "forbidden") {
		t.Errorf("err = %v", err)
	}
	if len(logs) != 1 || !strings.HasPrefix(logs[0], "debug: ") || !strings.Contains(logs[0], "HTTP 403") ||
		strings.Contains(strings.Join(logs, " "), "forbidden") {
		t.Errorf("logs = %q", logs)
	}
}

// color-lyrics 用 403 表示没有歌词，不应触发换 token。
func TestLyricsForbiddenMeansNoLyrics(t *testing.T) {
	c, minted := newTestClient(t, []string{"a", "b"}, func(string, *http.Request) *http.Response {
		return reply(http.StatusForbidden, "")
	})
	lrc, err := c.lyrics(context.Background(), "id")
	if err != nil || lrc != "" || *minted != 1 {
		t.Fatalf("lrc = %q, err = %v, minted = %d", lrc, err, *minted)
	}
}

func TestTrackPlaybackRejectionStatuses(t *testing.T) {
	for _, status := range []int{http.StatusBadRequest, http.StatusUnauthorized} {
		c, _ := newTestClient(t, []string{"a"}, func(string, *http.Request) *http.Response {
			return reply(status, "")
		})
		_, err := resolveMP4Files(context.Background(), c.http, WebAuth{Bearer: "a"}, "id")
		if !errors.Is(err, errTokenRejected) || !strings.Contains(err.Error(), "track-playback HTTP") {
			t.Fatalf("status %d: err = %v, want errTokenRejected", status, err)
		}
	}
}

// 400 同样换新 token 重试，仍失败时错误带有接口与状态码。
func TestBadRequestRefreshesToken(t *testing.T) {
	c, minted := newTestClient(t, []string{"stale", "fresh"}, func(token string, _ *http.Request) *http.Response {
		if token == "fresh" {
			return reply(http.StatusOK, `{"lyrics":{"syncType":"UNSYNCED","lines":[]}}`)
		}
		return reply(http.StatusBadRequest, "")
	})
	if _, err := c.lyrics(context.Background(), "id"); err != nil || *minted != 2 {
		t.Fatalf("err = %v, minted = %d", err, *minted)
	}

	c, _ = newTestClient(t, []string{"a", "b"}, func(string, *http.Request) *http.Response {
		return reply(http.StatusBadRequest, "")
	})
	err := c.pathfinderQuery(context.Background(), "getTrack", "hash", nil, nil)
	if err == nil || errors.Is(err, errSpDCInvalid) || !strings.Contains(err.Error(), "pathfinder getTrack HTTP 400") {
		t.Fatalf("err = %v", err)
	}
}

// 换 token 时 sp_dc 失效直接返回 errSpDCInvalid，由 handle 转为 auth_required。
func TestInvalidSpDCDuringRetry(t *testing.T) {
	orig := mintWebToken
	t.Cleanup(func() { mintWebToken = orig })
	calls := 0
	mintWebToken = func(context.Context, *http.Client, string) (*WebTokenResult, error) {
		calls++
		if calls == 1 {
			return &WebTokenResult{AccessToken: "old"}, nil
		}
		return nil, errSpDCInvalid
	}
	hc := &http.Client{Transport: roundTripFunc(func(*http.Request) *http.Response { return reply(http.StatusUnauthorized, "") })}
	c := newAPIClient(hc, "dc", "US", nil, memKV{})
	if err := c.pathfinderQuery(context.Background(), "getTrack", "hash", nil, nil); !errors.Is(err, errSpDCInvalid) {
		t.Fatalf("err = %v, want errSpDCInvalid", err)
	}
}

func TestAuthStatus(t *testing.T) {
	origMint, origClient := mintWebToken, client
	t.Cleanup(func() { mintWebToken, client = origMint, origClient })
	for _, c := range []struct {
		name    string
		mintErr error
		authed  bool
		wantErr bool
	}{
		{"valid", nil, true, false},
		{"invalid sp_dc", fmt.Errorf("%w: /api/token 返回匿名 token", errSpDCInvalid), false, false},
		{"network", errors.New("server-time: timeout"), false, true},
	} {
		mintWebToken = func(context.Context, *http.Client, string) (*WebTokenResult, error) {
			if c.mintErr != nil {
				return nil, c.mintErr
			}
			return &WebTokenResult{AccessToken: "t"}, nil
		}
		client = newAPIClient(http.DefaultClient, "dc", "US", nil, memKV{})
		out, err := authenticator{}.Status(nil)
		if (err != nil) != c.wantErr {
			t.Fatalf("%s: err = %v", c.name, err)
		}
		if err == nil && out.Authenticated != c.authed {
			t.Fatalf("%s: status = %+v", c.name, out)
		}
	}
}

// 按实测行为分类 /api/token：TOTP 先于 sp_dc 校验，400 是 TOTP 错误，401 与匿名 token 才是 sp_dc 无效。
func TestWebTokenFromCookieClassifiesErrors(t *testing.T) {
	for _, c := range []struct {
		name        string
		token       func() (*http.Response, error)
		wantInvalid bool
		wantMsg     string
	}{
		{"401 invalid sp_dc", func() (*http.Response, error) { return reply(http.StatusUnauthorized, "denied"), nil }, true, "HTTP 401"},
		{"anonymous", func() (*http.Response, error) {
			return reply(http.StatusOK, `{"accessToken":"x","isAnonymous":true}`), nil
		}, true, "匿名"},
		{"400 wrong totp", func() (*http.Response, error) { return reply(http.StatusBadRequest, "Unauthorized request"), nil }, false, "拒绝 TOTP"},
		{"500", func() (*http.Response, error) { return reply(http.StatusInternalServerError, ""), nil }, false, "HTTP 500"},
		{"bad body", func() (*http.Response, error) { return reply(http.StatusOK, `{"accessToken":"sensitive"`), nil }, false, "无法解析"},
		{"truncated", func() (*http.Response, error) {
			return &http.Response{StatusCode: 200, Body: io.NopCloser(iotest.ErrReader(io.ErrUnexpectedEOF))}, nil
		}, false, "unexpected EOF"},
		{"network", func() (*http.Response, error) { return nil, context.DeadlineExceeded }, false, "context deadline exceeded"},
		{"redirect", func() (*http.Response, error) {
			return nil, errors.New("invalid Location: https://example.com/?token=sensitive")
		}, false, "获取 Web Token 失败"},
	} {
		hc := &http.Client{Transport: transportFunc(func(r *http.Request) (*http.Response, error) {
			switch r.URL.Path {
			case "/api/server-time":
				return reply(http.StatusOK, `{"serverTime":1700000000}`), nil
			case "/api/token":
				return c.token()
			}
			return reply(http.StatusNotFound, ""), nil
		})}
		_, err := WebTokenFromCookie(context.Background(), hc, "dc")
		if err == nil || errors.Is(err, errSpDCInvalid) != c.wantInvalid || !strings.Contains(err.Error(), c.wantMsg) || strings.Contains(err.Error(), "sensitive") {
			t.Errorf("%s: err = %v, want invalid=%v containing %q", c.name, err, c.wantInvalid, c.wantMsg)
		}
	}
}

// 成功换取时记录步骤（不含凭据内容），并带出 TOTP 版本过期提示。
func TestWebTokenStepsAndTOTPWarning(t *testing.T) {
	hc := &http.Client{Transport: transportFunc(func(r *http.Request) (*http.Response, error) {
		switch r.URL.Path {
		case "/api/server-time":
			return reply(http.StatusOK, `{"serverTime":1700000000}`), nil
		case "/api/token":
			return reply(http.StatusOK, `{"accessToken":"secret-token","clientId":"","isAnonymous":false,"accessTokenExpirationTimestampMs":1700003600000,"totpVerExpired":"error","totpValidUntil":"2025-10-18T09:00:00.000Z"}`), nil
		}
		return reply(http.StatusNotFound, ""), nil
	})}
	res, err := WebTokenFromCookie(context.Background(), hc, "cookie-value")
	if err != nil {
		t.Fatal(err)
	}
	steps := strings.Join(res.Steps, "\n")
	if strings.Contains(steps, "secret-token") || strings.Contains(steps, "cookie-value") {
		t.Fatalf("步骤日志包含凭据: %s", steps)
	}
	if !strings.Contains(steps, "来源 内置") || !strings.Contains(res.TOTPWarning, "已过期") {
		t.Fatalf("steps = %s, warning = %q", steps, res.TOTPWarning)
	}
}

type transportFunc func(*http.Request) (*http.Response, error)

func (f transportFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestRejectedCookieIsRecheckedOnlyByStatus(t *testing.T) {
	orig := mintWebToken
	t.Cleanup(func() { mintWebToken = orig })
	calls := 0
	mintWebToken = func(context.Context, *http.Client, string) (*WebTokenResult, error) {
		calls++
		if calls == 1 {
			return nil, errSpDCInvalid
		}
		return &WebTokenResult{AccessToken: "renewed"}, nil
	}
	kv := memKV{}
	newInstance := func() *apiClient { return newAPIClient(http.DefaultClient, "dc", "", nil, kv) }
	for range 3 {
		if _, err := newInstance().webAuth(t.Context()); !errors.Is(err, errSpDCInvalid) {
			t.Fatalf("err = %v", err)
		}
	}
	if _, err := newInstance().cachedAuth(t.Context(), true, ""); err != nil {
		t.Fatal(err)
	}
	if auth, err := newInstance().webAuth(t.Context()); err != nil || auth.Bearer != "renewed" || calls != 2 {
		t.Fatalf("recheck: calls=%d err=%v", calls, err)
	}
}

func TestRateLimitSharedByEndpoint(t *testing.T) {
	for _, delay := range []string{"", "120", "0", "invalid", "Sat, 01 Jan 2000 00:00:00 GMT"} {
		kv := memKV{}
		calls := 0
		base := roundTripFunc(func(r *http.Request) *http.Response {
			calls++
			res := reply(429, "")
			res.Header.Set("Retry-After", delay)
			return res
		})
		for _, path := range []string{"a?x=1", "a?x=2", "b"} {
			hc := &http.Client{Transport: limitTransport{base: base, kv: kv}}
			_, err := hc.Get("https://example.org/" + path)
			if !errors.Is(err, errRateLimited) {
				t.Fatal(err)
			}
		}
		want := 2
		if delay != "120" {
			want = 3
		}
		if calls != want {
			t.Fatalf("Retry-After %q: got %d calls, want %d", delay, calls, want)
		}
	}
}

func TestLateRejectionUsesSharedToken(t *testing.T) {
	c, minted := newTestClient(t, []string{"old", "fresh"}, nil)
	other := *c
	attempts := 0
	err := c.withToken(t.Context(), func(_ context.Context, auth WebAuth) error {
		attempts++
		if attempts == 1 {
			if _, err := other.cachedAuth(t.Context(), false, auth.Bearer); err != nil {
				t.Fatal(err)
			}
			return errTokenRejected
		}
		if auth.Bearer != "fresh" {
			t.Fatal("stale token reused")
		}
		return nil
	})
	if err != nil || *minted != 2 || attempts != 2 {
		t.Fatalf("err=%v minted=%d attempts=%d", err, *minted, attempts)
	}
	invalid, _ := json.Marshal(cachedToken{Invalid: true, Owner: c.tokenOwner()})
	_ = c.kv.KVSet(tokenKVKey, invalid)
	if _, err := c.webAuth(t.Context()); !errors.Is(err, errSpDCInvalid) {
		t.Fatal("ignored another instance's invalidation")
	}
}

func TestPartialSearchError(t *testing.T) {
	c, _ := newTestClient(t, []string{"valid"}, func(string, *http.Request) *http.Response {
		return reply(http.StatusOK, `{"data":null,"errors":[{"message":"failed"}]}`)
	})
	if _, _, err := c.search(t.Context(), "query", 10, 0); err == nil {
		t.Fatal("query error treated as empty results")
	}
}

func TestConcurrentRetryAfter(t *testing.T) {
	kv := memKV{}
	calls := 0
	var hc *http.Client
	hc = &http.Client{Transport: limitTransport{kv: kv, base: roundTripFunc(func(req *http.Request) *http.Response {
		calls++
		res := reply(429, "")
		if calls == 1 {
			_, _ = hc.Get(req.URL.String())
			res.Header.Set("Retry-After", "10")
		} else {
			res.Header.Set("Retry-After", "120")
		}
		return res
	})}}
	synctest.Test(t, func(t *testing.T) {
		for range 2 {
			_, err := hc.Get("https://example.org/path")
			if !errors.Is(err, errRateLimited) {
				t.Fatal(err)
			}
			time.Sleep(11 * time.Second)
		}
		if calls != 2 {
			t.Fatal("shortened active rate limit")
		}
	})
}

func TestRateLimitCleanup(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		kv := memKV{
			"retry:example.org/old": []byte("1"),
			"retry:example.org/b":   []byte(fmt.Sprint(time.Now().Add(time.Minute).UnixMilli())),
		}
		calls := 0
		hc := &http.Client{Transport: limitTransport{kv: kv, base: roundTripFunc(func(req *http.Request) *http.Response {
			calls++
			res := reply(429, "")
			if req.URL.Path == "/a" {
				res.Header.Set("Retry-After", time.Now().UTC().Add(10*time.Second).Format(http.TimeFormat))
			}
			return res
		})}}
		request := func(path string) {
			_, err := hc.Get("https://example.org/" + path)
			if !errors.Is(err, errRateLimited) {
				t.Fatal(err)
			}
		}
		request("a")
		request("a")
		request("b")
		if calls != 1 {
			t.Fatalf("active deadlines ignored: %d calls", calls)
		}
		time.Sleep(10 * time.Second)
		request("c")
		request("b")
		if calls != 2 || len(kv) != 1 || bytes.Contains(kv[retryKey], []byte("example.org/a")) {
			t.Fatalf("calls=%d kv=%s", calls, kv)
		}
		time.Sleep(50 * time.Second)
		request("b")
		if calls != 3 || string(kv[retryKey]) != "{}" {
			t.Fatalf("calls=%d kv=%s", calls, kv)
		}
	})
}

func TestPathfinderDiagnostics(t *testing.T) {
	c, _ := newTestClient(t, []string{"valid"}, func(string, *http.Request) *http.Response {
		return reply(http.StatusOK, `{"errors":[{"message":"busy","extensions":{"code":"E_RETRY","trace":"private"}}]}`)
	})
	_, err := c.getTrack(t.Context(), "id")
	if err == nil || !strings.Contains(err.Error(), "E_RETRY busy") || strings.Contains(err.Error(), "private") {
		t.Fatal(err)
	}
}

func TestGetTrackGraphQLErrors(t *testing.T) {
	for _, tc := range []struct {
		body     string
		wantID   string
		notFound bool
	}{
		{`{"data":null,"errors":[{"message":"failed"}]}`, "", false},
		{`{"data":{"trackUnion":null},"errors":[{"message":"failed"}]}`, "", false},
		{`{"data":{"trackUnion":null},"errors":[]}`, "", true},
		{`{"data":{"trackUnion":{"__typename":"NotFound"}}}`, "", true},
		{`{"data":{"trackUnion":{"uri":"spotify:track:id"}},"errors":[{"message":"partial"}]}`, "id", false},
	} {
		c, _ := newTestClient(t, []string{"valid"}, func(string, *http.Request) *http.Response {
			return reply(http.StatusOK, tc.body)
		})
		track, err := c.getTrack(t.Context(), "id")
		if tc.wantID != "" {
			if err != nil || track == nil || track.ID != tc.wantID {
				t.Errorf("%s: track=%v err=%v", tc.body, track, err)
			}
		} else if err == nil || errors.Is(err, errNotFound) != tc.notFound || errors.Is(err, errSpDCInvalid) {
			t.Errorf("%s: err=%v", tc.body, err)
		}
	}
}

func TestSharedRefreshByAccount(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		orig := mintWebToken
		defer func() { mintWebToken = orig }()
		var calls atomic.Int32
		release := make(chan struct{})
		mintWebToken = func(_ context.Context, _ *http.Client, account string) (*WebTokenResult, error) {
			calls.Add(1)
			if account == "a" {
				<-release
			}
			return &WebTokenResult{AccessToken: account}, nil
		}
		kv := &sharedKV{memKV: memKV{}}
		check := func(account string) {
			c := newAPIClient(nil, account, "", nil, kv)
			if auth, err := c.webAuth(t.Context()); err != nil || auth.Bearer != account {
				t.Errorf("account=%s auth=%v err=%v", account, auth, err)
			}
		}
		var wg sync.WaitGroup
		for range 4 {
			wg.Go(func() { check("a") })
		}
		synctest.Wait()
		check("b")
		ctx, cancel := context.WithTimeout(t.Context(), time.Millisecond)
		defer cancel()
		waiter := newAPIClient(nil, "a", "", nil, kv)
		if _, err := waiter.webAuth(ctx); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatal(err)
		}
		close(release)
		wg.Wait()
		check("a")
		if len(kv.memKV) != 1 || bytes.Contains(kv.memKV[tokenKVKey], []byte(`"b"`)) {
			t.Fatal("previous account token retained")
		}
		if calls.Load() != 2 {
			t.Fatalf("minted %d times", calls.Load())
		}
	})
}

func TestLoginDuringRefresh(t *testing.T) {
	origMint, origClient := mintWebToken, client
	t.Cleanup(func() { mintWebToken, client = origMint, origClient })
	kv := memKV{}
	client = newAPIClient(nil, "old", "", nil, kv)
	mintWebToken = func(_ context.Context, _ *http.Client, account string) (*WebTokenResult, error) {
		if account == "old" {
			if _, err := (authenticator{}).Submit(nil, "", "new"); err != nil {
				t.Fatal(err)
			}
		}
		return &WebTokenResult{AccessToken: account}, nil
	}
	if _, err := client.webAuth(t.Context()); err != nil {
		t.Fatal(err)
	}
	var saved cachedToken
	if len(kv) != 1 || json.Unmarshal(kv[tokenKVKey], &saved) != nil || saved.Auth.Bearer != "new" {
		t.Fatal("late refresh replaced the submitted login")
	}
}

func TestCanceledRefreshReleasesLease(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c, _ := newTestClient(t, []string{"fresh"}, nil)
		mint := mintWebToken
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		mintWebToken = func(context.Context, *http.Client, string) (*WebTokenResult, error) {
			cancel()
			return &WebTokenResult{AccessToken: "canceled"}, nil
		}
		if _, err := c.webAuth(ctx); !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
		mintWebToken = mint
		start := time.Now()
		other := *c
		if auth, err := other.webAuth(t.Context()); err != nil || auth.Bearer != "fresh" || time.Since(start) != 0 {
			t.Fatalf("auth=%v err=%v elapsed=%v", auth, err, time.Since(start))
		}
	})
}

func TestAbandonedRefreshLease(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c, minted := newTestClient(t, []string{"fresh"}, nil)
		until := time.Now().Add(time.Second)
		lease, _ := json.Marshal(cachedToken{Refreshing: map[string]int64{c.tokenOwner(): until.UnixNano()}})
		_ = c.kv.KVSet(tokenKVKey, lease)
		auth, err := c.webAuth(t.Context())
		if err != nil || auth.Bearer != "fresh" || *minted != 1 || time.Now().Before(until) {
			t.Fatalf("auth=%v err=%v minted=%d", auth, err, *minted)
		}
	})
}

type interruptedCleanup struct {
	memKV
	blocked bool
}

func (kv *interruptedCleanup) KVDelete(key string) error {
	if kv.blocked {
		return errors.New("delete failed")
	}
	return kv.memKV.KVDelete(key)
}

func TestRetryAfterDuringCleanupFailure(t *testing.T) {
	kv := &interruptedCleanup{memKV: memKV{"retry:old": []byte("1")}, blocked: true}
	tr := limitTransport{kv: kv}
	tr.cooldown("new", time.Now().Add(time.Minute).UnixMilli())
	if !tr.cooldown("new", 0) || kv.memKV["retry:old"] == nil {
		t.Fatal("failed cleanup lost retry state")
	}
	kv.blocked = false
	if !tr.cooldown("new", 0) || len(kv.memKV) != 1 {
		t.Fatal("pending cleanup did not resume")
	}
}

func TestWaitingForRefresh(t *testing.T) {
	for _, changeAccount := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			c, minted := newTestClient(t, []string{"renewed"}, nil)
			c.kv = &sharedKV{memKV: memKV{}}
			token := cachedToken{Owner: c.tokenOwner(), Invalid: true}
			save := func() {
				raw, _, _ := c.kv.KVGet(tokenKVKey)
				if ok, err := c.swapToken(raw, token); !ok || err != nil {
					t.Fatalf("update token: ok=%v err=%v", ok, err)
				}
			}
			token.Refreshing = map[string]int64{token.Owner: time.Now().Add(time.Minute).UnixNano()}
			save()
			var auth WebAuth
			var err error
			var wg sync.WaitGroup
			wg.Go(func() { auth, err = c.cachedAuth(t.Context(), true, "") })
			synctest.Wait()
			token.Refreshing = nil
			if changeAccount {
				token = cachedToken{Owner: "new", Auth: WebAuth{Bearer: "new"}}
			}
			save()
			wg.Wait()
			if changeAccount {
				if err == nil || *minted != 0 {
					t.Fatalf("stale waiter minted for old account: %v", err)
				}
			} else if err != nil || auth.Bearer != "renewed" || *minted != 1 {
				t.Fatalf("recheck after failed refresh: auth=%v err=%v calls=%d", auth, err, *minted)
			}
		})
	}
}

func TestRetryWaitPreservesRejection(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c, minted := newTestClient(t, []string{"old"}, nil)
		start := time.Now()
		ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
		defer cancel()
		rejected := rejectedErr("pathfinder", http.StatusForbidden)
		err := c.withToken(ctx, func(_ context.Context, _ WebAuth) error {
			token, raw, err := c.readToken()
			if err != nil {
				t.Fatal(err)
			}
			token.Refreshing = map[string]int64{c.tokenOwner(): time.Now().Add(time.Minute).UnixNano()}
			if ok, err := c.swapToken(raw, token); !ok || err != nil {
				t.Fatal("failed to simulate active refresh")
			}
			return rejected
		})
		if elapsed := time.Since(start); !errors.Is(err, rejected) || elapsed != time.Second || *minted != 1 {
			t.Fatalf("err=%v elapsed=%s minted=%d", err, elapsed, *minted)
		}
	})
}

func TestShortCallSkipsRetryAndOptionalTags(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 500*time.Millisecond)
		defer cancel()
		c, minted := newTestClient(t, []string{"old", "new"}, func(string, *http.Request) *http.Response { return reply(http.StatusForbidden, "") })
		err := c.pathfinderQuery(ctx, "getTrack", "hash", nil, nil)
		if err == nil || !strings.Contains(err.Error(), "HTTP 403") || *minted != 1 {
			t.Fatalf("err = %v, minted = %d", err, *minted)
		}
		tags := buildTags(ctx, &apiTrack{Name: "test"})
		if tags.Title != "test" {
			t.Fatal("lost base tags")
		}
	})
}
