package skin

import (
	"archive/zip"
	"fmt"
	"github.com/hoangvu12/ame/internal/zipname"
	"io"
	"strconv"
	"strings"
)

func validatePackage(path string) error {
	z, err := zip.OpenReader(path)
	if err != nil {
		return err
	}
	defer z.Close()
	meta, wad := false, false
	for _, f := range z.File {
		name := strings.ReplaceAll(f.Name, `\`, "/")
		if zipname.Unsafe(f.Name) {
			return fmt.Errorf("unsafe package path")
		}
		if name == "META/info.json" {
			meta = true
		}
		if strings.HasPrefix(name, "WAD/") && f.UncompressedSize64 > 16 {
			wad = true
		}
		r, err := f.Open()
		if err != nil {
			return err
		}
		_, err = io.Copy(io.Discard, r)
		r.Close()
		if err != nil {
			return err
		}
	}
	if !meta || !wad {
		return fmt.Errorf("package missing metadata or WAD")
	}
	return nil
}

// ArtifactKey adds the cached package's content digest, so a catalog revision
// invalidates overlays built from the previous package.
func ArtifactKey(skinID string) string {
	id, err := strconv.Atoi(skinID)
	if err != nil || id < 1000 {
		return skinID
	}
	champion := strconv.Itoa(id / 1000)
	m, err := readCacheMetadata(champion, skinID)
	if err != nil {
		return skinID
	}
	if m.Source == "remote" && m.Remote != nil && len(m.Remote.Digest) >= 12 {
		// The remote artifact identity is its content digest; a catalog
		// revision with new bytes must invalidate cached overlays.
		return skinID + "@" + m.Remote.Digest[:12]
	}
	if m.Source == "leagueskins" && m.LeagueSkins != nil && len(m.LeagueSkins.Digest) >= 12 {
		return skinID + "@" + m.LeagueSkins.Digest[:12]
	}
	return skinID
}

// OverlayKey keeps the existing selection key format and only adds provenance.
func OverlayKey(selection string) string {
	parts := strings.SplitN(selection, ";", 2)
	ids := strings.Split(parts[0], ",")
	for i, id := range ids {
		ids[i] = ArtifactKey(id)
	}
	parts[0] = strings.Join(ids, ",")
	return strings.Join(parts, ";")
}
