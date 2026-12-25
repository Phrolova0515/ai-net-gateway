package main

import (
	"bytes"
	_ "embed"
	"encoding/xml"
	"errors"
	"fmt"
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
	Autostart      bool   `json:"autostart"`
	CLIInstalled   bool   `json:"cliInstalled"`
	CLIInPath      bool   `json:"cliInPath"`
	CLIPath        string `json:"cliPath"`
	SkillInstalled bool   `json:"skillInstalled"`
	SkillPath      string `json:"skillPath"`
	AppPath        string `json:"appPath"`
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
	return bytes.Contains(data, []byte(macLaunchAgentMarker)) &&
		bytes.Contains(data, []byte("<string>"+macLaunchAgentLabel+"</string>"))
}

func (e macEnv) autostartEnabled() (bool, error) {
	path := e.launchAgentPath()
	st, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !st.Mode().IsRegular() {
		return false, fmt.Errorf("发现非普通启动项文件：%s", path)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return false, err
	}
	if !isManagedLaunchAgent(data) {
		return false, fmt.Errorf("已存在非 AI Net 管理的启动项：%s", path)
	}
	want, err := e.launchAgentPlist()
	if err != nil {
		return false, err
	}
	return bytes.Equal(data, want), nil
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
	files := []string{
		filepath.Join(e.home, ".zprofile"),
		filepath.Join(e.home, ".zshrc"),
	}
	for _, name := range []string{".bash_profile", ".bashrc"} {
		p := filepath.Join(e.home, name)
		if all {
			files = append(files, p)
			continue
		}
		if _, err := os.Lstat(p); err == nil {
			files = append(files, p)
		}
	}
	return files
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

func isAINetTarget(target, exe string) bool {
	if target == exe {
		return true
	}
	clean := filepath.ToSlash(filepath.Clean(target))
	return strings.HasSuffix(clean, ".app/Contents/MacOS/ainet")
}

func (e macEnv) cliLinked() bool {
	target, err := os.Readlink(e.cliPath())
	return err == nil && target == e.exe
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
	dir := filepath.Dir(cmd)
	if err := os.MkdirAll(dir, 0755); err != nil {
		return err
	}
	if st, err := os.Lstat(cmd); err == nil {
		if st.Mode()&os.ModeSymlink == 0 {
			return fmt.Errorf("已存在非符号链接文件 %s，未覆盖", cmd)
		}
		target, err := os.Readlink(cmd)
		if err != nil || !isAINetTarget(target, e.exe) {
			return fmt.Errorf("已存在指向其他程序的命令 %s，未覆盖", cmd)
		}
		if target != e.exe {
			tmpLink := filepath.Join(dir, ".ainet-link-tmp")
			os.Remove(tmpLink)
			if err := os.Symlink(e.exe, tmpLink); err != nil {
				return err
			}
			if err := os.Rename(tmpLink, cmd); err != nil {
				os.Remove(tmpLink)
				return err
			}
		}
	} else if os.IsNotExist(err) {
		if err := os.Symlink(e.exe, cmd); err != nil {
			return err
		}
	} else {
		return err
	}
	var result error
	for _, rc := range e.shellRCFiles(false) {
		result = errors.Join(result, changeShellRC(rc, true))
	}
	return result
}

func (e macEnv) removeCLI() error {
	cmd := e.cliPath()
	if st, err := os.Lstat(cmd); err == nil {
		if st.Mode()&os.ModeSymlink == 0 {
			return fmt.Errorf("保留非符号链接文件：%s", cmd)
		}
		target, err := os.Readlink(cmd)
		if err != nil || !isAINetTarget(target, e.exe) {
			return fmt.Errorf("保留指向其他程序的命令：%s", cmd)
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
	if st, err := os.Lstat(dst); err == nil {
		if !st.Mode().IsRegular() {
			return "", fmt.Errorf("保留非普通 Skill 文件：%s", dst)
		}
	} else if !os.IsNotExist(err) {
		return "", err
	}
	tmp, err := os.CreateTemp(dir, ".ainet-skill-*")
	if err != nil {
		return "", err
	}
	defer os.Remove(tmp.Name())
	_, wErr := tmp.Write(embeddedSkill)
	if err := errors.Join(wErr, tmp.Chmod(0644), tmp.Close()); err != nil {
		return "", err
	}
	if err := os.Rename(tmp.Name(), dst); err != nil {
		return "", err
	}
	return dst, nil
}

func skillInstalledAt(home string) bool {
	dst := skillTargetPath(home)
	st, err := os.Lstat(dst)
	if err != nil || !st.Mode().IsRegular() {
		return false
	}
	data, err := os.ReadFile(dst)
	return err == nil && bytes.Contains(data, []byte("name: ainet-gateway"))
}

func (e macEnv) status() macTools {
	autostart, _ := e.autostartEnabled()
	look := e.lookPath
	if look == nil {
		look = exec.LookPath
	}
	cmd := e.cliPath()
	inPath := false
	if found, err := look("ainet"); err == nil && (found == cmd || found == e.exe) {
		inPath = true
	}
	appPath := macInstallTarget(e.exe)
	return macTools{
		Autostart:      autostart,
		CLIInstalled:   e.cliLinked(),
		CLIInPath:      inPath,
		CLIPath:        cmd,
		SkillInstalled: skillInstalledAt(e.home),
		SkillPath:      e.skillPath(),
		AppPath:        appPath,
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
