package agentserver

import "encoding/binary"

// edgeCursor 在只读字节切片上顺序取值，用于解析 TLS ClientHello 与 PROXY protocol 头。
// 剩余字节不足时所有方法返回 false 且不移动位置，让调用方能把"还需继续读"与
// "字节非法"区分开。
type EdgeCursor struct {
	Buf []byte `json:"-" yaml:"-"`
	pos int
}

func (c *EdgeCursor) Remaining() int {
	return len(c.Buf) - c.pos
}

func (c *EdgeCursor) Take(n int) ([]byte, bool) {
	if n < 0 || c.Remaining() < n {
		return nil, false
	}
	out := c.Buf[c.pos : c.pos+n]
	c.pos += n
	return out, true
}

func (c *EdgeCursor) Uint8() (uint8, bool) {
	raw, ok := c.Take(1)
	if !ok {
		return 0, false
	}
	return raw[0], true
}

func (c *EdgeCursor) Uint16() (uint16, bool) {
	raw, ok := c.Take(2)
	if !ok {
		return 0, false
	}
	return binary.BigEndian.Uint16(raw), true
}

// takeVector8 与 takeVector16 读取 TLS 风格的变长向量：先读长度前缀，再读同长内容。
func (c *EdgeCursor) TakeVector8() ([]byte, bool) {
	saved := c.pos
	length, ok := c.Uint8()
	if !ok {
		return nil, false
	}
	body, ok := c.Take(int(length))
	if !ok {
		c.pos = saved
		return nil, false
	}
	return body, true
}

func (c *EdgeCursor) TakeVector16() ([]byte, bool) {
	saved := c.pos
	length, ok := c.Uint16()
	if !ok {
		return nil, false
	}
	body, ok := c.Take(int(length))
	if !ok {
		c.pos = saved
		return nil, false
	}
	return body, true
}

func cloneEdgePayload(payload []byte) []byte {
	if len(payload) == 0 {
		return nil
	}
	out := make([]byte, len(payload))
	copy(out, payload)
	return out
}
