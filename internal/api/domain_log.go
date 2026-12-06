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
	"github.com/xiaobei/singbox-manager/internal/dnsquery"
	"github.com/xiaobei/singbox-manager/internal/logger"
)

const domainLogRetention = 30 * time.Minute
const maxLoggedDomainRuleBytes = 1024
const maxLoggedDomains = 300

type domainFailure struct {
	Domain   string `json:"domain"`
	FailedAt int64  `json:"failed_at"`
	Rule     string `json:"rule"`
	Outbound string `json:"outbound"`
}

type domainObservation struct {
	Domain   string `json:"domain"`
	At       int64  `json:"at"`
	Rule     string `json:"rule"`
	Outbound string `json:"outbound"`
	DNS      bool   `json:"dns,omitempty"`
}

type domainLogContext struct {
	domain, rule, outbound string
	start, lastSeen        time.Time
	lanDNS                 bool
}

type domainLogSnapshot struct {
	SampledAt    int64               `json:"sampled_at"`
	Failures     []domainFailure     `json:"failures"`
	Observations []domainObservation `json:"observations"`
	DomainBases  domainBases         `json:"domain_bases"`
}

type domainLogTracker struct {
	mu           sync.Mutex
	cursor       string
	lastScan     time.Time
	contexts     map[string]domainLogContext
	failures     map[string]domainFailure
	observations map[string]domainObservation
	readErr      error
}

var domainLogLine = regexp.MustCompile(`^([+-]\d{4} \d{4}-\d{2}-\d{2} \d{2}:\d{2}:\d{2}) (INFO|DEBUG|ERROR|TRACE)(?: \[(\d+)(?: [^\]]+)?\])? (.*)$`)
var domainInbound = regexp.MustCompile(`^inbound/[^\[]+\[([^\]]+)\]: (?:\[[^\]]+\] )?inbound (?:packet )?connection (from|to) (\S+)$`)
var domainOutbound = regexp.MustCompile(`^outbound/[^\[]+\[(.*?)\]: outbound (?:packet )?connection(?: to (\S+))?$`)
var domainDialError = regexp.MustCompile(`^connection: open (?:packet )?connection to (\[[^\]]+\](?::\d+)?|\S+?)(?: using outbound/[^\[]+\[(.*?)\])?: `)
var domainListenError = regexp.MustCompile(`^connection: listen packet connection using\s+(?:(?:using )?outbound/[^\[]+\[(.*?)\])?: `)
var domainDNSAnswer = regexp.MustCompile(`^dns: (?:exchanged|cached) (?:[A-Z0-9]+ )?(\S+)(?:(?: [A-Z0-9]+)? \S+)? \d+ IN (?:A|AAAA|CNAME|HTTPS|SVCB) `)
var domainDNSError = regexp.MustCompile(`^dns: exchange failed for (\S+) IN [A-Z0-9]+: `)

func loggedDNSDomain(message string) string {
	if domain, _ := dnsquery.LoggedQuestion(message); domain != "" {
		return normalizeDomainName(domain)
	}
	for _, pattern := range []*regexp.Regexp{domainDNSAnswer, domainDNSError} {
		if match := pattern.FindStringSubmatch(message); match != nil {
			return normalizeDomainName(match[1])
		}
	}
	return ""
}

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

func (t *domainLogTracker) observe(lines []string, now time.Time) {
	for _, line := range lines {
		if strings.Contains(line, " INFO sing-box started (") {
			clear(t.contexts)
		}
		if !strings.Contains(line, "] inbound/") && !strings.Contains(line, "] outbound/") &&
			!strings.Contains(line, "] router: ") && !strings.Contains(line, "] connection: ") && !strings.Contains(line, " dns: ") {
			continue
		}
		parts := domainLogLine.FindStringSubmatch(line)
		if parts == nil {
			continue
		}
		at, err := time.Parse("-0700 2006-01-02 15:04:05", parts[1])
		if err != nil || now.Sub(at) > domainLogRetention || at.After(now.Add(time.Second)) {
			continue
		}
		level, id, message := parts[2], parts[3], parts[4]
		if id == "" && !strings.HasPrefix(message, "dns: ") {
			continue
		}
		context := t.contexts[id]

		switch {
		case strings.HasPrefix(message, "inbound/"):
			fields := domainInbound.FindStringSubmatch(message)
			if fields == nil {
				continue
			}
			if fields[2] == "from" {
				delete(t.contexts, id)
				if fields[1] == "lan-dns" {
					t.contexts[strings.Clone(id)] = domainLogContext{lanDNS: true, start: at, lastSeen: at}
				}
				continue
			}
			context.domain = endpointDomain(fields[3])
		case strings.HasPrefix(message, "outbound/"):
			fields := domainOutbound.FindStringSubmatch(message)
			if fields == nil || context.lanDNS {
				continue
			}
			host := endpointDomain(fields[2])
			if context.domain == "" {
				context.domain = host
			}
			// 代理链后续拨号可能访问节点自身的域名，保留原始连接目标。
			if context.outbound == "" && (host == "" || host == context.domain) {
				context.outbound = strings.Clone(fields[1])
			}
		case strings.HasPrefix(message, "dns: "):
			if domain := loggedDNSDomain(message); domain != "" {
				if context.lanDNS {
					context.lastSeen = at
					t.contexts[id] = context
				}
				t.recordObservation(domainObservation{Domain: strings.Clone(domain), At: at.UnixMilli(), DNS: true})
			}
			continue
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
			} else {
				continue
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
		if context.domain != "" || context.rule != "" || context.outbound != "" {
			if context.start.IsZero() {
				context.start = at
			}
			context.lastSeen = at
			t.contexts[strings.Clone(id)] = context
			if context.domain != "" && !context.lanDNS {
				t.recordObservation(domainObservation{Domain: context.domain, At: context.start.UnixMilli(), Rule: context.rule, Outbound: context.outbound})
			}
		}
	}
}

func (t *domainLogTracker) recordObservation(observation domainObservation) {
	current, ok := t.observations[observation.Domain]
	if ok {
		switch {
		case current.DNS == observation.DNS && current.At > observation.At:
			return
		case observation.DNS && !current.DNS && observation.At-current.At < domainLogRetention.Milliseconds():
			return
		case current.DNS && !observation.DNS && current.At-observation.At >= domainLogRetention.Milliseconds():
			return
		}
	}
	t.observations[observation.Domain] = observation
}

func (t *domainLogTracker) recordFailure(context domainLogContext, at time.Time) {
	if context.domain == "" || t.failures[context.domain].FailedAt > at.UnixMilli() {
		return
	}
	t.failures[context.domain] = domainFailure{Domain: context.domain, FailedAt: at.UnixMilli(), Rule: context.rule, Outbound: context.outbound}
}

func (t *domainLogTracker) snapshot(path string, now time.Time) (domainLogSnapshot, error) {
	t.mu.Lock()
	defer t.mu.Unlock()

	if t.contexts == nil {
		t.contexts = make(map[string]domainLogContext)
		t.failures = make(map[string]domainFailure)
		t.observations = make(map[string]domainObservation)
	}
	if now.Sub(t.lastScan) >= time.Second {
		// 超过保留窗口后旧游标可能落后许多批次，从尾部重新接入。
		if now.Sub(t.lastScan) >= domainLogRetention {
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
			if now.Sub(context.lastSeen) > domainLogRetention {
				delete(t.contexts, id)
			}
		}
		if len(t.contexts) > 4096 {
			ids := make([]string, 0, len(t.contexts))
			for id := range t.contexts {
				ids = append(ids, id)
			}
			slices.SortFunc(ids, func(a, b string) int { return t.contexts[b].lastSeen.Compare(t.contexts[a].lastSeen) })
			for _, id := range ids[4096:] {
				delete(t.contexts, id)
			}
		}
	}
	cutoff := now.Add(-domainLogRetention).UnixMilli()
	failures := make([]domainFailure, 0, len(t.failures))
	for domain, failure := range t.failures {
		if failure.FailedAt < cutoff {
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
	if len(failures) > maxLoggedDomains {
		for _, failure := range failures[maxLoggedDomains:] {
			delete(t.failures, failure.Domain)
		}
		failures = failures[:maxLoggedDomains]
	}
	observations := make([]domainObservation, 0, len(t.observations))
	for domain, observation := range t.observations {
		if observation.At < cutoff {
			delete(t.observations, domain)
		} else {
			observations = append(observations, observation)
		}
	}
	slices.SortFunc(observations, func(a, b domainObservation) int {
		if a.DNS != b.DNS {
			if a.DNS {
				return 1
			}
			return -1
		}
		if a.At != b.At {
			return cmp.Compare(b.At, a.At)
		}
		return cmp.Compare(a.Domain, b.Domain)
	})
	if len(observations) > maxLoggedDomains {
		for _, observation := range observations[maxLoggedDomains:] {
			delete(t.observations, observation.Domain)
		}
		observations = observations[:maxLoggedDomains]
	}
	return domainLogSnapshot{SampledAt: now.UnixMilli(), Failures: failures, Observations: observations}, t.readErr
}

func (s *Server) runtimeDomainLog(c *gin.Context) {
	snapshot, err := s.domainLog.snapshot(filepath.Join(s.store.GetDataDir(), "logs", "singbox.log"), time.Now())
	if err != nil {
		c.JSON(500, gin.H{"error": "无法读取内核连接日志"})
		return
	}
	bases := make(domainBases, len(snapshot.Failures)+len(snapshot.Observations))
	for _, failure := range snapshot.Failures {
		bases.add(failure.Domain)
	}
	for _, observation := range snapshot.Observations {
		bases.add(observation.Domain)
	}
	snapshot.DomainBases = bases
	c.Header("Cache-Control", "no-store")
	c.JSON(200, gin.H{"data": snapshot})
}
