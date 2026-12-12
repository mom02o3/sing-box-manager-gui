package api

import (
	"encoding/json"
	"fmt"
	"net"
	"net/netip"
	"reflect"
	"strings"

	"github.com/xiaobei/singbox-manager/internal/builder"
	"github.com/xiaobei/singbox-manager/internal/gateway"
	"github.com/xiaobei/singbox-manager/internal/runtimecontrol"
	"github.com/xiaobei/singbox-manager/internal/storage"
)

func validatePatchedConfig(base, candidate string, settings *storage.Settings) error {
	var control struct {
		Experimental struct {
			Clash struct {
				Address string `json:"external_controller"`
				Secret  string `json:"secret"`
			} `json:"clash_api"`
		} `json:"experimental"`
	}
	if json.Unmarshal([]byte(candidate), &control) != nil {
		return fmt.Errorf("补丁后的内核控制配置格式无效")
	}
	if clash := control.Experimental.Clash; clash.Address != "" {
		host, _, _ := net.SplitHostPort(clash.Address)
		ip, _ := netip.ParseAddr(host)
		if _, err := runtimecontrol.NewClient(clash.Address, clash.Secret); err != nil || !ip.Unmap().IsLoopback() {
			return fmt.Errorf("内核控制接口须使用有效的回环 IP 和端口")
		}
	}
	if settings.DeploymentRole != "gateway" {
		return nil
	}

	var before, after struct {
		Inbounds  []map[string]any   `json:"inbounds"`
		Outbounds []builder.Outbound `json:"outbounds"`
		Route     map[string]any     `json:"route"`
		DNS       struct {
			Servers []map[string]any `json:"servers"`
		} `json:"dns"`
	}
	if json.Unmarshal([]byte(base), &before) != nil || json.Unmarshal([]byte(candidate), &after) != nil {
		return fmt.Errorf("补丁后的网关配置格式无效")
	}
	if !reflect.DeepEqual(gatewayInbounds(before.Inbounds), gatewayInbounds(after.Inbounds)) {
		return fmt.Errorf("请通过「部署与设备」修改网关 TUN、TProxy 和 LAN DNS 入站")
	}
	if !sameGatewayUpstream(before.Route, after.Route) ||
		!reflect.DeepEqual(bypassMatches(before.Route), bypassMatches(after.Route)) {
		return fmt.Errorf("请通过「部署与设备」修改网关上游接口和系统绕过规则")
	}
	if hasLANDNSRoute(before.Route) && !hasLANDNSRoute(after.Route) {
		return fmt.Errorf("网关 LAN DNS 入站需要保留 DNS 劫持规则")
	}
	if gateway.Normalize(settings.Gateway).AccessMode == "dns" {
		if !reflect.DeepEqual(fakeIPPools(before.DNS.Servers), fakeIPPools(after.DNS.Servers)) {
			return fmt.Errorf("请通过「部署与设备」修改 DNS 旁路的 FakeIP 地址池")
		}
		if !sameDNSBypassRouting(before.Route, after.Route, before.Outbounds, after.Outbounds) {
			return fmt.Errorf("DNS 旁路按流量规则和出站生成 DNS 分流，请通过管理界面修改路由规则、规则集、最终出站及出站的分流策略")
		}
	}
	return nil
}

func sameDNSBypassRouting(before, after map[string]any, oldOutbounds, newOutbounds []builder.Outbound) bool {
	for _, key := range []string{"rules", "rule_set", "final"} {
		if !reflect.DeepEqual(before[key], after[key]) {
			return false
		}
	}
	if reflect.DeepEqual(oldOutbounds, newOutbounds) {
		return true
	}
	tags := make(map[string]bool)
	final, _ := before["final"].(string)
	tags[final] = true
	rules, _ := before["rules"].([]any)
	for _, entry := range rules {
		rule, _ := entry.(map[string]any)
		if tag, ok := rule["outbound"].(string); ok {
			tags[tag] = true
		}
	}
	for tag := range tags {
		if builder.DNSBypassOutboundKind(oldOutbounds, tag) != builder.DNSBypassOutboundKind(newOutbounds, tag) {
			return false
		}
	}
	return true
}

func gatewayInbounds(inbounds []map[string]any) []map[string]any {
	var managed []map[string]any
	for _, inbound := range inbounds {
		switch {
		case inbound["tag"] == "tun-in", inbound["tag"] == "dns-tproxy", inbound["tag"] == "lan-dns":
			managed = append(managed, inbound)
		case inbound["type"] == "tun", inbound["type"] == "tproxy":
			managed = append(managed, inbound)
		}
	}
	return managed
}

func sameGatewayUpstream(before, after map[string]any) bool {
	for _, key := range []string{"default_interface", "auto_detect_interface", "default_mark", "default_network_strategy"} {
		if !reflect.DeepEqual(before[key], after[key]) {
			return false
		}
	}
	return true
}

func hasLANDNSRoute(route map[string]any) bool {
	rules, _ := route["rules"].([]any)
	for _, entry := range rules {
		rule, _ := entry.(map[string]any)
		if rule["action"] != "hijack-dns" || rule["invert"] == true {
			continue
		}
		if rule["inbound"] == "lan-dns" {
			return true
		}
		tags, _ := rule["inbound"].([]any)
		for _, tag := range tags {
			if tag == "lan-dns" {
				return true
			}
		}
	}
	return false
}

func fakeIPPools(servers []map[string]any) []any {
	var pools []any
	for _, server := range servers {
		if server["type"] == "fakeip" {
			pools = append(pools, []any{server["tag"], server["inet4_range"], server["inet6_range"]})
		}
	}
	return pools
}

// jailPatchConflict 在启用 jail 时拒绝补丁里再写 network_namespaces 或 jail 相关的 tun 入站，
// 避免与设置里的开关产生重复条目。补丁文本解析失败时交给补丁管线自己报错。
func jailPatchConflict(text string) error {
	if strings.TrimSpace(text) == "" {
		return nil
	}
	var ops []struct {
		Path  string          `json:"path"`
		Value json.RawMessage `json:"value"`
	}
	if err := json.Unmarshal([]byte(text), &ops); err != nil {
		return nil
	}
	for _, op := range ops {
		if op.Path == "/network_namespaces" || strings.HasPrefix(op.Path, "/network_namespaces/") {
			return fmt.Errorf("jail 已启用，请删除补丁里的 network_namespaces，改用设置里的开关")
		}
		if !strings.HasPrefix(op.Path, "/inbounds") || len(op.Value) == 0 {
			continue
		}
		// 标量操作也要拦：例如给已有入站加 netns 或改 tag。
		if strings.HasSuffix(op.Path, "/netns") || strings.HasSuffix(op.Path, "/tag") {
			var scalar string
			if json.Unmarshal(op.Value, &scalar) == nil &&
				(scalar == builder.JailNetnsTag || scalar == builder.JailTunTag) {
				return fmt.Errorf("jail 已启用，请删除补丁里对 jail 入站的修改，改用设置里的开关")
			}
			continue
		}
		var inbound struct {
			Tag   string `json:"tag"`
			Netns string `json:"netns"`
		}
		if json.Unmarshal(op.Value, &inbound) == nil &&
			(inbound.Netns == builder.JailNetnsTag || inbound.Tag == builder.JailTunTag) {
			return fmt.Errorf("jail 已启用，请删除补丁里的 %s 入站，改用设置里的开关", builder.JailTunTag)
		}
	}
	return nil
}

// jailEntriesInConfig 报告配置是否引用了 jail 命名空间或 jail-tun 入站。
// 未启用 jail 时内核拒绝启动这类配置，导入补丁前需要先拦截。
func jailEntriesInConfig(raw string) bool {
	var config struct {
		NetworkNamespaces []struct {
			Tag string `json:"tag"`
		} `json:"network_namespaces"`
		Inbounds []struct {
			Type  string `json:"type"`
			Tag   string `json:"tag"`
			Netns string `json:"netns"`
		} `json:"inbounds"`
	}
	if json.Unmarshal([]byte(raw), &config) != nil {
		return false
	}
	for _, namespace := range config.NetworkNamespaces {
		if namespace.Tag == builder.JailNetnsTag {
			return true
		}
	}
	for _, inbound := range config.Inbounds {
		if inbound.Type == "tun" && (inbound.Netns == builder.JailNetnsTag || inbound.Tag == builder.JailTunTag) {
			return true
		}
	}
	return false
}
