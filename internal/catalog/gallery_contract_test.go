package catalog

import (
	"encoding/json"
	"maps"
	"os"
	"slices"
	"strconv"
	"testing"
)

// This offline model exercises the producer's actual album parsing without
// sending paths or source information to the shared catalog.
func TestGalleryAlbumUnion(t *testing.T) {
	type album struct{ Key, Label, Copy string }
	var fixture struct {
		Media []struct{ Albums []album }
		Cases struct {
			AlbumInputs []string
			AlbumUnion  struct {
				Asset                          int
				VerifiedPaths, UnverifiedPaths []string
				Expected                       []album
			}
		}
	}
	data, err := os.ReadFile("../../docs/gallery-v2.json")
	if err != nil {
		t.Fatal(err)
	}
	if err = json.Unmarshal(data, &fixture); err != nil {
		t.Fatal(err)
	}
	c := fixture.Cases.AlbumUnion
	merge := func(existing []album, paths []string) []album {
		byKey := map[string]album{}
		for _, a := range existing {
			byKey[a.Key] = a
		}
		for _, p := range paths {
			labels := map[string]string{}
			pos := galleryAlbum(Item{Paths: []string{p}}, "", "", labels)
			if pos.name == "" {
				continue
			}
			label := labels[pos.name]
			if old, ok := byKey[pos.name]; ok {
				n, err := strconv.ParseUint(old.Copy, 10, 64)
				if err != nil {
					t.Fatal(err)
				}
				pos.number = min(pos.number, n)
				label = min(label, old.Label)
			}
			byKey[pos.name] = album{pos.name, label, strconv.FormatUint(pos.number, 10)}
		}
		var result []album
		for _, key := range slices.Sorted(maps.Keys(byKey)) {
			result = append(result, byKey[key])
		}
		return result
	}
	first := merge(nil, fixture.Cases.AlbumInputs)
	if !slices.Equal(first, fixture.Media[c.Asset-1].Albums) {
		t.Fatalf("first workspace: %v", first)
	}
	if slices.Equal(merge(c.Expected, c.UnverifiedPaths), c.Expected) {
		t.Fatal("fixture must distinguish unverified album contributions")
	}
	for _, got := range [][]album{
		merge(first, c.VerifiedPaths),
		merge(merge(nil, c.VerifiedPaths), fixture.Cases.AlbumInputs),
		merge(c.Expected, c.VerifiedPaths),
	} {
		if !slices.Equal(got, c.Expected) {
			t.Fatalf("union: %v", got)
		}
	}
}
