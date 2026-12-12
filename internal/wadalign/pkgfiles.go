package wadalign

import (
	"archive/zip"
	"io"
	"io/fs"
	"os"
	"path/filepath"
)

type pkgFile struct {
	name string
	read func() ([]byte, error)
}

func pkgFiles(path string) ([]pkgFile, func(), error) {
	st, err := os.Stat(path)
	if err != nil {
		return nil, nil, err
	}
	if !st.IsDir() {
		zr, err := zip.OpenReader(path)
		if err != nil {
			return nil, nil, err
		}
		files := make([]pkgFile, 0, len(zr.File))
		for _, f := range zr.File {
			files = append(files, pkgFile{f.Name, func() ([]byte, error) {
				rc, err := f.Open()
				if err != nil {
					return nil, err
				}
				defer rc.Close()
				return io.ReadAll(rc)
			}})
		}
		return files, func() { zr.Close() }, nil
	}
	var files []pkgFile
	err = filepath.WalkDir(path, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		rel, err := filepath.Rel(path, p)
		if err != nil {
			return err
		}
		files = append(files, pkgFile{filepath.ToSlash(rel), func() ([]byte, error) { return os.ReadFile(p) }})
		return nil
	})
	if err != nil {
		return nil, nil, err
	}
	return files, func() {}, nil
}
