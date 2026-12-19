package main

import (
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
)

var errRateLimited = errors.New("Spotify 请求受限，请稍后重试")

const retryKey = "retry_after"

type limitTransport struct {
	base http.RoundTripper
	kv   kvStore
}

func (t limitTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	endpoint := req.URL.Hostname() + req.URL.Path
	if t.cooldown(endpoint, 0) {
		if req.Body != nil {
			req.Body.Close()
		}
		return nil, errRateLimited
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
	t.cooldown(endpoint, until.UnixMilli())
	return nil, errRateLimited
}

// 旧键在迁移写入成功后再删除。中途退出时，下次请求继续清理。
type retryState struct {
	Deadlines map[string]int64 `json:"deadlines,omitempty"`
	Pending   []string         `json:"pending,omitempty"`
}

func (t limitTransport) cooldown(endpoint string, until int64) bool {
	for {
		raw, found, err := t.kv.KVGet(retryKey)
		if err != nil {
			return false
		}
		state := retryState{Deadlines: make(map[string]int64)}
		if found && json.Unmarshal(raw, &state) != nil {
			return false
		}
		changed := !found
		if !found {
			state.Pending, err = t.loadLegacy(state.Deadlines)
			if err != nil {
				return false
			}
		} else if len(state.Pending) > 0 {
			n := len(state.Pending)
			state.Pending = slices.DeleteFunc(state.Pending, func(key string) bool {
				return t.kv.KVDelete(key) == nil
			})
			changed = len(state.Pending) != n
		}
		now := time.Now().UnixMilli()
		n := len(state.Deadlines)
		maps.DeleteFunc(state.Deadlines, func(_ string, end int64) bool { return end <= now })
		if until > max(now, state.Deadlines[endpoint]) {
			state.Deadlines[endpoint] = until
			changed = true
		}
		if changed || len(state.Deadlines) != n {
			data, _ := json.Marshal(state)
			ok, err := t.kv.KVCompareAndSwap(retryKey, raw, data)
			if err == nil && (!ok || (!found && len(state.Pending) > 0)) {
				continue
			}
		}
		return state.Deadlines[endpoint] > now
	}
}

// 首次写入时接续旧版按路径存储的 Retry-After。
func (t limitTransport) loadLegacy(deadlines map[string]int64) ([]string, error) {
	keys, err := t.kv.KVList()
	if err != nil {
		return nil, err
	}
	var legacy []string
	for _, key := range keys {
		if path, ok := strings.CutPrefix(key, "retry:"); ok {
			raw, _, err := t.kv.KVGet(key)
			if err != nil {
				return nil, err
			}
			deadline, _ := strconv.ParseInt(string(raw), 10, 64)
			deadlines[path] = max(deadline, deadlines[path])
			legacy = append(legacy, key)
		}
	}
	return legacy, nil
}
