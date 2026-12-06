package api

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestDomainFailuresFromKernelLog(t *testing.T) {
	s := testServer(t)
	cookie := setup(t, s)
	const route = "/api/runtime/domain-failures"
	now := time.Now().Truncate(time.Second)
	dir := filepath.Join(s.store.GetDataDir(), "logs")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	file, err := os.Create(filepath.Join(dir, "singbox.log"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = file.Close() })

	writeLog := func(at time.Time, message string) {
		t.Helper()
		if _, err := fmt.Fprintln(file, at.Format("-0700 2006-01-02 15:04:05"), message); err != nil {
			t.Fatal(err)
		}
	}
	writeLog(now.Add(-31*time.Minute), "ERROR [1 5ms] connection: open connection to expired.example:443 using outbound/direct[DIRECT]: timeout")
	writeLog(now, "INFO [10 0ms] inbound/tun[tun-in]: inbound connection to 192.0.2.1:443")
	writeLog(now, "DEBUG [10 3ms] router: sniffed protocol: tls, domain: SNI.Example., client: browser")
	writeLog(now, "DEBUG [10 3ms] router: match[2] domain_suffix=example => route(Proxy)")
	writeLog(now, "INFO [20 0ms] inbound/mixed[mixed-in]: inbound connection to Blocked.Example:443")
	writeLog(now, "DEBUG [20 3ms] router: match[3] domain_suffix=blocked.example => reject")
	writeLog(now, "INFO [30 0ms] inbound/mixed[mixed-in]: inbound packet connection to packet.example:443")
	writeLog(now, "INFO [40 0ms] inbound/mixed[mixed-in]: inbound connection to closed.example:443")

	first, err := s.domainLog.snapshot(file.Name(), now)
	if err != nil || len(first.Failures) != 0 {
		t.Fatalf("routing or startup alone was treated as a result: %+v %v", first, err)
	}
	writeLog(now, "ERROR [10 500ms] connection: open connection to [192.0.2.1,192.0.2.2] using outbound/direct[node]: timeout")
	writeLog(now, "DEBUG [20 5ms] router: connection closed: rejected")
	writeLog(now, "ERROR [30 5ms] connection: listen packet connection using  using outbound/direct[DIRECT]: timeout")
	writeLog(now, "ERROR [40 5ms] connection: connection download closed: connection reset by peer")
	writeLog(now, "ERROR [41 5ms] connection: open connection to DIAL.Example:443 using outbound/direct[DIRECT]: dial tcp: refused")
	writeLog(now, "ERROR [42 5ms] connection: open connection to 192.0.2.1:443 using outbound/direct[DIRECT]: dial tcp: refused")
	writeLog(now, "ERROR [43 5ms] connection: open connection to alt.example:443: dial tcp: refused")
	writeLog(now, "ERROR [45 5ms] connection: open connection to down.example.co.uk:443: dial tcp: refused")
	writeLog(now, "DEBUG [44 3ms] router: sniffed packet protocol: dns, domain: question.example")
	writeLog(now, "ERROR [44 5ms] connection: open packet connection to 192.0.2.53:53 using outbound/direct[DIRECT]: timeout")
	s.domainLog.lastScan = now.Add(-time.Second)

	if got := request(s, "GET", route, nil, nil, ""); got.Code != 401 {
		t.Fatalf("failure logs were exposed without authentication: %d", got.Code)
	}
	w := request(s, "GET", route, nil, cookie, "")
	var response struct {
		Data struct {
			Failures    []domainFailure
			DomainBases domainBases `json:"domain_bases"`
		}
	}
	if err := json.Unmarshal(w.Body.Bytes(), &response); w.Code != 200 || err != nil {
		t.Fatal(w.Code, w.Body.String(), err)
	}
	wantOutbounds := map[string]string{"sni.example": "Proxy", "blocked.example": "REJECT", "packet.example": "DIRECT", "dial.example": "DIRECT", "alt.example": "", "down.example.co.uk": ""}
	for _, failure := range response.Data.Failures {
		if tag, ok := wantOutbounds[failure.Domain]; !ok || tag != failure.Outbound {
			t.Errorf("unexpected failure: %+v", failure)
		}
		if failure.Domain == "sni.example" && failure.Rule != "domain_suffix=example => route(Proxy)" {
			t.Errorf("missing matched rule: %+v", failure)
		}
		delete(wantOutbounds, failure.Domain)
	}
	if len(wantOutbounds) > 0 {
		t.Errorf("missing failures: %+v", wantOutbounds)
	}
	if base := response.Data.DomainBases["down.example.co.uk"]; base != "example.co.uk" {
		t.Errorf("unexpected base for failed connection: %q", base)
	}
	recent, err := s.domainLog.snapshot(file.Name(), now.Add(29*time.Minute))
	if err != nil || len(recent.Failures) != len(response.Data.Failures) || len(recent.Observations) == 0 {
		t.Fatalf("records were dropped before 30 minutes: %+v %v", recent, err)
	}
	expired, err := s.domainLog.snapshot(file.Name(), now.Add(31*time.Minute))
	if err != nil || len(expired.Failures) != 0 || len(expired.Observations) != 0 {
		t.Fatalf("expired failures are still visible: %+v %v", expired, err)
	}
}

func TestDomainFailuresResumesFromTailAfterIdleWindow(t *testing.T) {
	var tracker domainLogTracker
	path := filepath.Join(t.TempDir(), "singbox.log")
	now := time.Now().Truncate(time.Second)
	lastSeen := now.Add(-31 * time.Minute)
	stale := lastSeen.Format("-0700 2006-01-02 15:04:05")
	if err := os.WriteFile(path, []byte(stale+" INFO sing-box started (0.4s)\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := tracker.snapshot(path, lastSeen); err != nil {
		t.Fatal(err)
	}
	file, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = file.Close() })
	if _, err := file.WriteString(strings.Repeat(stale+" INFO [1 0ms] inbound/tun[tun-in]: inbound connection to 192.0.2.1:443\n", 6000)); err != nil {
		t.Fatal(err)
	}
	if _, err := fmt.Fprintln(file, now.Format("-0700 2006-01-02 15:04:05"), "ERROR [2 5ms] connection: open connection to recent.example:443: dial tcp: refused"); err != nil {
		t.Fatal(err)
	}
	snapshot, err := tracker.snapshot(path, now)
	if err != nil || len(snapshot.Failures) != 1 || snapshot.Failures[0].Domain != "recent.example" {
		t.Fatalf("recent failure was hidden behind old log backlog: %+v %v", snapshot.Failures, err)
	}
}

func TestDomainLogReportsConnectionsWithoutRuntimeSnapshot(t *testing.T) {
	s := testServer(t)
	cookie := setup(t, s)
	now := time.Now().Truncate(time.Second)
	dir := filepath.Join(s.store.GetDataDir(), "logs")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "singbox.log")
	lines := []string{
		"INFO [10 0ms] outbound/direct[DIRECT]: outbound connection to shuzilm.cn:443",
		"INFO [11 0ms] inbound/mixed[mixed-in]: [client] inbound connection to short.example:80",
		"INFO [11 1ms] outbound/http[node]: outbound connection to relay.example:443",
		"DEBUG [11 1ms] router: match[2] domain_suffix=example => route(Proxy)",
		"INFO [12 0ms] inbound/tun[tun-in]: inbound packet connection to 192.0.2.1:443",
		"DEBUG [12 1ms] router: sniffed packet protocol: quic, domain: sniffed.example",
		"INFO [12 1ms] outbound/direct[UDP]: outbound packet connection to 192.0.2.1:443",
		"INFO [13 0ms] inbound/direct[lan-dns]: inbound packet connection from 192.0.2.50:53000",
		"DEBUG [13 0ms] dns: exchange only-query.example. IN AAAA",
		"INFO [14 0ms] dns: exchanged A only-answer.example. 600 IN A 192.0.2.2",
		"INFO dns: cached second-answer.example A second-answer.example. 590 IN A 192.0.2.3",
		"ERROR [15 3ms] dns: exchange failed for lookup-error.example. IN A: timeout",
		"INFO [16 0ms] dns: cached A shuzilm.cn. 600 IN A 192.0.2.4",
		"DEBUG [17 0ms] router: sniffed packet protocol: dns, domain: question-without-query.example",
	}
	var log strings.Builder
	for _, line := range lines {
		fmt.Fprintln(&log, now.Format("-0700 2006-01-02 15:04:05"), line)
	}
	if err := os.WriteFile(path, []byte(log.String()), 0600); err != nil {
		t.Fatal(err)
	}
	w := request(s, "GET", "/api/runtime/domain-log", nil, cookie, "")
	if w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	got := decodeRuntimeData[domainLogSnapshot](t, w)
	want := map[string]domainObservation{
		"shuzilm.cn":            {Outbound: "DIRECT"},
		"short.example":         {Rule: "domain_suffix=example => route(Proxy)", Outbound: "Proxy"},
		"sniffed.example":       {Outbound: "UDP"},
		"only-query.example":    {DNS: true},
		"only-answer.example":   {DNS: true},
		"second-answer.example": {DNS: true},
		"lookup-error.example":  {DNS: true},
	}
	for _, observation := range got.Observations {
		expected, ok := want[observation.Domain]
		if !ok || observation.DNS != expected.DNS || observation.Outbound != expected.Outbound || observation.Rule != expected.Rule {
			t.Errorf("unexpected observation: %+v", observation)
		}
		delete(want, observation.Domain)
	}
	if len(want) != 0 || len(got.Failures) != 0 || got.DomainBases["shuzilm.cn"] != "shuzilm.cn" {
		t.Fatalf("missing observations %v or unexpected data: %+v", want, got)
	}
}
