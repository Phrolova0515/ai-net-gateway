//go:build ignore

// Run `go run gen_icon.go` to regenerate cross-platform brand icon assets:
//   - public/favicon.svg
//   - assets/AppIcon.icns
//   - resource_windows_amd64.syso
package main

import (
	"bytes"
	"encoding/binary"
	"image"
	"image/color"
	"image/png"
	"log"
	"math"
	"os"
	"path/filepath"
)

const faviconSVG = `<svg viewBox="0 0 64 64" xmlns="http://www.w3.org/2000/svg">
  <defs>
    <linearGradient id="bg" x1="0" y1="0" x2="0.8" y2="1">
      <stop offset="0%" stop-color="#1d90ff"/>
      <stop offset="100%" stop-color="#0062d6"/>
    </linearGradient>
  </defs>
  <rect x="2" y="2" width="60" height="60" rx="15" fill="url(#bg)"/>
  <rect x="2.75" y="2.75" width="58.5" height="58.5" rx="14.25" fill="none" stroke="rgba(255,255,255,0.22)" stroke-width="1.5"/>
  <g transform="rotate(-35 32 32)">
    <rect x="14" y="23" width="22" height="18" rx="9" fill="none" stroke="#ffffff" stroke-width="4.8"/>
    <rect x="28" y="23" width="22" height="18" rx="9" fill="none" stroke="#7ce8ff" stroke-width="4.8"/>
  </g>
</svg>
`

func clamp01(v float64) float64 {
	if v < 0 {
		return 0
	}
	if v > 1 {
		return 1
	}
	return v
}

func smoothstep(edge0, edge1, x float64) float64 {
	t := clamp01((x - edge0) / (edge1 - edge0))
	return t * t * (3 - 2*t)
}

// sdRoundedBox computes signed distance to a rounded rectangle centered at (0,0)
// with half-extents (bx, by) and corner radius r.
func sdRoundedBox(px, py, bx, by, r float64) float64 {
	qx := math.Abs(px) - (bx - r)
	qy := math.Abs(py) - (by - r)
	outX := math.Max(qx, 0)
	outY := math.Max(qy, 0)
	return math.Hypot(outX, outY) + math.Min(math.Max(qx, qy), 0) - r
}

type rgbaF struct{ r, g, b, a float64 }

func blendOver(dst, src rgbaF) rgbaF {
	outA := src.a + dst.a*(1-src.a)
	if outA <= 1e-6 {
		return rgbaF{}
	}
	return rgbaF{
		r: (src.r*src.a + dst.r*dst.a*(1-src.a)) / outA,
		g: (src.g*src.a + dst.g*dst.a*(1-src.a)) / outA,
		b: (src.b*src.a + dst.b*dst.a*(1-src.a)) / outA,
		a: outA,
	}
}

// sampleIcon renders the "Twin Link · Apple Blue" vector icon in 64x64 logical space.
func sampleIcon(x, y, aa float64) rgbaF {
	cx, cy := x-32.0, y-32.0

	// 1. Rounded square Apple-blue gradient base (x:2..62, rx:15)
	dBase := sdRoundedBox(cx, cy, 30.0, 30.0, 15.0)
	baseAlpha := 1.0 - smoothstep(-aa, aa, dBase)
	if baseAlpha <= 0 {
		return rgbaF{}
	}

	// Diagonal gradient matching (0,0) -> (0.8, 1)
	t := clamp01((x*0.8 + y) / (64.0 * 1.8))
	bg := rgbaF{
		r: (29.0 + (0.0-29.0)*t) / 255.0,
		g: (144.0 + (98.0-144.0)*t) / 255.0,
		b: (255.0 + (214.0-255.0)*t) / 255.0,
		a: baseAlpha,
	}

	// Subtle top gloss highlight
	glossT := clamp01(1.0 - (y-2.0)/26.0)
	if glossT > 0 {
		bg = blendOver(bg, rgbaF{1, 1, 1, 0.08 * glossT * glossT * baseAlpha})
	}

	// Subtle inner rim stroke (width 1.5, inset 0.75)
	dRim := math.Abs(sdRoundedBox(cx, cy, 29.25, 29.25, 14.25)) - 0.75
	rimAlpha := (1.0 - smoothstep(-aa, aa, dRim)) * 0.22 * baseAlpha
	if rimAlpha > 0 {
		bg = blendOver(bg, rgbaF{1, 1, 1, rimAlpha})
	}

	// 2. Rotated twin link rings (-35 deg around center)
	rad := 35.0 * math.Pi / 180.0 // inverse rotation to map screen -> shape space
	cosA, sinA := math.Cos(rad), math.Sin(rad)
	rx := cx*cosA - cy*sinA
	ry := cx*sinA + cy*cosA

	// Left ring: rect x=14..36 (center -7, half 11x9, r=9), stroke 4.8 (half 2.4)
	dLeft := math.Abs(sdRoundedBox(rx+7.0, ry, 11.0, 9.0, 9.0)) - 2.4
	// Right ring: rect x=28..50 (center +7, half 11x9, r=9), stroke 4.8 (half 2.4)
	dRight := math.Abs(sdRoundedBox(rx-7.0, ry, 11.0, 9.0, 9.0)) - 2.4

	// Subtle soft drop shadow beneath rings
	dShadowL := math.Abs(sdRoundedBox(rx+7.0, ry-1.1, 11.0, 9.0, 9.0)) - 2.5
	dShadowR := math.Abs(sdRoundedBox(rx-7.0, ry-1.1, 11.0, 9.0, 9.0)) - 2.5
	shadowA := (1.0 - smoothstep(-1.6, 1.8, math.Min(dShadowL, dShadowR))) * 0.18 * baseAlpha
	if shadowA > 0 {
		bg = blendOver(bg, rgbaF{0, 0.08, 0.24, shadowA})
	}

	// Left ring (#ffffff)
	leftA := (1.0 - smoothstep(-aa, aa, dLeft)) * baseAlpha
	if leftA > 0 {
		bg = blendOver(bg, rgbaF{1, 1, 1, leftA})
	}

	// Right ring (#7ce8ff)
	rightA := (1.0 - smoothstep(-aa, aa, dRight)) * baseAlpha
	if rightA > 0 {
		bg = blendOver(bg, rgbaF{124.0 / 255.0, 232.0 / 255.0, 255.0 / 255.0, rightA})
	}

	return bg
}

func renderPNG(size int) []byte {
	img := image.NewNRGBA(image.Rect(0, 0, size, size))
	scale := 64.0 / float64(size)
	aa := math.Max(0.45*scale, 0.08)
	const sub = 4
	invSub := 1.0 / float64(sub)
	invTotal := 1.0 / float64(sub*sub)

	for py := range size {
		for px := range size {
			var rSum, gSum, bSum, aSum float64
			for sy := range sub {
				for sx := range sub {
					lx := (float64(px) + (float64(sx)+0.5)*invSub) * scale
					ly := (float64(py) + (float64(sy)+0.5)*invSub) * scale
					c := sampleIcon(lx, ly, aa)
					rSum += c.r * c.a
					gSum += c.g * c.a
					bSum += c.b * c.a
					aSum += c.a
				}
			}
			a := aSum * invTotal
			if a <= 1e-6 {
				continue
			}
			r := clamp01((rSum * invTotal) / a)
			g := clamp01((gSum * invTotal) / a)
			b := clamp01((bSum * invTotal) / a)
			img.SetNRGBA(px, py, color.NRGBA{
				R: uint8(math.Round(r * 255)),
				G: uint8(math.Round(g * 255)),
				B: uint8(math.Round(b * 255)),
				A: uint8(math.Round(clamp01(a) * 255)),
			})
		}
	}
	var buf bytes.Buffer
	enc := png.Encoder{CompressionLevel: png.BestCompression}
	if err := enc.Encode(&buf, img); err != nil {
		log.Fatal(err)
	}
	return buf.Bytes()
}

// buildICNS constructs a macOS .icns container with PNG icon chunks.
func buildICNS(entries []struct {
	tag  [4]byte
	data []byte
}) []byte {
	total := 8
	for _, e := range entries {
		total += 8 + len(e.data)
	}
	var buf bytes.Buffer
	buf.WriteString("icns")
	binary.Write(&buf, binary.BigEndian, uint32(total))
	for _, e := range entries {
		buf.Write(e.tag[:])
		binary.Write(&buf, binary.BigEndian, uint32(8+len(e.data)))
		buf.Write(e.data)
	}
	return buf.Bytes()
}

// buildWindowsSyso builds a minimal valid x86-64 COFF .rsrc object file
// containing RT_ICON (3) entries and RT_GROUP_ICON (14) ID=1.
func buildWindowsSyso(sizes []int, pngs [][]byte) []byte {
	// Build GRPICONDIR payload for RT_GROUP_ICON ID=1.
	var grp bytes.Buffer
	binary.Write(&grp, binary.LittleEndian, uint16(0)) // reserved
	binary.Write(&grp, binary.LittleEndian, uint16(1)) // type=icon
	binary.Write(&grp, binary.LittleEndian, uint16(len(sizes)))
	for i, sz := range sizes {
		w := uint8(sz)
		if sz >= 256 {
			w = 0
		}
		grp.WriteByte(w)
		grp.WriteByte(w)
		grp.WriteByte(0)                                    // color count
		grp.WriteByte(0)                                    // reserved
		binary.Write(&grp, binary.LittleEndian, uint16(1))  // planes
		binary.Write(&grp, binary.LittleEndian, uint16(32)) // bit count
		binary.Write(&grp, binary.LittleEndian, uint32(len(pngs[i])))
		binary.Write(&grp, binary.LittleEndian, uint16(i+1)) // RT_ICON resource ID
	}
	grpBytes := grp.Bytes()

	// Resource tree layout inside .rsrc section:
	//   Root dir: 2 entries (type 3 = RT_ICON, type 14 = RT_GROUP_ICON)
	//   Type 3 dir: N entries (ID 1..N)
	//   Type 14 dir: 1 entry (ID 1)
	//   Lang dirs: N + 1 dirs, each with 1 entry (lang 0x0409)
	//   Data entries: N + 1 IMAGE_RESOURCE_DATA_ENTRY (16 bytes each)
	//   Payloads: N pngs + grpBytes (4-byte aligned)
	n := len(pngs)
	dirSize := func(entries int) int { return 16 + entries*8 }

	offRoot := 0
	offTypeIcon := offRoot + dirSize(2)
	offTypeGroup := offTypeIcon + dirSize(n)
	offLangIcons := make([]int, n)
	cur := offTypeGroup + dirSize(1)
	for i := range n {
		offLangIcons[i] = cur
		cur += dirSize(1)
	}
	offLangGroup := cur
	cur += dirSize(1)

	offDataIcons := make([]int, n)
	for i := range n {
		offDataIcons[i] = cur
		cur += 16
	}
	offDataGroup := cur
	cur += 16

	align4 := func(v int) int { return (v + 3) &^ 3 }
	offPayloads := make([]int, n)
	for i := range n {
		cur = align4(cur)
		offPayloads[i] = cur
		cur += len(pngs[i])
	}
	cur = align4(cur)
	offPayloadGroup := cur
	cur += len(grpBytes)
	rsrcSize := align4(cur)

	rsrc := make([]byte, rsrcSize)
	putU16 := func(off int, v uint16) { binary.LittleEndian.PutUint16(rsrc[off:], v) }
	putU32 := func(off int, v uint32) { binary.LittleEndian.PutUint32(rsrc[off:], v) }
	writeDir := func(off int, ids []uint32, targets []uint32, isSubdir bool) {
		putU16(off+14, uint16(len(ids))) // NumberOfIdEntries
		for i := range ids {
			eOff := off + 16 + i*8
			putU32(eOff, ids[i])
			t := targets[i]
			if isSubdir {
				t |= 0x80000000
			}
			putU32(eOff+4, t)
		}
	}

	writeDir(offRoot, []uint32{3, 14}, []uint32{uint32(offTypeIcon), uint32(offTypeGroup)}, true)

	iconIDs := make([]uint32, n)
	iconLangTargets := make([]uint32, n)
	for i := range n {
		iconIDs[i] = uint32(i + 1)
		iconLangTargets[i] = uint32(offLangIcons[i])
	}
	writeDir(offTypeIcon, iconIDs, iconLangTargets, true)
	writeDir(offTypeGroup, []uint32{1}, []uint32{uint32(offLangGroup)}, true)

	for i := range n {
		writeDir(offLangIcons[i], []uint32{0x0409}, []uint32{uint32(offDataIcons[i])}, false)
	}
	writeDir(offLangGroup, []uint32{0x0409}, []uint32{uint32(offDataGroup)}, false)

	// Fill IMAGE_RESOURCE_DATA_ENTRY and copy payloads.
	var relocOffsets []uint32
	for i := range n {
		putU32(offDataIcons[i], uint32(offPayloads[i]))
		putU32(offDataIcons[i]+4, uint32(len(pngs[i])))
		relocOffsets = append(relocOffsets, uint32(offDataIcons[i]))
		copy(rsrc[offPayloads[i]:], pngs[i])
	}
	putU32(offDataGroup, uint32(offPayloadGroup))
	putU32(offDataGroup+4, uint32(len(grpBytes)))
	relocOffsets = append(relocOffsets, uint32(offDataGroup))
	copy(rsrc[offPayloadGroup:], grpBytes)

	// Assemble x86-64 COFF object file.
	// Header (20) + SectionHeader (40) + .rsrc data + Relocations (10 * len) + SymbolTable (18) + StringTable (4)
	ptrRawData := uint32(20 + 40)
	ptrRelocs := ptrRawData + uint32(len(rsrc))
	ptrSymbols := ptrRelocs + uint32(len(relocOffsets)*10)

	var out bytes.Buffer
	// COFF File Header (20 bytes)
	binary.Write(&out, binary.LittleEndian, uint16(0x8664)) // IMAGE_FILE_MACHINE_AMD64
	binary.Write(&out, binary.LittleEndian, uint16(1))      // NumberOfSections
	binary.Write(&out, binary.LittleEndian, uint32(0))      // TimeDateStamp
	binary.Write(&out, binary.LittleEndian, ptrSymbols)     // PointerToSymbolTable
	binary.Write(&out, binary.LittleEndian, uint32(1))      // NumberOfSymbols
	binary.Write(&out, binary.LittleEndian, uint16(0))      // SizeOfOptionalHeader
	binary.Write(&out, binary.LittleEndian, uint16(0x0104)) // Characteristics

	// Section Header ".rsrc" (40 bytes)
	var name [8]byte
	copy(name[:], ".rsrc")
	out.Write(name[:])
	binary.Write(&out, binary.LittleEndian, uint32(0))                 // VirtualSize
	binary.Write(&out, binary.LittleEndian, uint32(0))                 // VirtualAddress
	binary.Write(&out, binary.LittleEndian, uint32(len(rsrc)))         // SizeOfRawData
	binary.Write(&out, binary.LittleEndian, ptrRawData)                // PointerToRawData
	binary.Write(&out, binary.LittleEndian, ptrRelocs)                 // PointerToRelocations
	binary.Write(&out, binary.LittleEndian, uint32(0))                 // PointerToLinenumbers
	binary.Write(&out, binary.LittleEndian, uint16(len(relocOffsets))) // NumberOfRelocations
	binary.Write(&out, binary.LittleEndian, uint16(0))                 // NumberOfLinenumbers
	binary.Write(&out, binary.LittleEndian, uint32(0x40000040))        // INITIALIZED_DATA | MEM_READ

	// Section data
	out.Write(rsrc)

	// Relocations (IMAGE_REL_AMD64_ADDR32NB = 0x0003, SymbolIndex = 0)
	for _, ro := range relocOffsets {
		binary.Write(&out, binary.LittleEndian, ro)
		binary.Write(&out, binary.LittleEndian, uint32(0))
		binary.Write(&out, binary.LittleEndian, uint16(3))
	}

	// Symbol table: 1 section symbol ".rsrc" (18 bytes)
	out.Write(name[:])
	binary.Write(&out, binary.LittleEndian, uint32(0)) // Value
	binary.Write(&out, binary.LittleEndian, int16(1))  // SectionNumber = 1
	binary.Write(&out, binary.LittleEndian, uint16(0)) // Type
	out.WriteByte(3)                                   // IMAGE_SYM_CLASS_STATIC
	out.WriteByte(0)                                   // NumberOfAuxSymbols

	// Empty string table (4 bytes)
	binary.Write(&out, binary.LittleEndian, uint32(4))

	return out.Bytes()
}

func mustWrite(path string, data []byte) {
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		log.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0644); err != nil {
		log.Fatal(err)
	}
}

func main() {
	mustWrite("public/favicon.svg", []byte(faviconSVG))

	winSizes := []int{16, 24, 32, 48, 256}
	winPNGs := make([][]byte, len(winSizes))
	for i, sz := range winSizes {
		winPNGs[i] = renderPNG(sz)
	}
	mustWrite("resource_windows_amd64.syso", buildWindowsSyso(winSizes, winPNGs))

	icns := buildICNS([]struct {
		tag  [4]byte
		data []byte
	}{
		{[4]byte{'i', 'c', '0', '7'}, renderPNG(128)},
		{[4]byte{'i', 'c', '0', '8'}, renderPNG(256)},
		{[4]byte{'i', 'c', '0', '9'}, renderPNG(512)},
	})
	mustWrite("assets/AppIcon.icns", icns)

	log.Println("Generated public/favicon.svg, resource_windows_amd64.syso, and assets/AppIcon.icns")
}
