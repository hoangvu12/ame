package texture

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"strconv"
	"strings"
	"testing"
)

func stream(key string, n int) []byte {
	var out []byte
	for i := 0; len(out) < n; i++ {
		sum := sha256.Sum256([]byte(key + "|" + strconv.Itoa(i)))
		out = append(out, sum[:]...)
	}
	return out[:n]
}

func hexSHA(b []byte) string {
	if b == nil {
		return ""
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func image(w, h, kind int) []byte {
	r := stream(fmt.Sprintf("img|%d|%dx%d", kind, w, h), w*h*4)
	bw := (w + 3) / 4
	out := make([]byte, w*h*4)
	for y := range h {
		for x := range w {
			p, q := (y*w+x)*4, ((y/4)*bw+x/4)*4
			px := out[p : p+4]
			switch kind {
			case 0:
				copy(px, r[p:p+4])
			case 1:
				copy(px, r[q:q+3])
				switch a := r[q+3]; {
				case a < 64:
					px[3] = 0
				case a < 192:
					px[3] = 255
				default:
					px[3] = a
				}
			case 2:
				px[0], px[1], px[2], px[3] = byte(10+12*x), byte(40+9*y), byte(200-6*x), 255
			case 3:
				copy(px, r[p:p+4])
				if px[3] < 128 {
					px[3] = 0
				}
			case 4:
				for k := range 3 {
					px[k] = byte(min(255, int(r[q+k])+int(r[p+k]&3)))
				}
				px[3] = 255 - r[p+3]&1
			default:
				copy(px, r[q:q+3])
				px[3] = byte(x*37 + y*91)
			}
		}
	}
	return out
}

func paint(w, h int, colour func(x, y int) [4]byte) []byte {
	out := make([]byte, 0, w*h*4)
	for y := range h {
		for x := range w {
			c := colour(x, y)
			out = append(out, c[:]...)
		}
	}
	return out
}

func tex(w, h, format, flags int, body []byte) []byte {
	return texWith(w, h, 1, format, 0, flags, body)
}

func texWith(w, h, ext, format, res, flags int, body []byte) []byte {
	out := []byte(texMagic)
	out = binary.LittleEndian.AppendUint16(out, uint16(w))
	out = binary.LittleEndian.AppendUint16(out, uint16(h))
	return append(append(out, byte(ext), byte(format), byte(res), byte(flags)), body...)
}

func ddsFile(w, h, mips, pfFlags uint32, fourCC string, bitCount uint32, n int) []byte {
	le := binary.LittleEndian
	header := make([]byte, ddsHeaderSize)
	copy(header, ddsMagic)
	for i, v := range []uint32{124, ddsCaps | ddsHeight | ddsWidth | ddsPixelFormat | ddsMipmapCount | ddsLinearSize, h, w, 0, 0, mips} {
		le.PutUint32(header[4+4*i:], v)
	}
	le.PutUint32(header[76:], 32)
	le.PutUint32(header[80:], pfFlags)
	copy(header[84:], fourCC)
	le.PutUint32(header[88:], bitCount)
	le.PutUint32(header[108:], ddsCapsTexture|ddsCapsComplex|ddsCapsMipmap)
	return append(header, stream(fmt.Sprintf("dds|%dx%d|%d|%d|%s|%d", w, h, mips, pfFlags, fourCC, bitCount), n)...)
}

func smallerSteps(data []byte) string {
	var steps []string
	SmallerTextures(data, func(dds []byte, w, h int) bool {
		steps = append(steps, fmt.Sprintf("%dx%d:%s", w, h, hexSHA(dds)))
		return true
	})
	return strings.Join(steps, ";")
}

func TestDXT5MatchesReference(t *testing.T) {
	for _, v := range dxt5Vectors {
		blocks := EncodeDXT5(image(v.width, v.height, v.kind), v.width, v.height)
		if got := hexSHA(blocks); got != v.encode {
			t.Errorf("encode kind %d %dx%d: %s, want %s", v.kind, v.width, v.height, got, v.encode)
		}
		if got := hexSHA(DecodeDXT5(blocks, v.width, v.height)); got != v.roundtrip {
			t.Errorf("decode kind %d %dx%d: %s, want %s", v.kind, v.width, v.height, got, v.roundtrip)
		}
	}
}

func TestDecodeDXT5MatchesReference(t *testing.T) {
	for _, v := range decodeVectors {
		blocks := stream(fmt.Sprintf("blk|%dx%d", v.width, v.height), v.width*v.height)
		if got := hexSHA(DecodeDXT5(blocks, v.width, v.height)); got != v.sha256 {
			t.Errorf("decode %dx%d: %s, want %s", v.width, v.height, got, v.sha256)
		}
	}
}

func TestBGRATexAsDXT5MatchesReference(t *testing.T) {
	for _, v := range bgraVectors {
		body := image(v.width, v.height, v.kind)
		if v.extra < 0 {
			body = body[:len(body)+v.extra]
		} else {
			body = append(body, make([]byte, v.extra)...)
		}
		var header []byte
		if v.gameHeader {
			header = texWith(v.width, v.height, 2, TexDXT5, 5, 0, nil)
		}
		got := hexSHA(BGRATexAsDXT5(tex(v.width, v.height, v.format, v.flags, body), header))
		if got != v.sha256 {
			t.Errorf("%+v: %q", v, got)
		}
	}
}

func TestTexAsDDSAndSmallerTexturesMatchReference(t *testing.T) {
	for _, v := range texVectors {
		data := tex(v.width, v.height, v.format, v.flags,
			stream(fmt.Sprintf("tex|%dx%d|%d|%d|%d", v.width, v.height, v.format, v.flags, v.n), v.n))
		if got := hexSHA(TexAsDDS(data)); got != v.dds {
			t.Errorf("TexAsDDS %dx%d format %d flags %d n %d: %q, want %q", v.width, v.height, v.format, v.flags, v.n, got, v.dds)
		}
		if got := smallerSteps(data); got != v.smaller {
			t.Errorf("SmallerTextures %dx%d format %d flags %d n %d:\n got %q\nwant %q", v.width, v.height, v.format, v.flags, v.n, got, v.smaller)
		}
	}
}

func TestSmallerTexturesOfDDSMatchesReference(t *testing.T) {
	for _, v := range ddsVectors {
		if got := smallerSteps(ddsFile(v.width, v.height, v.mips, v.pfFlags, v.fourCC, v.bits, v.n)); got != v.smaller {
			t.Errorf("%dx%d mips %d %q bits %d n %d:\n got %q\nwant %q", v.width, v.height, v.mips, v.fourCC, v.bits, v.n, got, v.smaller)
		}
	}
}

func roundtrip(t *testing.T, bgra []byte, w, h int) []byte {
	t.Helper()
	blocks := EncodeDXT5(bgra, w, h)
	if len(blocks) != w*h {
		t.Fatalf("%d bytes of blocks for %dx%d pixels, want one a pixel", len(blocks), w, h)
	}
	return DecodeDXT5(blocks, w, h)
}

func maxDiff(a, b []byte) int {
	most := 0
	for i := range a {
		most = max(most, int(a[i])-int(b[i]), int(b[i])-int(a[i]))
	}
	return most
}

func TestFlatBlocksComeBackAsTheyWere(t *testing.T) {
	bgra := paint(16, 8, func(x, y int) [4]byte {
		if x < 8 {
			return [4]byte{255, 255, 255, 255}
		}
		return [4]byte{}
	})
	if back := roundtrip(t, bgra, 16, 8); !bytes.Equal(back, bgra) {
		t.Fatal("flat white and clear blocks changed")
	}
}

func TestAFlatColourIsWithinTheFormatsPrecision(t *testing.T) {
	bgra := paint(8, 8, func(x, y int) [4]byte { return [4]byte{37, 141, 203, 255} })
	if d := maxDiff(roundtrip(t, bgra, 8, 8), bgra); d > 4 {
		t.Fatalf("a channel moved by %d", d)
	}
}

func TestAShadedBlockStaysClose(t *testing.T) {
	bgra := paint(16, 16, func(x, y int) [4]byte {
		return [4]byte{byte(10 + 12*x), byte(40 + 9*y), byte(200 - 6*x), 255}
	})
	back, total := roundtrip(t, bgra, 16, 16), 0
	for i := range bgra {
		total += max(int(back[i])-int(bgra[i]), int(bgra[i])-int(back[i]))
	}
	if mean := float64(total) / float64(len(bgra)); mean >= 6 {
		t.Fatalf("mean difference %.2f", mean)
	}
}

func TestAlphaKeepsItsSteps(t *testing.T) {
	bgra := paint(4, 4, func(x, y int) [4]byte { return [4]byte{200, 200, 200, []byte{0, 85, 170, 255}[x]} })
	back := roundtrip(t, bgra, 4, 4)
	for i := 3; i < len(bgra); i += 4 {
		if d := maxDiff(back[i:i+1], bgra[i:i+1]); d > 20 {
			t.Fatalf("alpha of pixel %d moved by %d", i/4, d)
		}
	}
}

func TestWhatAClearPixelHoldsDoesNotTintItsBlock(t *testing.T) {
	bgra := paint(4, 4, func(x, y int) [4]byte {
		if x == 0 {
			return [4]byte{}
		}
		return [4]byte{240, 240, 240, 255}
	})
	back := roundtrip(t, bgra, 4, 4)
	for p := 0; p < len(back); p += 4 {
		if p/4%4 == 0 {
			if back[p+3] != 0 {
				t.Errorf("clear pixel %d shows alpha %d", p/4, back[p+3])
			}
		} else if c := min(back[p], back[p+1], back[p+2]); c < 236 {
			t.Errorf("pixel %d darkened to %d", p/4, c)
		}
	}
}

func TestAnUncompressedTextureBecomesTheSizeOfTheGames(t *testing.T) {
	pixels := paint(8, 8, func(x, y int) [4]byte { return [4]byte{byte(30 * x), byte(20 * y), 128, 255} })
	game := texWith(8, 8, 1, TexDXT5, 0, 0, nil)
	out := BGRATexAsDXT5(tex(8, 8, TexBGRA8, 0, pixels), game)
	if len(out) != TexHeaderSize+8*8 || !bytes.Equal(out[:TexHeaderSize], game) {
		t.Fatalf("%d bytes, header % x", len(out), out[:TexHeaderSize])
	}
	want := TexHeader{Width: 8, Height: 8, Format: TexDXT5}
	if info, ok := ParseTexHeader(out); !ok || info != want {
		t.Fatalf("header says %+v %v", info, ok)
	}
	if info, ok := ParseTexHeader(BGRATexAsDXT5(tex(8, 8, TexBGRA8, 0, pixels), nil)); !ok || info != want {
		t.Fatalf("own header says %+v %v", info, ok)
	}
}

func TestWhatIsNotAPlainUncompressedTextureIsLeftAlone(t *testing.T) {
	pixels := make([]byte, 8*8*4)
	for name, data := range map[string][]byte{
		"compressed already": tex(8, 8, TexDXT5, 0, make([]byte, 64)),
		"with mipmaps":       tex(8, 8, TexBGRA8, 1, pixels),
		"cut short":          tex(8, 8, TexBGRA8, 0, pixels[:len(pixels)-4]),
		"not whole blocks":   tex(6, 6, TexBGRA8, 0, make([]byte, 6*6*4)),
		"a DDS":              append([]byte(ddsMagic), make([]byte, 200)...),
	} {
		if out := BGRATexAsDXT5(data, nil); out != nil {
			t.Errorf("%s: converted", name)
		}
	}
	if _, ok := ParseTexHeader([]byte("TEX")); ok {
		t.Error("a 3-byte file read as a TEX header")
	}
}

func TestATexBecomesADDSBiggestMipmapFirst(t *testing.T) {
	levels := [][]byte{stream("l1", 16), stream("l2", 16), stream("l3", 16), stream("l4", 64)}
	dds := TexAsDDS(tex(8, 8, TexDXT5, 1, bytes.Join(levels, nil)))
	le := binary.LittleEndian
	if string(dds[:4]) != ddsMagic || le.Uint32(dds[12:]) != 8 || le.Uint32(dds[16:]) != 8 || le.Uint32(dds[28:]) != 4 || string(dds[84:88]) != "DXT5" {
		t.Fatalf("header % x", dds[:ddsHeaderSize])
	}
	if want := bytes.Join([][]byte{levels[3], levels[2], levels[1], levels[0]}, nil); !bytes.Equal(dds[ddsHeaderSize:], want) {
		t.Fatal("mipmaps not biggest first")
	}
}

func TestATexThisDoesNotUnderstandStaysAsItIs(t *testing.T) {
	if TexAsDDS(tex(8, 8, 99, 0, stream("x", 64))) != nil || TexAsDDS(tex(8, 8, TexDXT5, 0, stream("x", 10))) != nil {
		t.Fatal("converted")
	}
}

func TestTheSizesDownKeepTheSmallerMipmapsAsTheyAre(t *testing.T) {
	dds := ddsFile(64, 64, 7, ddpfFourCC, "DXT5", 0, 5488)
	var sizes []string
	var first []byte
	SmallerTextures(dds, func(d []byte, w, h int) bool {
		if first == nil {
			first = d
		}
		sizes = append(sizes, fmt.Sprintf("%dx%d", w, h))
		return true
	})
	if got := strings.Join(sizes, " "); got != "32x32 16x16 8x8 4x4 2x2 1x1" {
		t.Fatalf("sizes %s", got)
	}
	le := binary.LittleEndian
	if le.Uint32(first[12:]) != 32 || le.Uint32(first[16:]) != 32 || le.Uint32(first[28:]) != 6 {
		t.Fatalf("first header % x", first[:ddsHeaderSize])
	}
	if !bytes.Equal(first[ddsHeaderSize:], dds[ddsHeaderSize+4096:]) {
		t.Fatal("the smaller mipmaps changed")
	}
	if got := smallerSteps([]byte("not a texture")); got != "" {
		t.Fatalf("not a texture yielded %s", got)
	}
}

func TestSmallerTexturesStopsWhenTold(t *testing.T) {
	calls := 0
	SmallerTextures(ddsFile(64, 64, 7, ddpfFourCC, "DXT5", 0, 5488), func([]byte, int, int) bool {
		calls++
		return false
	})
	if calls != 1 {
		t.Fatalf("%d calls after the first said stop", calls)
	}
}
