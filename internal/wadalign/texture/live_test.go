package texture

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

type liveTexture struct {
	File, Source, Info, DDS, BGRADXT5, Smaller string
	Off, Width, Height, Format                 int
	Decode, Encode                             string
}

func TestLiveTexturesMatchRose(t *testing.T) {
	if os.Getenv("AME_LIVE_WADALIGN") != "1" {
		t.Skip("set AME_LIVE_WADALIGN=1 to compare real textures with Rose")
	}
	python, rose := os.Getenv("WADALIGN_REF_PYTHON"), os.Getenv("WADALIGN_REF_ROSE")
	if python == "" || rose == "" {
		t.Fatal("set WADALIGN_REF_PYTHON and WADALIGN_REF_ROSE")
	}
	gameDir := os.Getenv("AME_LIVE_GAME_DIR")
	if gameDir == "" {
		gameDir = `C:\Riot Games\League of Legends\Game`
	}
	skins := filepath.Join(os.Getenv("LOCALAPPDATA"), "ame", "skins")

	dir := t.TempDir()
	script, err := filepath.Abs(filepath.Join("..", "..", "..", "tools", "wadalign-ref", "texture_vectors.py"))
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(python, "-I", script, rose, "live", dir, filepath.Join(gameDir, "DATA", "FINAL"), skins)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	t.Logf("reference: %s", out)
	raw, err := os.ReadFile(filepath.Join(dir, "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	var manifest []liveTexture
	if err := json.Unmarshal(raw, &manifest); err != nil {
		t.Fatal(err)
	}

	matched, counts := 0, map[string]int{}
	for _, m := range manifest {
		data, err := os.ReadFile(filepath.Join(dir, m.File))
		if err != nil {
			t.Fatal(err)
		}
		info := ""
		if h, ok := ParseTexHeader(data); ok {
			mipmaps := 0
			if h.Mipmaps {
				mipmaps = 1
			}
			info = fmt.Sprintf("%dx%d|%d|%d", h.Width, h.Height, h.Format, mipmaps)
		}
		checks := map[string][2]string{
			"info":     {info, m.Info},
			"dds":      {hexSHA(TexAsDDS(data)), m.DDS},
			"bgraDXT5": {hexSHA(BGRATexAsDXT5(data, nil)), m.BGRADXT5},
			"smaller":  {smallerSteps(data), m.Smaller},
		}
		if m.Width != 0 {
			top := data[m.Off:]
			if m.Format == TexDXT5 {
				decoded := DecodeDXT5(top, m.Width, m.Height)
				checks["decode"] = [2]string{hexSHA(decoded), m.Decode}
				checks["encode"] = [2]string{hexSHA(EncodeDXT5(decoded, m.Width, m.Height)), m.Encode}
			} else {
				checks["encode"] = [2]string{hexSHA(EncodeDXT5(top, m.Width, m.Height)), m.Encode}
			}
		}
		ok := true
		for name, c := range checks {
			if c[0] != c[1] {
				ok = false
				t.Errorf("%s (%s) %s: got %q, want %q", m.File, m.Source, name, c[0], c[1])
			}
			if c[1] != "" {
				counts[name]++
			}
		}
		if ok {
			matched++
		}
	}
	t.Logf("%d of %d real textures match Rose byte for byte; outputs compared (non-empty): %v", matched, len(manifest), counts)
	if len(manifest) == 0 {
		t.Fatal("no real textures found")
	}
}
