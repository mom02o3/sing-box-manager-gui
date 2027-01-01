package api

import (
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"testing"
)

func ipNet(t *testing.T, cidr string) net.Addr {
	t.Helper()
	ip, network, err := net.ParseCIDR(cidr)
	if err != nil {
		t.Fatal(err)
	}
	return &net.IPNet{IP: ip, Mask: network.Mask}
}

func TestLocalAddressesFiltersUnusableIPv4AndOrdersPhysicalFirst(t *testing.T) {
	ifaces := []net.Interface{
		{Name: "lo0", Flags: net.FlagUp | net.FlagLoopback},
		{Name: "en9", Flags: 0},
		{Name: "en1", Flags: net.FlagUp},
		{Name: "en0", Flags: net.FlagUp},
		{Name: "en5", Flags: net.FlagUp},
		{Name: "docker0", Flags: net.FlagUp},
		{Name: "utun3", Flags: net.FlagUp | net.FlagPointToPoint},
	}
	addrs := map[string][]net.Addr{
		"lo0": {ipNet(t, "127.0.0.1/8")},
		"en9": {ipNet(t, "192.168.31.60/24")},
		"en0": {
			ipNet(t, "192.168.31.31/24"),
			ipNet(t, "fe80::1/64"),
			ipNet(t, "169.254.10.20/16"),
			ipNet(t, "0.0.0.0/0"),
			ipNet(t, "224.0.0.1/4"),
			&net.IPAddr{IP: net.ParseIP("192.168.31.32")},
		},
		"en5":     {ipNet(t, "203.0.113.9/24")},
		"docker0": {ipNet(t, "172.17.0.1/16")},
		"utun3":   {ipNet(t, "10.8.0.2/32")},
	}

	got := localAddresses(ifaces, func(iface net.Interface) ([]net.Addr, error) {
		if iface.Name == "en1" {
			return nil, errors.New("无法读取网卡地址")
		}
		return addrs[iface.Name], nil
	})

	want := []LocalAddress{
		{Interface: "en0", Address: "192.168.31.31"},
		{Interface: "en0", Address: "192.168.31.32"},
		{Interface: "en5", Address: "203.0.113.9"},
		{Interface: "docker0", Address: "172.17.0.1"},
		{Interface: "utun3", Address: "10.8.0.2"},
	}
	if len(got) != len(want) {
		t.Fatalf("localAddresses() = %+v, want %+v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("localAddresses()[%d] = %+v, want %+v", i, got[i], want[i])
		}
	}
}

func TestLocalAddressesDeduplicatesAndPrefersPhysicalInterface(t *testing.T) {
	ifaces := []net.Interface{
		{Name: "docker0", Flags: net.FlagUp},
		{Name: "en0", Flags: net.FlagUp},
		{Name: "en2", Flags: net.FlagUp},
	}
	addrs := map[string][]net.Addr{
		"docker0": {ipNet(t, "10.0.0.5/24")},
		"en0":     {ipNet(t, "10.0.0.5/24")},
		"en2":     {ipNet(t, "10.0.0.5/24"), ipNet(t, "10.0.0.6/24")},
	}

	got := localAddresses(ifaces, func(iface net.Interface) ([]net.Addr, error) {
		return addrs[iface.Name], nil
	})

	want := []LocalAddress{
		{Interface: "en0", Address: "10.0.0.5"},
		{Interface: "en2", Address: "10.0.0.6"},
	}
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("localAddresses() = %+v, want %+v", got, want)
	}

	if empty := localAddresses(nil, func(net.Interface) ([]net.Addr, error) { return nil, nil }); empty == nil || len(empty) != 0 {
		t.Fatalf("空网卡列表应返回空数组而不是 nil: %#v", empty)
	}
}

func TestLocalAddressesEndpointRequiresAuthAndReturnsIPv4Candidates(t *testing.T) {
	s := testServer(t)
	if r := request(s, "GET", "/api/system/addresses", nil, nil, ""); r.Code != http.StatusUnauthorized {
		t.Fatalf("未登录请求状态 = %d, want 401: %s", r.Code, r.Body.String())
	}

	cookie := setup(t, s)
	r := request(s, "GET", "/api/system/addresses", nil, cookie, "")
	if r.Code != http.StatusOK {
		t.Fatalf("状态 = %d, want 200: %s", r.Code, r.Body.String())
	}
	var body struct {
		Data []LocalAddress `json:"data"`
	}
	if err := json.Unmarshal(r.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.Data == nil {
		t.Fatalf("响应缺少 data 数组: %s", r.Body.String())
	}
	for _, entry := range body.Data {
		ip := net.ParseIP(entry.Address)
		if ip == nil || ip.To4() == nil || ip.IsLoopback() || ip.IsLinkLocalUnicast() || ip.IsUnspecified() || ip.IsMulticast() {
			t.Errorf("返回了不可用作代理地址的候选: %+v", entry)
		}
	}
}
