// Package xxh3fit rewrites 32 bytes of a buffer longer than 240 bytes so that
// its unseeded XXH3_64 equals a chosen value, in closed form.
package xxh3fit

import (
	"encoding/binary"
	"fmt"
	"math/bits"
)

// Construction names where Solve puts the 32 solved bytes.
type Construction string

const (
	// Tail solves two consecutive stripes of the last partial 1024-byte block.
	Tail Construction = "tail"
	// Block solves two consecutive stripes of the last full 1024-byte block and
	// inverts that block's scramble.
	Block Construction = "block"
	// Last32 solves the final 32 bytes of the buffer.
	Last32 Construction = "last32"
)

const (
	prime32_1         = 0x9E3779B1
	prime32_2         = 0x85EBCA77
	prime32_3         = 0xC2B2AE3D
	prime64_1         = 0x9E3779B185EBCA87
	prime64_2         = 0xC2B2AE3D27D4EB4F
	prime64_3         = 0x165667B19E3779F9
	prime64_4         = 0x85EBCA77C2B2AE63
	prime64_5         = 0x27D4EB2F165667C5
	invPrime32_1      = 0xCFA4A56B0E8B2F51
	invAvalanchePrime = 0x08DA8EE41D6DF849
	noWindow          = -2
)

var secret = [192]byte{
	0xB8, 0xFE, 0x6C, 0x39, 0x23, 0xA4, 0x4B, 0xBE, 0x7C, 0x01, 0x81, 0x2C, 0xF7, 0x21, 0xAD, 0x1C,
	0xDE, 0xD4, 0x6D, 0xE9, 0x83, 0x90, 0x97, 0xDB, 0x72, 0x40, 0xA4, 0xA4, 0xB7, 0xB3, 0x67, 0x1F,
	0xCB, 0x79, 0xE6, 0x4E, 0xCC, 0xC0, 0xE5, 0x78, 0x82, 0x5A, 0xD0, 0x7D, 0xCC, 0xFF, 0x72, 0x21,
	0xB8, 0x08, 0x46, 0x74, 0xF7, 0x43, 0x24, 0x8E, 0xE0, 0x35, 0x90, 0xE6, 0x81, 0x3A, 0x26, 0x4C,
	0x3C, 0x28, 0x52, 0xBB, 0x91, 0xC3, 0x00, 0xCB, 0x88, 0xD0, 0x65, 0x8B, 0x1B, 0x53, 0x2E, 0xA3,
	0x71, 0x64, 0x48, 0x97, 0xA2, 0x0D, 0xF9, 0x4E, 0x38, 0x19, 0xEF, 0x46, 0xA9, 0xDE, 0xAC, 0xD8,
	0xA8, 0xFA, 0x76, 0x3F, 0xE3, 0x9C, 0x34, 0x3F, 0xF9, 0xDC, 0xBB, 0xC7, 0xC7, 0x0B, 0x4F, 0x1D,
	0x8A, 0x51, 0xE0, 0x4B, 0xCD, 0xB4, 0x59, 0x31, 0xC8, 0x9F, 0x7E, 0xC9, 0xD9, 0x78, 0x73, 0x64,
	0xEA, 0xC5, 0xAC, 0x83, 0x34, 0xD3, 0xEB, 0xC3, 0xC5, 0x81, 0xA0, 0xFF, 0xFA, 0x13, 0x63, 0xEB,
	0x17, 0x0D, 0xDD, 0x51, 0xB7, 0xF0, 0xDA, 0x49, 0xD3, 0x16, 0x55, 0x26, 0x29, 0xD4, 0x68, 0x9E,
	0x2B, 0x16, 0xBE, 0x58, 0x7D, 0x47, 0xA1, 0xFC, 0x8F, 0xF8, 0xB8, 0xD1, 0x7A, 0xD0, 0x31, 0xCE,
	0x45, 0xCB, 0x3A, 0x8F, 0x95, 0x16, 0x04, 0x28, 0xAF, 0xD7, 0xFB, 0xCA, 0xBB, 0x4B, 0x40, 0x7E,
}

var accInit = [8]uint64{prime32_3, prime64_1, prime64_2, prime64_3, prime64_4, prime32_2, prime64_5, prime32_1}

func u64(b []byte, off int) uint64 {
	return binary.LittleEndian.Uint64(b[off:])
}

func key(off int) uint64 {
	return u64(secret[:], off)
}

func accumulate512(acc *[8]uint64, data []byte, secOff, from, to int) {
	for i := from; i < to; i++ {
		dv := u64(data, i*8)
		dk := dv ^ key(secOff+i*8)
		acc[i^1] += dv
		acc[i] += (dk & 0xFFFFFFFF) * (dk >> 32)
	}
}

func addStripes(acc *[8]uint64, buf []byte, start, n, window int) {
	for s := 0; s < n; s++ {
		from := 0
		if s == window || s == window+1 {
			from = 2
		}
		accumulate512(acc, buf[start+s*64:], s*8, from, 8)
	}
}

func addLastStripe(acc *[8]uint64, buf []byte) {
	accumulate512(acc, buf[len(buf)-64:], 121, 0, 8)
}

func scrambleLane(x, sk uint64) uint64 {
	x ^= x >> 47
	return (x ^ sk) * prime32_1
}

func invScrambleLane(x, sk uint64) uint64 {
	x = x*invPrime32_1 ^ sk
	return x ^ x>>47
}

func scramble(acc *[8]uint64) {
	for i := range acc {
		acc[i] = scrambleLane(acc[i], key(128+i*8))
	}
}

func blockSums(buf []byte, block int) [8]uint64 {
	var sums [8]uint64
	addStripes(&sums, buf, block*1024, 16, noWindow)
	return sums
}

func addBlocks(acc *[8]uint64, buf []byte, first, last int) {
	for b := first; b < last; b++ {
		sums := blockSums(buf, b)
		for i := range acc {
			acc[i] += sums[i]
		}
		scramble(acc)
	}
}

func mulFold64(a, b uint64) uint64 {
	hi, lo := bits.Mul64(a, b)
	return lo ^ hi
}

func invAvalanche(out uint64) uint64 {
	h := (out ^ out>>32) * invAvalanchePrime
	return h ^ h>>37
}

func wantAcc01(target uint64, totalLen int, acc *[8]uint64) (uint64, uint64) {
	mix := uint64(totalLen) * prime64_1
	for i := 1; i < 4; i++ {
		mix += mulFold64(acc[2*i]^key(11+i*16), acc[2*i+1]^key(19+i*16))
	}
	return (invAvalanche(target) - mix) ^ key(11), 1 ^ key(19)
}

func writeWindow(buf []byte, start, s0 int, delta0, delta1 uint64) {
	k0a, k1a := key(8*s0), key(8*s0+8)
	k0b, k1b := key(8*s0+8), key(8*s0+16)

	t0 := delta0 - k1a&0xFFFFFFFF - k1b&^0xFFFFFFFF
	t1 := delta1 - k0a&0xFFFFFFFF - k0b&^0xFFFFFFFF

	a := buf[start+s0*64:]
	b := buf[start+(s0+1)*64:]
	binary.LittleEndian.PutUint64(a, t1&^0xFFFFFFFF|k0a&0xFFFFFFFF)
	binary.LittleEndian.PutUint64(a[8:], t0&^0xFFFFFFFF|k1a&0xFFFFFFFF)
	binary.LittleEndian.PutUint64(b, k0b&^0xFFFFFFFF|t1&0xFFFFFFFF)
	binary.LittleEndian.PutUint64(b[8:], k1b&^0xFFFFFFFF|t0&0xFFFFFFFF)
}

func layout(totalLen int) (nbBlocks, lastStart, nbStripes int) {
	nbBlocks = (totalLen - 1) / 1024
	lastStart = nbBlocks * 1024
	return nbBlocks, lastStart, (totalLen - 1 - lastStart) / 64
}

func tailWindow(totalLen, prefixLen int) (int, bool) {
	_, lastStart, nbStripes := layout(totalLen)
	s0 := max(0, (prefixLen-lastStart+63)/64)
	if s0+1 >= nbStripes || lastStart+(s0+1)*64+16 > totalLen-64 {
		return 0, false
	}
	return s0, true
}

func blockWindow(totalLen, prefixLen int) (int, bool) {
	nbBlocks, _, _ := layout(totalLen)
	if nbBlocks < 1 {
		return 0, false
	}
	base := (nbBlocks - 1) * 1024
	s0 := 0
	for base+s0*64 < prefixLen {
		s0 += 2
	}
	return s0, s0+1 < 16 && base+(s0+1)*64+16 <= totalLen-64
}

func last32Fits(totalLen, prefixLen int) bool {
	return (totalLen-1)%64 >= 31 && prefixLen <= totalLen-32
}

// TailFits reports whether the Tail construction can place its window after a
// prefixLen-byte prefix in a totalLen-byte buffer.
func TailFits(totalLen, prefixLen int) bool {
	_, ok := tailWindow(totalLen, prefixLen)
	return ok
}

// Choose returns the construction Solve uses for a prefixLen-byte prefix in a
// totalLen-byte buffer, or "" when none fits.
func Choose(prefixLen, totalLen int) Construction {
	if totalLen <= 240 {
		return ""
	}
	if TailFits(totalLen, prefixLen) {
		return Tail
	}
	if _, ok := blockWindow(totalLen, prefixLen); ok {
		return Block
	}
	if last32Fits(totalLen, prefixLen) {
		return Last32
	}
	return ""
}

// Solve returns prefix followed by filler, with 32 bytes of the filler
// rewritten so that the XXH3_64 of the result is target. It fails when Choose
// finds no construction for that prefix and total length.
func Solve(prefix, filler []byte, target uint64) ([]byte, error) {
	buf := append(append(make([]byte, 0, len(prefix)+len(filler)), prefix...), filler...)
	totalLen := len(buf)
	nbBlocks, lastStart, _ := layout(totalLen)
	switch Choose(len(prefix), totalLen) {
	case Tail:
		s0, _ := tailWindow(totalLen, len(prefix))
		solveTail(buf, target, s0)
	case Block:
		s0, _ := blockWindow(totalLen, len(prefix))
		solveInBlock(buf, target, nbBlocks-1, s0)
	case Last32:
		solveLast32(buf, target)
	default:
		return nil, fmt.Errorf("no closed-form window fits a %d-byte chunk with a %d-byte prefix (tail %d bytes, %d full blocks)",
			totalLen, len(prefix), totalLen-lastStart, nbBlocks)
	}
	return buf, nil
}

// SolveAtBlock returns a copy of buf with the first 16 bytes of stripes 0 and 1
// of the full 1024-byte block number block rewritten so that the XXH3_64 of
// the result is target. It fails when block is not a full block that precedes
// the last partial one.
func SolveAtBlock(buf []byte, target uint64, block int) ([]byte, error) {
	nbBlocks, _, _ := layout(len(buf))
	if block < 0 || block >= nbBlocks {
		return nil, fmt.Errorf("block %d out of range (%d full blocks)", block, nbBlocks)
	}
	out := append([]byte(nil), buf...)
	solveInBlock(out, target, block, 0)
	return out, nil
}

func solveTail(buf []byte, target uint64, s0 int) {
	nbBlocks, lastStart, nbStripes := layout(len(buf))
	acc := accInit
	addBlocks(&acc, buf, 0, nbBlocks)
	addStripes(&acc, buf, lastStart, nbStripes, s0)
	addLastStripe(&acc, buf)
	want0, want1 := wantAcc01(target, len(buf), &acc)
	writeWindow(buf, lastStart, s0, want0-acc[0], want1-acc[1])
}

func solveInBlock(buf []byte, target uint64, block, s0 int) {
	nbBlocks, lastStart, nbStripes := layout(len(buf))
	acc := accInit
	addBlocks(&acc, buf, 0, block)
	addStripes(&acc, buf, block*1024, 16, s0)
	pre := acc
	scramble(&acc)

	var later [][2]uint64
	for b := block + 1; b < nbBlocks; b++ {
		sums := blockSums(buf, b)
		for i := range acc {
			acc[i] += sums[i]
		}
		later = append(later, [2]uint64{sums[0], sums[1]})
		scramble(&acc)
	}

	var tail [8]uint64
	addStripes(&tail, buf, lastStart, nbStripes, noWindow)
	addLastStripe(&tail, buf)
	for i := range acc {
		acc[i] += tail[i]
	}

	want0, want1 := wantAcc01(target, len(buf), &acc)
	w0, w1 := want0-tail[0], want1-tail[1]
	sk0, sk1 := key(128), key(136)
	for i := len(later) - 1; i >= 0; i-- {
		w0 = invScrambleLane(w0, sk0) - later[i][0]
		w1 = invScrambleLane(w1, sk1) - later[i][1]
	}
	w0 = invScrambleLane(w0, sk0)
	w1 = invScrambleLane(w1, sk1)
	writeWindow(buf, block*1024, s0, w0-pre[0], w1-pre[1])
}

func solveLast32(buf []byte, target uint64) {
	totalLen := len(buf)
	nbBlocks, lastStart, nbStripes := layout(totalLen)
	acc := accInit
	addBlocks(&acc, buf, 0, nbBlocks)
	addStripes(&acc, buf, lastStart, nbStripes, noWindow)
	off := totalLen - 64
	accumulate512(&acc, buf[off:], 121, 0, 4)

	k := func(i int) uint64 { return key(11 + i*8) }
	headMix := mulFold64(acc[0]^k(0), acc[1]^k(1)) + mulFold64(acc[2]^k(2), acc[3]^k(3))
	want4567 := invAvalanche(target) - uint64(totalLen)*prime64_1 - headMix

	sk4, sk5, sk6, sk7 := key(121+32), key(121+40), key(121+48), key(121+56)
	dv4 := (1 ^ k(5)) - acc[5]
	dv6 := (1<<32 ^ k(7)) - acc[7]

	d4 := dv4 ^ sk4
	d6 := dv6 ^ sk6
	sk5Lo := sk5 & 0xFFFFFFFF
	sk7Lo := sk7 & 0xFFFFFFFF
	acc4 := acc[4] + sk5Lo + (d4&0xFFFFFFFF)*(d4>>32)
	acc6 := acc[6] + sk7Lo + (d6&0xFFFFFFFF)*(d6>>32)

	x6Lo := (acc6 ^ k(6)) & 0xFFFFFFFF
	m45Lo := (acc4 ^ k(4)) & 0xFFFFFFFF
	wantM67Lo := (want4567 - m45Lo) & 0xFFFFFFFF
	dv7Hi := ((wantM67Lo ^ k(6)>>32) - acc6>>32) & 0xFFFFFFFF
	mix67 := x6Lo<<32 | wantM67Lo

	wantAcc4 := (want4567 - mix67) ^ k(4)
	dv5Hi := (wantAcc4>>32 - acc4>>32) & 0xFFFFFFFF

	binary.LittleEndian.PutUint64(buf[off+32:], dv4)
	binary.LittleEndian.PutUint64(buf[off+40:], dv5Hi<<32|sk5Lo)
	binary.LittleEndian.PutUint64(buf[off+48:], dv6)
	binary.LittleEndian.PutUint64(buf[off+56:], dv7Hi<<32|sk7Lo)
}
