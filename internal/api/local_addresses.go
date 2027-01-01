package api

import (
	"net"
	"net/http"
	"net/netip"
	"sort"
	"strings"

	"github.com/gin-gonic/gin"
)

// LocalAddress 是运行 sing-box 的主机可提供局域网设备使用的 IPv4 地址。
type LocalAddress struct {
	Interface string `json:"interface"`
	Address   string `json:"address"`
}

// 虚拟网卡通常不是局域网设备应使用的代理地址，排序时后置，但保留候选让用户自行确认。
var virtualInterfacePrefixes = []string{
	"br-", "docker", "tap", "tailscale", "tun", "utun", "vboxnet",
	"veth", "vethernet", "virbr", "vmnet", "wg", "zt",
}

type localAddressEntry struct {
	LocalAddress
	virtual bool
	private bool
}

func isVirtualInterface(iface net.Interface) bool {
	if iface.Flags&net.FlagPointToPoint != 0 {
		return true
	}
	name := strings.ToLower(iface.Name)
	for _, prefix := range virtualInterfacePrefixes {
		if strings.HasPrefix(name, prefix) {
			return true
		}
	}
	return false
}

// localAddresses 枚举可选的 mixed 代理地址：仅取非回环、非链路本地的 IPv4，
// 物理网卡与私有网段优先，去重后返回；mixed 入站只监听 IPv4，IPv6 地址不可用。
func localAddresses(ifaces []net.Interface, addrsOf func(net.Interface) ([]net.Addr, error)) []LocalAddress {
	entries := make([]localAddressEntry, 0, len(ifaces))
	for _, iface := range ifaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, err := addrsOf(iface)
		if err != nil {
			continue
		}
		for _, raw := range addrs {
			var ip net.IP
			switch value := raw.(type) {
			case *net.IPNet:
				ip = value.IP
			case *net.IPAddr:
				ip = value.IP
			default:
				continue
			}
			addr, ok := netip.AddrFromSlice(ip)
			if !ok {
				continue
			}
			addr = addr.Unmap()
			// IsGlobalUnicast 排除回环、链路本地、组播、未指定和广播地址。
			if !addr.Is4() || !addr.IsGlobalUnicast() {
				continue
			}
			entries = append(entries, localAddressEntry{
				LocalAddress: LocalAddress{Interface: iface.Name, Address: addr.String()},
				virtual:      isVirtualInterface(iface),
				private:      addr.IsPrivate(),
			})
		}
	}

	sort.SliceStable(entries, func(i, j int) bool {
		left, right := entries[i], entries[j]
		if left.virtual != right.virtual {
			return !left.virtual
		}
		if left.private != right.private {
			return left.private
		}
		leftName, rightName := strings.ToLower(left.Interface), strings.ToLower(right.Interface)
		if leftName != rightName {
			return leftName < rightName
		}
		return left.Address < right.Address
	})

	seen := make(map[string]bool, len(entries))
	result := make([]LocalAddress, 0, len(entries))
	for _, entry := range entries {
		if seen[entry.Address] {
			continue
		}
		seen[entry.Address] = true
		result = append(result, entry.LocalAddress)
	}
	return result
}

// getLocalAddresses 返回当前主机可用于连接 mixed 代理的 IPv4 候选地址。
func (s *Server) getLocalAddresses(c *gin.Context) {
	ifaces, err := net.Interfaces()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"data": localAddresses(ifaces, func(iface net.Interface) ([]net.Addr, error) {
		return iface.Addrs()
	})})
}
