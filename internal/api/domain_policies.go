package api

import (
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/xiaobei/singbox-manager/internal/storage"
	"golang.org/x/net/publicsuffix"
)

// domainBases 将连接域名映射到快捷添加可用的最短后缀。空值表示域名本身是公共后缀。
type domainBases map[string]string

func (bases domainBases) add(host string) {
	domain := normalizeDomainName(host)
	if domain == "" {
		return
	}
	if _, exists := bases[domain]; exists {
		return
	}
	base, err := publicsuffix.EffectiveTLDPlusOne(domain)
	if err != nil && !strings.Contains(domain, ".") {
		// 单标签内网主机（例如 printer）仍可添加，已知顶级域则没有可用后缀。
		if _, icann := publicsuffix.PublicSuffix(domain); !icann {
			base = domain
		}
	}
	bases[domain] = base
}

const (
	directDomainPolicyID = "custom-domain-direct"
	proxyDomainPolicyID  = "custom-domain-proxy"
	maxPolicyDomains     = 5000
)

func isDomainPolicy(id string) bool {
	return id == directDomainPolicyID || id == proxyDomainPolicyID
}

func activeDomainSuffixes(rule storage.Rule) []string {
	if rule.Enabled {
		return rule.Values
	}
	return nil
}

func domainPolicies(rules []storage.Rule) [2]storage.Rule {
	policies := [2]storage.Rule{
		{ID: directDomainPolicyID, Name: "自定义直连域名", RuleType: "domain_suffix", Values: []string{}, Outbound: "DIRECT", Enabled: true, Priority: 0},
		{ID: proxyDomainPolicyID, Name: "自定义代理域名", RuleType: "domain_suffix", Values: []string{}, Outbound: "Proxy", Enabled: true, Priority: 1},
	}
	for i, policy := range policies {
		if index := slices.IndexFunc(rules, func(rule storage.Rule) bool { return rule.ID == policy.ID }); index >= 0 {
			policies[i].Values = rules[index].Values
			policies[i].Enabled = rules[index].Enabled
		}
	}
	return policies
}

// 默认空策略只显示在规则页，避免生成没有匹配条件的路由规则。
func withDefaultDomainPolicies(rules []storage.Rule) []storage.Rule {
	for _, policy := range domainPolicies(nil) {
		if !slices.ContainsFunc(rules, func(rule storage.Rule) bool { return rule.ID == policy.ID }) {
			rules = append(rules, policy)
		}
	}
	return rules
}

func (s *Server) editDomainPolicy(c *gin.Context) {
	id := c.Param("id")
	if !isDomainPolicy(id) {
		c.JSON(http.StatusNotFound, gin.H{"error": "域名策略不存在"})
		return
	}
	var req struct {
		Domain          string    `json:"domain"`
		Domains         *[]string `json:"domains"`
		PreviousDomains *[]string `json:"previous_domains"`
		Enabled         *bool     `json:"enabled"`
	}
	if c.ShouldBindJSON(&req) != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "域名参数格式无效"})
		return
	}

	// 管理 API 的写锁覆盖读取、修改和落盘，避免并发追加与编辑互相覆盖。
	policies := domainPolicies(s.store.GetRules())
	direct, proxy := &policies[0], &policies[1]
	target, opposite := direct, proxy
	if id == proxyDomainPolicyID {
		target, opposite = proxy, direct
	}
	previous := *target
	switch {
	case c.Request.Method == http.MethodPost:
		if !target.Enabled {
			c.JSON(http.StatusConflict, gin.H{"error": "该域名策略已停用，请在分流规则中启用后再快捷添加"})
			return
		}
		domain := normalizeDomainName(req.Domain)
		if domain == "" {
			c.JSON(http.StatusBadRequest, gin.H{"error": "请输入有效域名"})
			return
		}
		// 同名后缀可以移动，父后缀仍会先走直连。
		if id == proxyDomainPolicyID {
			for _, suffix := range activeDomainSuffixes(*opposite) {
				if strings.HasSuffix(domain, "."+suffix) {
					c.JSON(http.StatusConflict, gin.H{"error": fmt.Sprintf("「%s」已被直连后缀「%s」覆盖，请先调整直连策略", domain, suffix)})
					return
				}
			}
		}
		if !slices.Contains(previous.Values, domain) {
			target.Values = append(target.Values, domain)
		}
	case req.Enabled != nil && req.Domains == nil && req.PreviousDomains == nil:
		target.Enabled = *req.Enabled
	default:
		if req.Domains == nil || req.PreviousDomains == nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "请提供编辑前后的域名列表"})
			return
		}
		if !slices.Equal(previous.Values, *req.PreviousDomains) {
			c.JSON(http.StatusConflict, gin.H{"error": "域名策略已更新，请重新载入后再保存"})
			return
		}
		target.Values = *req.Domains
	}

	if len(target.Values) > maxPolicyDomains {
		c.JSON(http.StatusBadRequest, gin.H{"error": fmt.Sprintf("每条域名策略最多保存 %d 个域名后缀", maxPolicyDomains)})
		return
	}
	domains := make([]string, 0, len(target.Values))
	seen := make(map[string]bool, len(target.Values))
	for _, value := range target.Values {
		domain := normalizeDomainName(strings.TrimPrefix(strings.TrimSpace(value), "."))
		if domain == "" {
			c.JSON(http.StatusBadRequest, gin.H{"error": fmt.Sprintf("域名后缀无效：%s", value)})
			return
		}
		if !seen[domain] {
			domains = append(domains, domain)
			seen[domain] = true
		}
	}
	target.Values = domains
	moved := false
	if target.Enabled && opposite.Enabled {
		remaining := slices.DeleteFunc(opposite.Values, func(domain string) bool { return seen[domain] })
		moved = len(remaining) != len(opposite.Values)
		opposite.Values = remaining
	}
	routingChanged := moved || !slices.Equal(activeDomainSuffixes(previous), activeDomainSuffixes(*target))
	changed := moved || previous.Enabled != target.Enabled || !slices.Equal(previous.Values, target.Values)
	application, warning := "saved", ""
	if changed {
		if err := s.store.SaveDomainPolicies(policies[:]...); err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "保存域名策略失败"})
			return
		}
		application = "unchanged"
		if routingChanged {
			var err error
			application, err = s.autoApplyChange()
			if err != nil {
				warning = "域名策略已保存，但配置应用失败，请在配置审阅中检查并应用：" + err.Error()
			}
		}
	}
	c.JSON(http.StatusOK, gin.H{"changed": changed, "moved": moved, "application": application, "warning": warning})
}
