// Package texture converts League textures between the forms WadAlign writes:
// TEX files, DDS files and DXT5 blocks, and a texture at smaller sizes.
package texture

import (
	"encoding/binary"
	"math"
	"math/bits"
)

// TexHeaderSize is the length of a TEX file's header; TexDXT5 and TexBGRA8
// are the format codes it gives for DXT5 blocks and uncompressed BGRA8 pixels.
const (
	TexHeaderSize = 12
	TexDXT5       = 12
	TexBGRA8      = 20
)

const (
	texMagic      = "TEX\x00"
	texDXT1       = 10
	texFormatByte = 9
	texFlagsByte  = 11
	texMipmaps    = 1
)

const (
	ddsMagic      = "DDS "
	ddsHeaderSize = 128

	ddsCaps        = 0x1
	ddsHeight      = 0x2
	ddsWidth       = 0x4
	ddsPitch       = 0x8
	ddsPixelFormat = 0x1000
	ddsMipmapCount = 0x20000
	ddsLinearSize  = 0x80000

	ddpfAlphaPixels = 0x1
	ddpfFourCC      = 0x4
	ddpfRGB         = 0x40

	ddsCapsComplex = 0x8
	ddsCapsTexture = 0x1000
	ddsCapsMipmap  = 0x400000
)

var ddsBlockBytes = map[string]uint64{"DXT1": 8, "DXT3": 16, "DXT5": 16, "ATI1": 8, "BC4U": 8, "ATI2": 16, "BC5U": 16}

// TexHeader is what a TEX file's header says of its image.
type TexHeader struct {
	Width, Height int
	Format        byte
	Mipmaps       bool
}

// ParseTexHeader reads the header of the TEX file tex; false when tex is not one.
func ParseTexHeader(tex []byte) (TexHeader, bool) {
	if len(tex) < TexHeaderSize || string(tex[:4]) != texMagic {
		return TexHeader{}, false
	}
	return TexHeader{
		Width:   int(binary.LittleEndian.Uint16(tex[4:])),
		Height:  int(binary.LittleEndian.Uint16(tex[6:])),
		Format:  tex[texFormatByte],
		Mipmaps: tex[texFlagsByte]&texMipmaps != 0,
	}, true
}

// EncodeDXT5 compresses a width x height image of B, G, R, A bytes, row by
// row, into DXT5 (BC3) blocks, row of blocks by row. Both sizes are multiples
// of 4. Each block's colours span the box of its visible pixels' colours and
// its alphas span its alpha range, which is exact for flat blocks.
func EncodeDXT5(bgra []byte, width, height int) []byte {
	out := make([]byte, 0, width*height)
	for by := 0; by < height; by += 4 {
		for bx := 0; bx < width; bx += 4 {
			var rgb [16][3]int
			var alpha [16]int
			for i := range 16 {
				p := ((by+i/4)*width + bx + i%4) * 4
				rgb[i] = [3]int{int(bgra[p+2]), int(bgra[p+1]), int(bgra[p])}
				alpha[i] = int(bgra[p+3])
			}
			block := encodeBlock(&rgb, &alpha)
			out = append(out, block[:]...)
		}
	}
	return out
}

func encodeBlock(rgb *[16][3]int, alpha *[16]int) [16]byte {
	a0, a1 := alpha[0], alpha[0]
	for _, a := range alpha {
		a0, a1 = max(a0, a), min(a1, a)
	}
	var aBits uint64
	if a0 != a1 {
		span := a0 - a1
		for i, a := range alpha {
			level := ((a0-a)*14 + span) / (2 * span)
			index := level + 1
			switch level {
			case 0:
				index = 0
			case 7:
				index = 1
			}
			aBits |= uint64(index) << (3 * i)
		}
	}

	high, low := [3]int{-1, -1, -1}, [3]int{256, 256, 256}
	shown := false
	for i, a := range alpha {
		if a > 0 {
			shown = true
			for c := range 3 {
				high[c], low[c] = max(high[c], rgb[i][c]), min(low[c], rgb[i][c])
			}
		}
	}
	if !shown {
		high, low = [3]int{}, [3]int{}
	}
	c0, c1 := to565(high), to565(low)
	if c0 < c1 {
		c0, c1 = c1, c0
	}
	var cBits uint32
	if c0 != c1 {
		e0, e1 := from565(c0), from565(c1)
		var axis [3]int
		length := 0
		for c := range 3 {
			axis[c] = e0[c] - e1[c]
			length += axis[c] * axis[c]
		}
		for i := range rgb {
			along := 0
			for c := range 3 {
				along += (rgb[i][c] - e1[c]) * axis[c]
			}
			step := min(max((along*6+length)/(2*length), 0), 3)
			cBits |= [4]uint32{1, 3, 2, 0}[step] << (2 * i)
		}
	}

	var out [16]byte
	out[0], out[1] = byte(a0), byte(a1)
	for k := range 6 {
		out[2+k] = byte(aBits >> (8 * k))
	}
	binary.LittleEndian.PutUint16(out[8:], uint16(c0))
	binary.LittleEndian.PutUint16(out[10:], uint16(c1))
	binary.LittleEndian.PutUint32(out[12:], cBits)
	return out
}

func to565(c [3]int) uint32 {
	r, g, b := (c[0]*31+127)/255, (c[1]*63+127)/255, (c[2]*31+127)/255
	return uint32(r<<11 | g<<5 | b)
}

func from565(v uint32) [3]int {
	r, g, b := int(v>>11&31), int(v>>5&63), int(v&31)
	return [3]int{(r*255 + 15) / 31, (g*255 + 31) / 63, (b*255 + 15) / 31}
}

// DecodeDXT5 is the width x height image of B, G, R, A bytes, row by row,
// that DXT5 blocks hold: what the game shows of them. Both sizes are
// multiples of 4. Colour endpoints always give four colours.
func DecodeDXT5(blocks []byte, width, height int) []byte {
	out := make([]byte, width*height*4)
	for n := range width * height / 16 {
		b := blocks[n*16 : n*16+16]
		by, bx := n/(width/4)*4, n%(width/4)*4
		a0, a1 := int(b[0]), int(b[1])
		alphas := [8]int{a0, a1}
		for i := 1; i <= 6; i++ {
			switch {
			case a0 > a1:
				alphas[i+1] = ((7-i)*a0 + i*a1) / 7
			case i < 5:
				alphas[i+1] = ((5-i)*a0 + i*a1) / 5
			case i == 6:
				alphas[i+1] = 255
			}
		}
		aBits := binary.LittleEndian.Uint64(b) >> 16
		e0 := from565(uint32(binary.LittleEndian.Uint16(b[8:])))
		e1 := from565(uint32(binary.LittleEndian.Uint16(b[10:])))
		var colours [4][3]int
		colours[0], colours[1] = e0, e1
		for c := range 3 {
			colours[2][c] = (2*e0[c] + e1[c]) / 3
			colours[3][c] = (e0[c] + 2*e1[c]) / 3
		}
		cBits := binary.LittleEndian.Uint32(b[12:])
		for i := range 16 {
			c := colours[cBits>>(2*i)&3]
			p := ((by+i/4)*width + bx + i%4) * 4
			out[p], out[p+1], out[p+2], out[p+3] = byte(c[2]), byte(c[1]), byte(c[0]), byte(alphas[aBits>>(3*i)&7])
		}
	}
	return out
}

// BGRATexAsDXT5 is the uncompressed (BGRA8) TEX file tex, without mipmaps,
// as the same image in DXT5 a quarter of the size, under header (the first
// TexHeaderSize bytes of the game's own file at that path) or, when header is
// nil, tex's own header with the format changed. It is nil for a file it
// does not convert.
func BGRATexAsDXT5(tex, header []byte) []byte {
	info, ok := ParseTexHeader(tex)
	if !ok || info.Format != TexBGRA8 || info.Mipmaps || info.Width%4 != 0 || info.Height%4 != 0 ||
		info.Width == 0 || info.Height == 0 || len(tex) != TexHeaderSize+info.Width*info.Height*4 {
		return nil
	}
	out := make([]byte, TexHeaderSize, TexHeaderSize+info.Width*info.Height)
	if header == nil {
		copy(out, tex)
		out[texFormatByte] = TexDXT5
	} else {
		copy(out, header)
	}
	return append(out, EncodeDXT5(tex[TexHeaderSize:], info.Width, info.Height)...)
}

// TexAsDDS is the TEX texture tex (DXT1, DXT5 or BGRA8, with or without
// mipmaps) as the same image in a DDS file, whose header says where each
// mipmap is; nil for one it does not convert. Bytes after the last mipmap
// are left out.
func TexAsDDS(tex []byte) []byte {
	info, ok := ParseTexHeader(tex)
	if !ok || info.Width == 0 || info.Height == 0 || tex[texFlagsByte]&^texMipmaps != 0 {
		return nil
	}
	var fourCC string
	var level func(w, h int) int
	switch info.Format {
	case texDXT1, TexDXT5:
		block := 16
		fourCC = "DXT5"
		if info.Format == texDXT1 {
			block, fourCC = 8, "DXT1"
		}
		level = func(w, h int) int { return max(1, (w+3)/4) * max(1, (h+3)/4) * block }
	case TexBGRA8:
		level = func(w, h int) int { return w * h * 4 }
	default:
		return nil
	}
	var sizes []int
	total := 0
	for w, h := info.Width, info.Height; ; w, h = max(1, w/2), max(1, h/2) {
		sizes = append(sizes, level(w, h))
		total += sizes[len(sizes)-1]
		if !info.Mipmaps || w == 1 && h == 1 {
			break
		}
	}
	body := tex[TexHeaderSize:]
	if total > len(body) {
		return nil
	}

	flags, caps := uint32(ddsCaps|ddsHeight|ddsWidth|ddsPixelFormat), uint32(ddsCapsTexture)
	if len(sizes) > 1 {
		flags |= ddsMipmapCount
		caps |= ddsCapsComplex | ddsCapsMipmap
	}
	out := make([]byte, ddsHeaderSize, ddsHeaderSize+total)
	le := binary.LittleEndian
	copy(out, ddsMagic)
	le.PutUint32(out[4:], ddsHeaderSize-4)
	le.PutUint32(out[12:], uint32(info.Height))
	le.PutUint32(out[16:], uint32(info.Width))
	le.PutUint32(out[20:], uint32(sizes[0]))
	le.PutUint32(out[28:], uint32(len(sizes)))
	le.PutUint32(out[76:], 32)
	if fourCC != "" {
		flags |= ddsLinearSize
		le.PutUint32(out[80:], ddpfFourCC)
		copy(out[84:], fourCC)
	} else {
		flags |= ddsPitch
		le.PutUint32(out[80:], ddpfRGB|ddpfAlphaPixels)
		le.PutUint32(out[88:], 32)
		le.PutUint32(out[92:], 0x00FF0000)
		le.PutUint32(out[96:], 0x0000FF00)
		le.PutUint32(out[100:], 0x000000FF)
		le.PutUint32(out[104:], 0xFF000000)
	}
	le.PutUint32(out[8:], flags)
	le.PutUint32(out[108:], caps)

	end := total
	for _, n := range sizes {
		out = append(out, body[end-n:end]...)
		end -= n
	}
	return out
}

// SmallerTextures calls yield with the texture data (a DDS, or a TEX that
// TexAsDDS converts) without its largest sizes, one size smaller each call:
// a DDS whose mipmaps start at the next size down, and that size's width and
// height. It stops when yield returns false. It yields nothing for data that
// is not a texture, has one size only, or is in a DDS format it does not read
// (DX10).
func SmallerTextures(data []byte, yield func(dds []byte, width, height int) bool) {
	dds := data
	if len(data) >= 4 && string(data[:4]) == texMagic {
		dds = TexAsDDS(data)
	}
	if len(dds) < ddsHeaderSize || string(dds[:4]) != ddsMagic {
		return
	}
	le := binary.LittleEndian
	h, w, mips := uint64(le.Uint32(dds[12:])), uint64(le.Uint32(dds[16:])), le.Uint32(dds[28:])
	fourCC := string(dds[84:88])
	compressed := le.Uint32(dds[80:])&ddpfFourCC != 0
	bitCount := uint64(le.Uint32(dds[88:]))
	block, known := ddsBlockBytes[fourCC]
	if fourCC == "DX10" || compressed && !known || !compressed && bitCount == 0 {
		return
	}
	if !compressed {
		block = 0
	}
	header := append([]byte(nil), dds[:ddsHeaderSize]...)
	body := dds[ddsHeaderSize:]
	for mips > 1 && w > 1 && h > 1 {
		top := ddsLevelSize(block, bitCount, w, h)
		if top > uint64(len(body)) {
			return
		}
		body = body[top:]
		w, h, mips = w/2, h/2, mips-1
		le.PutUint32(header[12:], uint32(h))
		le.PutUint32(header[16:], uint32(w))
		pitch := w * bitCount / 8
		if compressed {
			pitch = ddsLevelSize(block, bitCount, w, h)
		}
		le.PutUint32(header[20:], uint32(pitch))
		le.PutUint32(header[28:], mips)
		if mips == 1 {
			le.PutUint32(header[8:], le.Uint32(header[8:])&^ddsMipmapCount)
		}
		out := make([]byte, 0, ddsHeaderSize+len(body))
		if !yield(append(append(out, header...), body...), int(w), int(h)) {
			return
		}
	}
}

func ddsLevelSize(block, bitCount, w, h uint64) uint64 {
	if block != 0 {
		return saturatingMul(max(1, (w+3)/4)*max(1, (h+3)/4), block)
	}
	return saturatingMul(w*h, bitCount) / 8
}

func saturatingMul(a, b uint64) uint64 {
	hi, lo := bits.Mul64(a, b)
	if hi != 0 {
		return math.MaxUint64
	}
	return lo
}
