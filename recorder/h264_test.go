package recorder

import (
	"bytes"
	"encoding/hex"
	"testing"
)

// 取自真实 Agora 直播（360x640 High profile）关键帧的 SPS/PPS。
const (
	testH264SPSHex = "2764001eac56817051e5e6e02020a0da08846a00"
	testH264PPSHex = "28ee3cb0"
	testAvcCHex    = "0164001effe100142764001eac56817051e5e6e02020a0da08846a0001000428ee3cb0fdf8f800"
)

func mustHex(t *testing.T, s string) []byte {
	t.Helper()
	b, err := hex.DecodeString(s)
	if err != nil {
		t.Fatalf("hex: %v", err)
	}
	return b
}

func TestBuildAVCCFromSPSPPS(t *testing.T) {
	sps := mustHex(t, testH264SPSHex)
	pps := mustHex(t, testH264PPSHex)
	got, err := buildAVCC(sps, pps)
	if err != nil {
		t.Fatalf("buildAVCC: %v", err)
	}
	want := mustHex(t, testAvcCHex)
	if !bytes.Equal(got, want) {
		t.Fatalf("avcC 不匹配:\n got %x\nwant %x", got, want)
	}
}

func TestParseH264SPS(t *testing.T) {
	info, ok := parseH264SPS(mustHex(t, testH264SPSHex))
	if !ok {
		t.Fatal("parseH264SPS failed")
	}
	if info.width != 360 || info.height != 640 {
		t.Fatalf("宽高 = %dx%d，期望 360x640", info.width, info.height)
	}
	if info.chroma != 1 || info.bitDepthLuma != 8 || info.bitDepthChroma != 8 {
		t.Fatalf("色度/位深 = %+v", info)
	}
}

func TestH264AnnexBToAVCC(t *testing.T) {
	sps := mustHex(t, testH264SPSHex)
	pps := mustHex(t, testH264PPSHex)
	idr := mustHex(t, "6588840023fffe") // 迷你 IDR 片段（仅验证拆包/长度前缀）
	annexB := []byte{0, 0, 0, 1}
	annexB = append(annexB, sps...)
	annexB = append(annexB, 0, 0, 0, 1)
	annexB = append(annexB, pps...)
	annexB = append(annexB, 0, 0, 1)
	annexB = append(annexB, idr...)

	s, p := h264ParamSets(annexB)
	if !bytes.Equal(s, sps) || !bytes.Equal(p, pps) {
		t.Fatalf("SPS/PPS 提取失败: %x / %x", s, p)
	}
	avcc := h264ToAVCC(annexB)
	want := []byte{0, 0, 0, byte(len(sps))}
	want = append(want, sps...)
	want = append(want, 0, 0, 0, byte(len(pps)))
	want = append(want, pps...)
	want = append(want, 0, 0, 0, byte(len(idr)))
	want = append(want, idr...)
	if !bytes.Equal(avcc, want) {
		t.Fatalf("AVCC 转换不匹配:\n got %x\nwant %x", avcc, want)
	}
	// 已转换过的 AVCC 数据应保持原样。
	if again := h264ToAVCC(avcc); !bytes.Equal(again, avcc) {
		t.Fatalf("AVCC 二次转换发生变化")
	}
}
