//go:build !darwin

package main

import (
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"io"
	"os"
	"path/filepath"
)

func verifyMacBundle(_ context.Context, stage, _ string) error {
	cr := filepath.Join(stage, macCodeSignatureDir, "CodeResources")
	st, err := os.Lstat(cr)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if !st.Mode().IsRegular() || st.Size() == 0 {
		return errors.New("Mac 更新包签名资源无效")
	}
	data, err := os.ReadFile(cr)
	if err != nil {
		return err
	}
	if bytes.Contains(data, []byte("<plist")) {
		dec := xml.NewDecoder(bytes.NewReader(data))
		for {
			if _, err := dec.Token(); err != nil {
				if errors.Is(err, io.EOF) {
					break
				}
				return errors.New("Mac 更新包签名资源格式无效")
			}
		}
	}
	return nil
}
