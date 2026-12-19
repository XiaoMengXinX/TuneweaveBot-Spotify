package main

import (
	"errors"
	"net/http"
	"strconv"
	"time"
)

var errRateLimited = errors.New("Spotify 请求受限，请稍后重试")

// 临时实例之间通过 KV 共享冷却时间。只记录接口路径，避免保存查询参数。
type limitTransport struct {
	base http.RoundTripper
	kv   kvStore
}

func (t limitTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	key := "retry:" + req.URL.Hostname() + req.URL.Path
	if raw, found, _ := t.kv.KVGet(key); found {
		until, _ := strconv.ParseInt(string(raw), 10, 64)
		if time.Now().UnixMilli() < until {
			if req.Body != nil {
				req.Body.Close()
			}
			return nil, errRateLimited
		}
	}
	resp, err := t.base.RoundTrip(req)
	if err != nil || resp.StatusCode != http.StatusTooManyRequests {
		return resp, err
	}
	resp.Body.Close()
	v := resp.Header.Get("Retry-After")
	until, err := http.ParseTime(v)
	if err != nil {
		seconds, err := strconv.ParseUint(v, 10, 32)
		if err != nil || seconds == 0 {
			return nil, errRateLimited
		}
		until = time.Now().Add(time.Duration(seconds) * time.Second)
	}
	deadline := []byte(strconv.FormatInt(until.UnixMilli(), 10))
	for {
		prev, _, err := t.kv.KVGet(key)
		if err != nil {
			break
		}
		current, _ := strconv.ParseInt(string(prev), 10, 64)
		if current >= until.UnixMilli() {
			break
		}
		if ok, err := t.kv.KVCompareAndSwap(key, prev, deadline); err != nil || ok {
			break
		}
	}
	return nil, errRateLimited
}
