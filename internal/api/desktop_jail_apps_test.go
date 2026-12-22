package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/xiaobei/singbox-manager/internal/daemon"
	"github.com/xiaobei/singbox-manager/internal/storage"
)

const chatgptDesktop = `[Desktop Entry]
Name=ChatGPT
Name[zh_CN]=ChatGPT 中文
Comment=ChatGPT by OpenAI
GenericName=AI assistant
Exec=chatgpt %U
Icon=chatgpt
Type=Application
StartupNotify=true
NoDisplay=true

[Desktop Action new-window]
Name=New Window
Exec=chatgpt --new-window %U
`

func TestBuildJailDesktopRewritesEntryAndRecordsOrigin(t *testing.T) {
	raw := "[Desktop Entry]\r\nName=ChatGPT\r\nComment=ChatGPT by OpenAI\r\nExec=chatgpt %U\r\nIcon=chatgpt\r\nType=Application\r\nNoDisplay=true\r\n"
	built, err := buildJailDesktop(raw, "/home/user/.local/bin/jail-run", jailDesktopOriginKey+"=/usr/share/applications/chatgpt.desktop")
	if err != nil {
		t.Fatal(err)
	}
	values := desktopEntryValues(built)
	if values["Exec"] != "/home/user/.local/bin/jail-run -- chatgpt %U" {
		t.Errorf("Exec = %q", values["Exec"])
	}
	if values["Name"] != "ChatGPT (via sing-box)" || values["Comment"] != "ChatGPT by OpenAI (via sing-box)" {
		t.Errorf("Name/Comment = %q / %q", values["Name"], values["Comment"])
	}
	if values[jailDesktopOriginKey] != "/usr/share/applications/chatgpt.desktop" {
		t.Errorf("origin = %q", values[jailDesktopOriginKey])
	}
	if _, ok := values["NoDisplay"]; ok {
		t.Error("NoDisplay=true should be dropped so the jail launcher shows in menus")
	}
	if values["Icon"] != "chatgpt" || values["Type"] != "Application" {
		t.Errorf("other keys changed: %v", values)
	}
}

func TestBuildJailDesktopJailsActionsAndKeepsLocalizedNames(t *testing.T) {
	built, err := buildJailDesktop(chatgptDesktop, "/opt/jail-run", jailDesktopOriginKey+"=/usr/share/applications/chatgpt.desktop")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(built, "Exec=/opt/jail-run -- chatgpt --new-window %U") {
		t.Errorf("desktop action should also run through jail-run:\n%s", built)
	}
	if !strings.Contains(built, "Name[zh_CN]=ChatGPT 中文") {
		t.Errorf("localized name should be kept:\n%s", built)
	}
	// 来源只写一次，且位于 [Desktop Entry] 组内。
	if strings.Count(built, jailDesktopOriginKey+"=") != 1 {
		t.Errorf("origin should be written once:\n%s", built)
	}
	if index := strings.Index(built, "[Desktop Action"); strings.Index(built, jailDesktopOriginKey+"=") > index {
		t.Errorf("origin should stay inside [Desktop Entry]:\n%s", built)
	}
}

func TestBuildJailDesktopRejectsUnusableSources(t *testing.T) {
	for name, raw := range map[string]string{
		"no exec":              "[Desktop Entry]\nName=Nothing\nType=Application\n",
		"empty exec":           "[Desktop Entry]\nName=Nothing\nExec=\n",
		"already jail":         "[Desktop Entry]\nName=ChatGPT\nExec=/home/user/.local/bin/jail-run -- chatgpt %U\n",
		"already jail via env": "[Desktop Entry]\nName=ChatGPT\nExec=env FOO=bar /home/user/.local/bin/jail-run -- chatgpt %U\n",
	} {
		if _, err := buildJailDesktop(raw, "/opt/jail-run", jailDesktopOriginKey+"=/tmp/x.desktop"); err == nil {
			t.Errorf("%s: expected error", name)
		}
	}
	if _, err := buildJailDesktop("[Desktop Entry]\nExec=chatgpt\n", "", jailDesktopOriginKey+"=/tmp/x.desktop"); err == nil {
		t.Error("missing jail-run path should fail")
	}
}

func TestParseExecCommandDropsFieldCodes(t *testing.T) {
	cases := []struct {
		exec string
		want []string
	}{
		{"chatgpt %U", []string{"chatgpt"}},
		{"/home/user/.local/bin/jail-run -- chatgpt --enable-wayland-ime %U", []string{"/home/user/.local/bin/jail-run", "--", "chatgpt", "--enable-wayland-ime"}},
		{`app "two words" a\ b`, []string{"app", "two words", "a b"}},
		{"app --flag=100%% %f %i --icon %c", []string{"app", "--flag=100%", "--icon"}},
		{"app %Uextra", []string{"app", "extra"}},
		{"env GTK_IM_MODULE=fcitx5 /home/user/.local/bin/jail-run -- chatgpt %U", []string{"env", "GTK_IM_MODULE=fcitx5", "/home/user/.local/bin/jail-run", "--", "chatgpt"}},
		{`env FOO="a b" jail-run -- app`, []string{"env", "FOO=a b", "jail-run", "--", "app"}},
		{"GTK_IM_MODULE=fcitx5 /usr/bin/jail-run -- chatgpt", []string{"env", "GTK_IM_MODULE=fcitx5", "/usr/bin/jail-run", "--", "chatgpt"}},
		{"nice -n 10 GTK_IM_MODULE=fcitx5 jail-run -- chatgpt", []string{"nice", "-n", "10", "env", "GTK_IM_MODULE=fcitx5", "jail-run", "--", "chatgpt"}},
		{"chatgpt FOO=bar", []string{"chatgpt", "FOO=bar"}},
	}
	for _, tc := range cases {
		got, err := parseExecCommand(tc.exec)
		if err != nil {
			t.Fatalf("%q: %v", tc.exec, err)
		}
		if strings.Join(got, "|") != strings.Join(tc.want, "|") {
			t.Errorf("%q: got %q, want %q", tc.exec, got, tc.want)
		}
	}
	if _, err := parseExecCommand(`app "unterminated`); err == nil {
		t.Error("unterminated quote should fail")
	}
	if _, err := parseExecCommand("%U"); err == nil {
		t.Error("command with only field codes should fail")
	}
}

func TestDesktopEntryValuesIgnoresOtherGroups(t *testing.T) {
	values := desktopEntryValues("[Desktop Entry]\n# comment\nName=A\n\n[Desktop Action x]\nName=B\nExec=other\n")
	if values["Name"] != "A" || values["Exec"] != "" {
		t.Errorf("got %v", values)
	}
}

func TestValidDesktopFileName(t *testing.T) {
	for _, name := range []string{"chatgpt.desktop", "jail__chatgpt.desktop", "a b.desktop"} {
		if !validDesktopFileName(name) {
			t.Errorf("%q should be valid", name)
		}
	}
	for _, name := range []string{"", ".hidden.desktop", "../x.desktop", "sub/x.desktop", "x.txt", "/abs.desktop"} {
		if validDesktopFileName(name) {
			t.Errorf("%q should be invalid", name)
		}
	}
}

func newJailAppsTestServer(t *testing.T) (*Server, string) {
	t.Helper()
	dir := t.TempDir()
	home := filepath.Join(dir, "home")
	data := filepath.Join(dir, "data")
	t.Setenv("HOME", home)
	t.Setenv("XDG_DATA_HOME", data)
	applications := filepath.Join(data, "applications")
	if err := os.MkdirAll(applications, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(applications, "chatgpt.desktop"), []byte(chatgptDesktop), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(applications, "jail-chatgpt.desktop"), []byte("[Desktop Entry]\nName=ChatGPT (via sing-box)\nExec=env FOO=bar /opt/jail-run -- chatgpt %U\nType=Application\n"), 0644); err != nil {
		t.Fatal(err)
	}
	store, err := storage.NewDesktopJSONStore(filepath.Join(dir, "store"))
	if err != nil {
		t.Fatal(err)
	}
	pm := daemon.NewProcessManager("", filepath.Join(dir, "generated", "config.json"), dir)
	return NewDesktopServer(store, pm, "sbm", 12345, "test", "session-from-the-launcher"), applications
}

func desktopCookie() *http.Cookie {
	return &http.Cookie{Name: desktopCookieName, Value: "session-from-the-launcher"}
}

func TestJailAppRoutesRequireDesktopSession(t *testing.T) {
	server, _ := newJailAppsTestServer(t)
	for _, tc := range []struct{ method, path string }{
		{"GET", "/api/desktop/jail/apps"},
		{"POST", "/api/desktop/jail/apps"},
		{"POST", "/api/desktop/jail/apps/jail__chatgpt.desktop/launch"},
		{"PUT", "/api/desktop/jail/apps/jail__chatgpt.desktop/hidden-original"},
		{"DELETE", "/api/desktop/jail/apps/jail__chatgpt.desktop"},
		{"GET", "/api/desktop/jail/desktop-entries"},
	} {
		if w := request(server, tc.method, tc.path, nil, nil, ""); w.Code != http.StatusUnauthorized {
			t.Errorf("%s %s: got %d, want 401", tc.method, tc.path, w.Code)
		}
	}
}

// 完整流程依赖系统允许非特权用户命名空间；不支持时接口应当拒绝，而不是放行。
func TestJailAppLifecycle(t *testing.T) {
	server, applications := newJailAppsTestServer(t)
	cookie := desktopCookie()
	if !server.jailAvailable() {
		w := request(server, "GET", "/api/desktop/jail/apps", nil, cookie, "")
		if w.Code != http.StatusBadRequest {
			t.Fatalf("jail unavailable: got %d, want 400: %s", w.Code, w.Body.String())
		}
		t.Skip("jail 不可用：", server.jailReason())
	}

	source := filepath.Join(applications, "chatgpt.desktop")
	entries := func() []jailDesktopEntry {
		w := request(server, "GET", "/api/desktop/jail/desktop-entries", nil, cookie, "")
		if w.Code != http.StatusOK {
			t.Fatalf("list entries: %d %s", w.Code, w.Body.String())
		}
		var body struct {
			Data []jailDesktopEntry `json:"data"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		return body.Data
	}
	apps := func() []jailDesktopEntry {
		w := request(server, "GET", "/api/desktop/jail/apps", nil, cookie, "")
		if w.Code != http.StatusOK {
			t.Fatalf("list apps: %d %s", w.Code, w.Body.String())
		}
		var body struct {
			Data []jailDesktopEntry `json:"data"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		return body.Data
	}

	// 候选列表：已有的 jail 启动器不出现，普通应用尚未添加。
	var candidate *jailDesktopEntry
	candidates := entries()
	for i := range candidates {
		if candidates[i].File == "chatgpt.desktop" {
			candidate = &candidates[i]
		}
		if candidates[i].File == "jail-chatgpt.desktop" {
			t.Error("existing jail launcher should not be offered as a source")
		}
	}
	if candidate == nil || candidate.Added {
		t.Fatalf("chatgpt.desktop should be offered and not yet added: %+v", candidate)
	}

	// 生成：文件名 jail__<原文件名>，记录来源。
	if w := request(server, "POST", "/api/desktop/jail/apps", map[string]string{"path": source}, cookie, ""); w.Code != http.StatusOK {
		t.Fatalf("create: %d %s", w.Code, w.Body.String())
	}
	generated := filepath.Join(applications, "jail__chatgpt.desktop")
	raw, err := os.ReadFile(generated)
	if err != nil {
		t.Fatal(err)
	}
	values := desktopEntryValues(string(raw))
	if values["Exec"] != jailRunExec()+" -- chatgpt %U" || values[jailDesktopOriginKey] != source {
		t.Errorf("generated entry = %v", values)
	}
	if w := request(server, "POST", "/api/desktop/jail/apps", map[string]string{"path": source}, cookie, ""); w.Code != http.StatusConflict {
		t.Errorf("duplicate create: got %d, want 409", w.Code)
	}

	// 列表：本应用生成的文件可管理，手工创建的 jail 启动器也能启动但不可删除。
	var managed, manual *jailDesktopEntry
	listed := apps()
	for i := range listed {
		switch listed[i].File {
		case "jail__chatgpt.desktop":
			managed = &listed[i]
		case "jail-chatgpt.desktop":
			manual = &listed[i]
		}
	}
	if managed == nil || !managed.Managed || managed.Origin != source {
		t.Errorf("generated app = %+v", managed)
	}
	if manual == nil || manual.Managed {
		t.Errorf("manual jail app = %+v", manual)
	}

	// 来源必须在应用目录内。
	for _, path := range []string{"", "relative.desktop", "/etc/passwd", filepath.Join(applications, "..", "..", "x.desktop"), filepath.Join(applications, "jail__chatgpt.desktop")} {
		if w := request(server, "POST", "/api/desktop/jail/apps", map[string]string{"path": path}, cookie, ""); w.Code != http.StatusBadRequest {
			t.Errorf("create %q: got %d, want 400", path, w.Code)
		}
	}

	// 启动：未开启 jail 时拒绝，不去拉起进程。
	if w := request(server, "POST", "/api/desktop/jail/apps/jail__chatgpt.desktop/launch", nil, cookie, ""); w.Code != http.StatusBadRequest {
		t.Errorf("launch with jail disabled: got %d, want 400: %s", w.Code, w.Body.String())
	}

	// 删除：只允许本应用生成的文件。
	if w := request(server, "DELETE", "/api/desktop/jail/apps/jail-chatgpt.desktop", nil, cookie, ""); w.Code != http.StatusBadRequest {
		t.Errorf("delete manual launcher: got %d, want 400", w.Code)
	}
	if w := request(server, "DELETE", "/api/desktop/jail/apps/jail__chatgpt.desktop", nil, cookie, ""); w.Code != http.StatusOK {
		t.Fatalf("delete: %d %s", w.Code, w.Body.String())
	}
	if _, err := os.Stat(generated); !os.IsNotExist(err) {
		t.Error("generated launcher should be removed")
	}
	if w := request(server, "DELETE", "/api/desktop/jail/apps/jail__chatgpt.desktop", nil, cookie, ""); w.Code != http.StatusNotFound {
		t.Errorf("delete again: got %d, want 404", w.Code)
	}
}

func TestRewriteDesktopEntryKey(t *testing.T) {
	raw := "[Desktop Entry]\nName=A\nNoDisplay=false\n\n[Desktop Action x]\nNoDisplay=true\n"
	values := desktopEntryValues(rewriteDesktopEntryKey(raw, "NoDisplay", "true"))
	if values["NoDisplay"] != "true" || values["Name"] != "A" {
		t.Errorf("replace: %v", values)
	}
	if !strings.Contains(rewriteDesktopEntryKey(raw, "NoDisplay", "true"), "[Desktop Action x]\nNoDisplay=true") {
		t.Error("other groups must stay untouched")
	}
	added := rewriteDesktopEntryKey("[Desktop Entry]\nName=A\n", "NoDisplay", "true")
	if desktopEntryValues(added)["NoDisplay"] != "true" || !strings.HasPrefix(added, "[Desktop Entry]\nName=A\n") {
		t.Errorf("append: %q", added)
	}
	removed := rewriteDesktopEntryKey(raw, "NoDisplay", "")
	if _, ok := desktopEntryValues(removed)["NoDisplay"]; ok {
		t.Errorf("remove: %q", removed)
	}
	if !strings.Contains(removed, "[Desktop Action x]\nNoDisplay=true") {
		t.Error("removal must not touch other groups")
	}
}

func jailAppsTestServer(t *testing.T) (*Server, string) {
	t.Helper()
	server, applications := newJailAppsTestServer(t)
	if !server.jailAvailable() {
		t.Skip("jail 不可用：", server.jailReason())
	}
	return server, applications
}

// flatpakDir 是用户目录下、但不是应用目录的来源目录，用来验证"用户级同名覆盖"。
func flatpakDir(applications string) string {
	return filepath.Join(filepath.Dir(filepath.Dir(applications)), "home", ".local", "share", "flatpak", "exports", "share", "applications")
}

func TestJailAppHideOriginalWithUserOverride(t *testing.T) {
	server, applications := jailAppsTestServer(t)
	cookie := desktopCookie()
	sourceDir := flatpakDir(applications)
	if err := os.MkdirAll(sourceDir, 0755); err != nil {
		t.Fatal(err)
	}
	source := filepath.Join(sourceDir, "notes.desktop")
	if err := os.WriteFile(source, []byte("[Desktop Entry]\nName=Notes\nExec=notes %U\nType=Application\n"), 0644); err != nil {
		t.Fatal(err)
	}

	w := request(server, "POST", "/api/desktop/jail/apps", map[string]any{"path": source, "hide_original": true}, cookie, "")
	if w.Code != http.StatusOK {
		t.Fatalf("create: %d %s", w.Code, w.Body.String())
	}
	generated, err := readDesktopFile(filepath.Join(applications, "jail__notes.desktop"))
	if err != nil {
		t.Fatal(err)
	}
	values := desktopEntryValues(generated)
	if values[jailDesktopHideKey] != "true" || values[jailDesktopHideModeKey] != jailHideModeOverride {
		t.Errorf("generated hide record = %v", values)
	}

	// 系统来源不动，用户目录里出现同名覆盖文件。
	overridePath := filepath.Join(applications, "notes.desktop")
	overrideRaw, err := readDesktopFile(overridePath)
	if err != nil {
		t.Fatal(err)
	}
	override := desktopEntryValues(overrideRaw)
	if override["NoDisplay"] != "true" || override[jailDesktopOverrideMarker] != "true" || override["Exec"] != "notes %U" {
		t.Errorf("override = %v", override)
	}
	if raw, err := readDesktopFile(source); err != nil || strings.Contains(raw, "NoDisplay") {
		t.Errorf("source must stay untouched: %q %v", raw, err)
	}

	// 已有同名用户文件时拒绝覆盖，避免冲掉用户的自定义启动器。
	if err := os.WriteFile(filepath.Join(sourceDir, "other.desktop"), []byte("[Desktop Entry]\nName=Other\nExec=other\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(applications, "other.desktop"), []byte("[Desktop Entry]\nName=Other\nExec=other --mine\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if w := request(server, "POST", "/api/desktop/jail/apps", map[string]any{"path": filepath.Join(sourceDir, "other.desktop"), "hide_original": true}, cookie, ""); w.Code != http.StatusConflict {
		t.Errorf("hide with existing user file: got %d, want 409: %s", w.Code, w.Body.String())
	}
	if _, err := os.Stat(filepath.Join(applications, "jail__other.desktop")); !os.IsNotExist(err) {
		t.Error("rejected request must not generate a launcher")
	}

	// 删除 jail 启动器时一并移除覆盖文件。
	if w := request(server, "DELETE", "/api/desktop/jail/apps/jail__notes.desktop", nil, cookie, ""); w.Code != http.StatusOK {
		t.Fatalf("delete: %d %s", w.Code, w.Body.String())
	}
	if _, err := os.Stat(overridePath); !os.IsNotExist(err) {
		t.Error("override should be removed with the jail launcher")
	}
}

func TestJailAppHideOriginalInPlaceIsRestored(t *testing.T) {
	server, applications := jailAppsTestServer(t)
	cookie := desktopCookie()
	// 用户目录里原本可见的启动器：原地加 NoDisplay=true，删除后恢复。
	source := filepath.Join(applications, "visible.desktop")
	original := "[Desktop Entry]\nName=Visible\nExec=visible %U\nType=Application\n\n[Desktop Action new-window]\nName=New\nExec=visible --new %U\n"
	if err := os.WriteFile(source, []byte(original), 0644); err != nil {
		t.Fatal(err)
	}

	if w := request(server, "POST", "/api/desktop/jail/apps", map[string]any{"path": source, "hide_original": true}, cookie, ""); w.Code != http.StatusOK {
		t.Fatalf("create: %d %s", w.Code, w.Body.String())
	}
	values := desktopEntryValues(mustRead(t, filepath.Join(applications, "jail__visible.desktop")))
	if values[jailDesktopHideModeKey] != jailHideModeInPlace || values[jailDesktopOriginNoDisplay] != "false" {
		t.Errorf("generated hide record = %v", values)
	}
	if desktopEntryValues(mustRead(t, source))["NoDisplay"] != "true" {
		t.Error("original launcher should be hidden in place")
	}
	if w := request(server, "DELETE", "/api/desktop/jail/apps/jail__visible.desktop", nil, cookie, ""); w.Code != http.StatusOK {
		t.Fatalf("delete: %d %s", w.Code, w.Body.String())
	}
	after := mustRead(t, source)
	if desktopEntryValues(after)["NoDisplay"] != "" {
		t.Errorf("NoDisplay should be gone again: %q", after)
	}
	if !strings.Contains(after, "Exec=visible %U") || !strings.Contains(after, "[Desktop Action new-window]") {
		t.Errorf("original content should be preserved: %q", after)
	}

	// 生成前本来就是隐藏的：删除后保持隐藏。
	hidden := filepath.Join(applications, "hidden.desktop")
	if err := os.WriteFile(hidden, []byte("[Desktop Entry]\nName=Hidden\nExec=hidden\nNoDisplay=true\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if w := request(server, "POST", "/api/desktop/jail/apps", map[string]any{"path": hidden, "hide_original": true}, cookie, ""); w.Code != http.StatusOK {
		t.Fatalf("create hidden: %d %s", w.Code, w.Body.String())
	}
	if w := request(server, "DELETE", "/api/desktop/jail/apps/jail__hidden.desktop", nil, cookie, ""); w.Code != http.StatusOK {
		t.Fatalf("delete hidden: %d %s", w.Code, w.Body.String())
	}
	if desktopEntryValues(mustRead(t, hidden))["NoDisplay"] != "true" {
		t.Error("launcher hidden before generation must stay hidden")
	}
}

// 原地隐藏不能把用户的符号链接换成普通文件，也不能改掉原权限。
func TestJailAppHideOriginalKeepsSymlinkAndMode(t *testing.T) {
	server, applications := jailAppsTestServer(t)
	cookie := desktopCookie()
	real := filepath.Join(t.TempDir(), "real.desktop")
	if err := os.WriteFile(real, []byte("[Desktop Entry]\nName=Linked\nExec=linked\n"), 0600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(applications, "linked.desktop")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	if w := request(server, "POST", "/api/desktop/jail/apps", map[string]any{"path": link, "hide_original": true}, cookie, ""); w.Code != http.StatusOK {
		t.Fatalf("create: %d %s", w.Code, w.Body.String())
	}
	if desktopEntryValues(mustRead(t, real))["NoDisplay"] != "true" {
		t.Error("link target should be hidden")
	}
	if w := request(server, "DELETE", "/api/desktop/jail/apps/jail__linked.desktop", nil, cookie, ""); w.Code != http.StatusOK {
		t.Fatalf("delete: %d %s", w.Code, w.Body.String())
	}
	info, err := os.Lstat(link)
	if err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("link should still be a symlink: %v %v", info, err)
	}
	if desktopEntryValues(mustRead(t, real))["NoDisplay"] != "" {
		t.Error("link target should be restored")
	}
	if target, err := os.Stat(real); err != nil || target.Mode().Perm() != 0600 {
		t.Errorf("mode = %v %v", target.Mode().Perm(), err)
	}
}

func mustRead(t *testing.T, path string) string {
	t.Helper()
	raw, err := readDesktopFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestIsJailExecChecksTheProgramOnly(t *testing.T) {
	for _, exec := range []string{
		"/home/user/.local/bin/jail-run -- chatgpt %U",
		`"/home/John Doe/.local/bin/jail-run" -- chatgpt`,
		"jail-run -- app",
		"env GTK_IM_MODULE=fcitx5 /home/user/.local/bin/jail-run -- chatgpt %U",
		"/usr/bin/env -i FOO=bar jail-run -- app",
		"env -- FOO=bar jail-run -- app",
		"env -u FOO jail-run -- app",
		"env -iu FOO jail-run -- app",
		"GTK_IM_MODULE=fcitx5 jail-run -- chatgpt %U",
		"FOO=bar BAZ=qux /usr/bin/jail-run -- app",
		"nice -n 10 jail-run -- app",
		"nice -10 env FOO=bar jail-run -- app",
		"/usr/bin/ionice -c 2 -n 4 jail-run -- app",
		"nohup jail-run -- app",
		"setsid -fw jail-run -- app",
		"stdbuf -oL -e0 jail-run -- app",
		"taskset -c 0-3 jail-run -- app",
		"taskset 0x3 jail-run -- app",
		"timeout 30s jail-run -- app",
		"timeout -k 5s 30 jail-run -- app",
		"chrt -f 10 jail-run -- app",
		"env FOO=bar nice -n 5 setsid jail-run -- app",
		"env FOO=bar env BAZ=qux jail-run -- app",
	} {
		if !isJailExec(exec) {
			t.Errorf("%q should be a jail launcher", exec)
		}
	}
	for _, exec := range []string{
		"chatgpt %U",
		"/usr/bin/jail-run-monitor",
		"flatpak run org.example.jail-runner",
		"curl https://example.com/jail-run",
		"sh -c \"echo jail-run\"",
		`"/usr/bin/jail-run`,
		"env FOO=bar curl https://example.com/jail-run",
		"env FOO=jail-run curl x",
		"nice curl jail-run",
		"sh -c \"exec jail-run -- app\"",
		"bash -lc jail-run",
		"env -S 'FOO=bar jail-run -- app'",
		"env --split-string='jail-run -- app'",
		"env FOO=bar -i jail-run -- app",
		"env --unknown jail-run -- app",
		"env FOO=bar",
		"timeout jail-run -- app",
		"taskset curl jail-run -- app",
		"taskset -p 1234 jail-run -- app",
		"ionice -p 1234 jail-run -- app",
		"/usr/bin/env-monitor FOO=bar jail-run -- app",
		"env 1FOO=bar jail-run -- app",
	} {
		if isJailExec(exec) {
			t.Errorf("%q must not be treated as a jail launcher", exec)
		}
	}
}

func TestBuildJailDesktopQuotesJailRunPath(t *testing.T) {
	jailRun := `/home/John Doe/.local/bin/jail-run`
	built, err := buildJailDesktop("[Desktop Entry]\nName=App\nExec=app %U\n", jailRun, jailDesktopOriginKey+"=/tmp/app.desktop")
	if err != nil {
		t.Fatal(err)
	}
	exec := desktopEntryValues(built)["Exec"]
	argv, err := parseExecCommand(exec)
	if err != nil {
		t.Fatal(err)
	}
	if argv[0] != jailRun || argv[1] != "--" || argv[2] != "app" {
		t.Errorf("argv = %q", argv)
	}
	if !isJailExec(exec) {
		t.Errorf("quoted launcher should still be recognised: %q", exec)
	}
}

func TestBuildJailDesktopRequiresEntryGroupExec(t *testing.T) {
	for name, raw := range map[string]string{
		"no group":         "Name=A\nExec=app\n",
		"exec in action":   "[Desktop Entry]\nName=A\nType=Application\n\n[Desktop Action x]\nExec=app\n",
		"link only":        "[Desktop Entry]\nName=A\nType=Link\nURL=https://example.com\n",
		"exec after group": "[Desktop Action x]\nExec=app\n[Desktop Entry]\nName=A\n",
	} {
		if _, err := buildJailDesktop(raw, "/opt/jail-run", jailDesktopOriginKey+"=/tmp/a.desktop"); err == nil {
			t.Errorf("%s: expected error", name)
		}
	}
}

// hide/restore 不依赖 jail 能力，单独覆盖（CI 里 jail 探测通常不可用）。
func TestHideAndRestoreOriginalLauncherWithoutJail(t *testing.T) {
	userDir := t.TempDir()
	sourceDir := t.TempDir()
	raw := "[Desktop Entry]\nName=App\nExec=app %U\n"

	// 系统来源：用户目录里出现同名覆盖文件，删除时移除。
	source := filepath.Join(sourceDir, "app.desktop")
	if err := os.WriteFile(source, []byte(raw), 0644); err != nil {
		t.Fatal(err)
	}
	if err := hideOriginalLauncher(userDir, source, jailHideModeOverride, raw, desktopEntryValues(raw)); err != nil {
		t.Fatal(err)
	}
	override := filepath.Join(userDir, "app.desktop")
	record := map[string]string{
		jailDesktopHideKey:     "true",
		jailDesktopHideModeKey: jailHideModeOverride,
		jailDesktopOriginKey:   source,
	}
	if desktopEntryValues(mustRead(t, override))[jailDesktopOverrideMarker] != "true" {
		t.Fatal("override should carry the marker")
	}
	if err := restoreOriginalLauncher(userDir, record); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(override); !os.IsNotExist(err) {
		t.Error("override should be removed")
	}

	// 覆盖文件被用户改过（标记没了）：不替用户做决定。
	if err := hideOriginalLauncher(userDir, source, jailHideModeOverride, raw, desktopEntryValues(raw)); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(override, []byte("[Desktop Entry]\nName=App\nExec=app --mine\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := restoreOriginalLauncher(userDir, record); err != nil {
		t.Fatal(err)
	}
	if desktopEntryValues(mustRead(t, override))["Exec"] != "app --mine" {
		t.Error("user-modified override must be kept")
	}

	// 记录不完整或原文件已不存在：保持现状，不报错。
	for _, record := range []map[string]string{
		{jailDesktopHideKey: "true", jailDesktopHideModeKey: jailHideModeOverride},
		{jailDesktopHideKey: "true", jailDesktopHideModeKey: jailHideModeInPlace, jailDesktopOriginKey: source, jailDesktopOriginNoDisplay: "false"},
		{jailDesktopHideKey: "true", jailDesktopHideModeKey: "unknown", jailDesktopOriginKey: source},
	} {
		if err := restoreOriginalLauncher(userDir, record); err != nil {
			t.Errorf("restore %v: %v", record, err)
		}
	}
	if err := restoreOriginalLauncher(userDir, map[string]string{}); err != nil {
		t.Errorf("launchers without hide record must restore cleanly: %v", err)
	}
}

func TestReadDesktopFileStripsBOM(t *testing.T) {
	withBOM := filepath.Join(t.TempDir(), "bom.desktop")
	if err := os.WriteFile(withBOM, append([]byte("\ufeff"), []byte("[Desktop Entry]\nName=A\nExec=app\n")...), 0644); err != nil {
		t.Fatal(err)
	}
	raw, err := readDesktopFile(withBOM)
	if err != nil {
		t.Fatal(err)
	}
	if desktopEntryValues(raw)["Exec"] != "app" {
		t.Errorf("BOM should be stripped: %q", raw)
	}
}

func TestJailAppOriginalVisibility(t *testing.T) {
	for _, override := range []bool{false, true} {
		mode := jailHideModeInPlace
		if override {
			mode = jailHideModeOverride
		}
		t.Run(mode, func(t *testing.T) {
			_, userDir := newJailAppsTestServer(t)
			sourceDir := userDir
			if override {
				sourceDir = flatpakDir(userDir)
				if err := os.MkdirAll(sourceDir, 0755); err != nil {
					t.Fatal(err)
				}
			}
			const raw = "[Desktop Entry]\nType=Application\nName=Example\nExec=example %U\n"
			source := filepath.Join(sourceDir, "example.desktop")
			userFile := filepath.Join(userDir, "example.desktop")
			jailFile := filepath.Join(userDir, "jail__example.desktop")
			generated, err := buildJailDesktop(raw, "jail-run", jailDesktopOriginKey+"="+source)
			if err != nil {
				t.Fatal(err)
			}
			for path, content := range map[string]string{source: raw, jailFile: generated} {
				if err := os.WriteFile(path, []byte(content), 0644); err != nil {
					t.Fatal(err)
				}
			}
			router := gin.New()
			router.PUT("/apps/:file/hidden-original", updateJailOriginalVisibility)
			set := func(file, body string, want int) string {
				t.Helper()
				r := httptest.NewRequest(http.MethodPut, "/apps/"+file+"/hidden-original", strings.NewReader(body))
				r.Header.Set("Content-Type", "application/json")
				w := httptest.NewRecorder()
				router.ServeHTTP(w, r)
				if w.Code != want {
					t.Fatalf("set %s: got %d, want %d: %s", body, w.Code, want, w.Body)
				}
				return w.Body.String()
			}
			file := filepath.Base(jailFile)
			set(file, `{}`, http.StatusBadRequest)
			set("jail-chatgpt.desktop", `{"hidden":true}`, http.StatusBadRequest)
			if override {
				if err := os.WriteFile(userFile, []byte(raw), 0644); err != nil {
					t.Fatal(err)
				}
				set(file, `{"hidden":true}`, http.StatusConflict)
				if mustRead(t, userFile) != raw || mustRead(t, jailFile) != generated {
					t.Fatal("conflict changed launchers")
				}
				if err := os.Remove(userFile); err != nil {
					t.Fatal(err)
				}
			}
			for range 2 {
				if response := set(file, `{"hidden":true}`, http.StatusOK); !strings.Contains(response, `"hidden_original":true`) {
					t.Fatalf("unexpected response: %s", response)
				}
			}
			if desktopEntryValues(mustRead(t, userFile))["NoDisplay"] != "true" {
				t.Fatal("original should be hidden")
			}
			if values := desktopEntryValues(mustRead(t, jailFile)); values[jailDesktopHideModeKey] != mode || !isJailExec(values["Exec"]) {
				t.Fatalf("unexpected jail launcher: %v", values)
			}
			if response := set(file, `{"hidden":false}`, http.StatusOK); !strings.Contains(response, `"hidden_original":false`) {
				t.Fatalf("unexpected response: %s", response)
			}
			if override {
				if _, err := os.Stat(userFile); !os.IsNotExist(err) {
					t.Fatalf("user override was not removed: %v", err)
				}
			}
			if values := desktopEntryValues(mustRead(t, source)); values["NoDisplay"] != "" || values["Exec"] != "example %U" {
				t.Fatalf("original was not restored: %v", values)
			}
			if values := desktopEntryValues(mustRead(t, jailFile)); values[jailDesktopHideKey] != "" || values[jailDesktopHideModeKey] != "" || values[jailDesktopOriginKey] != source {
				t.Fatalf("unexpected record after restore: %v", values)
			}
		})
	}
}

func TestJailHideOriginalDoesNotReplaceExistingUserFile(t *testing.T) {
	userDir := t.TempDir()
	const userRaw = "[Desktop Entry]\nName=Custom\nExec=example --custom\n"
	const sourceRaw = "[Desktop Entry]\nName=Example\nExec=example\n"
	userFile := filepath.Join(userDir, "example.desktop")
	if err := os.WriteFile(userFile, []byte(userRaw), 0644); err != nil {
		t.Fatal(err)
	}
	source := filepath.Join(t.TempDir(), "example.desktop")
	if err := hideOriginalLauncher(userDir, source, jailHideModeOverride, sourceRaw, desktopEntryValues(sourceRaw)); !os.IsExist(err) {
		t.Fatalf("expected conflict, got %v", err)
	}
	if got := mustRead(t, userFile); got != userRaw {
		t.Fatalf("existing user launcher changed: %q", got)
	}
}
