package propbin

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"sort"
	"strconv"
	"testing"
)

type liveCase struct {
	Op     string          `json:"op"`
	Args   json.RawMessage `json:"args"`
	Expect map[string]any  `json:"expect"`
}

type liveArgs struct {
	Bin     string            `json:"bin"`
	Texts   map[string]string `json:"texts"`
	Files   map[string]string `json:"files"`
	Targets [][]int           `json:"targets"`
	Len     int               `json:"len"`
	Index   int               `json:"index"`
}

func hexSHA(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func taggedSHA(outs [][]byte) string {
	h := sha256.New()
	for _, out := range outs {
		if out == nil {
			h.Write([]byte("N"))
			continue
		}
		h.Write(binary.LittleEndian.AppendUint32([]byte("Y"), uint32(len(out))))
		h.Write(out)
	}
	return hex.EncodeToString(h.Sum(nil))
}

func TestLiveMatchesRose(t *testing.T) {
	if os.Getenv("AME_LIVE_WADALIGN") != "1" {
		t.Skip("set AME_LIVE_WADALIGN=1, WADALIGN_REF_PYTHON and WADALIGN_REF_ROSE to compare with Rose on real BINs " +
			"(minutes: use -timeout 30m; WADALIGN_REF_CASES replays an earlier output folder)")
	}
	dir := os.Getenv("WADALIGN_REF_CASES")
	if dir == "" {
		python, rose := os.Getenv("WADALIGN_REF_PYTHON"), os.Getenv("WADALIGN_REF_ROSE")
		if python == "" || rose == "" {
			t.Fatal("WADALIGN_REF_PYTHON and WADALIGN_REF_ROSE must be set")
		}
		game := os.Getenv("WADALIGN_GAME_DIR")
		if game == "" {
			game = `C:\Riot Games\League of Legends\Game\DATA\FINAL`
		}
		skins := os.Getenv("WADALIGN_SKINS_DIR")
		if skins == "" {
			skins = filepath.Join(os.Getenv("LOCALAPPDATA"), "ame", "skins")
		}
		dir = t.TempDir()
		cmd := exec.Command(python, "-I", filepath.Join("..", "..", "..", "tools", "wadalign-ref", "propbin_ref.py"), rose, dir, game, skins)
		cmd.Stderr = os.Stderr
		summary, err := cmd.Output()
		if err != nil {
			t.Fatalf("reference script: %v", err)
		}
		t.Logf("reference: %s", summary)
	}

	raw, err := os.ReadFile(filepath.Join(dir, "cases.json"))
	if err != nil {
		t.Fatal(err)
	}
	var cases []liveCase
	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatal(err)
	}
	bins := map[string][]byte{}
	read := func(name string) []byte {
		if data, ok := bins[name]; ok {
			return data
		}
		data, err := os.ReadFile(filepath.Join(dir, "bins", name))
		if err != nil {
			t.Fatal(err)
		}
		bins[name] = data
		return data
	}

	passed, failed := map[string]int{}, map[string]int{}
	roundtrips := map[string]bool{}
	for n, c := range cases {
		var a liveArgs
		if err := json.Unmarshal(c.Args, &a); err != nil {
			t.Fatal(err)
		}
		got, err := runLiveCase(c.Op, a, read)
		ok := false
		if _, wantErr := c.Expect["error"]; wantErr {
			ok = err != nil
		} else if err == nil {
			ok = reflect.DeepEqual(jsonRoundTrip(t, got), c.Expect)
		}
		key := c.Op
		if _, wantErr := c.Expect["error"]; wantErr {
			key += " (error)"
		}
		if ok {
			passed[key]++
			if c.Op == "roundtrip" {
				roundtrips[a.Bin] = true
			}
			continue
		}
		failed[key]++
		args := string(c.Args)
		if len(args) > 300 {
			args = args[:300] + "..."
		}
		t.Errorf("case %d %s %s:\n got %v (err %v)\nwant %v", n, c.Op, args, got, err, c.Expect)
	}
	var keys []string
	for k := range passed {
		keys = append(keys, k)
	}
	for k := range failed {
		if passed[k] == 0 {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	for _, k := range keys {
		t.Logf("%-22s %4d match, %d differ", k, passed[k], failed[k])
	}
	t.Logf("%d real BINs parsed and written back identically to Rose", len(roundtrips))
}

func jsonRoundTrip(t *testing.T, v any) map[string]any {
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func runLiveCase(op string, a liveArgs, read func(string) []byte) (map[string]any, error) {
	switch op {
	case "roundtrip":
		p, err := Parse(read(a.Bin))
		if err != nil {
			return nil, err
		}
		return map[string]any{"sha": hexSHA(p.Bytes())}, nil
	case "tree":
		p, err := Parse(read(a.Bin))
		if err != nil {
			return nil, err
		}
		outs, failed := make([][]byte, len(p.Objects)), []int{}
		for i, blob := range p.Objects {
			obj, err := DecodeObject(p.Classes[i], blob)
			if err == nil {
				outs[i], err = EncodeObject(obj)
			}
			if err != nil {
				outs[i] = nil
				failed = append(failed, i)
			}
		}
		return map[string]any{"sha": taggedSHA(outs), "failed": failed}, nil
	case "rewrite":
		p, err := Parse(read(a.Bin))
		if err != nil {
			return nil, err
		}
		texts := map[string][]byte{}
		for k, v := range a.Texts {
			texts[string(latin1Bytes(k))] = latin1Bytes(v)
		}
		files := map[uint64]uint64{}
		for k, v := range a.Files {
			from, err1 := strconv.ParseUint(k, 10, 64)
			to, err2 := strconv.ParseUint(v, 10, 64)
			if err1 != nil || err2 != nil {
				return nil, fmt.Errorf("bad file hash %s -> %s", k, v)
			}
			files[from] = to
		}
		outs := make([][]byte, len(p.Objects))
		none, changed := 0, 0
		for i, blob := range p.Objects {
			var targets []int
			if a.Targets != nil {
				targets = a.Targets[i]
			}
			outs[i] = RewritePaths(blob, texts, files, targets)
			if outs[i] == nil {
				none++
			} else if string(outs[i]) != string(blob) {
				changed++
			}
		}
		return map[string]any{"sha": taggedSHA(outs), "none": none, "changed": changed}, nil
	case "dummy":
		p, err := Parse(read(a.Bin))
		if err != nil {
			return nil, err
		}
		if err := p.AppendDummy(a.Len, a.Index); err != nil {
			return nil, err
		}
		return map[string]any{"sha": hexSHA(p.Bytes())}, nil
	case "cost":
		return map[string]any{"value": DummyEntryCost(a.Len)}, nil
	}
	return nil, fmt.Errorf("unknown op %q", op)
}

func latin1Bytes(s string) []byte {
	var out []byte
	for _, r := range s {
		out = append(out, byte(r))
	}
	return out
}
