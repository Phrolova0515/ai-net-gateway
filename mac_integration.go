package main

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
)

//go:embed skills/ainet-gateway/SKILL.md
var embeddedSkill []byte

const (
	macLaunchAgentLabel  = "local.ainet.desktop"
	macLaunchAgentMarker = "<!-- Managed by AI Net -->"
	skillReceiptName     = ".ainet-managed.sha256"
	macPathBlock         = `
# AI Net: ainet
case ":$PATH:" in
  *":$HOME/.local/bin:"*) ;;
  *) export PATH="$PATH:$HOME/.local/bin" ;;
esac
# End AI Net
`
)

type macTools struct {
	Autostart       bool   `json:"autostart"`
	AutostartState  string `json:"autostartState"`
	AutostartTarget string `json:"autostartTarget,omitempty"`
	CLIInstalled    bool   `json:"cliInstalled"`
	CLIState        string `json:"cliState"`
	CLITarget       string `json:"cliTarget,omitempty"`
	CLIInPath       bool   `json:"cliInPath"`
	CLIPath         string `json:"cliPath"`
	SkillInstalled  bool   `json:"skillInstalled"`
	SkillState      string `json:"skillState"`
	SkillPath       string `json:"skillPath"`
	AppPath         string `json:"appPath"`
}

type macEnv struct {
	home     string
	exe      string
	lookPath func(string) (string, error)
}

func currentMacEnv() (macEnv, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return macEnv{}, err
	}
	exe, err := executablePath()
	if err != nil {
		return macEnv{}, err
	}
	return macEnv{home: home, exe: exe, lookPath: exec.LookPath}, nil
}

func (e macEnv) launchAgentPath() string {
	return filepath.Join(e.home, "Library", "LaunchAgents", macLaunchAgentLabel+".plist")
}

func (e macEnv) cliPath() string {
	return filepath.Join(e.home, ".local", "bin", "ainet")
}

func (e macEnv) skillPath() string {
	return skillTargetPath(e.home)
}

func skillTargetPath(home string) string {
	return filepath.Join(home, ".agents", "skills", "ainet-gateway", "SKILL.md")
}

func skillReceiptPath(home string) string {
	return filepath.Join(filepath.Dir(skillTargetPath(home)), skillReceiptName)
}

func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func xmlEscapeString(s string) (string, error) {
	var buf bytes.Buffer
	if err := xml.EscapeText(&buf, []byte(s)); err != nil {
		return "", err
	}
	return buf.String(), nil
}

func (e macEnv) launchAgentPlist() ([]byte, error) {
	if !filepath.IsAbs(e.exe) || strings.ContainsAny(e.exe, "\r\n\x00") {
		return nil, errors.New("无法确定 AI Net 的绝对路径，请先将应用移至“应用程序”目录")
	}
	escaped, err := xmlEscapeString(e.exe)
	if err != nil {
		return nil, err
	}
	content := fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
%s
<plist version="1.0">
<dict>
	<key>Label</key>
	<string>%s</string>
	<key>ProgramArguments</key>
	<array>
		<string>%s</string>
	</array>
	<key>RunAtLoad</key>
	<true/>
	<key>KeepAlive</key>
	<dict>
		<key>SuccessfulExit</key>
		<false/>
	</dict>
	<key>LimitLoadToSessionType</key>
	<string>Aqua</string>
	<key>ProcessType</key>
	<string>Interactive</string>
</dict>
</plist>
`, macLaunchAgentMarker, macLaunchAgentLabel, escaped)
	return []byte(content), nil
}

func isManagedLaunchAgent(data []byte) bool {
	if !bytes.Contains(data, []byte(macLaunchAgentMarker)) {
		return false
	}
	kv, err := parsePlistStrings(data)
	return err == nil && kv["Label"] == macLaunchAgentLabel
}

func parseLaunchAgentProgram(data []byte) string {
	dec := xml.NewDecoder(bytes.NewReader(data))
	inPlist := false
	dictDepth := 0
	var pendingKey string
	inProgramArray := false
	for {
		tok, err := dec.Token()
		if errors.Is(err, io.EOF) || err != nil {
			return ""
		}
		switch t := tok.(type) {
		case xml.StartElement:
			switch t.Name.Local {
			case "plist":
				inPlist = true
			case "dict":
				if inPlist {
					dictDepth++
				}
			case "key":
				if dictDepth == 1 {
					var k string
					if dec.DecodeElement(&k, &t) == nil {
						pendingKey = k
					}
				}
			case "array":
				if dictDepth == 1 && pendingKey == "ProgramArguments" {
					inProgramArray = true
					pendingKey = ""
				} else if dictDepth == 1 {
					pendingKey = ""
				}
			case "string":
				if inProgramArray {
					var v string
					if dec.DecodeElement(&v, &t) == nil {
						return v
					}
					return ""
				}
				if dictDepth == 1 {
					pendingKey = ""
				}
			default:
				if dictDepth == 1 && !inProgramArray {
					pendingKey = ""
				}
			}
		case xml.EndElement:
			switch t.Name.Local {
			case "array":
				if inProgramArray {
					return ""
				}
			case "dict":
				if dictDepth > 0 {
					dictDepth--
				}
			}
		}
	}
}

func (e macEnv) autostartState() (state, target string, err error) {
	path := e.launchAgentPath()
	st, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return "disabled", "", nil
	}
	if err != nil {
		return "conflict", "", err
	}
	if !st.Mode().IsRegular() {
		return "conflict", "", fmt.Errorf("发现非普通启动项文件：%s", path)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return "conflict", "", err
	}
	if !isManagedLaunchAgent(data) {
		return "conflict", "", fmt.Errorf("已存在非 AI Net 管理的启动项：%s", path)
	}
	target = parseLaunchAgentProgram(data)
	want, err := e.launchAgentPlist()
	if err != nil {
		return "stale", target, err
	}
	if bytes.Equal(data, want) {
		return "enabled", target, nil
	}
	return "stale", target, nil
}

func (e macEnv) autostartEnabled() (bool, error) {
	state, _, err := e.autostartState()
	return state == "enabled", err
}

func (e macEnv) enableAutostart() error {
	want, err := e.launchAgentPlist()
	if err != nil {
		return err
	}
	path := e.launchAgentPath()
	if st, err := os.Lstat(path); err == nil {
		if !st.Mode().IsRegular() {
			return fmt.Errorf("保留非普通启动项文件：%s", path)
		}
		existing, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if !isManagedLaunchAgent(existing) {
			return fmt.Errorf("已存在其他应用的启动项 %s，未覆盖", path)
		}
		if bytes.Equal(existing, want) {
			return nil
		}
	} else if !os.IsNotExist(err) {
		return err
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".ainet-plist-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	_, wErr := tmp.Write(want)
	if err := errors.Join(wErr, tmp.Chmod(0644), tmp.Close()); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

func (e macEnv) disableAutostart() error {
	path := e.launchAgentPath()
	st, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if !st.Mode().IsRegular() {
		return fmt.Errorf("保留非普通启动项文件：%s", path)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if !isManagedLaunchAgent(data) {
		return fmt.Errorf("保留非 AI Net 管理的启动项：%s", path)
	}
	return os.Remove(path)
}

func (e macEnv) shellRCFiles(all bool) []string {
	if all {
		return []string{
			filepath.Join(e.home, ".zprofile"),
			filepath.Join(e.home, ".zshrc"),
			filepath.Join(e.home, ".bash_profile"),
			filepath.Join(e.home, ".bash_login"),
			filepath.Join(e.home, ".profile"),
			filepath.Join(e.home, ".bashrc"),
		}
	}
	files := []string{
		filepath.Join(e.home, ".zprofile"),
		filepath.Join(e.home, ".zshrc"),
	}
	// Interactive login bash reads the first existing file among .bash_profile, .bash_login, .profile.
	bashLogin := filepath.Join(e.home, ".bash_profile")
	for _, name := range []string{".bash_profile", ".bash_login", ".profile"} {
		p := filepath.Join(e.home, name)
		if _, err := os.Lstat(p); err == nil {
			bashLogin = p
			break
		}
	}
	files = append(files, bashLogin, filepath.Join(e.home, ".bashrc"))
	return files
}

func validateShellRCForInstall(path string) error {
	st, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if !st.Mode().IsRegular() {
		return fmt.Errorf("保留非普通配置文件：%s", path)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if !bytes.Contains(data, []byte(macPathBlock)) && bytes.Contains(data, []byte("# AI Net: ainet")) {
		return fmt.Errorf("保留已修改的 AI Net PATH 配置：%s", path)
	}
	return nil
}

func shellRCHasBlock(path string) bool {
	st, err := os.Lstat(path)
	if err != nil || !st.Mode().IsRegular() {
		return false
	}
	data, err := os.ReadFile(path)
	return err == nil && bytes.Contains(data, []byte(macPathBlock))
}

func changeShellRC(path string, install bool) error {
	st, err := os.Lstat(path)
	if os.IsNotExist(err) {
		if !install {
			return nil
		}
		if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
			return err
		}
		tmp, err := os.CreateTemp(filepath.Dir(path), ".ainet-rc-*")
		if err != nil {
			return err
		}
		defer os.Remove(tmp.Name())
		_, wErr := tmp.WriteString(macPathBlock)
		if err := errors.Join(wErr, tmp.Chmod(0600), tmp.Close()); err != nil {
			return err
		}
		return os.Rename(tmp.Name(), path)
	}
	if err != nil {
		return err
	}
	if !st.Mode().IsRegular() {
		if !install {
			return nil
		}
		return fmt.Errorf("保留非普通配置文件：%s", path)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	block := []byte(macPathBlock)
	if install {
		if bytes.Contains(data, block) {
			return nil
		}
		if bytes.Contains(data, []byte("# AI Net: ainet")) {
			return fmt.Errorf("保留已修改的 AI Net PATH 配置：%s", path)
		}
		data = append(data, block...)
	} else {
		if !bytes.Contains(data, block) {
			return nil
		}
		data = bytes.Replace(data, block, nil, 1)
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".ainet-rc-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	_, wErr := tmp.Write(data)
	if err := errors.Join(wErr, tmp.Chmod(st.Mode().Perm()), tmp.Close()); err != nil {
		return err
	}
	now, err := os.Lstat(path)
	if err != nil || !os.SameFile(now, st) || now.ModTime() != st.ModTime() || now.Size() != st.Size() {
		return fmt.Errorf("%s 已变更，跳过写入", path)
	}
	return os.Rename(tmp.Name(), path)
}

// Keep the raw target for display and rollback. Resolve the link itself so
// relative targets (including chained links) use the link's directory.
func (e macEnv) inspectCLILink() (target string, current, owned bool) {
	cmd := e.cliPath()
	target, err := os.Readlink(cmd)
	if err != nil {
		return cmd, false, false
	}
	resolved, err := filepath.EvalSymlinks(cmd)
	if err != nil {
		return target, false, false
	}
	if exe, err := filepath.EvalSymlinks(e.exe); err == nil && resolved == exe {
		return target, true, true
	}
	app := macInstallTarget(resolved)
	if app == resolved {
		return target, false, false
	}
	data, err := os.ReadFile(filepath.Join(app, macPlist))
	if err != nil {
		return target, false, false
	}
	kv, err := parsePlistStrings(data)
	return target, false, err == nil && kv["CFBundleIdentifier"] == macBundleID
}

func replaceSymlinkExclusive(target, linkPath string) error {
	dir := filepath.Dir(linkPath)
	var tmpLink string
	for range 8 {
		var rnd [8]byte
		if _, err := rand.Read(rnd[:]); err != nil {
			return err
		}
		candidate := filepath.Join(dir, ".ainet-link-"+hex.EncodeToString(rnd[:]))
		err := os.Symlink(target, candidate)
		if err == nil {
			tmpLink = candidate
			break
		}
		if !os.IsExist(err) {
			return err
		}
	}
	if tmpLink == "" {
		return errors.New("无法创建临时符号链接")
	}
	if err := os.Rename(tmpLink, linkPath); err != nil {
		os.Remove(tmpLink)
		return err
	}
	return nil
}

func (e macEnv) cliState() (state, target string) {
	cmd := e.cliPath()
	look := e.lookPath
	if look == nil {
		look = exec.LookPath
	}
	st, err := os.Lstat(cmd)
	if err == nil {
		if st.Mode()&os.ModeSymlink == 0 {
			return "conflict", cmd
		}
		linkTarget, current, owned := e.inspectCLILink()
		if !owned {
			return "conflict", linkTarget
		}
		if !current {
			return "stale", linkTarget
		}
		if other, lErr := look("ainet"); (lErr == nil || errors.Is(lErr, exec.ErrDot)) && other != cmd && other != e.exe {
			return "conflict", other
		}
		for _, rc := range e.shellRCFiles(false) {
			if !shellRCHasBlock(rc) {
				return "incomplete", linkTarget
			}
		}
		return "installed", linkTarget
	}
	if !os.IsNotExist(err) {
		return "conflict", cmd
	}
	if other, lErr := look("ainet"); (lErr == nil || errors.Is(lErr, exec.ErrDot)) && other != cmd && other != e.exe {
		return "conflict", other
	}
	return "missing", ""
}

type rcSnapshot struct {
	path    string
	existed bool
	data    []byte
	mode    os.FileMode
}

func restoreRCSnapshots(snaps []rcSnapshot) {
	for i := len(snaps) - 1; i >= 0; i-- {
		s := snaps[i]
		if !s.existed {
			_ = os.Remove(s.path)
			continue
		}
		tmp, err := os.CreateTemp(filepath.Dir(s.path), ".ainet-rc-rb-*")
		if err != nil {
			continue
		}
		_, wErr := tmp.Write(s.data)
		if errors.Join(wErr, tmp.Chmod(s.mode), tmp.Close()) == nil {
			_ = os.Rename(tmp.Name(), s.path)
		} else {
			_ = os.Remove(tmp.Name())
		}
	}
}

func (e macEnv) installCLI() error {
	if !filepath.IsAbs(e.exe) {
		return errors.New("无法确定 AI Net 可执行文件路径")
	}
	cmd := e.cliPath()
	look := e.lookPath
	if look == nil {
		look = exec.LookPath
	}
	if other, err := look("ainet"); (err == nil || errors.Is(err, exec.ErrDot)) && other != cmd && other != e.exe {
		return fmt.Errorf("PATH 中已存在同名命令 %s，保留原命令", other)
	}
	// Pre-validate existing command path and all shell RC files before making any mutation.
	var current bool
	var prevLinkTarget string
	if st, err := os.Lstat(cmd); err == nil {
		if st.Mode()&os.ModeSymlink == 0 {
			return fmt.Errorf("已存在非符号链接文件 %s，未覆盖", cmd)
		}
		var owned bool
		prevLinkTarget, current, owned = e.inspectCLILink()
		if !owned {
			return fmt.Errorf("无法确认命令链接 %s 的归属，未覆盖", cmd)
		}
	} else if !os.IsNotExist(err) {
		return err
	}
	rcFiles := e.shellRCFiles(false)
	for _, rc := range rcFiles {
		if err := validateShellRCForInstall(rc); err != nil {
			return err
		}
	}

	dir := filepath.Dir(cmd)
	if err := os.MkdirAll(dir, 0755); err != nil {
		return err
	}
	if st, err := os.Lstat(dir); err != nil || !st.IsDir() || st.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("命令目录不是普通目录：%s", dir)
	}

	if prevLinkTarget == "" {
		if err := os.Symlink(e.exe, cmd); err != nil {
			return err
		}
	} else if !current {
		if err := replaceSymlinkExclusive(e.exe, cmd); err != nil {
			return err
		}
	}

	rollbackLink := func() {
		if current {
			return
		}
		if prevLinkTarget != "" {
			_ = replaceSymlinkExclusive(prevLinkTarget, cmd)
		} else {
			_ = os.Remove(cmd)
		}
	}

	var snapshots []rcSnapshot
	for _, rc := range rcFiles {
		var snap rcSnapshot
		snap.path = rc
		if st, err := os.Lstat(rc); err == nil && st.Mode().IsRegular() {
			if data, rErr := os.ReadFile(rc); rErr == nil {
				snap.existed = true
				snap.data = data
				snap.mode = st.Mode().Perm()
			}
		}
		if err := changeShellRC(rc, true); err != nil {
			restoreRCSnapshots(snapshots)
			rollbackLink()
			return err
		}
		snapshots = append(snapshots, snap)
	}
	return nil
}

func (e macEnv) removeCLI() error {
	cmd := e.cliPath()
	if st, err := os.Lstat(cmd); err == nil {
		if st.Mode()&os.ModeSymlink == 0 {
			return fmt.Errorf("保留非符号链接文件：%s", cmd)
		}
		if _, _, owned := e.inspectCLILink(); !owned {
			return fmt.Errorf("无法确认命令链接 %s 的归属，未移除", cmd)
		}
		if err := os.Remove(cmd); err != nil {
			return err
		}
	} else if !os.IsNotExist(err) {
		return err
	}
	var result error
	for _, rc := range e.shellRCFiles(true) {
		result = errors.Join(result, changeShellRC(rc, false))
	}
	return result
}

func writeAtomicFile(path string, data []byte, perm os.FileMode, pattern string) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, pattern)
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	_, wErr := tmp.Write(data)
	if err := errors.Join(wErr, tmp.Chmod(perm), tmp.Close()); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

func skillReceiptMatches(home string, content []byte) bool {
	rp := skillReceiptPath(home)
	st, err := os.Lstat(rp)
	if err != nil || !st.Mode().IsRegular() {
		return false
	}
	raw, err := os.ReadFile(rp)
	if err != nil {
		return false
	}
	return strings.TrimSpace(string(raw)) == sha256Hex(content)
}

func skillStateAt(home string) string {
	dst := skillTargetPath(home)
	st, err := os.Lstat(dst)
	if os.IsNotExist(err) {
		return "missing"
	}
	if err != nil || !st.Mode().IsRegular() {
		return "custom"
	}
	data, err := os.ReadFile(dst)
	if err != nil {
		return "custom"
	}
	if bytes.Equal(data, embeddedSkill) {
		if !skillReceiptMatches(home, data) {
			return "incomplete"
		}
		return "installed"
	}
	if skillReceiptMatches(home, data) {
		return "outdated"
	}
	return "custom"
}

func installSkillAt(home string) (string, error) {
	if !filepath.IsAbs(home) {
		return "", errors.New("无法确定用户主目录")
	}
	dst := skillTargetPath(home)
	dir := filepath.Dir(dst)
	if err := os.MkdirAll(dir, 0755); err != nil {
		return "", err
	}
	if st, err := os.Lstat(dir); err != nil || !st.IsDir() || st.Mode()&os.ModeSymlink != 0 {
		return "", fmt.Errorf("Skill 目录不是普通目录：%s", dir)
	}
	receiptPath := skillReceiptPath(home)
	if st, err := os.Lstat(receiptPath); err == nil {
		if !st.Mode().IsRegular() {
			return "", fmt.Errorf("Skill 校验记录路径被占用，请检查 %s", receiptPath)
		}
	} else if !os.IsNotExist(err) {
		return "", err
	}
	current := false
	if st, err := os.Lstat(dst); err == nil {
		if !st.Mode().IsRegular() {
			return "", fmt.Errorf("保留非普通 Skill 文件：%s", dst)
		}
		existing, rErr := os.ReadFile(dst)
		if rErr != nil {
			return "", rErr
		}
		current = bytes.Equal(existing, embeddedSkill)
		managed := skillReceiptMatches(home, existing)
		if current && managed {
			return dst, nil
		}
		if !current && !managed {
			return "", fmt.Errorf("检测到自定义 Skill 文件 %s，已保留原内容未覆盖", dst)
		}
	} else if !os.IsNotExist(err) {
		return "", err
	}
	if !current {
		if err := writeAtomicFile(dst, embeddedSkill, 0644, ".ainet-skill-*"); err != nil {
			return "", err
		}
	}
	receipt := []byte(sha256Hex(embeddedSkill) + "\n")
	if err := writeAtomicFile(receiptPath, receipt, 0644, ".ainet-receipt-*"); err != nil {
		return "", fmt.Errorf("Skill 校验记录写入失败，请重试修复：%w", err)
	}
	return dst, nil
}

func skillInstalledAt(home string) bool {
	return skillStateAt(home) == "installed"
}

func (e macEnv) status() macTools {
	autostartState, autostartTarget, _ := e.autostartState()
	cliState, cliTarget := e.cliState()
	look := e.lookPath
	if look == nil {
		look = exec.LookPath
	}
	cmd := e.cliPath()
	inPath := false
	if found, err := look("ainet"); err == nil && (found == cmd || found == e.exe) {
		inPath = true
	}
	skillState := skillStateAt(e.home)
	return macTools{
		Autostart:       autostartState == "enabled",
		AutostartState:  autostartState,
		AutostartTarget: autostartTarget,
		CLIInstalled:    cliState == "installed",
		CLIState:        cliState,
		CLITarget:       cliTarget,
		CLIInPath:       inPath,
		CLIPath:         cmd,
		SkillInstalled:  skillState == "installed",
		SkillState:      skillState,
		SkillPath:       e.skillPath(),
		AppPath:         macInstallTarget(e.exe),
	}
}

func currentMacStatus() *macTools {
	if runtime.GOOS != "darwin" {
		return nil
	}
	env, err := currentMacEnv()
	if err != nil {
		return nil
	}
	st := env.status()
	return &st
}
