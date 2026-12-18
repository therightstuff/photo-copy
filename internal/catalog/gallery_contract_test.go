package catalog

import (
	"encoding/json"
	"os"
	"slices"
	"testing"

	dt "github.com/aws/aws-sdk-go-v2/service/dynamodb/types"
)

// Exercise the production album merge against the shared fixture without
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
		list := &dt.AttributeValueMemberL{}
		for _, a := range existing {
			list.Value = append(list.Value, &dt.AttributeValueMemberM{Value: record{"key": strAttr(a.Key), "label": strAttr(a.Label), "copy": strAttr(a.Copy)}})
		}
		merged, err := galleryAlbums(list, paths)
		if err != nil {
			t.Fatal(err)
		}
		var result []album
		for _, v := range merged.(*dt.AttributeValueMemberL).Value {
			m := v.(*dt.AttributeValueMemberM).Value
			result = append(result, album{attrText(m, "key"), attrText(m, "label"), attrText(m, "copy")})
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
