package wadalign

import (
	_ "embed"
	"encoding/json"
	"sort"
	"strings"
)

//go:embed host_slots.json
var hostSlotsJSON []byte

const rawRoom = 2048

var rawUnsafe = []string{"PROP", "PTCH", "BKHD", "TEX\x00", "DDS "}

func isRawUnsafe(data []byte) bool {
	head := string(data[:min(4, len(data))])
	for _, m := range rawUnsafe {
		if head == m {
			return true
		}
	}
	return false
}

func rawSlotTakes(data []byte, usz int) bool {
	return !isRawUnsafe(data) && len(data)+rawRoom <= usz
}

type hostSlot struct {
	path string
	ph   uint64
	e    entry
	wad  string
}

type twinSlot struct {
	wad  string
	slot entry
}

type poolKey struct {
	wad string
	ph  uint64
}

type hostRow struct {
	hostSlot
	budget int
}

type hostPool struct {
	slots  []hostSlot
	shared map[poolKey]bool
	twins  map[poolKey][]twinSlot
	byExt  map[string][]hostRow
}

func newHostPool(global *toc, sharedOffsets map[uint32]bool, wad string) *hostPool {
	var doc struct {
		Slots []string `json:"slots"`
	}
	json.Unmarshal(hostSlotsJSON, &doc)
	p := &hostPool{shared: map[poolKey]bool{}, twins: map[poolKey][]twinSlot{}}
	for _, path := range doc.Slots {
		ph := pathHash(path)
		if e, ok := global.get(ph); ok && e.Type == entryZstd && e.Dup == 0 && !sharedOffsets[e.Off] {
			p.slots = append(p.slots, hostSlot{path, ph, e, wad})
			p.shared[poolKey{wad, ph}] = true
		}
	}
	p.index()
	return p
}

func (p *hostPool) withSlots(extra []hostSlot, twins map[poolKey][]twinSlot, shared bool) *hostPool {
	known := map[poolKey]bool{}
	for _, r := range p.slots {
		known[poolKey{r.wad, r.ph}] = true
	}
	out := &hostPool{slots: append([]hostSlot{}, p.slots...), shared: map[poolKey]bool{}, twins: map[poolKey][]twinSlot{}}
	for k := range p.shared {
		out.shared[k] = true
	}
	for k, v := range p.twins {
		out.twins[k] = v
	}
	for k, v := range twins {
		out.twins[k] = v
	}
	for _, r := range extra {
		k := poolKey{r.wad, r.ph}
		if known[k] {
			continue
		}
		out.slots = append(out.slots, r)
		if shared {
			out.shared[k] = true
		}
	}
	out.index()
	return out
}

func (p *hostPool) onSide(wad string, ph uint64, side int) bool {
	return !p.shared[poolKey{wad, ph}] || int(ph>>3&1) == side
}

func extOf(path string) string {
	if i := strings.LastIndex(path, "."); i >= 0 {
		return strings.ToLower(path[i+1:])
	}
	return strings.ToLower(path)
}

func (p *hostPool) index() {
	sort.SliceStable(p.slots, func(i, j int) bool {
		a, b := p.slots[i].e, p.slots[j].e
		if a.USZ != b.USZ {
			return a.USZ < b.USZ
		}
		return a.CSZ < b.CSZ
	})
	p.byExt = map[string][]hostRow{"": nil}
	for _, s := range p.slots {
		row := hostRow{s, 0}
		if s.e.Type == entryZstd {
			row.budget = prefixBudget(int(s.e.CSZ))
		}
		p.byExt[""] = append(p.byExt[""], row)
		ext := extOf(s.path)
		p.byExt[ext] = append(p.byExt[ext], row)
	}
}

func (p *hostPool) candidates(size, frameLen int, free func(wad string, ph uint64) bool, ext string, head []byte, side int) []hostSlot {
	need := frameLen + 8
	order := []string{""}
	if _, ok := p.byExt[ext]; ext != "" && ok {
		order = []string{ext, ""}
	}
	passes := []int{-1}
	if side >= 0 {
		passes = []int{1, 0}
	}
	var out []hostSlot
	for _, own := range passes {
		for n, key := range order {
			rows := p.byExt[key]
			from := sort.Search(len(rows), func(i int) bool { return int(rows[i].e.USZ) >= size })
			for _, r := range rows[from:] {
				if n > 0 && ext != "" && strings.HasSuffix(strings.ToLower(r.path), "."+ext) {
					continue
				}
				if own >= 0 && p.onSide(r.wad, r.ph, side) != (own == 1) {
					continue
				}
				if r.e.Type == entryRaw {
					if isRawUnsafe(head) || size+rawRoom > int(r.e.USZ) {
						continue
					}
				} else if r.budget < need {
					continue
				}
				if free(r.wad, r.ph) {
					out = append(out, r.hostSlot)
				}
			}
		}
	}
	return out
}
