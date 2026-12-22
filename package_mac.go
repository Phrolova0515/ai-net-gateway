//go:build ignore

// Run go run package_mac.go after cross-compiling the Apple Silicon binary.
package main

import (
	"archive/zip"
	"io"
	"log"
	"os"
)

const info = `<?xml version="1.0" encoding="UTF-8"?>
<plist version="1.0">
<dict>
 <key>CFBundleExecutable</key><string>ainet</string>
 <key>CFBundleIconFile</key><string>AppIcon</string>
 <key>CFBundleIdentifier</key><string>local.ainet.desktop</string>
 <key>CFBundleName</key><string>AI Net</string>
 <key>CFBundlePackageType</key><string>APPL</string>
 <key>CFBundleVersion</key><string>1</string>
 <key>NSHighResolutionCapable</key><true/>
 <key>NSAppTransportSecurity</key>
 <dict><key>NSAllowsLocalNetworking</key><true/></dict>
</dict>
</plist>
`

func must(err error) {
	if err != nil {
		log.Fatal(err)
	}
}
func main() {
	b, err := os.Open("bin/ainet-macos-arm64")
	must(err)
	defer b.Close()
	f, err := os.Create("bin/AI-Net-macOS-arm64.zip")
	must(err)
	z := zip.NewWriter(f)
	pl, err := z.Create("AI Net.app/Contents/Info.plist")
	must(err)
	_, err = io.WriteString(pl, info)
	must(err)
	h := zip.FileHeader{Name: "AI Net.app/Contents/MacOS/ainet", Method: zip.Deflate}
	h.SetMode(0755)
	ex, err := z.CreateHeader(&h)
	must(err)
	_, err = io.Copy(ex, b)
	must(err)
	if icns, err := os.Open("assets/AppIcon.icns"); err == nil {
		defer icns.Close()
		ic, err := z.Create("AI Net.app/Contents/Resources/AppIcon.icns")
		must(err)
		_, err = io.Copy(ic, icns)
		must(err)
	}
	must(z.Close())
	must(f.Close())
}
