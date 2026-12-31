package recorder

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"os"
	"sort"
)

// 编码直通录制使用的最小 WebM / Matroska 封装器。
// 只实现直播录制需要的部分：单视频轨 + 单音频轨（VP8/VP9/AV1 + Opus 封装为 WebM，
// H.264 + Opus 封装为 Matroska/MKV），Cluster 按关键帧切分，结束时回填 Segment
// 大小与 Duration；不依赖 ffmpeg。没装 ffmpeg 也能正常播放/拖动；装了 ffmpeg
// 仍可交给 finalizeWebM 补 Cues。

const (
	trackVideo = 1
	trackAudio = 2
)

// encodedPacket 是从浏览器 Encoded Transform 收到的一帧编码数据。
type encodedPacket struct {
	Kind      int // 0 音频，1 视频
	Codec     string
	Timestamp int64 // 编码帧时间戳（RTP 时钟 ticks）
	Key       bool
	SSRC      uint32
	Width     int
	Height    int
	Channels  int
	ArrivalMs int64
	Data      []byte
}

// webmOptions 是创建封装器所需的轨道信息。
type webmOptions struct {
	HasVideo   bool
	HasAudio   bool
	VideoCodec string // vp8 / vp9 / av1 / h264
	AudioCodec string // opus
	Width      int
	Height     int
	Channels   int
	StartMs    int64 // 时间基准（毫秒，来自页面 Date.now）
	File       *os.File
	// CodecPrivate 是视频轨的 CodecPrivate（H.264 时为 avcC）。
	CodecPrivate []byte
}

type mediaClock struct {
	rate      int64
	hasPrev   bool
	prevSSRC  uint32
	prevRTP   int64
	prevTicks int64
	lastTicks int64
}

func newMediaClock(rate int64) mediaClock {
	return mediaClock{rate: rate, lastTicks: -1}
}

// stamp 把一帧的 RTP 时间戳映射到相对录制起点的公共时间轴（ticks）。
// 与 fam 的 Clock 相同思路：同一 SSRC 内按 RTP 差值推进，偏差过大或换 SSRC 时回落到到达时间。
func (c *mediaClock) stamp(elapsedMs int64, rtp int64, ssrc uint32) (int64, bool) {
	wall := roundDiv(elapsedMs*c.rate, 1000)
	t := wall
	if c.hasPrev && c.prevSSRC == ssrc {
		delta := wrapDelta32(rtp - c.prevRTP)
		t = c.prevTicks + delta
		if abs64(t-wall) > 2*c.rate {
			t = wall
		}
	}
	c.hasPrev = true
	c.prevSSRC = ssrc
	c.prevRTP = rtp
	c.prevTicks = t
	if t <= c.lastTicks {
		return 0, false
	}
	c.lastTicks = t
	return t, true
}

func wrapDelta32(d int64) int64 {
	d &= (1 << 32) - 1
	if d >= 1<<31 {
		d -= 1 << 32
	}
	return d
}

func roundDiv(a, b int64) int64 {
	if a >= 0 {
		return (a + b/2) / b
	}
	return -((-a + b/2) / b)
}

func abs64(x int64) int64 {
	if x < 0 {
		return -x
	}
	return x
}

type webmMuxer struct {
	f      *os.File
	opts   webmOptions
	clocks [2]mediaClock

	clusters    bytes.Buffer // 当前未写出的 Cluster 负载
	clusterMs   int64        // 当前 Cluster Timecode
	clusterOpen bool

	lastMs  int64
	packets [2]int // 已写入的音频/视频帧数（0 音频 1 视频）
	closed  bool

	segSizePos  int64
	durationPos int64
}

func newWebMMuxer(opts webmOptions) (*webmMuxer, error) {
	if opts.File == nil {
		return nil, errors.New("缺少输出文件")
	}
	if !opts.HasVideo && !opts.HasAudio {
		return nil, errors.New("没有可封装的轨道")
	}
	vc := normalizeCodec(opts.VideoCodec)
	ac := normalizeCodec(opts.AudioCodec)
	if opts.HasVideo {
		switch vc {
		case "vp8", "vp9", "av1":
		case "h264":
			if len(opts.CodecPrivate) == 0 {
				return nil, errors.New("H.264 缺少 avcC（CodecPrivate）")
			}
		default:
			return nil, fmt.Errorf("暂不支持编码直通封装视频编码 %q", opts.VideoCodec)
		}
		if opts.Width <= 0 || opts.Height <= 0 {
			return nil, errors.New("视频宽高无效")
		}
	}
	if opts.HasAudio {
		if ac != "opus" {
			return nil, fmt.Errorf("暂不支持编码直通封装音频编码 %q", opts.AudioCodec)
		}
		if opts.Channels <= 0 {
			opts.Channels = 2
		}
	}
	opts.VideoCodec, opts.AudioCodec = vc, ac
	m := &webmMuxer{f: opts.File, opts: opts}
	m.clocks[0] = newMediaClock(48000)
	m.clocks[1] = newMediaClock(90000)
	if err := m.writeHeader(); err != nil {
		return nil, err
	}
	return m, nil
}

func normalizeCodec(s string) string {
	out := make([]byte, 0, len(s))
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c >= 'A' && c <= 'Z' {
			c += 'a' - 'A'
		}
		if (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') {
			out = append(out, c)
		}
	}
	return string(out)
}

func (m *webmMuxer) writeHeader() error {
	var out bytes.Buffer

	// EBML Header
	var ebml bytes.Buffer
	ebml.Write(elemUint([]byte{0x42, 0x86}, 1)) // EBMLVersion
	ebml.Write(elemUint([]byte{0x42, 0xF7}, 1)) // EBMLReadVersion
	ebml.Write(elemUint([]byte{0x42, 0xF2}, 4)) // EBMLMaxIDLength
	ebml.Write(elemUint([]byte{0x42, 0xF3}, 8)) // EBMLMaxSizeLength
	docType := "webm"
	if m.opts.HasVideo && m.opts.VideoCodec == "h264" {
		docType = "matroska"
	}
	ebml.Write(elemString([]byte{0x42, 0x82}, docType))
	ebml.Write(elemUint([]byte{0x42, 0x87}, 4)) // DocTypeVersion
	ebml.Write(elemUint([]byte{0x42, 0x85}, 2)) // DocTypeReadVersion
	out.Write(elem([]byte{0x1A, 0x45, 0xDF, 0xA3}, ebml.Bytes()))

	// Segment：先写 8 字节未知大小，结束时回填。
	out.Write([]byte{0x18, 0x53, 0x80, 0x67})
	m.segSizePos = int64(out.Len())
	out.Write([]byte{0x01, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF})
	segDataStart := int64(out.Len())

	// Info：固定长度的 Duration 占位，结束回填。
	var info bytes.Buffer
	info.Write(elemUint([]byte{0x2A, 0xD7, 0xB1}, 1000000)) // TimecodeScale = 1ms
	info.Write(elemString([]byte{0x4D, 0x80}, "bit_fan"))
	info.Write(elemString([]byte{0x57, 0x41}, "bit_fan encoded recorder"))
	info.Write([]byte{0x44, 0x89, 0x88}) // Duration，float64，8 字节
	durAt := int64(out.Len()) + int64(info.Len())
	info.Write(make([]byte, 8))
	out.Write(elem([]byte{0x15, 0x49, 0xA9, 0x66}, info.Bytes()))
	m.durationPos = durAt

	// Tracks
	var tracks bytes.Buffer
	if m.opts.HasVideo {
		tracks.Write(m.videoTrackEntry())
	}
	if m.opts.HasAudio {
		tracks.Write(m.audioTrackEntry())
	}
	out.Write(elem([]byte{0x16, 0x54, 0xAE, 0x6B}, tracks.Bytes()))

	if _, err := m.f.Write(out.Bytes()); err != nil {
		return err
	}
	// 记录一下：segDataStart 目前无需保存，保留给调试/未来扩展。
	_ = segDataStart
	return nil
}

func (m *webmMuxer) videoTrackEntry() []byte {
	var e bytes.Buffer
	e.Write(elemUint([]byte{0xD7}, trackVideo))
	e.Write(elemUint([]byte{0x73, 0xC5}, trackVideo))
	e.Write(elemUint([]byte{0x83}, 1))
	codecID := "V_VP8"
	switch m.opts.VideoCodec {
	case "vp9":
		codecID = "V_VP9"
	case "av1":
		codecID = "V_AV1"
	case "h264":
		codecID = "V_MPEG4/ISO/AVC"
	}
	e.Write(elemString([]byte{0x86}, codecID))
	if m.opts.VideoCodec == "h264" && len(m.opts.CodecPrivate) > 0 {
		e.Write(elem([]byte{0x63, 0xA2}, m.opts.CodecPrivate))
	}
	var v bytes.Buffer
	v.Write(elemUint([]byte{0xB0}, uint64(m.opts.Width)))
	v.Write(elemUint([]byte{0xBA}, uint64(m.opts.Height)))
	e.Write(elem([]byte{0xE0}, v.Bytes()))
	return elem([]byte{0xAE}, e.Bytes())
}

func (m *webmMuxer) audioTrackEntry() []byte {
	var e bytes.Buffer
	e.Write(elemUint([]byte{0xD7}, trackAudio))
	e.Write(elemUint([]byte{0x73, 0xC5}, trackAudio))
	e.Write(elemUint([]byte{0x83}, 2))
	e.Write(elemString([]byte{0x86}, "A_OPUS"))
	e.Write(elem([]byte{0x63, 0xA2}, opusHead(m.opts.Channels)))
	var a bytes.Buffer
	a.Write(elemFloat([]byte{0xB5}, 48000))
	a.Write(elemUint([]byte{0x9F}, uint64(m.opts.Channels)))
	e.Write(elem([]byte{0xE1}, a.Bytes()))
	return elem([]byte{0xAE}, e.Bytes())
}

// opusHead 生成 19 字节的标准 OpusHead（Opus in WebM 的 CodecPrivate）。
func opusHead(channels int) []byte {
	if channels <= 0 || channels > 255 {
		channels = 2
	}
	b := make([]byte, 19)
	copy(b, "OpusHead")
	b[8] = 1 // version
	b[9] = byte(channels)
	binary.LittleEndian.PutUint16(b[10:12], 312) // pre-skip
	binary.LittleEndian.PutUint32(b[12:16], 48000)
	binary.LittleEndian.PutUint16(b[16:18], 0) // output gain
	b[18] = 0                                  // channel mapping family
	return b
}

// WritePacket 写入一帧。首帧应保证是视频关键帧（如果有视频轨）；
// 是否可解码由调用方在启动封装器时保证。
func (m *webmMuxer) WritePacket(pkt encodedPacket) error {
	if m.closed {
		return errors.New("封装器已关闭")
	}
	var kind int
	if pkt.Kind == 1 {
		if !m.opts.HasVideo {
			return nil
		}
		kind = 1
	} else {
		if !m.opts.HasAudio {
			return nil
		}
		kind = 0
	}
	elapsed := pkt.ArrivalMs - m.opts.StartMs
	ticks, ok := m.clocks[kind].stamp(elapsed, pkt.Timestamp, pkt.SSRC)
	if !ok {
		return nil
	}
	rate := m.clocks[kind].rate
	ms := ticks * 1000 / rate
	if ms < 0 {
		ms = 0
	}
	if !m.clusterOpen {
		m.startCluster(ms)
	}
	rel := ms - m.clusterMs
	if rel > 30000 || rel < -32768 || (pkt.Kind == 1 && pkt.Key && rel > 0) {
		m.flushCluster()
		m.startCluster(ms)
		rel = 0
	}
	if rel > 32767 {
		// 理论上不会发生；再切一次保证 int16 不溢出。
		m.flushCluster()
		m.startCluster(ms)
		rel = 0
	}

	payload := pkt.Data
	if pkt.Kind == 1 && m.opts.VideoCodec == "h264" {
		payload = h264ToAVCC(payload)
		if len(payload) == 0 {
			return nil
		}
	}
	block := make([]byte, 0, 4+len(payload))
	trackNum := byte(trackVideo)
	if pkt.Kind == 0 {
		trackNum = trackAudio
	}
	block = append(block, 0x80|trackNum)
	var tc [2]byte
	binary.BigEndian.PutUint16(tc[:], uint16(int16(rel)))
	block = append(block, tc[0], tc[1])
	flags := byte(0)
	if pkt.Kind == 0 || pkt.Key {
		flags = 0x80
	}
	block = append(block, flags)
	block = append(block, payload...)
	m.clusters.Write([]byte{0xA3})
	m.clusters.Write(encodeSize(uint64(len(block))))
	m.clusters.Write(block)
	m.packets[pkt.Kind]++
	if ms > m.lastMs {
		m.lastMs = ms
	}
	return nil
}

func (m *webmMuxer) startCluster(ms int64) {
	m.clusterOpen = true
	m.clusterMs = ms
	m.clusters.Reset()
	m.clusters.Write(elemUint([]byte{0xE7}, uint64(ms)))
}

func (m *webmMuxer) flushCluster() {
	if !m.clusterOpen || m.clusters.Len() == 0 {
		return
	}
	payload := m.clusters.Bytes()
	out := elem([]byte{0x1F, 0x43, 0xB6, 0x75}, payload)
	_, _ = m.f.Write(out)
	m.clusters.Reset()
	m.clusterOpen = false
}

// Close 关闭当前 Cluster 并回填 Duration / Segment 大小。
func (m *webmMuxer) Close() error {
	if m.closed {
		return nil
	}
	m.closed = true
	m.flushCluster()
	if m.lastMs < 0 {
		m.lastMs = 0
	}
	// Duration 单位是 TimecodeScale（1ms）。
	dur := math.Float64bits(float64(m.lastMs + 1))
	var b [8]byte
	binary.BigEndian.PutUint64(b[:], dur)
	if _, err := m.f.WriteAt(b[:], m.durationPos); err != nil {
		return err
	}
	end, err := m.f.Seek(0, 2)
	if err != nil {
		return err
	}
	// Segment 数据从 8 字节大小字段之后开始。
	segDataStart := m.segSizePos + 8
	segSize := uint64(end - segDataStart)
	if segSize > (1<<56)-2 {
		return errors.New("WebM 文件超过 64TiB 上限")
	}
	var size8 [8]byte
	size8[0] = 0x01
	v := segSize
	for i := 7; i >= 1; i-- {
		size8[i] = byte(v)
		v >>= 8
	}
	if _, err := m.f.WriteAt(size8[:], m.segSizePos); err != nil {
		return err
	}
	if _, err := m.f.Seek(end, 0); err != nil {
		return err
	}
	// 释放 Cluster 缓冲，避免占用额外内存。
	m.clusters.Reset()
	return nil
}

func (m *webmMuxer) Stats() (audioPkts, videoPkts int) {
	return m.packets[0], m.packets[1]
}

// --- EBML 编码辅助 ---

func elem(id []byte, payload []byte) []byte {
	out := make([]byte, 0, len(id)+8+len(payload))
	out = append(out, id...)
	out = append(out, encodeSize(uint64(len(payload)))...)
	out = append(out, payload...)
	return out
}

func elemUint(id []byte, v uint64) []byte {
	var b [8]byte
	binary.BigEndian.PutUint64(b[:], v)
	i := 0
	for i < 7 && b[i] == 0 {
		i++
	}
	return elem(id, b[i:])
}

func elemFloat(id []byte, v float64) []byte {
	var b [8]byte
	binary.BigEndian.PutUint64(b[:], math.Float64bits(v))
	return elem(id, b[:])
}

func elemString(id []byte, s string) []byte {
	return elem(id, []byte(s))
}

func encodeSize(n uint64) []byte {
	for l := 1; l <= 8; l++ {
		if l == 8 || n < (uint64(1)<<(7*l))-1 {
			b := make([]byte, l)
			v := n
			for i := l - 1; i >= 0; i-- {
				b[i] = byte(v)
				v >>= 8
			}
			b[0] |= byte(0x80 >> (l - 1))
			return b
		}
	}
	return []byte{0x01, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF}
}

// vp8Dimensions 从 VP8 关键帧头解析宽高（用于 metadata 缺宽高时兜底）。
func vp8Dimensions(b []byte) (w, h int, ok bool) {
	if len(b) < 10 {
		return 0, 0, false
	}
	if b[0]&0x01 != 0 { // 帧起始标志 bit0=0 表示关键帧
		return 0, 0, false
	}
	if b[3] != 0x9d || b[4] != 0x01 || b[5] != 0x2a {
		return 0, 0, false
	}
	w = int(binary.LittleEndian.Uint16(b[6:8])) & 0x3FFF
	h = int(binary.LittleEndian.Uint16(b[8:10])) & 0x3FFF
	return w, h, w > 0 && h > 0
}

// sortPacketsByArrival 保持到达顺序（用于把启动前缓冲的音频按时间写入）。
func sortPacketsByArrival(pkts []encodedPacket) {
	sort.SliceStable(pkts, func(i, j int) bool { return pkts[i].ArrivalMs < pkts[j].ArrivalMs })
}
