//go:build darwin

package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

func hasCodeSignature(app string) bool {
	st, err := os.Lstat(filepath.Join(app, macCodeSignatureDir, "CodeResources"))
	return err == nil && st.Mode().IsRegular()
}

func bundleTeamID(ctx context.Context, app string) string {
	cmd := exec.CommandContext(ctx, "codesign", "-dvv", app)
	out, _ := cmd.CombinedOutput()
	for _, line := range strings.Split(string(out), "\n") {
		if v, ok := strings.CutPrefix(strings.TrimSpace(line), "TeamIdentifier="); ok {
			if v != "" && v != "not set" {
				return v
			}
		}
	}
	return ""
}

func verifyMacBundle(ctx context.Context, stage, target string) error {
	stageSigned := hasCodeSignature(stage)
	if stageSigned {
		var stderr bytes.Buffer
		cmd := exec.CommandContext(ctx, "codesign", "--verify", "--deep", "--strict", stage)
		cmd.Stderr = &stderr
		if err := cmd.Run(); err != nil {
			detail := strings.TrimSpace(stderr.String())
			if detail != "" {
				return fmt.Errorf("Mac 更新包代码签名无效：%s", detail)
			}
			return fmt.Errorf("Mac 更新包代码签名无效：%w", err)
		}
	}
	if st, err := os.Lstat(target); err == nil && st.IsDir() && hasCodeSignature(target) {
		if targetTeam := bundleTeamID(ctx, target); targetTeam != "" {
			if !stageSigned {
				return errors.New("拒绝将已签名的 Mac 应用降级为未签名包")
			}
			if stageTeam := bundleTeamID(ctx, stage); stageTeam != targetTeam {
				return errors.New("Mac 更新包签名团队标识与当前应用不符")
			}
		}
	}
	return nil
}
