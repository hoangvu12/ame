package wadalign

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
)

type refSlot struct {
	Off    uint32 `json:"off"`
	CSZ    uint32 `json:"csz"`
	SHA256 string `json:"sha256"`
}

type refWad struct {
	Game      string    `json:"game"`
	TOCSHA256 string    `json:"toc_sha256"`
	Slots     []refSlot `json:"slots"`
}

type refBuild struct {
	Skins []string `json:"skins"`
	Wads  []refWad `json:"wads"`
	Error string   `json:"error"`
}

func liveFinalDir() string {
	if dir := os.Getenv("WADALIGN_FINAL"); dir != "" {
		return dir
	}
	return `C:\Riot Games\League of Legends\Game\DATA\FINAL`
}

func livePackages(t *testing.T) []string {
	if list := os.Getenv("WADALIGN_PACKAGES"); list != "" {
		return filepath.SplitList(list)
	}
	var all []string
	filepath.WalkDir(filepath.Join(os.Getenv("LOCALAPPDATA"), "ame", "skins"), func(path string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() && strings.HasPrefix(d.Name(), "leagueskins-") {
			all = append(all, path)
		}
		return nil
	})
	sort.Strings(all)
	n, _ := strconv.Atoi(os.Getenv("WADALIGN_SAMPLE"))
	if n <= 0 {
		n = 12
	}
	var picked []string
	for i := 0; i < len(all) && len(picked) < n; i += max(1, len(all)/n) {
		picked = append(picked, all[i])
	}
	if len(picked) == 0 {
		t.Skip("no cached skin packages")
	}
	return picked
}

func TestBuildMatchesRose(t *testing.T) {
	if os.Getenv("AME_LIVE_WADALIGN") != "1" {
		t.Skip("set AME_LIVE_WADALIGN=1 to compare builds with Rose's WadAlign")
	}
	python, rose := os.Getenv("WADALIGN_REF_PYTHON"), os.Getenv("WADALIGN_REF_ROSE")
	if python == "" || rose == "" {
		t.Fatal("WADALIGN_REF_PYTHON and WADALIGN_REF_ROSE must be set")
	}
	Logf = t.Logf
	finalDir, mapID := liveFinalDir(), 11
	packages := livePackages(t)
	script, err := filepath.Abs(filepath.Join("..", "..", "tools", "wadalign-ref", "build_ref.py"))
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(python, "-I", script, rose, finalDir, strconv.Itoa(mapID))
	cmd.Stdin = strings.NewReader(strings.Join(packages, "\n"))
	out, err := cmd.Output()
	if exit, ok := err.(*exec.ExitError); ok {
		t.Fatalf("reference build: %v\n%s", err, exit.Stderr)
	}
	if err != nil {
		t.Fatalf("reference build: %v", err)
	}
	var want []refBuild
	if err := json.Unmarshal(out, &want); err != nil {
		t.Fatal(err)
	}
	var sets [][]string
	for _, p := range packages {
		sets = append(sets, []string{p})
	}
	if len(packages) > 1 {
		sets = append(sets, packages)
	}
	placed := 0
	for i, set := range sets {
		got := goBuild(t, finalDir, mapID, set)
		label := filepath.Base(set[0])
		if len(set) > 1 {
			label = "all together"
		} else if len(got.Skins) == 1 {
			placed++
		}
		compareBuild(t, label, want[i], got)
	}
	t.Logf("%d of %d packages placed", placed, len(packages))
}

func goBuild(t *testing.T, finalDir string, mapID int, packages []string) refBuild {
	b, err := NewBuilder(finalDir, mapID, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range packages {
		b.Add(p)
	}
	out := refBuild{Skins: b.Skins()}
	if len(out.Skins) == 0 {
		return out
	}
	patch, err := b.Patch()
	if err != nil {
		out.Error = err.Error()
		return out
	}
	champions := map[string]bool{}
	for _, w := range patch.Wads {
		if strings.Contains(strings.ToLower(w.Game), `\champions\`) {
			for _, s := range w.Slots {
				champions[string(s.Data)] = true
			}
		}
	}
	for _, w := range patch.Wads {
		row := refWad{Game: w.Game, TOCSHA256: w.TOCSHA256}
		mapWad := strings.Contains(strings.ToLower(w.Game), `\maps\`)
		for _, s := range w.Slots {
			if mapWad && champions[string(s.Data)] {
				continue
			}
			sum := sha256.Sum256(s.Data)
			row.Slots = append(row.Slots, refSlot{s.Off, s.CSZ, hex.EncodeToString(sum[:])})
		}
		if len(row.Slots) > 0 {
			out.Wads = append(out.Wads, row)
		}
	}
	return out
}

func compareBuild(t *testing.T, label string, want, got refBuild) {
	t.Helper()
	if strings.Contains(want.Error, "two chunks overlap") {
		t.Logf("%s: not compared: Rose cannot build it (%s)", label, want.Error)
		return
	}
	if strings.Join(want.Skins, ",") != strings.Join(got.Skins, ",") {
		t.Errorf("%s: placed %v, Rose placed %v", label, got.Skins, want.Skins)
		return
	}
	if (want.Error == "") != (got.Error == "") {
		t.Errorf("%s: build error %q, Rose's %q", label, got.Error, want.Error)
		return
	}
	if len(want.Wads) != len(got.Wads) {
		t.Errorf("%s: %d WADs written, Rose wrote %d", label, len(got.Wads), len(want.Wads))
		return
	}
	for i := range want.Wads {
		w, g := want.Wads[i], got.Wads[i]
		if !strings.EqualFold(filepath.Clean(w.Game), filepath.Clean(g.Game)) || w.TOCSHA256 != g.TOCSHA256 {
			t.Errorf("%s: WAD %d is %s, Rose's is %s", label, i, g.Game, w.Game)
			continue
		}
		if len(w.Slots) != len(g.Slots) {
			t.Errorf("%s: %s: %d slots, Rose wrote %d", label, filepath.Base(w.Game), len(g.Slots), len(w.Slots))
			continue
		}
		for j := range w.Slots {
			if w.Slots[j] != g.Slots[j] {
				t.Errorf("%s: %s slot %d: %+v, Rose wrote %+v", label, filepath.Base(w.Game), j, g.Slots[j], w.Slots[j])
			}
		}
	}
}
