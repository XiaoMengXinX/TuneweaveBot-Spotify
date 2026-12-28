package main

import (
	"encoding/json"
	"errors"

	"github.com/XiaoMengXinX/TuneweaveBot/pluginsdk"
)

// authenticator 实现 pluginsdk.Authenticator 与 AuthSubmitter：提交 sp_dc 登录。
type authenticator struct{}

func (authenticator) Status(c *pluginsdk.Context) (pluginsdk.AuthStatus, error) {
	if !client.configured() {
		return pluginsdk.AuthStatus{}, nil
	}
	// 网络错误交给宿主跳过本轮检查。
	ctx, cancel := callContext(c)
	defer cancel()
	_, err := client.cachedAuth(ctx, true, "")
	switch {
	case err == nil:
		return pluginsdk.AuthStatus{Authenticated: true}, nil
	case errors.Is(err, errSpDCInvalid):
		return pluginsdk.AuthStatus{}, nil
	default:
		return pluginsdk.AuthStatus{}, providerError(err)
	}
}

// Begin 提示用户回复 sp_dc cookie，mode 不影响交互方式。
func (authenticator) Begin(*pluginsdk.Context, string) (*pluginsdk.AuthChallenge, error) {
	return &pluginsdk.AuthChallenge{
		Type:    pluginsdk.AuthToken,
		Content: "请回复本条消息，发送 open.spotify.com Cookie 中的 sp_dc 值",
		Key:     "sp_dc",
	}, nil
}

// Submit 校验提交的 sp_dc：能换到有效 token 即成功，返回凭据供宿主持久化。
func (authenticator) Submit(c *pluginsdk.Context, _, token string) (*pluginsdk.AuthState, error) {
	if token == "" {
		return &pluginsdk.AuthState{State: pluginsdk.AuthExpired}, nil
	}
	candidate := *client
	candidate.spDC = token
	ctx, cancel := callContext(c)
	defer cancel()
	next, err := candidate.mint(ctx)
	if err != nil {
		if errors.Is(err, errSpDCInvalid) {
			return &pluginsdk.AuthState{State: pluginsdk.AuthExpired}, nil
		}
		return nil, providerError(err)
	}
	if raw, err := json.Marshal(next); err == nil {
		if err := client.kv.KVSet(tokenKVKey, raw); err != nil {
			client.logf(pluginsdk.LevelWarn, "保存登录状态失败：%v", err)
		}
	}
	return &pluginsdk.AuthState{
		State:      pluginsdk.AuthSuccess,
		Credential: token,
		Persist:    &pluginsdk.Persist{Section: "spotify", Key: "sp_dc"},
	}, nil
}

func (authenticator) Apply(c *pluginsdk.Context, credential string) error {
	client.spDC = credential
	return c.KVSet("sp_dc", []byte(credential))
}
