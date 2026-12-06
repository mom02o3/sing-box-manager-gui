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
	writeLog(now.Add(-6*time.Minute), "ERROR [1 5ms] connection: open connection to expired.example:443 using outbound/direct[DIRECT]: timeout")
	writeLog(now, "INFO [10 0ms] inbound/tun[tun-in]: inbound connection to 192.0.2.1:443")
	writeLog(now, "DEBUG [10 3ms] router: sniffed protocol: tls, domain: SNI.Example., client: browser")
	writeLog(now, "DEBUG [10 3ms] router: match[2] domain_suffix=example => route(Proxy)")
	writeLog(now, "INFO [20 0ms] inbound/mixed[mixed-in]: inbound connection to Blocked.Example:443")
	writeLog(now, "DEBUG [20 3ms] router: match[3] domain_suffix=blocked.example => reject")
	writeLog(now, "INFO [30 0ms] inbound/mixed[mixed-in]: inbound packet connection to packet.example:443")
	writeLog(now, "INFO [40 0ms] inbound/mixed[mixed-in]: inbound connection to closed.example:443")

	first, err := s.domainFailures.snapshot(file.Name(), now)
	if err != nil || len(first) != 0 {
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
	s.domainFailures.lastScan = now.Add(-time.Second)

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
	expired, err := s.domainFailures.snapshot(file.Name(), now.Add(6*time.Minute))
	if err != nil || len(expired) != 0 {
		t.Fatalf("expired failures are still visible: %+v %v", expired, err)
	}
}

func TestDomainFailuresResumesFromTailAfterIdleWindow(t *testing.T) {
	var tracker domainFailureTracker
	path := filepath.Join(t.TempDir(), "singbox.log")
	now := time.Now().Truncate(time.Second)
	stale := now.Add(-6 * time.Minute).Format("-0700 2006-01-02 15:04:05")
	if err := os.WriteFile(path, []byte(stale+" INFO sing-box started (0.4s)\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := tracker.snapshot(path, now.Add(-6*time.Minute)); err != nil {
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
	failures, err := tracker.snapshot(path, now)
	if err != nil || len(failures) != 1 || failures[0].Domain != "recent.example" {
		t.Fatalf("recent failure was hidden behind old log backlog: %+v %v", failures, err)
	}
}
