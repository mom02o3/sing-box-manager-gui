//go:build linux

package tuncap

import (
	"encoding/binary"
	"path/filepath"
	"testing"
)

func TestParseCapEff(t *testing.T) {
	cases := []struct {
		name   string
		status string
		want   uint64
		ok     bool
	}{
		{
			name:   "无任何能力",
			status: "Name:\tcat\nCapInh:\t0000000000000000\nCapEff:\t0000000000000000\n",
			want:   0,
			ok:     true,
		},
		{
			name:   "全量边界集含 NET_ADMIN",
			status: "CapEff:\t000001ffffffffff\n",
			want:   0x1ffffffffff,
			ok:     true,
		},
		{
			name:   "只含 NET_ADMIN",
			status: "CapEff:\t0000000000001000\n",
			want:   capNetAdmin,
			ok:     true,
		},
		{
			name:   "缺少 CapEff 行",
			status: "CapInh:\t0000000000000000\n",
			ok:     false,
		},
		{
			name:   "位图无法解析",
			status: "CapEff:\tnot-a-number\n",
			ok:     false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := parseCapEff(tc.status)
			if ok != tc.ok || got != tc.want {
				t.Fatalf("parseCapEff() = %#x, %v; want %#x, %v", got, ok, tc.want, tc.ok)
			}
		})
	}
}

// 当前测试进程通常没有 CAP_NET_ADMIN，能力不可用时必须给出原因而不是静默禁用。
func TestDetectWithoutCapabilityExplainsReason(t *testing.T) {
	if got := Detect("/tmp/bin/sing-box"); !got.Available {
		if got.Reason == "" || got.Hint == "" {
			t.Fatalf("不可用时缺少原因或修复提示: %#v", got)
		}
		return
	}
	if Detect("/tmp/bin/sing-box").Reason != "" {
		t.Fatal("可用时不应给出失败原因")
	}
}

func fileCapabilities(magic, permittedLow uint32) []byte {
	raw := make([]byte, 20)
	binary.LittleEndian.PutUint32(raw[0:4], magic)
	binary.LittleEndian.PutUint32(raw[4:8], permittedLow)
	return raw
}

func TestParseFileCapabilities(t *testing.T) {
	cases := []struct {
		name string
		raw  []byte
		want bool
	}{
		{name: "rev2 含 NET_ADMIN", raw: fileCapabilities(0x02000001, uint32(capNetAdmin)), want: true},
		{name: "rev3 含 NET_ADMIN", raw: fileCapabilities(0x03000001, uint32(capNetAdmin)), want: true},
		{name: "rev2 只含其他能力", raw: fileCapabilities(0x02000001, 1<<7), want: false},
		{name: "未知版本", raw: fileCapabilities(0x01000001, uint32(capNetAdmin)), want: false},
		{name: "长度不足", raw: []byte{1, 0, 0, 0}, want: false},
		{name: "空值", raw: nil, want: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := parseFileCapabilities(tc.raw); got != tc.want {
				t.Fatalf("parseFileCapabilities() = %v; want %v", got, tc.want)
			}
		})
	}
}

// 内核二进制不存在或没有文件能力时不能误判为可用。
func TestKernelBinaryWithoutCapability(t *testing.T) {
	if kernelBinaryCanCreateTUN(filepath.Join(t.TempDir(), "missing-sing-box")) {
		t.Fatal("缺少文件能力的内核被误判为可用")
	}
}
