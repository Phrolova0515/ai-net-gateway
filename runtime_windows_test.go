package main

import (
	"github.com/jchv/go-webview2/webviewloader"
	"testing"
)

func TestInstalledWebView(t *testing.T) {
	version, err := webviewloader.GetInstalledVersion()
	if err != nil {
		t.Fatal(err)
	}
	if version == "" {
		t.Skip("no WebView2 runtime on test host")
	}
	t.Log("WebView2", version)
}
