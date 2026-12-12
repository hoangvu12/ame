package wadalign

import (
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

var hashNameRe = regexp.MustCompile(`(?i)^[0-9a-f]{16}$`)

type modEntry struct {
	wad  string
	ph   uint64
	data []byte
}

type modFiles struct {
	order []slotKey
	files map[slotKey]modEntry
}

func (m *modFiles) set(f modEntry) {
	k := slotKey{strings.ToLower(f.wad), f.ph}
	if _, ok := m.files[k]; !ok {
		m.order = append(m.order, k)
	}
	m.files[k] = f
}

func (m *modFiles) list() []modEntry {
	out := make([]modEntry, 0, len(m.order))
	for _, k := range m.order {
		out = append(out, m.files[k])
	}
	return out
}

func folderFileHash(inner string) uint64 {
	stem := inner
	if base := inner[strings.LastIndex(inner, "/")+1:]; strings.Contains(base, ".") {
		stem = inner[:strings.LastIndex(inner, ".")]
	}
	if !strings.Contains(inner, "/") && hashNameRe.MatchString(stem) {
		h, _ := strconv.ParseUint(stem, 16, 64)
		return h
	}
	return pathHash(inner)
}

type wadFolder struct {
	name  string
	order []uint64
	files map[uint64][]byte
}

// readModFiles reads every layer's game files of a mod: its base layer (the
// WADs in WAD/ or at its root), then each WAD_<layer>/ in layer order; a later
// layer's file replaces an earlier one's at the same path. A WAD is an archive
// or an unpacked folder whose files are named by their game path or its hash.
func readModFiles(path string, check func() error) ([]modEntry, error) {
	pfiles, done, err := pkgFiles(path)
	if err != nil {
		return nil, fmt.Errorf("not a readable mod package (%v)", err)
	}
	defer done()
	rank := layerOrder(pfiles)
	type archive struct {
		name string
		raw  []byte
	}
	archives := map[string][]archive{}
	folders := map[string][]*wadFolder{}
	for _, zf := range pfiles {
		if err := check(); err != nil {
			return nil, err
		}
		name := strings.ReplaceAll(zf.name, "\\", "/")
		if strings.HasSuffix(name, "/") {
			continue
		}
		parts := strings.Split(name, "/")
		at := -1
		for i, part := range parts {
			if strings.HasSuffix(strings.ToLower(part), ".wad.client") {
				at = i
				break
			}
		}
		if at < 0 || at > 1 {
			continue
		}
		folder := "wad"
		if at == 1 {
			folder = strings.ToLower(parts[0])
		}
		var layer string
		switch {
		case folder == "wad":
			layer = "base"
		case strings.HasPrefix(folder, "wad_"):
			layer = folder[4:]
		default:
			continue
		}
		data, err := zf.read()
		if err != nil {
			return nil, fmt.Errorf("not a readable mod package (%v)", err)
		}
		if at == len(parts)-1 {
			archives[layer] = append(archives[layer], archive{parts[at], data})
			continue
		}
		var wf *wadFolder
		for _, w := range folders[layer] {
			if w.name == parts[at] {
				wf = w
			}
		}
		if wf == nil {
			wf = &wadFolder{name: parts[at], files: map[uint64][]byte{}}
			folders[layer] = append(folders[layer], wf)
		}
		h := folderFileHash(strings.Join(parts[at+1:], "/"))
		if _, ok := wf.files[h]; !ok {
			wf.order = append(wf.order, h)
		}
		wf.files[h] = data
	}
	var layers []string
	for l := range archives {
		layers = append(layers, l)
	}
	for l := range folders {
		if _, ok := archives[l]; !ok {
			layers = append(layers, l)
		}
	}
	layerRank := func(l string) int {
		if r, ok := rank[l]; ok {
			return r
		}
		if l == "base" {
			return 0
		}
		return len(rank) + 1
	}
	sort.Slice(layers, func(i, j int) bool {
		if ri, rj := layerRank(layers[i]), layerRank(layers[j]); ri != rj {
			return ri < rj
		}
		return layers[i] < layers[j]
	})
	out := modFiles{files: map[slotKey]modEntry{}}
	for _, layer := range layers {
		for _, a := range archives[layer] {
			t, err := tocOfData(a.raw)
			if err != nil {
				return nil, fmt.Errorf("not a readable mod package (%s: %v)", a.name, err)
			}
			for _, e := range t.entries {
				if err := check(); err != nil {
					return nil, err
				}
				data, err := readEntry(a.raw, e)
				if err != nil {
					return nil, fmt.Errorf("not a readable mod package (%s: %v)", a.name, err)
				}
				out.set(modEntry{a.name, e.Hash, data})
			}
		}
		for _, wf := range folders[layer] {
			for _, h := range wf.order {
				out.set(modEntry{wf.name, h, wf.files[h]})
			}
		}
	}
	return out.list(), nil
}
