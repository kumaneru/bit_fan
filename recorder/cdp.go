// Package recorder 负责录制 bitfan 直播。
//
// bitfan 的直播流走 Agora WebRTC（SRTP 加密），纯 HTTP 拿不到媒体，
// 因此这里用 Chrome DevTools Protocol 驱动本机已有的 Chromium 内核浏览器
// （Edge / Chrome）无头模式，在页面里 hook RTCPeerConnection 抓远端音视频轨，
// 用 MediaRecorder 编码后经 CDP binding 分块回传、落盘。
//
// 为了不引入任何第三方依赖（保持 bit_fan 单 EXE 可分发），
// WebSocket 客户端与 CDP 会话都用标准库手写实现。
package recorder

import (
	"bufio"
	"crypto/rand"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"strings"
	"sync"
	"time"
)

// ---------------------------------------------------------------------------
// 最小 WebSocket 客户端（RFC 6455）
// ---------------------------------------------------------------------------

type wsConn struct {
	c  net.Conn
	br *bufio.Reader
	mu sync.Mutex
}

func wsDial(raw string) (*wsConn, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return nil, err
	}
	host := u.Host
	if !strings.Contains(host, ":") {
		if u.Scheme == "wss" {
			host += ":443"
		} else {
			host += ":80"
		}
	}
	c, err := net.DialTimeout("tcp", host, 20*time.Second)
	if err != nil {
		return nil, err
	}
	key := make([]byte, 16)
	if _, err := rand.Read(key); err != nil {
		c.Close()
		return nil, err
	}
	k := base64.StdEncoding.EncodeToString(key)
	path := u.RequestURI()
	if path == "" {
		path = "/"
	}
	req := "GET " + path + " HTTP/1.1\r\n" +
		"Host: " + u.Host + "\r\n" +
		"Upgrade: websocket\r\n" +
		"Connection: Upgrade\r\n" +
		"Sec-WebSocket-Key: " + k + "\r\n" +
		"Sec-WebSocket-Version: 13\r\n\r\n"
	if _, err := c.Write([]byte(req)); err != nil {
		c.Close()
		return nil, err
	}
	br := bufio.NewReaderSize(c, 1<<20)
	status := ""
	for {
		line, err := br.ReadString('\n')
		if err != nil {
			c.Close()
			return nil, err
		}
		line = strings.TrimRight(line, "\r\n")
		if line == "" {
			break
		}
		if status == "" {
			status = line
		}
	}
	if !strings.Contains(status, " 101") {
		c.Close()
		return nil, fmt.Errorf("WebSocket 握手失败: %s", status)
	}
	return &wsConn{c: c, br: br}, nil
}

func (w *wsConn) Close() { _ = w.c.Close() }

// ReadMessage 返回 (opcode, payload)。分片会拼接；ping 自动回 pong。
func (w *wsConn) ReadMessage() (byte, []byte, error) {
	var msg []byte
	var op byte
	for {
		b0, err := w.br.ReadByte()
		if err != nil {
			return 0, nil, err
		}
		fin := b0&0x80 != 0
		o := b0 & 0x0f
		b1, err := w.br.ReadByte()
		if err != nil {
			return 0, nil, err
		}
		masked := b1&0x80 != 0
		l := int64(b1 & 0x7f)
		switch l {
		case 126:
			var b [2]byte
			if _, err := io.ReadFull(w.br, b[:]); err != nil {
				return 0, nil, err
			}
			l = int64(binary.BigEndian.Uint16(b[:]))
		case 127:
			var b [8]byte
			if _, err := io.ReadFull(w.br, b[:]); err != nil {
				return 0, nil, err
			}
			l = int64(binary.BigEndian.Uint64(b[:]))
		}
		var mask [4]byte
		if masked {
			if _, err := io.ReadFull(w.br, mask[:]); err != nil {
				return 0, nil, err
			}
		}
		buf := make([]byte, l)
		if _, err := io.ReadFull(w.br, buf); err != nil {
			return 0, nil, err
		}
		if masked {
			for i := range buf {
				buf[i] ^= mask[i%4]
			}
		}
		switch o {
		case 0x8:
			return 0x8, nil, nil
		case 0x9:
			_ = w.writeFrame(0xA, buf)
			continue
		case 0xA:
			continue
		case 0x1, 0x2:
			op = o
			msg = append(msg, buf...)
		case 0x0:
			msg = append(msg, buf...)
		default:
			continue
		}
		if fin {
			return op, msg, nil
		}
	}
}

func (w *wsConn) writeFrame(op byte, payload []byte) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	n := len(payload)
	var hdr []byte
	switch {
	case n < 126:
		hdr = []byte{0x80 | op, 0x80 | byte(n)}
	case n <= 0xFFFF:
		hdr = make([]byte, 4)
		hdr[0] = 0x80 | op
		hdr[1] = 0x80 | 126
		binary.BigEndian.PutUint16(hdr[2:], uint16(n))
	default:
		hdr = make([]byte, 10)
		hdr[0] = 0x80 | op
		hdr[1] = 0x80 | 127
		binary.BigEndian.PutUint64(hdr[2:], uint64(n))
	}
	var mask [4]byte
	if _, err := rand.Read(mask[:]); err != nil {
		return err
	}
	out := make([]byte, 0, len(hdr)+4+n)
	out = append(out, hdr...)
	out = append(out, mask[:]...)
	for i := 0; i < n; i++ {
		out = append(out, payload[i]^mask[i%4])
	}
	_, err := w.c.Write(out)
	return err
}

func (w *wsConn) WriteText(s string) error { return w.writeFrame(0x1, []byte(s)) }

// ---------------------------------------------------------------------------
// CDP 会话
// ---------------------------------------------------------------------------

type cdpError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type cdpMsg struct {
	ID     int64           `json:"id"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params"`
	Result json.RawMessage `json:"result"`
	Error  *cdpError       `json:"error"`
}

type cdpSession struct {
	w       *wsConn
	mu      sync.Mutex
	nextID  int64
	pending map[int64]chan cdpMsg
	events  chan cdpMsg
	closed  chan struct{}
	once    sync.Once
}

func newCDP(wsURL string) (*cdpSession, error) {
	w, err := wsDial(wsURL)
	if err != nil {
		return nil, err
	}
	c := &cdpSession{
		w:       w,
		pending: map[int64]chan cdpMsg{},
		events:  make(chan cdpMsg, 8192),
		closed:  make(chan struct{}),
	}
	go c.readLoop()
	return c, nil
}

// Closed 返回连接关闭通知。
func (c *cdpSession) Closed() <-chan struct{} { return c.closed }

func (c *cdpSession) Close() {
	c.once.Do(func() { close(c.closed) })
	c.w.Close()
}

func (c *cdpSession) readLoop() {
	for {
		op, data, err := c.w.ReadMessage()
		if err != nil || op == 0x8 {
			c.once.Do(func() { close(c.closed) })
			return
		}
		var m cdpMsg
		if json.Unmarshal(data, &m) != nil {
			continue
		}
		if m.ID != 0 {
			c.mu.Lock()
			ch, ok := c.pending[m.ID]
			delete(c.pending, m.ID)
			c.mu.Unlock()
			if ok {
				ch <- m
			}
			continue
		}
		select {
		case c.events <- m:
		case <-c.closed:
			return
		}
	}
}

// Call 发起一次 CDP 调用。
func (c *cdpSession) Call(method string, params any, out any) error {
	p, err := json.Marshal(params)
	if err != nil {
		return err
	}
	c.mu.Lock()
	c.nextID++
	id := c.nextID
	ch := make(chan cdpMsg, 1)
	c.pending[id] = ch
	c.mu.Unlock()

	body, err := json.Marshal(map[string]any{
		"id":     id,
		"method": method,
		"params": json.RawMessage(p),
	})
	if err != nil {
		return err
	}
	if err := c.w.WriteText(string(body)); err != nil {
		return err
	}
	select {
	case m := <-ch:
		if m.Error != nil {
			return fmt.Errorf("%s: %s", method, m.Error.Message)
		}
		if out != nil && len(m.Result) > 0 {
			return json.Unmarshal(m.Result, out)
		}
		return nil
	case <-c.closed:
		return errors.New("CDP 连接已关闭: " + method)
	case <-time.After(90 * time.Second):
		return errors.New("CDP 调用超时: " + method)
	}
}

// Eval 在页面里求值并取回结果（awaitPromise）。
func (c *cdpSession) Eval(expr string, out any) error {
	var r struct {
		Result struct {
			Type        string          `json:"type"`
			Value       json.RawMessage `json:"value"`
			Description string          `json:"description"`
		} `json:"result"`
		ExceptionDetails *struct {
			Text      string `json:"text"`
			Exception struct {
				Description string `json:"description"`
			} `json:"exception"`
		} `json:"exceptionDetails"`
	}
	err := c.Call("Runtime.evaluate", map[string]any{
		"expression":    expr,
		"awaitPromise":  true,
		"returnByValue": true,
	}, &r)
	if err != nil {
		return err
	}
	if r.ExceptionDetails != nil {
		d := r.ExceptionDetails.Exception.Description
		if d == "" {
			d = r.ExceptionDetails.Text
		}
		return fmt.Errorf("页面脚本异常: %s", d)
	}
	if out != nil && len(r.Result.Value) > 0 {
		return json.Unmarshal(r.Result.Value, out)
	}
	return nil
}
