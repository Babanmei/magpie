package llm

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	headerTimeout = 180 * time.Second // 大 PDF 或推理模型首包可能很慢
	idleTimeout   = 180 * time.Second // 流中途静默超过该时间视为断流
	maxSSELine    = 16 << 20
)

var clients sync.Map // proxyURL -> *http.Client，复用连接池

func clientFor(proxyURL string) (*http.Client, error) {
	if c, ok := clients.Load(proxyURL); ok {
		return c.(*http.Client), nil
	}
	tr := &http.Transport{
		DialContext:           (&net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: headerTimeout,
		IdleConnTimeout:       90 * time.Second,
		MaxIdleConnsPerHost:   10,
		ForceAttemptHTTP2:     true,
	}
	if proxyURL != "" {
		u, err := url.Parse(proxyURL)
		if err != nil {
			return nil, errors.New("proxy_url 无法解析")
		}
		tr.Proxy = http.ProxyURL(u)
	}
	// 不跟随重定向：避免把 API Key 带到别的主机
	c := &http.Client{Transport: tr, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	actual, _ := clients.LoadOrStore(proxyURL, c)
	return actual.(*http.Client), nil
}

// streamSSE 发起 POST 并逐条回调 data 内容。fn 返回 done=true 表示收到了协议规定的结束标志；
// 连接在此之前关闭会被当作断流，而不是当作正常完成。
func streamSSE(ctx context.Context, key ProviderKey, endpoint string, headers map[string]string, body any,
	fn func(data []byte) (done bool, err error)) error {

	payload, err := json.Marshal(body)
	if err != nil {
		return err
	}
	parent := ctx
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(payload))
	if err != nil {
		return &UpstreamError{Kind: ErrServer, Message: "base_url 无效"}
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "text/event-stream")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	client, err := clientFor(key.ProxyURL)
	if err != nil {
		return &UpstreamError{Kind: ErrServer, Message: err.Error()}
	}
	res, err := client.Do(req)
	if err != nil {
		if parent.Err() != nil {
			return parent.Err()
		}
		return &UpstreamError{Kind: ErrServer, Message: "连接失败: " + err.Error()}
	}
	defer res.Body.Close()
	if res.StatusCode/100 != 2 {
		raw, _ := io.ReadAll(io.LimitReader(res.Body, 64<<10))
		return httpError(res, raw)
	}

	idle := time.AfterFunc(idleTimeout, cancel)
	defer idle.Stop()
	r := bufio.NewReaderSize(res.Body, 64<<10)
	var data []byte
	for {
		line, rerr := readLine(r)
		idle.Reset(idleTimeout)
		if d, ok := bytes.CutPrefix(line, []byte("data:")); ok {
			if len(data) > 0 {
				data = append(data, '\n')
			}
			data = append(data, bytes.TrimPrefix(d, []byte(" "))...)
		}
		if (len(line) == 0 || rerr != nil) && len(data) > 0 {
			done, err := fn(data)
			if err != nil || done {
				return err
			}
			data = data[:0]
		}
		if rerr != nil {
			if parent.Err() != nil {
				return parent.Err()
			}
			return &UpstreamError{Kind: ErrServer, Message: "流在完成前中断: " + rerr.Error()}
		}
	}
}

func readLine(r *bufio.Reader) ([]byte, error) {
	var out []byte
	for {
		part, err := r.ReadSlice('\n')
		out = append(out, part...)
		if errors.Is(err, bufio.ErrBufferFull) {
			if len(out) > maxSSELine {
				return nil, errors.New("SSE 行过长")
			}
			continue
		}
		return bytes.TrimRight(out, "\r\n"), err
	}
}

func httpError(res *http.Response, raw []byte) *UpstreamError {
	msg, code := parseError(raw)
	e := classify(res.StatusCode, code, msg)
	if s := res.Header.Get("Retry-After"); s != "" {
		if n, err := strconv.Atoi(s); err == nil {
			e.RetryAfter = time.Duration(n) * time.Second
		} else if t, err := http.ParseTime(s); err == nil {
			e.RetryAfter = time.Until(t)
		}
	}
	return e
}

// parseError 兼容三家的 {"error":{message,code|type|status}} 结构。
func parseError(raw []byte) (msg, code string) {
	var doc struct {
		Error struct {
			Message, Type, Status string
			Code                  any
			Details               []struct{ Reason string }
		}
	}
	if json.Unmarshal(raw, &doc) != nil || doc.Error.Message == "" {
		return strings.TrimSpace(string(raw[:min(len(raw), 500)])), ""
	}
	parts := []string{doc.Error.Type, doc.Error.Status}
	if s, ok := doc.Error.Code.(string); ok {
		parts = append(parts, s)
	}
	for _, d := range doc.Error.Details {
		parts = append(parts, d.Reason)
	}
	return doc.Error.Message, strings.Join(parts, " ")
}

func classify(status int, code, msg string) *UpstreamError {
	e := &UpstreamError{Status: status, Message: msg}
	if len(e.Message) > 1000 {
		e.Message = strings.ToValidUTF8(e.Message[:1000], "")
	}
	has := func(s string) bool { return strings.Contains(strings.ToLower(code+" "+msg), s) }
	switch {
	case has("insufficient_quota") || has("billing_error") || has("credit balance is too low"):
		e.Kind = ErrQuota
	case status == 401 || status == 403 || has("api_key_invalid"): // Gemini 对无效 Key 返回 400
		e.Kind = ErrAuth
	case status == 429 || has("rate_limit_error") || has("rate_limit_exceeded"):
		e.Kind = ErrRateLimit
	case status == 408 || status >= 500 || status/100 == 3:
		e.Kind = ErrServer
	default:
		e.Kind = ErrRequest
	}
	return e
}

func baseURL(key ProviderKey, def string) string {
	if key.BaseURL != "" {
		return strings.TrimRight(key.BaseURL, "/")
	}
	return def
}

// newCallID 由网关统一生成工具调用 ID，这样切换厂商时格式始终合法且唯一。
func newCallID() string {
	b := make([]byte, 12)
	rand.Read(b)
	return "call_" + hex.EncodeToString(b)
}

// toolCollector 汇总各家的工具调用，参数不是合法 JSON 对象时不下发。
type toolCollector struct {
	count, bad int
}

func (t *toolCollector) emit(on func(StreamEvent), name, args string, meta *ProviderMeta) {
	if strings.TrimSpace(args) == "" {
		args = "{}"
	}
	var obj map[string]any
	if json.Unmarshal([]byte(args), &obj) != nil || obj == nil {
		t.bad++
		return
	}
	t.count++
	on(StreamEvent{Type: EventToolCall, ToolCall: &ToolCall{ID: newCallID(), Name: name, Arguments: json.RawMessage(args), ProviderMeta: meta}})
}

// finish 发出 done。被 max_tokens 截断的半截工具调用不算协议错误。
func (t *toolCollector) finish(on func(StreamEvent), stop string) error {
	if t.bad > 0 && stop != StopMaxTokens {
		return &UpstreamError{Kind: ErrServer, Message: "模型返回了无效的工具参数"}
	}
	if stop == StopEndTurn && t.count > 0 {
		stop = StopToolUse
	}
	on(StreamEvent{Type: EventDone, StopReason: stop})
	return nil
}
