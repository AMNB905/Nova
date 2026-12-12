package rev

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Client 是两台「逆向服务」的薄封装：netease-api 与 qqmusic-api。
//
// 这两个服务自己持有上游票据、自己做 weapi / musicu 的协议细节，
// 这里只负责发请求，不解析、不改写——返回体原样交回调用方，
// 保证线上看到的结构和 C:\逆向\*接口逆向报告.md 里记录的完全一致。
type Client struct {
	base string
	http *http.Client
}

// New 用服务根地址建客户端，例如 http://127.0.0.1:18090。
func New(base string, timeout time.Duration) *Client {
	if timeout <= 0 {
		timeout = 20 * time.Second
	}
	return &Client{
		base: strings.TrimRight(base, "/"),
		// 这些服务是纯本地/内网 HTTP，不需要走系统代理
		http: &http.Client{Timeout: timeout},
	}
}

// Base 返回去掉尾斜杠的服务地址，便于日志与错误提示。
func (c *Client) Base() string { return c.base }

// Get 拉取上游路径，返回原始 JSON、HTTP 状态码。
// 读取上限 8 MB：推荐流首页最大也就几百 KB，超了说明不是我们要的东西。
func (c *Client) Get(ctx context.Context, path string, q url.Values) ([]byte, int, error) {
	target := c.base + path
	if len(q) > 0 {
		target += "?" + q.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return nil, 0, err
	}
	req.Header.Set("Accept", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return nil, resp.StatusCode, fmt.Errorf("读取上游响应失败：%w", err)
	}
	return body, resp.StatusCode, nil
}
