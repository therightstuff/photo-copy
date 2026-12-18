package catalog

import (
	"cmp"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

var filenameNumber = regexp.MustCompile(`\(([0-9]+)\)$`)

func albumName(folder string) string {
	folder = strings.TrimSpace(folder)
	if base := strings.TrimSpace(albumSuffix.ReplaceAllString(folder, "")); base != "" {
		return base
	}
	return folder
}

type albumPosition struct {
	name   string
	number uint64
}

func compareAlbum(a, b albumPosition) int {
	if c := strings.Compare(a.name, b.name); c != 0 {
		return c
	}
	return cmp.Compare(a.number, b.number)
}

// One card can represent several album paths. Use the first matching album
// in sort order, keeping its filename and source together.
func galleryAlbum(item Item, source, filter string, choices map[string]string) albumPosition {
	var best albumPosition
	hasFolder := false
	consider := func(relative string) {
		dir, file := path.Split(relative)
		if dir == "" {
			return
		}
		hasFolder = true
		label := albumName(path.Base(dir))
		name := strings.ToLower(label)
		if _, ok := choices[name]; !ok {
			choices[name] = label
		}
		if filter != "" && name != filter {
			return
		}
		position := albumPosition{name: name}
		stem := strings.TrimSuffix(file, path.Ext(file))
		if match := filenameNumber.FindStringSubmatch(stem); match != nil {
			if n, err := strconv.ParseUint(match[1], 10, 64); err == nil {
				position.number = n
			}
		}
		if best.name == "" || compareAlbum(position, best) < 0 {
			best = position
		}
	}
	for _, p := range item.Paths {
		if source != "" && !strings.HasPrefix(filepath.ToSlash(p), "sources/"+source+"/") {
			continue
		}
		consider(sourceRelativePath(p))
	}
	// Cloud records may have only the original album/filename title.
	if !hasFolder && source == "" {
		consider(filepath.ToSlash(item.Title))
	}
	return best
}
