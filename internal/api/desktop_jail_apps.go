package api

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"

	"github.com/gin-gonic/gin"
	"github.com/xiaobei/singbox-manager/internal/daemon"
)

// 本应用生成的 jail 启动器：文件名带 jail__ 前缀，并在 [Desktop Entry] 里记录来源文件。
const (
	jailDesktopPrefix    = "jail__"
	jailDesktopSuffix    = ".desktop"
	jailDesktopOriginKey = "X-Jail-Run-Original"
	// 生成时选择"隐藏原应用启动器"后，写进 jail__ 文件的记录，删除时据此还原。
	jailDesktopHideKey         = "X-Jail-Run-Hide-Original"
	jailDesktopHideModeKey     = "X-Jail-Run-Hide-Mode"
	jailDesktopOriginNoDisplay = "X-Jail-Run-Original-NoDisplay"
	// 隐藏方式：原文件在用户目录时原地改写，否则新建用户级同名覆盖文件。
	jailHideModeInPlace  = "inplace"
	jailHideModeOverride = "override"
	// 用户级覆盖文件里的标记：只有带它的文件才会在删除时一并移除。
	jailDesktopOverrideMarker = "X-Jail-Run-Original-Hidden"
	jailDesktopMaxSize        = 512 << 10
	jailDesktopFileMode       = 0644
	jailDesktopDirMode        = 0755
	jailRunCommandName        = "jail-run"
	jailDesktopEntryGroup     = "Desktop Entry"
)

// 生成、切换和删除可能同时修改同一对启动器。
var jailLauncherMu sync.Mutex

// jailDesktopEntry 是界面上展示的一个 .desktop：候选应用或已生成的 jail 启动器。
type jailDesktopEntry struct {
	File           string `json:"file"`
	Path           string `json:"path"`
	Name           string `json:"name"`
	Comment        string `json:"comment"`
	Icon           string `json:"icon"`
	Exec           string `json:"exec"`
	Origin         string `json:"origin"`
	HiddenOriginal bool   `json:"hidden_original"`
	Managed        bool   `json:"managed"`
	Added          bool   `json:"added"`
}

// jailApplicationsDir 返回当前用户的应用目录（XDG_DATA_HOME 优先）。
func jailApplicationsDir() (string, error) {
	if dir := os.Getenv("XDG_DATA_HOME"); filepath.IsAbs(dir) {
		return filepath.Join(dir, "applications"), nil
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return "", fmt.Errorf("无法确定用户目录")
	}
	return filepath.Join(home, ".local", "share", "applications"), nil
}

// jailSourceDirs 返回可以挑选的 .desktop 所在目录，用户目录优先（同名文件以它为准）。
func jailSourceDirs(userDir string) []string {
	dirs := []string{userDir}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		dirs = append(dirs, filepath.Join(home, ".local", "share", "flatpak", "exports", "share", "applications"))
	}
	return append(dirs,
		"/usr/share/applications",
		"/usr/local/share/applications",
		"/var/lib/flatpak/exports/share/applications",
		"/var/lib/snapd/desktop/applications",
	)
}

func validDesktopFileName(name string) bool {
	if name == "" || name != filepath.Base(name) || strings.ContainsAny(name, `/\`) {
		return false
	}
	if strings.HasPrefix(name, ".") || !strings.HasSuffix(name, jailDesktopSuffix) {
		return false
	}
	return true
}

// isJailExec 判断 Exec 是否经 jail-run 启动：只看第一个可执行文件的文件名，
// 命令行里顺带提到 jail-run 不算（否则列表与启动接口会执行任意命令）。
func isJailExec(exec string) bool {
	program, ok := firstExecToken(exec)
	return ok && filepath.Base(program) == jailRunCommandName
}

// firstExecToken 按桌面文件规范取出 Exec 的第一个参数（可执行文件）。
func firstExecToken(exec string) (string, bool) {
	var current strings.Builder
	started := false
	quoted := false
	for i := 0; i < len(exec); i++ {
		c := exec[i]
		switch {
		case c == '\\' && i+1 < len(exec):
			i++
			current.WriteByte(exec[i])
			started = true
		case c == '"':
			quoted = !quoted
			started = true
		case (c == ' ' || c == '\t') && !quoted:
			if started {
				return current.String(), true
			}
		default:
			current.WriteByte(c)
			started = true
		}
	}
	if quoted {
		return "", false
	}
	return current.String(), started
}

// quoteExecArgument 按桌面文件规范给含空格或引号的路径加引号。
func quoteExecArgument(value string) string {
	if !strings.ContainsAny(value, " \t\"\\") {
		return value
	}
	replacer := strings.NewReplacer(`\`, `\\`, `"`, `\"`)
	return `"` + replacer.Replace(value) + `"`
}

// desktopEntryValues 解析 [Desktop Entry] 组的键值；其他分组忽略，同名键以最后一次出现为准。
func desktopEntryValues(raw string) map[string]string {
	values := map[string]string{}
	group := ""
	for _, line := range strings.Split(raw, "\n") {
		line = strings.TrimSpace(strings.TrimRight(line, "\r"))
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
			group = line[1 : len(line)-1]
			continue
		}
		if group != jailDesktopEntryGroup {
			continue
		}
		key, value, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		values[strings.TrimSpace(key)] = strings.TrimSpace(value)
	}
	return values
}

func readDesktopFile(path string) (string, error) {
	info, err := os.Stat(path)
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("%s 不是普通文件", path)
	}
	if info.Size() > jailDesktopMaxSize {
		return "", fmt.Errorf("%s 过大", path)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	// 去掉 UTF-8 BOM：否则首行的 [Desktop Entry] 认不出来，来源与隐藏记录都写不进去。
	return strings.TrimPrefix(string(raw), "\ufeff"), nil
}

// loadDesktopEntry 读取并解析一个 .desktop 文件。
func loadDesktopEntry(path string) (jailDesktopEntry, map[string]string, error) {
	raw, err := readDesktopFile(path)
	if err != nil {
		return jailDesktopEntry{}, nil, err
	}
	values := desktopEntryValues(raw)
	entry := jailDesktopEntry{
		File:           filepath.Base(path),
		Path:           path,
		Name:           values["Name"],
		Comment:        values["Comment"],
		Icon:           values["Icon"],
		Exec:           values["Exec"],
		Origin:         values[jailDesktopOriginKey],
		HiddenOriginal: values[jailDesktopHideKey] == "true",
	}
	if entry.Name == "" {
		entry.Name = strings.TrimSuffix(entry.File, jailDesktopSuffix)
	}
	return entry, values, nil
}

// buildJailDesktop 把已有的 .desktop 改写成经 jail-run 启动的版本：
// 每个分组的 Exec 都加上 jail-run 前缀（桌面动作同样进 jail），名称与备注标注 (via sing-box)，
// 去掉隐藏标记让它出现在应用菜单里，并在 [Desktop Entry] 末尾写入 metadata（"键=值"）记录来源与隐藏方式。
// 没有 [Desktop Entry] 组或该组没有 Exec 的文件会被拒绝：那样来源与隐藏记录无处可写，删除时无法还原。
func buildJailDesktop(raw, jailRun string, metadata ...string) (string, error) {
	if jailRun == "" {
		return "", fmt.Errorf("无法确定 jail-run 的安装路径")
	}
	prefix := quoteExecArgument(jailRun) + " -- "
	lines := strings.Split(raw, "\n")
	rewritten := make([]string, 0, len(lines)+len(metadata)+2)
	group := ""
	sawEntryGroup := false
	metadataWritten := false
	flushMetadata := func() {
		if sawEntryGroup && !metadataWritten {
			rewritten = append(rewritten, metadata...)
			metadataWritten = true
		}
	}
	hasEntryExec := false
	for _, line := range lines {
		trimmed := strings.TrimSpace(strings.TrimRight(line, "\r"))
		if strings.HasPrefix(trimmed, "[") && strings.HasSuffix(trimmed, "]") {
			flushMetadata()
			group = trimmed[1 : len(trimmed)-1]
			sawEntryGroup = sawEntryGroup || group == jailDesktopEntryGroup
			rewritten = append(rewritten, line)
			continue
		}
		key, value, ok := strings.Cut(trimmed, "=")
		if !ok || trimmed == "" || strings.HasPrefix(trimmed, "#") {
			rewritten = append(rewritten, line)
			continue
		}
		key = strings.TrimSpace(key)
		value = strings.TrimSpace(value)
		switch {
		case key == "Exec":
			if value == "" {
				return "", fmt.Errorf("该 .desktop 文件的 Exec 为空")
			}
			if isJailExec(value) {
				return "", fmt.Errorf("该 .desktop 文件已经通过 jail-run 启动")
			}
			if group == jailDesktopEntryGroup {
				hasEntryExec = true
			}
			rewritten = append(rewritten, "Exec="+prefix+value)
		case group == jailDesktopEntryGroup && key == jailDesktopOriginKey:
			// 来源由本次生成决定，不沿用源文件里的旧值。
		case group == jailDesktopEntryGroup && (key == "Name" || key == "Comment") && value != "":
			rewritten = append(rewritten, key+"="+value+" (via sing-box)")
		case group == jailDesktopEntryGroup && (key == "NoDisplay" || key == "Hidden") && value == "true":
			// jail 启动器需要出现在应用菜单里。
		default:
			rewritten = append(rewritten, line)
		}
	}
	flushMetadata()
	if !sawEntryGroup {
		return "", fmt.Errorf("该 .desktop 文件没有 [Desktop Entry] 组")
	}
	if !hasEntryExec {
		return "", fmt.Errorf("该 .desktop 文件的 [Desktop Entry] 没有 Exec，无法生成 jail 启动器")
	}
	return strings.Join(rewritten, "\n"), nil
}

// rewriteDesktopEntryKey 改写 [Desktop Entry] 里的一个键；value 为空表示删除该键，
// 键不存在且 value 非空时补在该组末尾。其他分组与键保持原样。
func rewriteDesktopEntryKey(raw, key, value string) string {
	lines := strings.Split(raw, "\n")
	out := make([]string, 0, len(lines)+1)
	group := ""
	written := false
	flush := func() {
		if group == jailDesktopEntryGroup && !written && value != "" {
			out = append(out, key+"="+value)
			written = true
		}
	}
	for _, line := range lines {
		trimmed := strings.TrimSpace(strings.TrimRight(line, "\r"))
		if strings.HasPrefix(trimmed, "[") && strings.HasSuffix(trimmed, "]") {
			flush()
			group = trimmed[1 : len(trimmed)-1]
			out = append(out, line)
			continue
		}
		name, _, ok := strings.Cut(trimmed, "=")
		if ok && group == jailDesktopEntryGroup && strings.TrimSpace(name) == key {
			if value != "" {
				out = append(out, key+"="+value)
				written = true
			}
			continue
		}
		out = append(out, line)
	}
	flush()
	return strings.Join(out, "\n")
}

// parseExecCommand 按桌面文件规范拆分 Exec，并去掉字段代码（%U、%f 等）：
// 从列表里启动时不带文件或 URL，字段代码展开后为空，相应的参数整体丢弃。
func parseExecCommand(exec string) ([]string, error) {
	var tokens []string
	var current strings.Builder
	started := false
	quoted := false
	for i := 0; i < len(exec); i++ {
		c := exec[i]
		switch {
		case c == '\\' && i+1 < len(exec):
			i++
			current.WriteByte(exec[i])
			started = true
		case c == '"':
			quoted = !quoted
			started = true
		case (c == ' ' || c == '\t') && !quoted:
			if started {
				tokens = append(tokens, current.String())
				current.Reset()
				started = false
			}
		default:
			current.WriteByte(c)
			started = true
		}
	}
	if quoted {
		return nil, fmt.Errorf("Exec 中的引号没有闭合")
	}
	if started {
		tokens = append(tokens, current.String())
	}
	args := make([]string, 0, len(tokens))
	for _, token := range tokens {
		arg, dropped := stripFieldCodes(token)
		if dropped && arg == "" {
			continue
		}
		args = append(args, arg)
	}
	if len(args) == 0 {
		return nil, fmt.Errorf("Exec 为空")
	}
	return args, nil
}

func stripFieldCodes(arg string) (string, bool) {
	var out strings.Builder
	dropped := false
	for i := 0; i < len(arg); i++ {
		if arg[i] != '%' {
			out.WriteByte(arg[i])
			continue
		}
		if i+1 >= len(arg) {
			out.WriteByte('%')
			continue
		}
		switch arg[i+1] {
		case '%':
			out.WriteByte('%')
			i++
		case 'f', 'F', 'u', 'U', 'i', 'c', 'k', 'd', 'D', 'n', 'N', 'v', 'm':
			dropped = true
			i++
		default:
			out.WriteByte('%')
		}
	}
	return out.String(), dropped
}

// jailAppsGuard 限制这些接口只在 Linux 桌面应用且系统支持 jail 时可用。
func (s *Server) jailAppsGuard(c *gin.Context) bool {
	if s.jailAvailable() {
		return true
	}
	c.JSON(http.StatusBadRequest, gin.H{"error": s.jailReason()})
	return false
}

func jailRunExec() string {
	if target := daemon.JailRunTarget(); target != "" {
		return target
	}
	return jailRunCommandName
}

func (s *Server) listJailApps(c *gin.Context) {
	if !s.jailAppsGuard(c) {
		return
	}
	jailLauncherMu.Lock()
	defer jailLauncherMu.Unlock()
	userDir, err := jailApplicationsDir()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	files, err := os.ReadDir(userDir)
	if err != nil {
		if os.IsNotExist(err) {
			c.JSON(http.StatusOK, gin.H{"data": []jailDesktopEntry{}})
			return
		}
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	apps := []jailDesktopEntry{}
	for _, file := range files {
		if !validDesktopFileName(file.Name()) {
			continue
		}
		entry, _, err := loadDesktopEntry(filepath.Join(userDir, file.Name()))
		if err != nil || !isJailExec(entry.Exec) {
			continue
		}
		entry.Managed = strings.HasPrefix(entry.File, jailDesktopPrefix) || entry.Origin != ""
		apps = append(apps, entry)
	}
	sort.Slice(apps, func(i, j int) bool { return strings.ToLower(apps[i].Name) < strings.ToLower(apps[j].Name) })
	c.JSON(http.StatusOK, gin.H{"data": apps})
}

// listJailDesktopEntries 列出可以生成 jail 启动器的已有 .desktop 文件。
func (s *Server) listJailDesktopEntries(c *gin.Context) {
	if !s.jailAppsGuard(c) {
		return
	}
	userDir, err := jailApplicationsDir()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	seen := map[string]bool{}
	entries := []jailDesktopEntry{}
	for _, dir := range jailSourceDirs(userDir) {
		files, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, file := range files {
			name := file.Name()
			if seen[name] || !validDesktopFileName(name) || strings.HasPrefix(name, jailDesktopPrefix) {
				continue
			}
			entry, values, err := loadDesktopEntry(filepath.Join(dir, name))
			if err != nil {
				continue
			}
			kind := values["Type"]
			if values["Hidden"] == "true" || (kind != "" && kind != "Application") || entry.Exec == "" || isJailExec(entry.Exec) {
				continue
			}
			seen[name] = true
			_, err = os.Stat(filepath.Join(userDir, jailDesktopPrefix+name))
			entry.Added = err == nil
			entries = append(entries, entry)
		}
	}
	sort.Slice(entries, func(i, j int) bool { return strings.ToLower(entries[i].Name) < strings.ToLower(entries[j].Name) })
	c.JSON(http.StatusOK, gin.H{"data": entries})
}

// createJailApp 根据已有的 .desktop 生成经 jail-run 启动的 jail__<原文件名>。
// hide_original 为真时一并隐藏原启动器：原文件在用户目录就原地加 NoDisplay=true，
// 否则在用户目录新建同名覆盖文件。删除 jail 启动器时按记录还原。
func (s *Server) createJailApp(c *gin.Context) {
	if !s.jailAppsGuard(c) {
		return
	}
	var request struct {
		Path         string `json:"path"`
		HideOriginal bool   `json:"hide_original"`
	}
	if c.ShouldBindJSON(&request) != nil || request.Path == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "需要 .desktop 文件路径"})
		return
	}
	jailLauncherMu.Lock()
	defer jailLauncherMu.Unlock()
	userDir, err := jailApplicationsDir()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	source := filepath.Clean(request.Path)
	if !filepath.IsAbs(source) || !validDesktopFileName(filepath.Base(source)) || strings.HasPrefix(filepath.Base(source), jailDesktopPrefix) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "不是有效的 .desktop 文件"})
		return
	}
	allowed := false
	for _, dir := range jailSourceDirs(userDir) {
		if filepath.Dir(source) == filepath.Clean(dir) {
			allowed = true
			break
		}
	}
	if !allowed {
		c.JSON(http.StatusBadRequest, gin.H{"error": "只能添加应用目录里的 .desktop 文件"})
		return
	}
	raw, err := readDesktopFile(source)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": fmt.Sprintf("无法读取 %s：%v", source, err)})
		return
	}
	sourceValues := desktopEntryValues(raw)
	if kind := sourceValues["Type"]; kind != "" && kind != "Application" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "只能添加 Type=Application 的 .desktop 文件"})
		return
	}
	metadata := []string{jailDesktopOriginKey + "=" + source}
	hideMode := ""
	if request.HideOriginal {
		userFile := filepath.Join(userDir, filepath.Base(source))
		if filepath.Dir(source) == filepath.Clean(userDir) {
			hideMode = jailHideModeInPlace
			metadata = append(metadata,
				jailDesktopOriginNoDisplay+"="+strconv.FormatBool(sourceValues["NoDisplay"] == "true"))
		} else {
			if _, err := os.Lstat(userFile); err == nil {
				c.JSON(http.StatusConflict, gin.H{"error": fmt.Sprintf("用户目录里已有同名启动器 %s，请直接用它生成", userFile)})
				return
			}
			hideMode = jailHideModeOverride
		}
		metadata = append(metadata, jailDesktopHideKey+"=true", jailDesktopHideModeKey+"="+hideMode)
	}
	content, err := buildJailDesktop(raw, jailRunExec(), metadata...)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	target := filepath.Join(userDir, jailDesktopPrefix+filepath.Base(source))
	if err := os.MkdirAll(userDir, jailDesktopDirMode); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": fmt.Sprintf("创建 %s 失败：%v", userDir, err)})
		return
	}
	if err := saveLauncherAtomic(target, []byte(content), jailDesktopFileMode, false); err != nil {
		if os.IsExist(err) {
			c.JSON(http.StatusConflict, gin.H{"error": "该应用已经添加过 jail 启动器"})
			return
		}
		c.JSON(http.StatusInternalServerError, gin.H{"error": fmt.Sprintf("写入 %s 失败：%v", target, err)})
		return
	}
	// 隐藏放在生成成功之后：失败时撤掉刚生成的启动器，不留下"启动器没了、原应用也看不见"的状态。
	if hideMode != "" {
		if err := hideOriginalLauncher(userDir, source, hideMode, raw, sourceValues); err != nil {
			_ = os.Remove(target)
			if os.IsExist(err) {
				c.JSON(http.StatusConflict, gin.H{"error": "用户目录里已有同名启动器"})
				return
			}
			c.JSON(http.StatusInternalServerError, gin.H{"error": fmt.Sprintf("隐藏原启动器失败：%v", err)})
			return
		}
	}
	entry, _, err := loadDesktopEntry(target)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	entry.Managed = true
	entry.Added = true
	c.JSON(http.StatusOK, gin.H{"data": entry})
}

// setJailAppOriginalHidden 更改原启动器可见性，不重新生成 jail 启动器。
func (s *Server) setJailAppOriginalHidden(c *gin.Context) {
	if !s.jailAppsGuard(c) {
		return
	}
	updateJailOriginalVisibility(c)
}

func updateJailOriginalVisibility(c *gin.Context) {
	file := c.Param("file")
	var request struct {
		Hidden *bool `json:"hidden"`
	}
	if !validDesktopFileName(file) || !strings.HasPrefix(file, jailDesktopPrefix) || c.ShouldBindJSON(&request) != nil || request.Hidden == nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "需要受管 jail 启动器和隐藏状态"})
		return
	}
	userDir, err := jailApplicationsDir()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	jailLauncherMu.Lock()
	defer jailLauncherMu.Unlock()
	target := filepath.Join(userDir, file)
	info, err := os.Lstat(target)
	if os.IsNotExist(err) {
		c.JSON(http.StatusNotFound, gin.H{"error": "找不到该 jail 应用"})
		return
	}
	if err != nil || !info.Mode().IsRegular() {
		c.JSON(http.StatusBadRequest, gin.H{"error": "无法读取受管 jail 启动器"})
		return
	}
	raw, err := readDesktopFile(target)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	values := desktopEntryValues(raw)
	source := values[jailDesktopOriginKey]
	allowed := false
	if filepath.IsAbs(source) && source == filepath.Clean(source) && file == jailDesktopPrefix+filepath.Base(source) {
		for _, dir := range jailSourceDirs(userDir) {
			if filepath.Dir(source) == filepath.Clean(dir) {
				allowed = true
				break
			}
		}
	}
	if !allowed || !isJailExec(values["Exec"]) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "该启动器没有有效的原应用记录"})
		return
	}
	respond := func() {
		c.JSON(http.StatusOK, gin.H{"data": gin.H{"hidden_original": *request.Hidden}})
	}
	if *request.Hidden == (values[jailDesktopHideKey] == "true") {
		respond()
		return
	}
	if !*request.Hidden {
		if err := restoreOriginalLauncher(userDir, values); err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": fmt.Sprintf("恢复原启动器失败：%v", err)})
			return
		}
		updated := raw
		for _, key := range []string{jailDesktopHideKey, jailDesktopHideModeKey, jailDesktopOriginNoDisplay} {
			updated = rewriteDesktopEntryKey(updated, key, "")
		}
		if err := writeFileAtomic(target, []byte(updated), info.Mode().Perm()); err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": fmt.Sprintf("保存隐藏状态失败：%v", err)})
			return
		}
		respond()
		return
	}
	sourceRaw, err := readDesktopFile(source)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": fmt.Sprintf("无法读取原启动器：%v", err)})
		return
	}
	sourceValues := desktopEntryValues(sourceRaw)
	if kind := sourceValues["Type"]; (kind != "" && kind != "Application") || sourceValues["Exec"] == "" || isJailExec(sourceValues["Exec"]) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "原文件已不再是可用的应用启动器"})
		return
	}
	mode := jailHideModeInPlace
	previousNoDisplay := strconv.FormatBool(sourceValues["NoDisplay"] == "true")
	if filepath.Dir(source) != filepath.Clean(userDir) {
		mode = jailHideModeOverride
		previousNoDisplay = ""
		if _, err := os.Lstat(filepath.Join(userDir, filepath.Base(source))); !os.IsNotExist(err) {
			c.JSON(http.StatusConflict, gin.H{"error": "用户目录已有同名启动器，或无法确认该位置可写"})
			return
		}
	}
	updated := rewriteDesktopEntryKey(raw, jailDesktopHideKey, "true")
	updated = rewriteDesktopEntryKey(updated, jailDesktopHideModeKey, mode)
	updated = rewriteDesktopEntryKey(updated, jailDesktopOriginNoDisplay, previousNoDisplay)
	// 先保存恢复记录；若隐藏失败，恢复原 jail 文件，不删除启动器。
	if err := writeFileAtomic(target, []byte(updated), info.Mode().Perm()); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": fmt.Sprintf("保存隐藏状态失败：%v", err)})
		return
	}
	if err := hideOriginalLauncher(userDir, source, mode, sourceRaw, sourceValues); err != nil {
		if rollbackErr := writeFileAtomic(target, []byte(raw), info.Mode().Perm()); rollbackErr != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": fmt.Sprintf("隐藏原启动器失败：%v；恢复记录回滚失败：%v", err, rollbackErr)})
			return
		}
		if os.IsExist(err) {
			c.JSON(http.StatusConflict, gin.H{"error": "用户目录里已有同名启动器"})
			return
		}
		c.JSON(http.StatusInternalServerError, gin.H{"error": fmt.Sprintf("隐藏原启动器失败：%v", err)})
		return
	}
	respond()
}

// hideOriginalLauncher 让原应用启动器从应用菜单里消失：raw 是源文件内容。
func hideOriginalLauncher(userDir, source, mode, raw string, sourceValues map[string]string) error {
	if mode == jailHideModeInPlace {
		if sourceValues["NoDisplay"] == "true" {
			return nil
		}
		return writeLauncher(source, rewriteDesktopEntryKey(raw, "NoDisplay", "true"))
	}
	// 系统目录里的启动器不能改：在用户目录放一份同名覆盖文件。
	override := rewriteDesktopEntryKey(raw, "NoDisplay", "true")
	override = rewriteDesktopEntryKey(override, jailDesktopOverrideMarker, "true")
	return saveLauncherAtomic(filepath.Join(userDir, filepath.Base(source)), []byte(override), jailDesktopFileMode, false)
}

// writeLauncher 原地改写用户目录里的启动器：跟随符号链接写到真实文件，并保留原权限，
// 避免把用户的链接换成普通文件或改动它的权限。
func writeLauncher(path, content string) error {
	target := path
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		target = resolved
	}
	mode := os.FileMode(jailDesktopFileMode)
	if info, err := os.Stat(target); err == nil {
		mode = info.Mode().Perm()
	}
	return writeFileAtomic(target, []byte(content), mode)
}

// restoreOriginalLauncher 在删除 jail 启动器时把原启动器恢复成生成之前的样子。
func restoreOriginalLauncher(userDir string, values map[string]string) error {
	if values[jailDesktopHideKey] != "true" {
		return nil
	}
	origin := values[jailDesktopOriginKey]
	if !validDesktopFileName(filepath.Base(origin)) {
		return nil // 记录不完整时不猜：原启动器保持现状。
	}
	userFile := filepath.Join(userDir, filepath.Base(origin))
	switch values[jailDesktopHideModeKey] {
	case jailHideModeOverride:
		raw, err := readDesktopFile(userFile)
		if os.IsNotExist(err) {
			return nil
		}
		if err != nil {
			return err
		}
		if desktopEntryValues(raw)[jailDesktopOverrideMarker] != "true" {
			return nil // 用户后来改过这个文件，不替用户做决定。
		}
		return os.Remove(userFile)
	case jailHideModeInPlace:
		if values[jailDesktopOriginNoDisplay] == "true" {
			return nil // 生成前就是隐藏的，保持不变。
		}
		raw, err := readDesktopFile(userFile)
		if os.IsNotExist(err) {
			return nil // 原文件已被用户移走，没有可恢复的东西。
		}
		if err != nil {
			return err
		}
		return writeLauncher(userFile, rewriteDesktopEntryKey(raw, "NoDisplay", ""))
	}
	return nil
}

// launchJailApp 按 .desktop 里的 Exec 启动 jail 应用；进程脱离本服务，不等待它结束。
func (s *Server) launchJailApp(c *gin.Context) {
	if !s.jailAppsGuard(c) {
		return
	}
	file := c.Param("file")
	if !validDesktopFileName(file) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "不是有效的 .desktop 文件"})
		return
	}
	userDir, err := jailApplicationsDir()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	entry, _, err := loadDesktopEntry(filepath.Join(userDir, file))
	if err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "找不到该 jail 应用"})
		return
	}
	if !isJailExec(entry.Exec) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "该应用不是经 jail-run 启动的"})
		return
	}
	if !s.jailActive() {
		c.JSON(http.StatusBadRequest, gin.H{"error": "jail 网络命名空间未开启，请先在系统设置里开启"})
		return
	}
	argv, err := parseExecCommand(entry.Exec)
	if err != nil || !isJailExec(entry.Exec) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Exec 无法解析为 jail-run 启动命令"})
		return
	}
	if err := startJailApp(argv); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"message": "已启动 " + entry.Name})
}

// deleteJailApp 删除本应用生成的 jail 启动器，并按记录把原应用启动器恢复成生成之前的样子。
func (s *Server) deleteJailApp(c *gin.Context) {
	if !s.jailAppsGuard(c) {
		return
	}
	jailLauncherMu.Lock()
	defer jailLauncherMu.Unlock()
	file := c.Param("file")
	if !validDesktopFileName(file) || !strings.HasPrefix(file, jailDesktopPrefix) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "只能删除本应用生成的 jail__ 启动器"})
		return
	}
	userDir, err := jailApplicationsDir()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	_, values, err := loadDesktopEntry(filepath.Join(userDir, file))
	if err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "找不到该 jail 应用"})
		return
	}
	// 先还原再删除：还原失败时保留 jail 启动器（记录还在），用户可以修好原因后重试，
	// 不会留下"原应用看不见、也没有任何记录可还原"的局面。
	if err := restoreOriginalLauncher(userDir, values); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": fmt.Sprintf("恢复原应用启动器失败，jail 启动器未删除：%v", err)})
		return
	}
	if err := os.Remove(filepath.Join(userDir, file)); err != nil {
		if os.IsNotExist(err) {
			c.JSON(http.StatusNotFound, gin.H{"error": "找不到该 jail 应用"})
			return
		}
		c.JSON(http.StatusInternalServerError, gin.H{"error": fmt.Sprintf("删除失败：%v", err)})
		return
	}
	c.JSON(http.StatusOK, gin.H{"message": "已删除"})
}

func writeFileAtomic(path string, raw []byte, mode os.FileMode) error {
	return saveLauncherAtomic(path, raw, mode, true)
}

func saveLauncherAtomic(path string, raw []byte, mode os.FileMode, replace bool) error {
	temp, err := os.CreateTemp(filepath.Dir(path), ".sbm-jail-*")
	if err != nil {
		return err
	}
	name := temp.Name()
	defer os.Remove(name)
	if _, err := temp.Write(raw); err != nil {
		temp.Close()
		return err
	}
	if err := temp.Chmod(mode); err != nil {
		temp.Close()
		return err
	}
	if err := temp.Close(); err != nil {
		return err
	}
	if !replace {
		// 原子发布已写完的文件；如果有人先创建了目标，保留对方的文件。
		return os.Link(name, path)
	}
	return os.Rename(name, path)
}
