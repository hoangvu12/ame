package wadalign

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// Logf receives the build's notes on what it placed and left out.
var Logf = func(format string, args ...any) {}

// ErrCancelled means the build was called off.
var ErrCancelled = errors.New("wadalign: build cancelled")

// ErrGameFilesPatched means a game WAD still holds a patch that nothing
// records; building on it would save the patch's bytes as the game's.
var ErrGameFilesPatched = errors.New("wadalign: a game file still holds a patch")

var globalBorrowSlots = []string{
	"ASSETS/UX/TFT/Mograph/Playbooks/Champions/Legend_FullScreen_AurelionSol_2048.tex",
	"ASSETS/UX/TFT/Mograph/Playbooks/Champions/Legend_FullScreen_TwistedFate_2048.tex",
	"ASSETS/UX/TFT/Mograph/Playbooks/Champions/Legend_FullScreen_TahmKench_2048.tex",
	"ASSETS/UX/TFT/Mograph/Playbooks/Champions/Legend_FullScreen_LeeSin_2048.tex",
	"ASSETS/UX/TFT/Mograph/Playbooks/Champions/Legend_FullScreen_Caitlyn_2048.tex",
	"ASSETS/Maps/Particles/TFT/Booms/UnboundLeblanc_Coven/PetStyleTwoLeblanc_Coven_Boom_AlterEgo.skn",
	"ASSETS/Maps/Particles/TFT/Booms/Chibi_Leesin_DragonFist/PetChibiLeeSin_DragonFist_Boom_ANM2.skn",
	"ASSETS/Maps/Particles/TFT/Zooms/Portal2_Worlds2025/TFT_Portal2_Worlds2025_Yunara_Ani_ZoomArrive.skn",
	"ASSETS/Loot/Companions/Ghosty/Loot_Ghosty_Sentinel_Sentinel1_Tier1.tex",
	"ASSETS/Loot/Companions/Buglet/Loot_Buglet_Sentinel_Sentinel1_Tier1.tex",
	"ASSETS/Loot/Companions/Gargoyle/Loot_Gargoyle_Sentinel_Sentinel1_Tier1.tex",
	"ASSETS/Loot/Companions/SGPig/Loot_SGPig_Lovestruck_Tier3.tex",
	"ASSETS/Loot/Companions/SGPig/Loot_SGPig_Firecracker_Tier3.tex",
	"ASSETS/Loot/Companions/SGPig/Loot_SGPig_Fuwa_Tier3.tex",
}

type donor struct{ wad, path string }

var mapEventsDonors = map[int][]donor{
	11: {
		{"Maps/Shipping/Map11.wad.client", "assets/sounds/wwise2016/sfx/shared/mode_ruby_global_sfx_events.bnk"},
		{"Maps/Shipping/Map11.wad.client", "assets/sounds/wwise2016/sfx/shared/items_sightward_skin09_events.bnk"},
		{"Maps/Shipping/Map11.wad.client", "assets/sounds/wwise2016/sfx/shared/env_map11_bloom2025_events.bnk"},
	},
	12: {
		{"Maps/Shipping/Map12.wad.client", "assets/sounds/wwise2016/sfx/shared/mode_jade_sfx_events.bnk"},
		{"Maps/Shipping/Map12.wad.client", "assets/sounds/wwise2016/sfx/shared/mode_slime2018_sfx_events.bnk"},
		{"Maps/Shipping/Map12.wad.client", "assets/sounds/wwise2016/sfx/shared/items_sightward_skin09_events.bnk"},
		{"Maps/Shipping/Map12.wad.client", "assets/sounds/wwise2016/sfx/shared/env_map11_bloom2025_events.bnk"},
		{"Maps/Shipping/Map12.wad.client", "assets/sounds/wwise2016/sfx/shared/env_map14_sfx_events.bnk"},
	},
}

var sharedBankDonors = map[int][]donor{
	11: {{"Maps/Shipping/Map11.wad.client", "assets/sounds/wwise2016/sfx/shared/mus_map11_seasonal_25s1_boba_events.bnk"}},
	12: {{"Maps/Shipping/Map12.{locale}.wad.client", "assets/sounds/wwise2016/vo/en_us/shared/npc_map12_bilgewater_vo_events.bnk"}},
}

var voLocales = []string{"fr_FR", "de_DE", "es_ES", "it_IT", "ko_KR", "ja_JP", "zh_CN", "pt_BR", "ru_RU", "pl_PL", "tr_TR"}

var customSkinAssets = [][]byte{[]byte("DDS "), []byte("TEX\x00"), []byte("r3d2Mesh"), []byte("r3d2sklt"), []byte("r3d2anmd"), []byte("r3d2canm")}

var (
	skinPathRe   = regexp.MustCompile(`(?i)[A-Za-z0-9_/.\-]{8,180}\.(?:bin|skn|skl|bnk|wpk|tex|dds)`)
	mapBankRe    = regexp.MustCompile(`[A-Za-z0-9_/.\-]{8,200}\.bnk`)
	localeWadRe  = regexp.MustCompile(`(?i)^(.+)\.([a-z]{2}_[a-z]{2})\.wad\.client$`)
	errNotASkin  = errors.New("not a skin package")
	errPackageGD = errors.New("its GameData edits are not supported yet")
)

type modFile struct {
	wad  string
	data []byte
}

type orderedFiles struct {
	order []uint64
	files map[uint64]modFile
}

func (o *orderedFiles) set(ph uint64, f modFile) {
	if _, ok := o.files[ph]; !ok {
		o.order = append(o.order, ph)
	}
	o.files[ph] = f
}

type skinPackage struct {
	champion string
	files    orderedFiles
}

type poolSlot struct {
	path string
	ph   uint64
	e    entry
}

type slotKey struct {
	wad string
	ph  uint64
}

type placedChunk struct {
	wad  string
	slot entry
	data []byte
}

type mapBin struct {
	wad     string
	slot    entry
	game    []byte
	current []byte
}

type wadSlots struct {
	toc    *toc
	shared map[uint32]bool
}

// Builder places skin packages in the game's WADs, all in one patch.
type Builder struct {
	finalDir     string
	championsDir string
	globalWad    string
	mapID        int
	cancelled    func() bool

	pool        []poolSlot
	usedPool    map[uint64]bool
	usedSlots   map[slotKey]bool
	chunksOrder []string
	chunksByWad map[string][]placedChunk
	wadPaths    map[string]string
	mapBin      *mapBin
	mapRebuilt  bool
	skins       []string
	slotCache   map[string]wadSlots
	wadsByName  map[string]string
	hosts       *hostPool
}

// NewBuilder reads the game in finalDir (its DATA/FINAL folder). mapID is the
// game's map (0 when unknown): sound banks only find lent slots on Summoner's
// Rift and ARAM. cancelled, when it returns true, stops the build.
func NewBuilder(finalDir string, mapID int, cancelled func() bool) (*Builder, error) {
	finalDir, err := filepath.Abs(finalDir)
	if err != nil {
		return nil, err
	}
	b := &Builder{
		finalDir:     finalDir,
		championsDir: filepath.Join(finalDir, "Champions"),
		globalWad:    filepath.Join(finalDir, "Global.wad.client"),
		mapID:        mapID,
		cancelled:    cancelled,
		usedPool:     map[uint64]bool{},
		usedSlots:    map[slotKey]bool{},
		chunksByWad:  map[string][]placedChunk{},
		wadPaths:     map[string]string{},
		slotCache:    map[string]wadSlots{},
	}
	global, err := readTOC(b.globalWad)
	if err != nil {
		return nil, err
	}
	for _, p := range globalBorrowSlots {
		ph := pathHash(p)
		if e, ok := global.get(ph); ok && e.Type == entryZstd && e.Dup == 0 {
			b.pool = append(b.pool, poolSlot{p, ph, e})
		}
	}
	return b, nil
}

func (b *Builder) check() error {
	if b.cancelled != nil && b.cancelled() {
		return ErrCancelled
	}
	return nil
}

// Skins names the packages placed so far.
func (b *Builder) Skins() []string {
	return b.skins
}

func (b *Builder) slots(path string) (wadSlots, error) {
	key := wadKey(path)
	if s, ok := b.slotCache[key]; ok {
		return s, nil
	}
	t, err := readTOC(path)
	if err != nil {
		return wadSlots{}, err
	}
	seen := map[uint32]int{}
	for _, e := range t.entries {
		seen[e.Off]++
	}
	s := wadSlots{toc: t, shared: map[uint32]bool{}}
	for off, n := range seen {
		if n > 1 {
			s.shared[off] = true
		}
	}
	b.slotCache[key] = s
	return s, nil
}

// Add places one package. It returns nil when the package was placed; any
// other error leaves the patch as it was (ErrCancelled and
// ErrGameFilesPatched stop the whole build).
func (b *Builder) Add(packagePath string) error {
	if err := b.check(); err != nil {
		return err
	}
	label := filepath.Base(packagePath)
	placed, err := b.placePackage(packagePath, label)
	if err == nil {
		err = b.overlapsPlaced(placed.chunks)
	}
	if err != nil {
		if errors.Is(err, ErrCancelled) || errors.Is(err, ErrGameFilesPatched) {
			return err
		}
		Logf("WadAlign: left out %s: %v", label, err)
		return err
	}
	for _, c := range placed.chunks {
		key := wadKey(c.wad)
		if _, ok := b.chunksByWad[key]; !ok {
			b.chunksOrder = append(b.chunksOrder, key)
			b.wadPaths[key] = c.wad
		}
		b.chunksByWad[key] = append(b.chunksByWad[key], placedChunk{c.wad, c.slot, c.data})
	}
	b.usedPool, b.usedSlots, b.mapBin = placed.usedPool, placed.usedSlots, placed.mapBin
	b.mapRebuilt = b.mapRebuilt || placed.mapRebuilt
	b.skins = append(b.skins, label)
	return nil
}

func (b *Builder) overlapsPlaced(chunks []placedChunk) error {
	byWad := map[string][]placedChunk{}
	for _, c := range chunks {
		k := wadKey(c.wad)
		if byWad[k] == nil {
			byWad[k] = append([]placedChunk(nil), b.chunksByWad[k]...)
		}
		byWad[k] = append(byWad[k], c)
	}
	for _, cs := range byWad {
		if off, ok := firstOverlap(cs); ok {
			return fmt.Errorf("%s: two of its chunks overlap at %d", filepath.Base(cs[0].wad), off)
		}
	}
	return nil
}

func firstOverlap(chunks []placedChunk) (uint32, bool) {
	sort.SliceStable(chunks, func(i, j int) bool { return chunks[i].slot.Off < chunks[j].slot.Off })
	for i := 1; i < len(chunks); i++ {
		if chunks[i-1].slot.Off+chunks[i-1].slot.CSZ > chunks[i].slot.Off {
			return chunks[i].slot.Off, true
		}
	}
	return 0, false
}

func (b *Builder) placePackage(path, label string) (*placement, error) {
	if err := b.rejectGameData(path); err != nil {
		return nil, err
	}
	pkg, err := readPackage(path)
	switch {
	case err == nil:
		placed, err := b.place(pkg, label)
		if err == nil || errors.Is(err, ErrCancelled) || errors.Is(err, ErrGameFilesPatched) {
			return placed, err
		}
		Logf("WadAlign: %s: not a skin the skin rules place (%v): placed as a mod", label, err)
	case !errors.Is(err, errNotASkin):
		return nil, err
	}
	return b.placeMod(path, label)
}

func (b *Builder) placeMod(path, label string) (*placement, error) {
	files, err := readModFiles(path, b.check)
	if err != nil {
		return nil, err
	}
	for _, deferHosts := range []bool{true, false} {
		p, err := b.newModPlacer(label, deferHosts)
		if err != nil {
			return nil, err
		}
		err = p.place(files)
		if deferHosts && errors.Is(err, errDeferredMisfit) {
			Logf("WadAlign: %s: placed again file by file (%v)", label, err)
			continue
		}
		if err != nil {
			return nil, err
		}
		return &placement{p.chunks, p.usedPool, p.usedSlots, p.mapBin, p.mapRebuilt}, nil
	}
	return nil, errDeferredMisfit
}

func (b *Builder) rejectGameData(path string) error {
	files, done, err := pkgFiles(path)
	if err != nil {
		return err
	}
	defer done()
	for _, f := range files {
		name := strings.ToLower(strings.ReplaceAll(f.name, "\\", "/"))
		if strings.HasPrefix(name, "meta/game_data/") && strings.HasSuffix(name, "/game_data.yaml") {
			return errPackageGD
		}
	}
	return nil
}

func layerOrder(files []pkgFile) map[string]int {
	var info struct {
		Layers map[string]struct {
			Priority int
		}
	}
	for _, f := range files {
		if !strings.EqualFold(strings.ReplaceAll(f.name, "\\", "/"), "META/info.json") {
			continue
		}
		if raw, err := f.read(); err == nil {
			json.Unmarshal(bytes.TrimPrefix(raw, []byte("\xef\xbb\xbf")), &info)
		}
		break
	}
	type layer struct {
		name     string
		priority int
	}
	var layers []layer
	for name, l := range info.Layers {
		layers = append(layers, layer{name, l.Priority})
	}
	sort.Slice(layers, func(i, j int) bool {
		bi, bj := !strings.EqualFold(layers[i].name, "base"), !strings.EqualFold(layers[j].name, "base")
		if bi != bj {
			return !bi
		}
		if layers[i].priority != layers[j].priority {
			return layers[i].priority < layers[j].priority
		}
		return layers[i].name < layers[j].name
	})
	rank := map[string]int{}
	for i, l := range layers {
		rank[strings.ToLower(l.name)] = i
	}
	return rank
}

func readPackage(path string) (*skinPackage, error) {
	files, done, err := pkgFiles(path)
	if err != nil {
		return nil, fmt.Errorf("not a readable skin package (%v)", err)
	}
	defer done()
	rank := layerOrder(files)
	type found struct {
		rank  int
		layer string
		file  pkgFile
	}
	var wads []found
	for _, f := range files {
		if !strings.HasSuffix(strings.ToLower(f.name), ".wad.client") {
			continue
		}
		parts := strings.Split(strings.ReplaceAll(f.name, "\\", "/"), "/")
		folder := "wad"
		if len(parts) > 1 {
			folder = strings.ToLower(parts[0])
		}
		layer := folder
		if folder == "wad" {
			layer = "base"
		} else if strings.HasPrefix(folder, "wad_") {
			layer = folder[4:]
		}
		r, ok := rank[layer]
		if !ok {
			r = len(rank) + 1
			if layer == "base" {
				r = 0
			}
		}
		wads = append(wads, found{r, layer, f})
	}
	sort.SliceStable(wads, func(i, j int) bool {
		if wads[i].rank != wads[j].rank {
			return wads[i].rank < wads[j].rank
		}
		if wads[i].layer != wads[j].layer {
			return wads[i].layer < wads[j].layer
		}
		return wads[i].file.name < wads[j].file.name
	})
	type wadData struct {
		name string
		raw  []byte
		toc  *toc
	}
	var read []wadData
	hashes := map[uint64]bool{}
	for _, w := range wads {
		raw, err := w.file.read()
		if err != nil {
			return nil, fmt.Errorf("not a readable skin package (%v)", err)
		}
		t, err := tocOfData(raw)
		if err != nil {
			return nil, fmt.Errorf("not a readable skin package (%v)", err)
		}
		name := filepath.Base(strings.ReplaceAll(w.file.name, "\\", "/"))
		read = append(read, wadData{name, raw, t})
		for _, e := range t.entries {
			hashes[e.Hash] = true
		}
	}
	champion := ""
	for _, w := range read {
		stem := strings.SplitN(w.name, ".", 2)[0]
		if hashes[pathHash("data/characters/"+stem+"/skins/skin0.bin")] {
			champion = stem
			break
		}
	}
	if champion == "" {
		return nil, errNotASkin
	}
	pkg := &skinPackage{champion: champion, files: orderedFiles{files: map[uint64]modFile{}}}
	for _, w := range read {
		for _, e := range w.toc.entries {
			data, err := readEntry(w.raw, e)
			if err != nil {
				return nil, fmt.Errorf("not a readable skin package (%v)", err)
			}
			pkg.files.set(e.Hash, modFile{w.name, data})
		}
	}
	return pkg, nil
}

type placement struct {
	chunks     []placedChunk
	usedPool   map[uint64]bool
	usedSlots  map[slotKey]bool
	mapBin     *mapBin
	mapRebuilt bool
}

type placeState struct {
	b         *Builder
	label     string
	champion  string
	champWad  string
	champTOC  *toc
	usedPool  map[uint64]bool
	usedSlots map[slotKey]bool
	chunks    []placedChunk
}

func (s *placeState) allocGlobalSlot(minUSZ, minCSZ int) (poolSlot, error) {
	var cands []poolSlot
	for _, p := range s.b.pool {
		if !s.usedPool[p.ph] && int(p.e.USZ) >= minUSZ && prefixBudget(int(p.e.CSZ)) >= minCSZ {
			cands = append(cands, p)
		}
	}
	if len(cands) == 0 {
		return poolSlot{}, fmt.Errorf("no unused Global.wad.client slot fits usz>=%d, csz>=%d", minUSZ, minCSZ)
	}
	sort.Slice(cands, func(i, j int) bool {
		a, c := cands[i], cands[j]
		if a.e.USZ != c.e.USZ {
			return a.e.USZ < c.e.USZ
		}
		if a.e.CSZ != c.e.CSZ {
			return a.e.CSZ < c.e.CSZ
		}
		if a.path != c.path {
			return a.path < c.path
		}
		return a.ph < c.ph
	})
	s.usedPool[cands[0].ph] = true
	return cands[0], nil
}

func (s *placeState) freeSlot(path string, ph uint64, size int) (entry, bool) {
	if _, err := os.Stat(path); err != nil {
		return entry{}, false
	}
	ws, err := s.b.slots(path)
	if err != nil {
		return entry{}, false
	}
	e, ok := ws.toc.get(ph)
	if ok && e.Type == entryZstd && e.Dup == 0 && !ws.shared[e.Off] && !s.usedSlots[slotKey{wadKey(path), ph}] && int(e.USZ) >= size {
		return e, true
	}
	return entry{}, false
}

func (s *placeState) take(path string, ph uint64) error {
	k := slotKey{wadKey(path), ph}
	if s.usedSlots[k] {
		return fmt.Errorf("another skin in this game already uses %s's slot %#016x", filepath.Base(path), ph)
	}
	s.usedSlots[k] = true
	return nil
}

func (s *placeState) hostInGlobal(raw []byte, maxParts int, keyKind string) ([]string, error) {
	var hosts []struct {
		part []byte
		slot poolSlot
	}
	for n := 1; n <= maxParts && hosts == nil; n++ {
		parts, err := splitProp(raw, n)
		if err != nil {
			return nil, err
		}
		taken := copySet(s.usedPool)
		var got []struct {
			part []byte
			slot poolSlot
		}
		for _, part := range parts {
			frame, err := makeFrame(part, 3, 0)
			if err != nil {
				return nil, err
			}
			slot, err := s.allocGlobalSlot(len(part)+21, len(frame)+64)
			if err != nil {
				got = nil
				break
			}
			got = append(got, struct {
				part []byte
				slot poolSlot
			}{part, slot})
		}
		if got == nil {
			s.usedPool = taken
			continue
		}
		hosts = got
	}
	if hosts == nil {
		return nil, fmt.Errorf("%d B does not fit Global's slots, even in %d parts", len(raw), maxParts)
	}
	var links []string
	for _, h := range hosts {
		padded, err := padPropExact(h.part, int(h.slot.e.USZ), 100)
		if err != nil {
			return nil, err
		}
		data, err := s.b.aligned(padded, h.slot.e, "Global|"+keyKind+"|"+strconv.FormatUint(h.slot.ph, 10), skinFrame(3))
		if err != nil {
			return nil, err
		}
		s.chunks = append(s.chunks, placedChunk{s.b.globalWad, h.slot.e, data})
		links = append(links, h.slot.path)
	}
	return links, nil
}

func linkStub(links []string) []byte {
	stub := []byte("PROP")
	stub = binary.LittleEndian.AppendUint32(stub, 3)
	stub = binary.LittleEndian.AppendUint32(stub, uint32(len(links)))
	for _, l := range links {
		stub = binary.LittleEndian.AppendUint16(stub, uint16(len(l)))
		stub = append(stub, l...)
	}
	return binary.LittleEndian.AppendUint32(stub, 0)
}

func copySet[K comparable](m map[K]bool) map[K]bool {
	out := make(map[K]bool, len(m))
	for k := range m {
		out[k] = true
	}
	return out
}

func hasPrefixFold(s, prefix string) bool {
	return len(s) >= len(prefix) && strings.EqualFold(s[:len(prefix)], prefix)
}

func (b *Builder) place(pkg *skinPackage, label string) (*placement, error) {
	champion := pkg.champion
	files := pkg.files
	s := &placeState{
		b: b, label: label, champion: champion,
		champWad:  filepath.Join(b.championsDir, champion+".wad.client"),
		usedPool:  copySet(b.usedPool),
		usedSlots: copySet(b.usedSlots),
	}
	mb := b.mapBin
	if _, err := os.Stat(s.champWad); err != nil {
		return nil, fmt.Errorf("the game has no %s.wad.client", champion)
	}
	ws, err := b.slots(s.champWad)
	if err != nil {
		return nil, err
	}
	s.champTOC = ws.toc
	locale := b.championLocale(champion)

	skin0Path := "data/characters/" + strings.ToLower(champion) + "/skins/skin0.bin"
	skin0PH := pathHash(skin0Path)
	anim0PH := pathHash("data/characters/" + strings.ToLower(champion) + "/animations/skin0.bin")
	var replOrder []string
	replacements := map[string]string{}
	replace := func(from, to string) {
		if _, ok := replacements[from]; !ok {
			replOrder = append(replOrder, from)
		}
		replacements[from] = to
	}

	champPrefix := strings.ToLower(champion) + "."
	foreign := 0
	for _, ph := range files.order {
		f := files.files[ph]
		if !hasPrefixFold(f.wad, champPrefix) {
			continue
		}
		for _, magic := range customSkinAssets {
			if bytes.HasPrefix(f.data, magic) {
				foreign++
				break
			}
		}
	}
	if foreign > 0 {
		return nil, fmt.Errorf("%d of its files are not a skin's (its own textures, meshes or effects)", foreign)
	}

	skin0Raw := files.files[skin0PH].data
	hashToPath := map[uint64]string{anim0PH: "DATA/Characters/" + champion + "/Animations/Skin0.bin"}
	for _, m := range skinPathRe.FindAll(skin0Raw, -1) {
		p := string(m)
		hashToPath[pathHash(p)] = p
		low := strings.ToLower(p)
		if strings.Contains(low, "/vo/en_us/") {
			for _, loc := range voLocales {
				hashToPath[pathHash(strings.ReplaceAll(low, "/vo/en_us/", "/vo/"+strings.ToLower(loc)+"/"))] = p
			}
		}
	}

	type bank struct {
		wad      string
		ph       uint64
		data     []byte
		origPath string
	}
	var banks, sharedBanks []bank
	type ownBin struct {
		ph   uint64
		data []byte
	}
	var ownBins []ownBin
	meshAt := map[uint32]uint64{}
	for _, ph := range files.order {
		f := files.files[ph]
		slot, ok := s.champTOC.get(ph)
		if !ok || !bytes.HasPrefix(f.data, sknMagic) || !hasPrefixFold(f.wad, champPrefix) {
			continue
		}
		_, named := hashToPath[ph]
		kept, taken := meshAt[slot.Off]
		if _, keptNamed := hashToPath[kept]; !taken || (named && !keptNamed) {
			meshAt[slot.Off] = ph
		}
	}
	for _, ph := range files.order {
		if ph == skin0PH {
			continue
		}
		f := files.files[ph]
		magic := f.data
		if len(magic) > 4 {
			magic = magic[:4]
		}
		origPath, named := hashToPath[ph]
		if !hasPrefixFold(f.wad, champPrefix) {
			if string(magic) == "BKHD" {
				sharedBanks = append(sharedBanks, bank{f.wad, ph, f.data, ""})
			}
			continue
		}
		_, inChamp := s.champTOC.get(ph)
		switch {
		case bytes.Equal(magic, sknMagic):
			slot, ok := s.champTOC.get(ph)
			if !ok {
				return nil, fmt.Errorf("mesh %#016x has no slot in %s.wad.client", ph, champion)
			}
			if meshAt[slot.Off] != ph {
				Logf("WadAlign: %s: left out mesh %#016x: the game stores it in the same bytes as mesh %#016x, which it keeps", label, ph, meshAt[slot.Off])
				continue
			}
			if err := s.take(s.champWad, ph); err != nil {
				return nil, err
			}
			trimmed, err := trimSknToFit(f.data, int(slot.USZ))
			if err != nil {
				return nil, err
			}
			data, err := b.aligned(trimmed, slot, champion+"|skn|"+strconv.FormatUint(ph, 10), skinFrame(19))
			if err != nil {
				return nil, err
			}
			s.chunks = append(s.chunks, placedChunk{s.champWad, slot, data})
		case string(magic) == "PROP" && !named && ph != anim0PH && inChamp:
			ownBins = append(ownBins, ownBin{ph, f.data})
		case string(magic) == "PROP":
			frame, err := makeFrame(f.data, 3, 0)
			if err != nil {
				return nil, err
			}
			g, err := s.allocGlobalSlot(len(f.data)+21, len(frame)+64)
			if err != nil {
				return nil, err
			}
			padded, err := padPropExact(f.data, int(g.e.USZ), 100)
			if err != nil {
				return nil, err
			}
			data, err := b.aligned(padded, g.e, "Global|prop|"+strconv.FormatUint(g.ph, 10), skinFrame(3))
			if err != nil {
				return nil, err
			}
			s.chunks = append(s.chunks, placedChunk{b.globalWad, g.e, data})
			if named {
				replace(origPath, g.path)
				replace("DATA/Characters/"+strings.ToLower(champion)+"/Animations/Skin0.bin", g.path)
			}
		case string(magic) == "BKHD":
			banks = append(banks, bank{f.wad, ph, f.data, origPath})
		}
	}

	movedOut := map[string]bool{}
	referenced := bytes.ToLower(skin0Raw)
	var champEvents []string
	for n := 0; n < 100; n++ {
		skin := "Base"
		if n > 0 {
			skin = "Skin" + strconv.Itoa(n)
		}
		for _, kind := range []string{"SFX", "MUS"} {
			champEvents = append(champEvents, fmt.Sprintf("ASSETS/Sounds/Wwise2016/SFX/Characters/%s/Skins/%s/%s_%s_%s_events.bnk", champion, skin, champion, skin, kind))
		}
	}
	type bankSlot struct {
		wad, target string
		ph          uint64
		slot        entry
	}
	bankSlots := func(wad, origPath string, size int) []bankSlot {
		var own, lent, onMap []donor
		if strings.EqualFold(wad, filepath.Base(s.champWad)) {
			own = []donor{{s.champWad, origPath}}
		}
		for _, p := range champEvents {
			low := strings.ToLower(p)
			if low != strings.ToLower(origPath) && (!bytes.Contains(referenced, []byte(low)) || movedOut[low]) {
				lent = append(lent, donor{s.champWad, p})
			}
		}
		for _, d := range mapEventsDonors[b.mapID] {
			onMap = append(onMap, donor{filepath.Join(b.finalDir, filepath.FromSlash(d.wad)), d.path})
		}
		var out []bankSlot
		for _, tier := range [][]donor{own, lent, onMap} {
			var rows []bankSlot
			for _, d := range tier {
				sph := pathHash(d.path)
				if e, ok := s.freeSlot(d.wad, sph, size); ok {
					rows = append(rows, bankSlot{d.wad, d.path, sph, e})
				}
			}
			sort.SliceStable(rows, func(i, j int) bool { return rows[i].slot.USZ < rows[j].slot.USZ })
			out = append(out, rows...)
		}
		return out
	}
	sort.SliceStable(banks, func(i, j int) bool { return len(banks[i].data) > len(banks[j].data) })
	for _, bk := range banks {
		if bk.origPath == "" {
			return nil, fmt.Errorf("bank %#016x: skin0.bin does not name it, so nothing would load it", bk.ph)
		}
		var host *bankSlot
		var data []byte
		for _, c := range bankSlots(bk.wad, bk.origPath, len(bk.data)) {
			d, err := b.alignedBnk(bk.data, c.slot, c.target, filepath.Base(c.wad)+"|bnk|"+strconv.FormatUint(c.ph, 10))
			var fit *fitError
			if errors.As(err, &fit) {
				continue
			}
			if err != nil {
				return nil, err
			}
			c := c
			host, data = &c, d
			break
		}
		if host == nil {
			Logf("WadAlign: %s: left out bank %s: no _events.bnk slot holds its %d B on map %d (the game's own sound plays)", label, bk.origPath, len(bk.data), b.mapID)
			continue
		}
		s.usedSlots[slotKey{wadKey(host.wad), host.ph}] = true
		s.chunks = append(s.chunks, placedChunk{host.wad, host.slot, data})
		if !strings.EqualFold(host.target, bk.origPath) {
			replace(bk.origPath, host.target)
			movedOut[strings.ToLower(bk.origPath)] = true
		}
	}

	if len(sharedBanks) > 0 && b.mapID == 0 {
		Logf("WadAlign: %s: left out its shared banks: the game's map is not known", label)
		sharedBanks = nil
	}
	if len(sharedBanks) > 0 {
		mapWad := filepath.Join(b.finalDir, "Maps", "Shipping", fmt.Sprintf("Map%d.wad.client", b.mapID))
		mapBinName := fmt.Sprintf("data/maps/shipping/map%d/map%d.bin", b.mapID, b.mapID)
		if mb == nil {
			mws, err := b.slots(mapWad)
			if err != nil {
				return nil, err
			}
			slot, ok := mws.toc.get(pathHash(mapBinName))
			if !ok {
				return nil, fmt.Errorf("%s has no %s", filepath.Base(mapWad), mapBinName)
			}
			chunk, err := readAt(mapWad, slot.Off, slot.CSZ)
			if err != nil {
				return nil, err
			}
			game, err := decompress(chunk)
			if err != nil {
				return nil, err
			}
			mb = &mapBin{mapWad, slot, game, game}
		}
		current := mb.current
		currentLow := bytes.ToLower(current)
		binPaths := map[uint64][]byte{}
		for _, m := range mapBankRe.FindAll(mb.game, -1) {
			binPaths[pathHash(string(m))] = m
		}
		asWritten := func(path string) []byte {
			folder, name := path, ""
			if i := strings.LastIndex(path, "/"); i >= 0 {
				folder, name = path[:i], path[i+1:]
			}
			if at := bytes.Index(currentLow, []byte(strings.ToLower(folder)+"/")); at >= 0 {
				return append(append([]byte{}, current[at:at+len(folder)+1]...), name...)
			}
			return []byte(folder + "/" + name)
		}
		newBin := current
		for _, bk := range sharedBanks {
			orig, ok := binPaths[bk.ph]
			if !ok {
				return nil, fmt.Errorf("%s bank %#016x: %s does not name it", bk.wad, bk.ph, mapBinName)
			}
			var hostWad string
			var hostPH uint64
			var hostSlot entry
			var target, data []byte
			for _, folder := range []string{filepath.Join(b.finalDir, "Maps", "Shipping"), b.finalDir, b.championsDir} {
				ownWad := filepath.Join(folder, bk.wad)
				own, ok := s.freeSlot(ownWad, bk.ph, len(bk.data))
				if !ok {
					continue
				}
				d, err := b.alignedBnk(bk.data, own, string(orig), bk.wad+"|bnk|"+strconv.FormatUint(bk.ph, 10))
				var fit *fitError
				if err != nil && !errors.As(err, &fit) {
					return nil, err
				}
				if err == nil {
					hostWad, hostPH, hostSlot, target, data = ownWad, bk.ph, own, orig, d
				}
				break
			}
			if hostWad == "" {
				for _, d := range sharedBankDonors[b.mapID] {
					rel := d.wad
					if strings.Contains(rel, "{locale}") {
						if locale == "" {
							continue
						}
						rel = strings.ReplaceAll(rel, "{locale}", locale)
					}
					t := asWritten(d.path)
					wadPath := filepath.Join(b.finalDir, filepath.FromSlash(rel))
					sph := pathHash(d.path)
					if len(t) != len(orig) {
						continue
					}
					slot, ok := s.freeSlot(wadPath, sph, len(bk.data))
					if !ok {
						continue
					}
					dd, err := b.alignedBnk(bk.data, slot, d.path, filepath.Base(wadPath)+"|bnk|"+strconv.FormatUint(sph, 10))
					var fit *fitError
					if errors.As(err, &fit) {
						continue
					}
					if err != nil {
						return nil, err
					}
					hostWad, hostPH, hostSlot, target, data = wadPath, sph, slot, t, dd
					break
				}
			}
			if hostWad == "" {
				Logf("WadAlign: %s: left out shared bank %s: no slot holds its %d B on map %d (the game's own sound plays)", label, orig, len(bk.data), b.mapID)
				continue
			}
			s.usedSlots[slotKey{wadKey(hostWad), hostPH}] = true
			s.chunks = append(s.chunks, placedChunk{hostWad, hostSlot, data})
			if !bytes.Equal(target, orig) {
				newBin = bytes.ReplaceAll(newBin, orig, target)
			}
		}
		mb = &mapBin{mb.wad, mb.slot, mb.game, newBin}
	}

	rewritten, err := replacePropStringValues(skin0Raw, replOrder, replacements)
	if err != nil {
		return nil, err
	}
	links, err := s.hostInGlobal(rewritten, 4, "skin0")
	if err != nil {
		return nil, fmt.Errorf("%s: %w", skin0Path, err)
	}
	stubSlot, _ := s.champTOC.get(skin0PH)
	if err := s.take(s.champWad, skin0PH); err != nil {
		return nil, err
	}
	stub, err := padPropExact(linkStub(links), int(stubSlot.USZ), 100)
	if err != nil {
		return nil, err
	}
	data, err := b.aligned(stub, stubSlot, champion+"|stub|"+strconv.FormatUint(skin0PH, 10), skinFrame(3))
	if err != nil {
		return nil, err
	}
	s.chunks = append(s.chunks, placedChunk{s.champWad, stubSlot, data})

	for _, ob := range ownBins {
		pool, slots, n := copySet(s.usedPool), copySet(s.usedSlots), len(s.chunks)
		slot, _ := s.champTOC.get(ob.ph)
		if err := s.placeOwnBin(ob.ph, ob.data, slot); err != nil {
			if errors.Is(err, ErrCancelled) {
				return nil, err
			}
			s.usedPool, s.usedSlots, s.chunks = pool, slots, s.chunks[:n]
			Logf("WadAlign: %s: left out BIN %#016x (another character's): %v", label, ob.ph, err)
		}
	}
	s.copyToMap()
	Logf("WadAlign: placed %s (%s): skin0.bin in %d Global slot(s), %d slot(s) in all", label, champion, len(links), len(s.chunks))
	return &placement{s.chunks, s.usedPool, s.usedSlots, mb, false}, nil
}

func (s *placeState) placeOwnBin(ph uint64, data []byte, slot entry) error {
	if err := s.take(s.champWad, ph); err != nil {
		return err
	}
	key := s.champion + "|bin|" + strconv.FormatUint(ph, 10)
	if padded, err := padPropExact(data, int(slot.USZ), 100); err == nil {
		out, err := s.b.aligned(padded, slot, key, skinFrame(3))
		if err == nil {
			s.chunks = append(s.chunks, placedChunk{s.champWad, slot, out})
			return nil
		}
		var fit *fitError
		if !errors.As(err, &fit) {
			return err
		}
	}
	count, err := propObjectCount(data)
	if err != nil {
		return err
	}
	links, err := s.hostInGlobal(data, min(4, count), "bin")
	if err != nil {
		return fmt.Errorf("%d B fit neither its slot nor Global's", len(data))
	}
	stub, err := padPropExact(linkStub(links), int(slot.USZ), 100)
	if err != nil {
		return err
	}
	out, err := s.b.aligned(stub, slot, s.champion+"|stub|"+strconv.FormatUint(ph, 10), skinFrame(3))
	if err != nil {
		return err
	}
	s.chunks = append(s.chunks, placedChunk{s.champWad, slot, out})
	return nil
}

// The game reads the map's copy of another character's files (Zed's shadow)
// instead of the champion's.
func (s *placeState) copyToMap() {
	if s.b.mapID == 0 {
		return
	}
	mapWad := filepath.Join(s.b.finalDir, "Maps", "Shipping", fmt.Sprintf("Map%d.wad.client", s.b.mapID))
	for _, c := range s.chunks {
		if c.wad != s.champWad {
			continue
		}
		twin, ok := s.freeSlot(mapWad, c.slot.Hash, int(c.slot.USZ))
		if !ok || twin.CSZ != c.slot.CSZ || twin.USZ != c.slot.USZ || twin.Ck != c.slot.Ck {
			continue
		}
		s.usedSlots[slotKey{wadKey(mapWad), c.slot.Hash}] = true
		s.chunks = append(s.chunks, placedChunk{mapWad, twin, c.data})
	}
}

func (b *Builder) championLocale(champion string) string {
	entries, err := os.ReadDir(b.championsDir)
	if err != nil {
		return ""
	}
	var locales []string
	prefix := strings.ToLower(champion) + "."
	for _, e := range entries {
		n := e.Name()
		low := strings.ToLower(n)
		if strings.HasPrefix(low, prefix) && strings.HasSuffix(low, ".wad.client") && low != strings.ToLower(champion)+".wad.client" {
			locales = append(locales, n[len(champion)+1:len(n)-len(".wad.client")])
		}
	}
	if len(locales) == 1 {
		return locales[0]
	}
	return ""
}

// Patch returns the patch of everything placed, checked against the game's
// WADs: every original slot must hold the game's own bytes.
func (b *Builder) Patch() (*Patch, error) {
	order := append([]string{}, b.chunksOrder...)
	byWad := map[string][]placedChunk{}
	paths := map[string]string{}
	for k, v := range b.chunksByWad {
		byWad[k] = append([]placedChunk{}, v...)
		paths[k] = b.wadPaths[k]
	}
	add := func(c placedChunk) {
		k := wadKey(c.wad)
		if _, ok := byWad[k]; !ok {
			order = append(order, k)
			paths[k] = c.wad
		}
		byWad[k] = append(byWad[k], c)
	}
	if mb := b.mapBin; mb != nil && !bytes.Equal(mb.current, mb.game) && b.mapRebuilt {
		chunks, err := b.placeMapBin()
		if err != nil {
			return nil, err
		}
		if chunks == nil {
			Logf("WadAlign: left out the map BIN's edits: no slots hold it")
		}
		for _, c := range chunks {
			add(c)
		}
	} else if mb != nil && !bytes.Equal(mb.current, mb.game) {
		data, err := b.aligned(mb.current, mb.slot, fmt.Sprintf("Map%d|bin", b.mapID), skinFrame(19))
		var fit *fitError
		switch {
		case errors.As(err, &fit):
			Logf("WadAlign: left out the map BIN's bank paths: %v", err)
		case err != nil:
			return nil, err
		default:
			add(placedChunk{mb.wad, mb.slot, data})
		}
	}
	globalKey := wadKey(b.globalWad)
	champions := wadKey(b.championsDir) + string(filepath.Separator)
	tier := func(k string) int {
		switch {
		case k == globalKey:
			return 0
		case strings.HasPrefix(k, champions):
			return 2
		}
		return 1
	}
	sort.SliceStable(order, func(i, j int) bool {
		if tier(order[i]) != tier(order[j]) {
			return tier(order[i]) < tier(order[j])
		}
		return order[i] < order[j]
	})
	p := &Patch{Skins: append([]string{}, b.skins...), FinalDir: b.finalDir}
	for _, k := range order {
		if err := b.check(); err != nil {
			return nil, err
		}
		src := paths[k]
		wp, err := checkedWad(src, byWad[k])
		if err != nil {
			return nil, err
		}
		p.Wads = append(p.Wads, wp)
	}
	return p, nil
}

func (b *Builder) placeMapBin() ([]placedChunk, error) {
	p, err := b.newModPlacer(fmt.Sprintf("Map%d BIN", b.mapID), true)
	if err != nil {
		return nil, err
	}
	ok, err := p.placeHosted(b.mapBin.wad, mapBinHash(b.mapID), b.mapBin.slot, b.mapBin.current)
	if err != nil || !ok {
		return nil, err
	}
	b.usedPool, b.usedSlots = p.usedPool, p.usedSlots
	return p.chunks, nil
}

func checkedWad(src string, chunks []placedChunk) (WadPatch, error) {
	head, raw, err := readHeadAndTOC(src)
	if err != nil {
		return WadPatch{}, err
	}
	st, err := os.Stat(src)
	if err != nil {
		return WadPatch{}, err
	}
	wp := WadPatch{Game: src, Size: st.Size(), TOCSHA256: sha256Hex(append(head, raw...))}
	if off, ok := firstOverlap(chunks); ok {
		return WadPatch{}, fmt.Errorf("%s: two chunks overlap at %d", src, off)
	}
	f, err := openUnpatchedGameFile(src)
	if err != nil {
		return WadPatch{}, err
	}
	defer f.Close()
	name := filepath.Base(src)
	for _, c := range chunks {
		orig := make([]byte, c.slot.CSZ)
		if _, err := f.ReadAt(orig, int64(c.slot.Off)); err != nil {
			return WadPatch{}, err
		}
		if len(c.data) != int(c.slot.CSZ) || xx3(c.data) != c.slot.Ck {
			return WadPatch{}, fmt.Errorf("%s: chunk at %d does not match its slot", src, c.slot.Off)
		}
		if xx3(orig) != c.slot.Ck {
			return WadPatch{}, fmt.Errorf("%s: the slot at %d does not hold the game's data", src, c.slot.Off)
		}
		if bytes.Equal(orig, c.data) || holdsPatch(orig) {
			return WadPatch{}, fmt.Errorf("%w (%s, slot at %d)", ErrGameFilesPatched, name, c.slot.Off)
		}
		wp.Slots = append(wp.Slots, SlotPatch{Off: c.slot.Off, CSZ: c.slot.CSZ, Data: c.data, OrigDigest: contentDigest(orig), NewDigest: contentDigest(c.data)})
	}
	return wp, nil
}
