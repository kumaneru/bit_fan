package recorder

import (
	"encoding/binary"
	"errors"
)

// H.264 编码直通辅助：WebRTC Encoded Transform 给出的一般是 Annex-B 码流
// （带 00 00 01 起始码），而 Matroska 的 V_MPEG4/ISO/AVC 要求长度前缀（AVCC）
// 并在 CodecPrivate 里放 avcC（SPS/PPS）。这里只做必要的拆包与转换，不解码。

// h264AnnexBNALUs 拆分 Annex-B 码流中的 NAL 单元；没有起始码时返回 nil。
func h264AnnexBNALUs(data []byte) [][]byte {
	n := len(data)
	if n < 3 {
		return nil
	}
	var nals [][]byte
	start := -1
	i := 0
	for i+2 < n {
		if data[i] == 0 && data[i+1] == 0 {
			if i+3 < n && data[i+2] == 0 && data[i+3] == 1 {
				if start >= 0 && i > start {
					nals = append(nals, data[start:i])
				}
				i += 4
				start = i
				continue
			}
			if data[i+2] == 1 {
				if start >= 0 && i > start {
					nals = append(nals, data[start:i])
				}
				i += 3
				start = i
				continue
			}
		}
		i++
	}
	if start >= 0 && start < n {
		nals = append(nals, data[start:])
	}
	return nals
}

// h264Split 同时兼容 Annex-B 与 4 字节长度前缀（AVCC）两种输入。
func h264Split(data []byte) [][]byte {
	if nals := h264AnnexBNALUs(data); len(nals) > 0 {
		return nals
	}
	var nals [][]byte
	i := 0
	for i+4 <= len(data) {
		l := int(binary.BigEndian.Uint32(data[i : i+4]))
		if l <= 0 || i+4+l > len(data) {
			return nil
		}
		nals = append(nals, data[i+4:i+4+l])
		i += 4 + l
	}
	if i != len(data) {
		return nil
	}
	return nals
}

// h264ToAVCC 把一帧 Annex-B 数据转成 4 字节长度前缀的 AVCC 形式；
// 已经是长度前缀的输入原样返回。
func h264ToAVCC(data []byte) []byte {
	nals := h264AnnexBNALUs(data)
	if len(nals) == 0 {
		return data
	}
	out := make([]byte, 0, len(data))
	var l [4]byte
	for _, nal := range nals {
		if len(nal) == 0 {
			continue
		}
		binary.BigEndian.PutUint32(l[:], uint32(len(nal)))
		out = append(out, l[:]...)
		out = append(out, nal...)
	}
	return out
}

// h264ParamSets 从关键帧里找出 SPS（类型 7）与 PPS（类型 8）。
func h264ParamSets(data []byte) (sps, pps []byte) {
	for _, nal := range h264Split(data) {
		if len(nal) == 0 {
			continue
		}
		switch nal[0] & 0x1f {
		case 7:
			if sps == nil {
				sps = nal
			}
		case 8:
			if pps == nil {
				pps = nal
			}
		}
	}
	return sps, pps
}

// buildAVCC 生成 AVCDecoderConfigurationRecord（Matroska 的 CodecPrivate）。
func buildAVCC(sps, pps []byte) ([]byte, error) {
	if len(sps) < 4 || len(pps) < 1 {
		return nil, errors.New("H.264 缺少 SPS/PPS")
	}
	if len(sps) > 0xffff || len(pps) > 0xffff {
		return nil, errors.New("H.264 SPS/PPS 过大")
	}
	out := make([]byte, 0, 16+len(sps)+len(pps))
	out = append(out, 1, sps[1], sps[2], sps[3], 0xFF, 0xE1)
	out = append(out, byte(len(sps)>>8), byte(len(sps)))
	out = append(out, sps...)
	out = append(out, 1)
	out = append(out, byte(len(pps)>>8), byte(len(pps)))
	out = append(out, pps...)
	// High profile 系列需要附加 chroma_format / bit_depth 字段。
	switch sps[1] {
	case 100, 110, 122, 144, 244, 44, 83, 86, 118, 128, 138, 139, 134, 135:
		info, ok := parseH264SPS(sps)
		chroma, bdL, bdC := 1, 8, 8
		if ok {
			chroma, bdL, bdC = info.chroma, info.bitDepthLuma, info.bitDepthChroma
		}
		if chroma < 0 || chroma > 3 {
			chroma = 1
		}
		if bdL < 8 || bdL > 14 {
			bdL = 8
		}
		if bdC < 8 || bdC > 14 {
			bdC = 8
		}
		out = append(out, 0xFC|byte(chroma), 0xF8|byte(bdL-8), 0xF8|byte(bdC-8), 0x00)
	}
	return out, nil
}

type h264SPSInfo struct {
	width, height                int
	chroma                       int
	bitDepthLuma, bitDepthChroma int
}

type bitReader struct {
	b   []byte
	bit int
	err bool
}

func (r *bitReader) readBit() bool {
	if r.err || r.bit/8 >= len(r.b) {
		r.err = true
		return false
	}
	v := r.b[r.bit/8]&(1<<uint(7-r.bit%8)) != 0
	r.bit++
	return v
}

func (r *bitReader) readBits(n int) int {
	v := 0
	for i := 0; i < n; i++ {
		v <<= 1
		if r.readBit() {
			v |= 1
		}
	}
	return v
}

func (r *bitReader) readUE() int {
	zeros := 0
	for !r.readBit() {
		zeros++
		if r.err || zeros > 31 {
			r.err = true
			return 0
		}
	}
	if zeros == 0 {
		return 0
	}
	return (1 << uint(zeros)) - 1 + r.readBits(zeros)
}

func (r *bitReader) readSE() int {
	v := r.readUE()
	if v&1 == 1 {
		return (v + 1) / 2
	}
	return -(v / 2)
}

func rbspFromNAL(nal []byte) []byte {
	if len(nal) <= 1 {
		return nil
	}
	b := nal[1:]
	out := make([]byte, 0, len(b))
	zeros := 0
	for _, c := range b {
		if zeros >= 2 && c == 3 {
			zeros = 0
			continue
		}
		out = append(out, c)
		if c == 0 {
			zeros++
		} else {
			zeros = 0
		}
	}
	return out
}

func skipH264ScalingList(r *bitReader, size int) {
	last, next := 8, 8
	for j := 0; j < size && !r.err; j++ {
		if next != 0 {
			next = (last + r.readSE() + 256) % 256
		}
		if next != 0 {
			last = next
		}
	}
}

// parseH264SPS 从 SPS 解析宽高、色度格式与位深（用于宽高兜底与 avcC 扩展）。
func parseH264SPS(nal []byte) (h264SPSInfo, bool) {
	var info h264SPSInfo
	if len(nal) < 4 {
		return info, false
	}
	rb := rbspFromNAL(nal)
	if len(rb) < 3 {
		return info, false
	}
	profile := int(nal[1])
	r := &bitReader{b: rb}
	r.readBits(8) // profile_idc
	r.readBits(8) // constraint flags
	r.readBits(8) // level_idc
	r.readUE()    // seq_parameter_set_id

	info.chroma = 1
	info.bitDepthLuma = 8
	info.bitDepthChroma = 8
	switch profile {
	case 100, 110, 122, 244, 44, 83, 86, 118, 128, 138, 139, 134, 135:
		info.chroma = r.readUE()
		if info.chroma == 3 {
			r.readBit()
		}
		info.bitDepthLuma = 8 + r.readUE()
		info.bitDepthChroma = 8 + r.readUE()
		r.readBit() // qpprime_y_zero_transform_bypass_flag
		if r.readBit() {
			n := 8
			if info.chroma != 3 {
				n = 12
			}
			for i := 0; i < n && !r.err; i++ {
				if r.readBit() {
					size := 16
					if i >= 6 {
						size = 64
					}
					skipH264ScalingList(r, size)
				}
			}
		}
	}
	r.readUE() // log2_max_frame_num_minus4
	pocType := r.readUE()
	if pocType == 0 {
		r.readUE()
	} else if pocType == 1 {
		r.readBit()
		r.readSE()
		r.readSE()
		n := r.readUE()
		for i := 0; i < n && !r.err; i++ {
			r.readSE()
		}
	}
	r.readUE() // max_num_ref_frames
	r.readBit()
	wMbs := r.readUE() + 1
	hUnits := r.readUE() + 1
	frameOnly := r.readBit()
	if !frameOnly {
		r.readBit()
	}
	r.readBit() // direct_8x8_inference_flag
	cropL, cropR, cropT, cropB := 0, 0, 0, 0
	if r.readBit() {
		cropL = r.readUE()
		cropR = r.readUE()
		cropT = r.readUE()
		cropB = r.readUE()
	}
	if r.err {
		return info, false
	}
	width := wMbs * 16
	heightUnits := hUnits
	if !frameOnly {
		heightUnits *= 2
	}
	height := heightUnits * 16
	cropUnitX, cropUnitY := 1, 1
	if !frameOnly {
		cropUnitY = 2
	}
	switch info.chroma {
	case 1:
		cropUnitX, cropUnitY = 2, 2
		if frameOnly {
			cropUnitY = 2
		} else {
			cropUnitY = 4
		}
	case 2:
		cropUnitX, cropUnitY = 2, 1
		if !frameOnly {
			cropUnitY = 2
		}
	default:
		if !frameOnly {
			cropUnitY = 2
		}
	}
	width -= (cropL + cropR) * cropUnitX
	height -= (cropT + cropB) * cropUnitY
	if width <= 0 || height <= 0 {
		return info, false
	}
	info.width, info.height = width, height
	return info, true
}
