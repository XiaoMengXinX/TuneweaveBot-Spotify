package main

import (
	"context"
	"errors"

	"github.com/XiaoMengXinX/TuneweaveBot/pluginsdk"
)

// authenticator 实现 pluginsdk.Authenticator 与 AuthSubmitter：只支持提交 sp_dc 登录。
type authenticator struct{}

func (authenticator) Status(*pluginsdk.Context) (pluginsdk.AuthStatus, error) {
	if !client.configured() {
		return pluginsdk.AuthStatus{}, nil
	}
	// 只有换到匿名 token 才算未登录；网络等错误交给宿主跳过本轮检查。
	_, err := client.webAuth(context.Background())
	switch {
	case err == nil:
		return pluginsdk.AuthStatus{Authenticated: true}, nil
	case errors.Is(err, errSpDCInvalid):
		return pluginsdk.AuthStatus{}, nil
	default:
		return pluginsdk.AuthStatus{}, err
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
func (authenticator) Submit(_ *pluginsdk.Context, _, token string) (*pluginsdk.AuthState, error) {
	if token == "" {
		return &pluginsdk.AuthState{State: pluginsdk.AuthExpired}, nil
	}
	prev := client.spDC
	client.spDC = token
	client.dropToken()
	if _, err := client.webAuth(context.Background()); err != nil {
		client.spDC = prev
		client.dropToken()
		if errors.Is(err, errSpDCInvalid) {
			return &pluginsdk.AuthState{State: pluginsdk.AuthExpired}, nil
		}
		return nil, err
	}
	return &pluginsdk.AuthState{
		State:      pluginsdk.AuthSuccess,
		Credential: token,
		Persist:    &pluginsdk.Persist{Section: "spotify", Key: "sp_dc"},
	}, nil
}

func (authenticator) Apply(c *pluginsdk.Context, credential string) error {
	client.spDC = credential
	client.dropToken()
	if credential == "" {
		return nil
	}
	if err := c.KVSet("sp_dc", []byte(credential)); err != nil {
		c.Log(pluginsdk.LevelWarn, "保存 sp_dc 失败: "+err.Error())
	}
	return nil
}
