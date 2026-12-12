// Package zstd binds the reference zstd library (1.5.7, the version WadAlign's
// Python builds use), so that frames compress to exactly the bytes a Rose
// build writes.
package zstd

/*
#cgo CFLAGS: -O2 -DZSTD_DISABLE_ASM=1
#define ZSTD_STATIC_LINKING_ONLY
#include <stdlib.h>
#include "zstd.h"

static size_t wa_compress(void *dst, size_t cap, const void *src, size_t n, int level, unsigned long long sizeHint) {
	ZSTD_CCtx *cctx = ZSTD_createCCtx();
	if (cctx == NULL) return (size_t)-ZSTD_error_memory_allocation;
	size_t r = 0;
#define WA_SET(p, v) r = ZSTD_CCtx_setParameter(cctx, p, v); if (ZSTD_isError(r)) goto done;
	WA_SET(ZSTD_c_nbWorkers, 0);
	if (sizeHint) {
		ZSTD_compressionParameters cp = ZSTD_getCParams(level, sizeHint, 0);
		WA_SET(ZSTD_c_windowLog, (int)cp.windowLog);
		WA_SET(ZSTD_c_hashLog, (int)cp.hashLog);
		WA_SET(ZSTD_c_chainLog, (int)cp.chainLog);
		WA_SET(ZSTD_c_searchLog, (int)cp.searchLog);
		WA_SET(ZSTD_c_minMatch, (int)cp.minMatch);
		WA_SET(ZSTD_c_targetLength, (int)cp.targetLength);
		WA_SET(ZSTD_c_strategy, (int)cp.strategy);
	} else {
		WA_SET(ZSTD_c_compressionLevel, level);
	}
	WA_SET(ZSTD_c_contentSizeFlag, 1);
	WA_SET(ZSTD_c_checksumFlag, 0);
#undef WA_SET
	r = ZSTD_CCtx_setPledgedSrcSize(cctx, n);
	if (ZSTD_isError(r)) goto done;
	ZSTD_outBuffer out = { dst, cap, 0 };
	ZSTD_inBuffer in = { src, n, 0 };
	do {
		r = ZSTD_compressStream2(cctx, &out, &in, ZSTD_e_end);
		if (ZSTD_isError(r)) goto done;
	} while (r != 0 && out.pos < out.size);
	r = r == 0 ? out.pos : (size_t)-ZSTD_error_dstSize_tooSmall;
done:
	ZSTD_freeCCtx(cctx);
	return r;
}

static size_t wa_decompress(void *dst, size_t cap, const void *src, size_t n) {
	ZSTD_DCtx *dctx = ZSTD_createDCtx();
	if (dctx == NULL) return (size_t)-ZSTD_error_memory_allocation;
	ZSTD_outBuffer out = { dst, cap, 0 };
	ZSTD_inBuffer in = { src, n, 0 };
	size_t r = 0;
	while (in.pos < in.size) {
		size_t inBefore = in.pos, outBefore = out.pos;
		r = ZSTD_decompressStream(dctx, &out, &in);
		if (ZSTD_isError(r)) break;
		if (in.pos == inBefore && out.pos == outBefore) { r = (size_t)-ZSTD_error_dstSize_tooSmall; break; }
	}
	if (!ZSTD_isError(r) && r != 0)
		r = out.pos == out.size ? (size_t)-ZSTD_error_dstSize_tooSmall : (size_t)-ZSTD_error_srcSize_wrong;
	if (!ZSTD_isError(r)) r = out.pos;
	ZSTD_freeDCtx(dctx);
	return r;
}

static size_t wa_decompress_prefix(void *dst, size_t n, const void *src, size_t srcLen) {
	ZSTD_DCtx *dctx = ZSTD_createDCtx();
	if (dctx == NULL) return (size_t)-ZSTD_error_memory_allocation;
	ZSTD_outBuffer out = { dst, n, 0 };
	ZSTD_inBuffer in = { src, srcLen, 0 };
	size_t r = 0;
	while (out.pos < out.size && in.pos < in.size) {
		size_t inBefore = in.pos, outBefore = out.pos;
		r = ZSTD_decompressStream(dctx, &out, &in);
		if (ZSTD_isError(r) || r == 0) break;
		if (in.pos == inBefore && out.pos == outBefore) break;
	}
	if (!ZSTD_isError(r)) r = out.pos;
	ZSTD_freeDCtx(dctx);
	return r;
}

static unsigned long long wa_content_size(const void *src, size_t n) {
	return ZSTD_findDecompressedSize(src, n);
}
*/
import "C"

import (
	"errors"
	"unsafe"
)

func zstdError(code C.size_t) error {
	if C.ZSTD_isError(code) == 0 {
		return nil
	}
	return errors.New("zstd: " + C.GoString(C.ZSTD_getErrorName(code)))
}

// Compress returns data as one zstd frame at level, with its content size
// written and no checksum, as python-zstandard's ZstdCompressor does.
func Compress(data []byte, level int) ([]byte, error) {
	return compress(data, level, 0)
}

// CompressSized is Compress with the compression parameters zstd picks for a
// source of sizeHint bytes (python-zstandard's
// ZstdCompressionParameters.from_level(level, source_size=sizeHint)).
func CompressSized(data []byte, level int, sizeHint uint64) ([]byte, error) {
	if sizeHint == 0 {
		return nil, errors.New("zstd: size hint must be positive")
	}
	return compress(data, level, sizeHint)
}

func compress(data []byte, level int, sizeHint uint64) ([]byte, error) {
	dst := make([]byte, int(C.ZSTD_compressBound(C.size_t(len(data)))))
	n := C.wa_compress(unsafe.Pointer(&dst[0]), C.size_t(len(dst)), bytesPtr(data), C.size_t(len(data)), C.int(level), C.ulonglong(sizeHint))
	if err := zstdError(n); err != nil {
		return nil, err
	}
	return dst[:int(n)], nil
}

// Decompress returns the content of every frame in buf, skipping skippable
// frames.
func Decompress(buf []byte) ([]byte, error) {
	size := uint64(C.wa_content_size(bytesPtr(buf), C.size_t(len(buf))))
	if size == uint64(C.ZSTD_CONTENTSIZE_ERROR) {
		return nil, errors.New("zstd: not a zstd frame")
	}
	known := size != uint64(C.ZSTD_CONTENTSIZE_UNKNOWN)
	if !known {
		size = uint64(4*len(buf) + 1024)
	}
	if size == 0 {
		return []byte{}, nil
	}
	for {
		dst := make([]byte, size)
		n := C.wa_decompress(unsafe.Pointer(&dst[0]), C.size_t(len(dst)), bytesPtr(buf), C.size_t(len(buf)))
		if C.ZSTD_isError(n) != 0 && !known && C.ZSTD_getErrorCode(n) == C.ZSTD_error_dstSize_tooSmall {
			size *= 2
			continue
		}
		if err := zstdError(n); err != nil {
			return nil, err
		}
		return dst[:int(n)], nil
	}
}

// DecompressPrefix returns up to the first n bytes of the first frame in buf,
// decompressing no more than that; nil when buf is not a readable frame.
func DecompressPrefix(buf []byte, n int) []byte {
	if n <= 0 || len(buf) == 0 {
		return nil
	}
	dst := make([]byte, n)
	got := C.wa_decompress_prefix(unsafe.Pointer(&dst[0]), C.size_t(n), bytesPtr(buf), C.size_t(len(buf)))
	if C.ZSTD_isError(got) != 0 {
		return nil
	}
	return dst[:int(got)]
}

func bytesPtr(b []byte) unsafe.Pointer {
	if len(b) == 0 {
		return nil
	}
	return unsafe.Pointer(&b[0])
}
