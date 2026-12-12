package wadalign

import (
	"os"
	"syscall"
)

func fileTimes(st os.FileInfo) [2]int64 {
	if d, ok := st.Sys().(*syscall.Win32FileAttributeData); ok {
		return [2]int64{d.LastAccessTime.Nanoseconds(), d.LastWriteTime.Nanoseconds()}
	}
	return [2]int64{st.ModTime().UnixNano(), st.ModTime().UnixNano()}
}
