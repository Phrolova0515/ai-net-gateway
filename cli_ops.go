package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/coder/websocket"
)

type apiExecRequest struct {
	Device string `json:"device"`
	execRequest
}

type apiFSRequest struct {
	Device string `json:"device"`
	fsRequest
}

func formatExecSummary(req execRequest) string {
	cmd := strings.TrimSpace(req.Command)
	if cmd == "" && len(req.Args) > 0 {
		cmd = strings.Join(req.Args, " ")
	}
	if req.Cwd != "" {
		cmd = fmt.Sprintf("[%s] %s", req.Cwd, cmd)
	}
	if len(cmd) > 200 {
		cmd = cmd[:200] + "…"
	}
	return cmd
}

func formatExecJobOutput(res execResult) string {
	var b strings.Builder
	if res.Stdout != "" {
		b.WriteString(res.Stdout)
	}
	if res.Stderr != "" {
		if b.Len() > 0 && !strings.HasSuffix(b.String(), "\n") {
			b.WriteByte('\n')
		}
		b.WriteString("[stderr]\n")
		b.WriteString(res.Stderr)
	}
	if res.Error != "" {
		if b.Len() > 0 && !strings.HasSuffix(b.String(), "\n") {
			b.WriteByte('\n')
		}
		b.WriteString(res.Error)
	}
	out := strings.TrimSpace(b.String())
	if len(out) > 16384 {
		out = out[:16384] + "\n… 输出已截断"
	}
	return out
}

func (a *application) handleExec(w http.ResponseWriter, r *http.Request, g *gateway, node *link) {
	if r.Method != "POST" || r.Header.Get("Content-Type") != "application/json" {
		http.Error(w, "请求格式错误", 400)
		return
	}
	key := r.Header.Get("Authorization")
	isAgent := equalBearer(key, a.agent)
	if !isAgent && !equalBearer(key, a.owner) {
		http.Error(w, "请检查 Agent 令牌", 401)
		return
	}
	_ = http.NewResponseController(w).SetReadDeadline(time.Now().Add(15 * time.Second))
	var req apiExecRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10))
	dec.DisallowUnknownFields()
	if dec.Decode(&req) != nil || dec.Decode(&struct{}{}) != io.EOF {
		http.Error(w, "无效执行参数", 400)
		return
	}
	if strings.TrimSpace(req.Device) == "" || (strings.TrimSpace(req.Command) == "" && len(req.Args) == 0) {
		http.Error(w, "请指定设备 ID 和要执行的命令", 400)
		return
	}
	actor := "控制台"
	if isAgent {
		actor = "Agent"
	}
	timeout := clampExecTimeout(req.TimeoutSec)
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(timeout + 25*time.Second))

	d, sCtx, finish, err := g.beginSession(r.Context(), req.Device, true, actor, "exec", formatExecSummary(req.execRequest), true)
	if err != nil {
		http.Error(w, err.Error(), http.StatusConflict)
		return
	}
	res, err := node.callExec(sCtx, d, req.execRequest)
	if err != nil {
		status := "failed"
		if errors.Is(sCtx.Err(), context.Canceled) {
			status = "stopped"
		}
		finish(status, err.Error())
		http.Error(w, err.Error(), http.StatusConflict)
		return
	}
	status := "done"
	if errors.Is(sCtx.Err(), context.Canceled) {
		status = "stopped"
	} else if res.Error != "" || res.ExitCode != 0 {
		status = "failed"
	}
	finish(status, formatExecJobOutput(res))
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(res)
}

func (a *application) handleFS(w http.ResponseWriter, r *http.Request, g *gateway, node *link) {
	if r.Method != "POST" || r.Header.Get("Content-Type") != "application/json" {
		http.Error(w, "请求格式错误", 400)
		return
	}
	key := r.Header.Get("Authorization")
	isAgent := equalBearer(key, a.agent)
	if !isAgent && !equalBearer(key, a.owner) {
		http.Error(w, "请检查 Agent 令牌", 401)
		return
	}
	_ = http.NewResponseController(w).SetReadDeadline(time.Now().Add(65 * time.Second))
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(65 * time.Second))
	var req apiFSRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 24<<20))
	dec.DisallowUnknownFields()
	if dec.Decode(&req) != nil || dec.Decode(&struct{}{}) != io.EOF {
		http.Error(w, "无效文件参数", 400)
		return
	}
	if strings.TrimSpace(req.Device) == "" || (req.Op != "ls" && req.Op != "read" && req.Op != "write") {
		http.Error(w, "请指定设备 ID 和有效的文件操作（ls / read / write）", 400)
		return
	}
	actor := "控制台"
	if isAgent {
		actor = "Agent"
	}
	needExec := req.Op == "write"
	summary := fmt.Sprintf("%s %s (%d bytes)", req.Op, req.Path, len(req.Data))
	d, sCtx, finish, err := g.beginSession(r.Context(), req.Device, needExec, actor, "write", summary, needExec)
	if err != nil {
		http.Error(w, err.Error(), http.StatusConflict)
		return
	}
	res, err := node.callFS(sCtx, d, req.fsRequest)
	if err != nil {
		finish("failed", err.Error())
		http.Error(w, err.Error(), http.StatusConflict)
		return
	}
	if res.Error != "" {
		finish("failed", res.Error)
		http.Error(w, res.Error, http.StatusConflict)
		return
	}
	finish("done", fmt.Sprintf("已写入 %d 字节 -> %s", res.Written, res.Path))
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(res)
}

func resolveAgentToken(current instance) string {
	key := os.Getenv("AINET_AGENT_TOKEN")
	if key == "" {
		key = current.Agent
	}
	return key
}

func splitRemoteSpec(arg string) (device, remotePath string, ok bool) {
	idx := strings.IndexByte(arg, ':')
	if idx <= 0 {
		return "", "", false
	}
	// Protect Windows drive letters like C:\foo or E:/bar as local paths.
	if idx == 1 {
		ch := arg[0]
		if (ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') {
			return "", "", false
		}
	}
	rest := arg[idx+1:]
	if rest == "" {
		return "", "", false
	}
	return arg[:idx], rest, true
}

func parseTimeoutFlag(raw string) (int, error) {
	raw = strings.TrimSpace(raw)
	if sec, err := strconv.Atoi(raw); err == nil {
		return sec, nil
	}
	d, err := time.ParseDuration(raw)
	if err != nil {
		return 0, fmt.Errorf("无效超时时间 %q（示例：60 或 2m）", raw)
	}
	sec := int(d.Seconds())
	if sec < 1 {
		sec = 1
	}
	return sec, nil
}

func postManagerJSON(addr, token, endpoint string, payload any, timeout time.Duration) ([]byte, error) {
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequest("POST", "http://"+addr+endpoint, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	c := http.Client{
		Timeout:       timeout,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	resp, err := c.Do(req)
	if err != nil {
		return nil, errors.New("无法连接本机网关，请先启动 AI Net")
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		if resp.StatusCode == http.StatusUnauthorized {
			return nil, errors.New("请检查本次会话的 AINET_AGENT_TOKEN")
		}
		return nil, errors.New(strings.TrimSpace(string(data)))
	}
	return data, nil
}

func runCLIExec(args []string, current instance, token string) error {
	if len(args) < 2 {
		return errors.New("用法：ainet exec <device-id> [--cwd 目录] [--timeout 60s] [--shell sh|bash|powershell|cmd] [--] <命令...>")
	}
	req := apiExecRequest{Device: args[0]}
	rest := args[1:]
	for len(rest) > 0 {
		arg := rest[0]
		if arg == "--" {
			rest = rest[1:]
			break
		}
		if !strings.HasPrefix(arg, "-") {
			break
		}
		switch arg {
		case "--cwd", "-cwd":
			if len(rest) < 2 {
				return errors.New("--cwd 缺少目录参数")
			}
			req.Cwd = rest[1]
			rest = rest[2:]
		case "--timeout", "-timeout":
			if len(rest) < 2 {
				return errors.New("--timeout 缺少时间参数")
			}
			sec, err := parseTimeoutFlag(rest[1])
			if err != nil {
				return err
			}
			req.TimeoutSec = sec
			rest = rest[2:]
		case "--shell", "-shell":
			if len(rest) < 2 {
				return errors.New("--shell 缺少 shell 名称")
			}
			req.Shell = rest[1]
			rest = rest[2:]
		default:
			return fmt.Errorf("未知选项 %s（若为远端命令参数请在命令前加 --）", arg)
		}
	}
	if len(rest) == 0 {
		return errors.New("缺少要执行的命令")
	}
	if req.Shell != "" || len(rest) == 1 {
		req.Command = strings.Join(rest, " ")
	} else {
		req.Args = rest
	}
	timeout := clampExecTimeout(req.TimeoutSec) + 30*time.Second
	data, err := postManagerJSON(current.Addr, token, "/exec", req, timeout)
	if err != nil {
		return err
	}
	os.Stdout.Write(data)
	var res execResult
	if json.Unmarshal(data, &res) == nil && (res.Error != "" || res.ExitCode != 0) {
		os.Exit(1)
	}
	return nil
}

func runCLILS(args []string, current instance, token string) error {
	if len(args) < 1 || len(args) > 2 {
		return errors.New("用法：ainet ls <device-id> [路径]")
	}
	req := apiFSRequest{Device: args[0], fsRequest: fsRequest{Op: "ls"}}
	if len(args) == 2 {
		req.Path = args[1]
	}
	data, err := postManagerJSON(current.Addr, token, "/fs", req, 65*time.Second)
	if err != nil {
		return err
	}
	os.Stdout.Write(data)
	return nil
}

func runCLIRead(args []string, current instance, token string) error {
	if len(args) < 2 {
		return errors.New("用法：ainet read <device-id> <路径> [--offset N] [--limit N] [--json]")
	}
	req := apiFSRequest{Device: args[0], fsRequest: fsRequest{Op: "read", Path: args[1]}}
	asJSON := false
	rest := args[2:]
	for len(rest) > 0 {
		switch rest[0] {
		case "--offset", "-offset":
			if len(rest) < 2 {
				return errors.New("--offset 缺少数值")
			}
			v, err := strconv.ParseInt(rest[1], 10, 64)
			if err != nil || v < 0 {
				return errors.New("--offset 必须是非负整数")
			}
			req.Offset = v
			rest = rest[2:]
		case "--limit", "-limit":
			if len(rest) < 2 {
				return errors.New("--limit 缺少数值")
			}
			v, err := strconv.Atoi(rest[1])
			if err != nil || v <= 0 {
				return errors.New("--limit 必须是正整数")
			}
			req.Limit = v
			rest = rest[2:]
		case "--json", "-json":
			asJSON = true
			rest = rest[1:]
		default:
			return fmt.Errorf("未知选项 %s", rest[0])
		}
	}
	data, err := postManagerJSON(current.Addr, token, "/fs", req, 65*time.Second)
	if err != nil {
		return err
	}
	if asJSON {
		os.Stdout.Write(data)
		return nil
	}
	var res fsResult
	if err := json.Unmarshal(data, &res); err != nil {
		return errors.New("网关响应格式错误")
	}
	_, err = os.Stdout.Write(res.Data)
	return err
}

func runCLIWrite(args []string, current instance, token string) error {
	if len(args) < 2 {
		return errors.New("用法：ainet write <device-id> <路径> [--mkdir]  (从 stdin 读取内容)")
	}
	req := apiFSRequest{Device: args[0], fsRequest: fsRequest{Op: "write", Path: args[1]}}
	for _, opt := range args[2:] {
		if opt == "--mkdir" || opt == "-mkdir" {
			req.Mkdir = true
		} else {
			return fmt.Errorf("未知选项 %s", opt)
		}
	}
	content, err := io.ReadAll(io.LimitReader(os.Stdin, maxFSWriteBytes+1))
	if err != nil {
		return err
	}
	if len(content) > maxFSWriteBytes {
		return fmt.Errorf("输入超过上限（最大 %d 字节）", maxFSWriteBytes)
	}
	req.Data = content
	data, err := postManagerJSON(current.Addr, token, "/fs", req, 65*time.Second)
	if err != nil {
		return err
	}
	os.Stdout.Write(data)
	return nil
}

func runCLICp(args []string, current instance, token string) error {
	mkdir := false
	var positional []string
	for _, a := range args {
		if a == "--mkdir" || a == "-mkdir" {
			mkdir = true
		} else {
			positional = append(positional, a)
		}
	}
	if len(positional) != 2 {
		return errors.New("用法：ainet cp <本地路径> <device-id>:<远端路径> [--mkdir]  或  ainet cp <device-id>:<远端路径> <本地路径>")
	}
	srcDev, srcRemote, srcIsRemote := splitRemoteSpec(positional[0])
	dstDev, dstRemote, dstIsRemote := splitRemoteSpec(positional[1])
	if srcIsRemote == dstIsRemote {
		return errors.New("源和目标必须恰好有一侧为 <device-id>:<远端路径>")
	}
	if srcIsRemote {
		localPath := filepath.Clean(positional[1])
		if st, err := os.Lstat(localPath); err == nil {
			if st.IsDir() {
				base := filepath.Base(strings.ReplaceAll(srcRemote, `\`, "/"))
				if base == "" || base == "." || base == "/" {
					return errors.New("无法从远端路径推断文件名，请指定完整的本地目标文件路径")
				}
				localPath = filepath.Join(localPath, base)
			} else if !st.Mode().IsRegular() {
				return fmt.Errorf("本地目标路径不是普通文件，拒绝覆盖：%s", localPath)
			}
		} else if !os.IsNotExist(err) {
			return err
		}
		if mkdir {
			if err := os.MkdirAll(filepath.Dir(localPath), 0755); err != nil {
				return err
			}
		}
		tmp, err := os.CreateTemp(filepath.Dir(localPath), ".ainet-cp-*")
		if err != nil {
			return err
		}
		tmpName := tmp.Name()
		defer os.Remove(tmpName)
		var offset int64
		for {
			req := apiFSRequest{
				Device:    srcDev,
				fsRequest: fsRequest{Op: "read", Path: srcRemote, Offset: offset, Limit: 2 << 20},
			}
			raw, err := postManagerJSON(current.Addr, token, "/fs", req, 65*time.Second)
			if err != nil {
				tmp.Close()
				return err
			}
			var res fsResult
			if err := json.Unmarshal(raw, &res); err != nil {
				tmp.Close()
				return errors.New("网关响应格式错误")
			}
			if len(res.Data) > 0 {
				if _, err := tmp.Write(res.Data); err != nil {
					tmp.Close()
					return err
				}
				offset += int64(len(res.Data))
			}
			if res.EOF || len(res.Data) == 0 {
				break
			}
		}
		if err := errors.Join(tmp.Chmod(0644), tmp.Close()); err != nil {
			return err
		}
		if err := os.Rename(tmpName, localPath); err != nil {
			return err
		}
		return json.NewEncoder(os.Stdout).Encode(map[string]any{
			"direction": "download", "device": srcDev, "remote": srcRemote, "local": localPath, "bytes": offset,
		})
	}

	// Upload local -> remote
	localPath := filepath.Clean(positional[0])
	st, err := os.Stat(localPath)
	if err != nil {
		return err
	}
	if st.IsDir() {
		return errors.New("暂不支持直接复制目录，请先打包或逐文件复制")
	}
	if st.Size() > maxFSWriteBytes {
		return fmt.Errorf("上传文件超过单次上限（最大 %d 字节）", maxFSWriteBytes)
	}
	content, err := os.ReadFile(localPath)
	if err != nil {
		return err
	}
	req := apiFSRequest{
		Device:    dstDev,
		fsRequest: fsRequest{Op: "write", Path: dstRemote, Mkdir: mkdir, Data: content},
	}
	raw, err := postManagerJSON(current.Addr, token, "/fs", req, 65*time.Second)
	if err != nil {
		return err
	}
	var res fsResult
	if err := json.Unmarshal(raw, &res); err != nil {
		return errors.New("网关响应格式错误")
	}
	return json.NewEncoder(os.Stdout).Encode(map[string]any{
		"direction": "upload", "device": dstDev, "local": localPath, "remote": res.Path, "bytes": res.Written,
	})
}

func dialManagerTunnel(ctx context.Context, addr, token, devID string, port int) (*websocket.Conn, error) {
	endpoint := fmt.Sprintf("ws://%s/tunnel?device=%s&port=%d", addr, url.QueryEscape(devID), port)
	ws, resp, err := websocket.Dial(ctx, endpoint, &websocket.DialOptions{
		HTTPHeader: http.Header{"Authorization": {"Bearer " + token}},
	})
	if err != nil {
		if resp != nil {
			defer resp.Body.Close()
			if body, _ := io.ReadAll(io.LimitReader(resp.Body, 2048)); len(bytes.TrimSpace(body)) > 0 {
				return nil, errors.New(strings.TrimSpace(string(body)))
			}
		}
		return nil, err
	}
	ws.SetReadLimit(1 << 20)
	return ws, nil
}

func runCLIProxy(args []string, current instance, token string) error {
	if len(args) != 2 {
		return errors.New("用法：ainet proxy <device-id> <remote-port>  (可配合 ssh -o ProxyCommand=\"ainet proxy <id> 22\")")
	}
	port, err := strconv.Atoi(args[1])
	if err != nil || port < 1 || port > 65535 {
		return errors.New("端口号必须在 1–65535 之间")
	}
	ctx, stop := signal.NotifyContext(context.Background(), shutdownSignals()...)
	defer stop()
	ws, err := dialManagerTunnel(ctx, current.Addr, token, args[0], port)
	if err != nil {
		return err
	}
	defer ws.CloseNow()

	pCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() {
		defer cancel()
		buf := make([]byte, 32<<10)
		for {
			n, err := os.Stdin.Read(buf)
			if n > 0 {
				if wErr := ws.Write(pCtx, websocket.MessageBinary, buf[:n]); wErr != nil {
					return
				}
			}
			if err != nil {
				return
			}
		}
	}()
	for {
		typ, data, err := ws.Read(pCtx)
		if err != nil {
			return nil
		}
		if typ == websocket.MessageBinary && len(data) > 0 {
			if _, wErr := os.Stdout.Write(data); wErr != nil {
				return nil
			}
		}
	}
}

func runCLIForward(args []string, current instance, token string) error {
	if len(args) != 2 {
		return errors.New("用法：ainet forward <device-id> <local-port>:<remote-port>")
	}
	localStr, remoteStr, ok := strings.Cut(args[1], ":")
	if !ok {
		return errors.New("端口格式必须为 <local-port>:<remote-port>，例如 12222:22")
	}
	localPort, err1 := strconv.Atoi(localStr)
	remotePort, err2 := strconv.Atoi(remoteStr)
	if err1 != nil || localPort < 0 || localPort > 65535 || err2 != nil || remotePort < 1 || remotePort > 65535 {
		return errors.New("端口号无效")
	}
	// Fail fast if target device is offline, manual, revoked, or lacks exec permission.
	rawState, err := postManagerJSON(current.Addr, token, "/api", request{Action: "refresh"}, 15*time.Second)
	if err != nil {
		return err
	}
	var snap struct {
		Devices []struct {
			ID      string `json:"id"`
			Online  bool   `json:"online"`
			Manual  bool   `json:"manual"`
			Revoked bool   `json:"revoked"`
			Level   string `json:"level"`
		} `json:"devices"`
	}
	if json.Unmarshal(rawState, &snap) == nil {
		found := false
		for _, d := range snap.Devices {
			if d.ID != args[0] {
				continue
			}
			found = true
			switch {
			case !d.Online:
				return errors.New("目标设备当前离线，无法建立端口转发")
			case d.Manual:
				return errors.New("目标设备处于人工接管状态，请先在控制台交还控制")
			case d.Revoked:
				return errors.New("目标设备授权已被撤销，请先在控制台重新授权")
			case d.Level != "exec":
				return errors.New("该设备当前仅为只读权限，请在 AI Net 管理端控制台为其开启「完整执行」权限")
			}
			break
		}
		if !found {
			return errors.New("未找到指定设备，请先运行 ainet devices 确认设备 ID")
		}
	}
	ln, err := net.Listen("tcp4", net.JoinHostPort("127.0.0.1", strconv.Itoa(localPort)))
	if err != nil {
		return err
	}
	defer ln.Close()
	ctx, stop := signal.NotifyContext(context.Background(), shutdownSignals()...)
	defer stop()
	go func() {
		<-ctx.Done()
		ln.Close()
	}()
	_ = json.NewEncoder(os.Stdout).Encode(map[string]any{
		"listen": ln.Addr().String(), "device": args[0], "remotePort": remotePort,
	})
	for {
		conn, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return err
		}
		go func(c net.Conn) {
			defer c.Close()
			ws, err := dialManagerTunnel(ctx, current.Addr, token, args[0], remotePort)
			if err != nil {
				fmt.Fprintf(os.Stderr, "隧道建立失败：%v\n", err)
				return
			}
			defer ws.CloseNow()
			bridgeWebSocketTCP(ctx, ws, c)
		}(conn)
	}
}
