package skin

import (
	"encoding/json"
	"os"
	"path/filepath"
	"time"

	"github.com/hoangvu12/ame/internal/config"
	"github.com/hoangvu12/ame/internal/display"
)

const cacheMetadataFile = "cache.json"

// cacheMetadata is the per-skin cache record. Only CDN and LeagueSkins
// packages are tracked; records of locally generated packages from older
// versions are never used.
type cacheMetadata struct {
	Remote      *remoteMetadata      `json:"remote,omitempty"`
	LeagueSkins *leagueSkinsMetadata `json:"leagueSkins,omitempty"`
	Source      string               `json:"source"`
	CheckedAt   time.Time            `json:"checkedAt"`
}

func skinDir(championID, skinID string) string {
	return filepath.Join(config.SkinsDir, championID, skinID)
}

func skinCacheMetadataPath(championID, skinID string) string {
	return filepath.Join(skinDir(championID, skinID), cacheMetadataFile)
}

func logSkin(msg string) {
	display.Log("Skin: " + msg)
}

func readCacheMetadata(championID, skinID string) (*cacheMetadata, error) {
	data, err := os.ReadFile(skinCacheMetadataPath(championID, skinID))
	if err != nil {
		return nil, err
	}

	var meta cacheMetadata
	if err := json.Unmarshal(data, &meta); err != nil {
		return nil, err
	}
	return &meta, nil
}
