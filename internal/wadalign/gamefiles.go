package wadalign

import (
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

func (b *Builder) gameWads() map[string]string {
	if b.wadsByName != nil {
		return b.wadsByName
	}
	b.wadsByName = map[string]string{}
	filepath.WalkDir(b.finalDir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(strings.ToLower(d.Name()), ".wad.client") {
			return nil
		}
		if _, ok := b.wadsByName[strings.ToLower(d.Name())]; !ok {
			b.wadsByName[strings.ToLower(d.Name())] = path
		}
		return nil
	})
	return b.wadsByName
}

// gameWad is the game WAD a mod's WAD named name replaces files of. A
// language's WAD the client does not have (Map11.ja_JP) is the client's own
// language's (Map11.fr_FR): the paths inside are the same.
func (b *Builder) gameWad(name string) string {
	wads := b.gameWads()
	if found, ok := wads[strings.ToLower(name)]; ok {
		return found
	}
	m := localeWadRe.FindStringSubmatch(name)
	if m == nil {
		return ""
	}
	var same []string
	for n, p := range wads {
		if lm := localeWadRe.FindStringSubmatch(n); lm != nil && strings.EqualFold(lm[1], m[1]) {
			same = append(same, p)
		}
	}
	if len(same) == 1 {
		return same[0]
	}
	return ""
}

func sortedWadNames(wads map[string]string) []string {
	names := make([]string, 0, len(wads))
	for n := range wads {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}

func (b *Builder) siblingWads(wad string) []string {
	wads := b.gameWads()
	base := strings.SplitN(strings.ToLower(filepath.Base(wad)), ".", 2)[0]
	folder, me := strings.ToLower(filepath.Dir(wad)), strings.ToLower(wad)
	var out []string
	for _, n := range sortedWadNames(wads) {
		p := wads[n]
		if strings.SplitN(n, ".", 2)[0] == base && strings.ToLower(filepath.Dir(p)) == folder && strings.ToLower(p) != me {
			out = append(out, p)
		}
	}
	return out
}

func baseWad(wad string) string {
	m := localeWadRe.FindStringSubmatch(filepath.Base(wad))
	if m == nil {
		return ""
	}
	base := filepath.Join(filepath.Dir(wad), m[1]+".wad.client")
	if _, err := os.Stat(base); err != nil {
		return ""
	}
	return base
}

func (b *Builder) clientLocales() map[string]bool {
	out := map[string]bool{}
	for n := range b.gameWads() {
		if m := localeWadRe.FindStringSubmatch(n); m != nil {
			out[strings.ToLower(m[2])] = true
		}
	}
	return out
}

func (b *Builder) championWads(champions map[string]bool) map[string][]string {
	wads := b.gameWads()
	out := map[string][]string{}
	for _, n := range sortedWadNames(wads) {
		p := wads[n]
		champion := strings.SplitN(n, ".", 2)[0]
		if champions[champion] && strings.EqualFold(filepath.Base(filepath.Dir(p)), "champions") {
			out[champion] = append(out[champion], p)
		}
	}
	return out
}

func sortedChampions(m map[string][]string) []string {
	names := make([]string, 0, len(m))
	for n := range m {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}

func inChampionsDir(wad string) bool {
	for _, part := range strings.Split(strings.ToLower(filepath.Clean(wad)), string(filepath.Separator)) {
		if part == "champions" {
			return true
		}
	}
	return false
}
