package wadalign

import (
	"bytes"
	"os"
	"regexp"
	"sort"
	"strings"

	"github.com/hoangvu12/ame/internal/wadalign/propbin"
)

var (
	fontFileRe = regexp.MustCompile(`(?i)\.(?:ttf|otf|ttc)$`)
	fontWads   = []string{"UI.wad.client", "Bootstrap.windows.wad.client"}
)

const fontsBin = "ux/fonts"

func fontStrings(v propbin.Value, out map[string]bool) {
	switch {
	case v.Kind == propbin.KindString:
		if fontFileRe.Match(v.Raw) {
			out[string(v.Raw)] = true
		}
	case v.Kind.IsStruct():
		if v.Struct != nil {
			for _, f := range v.Struct.Fields {
				fontStrings(f.Value, out)
			}
		}
	case v.Kind.IsList() || v.Kind == propbin.KindOption:
		for _, item := range v.Items {
			fontStrings(item, out)
		}
	case v.Kind == propbin.KindMap:
		for _, p := range v.Pairs {
			fontStrings(p.Key, out)
			fontStrings(p.Value, out)
		}
	}
}

func otherLanguageFonts(fontsBinData []byte, locales map[string]bool) ([]string, error) {
	pb, err := propbin.Parse(fontsBinData)
	if err != nil {
		return nil, err
	}
	localeTypes, localeName := propbin.FNV1a("localeTypes"), propbin.FNV1a("localeName")
	used, others := map[string]bool{}, map[string]bool{}
	for i, blob := range pb.Objects {
		low := bytes.ToLower(blob)
		if !bytes.Contains(low, []byte(".ttf")) && !bytes.Contains(low, []byte(".otf")) && !bytes.Contains(low, []byte(".ttc")) {
			continue
		}
		obj, err := propbin.DecodeObject(pb.Classes[i], blob)
		if err != nil {
			return nil, err
		}
		for _, field := range obj.Fields {
			if field.Name != localeTypes || !field.Value.Kind.IsList() {
				fontStrings(field.Value, used)
				continue
			}
			for _, e := range field.Value.Items {
				named := map[string]bool{}
				fontStrings(e, named)
				into := used
				if e.Struct != nil {
					if f := e.Struct.Get(localeName); f != nil && f.Value.Kind == propbin.KindString && !locales[strings.ToLower(string(f.Value.Raw))] {
						into = others
					}
				}
				for n := range named {
					into[n] = true
				}
			}
		}
	}
	inUse := map[string]bool{}
	for n := range used {
		inUse[strings.ToLower(n)] = true
	}
	var out []string
	for n := range others {
		if !inUse[strings.ToLower(n)] {
			out = append(out, n)
		}
	}
	sort.Strings(out)
	return out, nil
}

func (b *Builder) fontHosts() ([]hostSlot, map[poolKey][]twinSlot) {
	var wads []string
	for _, n := range fontWads {
		if w := b.gameWad(n); w != "" {
			wads = append(wads, w)
		}
	}
	locales := b.clientLocales()
	if len(wads) == 0 || len(locales) == 0 {
		return nil, nil
	}
	first, err := b.slots(wads[0])
	if err != nil {
		return nil, nil
	}
	e, ok := first.toc.get(pathHash(fontsBin))
	if !ok || e.Type != entryZstd {
		return nil, nil
	}
	names, err := func() ([]string, error) {
		chunk, err := readAt(wads[0], e.Off, e.CSZ)
		if err != nil || holdsPatch(chunk) {
			return nil, err
		}
		data, err := decompress(chunk)
		if err != nil {
			return nil, err
		}
		return otherLanguageFonts(data, locales)
	}()
	if err != nil {
		Logf("WadAlign: the game's fonts could not be read (%v): no font slot is borrowed", err)
		return nil, nil
	}
	var rows []hostSlot
	twins := map[poolKey][]twinSlot{}
	for _, name := range names {
		ph := pathHash(name)
		slot, ok := first.toc.get(ph)
		if !ok || slot.Type != entryZstd || slot.Dup != 0 || first.shared[slot.Off] {
			continue
		}
		var same []twinSlot
		differ := false
		for _, other := range wads[1:] {
			s, err := b.slots(other)
			if err != nil {
				continue
			}
			twin, ok := s.toc.get(ph)
			if !ok {
				continue
			}
			if twin.CSZ != slot.CSZ || twin.USZ != slot.USZ || twin.Ck != slot.Ck || twin.Type != entryZstd || twin.Dup != 0 || s.shared[twin.Off] {
				differ = true
				break
			}
			same = append(same, twinSlot{other, twin})
		}
		if differ {
			continue
		}
		rows = append(rows, hostSlot{name, ph, slot, wads[0]})
		if len(same) > 0 {
			twins[poolKey{wadKey(wads[0]), ph}] = same
		}
	}
	return rows, twins
}

func (b *Builder) hostPool() (*hostPool, error) {
	if b.hosts != nil {
		return b.hosts, nil
	}
	global, err := b.slots(b.globalWad)
	if err != nil {
		return nil, err
	}
	rows, twins := b.fontHosts()
	b.hosts = newHostPool(global.toc, global.shared, b.globalWad).withSlots(rows, twins, true)
	return b.hosts, nil
}

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}
