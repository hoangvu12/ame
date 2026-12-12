package wadalign

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"

	"github.com/hoangvu12/ame/internal/wadalign/propbin"
	"github.com/hoangvu12/ame/internal/wadalign/texture"
)

const fastOnlyAbove = 256 * 1024

var (
	mapWadRe   = regexp.MustCompile(`(?i)^map(\d+)\.`)
	extOfMagic = map[string]string{"TEX\x00": "tex", "DDS ": "dds", "r3d2": "anm", "PROP": "bin", "BKHD": "bnk", "r3d3": "anm", "[Obj": "sco"}
	vfxClass   = propbin.FNV1a("VfxSystemDefinitionData")
	keepInMap  = map[uint32]bool{propbin.FNV1a("MapSkin"): true, propbin.FNV1a("GameModeMapData"): true}
	bankKinds  = []string{"_events.bnk", "_audio.bnk"}
	mapBins    = func() map[uint64]bool {
		out := map[uint64]bool{}
		for n := range 100 {
			out[mapBinHash(n)] = true
		}
		return out
	}()
	errDeferredMisfit = errors.New("a hosted file did not fit the slot chosen for it")
)

func mapBinHash(n int) uint64 {
	return pathHash(fmt.Sprintf("data/maps/shipping/map%d/map%d.bin", n, n))
}

func head(data []byte, n int) string {
	return string(data[:min(n, len(data))])
}

func extOfMagicOr(data []byte) string {
	if ext, ok := extOfMagic[head(data, 4)]; ok {
		return ext
	}
	return "bin"
}

func hashName(h uint64, data []byte) string {
	return fmt.Sprintf("#%016x.%s", h, extOfMagicOr(data))
}

func targetHash(path string) uint64 {
	if strings.HasPrefix(path, "#") {
		h, _ := strconv.ParseUint(path[1:17], 16, 64)
		return h
	}
	return pathHash(path)
}

func sameEmptyBank(mine, game []byte) bool {
	if head(mine, 4) != "BKHD" || head(game, 4) != "BKHD" || len(mine) != len(game) || len(mine) < 16 || len(mine) > 64 {
		return false
	}
	return int(binary.LittleEndian.Uint32(mine[4:])) == len(mine)-8 && bytes.Equal(mine[4:16], game[4:16])
}

func bankKind(name string) string {
	low := strings.ToLower(name)
	for _, kind := range bankKinds {
		if strings.HasSuffix(low, kind) {
			return kind
		}
	}
	return ".bnk"
}

func isBankName(name string) bool {
	return bankKind(name) != ".bnk"
}

func fillsItsSlot(f modEntry, slot entry) bool {
	return head(f.data, 4) == "TEX\x00" && slot.Type == entryZstd && len(f.data) == int(slot.USZ)
}

func asDDS(f modEntry) modEntry {
	if head(f.data, 4) == "TEX\x00" {
		if dds := texture.TexAsDDS(f.data); dds != nil {
			return modEntry{f.wad, f.ph, dds}
		}
	}
	return f
}

func isAlpha(b []byte) bool {
	for _, c := range b {
		if !('a' <= c && c <= 'z' || 'A' <= c && c <= 'Z') {
			return false
		}
	}
	return len(b) > 0
}

func isSoundPack(data []byte) bool {
	return head(data, 4) == "r3d2" && !isAlpha(data[min(4, len(data)):min(8, len(data))])
}

func hostKind(data []byte) int {
	switch {
	case head(data, 4) == "BKHD":
		return 0
	case isSoundPack(data):
		return 2
	}
	return 1
}

func padPayload(data []byte, usz, dummyIndex int) ([]byte, error) {
	if len(data) == usz {
		return data, nil
	}
	switch head(data, 4) {
	case "PROP":
		return padPropExact(data, usz, dummyIndex)
	case "BKHD":
		return padBnkExact(data, usz)
	}
	if len(data) > usz {
		return data, nil
	}
	return append(append(make([]byte, 0, usz), data...), make([]byte, usz-len(data))...), nil
}

func hasKey[K comparable, V any](m map[K]V, k K) bool {
	_, ok := m[k]
	return ok
}

func isFit(err error) bool {
	var fit *fitError
	return errors.As(err, &fit)
}

func noCheck() error { return nil }

func asciiLower(b []byte) string {
	out := make([]byte, len(b))
	for i, c := range b {
		if 'A' <= c && c <= 'Z' {
			c += 'a' - 'A'
		}
		out[i] = c
	}
	return string(out)
}

type located struct {
	f    modEntry
	wad  string
	slot entry
}

type deferredHost struct {
	wad        string
	slot       entry
	data       []byte
	key        string
	dummyIndex int
	ph         uint64
}

type modPlacer struct {
	b            *Builder
	deferHosts   bool
	usedPool     map[uint64]bool
	usedSlots    map[slotKey]bool
	heldByOthers map[slotKey]bool
	label        string
	chunks       []placedChunk
	deferred     []deferredHost
	frames       map[[32]byte]int
	mapBin       *mapBin
	mapRebuilt   bool
	base         *hostPool
	pool         *hostPool
	side         int
	lentBanks    []hostSlot
}

func (b *Builder) newModPlacer(label string, deferHosts bool) (*modPlacer, error) {
	base, err := b.hostPool()
	if err != nil {
		return nil, err
	}
	return &modPlacer{
		b:            b,
		deferHosts:   deferHosts,
		usedPool:     copySet(b.usedPool),
		usedSlots:    copySet(b.usedSlots),
		heldByOthers: map[slotKey]bool{},
		label:        label,
		frames:       map[[32]byte]int{},
		mapBin:       b.mapBin,
		base:         base,
		side:         1,
	}, nil
}

func (p *modPlacer) hosts() *hostPool {
	if p.pool != nil {
		return p.pool
	}
	return p.base
}

func (p *modPlacer) isGlobal(wad string) bool {
	return wad == "" || wadKey(wad) == wadKey(p.b.globalWad)
}

func (p *modPlacer) free(wad string, ph uint64) bool {
	if p.isGlobal(wad) {
		return !p.usedPool[ph]
	}
	if p.usedSlots[slotKey{wadKey(wad), ph}] {
		return false
	}
	for _, t := range p.hosts().twins[poolKey{wadKey(wad), ph}] {
		if p.usedSlots[slotKey{wadKey(t.wad), ph}] {
			return false
		}
	}
	return true
}

func (p *modPlacer) claim(wad string, ph uint64) {
	if p.isGlobal(wad) {
		p.usedPool[ph] = true
		return
	}
	p.usedSlots[slotKey{wadKey(wad), ph}] = true
	for _, t := range p.hosts().twins[poolKey{wadKey(wad), ph}] {
		p.usedSlots[slotKey{wadKey(t.wad), ph}] = true
	}
}

func (p *modPlacer) writeTwins(wad string, ph uint64, aligned []byte) {
	if wad == "" {
		return
	}
	for _, t := range p.hosts().twins[poolKey{wadKey(wad), ph}] {
		p.chunks = append(p.chunks, placedChunk{t.wad, t.slot, aligned})
	}
}

func (p *modPlacer) take(wad string, ph uint64) bool {
	k := slotKey{wadKey(wad), ph}
	if p.usedSlots[k] {
		p.heldByOthers[k] = true
		return false
	}
	p.usedSlots[k] = true
	return true
}

func (p *modPlacer) write(wad string, slot entry, payload []byte, key string, dummyIndex int, thorough bool) error {
	data, err := p.made(slot, payload, key, dummyIndex, thorough)
	if err != nil {
		return err
	}
	p.chunks = append(p.chunks, placedChunk{wad, slot, data})
	return nil
}

func (p *modPlacer) made(slot entry, payload []byte, key string, dummyIndex int, thorough bool) ([]byte, error) {
	if slot.Type == entryRaw {
		if head(payload, 4) == "BKHD" {
			return p.b.alignedRawBnk(payload, slot, "", key)
		}
		if !rawSlotTakes(payload, int(slot.USZ)) {
			return nil, &fitError{key + ": an uncompressed slot does not take this file"}
		}
		return p.b.alignedRaw(payload, slot, key)
	}
	big := len(payload) >= fastOnlyAbove
	opts := frameOpts{minLevel: 3, maxLevel: maxLevel, zeroFiller: true, sizeHint: max(1, len(payload))}
	if big && !thorough {
		opts.maxLevel = 9
	}
	if big && thorough {
		opts.minLevel = 19
	}
	padded, err := padPayload(payload, int(slot.USZ), dummyIndex)
	if err != nil {
		return nil, &fitError{fmt.Sprintf("%s: %v", key, err)}
	}
	return p.b.aligned(padded, slot, key, opts)
}

func fits(slot entry, data []byte) bool {
	return slot.Type == entryZstd && len(data) <= int(slot.USZ)
}

func (p *modPlacer) frameLen(data []byte) (int, error) {
	digest := sha256.Sum256(data)
	if n, ok := p.frames[digest]; ok {
		return n, nil
	}
	frame, err := makeFrame(data, 3, max(1, len(data)))
	if err != nil {
		return 0, err
	}
	p.frames[digest] = len(frame)
	return len(frame), nil
}

func workers() int {
	return max(2, min(8, runtime.NumCPU()-1))
}

func parallel(n int, job func(i int) error) error {
	errs := make([]error, n)
	sem := make(chan struct{}, workers())
	var wg sync.WaitGroup
	for i := range n {
		wg.Add(1)
		sem <- struct{}{}
		go func() {
			defer func() { <-sem; wg.Done() }()
			errs[i] = job(i)
		}()
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil && !isFit(err) {
			return err
		}
	}
	for _, err := range errs {
		if err != nil {
			return err
		}
	}
	return nil
}

func (p *modPlacer) measure(datas [][]byte) error {
	todo := map[[32]byte][]byte{}
	var order [][32]byte
	for _, d := range datas {
		k := sha256.Sum256(d)
		if _, ok := p.frames[k]; ok {
			continue
		}
		if _, ok := todo[k]; !ok {
			order = append(order, k)
			todo[k] = d
		}
	}
	if len(order) < 4 {
		return nil
	}
	lens := make([]int, len(order))
	err := parallel(len(order), func(i int) error {
		frame, err := makeFrame(todo[order[i]], 3, max(1, len(todo[order[i]])))
		lens[i] = len(frame)
		return err
	})
	if err != nil {
		return err
	}
	for i, k := range order {
		p.frames[k] = lens[i]
	}
	return nil
}

func (p *modPlacer) hostLater(data []byte, key, ext string) (string, error) {
	if !p.deferHosts {
		return p.host(data, key, ext)
	}
	frameLen, err := p.frameLen(data)
	if err != nil {
		return "", err
	}
	dummyIndex := 1000 * (len(p.chunks) + len(p.deferred) + 1)
	for _, s := range p.hosts().candidates(len(data), frameLen, p.free, ext, data[:min(4, len(data))], p.side) {
		margin := 512 + 8*((int(s.e.USZ)-len(data))/(128*1024)+1)
		if s.e.Type == entryZstd && prefixBudget(int(s.e.CSZ)) < frameLen+8+margin {
			continue
		}
		p.claim(s.wad, s.ph)
		wad := s.wad
		if wad == "" {
			wad = p.b.globalWad
		}
		p.deferred = append(p.deferred, deferredHost{wad, s.e, data, fmt.Sprintf("%s|%d", key, s.ph), dummyIndex, s.ph})
		return s.path, nil
	}
	return "", nil
}

func (p *modPlacer) finish() error {
	jobs := p.deferred
	p.deferred = nil
	if len(jobs) == 0 {
		return nil
	}
	made := make([][]byte, len(jobs))
	err := parallel(len(jobs), func(i int) error {
		var err error
		made[i], err = p.made(jobs[i].slot, jobs[i].data, jobs[i].key, jobs[i].dummyIndex, false)
		return err
	})
	if isFit(err) {
		return fmt.Errorf("%w: %v", errDeferredMisfit, err)
	}
	if err != nil {
		return err
	}
	for i, j := range jobs {
		p.chunks = append(p.chunks, placedChunk{j.wad, j.slot, made[i]})
		p.writeTwins(j.wad, j.ph, made[i])
	}
	return nil
}

func (p *modPlacer) host(data []byte, key, ext string) (string, error) {
	frameLen, err := p.frameLen(data)
	if err != nil {
		return "", err
	}
	dummyIndex := 1000 * (len(p.chunks) + 1)
	for _, s := range p.hosts().candidates(len(data), frameLen, p.free, ext, data[:min(4, len(data))], p.side) {
		wad := s.wad
		if wad == "" {
			wad = p.b.globalWad
		}
		err := p.write(wad, s.e, data, fmt.Sprintf("%s|%d", key, s.ph), dummyIndex, false)
		if isFit(err) {
			continue
		}
		if err != nil {
			return "", err
		}
		p.claim(s.wad, s.ph)
		p.writeTwins(s.wad, s.ph, p.chunks[len(p.chunks)-1].data)
		return s.path, nil
	}
	return "", nil
}

func (p *modPlacer) hostSmaller(data []byte, key, name, ext string) (string, error) {
	var host string
	var err error
	texture.SmallerTextures(data, func(smaller []byte, w, h int) bool {
		host, err = p.hostFile(smaller, key, name, ext)
		if err == nil && host != "" {
			Logf("WadAlign: %s: %s too big for any slot: written at %dx%d (at a lower resolution)", p.label, name, w, h)
		}
		return err == nil && host == ""
	})
	return host, err
}

func (p *modPlacer) hostFile(data []byte, key, name, ext string) (string, error) {
	if head(data, 4) == "BKHD" {
		return p.hostBank(data, name, "mod|bank")
	}
	return p.hostLater(data, key, ext)
}

func (p *modPlacer) hostBank(data []byte, name, key string) (string, error) {
	kind := bankKind(name)
	base := strings.ToLower(name[strings.LastIndex(name, "/")+1:])
	type tiered struct {
		tier int
		s    hostSlot
	}
	var tiers []tiered
	for _, r := range p.hosts().slots {
		if strings.HasSuffix(strings.ToLower(r.path), kind) {
			tiers = append(tiers, tiered{0, r})
		}
	}
	for _, r := range p.lentBanks {
		if strings.HasSuffix(strings.ToLower(r.path), kind) {
			tiers = append(tiers, tiered{1, r})
		}
	}
	if isBankName(kind) {
		for _, d := range mapEventsDonors[p.b.mapID] {
			path := strings.TrimSuffix(d.path, "_events.bnk") + kind
			wad := filepath.Join(p.b.finalDir, filepath.FromSlash(d.wad))
			if !fileExists(wad) {
				continue
			}
			ws, err := p.b.slots(wad)
			if err != nil {
				return "", err
			}
			if e, ok := ws.toc.get(pathHash(path)); ok && e.Dup == 0 && !ws.shared[e.Off] {
				tiers = append(tiers, tiered{2, hostSlot{path, pathHash(path), e, wad}})
			}
		}
	}
	kept := tiers[:0]
	for _, t := range tiers {
		if (t.s.e.Type == entryRaw || t.s.e.Type == entryZstd) && int(t.s.e.USZ) >= len(data) {
			kept = append(kept, t)
		}
	}
	tiers = kept
	sameName := func(t tiered) bool {
		return strings.ToLower(t.s.path[strings.LastIndex(t.s.path, "/")+1:]) == base
	}
	sort.SliceStable(tiers, func(i, j int) bool {
		a, b := tiers[i], tiers[j]
		if sameName(a) != sameName(b) {
			return sameName(a)
		}
		if a.tier != b.tier {
			return a.tier < b.tier
		}
		return a.s.e.USZ < b.s.e.USZ
	})
	for _, t := range tiers {
		s := t.s
		if !p.free(s.wad, s.ph) {
			continue
		}
		var aligned []byte
		var err error
		k := fmt.Sprintf("%s|%d", key, s.ph)
		if s.e.Type == entryRaw {
			aligned, err = p.b.alignedRawBnk(data, s.e, s.path, k)
		} else {
			aligned, err = p.b.alignedBnk(data, s.e, s.path, k)
		}
		if isFit(err) {
			continue
		}
		if err != nil {
			return "", err
		}
		p.claim(s.wad, s.ph)
		wad := s.wad
		if wad == "" {
			wad = p.b.globalWad
		}
		p.chunks = append(p.chunks, placedChunk{wad, s.e, aligned})
		return s.path, nil
	}
	return "", nil
}

func (p *modPlacer) placeBin(wad string, ph uint64, slot entry, data []byte) error {
	if !p.take(wad, ph) {
		Logf("WadAlign: %s: another mod already changes %#016x", p.label, ph)
		return nil
	}
	ok, err := p.placeHosted(wad, ph, slot, data)
	if err == nil && !ok {
		Logf("WadAlign: %s: left out BIN %#016x (%d B): no slot holds it", p.label, ph, len(data))
	}
	return err
}

func (p *modPlacer) placeHosted(wad string, ph uint64, slot entry, data []byte) (bool, error) {
	err := p.write(wad, slot, data, fmt.Sprintf("mod|bin|%d", ph), 100, false)
	if !isFit(err) {
		return err == nil, err
	}
	pb, err := propbin.Parse(data)
	if err != nil {
		return false, err
	}
	var movable, vfx []int
	for i, c := range pb.Classes {
		if keepInMap[c] {
			continue
		}
		movable = append(movable, i)
		if c == vfxClass {
			vfx = append(vfx, i)
		}
	}
	var plans [][]int
	if len(vfx) > 0 {
		plans = append(plans, vfx)
	}
	bySize := append([]int{}, movable...)
	sort.SliceStable(bySize, func(i, j int) bool { return len(pb.Objects[bySize[i]]) > len(pb.Objects[bySize[j]]) })
	rest := 0
	for _, o := range pb.Objects {
		rest += len(o) + 8
	}
	var moved []int
	size := 0
	for _, i := range bySize {
		if float64(rest-size) <= float64(slot.USZ)*0.8 && len(moved) > 0 {
			break
		}
		moved = append(moved, i)
		size += len(pb.Objects[i]) + 8
	}
	if len(moved) > 0 && !sameInts(moved, vfx) {
		plans = append(plans, moved)
	}
	if !mapBins[ph] {
		all := make([]int, len(pb.Objects))
		for i := range all {
			all[i] = i
		}
		plans = append(plans, all)
	}
	for _, plan := range plans {
		if err := p.b.check(); err != nil {
			return false, err
		}
		hosted := map[int]bool{}
		for _, i := range plan {
			hosted[i] = true
		}
		ok, err := p.hostObjects(wad, ph, slot, pb, hosted)
		if ok || err != nil {
			return ok, err
		}
	}
	return false, nil
}

func sameInts(a, b []int) bool {
	a, b = append([]int{}, a...), append([]int{}, b...)
	sort.Ints(a)
	sort.Ints(b)
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func (p *modPlacer) hostObjects(wad string, ph uint64, slot entry, pb *propbin.PropBin, hosted map[int]bool) (bool, error) {
	part := &propbin.PropBin{Version: pb.Version, Dependencies: pb.Dependencies}
	keep := &propbin.PropBin{Version: pb.Version}
	for i := range pb.Objects {
		if hosted[i] {
			part.Classes = append(part.Classes, pb.Classes[i])
			part.Objects = append(part.Objects, pb.Objects[i])
		} else {
			keep.Classes = append(keep.Classes, pb.Classes[i])
			keep.Objects = append(keep.Objects, pb.Objects[i])
		}
	}
	partBin := part.Bytes()
	for parts := 1; parts <= min(8, len(hosted)); parts++ {
		takenPool, takenSlots := copySet(p.usedPool), copySet(p.usedSlots)
		written := len(p.chunks)
		restore := func() {
			p.usedPool, p.usedSlots = takenPool, takenSlots
			p.chunks = p.chunks[:written]
		}
		split, err := splitProp(partBin, parts)
		if err != nil {
			return false, err
		}
		var links []string
		for _, piece := range split {
			host, err := p.host(piece, fmt.Sprintf("mod|binpart|%d", ph), "")
			if err != nil {
				return false, err
			}
			if host == "" {
				break
			}
			links = append(links, host)
		}
		if len(links) < len(split) {
			restore()
			continue
		}
		stub := &propbin.PropBin{Version: pb.Version, Classes: keep.Classes, Objects: keep.Objects}
		for _, l := range links {
			stub.Dependencies = append(stub.Dependencies, []byte(l))
		}
		err = p.write(wad, slot, stub.Bytes(), fmt.Sprintf("mod|stub|%d", ph), 100, false)
		if isFit(err) {
			restore()
			return false, nil
		}
		return err == nil, err
	}
	return false, nil
}

func (b *Builder) allWads() []string {
	var out []string
	var walk func(dir string)
	walk = func(dir string) {
		ents, err := os.ReadDir(dir)
		if err != nil {
			return
		}
		var dirs []string
		for _, e := range ents {
			if e.IsDir() {
				dirs = append(dirs, e.Name())
			} else if strings.HasSuffix(strings.ToLower(e.Name()), ".wad.client") {
				out = append(out, filepath.Join(dir, e.Name()))
			}
		}
		for _, d := range dirs {
			walk(filepath.Join(dir, d))
		}
	}
	walk(b.finalDir)
	return out
}

func championOf(wad string) string {
	if !inChampionsDir(wad) {
		return ""
	}
	return strings.ToLower(strings.SplitN(filepath.Base(wad), ".", 2)[0])
}

func (p *modPlacer) borrowedFromGame(modNames namedPaths, files []modEntry, targets *targetWads) ([]modEntry, error) {
	if len(targets.order) == 0 {
		return nil, nil
	}
	have := map[uint64]bool{}
	for _, f := range files {
		have[f.ph] = true
	}
	for _, w := range append(append([]string{}, targets.order...), p.b.globalWad) {
		ws, err := p.b.slots(w)
		if err != nil {
			return nil, err
		}
		for _, e := range ws.toc.entries {
			have[e.Hash] = true
		}
	}
	missing := map[uint64]bool{}
	for _, h := range modNames.order {
		s := modNames.names[h]
		if !have[h] && strings.Contains(s[strings.LastIndex(s, "/")+1:], ".") {
			missing[h] = true
		}
	}
	if len(missing) == 0 {
		return nil, nil
	}
	mine := map[string]bool{}
	for _, w := range targets.order {
		if c := championOf(w); c != "" {
			mine[c] = true
		}
	}
	home := filepath.Base(targets.order[0])
	var out []modEntry
	for _, w := range p.b.allWads() {
		if len(missing) == 0 {
			break
		}
		if c := championOf(w); c == "" || mine[c] {
			continue
		}
		_, raw, err := readHeadAndTOC(w)
		if err != nil {
			continue
		}
		var found []uint64
		for i := 0; i+entrySize <= len(raw); i += entrySize {
			h := binary.LittleEndian.Uint64(raw[i:])
			if missing[h] {
				found = append(found, h)
				delete(missing, h)
			}
		}
		for _, h := range found {
			data, err := readGameFile(w, h)
			if err != nil {
				return nil, err
			}
			if data != nil {
				out = append(out, modEntry{home, h, data})
			}
		}
	}
	if len(out) > 0 {
		Logf("WadAlign: %s: %d file(s) it names come from other game WADs: brought along", p.label, len(out))
	}
	return out, nil
}

func readGameFile(wad string, ph uint64) ([]byte, error) {
	t, err := readTOC(wad)
	if err != nil {
		return nil, err
	}
	e, ok := t.get(ph)
	if !ok {
		return nil, nil
	}
	raw, err := readAt(wad, e.Off, e.CSZ)
	if err != nil {
		return nil, err
	}
	switch e.Type {
	case entryZstd, entryZstdN:
		if holdsPatch(raw) {
			return nil, nil
		}
		return decompress(raw)
	case entryRaw:
		return raw, nil
	}
	return nil, nil
}

func (p *modPlacer) sameAsOwn(items []located) (map[slotKey]bool, error) {
	out := map[slotKey]bool{}
	var wads []string
	byWad := map[string][]located{}
	for _, it := range items {
		if int(it.slot.USZ) == len(it.f.data) && (it.slot.Type == entryRaw || it.slot.Type == entryZstd) {
			if _, ok := byWad[it.wad]; !ok {
				wads = append(wads, it.wad)
			}
			byWad[it.wad] = append(byWad[it.wad], it)
		}
	}
	for _, w := range wads {
		for _, it := range byWad[w] {
			chunk, err := readAt(w, it.slot.Off, it.slot.CSZ)
			if err != nil {
				return nil, err
			}
			var same bool
			if it.slot.Type == entryRaw {
				same = bytes.Equal(chunk, it.f.data) || sameEmptyBank(it.f.data, chunk)
			} else if !holdsPatch(chunk) && bytes.Equal(startsWith(chunk, 64), it.f.data[:min(64, len(it.f.data))]) {
				data, err := decompress(chunk)
				same = err == nil && bytes.Equal(data, it.f.data)
			}
			if same {
				out[slotKey{wadKey(w), it.f.ph}] = true
			}
		}
	}
	return out, nil
}

func (p *modPlacer) copyWads(targets *targetWads, champions map[string]bool) []string {
	wads := append([]string{}, targets.order...)
	for _, w := range targets.order {
		if base := baseWad(w); base != "" {
			wads = append(wads, base)
		}
	}
	byChampion := p.b.championWads(champions)
	for _, c := range sortedChampions(byChampion) {
		wads = append(wads, byChampion[c]...)
	}
	wads = append(wads, p.b.globalWad)
	seen := map[string]bool{}
	var out []string
	for _, w := range wads {
		abs, err := filepath.Abs(w)
		if err != nil {
			abs = w
		}
		if !seen[abs] {
			seen[abs] = true
			out = append(out, abs)
		}
	}
	return out
}

type gameCopy struct {
	wad string
	ph  uint64
}

func (p *modPlacer) gameCopies(files []modEntry, wads []string, mine map[slotKey]bool) (map[uint64]gameCopy, error) {
	bySize := map[int][]modEntry{}
	for _, f := range files {
		bySize[len(f.data)] = append(bySize[len(f.data)], f)
	}
	found := map[uint64]gameCopy{}
	if len(bySize) == 0 {
		return found, nil
	}
	for _, w := range wads {
		ws, err := p.b.slots(w)
		if err != nil {
			return nil, err
		}
		wk := wadKey(w)
		global := wk == wadKey(p.b.globalWad)
		var wanted []entry
		for _, e := range ws.toc.entries {
			if _, ok := bySize[int(e.USZ)]; !ok || (e.Type != entryRaw && e.Type != entryZstd && e.Type != entryZstdN) {
				continue
			}
			k := slotKey{wk, e.Hash}
			if p.usedSlots[k] || mine[k] || global && p.usedPool[e.Hash] {
				continue
			}
			wanted = append(wanted, e)
		}
		if len(wanted) == 0 {
			continue
		}
		sort.SliceStable(wanted, func(i, j int) bool { return wanted[i].Off < wanted[j].Off })
		f, err := openUnpatchedGameFile(w)
		if err != nil {
			return nil, err
		}
		err = func() error {
			defer f.Close()
			for n, e := range wanted {
				if n%256 == 0 {
					if err := p.b.check(); err != nil {
						return err
					}
				}
				var cands []modEntry
				for _, m := range bySize[int(e.USZ)] {
					if _, done := found[m.ph]; !done && m.ph != e.Hash {
						cands = append(cands, m)
					}
				}
				if len(cands) == 0 {
					continue
				}
				chunk := make([]byte, e.CSZ)
				if _, err := f.ReadAt(chunk, int64(e.Off)); err != nil {
					return err
				}
				if e.Type == entryZstd && holdsPatch(chunk) {
					continue
				}
				h := chunk[:min(64, len(chunk))]
				if e.Type != entryRaw {
					h = startsWith(chunk, 64)
				}
				for _, m := range cands {
					if sameEmptyBank(m.data, h) {
						found[m.ph] = gameCopy{w, e.Hash}
					}
				}
				var rest []modEntry
				for _, m := range cands {
					if _, done := found[m.ph]; !done && bytes.Equal(m.data[:min(64, len(m.data))], h) {
						rest = append(rest, m)
					}
				}
				if len(rest) == 0 {
					continue
				}
				data := chunk
				if e.Type != entryRaw {
					if data, err = decompress(chunk); err != nil {
						continue
					}
				}
				for _, m := range rest {
					if bytes.Equal(m.data, data) {
						found[m.ph] = gameCopy{w, e.Hash}
					}
				}
			}
			return nil
		}()
		if err != nil {
			return nil, err
		}
	}
	return found, nil
}

func (p *modPlacer) reserve(wad string, ph uint64) {
	if wadKey(wad) == wadKey(p.b.globalWad) {
		p.usedPool[ph] = true
	} else {
		p.usedSlots[slotKey{wadKey(wad), ph}] = true
	}
}

func (p *modPlacer) lendable() map[slotKey]bool {
	h := p.hosts()
	out := map[slotKey]bool{}
	for _, r := range h.slots {
		wad := r.wad
		if wad == "" {
			wad = p.b.globalWad
		}
		out[slotKey{wadKey(wad), r.ph}] = true
	}
	for k, twins := range h.twins {
		for _, t := range twins {
			out[slotKey{wadKey(t.wad), k.ph}] = true
		}
	}
	return out
}

func (p *modPlacer) binIndexOf(wad string) (map[uint64][]binRef, error) {
	ws, err := p.b.slots(wad)
	if err != nil {
		return nil, err
	}
	return binIndex(wad, ws.toc, p.b.check)
}

func (p *modPlacer) gameName(wad string, ph uint64) (string, error) {
	if wadKey(wad) == wadKey(p.b.globalWad) {
		return "", nil
	}
	for _, w := range []string{wad, baseWad(wad)} {
		if w == "" {
			continue
		}
		idx, err := p.binIndexOf(w)
		if err != nil {
			return "", err
		}
		if refs := idx[ph]; len(refs) > 0 {
			return refs[0].text, nil
		}
	}
	return "", nil
}

func (p *modPlacer) freedSlots(mod map[uint64][]byte, follow map[uint64]uint64, champions map[string]bool) ([]hostSlot, []hostSlot, error) {
	var out, lent []hostSlot
	byChampion := p.b.championWads(champions)
	for _, champion := range sortedChampions(byChampion) {
		wads := byChampion[champion]
		var roots []uint64
		for n := range 256 {
			if h := pathHash(fmt.Sprintf("data/characters/%s/skins/skin%d.bin", champion, n)); hasKey(mod, h) {
				roots = append(roots, h)
			}
		}
		if len(roots) == 0 {
			continue
		}
		scan := append(append([]string{}, wads...), p.b.globalWad)
		tocs := make([]wadSlots, len(scan))
		known := map[uint64]bool{}
		for h := range mod {
			known[h] = true
		}
		for i, w := range scan {
			ws, err := p.b.slots(w)
			if err != nil {
				return nil, nil, err
			}
			tocs[i] = ws
			for _, e := range ws.toc.entries {
				known[e.Hash] = true
			}
		}
		gameBins := map[uint64][]byte{}
		gameBin := func(ph uint64) ([]byte, error) {
			if data, ok := gameBins[ph]; ok {
				return data, nil
			}
			gameBins[ph] = nil
			for i, w := range scan {
				e, ok := tocs[i].toc.get(ph)
				if !ok {
					continue
				}
				if e.Type == entryZstd && e.USZ <= maxScannedBin {
					chunk, err := readAt(w, e.Off, e.CSZ)
					if err != nil {
						return nil, err
					}
					if string(startsWith(chunk, 4)) == "PROP" && !holdsPatch(chunk) {
						data, err := decompress(chunk)
						if err != nil {
							return nil, err
						}
						gameBins[ph] = data
					}
				}
				break
			}
			return gameBins[ph], nil
		}
		modBin := func(ph uint64) ([]byte, error) {
			if data, ok := mod[ph]; ok {
				if head(data, 4) == "PROP" {
					return data, nil
				}
				return nil, nil
			}
			return gameBin(ph)
		}
		before, names, err := reach(roots, gameBin, known, nil, p.b.check)
		if err != nil {
			return nil, nil, err
		}
		after, _, err := reach(roots, modBin, known, follow, p.b.check)
		if err != nil {
			return nil, nil, err
		}
		var gone []uint64
		for ph := range before {
			if !after[ph] {
				gone = append(gone, ph)
			}
		}
		sort.Slice(gone, func(i, j int) bool { return gone[i] < gone[j] })
		for i, w := range wads {
			ws := tocs[i]
			for _, ph := range gone {
				e, ok := ws.toc.get(ph)
				name, named := names[ph]
				_, own := mod[ph]
				if !ok || !named || strings.HasSuffix(strings.ToLower(name), ".bin") || own || e.Dup != 0 || ws.shared[e.Off] ||
					(e.Type != entryRaw && e.Type != entryZstd) || p.usedSlots[slotKey{wadKey(w), ph}] {
					continue
				}
				out = append(out, hostSlot{name, ph, e, w})
			}
		}
		named := map[uint64]string{}
		for _, w := range wads {
			idx, err := p.binIndexOf(w)
			if err != nil {
				return nil, nil, err
			}
			for ph, refs := range idx {
				if _, ok := named[ph]; !ok {
					named[ph] = refs[0].text
				}
			}
		}
		freedHere := map[poolKey]bool{}
		for _, r := range out {
			freedHere[poolKey{r.wad, r.ph}] = true
		}
		for i, w := range wads {
			ws := tocs[i]
			for _, e := range ws.toc.entries {
				name, ok := named[e.Hash]
				_, own := mod[e.Hash]
				if !ok || !isBankName(name) || after[e.Hash] || own || freedHere[poolKey{w, e.Hash}] || e.Dup != 0 ||
					ws.shared[e.Off] || (e.Type != entryRaw && e.Type != entryZstd) || p.usedSlots[slotKey{wadKey(w), e.Hash}] {
					continue
				}
				lent = append(lent, hostSlot{name, e.Hash, e, w})
			}
		}
	}
	return out, lent, nil
}

func (p *modPlacer) isMapBin(wad string, ph uint64) bool {
	return p.b.mapID != 0 && ph == mapBinHash(p.b.mapID) && strings.EqualFold(filepath.Base(wad), fmt.Sprintf("map%d.wad.client", p.b.mapID))
}

func (p *modPlacer) setMapBin(wad string, ph uint64, data []byte) error {
	if p.mapBin == nil {
		ws, err := p.b.slots(wad)
		if err != nil {
			return err
		}
		slot, _ := ws.toc.get(ph)
		chunk, err := readAt(wad, slot.Off, slot.CSZ)
		if err != nil {
			return err
		}
		game, err := decompress(chunk)
		if err != nil {
			return err
		}
		p.mapBin = &mapBin{wad, slot, game, game}
	}
	p.mapBin = &mapBin{p.mapBin.wad, p.mapBin.slot, p.mapBin.game, data}
	p.mapRebuilt = true
	return nil
}

type targetWads struct {
	order []string
	slots map[string]wadSlots
}

func (t *targetWads) add(wad string, ws wadSlots) {
	if _, ok := t.slots[wad]; !ok {
		t.order = append(t.order, wad)
		t.slots[wad] = ws
	}
}

type gameRef struct {
	wad string
	bin uint64
}

type namedItem struct {
	name string
	it   located
	refs []gameRef
}

type sameBytes[T any] struct {
	order [][32]byte
	m     map[[32]byte][]T
}

func (g *sameBytes[T]) add(data []byte, v T) {
	if g.m == nil {
		g.m = map[[32]byte][]T{}
	}
	k := sha256.Sum256(data)
	if _, ok := g.m[k]; !ok {
		g.order = append(g.order, k)
	}
	g.m[k] = append(g.m[k], v)
}

func (p *modPlacer) place(files []modEntry) error {
	b := p.b
	targets := &targetWads{slots: map[string]wadSlots{}}
	var items []located
	var newFiles []modEntry
	blocked := map[slotKey]bool{}
	champions := map[string]bool{}
	otherMaps := 0
	siblings := map[string]wadSlots{}
	for _, f := range files {
		wad := b.gameWad(f.wad)
		if wad == "" {
			Logf("WadAlign: %s: the game has no %s: its files are left out", p.label, f.wad)
			continue
		}
		if m := mapWadRe.FindStringSubmatch(filepath.Base(wad)); m != nil && b.mapID != 0 {
			if n, _ := strconv.Atoi(m[1]); n != b.mapID {
				otherMaps++
				continue
			}
		}
		if c := championOf(wad); c != "" {
			champions[c] = true
		}
		if _, ok := targets.slots[wad]; !ok {
			ws, err := b.slots(wad)
			if err != nil {
				return err
			}
			targets.add(wad, ws)
		}
		ws := targets.slots[wad]
		slot, ok := ws.toc.get(f.ph)
		if !ok {
			for _, other := range b.siblingWads(wad) {
				if _, seen := siblings[other]; !seen {
					sib, err := b.slots(other)
					if err != nil {
						return err
					}
					siblings[other] = sib
				}
				if e, has := siblings[other].toc.get(f.ph); has {
					wad = other
					targets.add(wad, siblings[other])
					ws = targets.slots[wad]
					slot, ok = e, true
					break
				}
			}
		}
		if !ok {
			newFiles = append(newFiles, f)
			continue
		}
		if slot.Dup != 0 || ws.shared[slot.Off] || slot.Type != entryZstd {
			if head(f.data, 4) == "PROP" {
				newFiles = append(newFiles, f)
				continue
			}
			blocked[slotKey{wadKey(wad), f.ph}] = true
		}
		items = append(items, located{f, wad, slot})
	}
	for k := range p.sharedByAll(items, targets, blocked) {
		delete(blocked, k)
	}
	items, err := p.inTheGamesFormat(items)
	if err != nil {
		return err
	}
	same, err := p.sameAsOwn(items)
	if err != nil {
		return err
	}
	if len(same) > 0 {
		kept := items[:0]
		for _, it := range items {
			if !same[slotKey{wadKey(it.wad), it.f.ph}] {
				kept = append(kept, it)
			}
		}
		items = kept
	}
	p.side = 1
	if len(champions) > 0 {
		p.side = 0
	}
	if len(items) == 0 && len(newFiles) == 0 {
		switch {
		case p.mapRebuilt:
			return nil
		case otherMaps > 0:
			Logf("WadAlign: placed %s: nothing of it is for map %d", p.label, b.mapID)
			return nil
		}
		return errors.New("none of its files can be placed in this game")
	}

	var bins, others []located
	for _, it := range items {
		if head(it.f.data, 4) == "PROP" {
			bins = append(bins, it)
		} else {
			others = append(others, it)
		}
	}
	redirects := map[uint64]string{}
	var modNames namedPaths
	var modBins [][]byte
	for _, it := range bins {
		modBins = append(modBins, it.f.data)
	}
	for _, f := range newFiles {
		if head(f.data, 4) == "PROP" {
			modBins = append(modBins, f.data)
		}
	}
	for _, data := range modBins {
		if err := b.check(); err != nil {
			return err
		}
		named, err := propStrings(data, b.check)
		if err != nil {
			return err
		}
		for _, h := range named.order {
			modNames.set(h, named.names[h])
		}
	}
	borrowed, err := p.borrowedFromGame(modNames, files, targets)
	if err != nil {
		return err
	}
	newFiles = append(newFiles, borrowed...)

	follow := map[uint64]uint64{}
	copyWads := p.copyWads(targets, champions)
	mine := map[slotKey]bool{}
	for _, it := range items {
		mine[slotKey{wadKey(it.wad), it.f.ph}] = true
	}
	copies, err := p.gameCopies(newFiles, copyWads, mine)
	if err != nil {
		return err
	}
	keptNew := newFiles[:0:0]
	for _, f := range newFiles {
		c, ok := copies[f.ph]
		if !ok {
			keptNew = append(keptNew, f)
			continue
		}
		name, err := p.gameName(c.wad, c.ph)
		if err != nil {
			return err
		}
		if name == "" {
			if _, byText := modNames.names[f.ph]; byText {
				keptNew = append(keptNew, f)
				continue
			}
			name = hashName(c.ph, f.data)
		}
		p.reserve(c.wad, c.ph)
		redirects[f.ph] = name
		follow[f.ph] = c.ph
	}
	newFiles = keptNew
	if len(follow) > 0 {
		Logf("WadAlign: %s: %d of its files are copies of the game's: pointed at the game's own", p.label, len(follow))
	}

	for i, f := range newFiles {
		newFiles[i] = asDDS(f)
	}
	for i, it := range others {
		if !fillsItsSlot(it.f, it.slot) {
			others[i].f = asDDS(it.f)
		}
	}

	modData := map[uint64][]byte{}
	for _, f := range newFiles {
		modData[f.ph] = f.data
	}
	for _, it := range items {
		modData[it.f.ph] = it.f.data
	}
	freed, lent, err := p.freedSlots(modData, follow, champions)
	if err != nil {
		return err
	}
	p.lentBanks = lent
	if len(freed) > 0 {
		p.pool = p.base.withSlots(freed, nil, false)
		total := 0
		for _, r := range freed {
			total += int(r.e.USZ)
		}
		Logf("WadAlign: %s: %d slot(s) its skins no longer use (%.1f MB) take its files first", p.label, len(freed), float64(total)/1e6)
	}

	unnamed := map[uint64]modEntry{}
	for _, f := range newFiles {
		if _, ok := modNames.names[f.ph]; !ok {
			unnamed[f.ph] = f
		}
	}
	for _, it := range others {
		if _, ok := modNames.names[it.f.ph]; !ok {
			unnamed[it.f.ph] = it.f
		}
	}
	if len(unnamed) > 0 {
		wanted := map[uint64]bool{}
		for h := range unnamed {
			wanted[h] = true
		}
		for _, data := range modBins {
			for _, at := range hashOffsets(data, wanted) {
				modNames.set(at.hash, hashName(at.hash, unnamed[at.hash].data))
			}
		}
	}

	namesOf := func(wad string, ph uint64) ([]gameRef, []string, error) {
		var refs []gameRef
		var texts []string
		ws := []string{wad}
		if base := baseWad(wad); base != "" && base != wad {
			ws = append(ws, base)
		}
		for _, w := range ws {
			idx, err := p.binIndexOf(w)
			if err != nil {
				return nil, nil, err
			}
			for _, r := range idx[ph] {
				refs = append(refs, gameRef{w, r.bin})
				texts = append(texts, r.text)
			}
		}
		return refs, texts, nil
	}

	var groups sameBytes[located]
	for _, it := range others {
		groups.add(it.f.data, it)
	}
	gameRefs := map[gameRef]bool{}
	type toHost struct {
		data  []byte
		moved []namedItem
	}
	var hostQueue []toHost
	writtenAt := map[slotKey][]byte{}
	var unplaced []located
	var firsts []modEntry
	for _, k := range groups.order {
		firsts = append(firsts, groups.m[k][0].f)
	}
	replacedCopies, err := p.gameCopies(firsts, copyWads, mine)
	if err != nil {
		return err
	}
	lendable := p.lendable()
	for _, k := range groups.order {
		if err := b.check(); err != nil {
			return err
		}
		group := groups.m[k]
		data := group[0].f.data
		var named []namedItem
		for _, it := range group {
			refs, texts, err := namesOf(it.wad, it.f.ph)
			if err != nil {
				return err
			}
			name := ""
			if len(texts) > 0 {
				name = texts[0]
			}
			if name == "" {
				name = modNames.names[it.f.ph]
			}
			named = append(named, namedItem{name, it, refs})
		}
		inPlace := func(it located, thorough bool, payload []byte) (bool, error) {
			here := data
			if payload != nil {
				here = payload
			}
			key := slotKey{wadKey(it.wad), it.f.ph}
			mk := fmt.Sprintf("mod|file|%d", it.f.ph)
			if blocked[key] {
				if it.slot.Type != entryRaw || it.slot.Dup != 0 || targets.slots[it.wad].shared[it.slot.Off] {
					return false, nil
				}
				if !p.take(it.wad, it.f.ph) {
					return false, nil
				}
				err := p.write(it.wad, it.slot, here, mk, 100, false)
				if isFit(err) {
					delete(p.usedSlots, key)
					return false, nil
				}
				return err == nil, err
			}
			at := slotKey{wadKey(it.wad), uint64(it.slot.Off)}
			if prev, ok := writtenAt[at]; ok && bytes.Equal(prev, here) {
				return p.take(it.wad, it.f.ph), nil
			}
			if fits(it.slot, here) && p.take(it.wad, it.f.ph) {
				err := p.write(it.wad, it.slot, here, mk, 100, thorough)
				if err == nil {
					writtenAt[at] = here
					return true, nil
				}
				if !isFit(err) {
					return false, err
				}
				delete(p.usedSlots, key)
			}
			return false, nil
		}

		for _, n := range named {
			if n.name != "" {
				continue
			}
			ok, err := inPlace(n.it, false, nil)
			if err == nil && !ok {
				ok, err = inPlace(n.it, true, nil)
			}
			if err != nil {
				return err
			}
			if ok {
				continue
			}
			texture.SmallerTextures(data, func(smaller []byte, w, h int) bool {
				ok, err = inPlace(n.it, false, smaller)
				if ok {
					Logf("WadAlign: %s: texture %#016x too big for its slot: written at %dx%d (at a lower resolution)", p.label, n.it.f.ph, w, h)
				}
				return err == nil && !ok
			})
			if err != nil {
				return err
			}
			if !ok {
				unplaced = append(unplaced, n.it)
			}
		}
		var moved []namedItem
		for _, n := range named {
			if n.name != "" {
				moved = append(moved, n)
			}
		}
		if len(moved) == 0 {
			continue
		}
		if c, ok := replacedCopies[group[0].f.ph]; ok {
			copyName, err := p.gameName(c.wad, c.ph)
			if err != nil {
				return err
			}
			if copyName != "" && !p.usedSlots[slotKey{wadKey(c.wad), c.ph}] {
				p.reserve(c.wad, c.ph)
				for _, m := range moved {
					redirects[m.it.f.ph] = copyName
					for _, r := range m.refs {
						gameRefs[r] = true
					}
				}
				Logf("WadAlign: %s: %d of its files are the game's %s: pointed there", p.label, len(moved), copyName)
				continue
			}
		}
		order := append([]namedItem{}, moved...)
		sort.SliceStable(order, func(i, j int) bool {
			a, c := order[i], order[j]
			la, lc := lendable[slotKey{wadKey(a.it.wad), a.it.f.ph}], lendable[slotKey{wadKey(c.it.wad), c.it.f.ph}]
			if la != lc {
				return !la
			}
			if a.it.slot.CSZ != c.it.slot.CSZ {
				return a.it.slot.CSZ < c.it.slot.CSZ
			}
			return len(a.name) < len(c.name)
		})
		home := -1
		for i, n := range order {
			ok, err := inPlace(n.it, false, nil)
			if err != nil {
				return err
			}
			if ok {
				home = i
				break
			}
		}
		if home < 0 {
			hosted := data
			if head(data, 4) == "TEX\x00" {
				if dds := texture.TexAsDDS(data); dds != nil {
					hosted = dds
				}
			}
			hostQueue = append(hostQueue, toHost{hosted, moved})
			continue
		}
		for _, m := range moved {
			if m.it.f.ph != order[home].it.f.ph {
				redirects[m.it.f.ph] = order[home].name
				for _, r := range m.refs {
					gameRefs[r] = true
				}
			}
		}
	}
	for _, it := range unplaced {
		Logf("WadAlign: %s: left out %#016x: it does not fit and nothing names it", p.label, it.f.ph)
	}

	var newGroups sameBytes[modEntry]
	for _, f := range newFiles {
		newGroups.add(f.data, f)
	}
	var toMeasure [][]byte
	type hostJob struct {
		data  []byte
		group []modEntry
		moved []namedItem
	}
	var hosting []hostJob
	var newBins [][]modEntry
	for _, k := range newGroups.order {
		g := newGroups.m[k]
		if head(g[0].data, 4) == "PROP" {
			newBins = append(newBins, g)
			continue
		}
		hosting = append(hosting, hostJob{g[0].data, g, nil})
		for _, f := range g {
			if modNames.names[f.ph] != "" {
				toMeasure = append(toMeasure, g[0].data)
				break
			}
		}
	}
	if err := p.measure(toMeasure); err != nil {
		return err
	}
	for _, h := range hostQueue {
		hosting = append(hosting, hostJob{h.data, nil, h.moved})
	}
	sort.SliceStable(hosting, func(i, j int) bool {
		ki, kj := hostKind(hosting[i].data), hostKind(hosting[j].data)
		if ki != kj {
			return ki < kj
		}
		return len(hosting[i].data) > len(hosting[j].data)
	})
	leftOut := 0
	for _, job := range hosting {
		if err := b.check(); err != nil {
			return err
		}
		if job.moved != nil {
			name := job.moved[0].name
			host, err := p.hostFile(job.data, "mod|file", name, "")
			if err == nil && host == "" {
				host, err = p.hostSmaller(job.data, "mod|file", name, "")
			}
			if err != nil {
				return err
			}
			if host == "" {
				Logf("WadAlign: %s: left out %s and %d more (%d B): no slot holds them", p.label, name, len(job.moved)-1, len(job.data))
				continue
			}
			for _, m := range job.moved {
				redirects[m.it.f.ph] = host
				for _, r := range m.refs {
					gameRefs[r] = true
				}
			}
			continue
		}
		first := ""
		for _, f := range job.group {
			if n := modNames.names[f.ph]; n != "" {
				first = n
				break
			}
		}
		if first == "" {
			leftOut += len(job.group)
			continue
		}
		host, err := p.hostFile(job.data, "mod|new", first, extOf(first))
		if err == nil && host == "" {
			host, err = p.hostSmaller(job.data, "mod|new", first, extOf(first))
		}
		if err != nil {
			return err
		}
		if host == "" {
			Logf("WadAlign: %s: left out %s (%d B): no slot holds it", p.label, first, len(job.data))
			continue
		}
		for _, f := range job.group {
			if modNames.names[f.ph] != "" {
				redirects[f.ph] = host
			}
		}
	}
	for _, g := range newBins {
		if err := b.check(); err != nil {
			return err
		}
		first := ""
		for _, f := range g {
			if n := modNames.names[f.ph]; n != "" {
				first = n
				break
			}
		}
		if first == "" {
			leftOut += len(g)
			continue
		}
		data, err := repointed(g[0].data, redirects)
		if err != nil {
			return err
		}
		host, err := p.hostFile(data, "mod|new", first, extOf(first))
		if err != nil {
			return err
		}
		if host == "" {
			Logf("WadAlign: %s: left out %s (%d B): no slot holds it", p.label, first, len(data))
			continue
		}
		for _, f := range g {
			if modNames.names[f.ph] != "" {
				redirects[f.ph] = host
			}
		}
	}

	replaced := map[slotKey]bool{}
	for _, it := range bins {
		data, err := repointed(it.f.data, redirects)
		if err != nil {
			return err
		}
		if err := p.placeBin(it.wad, it.f.ph, it.slot, data); err != nil {
			return err
		}
		replaced[slotKey{wadKey(it.wad), it.f.ph}] = true
	}
	if len(redirects) > 0 {
		refs := make([]gameRef, 0, len(gameRefs))
		for r := range gameRefs {
			refs = append(refs, r)
		}
		sort.Slice(refs, func(i, j int) bool {
			if refs[i].wad != refs[j].wad {
				return refs[i].wad < refs[j].wad
			}
			return refs[i].bin < refs[j].bin
		})
		for _, r := range refs {
			if replaced[slotKey{wadKey(r.wad), r.bin}] {
				continue
			}
			ws, err := b.slots(r.wad)
			if err != nil {
				return err
			}
			slot, _ := ws.toc.get(r.bin)
			var original []byte
			if p.isMapBin(r.wad, r.bin) && p.mapBin != nil {
				original = p.mapBin.current
			} else {
				chunk, err := readAt(r.wad, slot.Off, slot.CSZ)
				if err != nil {
					return err
				}
				if original, err = decompress(chunk); err != nil {
					return err
				}
			}
			data, err := repointed(original, redirects)
			if err != nil {
				return err
			}
			if bytes.Equal(data, original) {
				continue
			}
			if p.isMapBin(r.wad, r.bin) {
				if err := p.setMapBin(r.wad, r.bin, data); err != nil {
					return err
				}
			} else if err := p.placeBin(r.wad, r.bin, slot, data); err != nil {
				return err
			}
			replaced[slotKey{wadKey(r.wad), r.bin}] = true
		}
	}
	if err := p.finish(); err != nil {
		return err
	}
	if len(p.chunks) == 0 && !p.mapRebuilt {
		own := map[slotKey]bool{}
		for _, it := range items {
			own[slotKey{wadKey(it.wad), it.f.ph}] = true
		}
		all := len(own) > 0 && len(newFiles) == 0
		for k := range own {
			all = all && p.heldByOthers[k]
		}
		if all {
			return errors.New("the packages placed before it change all of its files")
		}
		return errors.New("none of its files could be placed")
	}
	Logf("WadAlign: placed %s: %d slot(s), %d file(s) moved", p.label, len(p.chunks), len(redirects))
	return nil
}

func (p *modPlacer) sharedByAll(items []located, targets *targetWads, blocked map[slotKey]bool) map[slotKey]bool {
	mine := map[slotKey][]byte{}
	for _, it := range items {
		mine[slotKey{wadKey(it.wad), it.f.ph}] = it.f.data
	}
	sharers := map[slotKey][]uint64{}
	free := map[slotKey]bool{}
	for _, it := range items {
		key := slotKey{wadKey(it.wad), it.f.ph}
		if !blocked[key] || it.slot.Type != entryZstd {
			continue
		}
		ws := targets.slots[it.wad]
		if !ws.shared[it.slot.Off] {
			continue
		}
		at := slotKey{wadKey(it.wad), uint64(it.slot.Off)}
		if _, ok := sharers[at]; !ok {
			for _, e := range ws.toc.entries {
				if e.Off == it.slot.Off {
					sharers[at] = append(sharers[at], e.Hash)
				}
			}
		}
		all := true
		for _, ph := range sharers[at] {
			d, ok := mine[slotKey{at.wad, ph}]
			all = all && ok && bytes.Equal(d, it.f.data)
		}
		if all {
			free[key] = true
		}
	}
	return free
}

func (p *modPlacer) inTheGamesFormat(items []located) ([]located, error) {
	out := make([]located, 0, len(items))
	converted := 0
	for _, it := range items {
		if len(it.f.data) > int(it.slot.USZ) && it.slot.Type == entryZstd {
			info, ok := texture.ParseTexHeader(it.f.data)
			if ok && info.Format == texture.TexBGRA8 && !info.Mipmaps {
				if err := p.b.check(); err != nil {
					return nil, err
				}
				var own []byte
				if chunk, err := readAt(it.wad, it.slot.Off, it.slot.CSZ); err == nil {
					own = startsWith(chunk, texture.TexHeaderSize)
				}
				game, ok := texture.ParseTexHeader(own)
				if ok && game == (texture.TexHeader{Width: info.Width, Height: info.Height, Format: texture.TexDXT5}) {
					if smaller := texture.BGRATexAsDXT5(it.f.data, own); smaller != nil && len(smaller) == int(it.slot.USZ) {
						it.f = modEntry{it.f.wad, it.f.ph, smaller}
						converted++
					}
				}
			}
		}
		out = append(out, it)
	}
	if converted > 0 {
		Logf("WadAlign: %s: %d texture(s) stored uncompressed are written in the game's own format (DXT5)", p.label, converted)
	}
	return out, nil
}

func repointed(data []byte, redirects map[uint64]string) ([]byte, error) {
	if len(redirects) == 0 || head(data, 4) != "PROP" {
		return data, nil
	}
	pb, err := propbin.Parse(data)
	if err != nil {
		return nil, err
	}
	found, _ := pathStrings(data, noCheck)
	wanted := map[uint64]bool{}
	for h := range redirects {
		wanted[h] = true
	}
	fileValues := hashOffsets(data, wanted)
	moves := len(fileValues) > 0
	for _, s := range found {
		_, ok := redirects[pathHash(s.text)]
		moves = moves || ok
	}
	for _, d := range pb.Dependencies {
		_, ok := redirects[pathHash(string(d))]
		moves = moves || ok
	}
	if !moves {
		return data, nil
	}
	return repoint(data, pb, found, fileValues, redirects)
}

func repoint(data []byte, pb *propbin.PropBin, found []pathString, fileValues []hashAt, redirects map[uint64]string) ([]byte, error) {
	starts := make([]int, len(pb.Objects))
	pos := 0
	for i, blob := range pb.Objects {
		at := bytes.Index(data[max(pos, 0):], blob)
		if at >= 0 {
			at += max(pos, 0)
		}
		starts[i] = at
		pos = at + len(blob)
	}
	objectAt := func(at int) int {
		return sort.Search(len(starts), func(i int) bool { return starts[i] > at }) - 1
	}
	hit := map[int][]int{}
	texts := map[string][]byte{}
	for _, s := range found {
		h := pathHash(s.text)
		if to, ok := redirects[h]; ok && !strings.HasPrefix(to, "#") {
			texts[asciiLower([]byte(s.text))] = []byte(to)
			i := objectAt(s.at)
			if i >= 0 {
				hit[i] = append(hit[i], s.at-2-starts[i])
			}
		}
	}
	files := map[uint64]uint64{}
	for _, fv := range fileValues {
		files[fv.hash] = targetHash(redirects[fv.hash])
		i := objectAt(fv.at)
		if i >= 0 {
			hit[i] = append(hit[i], fv.at-starts[i])
		}
	}
	changed := false
	for i, d := range pb.Dependencies {
		to, ok := texts[asciiLower(d)]
		if !ok {
			var s string
			if s, ok = redirects[pathHash(string(d))]; ok {
				to = []byte(s)
			}
		}
		if ok {
			pb.Dependencies[i] = to
			changed = true
		}
	}
	strs := map[string]string{}
	for k, v := range texts {
		strs[k] = string(v)
	}
	var objs []int
	for i := range hit {
		objs = append(objs, i)
	}
	sort.Ints(objs)
	for _, i := range objs {
		blob := pb.Objects[i]
		targets := append([]int{}, hit[i]...)
		sort.Ints(targets)
		out := propbin.RewritePaths(blob, texts, files, targets)
		if out == nil {
			obj, err := propbin.DecodeObject(pb.Classes[i], blob)
			if err != nil {
				return nil, err
			}
			any := false
			for f := range obj.Fields {
				any = repointValue(&obj.Fields[f].Value, strs, files) || any
			}
			if any {
				if out, err = propbin.EncodeObject(obj); err != nil {
					return nil, err
				}
			}
		}
		if out != nil && !bytes.Equal(out, blob) {
			pb.Objects[i] = out
			changed = true
		}
	}
	if !changed {
		return data, nil
	}
	return pb.Bytes(), nil
}

func repointValue(v *propbin.Value, strs map[string]string, files map[uint64]uint64) bool {
	switch {
	case v.Kind == propbin.KindString:
		if to := strs[asciiLower(v.Raw)]; to != "" {
			v.Raw = []byte(to)
			return true
		}
		return false
	case v.Kind == propbin.KindFile:
		if to, ok := files[binary.LittleEndian.Uint64(v.Raw)]; ok {
			v.Raw = binary.LittleEndian.AppendUint64(nil, to)
			return true
		}
		return false
	case v.Kind.IsList() || v.Kind == propbin.KindOption:
		hit := false
		for i := range v.Items {
			hit = repointValue(&v.Items[i], strs, files) || hit
		}
		return hit
	case v.Kind == propbin.KindMap:
		hit := false
		for i := range v.Pairs {
			k := repointValue(&v.Pairs[i].Key, strs, files)
			hit = repointValue(&v.Pairs[i].Value, strs, files) || k || hit
		}
		return hit
	case v.Kind.IsStruct() && v.Struct != nil:
		hit := false
		for i := range v.Struct.Fields {
			hit = repointValue(&v.Struct.Fields[i].Value, strs, files) || hit
		}
		return hit
	}
	return false
}
