package api

import (
	"cmp"
	"net"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/xiaobei/singbox-manager/internal/logger"
)

const domainFailureRetention = 5 * time.Minute
const maxLoggedDomainRuleBytes = 1024

type domainFailure struct {
	Domain   string `json:"domain"`
	FailedAt int64  `json:"failed_at"`
	Rule     string `json:"rule"`
	Outbound string `json:"outbound"`
}

type domainLogContext struct {
	domain, rule, outbound string
	at                     time.Time
}

type domainFailureTracker struct {
	mu       sync.Mutex
	cursor   string
	lastScan time.Time
	contexts map[string]domainLogContext
	failures map[string]domainFailure
	readErr  error
}

var domainLogLine = regexp.MustCompile(`^([+-]\d{4} \d{4}-\d{2}-\d{2} \d{2}:\d{2}:\d{2}) (INFO|DEBUG|ERROR|TRACE) \[(\d+) [^\]]+\] (.*)$`)
var domainInbound = regexp.MustCompile(`^inbound/[^\[]+\[[^\]]+\]: inbound (?:packet )?connection (from|to) (\S+)$`)
var domainDialError = regexp.MustCompile(`^connection: open (?:packet )?connection to (\[[^\]]+\](?::\d+)?|\S+?)(?: using outbound/[^\[]+\[(.*?)\])?: `)
var domainListenError = regexp.MustCompile(`^connection: listen packet connection using\s+(?:(?:using )?outbound/[^\[]+\[(.*?)\])?: `)

func endpointDomain(endpoint string) string {
	host, _, err := net.SplitHostPort(endpoint)
	if err != nil {
		return ""
	}
	return strings.Clone(normalizeDomainName(host))
}

func loggedDomainRule(rule string) string {
	if len(rule) > maxLoggedDomainRuleBytes {
		return strings.ToValidUTF8(rule[:maxLoggedDomainRuleBytes], "") + "…"
	}
	return strings.Clone(rule)
}

func (t *domainFailureTracker) observe(lines []string, now time.Time) {
	for _, line := range lines {
		if strings.Contains(line, " INFO sing-box started (") {
			clear(t.contexts)
		}
		if !strings.Contains(line, "] inbound/") && !strings.Contains(line, "] router: ") && !strings.Contains(line, "] connection: ") {
			continue
		}
		parts := domainLogLine.FindStringSubmatch(line)
		if parts == nil {
			continue
		}
		at, err := time.Parse("-0700 2006-01-02 15:04:05", parts[1])
		if err != nil || now.Sub(at) > domainFailureRetention || at.After(now.Add(time.Second)) {
			continue
		}
		level, id, message := parts[2], parts[3], parts[4]
		context := t.contexts[id]

		switch {
		case strings.HasPrefix(message, "inbound/"):
			if fields := domainInbound.FindStringSubmatch(message); fields != nil {
				if fields[1] == "from" {
					delete(t.contexts, id)
					continue
				}
				context.domain = endpointDomain(fields[2])
			}
		case strings.HasPrefix(message, "router: sniffed "):
			if prefix, domain, ok := strings.Cut(message, ", domain: "); ok && !strings.HasSuffix(prefix, "protocol: dns") {
				domain, _, _ = strings.Cut(domain, ", ")
				if domain = normalizeDomainName(domain); domain != "" {
					context.domain = strings.Clone(domain)
				}
			}
		case strings.HasPrefix(message, "router: found fakeip domain: "),
			strings.HasPrefix(message, "router: found reserve mapped domain: "),
			strings.HasPrefix(message, "router: found reverse mapped domain: "):
			context.domain = strings.Clone(normalizeDomainName(message[strings.LastIndex(message, ": ")+2:]))
		case strings.HasPrefix(message, "router: match["):
			_, rule, _ := strings.Cut(message, "] ")
			_, action, _ := strings.Cut(rule, "=> ")
			if tag, ok := strings.CutPrefix(action, "route("); ok {
				context.rule = loggedDomainRule(rule)
				outbound, _, _ := strings.Cut(strings.TrimSuffix(tag, ")"), ",")
				context.outbound = strings.Clone(outbound)
			} else if action == "reject" || strings.HasPrefix(action, "reject(") {
				context.rule, context.outbound = loggedDomainRule(rule), "REJECT"
			}
		case message == "router: connection closed: rejected":
			context.outbound = "REJECT"
			t.recordFailure(context, at)
			delete(t.contexts, id)
			continue
		case level == "ERROR" && strings.HasPrefix(message, "connection: "):
			if fields := domainDialError.FindStringSubmatch(message); fields != nil {
				if context.domain == "" {
					context.domain = endpointDomain(fields[1])
				}
				if context.outbound == "" {
					context.outbound = strings.Clone(fields[2])
				}
			} else if fields := domainListenError.FindStringSubmatch(message); fields != nil {
				if context.outbound == "" {
					context.outbound = strings.Clone(fields[1])
				}
			} else if !strings.HasPrefix(message, "connection: report handshake success: ") &&
				!strings.HasPrefix(message, "connection: report packet handshake success: ") &&
				!strings.HasPrefix(message, "connection: connection upload handshake: ") &&
				!strings.HasPrefix(message, "connection: connection download handshake: ") {
				continue
			}
			t.recordFailure(context, at)
			delete(t.contexts, id)
			continue
		default:
			continue
		}
		if context.domain != "" || context.rule != "" {
			context.at = at
			t.contexts[strings.Clone(id)] = context
		}
	}
}

func (t *domainFailureTracker) recordFailure(context domainLogContext, at time.Time) {
	if context.domain == "" || t.failures[context.domain].FailedAt > at.UnixMilli() {
		return
	}
	t.failures[context.domain] = domainFailure{Domain: context.domain, FailedAt: at.UnixMilli(), Rule: context.rule, Outbound: context.outbound}
}

func (t *domainFailureTracker) snapshot(path string, now time.Time) ([]domainFailure, error) {
	t.mu.Lock()
	defer t.mu.Unlock()

	if t.contexts == nil {
		t.contexts = make(map[string]domainLogContext)
		t.failures = make(map[string]domainFailure)
	}
	if now.Sub(t.lastScan) >= time.Second {
		// 超过保留窗口后旧游标可能落后许多批次，从尾部重新接入。
		if now.Sub(t.lastScan) >= domainFailureRetention {
			t.cursor = ""
			clear(t.contexts)
		}
		t.lastScan = now
		// 跨批次按上下文 ID 关联。出现游标缺口时丢弃未完成的关联，避免误配。
		for range 4 {
			batch, err := logger.ReadLogBatch(path, t.cursor, logger.MaxLogBatchLines)
			t.readErr = err
			if err != nil {
				break
			}
			t.cursor = batch.Cursor
			if batch.Gap {
				clear(t.contexts)
			}
			t.observe(batch.Lines, now)
			if !batch.More {
				break
			}
		}
		for id, context := range t.contexts {
			if now.Sub(context.at) > domainFailureRetention {
				delete(t.contexts, id)
			}
		}
		if len(t.contexts) > 4096 {
			ids := make([]string, 0, len(t.contexts))
			for id := range t.contexts {
				ids = append(ids, id)
			}
			slices.SortFunc(ids, func(a, b string) int { return t.contexts[b].at.Compare(t.contexts[a].at) })
			for _, id := range ids[4096:] {
				delete(t.contexts, id)
			}
		}
	}
	failures := make([]domainFailure, 0, len(t.failures))
	for domain, failure := range t.failures {
		if failure.FailedAt < now.Add(-domainFailureRetention).UnixMilli() {
			delete(t.failures, domain)
		} else {
			failures = append(failures, failure)
		}
	}
	slices.SortFunc(failures, func(a, b domainFailure) int {
		if a.FailedAt != b.FailedAt {
			return cmp.Compare(b.FailedAt, a.FailedAt)
		}
		return cmp.Compare(a.Domain, b.Domain)
	})
	if len(failures) > 300 {
		for _, failure := range failures[300:] {
			delete(t.failures, failure.Domain)
		}
		failures = failures[:300]
	}
	return failures, t.readErr
}

func (s *Server) runtimeDomainFailures(c *gin.Context) {
	now := time.Now()
	failures, err := s.domainFailures.snapshot(filepath.Join(s.store.GetDataDir(), "logs", "singbox.log"), now)
	if err != nil {
		c.JSON(500, gin.H{"error": "无法读取内核连接失败日志"})
		return
	}
	bases := make(domainBases, len(failures))
	for _, failure := range failures {
		bases.add(failure.Domain)
	}
	c.Header("Cache-Control", "no-store")
	c.JSON(200, gin.H{"data": gin.H{"sampled_at": now.UnixMilli(), "failures": failures, "domain_bases": bases}})
}
